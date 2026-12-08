#!/bin/bash
# Two fakeservers for one scenario, sourced after lib.sh. Each server runs its own nested dockerd, is reached over SSH,
# and sees the run's registry and bucket at the same addresses through reverse forwards.
#
# The servers' names carry the run's scope and a nonce that is also their FS_OWNER label, so two runs on one daemon never
# meet, a name that already exists is refused, and the EXIT trap removes only the servers this run started. The caller
# sets TWO_SERVERS_NAME (used in die's text) before sourcing, then calls start_server for each name it uses.

# The cleanup is armed before anything it removes exists: no server is started and no private directory is made yet.
started=()
private=
fixture="$REPO/test/fakeserver/fakeserver.sh"
close_forward() {
  local server=$1 socket="$private/$1.ssh"
  [ ! -S "$socket" ] || ssh -S "$socket" -O exit "$server" >/dev/null 2>&1
}
# open_forward NAME: the server reaches the registry and the bucket at their own addresses again.
open_forward() {
  local server=$1
  ssh -M -S "$private/$server.ssh" -fNT -o BatchMode=yes -o ExitOnForwardFailure=yes \
    -R "$REG:$REG" -R "$S3_LISTEN:$S3_LISTEN" "$server"
}
# two_servers_cleanup [STATUS]: the EXIT trap. A caller's own trap passes its exit status: under set -e, a trap that
# restores $? with a failing command would end the shell before the servers are removed.
two_servers_cleanup() {
  local rc=${1:-$?} server
  trap - EXIT
  for server in "${started[@]}"; do
    close_forward "$server" || { echo "could not close the forward for $server" >&2; rc=1; }
    bash "$fixture" rm "$server" || { echo "could not remove $server" >&2; rc=1; }
  done
  [ -z "$private" ] || rm -rf -- "$private"
  exit "$rc"
}
trap two_servers_cleanup EXIT

private=$(mktemp -d /dev/shm/kedgr-two-servers.XXXXXXXX)
export FS_HOME="$private/home" FS_DOCKER_HOST="unix://$SOCK" DOCKER_CONFIG="$E2E_ROOT/docker-config"
export HOME="$FS_HOME"
export PATH="$FS_HOME/bin:/usr/bin:/bin"
scope=$(printf '%s' "$PROJECT/$ENVN" | sha256sum | cut -c1-8)
nonce=$(printf '%s' "$private" | sha256sum | cut -c1-16)
export FS_OWNER="$nonce"
server_a="a${scope}-$nonce"
server_b="b${scope}-$nonce"
mkdir -p "$FS_HOME/bin"
ln -s "$DOCKER_BIN" "$FS_HOME/bin/docker"

die() { echo "${TWO_SERVERS_NAME:-two servers}: $*" >&2; exit 1; }
inside() { bash "$fixture" exec "$@"; }
# complete_listing CMD...: the output of one listing command. It succeeds only when the command exits 0 and writes nothing
# to stderr: Docker can exit 0 with a warning and leave entries out, and such a listing cannot establish an absence. Every
# listing that a scenario on two servers matches names against goes through it.
complete_listing() {
  local out errors
  errors=$(mktemp "$private/listing.XXXXXXXX") || return 1
  if ! out=$("$@" </dev/null 2>"$errors") || [ -s "$errors" ]; then
    cat -- "$errors" >&2
    rm -f -- "$errors"
    return 1
  fi
  rm -f -- "$errors"
  printf '%s\n' "$out"
}
# start_server NAME: refuses a container or Docker storage volume of that name, starts the server with Docker running,
# and opens its forwards.
start_server() {
  local server=$1 existing volumes
  existing=$(complete_listing d ps -aq --no-trunc --filter "name=^/${server}\$") ||
    die "could not list Docker containers for $server"
  [ -z "$existing" ] || die "container $server already exists"
  volumes=$(complete_listing d volume ls -q) || die "could not list Docker volumes for $server"
  if grep -Fxq -e "$server-docker" -e "$server-containerd" <<<"$volumes"; then
    die "a Docker storage volume for $server already exists"
  fi
  started+=("$server")
  bash "$fixture" start "$server"
  if inside "$server" sh -c 'command -v docker && command -v dockerd' >/dev/null; then
    inside "$server" systemctl start docker
  else
    bash "$fixture" install-docker "$server" > "$LOG/two-servers-install-$server.log" 2>&1 ||
      die "could not install Docker on $server"
  fi
  open_forward "$server"
}
