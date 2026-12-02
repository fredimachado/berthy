#!/bin/bash
# 88-authorization-query checks that berthy authorization deploy answers what admission then does, and changes nothing.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

URL="http://$AGENT_LISTEN/v1/projects/$PROJECT/environments/$ENVN"

# token_config FILE VAR: a CLI configuration for this environment whose token is in the variable VAR.
token_config() {
  printf '{"projects":{"%s":{"environments":{"%s":{"url":"http://%s","token_env":"%s"}}}}}\n' "$PROJECT" "$ENVN" "$AGENT_LISTEN" "$2" > "$1"
}

# as CONFIG CMD ARGS: berthy as the token CONFIG names, journaling deploys as adm does.
as() {
  local cfg=$1 c=$2
  shift 2
  [ "$c" != deploy ] || record_deploy "$PROJECT" "$ENVN" "$@" || return 1
  "$BIN" "$c" -e "$ENVN" --config "$cfg" "$@"
}

# ask NAME CONFIG DIR [FLAGS]: one query with --json into $RUN/q-NAME.json (stderr in $RUN/q-NAME.err); prints the exit code.
ask() {
  local name=$1 cfg=$2 dir=$3
  shift 3
  "$BIN" authorization deploy -e "$ENVN" --config "$cfg" --manifest-dir "$dir" "$@" --json >"$RUN/q-$name.json" 2>"$RUN/q-$name.err"
  echo $?
}

# query NAME CONFIG DIR WANT_DECISION WANT_REASON [FLAGS]: asks, and checks the exit code, the decision and the reason.
query() {
  local name=$1 cfg=$2 dir=$3 decision=$4 reason=$5 code
  shift 5
  code=$(ask "$name" "$cfg" "$dir" "$@")
  expect_code "$name answers" 0 "$code" "$(cat "$RUN/q-$name.err")"
  if jq -e --arg d "$decision" --arg r "$reason" '.decision == $d and .reason == $r' "$RUN/q-$name.json" >/dev/null; then
    pass "$name decides $decision/$reason"
  else
    fail "$name decides $decision/$reason" "$(cat "$RUN/q-$name.json")"
  fi
}

# digest TOKEN: the token's digest as the agent stores it (hex SHA-256).
digest() { printf %s "$1" | sha256sum | cut -d' ' -f1; }

# world FILE: writes everything a query must leave alone to FILE, or fails. Operation ids, approvals, audit rows and the
# test tokens' use come from the state database, read-only; the lock from the API; services (id and spec) and containers of
# this environment from Docker. A service's spec is hashed rather than its version index, which Swarm bumps on its own when
# it marks an update completed.
world() {
  {
    python3 - "$RUN/state/state.db" "$ENVN" "$(digest "$BERTHY_READER_TOKEN")" "$(digest "$BERTHY_PEOPLE_TOKEN")" "$(digest "$BERTHY_CI_TOKEN")" <<'PY' || return 1
import sqlite3, sys
db_path, env, *digests = sys.argv[1:]
with sqlite3.connect("file:" + db_path + "?mode=ro", uri=True) as db:
    for (i,) in db.execute("SELECT id FROM operations WHERE environment=? ORDER BY id", (env,)):
        print("operation", i)
    for i, s in db.execute("SELECT id, status FROM approvals WHERE environment=? ORDER BY id", (env,)):
        print("approval", i, s)
    for (i,) in db.execute("SELECT id FROM audit WHERE environment=? ORDER BY id", (env,)):
        print("audit", i)
    for d, u in db.execute("SELECT digest, last_used FROM token_use WHERE environment=? AND digest IN (?,?,?) ORDER BY digest", (env, *digests)):
        print("use", d, u)
PY
    adm lock status --json || return 1
    local ids id spec
    ids=$(d service ls -q --filter "label=berthy.project=$PROJECT" --filter "label=berthy.environment=$ENVN") || return 1
    for id in $(printf '%s\n' "$ids" | sort); do
      spec=$(d service inspect --format '{{.ID}} {{json .Spec}}' "$id") || return 1
      printf 'service %s\n' "$(printf '%s' "$spec" | sha256sum | cut -d' ' -f1)"
    done
    ids=$(d ps -aq --no-trunc --filter "label=berthy.project=$PROJECT" --filter "label=berthy.environment=$ENVN") || return 1
    printf '%s\n' "$ids" | sort
  } > "$1"
}

# pending_ids: the ids of the pending approvals, one per line, sorted.
pending_ids() {
  local status
  status=$(curl_local -o "$RUN/pending.body" -w '%{http_code}' -H "Authorization: Bearer $BERTHY_ADMIN_TOKEN" "$URL/approvals?status=pending") || return 1
  [ "$status" = 200 ] || return 1
  jq -e 'type == "array" and all(.[]; type == "object" and (.id | type == "string"))' "$RUN/pending.body" >/dev/null || return 1
  jq -r '.[] | "\"id\":" + (.id | tojson)' "$RUN/pending.body" | tr -d '\r' | sort
}

# admitted_held NAME OUTPUT CODE: a deploy that was held exits 3 and says so; the hold is rejected so nothing waits.
admitted_held() {
  local name=$1 out=$2 code=$3 id
  expect_code "$name is held" 3 "$code" "$out"
  expect_contains "$name says it is held" "$out" "held for approval"
  id=$(printf '%s\n' "$out" | sed -n 's/^held for approval: \([0-9a-f]*\) .*/\1/p' | head -n 1)
  if [ -z "$id" ]; then
    fail "$name names its approval" "$out"
    return
  fi
  out=$(adm reject "$id" -m "scenario cleanup" 2>&1) || fail "reject $name" "$out"
}

# admitted_forbidden NAME OUTPUT CODE: a deploy the token may not make exits 1 with forbidden.
admitted_forbidden() {
  expect_code "$1 is refused" 1 "$3" "$2"
  expect_contains "$1 is forbidden" "$2" "forbidden"
}

# Tokens: a person's read token, a person's deploy token, the agent deploy token ci (setup) and the personal admin.
reader=$(api_token reader --scope read) || { fail "make the reader token" "token create failed"; finish; }
people=$(api_token people --scope deploy) || { fail "make the people token" "token create failed"; finish; }
case $reader$people in "bty.$PROJECT.$ENVN."*"bty.$PROJECT.$ENVN."*) ;; *) fail "the new tokens" "unexpected shape"; finish ;; esac
export BERTHY_READER_TOKEN=$reader BERTHY_PEOPLE_TOKEN=$people
token_config "$RUN/reader.json" BERTHY_READER_TOKEN
token_config "$RUN/people.json" BERTHY_PEOPLE_TOKEN
READER=$RUN/reader.json PEOPLE=$RUN/people.json CI=$RUN/ci.json ADMIN=$RUN/admin.json

base_manifest | write_manifest
PROTMAN=$RUN/protman
mkdir -p "$PROTMAN"
{ echo "protected: true"; base_manifest; } > "$PROTMAN/berthy.yml"

# Round 1: the environment is not protected yet.
if ! world "$RUN/round1.before"; then fail "round 1 state before the queries" "a read failed"; finish; fi
query q1 "$READER" "$MAN" denied token
query q2 "$PEOPLE" "$MAN" allowed ""
query q4 "$CI" "$PROTMAN" requires_approval protected
if jq -e '.caller == {scope: "deploy", agent: true}' "$RUN/q-q4.json" >/dev/null; then pass "q4 names the agent deploy token"; else fail "q4 names the agent deploy token" "$(cat "$RUN/q-q4.json")"; fi
query q5a "$PEOPLE" "$MAN" denied admin_option --allow-recreate
query q5b "$CI" "$MAN" denied admin_option --allow-recreate
query q6 "$ADMIN" "$MAN" allowed "" --allow-recreate
if ! world "$RUN/round1.after"; then fail "round 1 state after the queries" "a read failed"; finish; fi
expect_eq "round 1 queries change nothing" "$(cat "$RUN/round1.before")" "$(cat "$RUN/round1.after")"

# Round 1 admissions, each compared with its query.
out=$(as "$READER" deploy web --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" 2>&1); admitted_forbidden "q1 reader deploy" "$out" $?
out=$(as "$PEOPLE" deploy web --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" --allow-recreate 2>&1); admitted_forbidden "q5a people deploy --allow-recreate" "$out" $?
out=$(as "$CI" deploy web --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" --allow-recreate 2>&1); admitted_forbidden "q5b ci deploy --allow-recreate" "$out" $?
out=$(as "$CI" deploy web --version "$WEB_V1_DIGEST" --manifest-dir "$PROTMAN" 2>&1); admitted_held "q4 ci deploy of a protected manifest" "$out" $?
out=$(as "$PEOPLE" deploy web --version "$WEB_V1_DIGEST" --manifest-dir "$MAN" 2>&1); code=$?
expect_code "q2 people deploy is admitted" 0 "$code" "$out"
out=$(as "$ADMIN" deploy web --version "$WEB_V2_DIGEST" --manifest-dir "$MAN" --allow-recreate 2>&1); code=$?
expect_code "q6 admin deploy --allow-recreate is admitted" 0 "$code" "$out"

# Protect the environment with a protected deploy; from now on the agent remembers it.
out=$(adm deploy web --version "$WEB_V1_DIGEST" --manifest-dir "$PROTMAN" 2>&1); code=$?
expect_code "protect the environment with a digest deploy" 0 "$code" "$out"
[ "$code" = 0 ] || finish

# Round 2: the environment is protected by its state, and the manifest no longer says so.
if ! world "$RUN/round2.before"; then fail "round 2 state before the queries" "a read failed"; finish; fi
query q3 "$CI" "$MAN" requires_approval protected
query q5c "$PEOPLE" "$MAN" denied admin_option --allow-recreate
query q5d "$CI" "$MAN" denied admin_option --allow-recreate
query q6b "$ADMIN" "$MAN" allowed "" --allow-recreate
if ! world "$RUN/round2.after"; then fail "round 2 state after the queries" "a read failed"; finish; fi
expect_eq "round 2 queries change nothing" "$(cat "$RUN/round2.before")" "$(cat "$RUN/round2.after")"

# Round 2 admissions.
out=$(as "$CI" deploy web --version "$WEB_V2_DIGEST" --manifest-dir "$MAN" 2>&1); admitted_held "q3 ci deploy on a protected environment" "$out" $?
out=$(as "$PEOPLE" deploy web --version "$WEB_V2_DIGEST" --manifest-dir "$MAN" --allow-recreate 2>&1); admitted_forbidden "q5c people deploy --allow-recreate" "$out" $?
before=$(pending_ids) || before='<unavailable>'
out=$(as "$CI" deploy web --version "$WEB_V2_DIGEST" --manifest-dir "$MAN" --allow-recreate 2>&1); admitted_forbidden "q5d ci deploy --allow-recreate" "$out" $?
if after=$(pending_ids); then expect_eq "q5d is refused, not held" "$before" "$after"; else fail "q5d is refused, not held" "cannot read pending approvals"; fi
out=$(as "$ADMIN" deploy web --version "$WEB_V2_DIGEST" --manifest-dir "$MAN" --allow-recreate 2>&1); code=$?
expect_code "q6b admin deploy --allow-recreate is admitted" 0 "$code" "$out"

# Without an agent there is no decision: the query exits 1 and says why, where q1 exited 0 with a denial.
stop_agent
want="agent connection failed at $AGENT_LISTEN: connection refused"
code=$(ask stopped "$READER" "$MAN")
expect_code "a query without an agent exits 1" 1 "$code" "$(cat "$RUN/q-stopped.err")"
if jq -se --arg reason "$want" '. == [{code: "agent_connection_failed", reason: $reason}]' "$RUN/q-stopped.json" >/dev/null; then
  pass "a query without an agent explains the refusal"
else
  fail "a query without an agent explains the refusal" "$(cat "$RUN/q-stopped.json")"
fi
expect_not_contains "a query without an agent gives no decision" "$(cat "$RUN/q-stopped.json")" "decision"
expect_contains "the same token's denial was a decision" "$(cat "$RUN/q-q1.json")" '"decision": "denied"'
finish
