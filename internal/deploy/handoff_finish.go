package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// The refusals of a handoff start (plan-39 A6-6), each answered with 409.
const (
	errStartState   Refusal = "the move is not starting its apps here"
	errStartApp     Refusal = "the app is not waiting to start"
	errStartRelease Refusal = "the release is not the app's recorded release"
)

// handoffStartKind is the operation that starts a recorded app of a move again on an arrived target or a restoring source
// (amendments A8-5, A8-13). It runs the rollback execution; the gate admits it while the ordinary kinds are refused.
const handoffStartKind = "handoff_start"

// HandoffStart admits the start of the recorded app req.App at release req.TargetRelease for the move attempt, as an
// operation of kind handoff_start (amendments A6-6, A8-3, A8-11). The row must be this attempt's, on an arrived target
// without its seal or on a restoring source; the app must be recorded and not done; and the release must be the app's
// Target release, with the recorded digest. The operation runs the rollback execution with the app's pins: up starts
// only the services that had a container at park, each from its pin. A resend with the same request id returns the
// operation admitted first.
func (c *Controller) HandoffStart(ctx context.Context, actor Actor, req Request, attempt string) (state.Operation, error) {
	req.Kind = "rollback"
	// A resend returns the operation admitted first before any check: that start may since have moved the app's target
	// release or marked it done. Pins are not part of the hash.
	if req.RequestID != "" {
		sum, err := requestSum(req)
		if err != nil {
			return state.Operation{}, err
		}
		op, err := c.Store.AdmissionForRequest(ctx, req.RequestID, actor.ID, sum)
		if !errors.Is(err, sql.ErrNoRows) {
			return op, err
		}
	}
	h, ok, err := c.Store.Handoff(ctx)
	if err != nil {
		return state.Operation{}, err
	}
	arrived := h.Side == state.HandoffTarget && h.Phase == state.HandoffArrived && !h.Completed()
	restoring := h.Side == state.HandoffSource && h.Phase == state.HandoffRestoring
	if !ok || h.Attempt != attempt || !arrived && !restoring {
		return state.Operation{}, api.NewError(409, "conflict", string(errStartState), nil)
	}
	apps, err := c.Store.HandoffApps(ctx)
	if err != nil {
		return state.Operation{}, err
	}
	i := slices.IndexFunc(apps, func(a state.HandoffApp) bool { return a.Name == req.App })
	if i < 0 || apps[i].Done {
		return state.Operation{}, api.NewError(409, "conflict", string(errStartApp), nil)
	}
	a := apps[i]
	if req.TargetRelease != c.HandoffTarget(ctx, a) {
		return state.Operation{}, api.NewError(409, "conflict", string(errStartRelease), nil)
	}
	if chosen, err := c.selectRollback(ctx, Request{DeployRequest: api.DeployRequest{Kind: "rollback", App: a.Name, TargetRelease: req.TargetRelease}}); err != nil || chosen.Digest != a.Digest {
		return state.Operation{}, api.NewError(409, "conflict", string(errStartRelease), nil)
	}
	op, _, err := c.Admit(ctx, actor, req.forHandoff(a.Pins))
	return op, err
}

// HandoffTarget is the release a handoff start of a runs: the applied release when its digest is the recorded one, else
// the recorded release. Under deploy.retain: 1 a handoff start may have retired the recorded id, and the applied one is
// that start's durable result (plan-39 R5-2).
func (c *Controller) HandoffTarget(ctx context.Context, a state.HandoffApp) int64 {
	if rel, err := c.Store.Applied(ctx, a.Name); err == nil && rel.Digest == a.Digest {
		return rel.ID
	}
	return a.Release
}

// errNotRunning refuses a move's step that needs an app running now on this server (plan-39 N39-5). The routes answer it
// with 409.
const errNotRunning Refusal = "an app of the environment is not running on this server"

// VerifyWorkloads checks that the recorded app a runs now from its applied release (plan-39 N39-5). It reads what runs at
// this moment and waits for nothing. An image app needs every role of its applied release healthy, a role scaled to 0
// replicas with no task. A Compose app needs, for each service that had a container at park, at least as many containers
// as its scale, every one of them on its pin, and all of them ready: a one-shot that exited 0 and a service with no
// health check are. A service with no pin is not checked: a handoff start does not create it (R5-4, R6-1). A workload that
// does not run is errNotRunning; any other error is a read that failed.
func (c *Controller) VerifyWorkloads(ctx context.Context, a state.HandoffApp) error {
	rel, err := c.Store.Applied(ctx, a.Name)
	if err != nil {
		return err
	}
	var m manifest.Manifest
	if json.Unmarshal(rel.Manifest, &m) != nil {
		return errors.New("applied release unavailable")
	}
	app, ok := m.Apps[a.Name]
	if !ok {
		return errors.New("applied release unavailable")
	}
	if app.Kind == "compose" {
		return c.composeWorkloads(ctx, m.ComposeProject(c.Environment, a.Name), a.Pins)
	}
	return c.imageWorkloads(ctx, a.Name, app)
}

// imageWorkloads checks each role binding of an image app with one read of its tasks.
func (c *Controller) imageWorkloads(ctx context.Context, name string, app manifest.App) error {
	bindings, err := c.Store.Bindings(ctx, name)
	if err != nil {
		return err
	}
	if len(bindings) == 0 {
		return errNotRunning
	}
	e := c.engine()
	if e == nil {
		return errHostsUnavailable
	}
	for _, b := range bindings {
		live, err := e.InspectService(ctx, b.Name)
		if err != nil || live.ID != b.ServiceID {
			return errNotRunning
		}
		var v struct {
			TaskTemplate json.RawMessage
			Mode         struct{ Replicated *struct{ Replicas int } }
		}
		if json.Unmarshal(live.Spec, &v) != nil || v.Mode.Replicated == nil || v.Mode.Replicated.Replicas < 0 {
			return errNotRunning
		}
		if v.Mode.Replicated.Replicas == 0 {
			continue
		}
		uptime, err := appliedRoleUptime(app, b.Role, live.Spec)
		if err != nil {
			return errNotRunning
		}
		match, err := c.boundTaskMatch(ctx, b, v.TaskTemplate)
		if err != nil {
			return errNotRunning
		}
		tasks, err := e.ServiceTasks(ctx, b.ServiceID)
		if err != nil {
			return errNotRunning
		}
		if slots, _ := readySlots(ctx, c.rollout(), tasks, match, uptime, time.Now()); !slotsCover(slots, v.Mode.Replicated.Replicas) {
			return errNotRunning
		}
	}
	return nil
}

// composeWorkloads checks the containers of a Compose project's pinned services as they are now. With no pin there is
// nothing a move started, so nothing to check.
func (c *Controller) composeWorkloads(ctx context.Context, project string, pins map[string]string) error {
	if len(pins) == 0 {
		return nil
	}
	h := c.agentHostOr()
	ce, ok := h.(interface {
		ComposeContainers(context.Context, string) ([]engine.ComposeContainer, error)
	})
	if !ok || c.Compose == nil {
		return errComposeUnavailable
	}
	out, _, err := c.Compose.Run(ctx, engine.ComposeRun{Project: project, Dir: c.composeDir(project), Args: []string{"config", "--format", "json", "--no-env-resolution"}})
	if err != nil {
		return errNotRunning
	}
	var cfg composeConfigFile
	if json.Unmarshal(out, &cfg) != nil || len(cfg.Services) == 0 {
		return errNotRunning
	}
	containers, err := ce.ComposeContainers(ctx, project)
	if err != nil {
		return errNotRunning
	}
	names := sortedKeys(pins)
	for _, name := range names {
		svc, configured := cfg.Services[name]
		if !configured {
			return errNotRunning
		}
		img, err := h.InspectImage(ctx, pins[name])
		if err != nil || img.ID == "" {
			return errNotRunning
		}
		count := 0
		for _, ct := range containers {
			if ct.Service != name || ct.OneOff {
				continue
			}
			if ct.ImageID != img.ID {
				return errNotRunning
			}
			count++
		}
		if count < svc.scale() {
			return errNotRunning
		}
	}
	ps, _, err := c.Compose.Run(ctx, engine.ComposeRun{Project: project, Dir: c.composeDir(project), Args: []string{"ps", "--all", "--no-trunc", "--format", "json"}})
	if err != nil {
		return errNotRunning
	}
	services, err := parseComposePS(ps)
	if err != nil {
		return errNotRunning
	}
	for name := range services {
		if !slices.Contains(names, name) {
			delete(services, name)
		}
	}
	// A restart counts only from now: this is a read of what runs, not of a deploy that just started it.
	if ready, _, failure := composeVerdict(c.observeCompose(ctx, services, time.Now())); !ready || failure != "" {
		return errNotRunning
	}
	return nil
}
