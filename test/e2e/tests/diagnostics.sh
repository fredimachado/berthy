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
export FAIL_CAPTURE=1
fail capture "diagnostics: berthy diagnostics 11111111111111111111111111111111 -e stage --project shop"
[ "$E2E_FAILS" -eq 3 ]
[ "$(wc -l <"$tmp/calls")" -eq 2 ]
echo 'Diagnostic capture passed.'
