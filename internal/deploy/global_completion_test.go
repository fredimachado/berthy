package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

func TestGlobalCompletionUsesOnePoll(t *testing.T) {
	for _, path := range []string{"create", "update", "final verification"} {
		for _, scenario := range []string{"zero then ready", "missing then ready", "zero deadline", "missing deadline", "growing target during drain", "all nodes drained"} {
			t.Run(path+"/"+scenario, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					f := &globalRolloutFake{eventedHealth: newEventedHealth(), status: &engine.ServiceStatus{DesiredTasks: 2}}
					run := globalCompletionRun(t, path, f)
					if strings.HasPrefix(scenario, "zero") {
						f.status.DesiredTasks = 0
					} else if strings.HasPrefix(scenario, "missing") {
						f.status = nil
					} else {
						f.tasks = []engine.ServiceTask{globalTask("new-1", "n1", "op-new"), globalTask("new-2", "n2", "op-new"), globalTask("old", "n-old", "op-old")}
					}
					ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
					defer cancel()
					start := time.Now()
					done := goWait(t, ctx, run)
					synctest.Wait()
					assertGlobalPending(t, done, "initial global state")
					if strings.HasSuffix(scenario, "deadline") {
						assertGlobalDeadline(t, done, path, start)
						return
					}
					f.mu.Lock()
					switch scenario {
					case "zero then ready", "missing then ready":
						f.status = &engine.ServiceStatus{DesiredTasks: 2}
						f.tasks = []engine.ServiceTask{globalTask("new-1", "n1", "op-new"), globalTask("new-2", "n2", "op-new")}
					case "growing target during drain":
						f.status.DesiredTasks = 3
						starting := globalTask("new-3", "n3", "op-new")
						starting.State = "starting"
						f.tasks = append(f.tasks, starting)
					case "all nodes drained":
						f.status.DesiredTasks = 0
						f.tasks = nil
					}
					f.mu.Unlock()
					f.send(healthStatus("svc-global"))
					synctest.Wait()
					if scenario == "all nodes drained" {
						assertGlobalPending(t, done, "zero matching nodes after old tasks drained")
						assertGlobalDeadline(t, done, path, start)
						return
					}
					if scenario == "growing target during drain" {
						assertGlobalPending(t, done, "new node starting while old task drains")
						f.mu.Lock()
						f.tasks[2].State = "shutdown"
						f.mu.Unlock()
						f.send(healthStatus("svc-global"))
						synctest.Wait()
						assertGlobalPending(t, done, "old task drained but new node still starting")
						f.mu.Lock()
						f.tasks[3].State = "running"
						f.mu.Unlock()
						f.send(healthStatus("svc-global"))
					}
					select {
					case err := <-done:
						if err != nil {
							t.Fatalf("global completion: %v", err)
						}
					case <-time.After(2 * time.Minute):
						t.Fatal("global completion did not observe the ready state")
					}
				})
			})
		}
	}
}

func assertGlobalPending(t *testing.T, done <-chan error, phase string) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("completed at %s: %v", phase, err)
	default:
	}
}

func assertGlobalDeadline(t *testing.T, done <-chan error, path string, start time.Time) {
	t.Helper()
	select {
	case err := <-done:
		want := "service health deadline exceeded"
		if path == "final verification" {
			want = "final health verification failed"
		}
		if err == nil || err.Error() != want {
			t.Fatalf("deadline error=%v, want %q", err, want)
		}
		if elapsed := time.Since(start); elapsed != time.Minute {
			t.Fatalf("deadline after %s, want 1m", elapsed)
		}
	case <-time.After(2 * time.Minute):
		t.Fatal("global wait exceeded its rollout deadline")
	}
}

func globalCompletionRun(t *testing.T, path string, f *globalRolloutFake) func(context.Context) error {
	t.Helper()
	spec := json.RawMessage(`{"Name":"connector","Mode":{"Global":{}},"TaskTemplate":{"ContainerSpec":{"Image":"cloudflare/cloudflared@sha256:` + strings.Repeat("c", 64) + `","Labels":{"kedgr.operation":"op-new"}}}}`)
	before := json.RawMessage(strings.ReplaceAll(string(spec), "op-new", "op-old"))
	f.spec = before
	i := state.Intent{Kind: "update", Role: "connector", Name: "connector", ServiceID: "svc-global", Generation: "op-new", Before: before, Desired: spec}
	switch path {
	case "create":
		return func(ctx context.Context) error {
			i.Kind = "create"
			_, err := createRole(ctx, &journalFake{}, f, "op-new", i, nil, 1, startBudget{}, rolloutTiming{})
			return err
		}
	case "update":
		return func(ctx context.Context) error {
			return updateRole(ctx, &journalFake{}, f, "op-new", i, nil, 1, startBudget{}, rolloutTiming{drain: time.Minute})
		}
	default:
		f.spec = spec
		docker := &loggedEngine{updatableFake: updatableFake{&boundFake{}}, calls: &callLog{}}
		c := &Controller{Engine: globalCompletionCluster{Engine: docker, f: f}, Hosts: globalDeployHosts{host: docker}}
		i.Phase = "verified"
		var err error
		i.Receipt, err = json.Marshal(struct {
			ID   string          `json:"id"`
			Spec json.RawMessage `json:"spec"`
		}{"svc-global", spec})
		if err != nil {
			t.Fatal(err)
		}
		app := manifest.App{Roles: map[string]manifest.Role{"connector": {Health: &manifest.Health{Test: []string{"CMD", "true"}}}}}
		return func(ctx context.Context) error { return c.verifyRollout(ctx, []state.Intent{i}, app) }
	}
}

type globalCompletionCluster struct {
	Engine
	f *globalRolloutFake
}

func (e globalCompletionCluster) InspectService(ctx context.Context, name string) (engine.ServiceSnapshot, error) {
	return e.f.InspectService(ctx, name)
}
func (e globalCompletionCluster) ServiceTasks(ctx context.Context, id string) ([]engine.ServiceTask, error) {
	return e.f.ServiceTasks(ctx, id)
}
func (e globalCompletionCluster) Watch(match func(engine.Event) bool) (<-chan engine.Event, func()) {
	return e.f.Watch(match)
}
func (e globalCompletionCluster) EventsLive() bool { return true }

func TestGlobalRestartWaitsForInitialCount(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprintf("missing=%v", missing), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, base := newConnectorModeFixture(t)
				f.applyIngress("initial", connectorModeManifest(t, true))
				e := &initialGlobalCountEngine{connectorModeEngine: base, missing: missing}
				e.initial.Store(true)
				f.ctrl.Engine = e
				op := f.run(Request{DeployRequest: api.DeployRequest{RequestID: "restart", Kind: "restart", App: manifest.ConnectorAppName}})
				if op.State != "succeeded" {
					t.Fatalf("restart with transient initial count: %s %q", op.State, op.Err)
				}
			})
		})
	}
}

type initialGlobalCountEngine struct {
	*connectorModeEngine
	initial atomic.Bool
	missing bool
}

func (e *initialGlobalCountEngine) InspectService(ctx context.Context, name string) (engine.ServiceSnapshot, error) {
	s, err := e.connectorModeEngine.InspectService(ctx, name)
	if err == nil && isGlobalSpec(s.Spec) && e.initial.Load() {
		if e.missing {
			s.ServiceStatus = nil
		} else {
			s.ServiceStatus = &engine.ServiceStatus{}
		}
	}
	return s, err
}
func (e *initialGlobalCountEngine) UpdateService(ctx context.Context, id string, version uint64, spec json.RawMessage, auth *engine.RegistryAuth) error {
	err := e.connectorModeEngine.UpdateService(ctx, id, version, spec, auth)
	if err == nil {
		e.initial.Store(false)
	}
	return err
}
