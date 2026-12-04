#!/bin/bash
# Synthetic checks for scenario 44's secret scan and copy records.
set -euo pipefail
scenario="$(dirname "$0")/scenarios/44-setup-key-copy.sh"
private=$(mktemp -d) || exit 1
trap 'rm -rf "$private"' EXIT
chmod 700 "$private"
eval "$(sed -n '/^record_files() /p; /^record() /p; /^absent() /p' "$scenario")"
# The old grep invocation reports an option error for this valid encoding.
printf '\373\357' > "$private/key"
head -c 30 /dev/zero >> "$private/key"
encoded=$(base64 -w0 "$private/key" | tr '+/' '-_')
printf 'unrelated\n' > "$private/input"
status=0
grep -Fq "$encoded" "$private/input" >/dev/null 2>&1 || status=$?
[ "$status" -eq 2 ] || { echo "old scan did not reproduce" >&2; exit 1; }
absent "$encoded" "$private/input" || { echo "safe scan failed" >&2; exit 1; }
printf '%s\n' "$encoded" > "$private/input"
if absent "$encoded" "$private/input"; then echo "safe scan missed a match" >&2; exit 1; fi
if absent "$encoded" "$private/missing"; then echo "safe scan accepted an error" >&2; exit 1; fi
# The searched value is a secret: it must not appear in grep's arguments, which ps shows.
real_grep=$(command -v grep)
mkdir "$private/bin"
printf '#!/bin/sh\nprintf "%%s\\n" "$*" >> "$GREP_ARGS"\nexec %s "$@"\n' "$real_grep" > "$private/bin/grep"
chmod 700 "$private/bin/grep"
: > "$private/grep-args"
if GREP_ARGS="$private/grep-args" PATH="$private/bin:$PATH" absent "$encoded" "$private/input"; then echo "safe scan missed a match through stdin" >&2; exit 1; fi
GREP_ARGS="$private/grep-args" PATH="$private/bin:$PATH" absent "not-$encoded" "$private/input" || { echo "safe scan through stdin failed" >&2; exit 1; }
[ "$(wc -l < "$private/grep-args")" -eq 2 ] || { echo "safe scan did not run grep" >&2; exit 1; }
case "$(cat "$private/grep-args")" in *"$encoded"*) echo "safe scan put the value on grep's command line" >&2; exit 1;; esac
keys="$private/keys"
mkdir "$keys"
head -c 32 /dev/zero | tr '\000' '\001' > "$keys/a"
head -c 32 /dev/zero > "$keys/b"
record > "$private/original"
{ stat -c '%n %i %y' "$keys/a" "$keys/b" | sort; sha256sum "$keys/a" "$keys/b" | sort; } > "$private/old"
if cmp -s "$private/original" "$private/old"; then echo "old ordering did not reproduce" >&2; exit 1; fi
record_files "$keys/b" "$keys/a" > "$private/new"
cmp -s "$private/original" "$private/new" || { echo "copy record ordering failed" >&2; exit 1; }
# Conversions must reject partial output and failures from every stage.
eval "$(sed -n '/^hex() /p; /^key_forms() {/,/^}/p' "$scenario")"
key_forms "$private/key" 2>/dev/null || { echo "key encoding failed" >&2; exit 1; }
[ "${forms[2]}" = "$encoded" ] || { echo "URL-safe encoding failed" >&2; exit 1; }
[ "${forms[4]}" = "${encoded//=/}" ] || { echo "unpadded encoding failed" >&2; exit 1; }
for broken in od tr base64; do
  if (
    eval "$broken() { printf partial; return 1; }"
    key_forms "$private/key" 2>/dev/null
  ) >/dev/null 2>&1; then
    echo "key encoding accepted a conversion error" >&2; exit 1
  fi
done
for broken in od tr; do
  if (
    eval "$broken() { printf partial; return 1; }"
    hex "$private/input" > "$private/partial" 2>/dev/null
  ) >/dev/null 2>&1; then
    echo "capture conversion accepted an error" >&2; exit 1
  fi
done
# Exercise owner filtering and partial cleanup without a Docker daemon.
(
  export FS_OWNER=our-run FS_HOME="$private/home"
  . "$(dirname "$0")/../fakeserver/fakeserver.sh"
  d() {
    case "$1 $2" in
      'image inspect') return 0 ;;
      'ps -aq')
        case " $* " in *' label=berthy.fakeserver.owner=our-run '*) return 0 ;; *) printf 'foreign-container\n' ;; esac ;;
      'volume inspect')
        case "$*" in
          *'{{index .Labels "berthy.fakeserver.owner"}}'*owned-docker*) printf 'our-run\n' ;;
          *'{{index .Labels "berthy.fakeserver.owner"}}'*) printf 'other-run\n' ;;
          *'{{index .Labels "berthy.fakeserver"}}'*) printf '1\n' ;;
        esac ;;
      'volume rm') printf '%s\n' "${*: -1}" >> "$private/removed" ;;
      *) echo "unexpected mock call" >&2; return 1 ;;
    esac
  }
  ensure_network() { :; }
  ensure_home() { :; }
  if (cmd_start foreign >/dev/null 2>&1); then echo "foreign container was adopted" >&2; exit 1; fi
  cmd_rm foreign >/dev/null 2>&1
  [ ! -e "$private/removed" ] || { echo "foreign volume was removed" >&2; exit 1; }
  cmd_rm owned >/dev/null 2>&1
  [ "$(cat "$private/removed")" = owned-docker ] || { echo "partial fixture cleanup failed" >&2; exit 1; }
)
echo "scenario 44 synthetic regressions passed"
