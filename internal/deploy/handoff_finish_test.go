package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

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
