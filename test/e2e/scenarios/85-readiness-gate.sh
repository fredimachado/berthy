#!/bin/bash
# 85-readiness-gate proves a role's readiness on the real Swarm. Before a deploy records its release, the overlay helper sends
# GET <path> to the role's port on the shared network until it answers the wanted status. A role that is not ready within
# its timeout fails the deploy, which exits 1 and is rolled back: every running task runs the previous digest, another app
# still reaches the role, the applied release is unchanged, and the deploy lock is free. Two ways of not being ready are
# exercised: a port nothing listens on, and a path that answers 404. A role that answers deploys with a line saying so.
# The web image is stock nginx on port 80: / answers 200 and /berthy-missing 404. 31b-reachability keeps the case without
# readiness, where a wrong port only warns.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

svc="$PROJECT-$ENVN-web-main"

# manifest PORT [READY_PATH]: the web app with its main role on port PORT, and the reader app beside it. READY_PATH, when it
# is not empty, is the main role's readiness path, wanting 200 within 10s.
manifest() {
  local ready=""
  if [ -n "${2:-}" ]; then ready=$(printf '        readiness:\n          path: %s\n          status: 200\n          timeout: 10s' "$2"); fi
  cat <<YML
project: $PROJECT
apps:
  reader:
    kind: image
    image: $REG/e2e/web
    roles:
      main:
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          retries: 3
  web:
    kind: image
    image: $REG/e2e/web
    roles:
      main:
        port: $1
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3
${ready}
YML
}

# applied prints the digest of the web release applied in this environment.
applied() {
  python3 - "$RUN/state/state.db" "$ENVN" <<'PY'
import sqlite3, sys
with sqlite3.connect('file:' + sys.argv[1] + '?mode=ro', uri=True) as db:
    row = db.execute('SELECT releases.digest FROM applied JOIN releases ON releases.id=applied.release_id WHERE applied.environment=? AND applied.app=?', (sys.argv[2], 'web')).fetchone()
    print(row[0] if row else '')
PY
}

# tasks: image, desired state and current state of every task of the web service, with no desired-state filter, so a
# candidate task that Swarm asked to shut down but that still runs is listed.
tasks() { d service ps --no-trunc --format '{{.Image}} {{.DesiredState}} {{.CurrentState}}' "$svc"; }

# previous_only DIGEST: at least one task of DIGEST is Running, and every task whose current state is Running has DIGEST.
previous_only() {
  local out
  out=$(tasks) || return 1
  awk -v want="$1" '$3 == "Running" { running++; if (index($1, want) == 0) bad++ }
    $3 == "Running" && index($1, want) { good++ }
    END { exit !(good >= 1 && bad == 0) }' <<<"$out"
}

# expect_previous_serves DIGEST: waits until only DIGEST serves, then checks reachability from another app and the lock.
expect_previous_serves() {
  if wait_for "only $1 running" previous_only "$1"; then
    pass "every running task runs the previous digest"
  else
    fail "every running task runs the previous digest" "$(tasks)"
  fi
  out=$(adm exec reader -- wget -qO- http://web-main/ 2>&1); code=$?
  expect_code "reader reaches web-main after the failed deploy" 0 "$code" "$out"
  expect_contains "web-main serves the page" "$out" "nginx"
  expect_contains "deploy lock is free" "$(adm lock status --json 2>&1)" '"locked": false'
}

# 1. v1 and the reader deploy without readiness; v2 deploys with a readiness path that answers.
manifest 80 | write_manifest
out=$(adm deploy web --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy web v1" 0 "$code" "$out"
out=$(adm deploy reader --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy the reader app" 0 "$code" "$out"
manifest 80 / | write_manifest
out=$(adm deploy web --version v2 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy web v2 with readiness on /" 0 "$code" "$out"
expect_contains "the deploy says the role is ready" "$out" "role main: ready: GET / answered 200 on the network"
expect_contains "v2 is the applied release" "$(applied)" "$WEB_V2_DIGEST"

# 2. A port nothing listens on is not ready: the deploy fails and v2 keeps serving.
manifest 8081 / | write_manifest
out=$(adm deploy web --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "a deploy whose port does not answer exits 1" 1 "$code" "$out"
expect_contains "the deploy is rolled back" "$out" "rolled_back"
expect_contains "the reason names the port" "$out" "role main: not ready: port 8081 did not answer HTTP"
expect_contains "v2 is still the applied release" "$(applied)" "$WEB_V2_DIGEST"
expect_previous_serves "$WEB_V2_DIGEST"

# 3. A path that answers another status is not ready either.
manifest 80 /berthy-missing | write_manifest
out=$(adm deploy web --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "a deploy whose path answers 404 exits 1" 1 "$code" "$out"
expect_contains "the deploy is rolled back" "$out" "rolled_back"
expect_contains "the reason names the status" "$out" "role main: not ready: HTTP 404, want 200"
expect_contains "v2 is still the applied release" "$(applied)" "$WEB_V2_DIGEST"
expect_previous_serves "$WEB_V2_DIGEST"

# 4. A path that answers 200 records the new release.
manifest 80 / | write_manifest
out=$(adm deploy web --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "a deploy whose role is ready exits 0" 0 "$code" "$out"
expect_contains "the deploy says the role is ready" "$out" "role main: ready: GET / answered 200 on the network"
if wait_for "only v1 running" previous_only "$WEB_V1_DIGEST"; then
  pass "every running task runs v1"
else
  fail "every running task runs v1" "$(tasks)"
fi
expect_contains "v1 is the applied release" "$(applied)" "$WEB_V1_DIGEST"

finish
