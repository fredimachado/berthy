package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

const connectorReplacementText = "connector replaced: switching between every_server and a fixed replica count restarts it, so the tunnel is briefly down"

func TestConnectorModeChangeReplacesService(t *testing.T) {
	for _, globalFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("globalFirst=%v", globalFirst), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, e := newConnectorModeFixture(t)
				initial, desired := connectorModeManifest(t, globalFirst), connectorModeManifest(t, !globalFirst)
				f.applyIngress("initial", initial)
				prior, err := f.store.Applied(context.Background(), manifest.ConnectorAppName)
				if err != nil {
					t.Fatal(err)
				}
				before := f.connectorService().ID
				req := Request{DeployRequest: api.DeployRequest{Kind: "ingress", Manifest: desired, DryRun: true}}
				first := connectorModePlan(t, f, req)
				// A Swarm version is incidental to the decision and must not enter approval bytes.
				f.bound.mu.Lock()
				f.bound.services[0].Version++
				f.bound.mu.Unlock()
				second := connectorModePlan(t, f, req)
				if !bytes.Equal(first, second) {
					t.Fatalf("replacement plan changed on re-plan:\n%s\n%s", first, second)
				}
				if !bytes.Contains(first, []byte(connectorReplacementText)) {
					t.Errorf("replacement plan omitted fixed downtime note: %s", first)
				}
				f.applyIngress("switch", desired)
				assertConnectorMode(t, f, e, before, !globalFirst)
				// Rollback uses the same replacement path with a stored connector manifest.
				before = f.connectorService().ID
				op := f.run(Request{DeployRequest: api.DeployRequest{RequestID: "rollback", Kind: "rollback", App: manifest.ConnectorAppName, TargetRelease: prior.ID}})
				if op.State != "succeeded" {
					t.Fatalf("rollback state=%s error=%q", op.State, op.Err)
				}
				assertConnectorMode(t, f, e, before, globalFirst)
			})
		})
	}
}

func TestConnectorReplacementCreateFailureRecoversOnApply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, e := newConnectorModeFixture(t)
		f.applyIngress("initial", connectorModeManifest(t, false))
		e.failCreate = true
		desired := connectorModeManifest(t, true)
		op := f.run(Request{DeployRequest: api.DeployRequest{RequestID: "failed-create", Kind: "ingress", Manifest: desired}})
		if op.State != "failed" || op.Err != "rollout failed and was cleaned up" {
			t.Fatalf("create failure state=%s error=%q", op.State, op.Err)
		}
		assertConnectorForgotten(t, f)
		if _, err := f.store.Active(context.Background()); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("failed replacement retained the lock: %v", err)
		}
		if !e.createFailed {
			t.Fatal("replacement never attempted the failing create")
		}
		f.applyIngress("retry", desired)
		assertConnectorMode(t, f, e, "", true)
	})
}

func TestConnectorReplacementRemovalRecovery(t *testing.T) {
	for _, failure := range []string{"delete", "drain"} {
		t.Run(failure, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f, e := newConnectorModeFixture(t)
				f.applyIngress("initial", connectorModeManifest(t, false))
				before := f.connectorService().ID
				e.failDelete, e.failDrain = failure == "delete", failure == "drain"
				desired := connectorModeManifest(t, true)
				op := f.run(Request{DeployRequest: api.DeployRequest{RequestID: "failed-delete", Kind: "ingress", Manifest: desired}})
				if op.State != "recovery_required" || !PublicMessage(op.Err) {
					t.Fatalf("delete failure state=%s error=%q", op.State, op.Err)
				}
				if failure == "delete" {
					if got := f.connectorService().ID; got != before {
						t.Fatalf("failed delete changed the service: %s", got)
					}
				}
				if err := f.ctrl.Recover(context.Background()); err != nil {
					t.Fatal(err)
				}
				assertConnectorForgotten(t, f)
				f.applyIngress("retry", desired)
				assertConnectorMode(t, f, e, before, true)
			})
		})
	}
}

func connectorModePlan(t *testing.T, f *ingressFixture, req Request) []byte {
	t.Helper()
	plan, err := f.ctrl.Plan(context.Background(), Actor{ID: "admin", Admin: true}, req)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func connectorModeManifest(t *testing.T, global bool) manifest.Manifest {
	t.Helper()
	extra := ""
	if global {
		extra = `,"placement":{"every_server":true}`
	}
	return placedIngressManifest(t, "", extra)
}

func assertConnectorForgotten(t *testing.T, f *ingressFixture) {
	t.Helper()
	bindings, err := f.store.Bindings(context.Background(), manifest.ConnectorAppName)
	if err != nil || len(bindings) != 0 {
		t.Fatalf("removed connector bindings=%v error=%v", bindings, err)
	}
	if _, err := f.store.Applied(context.Background(), manifest.ConnectorAppName); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("removed connector is still applied: %v", err)
	}
}

func assertConnectorMode(t *testing.T, f *ingressFixture, e *connectorModeEngine, oldID string, global bool) {
	t.Helper()
	live := f.connectorService()
	if live.ID == oldID || isGlobalSpec(live.Spec) != global {
		t.Fatalf("connector id=%s old=%s global=%v, want global=%v", live.ID, oldID, isGlobalSpec(live.Spec), global)
	}
	bindings, err := f.store.Bindings(context.Background(), manifest.ConnectorAppName)
	if err != nil || len(bindings) != 1 || bindings[0].ServiceID != live.ID {
		t.Fatalf("replacement bindings=%v error=%v, want id=%s", bindings, err, live.ID)
	}
	if oldID != "" && !e.drained {
		t.Fatal("replacement did not drain the old tasks")
	}
}

func newConnectorModeFixture(t *testing.T) (*ingressFixture, *connectorModeEngine) {
	t.Helper()
	f := newIngressFixture(t)
	e := &connectorModeEngine{loggedEngine: f.docker, store: f.store, events: newEventedHealth()}
	f.ctrl.Engine, f.ctrl.Hosts = e, globalDeployHosts{host: f.docker}
	seedDeployed(t, f.store, "api", apiBinding())
	return f, e
}

// The fake preserves tasks after deleting the service and rejects Swarm mode updates.
// Its create checks state at the mutation boundary, before a successful release could hide a stale binding.
type connectorModeEngine struct {
	*loggedEngine
	store                                           *state.Store
	events                                          *eventedHealth
	mu                                              sync.Mutex
	oldID                                           string
	removalOp                                       string
	oldTasks                                        []engine.ServiceTask
	drainReads                                      int
	drained                                         bool
	failCreate, createFailed, failDelete, failDrain bool
}

func (e *connectorModeEngine) Nodes(context.Context) ([]engine.Node, error) {
	return []engine.Node{{ID: "n1", State: "ready", Availability: "active"}, {ID: "n2", State: "ready", Availability: "active"}}, nil
}

func (e *connectorModeEngine) InspectService(ctx context.Context, name string) (engine.ServiceSnapshot, error) {
	s, err := e.loggedEngine.InspectService(ctx, name)
	if err == nil && isGlobalSpec(s.Spec) {
		s.ServiceStatus = &engine.ServiceStatus{RunningTasks: 2, DesiredTasks: 2}
	}
	return s, err
}

func (e *connectorModeEngine) CreateService(ctx context.Context, spec json.RawMessage, auth *engine.RegistryAuth) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.oldID != "" {
		if !e.drained {
			return "", errors.New("created before old tasks drained")
		}
		bindings, err := e.store.Bindings(ctx, manifest.ConnectorAppName)
		if err != nil || len(bindings) != 0 {
			return "", errors.New("created before clearing old binding")
		}
		if _, err := e.store.Applied(ctx, manifest.ConnectorAppName); !errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("created before clearing old applied release")
		}
		if err := e.checkRemovalJournal(ctx, e.oldID, "finished"); err != nil {
			return "", err
		}
		if e.failCreate {
			e.failCreate, e.createFailed = false, true
			return "", errors.New("private create diagnostic")
		}
	}
	return e.loggedEngine.CreateService(ctx, spec, auth)
}

func (e *connectorModeEngine) UpdateService(ctx context.Context, id string, version uint64, spec json.RawMessage, auth *engine.RegistryAuth) error {
	live, err := e.InspectService(ctx, id)
	if err != nil {
		return err
	}
	if isGlobalSpec(live.Spec) != isGlobalSpec(spec) {
		e.calls.add("mode update refused")
		return fmt.Errorf("service mode change is not allowed: %w", &engine.StatusError{Code: 400})
	}
	return e.loggedEngine.UpdateService(ctx, id, version, spec, auth)
}

func (e *connectorModeEngine) DeleteService(ctx context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.checkRemovalJournal(ctx, id, "intent"); err != nil {
		return err
	}
	if e.failDelete {
		e.failDelete = false
		return errors.New("private delete diagnostic")
	}
	tasks, err := e.loggedEngine.ServiceTasks(ctx, id)
	if err != nil {
		return err
	}
	e.oldID, e.oldTasks, e.drainReads, e.drained = id, tasks, 0, false
	return e.loggedEngine.DeleteService(ctx, id)
}

func (e *connectorModeEngine) ServiceTasks(ctx context.Context, id string) ([]engine.ServiceTask, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if id == e.oldID {
		if e.failDrain {
			e.failDrain = false
			return nil, errors.New("private drain diagnostic")
		}
		e.drainReads++
		if e.drainReads == 1 {
			e.events.send(healthStatus(id))
			return slices.Clone(e.oldTasks), nil
		}
		e.drained = true
		return nil, nil
	}
	live, err := e.InspectService(ctx, id)
	if serviceMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var spec struct{ Labels map[string]string }
	if err := json.Unmarshal(live.Spec, &spec); err != nil {
		return nil, err
	}
	count := 1
	if isGlobalSpec(live.Spec) {
		count = 2
	}
	var tasks []engine.ServiceTask
	for n := 1; n <= count; n++ {
		tasks = append(tasks, engine.ServiceTask{ID: fmt.Sprintf("%s-task-%d", id, n), ServiceID: id, NodeID: fmt.Sprintf("n%d", n), ContainerID: fmt.Sprintf("%s-container-%d", id, n), State: "running", DesiredState: "running", Slot: uint64(n), Labels: spec.Labels})
		if isGlobalSpec(live.Spec) {
			tasks[len(tasks)-1].Slot = 0
		}
	}
	return tasks, nil
}

func (e *connectorModeEngine) Watch(match func(engine.Event) bool) (<-chan engine.Event, func()) {
	return e.events.Watch(match)
}
func (e *connectorModeEngine) EventsLive() bool { return true }

func (e *connectorModeEngine) checkRemovalJournal(ctx context.Context, id, phase string) error {
	op, err := e.store.Active(ctx)
	if err != nil {
		return err
	}
	opID := op.ID
	if phase == "finished" {
		opID = e.removalOp
	} else {
		e.removalOp = op.ID
	}
	intents, err := e.store.Intents(ctx, opID)
	if err != nil {
		return err
	}
	for _, i := range intents {
		if i.Kind == "connector_remove" && i.ServiceID == id && i.Phase == phase && len(i.Before) > 0 {
			return nil
		}
	}
	return errors.New("replacement removal was not journaled at the mutation boundary")
}

func (e *connectorModeEngine) RemovedServiceTasks(ctx context.Context, id string) ([]engine.ServiceTask, error) {
	return e.ServiceTasks(ctx, id)
}
