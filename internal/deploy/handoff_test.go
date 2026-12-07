package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

const (
	parkFrom = "10.0.0.1:7443"
	parkTo   = "10.0.0.2:7443"
	dbPin    = "ghcr.io/acme/db@sha256:" + "3333333333333333333333333333333333333333333333333333333333333333"
)

var parkActor = state.Actor{ID: "admin"}

// parkDocker is the Docker of a park test: the destroy fixture's Docker, whose Compose container runs an image with a
// registry digest, whose volumes have a creation time, and which can refuse to read a volume.
type parkDocker struct {
	*destroyDocker
	mu              sync.Mutex
	composeReads    int
	failVolumes     bool
	inspectedImages []string
	// volumes is what Docker answers for each volume it holds; any other name is 404.
	volumes map[string]engine.VolumeInfo
	// projectVolumes, when it is not nil, is what Docker lists for the Compose project.
	projectVolumes []string
}

// parkVolume is a local volume Docker holds with these labels, and one that names the volume.
func parkVolume(name string, labels map[string]string) engine.VolumeInfo {
	l := maps.Clone(labels)
	if l == nil {
		l = map[string]string{}
	}
	l["source"] = name
	return engine.VolumeInfo{Driver: "local", Options: map[string]string{}, Labels: l, CreatedAt: "2026-12-01T10:00:00Z"}
}

func (d *parkDocker) ProjectVolumes(ctx context.Context, project string) ([]string, error) {
	d.mu.Lock()
	names := d.projectVolumes
	d.mu.Unlock()
	if names != nil {
		return slices.Clone(names), nil
	}
	return d.destroyDocker.ProjectVolumes(ctx, project)
}

func (d *parkDocker) ComposeContainers(ctx context.Context, project string) ([]engine.ComposeContainer, error) {
	d.mu.Lock()
	d.composeReads++
	d.mu.Unlock()
	return d.destroyDocker.ComposeContainers(ctx, project)
}

func (d *parkDocker) InspectImage(ctx context.Context, ref string) (engine.Image, error) {
	if ref == "id-db" {
		d.mu.Lock()
		d.inspectedImages = append(d.inspectedImages, ref)
		d.mu.Unlock()
		return engine.Image{ID: ref, RepoDigests: []string{dbPin}}, nil
	}
	return d.destroyDocker.InspectImage(ctx, ref)
}

func (d *parkDocker) InspectVolume(_ context.Context, name string) (engine.VolumeInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failVolumes {
		return engine.VolumeInfo{}, errors.New("volume inspect failed")
	}
	v, ok := d.volumes[name]
	if !ok {
		return engine.VolumeInfo{}, &engine.StatusError{Code: 404}
	}
	return v, nil
}

func (d *parkDocker) reads() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.composeReads
}

// parkFixture is the destroy fixture's environment ready for a park: an image app, a stateful Compose app and the
// connector, each with a running container, the probe helper, and a container that is not Kedgr's.
type parkFixture struct {
	*destroyFixture
	docker        *parkDocker
	project       string
	helperDropped int
	downs         [][]string // the arguments of each compose down
}

func newParkFixture(t *testing.T) *parkFixture {
	t.Helper()
	d := newDestroyFixture(t, false)
	pd := &parkDocker{destroyDocker: d.docker}
	f := &parkFixture{destroyFixture: d, docker: pd}
	f.ctrl.Engine = pd
	f.ctrl.Hosts = hostOf(pd)
	m := composeApp(true)
	m.Project = "demo"
	f.project = m.ComposeProject(ingressEnv, "db")
	// The names a hosted agent claims for the apps; the Compose container is the environment's only through its project.
	if err := f.store.AddClaims(context.Background(), []state.Claim{{Kind: state.ClaimComposeProject, Name: f.project},
		{Kind: state.ClaimService, Name: "demo-test-api-web"}, {Kind: state.ClaimVolume, Name: "demo-test-claimed"}}); err != nil {
		t.Fatal(err)
	}
	mine := map[string]string{"kedgr.project": "demo", "kedgr.environment": ingressEnv}
	// Each volume is the environment's by Docker's labels or its derived name (amendments A9-1, A9-2): the claimed one was
	// made by a restore, the image app's has its derived name, and the Compose project's carries the project label.
	pd.volumes = map[string]engine.VolumeInfo{
		"demo-test-claimed": parkVolume("demo-test-claimed", mine),
		"demo-test_data":    parkVolume("demo-test_data", nil),
		"shop-db_data":      parkVolume("shop-db_data", map[string]string{"com.docker.compose.project": f.project}),
	}
	d.docker.imu.Lock()
	d.docker.project = []engine.ComposeContainer{{ID: "c1", Service: "database", State: "running", ImageID: "id-db"}}
	d.docker.containers = []engine.InventoryContainer{
		{ID: "probe-helper", ImageID: "id-helper", State: "running", Labels: mine},
		{ID: "archive-done", ImageID: "id-foreign", State: "exited", Labels: mine},
		{ID: "c1", ImageID: "id-db", State: "running", Labels: map[string]string{"com.docker.compose.project": f.project}},
		{ID: "foreign", ImageID: "id-held", State: "running", Labels: map[string]string{}},
	}
	d.docker.imu.Unlock()
	d.runner.onDown = func(r engine.ComposeRun) {
		f.downs = append(f.downs, r.Args)
		d.docker.imu.Lock()
		d.docker.project = nil
		d.docker.imu.Unlock()
		_ = d.docker.RemoveContainer(context.Background(), "c1") // the fake has it: it was put there above
	}
	f.ctrl.DropProbeHelper = func(ctx context.Context) error {
		f.helperDropped++
		if err := d.docker.RemoveContainer(ctx, "probe-helper"); !statusIs(err, 404) {
			return err
		}
		return nil // a retry finds it gone
	}
	return f
}

func (f *parkFixture) park(requestID string) state.Operation {
	f.t.Helper()
	if _, err := f.ctrl.BeginPark(context.Background(), parkActor, parkFrom, parkTo, nil); err != nil {
		f.t.Fatal(err)
	}
	return f.runPark(requestID)
}

// runPark admits a park and waits for it in fake time: a park whose containers never go fails at its deadline at once,
// not two real minutes later. The fixture is built outside the bubble, as its Cloudflare fake serves real HTTP.
func (f *parkFixture) runPark(requestID string) state.Operation {
	f.t.Helper()
	var op state.Operation
	synctest.Test(f.t, func(t *testing.T) {
		admitted, _, err := admit(t, f.ctrl, t.Context(), Actor{ID: "admin", Admin: true}, Request{DeployRequest: api.DeployRequest{RequestID: requestID, Kind: "park"}})
		if err != nil {
			t.Fatal(err)
		}
		// A failure-only watchdog, in fake time and longer than the park's own deadline.
		ctx, cancel := context.WithTimeout(t.Context(), 2*containersGoneWait)
		defer cancel()
		if err := f.ctrl.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		if op, err = f.store.Operation(ctx, admitted.ID); err != nil || op.State == "running" {
			t.Fatalf("park %+v %v, want it ended", op, err)
		}
	})
	if f.t.Failed() {
		f.t.FailNow()
	}
	return op
}

// recorded is the stored app list without the clocks the store keeps.
func (f *parkFixture) recorded() []state.HandoffApp {
	f.t.Helper()
	apps, err := f.store.HandoffApps(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	for i := range apps {
		apps[i].Since, apps[i].StartMark = time.Time{}, 0
	}
	return apps
}

// wantApps is the app list a first park of the fixture records: api, db, and the connector last.
func (f *parkFixture) wantApps() []state.HandoffApp {
	f.t.Helper()
	var apps []state.HandoffApp
	for i, name := range []string{"api", "db", manifest.ConnectorAppName} {
		rel, err := f.store.Applied(context.Background(), name)
		if err != nil {
			f.t.Fatal(err)
		}
		a := state.HandoffApp{Name: name, Ordinal: i, Release: rel.ID, Digest: rel.Digest, Pins: map[string]string{}}
		var m manifest.Manifest
		if err := json.Unmarshal(rel.Manifest, &m); err != nil {
			f.t.Fatal(err)
		}
		if name == "db" {
			a.Compose, a.Stateful, a.Pins = true, true, map[string]string{"database": dbPin}
		} else {
			ref, err := m.ImageReference(name, rel.Digest)
			if err != nil {
				f.t.Fatal(err)
			}
			a.Image = ref.String()
		}
		apps = append(apps, a)
	}
	return apps
}

func sameApps(got, want []state.HandoffApp) bool {
	return slices.EqualFunc(got, want, func(a, b state.HandoffApp) bool {
		return maps.Equal(a.Pins, b.Pins) && a.Name == b.Name && a.Ordinal == b.Ordinal && a.Release == b.Release &&
			a.Digest == b.Digest && a.Compose == b.Compose && a.Image == b.Image && a.Stateful == b.Stateful
	})
}

func TestParkCapturesComposePins(t *testing.T) {
	f := newParkFixture(t)
	want := f.wantApps()
	if op := f.park("park"); op.State != "succeeded" {
		t.Fatalf("park %s: %s", op.State, op.Err)
	}
	if got := f.recorded(); !sameApps(got, want) {
		t.Fatalf("recorded apps\n got %+v\nwant %+v", got, want)
	}
	ctx := context.Background()
	h, ok, err := f.store.Handoff(ctx)
	if err != nil || !ok || h.Phase != state.HandoffParked {
		t.Fatalf("handoff %+v %v %v, want parked", h, ok, err)
	}
	if got := f.containerIDs(); !slices.Equal(got, []string{"archive-done", "foreign"}) || f.helperDropped != 1 {
		t.Fatalf("containers left %v, helper dropped %d times", got, f.helperDropped)
	}
	if got := f.allServices(); len(got) != 0 {
		t.Fatalf("services left %v", got)
	}
	if len(f.downs) != 1 || slices.Contains(f.downs[0], "--volumes") {
		t.Fatalf("compose down runs %v, want one that keeps the volumes", f.downs)
	}
	vols, err := f.store.HandoffVolumes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, v := range vols {
		if v.Created != "2026-12-01T10:00:00Z" || v.Labels["source"] != v.Name {
			t.Fatalf("volume %+v lacks its labels or creation time", v)
		}
		names = append(names, v.Name)
	}
	if !slices.Equal(names, []string{"demo-test-claimed", "demo-test_data", "shop-db_data"}) {
		t.Fatalf("volumes %v, want the claimed one, the image app's and the Compose project's", names)
	}
	claims, err := f.store.Claims(ctx)
	if err != nil || !slices.Contains(claims, state.Claim{Kind: state.ClaimComposeProject, Name: f.project}) ||
		!slices.Contains(claims, state.Claim{Kind: state.ClaimService, Name: "demo-test-api-web"}) {
		t.Fatalf("claims %+v %v, want the stopped names kept", claims, err)
	}
}

// Which volumes move is read from each volume itself (amendments A9-1, A9-2), never from what a Compose file declares today
// or from a claim: a volume moves when Docker's labels, or its derived name, say this environment created it, and it holds
// its own data. The live inventory GET handoff shows and the volumes a park records agree.
func TestMovableVolumesFollowTheVolumeItself(t *testing.T) {
	mine := map[string]string{"kedgr.project": "demo", "kedgr.environment": ingressEnv}
	base := []string{"demo-test-claimed", "demo-test_data", "shop-db_data"}
	for _, tc := range []struct {
		name    string
		prepare func(f *parkFixture) []state.Claim
		moved   []string
		stays   []UnmovableVolume
	}{
		{name: "the fixture's restored, image and Compose volumes", moved: base},
		{name: "an external declaration that a redeploy dropped while the volume survives (F17)", prepare: func(f *parkFixture) []state.Claim {
			f.docker.volumes["team-shared"] = parkVolume("team-shared", nil)
			return []state.Claim{{Kind: state.ClaimVolume, Name: "team-shared"}}
		}, moved: base, stays: []UnmovableVolume{{Name: "team-shared", Reason: "created outside this environment"}}},
		{name: "a volume one project owns and another consumes as external (F18)", prepare: func(f *parkFixture) []state.Claim {
			f.runner.mu.Lock()
			f.runner.config = `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","source":"shared","target":"/shared"}]}},` +
				`"volumes":{"shared":{"name":"shared-data","external":true}}}`
			f.runner.mu.Unlock()
			f.docker.projectVolumes = []string{"shop-db_data", "shared-data"}
			f.docker.volumes["shared-data"] = parkVolume("shared-data", map[string]string{"com.docker.compose.project": f.project})
			return []state.Claim{{Kind: state.ClaimVolume, Name: "shared-data"}}
		}, moved: []string{"demo-test-claimed", "demo-test_data", "shared-data", "shop-db_data"}},
		{name: "a bind-backed local volume (F19)", prepare: func(f *parkFixture) []state.Claim {
			f.docker.projectVolumes = []string{"shop-db_data", "shop-db_files"}
			v := parkVolume("shop-db_files", map[string]string{"com.docker.compose.project": f.project})
			v.Options = map[string]string{"type": "none", "o": "bind", "device": "/srv/data"}
			f.docker.volumes["shop-db_files"] = v
			return nil
		}, moved: base, stays: []UnmovableVolume{{Name: "shop-db_files", Reason: "bind-backed"}}},
		{name: "a local volume with a bind option and no device", prepare: func(f *parkFixture) []state.Claim {
			f.docker.projectVolumes = []string{"shop-db_data", "shop-db_rbind"}
			v := parkVolume("shop-db_rbind", map[string]string{"com.docker.compose.project": f.project})
			v.Options = map[string]string{"o": "rbind,ro"}
			f.docker.volumes["shop-db_rbind"] = v
			return nil
		}, moved: base, stays: []UnmovableVolume{{Name: "shop-db_rbind", Reason: "bind-backed"}}},
		{name: "a local volume with a device and no bind option", prepare: func(f *parkFixture) []state.Claim {
			f.docker.projectVolumes = []string{"shop-db_data", "shop-db_nfs"}
			v := parkVolume("shop-db_nfs", map[string]string{"com.docker.compose.project": f.project})
			v.Options = map[string]string{"type": "nfs", "o": "addr=10.0.0.5", "device": ":/exports"}
			f.docker.volumes["shop-db_nfs"] = v
			return nil
		}, moved: base, stays: []UnmovableVolume{{Name: "shop-db_nfs", Reason: "bind-backed"}}},
		{name: "a volume of another driver, named only when the name is a driver name", prepare: func(f *parkFixture) []state.Claim {
			f.docker.projectVolumes = []string{"shop-db_data", "shop-db_ebs", "shop-db_odd", "shop-db_pinned", "shop-db_port"}
			for name, driver := range map[string]string{
				"shop-db_ebs":    "rexray/ebs:latest",
				"shop-db_port":   "registry.example:5000/team/storage:latest", // a plugin from a registry with a port
				"shop-db_odd":    "odd driver!",
				"shop-db_pinned": "rexray/ebs@sha256:" + strings.Repeat("a", 64), // a digest names no plugin
			} {
				v := parkVolume(name, map[string]string{"com.docker.compose.project": f.project})
				v.Driver = driver
				f.docker.volumes[name] = v
			}
			return nil
		}, moved: base, stays: []UnmovableVolume{{Name: "shop-db_ebs", Reason: "driver rexray/ebs:latest"}, {Name: "shop-db_odd", Reason: "driver"},
			{Name: "shop-db_pinned", Reason: "driver"}, {Name: "shop-db_port", Reason: "driver registry.example:5000/team/storage:latest"}}},
		{name: "the image app's volume name made by a Compose project", prepare: func(f *parkFixture) []state.Claim {
			f.docker.volumes["demo-test_data"] = parkVolume("demo-test_data", map[string]string{"com.docker.compose.project": "demo-test"})
			return nil
		}, moved: []string{"demo-test-claimed", "shop-db_data"}, stays: []UnmovableVolume{{Name: "demo-test_data", Reason: "created outside this environment"}}},
		{name: "a restored volume of another environment", prepare: func(f *parkFixture) []state.Claim {
			f.docker.volumes["demo-test-copy"] = parkVolume("demo-test-copy", map[string]string{"kedgr.project": "demo", "kedgr.environment": "prod"})
			f.docker.volumes["demo-test-mine"] = parkVolume("demo-test-mine", mine)
			return []state.Claim{{Kind: state.ClaimVolume, Name: "demo-test-copy"}, {Kind: state.ClaimVolume, Name: "demo-test-mine"}}
		}, moved: []string{"demo-test-claimed", "demo-test-mine", "demo-test_data", "shop-db_data"},
			stays: []UnmovableVolume{{Name: "demo-test-copy", Reason: "created outside this environment"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newParkFixture(t)
			ctx := context.Background()
			if tc.prepare != nil {
				if claims := tc.prepare(f); len(claims) > 0 {
					if err := f.store.AddClaims(ctx, claims); err != nil {
						t.Fatal(err)
					}
				}
			}
			_, live, stays, err := f.ctrl.HandoffInventory(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got := volumeNames(live); !slices.Equal(got, tc.moved) {
				t.Errorf("live inventory moves %v, want %v", got, tc.moved)
			}
			if want := tc.stays; !slices.Equal(stays, want) && (len(stays) != 0 || len(want) != 0) {
				t.Errorf("live inventory leaves %+v, want %+v", stays, want)
			}
			if op := f.park("park"); op.State != "succeeded" {
				t.Fatalf("park %s: %s", op.State, op.Err)
			}
			recorded, err := f.store.HandoffVolumes(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if got := volumeNames(recorded); !slices.Equal(got, tc.moved) {
				t.Errorf("park recorded %v, want %v", got, tc.moved)
			}
		})
	}
}

func volumeNames(vols []state.HandoffVolume) []string {
	names := []string{}
	for _, v := range vols {
		names = append(names, v.Name)
	}
	return names
}

// A park that failed after the Compose project went keeps the list it recorded first, pins included.
func TestParkFailedMidwayKeepsAppList(t *testing.T) {
	f := newParkFixture(t)
	want := f.wantApps()
	f.docker.failVolumes = true
	if op := f.park("park"); op.State != "failed" || op.Err != string(errParkVolumes) {
		t.Fatalf("park %s: %s, want it to fail reading volumes", op.State, op.Err)
	}
	if got := f.recorded(); !sameApps(got, want) {
		t.Fatalf("recorded apps after a failed park\n got %+v\nwant %+v", got, want)
	}
	if h, ok, err := f.store.Handoff(context.Background()); err != nil || !ok || h.Phase != state.HandoffStopping {
		t.Fatalf("handoff %+v %v %v, want stopping", h, ok, err)
	}
}

// A retry after the Compose project is gone reads nothing live: it parks from the recorded list and pins.
func TestParkRetryAfterComposeProjectRemoved(t *testing.T) {
	f := newParkFixture(t)
	want := f.wantApps()
	f.docker.failVolumes = true
	if op := f.park("park"); op.State != "failed" {
		t.Fatalf("park %s, want it to fail", op.State)
	}
	f.docker.mu.Lock()
	f.docker.failVolumes = false
	f.docker.mu.Unlock()
	reads := f.docker.reads()
	if _, err := f.ctrl.BeginPark(context.Background(), parkActor, parkFrom, parkTo, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.docker.reads(); got != reads {
		t.Fatalf("a retried park read the Compose project %d more time(s)", got-reads)
	}
	if op := f.runPark("park-again"); op.State != "succeeded" {
		t.Fatalf("retried park %s: %s", op.State, op.Err)
	}
	if got := f.recorded(); !sameApps(got, want) {
		t.Fatalf("recorded apps after the retry\n got %+v\nwant %+v", got, want)
	}
}

func TestParkRecoveryFailsTheOperation(t *testing.T) {
	f := newParkFixture(t)
	ctx := context.Background()
	if _, err := f.ctrl.BeginPark(ctx, parkActor, parkFrom, parkTo, nil); err != nil {
		t.Fatal(err)
	}
	op, _, err := f.store.Admit(ctx, state.Admission{RequestID: "crashed", ActorID: "admin", Kind: "park", PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.ctrl.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.Operation(ctx, op.ID)
	if err != nil || got.State != "failed" || got.Err != "the move's stop was interrupted: run kedgr migrate again" {
		t.Fatalf("operation %+v %v", got, err)
	}
	if again := f.runPark("again"); again.State != "succeeded" {
		t.Fatalf("park again %s: %s", again.State, again.Err)
	}
}

// parkInventory is a Docker with no app, whose container list is all a park reads.
type parkInventory struct {
	*positiveEngine
	mu         sync.Mutex
	containers []engine.InventoryContainer
	listErr    error
}

func (e *parkInventory) InventoryContainers(context.Context) ([]engine.InventoryContainer, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.containers), e.listErr
}
func (e *parkInventory) ComposeContainers(context.Context, string) ([]engine.ComposeContainer, error) {
	return nil, nil
}
func (e *parkInventory) VolumeExists(context.Context, string) (bool, error) { return false, nil }
func (e *parkInventory) InspectVolume(context.Context, string) (engine.VolumeInfo, error) {
	return engine.VolumeInfo{}, &engine.StatusError{Code: 404}
}
func (e *parkInventory) ProjectVolumes(context.Context, string) ([]string, error) { return nil, nil }

// A container of the environment that is not known to be stopped fails the park after the wait, whether its labels or a
// claimed name make it the environment's. Only exited, created and dead count as stopped: a restarting container runs
// again, a paused one resumes, and a state Kedgr does not know proves nothing.
func TestParkFailsWhileContainersRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels map[string]string
		state  string
	}{
		{"labels", ingressID.Labels(), "running"},
		{"a claimed Compose project", map[string]string{"com.docker.compose.project": "claimed-project"}, "running"},
		{"a claimed service", map[string]string{"com.docker.swarm.service.name": "claimed-service"}, "running"},
		{"restarting", ingressID.Labels(), "restarting"},
		{"paused", ingressID.Labels(), "paused"},
		{"an unknown state", ingressID.Labels(), "wandering"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				e := &parkInventory{positiveEngine: &positiveEngine{}, containers: []engine.InventoryContainer{
					{ID: "stray", State: tc.state, Labels: tc.labels},
					{ID: "foreign", State: "running", Labels: map[string]string{"com.docker.compose.project": "other"}},
					{ID: "exited", State: "exited", Labels: ingressID.Labels()},
					{ID: "created", State: "created", Labels: ingressID.Labels()},
					{ID: "dead", State: "dead", Labels: ingressID.Labels()},
				}}
				c := &Controller{Store: openStore(t), Engine: e, Hosts: hostOf(e), Project: ingressID.Project, Environment: ingressEnv}
				if err := c.Store.AddClaims(t.Context(), []state.Claim{{Kind: state.ClaimComposeProject, Name: "claimed-project"},
					{Kind: state.ClaimService, Name: "claimed-service"}}); err != nil {
					t.Fatal(err)
				}
				if _, err := c.BeginPark(t.Context(), parkActor, parkFrom, parkTo, nil); err != nil {
					t.Fatal(err)
				}
				started := time.Now()
				if out := c.runPark(t.Context()); out.State != "failed" || out.Err != "containers of the environment are still running" {
					t.Fatalf("park = %+v, want it to fail on the running container", out)
				}
				if waited := time.Since(started); waited != containersGoneWait {
					t.Fatalf("park waited %v, want %v", waited, containersGoneWait)
				}
				// The same container going within the wait lets the park finish.
				time.AfterFunc(30*time.Second, func() {
					e.mu.Lock()
					e.containers = e.containers[1:]
					e.mu.Unlock()
				})
				started = time.Now()
				if out := c.runPark(t.Context()); out.State != "succeeded" {
					t.Fatalf("park = %+v, want it to succeed once the container went", out)
				}
				if waited := time.Since(started); waited < 30*time.Second || waited > 31*time.Second {
					t.Fatalf("park waited %v, want it to end when the container went", waited)
				}
				if h, ok, err := c.Store.Handoff(t.Context()); err != nil || !ok || h.Phase != state.HandoffParked {
					t.Fatalf("handoff %+v %v %v, want parked", h, ok, err)
				}
			})
		})
	}
}

// A container list Docker cannot give shows nothing about what runs: the park fails at once rather than wait on it.
func TestParkFailsAtOnceWhenDockerCannotListContainers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &parkInventory{positiveEngine: &positiveEngine{}, listErr: errors.New("docker unavailable")}
		c := &Controller{Store: openStore(t), Engine: e, Hosts: hostOf(e), Project: ingressID.Project, Environment: ingressEnv}
		if _, err := c.BeginPark(t.Context(), parkActor, parkFrom, parkTo, nil); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		if out := c.runPark(t.Context()); out.State != "failed" || out.Err != "containers of the environment are still running" {
			t.Fatalf("park = %+v, want it to fail", out)
		}
		if waited := time.Since(started); waited != 0 {
			t.Fatalf("park waited %v on a list it could not read", waited)
		}
	})
}

// seedAppRelease records a succeeded deploy of app whose release manifest is manifestJSON.
func seedAppRelease(t *testing.T, s *state.Store, app, manifestJSON string) {
	t.Helper()
	ctx := context.Background()
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "seed-" + app, ActorID: "admin", Kind: "deploy", App: app, PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: app, Digest: "digest-" + app, Manifest: json.RawMessage(manifestJSON)}}); err != nil {
		t.Fatal(err)
	}
}

func dependentApp(app string, deps ...string) string {
	raw, _ := json.Marshal(deps) //nolint:errcheck // A string slice always encodes.
	return `{"project":"demo","apps":{"` + app + `":{"kind":"image","image":"ghcr.io/acme/` + app + `","depends_on":` + string(raw) + `,"roles":{"web":{}}}}}`
}

// The applied releases are ordered by the dependencies among them only: a dependency with no applied release orders
// nothing, and every applied app is listed once. Dependencies that form a cycle across releases are refused with fixed text.
func TestHandoffAppsOrderAppliedDependencies(t *testing.T) {
	ctx := context.Background()
	c := &Controller{Store: openStore(t), Engine: &positiveEngine{}, Project: "demo", Environment: ingressEnv}
	seedAppRelease(t, c.Store, "web", dependentApp("web", "db", "cache"))
	seedAppRelease(t, c.Store, "cache", dependentApp("cache"))
	seedAppRelease(t, c.Store, "api", dependentApp("api", "web"))
	apps, err := c.HandoffApps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range apps {
		names = append(names, a.Name)
	}
	if !slices.Equal(names, []string{"cache", "web", "api"}) {
		t.Fatalf("apps %v, want every applied app once, after the applied apps it depends on", names)
	}

	cyclic := &Controller{Store: openStore(t), Engine: &positiveEngine{}, Project: "demo", Environment: ingressEnv}
	seedAppRelease(t, cyclic.Store, "a", dependentApp("a", "b"))
	seedAppRelease(t, cyclic.Store, "b", dependentApp("b", "a"))
	seedAppRelease(t, cyclic.Store, "c", dependentApp("c"))
	// d is in no cycle, but it waits on one: the refusal names it as blocked, not as part of the cycle (review F22).
	seedAppRelease(t, cyclic.Store, "d", dependentApp("d", "b"))
	_, err = cyclic.HandoffApps(ctx)
	var public *api.Error
	if !errors.As(err, &public) || public.Status != 409 || public.Message != "apps a, b, d cannot be ordered because of a dependency cycle; deploy them so their dependencies form no cycle, then run kedgr migrate again" {
		t.Fatalf("cyclic apps: %v, want the fixed refusal naming a, b and d as blocked", err)
	}
	if _, err := cyclic.BeginPark(ctx, parkActor, parkFrom, parkTo, nil); !errors.As(err, &public) {
		t.Fatalf("park of cyclic apps: %v, want the refusal", err)
	}
	if _, ok, err := cyclic.Store.Handoff(ctx); err != nil || ok {
		t.Fatalf("a refused park left a row: %v %v", ok, err)
	}
}
