#!/bin/bash
# The fixture ledger must include every app when deploy has no app argument.
set -uo pipefail
go_bin=$(command -v go) || exit 1
test_root=$(mktemp -d) || exit 1
trap 'rm -rf -- "$test_root"' EXIT
export E2E_ROOT=$test_root
. "$(dirname "$0")/../lib.sh"
mkdir -p "$E2E_ROOT/bin" "$MAN"
"$go_bin" build -o "$NAMES_BIN" "$REPO/test/e2e/fixture-names" || exit 1
cat > "$MAN/berthy.yml" <<'YML'
project: shop
network: net
apps:
  web:
    kind: image
    image: alpine
    roles:
      main:
        volumes: ["data:/data"]
  worker:
    kind: image
    image: alpine
    roles:
      main: {}
YML
d() { return 0; }
record_deploy shop prod --lock-wait 2m --manifest-dir "$MAN" || exit 1
printf 'service\tshop-prod-web-main\nvolume\tshop-prod_data\nservice\tshop-prod-worker-main\n' | sort > "$test_root/expected"
sort "$test_root/fixture-objects" > "$test_root/actual"
if ! diff -u "$test_root/expected" "$test_root/actual"; then
  echo 'FAIL: lock-wait deploy did not record every fixture name' >&2
  exit 1
fi
echo 'PASS lock-wait fixture names'
