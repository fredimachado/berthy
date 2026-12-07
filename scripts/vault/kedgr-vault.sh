#!/bin/sh
# kedgr-vault: keep copies of Kedgr key files and secrets in a Bitwarden vault.
# Layout: docs/user-guide.md "Copy the key to a Bitwarden vault".
set -eu

# Inherited shell variables keep their export attribute. Clear them before
# assignment, along with the variables that change bw's output and exit code.
unset value pasted bw_in bw_out bw_code bw_step bw_msg encoded item_json item_compact found_item found_count \
  note_json note_err note_id note_step folder_id folder_err field_status project work \
  environment folder no_folder key_dir key_path key_file key_project key_env key_size bw_checked bw_checked_id shape_step shape_filter \
  folder_matches folder_count env_project env_name key_status attachment_matches attachment_count download_path cmp_code failed \
  name registry note kedgr_json kedgr_code field_out nl cr \
  LC_ALL BW_CLEANEXIT BW_RESPONSE BW_RAW BW_PRETTY BW_QUIET
LC_ALL=C
export LC_ALL
nl='
'
cr=$(printf '\r')

work=''
trap '
  if [ -n "$work" ] && { ! rm -rf "$work" 2>/dev/null || [ -e "$work" ] || [ -L "$work" ]; }; then
    die "could not remove the private temporary folder $work: delete it by hand"
  fi
' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

usage() {
  printf '%s\n' 'usage: kedgr-vault keys [--project PROJECT] [-e ENV] [--folder NAME | --no-folder]' \
    '     kedgr-vault secret new NAME -e ENV [--paste | [--format hex|alnum] [--bytes N]] [--registry HOST] [--replace] [--folder NAME | --no-folder]' \
    '     kedgr-vault secret from-vault NAME -e ENV [--registry HOST]'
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

require_kedgr() {
  command -v kedgr >/dev/null 2>&1 || die 'kedgr is not on PATH: install the Kedgr CLI'
}

make_work() {
  work=$(mktemp -d "${TMPDIR:-/tmp}/kedgr-vault.XXXXXX" 2>/dev/null) || die 'could not make a private temporary folder'
  case "$work" in
    /*) ;;
    *) work=$(pwd -P)/$work ;;
  esac
}

valid_key_name() {
  # Reject newlines before grep tests the complete name.
  case "$1" in *[!a-z0-9_.-]*) return 1 ;; esac
  printf '%s\n' "$1" |
    grep -Eq '^kedgr\.[a-z0-9][a-z0-9_-]{0,62}\.[a-z0-9][a-z0-9-]{0,62}\.[0-9a-f]{16}\.key$'
}

key_scope() {
  key_project=${1#kedgr.}
  key_env=${key_project#*.}
  key_project=${key_project%%.*}
  key_env=${key_env%%.*}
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
  shape_step=$1 shape_filter=$2
  shift 2
  bw_checked=$(printf '%s' "$bw_out" |
    jq -ces "if length == 1 then .[0] | ($shape_filter) else empty end" "$@" 2>/dev/null) && return 0
  bw_msg="bw could not $shape_step (unexpected output)"
  return 1
}

bw_id() {
  bw_checked_id=$(printf '%s' "$2" |
    jq -er "$3"' | select(type == "string" and test("\\A[0-9A-Za-z][0-9A-Za-z-]*\\z"))' 2>/dev/null) && return 0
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

bw_create() {
  bw_call 'encode the request' encode || return 1
  if [ -z "$bw_out" ]; then
    bw_msg='bw could not encode the request (unexpected output)'
    return 1
  fi
  bw_in=$bw_out
  bw_call "$@"
}

list_matches() {
  if [ "$1" = folders ]; then
    bw_call 'list folders' list folders || return 1
  else
    bw_call 'list items' list items --search "$2" ${3:+"$3"} || return 1
  fi
  # shellcheck disable=SC2016 # jq expands $name from --arg.
  bw_shape "list $1" 'select(type == "array" and all(.[]; type == "object" and
    (.name | type) == "string" and
    ((.id | type) == "string" or ($kind == "folders" and has("id") and .id == null))))
    | map(select(($kind != "folders" or (.id != null and .id != "")) and .name == $name))' --arg kind "$1" --arg name "$2"
}

find_items() {
  list_matches items "$@" || return 1
  found_count=$(printf '%s' "$bw_checked" | jq 'length')
  found_item=$(printf '%s' "$bw_checked" | jq -c '.[0]')
}

note_eligible() {
  printf '%s' "$found_item" | jq -e '.type == 2 and .organizationId == null' >/dev/null
}

resolve_folder() {
  [ -z "$folder_err" ] || return 1
  [ -z "$folder_id" ] || return 0
  if [ "$no_folder" = true ]; then
    folder_id=null
    return 0
  fi
  if ! list_matches folders "$folder"; then
    folder_err=$bw_msg
    return 1
  fi
  folder_matches=$bw_checked
  folder_count=$(printf '%s' "$folder_matches" | jq 'length')
  case "$folder_count" in
    0)
      bw_in=$(jq -nc --arg name "$folder" '{name: $name}')
      if ! bw_create 'create the folder' create folder ||
        ! bw_shape 'create the folder' 'select(type == "object" and (.id | type) == "string") | .id' ||
        ! bw_id 'create the folder' "$bw_checked" '.'; then
        folder_err=$bw_msg
        return 1
      fi
      ;;
    1)
      if ! bw_id 'list folders' "$folder_matches" '.[0].id'; then
        folder_err=$bw_msg
        return 1
      fi
      ;;
    *) folder_err="the vault has $folder_count folders named \"$folder\""; return 1 ;;
  esac
  folder_id="\"$bw_checked_id\""
}

create_note() {
  bw_in=$(jq -nc --arg name "$1" --arg notes "$2" --argjson folder "$folder_id" '
    {organizationId: null, folderId: $folder, type: 2, name: $name, notes: $notes,
     favorite: false, fields: [], login: null, secureNote: {type: 0},
     card: null, identity: null, reprompt: 1}')
  if ! bw_create 'create the note' create item ||
    ! bw_shape 'create the note' 'select(type == "object" and (.id | type) == "string")' ||
    ! bw_id 'create the note' "$bw_checked" '.id'; then
    note_err=$bw_msg
    return 1
  fi
  note_json=$bw_checked note_id=$bw_checked_id note_step='create the note'
}

resolve_env_note() {
  set -- "$1/$2" "kedgr $1/$2 key"
  note_json='' note_err=''
  if ! find_items "$2"; then
    note_err=$bw_msg
    return 1
  fi
  case "$found_count" in
    0)
      if ! find_items "$2" --archived; then
        note_err=$bw_msg
        return 1
      fi
      if [ "$found_count" -ne 0 ]; then
        note_err="the vault item \"$2\" is archived: unarchive it, then run this again"
        return 1
      fi
      if ! resolve_folder; then
        note_err=$folder_err
        return 1
      fi
      create_note "$2" "Encryption key copies for the Kedgr environment $1. Each attachment is one key; the part of its name before .key is the key ID. Keep every attachment: backups and state snapshots need the key they were made with. To rebuild a server, download the attachment and pass it to kedgr setup with --key-file."
      ;;
    1)
      if ! note_eligible; then
        note_err="the vault item \"$2\" is not a personal Secure Note"
        return 1
      fi
      if ! bw_id 'list items' "$found_item" '.id'; then
        note_err=$bw_msg
        return 1
      fi
      note_json=$found_item note_id=$bw_checked_id note_step='list items'
      ;;
    *) note_err="the vault has $found_count items named \"$2\""; return 1 ;;
  esac
}

find_attachments() {
  attachment_matches=$(printf '%s' "$note_json" | jq -ce --arg file "$1" '
    (if .attachments == null then [] else .attachments end) |
    select(type == "array" and all(.[]; type == "object" and
      (.fileName | type) == "string" and (.id | type) == "string")) |
    map(select(.fileName == $file))' 2>/dev/null) || {
    bw_msg='bw could not attach the file (unexpected output)'
    return 1
  }
  attachment_count=$(printf '%s' "$attachment_matches" | jq 'length')
}

verify_attachment() {
  download_path=$work/$2
  bw_id "$note_step" "$attachment_matches" '.[0].id' || return 1
  if ! bw_call "download the vault's copy" get attachment "$bw_checked_id" --itemid "$note_id" --output "$download_path"; then
    rm -f "$download_path" 2>/dev/null || :
    return 1
  fi
  if [ ! -f "$download_path" ]; then
    rm -f "$download_path" 2>/dev/null || :
    bw_msg="bw could not download the vault's copy (unexpected output)"
    return 1
  fi
  cmp_code=0
  cmp -s "$1" "$download_path" 2>/dev/null || cmp_code=$?
  rm -f "$download_path" 2>/dev/null || :
  case "$cmp_code" in
    0) return 0 ;;
    1) bw_msg="the vault's copy differs from this file: delete that attachment in the vault, then run this again" ;;
    *) bw_msg="could not compare the vault's copy with this file" ;;
  esac
  return 1
}

save_attachment() {
  if [ -n "$note_err" ]; then
    bw_msg=$note_err
    return 1
  fi
  find_attachments "$2" || return 1
  key_status='already saved'
  if [ "$attachment_count" -eq 0 ]; then
    bw_call 'attach the file' create attachment --file "$1" --itemid "$note_id" &&
      bw_shape 'attach the file' 'select(type == "object" and (.id | type) == "string" and (.attachments | type) == "array")' &&
      bw_id 'attach the file' "$bw_checked" '.id' || return 1
    note_json=$bw_checked note_id=$bw_checked_id note_step='attach the file'
    find_attachments "$2" || return 1
    if [ "$attachment_count" -eq 0 ]; then
      bw_msg='bw could not attach the file (unexpected output)'
      return 1
    fi
    key_status=saved
  fi
  if [ "$attachment_count" -gt 1 ]; then
    bw_msg="the note has $attachment_count attachments named $2"
    return 1
  fi
  verify_attachment "$@"
}

save_key() {
  if save_attachment "$@"; then
    printf '%s: %s\n' "$2" "$key_status"
  else
    printf '%s: not saved: %s\n' "$2" "$bw_msg"
    return 1
  fi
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
  set --
  for key_path in "$key_dir"/kedgr.*.key; do
    [ -f "$key_path" ] && [ ! -L "$key_path" ] || continue
    key_file=${key_path##*/}
    valid_key_name "$key_file" || continue
    key_scope "$key_file"
    [ -z "$project" ] || [ "$project" = "$key_project" ] || continue
    [ -z "$environment" ] || [ "$environment" = "$key_env" ] || continue
    set -- "$@" "$key_path"
  done
  [ "$#" -gt 0 ] || die "no key copies to save in $key_dir"
  make_work
  require_unlocked
  folder=${folder:-Kedgr}
  folder_id='' folder_err='' env_project='' env_name='' failed=0
  for key_path do
    key_file=${key_path##*/}
    if ! key_size=$(wc -c 2>/dev/null <"$key_path") || [ "$key_size" -ne 32 ]; then
      printf '%s: not saved: not 32 bytes\n' "$key_file"
      failed=1
      continue
    fi
    key_scope "$key_file"
    if [ "$env_project" != "$key_project" ] || [ "$env_name" != "$key_env" ]; then
      env_project=$key_project env_name=$key_env
      resolve_env_note "$key_project" "$key_env" || :
    fi
    save_key "$key_path" "$key_file" || failed=1
  done
  exit "$failed"
}

# check_name NAME refuses what Kedgr's api.CheckSecretName refuses, with Kedgr's text for TUNNEL_TOKEN.
check_name() {
  case "$1" in
    TUNNEL_TOKEN) usage_error 'TUNNEL_TOKEN is reserved for managed ingress' ;;
    ''|[!A-Za-z_]*|*[!A-Za-z0-9_]*) usage_error 'invalid secret name' ;;
  esac
}

# kedgr_project ENV sets project as kedgr resolves it for other commands. kedgr's stderr passes through.
kedgr_project() {
  if kedgr_json=$(kedgr context current -e "$1" --json) &&
    project=$(printf '%s' "$kedgr_json" | jq -r '.project.value | select(type == "string")' 2>/dev/null); then
    case "$project" in
      ''|[!a-z0-9]*|*[!a-z0-9_-]*) ;;
      *) [ "${#project}" -gt 63 ] || return 0 ;;
    esac
  fi
  die "kedgr could not choose the project for -e $1: run this from the project folder"
}

# field_value ITEM_JSON NAME sets field_status to "ok" and value, or to "count N" when N fields
# have that name. jq ends an ok value with a dot so command substitution cannot strip its newlines.
field_value() {
  # shellcheck disable=SC2016 # jq expands $n from --arg.
  field_out=$(printf '%s' "$1" | jq -r --arg n "$2" '
    [(.fields // []) | if type == "array" then .[] else error end |
      if type == "object" then select(.name == $n) else error end] |
    if length != 1 then "count \(length)"
    else .[0].value | if . == null then "" else . end |
      if type == "string" then "ok\n\(.)." else error end end' 2>/dev/null) || {
    bw_msg='bw could not list items (unexpected output)'
    return 1
  }
  field_status=${field_out%%"$nl"*}
  if [ "$field_status" = ok ]; then
    value=${field_out#ok"$nl"}
    value=${value%.}
  fi
  field_out=''
}

# check_value LABEL refuses an empty value, a line break, and more than Kedgr's api.MaxSecretValue.
check_value() {
  case "$value" in
    '') die "$1 is empty" ;;
    *"$cr"*|*"$nl"*) die "$1 has a line break: a Compose app cannot take one" ;;
  esac
  # LC_ALL=C makes this a byte count.
  [ "${#value}" -le 65536 ] || die "$1 is longer than 65536 bytes"
}

# send_to_kedgr NAME pipes value to kedgr secret set and sets kedgr_code. kedgr's output passes through.
send_to_kedgr() {
  set -- secret set "$1" -e "$environment" --project "$project"
  [ -z "$registry" ] || set -- "$@" --registry "$registry"
  kedgr_code=0
  printf '%s' "$value" | kedgr "$@" || kedgr_code=$?
}

secret_from_vault_main() {
  name='' environment='' registry=''
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h|--help|help) usage; exit 0 ;;
      -e|--registry)
        case "${2-}" in
          # A flag in the value's place means the value is missing.
          ''|-*) usage_error "$1 needs a value" ;;
        esac
        if [ "$1" = -e ]; then
          [ -z "$environment" ] || usage_error '-e was given twice'
          case "$2" in
            [!a-z0-9]*|*[!a-z0-9-]*) usage_error 'invalid environment' ;;
          esac
          [ "${#2}" -le 63 ] || usage_error 'invalid environment'
          environment=$2
        else
          [ -z "$registry" ] || usage_error '--registry was given twice'
          registry=$2
        fi
        shift 2
        ;;
      -*) usage_error 'unknown argument for secret from-vault' ;;
      *)
        [ -z "$name" ] || usage_error 'unknown argument for secret from-vault'
        check_name "$1"
        name=$1
        shift
        ;;
    esac
  done
  [ -n "$name" ] || usage_error 'expected a secret name'
  [ -n "$environment" ] || usage_error '-e is required'
  require_bw
  require_jq
  require_kedgr
  kedgr_project "$environment"
  make_work
  require_unlocked
  note="kedgr $project/$environment secrets"
  find_items "$note" || die "$bw_msg"
  case "$found_count" in
    0) die "the vault has no item named \"$note\"" ;;
    1) note_eligible || die "the vault item \"$note\" is not a personal Secure Note" ;;
    *) die "the vault has $found_count items named \"$note\"" ;;
  esac
  field_value "$found_item" "$name" || die "$bw_msg"
  case "$field_status" in
    ok) ;;
    'count 0') die "$name is not in \"$note\"" ;;
    *) die "\"$note\" has ${field_status#count } fields named $name" ;;
  esac
  check_value "the vault's value of $name"
  send_to_kedgr "$name"
  [ "$kedgr_code" -eq 0 ] || die "kedgr secret set failed with exit $kedgr_code"
  exit 0
}

case "${1-}" in
  -h|--help|help) usage; exit 0 ;;
  keys) shift; keys_main "$@" ;;
  secret)
    shift
    case "${1-}" in
      -h|--help|help) usage; exit 0 ;;
      from-vault) shift; secret_from_vault_main "$@" ;;
      '') usage_error 'expected a secret command' ;;
      *) usage_error 'unknown secret command' ;;
    esac
    ;;
  '') usage_error 'expected a command' ;;
  *) usage_error 'unknown command' ;;
esac
