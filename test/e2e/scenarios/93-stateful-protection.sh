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

# manifest STATEFUL_LINE [DB_DEFINITION]: writes the manifest; db's stateful line is STATEFUL_LINE, or nothing when it
# is empty. DB_DEFINITION replaces db's kind and file lines when given.
manifest() {
  local definition=${2:-"    kind: compose
    file: db.yml"}
  write_manifest <<YML
project: $PROJECT
network: $NETWORK
apps:
  db:
$definition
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

# db_file MODE [SIDECAR [VOLUME]]: writes db.yml with MODE in db's environment. SIDECAR is nosidecar to leave sidecar
# out, a number to give it that scale, or empty for neither. VOLUME, when given, names the top-level volume data. When
# db_pull is set, db's service has that pull_policy.
db_pull=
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
    [ -z "$db_pull" ] || printf '    pull_policy: %s\n' "$db_pull"
    case "${2:-}" in
      nosidecar) ;;
      '') printf '  sidecar:\n    image: %s\n    entrypoint: %s\n' "$tag" "$keep" ;;
      *) printf '  sidecar:\n    image: %s\n    entrypoint: %s\n    scale: %s\n' "$tag" "$keep" "$2" ;;
    esac
    if [ -n "${3:-}" ]; then
      printf 'volumes:\n  data:\n    name: %s\n' "$3"
    else
      printf 'volumes:\n  data: {}\n'
    fi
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

# blocked NAME NEEDLE [ARGS]: a dry run of db, an ordinary preview, exits 0 and lists the blocker NEEDLE; the deploy
# exits non-zero and names it.
blocked() {
  local name=$1 needle=$2 out code
  shift 2
  out=$(adm deploy db --manifest-dir "$MAN" --dry-run "$@" 2>&1); code=$?
  expect_code "dry run $name exits 0" 0 "$code" "$out"
  expect_contains "dry run $name names the blocker" "$out" "$needle"
  refused "deploy $name" "$needle" adm deploy db --manifest-dir "$MAN" "$@"
}

# json_true NAME JSON FILTER: FILTER, a jq expression, is true of JSON.
json_true() {
  if jq -e "$3" >/dev/null 2>&1 <<<"$2"; then pass "$1"; else fail "$1" "jq '$3' is not true"; detail_block "$2"; fi
}

drop='must stay a stateful Compose app'

# 1. Deploy the three apps and write both markers in db.
manifest '    stateful: true'
db_file one
refuse_existing_volume "$PROJECT-$ENVN-db_data" || exit 1
refuse_existing_volume "$PROJECT-$ENVN-vf_vfdata" || exit 1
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

# 1b. vf's reader shares main's volumes through volumes_from, so Compose labels it with the hash of the service with that
# reference resolved to main's container ID. The planner computes that hash too (#322): the unchanged file deploys again
# under the guard, and neither container is replaced.
main0=$(cid vf main)
reader0=$(cid vf reader)
if [[ $main0 =~ ^[0-9a-f]{12}$ && $reader0 =~ ^[0-9a-f]{12}$ ]]; then pass "vf runs one main and one reader"; else fail "vf runs one main and one reader" "main '$main0', reader '$reader0'"; fi
out=$(adm deploy vf --manifest-dir "$MAN" --dry-run 2>&1); code=$?
expect_code "dry run of the unchanged vf exits 0" 0 "$code" "$out"
expect_not_contains "the dry run keeps reader" "$out" "recreate reader"
out=$(adm deploy vf --manifest-dir "$MAN" 2>&1); code=$?
expect_code "unchanged deploy of vf" 0 "$code" "$out"
expect_not_contains "the unchanged deploy of vf is not refused for reader" "$out" "would recreate reader"
expect_eq "vf keeps reader's container" "$reader0" "$(cid vf reader)"
expect_eq "vf keeps main's container" "$main0" "$(cid vf main)"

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

# 5. Changing db's kind to an image app, as 46 defines web, is refused the same way.
manifest '' "    kind: image
    image: $REG/e2e/web
    roles:
      main:
        health:
          test: [\"CMD\", \"true\"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3"
commit_manifest 'db as an image app'
refused "dry run as an image app" "$drop" adm deploy db --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" --dry-run
refused "deploy as an image app" "$drop" adm deploy db --version "$WEB_V1_DIGEST" --manifest-dir "$MAN"
same_db "db keeps its container as an image app"
markers_kept "db keeps both markers as an image app"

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

# 7. The unchanged file deploys under the guard and keeps db's container.
db_file one
commit_manifest 'restore sidecar'
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
expect_code "unchanged guarded deploy" 0 "$code" "$out"
same_db "the unchanged deploy keeps db's container"

# 8. Scaling a service down is refused, and both of its containers stay.
db_file one 2
commit_manifest 'scale sidecar to 2'
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
expect_code "scale sidecar up to 2" 0 "$code" "$out"
sidecars=$(cid db sidecar | sort)
expect_eq "sidecar runs two containers" 2 "$(grep -c . <<<"$sidecars")"
for id in $sidecars; do
  out=$(d exec "$id" sh -c 'echo kept > /tmp/marker' 2>&1); code=$?
  expect_code "write a marker in sidecar $id" 0 "$code" "$out"
done
db_file one 1
commit_manifest 'scale sidecar to 1'
blocked "scaling sidecar down" "would scale sidecar down from 2 to 1 containers"
expect_eq "both sidecar containers stay" "$sidecars" "$(cid db sidecar | sort)"
for id in $sidecars; do expect_eq "sidecar $id keeps its marker" kept "$(d exec "$id" cat /tmp/marker 2>&1)"; done
db_file one 2
commit_manifest 'scale sidecar back to 2'

# 9. Renaming the volume db mounts is refused, and the renamed volume is never created.
renamed=$PROJECT-$ENVN-db-data-renamed
refuse_existing_volume "$renamed" || exit 1
db_file one 2 "$renamed"
commit_manifest 'rename the data volume'
blocked "renaming the volume" "would recreate db"
same_db "db keeps its container when the volume is renamed"
markers_kept "db keeps both markers when the volume is renamed"
# A failed inspect proves nothing; a successful listing without the exact name proves absence.
if out=$(refuse_existing_volume "$renamed" 2>&1); then
  pass "the renamed volume is never created"
else
  fail "the renamed volume is never created" "$out"
fi
db_file one 2
commit_manifest 'restore the volume name'

# 9b. A change the planner cannot see: with pull_policy: always, up pulls a newer image the registry holds under the
# same tag while the local tag still matches the container. The guarded up must not replace db's container, and the
# check after up fails the deploy with no release. The registry tag is this run's own, in this run's registry.
guard_refusal='Compose could not apply the change without replacing or removing a container of a stateful app'
out=$(d pull "$REG/e2e/web@$WEB_V2_DIGEST" 2>&1); code=$?
expect_code "pull v2 by digest for the registry leg" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
out=$(d push "$tag" 2>&1); code=$?
expect_code "push v1 under the scenario tag" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
db_pull=always
db_file one 2
commit_manifest 'pull db always'
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
expect_code "guarded deploy with pull_policy: always on v1" 0 "$code" "$out"
same_db "db keeps its container when it pulls the same image"
# The registry gets v2 under the tag; the local tag goes back to v1, so the planner still sees db as current.
out=$(d tag "$REG/e2e/web@$WEB_V2_DIGEST" "$tag" 2>&1 && d push "$tag" 2>&1 && d tag "$REG/e2e/web@$WEB_V1_DIGEST" "$tag" 2>&1); code=$?
expect_code "push v2 under the scenario tag and keep v1 locally" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
out=$(adm deploy db --manifest-dir "$MAN" --dry-run 2>&1); code=$?
expect_code "dry run before the pull exits 0" 0 "$code" "$out"
expect_not_contains "the planner does not see the registry's new image" "$out" "would recreate db"
# history lists failed operations too; the newest entry with a release id is the applied release.
latest_release() { adm history db --json 2>&1 | jq -r '[.[] | select(.id != null)][0].id'; }
release0=$(latest_release)
if [[ $release0 =~ ^[0-9]+$ ]]; then pass "read the applied release before the pull"; else fail "read the applied release before the pull" "got '$release0'"; fi
refused "deploy that pulls a newer image" "$guard_refusal" adm deploy db --manifest-dir "$MAN"
v2_id=$(d image inspect --format '{{.Id}}' "$REG/e2e/web@$WEB_V2_DIGEST" 2>&1)
expect_eq "up pulled v2 under the scenario tag" "$v2_id" "$(d image inspect --format '{{.Id}}' "$tag" 2>&1)"
same_db "db keeps its container after the pull"
markers_kept "db keeps both markers after the pull"
expect_eq "the failed deploy records no release" "$release0" "$(latest_release)"
db_pull=
db_file one 2
commit_manifest 'restore the pull policy'

# 10. A new image under the same tag recreates the control app, and is refused for db.
out=$(d pull "$REG/e2e/web@$WEB_V2_DIGEST" 2>&1); code=$?
expect_code "pull v2 by digest" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
out=$(d tag "$REG/e2e/web@$WEB_V2_DIGEST" "$tag" 2>&1); code=$?
expect_code "tag v2 for the scenario" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
one_id='^[0-9a-f]{12}$'
cache0=$(cid cache cache)
if [[ $cache0 =~ $one_id ]]; then pass "cache runs one container before the new image"; else fail "cache runs one container before the new image" "running: '$cache0'"; fi
out=$(adm deploy cache --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy cache on the new image" 0 "$code" "$out"
cache1=$(cid cache cache)
if [[ $cache1 =~ $one_id ]] && [ "$cache1" != "$cache0" ]; then pass "Compose recreates cache for the new image"; else fail "Compose recreates cache for the new image" "before '$cache0', after '$cache1'"; fi
blocked "on the new image" "would recreate db"
same_db "db keeps its container on the new image"
markers_kept "db keeps both markers on the new image"

# 11. Only an admin clears the designation, and a dry run clears nothing.
out=$(ci stateful clear db 2>&1); code=$?
expect_code "a deploy token cannot clear the designation" 1 "$code" "$out"
expect_contains "the agent refuses the deploy token's scope" "$out" "agent returned HTTP 403: forbidden"
out=$(adm stateful clear db --dry-run --json 2>&1); code=$?
expect_code "admin dry run of stateful clear" 0 "$code" "$out"
json_true "the dry run reports the designation and clears nothing" "$out" '.designated == true and .cleared == false'

# 12. --allow-recreate replaces db's container for one deploy and keeps the volume; the next change is refused again.
db_file two 2
commit_manifest 'mode two'
out=$(adm deploy db --manifest-dir "$MAN" --allow-recreate 2>&1); code=$?
expect_code "admin deploy with --allow-recreate" 0 "$code" "$out"
id1=$(cid db db)
if [ -n "$id1" ] && [ "$id1" != "$id0" ]; then pass "--allow-recreate replaces db's container"; else fail "--allow-recreate replaces db's container" "before '$id0', after '$id1'"; fi
expect_eq "the volume marker survives the recreate" kept "$(d exec "$id1" cat /data/marker 2>&1)"
db_file three 2
commit_manifest 'mode three'
refused "deploy without --allow-recreate after one with it" "would recreate db" adm deploy db --manifest-dir "$MAN"
expect_eq "db keeps its new container" "$id1" "$(cid db db)"

# 13. After the clear, which is audited, a deploy may drop stateful.
out=$(adm stateful clear db --json 2>&1); code=$?
expect_code "admin stateful clear" 0 "$code" "$out"
json_true "the clear removes the designation" "$out" '.cleared == true'
out=$(adm audit --json 2>&1); code=$?
expect_code "read the audit log" 0 "$code" "$out"
json_true "the audit log records the clear" "$out" 'any(.[]; .action == "stateful_clear:db" and .outcome == "succeeded")'
manifest ''
commit_manifest 'drop stateful after the clear'
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy without stateful after the clear" 0 "$code" "$out"
finish
