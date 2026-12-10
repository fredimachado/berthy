#!/bin/bash
# 104-placement runs one environment across three servers joined in one Swarm: s1 runs the agent (which labels its own
# node kedgr.server=s1), s2 is labelled kedgr.server=db, and s3 is labelled kedgr.server=api and tier=api. A stateful
# Postgres Compose app runs on db, a replicated image app runs on tier=api, and an image app with a named volume runs on
# api (with Kedgr creating the volume labelled through the node). Volume backups of both data apps upload to fakes3, and
# restoring Postgres's backup lands on db with the seeded row intact. An unsatisfiable label placement, a data-moving
# placement change, and kedgr migrate are each refused with their exact diagnostics and leave services, releases and
# volumes unchanged.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
umask 077

TWO_SERVERS_NAME="placement"
. "$(dirname "$0")/../two-servers.sh"
# two-servers.sh already isolates HOME; run.sh looks for this line in every scenario that runs setup.
export HOME="$FS_HOME"

# The Postgres image is pushed into this run's registry under a project-scoped tag; only a local tag this run created is
# removed on exit.
pg_repo="$REG/$PROJECT/pg"
pg_tag="$pg_repo:v1"
pg_tagged=
placement_cleanup() {
  local rc=$?
  [ -z "$pg_tagged" ] || d rmi "$pg_tag" >/dev/null 2>&1 || echo "could not remove the local tag $pg_tag" >&2
  two_servers_cleanup "$rc"
}
trap placement_cleanup EXIT

existing_pg=$(complete_listing d image ls --filter "reference=$pg_tag" --format '{{.Repository}}:{{.Tag}}') ||
  die "could not list local images for $pg_tag"
[ -z "$existing_pg" ] || die "the local tag $pg_tag already exists"
d image inspect postgres:17-alpine >/dev/null 2>&1 || die "source image postgres:17-alpine is missing on the daemon"
pg_tagged=yes
d tag postgres:17-alpine "$pg_tag" || die "could not tag $pg_tag"
d push -q "$pg_tag" >/dev/null || die "could not push $pg_tag"

s1=$server_a
s2=$server_b
s3="c${scope}-$nonce"
start_server "$s1"
start_server "$s2"
start_server "$s3"
ip1=$(bash "$fixture" ip "$s1") || die "cannot find s1's address"
ip2=$(bash "$fixture" ip "$s2") || die "cannot find s2's address"
ip3=$(bash "$fixture" ip "$s3") || die "cannot find s3's address"

# Form one Swarm: s1 as manager, s2 and s3 as workers. The join token passes through a pipe, never a variable or log.
inside "$s1" docker swarm init --advertise-addr "$ip1" >/dev/null </dev/null || die "cannot init s1's Swarm"
join_worker() {
  local box=$1 ip=$2
  inside "$s1" docker swarm join-token -q worker </dev/null |
    inside "$box" sh -c 'read -r token && exec docker swarm join --advertise-addr "$1" --token "$token" "$2:2377"' sh "$ip" "$ip1" >/dev/null ||
    die "$box could not join s1's Swarm"
}
join_worker "$s2" "$ip2"
join_worker "$s3" "$ip3"
node1=$(inside "$s1" docker info --format '{{.Swarm.NodeID}}' </dev/null) || die "cannot read s1's node ID"
node2=$(inside "$s2" docker info --format '{{.Swarm.NodeID}}' </dev/null) || die "cannot read s2's node ID"
node3=$(inside "$s3" docker info --format '{{.Swarm.NodeID}}' </dev/null) || die "cannot read s3's node ID"
node_ready() { [ "$(inside "$s1" docker node inspect --format '{{.Status.State}}' "$1" </dev/null)" = ready ]; }
wait_for "s2 as a ready Swarm node" node_ready "$node2" || die "s2 did not become a ready node"
wait_for "s3 as a ready Swarm node" node_ready "$node3" || die "s3 did not become a ready node"

# Label the two workers by hand (slice 5 automates this). Leave s1 unlabelled so the agent's LabelOwnNode sets it.
inside "$s1" docker node update --label-add kedgr.server=db "$node2" >/dev/null </dev/null || die "cannot label s2"
inside "$s1" docker node update --label-add kedgr.server=api --label-add tier=api "$node3" >/dev/null </dev/null || die "cannot label s3"

cfg="$private/cli.json"
mdir="$private/manifest"
mkdir -p "$mdir" || die "cannot make the manifest directory"
cli() { local cmd=$1; shift; "$BIN" "$cmd" -e "$ENVN" --config "$cfg" "$@"; }
key_of() { sed -n 's/^key: //p' <<<"$1"; }

# Step 1: manifest with three servers, Compose pg on db, replicated web on tier=api, image cache with volume on api,
# and volume backups for pg and cache to fakes3.
# pg's named volume lives only inside fresh fakeserver s2, so the host daemon's refuse_existing_volume check does not apply.
printf '%s\n' \
  "services:" \
  "  postgres:" \
  "    image: $pg_tag" \
  "    environment:" \
  "      POSTGRES_HOST_AUTH_METHOD: \${POSTGRES_HOST_AUTH_METHOD}" \
  '    volumes: ["data:/var/lib/postgresql/data"]' \
  "    healthcheck:" \
  '      test: ["CMD-SHELL", "pg_isready -U postgres"]' \
  "      interval: 2s" \
  "      timeout: 2s" \
  "      retries: 15" \
  "      start_period: 2s" \
  "    networks:" \
  "      - env" \
  "volumes:" \
  "  data: {}" \
  "networks:" \
  "  env:" \
  "    external: true" \
  '    name: ${KEDGR_NETWORK}' >"$mdir/pg.yml"

write_placement_manifest() {
  local web_tier=${1:-api} cache_server=${2:-api}
  cat >"$mdir/kedgr.yml" <<YML
project: $PROJECT
servers:
  s1:
    ssh: ops@$s1
    address: $ip1
    agent: true
  db:
    ssh: ops@$s2
    address: $ip2
  api:
    ssh: ops@$s3
    address: $ip3
destinations:
  offsite:
    type: s3
    endpoint: http://$S3_LISTEN
    bucket: $S3_BUCKET
    access_key_secret: S3_ACCESS_KEY
    secret_key_secret: S3_SECRET_KEY
apps:
  pg:
    kind: compose
    file: pg.yml
    stateful: true
    placement:
      server: db
    env:
      plain:
        POSTGRES_HOST_AUTH_METHOD: trust
  web:
    kind: image
    image: $REG/e2e/web
    placement:
      labels:
        tier: $web_tier
    roles:
      web:
        replicas: 2
        health:
          test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1/"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3
  cache:
    kind: image
    image: $REG/e2e/web
    placement:
      server: $cache_server
    roles:
      cache:
        replicas: 1
        volumes: ["cachedata:/data"]
        health:
          test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1/"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3
backups:
  pgdata:
    app: pg
    volume: data
    destination: offsite
  cachedata:
    app: cache
    volume: cachedata
    destination: offsite
YML
}
write_placement_manifest api api

# Set up the agent on s1 from the manifest's s1 entry so setup writes agent.json server=s1 and LabelOwnNode labels s1.
"$BIN" setup -e "$ENVN" --server s1 --binary "$BIN" --no-install-docker \
  --manifest-dir "$mdir" --config "$cfg" --json </dev/null >"$private/setup.json" 2>"$LOG/placement-setup.stderr" ||
  { jq -r '.steps[]? | select(.status == "failed") | "\(.step): \(.detail)"' "$private/setup.json" >&2; die "setup failed on s1"; }
token=$(jq -er '.token | select(startswith("bty."))' "$private/setup.json") || die "setup returned no token"
token_env=$(jq -er --arg p "$PROJECT" --arg e "$ENVN" '.projects[$p].environments[$e].token_env' "$cfg") || die "the config names no token variable"
export "$token_env=$token"
pass "setup on s1 with manifest server s1"

# Install kedgr and a kedgr user on s2 and s3, register both on the stopped agent, and start kedgr-node on each.
prepare_worker() {
  local box=$1
  inside "$box" sh -c 'cat > /usr/local/bin/kedgr && chmod 755 /usr/local/bin/kedgr' <"$BIN" || die "cannot copy kedgr to $box"
  inside "$box" sh -ec 'useradd --system --no-create-home --shell /usr/sbin/nologin kedgr; usermod -aG docker kedgr' </dev/null ||
    die "cannot add the kedgr user to $box"
}
prepare_worker "$s2"
prepare_worker "$s3"

as_kedgr() { inside "$s1" setpriv --reuid=kedgr --regid=kedgr --init-groups "$@" </dev/null; }
inside "$s1" systemctl stop kedgr </dev/null || die "cannot stop the agent"
register_and_start_node() {
  local box=$1 node_id=$2 ip=$3 digest
  digest=$(as_kedgr /usr/local/bin/kedgr agent server-register "$node_id" "$ip:7711") || die "server-register failed for $box"
  digest=${digest#sha256:}
  printf '{"listen":"%s:7711","token_digest":"%s"}\n' "$ip" "$digest" |
    inside "$box" sh -ec 'install -d -m 755 /etc/kedgr; umask 027; cat > /etc/kedgr/node.json; chgrp kedgr /etc/kedgr/node.json' ||
    die "cannot write node.json on $box"
  inside "$box" systemctl reset-failed kedgr-node-e2e >/dev/null 2>&1 </dev/null || :
  inside "$box" systemd-run --quiet --unit kedgr-node-e2e --uid kedgr --gid kedgr -p StateDirectory=kedgr-node -p StateDirectoryMode=0700 \
    /usr/local/bin/kedgr node --config /etc/kedgr/node.json </dev/null || die "cannot start kedgr-node on $box"
  node_listening() { [ "$(inside "$s1" curl -s -o /dev/null -w '%{http_code}' "http://$ip:7711/v1.44/swarm" </dev/null)" = 401 ]; }
  wait_for "$box's node" node_listening || die "$box's node did not answer"
}
register_and_start_node "$s2" "$node2" "$ip2"
register_and_start_node "$s3" "$node3" "$ip3"
inside "$s1" systemctl start kedgr </dev/null || die "cannot start the agent"
wait_for "the agent" curl_local -fsS -o /dev/null "http://$ip1:7710/healthz" || die "the agent did not answer /healthz"

# Store the fake S3 credentials for backups.
printf 'AKIAE2ETESTACCESS' | cli secret set S3_ACCESS_KEY >/dev/null 2>&1 || die "cannot set S3_ACCESS_KEY"
printf 'e2e-test-secret-key-0123456789' | cli secret set S3_SECRET_KEY >/dev/null 2>&1 || die "cannot set S3_SECRET_KEY"

# Step 2: server list shows s1 labelled kedgr.server=s1 by the agent, plus db and api current.
out=$(cli server list --json </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-servers.json"
expect_code "server list answers" 0 "$code" "$out"
expect_eq "s1 carries kedgr.server=s1" s1 "$(jq -r '.[] | select(.name == "s1") | .labels["kedgr.server"] // empty' <<<"$out" 2>&1)"
expect_eq "db's node is current" current "$(jq -r '.[] | select(.name == "db") | .node // empty' <<<"$out" 2>&1)"
expect_eq "api's node is current" current "$(jq -r '.[] | select(.name == "api") | .node // empty' <<<"$out" 2>&1)"
expect_eq "api carries tier=api" api "$(jq -r '.[] | select(.name == "api") | .labels.tier // empty' <<<"$out" 2>&1)"

cd "$mdir" || die "cannot enter the manifest directory"

# Step 3: deploy pg (Compose on db). Container runs on s2 only, and the committed Compose dir exists on s2.
pg_project="$PROJECT-$ENVN-pg"
out=$(cli deploy pg --manifest-dir "$mdir" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-deploy-pg.out"
expect_code "deploy pg on db" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
s2_pg=$(complete_listing inside "$s2" docker ps --format '{{.Names}}' --filter "label=com.docker.compose.project=$pg_project") || die "cannot list s2 containers"
s1_pg=$(complete_listing inside "$s1" docker ps -a --format '{{.Names}}' --filter "label=com.docker.compose.project=$pg_project") || die "cannot list s1 containers"
if [ -n "$s2_pg" ]; then pass "pg container runs on s2"; else fail "pg container runs on s2" "none found"; fi
expect_eq "no pg container on s1" "" "$s1_pg"
if inside "$s2" test -d "/var/lib/kedgr-node/compose/$pg_project" </dev/null &&
  inside "$s2" test -f "/var/lib/kedgr-node/compose/$pg_project/.kedgr-committed" </dev/null; then
  pass "s2 holds the committed Compose project directory"
else
  fail "s2 holds the committed Compose project directory" "/var/lib/kedgr-node/compose/$pg_project missing or uncommitted"
fi

# Step 4: seed a table and row in pg through exec, and flush with CHECKPOINT so the live volume archive is clean.
out=$(cli exec pg -- psql -U postgres -c 'create table t(x int); insert into t values (42); checkpoint;' </dev/null 2>&1); code=$?
expect_code "seed table t in pg through exec" 0 "$code" "$out"
out=$(cli exec pg -- psql -U postgres -tAc 'select x from t' </dev/null 2>&1); code=$?
expect_code "read row back from pg" 0 "$code" "$out"
if grep -Fxq 42 <<<"$out"; then pass "pg holds row 42"; else fail "pg holds row 42" "$out"; fi

# Step 5: deploy web (2 replicas on tier=api). Every running replica runs on api and is healthy.
out=$(cli deploy web --version "$WEB_V1_DIGEST" --manifest-dir "$mdir" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-deploy-web.out"
expect_code "deploy web on tier=api" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
web_replicas=$(cli ps --json </dev/null | jq -c '[.[] | select(.app_key == "web") | .roles[].replicas[] | select(.state == "running")]') || die "ps --json failed for web"
printf '%s\n' "$web_replicas" >"$LOG/placement-web-replicas.json"
expect_eq "web has two running replicas" 2 "$(jq length <<<"$web_replicas")"
expect_eq "every web replica runs on api and is healthy" true "$(jq 'all(.[]; .server == "api" and .health == "healthy")' <<<"$web_replicas")"

# Step 6: deploy cache (image role with volume cachedata pinned to api). Volume on s3 carries Kedgr's scope labels.
cache_vol="${PROJECT}-${ENVN}_cachedata"
out=$(cli deploy cache --version "$WEB_V1_DIGEST" --manifest-dir "$mdir" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-deploy-cache.out"
expect_code "deploy cache on api" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish
vol_labels=$(inside "$s3" docker volume inspect --format '{{index .Labels "kedgr.project"}}/{{index .Labels "kedgr.environment"}}' "$cache_vol" </dev/null 2>&1) ||
  die "cannot inspect $cache_vol on s3: $vol_labels"
expect_eq "cachedata volume on s3 carries kedgr.project and kedgr.environment labels" "$PROJECT/$ENVN" "$vol_labels"
out=$(cli exec cache -- sh -ec "printf '%s' 'v-$nonce' > /data/k" </dev/null 2>&1); code=$?
expect_code "seed data inside cache volume through exec" 0 "$code" "$out"

# Step 7: run both volume backups and confirm both objects exist in fakes3.
out=$(cli backup run pgdata </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-backup-pgdata.out"
expect_code "backup run pgdata succeeds" 0 "$code" "$out"
pg_key=$(key_of "$out")
[ -n "$pg_key" ] || die "backup run pgdata printed no key"
out=$(cli backup run cachedata </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-backup-cachedata.out"
expect_code "backup run cachedata succeeds" 0 "$code" "$out"
cache_key=$(key_of "$out")
[ -n "$cache_key" ] || die "backup run cachedata printed no key"
s3_list=$(s3_objects "$PROJECT/$ENVN/") || die "cannot list fakes3 objects"
expect_eq "pgdata archive exists in fakes3" true "$(jq --arg k "$pg_key" 'any(.[]; .key == $k)' <<<"$s3_list")"
expect_eq "cachedata archive exists in fakes3" true "$(jq --arg k "$cache_key" 'any(.[]; .key == $k)' <<<"$s3_list")"

# Step 8: restore pgdata into a scratch volume on s2 and verify the row 42 from a throwaway read-only mount.
scratch="${PROJECT}-${ENVN}-restored-$nonce"
out=$(cli restore "$pg_key" --into "$scratch" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-restore-pgdata.out"
expect_code "restore pgdata into scratch volume on db" 0 "$code" "$out"
restored_from=$(inside "$s2" docker volume inspect --format '{{index .Labels "kedgr.restored-from"}}' "$scratch" </dev/null 2>&1) ||
  die "restored volume $scratch missing on s2: $restored_from"
expect_eq "restored volume on s2 carries kedgr.restored-from" "$pg_key" "$restored_from"
s1_vols=$(complete_listing inside "$s1" docker volume ls -q) || die "cannot list s1 volumes"
if grep -Fxq -- "$scratch" <<<"$s1_vols"; then fail "restored volume is absent on s1" "found $scratch on s1"; else pass "restored volume is absent on s1"; fi
verify_name="${PROJECT}-${ENVN}-verify-$nonce"
verify_cmd='cp -a /src/. /tmp/pgdata && chmod 700 /tmp/pgdata && rm -f /tmp/pgdata/postmaster.pid && pg_ctl -D /tmp/pgdata -l /tmp/pg.log -o "-k /tmp" -w start >/dev/null && val=$(psql -h /tmp -U postgres -tAc "select x from t") && pg_ctl -D /tmp/pgdata -m fast -w stop >/dev/null && printf "%s\n" "$val"'
got_row=$(inside "$s2" docker run --rm --name "$verify_name" --network none --user postgres -v "$scratch:/src:ro" --entrypoint sh "$pg_tag" -ec "$verify_cmd" </dev/null 2>&1); code=$?
expect_code "verify restored Postgres volume on s2" 0 "$code" "$got_row"
expect_eq "restored Postgres volume holds row 42" 42 "$(printf '%s' "$got_row" | tr -d '\r\n')"

# Helper: single Swarm service spec version index on s1 (asserts exactly one integer line).
service_version() {
  local svc=$1 out
  out=$(complete_listing inside "$s1" docker service inspect --format '{{.Version.Index}}' "$svc") || die "cannot inspect service $svc"
  [[ $out =~ ^[0-9]+$ ]] || die "expected one numeric version for $svc, got: $out"
  printf '%s' "$out"
}

# Step 9: changing web to tier=nope is refused before any service change or new release.
web_svc="$PROJECT-$ENVN-web-web"
web_ver_before=$(service_version "$web_svc")
web_hist_before=$(cli history web --json </dev/null | jq -c '[.[] | select((.id // 0) > 0) | .id]') || die "cannot read web history before"
write_placement_manifest nope api
out=$(cli deploy web --version "$WEB_V1_DIGEST" --manifest-dir "$mdir" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-refuse-web.out"
expect_code "deploy web with tier=nope is refused" 1 "$code" "$out"
expect_contains "refusal names the unsatisfiable placement" "$out" "app web role web: no ready, active server matches its placement"
web_ver_after=$(service_version "$web_svc")
web_hist_after=$(cli history web --json </dev/null | jq -c '[.[] | select((.id // 0) > 0) | .id]') || die "cannot read web history after"
expect_eq "web service spec version is unchanged" "$web_ver_before" "$web_ver_after"
expect_eq "web release history is unchanged" "$web_hist_before" "$web_hist_after"
write_placement_manifest api api

# Step 10: moving cache from api to db is refused before any change, and db gets no cachedata volume.
cache_svc="$PROJECT-$ENVN-cache-cache"
cache_ver_before=$(service_version "$cache_svc")
write_placement_manifest api db
out=$(cli deploy cache --version "$WEB_V1_DIGEST" --manifest-dir "$mdir" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-refuse-cache.out"
expect_code "deploy cache moving data from api to db is refused" 1 "$code" "$out"
expect_contains "refusal names the data-move guard" "$out" \
  "app cache keeps its data on server api; moving it to db is not supported. Back up its volumes, remove the app with its volumes, then deploy it on db and restore"
cache_ver_after=$(service_version "$cache_svc")
expect_eq "cache service spec version is unchanged" "$cache_ver_before" "$cache_ver_after"
s2_vols=$(complete_listing inside "$s2" docker volume ls -q) || die "cannot list s2 volumes"
if grep -Fxq -- "$cache_vol" <<<"$s2_vols"; then
  fail "no cachedata volume created on s2" "found $cache_vol on s2"
else
  pass "no cachedata volume created on s2"
fi
write_placement_manifest api api

# Step 11: kedgr migrate is refused on a cluster of several servers and leaves replicas and services unchanged.
ps_snapshot() {
  cli ps --json </dev/null | jq -cS '[.[] | {app: .app_key, roles: [.roles[]? | {role: .name, replicas: [.replicas[] | {id: .container_id, server: .server, state: .state}]}]}]'
}
ps_before=$(ps_snapshot) || die "cannot read ps before migrate"
svcs_before=$(complete_listing inside "$s1" docker service ls --format '{{.ID}} {{.Name}}' | sort) || die "cannot list services before migrate"
out=$(cli migrate --host "ops@$s2" --listen "$ip2:7710" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/placement-refuse-migrate.out"
expect_code "kedgr migrate on a multi-server cluster is refused" 1 "$code" "$out"
expect_contains "migrate refusal names the one-server limit" "$out" "kedgr migrate moves an environment whose cluster has one server"
ps_after=$(ps_snapshot) || die "cannot read ps after migrate"
svcs_after=$(complete_listing inside "$s1" docker service ls --format '{{.ID}} {{.Name}}' | sort) || die "cannot list services after migrate"
expect_eq "replicas are unchanged after refused migrate" "$ps_before" "$ps_after"
expect_eq "services are unchanged after refused migrate" "$svcs_before" "$svcs_after"

finish
