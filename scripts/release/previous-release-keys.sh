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
source=$(git show "$tag:$path")

# Parse only the declaration arguments. Other comments, constants and functions also mention pub:.
printf '%s\n' "$source" | awk '
  /^var Keys/ { found = 1; reading = 1 }
  reading {
    call = call " " $0
    if ($0 ~ /\)\)/) { reading = 0; closed = 1 }
  }
  END {
    if (!found || !closed || !sub(/^[[:space:]]*var Keys[[:space:]]*=[[:space:]]*mustKeys\(parseKeys\(/, "", call) ||
        !sub(/\)\)[[:space:]]*$/, "", call)) {
      print "cannot read the previous release Keys call" > "/dev/stderr"
      exit 1
    }
    while (match(call, /^[[:space:]]*"pub:[A-Za-z0-9+\/=]+"[[:space:]]*,?/)) {
      key = substr(call, 1, RLENGTH)
      sub(/^[[:space:]]*"/, "", key)
      sub(/"[[:space:]]*,?$/, "", key)
      # A 32-byte key has 43 base64 digits, two zero padding bits, then one equals sign.
      if (length(key) != 48 || key !~ /^pub:[A-Za-z0-9+\/]+[AEIMQUYcgkosw048]=$/) {
        print "cannot read a 32-byte public key from the previous release Keys call" > "/dev/stderr"
        exit 1
      }
      keys = keys key "\n"
      call = substr(call, RLENGTH + 1)
    }
    if (keys == "" || call !~ /^[[:space:]]*$/) {
      print "cannot read public keys from the previous release Keys call" > "/dev/stderr"
      exit 1
    }
    printf "%s", keys
  }
'
