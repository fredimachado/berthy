package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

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
