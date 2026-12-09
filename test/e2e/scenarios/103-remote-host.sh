#!/bin/bash
# 103-remote-host runs one environment on two servers joined in one Swarm. The fixture first checks that an overlay
# network carries traffic between the two servers' nested Docker daemons, which every later step depends on.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
umask 077

TWO_SERVERS_NAME="remote host"
. "$(dirname "$0")/../two-servers.sh"
# two-servers.sh already isolates HOME; run.sh looks for this line in every scenario that runs setup.
export HOME="$FS_HOME"
s1=$server_a
s2=$server_b
start_server "$s1"
start_server "$s2"
ip1=$(bash "$fixture" ip "$s1")
ip2=$(bash "$fixture" ip "$s2")
web="$REG/e2e/web@$WEB_V1_DIGEST"

# The two daemons form one Swarm. The worker token goes from s1 to s2 through a pipe, never through a variable or a log.
inside "$s1" docker swarm init --advertise-addr "$ip1" >/dev/null </dev/null
inside "$s1" docker swarm join-token -q worker </dev/null |
  inside "$s2" sh -c 'read -r token && exec docker swarm join --advertise-addr "$1" --token "$token" "$2:2377"' sh "$ip2" "$ip1" >/dev/null
node2=$(inside "$s2" docker info --format '{{.Swarm.NodeID}}' </dev/null)
s2_ready() { [ "$(inside "$s1" docker node inspect --format '{{.Status.State}}' "$node2" </dev/null)" = ready ]; }
wait_for "s2 as a ready Swarm node" s2_ready || die "s2 did not become a ready node of s1's Swarm"

# Check C9: an attachable overlay carries ping and TCP from a container on s2 to one on s1. Everything here lives inside
# this run's two servers, and is removed before setup runs.
c9_net="$PROJECT-$ENVN-c9-$nonce"
c9_a="$PROJECT-$ENVN-c9a-$nonce"
c9_b="$PROJECT-$ENVN-c9b-$nonce"
inside "$s1" docker network create --driver overlay --attachable "$c9_net" >/dev/null </dev/null
inside "$s1" docker run -d --name "$c9_a" --network "$c9_net" "$web" >/dev/null </dev/null
inside "$s2" docker run -d --name "$c9_b" --network "$c9_net" "$web" >/dev/null </dev/null
addr_a=$(inside "$s1" docker inspect --format "{{(index .NetworkSettings.Networks \"$c9_net\").IPAddress}}" "$c9_a" </dev/null)
[ -n "$addr_a" ] || die "the s1 container has no address on the overlay"
c9_ping() { inside "$s2" docker exec "$c9_b" ping -c 1 -W 2 "$addr_a" </dev/null; }
c9_tcp() { inside "$s2" docker exec "$c9_b" wget -q -O /dev/null -T 5 "http://$addr_a/" </dev/null; }
if wait_for "ping over the overlay" c9_ping; then pass "C9: s2 pings s1 over the overlay"; else fail "C9: s2 pings s1 over the overlay" "no reply from $addr_a"; fi
if wait_for "TCP over the overlay" c9_tcp; then pass "C9: s2 reaches nginx on s1 over the overlay"; else fail "C9: s2 reaches nginx on s1 over the overlay" "no answer from $addr_a:80"; fi
if [ "$E2E_FAILS" -ne 0 ]; then
  inside "$s1" ip -d link show >"$LOG/remote-host-c9-s1-links.txt" 2>&1 </dev/null || :
  inside "$s2" ip -d link show >"$LOG/remote-host-c9-s2-links.txt" 2>&1 </dev/null || :
  inside "$s2" docker network inspect "$c9_net" >"$LOG/remote-host-c9-s2-network.json" 2>&1 </dev/null || :
  finish
fi
inside "$s2" docker rm -f "$c9_b" >/dev/null </dev/null
inside "$s1" docker rm -f "$c9_a" >/dev/null </dev/null
inside "$s1" docker network rm "$c9_net" >/dev/null </dev/null

finish
