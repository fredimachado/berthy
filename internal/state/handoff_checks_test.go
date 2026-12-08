package state

import (
	"context"
	"database/sql"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	checkAttempt  = "0123456789abcdef"
	checkFrom     = "10.0.0.1:7443"
	checkTo       = "10.0.0.2:7443"
	checkSnapshot = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	checkVolume   = "3a6eb0790f39ac87c94f3856b2dd2c5d110e6811602261a9a923d3bb23adc8b7" // the SHA-256 of "data"
)

// handoffRow is one row of a handoff table, column by column.
type handoffRow map[string]any

// with is a copy of r with the given columns changed.
func (r handoffRow) with(changes handoffRow) handoffRow {
	out := maps.Clone(r)
	maps.Copy(out, changes)
	return out
}

func insertHandoffRow(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, table string, row handoffRow) error {
	columns := slices.Sorted(maps.Keys(row))
	args := make([]any, len(columns))
	for i, c := range columns {
		args[i] = row[c]
	}
	_, err := db.ExecContext(ctx, `INSERT INTO `+table+`(`+strings.Join(columns, ",")+`) VALUES(?`+strings.Repeat(",?", len(columns)-1)+`)`, args...)
	return err
}

// Legal rows: each is a state the transitions in handoff.go reach.
var (
	sourceStopping = handoffRow{"environment": "test", "phase": "stopping", "side": "source", "attempt": checkAttempt,
		"handoff_from": checkFrom, "handoff_to": checkTo, "since": int64(1), "receipt": nil, "completion": nil,
		"snapshot_sha256": "", "completion_attempt": "", "completion_from": "", "completion_to": ""}
	completed   = handoffRow{"completion": []byte{2}, "completion_attempt": checkAttempt, "completion_from": checkFrom, "completion_to": checkTo}
	sourceMoved = sourceStopping.with(handoffRow{"phase": "moved", "receipt": []byte{1}})
	sourceDone  = sourceMoved.with(completed).with(handoffRow{"phase": "cleared"})
	target      = sourceStopping.with(handoffRow{"side": "target", "phase": "parked", "snapshot_sha256": checkSnapshot})
	volume      = handoffRow{"environment": "test", "name": "data", "labels": []byte("{}"), "created": "2026-12-08T00:00:00Z",
		"status": "", "size": int64(0), "sha256": ""}
	app = handoffRow{"environment": "test", "app": "web", "ordinal": 0, "release_id": int64(1), "digest": "sha256:aa",
		"compose": 0, "image": "web@sha256:aa", "pins": []byte("{}"), "stateful": 0, "pulled": 0, "done": 0, "restarted": 0,
		"since": int64(1), "start_mark": int64(0)}
)

type handoffCheckCase struct {
	name, table string
	row         handoffRow
}

var legalHandoffRows = []handoffCheckCase{
	{"source stopping", "handoff", sourceStopping},
	{"source parked", "handoff", sourceStopping.with(handoffRow{"phase": "parked"})},
	{"source restoring", "handoff", sourceStopping.with(handoffRow{"phase": "restoring"})},
	{"source moved", "handoff", sourceMoved},
	{"source moved with its completion", "handoff", sourceMoved.with(completed)},
	{"source cleared", "handoff", sourceDone},
	{"target parked", "handoff", target},
	{"target arrived", "handoff", target.with(handoffRow{"phase": "arrived"})},
	{"target arrived with its completion", "handoff", target.with(completed).with(handoffRow{"phase": "arrived"})},
	{"volume recorded", "handoff_volumes", volume},
	{"volume importing", "handoff_volumes", volume.with(handoffRow{"status": "importing"})},
	{"volume imported", "handoff_volumes", volume.with(handoffRow{"status": "done", "size": int64(5), "sha256": checkVolume})},
	{"empty volume imported", "handoff_volumes", volume.with(handoffRow{"status": "done", "sha256": checkVolume})},
	{"volume purged", "handoff_volumes", volume.with(handoffRow{"status": "purged"})},
	{"volume foreign", "handoff_volumes", volume.with(handoffRow{"status": "foreign"})},
	{"app recorded", "handoff_apps", app},
	{"compose app", "handoff_apps", app.with(handoffRow{"compose": 1, "stateful": 1})},
	{"app pulled", "handoff_apps", app.with(handoffRow{"pulled": 1})},
	{"app done", "handoff_apps", app.with(handoffRow{"done": 1})},
	{"app restarted", "handoff_apps", app.with(handoffRow{"done": 1, "restarted": 1})},
}

// Each illegal row breaks one constraint; the comment in schema.go names the transition that keeps it.
var illegalHandoffRows = []handoffCheckCase{
	{"unknown phase", "handoff", sourceStopping.with(handoffRow{"phase": "gone"})},
	{"unknown side", "handoff", sourceStopping.with(handoffRow{"side": "elsewhere"})},
	{"target stopping", "handoff", target.with(handoffRow{"phase": "stopping"})},
	{"target restoring", "handoff", target.with(handoffRow{"phase": "restoring"})},
	{"target moved", "handoff", target.with(handoffRow{"phase": "moved"})},
	{"source arrived", "handoff", sourceStopping.with(handoffRow{"phase": "arrived"})},
	{"attempt in capitals", "handoff", sourceStopping.with(handoffRow{"attempt": "0123456789ABCDEF"})},
	{"attempt too short", "handoff", sourceStopping.with(handoffRow{"attempt": checkAttempt[1:]})},
	{"attempt too long", "handoff", sourceStopping.with(handoffRow{"attempt": checkAttempt + "0"})},
	{"attempt not hex", "handoff", sourceStopping.with(handoffRow{"attempt": "g123456789abcdef"})},
	{"no from", "handoff", sourceStopping.with(handoffRow{"handoff_from": ""})},
	{"no to", "handoff", sourceStopping.with(handoffRow{"handoff_to": ""})},
	{"receipt before retire", "handoff", sourceStopping.with(handoffRow{"phase": "parked", "receipt": []byte{1}})},
	{"receipt while restoring", "handoff", sourceStopping.with(handoffRow{"phase": "restoring", "receipt": []byte{1}})},
	{"moved without a receipt", "handoff", sourceMoved.with(handoffRow{"receipt": nil})},
	{"cleared without a receipt", "handoff", sourceDone.with(handoffRow{"receipt": nil})},
	{"receipt on a target", "handoff", target.with(handoffRow{"phase": "arrived", "receipt": []byte{1}})},
	{"completion without its facts", "handoff", sourceMoved.with(handoffRow{"completion": []byte{2}})},
	{"completion facts without a completion", "handoff", sourceMoved.with(completed).with(handoffRow{"completion": nil})},
	{"completion of another attempt", "handoff", sourceMoved.with(completed).with(handoffRow{"completion_attempt": "fedcba9876543210"})},
	{"completion from another server", "handoff", sourceMoved.with(completed).with(handoffRow{"completion_from": checkTo})},
	{"completion to another server", "handoff", sourceMoved.with(completed).with(handoffRow{"completion_to": checkFrom})},
	{"completion on a parked source", "handoff", sourceStopping.with(completed).with(handoffRow{"phase": "parked"})},
	{"completion on a parked target", "handoff", target.with(completed)},
	{"cleared without a completion", "handoff", sourceMoved.with(handoffRow{"phase": "cleared"})},
	{"snapshot on a source", "handoff", sourceStopping.with(handoffRow{"snapshot_sha256": checkSnapshot})},
	{"target without a snapshot", "handoff", target.with(handoffRow{"snapshot_sha256": ""})},
	{"target snapshot in capitals", "handoff", target.with(handoffRow{"snapshot_sha256": strings.ToUpper(checkSnapshot)})},
	{"target snapshot too short", "handoff", target.with(handoffRow{"snapshot_sha256": checkSnapshot[1:]})},
	{"unknown volume status", "handoff_volumes", volume.with(handoffRow{"status": "gone"})},
	{"imported without a SHA-256", "handoff_volumes", volume.with(handoffRow{"status": "done"})},
	{"imported with a negative size", "handoff_volumes", volume.with(handoffRow{"status": "done", "size": int64(-1), "sha256": checkVolume})},
	{"size before the import", "handoff_volumes", volume.with(handoffRow{"status": "importing", "size": int64(5)})},
	{"SHA-256 before the import", "handoff_volumes", volume.with(handoffRow{"status": "importing", "sha256": checkVolume})},
	{"size on a purged volume", "handoff_volumes", volume.with(handoffRow{"status": "purged", "size": int64(5)})},
	{"compose flag 2", "handoff_apps", app.with(handoffRow{"compose": 2})},
	{"stateful flag 2", "handoff_apps", app.with(handoffRow{"stateful": 2})},
	{"pulled flag 2", "handoff_apps", app.with(handoffRow{"pulled": 2})},
	{"done flag 2", "handoff_apps", app.with(handoffRow{"done": 2})},
	{"restarted flag 2", "handoff_apps", app.with(handoffRow{"done": 1, "restarted": 2})},
	{"negative flag", "handoff_apps", app.with(handoffRow{"pulled": -1})},
	{"restarted but not done", "handoff_apps", app.with(handoffRow{"restarted": 1})},
	// A receipt or completion that is there is a non-empty BLOB: NULL alone means absent (review BC-F1).
	{"moved with an empty receipt", "handoff", sourceMoved.with(handoffRow{"receipt": []byte{}})},
	{"cleared with an empty receipt", "handoff", sourceDone.with(handoffRow{"receipt": []byte{}})},
	{"receipt as text", "handoff", sourceMoved.with(handoffRow{"receipt": "r"})},
	{"cleared with an empty completion", "handoff", sourceDone.with(handoffRow{"completion": []byte{}})},
	{"arrived with an empty completion", "handoff", target.with(completed).with(handoffRow{"phase": "arrived", "completion": []byte{}})},
	{"completion as text", "handoff", sourceMoved.with(completed).with(handoffRow{"completion": "c"})},
	// An INTEGER column holds an integer: SQLite stores a fractional or text value as it is (review BC-F2).
	{"fractional handoff since", "handoff", sourceStopping.with(handoffRow{"since": 1.5})},
	{"text handoff since", "handoff", sourceStopping.with(handoffRow{"since": "soon"})},
	{"fractional volume size", "handoff_volumes", volume.with(handoffRow{"status": "done", "size": 1.5, "sha256": checkVolume})},
	{"text volume size", "handoff_volumes", volume.with(handoffRow{"status": "done", "size": "big", "sha256": checkVolume})},
	{"fractional ordinal", "handoff_apps", app.with(handoffRow{"ordinal": 0.5})},
	{"fractional release", "handoff_apps", app.with(handoffRow{"release_id": 1.5})},
	{"fractional app since", "handoff_apps", app.with(handoffRow{"since": 1.5})},
	{"fractional start mark", "handoff_apps", app.with(handoffRow{"start_mark": 0.5})},
	{"text flag", "handoff_apps", app.with(handoffRow{"pulled": "yes"})},
	// Text compared or measured as text stops at a NUL in the pinned SQLite, so each is compared byte for byte (review BC-F3).
	{"attempt with a NUL suffix", "handoff", sourceStopping.with(handoffRow{"attempt": checkAttempt + "\x00x"})},
	{"attempt with a NUL inside", "handoff", sourceStopping.with(handoffRow{"attempt": checkAttempt[:14] + "\x00f"})},
	{"attempt as a BLOB", "handoff", sourceStopping.with(handoffRow{"attempt": []byte(checkAttempt)})},
	{"completion attempt with a NUL suffix", "handoff", sourceMoved.with(completed).with(handoffRow{"completion_attempt": checkAttempt + "\x00x"})},
	{"completion from with a NUL suffix", "handoff", sourceMoved.with(completed).with(handoffRow{"completion_from": checkFrom + "\x00x"})},
	{"completion to with a NUL suffix", "handoff", sourceMoved.with(completed).with(handoffRow{"completion_to": checkTo + "\x00x"})},
	{"snapshot with a NUL suffix", "handoff", target.with(handoffRow{"snapshot_sha256": checkSnapshot + "\x00x"})},
	{"snapshot with a NUL inside", "handoff", target.with(handoffRow{"snapshot_sha256": checkSnapshot[:62] + "\x00f"})},
	{"snapshot as a BLOB", "handoff", target.with(handoffRow{"snapshot_sha256": []byte(checkSnapshot)})},
	{"source snapshot of a NUL", "handoff", sourceStopping.with(handoffRow{"snapshot_sha256": "\x00"})},
	{"phase with a NUL suffix", "handoff", sourceStopping.with(handoffRow{"phase": "stopping\x00x"})},
	{"side with a NUL suffix", "handoff", sourceStopping.with(handoffRow{"side": "source\x00x"})},
	{"volume status with a NUL suffix", "handoff_volumes", volume.with(handoffRow{"status": "purged\x00x"})},
	// An imported volume's SHA-256 is the hex FinishImport writes, held to the snapshot's byte-exact grammar (review FX-F2).
	{"imported SHA-256 not hex", "handoff_volumes", volume.with(handoffRow{"status": "done", "sha256": "abc"})},
	{"imported SHA-256 in capitals", "handoff_volumes", volume.with(handoffRow{"status": "done", "sha256": strings.ToUpper(checkVolume)})},
	{"imported SHA-256 too long", "handoff_volumes", volume.with(handoffRow{"status": "done", "sha256": checkVolume + "0"})},
	{"imported SHA-256 with a NUL suffix", "handoff_volumes", volume.with(handoffRow{"status": "done", "sha256": checkVolume + "\x00x"})},
	{"imported SHA-256 with a NUL inside", "handoff_volumes", volume.with(handoffRow{"status": "done", "sha256": checkVolume[:62] + "\x00f"})},
	{"imported SHA-256 as a BLOB", "handoff_volumes", volume.with(handoffRow{"status": "done", "sha256": []byte(checkVolume)})},
}

// isCheckFailure reports whether err is a CHECK constraint refusing a row.
func isCheckFailure(err error) bool {
	return err != nil && strings.Contains(err.Error(), "CHECK constraint failed")
}

// checkHandoffRows inserts every legal row and refuses every illegal one, each in a transaction it rolls back.
func checkHandoffRows(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	try := func(c handoffCheckCase) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback() //nolint:errcheck // The insert's error is the result; nothing is kept.
		return insertHandoffRow(ctx, tx, c.table, c.row)
	}
	for _, c := range legalHandoffRows {
		if err := try(c); err != nil {
			t.Errorf("legal row %q: %v", c.name, err)
		}
	}
	for _, c := range illegalHandoffRows {
		if err := try(c); !isCheckFailure(err) {
			t.Errorf("illegal row %q: error %v, want a CHECK constraint failure", c.name, err)
		}
	}
}

func TestHandoffTablesRefuseIllegalRows(t *testing.T) {
	s, _, _ := testStore(t)
	checkHandoffRows(t, s.db)
}

// A state at the previous schema whose imported volume has a SHA-256 the constraints refuse, here with a NUL suffix, fails
// the upgrade rather than losing the row: the state stays at that schema with the row as it was (review FX-F2).
func TestSchemaUpgradeRefusesAMalformedVolumeSHA256(t *testing.T) {
	ctx := t.Context()
	dir, keyFile := frozenState(t, "testdata/schema-v26.sql")
	path := filepath.Join(dir, "state.db")
	malformed := checkVolume + "\x00x"
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	err = insertHandoffRow(ctx, db, "handoff_volumes", volume.with(handoffRow{"status": "done", "size": int64(5), "sha256": malformed}))
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Open(dir, keyFile, "test"); !isCheckFailure(err) {
		if err == nil {
			s.Close() //nolint:errcheck // The unexpected open already fails the test.
		}
		t.Fatalf("open = %v, want a CHECK constraint failure", err)
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	var sum []byte
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != 26 {
		t.Fatalf("schema = %d, %v, want 26", version, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT CAST(sha256 AS BLOB) FROM handoff_volumes`).Scan(&sum); err != nil || string(sum) != malformed {
		t.Fatalf("volume SHA-256 = %q, %v, want %q", sum, err, malformed)
	}
}

func TestFreshHandoffTablesRefuseIllegalRows(t *testing.T) {
	s, _, _ := testStoreWithSchema(t, "test", true)
	checkHandoffRows(t, s.db)
}

// A state at the previous schema keeps its legal handoff rows through the rebuild, which adds the constraints.
func TestSchemaUpgradeKeepsLegalHandoffRows(t *testing.T) {
	ctx := t.Context()
	dir, keyFile := frozenState(t, "testdata/schema-v26.sql")
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	rows := []handoffCheckCase{
		{"", "handoff", sourceDone},
		{"", "handoff_volumes", volume.with(handoffRow{"status": "purged"})},
		{"", "handoff_volumes", volume.with(handoffRow{"name": "logs", "status": "foreign", "labels": []byte(`{"a":"b"}`)})},
		{"", "handoff_volumes", volume.with(handoffRow{"name": "cache", "status": "done", "size": int64(5), "sha256": checkVolume})},
		{"", "handoff_apps", app.with(handoffRow{"done": 1, "restarted": 1, "pulled": 1})},
		{"", "handoff_apps", app.with(handoffRow{"app": "api", "ordinal": 1, "compose": 1, "stateful": 1, "pins": []byte(`{"db":"pg@sha256:bb"}`)})},
		{"", "handoff_file_tokens", handoffRow{"environment": "test", "name": "ci", "digest": "d", "scope": "deploy", "agent": 1}},
		{"", "handoff_exports", handoffRow{"environment": "test", "kind": "volume", "name": "data", "sha256": "abc", "size": int64(5)}},
	}
	for _, r := range rows {
		if err = insertHandoffRow(ctx, db, r.table, r.row); err != nil {
			break
		}
	}
	if closeErr := db.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir, keyFile, "test")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.SchemaVersion(ctx); err != nil || v != schemaVersion {
		t.Fatalf("schema = %d, %v, want %d", v, err, schemaVersion)
	}
	h, ok, err := s.Handoff(ctx)
	if err != nil || !ok || h.Phase != HandoffCleared || h.Side != HandoffSource || h.Attempt != checkAttempt || h.From != checkFrom ||
		h.To != checkTo || h.Since.UnixMilli() != 1 || string(h.Receipt) != "\x01" || !h.Completed() || string(h.Completion) != "\x02" ||
		h.SnapshotSHA256 != "" {
		t.Fatalf("upgraded handoff %+v, %t, %v", h, ok, err)
	}
	vols, err := s.HandoffVolumes(ctx)
	if err != nil || len(vols) != 3 || vols[0].Name != "cache" || vols[0].Status != VolumeDone || vols[0].Size != 5 ||
		vols[0].SHA256 != checkVolume || vols[1].Name != "data" || vols[1].Status != VolumePurged || vols[2].Name != "logs" ||
		vols[2].Status != VolumeForeign || vols[2].Labels["a"] != "b" || vols[2].Created != "2026-12-08T00:00:00Z" {
		t.Fatalf("upgraded volumes %+v, %v", vols, err)
	}
	apps, err := s.HandoffApps(ctx)
	if err != nil || len(apps) != 2 || apps[0].Name != "web" || !apps[0].Done || !apps[0].Restarted || !apps[0].Pulled || apps[0].Compose ||
		apps[1].Name != "api" || !apps[1].Compose || !apps[1].Stateful || apps[1].Done || apps[1].Pins["db"] != "pg@sha256:bb" ||
		apps[1].Release != 1 || apps[1].Digest != "sha256:aa" || apps[1].Since.UnixMilli() != 1 {
		t.Fatalf("upgraded apps %+v, %v", apps, err)
	}
	for table, want := range map[string]int{"handoff_file_tokens": 1, "handoff_exports": 1} {
		var n int
		if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != want {
			t.Errorf("upgraded %s rows = %d, %v, want %d", table, n, err, want)
		}
	}
	var leftover int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name LIKE 'handoff%checked'`).Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("rebuild left %d tables, %v", leftover, err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM handoff`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM handoff_volumes; DELETE FROM handoff_apps`); err != nil {
		t.Fatal(err)
	}
	checkHandoffRows(t, s.db)
}
