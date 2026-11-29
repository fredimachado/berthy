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
  local status=$? failed=0 ids id
  if ids=$(d service ls -q --filter "label=berthy.e2e.fixture=$owner"); then
    for id in $ids; do
      if ! d service rm "$id" >/dev/null; then
        echo "failed to remove fixture service $id" >&2
        failed=1
      fi
    done
  else
    echo "failed to list fixture services" >&2
    failed=1
  fi
  if ids=$(d ps -aq --filter "label=berthy.e2e.fixture=$owner"); then
    for id in $ids; do
      if ! d rm -f "$id" >/dev/null; then
        echo "failed to remove fixture container $id" >&2
        failed=1
      fi
    done
  else
    echo "failed to list fixture containers" >&2
    failed=1
  fi
  if [ "$status" -eq 0 ] && [ "$failed" -ne 0 ]; then status=1; fi
  exit "$status"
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
    network_mode: none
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

main_name=$(d service inspect -f '{{.Spec.Name}}' "$PROJECT-$ENVN-web-main"); code=$?
expect_code "inspect main Docker service name" 0 "$code"
worker_name=$(d service inspect -f '{{.Spec.Name}}' "$PROJECT-$ENVN-web-worker"); code=$?
expect_code "inspect worker Docker service name" 0 "$code"
compose_id=$(d ps -aq --filter "label=com.docker.compose.project=$managed_project" --filter label=com.docker.compose.service=db); code=$?
expect_code "find managed Compose container" 0 "$code"
compose_name=$(d inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' "$compose_id"); code=$?
expect_code "inspect managed Compose project label" 0 "$code"
if jq -e --arg main "$main_name" --arg worker "$worker_name" --arg project "$compose_name" '
  any(.[]; .ref.kind == "image" and .ref.name == "web" and .managed == true and .app_key == "web" and
    any(.roles[]; .name == "main" and .docker_name == $main) and
    any(.roles[]; .name == "worker" and .docker_name == $worker)) and
  any(.[]; .ref.kind == "compose" and .ref.name == $project and .managed == true and .app_key == "db" and .docker_name == $project)
' <<< "$json" >/dev/null; then
  pass "inventory names the recorded Docker services and Compose project"
else
  fail "inventory names the recorded Docker services and Compose project" "$json"
fi
detail=$(adm describe "compose:$managed_project" --json 2>"$RUN/inventory-describe.err"); code=$?
expect_code "describe the managed Compose project by canonical ref" 0 "$code" "$(cat "$RUN/inventory-describe.err")"
if [ "$code" -eq 0 ] && jq -e --arg project "$compose_name" '.ref.kind == "compose" and .ref.name == $project and .app_key == "db" and .docker_name == $project' <<< "$detail" >/dev/null; then
  pass "Compose detail preserves the canonical project ref"
else
  fail "Compose detail preserves the canonical project ref" "$detail"
fi

finish
