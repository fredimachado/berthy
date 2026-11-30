#!/bin/bash
# Upgrade an agent installed by the real v0.8.0 release.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
umask 077

. "$REPO/test/e2e/setup-v080-fixture.sh"
private=$(mktemp -d /dev/shm/berthy-v080-config.XXXXXXXX)
build_dir=$(mktemp -d "$RUN/v080-config-build.XXXXXXXX")
old="$build_dir/berthy-v080"
candidate="$build_dir/berthy-v090"
build_v080 "$old"
stamped "$candidate" v0.9.0 "$SRC"
start_setup_fixture

project=$PROJECT
cfg="$private/config.json"
manifest="$private/manifest"
base_manifest > "$manifest/berthy.yml"
cat >> "$manifest/berthy.yml" <<'YML'
    env:
      secret:
        - DATABASE_URL: WEB_DB
YML
agent_version() {
  cli "$1" agent-info --json 2> "$private/agent-info.stderr" | jq -e --arg v "$2" --arg p "$PROJECT" --arg e "$ENVN" \
    '.version == $v and .project == $p and .environment == $e'
}
deploy_web() {
  cli "$1" deploy web --version "$2" --manifest-dir "$manifest" > "$private/deploy.log" 2>&1
}
hosted_history() { cli "$1" history web --json 2> "$private/history.stderr"; }

label="v0.8.0 installs without cluster configuration"
install_setup_pair "$old" "$private/install.json"
check agent_version "$old" v0.8.0
agent_config=/etc/berthy/agent.json
inside cat "$agent_config" > "$private/original.json"
check jq -e 'has("environments") and (has("cluster") | not)' "$private/original.json"
pass "$label"

label="the candidate checks the v0.8.0 agent"
"$candidate" context list --check --config "$cfg" --json > "$private/context-check.json" 2> "$private/context-check.stderr" || die "context check failed"
check jq -e --arg p "$PROJECT" --arg e "$ENVN" 'length == 1 and .[0].project == $p and .[0].environment == $e and .[0].check == "answers"' "$private/context-check.json"
pass "$label"

label="the picker falls back for the v0.8.0 agent"
picker_cfg=$private/picker.json
unset BERTHY_PICKER_UNUSED_TOKEN
jq --arg p "$PROJECT" --arg e "$ENVN" --arg other "$PROJECT-two" \
  '.projects[$other].environments[$e] = (.projects[$p].environments[$e] | .token_env = "BERTHY_PICKER_UNUSED_TOKEN")' "$cfg" > "$picker_cfg"
token_env=$(jq -er --arg p "$PROJECT" --arg e "$ENVN" '.projects[$p].environments[$e].token_env' "$cfg")
cat > "$private/picker-script.json" <<JSON
[
  {"wait_text": "Hosted listing unavailable; showing configured contexts.", "timeout": "20s"},
  {"keys": ["enter"]},
  {"wait_gone": "Choose a context", "timeout": "20s"},
  {"wait_text": "$PROJECT/$ENVN", "timeout": "20s"},
  {"snapshot": "dashboard"},
  {"keys": ["q"]}
]
JSON
"$TUI_BIN" --command "$candidate ui --config $picker_cfg" --env BERTHY_ENV= --size 200x40 \
  --script "$private/picker-script.json" --out "$private/picker-output" --timeout 60s --redact-env "$token_env" \
  > "$private/picker-driver.log" 2>&1 || die "picker did not open the configured dashboard"
check grep -F "$PROJECT/$ENVN" "$private"/picker-output/*dashboard*.txt
pass "$label"

label="v0.8.0 stores a hosted secret and deploys v1"
fixture_value=postgres://before-the-upgrade
printf '%s' "$fixture_value" | cli "$old" secret set WEB_DB > "$private/secret.log" 2>&1 || die "secret set failed"
check deploy_web "$old" v1
hosted_history "$old" > "$private/history-before.json" || die "history read failed"
release=$(jq -cer --arg digest "$WEB_V1_DIGEST" \
  'first(.[] | select(.app == "web" and .id > 0 and (.digest | endswith($digest))) | {id, digest})' "$private/history-before.json") ||
  die "v1 release missing from history"
pass "$label"

label="setup previews the missing cluster section without writing it"
require_setup_pair "$candidate" "$private/preview.json" --dry-run
check jq -e '.ok and any(.steps[]; .step == "config" and .status == "would_change")' "$private/preview.json"
inside cat "$agent_config" | cmp -s "$private/original.json" - || die "preview changed the live config"
check inside test ! -e "$agent_config.new"
pass "$label"

label="setup stages the cluster paths and starts v0.9.0"
require_setup_pair "$candidate" "$private/upgrade.json"
check jq -e '.ok and any(.steps[]; .step == "config" and .status == "changed")' "$private/upgrade.json"
check test "$(curl_local -o /dev/null -w '%{http_code}' "http://$ip:7710/healthz")" = 200
check agent_version "$candidate" v0.9.0
inside cat "$agent_config.prev" | cmp -s "$private/original.json" - || die "previous config differs from the v0.8.0 bytes"
cluster=/var/lib/berthy/cluster
inside cat "$agent_config" | jq -e --arg d "$cluster" \
  '.cluster.state_dir == ($d + "/state") and .cluster.key_file == ($d + "/key")' >/dev/null || die "wrong cluster paths"
check test "$(inside stat -c %s "$cluster/key")" -eq 32
check inside test -s "$cluster/state/state.db"
pass "$label"

label="the original token, release and secret work after the upgrade"
hosted_history "$candidate" | jq -e --argjson r "$release" \
  'any(.[]; .app == "web" and .id == $r.id and .digest == $r.digest)' >/dev/null || die "v1 release was lost"
check deploy_web "$candidate" v2
inside docker service inspect "$PROJECT-$ENVN-web-main" |
  jq -e --arg digest "$WEB_V2_DIGEST" --arg env "DATABASE_URL=$fixture_value" \
    '.[0].Spec.TaskTemplate.ContainerSpec | (.Image | endswith($digest)) and (.Env | index($env) != null)' >/dev/null ||
  die "service spec did not contain the v2 digest and stored secret"
pass "$label"

label="repeating setup keeps the migrated config"
require_setup_pair "$candidate" "$private/repeat.json"
check jq -e '.ok and any(.steps[]; .step == "config" and .status == "ok")' "$private/repeat.json"
pass "$label"
finish
