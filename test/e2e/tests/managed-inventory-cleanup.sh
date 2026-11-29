#!/bin/bash
# Exercise scenario 83 cleanup without a Docker daemon.
set -uo pipefail
scenario=$(cd "$(dirname "$0")/../scenarios" && pwd)/83-managed-inventory.sh
eval "$(sed -n '/^cleanup_inventory() {/,/^trap cleanup_inventory EXIT/{ /^trap /d; p; }' "$scenario")"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
owner=run-marker
foreign=foreign
similar=similar
foreign_project=project

d() {
  printf '%s\n' "$*" >> "$tmp/calls"
  case "$1 $2" in
    'service ls') [ "$failure" != service-list ] || return 1; printf '%s\n' svc-id ;;
    'ps -aq') [ "$failure" != container-list ] || return 1; printf '%s\n' container-id ;;
    'service rm') [ "$failure" != service-remove ] ;;
    'rm -f') [ "$failure" != container-remove ] ;;
    *) return 1 ;;
  esac
}

check() {
  local failure=$1 prior=$2 expected=$3 status
  : > "$tmp/calls"
  (trap cleanup_inventory EXIT; exit "$prior") >/dev/null 2>&1
  status=$?
  if [ "$status" -ne "$expected" ]; then
    printf 'cleanup %s after exit %s: got %s, want %s\n' "$failure" "$prior" "$status" "$expected" >&2
    return 1
  fi
  if ! grep -Fxq "service ls -q --filter label=berthy.e2e.fixture=$owner" "$tmp/calls" ||
     ! grep -Fxq "ps -aq --filter label=berthy.e2e.fixture=$owner" "$tmp/calls"; then
    echo 'cleanup did not list both fixture types by run label' >&2
    return 1
  fi
  if [ "$failure" != service-list ] && ! grep -Fxq "service rm svc-id" "$tmp/calls"; then
    echo "cleanup skipped the fixture service" >&2
    return 1
  fi
  if [ "$failure" != container-list ] && ! grep -Fxq "rm -f container-id" "$tmp/calls"; then
    echo "cleanup skipped the fixture container" >&2
    return 1
  fi
}

check none 0 0 || exit 1
for failure in service-list container-list service-remove container-remove; do
  check "$failure" 0 1 || exit 1
  check "$failure" 7 7 || exit 1
done
printf 'Scenario 83 cleanup checks passed.\n'
