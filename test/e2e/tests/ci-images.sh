#!/bin/bash
set -euo pipefail
DIR=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export CALLS=$tmp/calls DOCKER_BIN=$tmp/docker
cat > "$DOCKER_BIN" <<'DOCKER'
#!/bin/bash
printf '%s\n' "$*" >> "$CALLS"
if [ "${FAIL_PULL:-}" = 1 ] && [ "$1" = pull ]; then
  echo 'registry error' >&2
  exit 1
fi
DOCKER
chmod +x "$DOCKER_BIN"
bash "$DIR/ci-images.sh" > "$tmp/output"
[ "$(grep -c '^pull mirror.gcr.io/library/.*@sha256:' "$CALLS")" -eq 4 ]
[ "$(grep '^pull ' "$CALLS" | sort -u | wc -l)" -eq 4 ]
[ "$(grep -c '^tag ' "$CALLS")" -eq 5 ]
for tag in nginx:alpine debian:12 registry:2 registry:2.8.3 postgres:17-alpine; do
  grep -q "^tag mirror.gcr.io/library/.*@sha256:.* $tag$" "$CALLS"
done
: > "$CALLS"
if FAIL_PULL=1 bash "$DIR/ci-images.sh" > "$tmp/output" 2>&1; then
  echo 'Mirror failure succeeded' >&2; exit 1
fi
[ "$(wc -l < "$tmp/output")" -eq 1 ]
grep -q '^e2e images unavailable from mirror.gcr.io: ' "$tmp/output"
[ "$(wc -l < "$CALLS")" -eq 1 ]
echo 'Mirror image preparation passed.'
