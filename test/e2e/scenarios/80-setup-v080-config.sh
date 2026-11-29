#!/bin/bash
# Upgrade an agent installed by the real v0.8.0 release.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
umask 077

private=$(mktemp -d /dev/shm/berthy-v080-config.XXXXXXXX)
build_dir=
started=0
cleanup() {
  if [ -S "$private/registry-ssh" ]; then
    ssh -S "$private/registry-ssh" -O exit "$server" >/dev/null 2>&1 || true
  fi
  if [ "$started" -eq 1 ]; then
    bash "$fixture" rm "$server" >/dev/null 2>&1 || echo "could not remove the SSH fixture" >&2
  fi
  rm -rf -- "$private"
  if [ -n "$build_dir" ]; then rm -rf -- "$build_dir"; fi
}
trap cleanup EXIT
build_dir=$(mktemp -d "$RUN/v080-config-build.XXXXXXXX")
old="$build_dir/berthy-v080"
candidate="$build_dir/berthy-v090"
mkdir "$build_dir/old-src"
git -c safe.directory="$REPO" -C "$REPO" archive v0.8.0 | tar -x -C "$build_dir/old-src"
find "$build_dir/old-src" -type f \( -name '*.go' -o -name go.mod -o -name go.sum \) -exec sed -i 's/\r$//' {} +
stamped "$old" v0.8.0 "$build_dir/old-src"
stamped "$candidate" v0.9.0 "$SRC"

export FS_HOME="$private/home" FS_DOCKER_HOST="unix://$SOCK" DOCKER_CONFIG="$E2E_ROOT/docker-config"
export HOME="$FS_HOME" BERTHY_TOKEN_STORE=none
export PATH="$FS_HOME/bin:/usr/bin:/bin"
fixture="$REPO/test/fakeserver/fakeserver.sh"
scope=$(printf '%s' "$PROJECT/$ENVN" | sha256sum | cut -c1-8)
nonce=$(printf '%s' "$private" | sha256sum | cut -c1-16)
server="u${scope}-${nonce}"
export FS_OWNER="$nonce"
mkdir -p "$FS_HOME/bin" "$private/manifest"
ln -s "$DOCKER_BIN" "$FS_HOME/bin/docker"
die() { fail "$label" "$1"; finish; exit 1; }
check() { "$@" >/dev/null || die "fixture assertion failed"; }
inside() { bash "$fixture" exec "$server" "$@"; }

label="SSH fixture names are unused"
existing=$(d ps -aq --no-trunc --filter "name=^/${server}\$")
check test -z "$existing"
volumes=$(d volume ls -q)
for volume in "$server-docker" "$server-containerd"; do
  if grep -Fxq -- "$volume" <<< "$volumes"; then die "fixture volume already exists"; fi
done
started=1
bash "$fixture" start "$server"
ip=$(bash "$fixture" ip "$server")
label="nested Swarm and registry are ready"
if inside sh -c 'command -v docker && command -v dockerd' >/dev/null; then
  check inside systemctl start docker
else
  bash "$fixture" install-docker "$server" > "$LOG/v080-config-install-docker.log" 2>&1 || die "see v080-config-install-docker.log"
fi
check inside docker swarm init --advertise-addr "$ip"
ssh -M -S "$private/registry-ssh" -fNT -o ExitOnForwardFailure=yes -R "$REG:$REG" "$server"
check inside curl -fsS -o /dev/null "http://$REG/v2/"
pass "$label"

cfg="$private/config.json"
manifest="$private/manifest"
base_manifest > "$manifest/berthy.yml"
cat >> "$manifest/berthy.yml" <<'YML'
    env:
      secret:
        - DATABASE_URL: WEB_DB
YML
cli() { local bin=$1; shift; "$bin" "$@" --project "$PROJECT" -e "$ENVN" --config "$cfg"; }
setup_pair() {
  local bin=$1 out=$2; shift 2
  if ! cli "$bin" setup --host "ops@$server" --listen "$ip:7710" --manifest-dir "$manifest" \
    --binary "$bin" --no-install-docker --json "$@" </dev/null > "$out" 2> "$out.stderr"; then
    if jq -e 'any(.steps[]?; .step == "check" and .status == "failed" and (.detail | endswith("cluster needs state_dir and key_file")))' "$out" >/dev/null; then
      die "check failed: cluster needs state_dir and key_file"
    fi
    die "setup failed"
  fi
}
agent_version() {
  cli "$1" agent-info --json 2> "$private/agent-info.stderr" | jq -e --arg v "$2" --arg p "$PROJECT" --arg e "$ENVN" \
    '.version == $v and .project == $p and .environment == $e'
}
deploy_web() {
  cli "$1" deploy web --version "$2" --manifest-dir "$manifest" > "$private/deploy.log" 2>&1
}
hosted_history() { cli "$1" history web --json 2> "$private/history.stderr"; }

label="v0.8.0 installs without cluster configuration"
setup_pair "$old" "$private/install.json"
token=$(jq -er '.token | strings | select(length > 0)' "$private/install.json")
token_env=$(jq -er --arg p "$PROJECT" --arg e "$ENVN" '.projects[$p].environments[$e].token_env' "$cfg")
export "$token_env=$token"
unset token
check agent_version "$old" v0.8.0
agent_config=/etc/berthy/agent.json
inside cat "$agent_config" > "$private/original.json"
check jq -e 'has("environments") and (has("cluster") | not)' "$private/original.json"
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
setup_pair "$candidate" "$private/preview.json" --dry-run
check jq -e '.ok and any(.steps[]; .step == "config" and .status == "would_change")' "$private/preview.json"
inside cat "$agent_config" | cmp -s "$private/original.json" - || die "preview changed the live config"
check inside test ! -e "$agent_config.new"
pass "$label"

label="setup stages the cluster paths and starts v0.9.0"
setup_pair "$candidate" "$private/upgrade.json"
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
setup_pair "$candidate" "$private/repeat.json"
check jq -e '.ok and any(.steps[]; .step == "config" and .status == "ok")' "$private/repeat.json"
pass "$label"
finish
