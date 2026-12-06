#!/usr/bin/env bash
set -euo pipefail

# Capture tags from the rename to Kedgr on. An earlier tag has another module
# path and command directory, which this script does not build.

if [ "$#" -ne 1 ]; then
  echo "usage: $0 TAG" >&2
  exit 2
fi
tag=$1
root=$(git rev-parse --show-toplevel)
commit=$(git -C "$root" rev-parse --verify "refs/tags/$tag^{commit}")
releases="$root/internal/api/testdata/releases"
dest="$releases/$tag"
if [ -e "$dest" ]; then
  echo "release corpus already exists: $dest" >&2
  exit 1
fi
mkdir -p "$releases"
tmp=$(mktemp -d "$releases/.capture.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/tree" "$tmp/stage"
git -C "$root" archive "$commit" | tar -x -C "$tmp/tree"
cp "$root/internal/cli/release_api_capture_test.go" "$tmp/tree/internal/cli/"
python3 - "$tmp/tree/internal/cli/deploy.go" <<'PY'
from pathlib import Path
import sys
path = Path(sys.argv[1])
source = path.read_text(encoding="utf-8")
if "var newDeploymentHTTPClient = agentclient.NewHTTPClient" not in source:
    old = "client := agentclient.NewHTTPClient()"
    if source.count(old) != 1 or source.count("func runDeployment(") != 1:
        raise SystemExit("cannot identify the tagged deployment client construction")
    source = source.replace(old, "client := newDeploymentHTTPClient()", 1)
    source = source.replace("func runDeployment(", "var newDeploymentHTTPClient = agentclient.NewHTTPClient\n\nfunc runDeployment(", 1)
    path.write_text(source, encoding="utf-8")
else:
    if source.count("client := newDeploymentHTTPClient()") != 1:
        raise SystemExit("cannot identify the tagged deployment client factory call")
PY
(
  cd "$tmp/tree"
  KEDGR_RELEASE_CAPTURE_DIR="$tmp/stage" KEDGR_RELEASE_CAPTURE_TAG="$tag" KEDGR_RELEASE_CAPTURE_COMMIT="$commit" \
  GOTOOLCHAIN=local GOWORK=off GOFLAGS=-mod=mod GOPROXY=off GONOPROXY=none GOPRIVATE= GOSUMDB=off \
    go test -count=1 -ldflags "-X kedgr/internal/version.Version=$tag" ./internal/cli -run '^TestCaptureReleaseAPI$' -v
)
python3 - "$tmp/stage" "$tag" "$commit" <<'PY'
import json
from pathlib import Path
import sys
stage = Path(sys.argv[1])
source = json.loads((stage / "source.json").read_text(encoding="utf-8"))
expected = {"cli-deploy.golden", "agent-accepted.golden", "agent-events.golden", "agent-operation.golden", "agent-held.golden", "agent-bad-request.golden", "agent-forbidden.golden"}
rows = source["artifacts"]
if source["tag"] != sys.argv[2] or source["commit"] != sys.argv[3] or len(rows) != len(expected) or {r["file"] for r in rows} != expected:
    raise SystemExit("invalid staged provenance")
if {p.name for p in stage.iterdir()} != expected | {"source.json"} or any(not (stage / n).read_bytes() for n in expected):
    raise SystemExit("invalid staged bodies")
PY
# -T prevents a concurrent capture from nesting this corpus in an existing one.
mv -T -n "$tmp/stage" "$dest"
if [ -e "$tmp/stage" ]; then
  echo "release corpus already exists: $dest" >&2
  exit 1
fi
echo "published $dest"
