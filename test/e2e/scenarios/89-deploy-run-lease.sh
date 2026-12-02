#!/bin/bash
# A deploy of every app holds one lock across its apps. While its first app runs, a deploy is refused naming the run, and a
# --lock-wait deploy follows the app's operation. The run's CLI dies between its two apps: the waiter meets the idle run lease,
# waits until the lease ends by itself, and deploys. A whole run frees the lock at its end.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

hook='' run='' waiter='' event_pid='' log_pid='' tail_pid='' operation='' released=''
release_hook() {
  [ -n "$hook" ] && [ -z "$released" ] || return 0
  if D_TIMEOUT=10 d exec "$hook" sh -c 'printf release > /tmp/berthy-run-lease'; then
    released=yes
    return 0
  fi
  return 1
}
lock_json() { adm lock status --json 2>&1; }
# operation_ended ID: returns once the operation's event stream sent its terminal event.
operation_ended() {
  printf 'Authorization: Bearer %s\n' "$BERTHY_ADMIN_TOKEN" |
    curl_local --max-time 180 --header @- "http://$AGENT_LISTEN/v1/projects/$PROJECT/environments/$ENVN/operations/$1/events" 2>/dev/null |
    grep -q '^event: terminal'
}
cleanup() {
  local pid lock id
  for pid in "$event_pid" "$log_pid" "$tail_pid" "$run" "$waiter"; do
    [ -z "$pid" ] || { kill -KILL "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; }
  done
  release_hook || true
  if [ -n "$operation" ]; then
    timeout 120 "$BIN" cancel "$operation" -e "$ENVN" --config "$RUN/admin.json" >/dev/null 2>&1 || true
  fi
  # A lock with a run is this scenario's: only its run takes a run lease in this environment. An operation of the run that
  # still holds it is cancelled and waited for (also when the hook's start event was missed), then the idle lease is ended,
  # so the next scenario finds the lock free.
  lock=$(timeout 30 "$BIN" lock status -e "$ENVN" --config "$RUN/admin.json" --json 2>/dev/null) || return 0
  jq -e '.run != null' >/dev/null 2>&1 <<<"$lock" || return 0
  id=$(jq -r '.operation_id // empty' <<<"$lock" 2>/dev/null)
  if [[ $id =~ ^[0-9a-f]{32}$ ]]; then
    timeout 120 "$BIN" cancel "$id" -e "$ENVN" --config "$RUN/admin.json" >/dev/null 2>&1 || true
    operation_ended "$id" || true
  fi
  timeout 30 "$BIN" lock release -e "$ENVN" --config "$RUN/admin.json" >/dev/null 2>&1 || true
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

# alpha's hook holds the gate, so the run holds the lock for as long as these steps take.
out=$(adm deploy beta --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" 2>&1); code=$?
expect_code "a deploy is refused while the run holds the lock" 1 "$code" "$out"
expect_contains "the refusal names the holder" "$out" "deploy lock held by"
expect_contains "the refusal names the run's progress" "$out" "deploy of 2 apps, 0 done"

record_deploy "$PROJECT" "$ENVN" beta --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" || exit 1
: > "$LOG/run-lease-waiter.out"
"$BIN" deploy beta -e "$ENVN" --config "$RUN/admin.json" --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" --lock-wait 3m \
  >"$LOG/run-lease-waiter.out" 2>&1 &
waiter=$!
coproc WAITLOG { exec timeout 300 tail -n +1 -F "$LOG/run-lease-waiter.out"; }
tail_pid=$WAITLOG_PID
# wait_line PATTERN: reads the waiter's output up to a line matching PATTERN.
wait_line() {
  local line
  while IFS= read -r -t 180 line <&"${WAITLOG[0]}"; do
    # shellcheck disable=SC2053 # the pattern is a glob
    [[ $line == $1 ]] && return 0
  done
  return 1
}
if wait_line "*waiting for deploy lock held by * (operation $operation, *"; then
  pass "the waiter follows the run's operation"
else
  fail "the waiter follows the run's operation" "$(cat "$LOG/run-lease-waiter.out")"
  finish
fi

# The CLI dies between the run's two apps: it never releases its lease.
kill -KILL "$run" 2>/dev/null
wait "$run" 2>/dev/null
run=''
if ! release_hook; then
  fail "release alpha's hook" 'could not signal the FIFO'
  finish
fi
# After alpha's terminal event the waiter meets the idle run lease, and waits until it ends by itself: no lock release.
if wait_line "*waiting for deploy lock held by * (deploy of 2 apps, 1 done, *"; then
  pass "the waiter meets the idle run lease"
else
  fail "the waiter meets the idle run lease" "$(cat "$LOG/run-lease-waiter.out")"
  finish
fi
kill "$tail_pid" 2>/dev/null || true
wait "$tail_pid" 2>/dev/null || true
tail_pid=''
wait "$waiter"; code=$?; waiter=''
expect_code "the waiter deploys once the idle lease ended" 0 "$code" "$(cat "$LOG/run-lease-waiter.out")"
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
