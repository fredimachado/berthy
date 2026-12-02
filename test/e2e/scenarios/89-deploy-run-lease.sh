#!/bin/bash
# A deploy of every app holds one lock across its apps. Kill its CLI between two apps: the idle run lease keeps the lock,
# a refused deploy names the run, a --lock-wait deploy gets in once the lease ends by itself, and a whole run frees the lock.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

hook='' run='' event_pid='' log_pid='' operation='' released=''
release_hook() {
  [ -n "$hook" ] && [ -z "$released" ] || return 0
  if D_TIMEOUT=10 d exec "$hook" sh -c 'printf release > /tmp/berthy-run-lease'; then
    released=yes
    return 0
  fi
  return 1
}
lock_json() { adm lock status --json 2>&1; }
cleanup() {
  local pid
  for pid in "$event_pid" "$log_pid" "$run"; do
    [ -z "$pid" ] || { kill -KILL "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; }
  done
  release_hook || true
  if [ -n "$operation" ]; then
    timeout 30 "$BIN" cancel "$operation" -e "$ENVN" --config "$RUN/admin.json" >/dev/null 2>&1 || true
  fi
  # Only this scenario's run takes a run lease in this environment; end it so the next scenario finds the lock free.
  if timeout 30 "$BIN" lock status -e "$ENVN" --config "$RUN/admin.json" --json 2>/dev/null | jq -e '.run != null' >/dev/null 2>&1; then
    timeout 30 "$BIN" lock release -e "$ENVN" --config "$RUN/admin.json" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

manifest() {
  cat <<YML
project: $PROJECT
network: $NETWORK
apps:
  alpha:
    kind: image
    image: $REG/e2e/web
YML
  if [ "$1" = gated ]; then
    cat <<'YML'
    hooks:
      post_deploy:
        - run: ["sh", "-c", "mkfifo /tmp/berthy-run-lease; echo fixture-fifo-ready; cat /tmp/berthy-run-lease"]
          timeout: 10m
YML
  fi
  cat <<YML
    roles:
      main:
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          retries: 3
  beta:
    kind: image
    image: $REG/e2e/web
    depends_on: [alpha]
    roles:
      main:
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          retries: 3
YML
}

manifest gated | write_manifest
versions=(--version "alpha=$WEB_V1_DIGEST" --version "beta=$WEB_V1_DIGEST")
record_deploy "$PROJECT" "$ENVN" --manifest-dir "$MAN" "${versions[@]}" || exit 1
stamp=$(date +%s)
"$BIN" deploy -e "$ENVN" --config "$RUN/admin.json" --manifest-dir "$MAN" "${versions[@]}" >"$LOG/run-lease-first.out" 2>&1 &
run=$!
# Replay the scoped start event so a fast hook cannot be missed.
coproc EVENTS { exec timeout 180 "$DOCKER_BIN" --host "unix://$SOCK" events --since "$stamp" \
  --filter type=container --filter event=start --filter "label=berthy.project=$PROJECT" \
  --filter "label=berthy.environment=$ENVN" --filter label=berthy.oneoff=post_hook --format '{{json .Actor}}'; }
event_pid=$EVENTS_PID
event=
read -r -t 180 event <&"${EVENTS[0]}" || true
kill "$event_pid" 2>/dev/null || true
wait "$event_pid" 2>/dev/null || true
event_pid=
hook=$(printf '%s' "$event" | jq -r '.ID // empty' 2>/dev/null)
operation=$(printf '%s' "$event" | jq -r '.Attributes["berthy.operation"] // empty' 2>/dev/null)
if [[ ! $hook =~ ^[0-9a-f]{64}$ || ! $operation =~ ^[0-9a-f]{32}$ ]]; then
  hook='' operation=''
  fail "observe alpha's hook" "no scoped Docker start event: $(cat "$LOG/run-lease-first.out")"
  finish
fi
coproc HOOKLOG { exec timeout 180 "$DOCKER_BIN" --host "unix://$SOCK" logs --follow "$hook" 2>/dev/null; }
log_pid=$HOOKLOG_PID
marker=
read -r -t 180 marker <&"${HOOKLOG[0]}" || true
kill "$log_pid" 2>/dev/null || true
wait "$log_pid" 2>/dev/null || true
log_pid=
if [ "$marker" != fixture-fifo-ready ]; then
  fail "alpha reached its gate" 'hook did not announce the FIFO'
  finish
fi
pass "alpha reached its gate"

lock=$(lock_json)
if jq -e --arg op "$operation" '.locked == true and .operation_id == $op and .run == {"apps": 2, "done": 0}' >/dev/null 2>&1 <<<"$lock"; then
  pass "the run's first app holds the lock"
else
  fail "the run's first app holds the lock" "$lock"
fi

# The CLI dies between the run's two apps: it never releases its lease.
kill -KILL "$run" 2>/dev/null
wait "$run" 2>/dev/null
run=
if ! release_hook; then
  fail "release alpha's hook" 'could not signal the FIFO'
  finish
fi
# The event stream returns after the operation's terminal event, which is the write that leaves the lease idle.
events=$(printf 'Authorization: Bearer %s\n' "$BERTHY_ADMIN_TOKEN" |
  curl_local --max-time 180 --header @- "http://$AGENT_LISTEN/v1/projects/$PROJECT/environments/$ENVN/operations/$operation/events" 2>&1)
expect_contains "alpha's operation ended" "$events" "event: terminal"
operation=

lock=$(lock_json)
if jq -e '.locked == true and (.operation_id // "") == "" and .run == {"apps": 2, "done": 1}' >/dev/null 2>&1 <<<"$lock"; then
  pass "idle run lease holds the lock"
else
  fail "idle run lease holds the lock" "$lock"
fi

out=$(adm deploy beta --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" 2>&1); code=$?
expect_code "a deploy is refused while the run's lease holds the lock" 1 "$code" "$out"
expect_contains "the refusal names the holder" "$out" "deploy lock held by"
expect_contains "the refusal names the run's progress" "$out" "deploy of 2 apps, 1 done"

# The lease ends a minute after alpha's operation ended, with no lock release.
out=$(adm deploy beta --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" --lock-wait 3m 2>&1); code=$?
expect_code "a --lock-wait deploy waits out the idle lease" 0 "$code" "$out"
expect_contains "the waiting deploy says what it waits for" "$out" "waiting for deploy lock held by"
lock=$(lock_json)
if jq -e '.locked == false' >/dev/null 2>&1 <<<"$lock"; then
  pass "the expired lease left the lock free"
else
  fail "the expired lease left the lock free" "$lock"
fi

manifest plain | write_manifest
out=$(adm deploy --manifest-dir "$MAN" "${versions[@]}" 2>&1); code=$?
expect_code "a deploy of every app succeeds" 0 "$code" "$out"
lock=$(lock_json)
if jq -e '.locked == false' >/dev/null 2>&1 <<<"$lock"; then
  pass "a finished run releases its lock"
else
  fail "a finished run releases its lock" "$lock"
fi

finish
