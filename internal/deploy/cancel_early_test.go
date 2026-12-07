package deploy

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"kedgr/internal/state"
	"modernc.org/sqlite"
)

func TestCancelDuringPreHookCreateRemovesLateContainer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPreHookCancelFake("create")
		got, lock, _ := cancelPreHookAtDockerCall(t, f, "intent")
		requirePreHookCancelled(t, f, got, lock)
	})
}

func TestCancelBeforePreHookStartRemovesCreatedContainer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPreHookCancelFake("created")
		s, reader := gatePreHookStartReceipt(t, f)
		c, _ := cancelControllerWithStore(f.cancelFake, s)
		c.Engine = f
		c.Hosts = hostOf(f)
		op, release := deployPausedPreHook(t, c, f)
		receive(t, f.reached)
		var phase string
		if err := reader.QueryRow(`SELECT phase FROM intents WHERE operation_id=? AND ordinal=?`, op.ID, preHookOrdinal).Scan(&phase); err != nil || phase != "created" {
			t.Fatalf("committed hook phase %q, %v, want created", phase, err)
		}

		// The paused SQLite write holds the store's only connection. Deliver the accepted cancel
		// directly, since Controller.Cancel also needs that connection to read and audit the operation.
		c.runsMu.Lock()
		r := c.runs[op.ID]
		c.runsMu.Unlock()
		r.mu.Lock()
		r.by = cancelAdmin.Name
		r.stop(&Cancelled{By: r.by})
		r.mu.Unlock()
		release()

		got, lock := preHookCancelOutcome(t, c, op.ID)
		if f.callIndex("StartContainer:"+preHookContainerID) >= 0 {
			t.Error("the hook start was called")
		}
		requirePreHookCancelled(t, f, got, lock)
	})
}

func TestCancelDuringPreHookStartRemovesStoppedContainer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newPreHookCancelFake("start")
		got, lock, _ := cancelPreHookAtDockerCall(t, f, "start_pending")
		requirePreHookCancelled(t, f, got, lock)
	})
}

var preHookStartGates sync.Map
var preHookStartGateID atomic.Int64

var registerPreHookStartGate = sync.OnceValue(func() error {
	return sqlite.RegisterScalarFunction("deploy_test_pause_pre_hook_start", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if f, ok := preHookStartGates.Load(args[0]); ok {
			f.(*preHookCancelFake).pause("created")
		}
		return nil, nil
	})
})

func gatePreHookStartReceipt(t *testing.T, f *preHookCancelFake) (*state.Store, *sql.DB) {
	t.Helper()
	if err := registerPreHookStartGate(); err != nil {
		t.Fatal(err)
	}
	id := preHookStartGateID.Add(1)
	preHookStartGates.Store(id, f)
	t.Cleanup(func() { preHookStartGates.Delete(id) })
	dir := t.TempDir()
	s := openStoreWithOpener(t, dir, state.Open)
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(fmt.Sprintf(`CREATE TRIGGER pause_pre_hook_start BEFORE UPDATE OF phase ON intents
		WHEN OLD.role = 'pre_hook' AND OLD.phase = 'created' AND NEW.phase = 'start_pending'
		BEGIN
			SELECT deploy_test_pause_pre_hook_start(%d);
			SELECT RAISE(ABORT, 'fixture interrupted start receipt');
		END`, id))
	if err != nil {
		t.Fatal(err)
	}
	return s, db
}
