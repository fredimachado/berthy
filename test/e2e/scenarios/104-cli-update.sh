#!/bin/bash
# Exercise CLI self-update and agent-host refusal; part A needs to reach github.com.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
private=
build_dir=
. "$REPO/test/e2e/setup-v080-fixture.sh"
umask 077
unset KEDGR_RELEASE_URL

label="part A requires a host without a Kedgr agent"
for marker in /etc/systemd/system/kedgr.service /etc/kedgr /var/lib/kedgr; do
  if [ -e "$marker" ] || [ -L "$marker" ]; then
    die "cannot run part A: agent marker exists on the harness host: $marker"
  fi
done
pass "$label"

private=$(mktemp -d /dev/shm/kedgr-cli-update.XXXXXXXX)
build_dir=$(mktemp -d "$RUN/cli-update-build.XXXXXXXX")
release_arch=$("$GO" env GOHOSTARCH)
build_release() {
  local out=$1 version=$2 tree=$3 description info
  label="Linux release build $version"
  # Match the tagged release workflow's Linux build for the architecture running the fixture.
  (cd "$tree" && CGO_ENABLED=0 GOOS=linux GOARCH="$release_arch" "$GO" build -trimpath \
    -ldflags "-s -w -X kedgr/internal/version.Version=$version" -o "$out" ./cmd/kedgr) || die "build failed"
  description=$(LC_ALL=C file -b "$out") || die "could not identify the binary"
  [[ $description == ELF* && $description == *'statically linked'* ]] || die "$description"
  info=$("$out" version --json) || die "version --json failed"
  jq -e --arg v "$version" '.version == $v and .release == true' <<< "$info" >/dev/null || die "unexpected version: $info"
  pass "$label is static and reports the expected release version"
}

file_hash() {
  local path=$1 out
  shift
  out=$("$@" sha256sum "$path") || die "could not hash $path"
  [[ $out =~ ^([0-9a-f]{64})\ \ (.+)$ && ${BASH_REMATCH[2]} == "$path" ]] || die "expected exactly one SHA-256 for $path: $out"
  printf '%s\n' "${BASH_REMATCH[1]}"
}

build_release "$build_dir/released" v0.0.1 "$SRC"
mkdir "$build_dir/copy"
copy="$build_dir/copy/kedgr"
cp "$build_dir/released" "$copy"
chmod 0751 "$copy"
before=$(file_hash "$copy" command) || die "could not record the original CLI hash"

label="part A resolves the latest stable tag independently"
headers=$(curl -sI https://github.com/fredimachado/kedgr/releases/latest) || die "curl failed: $headers"
location=$(sed -nE 's/^[Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]:[[:blank:]]*(.*)\r$/\1/p' <<< "$headers")
[[ $location =~ /releases/tag/(v[0-9]+\.[0-9]+\.[0-9]+)$ ]] || die "unexpected latest release redirect: $headers"
tag=${BASH_REMATCH[1]}
pass "$label ($tag)"

label="part A update --check reports availability without changing files"
"$copy" update --check > "$build_dir/stdout" 2> "$build_dir/stderr" || die "update --check failed: $(cat "$build_dir/stderr")"
printf 'kedgr %s is available; this CLI is v0.0.1\n' "$tag" | cmp -s - "$build_dir/stdout" || die "unexpected stdout: $(cat "$build_dir/stdout")"
after=$(file_hash "$copy" command) || die "could not hash the checked CLI"
[ "$before" = "$after" ] || die "update --check changed the CLI"
mode=$(stat -c %a "$copy") || die "could not read the checked CLI mode"
[ "$mode" = 751 ] || die "update --check changed mode 0751 to $mode"
names=$(LC_ALL=C ls -1A "$build_dir/copy") || die "could not list the checked CLI directory"
[ "$names" = kedgr ] || die "unexpected files after update --check: $names"
pass "$label"

label="part A update --json installs the signed release"
"$copy" update --json > "$build_dir/report.json" 2> "$build_dir/stderr" || die "update --json failed: $(cat "$build_dir/stderr")"
jq -e --arg v "$tag" --arg p "$copy" \
  '.ok == true and .status == "updated" and .current == "v0.0.1" and .version == $v and .path == $p and .previous == ($p + ".old")' \
  "$build_dir/report.json" >/dev/null || die "unexpected update report: $(cat "$build_dir/report.json")"
info=$("$copy" version --json) || die "updated version --json failed"
jq -e --arg v "$tag" '.version == $v and .release == true' <<< "$info" >/dev/null || die "unexpected installed version: $info"
info=$("$copy.old" version --json) || die "previous version --json failed"
jq -e '.version == "v0.0.1"' <<< "$info" >/dev/null || die "unexpected previous version: $info"
names=$(LC_ALL=C ls -1A "$build_dir/copy") || die "could not list the updated CLI directory"
[ "$names" = $'kedgr\nkedgr.old' ] || die "unexpected files after update: $names"
mode=$(stat -c %a "$copy") || die "could not read the installed CLI mode"
[ "$mode" = 751 ] || die "update changed mode 0751 to $mode"
pass "$label and preserves version v0.0.1, mode 0751, and only kedgr and kedgr.old"

# The published release may predate update; exercise the current command stamped at its version.
current_dir=$(mktemp -d "$build_dir/current.XXXXXXXX")
current="$current_dir/kedgr"
build_release "$current" "$tag" "$SRC"
chmod 0751 "$current"
current_hash=$(file_hash "$current" command) || die "could not record the current CLI hash"
for flag in '' --check; do
  args=(update)
  if [ -n "$flag" ]; then args+=("$flag"); fi
  label="part A ${args[*]} at the latest version changes nothing"
  "$current" "${args[@]}" > "$build_dir/stdout" 2> "$build_dir/stderr" || die "${args[*]} failed: $(cat "$build_dir/stderr")"
  printf 'kedgr %s is the latest release\n' "$tag" | cmp -s - "$build_dir/stdout" || die "unexpected stdout: $(cat "$build_dir/stdout")"
  [ ! -s "$build_dir/stderr" ] || die "unexpected stderr: $(cat "$build_dir/stderr")"
  after=$(file_hash "$current" command) || die "could not hash the current CLI"
  [ "$after" = "$current_hash" ] || die "${args[*]} changed the current CLI"
  mode=$(stat -c %a "$current") || die "could not read the current CLI mode"
  [ "$mode" = 751 ] || die "${args[*]} changed mode 0751 to $mode"
  names=$(LC_ALL=C ls -1A "$current_dir") || die "could not list the current CLI directory"
  [ "$names" = kedgr ] || die "unexpected files after ${args[*]}: $names"
  pass "$label"
done

start_setup_fixture
project=$PROJECT
cfg="$private/config.json"
manifest="$private/manifest"
base_manifest > "$manifest/kedgr.yml"
label="part B setup installs the agent on the SSH fixture"
install_setup_pair "$build_dir/released" "$private/install.json"
pass "$label"

label="part B records exactly one installed agent hash"
agent_bin=/usr/local/bin/kedgr
before=$(file_hash "$agent_bin" inside) || die "could not record the agent hash"
agent_mode=$(inside stat -c %a "$agent_bin") || die "could not record the agent mode"
[[ $agent_mode =~ ^[0-7]{3,4}$ ]] || die "expected exactly one agent mode: $agent_mode"
pass "$label"
for flag in '' --check; do
  args=(update)
  if [ -n "$flag" ]; then args+=("$flag"); fi
  label="part B ${args[*]} refuses an installed agent without changing files"
  rc=0
  inside "$agent_bin" "${args[@]}" > "$private/stdout" 2> "$private/stderr" || rc=$?
  [ "$rc" -eq 1 ] || die "expected exit 1, got $rc: $(cat "$private/stderr")"
  [ ! -s "$private/stdout" ] || die "unexpected stdout: $(cat "$private/stdout")"
  grep -Fq 'a Kedgr agent is installed on this machine' "$private/stderr" || die "missing agent refusal: $(cat "$private/stderr")"
  grep -Fq 'run kedgr setup' "$private/stderr" || die "missing setup guidance: $(cat "$private/stderr")"
  after=$(file_hash "$agent_bin" inside) || die "could not hash the refused agent"
  [ "$before" = "$after" ] || die "refused update changed the agent"
  mode=$(inside stat -c %a "$agent_bin") || die "could not read the refused agent mode"
  [ "$mode" = "$agent_mode" ] || die "refused update changed agent mode $agent_mode to $mode"
  names=$(inside ls -1A /usr/local/bin) || die "could not list the server binary directory"
  if grep -Eq '^(kedgr\.old|\.kedgr-.*)$' <<< "$names"; then die "refused update left files: $names"; fi
  pass "$label"
done

finish
