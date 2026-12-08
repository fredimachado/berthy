package cli

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// An interrupt during a volume copy, after the source parked, still restores the source: the restore runs with a context
// of its own, re-reads the source and resumes it, because the interrupted run's context would fail every request
// (review S8-F1).
func TestInterruptDuringCopyRestoresTheSource(t *testing.T) {
	h := newMoveHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := h.newRun(false, false)
	m.copyVol = func(c context.Context, _, _ handoffAgent, _, _ string) error {
		cancel() // Ctrl-C while the archive streams
		return c.Err()
	}
	if m.run(ctx) {
		t.Fatal("an interrupted move succeeded")
	}
	if want := []string{migrateRestored, migrateStatefulLine + "db"}; !slices.Equal(m.lines, want) {
		t.Fatalf("lines = %q, want %q", m.lines, want)
	}
	got := posts(h.src)
	if !slices.Contains(got, "POST handoff/resume") || slices.Contains(got, "POST handoff/retire") {
		t.Fatalf("source requests = %q", got)
	}
	h.src.locked(func() {
		if h.src.row.Phase != "" || !h.src.running["web"] || !h.src.running["db"] {
			t.Errorf("source %+v running %v", h.src.row, h.src.running)
		}
	})
}

// The restore's context outlives the interrupted run's and ends at its own deadline, migrateRecoveryBudget after it
// starts (review S8-F1).
func TestRecoveryContextHasItsOwnDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(context.WithValue(context.Background(), recoveryKey{}, "kept"))
		cancel()
		start := time.Now()
		ctx, stop := recoveryContext(parent)
		defer stop()
		if ctx.Err() != nil || ctx.Value(recoveryKey{}) != "kept" {
			t.Fatalf("recovery context: %v, value %v", ctx.Err(), ctx.Value(recoveryKey{}))
		}
		<-ctx.Done()
		if elapsed := time.Since(start); elapsed != migrateRecoveryBudget || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("recovery context ended after %v: %v", elapsed, ctx.Err())
		}
	})
}

type recoveryKey struct{}
