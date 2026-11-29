#!/bin/bash
# Managed inventory excludes unrelated workloads on the same Swarm host.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

owner="${FIXTURE_ID}.$(openssl rand -hex 8)"
foreign="$PROJECT-$ENVN-foreign"
similar="$PROJECT-$ENVN-web-main-extra"
foreign_project="$PROJECT-$ENVN-foreigncompose"
managed_project="$PROJECT-$ENVN-customdb"

# Labels permit cleanup even when a create succeeds but its command fails.
cleanup_inventory() {
  local name label id
  for name in "$foreign" "$similar"; do
    label=$(d service inspect -f '{{index .Spec.Labels "berthy.e2e.fixture"}}' "$name" 2>/dev/null || true)
    [ "$label" != "$owner" ] || d service rm "$name" >/dev/null 2>&1 || true
  done
  for id in $(d ps -aq --filter "label=berthy.e2e.fixture=$owner" --filter "label=com.docker.compose.project=$foreign_project"); do
    d rm -f "$id" >/dev/null 2>&1 || true
  done
}
trap cleanup_inventory EXIT

for name in "$foreign" "$similar" "$PROJECT-$ENVN-web-main" "$PROJECT-$ENVN-web-worker"; do
  if d service inspect "$name" >/dev/null 2>&1; then
    fail "service fixture name is free" "$name exists"
    exit 1
  fi
done
for name in "$foreign_project" "$managed_project"; do
  existing=$(d ps -aq --filter "label=com.docker.compose.project=$name") || exit 1
  if [ -n "$existing" ]; then
    fail "Compose fixture project is free" "$name exists"
    exit 1
  fi
done
for name in "$managed_project-db-1" "$foreign_project-foreign-1"; do
  if d container inspect "$name" >/dev/null 2>&1; then
    fail "Compose fixture container name is free" "$name exists"
    exit 1
  fi
done
for name in "${managed_project}_default" "${foreign_project}_default"; do
  if d network inspect "$name" >/dev/null 2>&1; then
    fail "Compose fixture network name is free" "$name exists"
    exit 1
  fi
done

cat <<YML | write_manifest
project: $PROJECT
network: $NETWORK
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
          retries: 3
      worker:
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          retries: 3
  db:
    kind: compose
    file: compose.yml
    project_name: $managed_project
YML
cat > "$MAN/compose.yml" <<YML
services:
  db:
    image: $REG/e2e/web@$WEB_V1_DIGEST
YML
cat > "$RUN/inventory-foreign-compose.yml" <<YML
services:
  foreign:
    image: $REG/e2e/web@$WEB_V1_DIGEST
    network_mode: host
    labels:
      berthy.e2e.fixture: $owner
YML

out=$(adm deploy web --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy two-role image" 0 "$code" "$out"
[ "$code" -eq 0 ] || exit 1
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy custom Compose project" 0 "$code" "$out"
[ "$code" -eq 0 ] || exit 1
for name in "$foreign" "$similar"; do
  out=$(d service create --name "$name" --label "berthy.e2e.fixture=$owner" "$REG/e2e/web@$WEB_V1_DIGEST" 2>&1); code=$?
  expect_code "create unmanaged service $name" 0 "$code" "$out"
  [ "$code" -eq 0 ] || exit 1
done
out=$(d compose -p "$foreign_project" -f "$RUN/inventory-foreign-compose.yml" up -d 2>&1); code=$?
expect_code "create unmanaged Compose project" 0 "$code" "$out"
[ "$code" -eq 0 ] || exit 1

# This first inventory assertion reproduces the defect on the old client and agent.
json=$(adm ps --json 2>"$RUN/inventory-ps.err"); code=$?
expect_code "managed inventory answers" 0 "$code" "$(cat "$RUN/inventory-ps.err")"
if [ "$code" -eq 0 ] && jq -e --arg db "$managed_project" --arg foreign "$foreign" --arg similar "$similar" --arg project "$foreign_project" '
  type == "array" and
  any(.[]; .ref.kind == "image" and .ref.name == "web") and
  any(.[]; .ref.kind == "compose" and .ref.name == $db) and
  all(.[]; .ref.name != $foreign and .ref.name != $similar and .ref.name != $project)
' <<< "$json" >/dev/null; then
  pass "default inventory contains managed refs and excludes unmanaged fixtures"
else
  fail "default inventory contains managed refs and excludes unmanaged fixtures" "$json"
fi

finish
