#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 1 ] || { [ "$1" != tag ] && [ "$1" != keys ]; }; then
  printf '%s\n' 'usage: previous-release-keys.sh tag' '       previous-release-keys.sh keys' >&2
  exit 2
fi

# HEAD may already carry the tag being released; only its ancestors count.
tag=$(git tag --merged HEAD^ --sort=-version:refname |
  awk '/^v[0-9]+\.[0-9]+\.[0-9]+$/ && !found { print; found = 1 }')
if [ -z "$tag" ]; then
  exit 0
fi
if [ "$1" = tag ]; then
  printf '%s\n' "$tag"
  exit 0
fi

path=internal/releasesig/releasesig.go
entry=$(git ls-tree --full-tree "$tag" -- "$path")
if [ -z "$entry" ]; then
  exit 0
fi
if [ -z "${RELEASESIGN:-}" ]; then
  echo "RELEASESIGN is not set to the release signing tool" >&2
  exit 1
fi
git show "$tag:$path" | "$RELEASESIGN" embedded-keys
