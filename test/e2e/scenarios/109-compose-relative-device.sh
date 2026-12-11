#!/bin/bash
# A Compose volume with a relative bind device (o: bind, device: ./data) resolves inside the server's Compose directory,
# which every deploy replaces. The plan refuses it with the admin token too, the deploy creates no volume or container,
# and switching to a plain named volume deploys cleanly.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
project="$PROJECT-$ENVN-db"
volume="${project}_data"
refusal="volume data binds a path inside the server's Compose directory; use a named volume or a path outside it"

refuse_existing_volume "$volume" || exit 1
pass "the fixture starts without the scenario's volume"

write_manifest <<YML
project: $PROJECT
network: $NETWORK
apps:
  db:
    kind: compose
    file: compose.yml
YML
write_compose() {
  cat > "$MAN/compose.yml" <<YML
services:
  db:
    image: $REG/e2e/web@$WEB_V1_DIGEST
    entrypoint: ["sleep", "3600"]
    volumes: ["data:/data"]
volumes:
YML
  if [ "$1" = relative ]; then
    cat >> "$MAN/compose.yml" <<'YML'
  data:
    driver: local
    driver_opts:
      type: none
      o: bind
      device: ./data
YML
  else
    cat >> "$MAN/compose.yml" <<'YML'
  data: {}
YML
  fi
}

write_compose relative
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

write_compose named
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
finish
