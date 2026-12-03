#!/bin/bash
# A deploy that changes an existing Compose volume's labels is refused: Compose keeps the volume as it is, so no release
# may claim the new configuration. Restoring the label in the file deploys again, which also shows that a label with a
# literal $ (written $$ in the file, printed $$ by compose config) matches the volume Docker holds, and that a label
# with ${HOME} inside text, which Compose renders in a different directory for the plan and for up, is not a change.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
project="$PROJECT-$ENVN-db"
volume="${project}_data"
refusal="volume data keeps its existing configuration: Compose does not change an existing volume, and recreating it would lose its data; restore its driver, options and labels in the file, or give the volume a new name"

# The volume must be absent before this run creates it: a successful listing filtered to exactly that name, with no
# output, proves that. The harness's fixture cleanup removes the Compose project and its volume afterwards.
if ! listed=$(d volume ls -q --filter "name=^${volume}\$" 2>&1); then
  fail "list volumes before the deploy" "$listed"
  finish
fi
if [ -n "$listed" ]; then
  fail "the fixture starts without the scenario's volume" "$listed"
  finish
fi
pass "the fixture starts without the scenario's volume"

write_manifest <<YML
project: $PROJECT
network: $NETWORK
apps:
  db:
    kind: compose
    file: compose.yml
YML
write_compose() {
  cat > "$MAN/compose.yml" <<YML
services:
  db:
    image: $REG/e2e/web@$WEB_V1_DIGEST
    entrypoint: ["sleep", "3600"]
    volumes: ["data:/data"]
volumes:
  data:
    labels:
      backup.retention: "$1"
      price: "USD \$\$5"
      note: "kept in \${HOME} for backups"
YML
}
retention() { d volume inspect --format '{{index .Labels "backup.retention"}}' "$volume"; }
# applied_id prints the ID of the app's applied release: the answer must be exactly one JSON object whose id is a positive
# integer.
applied_id() {
  local row
  row=$(curl_local -f -H "Authorization: Bearer $BERTHY_ADMIN_TOKEN" "http://$AGENT_LISTEN/v1/projects/$PROJECT/environments/$ENVN/applied/db") &&
    jq -ser 'if length == 1 and (.[0] | type) == "object" and (.[0].id | type) == "number" and .[0].id > 0 and (.[0].id | floor) == .[0].id
      then .[0].id else error("not exactly one applied release") end' <<<"$row"
}

write_compose weekly
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy the Compose app with a labelled volume" 0 "$code" "$out"
expect_eq "Compose created the volume with the weekly label" "weekly" "$(retention)"
expect_eq "Docker holds the literal dollar once" 'USD $5' "$(d volume inspect --format '{{index .Labels "price"}}' "$volume")"
note=$(d volume inspect --format '{{index .Labels "note"}}' "$volume")
case "$note" in
  "kept in /"*" for backups") pass 'Compose rendered ${HOME} in the note label' ;;
  *) fail 'Compose rendered ${HOME} in the note label' "$note" ;;
esac
before=$(applied_id); code=$?
expect_code "read the applied release" 0 "$code" "$before"

write_compose daily
out=$(adm deploy db --manifest-dir "$MAN" --dry-run 2>&1); code=$?
expect_code "dry run with the changed label exits 0" 0 "$code" "$out"
expect_contains "dry run names the volume blocker" "$out" "$refusal"
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
if [ "$code" -ne 0 ]; then pass "deploy with the changed label exits non-zero"; else fail "deploy with the changed label exits non-zero" "exit 0"; detail_block "$out"; fi
expect_contains "the deploy names the volume refusal" "$out" "$refusal"
after=$(applied_id); code=$?
expect_code "read the applied release after the refusal" 0 "$code" "$after"
expect_eq "the refused deploy leaves the previous release applied" "$before" "$after"
expect_eq "the volume keeps its weekly label" "weekly" "$(retention)"

write_compose weekly
out=$(adm deploy db --manifest-dir "$MAN" 2>&1); code=$?
expect_code "restoring the label in the file deploys again" 0 "$code" "$out"
finish
