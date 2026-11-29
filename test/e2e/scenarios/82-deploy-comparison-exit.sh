#!/bin/bash
# Check comparison exit statuses against a real agent and Swarm.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

manifest() {
  cat <<YML
project: $PROJECT
network: $NETWORK
apps:
  web:
    kind: image
    image: $REG/e2e/web
    roles:
      main:
        replicas: $1
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          retries: 3
YML
  if [ "${2:-}" = dependent ]; then
    cat <<YML
  worker:
    kind: image
    image: $REG/e2e/web
    depends_on: [web]
    roles:
      main: {}
YML
  fi
}

manifest 1 | write_manifest
args=(web --manifest-dir "$MAN" --version "$WEB_V1_DIGEST")
out=$(adm deploy "${args[@]}" --dry-run --diff 2>&1); code=$?
expect_code "ordinary first preview" 0 "$code" "$out"
expect_contains "ordinary first preview is new" "$out" "new app"
out=$(adm deploy "${args[@]}" --dry-run --detailed-exitcode 2>&1); code=$?
expect_code "detailed first preview changed" 5 "$code" "$out"
out=$(adm deploy "${args[@]}" 2>&1); code=$?
expect_code "deploy baseline" 0 "$code" "$out"
expect_contains "baseline reached terminal success" "$out" "succeeded"
out=$(adm deploy "${args[@]}" --dry-run --diff 2>&1); code=$?
expect_code "ordinary unchanged preview" 0 "$code" "$out"
expect_contains "ordinary unchanged preview says no changes" "$out" "no changes"
out=$(adm deploy "${args[@]}" --dry-run --detailed-exitcode 2>&1); code=$?
expect_code "detailed unchanged preview" 0 "$code" "$out"

manifest 2 | write_manifest
out=$(adm deploy --manifest-dir "$MAN" --version "web=$WEB_V1_DIGEST" --dry-run --detailed-exitcode 2>&1); code=$?
expect_code "project replica comparison changed" 5 "$code" "$out"
expect_eq "preview leaves baseline replicas running" 1 "$(service_spec "$PROJECT-$ENVN-web-main" | jq -r '.Mode.Replicated.Replicas')"

manifest 2 dependent | write_manifest
out=$(adm deploy --manifest-dir "$MAN" --version "web=$WEB_V1_DIGEST" --version "worker=$PROJECT-missing" --dry-run --detailed-exitcode 2>&1); code=$?
expect_code "later comparison failure wins" 1 "$code" "$out"
expect_contains "missing image diagnostic" "$out" "agent returned HTTP 400: operation unavailable or invalid"
expect_contains "first comparison was planned" "$out" "web  planned"
expect_contains "dependent comparison failed" "$out" "worker  failed"

finish
