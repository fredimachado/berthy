#!/bin/sh
# kedgr-vault: copy Kedgr key files to a Bitwarden vault.
# Layout: docs/user-guide.md "Copy the key to a Bitwarden vault".
set -eu

# Inherited shell variables keep their export attribute. Clear them before
# assignment, along with the variables that change bw's output and exit code.
unset value pasted bw_in bw_out bw_code bw_step bw_msg encoded item_json item_compact found_item found_count \
  note_json note_err note_id folder_id folder_err field_status project work \
  environment folder no_folder LC_ALL BW_CLEANEXIT BW_RESPONSE BW_RAW BW_PRETTY BW_QUIET
LC_ALL=C
export LC_ALL

usage() {
  printf '%s\n' 'usage: kedgr-vault keys [--project PROJECT] [-e ENV] [--folder NAME | --no-folder]'
}

usage_error() {
  printf 'kedgr-vault: %s\n' "$1" >&2
  usage >&2
  exit 2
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
  printf '%s\n' 'kedgr-vault: keys is not implemented yet' >&2
  exit 1
}

case "${1-}" in
  -h|--help|help) usage; exit 0 ;;
  keys) shift; keys_main "$@" ;;
  '') usage_error 'expected a command' ;;
  *) usage_error 'unknown command' ;;
esac
