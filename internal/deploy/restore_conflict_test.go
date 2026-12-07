package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// outOfSequence is the error engine.UpdateService returns when Swarm refuses an update because the service version moved
// between Kedgr's inspection and its update.
func outOfSequence() error {
	return errors.Join(engine.ErrServiceVersionConflict, &engine.StatusError{Code: http.StatusInternalServerError})
}

// restoreConflictEngine keeps a service version as Swarm does: every write moves it, and an update that names another
// version is refused out of sequence. The first (refusals) restores of the previous release find the version moved by the
// failed rollout's own write. After a refusal, change (when set) alters what an inspection shows.
type restoreConflictEngine struct {
	*diagFake
	refusals int
	change   func(engine.ServiceSnapshot) engine.ServiceSnapshot
	cmu      sync.Mutex
	version  uint64
	restores int
	restored uint64 // the version the restore that landed named
}

func (e *restoreConflictEngine) InspectService(ctx context.Context, name string) (engine.ServiceSnapshot, error) {
	live, err := e.diagFake.InspectService(ctx, name)
	e.cmu.Lock()
	defer e.cmu.Unlock()
	live.Version = e.version
	if err == nil && e.change != nil && e.restores > 0 {
		live = e.change(live)
	}
	return live, err
}

func (e *restoreConflictEngine) UpdateService(ctx context.Context, id string, version uint64, spec json.RawMessage, auth *engine.RegistryAuth) error {
	e.cmu.Lock()
	defer e.cmu.Unlock()
	restore := strings.Contains(string(spec), strings.Repeat("a", 64))
	if restore {
		e.restores++
		if e.restores <= e.refusals {
			e.version++
			return outOfSequence()
		}
	}
	if version != e.version {
		return outOfSequence()
	}
	if err := e.diagFake.UpdateService(ctx, id, version, spec, auth); err != nil {
		return err
	}
	if restore {
		e.restored = version
	}
	e.version++
	return nil
}

// failSecondRelease deploys release a, then release b, whose task fails its start attempts, with the engine wrap returns:
// Kedgr restores a's spec over b's. The drain's watchdog is failure-only.
func failSecondRelease(t *testing.T, wrap func(*diagFake) Engine, logger *slog.Logger, watchdog time.Duration) (state.Operation, *state.Store, *diagFake) {
	t.Helper()
	f := newDiagFake()
	f.tasksFor = func(generation, image string) []engine.ServiceTask {
		if strings.Contains(image, strings.Repeat("b", 64)) {
			return failedTasks(generation, 2)
		}
		return []engine.ServiceTask{{ID: "good", ContainerID: "c-good", State: "running", DesiredState: "running", Slot: 1, Labels: map[string]string{"kedgr.operation": generation}, Image: image}}
	}
	f.diagnose = exitedContainers(2, "starting")
	c, s := diagControllerWithStore(f, openDurableStore(t))
	first := Request{DeployRequest: api.DeployRequest{RequestID: "first", App: "web", Version: "sha256:" + strings.Repeat("a", 64), Manifest: webManifest(testDeployTimeout, nil)}}
	if op := admitAndDrain(t, c, first); op.State != "succeeded" {
		t.Fatalf("first: %+v", op)
	}
	engine1 := wrap(f)
	c.Engine = engine1
	c.Hosts = hostOf(engine1)
	c.Log = logger
	second := Request{DeployRequest: api.DeployRequest{RequestID: "second", App: "web", Version: "sha256:" + strings.Repeat("b", 64), Manifest: webManifest("1m", withStartAttempts(2))}}
	op, _, err := admit(t, c, context.Background(), Actor{ID: "admin"}, second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), watchdog)
	defer cancel()
	if err = c.Drain(ctx); err != nil {
		t.Fatalf("the operation did not end: %v", err)
	}
	if op, err = s.Operation(context.Background(), op.ID); err != nil {
		t.Fatal(err)
	}
	return op, s, f
}

func diagLiveSpec(f *diagFake) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.spec)
}

func compensationDiagnostics(t *testing.T, s *state.Store, id string) []string {
	t.Helper()
	var out []string
	for _, d := range storedDiagnostics(t, s, id) {
		if d.Kind == "compensation" {
			out = append(out, d.Error)
		}
	}
	return out
}

func TestRestoreRetriesAnUpdateSwarmRefusedAsOutOfSequence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var e *restoreConflictEngine
		op, s, f := failSecondRelease(t, func(f *diagFake) Engine {
			e = &restoreConflictEngine{diagFake: f, refusals: 1}
			return e
		}, nil, time.Hour)
		if op.State != "rolled_back" || op.Err != "rollout failed and was cleaned up" {
			t.Fatalf("operation %s %q, compensation %q", op.State, op.Err, compensationDiagnostics(t, s, op.ID))
		}
		if e.restores != 2 {
			t.Fatalf("restore attempts = %d, want the refused one and its retry", e.restores)
		}
		// The forward update moved the version to 1 and the failed rollout's write to 2: the retry names the version it re-inspected.
		if e.restored != 2 || e.version != 3 {
			t.Fatalf("the restore landed with version %d, service at %d: want the re-inspected version 2", e.restored, e.version)
		}
		if live := diagLiveSpec(f); !strings.Contains(live, strings.Repeat("a", 64)) || strings.Contains(live, strings.Repeat("b", 64)) {
			t.Fatalf("the previous release was not restored: %s", live)
		}
	})
}

func TestRestoreStopsRetryingWhenTheServiceIsNoLongerOurs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(engine.ServiceSnapshot) engine.ServiceSnapshot
	}{
		{"replaced service", func(live engine.ServiceSnapshot) engine.ServiceSnapshot {
			live.ID = "replacement"
			return live
		}},
		{"third spec", func(live engine.ServiceSnapshot) engine.ServiceSnapshot {
			live.Spec = json.RawMessage(strings.ReplaceAll(string(live.Spec), strings.Repeat("b", 64), strings.Repeat("c", 64)))
			return live
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var e *restoreConflictEngine
				op, s, _ := failSecondRelease(t, func(f *diagFake) Engine {
					e = &restoreConflictEngine{diagFake: f, refusals: 1, change: tc.change}
					return e
				}, nil, testWait)
				if got := compensationDiagnostics(t, s, op.ID); op.State != "recovery_required" || len(got) != 1 || got[0] != compensationChanged {
					t.Fatalf("operation %s %q, compensation %q", op.State, op.Err, got)
				}
				if e.restores != 1 {
					t.Fatalf("restore attempts = %d: Kedgr updated a service that is no longer its own", e.restores)
				}
			})
		})
	}
}

func TestRestoreRetriesOnlyOutOfSequenceAndOnlyUntilItsDeadline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   func() error
		retry bool
	}{
		{"out of sequence", outOfSequence, true},
		{"other status 500", func() error { return &engine.StatusError{Code: http.StatusInternalServerError} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var (
					attempts            int
					cutoff, first, last time.Time
					lastDeadlineMS      int64
				)
				// The limit ends a loop that retries past its deadline, which a fake clock would not end.
				const limit = 1000
				var output bytes.Buffer
				logger := slog.New(slog.NewJSONHandler(&output, nil))
				op, s, _ := failSecondRelease(t, func(f *diagFake) Engine {
					return &failingCompensationEngine{diagFake: f, fail: func(ctx context.Context) error {
						attempts++
						last = time.Now()
						if attempts == 1 {
							first = last
							cutoff, _ = ctx.Deadline()
						}
						lastDeadlineMS = time.Until(cutoff).Milliseconds()
						if attempts > limit {
							return errors.New("retried past the attempt limit")
						}
						return tc.err()
					}}
				}, logger, time.Hour)
				if got := compensationDiagnostics(t, s, op.ID); op.State != "recovery_required" || len(got) != 1 || got[0] != compensationUpdate {
					t.Fatalf("operation %s %q, compensation %q", op.State, op.Err, got)
				}
				records := localLogs(t, &output, compensationUpdate)
				if len(records) != 1 {
					t.Fatalf("want one compensation record, got %q", output.String())
				}
				if record := records[0].attr; record["failure"] != "status" || record["status"] != float64(http.StatusInternalServerError) ||
					lastDeadlineMS <= 0 || record["deadline_ms"] != float64(lastDeadlineMS) {
					t.Errorf("compensation record = %v, want failure=status status=500 deadline_ms=%d", record, lastDeadlineMS)
				}
				if !tc.retry {
					if attempts != 1 {
						t.Fatalf("restore attempts = %d, want 1: only an out-of-sequence refusal is retried", attempts)
					}
					return
				}
				if cutoff.IsZero() || attempts < 2 || !last.Before(cutoff) || cutoff.Sub(last) > pollFast {
					t.Fatalf("%d attempts from %v to %v, deadline %v: the restore did not retry until its deadline", attempts, first, last, cutoff)
				}
				if paced := int(cutoff.Sub(first)/pollFast) + 1; attempts > paced {
					t.Fatalf("%d attempts in %v: retries are not paced", attempts, cutoff.Sub(first))
				}
			})
		})
	}
}
