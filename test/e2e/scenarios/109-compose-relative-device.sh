#!/bin/bash
# A Compose volume with a relative bind device (o: bind, device: ./data) resolves inside the server's Compose directory,
# which every deploy replaces. The plan refuses it with the admin token too, the deploy creates no volume or container,
# and switching to a plain named volume deploys cleanly. An existing project volume bound inside the Compose directory
# also refuses a deploy that switches the Compose file to a new named volume, keeping data under the old device intact.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
project="$PROJECT-$ENVN-db"
volume="${project}_data"
refusal="volume data binds a path inside the server's Compose directory; use a named volume or a path outside it"

legacy_project="$PROJECT-$ENVN-legacy"
legacy_volume="${legacy_project}_data"
legacy_volume_v2="${legacy_project}_data_v2"
legacy_dir="$RUN/state/compose/$legacy_project"
legacy_refusal="volume $legacy_volume binds a path inside the server's Compose directory, which the next deploy replaces; move its data out of that directory and remove the volume first"

refuse_existing_volume "$volume" || exit 1
refuse_existing_volume "$legacy_volume" || exit 1
refuse_existing_volume "$legacy_volume_v2" || exit 1
pass "the fixture starts without the scenario's volumes"

write_manifest <<YML
project: $PROJECT
network: $NETWORK
apps:
  db:
    kind: compose
    file: compose.yml
  legacy:
    kind: compose
    file: compose-legacy.yml
YML
write_compose() {
  local file=$1 mode=$2 vol=${3:-data}
  cat > "$file" <<YML
services:
  db:
    image: $REG/e2e/web@$WEB_V1_DIGEST
    entrypoint: ["sleep", "3600"]
    volumes: ["$vol:/data"]
volumes:
YML
  if [ "$mode" = relative ]; then
    cat >> "$file" <<'YML'
  data:
    driver: local
    driver_opts:
      type: none
      o: bind
      device: ./data
YML
  else
    cat >> "$file" <<YML
  $vol: {}
YML
  fi
}

write_compose "$MAN/compose.yml" relative
write_compose "$MAN/compose-legacy.yml" named data_v2

out=$(adm deploy db --manifest-dir "$MAN" --dry-run 2>&1); code=$?
expect_code "dry run with relative bind device exits 0" 0 "$code" "$out"
expect_contains "dry run prints the volume device blocker" "$out" "$refusal"

out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
if [ "$code" -ne 0 ]; then pass "deploy with relative bind device exits non-zero"; else fail "deploy with relative bind device exits non-zero" "exit 0"; detail_block "$out"; fi
expect_contains "deploy prints the volume device refusal" "$out" "$refusal"

vols=$(d volume ls --format '{{.Name}}' 2>&1); code=$?
expect_code "list Docker volumes after refused deploy" 0 "$code" "$vols"
if printf '%s\n' "$vols" | grep -Fxq -- "$volume"; then
  fail "refused deploy created no named volume" "found $volume"
else
  pass "refused deploy created no named volume"
fi
proj_vols=$(d volume ls -q --filter "label=com.docker.compose.project=$project" 2>&1); code=$?
expect_code "list project volumes after refused deploy" 0 "$code" "$proj_vols"
expect_eq "refused deploy created no project volume" "" "$proj_vols"
proj_ctrs=$(d ps -aq --filter "label=com.docker.compose.project=$project" 2>&1); code=$?
expect_code "list project containers after refused deploy" 0 "$code" "$proj_ctrs"
expect_eq "refused deploy created no project container" "" "$proj_ctrs"

write_compose "$MAN/compose.yml" named
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
expect_code "switching to a named volume deploys cleanly" 0 "$code" "$out"
vols=$(d volume ls --format '{{.Name}}' 2>&1); code=$?
expect_code "list Docker volumes after named deploy" 0 "$code" "$vols"
if printf '%s\n' "$vols" | grep -Fxq -- "$volume"; then
  pass "named deploy created the volume"
else
  fail "named deploy created the volume" "missing $volume"
fi
running=$(d ps --filter status=running --filter "label=com.docker.compose.project=$project" --format '{{.Label "com.docker.compose.service"}}' 2>&1); code=$?
expect_code "list running project containers after named deploy" 0 "$code" "$running"
expect_eq "named deploy started the db container" "db" "$running"

# Legacy volume created the way a pre-fix release would have: a Docker local bind volume whose device sits inside the
# project's Compose directory and carries com.docker.compose.project=<legacy_project>. Recording the Compose project
# in the fixture ledger first refuses any pre-existing resources and guarantees purge_fixture removes this volume too.
record_deploy "$PROJECT" "$ENVN" legacy --manifest-dir "$MAN" || exit 1
mkdir -p "$legacy_dir/data" || exit 1
printf '%s\n' "keep-me" > "$legacy_dir/data/marker.txt" || exit 1
out=$(d volume create \
  --driver local \
  --opt type=none \
  --opt o=bind \
  --opt "device=$legacy_dir/data" \
  --label "com.docker.compose.project=$legacy_project" \
  --label "com.docker.compose.volume=data" \
  "$legacy_volume" 2>&1); code=$?
expect_code "create legacy project volume bound inside Compose directory" 0 "$code" "$out"

out=$(adm deploy legacy --manifest-dir "$MAN" --dry-run 2>&1); code=$?
expect_code "dry run switching away from legacy bind volume exits 0" 0 "$code" "$out"
expect_contains "dry run prints the existing-volume blocker" "$out" "$legacy_refusal"

out=$(adm deploy legacy --manifest-dir "$MAN" 2>&1); code=$?
if [ "$code" -ne 0 ]; then pass "deploy switching away from legacy bind volume exits non-zero"; else fail "deploy switching away from legacy bind volume exits non-zero" "exit 0"; detail_block "$out"; fi
expect_contains "deploy prints the existing-volume refusal" "$out" "$legacy_refusal"

if [ -f "$legacy_dir/data/marker.txt" ]; then
  expect_eq "marker file inside legacy Compose directory survives" "keep-me" "$(cat "$legacy_dir/data/marker.txt")"
else
  fail "marker file inside legacy Compose directory survives" "missing $legacy_dir/data/marker.txt"
fi
legacy_ctrs=$(d ps -aq --filter "label=com.docker.compose.project=$legacy_project" 2>&1); code=$?
expect_code "list legacy project containers after refused deploy" 0 "$code" "$legacy_ctrs"
expect_eq "refused legacy deploy created no container" "" "$legacy_ctrs"
vols=$(d volume ls --format '{{.Name}}' 2>&1); code=$?
expect_code "list Docker volumes after refused legacy deploy" 0 "$code" "$vols"
if printf '%s\n' "$vols" | grep -Fxq -- "$legacy_volume_v2"; then
  fail "refused legacy deploy created no new volume" "found $legacy_volume_v2"
else
  pass "refused legacy deploy created no new volume"
fi
finish
