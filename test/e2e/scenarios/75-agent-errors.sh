#!/bin/bash
# Check public API refusals and the recorded failure from an admitted deploy.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

{
  base_manifest
  cat <<YML
network: $NETWORK
registries:
  "$REG":
    username: puller
    password_secret: REGISTRY_PASSWORD_75
YML
} | write_manifest || exit 1

agent="http://$AGENT_LISTEN"
scope_path="/v1/projects/$PROJECT/environments/$ENVN"
manifest_json=$("$BIN" config show -e "$ENVN" --manifest-dir "$MAN" --json) || exit 1

request() {
  printf 'Authorization: Bearer %s\n' "$BERTHY_ADMIN_TOKEN" |
    curl_local --header @- "$@"
}

deploy_body() {
  jq -cn --arg version "$WEB_V1_DIGEST" --arg id "$PROJECT-$ENVN-75-$1" \
    --argjson manifest "$manifest_json" --argjson dry_run "$2" \
    '{app:"web", version:$version, request_id:$id, manifest:$manifest, dry_run:$dry_run}'
}

json_error() {
  jq -c --arg code "$2" --arg message "$3" '. == {code:$code, message:$message}' <<<"$1"
}

body=$(deploy_body preview true) || exit 1
resp=$(request -w '\n%{http_code}' -H 'Content-Type: application/json' --data-binary "$body" "$agent$scope_path/deploys") || exit 1
reply=${resp%$'\n'*}
expect_eq 'dry run refuses the missing registry credential' 400 "${resp##*$'\n'}"
expect_eq 'dry run reports the public registry refusal' true \
  "$(json_error "$reply" operation_failed 'registry credential unavailable for image host')"

body=$(deploy_body admitted false) || exit 1
resp=$(request -w '\n%{http_code}' -H 'Content-Type: application/json' --data-binary "$body" "$agent$scope_path/deploys") || exit 1
status=${resp##*$'\n'}
reply=${resp%$'\n'*}
expect_eq 'deploy is admitted' 202 "$status"
[ "$status" = 202 ] || finish
op=$(jq -er '.operation_id | strings | select(length > 0)' <<<"$reply") || exit 1
events_url=$(jq -er '.events_url | strings' <<<"$reply") || exit 1
expect_eq 'admission points to the operation stream' "$scope_path/operations/$op/events" "$events_url"
[ "$events_url" = "$scope_path/operations/$op/events" ] || finish

events=$(request --fail --max-time 60 "$agent$events_url") || exit 1
terminal=$(awk '/^event: terminal$/ { terminal=1; next } terminal && /^data: / { print substr($0, 7); terminal=0 }' <<<"$events")
expect_eq 'terminal SSE reports the preflight failure' true \
  "$(jq -cs --arg id "$op" 'length == 1 and (.[0] | .status == "failed" and .operation.id == $id and .operation.state == "failed" and .operation.error == "deployment preflight failed")' <<<"$terminal")"
reply=$(request --fail "$agent$scope_path/operations/$op") || exit 1
expect_eq 'operation GET reports the preflight failure' true \
  "$(jq -c --arg id "$op" '.id == $id and .state == "failed" and .error == "deployment preflight failed"' <<<"$reply")"

missing="$PROJECT-$ENVN-75"
resp=$(request -w '\n%{http_code}' -X DELETE -H 'Content-Type: application/json' --data-binary '{}' "$agent$scope_path/tokens/$missing") || exit 1
expect_eq 'valid missing token returns 404' 404 "${resp##*$'\n'}"
expect_eq 'valid missing token is named' true \
  "$(json_error "${resp%$'\n'*}" not_found "no token named $missing")"

marker="$missing-marker"
resp=$(request -w '\n%{http_code}' -X DELETE -H 'Content-Type: application/json' --data-binary '{}' "$agent$scope_path/tokens/$missing%20$marker") || exit 1
reply=${resp%$'\n'*}
expect_eq 'malformed token name returns 404' 404 "${resp##*$'\n'}"
expect_eq 'malformed token name gets the fixed refusal' true "$(json_error "$reply" not_found 'not found')"
expect_not_contains 'malformed token name is private' "$reply" "$marker"

for dry_run in true false; do
  for mismatch in malformed valid; do
    submitted="$PROJECT-other"
    message="environment $ENVN runs project $PROJECT; this manifest is for project $submitted"
    if [ "$mismatch" = malformed ]; then
      submitted=bad/project-marker
      message='invalid manifest project'
    fi
    body=$(deploy_body "project-$dry_run-$mismatch" "$dry_run" |
      jq -c --arg project "$submitted" '.manifest.project = $project') || exit 1
    resp=$(request -w '\n%{http_code}' -H 'Content-Type: application/json' --data-binary "$body" "$agent$scope_path/deploys") || exit 1
    reply=${resp%$'\n'*}
    expect_eq "project $submitted dry_run=$dry_run returns 400" 400 "${resp##*$'\n'}"
    expect_eq "project $submitted dry_run=$dry_run reports the public refusal" \
      "{\"code\":\"operation_failed\",\"message\":\"$message\"}"$'\n' "$reply"
    if [ "$mismatch" = malformed ]; then
      expect_not_contains "malformed project dry_run=$dry_run is private" "$reply" 'project-marker'
    fi
  done
done

finish
