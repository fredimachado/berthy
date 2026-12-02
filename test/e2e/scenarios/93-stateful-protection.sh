#!/bin/bash
# A stateful Compose app keeps its protection when an edit drops stateful, and Compose never replaces its container.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

tag=$REG/e2e/web:stateful-$PROJECT-$ENVN
keep='["sleep", "3600"]'

# The tag must be absent before this run makes it: a successful listing filtered to exactly that reference, with no output,
# proves that, and only a tag this run made is removed on exit.
if ! images=$(d image ls --filter "reference=$tag" --format '{{.Repository}}:{{.Tag}}' 2>&1); then
  fail "list images before tagging" "$images"
  finish
fi
if [ -n "$images" ]; then
  fail "the fixture starts without the scenario's image tag" "$images"
  finish
fi
out=$(d pull "$REG/e2e/web@$WEB_V1_DIGEST" 2>&1); code=$?
expect_code "pull v1 by digest" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
out=$(d tag "$REG/e2e/web@$WEB_V1_DIGEST" "$tag" 2>&1); code=$?
[ "$code" -ne 0 ] || trap 'd rmi "$tag" >/dev/null 2>&1' EXIT
expect_code "tag v1 for the scenario" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish

# manifest STATEFUL_LINE: writes the manifest; db's stateful line is STATEFUL_LINE, or nothing when it is empty.
manifest() {
  write_manifest <<YML
project: $PROJECT
network: $NETWORK
apps:
  db:
    kind: compose
    file: db.yml
$1
  cache:
    kind: compose
    file: cache.yml
  vf:
    kind: compose
    file: vf.yml
    stateful: true
YML
}

# db_file MODE [nosidecar]: writes db.yml with MODE in db's environment, and without sidecar when asked.
db_file() {
  {
    cat <<YML
services:
  db:
    image: $tag
    entrypoint: $keep
    volumes: ["data:/data"]
    environment:
      MODE: $1
YML
    if [ "${2:-}" != nosidecar ]; then
      cat <<YML
  sidecar:
    image: $tag
    entrypoint: $keep
YML
    fi
    cat <<YML
volumes:
  data: {}
YML
  } > "$MAN/db.yml"
}

# commit_manifest MESSAGE: commits the manifest directory, as a checkout a deploy runs from.
commit_manifest() { git -C "$MAN" add -A && git -C "$MAN" commit -qm "$1"; }

# cid APP SERVICE: the IDs of the containers of SERVICE in APP's Compose project.
cid() { d ps -q --filter "label=com.docker.compose.project=$PROJECT-$ENVN-$1" --filter "label=com.docker.compose.service=$2"; }

# markers_kept NAME: both markers of db read kept: the one in the volume and the one in the writable layer.
markers_kept() {
  local id data layer
  id=$(cid db db)
  data=$(d exec "$id" cat /data/marker 2>&1)
  layer=$(d exec "$id" cat /tmp/marker 2>&1)
  if [ "$data" = kept ] && [ "$layer" = kept ]; then
    pass "$1"
  else
    fail "$1" "volume marker '$data', layer marker '$layer'"
  fi
}

# refused NAME NEEDLE COMMAND [ARGS]: COMMAND exits non-zero and its output contains NEEDLE.
refused() {
  local name=$1 needle=$2 out code
  shift 2
  out=$("$@" 2>&1); code=$?
  if [ "$code" -ne 0 ]; then pass "$name exits non-zero"; else fail "$name exits non-zero" "exit 0"; detail_block "$out"; fi
  expect_contains "$name names the refusal" "$out" "$needle"
}

# same_db NAME: db's container is still the one step 1 recorded.
same_db() { expect_eq "$1" "$id0" "$(cid db db)"; }

drop='must stay a stateful Compose app'

# 1. Deploy the three apps and write both markers in db.
manifest '    stateful: true'
db_file one
cat > "$MAN/cache.yml" <<YML
services:
  cache:
    image: $tag
    entrypoint: $keep
YML
cat > "$MAN/vf.yml" <<YML
services:
  main:
    image: $tag
    entrypoint: $keep
    volumes: ["vfdata:/data"]
  reader:
    image: $tag
    entrypoint: $keep
    volumes_from: [main]
volumes:
  vfdata: {}
YML
git -C "$MAN" init -q
git -C "$MAN" config user.name e2e
git -C "$MAN" config user.email e2e@example.com
commit_manifest manifest
for app in db cache vf; do
  out=$(adm deploy "$app" --manifest-dir "$MAN" 2>&1); code=$?
  expect_code "deploy $app" 0 "$code" "$out"
done
out=$(adm exec db --service db -- sh -c 'echo kept > /data/marker' 2>&1); code=$?
expect_code "write the volume marker" 0 "$code" "$out"
id0=$(cid db db)
out=$(d exec "$id0" sh -c 'echo kept > /tmp/marker' 2>&1); code=$?
expect_code "write the writable-layer marker" 0 "$code" "$out"
[ "$E2E_FAILS" -eq 0 ] || finish
echo "  db container before the edits: $id0"

# 2. The designation outlives an agent restart.
stop_agent
if start_agent; then pass "the agent restarts"; else fail "the agent restarts" "see $LOG/agent.log"; finish; fi

# 3. Dropping stateful while changing the service is refused everywhere, even with --allow-recreate.
manifest ''
db_file two
commit_manifest 'drop stateful'
refused "dry run without stateful" "$drop" adm deploy db --manifest-dir "$MAN" --dry-run
refused "deploy without stateful" "$drop" adm deploy db --manifest-dir "$MAN"
echo "  db container after the deploy without stateful: $(cid db db)"
refused "bare dry run without stateful" "$drop" adm deploy --manifest-dir "$MAN" --dry-run
refused "bare deploy without stateful" "$drop" adm deploy --manifest-dir "$MAN"
refused "admin --allow-recreate without stateful" "$drop" adm deploy db --manifest-dir "$MAN" --allow-recreate
same_db "db keeps its container without stateful"
markers_kept "db keeps both markers without stateful"

# 4. An explicit stateful: false is refused the same way.
manifest '    stateful: false'
commit_manifest 'stateful false'
refused "dry run with stateful: false" "$drop" adm deploy db --manifest-dir "$MAN" --dry-run
refused "deploy with stateful: false" "$drop" adm deploy db --manifest-dir "$MAN"
same_db "db keeps its container with stateful: false"

# 6. Removing a service from a stateful app is refused, and the service's container stays.
manifest '    stateful: true'
db_file one nosidecar
commit_manifest 'remove sidecar'
# An ordinary preview with blockers exits 0; it lists them.
out=$(adm deploy db --manifest-dir "$MAN" --dry-run 2>&1); code=$?
expect_code "dry run removing sidecar exits 0" 0 "$code" "$out"
expect_contains "dry run removing sidecar names the blocker" "$out" "would remove sidecar"
refused "deploy removing sidecar" "would remove sidecar" adm deploy db --manifest-dir "$MAN"
if [ -n "$(cid db sidecar)" ]; then pass "the sidecar container still exists"; else fail "the sidecar container still exists" "no container"; fi
finish
