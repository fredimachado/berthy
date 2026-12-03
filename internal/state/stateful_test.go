package state

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
)

const (
	statefulDB    = `{"project":"p","apps":{"db":{"kind":"compose","file":"c.yml","stateful":true}}}`
	statelessDB   = `{"project":"p","apps":{"db":{"kind":"compose","file":"c.yml","stateful":false}}}`
	plainCache    = `{"project":"p","apps":{"cache":{"kind":"compose","file":"c.yml"}}}`
	statefulCache = `{"project":"p","apps":{"cache":{"kind":"compose","file":"c.yml","stateful":true}}}`
	statefulOld   = `{"project":"p","apps":{"old":{"kind":"compose","file":"c.yml","stateful":true}}}`
	statefulImage = `{"project":"p","apps":{"web":{"kind":"image","image":"r/web","roles":{"web":{}},"stateful":true}}}`
	statefulPG    = `{"project":"p","apps":{"pg":{"kind":"compose","file":"c.yml","stateful":true}}}`
)

// applyRelease admits a deploy of app and finishes it with a successful release of manifest.
func applyRelease(t *testing.T, s *Store, request, app, manifest string) {
	t.Helper()
	op := retentionAdmit(t, s, Admission{RequestID: request, ActorID: "alice", ActorName: "alice", Kind: "deploy", App: app, PublicRequest: json.RawMessage(`{}`)})
	retentionFinish(t, s, op, Outcome{State: "succeeded", Release: &Release{App: app, Manifest: json.RawMessage(manifest)}})
}

func wantStateful(t *testing.T, s *Store, app string, want bool) {
	t.Helper()
	got, err := s.IsStateful(t.Context(), app)
	if err != nil || got != want {
		t.Fatalf("IsStateful(%s) = %t, error %v, want %t", app, got, err, want)
	}
}

func TestSchemaV23FixtureReplays(t *testing.T) {
	dir, _ := frozenState(t, "testdata/schema-v23.sql")
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRowContext(t.Context(), `PRAGMA user_version`).Scan(&version); err != nil || version != 23 {
		t.Fatalf("fixture schema = %d, error %v, want 23", version, err)
	}
}

func TestFinishDesignatesAnAppliedStatefulRelease(t *testing.T) {
	s, _, _ := testStore(t)
	applyRelease(t, s, "db-1", "db", statefulDB)
	applyRelease(t, s, "cache-1", "cache", plainCache)
	applyRelease(t, s, "web-1", "web", statefulImage)
	wantStateful(t, s, "db", true)
	wantStateful(t, s, "cache", false)
	wantStateful(t, s, "web", false)
}

func TestADesignationOutlivesALaterReleaseWithoutStateful(t *testing.T) {
	s, _, _ := testStore(t)
	applyRelease(t, s, "db-1", "db", statefulDB)
	applyRelease(t, s, "db-2", "db", statelessDB)
	wantStateful(t, s, "db", true)
}

func TestClearStatefulAuditsTheActorAndTheApp(t *testing.T) {
	s, _, _ := testStore(t)
	ctx := t.Context()
	applyRelease(t, s, "db-1", "db", statefulDB)
	alice := Actor{ID: "alice", Name: "Alice", Remote: "127.0.0.1"}
	cleared, err := s.ClearStateful(ctx, alice, "db")
	if err != nil || !cleared {
		t.Fatalf("ClearStateful = %t, error %v, want true", cleared, err)
	}
	wantStateful(t, s, "db", false)
	audit, err := s.AuditLog(ctx, 1)
	if err != nil || len(audit) != 1 {
		t.Fatalf("audit %+v, error %v, want one entry", audit, err)
	}
	if a := audit[0]; a.Action != "stateful_clear:db" || a.ActorID != "alice" || a.ActorName != "Alice" || a.Remote != "127.0.0.1" || a.Outcome != "succeeded" {
		t.Fatalf("audit entry %+v, want alice's succeeded stateful_clear:db", a)
	}
	before := counted(t, s, `SELECT count(*) FROM audit`)
	cleared, err = s.ClearStateful(ctx, alice, "db")
	if err != nil || cleared {
		t.Fatalf("second ClearStateful = %t, error %v, want false", cleared, err)
	}
	if after := counted(t, s, `SELECT count(*) FROM audit`); after != before {
		t.Fatalf("a clear without a designation wrote %d audit rows", after-before)
	}
}

func TestClearStatefulRefusesWhileLocked(t *testing.T) {
	s, _, _ := testStore(t)
	ctx := t.Context()
	applyRelease(t, s, "db-1", "db", statefulDB)
	alice := Actor{ID: "alice", Name: "Alice"}
	if err := s.AcquireManual(ctx, alice, "alice", "maintenance"); err != nil {
		t.Fatal(err)
	}
	if cleared, err := s.ClearStateful(ctx, alice, "db"); !errors.Is(err, ErrConflict) || cleared {
		t.Fatalf("ClearStateful while locked = %t, error %v, want ErrConflict", cleared, err)
	}
	wantStateful(t, s, "db", true)
}

func TestSchema24SeedsOnlyFromTheAppliedRelease(t *testing.T) {
	dir, keyFile := frozenState(t, "testdata/schema-v23.sql")
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(t.Context(), `INSERT INTO releases(id,environment,app,digest,commit_sha,manifest,created) VALUES
		(1,'test','db','','',?,1),
		(2,'test','cache','','',?,2),
		(3,'test','cache','','',?,3),
		(4,'test','old','','',?,4),
		(5,'test','web','','',?,5),
		(6,'prod','pg','','',?,6),
		(7,'prod','db','','',?,7);
		INSERT INTO applied VALUES('test','db',1),('test','cache',3),('test','web',5),('prod','pg',6),('prod','db',7)`,
		statefulDB, statefulCache, plainCache, statefulOld, statefulImage, statefulPG, statefulDB)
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
	t.Cleanup(func() { s.Close() })
	wantStateful(t, s, "db", true)
	wantStateful(t, s, "cache", false)
	wantStateful(t, s, "old", false)
	wantStateful(t, s, "web", false)
	wantStateful(t, s, "pg", false)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	prod, err := Open(dir, keyFile, "prod")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { prod.Close() })
	wantStateful(t, prod, "pg", true)
	wantStateful(t, prod, "db", true)
	// The designation is per environment: clearing prod's db leaves test's.
	if cleared, err := prod.ClearStateful(t.Context(), Actor{ID: "alice"}, "db"); err != nil || !cleared {
		t.Fatalf("ClearStateful(prod db) = %t, error %v, want true", cleared, err)
	}
	wantStateful(t, prod, "db", false)
	if err := prod.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dir, keyFile, "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	wantStateful(t, s, "db", true)
}

func TestSchema24OnAFreshStore(t *testing.T) {
	s, _, _ := testStoreWithSchema(t, "test", true)
	var tables []string
	rows, err := s.db.QueryContext(t.Context(), `SELECT name FROM sqlite_master WHERE type='table' AND name='stateful_apps'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tables, []string{"stateful_apps"}) {
		t.Fatalf("tables %q, want stateful_apps", tables)
	}
	wantStateful(t, s, "db", false)
}

// TestForgetAppKeepsTheDesignation: remove and destroy forget an app's applied release, but its designation stays until
// ClearStateful, so a later deploy of the same app keeps its protection.
func TestForgetAppKeepsTheDesignation(t *testing.T) {
	s, _, _ := testStore(t)
	ctx := t.Context()
	applyRelease(t, s, "db-1", "db", statefulDB)
	for _, kind := range []string{"remove", "destroy"} {
		op := retentionAdmit(t, s, Admission{RequestID: kind, ActorID: "alice", ActorName: "alice", Kind: kind, App: "db", PublicRequest: json.RawMessage(`{}`)})
		if err := s.ForgetApp(ctx, op.ID, "db"); err != nil {
			t.Fatal(err)
		}
		retentionFinish(t, s, op, Outcome{State: "succeeded"})
		if _, err := s.Applied(ctx, "db"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("after %s: applied release error %v, want none applied", kind, err)
		}
		wantStateful(t, s, "db", true)
	}
}
