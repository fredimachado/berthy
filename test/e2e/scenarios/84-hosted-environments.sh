#!/bin/bash
# A reader can discover hosted names without gaining access to a peer's contents.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"

SECOND=$PROJECT-two
if ! add_environment "$SECOND" "$ENVN"; then
  fail "add $SECOND/$ENVN" "could not add the peer environment"
  finish
fi

base="http://$AGENT_LISTEN/v1/projects/$PROJECT/environments/$ENVN"
peer="http://$AGENT_LISTEN/v1/projects/$SECOND/environments/$ENVN"
out=$(curl_local -w '\n%{http_code}' -H "Authorization: Bearer $BERTHY_ADMIN_TOKEN" "$base/cluster/environments")
expect_eq "hosted listing status" 200 "${out##*$'\n'}"
expect_eq "hosted listing contains only both sorted pairs" "[\"$PROJECT/$ENVN\",\"$SECOND/$ENVN\"]" "${out%$'\n'*}"
status=$(curl_local -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $BERTHY_ADMIN_TOKEN" "$peer/agent")
expect_eq "the same token cannot read the peer agent" 401 "$status"

finish
