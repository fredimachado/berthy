package state

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// acquiredRows is every row of acquired_images, as node|ref|id, ordered.
func acquiredRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), `SELECT node_id,ref,image_id FROM acquired_images ORDER BY node_id,ref`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var node, ref, id string
		if err := rows.Scan(&node, &ref, &id); err != nil {
			t.Fatal(err)
		}
		out = append(out, node+"|"+ref+"|"+id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// upgradedImages is a store at the previous schema, holding two acquired images, opened at the current one.
func upgradedImages(t *testing.T) *Store {
	t.Helper()
	dir, keyFile := frozenState(t, "testdata/schema-v28.sql")
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO acquired_images VALUES('test','a@sha256:1','sha256:i1'),('test','b@sha256:2','sha256:i2')`)
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	s, err := Open(dir, keyFile, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if v, err := s.SchemaVersion(t.Context()); err != nil || v != schemaVersion {
		t.Fatalf("schema = %d, %v, want %d", v, err, schemaVersion)
	}
	return s
}

// Images acquired before Kedgr knew the node keep node ” and belong to no node, so prune never reads them. A Go error
// refuses node ” before any SQL.
func TestAcquiredImagesUpgradeMarksLegacyRows(t *testing.T) {
	s := upgradedImages(t)
	ctx := t.Context()
	legacy := []string{"|a@sha256:1|sha256:i1", "|b@sha256:2|sha256:i2"}
	if got := acquiredRows(t, s.db); strings.Join(got, ",") != strings.Join(legacy, ",") {
		t.Fatalf("upgraded rows %q, want %q", got, legacy)
	}
	var leftover int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='acquired_images_next'`).Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("rebuild left %d tables, %v", leftover, err)
	}
	if images, err := s.AcquiredImages(ctx, checkNodeID); err != nil || len(images) != 0 {
		t.Fatalf("a node's images %v, %v, want none", images, err)
	}
	if _, _, err := s.Admit(ctx, Admission{RequestID: "r", ActorID: "a", Kind: "deploy", PublicRequest: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordImageAcquired(ctx, checkNodeID, "a@sha256:1", "sha256:i1"); err != nil {
		t.Fatal(err)
	}
	want := []string{legacy[0], legacy[1], checkNodeID + "|a@sha256:1|sha256:i1"}
	if got := acquiredRows(t, s.db); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("rows %q, want %q", got, want)
	}
	if images, err := s.AcquiredImages(ctx, checkNodeID); err != nil || len(images) != 1 || images[0] != (AcquiredImage{Ref: "a@sha256:1", ID: "sha256:i1"}) {
		t.Fatalf("a node's images %v, %v", images, err)
	}
	if err := s.RecordImageAcquired(ctx, "", "c@sha256:3", "sha256:i3"); err == nil {
		t.Error("recorded an image under node ''")
	}
	if images, err := s.AcquiredImages(ctx, ""); err == nil {
		t.Errorf("listed node '' as %v", images)
	}
	if err := s.ForgetImage(ctx, "", "a@sha256:1", "sha256:i1"); err == nil {
		t.Error("forgot a legacy image")
	}
	if got := acquiredRows(t, s.db); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("rows after refusals %q, want %q", got, want)
	}
	if err := s.ForgetImage(ctx, checkNodeID, "a@sha256:1", "sha256:i1"); err != nil {
		t.Fatal(err)
	}
	if got := acquiredRows(t, s.db); strings.Join(got, ",") != strings.Join(legacy, ",") {
		t.Fatalf("rows after forgetting %q, want %q", got, legacy)
	}
}

// checkAcquiredRows inserts the legal rows and refuses every illegal node ID, each in a transaction it rolls back.
func checkAcquiredRows(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := t.Context()
	try := func(node any) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback() //nolint:errcheck // The insert's error is the result; nothing is kept.
		return insertHandoffRow(ctx, tx, "acquired_images", handoffRow{"environment": "test", "node_id": node, "ref": "r", "image_id": "i"})
	}
	for _, node := range []string{checkNodeID, ""} {
		if err := try(node); err != nil {
			t.Fatalf("legal node %q: %v", node, err)
		}
	}
	for name, node := range map[string]any{
		"node x":                                   "x",
		"an uppercase node ID":                     strings.ToUpper(checkNodeID),
		"a node ID of 24 characters and a NUL":     checkNodeID[:24] + "\x00",
		"25 characters, a NUL and one more byte":   checkNodeID + "\x00x",
		"an integer node ID":                       int64(1234567890123456789),
		"a NUL":                                    "\x00",
		"a node ID of 25 characters with a hyphen": checkNodeID[:24] + "-",
		"a node ID of 26 characters":               checkNodeID + "z",
	} {
		if err := try(node); !isCheckFailure(err) {
			t.Errorf("%s: error %v, want a CHECK constraint failure", name, err)
		}
	}
}

func TestAcquiredImagesRefusesAnInvalidNode(t *testing.T) {
	fresh, _, _ := testStoreWithSchema(t, "test", true)
	copied, _, _ := testStore(t)
	for name, db := range map[string]*sql.DB{"fresh": fresh.db, "copied": copied.db, "upgraded": upgradedImages(t).db} {
		t.Run(name, func(t *testing.T) { checkAcquiredRows(t, db) })
	}
}
