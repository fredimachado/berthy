#!/bin/bash
# The agent defaults to text, and JSON mode covers every log line. Repeated OTLP failures produce one safe notice.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"

response_marker=private-otlp-collector-response
coproc METRICS_RECEIVER {
  RESPONSE_MARKER="$response_marker" exec python3 - 2>/dev/null <<'PY'
import http.server
import os


class Receiver(http.server.BaseHTTPRequestHandler):
    metrics_exports = 0

    def log_message(self, *args):
        pass

    def do_GET(self):
        if self.path != "/reset":
            self.send_error(404)
            return
        Receiver.metrics_exports = 0
        self.send_response(204)
        self.end_headers()

    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length", "0")))
        if self.path == "/v1/logs":
            self.send_response(200)
            self.end_headers()
            return
        if self.path != "/v1/metrics":
            self.send_error(404)
            return
        Receiver.metrics_exports += 1
        status = 500 if Receiver.metrics_exports <= 2 else 200
        self.send_response(status)
        self.send_header("Content-Type", "application/x-protobuf")
        self.end_headers()
        if status == 500:
            self.wfile.write(os.environ["RESPONSE_MARKER"].encode())
        if Receiver.metrics_exports <= 3:
            print(status, flush=True)


with http.server.HTTPServer(("127.0.0.1", 0), Receiver) as server:
    print(server.server_port, flush=True)
    server.serve_forever()
PY
}
receiver_pid=$METRICS_RECEIVER_PID
receiver_output=${METRICS_RECEIVER[0]}
trap 'kill "$receiver_pid" 2>/dev/null; wait "$receiver_pid" 2>/dev/null || true' EXIT
if ! IFS= read -r -t 15 receiver_port <&"$receiver_output"; then
  fail "start the metrics receiver" "no listener announced"
  finish
fi

cat <<YML | write_manifest
project: $PROJECT
network: $NETWORK
telemetry:
  otlp_endpoint: http://127.0.0.1:$receiver_port
apps:
  web:
    kind: image
    image: $REG/e2e/web
    roles:
      main:
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 2
YML

out=$(adm deploy web --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy web with OTLP metrics" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish

agent_log="$LOG/agent.log"
recovery_notice="telemetry: export succeeded again"
failure_notice="metrics export failed (HTTP 500)"
observe_recovery() {
  local format=$1 want status
  # The manifest can take a minute to become active in the exporter, which then sends every ten seconds.
  for want in 500 500 200; do
    if ! IFS= read -r -t 120 status <&"$receiver_output" || [ "$status" != "$want" ]; then
      fail "$format: observe two failed exports and recovery" "receiver did not report the expected sequence"
      finish
    fi
  done
  pass "$format: the receiver observed two failed exports and recovery"
  if ! wait_for "metrics recovery notice" grep -Fq -- "$recovery_notice" "$agent_log"; then
    fail "$format: log metrics recovery" "no recovery notice"
    finish
  fi
  if grep -Fq -- "$response_marker" "$agent_log"; then
    fail "$format: the agent log omits collector response text" "private response text found"
  else
    pass "$format: the agent log omits collector response text"
  fi
}

observe_recovery text
if grep -Eq '^time=[^ ]+ level=INFO msg="berthy agent .+ listening on ' "$agent_log"; then
  pass "default settings write a text listening notice"
else
  fail "default settings write a text listening notice" "no text listening record"
fi
if grep -Fq -- "telemetry: export failed: $failure_notice" "$agent_log"; then
  pass "text: the failure notice includes HTTP status 500"
else
  fail "text: the failure notice includes HTTP status 500" "no safe failure notice"
fi
expect_eq "text: both failures produce one notice" 1 "$(grep -Fc -- "$failure_notice" "$agent_log")"
expect_eq "text: recovery produces one notice" 1 "$(grep -Fc -- "$recovery_notice" "$agent_log")"

stop_agent
if ! mv -- "$agent_log" "$LOG/agent-text.log" ||
   ! jq '.log_format = "json"' "$RUN/agent.json" > "$RUN/agent.json.new" ||
   ! chmod 600 "$RUN/agent.json.new" ||
   ! mv -f -- "$RUN/agent.json.new" "$RUN/agent.json" ||
   ! curl_local -fsS -o /dev/null "http://127.0.0.1:$receiver_port/reset" ||
   ! start_agent; then
  fail "restart the agent with JSON logging" "could not prepare or start the agent"
  finish
fi

observe_recovery json
if jq -Rse --arg listen "$AGENT_LISTEN" --arg failure "telemetry: export failed: $failure_notice" --arg recovery "$recovery_notice" '
  split("\n") | map(select(length > 0) | fromjson)
  | all(.[]; type == "object" and (.msg | type == "string"))
    and any(.[]; .msg | startswith("berthy agent ") and endswith(" listening on " + $listen))
    and ([.[] | select(.msg | startswith("telemetry: export failed: ")) | .msg] == [$failure])
    and ([.[] | select(.msg == $recovery)] | length == 1)
' "$agent_log" >/dev/null 2>&1; then
  pass "JSON: every line is a record and one failure and one recovery are present"
else
  fail "JSON: every line is a record and one failure and one recovery are present" "invalid records or unexpected messages"
fi

finish
