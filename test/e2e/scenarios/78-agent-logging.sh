#!/bin/bash
# Repeated OTLP failures produce one safe notice in the agent's combined output.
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

# The manifest can take a minute to become active in the exporter, which then sends every ten seconds.
for want in 500 500 200; do
  if ! IFS= read -r -t 120 status <&"$receiver_output" || [ "$status" != "$want" ]; then
    fail "observe two failed metrics exports and recovery" "receiver did not report the expected sequence"
    finish
  fi
done
pass "the receiver observed two failed exports and recovery"

agent_log="$LOG/agent.log"
recovery_notice="telemetry: export succeeded again"
if ! wait_for "metrics recovery notice" grep -Fq -- "$recovery_notice" "$agent_log"; then
  fail "log metrics recovery" "no recovery notice"
fi
failure_notice="metrics export failed (HTTP 500)"
if grep -Fq -- "telemetry: export failed: $failure_notice" "$agent_log"; then
  pass "the failure notice includes HTTP status 500"
else
  fail "the failure notice includes HTTP status 500" "no safe failure notice"
fi
expect_eq "both failures produce one notice across stdout and stderr" 1 "$(grep -Fc -- "$failure_notice" "$agent_log")"
expect_eq "recovery produces one notice" 1 "$(grep -Fc -- "$recovery_notice" "$agent_log")"
if grep -Fq -- "$response_marker" "$agent_log"; then
  fail "the agent log omits collector response text" "private response text found"
else
  pass "the agent log omits collector response text"
fi

finish
