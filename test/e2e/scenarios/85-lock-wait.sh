#!/bin/bash
# Two overlapping deploys succeed when the second waits for the first operation.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

cat <<YML | write_manifest
project: $PROJECT
network: $NETWORK
apps:
  web:
    kind: image
    image: $REG/e2e/web
    hooks:
      post_deploy:
        - run: ["sleep", "20"]
    roles:
      main:
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          retries: 3
YML
adm deploy web --version v1 --manifest-dir "$MAN" >"$LOG/lock-wait-first.out" 2>&1 &
first=$!
# Wait for admission so the second request encounters the first operation's lock.
held=false
for i in $(seq 1 120); do
  if adm lock status --json 2>/dev/null | grep -q '"operation_id": "'; then held=true; break; fi
  sleep 0.5
done
if [ "$held" != true ]; then
  wait "$first" || true
  fail "first deploy holds the lock" "$(cat "$LOG/lock-wait-first.out")"
else
  adm deploy web --version v2 --manifest-dir "$MAN" --lock-wait 3m >"$LOG/lock-wait-second.out" 2>&1 &
  second=$!
  wait "$first"; code=$?
  expect_code "first deploy succeeds" 0 "$code" "$(cat "$LOG/lock-wait-first.out")"
  wait "$second"; code=$?
  expect_code "second deploy succeeds" 0 "$code" "$(cat "$LOG/lock-wait-second.out")"
  expect_contains "second deploy waited for the lock" "$(cat "$LOG/lock-wait-second.out")" "waiting for deploy lock held by"
fi
