#!/bin/bash
# Setup refuses inputs it can check before changing the server.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
mkdir -p "$E2E_ROOT/bin" || exit 1
release="$E2E_ROOT/bin/berthy-preflight-release"
stamped "$release" v9.0.0 "$SRC" || exit 1
export FS_HOME="$RUN/setup-preflight-home" FS_DOCKER_HOST="unix://$SOCK" DOCKER_CONFIG="$E2E_ROOT/docker-config"
export HOME="$FS_HOME"
mkdir -p "$FS_HOME/bin" "$RUN/setup-preflight-empty" || exit 1
ln -sf "$DOCKER_BIN" "$FS_HOME/bin/docker" || exit 1
export PATH="$FS_HOME/bin:/usr/bin:/bin"
fixture="$REPO/test/fakeserver/fakeserver.sh"
private=$(mktemp -d /dev/shm/berthy-preflight.XXXXXXXX) || exit 1
trap 'rm -rf "$private"' EXIT
scope=$(printf '%s' "$PROJECT/$ENVN" | sha256sum | cut -c1-8)
nonce=$(printf '%s' "$private" | sha256sum | cut -c1-16)
server="p${scope}-${nonce}"
export FS_OWNER="$nonce"
die() { echo "setup preflight fixture: $*" >&2; exit 1; }
existing=$(d ps -aq --no-trunc --filter "name=^/${server}\$") || die "cannot list containers"
[ -z "$existing" ] || die "container name already in use"
volumes=$(d volume ls -q) || die "cannot list volumes"
for volume in "$server-docker" "$server-containerd"; do
  if grep -Fxq -- "$volume" <<<"$volumes"; then die "volume name already in use"; fi
done
cleanup() { bash "$fixture" rm "$server" >/dev/null 2>&1 || echo "could not remove fixture" >&2; rm -rf "$private"; }
trap cleanup EXIT
bash "$fixture" start "$server" >/dev/null || die "could not start server"
ip=$(bash "$fixture" ip "$server") || die "cannot find fixture IP"
remote() { bash "$fixture" exec "$server" "$@"; }
baseline() {
  remote sh -c 'command -v docker || :; active=$(systemctl is-active docker 2>/dev/null) || :; printf "%s\n" "$active"; if [ "$active" = active ]; then docker info --format "{{.Swarm.LocalNodeState}}" 2>/dev/null || :; docker network ls --format "{{.Name}}" 2>/dev/null | sort || :; fi; id berthy 2>/dev/null || :; for p in /usr/local/bin/berthy /usr/local/bin/berthy.new /etc/berthy /var/lib/berthy; do test ! -e "$p" || ls -ld "$p"; done'
}
baseline >"$private/before"
"$BIN" setup -e "$ENVN" --project "$PROJECT" --host "ops@$server" --listen "$ip:7710" --manifest-dir "$RUN/setup-preflight-empty" --config "$private/config.json" --binary "$BIN" --key-file "$private/missing" --json </dev/null >"$private/result.json" 2>"$private/error"; code=$?
expect_code "missing key rejected" 1 "$code"
if jq -e '(.steps | length == 2) and .steps[0].step == "connect" and .steps[0].status == "ok" and .steps[1].step == "check" and .steps[1].status == "failed" and .steps[1].detail == "cannot read --key-file"' "$private/result.json" >/dev/null; then pass "missing key fails at check"; else fail "missing key fails at check" "unexpected steps"; jq -r '.steps[] | "\(.step)=\(.status) \(.detail)"' "$private/result.json"; fi
baseline >"$private/after"
if cmp -s "$private/before" "$private/after"; then pass "server baseline unchanged"; else fail "server baseline unchanged" "server changed"; diff -u "$private/before" "$private/after" || :; fi
# SSH itself occupies port 22. A refused setup must leave the fixture unchanged.
ssh -o BatchMode=yes -T -- "ops@$server" true || die "SSH is unavailable"
baseline >"$private/port.before"
"$BIN" setup -e "$ENVN" --project "$PROJECT" --host "ops@$server" --listen "$ip:22" --manifest-dir "$RUN/setup-preflight-empty" --config "$private/config.json" --binary "$BIN" --json </dev/null >"$private/port.json" 2>"$private/port.err"; code=$?
expect_code "occupied listen address rejected" 1 "$code"
if jq -e --arg endpoint "$ip:22" '(.steps | length == 2) and .steps[0].step == "connect" and .steps[0].status == "ok" and .steps[1].step == "check" and .steps[1].status == "failed" and (.steps[1].detail == ("listen address " + $endpoint + " is already in use"))' "$private/port.json" >/dev/null; then pass "occupied listen address fails at check"; else fail "occupied listen address fails at check" "unexpected steps"; jq -r '.steps[] | "\(.step)=\(.status) \(.detail)"' "$private/port.json"; fi
baseline >"$private/port.after"
if cmp -s "$private/port.before" "$private/port.after"; then pass "occupied listen address leaves server unchanged"; else fail "occupied listen address leaves server unchanged" "server changed"; diff -u "$private/port.before" "$private/port.after" || :; fi
ssh -o BatchMode=yes -T -- "ops@$server" true || die "SSH became unavailable"
if [ "$E2E_FAILS" -ne 0 ]; then finish; fi
# Report a foreign architecture without changing the real executable.
remote sh -ec 'mv /usr/bin/uname /usr/bin/uname.real; cat > /usr/bin/uname <<"EOF"
#!/bin/sh
if [ "$1" = -m ]; then
  case $(/usr/bin/uname.real -m) in x86_64) echo aarch64;; *) echo x86_64;; esac
else
  exec /usr/bin/uname.real "$@"
fi
EOF
chmod 755 /usr/bin/uname' || die "cannot install architecture wrapper"
base_args=(setup -e "$ENVN" --project "$PROJECT" --host "ops@$server" --listen "$ip:7710" --manifest-dir "$RUN/setup-preflight-empty" --config "$private/config.json" --json)
run_refusal() {
  local name=$1 cli=$2 expected=$3
  baseline >"$private/$name.before"
  BERTHY_RELEASE_URL=http://127.0.0.1:1 "$cli" "${base_args[@]}" </dev/null >"$private/$name.json" 2>"$private/$name.err"; local code=$?
  expect_code "$name rejected" 1 "$code"
  if jq -e --arg expected "$expected" '(.steps | length == 2) and .steps[0].step == "connect" and .steps[0].status == "ok" and .steps[1].step == "check" and .steps[1].status == "failed" and (.steps[1].detail | contains($expected))' "$private/$name.json" >/dev/null; then pass "$name fails at check"; else fail "$name fails at check" "unexpected steps"; jq -r '.steps[] | "\(.step)=\(.status) \(.detail)"' "$private/$name.json"; fi
  baseline >"$private/$name.after"
  if cmp -s "$private/$name.before" "$private/$name.after"; then pass "$name leaves server unchanged"; else fail "$name leaves server unchanged" "server changed"; diff -u "$private/$name.before" "$private/$name.after" || :; fi
}
run_refusal dev "$BIN" "pass --binary with a Linux"
# SSH is listening, and port 1 has no listener on the fixture. With no release key embedded, the CLI refuses before any request.
remote ss -lnt >"$private/listeners" || die "cannot inspect listeners"
if grep -Eq ":1[[:space:]]" "$private/listeners"; then die "loopback test port is occupied"; fi
run_refusal release "$release" "this CLI has no release signing key to verify release v9.0.0: pass --binary with a Linux "
remote sh -ec 'mv -f /usr/bin/uname.real /usr/bin/uname' || die "cannot restore uname"
"$BIN" "${base_args[@]}" --binary "$BIN" </dev/null >"$private/success.json" 2>"$private/success.err"; code=$?
expect_code "native setup succeeds" 0 "$code"
if [ "$code" -ne 0 ]; then jq -r '.steps[]? | "\(.step)=\(.status) \(.detail)"' "$private/success.json"; die "native setup failed"; fi
network="$PROJECT-$ENVN"
remote docker network inspect "$network" >"$private/shared.json" || die "cannot inspect shared network"
remote docker network inspect ingress >"$private/ingress.json" || die "cannot inspect ingress"
network_id=$(jq -er '.[0].Id' "$private/shared.json") || die "cannot read shared network ID"
shared=$(jq -er '[.[0].IPAM.Config[].Subnet | select(contains(":" ) | not)][0] // empty' "$private/shared.json") || die "cannot read shared IPv4 subnet"
ingress=$(jq -er '[.[0].IPAM.Config[].Subnet | select(contains(":" ) | not)][0] // empty' "$private/ingress.json") || die "cannot read ingress IPv4 subnet"
remote ip -o -4 address show >"$private/addresses" || die "cannot inspect assigned addresses"
secondary=$(python3 - "$shared" "$ingress" "$private/addresses" "$private/shared.json" <<'PY'
import ipaddress, json, re, sys
shared = ipaddress.ip_network(sys.argv[1], strict=False)
ingress = ipaddress.ip_network(sys.argv[2], strict=False)
if shared.overlaps(ingress):
    sys.exit("shared and ingress subnets overlap")
with open(sys.argv[3]) as f:
    used = {ipaddress.ip_interface(s).ip for s in re.findall(r'\binet (\S+)', f.read())}
with open(sys.argv[4]) as f:
    for config in json.load(f)[0]["IPAM"]["Config"]:
        if config.get("Gateway"):
            used.add(ipaddress.ip_address(config["Gateway"]))
for address in shared.hosts():
    if address not in used:
        print(f"{address}/{shared.prefixlen}")
        break
else:
    sys.exit("no unused address in shared subnet")
PY
) || die "cannot choose a secondary address"
remote ip address add "$secondary" dev lo || die "cannot add secondary address"
expected="network $network subnet $shared overlaps host network $shared"
for mode in live dry; do
  extra=()
  [ "$mode" != dry ] || extra=(--dry-run)
  "$BIN" "${base_args[@]}" --binary "$BIN" "${extra[@]}" </dev/null >"$private/overlap-$mode.json" 2>"$private/overlap-$mode.err"; code=$?
  expect_code "$mode overlap rejected" 1 "$code"
  if jq -e --arg detail "$expected" '.steps[-1] | .step == "network" and .status == "failed" and .detail == $detail' "$private/overlap-$mode.json" >/dev/null; then
    pass "$mode overlap fails at network"
  else
    fail "$mode overlap fails at network" "unexpected steps"
    jq -r '.steps[]? | "\(.step)=\(.status) \(.detail)"' "$private/overlap-$mode.json"
  fi
done
remote ip address del "$secondary" dev lo || die "cannot remove secondary address"
"$BIN" "${base_args[@]}" --binary "$BIN" </dev/null >"$private/rerun.json" 2>"$private/rerun.err"; code=$?
expect_code "setup rerun succeeds with running agent" 0 "$code"
if [ "$code" -ne 0 ]; then jq -r '.steps[]? | "\(.step)=\(.status) \(.detail)"' "$private/rerun.json"; fi
if jq -e 'any(.steps[]; .step == "network" and .status == "ok")' "$private/rerun.json" >/dev/null; then pass "recovery reuses network"; else fail "recovery reuses network" "network was not ok"; fi
current_id=$(remote docker network inspect --format '{{.Id}}' "$network") || die "cannot inspect recovered network"
if [ "$current_id" = "$network_id" ]; then pass "recovery preserves network ID"; else fail "recovery preserves network ID" "network changed"; fi
finish
