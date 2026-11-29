#!/bin/bash
# Shared disposable setup fixture for the tagged upgrade and rollback scenarios.

build_v080() {
  local old=$1 source="$build_dir/old-src"
  mkdir "$source"
  git -c safe.directory="$REPO" -C "$REPO" archive v0.8.0 | tar -x -C "$source"
  find "$source" -type f \( -name '*.go' -o -name go.mod -o -name go.sum \) -exec sed -i 's/\r$//' {} +
  stamped "$old" v0.8.0 "$source"
}

started=0
cleanup() {
  if [ -n "${private:-}" ] && [ -S "$private/registry-ssh" ]; then
    ssh -S "$private/registry-ssh" -O exit "$server" >/dev/null 2>&1 || true
  fi
  if [ "$started" -eq 1 ]; then
    bash "$fixture" rm "$server" >/dev/null 2>&1 || echo "could not remove the SSH fixture" >&2
  fi
  if [ -n "${private:-}" ]; then rm -rf -- "$private"; fi
  if [ -n "${build_dir:-}" ]; then rm -rf -- "$build_dir"; fi
}
trap cleanup EXIT
start_setup_fixture() {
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
    bash "$fixture" install-docker "$server" > "$LOG/setup-fixture-$server-install-docker.log" 2>&1 || die "see setup-fixture-$server-install-docker.log"
  fi
  check inside docker swarm init --advertise-addr "$ip"
  ssh -M -S "$private/registry-ssh" -fNT -o ExitOnForwardFailure=yes -R "$REG:$REG" "$server"
  check inside curl -fsS -o /dev/null "http://$REG/v2/"
  pass "$label"
}

die() { fail "$label" "$1"; finish; exit 1; }
check() { "$@" >/dev/null || die "fixture assertion failed"; }
inside() { bash "$fixture" exec "$server" "$@"; }

cli() { local bin=$1; shift; "$bin" "$@" --project "$project" -e "$ENVN" --config "$cfg"; }

setup_pair() {
  local bin=$1 out=$2; shift 2
  cli "$bin" setup --host "ops@$server" --listen "$ip:7710" --manifest-dir "$manifest" \
    --binary "${setup_binary:-$bin}" --no-install-docker --json "$@" </dev/null > "$out" 2> "$out.stderr"
}

require_setup_pair() {
  local out=$2
  if ! setup_pair "$@"; then
    if jq -e 'any(.steps[]?; .step == "check" and .status == "failed" and (.detail | endswith("cluster needs state_dir and key_file")))' "$out" >/dev/null; then
      die "check failed: cluster needs state_dir and key_file"
    fi
    die "setup failed"
  fi
}

install_setup_pair() {
  local bin=$1 out=$2 token token_env
  require_setup_pair "$bin" "$out"
  token=$(jq -er '.token | strings | select(length > 0)' "$out")
  token_env=$(jq -er --arg p "$project" --arg e "$ENVN" '.projects[$p].environments[$e].token_env' "$cfg")
  export "$token_env=$token"
}
