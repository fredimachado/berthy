package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// psJobDone is a worker one-shot that exited 0.
const psJobDone = `{"ID":"job","Service":"worker","State":"exited","ExitCode":0}`

// startedDB is the recorded Compose app of the start fixture, with its pins.
var startedDB = state.HandoffApp{Name: "db", Compose: true, Pins: startPins}

// runningOnPins makes the start fixture's project run database on its pin, with no health check, and worker as a one-shot
// that exited 0 on its own pin; migrate, which has no pin, has no container.
func (f *startFixture) runningOnPins() {
	f.t.Helper()
	f.docker.local = map[string]bool{dbPin: true, workerPin: true}
	f.docker.containers = []engine.ComposeContainer{
		{ID: "database", Service: "database", State: "running", ImageID: "id-" + dbPin},
		{ID: "job", Service: "worker", State: "exited", ImageID: "id-" + workerPin},
	}
	f.runner.mu.Lock()
	f.runner.ps = []string{psRunning + "\n" + psJobDone}
	f.runner.mu.Unlock()
}

// The check that an app runs now accepts what a deploy accepts: a one-shot that exited 0, a service with no health check,
// a role scaled to 0 replicas, and a service with no pin that has no container (plan-39 N39-5, R5-4, R6-1).
func TestVerifyWorkloadsAcceptsOneShotAndZeroReplicas(t *testing.T) {
	ctx := context.Background()
	t.Run("compose", func(t *testing.T) {
		f := newStartFixture(t, false)
		f.runningOnPins()
		if err := f.ctrl.VerifyWorkloads(ctx, startedDB); err != nil {
			t.Fatalf("verify: %v, want the app running", err)
		}
	})
	t.Run("image", func(t *testing.T) {
		f := newParkFixture(t)
		api := state.HandoffApp{Name: "api"}
		if err := f.ctrl.VerifyWorkloads(ctx, api); err != nil {
			t.Fatalf("verify: %v, want the app running", err)
		}
		f.scaleRoles("api", 0)
		if err := f.ctrl.VerifyWorkloads(ctx, api); err != nil {
			t.Fatalf("verify at 0 replicas: %v, want the app running", err)
		}
	})
}

// A workload that is gone, or that runs another image than its pin, does not run the app; once it is back it does
// (plan-39 N39-5).
func TestVerifyWorkloadsRefusesAGoneWorkload(t *testing.T) {
	ctx := context.Background()
	t.Run("compose containers removed", func(t *testing.T) {
		f := newStartFixture(t, false)
		f.runningOnPins()
		kept := f.docker.containers
		f.docker.containers = nil
		f.runner.mu.Lock()
		f.runner.ps = []string{""}
		f.runner.mu.Unlock()
		if err := f.ctrl.VerifyWorkloads(ctx, startedDB); !errors.Is(err, errNotRunning) {
			t.Fatalf("verify with no container: %v, want %q", err, errNotRunning)
		}
		f.runningOnPins()
		f.docker.containers = kept
		if err := f.ctrl.VerifyWorkloads(ctx, startedDB); err != nil {
			t.Fatalf("verify once the containers are back: %v", err)
		}
	})
	t.Run("compose container off its pin", func(t *testing.T) {
		f := newStartFixture(t, false)
		f.runningOnPins()
		f.docker.containers[0].ImageID = "id-moved-tag"
		if err := f.ctrl.VerifyWorkloads(ctx, startedDB); !errors.Is(err, errNotRunning) {
			t.Fatalf("verify off the pin: %v, want %q", err, errNotRunning)
		}
	})
	t.Run("compose service failed", func(t *testing.T) {
		f := newStartFixture(t, false)
		f.runningOnPins()
		f.runner.mu.Lock()
		f.runner.ps = []string{psRunning + "\n" + `{"ID":"job","Service":"worker","State":"exited","ExitCode":2}`}
		f.runner.mu.Unlock()
		if err := f.ctrl.VerifyWorkloads(ctx, startedDB); !errors.Is(err, errNotRunning) {
			t.Fatalf("verify with a failed one-shot: %v, want %q", err, errNotRunning)
		}
	})
	t.Run("image service removed", func(t *testing.T) {
		f := newParkFixture(t)
		f.removeServices("api")
		if err := f.ctrl.VerifyWorkloads(ctx, state.HandoffApp{Name: "api"}); !errors.Is(err, errNotRunning) {
			t.Fatalf("verify with the service gone: %v, want %q", err, errNotRunning)
		}
	})
}

// scaleRoles sets every bound service of app to replicas, as kedgr scale does.
func (f *parkFixture) scaleRoles(app string, replicas int) {
	f.t.Helper()
	f.editServices(app, func(spec map[string]any) bool {
		spec["Mode"] = map[string]any{"Replicated": map[string]any{"Replicas": replicas}}
		return true
	})
}

// removeServices removes every bound service of app from Docker.
func (f *parkFixture) removeServices(app string) {
	f.t.Helper()
	f.editServices(app, func(map[string]any) bool { return false })
}

// editServices changes the spec of each bound service of app; a false return removes the service.
func (f *parkFixture) editServices(app string, edit func(map[string]any) bool) {
	f.t.Helper()
	bindings, err := f.store.Bindings(context.Background(), app)
	if err != nil || len(bindings) == 0 {
		f.t.Fatalf("bindings %v %v", bindings, err)
	}
	b := f.docker.bound
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.services[:0]
	for _, s := range b.services {
		bound := false
		for _, bd := range bindings {
			bound = bound || s.ID == bd.ServiceID
		}
		if !bound {
			kept = append(kept, s)
			continue
		}
		var spec map[string]any
		if err := json.Unmarshal(s.Spec, &spec); err != nil {
			f.t.Fatal(err)
		}
		if !edit(spec) {
			continue
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			f.t.Fatal(err)
		}
		s.Spec = raw
		kept = append(kept, s)
	}
	b.services = kept
}

// moveAttempt is the attempt of the move the finish tests record.
const moveAttempt = "00112233445566ff"

// recordMove records the start fixture's environment as a move at phase on side, with db, its applied release and its pins
// as the one recorded app.
func (f *startFixture) recordMove(phase state.HandoffPhase, side state.HandoffSide) state.HandoffApp {
	f.t.Helper()
	ctx := context.Background()
	rel, err := f.ctrl.Store.Applied(ctx, "db")
	if err != nil {
		f.t.Fatal(err)
	}
	h := state.Handoff{Phase: phase, Side: side, Attempt: moveAttempt, From: "10.0.0.1:7443", To: "10.0.0.2:7443", Since: time.Now()}
	if err := f.ctrl.Store.SetHandoffForTest(ctx, h); err != nil {
		f.t.Fatal(err)
	}
	a := state.HandoffApp{Name: "db", Release: rel.ID, Digest: rel.Digest, Compose: true, Pins: startPins, Since: time.Now()}
	if err := f.ctrl.Store.SetHandoffAppForTest(ctx, a); err != nil {
		f.t.Fatal(err)
	}
	return a
}

// handoffStart asks for a handoff start of db's release in attempt with request id, and waits in fake time for the
// operation it admits. It returns the operation as it ended, or the refusal.
func (f *startFixture) handoffStart(attempt string, release int64, id string) (state.Operation, error) {
	f.t.Helper()
	var op state.Operation
	var refused error
	synctest.Test(f.t, func(t *testing.T) {
		admitted, err := f.ctrl.HandoffStart(t.Context(), Actor{ID: "admin", Admin: true}, Request{DeployRequest: api.DeployRequest{RequestID: id, App: "db", TargetRelease: release}}, attempt)
		if err != nil {
			refused = err
			return
		}
		// A failure-only watchdog, in fake time and far past the deploy timeout.
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		if err := f.ctrl.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		if op, err = f.ctrl.Store.Operation(ctx, admitted.ID); err != nil || op.State == "running" {
			t.Fatalf("operation %+v %v, want it ended", op, err)
		}
	})
	if f.t.Failed() {
		f.t.FailNow()
	}
	return op, refused
}

// wantConflict asserts that err is the 409 refusal want.
func wantConflict(t *testing.T, what string, err error, want string) {
	t.Helper()
	var public *api.Error
	if !errors.As(err, &public) || public.Status != 409 || public.Message != want {
		t.Fatalf("%s: %v, want the 409 refusal %q", what, err, want)
	}
}

// A handoff start runs only for the row's own attempt, on an arrived target before its seal or a restoring source, for a
// recorded app that is not done, and for the app's target release. It admits an operation of kind handoff_start that
// records the request id, and a resend with the same id returns that operation (plan-39 A6-6, A8-3, A8-5, A8-11).
func TestHandoffStartIsAttemptBound(t *testing.T) {
	t.Run("refusals", func(t *testing.T) {
		f := newStartFixture(t, false)
		a := f.recordMove(state.HandoffArrived, state.HandoffTarget)
		_, err := f.handoffStart("ffeeddccbbaa9988", a.Release, "start-1")
		wantConflict(t, "another attempt", err, string(errStartState))
		_, err = f.handoffStart(moveAttempt, a.Release+100, "start-2")
		wantConflict(t, "another release", err, string(errStartRelease))

		a.Done = true
		if err := f.ctrl.Store.SetHandoffAppForTest(context.Background(), a); err != nil {
			t.Fatal(err)
		}
		_, err = f.handoffStart(moveAttempt, a.Release, "start-3")
		wantConflict(t, "a done app", err, string(errStartApp))

		sealed := state.Handoff{Phase: state.HandoffArrived, Side: state.HandoffTarget, Attempt: moveAttempt, From: "10.0.0.1:7443", To: "10.0.0.2:7443",
			Since: time.Now(), Completion: []byte("sealed"), CompletionAttempt: moveAttempt, CompletionFrom: "10.0.0.1:7443", CompletionTo: "10.0.0.2:7443"}
		if err := f.ctrl.Store.SetHandoffForTest(context.Background(), sealed); err != nil {
			t.Fatal(err)
		}
		a.Done = false
		if err := f.ctrl.Store.SetHandoffAppForTest(context.Background(), a); err != nil {
			t.Fatal(err)
		}
		_, err = f.handoffStart(moveAttempt, a.Release, "start-4")
		wantConflict(t, "a sealed target", err, string(errStartState))

		parked := sealed
		parked.Phase, parked.Completion, parked.CompletionAttempt = state.HandoffParked, nil, ""
		if err := f.ctrl.Store.SetHandoffForTest(context.Background(), parked); err != nil {
			t.Fatal(err)
		}
		_, err = f.handoffStart(moveAttempt, a.Release, "start-5")
		wantConflict(t, "a parked target", err, string(errStartState))
		if runs := f.composeRuns("up"); len(runs) != 0 {
			t.Fatalf("a refused start ran up %v", runs)
		}
	})
	for _, tc := range []struct {
		name  string
		phase state.HandoffPhase
		side  state.HandoffSide
	}{
		{"arrived target", state.HandoffArrived, state.HandoffTarget},
		{"restoring source", state.HandoffRestoring, state.HandoffSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStartFixture(t, false)
			f.docker.local = map[string]bool{dbPin: true, workerPin: true}
			a := f.recordMove(tc.phase, tc.side)
			op, err := f.handoffStart(moveAttempt, a.Release, "start-1")
			if err != nil || op.Kind != handoffStartKind || op.RequestID != "start-1" || op.State != "succeeded" {
				t.Fatalf("start %+v %v, want a succeeded %s with its request id", op, err, handoffStartKind)
			}
			if args := f.upArgs(); !slices.Contains(args, "--no-deps") {
				t.Fatalf("up %v, want the handoff start's up", args)
			}
			again, err := f.handoffStart(moveAttempt, a.Release, "start-1")
			if err != nil || again.ID != op.ID {
				t.Fatalf("resend %+v %v, want operation %s", again, err, op.ID)
			}
			// The gate refuses an ordinary rollback while the move is unfinished.
			_, _, err = f.ctrl.Admit(context.Background(), Actor{ID: "admin", Admin: true}, Request{DeployRequest: api.DeployRequest{RequestID: "back", App: "db", Kind: "rollback", TargetRelease: a.Release}})
			if !errors.Is(err, state.ErrArriving) && !errors.Is(err, state.ErrRestoring) {
				t.Fatalf("ordinary rollback: %v, want the gate's refusal", err)
			}
		})
	}
}

// An agent that restarts while a handoff start runs recovers it as it recovers a Compose rollback, though the move's gate
// is closed to ordinary operations: the operation ends interrupted and frees the lock, and no Compose command runs (plan-39
// A8-13).
func TestHandoffStartRecoveredAfterRestart(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, s := composeControllerWithStore(t, runner, newComposeDocker(), openDurableStore(t))
	ctx := context.Background()
	h := state.Handoff{Phase: state.HandoffArrived, Side: state.HandoffTarget, Attempt: moveAttempt, From: "10.0.0.1:7443", To: "10.0.0.2:7443", Since: time.Now()}
	if err := s.SetHandoffForTest(ctx, h); err != nil {
		t.Fatal(err)
	}
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "crash", ActorID: "admin", Kind: handoffStartKind, App: "db", PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordIntent(ctx, op.ID, state.Intent{Ordinal: composeRunOrdinal, Kind: "compose", Name: "shop-test-db", Desired: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkStep(ctx, op.ID, composeRunOrdinal, "issued", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err = c.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := s.Operation(ctx, op.ID)
	if err != nil || got.Kind != handoffStartKind || got.State != "interrupted" || got.Err != "compose deploy interrupted" {
		t.Fatalf("operation %+v: %v", got, err)
	}
	if _, err = s.Active(ctx); err == nil {
		t.Fatal("the interrupted handoff start kept the lock")
	}
	if runner.upRuns() != 0 {
		t.Fatal("recovery ran a Compose command")
	}
}
