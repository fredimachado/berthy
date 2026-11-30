package deploy

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func refuseFinishedReceipt(t *testing.T, dir, kind string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(`CREATE TRIGGER refuse_finished BEFORE UPDATE OF phase ON intents WHEN NEW.phase = 'finished' AND OLD.kind = '` + kind + `' BEGIN SELECT RAISE(ABORT, 'fixture secret'); END`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestComposeFailureReportsUnwrittenReceipt(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne, upErr: errors.New("up failed")}
	c, _ := composeController(t, runner, newComposeDocker())
	dir := t.TempDir()
	s := openStoreAt(t, dir)
	c.Store = s
	refuseFinishedReceipt(t, dir, "compose")
	op := admitAndDrain(t, c, composeReq("receipt-failure", composeFileOne, composeApp(false)))
	if op.State != "failed" || op.Err != string(errComposeJournal) {
		t.Fatalf("operation %s %q, want journal failure", op.State, op.Err)
	}
	steps, err := s.Intents(context.Background(), op.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range steps {
		if step.Ordinal == composeRunOrdinal && step.Phase == "issued" {
			return
		}
	}
	t.Fatalf("issued intent not retained: %+v", steps)
}
