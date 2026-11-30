#!/bin/bash
# A reader can discover hosted names without gaining access to a peer's contents.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"

SECOND=$PROJECT-two
THIRD=$PROJECT-three
if ! add_environment "$SECOND" "$ENVN"; then
  fail "add $SECOND/$ENVN" "could not add the peer environment"
  finish
fi
if ! add_environment "$THIRD" "$ENVN"; then
  fail "add $THIRD/$ENVN" "could not add the peer environment"
  finish
fi
jq --arg p "$THIRD" 'del(.projects[$p])' "$RUN/admin.json" > "$RUN/picker.json" || finish

base="http://$AGENT_LISTEN/v1/projects/$PROJECT/environments/$ENVN"
peer="http://$AGENT_LISTEN/v1/projects/$SECOND/environments/$ENVN"
body=$RUN/hosted-environments.json
status=$(curl_local -o "$body" -w '%{http_code}' -H "Authorization: Bearer $BERTHY_ADMIN_TOKEN" "$base/cluster/environments")
expect_eq "hosted listing status" 200 "$status"
if jq -e -s --arg first "$PROJECT/$ENVN" --arg second "$SECOND/$ENVN" --arg third "$THIRD/$ENVN" \
  'length == 1 and .[0] == [$first, $third, $second]' "$body" >/dev/null; then
  pass "hosted listing contains only the sorted pairs"
else
  fail "hosted listing contains only the sorted pairs" "$(cat "$body")"
fi
status=$(curl_local -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $BERTHY_ADMIN_TOKEN" "$peer/agent")
expect_eq "the same token cannot read the peer agent" 401 "$status"

tui_dir=$LOG/tui-hosted
mkdir -p "$tui_dir"
cat > "$tui_dir/script.json" <<JSON
[
  {"wait_text": "Choose a context", "timeout": "20s"},
  {"wait_text": "$THIRD/$ENVN", "timeout": "20s"},
  {"wait_text": "not configured", "timeout": "20s"},
  {"snapshot": "picker"},
  {"keys": ["down", "down", "down", "enter"]},
  {"wait_gone": "Choose a context", "timeout": "20s"},
  {"wait_text": "$SECOND/$ENVN", "timeout": "20s"},
  {"snapshot": "dashboard"},
  {"keys": ["q"]}
]
JSON
out=$("$TUI_BIN" --command "$BIN ui --config $RUN/picker.json" --env BERTHY_ENV= --size 200x40 --script "$tui_dir/script.json" --out "$tui_dir/out" --timeout 60s --redact-env BERTHY_ADMIN_TOKEN --redact-env "$(env_var "$SECOND" "$ENVN")" --redact-env "$(env_var "$THIRD" "$ENVN")" 2>&1); code=$?
expect_code "picker opens the selected dashboard" 0 "$code" "$out"
screen=$(cat "$tui_dir"/out/*picker*.txt 2>/dev/null)
expect_contains "picker explains remote setup" "$screen" "add it with berthy context add"
screen=$(cat "$tui_dir"/out/*dashboard*.txt 2>/dev/null)
expect_contains "dashboard names the second pair" "$screen" "$SECOND/$ENVN"

finish
