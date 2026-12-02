#!/bin/bash
# Fail after SQLite migrations commit, then check the previous agent and its state.
set -euo pipefail
. "$(dirname "$0")/../lib.sh"
. "$REPO/test/e2e/setup-v080-fixture.sh"
umask 077

build_dir=$(mktemp -d "$RUN/state-rollback-build.XXXXXXXX")
trap 'rm -rf -- "$build_dir"' EXIT
old="$build_dir/berthy-v080"
upgrade="$build_dir/berthy-v090"
schema_query="$build_dir/schema-query"
agent_config=/etc/berthy/agent.json
agent_bin=/usr/local/bin/berthy
second="$PROJECT-two"

# Read the committed schema even when the database is in WAL mode.
cat > "$build_dir/query.inc" <<'GO'
func fixtureSchema(path string) (int, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var v int
	err = db.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}
GO
cat > "$build_dir/schema-query.go" <<'GO'
package main

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"

	_ "modernc.org/sqlite"
)

func main() {
	v, err := fixtureSchema(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "fixture cannot read schema")
		os.Exit(1)
	}
	fmt.Println(v)
}
GO
cat "$build_dir/query.inc" >> "$build_dir/schema-query.go"

build_candidate() {
  local phase=$1 schema=$2
  python3 - "$SRC" "$build_dir" "$phase" "$schema" <<'PY'
import json
from pathlib import Path
import sys

src, build = map(Path, sys.argv[1:3])
phase, schema = sys.argv[3:]
cli = src / "internal/cli/cli.go"
text = cli.read_text(encoding="utf-8")
anchor = "\t\tgo collector.Run(ctx)\n"
assert text.count(anchor) == 1
injection = '''
        if len(f.Environments) != 2 {
            return 1
        }
        v, err := fixtureSchema(f.Cluster.StateDir + "/state.db")
        if err != nil || v != SCHEMA {
            return 1
        }
        marker := fmt.Sprintf("state-rollback cluster=%d", v)
        for _, h := range f.Environments {
            v, err := fixtureSchema(h.StateDir + "/state.db")
            if err != nil || v != SCHEMA {
                return 1
            }
            marker += fmt.Sprintf(" %s/%s=%d", h.Project, h.Environment, v)
        }
        fmt.Fprintln(errout, marker)
        return 79
'''.replace("SCHEMA", schema)
injection = '\t\tif f.Listen != "" {\n' + injection + '\t\t}\n'
patched = build / f"cli-{phase}.go"
patched.write_text(text.replace('import (\n', 'import (\n\t"database/sql"\n', 1)
                   .replace(anchor, injection + anchor) + (build / "query.inc").read_text(encoding="utf-8"), encoding="utf-8")
replace = {str(cli): str(patched)}
if phase == "current":
    schema_file = src / "internal/state/schema.go"
    text = schema_file.read_text(encoding="utf-8")
    anchor = "\n}\n\nconst schemaVersion"
    assert text.count(anchor) == 1
    patched = build / "schema-current.go"
    patched.write_text(text.replace(anchor, "\n\t" + schema + ": {}," + anchor), encoding="utf-8")
    replace[str(schema_file)] = str(patched)
(build / f"overlay-{phase}.json").write_text(json.dumps({"Replace": replace}), encoding="utf-8")
PY
  (cd "$SRC" && CGO_ENABLED=0 "$GO" build -buildvcs=false -overlay "$build_dir/overlay-$phase.json" \
    -ldflags "-X berthy/internal/version.Version=v0.9.0" -o "$build_dir/candidate-$phase" ./cmd/berthy)
}

# Build before handing HOME to either disposable SSH fixture.
build_v080 "$old"
stamped "$upgrade" v0.9.0 "$SRC"
(cd "$SRC" && CGO_ENABLED=0 "$GO" build -buildvcs=false -o "$schema_query" "$build_dir/schema-query.go")
current_schema=$(sed -nE 's/^[[:space:]]*([0-9]+):.*/\1/p' "$SRC/internal/state/schema.go" | tail -n1)
next_schema=$((current_schema+1))
build_candidate current "$next_schema"
build_candidate tagged "$current_schema"

phase() {
  local phase=$1 installed=$2 installer=$3 migrated=$4 previous=$5
  local db_first db_second digest rc marker names secret
  local candidate="$build_dir/candidate-$phase"
  private=$(mktemp -d "/dev/shm/berthy-state-rollback-$phase.XXXXXXXX")
  trap 'build_dir=; cleanup' EXIT
  start_setup_fixture
  cfg="$private/cli.json"
  manifest="$private/manifest"

  label="$phase: install both hosted pairs and store distinct secrets"
  for project in "$PROJECT" "$second"; do
    install_setup_pair "$installed" "$private/install-$project.json"
    secret=$(secret_name "$project")
    printf '%s\n' "before-upgrade-$project" | cli "$installed" secret set "$secret" \
      > "$private/secret-$project.log" 2>&1 || die "secret set failed"
  done
  inside cat "$agent_config" > "$private/original.json"
  digest=$(inside sha256sum "$agent_bin")
  db_first=$(db_path "$PROJECT")
  db_second=$(db_path "$second")
  check test "$db_first" != "$db_second"
  if [ "$phase" = tagged ]; then
    check jq -e 'has("cluster") | not' "$private/original.json"
  fi
  inside install -d /etc/systemd/system/berthy.service.d
  printf '[Service]\nRestartPreventExitStatus=79\n' |
    inside tee /etc/systemd/system/berthy.service.d/fixture.conf >/dev/null
  inside systemctl daemon-reload
  inside sh -c 'cat > "$1" && chmod 0755 "$1"' sh /usr/local/bin/schema-query < "$schema_query"
  check test "$(inside setpriv --reuid=berthy --regid=berthy --clear-groups /usr/local/bin/schema-query "$db_first")" = "$previous"
  check test "$(inside setpriv --reuid=berthy --regid=berthy --clear-groups /usr/local/bin/schema-query "$db_second")" = "$previous"
  pass "$label"

  label="$phase: candidate commits schema $migrated and exits before listening"
  project=$PROJECT
  rc=0
  setup_binary=$candidate setup_pair "$installer" "$private/upgrade.json" --new-token || rc=$?
  check test "$rc" -eq 1
  check jq -e 'any(.steps[]; .step == "service" and .status == "failed")' "$private/upgrade.json"
  marker=$(inside journalctl -u berthy --no-pager -o cat | grep -F "state-rollback cluster=$migrated") || die "candidate migration marker missing"
  check test "$(wc -l <<< "$marker")" -eq 1
  for project in "$PROJECT" "$second"; do
    check grep -Fq " $project/$ENVN=$migrated" <<< "$marker"
  done
  pass "$label"

  label="$phase: previous binary, config and state are restored"
  check test "$(inside sha256sum "$agent_bin")" = "$digest"
  inside cat "$agent_config" | cmp -s "$private/original.json" - || die "configuration differs"
  expect_eq "$phase: first store schema" "$previous" "$(inside setpriv --reuid=berthy --regid=berthy --clear-groups /usr/local/bin/schema-query "$db_first")"
  expect_eq "$phase: second store schema" "$previous" "$(inside setpriv --reuid=berthy --regid=berthy --clear-groups /usr/local/bin/schema-query "$db_second")"
  expect_eq "$phase: previous agent answers health" 200 "$(curl_local -o /dev/null -w '%{http_code}' "http://$ip:7710/healthz")"
  for project in "$PROJECT" "$second"; do
    if cli "$installed" agent-info --json > "$private/info.json" 2> "$private/info.stderr"; then
      if [ "$phase" = tagged ]; then
        check jq -e '.version == "v0.8.0"' "$private/info.json"
      fi
      pass "$phase: original credential for $project/$ENVN"
    else
      fail "$phase: original credential for $project/$ENVN" "agent-info failed"
    fi
    if names=$(cli "$installed" secret list 2> "$private/list.stderr"); then
      expect_eq "$phase: secret inventory for $project/$ENVN" "$(secret_name "$project")" "$(sed -n 's/^name: //p' <<< "$names")"
    else
      fail "$phase: secret inventory for $project/$ENVN" "secret list failed"
    fi
  done
  [ "$E2E_FAILS" -eq 0 ]
}

secret_name() {
  if [ "$1" = "$PROJECT" ]; then printf 'BEFORE_FIRST'; else printf 'BEFORE_SECOND'; fi
}

db_path() {
  jq -er --arg p "$1" --arg e "$ENVN" \
    '.environments[] | select(.project == $p and .environment == $e) | .state_dir + "/state.db"' "$private/original.json"
}

# Each subshell owns its fixture and teardown. Run the tagged phase even if the current phase fails.
set +e
(set -e; phase current "$BIN" "$BIN" "$next_schema" "$current_schema")
current_result=$?
(set -e; phase tagged "$old" "$upgrade" "$current_schema" 19)
tagged_result=$?
set -e
if [ "$current_result" -ne 0 ]; then fail "current-schema rollback" "phase failed"; fi
if [ "$tagged_result" -ne 0 ]; then fail "v0.8.0 rollback" "phase failed"; fi
finish
