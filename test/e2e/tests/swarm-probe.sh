#!/bin/bash
set -euo pipefail
dir=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export HOME=$tmp/home DOCKER_BIN=$tmp/docker
mkdir -p "$HOME" "$tmp/scenarios"
cp "$dir/run.sh" "$dir/lib.sh" "$tmp/"
cat >"$tmp/setup.sh" <<'STUB'
mkdir -p "$E2E_ROOT/logs"
echo setup
STUB
printf 'echo stop\n' >"$tmp/stop.sh"
for name in first second third; do
  printf 'echo ran %s\n' "$name" >"$tmp/scenarios/$name.sh"
done

cat >"$DOCKER_BIN" <<'STUB'
#!/bin/bash
set -eu
shift 2 # --host and its value
case "$*" in
  info)
    if [ "$STALL" = daemon ] && [ -f "$E2E_ROOT/info-seen" ]; then
      echo 'Cannot connect to the Docker daemon' >&2
      exit 1
    fi
    touch "$E2E_ROOT/info-seen"
    echo 'Swarm: active'
    ;;
  'node ls')
    if [ "$STALL" = swarm ] && [ -f "$E2E_ROOT/node-seen" ]; then
      echo 'rpc error: code = DeadlineExceeded' >&2
      exit 1
    fi
    touch "$E2E_ROOT/node-seen"
    ;;
  *) echo "unexpected Docker call: $*" >&2; exit 99 ;;
esac
STUB
chmod +x "$DOCKER_BIN"

check_stall() {
  local stall=$1 label=$2 probe=$3 diagnostic=$4 rc=0 output log
  export STALL=$stall E2E_ROOT=$tmp/$stall
  mkdir -p "$E2E_ROOT"
  output=$(bash "$tmp/run.sh" --no-build first second third 2>&1) || rc=$?
  printf '%s probe, exit %s\n%s\n' "$stall" "$rc" "$output"
  [ "$rc" -eq 1 ] || { echo 'expected exit 1' >&2; return 1; }
  grep -Fxq "$label stopped answering after first; the remaining scenarios did not run" <<<"$output"
  grep -Fxq '  PASS  first' <<<"$output"
  grep -Fxq '  NOT RUN  second' <<<"$output"
  grep -Fxq '  NOT RUN  third' <<<"$output"
  [ "$(grep -Fxc setup <<<"$output")" -eq 1 ]
  grep -Fxq stop <<<"$output"
  log=$E2E_ROOT/runs/docker-probe.log
  grep -Fxq "docker $probe exited 1" "$log"
  grep -Fxq "$diagnostic" "$log"
  if [ "$stall" = swarm ]; then
    grep -Fxq 'Swarm: active' "$log"
  fi
  cat "$log"
}

check_stall swarm 'Docker Swarm' 'node ls' 'rpc error: code = DeadlineExceeded'
check_stall daemon Docker info 'Cannot connect to the Docker daemon'

redacted=$(printf '%s\n' 'pull failed for "https://example.invalid/blob?X-Amz-Signature=secret" after retry' |
  bash "$dir/redact-journal.sh")
if [ "$redacted" != 'pull failed for "https://example.invalid/blob?REDACTED" after retry' ]; then
  echo 'journal redaction failed to replace the URL query' >&2
  exit 1
fi
printf 'journal redaction passed: %s\n' "$redacted"

redacted=$(printf '%s\n' 'msg="Get \"https://h.invalid/blob?sig=a%2Fb&expires=123\": EOF"' |
  bash "$dir/redact-journal.sh")
if [ "$redacted" != 'msg="Get \"https://h.invalid/blob?REDACTED\": EOF"' ]; then
  printf 'journal redaction changed escaped quoting: %s\n' "$redacted" >&2
  exit 1
fi
printf 'escaped journal redaction passed: %s\n' "$redacted"

redacted=$(printf '%s\n' 'https://h.invalid/blob?x=a\u0026sig=SENTINEL' \
  'https://h.invalid/a\u002fb?sig=SENTINEL' | bash "$dir/redact-journal.sh")
if grep -Fq 'SENTINEL' <<< "$redacted"; then
  printf 'journal redaction leaked the sentinel:\n%s\n' "$redacted" >&2
  exit 1
fi
expected=$(printf '%s\n' 'https://h.invalid/blob?REDACTED' 'https://h.invalid/a\u002fb?REDACTED')
if [ "$redacted" != "$expected" ]; then
  printf 'journal redaction changed the escaped URLs:\n%s\n' "$redacted" >&2
  exit 1
fi
printf 'escaped URL redaction passed:\n%s\n' "$redacted"
