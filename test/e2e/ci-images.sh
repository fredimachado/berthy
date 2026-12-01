#!/bin/bash
set -euo pipefail

images=(
  'nginx:alpine nginx sha256:7fc0fb4af7bf006aeb31aea88069976060f8f0a0a86b667126742cc17f4e31ae'
  'debian:12 debian sha256:268fb24c39bca92d326dd83ea3abebe4a3f7751c804ffef23bb6d857dd343ff8'
  'registry:2 registry sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373'
  'registry:2.8.3 registry sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373'
  'postgres:17-alpine postgres sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73'
)

for entry in "${images[@]}"; do
  read -r tag name digest <<< "$entry"
  source="mirror.gcr.io/library/$name@$digest"
  if ! "${DOCKER_BIN:-docker}" pull "$source" >/dev/null 2>&1; then
    echo "e2e images unavailable from mirror.gcr.io: $tag" >&2
    exit 1
  fi
  echo "pulled $source"
  "${DOCKER_BIN:-docker}" tag "$source" "$tag"
  echo "tagged $source as $tag"
done
