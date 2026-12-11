#!/bin/bash
# 05c-context proves kedgr context add, list and remove against a copy of the harness's CLI configuration. The three
# commands edit the file on this machine and never contact the agent. After a remove, ps cannot find the environment;
# after an add, it can. add creates a missing file (mode 600) through KEDGR_CONFIG, and refuses https with exit 2.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"

cp "$RUN/admin.json" "$RUN/ctx.json" || exit 1

empty_cfg="$RUN/empty-contexts.json"
printf '%s\n' '{"projects":{}}' >"$empty_cfg" || exit 1
printf '%s\n' 'no contexts configured' >"$RUN/empty-contexts.want"
printf '%s\n' '[]' >"$RUN/empty-contexts-json.want"
"$BIN" context list --config "$empty_cfg" >"$RUN/empty-contexts.out" 2>"$RUN/empty-contexts.err"
code=$?
expect_code "context list of an empty config" 0 "$code" "$(cat "$RUN/empty-contexts.err")"
if [ -s "$RUN/empty-contexts.err" ]; then fail "empty context list stderr is empty" "$(cat "$RUN/empty-contexts.err")"; else pass "empty context list stderr is empty"; fi
if cmp -s "$RUN/empty-contexts.want" "$RUN/empty-contexts.out"; then pass "empty context list prints the empty-state message"; else fail "empty context list prints the empty-state message" "$(cat "$RUN/empty-contexts.out")"; fi
"$BIN" context list --config "$empty_cfg" --json >"$RUN/empty-contexts-json.out" 2>"$RUN/empty-contexts-json.err"
code=$?
expect_code "context list --json of an empty config" 0 "$code" "$(cat "$RUN/empty-contexts-json.err")"
if [ -s "$RUN/empty-contexts-json.err" ]; then fail "empty context list --json stderr is empty" "$(cat "$RUN/empty-contexts-json.err")"; else pass "empty context list --json stderr is empty"; fi
if cmp -s "$RUN/empty-contexts-json.want" "$RUN/empty-contexts-json.out"; then pass "empty context list --json prints []"; else fail "empty context list --json prints []" "$(cat "$RUN/empty-contexts-json.out")"; fi
python3 -c 'import json,sys; data=json.load(open(sys.argv[1])); assert data==[], data' "$RUN/empty-contexts-json.out"
expect_code "empty context list --json parses as an empty array" 0 "$?"

out=$("$BIN" context list --config "$RUN/ctx.json" 2>&1); code=$?
expect_code "context list of the harness admin file" 0 "$code" "$out"
expect_contains "list names the project" "$out" "$PROJECT"
expect_contains "list names the environment" "$out" "$ENVN"
expect_contains "list names the agent URL" "$out" "http://$AGENT_LISTEN"
expect_contains "list names the token variable" "$out" "KEDGR_ADMIN_TOKEN"
expect_contains "list says the variable is set" "$out" "yes"
expect_not_contains "list does not print the token" "$out" "$KEDGR_ADMIN_TOKEN"

out=$("$BIN" context remove --project "$PROJECT" -e "$ENVN" --config "$RUN/ctx.json" 2>&1); code=$?
expect_code "context remove" 0 "$code" "$out"
expect_contains "remove names the entry" "$out" "removed $PROJECT/$ENVN from $RUN/ctx.json"

out=$("$BIN" ps -e "$ENVN" --config "$RUN/ctx.json" 2>&1); code=$?
expect_code "ps after remove fails" 1 "$code" "$out"
expect_contains "ps after remove: unknown environment" "$out" "unknown environment"

out=$("$BIN" context add --project "$PROJECT" -e "$ENVN" --url "http://$AGENT_LISTEN" --token-env KEDGR_ADMIN_TOKEN --config "$RUN/ctx.json" 2>&1); code=$?
expect_code "context add restores the entry" 0 "$code" "$out"

out=$("$BIN" ps -e "$ENVN" --config "$RUN/ctx.json" 2>&1); code=$?
expect_code "ps after add answers" 0 "$code" "$out"

fresh="$RUN/fresh/config.json"
out=$(KEDGR_CONFIG="$fresh" "$BIN" context add --project "$PROJECT" -e "$ENVN" --url "http://$AGENT_LISTEN" --token-env KEDGR_ADMIN_TOKEN 2>&1); code=$?
expect_code "add through KEDGR_CONFIG creates a missing file" 0 "$code" "$out"
expect_eq "the new file is private" "600" "$(stat -c '%a' "$fresh")"
out=$(KEDGR_CONFIG="$fresh" "$BIN" agent-info -e "$ENVN" 2>&1); code=$?
expect_code "agent-info through the new file" 0 "$code" "$out"

flagged="$RUN/fresh-flag/sub/config.json"
out=$("$BIN" context add --project "$PROJECT" -e "$ENVN" --url "http://$AGENT_LISTEN" --token-env KEDGR_ADMIN_TOKEN --config "$flagged" 2>&1); code=$?
expect_code "add through --config creates a missing folder" 0 "$code" "$out"
expect_eq "the new folder is private" "700" "$(stat -c '%a' "$RUN/fresh-flag/sub" 2>/dev/null)"
expect_eq "the file in it is private" "600" "$(stat -c '%a' "$flagged" 2>/dev/null)"

sum=$(sha256sum "$RUN/ctx.json" | awk '{print $1}')
out=$("$BIN" context add --project "$PROJECT" -e "$ENVN" --url https://example.com --token-env KEDGR_ADMIN_TOKEN --config "$RUN/ctx.json" 2>&1); code=$?
expect_code "add with https is refused with exit 2" 2 "$code" "$out"
expect_eq "https add leaves the file unchanged" "$sum" "$(sha256sum "$RUN/ctx.json" | awk '{print $1}')"

# kedgr agent token prints a context add line that another machine can run. Stdout must carry exactly
# one full expected line before anything is evaluated.
tok_env=$(printf 'KEDGR_%s_TOKEN' "$(printf '%s_%s' "$PROJECT" "$ENVN" | sed 's/[^a-zA-Z0-9]/_/g' | tr 'a-z' 'A-Z')")
want_add="kedgr context add --project $PROJECT -e $ENVN --url \"http://$AGENT_LISTEN\" --token-env $tok_env"
token_out=$("$BIN" agent token --project "$PROJECT" -e "$ENVN" --config "$RUN/agent.json" 2>"$RUN/agent-token.err"); code=$?
expect_code "agent token with the fixture agent.json" 0 "$code" "$(cat "$RUN/agent-token.err")$token_out"
add_matches=$(printf '%s\n' "$token_out" | grep -cFx "on the machine that will use it: $want_add" || true)
expect_eq "agent token prints exactly one context add line" 1 "$add_matches"
token_value=$(printf '%s\n' "$token_out" | sed -n 's/^token: //p')
expect_not_contains "the context add line does not hold the token" "$want_add" "$token_value"
if [ "$code" -eq 0 ] && [ "$add_matches" = 1 ]; then
  # The printed line quotes the URL for a paste into a shell. Eval it as a shell would, with the
  # fixture binary in place of kedgr, so the quotes are not literal characters.
  out=$(eval "$(printf '%q' "$BIN") ${want_add#kedgr } --config $(printf '%q' "$RUN/ctx2.json")" 2>&1); code=$?
  expect_code "running the printed context add line" 0 "$code" "$out"
  out=$("$BIN" context list --config "$RUN/ctx2.json" 2>&1); code=$?
  expect_code "context list of the file the printed line wrote" 0 "$code" "$out"
  expect_contains "list shows the project from the printed line" "$out" "$PROJECT"
  expect_contains "list shows the environment from the printed line" "$out" "$ENVN"
  expect_contains "list shows the agent URL from the printed line" "$out" "http://$AGENT_LISTEN"
fi

finish
