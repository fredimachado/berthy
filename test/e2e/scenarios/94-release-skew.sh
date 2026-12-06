#!/bin/bash
# Exercise both directions of version skew and upgrade state written by the previous release.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
. "$REPO/test/e2e/setup-v080-fixture.sh"
umask 077

repo_git=(git -c safe.directory="$REPO" -C "$REPO")
# Only stable release tags qualify, and HEAD itself may already carry the next release tag.
mapfile -t release_tags < <("${repo_git[@]}" tag --list 'v*' | sed -nE 's/^(v[0-9]+\.[0-9]+\.[0-9]+)$/--match=\1/p')
if [ "${#release_tags[@]}" -eq 0 ] || \
  ! previous=$("${repo_git[@]}" describe --tags --abbrev=0 "${release_tags[@]}" HEAD^ 2>/dev/null); then
  echo "94-release-skew: no stable release tag (vMAJOR.MINOR.PATCH) reachable from HEAD^" >&2
  exit 1
fi
# Skew checks start with the first release built from this command path.
if ! "${repo_git[@]}" cat-file -e "$previous:cmd/kedgr/main.go" 2>/dev/null; then
  pass "previous release $previous predates the rename to Kedgr; skew is checked from the first Kedgr release on"
  finish
fi
patch=${previous##*.}
candidate_stamp="${previous%.*}.$((10#$patch + 1))"
echo "skew: previous=$previous candidate=$candidate_stamp"
private=$(mktemp -d /dev/shm/kedgr-release-skew.XXXXXXXX)
build_dir=$(mktemp -d "$RUN/release-skew-build.XXXXXXXX")
released="$build_dir/released"
candidate="$build_dir/candidate"
mkdir "$build_dir/old-src"
"${repo_git[@]}" archive "$previous" | tar -x -C "$build_dir/old-src"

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

build_release "$released" "$previous" "$build_dir/old-src"
build_release "$candidate" "$candidate_stamp" "$SRC"
start_setup_fixture

project=$PROJECT
cfg="$private/config.json"
manifest="$private/manifest"
{ printf 'min_version: %s\n' "${previous#v}"; base_manifest; } > "$manifest/kedgr.yml"
deploy_args=(web --manifest-dir "$manifest")

agent_version() {
  cli "$1" agent-info --json | jq -e --arg v "$2" --arg p "$PROJECT" --arg e "$ENVN" \
    '.version == $v and .project == $p and .environment == $e'
}

state_dir() {
  inside cat /etc/kedgr/agent.json | jq -er --arg p "$PROJECT" --arg e "$ENVN" \
    '.environments[] | select(.project == $p and .environment == $e) | .state_dir | strings | select(length > 0)'
}

deploy() {
  local out
  out=$(cli "$1" deploy "${deploy_args[@]}" --version "$2" 2>&1) || die "$out"
  expect_contains "$label reaches terminal success" "$out" 'state: succeeded'
  [ "$E2E_FAILS" -eq 0 ] || finish
}

read_and_preview() {
  local out
  out=$(cli "$1" ps 2>&1) || die "$out"
  expect_contains "$label lists the scoped service" "$out" "$PROJECT-$ENVN-web-main"
  out=$(cli "$1" deploy "${deploy_args[@]}" --version "$2" --dry-run --json 2>&1) || die "$out"
  jq -e --arg digest "$2" '.app == "web" and (.image | endswith($digest)) and ((.blockers // []) | length == 0)' \
    <<< "$out" >/dev/null || die "unexpected deploy preview: $out"
  pass "$label previews the deploy"
}

label="released CLI installs the released agent and deploys v1"
install_setup_pair "$released" "$private/install.json"
check agent_version "$released" "$previous"
deploy "$released" "$WEB_V1_DIGEST"
before=$(state_dir) || die "could not read the released agent's state directory"
history=$(cli "$released" history web --json) || die "history read failed"
release=$(jq -er --arg digest "$WEB_V1_DIGEST" \
  'select(length == 1) | .[0] | select(.app == "web" and .id > 0 and (.digest | endswith($digest))) | .id' \
  <<< "$history") || die "expected exactly one v1 release in history"
pass "$label (release $release)"

label="candidate CLI against the released agent"
read_and_preview "$candidate" "$WEB_V2_DIGEST"
doctor_before=$(cli "$candidate" doctor 2>&1) || die "$doctor_before"

label="candidate setup upgrades the released agent in place"
# Linux setup uploads the CLI itself. An explicit --binary would bypass the downgrade check.
report="$private/upgrade.json"
if ! cli "$candidate" setup --host "ops@$server" --listen "$ip:7710" --manifest-dir "$manifest" \
  --no-install-docker --json </dev/null > "$report" 2> "$report.stderr"; then
  detail=$(jq -r '.steps[]? | select(.status == "failed") | "\(.step): \(.detail)"' "$report")
  die "${detail:-$(cat "$report.stderr")}"
fi
check agent_version "$candidate" "$candidate_stamp"
after=$(state_dir) || die "could not read the candidate agent's state directory"
expect_eq "setup preserves the state directory" "$before" "$after"
history=$(cli "$candidate" history web --json) || die "history read failed"
check jq -e --argjson id "$release" --arg digest "$WEB_V1_DIGEST" \
  'length == 1 and (.[0] | .app == "web" and .id == $id and (.digest | endswith($digest)))' <<< "$history"
pass "candidate agent retains release $release"
expect_contains "candidate doctor advises upgrading the released agent" "$doctor_before" \
  "note: the agent runs $previous, this CLI is $candidate_stamp; kedgr setup upgrades the agent"
label="candidate CLI deploys v2 after the upgrade"
deploy "$candidate" "$WEB_V2_DIGEST"

label="released CLI against the candidate agent"
read_and_preview "$released" "$WEB_V1_DIGEST"
out=$(cli "$released" doctor 2>&1) || die "$out"
expect_contains "released doctor advises upgrading the CLI" "$out" \
  "note: the agent runs $candidate_stamp, this CLI is $previous; upgrade this CLI"

finish
