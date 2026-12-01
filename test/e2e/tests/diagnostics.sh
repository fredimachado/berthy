#!/bin/bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export E2E_ROOT=$tmp PROJECT=shop ENVN=stage
mkdir -p "$tmp/bin" "$tmp/logs"
cat >"$tmp/bin/berthy" <<'STUB'
#!/bin/bash
printf '%s\n' "$*" >>"$E2E_ROOT/calls"
if [ "${FAIL_CAPTURE:-0}" = 1 ]; then exit 1; fi
printf '{"diagnostics":[]}\n'
STUB
chmod +x "$tmp/bin/berthy"
. "$root/test/e2e/lib.sh"
id=0123456789abcdef0123456789abcdef
out=$'failed\ndiagnostics: berthy diagnostics '"$id"' -e other --project store'
expect_code failure 0 1 "$out"
expect_contains repeated "$out" missing
[ "$(wc -l <"$tmp/calls")" -eq 1 ]
[ "$(cat "$tmp/calls")" = "diagnostics -e other --config $tmp/run/admin.json $id --project store --json" ]
[ "$(cat "$tmp/logs/diagnostics-$id.json")" = '{"diagnostics":[]}' ]
eq_id=22222222222222222222222222222222
eq_out=$'failed\ndiagnostics: berthy diagnostics '"$eq_id"' -e stage --project shop'
expect_eq equality expected "$eq_out"
last=$(tail -n 1 "$tmp/calls")
if [ "$last" != "diagnostics -e stage --config $tmp/run/admin.json $eq_id --project shop --json" ]; then
  printf 'expect_eq captured wrong arguments: %s\n' "$last" >&2
  exit 1
fi
[ "$(cat "$tmp/logs/diagnostics-$eq_id.json")" = '{"diagnostics":[]}' ]
export FAIL_CAPTURE=1
fail capture "diagnostics: berthy diagnostics 11111111111111111111111111111111 -e stage --project shop"
[ "$E2E_FAILS" -eq 4 ]
[ "$(wc -l <"$tmp/calls")" -eq 3 ]
cat >"$tmp/bin/docker" <<'STUB'
#!/bin/bash
shift 2
case "$1" in
  service) call=service ;;
  ps) call=ps ;;
  inspect) call=inspect ;;
  *) exit 1 ;;
esac
printf '%s\n' "$call" >>"$E2E_ROOT/docker-calls"
if [ "$call" = "$STALL" ]; then read -r unused <"$FIFO"; fi
case "$call" in
  service) echo 'fixture task list' ;;
  ps) echo container ;;
  inspect) echo '{"Running":true,"Health":{"Status":"healthy"}}' ;;
esac
STUB
chmod +x "$tmp/bin/docker"
mkfifo "$tmp/stall"
export FIFO=$tmp/stall DOCKER_BIN=$tmp/bin/docker
cat >"$tmp/run-adoption-failure.sh" <<'STUB'
#!/bin/bash
set -euo pipefail
. "$REPO/test/e2e/lib.sh"
adopted_app=app adopted_digest=digest adopted_service=service
adm() { echo 'original adoption failure'; return 1; }
die() { printf 'reported: %s\n' "$2"; exit 42; }
STUB
sed -n '/^if ! out=$(adm deploy "\$adopted_app"/,/^expect_contains .adoption succeeds/{ /^expect_contains /d; p; }' \
  "$root/test/e2e/scenarios/58-uptime-health.sh" >>"$tmp/run-adoption-failure.sh"
export REPO=$root
status=0
result=$(STALL=none timeout 20s bash "$tmp/run-adoption-failure.sh" 2>&1) || status=$?
if [ "$status" -ne 42 ] || [[ $result != *'reported: original adoption failure'* ]]; then
  printf 'successful capture prevented failure reporting (exit %s): %s\n' "$status" "$result" >&2
  exit 1
fi
if [ ! -f "$LOG/uptime-adoption-service-ps.txt" ] ||
   [ "$(cat "$LOG/uptime-adoption-service-ps.txt")" != 'fixture task list' ]; then
  echo 'successful capture did not save the fixture task list' >&2
  exit 1
fi
if [ ! -f "$LOG/uptime-adoption-container-state.jsonl" ] ||
   [ "$(cat "$LOG/uptime-adoption-container-state.jsonl")" != '{"Running":true,"Health":{"Status":"healthy"}}' ]; then
  echo 'successful capture did not save the fixture container state' >&2
  exit 1
fi
for call in service ps inspect; do
  rm -f "$tmp/docker-calls"
  status=0
  result=$(STALL=$call timeout 20s bash "$tmp/run-adoption-failure.sh" 2>&1) || status=$?
  if ! grep -Fxq "$call" "$tmp/docker-calls"; then
    printf 'stalled %s capture was not entered\n' "$call" >&2
    exit 1
  fi
  if [ "$status" -ne 42 ] || [[ $result != *'reported: original adoption failure'* ]]; then
    printf 'stalled %s capture prevented failure reporting (exit %s): %s\n' "$call" "$status" "$result" >&2
    exit 1
  fi
done
echo 'Diagnostic capture passed.'
