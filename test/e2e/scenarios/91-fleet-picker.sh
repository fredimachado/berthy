#!/bin/bash
# The startup picker shows hosted context health and the last operation.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"

SECOND=$PROJECT-two
THIRD=$PROJECT-three
NOCRED=$PROJECT-nocred
for project in "$SECOND" "$THIRD"; do
  if ! add_environment "$project" "$ENVN"; then
    fail "add $project/$ENVN" "could not add the hosted environment"
    finish
  fi
done

# Deploy waits for the operation's terminal event before the next step reads its state.
out=$(env_cmd "$SECOND" "$ENVN" deploy web --version v1 2>&1); code=$?
expect_code "deploy v1 on $SECOND/$ENVN" 0 "$code" "$out"
if [ "$code" -ne 0 ]; then finish; fi

if ! sed -i 's/\["CMD", "true"\]/["CMD", "false"]/' "$(env_dir "$SECOND" "$ENVN")/berthy.yml"; then
  fail "set the failing health check" "could not update the peer manifest"
  finish
fi
out=$(env_cmd "$SECOND" "$ENVN" deploy web --version v2 --json 2>"$LOG/fleet-deploy-v2.stderr"); code=$?
expect_code "v2 fails its rollout on $SECOND/$ENVN" 1 "$code" "$out"
if [ "$code" -ne 1 ]; then finish; fi
if ! op=$(jq -er '.id | select(test("^[0-9a-f]{32}$"))' <<<"$out"); then
  fail "read the failed deploy ID" "the deployment returned no operation ID"
  finish
fi
second_var=$(env_var "$SECOND" "$ENVN")
peer="http://$AGENT_LISTEN/v1/projects/$SECOND/environments/$ENVN"
if ! state=$(printf 'Authorization: Bearer %s\n' "${!second_var}" |
  curl_local --fail --header @- "$peer/operations/$op" |
  jq -er --arg id "$op" 'select(.id == $id and .kind == "deploy" and .app == "web") | .state'); then
  fail "read the recorded deploy outcome" "the peer did not return the deploy operation"
  finish
fi
expect_eq "the failed v2 deploy rolls back" rolled_back "$state"
if [ "$state" != rolled_back ]; then finish; fi
out=$(env_cmd "$SECOND" "$ENVN" wait web --healthy 2>&1); code=$?
expect_code "web is healthy after the rollback" 0 "$code" "$out"
if [ "$code" -ne 0 ]; then finish; fi

picker_config=$RUN/fleet-picker.json
if ! jq -e --arg project "$THIRD" 'del(.projects[$project])' "$RUN/admin.json" > "$picker_config"; then
  fail "prepare the picker configuration" "could not omit the remote-only context"
  finish
fi
label=$PROJECT-rack
for project in "$PROJECT" "$SECOND"; do
  if ! token_env=$(jq -er --arg p "$project" --arg e "$ENVN" '.projects[$p].environments[$e].token_env' "$picker_config") ||
     ! "$BIN" context add --project "$project" -e "$ENVN" --url "http://$AGENT_LISTEN" --token-env "$token_env" --host "$label" --config "$picker_config" >/dev/null; then
    fail "label $project/$ENVN" "could not set the shared host label"
    finish
  fi
done
nocred_var=$(env_var "$NOCRED" "$ENVN")
unset "$nocred_var"
if ! "$BIN" context add --project "$NOCRED" -e "$ENVN" --url "http://$AGENT_LISTEN" --token-env "$nocred_var" --config "$picker_config" >/dev/null 2>&1; then
  fail "configure $NOCRED/$ENVN" "could not add a context with an unset token"
  finish
fi

outcome=${state//_/ }
tui_dir=$LOG/tui-fleet-picker
mkdir -p "$tui_dir"
cat > "$tui_dir/script.json" <<JSON
[
  {"wait_text": "Choose a context", "timeout": "20s"},
  {"wait_text": "no token", "timeout": "30s"},
  {"wait_text": "web: $outcome", "timeout": "30s"},
  {"wait_text": "$THIRD/$ENVN", "timeout": "20s"},
  {"wait_text": "not configured", "timeout": "20s"},
  {"wait_gone": "checking…", "timeout": "30s"},
  {"snapshot": "picker"},
  {"keys": ["/"]},
  {"wait_text": "esc apply", "timeout": "20s"},
  {"type": "$SECOND/$ENVN"},
  {"wait_text": "/$SECOND/$ENVN", "timeout": "20s"},
  {"keys": ["esc"]},
  {"wait_gone": "esc apply", "timeout": "20s"},
  {"keys": ["enter"]},
  {"wait_gone": "Choose a context", "timeout": "20s"},
  {"wait_gone": "/$SECOND/$ENVN", "timeout": "20s"},
  {"wait_text": "$SECOND/$ENVN", "timeout": "20s"},
  {"snapshot": "dashboard"},
  {"keys": ["q"]},
  {"expect_exit": 0}
]
JSON
out=$("$TUI_BIN" --command "\"$BIN\" ui --config \"$picker_config\"" --env BERTHY_ENV= --size 200x40 \
  --script "$tui_dir/script.json" --out "$tui_dir/out" --timeout 90s --redact-env BERTHY_ADMIN_TOKEN \
  --redact-env "$second_var" --redact-env "$(env_var "$THIRD" "$ENVN")" 2>&1); code=$?
expect_code "picker opens the filtered dashboard" 0 "$code" "$out"
if [ "$code" -ne 0 ]; then finish; fi

screen=$(cat "$tui_dir"/out/*picker*.txt 2>/dev/null)
if awk -v pair="$SECOND/$ENVN" -v outcome="web: $outcome" '
  index($0, pair) && index($0, "● healthy") && index($0, outcome) { found = 1 }
  END { exit !found }
' <<<"$screen"; then
  pass "the peer row shows healthy web and its rollback"
else
  fail "the peer row shows healthy web and its rollback" "missing health or outcome on $SECOND/$ENVN"
fi
if awk -v label="$label" -v first="$PROJECT/$ENVN" -v second="$SECOND/$ENVN" '
  index($0, label) { labels++ }
  index($0, label) && index($0, first) { first_line = NR }
  index($0, second) { second_line = NR }
  END { exit !(labels == 1 && first_line && second_line == first_line + 1) }
' <<<"$screen"; then
  pass "the two rows are adjacent under one host label"
else
  fail "the two rows are adjacent under one host label" "expected $PROJECT/$ENVN then $SECOND/$ENVN under $label"
fi
expect_contains "the configured row with an unset token shows no token" "$(grep -F -- "$NOCRED/$ENVN" <<<"$screen")" "no token"
expect_contains "picker explains remote setup" "$screen" "add it with berthy context add"
screen=$(cat "$tui_dir"/out/*dashboard*.txt 2>/dev/null)
expect_contains "dashboard names the second pair" "$screen" "$SECOND/$ENVN"

finish
