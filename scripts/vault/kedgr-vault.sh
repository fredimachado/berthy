#!/bin/sh
# kedgr-vault: copy Kedgr key files to a Bitwarden vault.
# Layout: docs/user-guide.md "Copy the key to a Bitwarden vault".
set -eu

# Inherited shell variables keep their export attribute. Clear them before
# assignment, along with the variables that change bw's output and exit code.
unset value pasted bw_in bw_out bw_code bw_step bw_msg encoded item_json item_compact found_item found_count \
  note_json note_err note_id folder_id folder_err field_status project work \
  environment folder no_folder key_dir key_path bw_checked LC_ALL BW_CLEANEXIT BW_RESPONSE BW_RAW BW_PRETTY BW_QUIET
LC_ALL=C
export LC_ALL

work=''
trap '[ -z "$work" ] || rm -rf "$work"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

usage() {
  printf '%s\n' 'usage: kedgr-vault keys [--project PROJECT] [-e ENV] [--folder NAME | --no-folder]'
}

usage_error() {
  printf 'kedgr-vault: %s\n' "$1" >&2
  usage >&2
  exit 2
}

die() {
  printf 'kedgr-vault: %s\n' "$1" >&2
  exit 1
}

require_bw() {
  command -v bw >/dev/null 2>&1 || die 'bw is not on PATH: install the Bitwarden CLI'
}

require_jq() {
  command -v jq >/dev/null 2>&1 || die 'jq is not on PATH: the sh script needs jq'
}

have_key_copy() {
  for key_path in "$key_dir"/kedgr.*.key; do
    [ -f "$key_path" ] && [ ! -L "$key_path" ] || continue
    # Reject newlines before grep tests the complete name.
    case "${key_path##*/}" in *[!a-z0-9_.-]*) continue ;; esac
    if printf '%s\n' "${key_path##*/}" |
      grep -Eq '^kedgr\.[a-z0-9][a-z0-9_-]{0,62}\.[a-z0-9][a-z0-9-]{0,62}\.[0-9a-f]{16}\.key$'; then
      return 0
    fi
  done
  return 1
}

backfill_exit() {
  printf '%s\n' 'kedgr-vault: bw failed with KeyIdBackfillError: this bw calls an endpoint that Vaultwarden does not serve yet (dani-garcia/vaultwarden#7750).' >&2
  die 'use bw 2026.8.0 with Vaultwarden until it does.'
}

locked_exit() { die 'the vault is locked: unlock it with bw, set BW_SESSION, then run this again'; }
not_logged_in_exit() { die 'bw is not logged in: log in and unlock with bw, set BW_SESSION, then run this again'; }

# bw_call STEP ARGS... reads bw_in and sets bw_out, or sets bw_msg and returns 1.
bw_call() {
  bw_step=$1; shift; bw_code=0
  bw_out=$(printf '%s' "$bw_in" | bw --nointeraction "$@" 2>"$work/bw.err") || bw_code=$?
  bw_in=''
  [ "$bw_code" -ne 0 ] || return 0
  if grep -q -F -e KeyIdBackfillError -e 'API call failed during user key id backfill' "$work/bw.err"; then backfill_exit; fi
  if grep -q -F 'Vault is locked.' "$work/bw.err"; then locked_exit; fi
  if grep -q -F 'You are not logged in.' "$work/bw.err"; then not_logged_in_exit; fi
  if grep -q -F 'Premium status is required to use this feature.' "$work/bw.err"; then
    bw_msg='the vault needs Premium or an organization for attachments'
    return 1
  fi
  bw_msg="bw could not $bw_step (exit $bw_code)"
  return 1
}

# The filter emits a value only from the expected shape. Keep it in JSON so
# command substitution cannot remove a trailing newline from a status string.
bw_shape() {
  bw_checked=$(printf '%s' "$bw_out" |
    jq -ces "if length == 1 then .[0] | ($2) else empty end" 2>/dev/null) && return 0
  bw_msg="bw could not $1 (unexpected output)"
  return 1
}

require_unlocked() {
  bw_in=''
  bw_call 'report its status' status || die "$bw_msg"
  bw_shape 'report its status' 'select(type == "object" and (.status | type) == "string") | .status' || die "$bw_msg"
  case "$bw_checked" in
    '"unlocked"') ;;
    '"unauthenticated"') not_logged_in_exit ;;
    *) locked_exit ;;
  esac
  bw_call 'sync the vault' sync || die "$bw_msg"
}

keys_main() {
  project='' environment='' folder='' no_folder=false
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h|--help|help) usage; exit 0 ;;
      --project|-e|--folder)
        case "${2-}" in
          ''|--project|-e|--folder|--no-folder|-h|--help|--) usage_error "$1 needs a value" ;;
        esac
        case "$1" in
          --project)
            [ -z "$project" ] || usage_error '--project was given twice'
            case "$2" in
              [!a-z0-9]*|*[!a-z0-9_-]*) usage_error 'invalid project' ;;
            esac
            [ "${#2}" -le 63 ] || usage_error 'invalid project'
            project=$2
            ;;
          -e)
            [ -z "$environment" ] || usage_error '-e was given twice'
            case "$2" in
              [!a-z0-9]*|*[!a-z0-9-]*) usage_error 'invalid environment' ;;
            esac
            [ "${#2}" -le 63 ] || usage_error 'invalid environment'
            environment=$2
            ;;
          --folder)
            [ -z "$folder" ] || usage_error '--folder was given twice'
            [ "$no_folder" = false ] || usage_error '--folder and --no-folder cannot be combined'
            folder=$2
            ;;
        esac
        shift 2
        ;;
      --no-folder)
        [ "$no_folder" = false ] || usage_error '--no-folder was given twice'
        [ -z "$folder" ] || usage_error '--folder and --no-folder cannot be combined'
        no_folder=true
        shift
        ;;
      *) usage_error 'unknown argument for keys' ;;
    esac
  done
  require_bw
  require_jq
  [ -n "${HOME-}" ] || die 'no home folder'
  key_dir="${HOME%/}/.kedgr/keys"
  have_key_copy || die "no key copies to save in $key_dir"
  work=$(mktemp -d 2>/dev/null) || die 'could not make a private temporary folder'
  require_unlocked
  die 'keys is not implemented yet'
}

case "${1-}" in
  -h|--help|help) usage; exit 0 ;;
  keys) shift; keys_main "$@" ;;
  '') usage_error 'expected a command' ;;
  *) usage_error 'unknown command' ;;
esac
