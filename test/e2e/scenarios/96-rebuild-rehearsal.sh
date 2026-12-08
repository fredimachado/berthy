#!/bin/bash
# Rehearse the guide's second-server rebuild with separate Docker daemons and fakes3.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"
umask 077

TWO_SERVERS_NAME="rebuild rehearsal"
. "$(dirname "$0")/../two-servers.sh"
# two-servers.sh already isolates HOME; run.sh looks for this line in every scenario that runs setup.
export HOME="$FS_HOME"
# setup.sh already called start_s3. Its in-memory bucket must survive the loss of A.
start_server "$server_a"
start_server "$server_b"
ip_a=$(bash "$fixture" ip "$server_a")
ip_b=$(bash "$fixture" ip "$server_b")
inside "$server_a" docker swarm init --advertise-addr "$ip_a" >/dev/null

image="$REG/e2e/web@$WEB_V1_DIGEST"
region=us-east-1
access=AKIAE2ETESTACCESS
s3_secret=e2e-test-secret-key-0123456789
app_secret=rehearsal-app-secret
into="$PROJECT-$ENVN-rebuild-restore"
cat <<YML | write_manifest
project: $PROJECT
apps:
  web:
    kind: image
    image: $REG/e2e/web
    env:
      secret: [REBUILD_SECRET]
    roles:
      main:
        volumes: ["data:/usr/share/nginx/html"]
        entrypoint:
          - sh
          - -ec
          - |
            printf '%s' "\$REBUILD_SECRET" | sha256sum > /usr/share/nginx/html/rebuild-secret.sha256
            exec nginx -g 'daemon off;'
        health:
          test: ["CMD", "wget", "-q", "-O", "/dev/null", "http://127.0.0.1/"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3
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
  web-data:
    app: web
    volume: data
    destination: offsite
YML
cd "$MAN"
cfg="$private/cli.json"
setup_on() {
  local server=$1 ip=$2 token token_env
  shift 2
  if ! "$BIN" setup -e "$ENVN" --host "ops@$server" --listen "$ip:7710" \
    --config "$cfg" --binary "$BIN" --no-install-docker --json "$@" \
    </dev/null > "$private/setup.json" 2>"$LOG/rebuild-setup-$server.stderr"; then
    jq -r '.steps[]? | select(.status == "failed") | "\(.step): \(.detail)"' "$private/setup.json" >&2
    die "setup failed on $server"
  fi
  token=$(jq -er '.token | select(startswith("bty."))' "$private/setup.json")
  token_env=$(jq -er --arg p "$PROJECT" --arg e "$ENVN" '.projects[$p].environments[$e].token_env' "$cfg")
  export "$token_env=$token"
}
cli() { local cmd=$1; shift; "$BIN" "$cmd" -e "$ENVN" --config "$cfg" "$@"; }
deployed_image() {
  inside "$1" docker service inspect "$NETWORK-web-main" --format '{{.Spec.TaskTemplate.ContainerSpec.Image}}'
}
workload_key() {
  local key
  key=$(jq -er '.key | strings' <<<"$1") || return 1
  [[ $key == "$PROJECT/$ENVN/$2/"* ]] || return 1
  printf '%s\n' "$key"
}

setup_on "$server_a" "$ip_a"
saved_key=$(jq -er '.key_copy | strings' "$private/setup.json")
test -f "$saved_key" || die "setup on A did not save the key"
printf '%s' "$app_secret" | cli secret set REBUILD_SECRET
printf '%s' "$app_secret" | sha256sum > "$private/expected-secret.sha256"
printf '%s' "$access" | cli secret set S3_ACCESS_KEY
printf '%s' "$s3_secret" | cli secret set S3_SECRET_KEY
cli deploy web --version "$WEB_V1_DIGEST"
before_image=$(deployed_image "$server_a")
[ "$before_image" = "$image" ] || die "A did not deploy the expected digest"
before_release=$(cli history web --json | jq -ceS --arg digest "$WEB_V1_DIGEST" \
  'select(length == 1) | .[0] | select(.app == "web" and .id > 0 and (.digest | endswith($digest)))') ||
  die "expected exactly one release for the deployed digest on A"
printf 'rebuild %s/%s\n\0\377\n' "$PROJECT" "$ENVN" > "$private/seed"
cli exec web -i -- sh -c 'cat > /usr/share/nginx/html/rebuild.bin' < "$private/seed"
# Stream stdout to preserve binary bytes through the CLI.
cli exec web -i -- wget -qO- http://127.0.0.1/rebuild.bin </dev/null > "$private/served-a"
cmp -s "$private/seed" "$private/served-a" || die "A did not serve the seeded bytes"

backup=$(cli backup run web-data --json)
backup_key=$(workload_key "$backup" web/data/web-data) || die "workload backup returned an unexpected key"
snapshot=$(cli state-backup --json)
snapshot_key=$(workload_key "$snapshot" berthy-state) || die "state backup returned an unexpected key"
pass "A served the seed and completed both backups"

close_forward "$server_a"
bash "$fixture" rm "$server_a"
existing=$(complete_listing d ps -a --format '{{.Names}}') || die "could not list Docker containers after removing A"
if grep -Fxq -- "$server_a" <<<"$existing"; then die "A still exists"; fi
pass "A is gone before recovery begins"

inside "$server_b" install -d -m 0700 /var/lib/kedgr
scp -q "$BIN" "root@$server_b:/root/kedgr"
scp -q "$saved_key" "root@$server_b:/root/rebuild.key"
inside "$server_b" chmod 600 /root/rebuild.key
inside "$server_b" env KEDGR_S3_ACCESS_KEY="$access" KEDGR_S3_SECRET_KEY="$s3_secret" \
  /root/kedgr state-restore --project "$PROJECT" --endpoint "http://$S3_LISTEN" \
  --bucket "$S3_BUCKET" --region "$region" --object "$snapshot_key" \
  --out "/var/lib/kedgr/environments/$PROJECT/$ENVN/state" --key-file /root/rebuild.key
swarm_state=$(inside "$server_b" docker info --format '{{.Swarm.LocalNodeState}}')
[ "$swarm_state" = inactive ] || die "B's Swarm was already $swarm_state before setup"
setup_on "$server_b" "$ip_b" --key-file "$saved_key"
jq -e 'any(.steps[]; .step == "swarm" and .status == "changed")' "$private/setup.json" >/dev/null ||
  die "setup --key-file did not initialize B's Swarm"
pass "setup --key-file initialized B's Swarm"
cli doctor
services=$(complete_listing inside "$server_b" docker service ls --format '{{.Name}}') || die "could not list B's services"
if grep -Fxq -- "$NETWORK-web-main" <<<"$services"; then die "B already has the workload"; fi
secrets=$(complete_listing cli secret list) || die "could not list B's secrets"
grep -Fxq -- 'name: REBUILD_SECRET' <<<"$secrets" || die "B did not recover the secret"
restored_release=$(cli history web --json | jq -ceS 'select(length == 1) | .[0]') ||
  die "expected exactly one recovered release on B"
[ "$restored_release" = "$before_release" ] || die "B's recovered release record differs from A's"

cli deploy web --version "$WEB_V1_DIGEST"
after_image=$(deployed_image "$server_b")
[ "$after_image" = "$before_image" ] || die "B deployed a different digest"
cli exec web -i -- wget -qO- http://127.0.0.1/rebuild-secret.sha256 </dev/null > "$private/served-secret.sha256"
cmp -s "$private/expected-secret.sha256" "$private/served-secret.sha256" ||
  die "B served a different secret digest"
pass "B recovered A's release record, deployed its image and served the expected secret digest"

listed=$(complete_listing cli backup list --json) || die "could not list B's backups"
jq -e --arg key "$backup_key" '[.[] | select(.key == $key)] | length == 1' <<<"$listed" >/dev/null ||
  die "B did not list the workload backup"
volumes=$(complete_listing inside "$server_b" docker volume ls -q) || die "could not list B's volumes"
if grep -Fxq -- "$into" <<<"$volumes"; then die "B's restore volume already exists"; fi
cli restore "$backup_key" --into "$into"
restored_from=$(inside "$server_b" docker volume inspect --format '{{index .Labels "kedgr.restored-from"}}' "$into")
[ "$restored_from" = "$backup_key" ] || die "B's restored volume has the wrong backup key"
# Like the guide's database recipe, load the recovered file into the redeployed app.
inside "$server_b" docker run --rm --log-driver none --network none --entrypoint cat \
  --mount "type=volume,source=$into,target=/restored,readonly" "$image" /restored/rebuild.bin > "$private/restored"
cmp -s "$private/seed" "$private/restored" || die "B's restored volume differs from the seed"
cli exec web -i -- sh -c 'cat > /usr/share/nginx/html/rebuild.bin' < "$private/restored"
cli wait web --healthy
cli exec web -i -- wget -qO- http://127.0.0.1/rebuild.bin </dev/null > "$private/served-b"
cmp -s "$private/seed" "$private/served-b" || die "B did not serve the seeded bytes"
pass "B restored and served the seed byte for byte"
finish
