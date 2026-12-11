#!/bin/bash
# Multi-server cluster recovery drill (one manager plus workers, issue #16 section 8.4 / plan 5e):
# lose the agent's server (pg), restore state onto a replacement box (pg2), rejoin api1, redeploy,
# restore pg's volume, and confirm prune leaves pre-existing images (legacy and old-node acquired rows) intact.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
umask 077

TWO_SERVERS_NAME="cluster recovery"
. "$(dirname "$0")/../two-servers.sh"
# two-servers.sh already isolates HOME; run.sh looks for this line in every scenario that runs setup.
export HOME="$FS_HOME"

pg_box="$server_a"
api1_box="$server_b"
pg2_box="c${scope}-$nonce"

start_server "$pg_box"
start_server "$api1_box"
ip_pg=$(bash "$fixture" ip "$pg_box") || die "cannot find pg's address"
ip_api1=$(bash "$fixture" ip "$api1_box") || die "cannot find api1's address"

v1_image="$REG/e2e/web@$WEB_V1_DIGEST"
v2_image="$REG/e2e/web@$WEB_V2_DIGEST"
region=us-east-1
access=AKIAE2ETESTACCESS
s3_secret=e2e-test-secret-key-0123456789
app_secret=cluster-recovery-secret
into="$PROJECT-$ENVN-cluster-restore"
legacy_ref="e2e/recovery-legacy:1"

mdir="$private/manifest"
mkdir -p "$mdir"
cfg="$private/cli.json"

write_cluster_manifest() {
  local agent_box=$1 agent_ip=$2 include_temp=${3:-no}
  cat >"$mdir/kedgr.yml" <<YML
project: $PROJECT
servers:
  pg:
    ssh: ops@$agent_box
    address: $agent_ip
    agent: true
  api1:
    ssh: ops@$api1_box
    address: $ip_api1
    labels:
      tier: api
apps:
  store:
    kind: image
    image: $REG/e2e/web
    placement:
      server: pg
    env:
      secret: [RECOVERY_SECRET]
    roles:
      main:
        volumes: ["data:/usr/share/nginx/html"]
        entrypoint:
          - sh
          - -ec
          - |
            printf '%s' "\$RECOVERY_SECRET" | sha256sum > /usr/share/nginx/html/recovery-secret.sha256
            exec nginx -g 'daemon off;'
        health:
          test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1/"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3
  api:
    kind: image
    image: $REG/e2e/web
    placement:
      labels:
        tier: api
    roles:
      web:
        replicas: 1
        health:
          test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1/"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3
YML
  if [ "$include_temp" = yes ]; then
    cat >>"$mdir/kedgr.yml" <<YML
  temp:
    kind: image
    image: $REG/e2e/web
    placement:
      server: pg
    roles:
      main:
        replicas: 1
        health:
          test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1/"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3
YML
  fi
  cat >>"$mdir/kedgr.yml" <<YML
destinations:
  offsite:
    type: s3
    endpoint: http://$S3_LISTEN
    bucket: $S3_BUCKET
    region: $region
    access_key_secret: S3_ACCESS_KEY
    secret_key_secret: S3_SECRET_KEY
state_backup:
  destination: offsite
backups:
  store-data:
    app: store
    volume: data
    destination: offsite
YML
}

cli() { local cmd=$1; shift; "$BIN" "$cmd" -e "$ENVN" --config "$cfg" "$@"; }

workload_key() {
  local key
  key=$(jq -er '.key | strings' <<<"$1") || return 1
  [[ $key == "$PROJECT/$ENVN/$2/"* ]] || return 1
  printf '%s\n' "$key"
}

# Step 1: set up pg and api1, deploy, seed pg's volume, record old-node and legacy acquired_images rows,
# and take both a workload volume backup and a state backup to fakes3.
write_cluster_manifest "$pg_box" "$ip_pg" yes
cd "$mdir" || die "cannot enter manifest directory"

"$BIN" setup -e "$ENVN" --binary "$BIN" --no-install-docker \
  --manifest-dir "$mdir" --config "$cfg" --json </dev/null >"$private/setup-initial.json" 2>"$private/setup-initial.stderr" ||
  { jq -r '.steps[]? | select(.status == "failed") | "\(.step): \(.detail)"' "$private/setup-initial.json" >&2; die "initial setup -e failed"; }
expect_eq "initial setup -e covers pg and api1" '["pg","api1"]' \
  "$(jq -sc '[.[].server]' "$private/setup-initial.json")"
expect_eq "initial setup -e reports ok on both servers" true \
  "$(jq -s 'length == 2 and all(.[]; .ok)' "$private/setup-initial.json")"

pg_setup=$(jq -sc '.[0]' "$private/setup-initial.json")
token=$(jq -er '.token | select(startswith("bty."))' <<<"$pg_setup") || die "setup returned no token on pg"
token_env=$(jq -er --arg p "$PROJECT" --arg e "$ENVN" '.projects[$p].environments[$e].token_env' "$cfg") || die "config names no token variable"
export "$token_env=$token"
saved_key=$(jq -er '.key_copy | strings' <<<"$pg_setup") || die "setup on pg did not save an encryption key copy"
test -f "$saved_key" || die "saved encryption key does not exist at $saved_key"
pass "set up pg and api1 and saved encryption key copy"

printf '%s' "$app_secret" | cli secret set RECOVERY_SECRET >/dev/null
printf '%s' "$app_secret" | sha256sum >"$private/expected-secret.sha256"
printf '%s' "$access" | cli secret set S3_ACCESS_KEY >/dev/null
printf '%s' "$s3_secret" | cli secret set S3_SECRET_KEY >/dev/null

# Deploy store (on pg) and api (on api1) at V2, plus temp (on pg) at V1 so acquired_images records pg1's node ID for V1.
# Removing temp leaves V1 unreferenced by any applied release or running container, so only its old-node provenance protects it.
cli deploy store --version "$WEB_V2_DIGEST" --manifest-dir "$mdir" >/dev/null || die "deploy store on pg failed"
cli deploy api --version "$WEB_V2_DIGEST" --manifest-dir "$mdir" >/dev/null || die "deploy api on api1 failed"
cli deploy temp --version "$WEB_V1_DIGEST" --manifest-dir "$mdir" >/dev/null || die "deploy temp on pg failed"
cli remove temp >/dev/null || die "remove temp on pg failed"
write_cluster_manifest "$pg_box" "$ip_pg" no

ps_before=$(cli ps --json </dev/null) || die "ps --json failed before recovery"
expect_eq "store runs healthy on pg before loss" '["pg"]' \
  "$(jq -c '[.[] | select(.app_key == "store") | .roles[].replicas[] | select(.state == "running" and .health == "healthy") | .server] | sort' <<<"$ps_before")"
expect_eq "api runs healthy on api1 before loss" '["api1"]' \
  "$(jq -c '[.[] | select(.app_key == "api") | .roles[].replicas[] | select(.state == "running" and .health == "healthy") | .server] | sort' <<<"$ps_before")"

pg1_node=$(inside "$pg_box" docker info --format '{{.Swarm.NodeID}}' </dev/null) || die "cannot read pg1 node ID"
v1_id=$(inside "$pg_box" docker image inspect --format '{{.Id}}' "$v1_image" </dev/null) || die "cannot inspect V1 image on pg1"
[ -n "$pg1_node" ] && [ -n "$v1_id" ] || die "missing pg1 node ID or V1 image ID"

# Create a distinct pre-existing image archive that will also be loaded onto pg2 before restore, and insert a legacy
# (node_id = '') acquired_images row for it so step 8 proves prune leaves both legacy and old-node rows untouched.
inside "$pg_box" sh -ec 'mkdir -p /tmp/legacy-empty && tar -cf - -C /tmp/legacy-empty . | docker import - "$1" >/dev/null && rm -rf /tmp/legacy-empty' sh "$legacy_ref" </dev/null ||
  die "cannot create legacy image on pg1"
legacy_id=$(inside "$pg_box" docker image inspect --format '{{.Id}}' "$legacy_ref" </dev/null) || die "cannot inspect legacy image on pg1"
[ -n "$legacy_id" ] && [ "$legacy_id" != "$v1_id" ] || die "unexpected legacy image ID: $legacy_id"
inside "$pg_box" docker save "$legacy_ref" </dev/null >"$private/legacy.tar" || die "cannot save legacy image archive"

state_db="/var/lib/kedgr/environments/$PROJECT/$ENVN/state/state.db"
inside "$pg_box" systemctl stop kedgr </dev/null || die "cannot stop agent to seed legacy acquired_images row"
scp -q "root@$pg_box:$state_db" "$private/pg1-state.db" || die "cannot copy state.db from pg1"
scp -q "root@$pg_box:$state_db-wal" "$private/pg1-state.db-wal" 2>/dev/null || :
scp -q "root@$pg_box:$state_db-shm" "$private/pg1-state.db-shm" 2>/dev/null || :
python3 - "$private/pg1-state.db" "$ENVN" "$pg1_node" "$v1_image" "$v1_id" "$legacy_ref" "$legacy_id" <<'PY'
import sqlite3, sys
db_path, env, pg1_node, v1_ref, v1_id, legacy_ref, legacy_id = sys.argv[1:8]
con = sqlite3.connect(db_path)
rows = con.execute(
    "SELECT node_id, ref, image_id FROM acquired_images WHERE environment=? AND node_id=? AND ref=?",
    (env, pg1_node, v1_ref),
).fetchall()
if rows != [(pg1_node, v1_ref, v1_id)]:
    raise SystemExit(f"expected genuine old-node acquired_images row for V1, got {rows!r}")
con.execute(
    "INSERT INTO acquired_images(environment, node_id, ref, image_id) VALUES(?, '', ?, ?)",
    (env, legacy_ref, legacy_id),
)
con.commit()
con.execute("PRAGMA wal_checkpoint(TRUNCATE)")
con.close()
PY
scp -q "$private/pg1-state.db" "root@$pg_box:$state_db" || die "cannot copy updated state.db back to pg1"
inside "$pg_box" sh -ec 'chown kedgr:kedgr "$1" && chmod 600 "$1" && rm -f "$1-wal" "$1-shm"' sh "$state_db" </dev/null ||
  die "cannot fix state.db permissions on pg1"
inside "$pg_box" systemctl start kedgr </dev/null || die "cannot restart agent on pg1"
wait_for "agent on pg1 after seeding legacy row" curl_local -fsS -o /dev/null "http://$ip_pg:7710/healthz" ||
  die "agent on pg1 did not answer /healthz"

printf 'cluster-recovery %s/%s\n\0\377\n' "$PROJECT" "$ENVN" >"$private/seed"
cli exec store -i -- sh -c 'cat > /usr/share/nginx/html/recovery.bin' <"$private/seed" || die "cannot seed store volume on pg"
cli exec store -i -- wget -qO- http://127.0.0.1/recovery.bin </dev/null >"$private/served-pg1" || die "cannot read seeded bytes on pg"
cmp -s "$private/seed" "$private/served-pg1" || die "pg did not serve the seeded bytes"

backup=$(cli backup run store-data --json) || die "backup run store-data failed"
backup_key=$(workload_key "$backup" store/data/store-data) || die "workload backup returned unexpected key: $backup"
snapshot=$(cli state-backup --json) || die "state-backup failed"
snapshot_key=$(workload_key "$snapshot" berthy-state) || die "state backup returned unexpected key: $snapshot"
pass "seeded pg volume and completed workload and state backups to fakes3"

# Step 2: remove pg completely.
close_forward "$pg_box" || die "could not close forward for pg"
bash "$fixture" rm "$pg_box" >/dev/null || die "could not remove pg"
existing=$(complete_listing d ps -a --format '{{.Names}}') || die "could not list Docker containers after removing pg"
if grep -Fxq -- "$pg_box" <<<"$existing"; then die "pg still exists after removal"; fi
pass "pg is gone before recovery begins"

# Step 3: start replacement box pg2, preload the two pre-existing images (matching the old-node and legacy acquired rows),
# run state-restore, point the manifest's agent entry at pg2, and run setup --server pg --key-file.
start_server "$pg2_box"
ip_pg2=$(bash "$fixture" ip "$pg2_box") || die "cannot find pg2's address"
inside "$pg2_box" docker pull -q "$v1_image" >/dev/null </dev/null || die "cannot preload V1 image on pg2"
inside "$pg2_box" docker load -q <"$private/legacy.tar" >/dev/null || die "cannot preload legacy image on pg2"
expect_eq "pre-existing V1 image matches old-node row ID on pg2" "$v1_id" \
  "$(inside "$pg2_box" docker image inspect --format '{{.Id}}' "$v1_image" </dev/null)"
expect_eq "pre-existing legacy image matches legacy row ID on pg2" "$legacy_id" \
  "$(inside "$pg2_box" docker image inspect --format '{{.Id}}' "$legacy_ref" </dev/null)"

inside "$pg2_box" install -d -m 0700 /var/lib/kedgr </dev/null || die "cannot create /var/lib/kedgr on pg2"
scp -q "$BIN" "root@$pg2_box:/root/kedgr" || die "cannot copy kedgr to pg2"
scp -q "$saved_key" "root@$pg2_box:/root/recovery.key" || die "cannot copy saved key to pg2"
inside "$pg2_box" chmod 600 /root/recovery.key </dev/null
inside "$pg2_box" env KEDGR_S3_ACCESS_KEY="$access" KEDGR_S3_SECRET_KEY="$s3_secret" \
  /root/kedgr state-restore --project "$PROJECT" --endpoint "http://$S3_LISTEN" \
  --bucket "$S3_BUCKET" --region "$region" --object "$snapshot_key" \
  --out "/var/lib/kedgr/environments/$PROJECT/$ENVN/state" --key-file /root/recovery.key </dev/null ||
  die "state-restore on pg2 failed"

swarm_state=$(inside "$pg2_box" docker info --format '{{.Swarm.LocalNodeState}}' </dev/null)
[ "$swarm_state" = inactive ] || die "pg2's Swarm was already $swarm_state before setup"

write_cluster_manifest "$pg2_box" "$ip_pg2" no
"$BIN" setup -e "$ENVN" --server pg --key-file "$saved_key" --binary "$BIN" --no-install-docker \
  --manifest-dir "$mdir" --config "$cfg" --json </dev/null >"$private/setup-pg2.json" 2>"$private/setup-pg2.stderr" ||
  { jq -r '.steps[]? | select(.status == "failed") | "\(.step): \(.detail)"' "$private/setup-pg2.json" >&2; die "setup --server pg --key-file failed on pg2"; }
expect_eq "setup --server pg --key-file on pg2 reports ok" true "$(jq -r '.ok' "$private/setup-pg2.json")"
jq -e 'any(.steps[]; .step == "swarm" and .status == "changed")' "$private/setup-pg2.json" >/dev/null ||
  die "setup --key-file did not initialize pg2's Swarm"
token=$(jq -er '.token | select(startswith("bty."))' "$private/setup-pg2.json") || die "setup on pg2 returned no token"
token_env=$(jq -er --arg p "$PROJECT" --arg e "$ENVN" '.projects[$p].environments[$e].token_env' "$cfg") || die "config names no token variable after pg2 setup"
export "$token_env=$token"

secrets=$(complete_listing cli secret list) || die "could not list secrets on pg2"
grep -Fxq -- 'name: RECOVERY_SECRET' <<<"$secrets" || die "pg2 did not recover RECOVERY_SECRET"
pass "state-restore and setup --key-file brought up pg2 with secrets intact"

# Step 4: on api1, leave the dead Swarm by hand as documented.
inside "$api1_box" docker swarm leave --force </dev/null >/dev/null || die "docker swarm leave --force failed on api1"
api1_swarm=$(inside "$api1_box" docker info --format '{{.Swarm.LocalNodeState}}' </dev/null)
expect_eq "api1 left the old Swarm" inactive "$api1_swarm"

# Step 5: kedgr setup -e joins api1 to pg2's new Swarm and re-registers its node.
"$BIN" setup -e "$ENVN" --binary "$BIN" --no-install-docker \
  --manifest-dir "$mdir" --config "$cfg" --json </dev/null >"$private/setup-rejoin.json" 2>"$private/setup-rejoin.stderr" ||
  { jq -r '.steps[]? | select(.status == "failed") | "\(.step): \(.detail)"' "$private/setup-rejoin.json" >&2; die "setup -e rejoin failed"; }
expect_eq "setup -e rejoin covers pg and api1" '["pg","api1"]' \
  "$(jq -sc '[.[].server]' "$private/setup-rejoin.json")"
expect_eq "setup -e rejoin reports ok on both servers" true \
  "$(jq -s 'length == 2 and all(.[]; .ok)' "$private/setup-rejoin.json")"

srv_json=$(cli server list --json </dev/null) || die "server list failed after rejoin"
expect_eq "server list shows pg and api1 ready and active" '["api1","pg"]' \
  "$(jq -c '[.[] | select(.state == "ready" and .availability == "active") | .name] | sort' <<<"$srv_json")"
pass "api1 rejoined pg2's cluster through kedgr setup -e"

# Step 6: kedgr deploy -> healthy on both pg (pg2) and api1, serving the recovered secret.
out=$(cli deploy --version "store=$WEB_V2_DIGEST" --version "api=$WEB_V2_DIGEST" --manifest-dir "$mdir" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/recovery-deploy.out"
expect_code "kedgr deploy on rebuilt cluster succeeds" 0 "$code" "$out"
[ "$code" -eq 0 ] || finish

ps_after=$(cli ps --json </dev/null) || die "ps --json failed after recovery deploy"
expect_eq "store runs healthy on pg after recovery" '["pg"]' \
  "$(jq -c '[.[] | select(.app_key == "store") | .roles[].replicas[] | select(.state == "running" and .health == "healthy") | .server] | sort' <<<"$ps_after")"
expect_eq "api runs healthy on api1 after recovery" '["api1"]' \
  "$(jq -c '[.[] | select(.app_key == "api") | .roles[].replicas[] | select(.state == "running" and .health == "healthy") | .server] | sort' <<<"$ps_after")"

cli exec store -i -- wget -qO- http://127.0.0.1/recovery-secret.sha256 </dev/null >"$private/served-secret.sha256" ||
  die "cannot read secret digest from store on pg2"
cmp -s "$private/expected-secret.sha256" "$private/served-secret.sha256" ||
  die "store on pg2 served a different RECOVERY_SECRET digest"
pass "rebuilt cluster deployed store on pg and api on api1 with recovered secret"

# Step 7: kedgr restore brings back the volume that was on pg.
listed=$(complete_listing cli backup list --json) || die "could not list backups on pg2"
jq -e --arg key "$backup_key" '[.[] | select(.key == $key)] | length == 1' <<<"$listed" >/dev/null ||
  die "pg2 did not list the workload backup $backup_key"
vols_before=$(complete_listing inside "$pg2_box" docker volume ls -q) || die "could not list pg2 volumes before restore"
if grep -Fxq -- "$into" <<<"$vols_before"; then die "pg2 already has restore volume $into"; fi

out=$(cli restore "$backup_key" --into "$into" </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/recovery-restore.out"
expect_code "kedgr restore brings back pg's volume on pg2" 0 "$code" "$out"
restored_from=$(inside "$pg2_box" docker volume inspect --format '{{index .Labels "kedgr.restored-from"}}' "$into" </dev/null) ||
  die "restored volume $into missing on pg2"
expect_eq "restored volume carries kedgr.restored-from label" "$backup_key" "$restored_from"

inside "$pg2_box" docker run --rm --log-driver none --network none --entrypoint cat \
  --mount "type=volume,source=$into,target=/restored,readonly" "$v2_image" /restored/recovery.bin </dev/null >"$private/restored" ||
  die "cannot read restored volume on pg2"
cmp -s "$private/seed" "$private/restored" || die "restored volume bytes differ from pg1 seed"

# Match the recovery guide: stop writers, copy the restored data into the app's volume, start the app again, and verify.
store_vol="${PROJECT}-${ENVN}_data"
cli scale store --replicas 0 >/dev/null || die "cannot scale store to 0 before copying restored volume"
inside "$pg2_box" docker run --rm --log-driver none --network none --entrypoint sh \
  --mount "type=volume,source=$into,target=/restored,readonly" \
  --mount "type=volume,source=$store_vol,target=/target" \
  "$v2_image" -ec 'cp -a /restored/recovery.bin /target/recovery.bin' </dev/null ||
  die "cannot copy restored bytes into $store_vol on pg2"
cli scale store --replicas 1 >/dev/null || die "cannot scale store back to 1 after copying restored volume"
cli wait store --healthy >/dev/null || die "store did not become healthy after volume copy on pg2"
cli exec store -i -- wget -qO- http://127.0.0.1/recovery.bin </dev/null >"$private/served-pg2" ||
  die "cannot read restored bytes from store on pg2"
cmp -s "$private/seed" "$private/served-pg2" || die "pg2 store did not serve restored bytes"
pass "restored pg's volume on pg2, copied into app volume with writers stopped, and verified bytes"

# Step 8: prune on pg2 removes no image that was there before the restore (neither legacy nor old-node acquired rows).
out=$(cli prune </dev/null 2>&1); code=$?
printf '%s\n' "$out" >"$LOG/recovery-prune.out"
expect_code "kedgr prune succeeds on rebuilt cluster" 0 "$code" "$out"

pg2_images=$(complete_listing inside "$pg2_box" docker image ls -q --no-trunc) || die "could not list images on pg2 after prune"
if grep -Fxq -- "$v1_id" <<<"$pg2_images"; then
  pass "prune on pg2 kept pre-existing image referenced by old-node acquired_images row"
else
  fail "prune on pg2 kept pre-existing image referenced by old-node acquired_images row" "missing $v1_id after prune"
fi
if grep -Fxq -- "$legacy_id" <<<"$pg2_images"; then
  pass "prune on pg2 kept pre-existing image referenced by legacy acquired_images row"
else
  fail "prune on pg2 kept pre-existing image referenced by legacy acquired_images row" "missing $legacy_id after prune"
fi

finish
