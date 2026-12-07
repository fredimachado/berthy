package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// The park's failures. Each is fixed text that names nothing of the environment.
const (
	errParkState       Refusal = "the move's stop could not be recorded"
	errParkHelper      Refusal = "the probe helper could not be removed for the move"
	errParkStop        Refusal = "an app could not be stopped for the move"
	errParkContainers  Refusal = "containers of the environment are still running"
	errParkVolumes     Refusal = "the volumes of the environment could not be read"
	errParkInterrupted Refusal = "the move's stop was interrupted: run kedgr migrate again"
)

// containersGoneWait is how long a park waits for the environment's containers to go once its apps are stopped.
const containersGoneWait = 2 * time.Minute

// handoffEngine is what a park needs of the agent server's Docker host. The controller finds it by a type assertion.
type handoffEngine interface {
	composeEngine
	InventoryContainers(context.Context) ([]engine.InventoryContainer, error)
	InspectVolume(context.Context, string) (engine.VolumeInfo, error)
	ProjectVolumes(context.Context, string) ([]string, error)
}

var _ handoffEngine = engine.Host(nil)

// appliedApp is one applied app with its release and the manifest that release recorded.
type appliedApp struct {
	release state.Release
	m       manifest.Manifest
	app     manifest.App
}

// appliedApps reads every applied app, in the order a deploy of all of them runs, the connector last. Each release was
// checked on its own, so the order uses only the dependencies among the applied apps: one on an app with no applied release
// orders nothing. Dependencies that form a cycle across the releases are refused with fixed text.
func (c *Controller) appliedApps(ctx context.Context) ([]string, map[string]appliedApp, error) {
	names, err := c.Store.AppliedApps(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]appliedApp{}
	all := manifest.Manifest{Apps: map[string]manifest.App{}}
	for _, name := range names {
		rel, err := c.Store.Applied(ctx, name)
		if err != nil {
			return nil, nil, err
		}
		var m manifest.Manifest
		if err := json.Unmarshal(rel.Manifest, &m); err != nil {
			return nil, nil, errors.New("saved release invalid")
		}
		out[name] = appliedApp{release: rel, m: m, app: m.Apps[name]}
		if name != manifest.ConnectorAppName {
			all.Apps[name] = m.Apps[name]
		}
	}
	for name, app := range all.Apps {
		app.DependsOn = slices.DeleteFunc(slices.Clone(app.DependsOn), func(dep string) bool { _, ok := all.Apps[dep]; return !ok })
		all.Apps[name] = app
	}
	order := all.DeployOrder()
	if len(order) != len(all.Apps) {
		return nil, nil, dependencyCycle(all.Apps, order)
	}
	if _, ok := out[manifest.ConnectorAppName]; ok {
		order = append(order, manifest.ConnectorAppName)
	}
	seen := map[string]bool{}
	for _, name := range order {
		if _, ok := out[name]; seen[name] || !ok {
			return nil, nil, errors.New("applied apps unavailable")
		}
		seen[name] = true
	}
	if len(seen) != len(out) {
		return nil, nil, errors.New("applied apps unavailable")
	}
	return order, out, nil
}

// dependencyCycle is the refusal of applied apps that a dependency cycle blocks: the apps the order could not place, those in
// the cycle and those that wait on it. It names them only when every name is a valid app name.
func dependencyCycle(apps map[string]manifest.App, placed []string) error {
	var stuck []string
	for _, name := range sortedKeys(apps) {
		if !slices.Contains(placed, name) {
			if !manifest.ValidAppName(name) {
				return api.NewError(409, "conflict", "apps of the environment cannot be ordered because of a dependency cycle; deploy them so their dependencies form no cycle, then run kedgr migrate again", nil)
			}
			stuck = append(stuck, name)
		}
	}
	return api.NewError(409, "conflict", "apps "+strings.Join(stuck, ", ")+" cannot be ordered because of a dependency cycle; deploy them so their dependencies form no cycle, then run kedgr migrate again", nil)
}

// HandoffApps is the app list a first park records, read live: every applied app at its applied release, in deploy order with
// the connector last. An image app carries its release's repo@sha256 reference. A Compose app carries, for each service that
// has a container, the registry digest of the image the container runs, read before anything is stopped.
func (c *Controller) HandoffApps(ctx context.Context) ([]state.HandoffApp, error) {
	order, applied, err := c.appliedApps(ctx)
	if err != nil {
		return nil, err
	}
	apps := make([]state.HandoffApp, 0, len(order))
	for i, name := range order {
		a := applied[name]
		h := state.HandoffApp{Name: name, Ordinal: i, Release: a.release.ID, Digest: a.release.Digest, Pins: map[string]string{}}
		if a.app.Kind == "compose" {
			h.Compose, h.Stateful = true, a.app.Stateful
			if h.Pins, err = c.composePins(ctx, a.m.ComposeProject(c.Environment, name)); err != nil {
				return nil, err
			}
		} else if ref, err := a.m.ImageReference(name, a.release.Digest); err == nil {
			h.Image = ref.String()
		}
		apps = append(apps, h)
	}
	return apps, nil
}

// HandoffInventory is what a park would record if it began now, read live: the apps HandoffApps lists, and the volumes the
// park would leave, less the external ones.
func (c *Controller) HandoffInventory(ctx context.Context) ([]state.HandoffApp, []state.HandoffVolume, error) {
	apps, err := c.HandoffApps(ctx)
	if err != nil {
		return nil, nil, err
	}
	externals, err := c.handoffExternals(ctx, apps)
	if err != nil {
		return nil, nil, err
	}
	vols, err := c.handoffVolumes(ctx, apps, externals)
	if err != nil {
		return nil, nil, err
	}
	return apps, vols, nil
}

// composePins maps each service of project that has a container to the registry digest of the image it runs. A service
// whose image has no registry digest gets no pin.
func (c *Controller) composePins(ctx context.Context, project string) (map[string]string, error) {
	h := c.agentHostOr()
	ce, ok := h.(interface {
		ComposeContainers(context.Context, string) ([]engine.ComposeContainer, error)
	})
	if !ok {
		return nil, errComposeUnavailable
	}
	containers, err := ce.ComposeContainers(ctx, project)
	if err != nil {
		return nil, err
	}
	pins := map[string]string{}
	for _, ct := range containers {
		if ct.OneOff || ct.Service == "" || ct.ImageID == "" {
			continue
		}
		img, err := h.InspectImage(ctx, ct.ImageID)
		if err != nil {
			return nil, err
		}
		digests := slices.Clone(img.RepoDigests)
		sort.Strings(digests)
		if len(digests) > 0 {
			pins[ct.Service] = digests[0]
		}
	}
	return pins, nil
}

// BeginPark records the start of a move to the agent at to. Only a first park reads the apps live; a retry of a park that
// is stopping or parked keeps the list it recorded first, because what it stopped can no longer be read.
func (c *Controller) BeginPark(ctx context.Context, actor state.Actor, from, to string, tokens []state.FileToken) (state.Handoff, error) {
	h, ok, err := c.Store.Handoff(ctx)
	if err != nil {
		return state.Handoff{}, err
	}
	var apps []state.HandoffApp
	if !ok || h.Side != state.HandoffSource || (h.Phase != state.HandoffStopping && h.Phase != state.HandoffParked) {
		if apps, err = c.HandoffApps(ctx); err != nil {
			return state.Handoff{}, err
		}
	}
	return c.Store.BeginPark(ctx, actor, from, to, tokens, apps)
}

// Park begins a move to the agent at to and admits its park operation, bound to that move. The request id is resolved
// before anything changes: one already admitted answers only as this move's park, resent while the move is stopping or
// parked; any other is refused. closed runs once the move is recorded, before the admission, to stop what a closed
// environment does not run.
func (c *Controller) Park(ctx context.Context, actor Actor, req Request, from, to string, tokens []state.FileToken, closed func()) (state.Operation, error) {
	stateActor := state.Actor{ID: actor.ID, Name: actor.Name, Remote: actor.Remote}
	if _, err := c.Store.OperationForRequest(ctx, req.RequestID); err == nil {
		h, ok, err := c.Store.Handoff(ctx)
		if err != nil {
			return state.Operation{}, err
		}
		if ok && h.Side == state.HandoffSource && (h.Phase == state.HandoffStopping || h.Phase == state.HandoffParked) {
			sum, err := requestSum(req.ForMove(h.Attempt, from, to))
			if err != nil {
				return state.Operation{}, err
			}
			if op, err := c.Store.AdmissionForRequest(ctx, req.RequestID, actor.ID, sum); err == nil {
				return op, nil
			}
		}
		return state.Operation{}, api.NewError(409, "conflict", "the request id belongs to another request", nil)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return state.Operation{}, err
	}
	h, err := c.BeginPark(ctx, stateActor, from, to, tokens)
	if err != nil {
		return state.Operation{}, err
	}
	closed()
	op, _, err := c.Admit(ctx, actor, req.ForMove(h.Attempt, from, to))
	return op, err
}

// HandoffStartable reports, for each recorded app, whether its recorded release can be started again here.
func (c *Controller) HandoffStartable(ctx context.Context, apps []state.HandoffApp) map[string]bool {
	out := map[string]bool{}
	for _, a := range apps {
		_, err := c.rollbackRequest(ctx, Request{DeployRequest: api.DeployRequest{Kind: "rollback", App: a.Name, TargetRelease: a.Release}})
		out[a.Name] = err == nil
	}
	return out
}

// runPark stops the environment for a move. It works from the recorded app list only, so a retry after a failure stops what
// is left: it removes the probe helper, stops the apps in reverse deploy order (an app already gone counts as stopped), waits
// for every container of the environment to go, and records the volumes it leaves. Claims are kept: the names stay the
// environment's while it is parked.
func (c *Controller) runPark(ctx context.Context) state.Outcome {
	h, ok, err := c.Store.Handoff(ctx)
	if err != nil || !ok || h.Side != state.HandoffSource || (h.Phase != state.HandoffStopping && h.Phase != state.HandoffParked) {
		return state.Outcome{State: "failed", Err: string(errParkState)}
	}
	if h.Phase == state.HandoffParked {
		return state.Outcome{State: "succeeded"}
	}
	apps, err := c.Store.HandoffApps(ctx)
	if err != nil {
		return state.Outcome{State: "failed", Err: string(errParkState)}
	}
	// What the Compose files declare external is read before anything stops: those volumes are the operator's.
	externals, err := c.handoffExternals(ctx, apps)
	if err != nil {
		return state.Outcome{State: "failed", Err: string(errParkVolumes)}
	}
	if c.DropProbeHelper != nil {
		if err := c.DropProbeHelper(ctx); err != nil {
			return state.Outcome{State: "failed", Err: string(errParkHelper)}
		}
	}
	// The claims of what is stopped are collected here and never released.
	ctx, _, _ = removalContext(ctx)
	for i := len(apps) - 1; i >= 0; i-- {
		if err := c.stopForPark(ctx, apps[i]); err != nil {
			return state.Outcome{State: "failed", Err: string(errParkStop)}
		}
	}
	if err := c.waitContainersGone(ctx, apps); err != nil {
		return state.Outcome{State: "failed", Err: string(errParkContainers)}
	}
	vols, err := c.handoffVolumes(ctx, apps, externals)
	if err != nil {
		return state.Outcome{State: "failed", Err: string(errParkVolumes)}
	}
	if err := c.Store.FinishPark(ctx, h.Attempt, vols); err != nil {
		return state.Outcome{State: "failed", Err: string(errParkState)}
	}
	return state.Outcome{State: "succeeded"}
}

// recordedManifest is the manifest of a recorded app's release. The gate keeps the applied release what the park recorded.
func (c *Controller) recordedManifest(ctx context.Context, a state.HandoffApp) (manifest.Manifest, error) {
	rel, err := c.Store.Applied(ctx, a.Name)
	if err != nil {
		return manifest.Manifest{}, err
	}
	if rel.ID != a.Release {
		return manifest.Manifest{}, errors.New("applied release changed")
	}
	var m manifest.Manifest
	if err := json.Unmarshal(rel.Manifest, &m); err != nil {
		return manifest.Manifest{}, err
	}
	return m, nil
}

// stopForPark stops one recorded app and keeps its state: a Compose app's project goes down with its volumes kept, and an
// image app's bound services are deleted. What is already gone counts as stopped.
func (c *Controller) stopForPark(ctx context.Context, a state.HandoffApp) error {
	m, err := c.recordedManifest(ctx, a)
	if err != nil {
		return err
	}
	if a.Compose {
		return c.composeDown(ctx, m.ComposeProject(c.Environment, a.Name), false)
	}
	bindings, err := c.Store.Bindings(ctx, a.Name)
	if err != nil {
		return err
	}
	for _, b := range bindings {
		if err := c.deleteBoundService(ctx, state.Intent{Name: b.Name, ServiceID: b.ServiceID}); err != nil {
			return err
		}
	}
	return nil
}

// waitContainersGone waits until every container of the environment is stopped: one with its labels, a Compose project
// or a Swarm service it claims. It makes no exception: the helper, the archive and restore helpers, jobs and sessions are all gone by
// now. It gives up after containersGoneWait, and at once when Docker cannot list the containers: only a complete list
// shows that none runs.
func (c *Controller) waitContainersGone(ctx context.Context, apps []state.HandoffApp) error {
	he, ok := c.agentHostOr().(handoffEngine)
	if !ok {
		return errors.New("container inventory unavailable")
	}
	claims, err := c.Store.Claims(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, containersGoneWait)
	defer cancel()
	for {
		containers, err := he.InventoryContainers(ctx)
		if err != nil {
			return err
		}
		if !c.anyOwnedLive(containers, claims) {
			return nil
		}
		if sleepContext(ctx, time.Second) != nil {
			return errors.New("containers still running")
		}
	}
}

// anyOwnedLive reports whether a container of the environment is in any state but a known stopped one. Exited, created and
// dead containers run nothing; a restarting container runs again, a paused one resumes, and an unknown state proves nothing.
func (c *Controller) anyOwnedLive(containers []engine.InventoryContainer, claims []state.Claim) bool {
	for _, ct := range containers {
		if ct.State == "exited" || ct.State == "created" || ct.State == "dead" {
			continue
		}
		owned := c.id().Owns(ct.Labels) ||
			slices.Contains(claims, state.Claim{Kind: state.ClaimComposeProject, Name: ct.Labels["com.docker.compose.project"]}) ||
			slices.Contains(claims, state.Claim{Kind: state.ClaimService, Name: ct.Labels["com.docker.swarm.service.name"]})
		if owned {
			return true
		}
	}
	return false
}

// handoffExternals is every volume the Compose apps' stored files declare external. A claim can reserve such a name, but the
// volume is the operator's: a move never copies or removes it. A Compose app whose files cannot be read fails the inventory,
// as it cannot say which of its volumes are external.
func (c *Controller) handoffExternals(ctx context.Context, apps []state.HandoffApp) (map[string]bool, error) {
	externals := map[string]bool{}
	for _, a := range apps {
		if !a.Compose {
			continue
		}
		m, err := c.recordedManifest(ctx, a)
		if err != nil {
			return nil, err
		}
		project := m.ComposeProject(c.Environment, a.Name)
		if c.Compose == nil || c.StateDir == "" {
			return nil, errComposeUnavailable
		}
		out, _, err := c.Compose.Run(ctx, engine.ComposeRun{Project: project, Dir: c.composeDir(project), Args: []string{"config", "--format", "json", "--no-env-resolution"}})
		if err != nil {
			return nil, errComposeConfig
		}
		var cfg composeConfigFile
		if json.Unmarshal(out, &cfg) != nil {
			return nil, errComposeConfig
		}
		for key, v := range cfg.Volumes {
			if !v.external() {
				continue
			}
			name := v.Name
			if name == "" {
				name = key
			}
			externals[name] = true
		}
	}
	return externals, nil
}

// handoffVolumes is every volume the stopped environment leaves: the volumes it claims, the named volumes of its image
// apps, and the volumes Compose made for its projects, less the external ones. Each carries its labels and creation time; a
// volume Docker does not hold is left out. An environment with no volume to look for does not need Docker.
func (c *Controller) handoffVolumes(ctx context.Context, apps []state.HandoffApp, externals map[string]bool) ([]state.HandoffVolume, error) {
	he, ok := c.agentHostOr().(handoffEngine)
	errInventory := errors.New("volume inventory unavailable")
	names := map[string]bool{}
	claims, err := c.Store.Claims(ctx)
	if err != nil {
		return nil, err
	}
	for _, claim := range claims {
		if claim.Kind == state.ClaimVolume {
			names[claim.Name] = true
		}
	}
	for _, a := range apps {
		m, err := c.recordedManifest(ctx, a)
		if err != nil {
			return nil, err
		}
		if a.Compose {
			if !ok {
				return nil, errInventory
			}
			project, err := he.ProjectVolumes(ctx, m.ComposeProject(c.Environment, a.Name))
			if err != nil {
				return nil, err
			}
			for _, name := range project {
				names[name] = true
			}
			continue
		}
		for _, name := range declaredVolumes(m.Apps[a.Name], func(v string) string { return m.VolumeName(c.Environment, v) }) {
			names[name] = true
		}
	}
	var vols []state.HandoffVolume
	for _, name := range sortedKeys(names) {
		if externals[name] {
			continue
		}
		if !ok {
			return nil, errInventory
		}
		info, err := he.InspectVolume(ctx, name)
		if statusIs(err, 404) {
			continue
		}
		if err != nil {
			return nil, err
		}
		vols = append(vols, state.HandoffVolume{Name: name, Labels: info.Labels, Created: info.CreatedAt})
	}
	return vols, nil
}
