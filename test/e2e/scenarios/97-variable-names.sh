#!/bin/bash
# 97-variable-names proves that image apps pass variable names with hyphens or dots through to Swarm. Exec shows the
# plain values and redacts the mapped secret and the filled template. Compose apps refuse those names and explain why.
set -uo pipefail
. "$(dirname "$0")/../lib.sh"
. "$RUN/digests.env"

# expect_line NAME TEXT LINE: TEXT has LINE as one whole line.
expect_line() {
  if grep -qxF -- "$3" <<<"$2"; then
    pass "$1"
  else
    fail "$1" "no line '$3'"
    detail_block "$2"
  fi
}

write_manifest <<YML
project: $PROJECT
network: $NETWORK
apps:
  web:
    kind: image
    image: $REG/e2e/web
    roles:
      main:
        health:
          test: ["CMD", "true"]
          interval: 2s
          timeout: 2s
          start_period: 1s
          retries: 3
    env:
      plain:
        services__web-api__http__0: http://web-api-main:8080
        discovery.type: single-node
      secret:
        - services__web-api__key: WEB_KEY
      template:
        ConnectionStrings__web-db: "postgres://app:\${WEB_KEY}@db/app"
YML

out=$("$BIN" config validate -e "$ENVN" --manifest-dir "$MAN" 2>&1); code=$?
expect_code "the image app's variable names validate" 0 "$code" "$out"
out=$(printf 'k3y' | adm secret set WEB_KEY 2>&1); code=$?
expect_code "secret WEB_KEY is set" 0 "$code" "$out"
out=$(adm deploy web --version v1 --manifest-dir "$MAN" 2>&1); code=$?
expect_code "deploy web" 0 "$code" "$out"

spec=$(service_spec "$PROJECT-$ENVN-web-main" 2>&1); code=$?
expect_code "read the web service spec" 0 "$code" "$spec"
expect_contains "the service spec has the service discovery variable" "$spec" '"services__web-api__http__0=http://web-api-main:8080"'
expect_contains "the service spec has the discovery.type setting" "$spec" '"discovery.type=single-node"'
expect_contains "the service spec has the mapped secret" "$spec" '"services__web-api__key=k3y"'
expect_contains "the service spec has the filled template" "$spec" '"ConnectionStrings__web-db=postgres://app:k3y@db/app"'

web_env=$(adm exec web -- env 2>&1); code=$?
expect_code "exec reads the environment of web" 0 "$code" "$web_env"
expect_line "exec shows the service discovery variable" "$web_env" 'services__web-api__http__0=http://web-api-main:8080'
expect_line "exec shows the discovery.type setting" "$web_env" 'discovery.type=single-node'
expect_line "exec redacts the mapped secret" "$web_env" 'services__web-api__key=[redacted]'
expect_line "exec redacts the whole filled template" "$web_env" 'ConnectionStrings__web-db=[redacted]'
expect_not_contains "exec hides the secret value" "$web_env" 'k3y'

compose_dir=$RUN/compose-variable-names
mkdir -p "$compose_dir"
cat > "$compose_dir/berthy.yml" <<YML
project: $PROJECT
network: $NETWORK
apps:
  shop:
    kind: compose
    file: compose.yml
    env:
      plain:
        services__web-api__http__0: http://x
YML
cat > "$compose_dir/compose.yml" <<YML
services:
  web:
    image: $REG/e2e/web@$WEB_V1_DIGEST
    networks: [environment]
networks:
  environment:
    external: true
    name: \${BERTHY_NETWORK}
YML
out=$("$BIN" config validate -e "$ENVN" --manifest-dir "$compose_dir" 2>&1); code=$?
expect_code "config validate refuses the Compose variable name" 1 "$code" "$out"
expect_contains "the refusal points to the Compose variable" "$out" 'apps.shop.env.plain.services__web-api__http__0'
expect_contains "the refusal explains Compose variable names" "$out" "a Compose app's variable names use only letters, digits and _, because its Compose file reads them as \${NAME}"

finish
