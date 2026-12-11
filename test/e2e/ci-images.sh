#!/bin/bash
set -euo pipefail

images=(
  'nginx sha256:7fc0fb4af7bf006aeb31aea88069976060f8f0a0a86b667126742cc17f4e31ae nginx:alpine'
  'debian sha256:268fb24c39bca92d326dd83ea3abebe4a3f7751c804ffef23bb6d857dd343ff8 debian:12'
  'registry sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373 registry:2 registry:2.8.3'
  'postgres sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73 postgres:17-alpine'
  'redis sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe redis:7-alpine'
  'alpine sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc alpine:3.20'
)

for entry in "${images[@]}"; do
  read -r -a fields <<< "$entry"
  source="mirror.gcr.io/library/${fields[0]}@${fields[1]}"
  err=
  pulled=
  attempt=1
  while [ "$attempt" -le 3 ]; do
    if err=$("${DOCKER_BIN:-docker}" pull "$source" 2>&1 >/dev/null); then
      err=
      pulled=1
      break
    fi
    if [ "$attempt" -lt 3 ]; then
      sleep "${E2E_PULL_RETRY_DELAY:-5}"
    fi
    attempt=$((attempt + 1))
  done
  if [ -z "$pulled" ]; then
    if [ -n "$err" ]; then
      printf '%s\n' "$err" >&2
    fi
    echo "e2e images unavailable from mirror.gcr.io: ${fields[2]}" >&2
    exit 1
  fi
  echo "pulled $source"
  for tag in "${fields[@]:2}"; do
    "${DOCKER_BIN:-docker}" tag "$source" "$tag"
    echo "tagged $source as $tag"
  done
done
