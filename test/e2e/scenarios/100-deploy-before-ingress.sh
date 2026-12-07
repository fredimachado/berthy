#!/bin/bash
# A deploy before managed ingress runs with a warning. The first ingress apply publishes its hostnames.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

nonce=$(openssl rand -hex 6)
owner="$FIXTURE_ID.$nonce"
app="edge-$nonce"
service="$PROJECT-$ENVN-$app-main"
hostname="$app.example.com"
account="acct-$nonce"
connector="$PROJECT-$ENVN-ingress-connector"
repo="$REG/$PROJECT-$ENVN-ingress-$nonce/cloudflared"
tag="$repo:fake"
work=$(mktemp -d "$RUN/ingress.XXXXXX")
token_file="$work/token"
cf_pid="$RUN/fakecloudflare.pid"
cf_log="$LOG/fakecloudflare.log"
agent_changed=
fake_started=
image_imported=
token_set=
deploy_attempted=
apply_attempted=
warning='role main: hostnames not published: managed ingress is not applied; run ingress apply'

die() { fail "$1" "${2:-}"; finish; }
fake_state() { curl_local -f "http://$addr/_fake/state"; }

manifest() {
  printf 'project: %s\n' "$PROJECT"
  if [ "$1" = 1 ]; then
    cat <<YML
ingress:
  cloudflare:
    account_id: $account
    api_token_secret: CF_API_TOKEN
    image: $pinned
YML
  fi
  cat <<YML
apps:
  $app:
    kind: image
    image: $REG/e2e/web
    roles:
      main:
        port: 80
        health: {test: ["CMD", "true"], interval: 2s, timeout: 2s, start_period: 1s, retries: 3}
YML
  if [ "$1" = 1 ]; then
    printf '        hostnames: [%s]\n' "$hostname"
  fi
}

cleanup_fail() {
  printf '  FAIL cleanup: %s\n' "$1"
  if [ -n "${2:-}" ]; then detail_block "$2"; fi
  code=1
}

connector_tasks_gone() {
  local inventory
  inventory=$(container_image_inventory) &&
    jq -e --arg image "$1" 'all(.[]; .ImageID != $image)' <<<"$inventory" >/dev/null
}

cleanup() {
  local code=$? out image
  if [ -n "$apply_attempted" ]; then
    if out=$(adm ingress status --json 2>&1) &&
       jq -e '(.configured | type == "boolean") and (.routes | type == "array")' <<<"$out" >/dev/null; then
      if jq -e '.configured or (.routes | length > 0)' <<<"$out" >/dev/null; then
        if ! manifest 0 | write_manifest; then
          cleanup_fail 'write the manifest without ingress'
        elif ! out=$(adm ingress apply --manifest-dir "$MAN" 2>&1); then
          cleanup_fail 'remove managed ingress' "$out"
        fi
      fi
    else
      cleanup_fail 'read ingress status' "$out"
    fi
    if ! out=$(fake_state) ||
       ! jq -e --arg host "$hostname" '.records["example.com"] |
         type == "array" and all(.[]; .type != "CNAME" or .name != $host)' <<<"$out" >/dev/null; then
      cleanup_fail 'confirm the hostname CNAME is gone'
    fi
    if ! refuse_existing_fixture_name service "$connector"; then
      cleanup_fail 'confirm the connector service is gone'
    fi
  fi
  if [ -n "$deploy_attempted" ]; then
    if ! out=$(adm remove "$app" 2>&1); then
      if [[ "$out" != *'app is not deployed'* ]]; then
        cleanup_fail 'remove the app' "$out"
      fi
    fi
    if refuse_existing_fixture_name service "$service"; then
      pass 'cleanup confirms the app service is gone'
    else
      cleanup_fail 'confirm the app service is gone'
    fi
  fi
  if [ -n "$token_set" ]; then
    if out=$(adm secret rm CF_API_TOKEN 2>&1); then
      pass 'cleanup removes CF_API_TOKEN'
    else
      cleanup_fail 'remove CF_API_TOKEN' "$out"
    fi
  fi
  if [ -n "$fake_started" ]; then
    stop_proc "$cf_pid" "$CF_BIN" || cleanup_fail 'stop fake Cloudflare'
  fi
  if [ -n "$agent_changed" ]; then
    if ! stop_agent || ! write_agent_config || ! start_agent; then
      cleanup_fail 'restore the agent config and restart'
    fi
  fi
  if [ -n "$image_imported" ]; then
    if out=$(d image inspect "$tag") &&
       image=$(jq -er --arg owner "$owner" '.[0] | select(.Config.Labels["kedgr.e2e.ingress"] == $owner) | .Id' <<<"$out"); then
      # Swarm can report the service gone while its task container still holds the image.
      if wait_for 'connector task containers removed' connector_tasks_gone "$image"; then
        d image rm "$tag" >/dev/null || cleanup_fail 'remove the connector image tag'
      else
        cleanup_fail 'wait for connector task containers to be removed'
      fi
    else
      cleanup_fail 'confirm ownership of the connector image tag'
    fi
  fi
  rm -f "$token_file" "$work/connector.tar" "$work/stage/usr/local/bin/cloudflared" || cleanup_fail 'delete fixture files'
  if [ -d "$work/stage" ]; then
    rmdir "$work/stage/usr/local/bin" "$work/stage/usr/local" "$work/stage/usr" "$work/stage" ||
      cleanup_fail 'remove the image staging directories'
  fi
  rmdir "$work" || cleanup_fail 'remove the fixture directory'
  exit "$code"
}
trap cleanup EXIT

# 0. Give this run its own connector image and loopback Cloudflare API.
refuse_existing_fixture_name service "$service" || die 'reserve the app service name'
refuse_existing_fixture_name service "$connector" || die 'reserve the connector service name'
images=$(d images --format '{{.Repository}}:{{.Tag}}') || die 'list existing images'
if grep -Fxq -- "$tag" <<<"$images"; then die 'reserve the connector image tag' "$tag already exists"; fi
secrets=$(adm secret list --json) || die 'list existing secrets'
jq -e 'type == "array" and all(.[]; (.name | type == "string") and .name != "CF_API_TOKEN" and .name != "TUNNEL_TOKEN")' \
  <<<"$secrets" >/dev/null || die 'reserve the Cloudflare and tunnel secret names'

mkdir -p "$work/stage/usr/local/bin"
install -m 755 "$CFD_BIN" "$work/stage/usr/local/bin/cloudflared"
tar -C "$work/stage" -cf "$work/connector.tar" usr/local/bin/cloudflared
d import --change 'ENTRYPOINT ["cloudflared"]' \
  --change 'ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin' \
  --change "LABEL kedgr.e2e.ingress=$owner" "$work/connector.tar" "$tag" >/dev/null
image_imported=1
d push "$tag" >"$LOG/ingress-connector-push.log"
pinned=$(d image inspect "$tag" | jq -er --arg prefix "$repo@sha256:" \
  '.[0].RepoDigests | map(select(startswith($prefix))) | select(length == 1) | .[0]')

(umask 077; openssl rand -hex 32 >"$token_file")
spawn "$cf_pid" "$cf_log" "$CF_BIN" -listen 127.0.0.1:0 -account "$account" -token-file "$token_file" -zones example.com
fake_started=1
serving='^fakecloudflare serving (127\.0\.0\.1:[1-9][0-9]*)$'
wait_for 'fake Cloudflare serving line' grep -Eq "$serving" "$cf_log" || die 'start fake Cloudflare'
addr=$(sed -En "s/$serving/\1/p" "$cf_log")
agent_changed=1
stop_agent
jq --arg url "http://$addr/client/v4" '.cloudflare_api_url = $url' "$RUN/agent.json" >"$RUN/agent.json.new"
chmod 600 "$RUN/agent.json.new"
mv -f "$RUN/agent.json.new" "$RUN/agent.json"
start_agent || die 'restart the agent with fake Cloudflare'
manifest 1 | write_manifest
out=$(adm secret set CF_API_TOKEN --manifest-dir "$MAN" <"$token_file" 2>&1) || die 'store the fake Cloudflare token' "$out"
token_set=1

# 1. Deploy before ingress apply and check the running release.
deploy_attempted=1
deploy_code=0
out=$(adm deploy "$app" --version v1 --manifest-dir "$MAN" 2>&1) || deploy_code=$?
expect_code 'deploy before ingress apply exits 0' 0 "$deploy_code" "$out"
if [ "$deploy_code" -ne 0 ]; then finish; fi
expect_contains 'deploy warns that the hostname was held' "$out" "$warning"
expect_contains 'deploy succeeds' "$out" 'state: succeeded'
spec=$(service_spec "$service") || die 'inspect the deployed service'
expect_eq 'service runs the pinned v1 image' "$REG/e2e/web@$WEB_V1_DIGEST" "$(jq -r '.TaskTemplate.ContainerSpec.Image' <<<"$spec")"

# 2. The JSON result carries the same warning exactly once.
out=$(adm deploy "$app" --version v1 --manifest-dir "$MAN" --json) || die 'JSON deploy exits 0'
jq -e --arg step "$warning" '[.checks[] | select(.check == "ingress")] ==
  [{role:"main", check:"ingress", status:"warn", step:$step}]' <<<"$out" >/dev/null ||
  die 'JSON deploy records exactly one ingress warning' "$out"
pass 'JSON deploy records exactly one ingress warning'

# 3. Neither Cloudflare nor the agent has published ingress.
state=$(fake_state) || die 'read fake Cloudflare state before apply'
jq -e '.tunnels == [] and .config_puts == 0 and .record_writes == 0' <<<"$state" >/dev/null ||
  die 'deploy leaves the tunnel, config and DNS untouched' "$state"
status=$(adm ingress status --json) || die 'read ingress status before apply'
jq -e '.configured == false' <<<"$status" >/dev/null || die 'ingress is unconfigured' "$status"
pass 'deploy publishes nothing'

# 4. The preview carries the warning without blocking deployment.
out=$(adm deploy "$app" --version v1 --dry-run --manifest-dir "$MAN" 2>&1) || die 'dry run exits 0' "$out"
expect_contains 'dry run shows the held hostname note' "$out" "$warning"
expect_not_contains 'dry run shows no blockers' "$out" 'blockers'

# 5. Apply publishes the hostname from the recorded release.
apply_attempted=1
out=$(adm ingress apply --manifest-dir "$MAN" 2>&1) || die 'ingress apply exits 0' "$out"
state=$(fake_state) || die 'read fake Cloudflare state after apply'
jq -e --arg host "$hostname" --arg target "http://$service:80" '
  (.tunnels | length == 1) and
  any(.configs[.tunnels[0].id].ingress[]; .hostname == $host and .service == $target) and
  ([.records["example.com"][] | select(.type == "CNAME" and .name == $host and .proxied == true)] | length == 1)' \
  <<<"$state" >/dev/null || die 'first apply creates the tunnel rule and proxied CNAME' "$state"
status=$(adm ingress status --json) || die 'read ingress status after apply'
jq -e --arg host "$hostname" 'any(.routes[]; .hostname == $host and .dns == "managed")' <<<"$status" >/dev/null ||
  die 'ingress status lists the hostname with managed DNS' "$status"
pass 'first apply publishes the deployed hostname'

finish
