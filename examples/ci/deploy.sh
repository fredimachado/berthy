#!/bin/sh
# Run after checking out the commit and publishing its image.
set -eu
: "${KEDGR_ENV:?set the target environment}"
: "${KEDGR_CONFIG:?set the path to the CLI configuration}"
: "${IMAGE_DIGEST:?set the pushed image sha256 digest}"
: "${KEDGR_TOKEN:?set the scoped deploy token in the runner secret store}"
KEDGR_BIN=${KEDGR_BIN:-kedgr}
APP=${APP:-api}
if ! printf '%s\n' "$IMAGE_DIGEST" | grep -Eq '^sha256:[0-9a-f]{64}$'; then
  printf '%s\n' 'IMAGE_DIGEST must be a sha256 digest' >&2
  exit 2
fi
commit=$(git rev-parse --verify HEAD)
"$KEDGR_BIN" config validate -e "$KEDGR_ENV" --manifest-dir "$PWD"
"$KEDGR_BIN" deploy "$APP" -e "$KEDGR_ENV" --config "$KEDGR_CONFIG" \
  --manifest-dir "$PWD" --version "$IMAGE_DIGEST" --commit "$commit"
