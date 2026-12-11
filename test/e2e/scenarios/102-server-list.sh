#!/bin/bash
# 102-server-list lists the servers of the cluster and reads a replica's logs on the server that runs it. The harness
# has one Swarm node, the agent's own, so server list shows one row named by the server agent.json names, ps --json puts that
# name on every running replica of web, and logs reads the line nginx writes for a request made inside the replica.
# Usage mistakes exit 2 with the usage line.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"

name=$(jq -er '.server' "$RUN/agent.json") || exit 1

out=$(adm server list 2>&1); code=$?
expect_code "server list answers" 0 "$code" "$out"
rows=$(printf '%s\n' "$out" | tail -n +2)
expect_eq "server list shows one server" 1 "$(printf '%s\n' "$rows" | grep -c .)"
row=$(printf '%s\n' "$rows" | head -n 1)
expect_eq "the row is named by the agent's server" "$name" "$(printf '%s\n' "$row" | awk '{print $1}')"
expect_contains "the row shows the agent's manager role" "$row" "manager (agent)"
expect_contains "the row shows the node ready" "$row" " ready "
expect_contains "the row shows the node active" "$row" " active "

json=$(adm server list --json 2>&1); code=$?
expect_code "server list --json answers" 0 "$code" "$json"
expect_eq "server list --json lists one server" 1 "$(printf '%s' "$json" | jq 'length' 2>&1)"
expect_eq "the one server is the agent's" "true $name" "$(printf '%s' "$json" | jq -r '.[0] | "\(.agent) \(.name)"' 2>&1)"

out=$(adm deploy web --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy web" 0 "$code" "$out"
json=$(adm ps --json 2>&1); code=$?
expect_code "ps --json answers" 0 "$code" "$json"
servers=$(printf '%s' "$json" | jq -r '[.[] | select(.app_key == "web") | .roles[].replicas[] | select(.state == "running") | .server // "none"]
  | if length == 0 then "no running replica" else unique | join(",") end' 2>&1)
expect_eq "every running replica of web names the agent's server" "$name" "$servers"

# nginx writes one access log line for this request, with the marker in its request line.
marker="kedgr-102-$PROJECT-$ENVN-$$"
out=$(adm exec web -- wget -q -O /dev/null "http://127.0.0.1/?$marker" 2>&1); code=$?
expect_code "a request made inside web" 0 "$code" "$out"
marker_logged() { adm logs web --tail 50 2>/dev/null | grep -Fq "GET /?$marker HTTP"; }
wait_for "the request's log line" marker_logged
out=$(adm logs web --tail 50 2>&1); code=$?
expect_code "logs web answers" 0 "$code" "$out"
expect_contains "logs web shows the request's line" "$out" "GET /?$marker HTTP"

out=$(adm server 2>&1); code=$?
expect_code "server without a subcommand is a usage mistake" 2 "$code" "$out"
expect_contains "server without a subcommand prints the usage" "$out" "usage: kedgr server"
out=$(adm server list extra 2>&1); code=$?
expect_code "server list with an extra argument is a usage mistake" 2 "$code" "$out"
expect_contains "server list with an extra argument prints the usage" "$out" "usage: kedgr server"
out=$(adm server list -- x 2>&1); code=$?
expect_code "server list with an argument after -- is a usage mistake" 2 "$code" "$out"
expect_contains "server list with an argument after -- prints the usage" "$out" "usage: kedgr server"

finish
