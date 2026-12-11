package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
)

const (
	workerPin = "ghcr.io/acme/worker@sha256:" + "4444444444444444444444444444444444444444444444444444444444444444"
	// startConfig is a project with two services that had a container at park, database and worker, and a one-shot,
	// migrate, that had none. database pulls on every up unless told otherwise.
	startConfig = `{"services":{"database":{"image":"ghcr.io/acme/db:1","pull_policy":"always"},"worker":{"image":"ghcr.io/acme/worker:1"},` +
		`"migrate":{"image":"ghcr.io/acme/db:1"}},"volumes":{"data":{"name":"shop-test-db_data"}}}`
	startHashes = "database hash-0000000000000001\nmigrate hash-0000000000000003\nworker hash-0000000000000002\n"
)

// startPins are the pins a park recorded for the project of startConfig: migrate had no container, so it has none.
var startPins = map[string]string{"database": dbPin, "worker": workerPin}

// startDocker is the Docker of a handoff start: it holds only the digest references in local, records each pull, refuses
// every pull when registryDown is set, and answers each container's Config.Image from images.
type startDocker struct {
	*composeDocker
	mu           sync.Mutex
	local        map[string]bool
	pulls        []string
	registryDown bool
	images       map[string]string // container ID -> Config.Image
}

func newStartDocker(containers ...engine.ComposeContainer) *startDocker {
	return &startDocker{composeDocker: newComposeDocker(containers...), local: map[string]bool{}, images: map[string]string{}}
}

func (d *startDocker) InspectImage(ctx context.Context, ref string) (engine.Image, error) {
	if !strings.Contains(ref, "@sha256:") {
		return d.composeDocker.InspectImage(ctx, ref)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.local[ref] {
		return engine.Image{}, &engine.StatusError{Code: 404}
	}
	return engine.Image{ID: "id-" + ref}, nil
}

func (d *startDocker) PullImage(_ context.Context, ref string, _ *engine.RegistryAuth) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.registryDown {
		return errors.New("registry refused the request")
	}
	d.pulls = append(d.pulls, ref)
	d.local[ref] = true
	return nil
}

func (d *startDocker) ComposeContainerImages(_ context.Context, cs []engine.ComposeContainer) ([]engine.ComposeContainer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]engine.ComposeContainer, 0, len(cs))
	for _, c := range cs {
		c.Image = d.images[c.ID]
		out = append(out, c)
	}
	return out, nil
}

func (d *startDocker) pulled() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.pulls)
}

// startFixture is a Compose app deployed once, ready for a handoff start of that release.
type startFixture struct {
	t      *testing.T
	ctrl   *Controller
	runner *fakeCompose
	docker *startDocker
	m      manifest.Manifest
}

func newStartFixture(t *testing.T, stateful bool, containers ...engine.ComposeContainer) *startFixture {
	t.Helper()
	runner := &fakeCompose{config: startConfig, hashes: startHashes, ps: []string{psRunning}}
	docker := newStartDocker()
	c, _ := composeController(t, runner, docker.composeDocker)
	c.Engine = soleNode(docker)
	c.Hosts = hostOf(docker)
	f := &startFixture{t: t, ctrl: c, runner: runner, docker: docker, m: composeApp(stateful)}
	if op := f.run(composeReq("deploy", composeFileOne, f.m)); op != "" {
		t.Fatalf("deploy: %s", op)
	}
	docker.containers = containers
	runner.mu.Lock()
	runner.runs = nil
	runner.mu.Unlock()
	return f
}

// run admits req and returns its failure text, or "" when it succeeded. The operation runs in fake time, so the app's
// 30 s deploy timeout never races the real clock of a loaded runner (review S4-F11). The fixture is built outside the
// bubble, as the pull fixture is.
func (f *startFixture) run(req Request) string {
	f.t.Helper()
	var failed string
	synctest.Test(f.t, func(t *testing.T) {
		op, _, err := f.ctrl.Admit(t.Context(), Actor{ID: "admin", Admin: true}, req)
		if err != nil {
			t.Fatal(err)
		}
		// A failure-only watchdog, in fake time and far past the deploy timeout.
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		if err := f.ctrl.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := f.ctrl.Store.Operation(ctx, op.ID)
		if err != nil || got.State == "running" {
			t.Fatalf("operation %+v %v, want it ended", got, err)
		}
		if got.State != "succeeded" {
			failed = got.State + ": " + got.Err
		}
	})
	if f.t.Failed() {
		f.t.FailNow()
	}
	return failed
}

// start runs a handoff start of the applied release with pins.
func (f *startFixture) start(id string, pins map[string]string) string {
	f.t.Helper()
	rel, err := f.ctrl.Store.Applied(context.Background(), "db")
	if err != nil {
		f.t.Fatal(err)
	}
	return f.run(Request{DeployRequest: api.DeployRequest{RequestID: id, App: "db", Kind: "rollback", Manifest: f.m, TargetRelease: rel.ID}}.forHandoff(pins))
}

// composeRuns returns the recorded Compose runs whose first argument is cmd.
func (f *startFixture) composeRuns(cmd string) []engine.ComposeRun {
	f.runner.mu.Lock()
	defer f.runner.mu.Unlock()
	var out []engine.ComposeRun
	for _, r := range f.runner.runs {
		if r.Args()[0] == cmd {
			out = append(out, r)
		}
	}
	return out
}

func (f *startFixture) upArgs() []string {
	f.t.Helper()
	ups := f.composeRuns("up")
	if len(ups) != 1 {
		f.t.Fatalf("%d up runs, want one", len(ups))
	}
	return ups[0].Args()
}

// pinsYAML is the override a handoff start writes for pins.
func pinsYAML(pins map[string]string) string {
	var b strings.Builder
	b.WriteString("services:\n")
	for _, name := range sortedKeys(pins) {
		b.WriteString("  \"" + name + "\":\n    image: \"" + pins[name] + "\"\n")
	}
	return b.String()
}

// A handoff start passes the pins file to both config reads, to config --hash and to up. The file sets each pinned
// service's image to its pin and nothing else. An ordinary rollback passes no file (plan-39 C39-10).
func TestHandoffRollbackUsesPinsOverride(t *testing.T) {
	f := newStartFixture(t, false)
	f.docker.local = map[string]bool{dbPin: true, workerPin: true}
	if failed := f.start("start", startPins); failed != "" {
		t.Fatalf("handoff start %s", failed)
	}
	want := pinsYAML(startPins)
	configs := f.composeRuns("config")
	if len(configs) < 2 {
		t.Fatalf("%d config runs, want the configuration and its hashes", len(configs))
	}
	for _, r := range append(configs, f.composeRuns("up")...) {
		if len(r.Files) == 0 || baseName(r.Files[0]) != "pins.yaml" {
			t.Fatalf("compose %v ran with files %v, want the pins file first", r.Args(), r.Files)
		}
	}
	f.runner.mu.Lock()
	got := f.runner.pinsFile
	f.runner.mu.Unlock()
	if got != want {
		t.Fatalf("pins file\n%s\nwant\n%s", got, want)
	}

	f.runner.mu.Lock()
	f.runner.runs = nil
	f.runner.mu.Unlock()
	if failed := f.run(Request{DeployRequest: api.DeployRequest{RequestID: "back", App: "db", Kind: "rollback", Manifest: f.m}}); failed != "" {
		t.Fatalf("ordinary rollback %s", failed)
	}
	for _, cmd := range []string{"config", "up"} {
		for _, r := range f.composeRuns(cmd) {
			if len(r.Files) != 0 {
				t.Fatalf("ordinary rollback ran compose %v with files %v", r.Args(), r.Files)
			}
		}
	}
	if args := f.upArgs(); !slices.Equal(args, []string{"up", "-d", "--remove-orphans"}) {
		t.Fatalf("ordinary rollback up %v", args)
	}
}

// baseName is the base name of a path, as the fake records it.
func baseName(p string) string {
	return p[strings.LastIndexAny(p, `/\`)+1:]
}

// A handoff start's up names exactly the services that had a container at park, sorted and after --, with --no-deps,
// --pull never, --remove-orphans=false and --no-recreate, stateful or not (review S4-F3). Each named service's pin is made present before up, and
// only an absent one is pulled. migrate, which had no container, is not named and gets no container (plan-39 R6-1).
func TestHandoffUpNamesParkedServices(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stateful bool
		want     []string
	}{
		{"ordinary", false, []string{"up", "-d", "--no-deps", "--pull", "never", "--remove-orphans=false", "--no-recreate", "--", "database", "worker"}},
		{"guarded", true, []string{"up", "-d", "--no-deps", "--pull", "never", "--remove-orphans=false", "--no-recreate", "--", "database", "worker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStartFixture(t, tc.stateful)
			f.docker.local = map[string]bool{dbPin: true}
			var pulledAtUp []string
			f.runner.onUp = func(context.Context) { pulledAtUp = f.docker.pulled() }
			if failed := f.start("start", startPins); failed != "" {
				t.Fatalf("handoff start %s", failed)
			}
			if args := f.upArgs(); !slices.Equal(args, tc.want) {
				t.Fatalf("up %v, want %v", args, tc.want)
			}
			if !slices.Equal(pulledAtUp, []string{workerPin}) {
				t.Fatalf("pulled before up %v, want only the absent worker pin", pulledAtUp)
			}
		})
	}
}

// A restore on the source needs no registry: the pinned digests are local, so nothing is pulled though database sets
// pull_policy: always and the registry refuses every request (plan-39 a F1, R6-1).
func TestSourceRestoreNeedsNoRegistry(t *testing.T) {
	stopped := engine.ComposeContainer{ID: "database", Service: "database", State: "exited", ConfigHash: "hash-0000000000000001", ImageLabel: "image"}
	f := newStartFixture(t, false, stopped)
	f.docker.local = map[string]bool{dbPin: true, workerPin: true}
	f.docker.registryDown = true
	if failed := f.start("restore", startPins); failed != "" {
		t.Fatalf("restore %s", failed)
	}
	if got := f.docker.pulled(); len(got) != 0 {
		t.Fatalf("pulled %v, want nothing", got)
	}
	if args := f.upArgs(); !slices.Contains(args, "--pull") || args[slices.Index(args, "--pull")+1] != "never" {
		t.Fatalf("up %v, want --pull never", args)
	}
}

// A stateless app's restore keeps a container that survived park, though its local tag now names another image: Compose's
// own policy would recreate it on that image, off its pin, and only --no-recreate stops it. The fake up does what Compose
// does without that flag, so the container's ID and image show whether it survived (review S4-F3).
func TestRestoreKeepsAContainerWhoseTagMoved(t *testing.T) {
	kept := engine.ComposeContainer{ID: "database", Service: "database", State: "exited", ConfigHash: "hash-0000000000000001", ImageLabel: "image"}
	f := newStartFixture(t, false, kept)
	f.docker.local = map[string]bool{dbPin: true, workerPin: true}
	var after []engine.ComposeContainer
	f.runner.onUp = func(context.Context) {
		// Runs inside the fake's Run, which holds its lock: upArgs is this up's.
		if !slices.Contains(f.runner.upArgs, "--no-recreate") {
			f.docker.containers = []engine.ComposeContainer{{ID: "database-recreated", Service: "database", State: "running", ConfigHash: kept.ConfigHash, ImageLabel: "moved"}}
		}
		after = slices.Clone(f.docker.containers)
	}
	if failed := f.start("restore", startPins); failed != "" {
		t.Fatalf("restore %s", failed)
	}
	if len(after) != 1 || after[0].ID != kept.ID || after[0].ImageLabel != kept.ImageLabel {
		t.Fatalf("containers after up %+v, want %s kept on its image", after, kept.ID)
	}
}

// A stateful app's handoff start judges every container against its recorded pin, not against the image its configured
// tag names now: a newer image was pulled under the tag between park and start without a redeploy (council-b F3,
// orchestrator decision on the known gap of R5-1). In the partial park, park removed the worker and was interrupted while
// the database container survived: the plan keeps the database, whose container runs its pin, and up recreates only the
// worker from the override. The guard after up then judges the kept database and the new worker against their pins too,
// so a worker that up made off its pin fails the start.
func TestStatefulStartJudgesKeptContainersAgainstTheirPins(t *testing.T) {
	db := engine.ComposeContainer{ID: "database", Service: "database", State: "exited", ConfigHash: "hash-0000000000000001", ImageLabel: "pinned"}
	worker := engine.ComposeContainer{ID: "worker-1", Service: "worker", State: "exited", ConfigHash: "hash-0000000000000002", ImageLabel: "pinned"}
	movedTag := func(f *startFixture) {
		f.docker.local = map[string]bool{dbPin: true, workerPin: true}
		f.docker.imageContent = func(ref string) (engine.ImageContent, error) {
			if strings.Contains(ref, "@sha256:") {
				return engine.ImageContent{ID: "pinned"}, nil
			}
			return engine.ImageContent{ID: "moved"}, nil
		}
	}
	// upMakes has up create the worker with the image label given, as Compose does for a service without a container.
	upMakes := func(f *startFixture, image string) {
		f.runner.onUp = func(context.Context) {
			made := worker
			made.ID, made.State, made.ImageLabel = "worker-2", "running", image
			f.docker.containers = append(f.docker.containers, made)
		}
	}
	t.Run("partial park", func(t *testing.T) {
		f := newStartFixture(t, true, db)
		movedTag(f)
		upMakes(f, "pinned")
		if failed := f.start("restore", startPins); failed != "" {
			t.Fatalf("restore %s", failed)
		}
		if ups := f.composeRuns("up"); len(ups) != 1 || f.runner.pinsFile != pinsYAML(map[string]string{"worker": workerPin}) {
			t.Fatalf("%d up runs with pins %q, want one that recreates the worker only", len(ups), f.runner.pinsFile)
		}
	})
	t.Run("a worker up made off its pin", func(t *testing.T) {
		f := newStartFixture(t, true, db)
		movedTag(f)
		upMakes(f, "moved")
		if failed := f.start("restore", startPins); failed != "failed: "+string(errComposeGuard) {
			t.Fatalf("restore %q, want the guard after up to fail it", failed)
		}
	})
	t.Run("every container kept", func(t *testing.T) {
		f := newStartFixture(t, true, db, worker)
		movedTag(f)
		if failed := f.start("restore", startPins); failed != "" {
			t.Fatalf("restore %s", failed)
		}
	})
}

// The override covers only the named services that have no container now: a service that kept its container keeps the
// hash it was created with, so the plan keeps it and no allow_recreate is needed. A container whose image is already its
// pin was made by an earlier handoff start, so its service stays in the override and keeps its hash too. With every
// container present and none from an override, no file is passed, and up still names the services (plan-39 R5-1, n2).
func TestOverrideCoversOnlyServicesWithoutContainer(t *testing.T) {
	db := engine.ComposeContainer{ID: "database", Service: "database", State: "running", ConfigHash: "hash-0000000000000001", ImageLabel: "image"}
	worker := engine.ComposeContainer{ID: "worker-1", Service: "worker", State: "running", ConfigHash: "hash-0000000000000002", ImageLabel: "image"}
	upFiles := func(f *startFixture) []string {
		ups := f.composeRuns("up")
		if len(ups) != 1 {
			f.t.Fatalf("%d up runs", len(ups))
		}
		return ups[0].Files
	}
	t.Run("worker removed", func(t *testing.T) {
		f := newStartFixture(t, true, db)
		f.docker.local = map[string]bool{dbPin: true, workerPin: true}
		if failed := f.start("start", startPins); failed != "" {
			t.Fatalf("handoff start %s", failed)
		}
		if f.runner.pinsFile != pinsYAML(map[string]string{"worker": workerPin}) {
			t.Fatalf("pins file %q, want worker only", f.runner.pinsFile)
		}
	})
	t.Run("every container present", func(t *testing.T) {
		f := newStartFixture(t, true, db, worker)
		f.docker.local = map[string]bool{dbPin: true, workerPin: true}
		if failed := f.start("start", startPins); failed != "" {
			t.Fatalf("handoff start %s", failed)
		}
		if files := upFiles(f); len(files) != 0 {
			t.Fatalf("up files %v, want none", files)
		}
		if args := f.upArgs(); !slices.Equal(args[len(args)-2:], []string{"database", "worker"}) || !slices.Contains(args, "--no-deps") {
			t.Fatalf("up %v, want the services named with --no-deps", args)
		}
	})
	t.Run("a container an earlier override made", func(t *testing.T) {
		f := newStartFixture(t, true, db, worker)
		f.docker.local = map[string]bool{dbPin: true, workerPin: true}
		f.docker.images["worker-1"] = workerPin
		if failed := f.start("start", startPins); failed != "" {
			t.Fatalf("handoff start %s", failed)
		}
		if f.runner.pinsFile != pinsYAML(map[string]string{"worker": workerPin}) {
			t.Fatalf("pins file %q, want worker, whose container runs its pin", f.runner.pinsFile)
		}
	})
}

// A handoff start of an app that had no container at park never calls up: a bare up would start every service
// (amendment A6-2).
func TestHandoffRunWithNoServicesSkipsUp(t *testing.T) {
	f := newStartFixture(t, false)
	if failed := f.start("start", map[string]string{}); failed != "" {
		t.Fatalf("handoff start %s", failed)
	}
	if ups := f.composeRuns("up"); len(ups) != 0 {
		t.Fatalf("up runs %v, want none", ups)
	}
	if got := f.docker.pulled(); len(got) != 0 {
		t.Fatalf("pulled %v", got)
	}
}

// A handoff start plans only the services it names: a container of a service the file no longer defines, or extra
// containers of a service it does not name, are not its to remove, so a stateful app's guard does not refuse them. An
// ordinary rollback of the same project is refused (plan-39 R6-1).
func TestHandoffPlanCoversOnlyNamedServices(t *testing.T) {
	db := engine.ComposeContainer{ID: "database", Service: "database", State: "running", ConfigHash: "hash-0000000000000001", ImageLabel: "image"}
	worker := engine.ComposeContainer{ID: "worker-1", Service: "worker", State: "running", ConfigHash: "hash-0000000000000002", ImageLabel: "image"}
	for _, tc := range []struct {
		name  string
		extra []engine.ComposeContainer
		want  string
	}{
		{"an orphan", []engine.ComposeContainer{{ID: "old-1", Service: "old", State: "exited", ImageLabel: "image"}},
			"failed: stateful app db would remove old; deploy with --allow-recreate and an admin token"},
		{"an unnamed service scaled up by hand", []engine.ComposeContainer{
			{ID: "migrate-1", Service: "migrate", State: "exited", ConfigHash: "hash-0000000000000003", ImageLabel: "image"},
			{ID: "migrate-2", Service: "migrate", State: "exited", ConfigHash: "hash-0000000000000003", ImageLabel: "image"}},
			"failed: stateful app db would scale migrate down from 2 to 1 containers; deploy with --allow-recreate and an admin token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStartFixture(t, true, append([]engine.ComposeContainer{db, worker}, tc.extra...)...)
			f.docker.local = map[string]bool{dbPin: true, workerPin: true}
			if failed := f.start("start", startPins); failed != "" {
				t.Fatalf("handoff start %s", failed)
			}
			if failed := f.run(Request{DeployRequest: api.DeployRequest{RequestID: "back", App: "db", Kind: "rollback", Manifest: f.m, TargetRelease: 1}}); failed != tc.want {
				t.Fatalf("ordinary rollback %q, want %q", failed, tc.want)
			}
		})
	}
}

// A handoff start waits only for the services it names: an orphan park left, which exited with an error long ago, is not
// its to judge. Compose's ps lists the whole project, so the wait sets the orphan aside before it reads any container
// (review S4-F5).
func TestHandoffWaitJudgesOnlyNamedServices(t *testing.T) {
	const psOrphanFailed = `{"ID":"old-1","Service":"old","State":"exited","ExitCode":1}`
	f := newStartFixture(t, false)
	f.docker.local = map[string]bool{dbPin: true, workerPin: true}
	f.runner.mu.Lock()
	f.runner.ps = []string{psRunning + "\n" + psWorker + "\n" + psOrphanFailed}
	f.runner.mu.Unlock()
	if failed := f.start("start", startPins); failed != "" {
		t.Fatalf("handoff start %s, want the failed orphan ignored", failed)
	}
}

// The handoff fields are the start route's, set after its checks: they are not public and not in the request hash, so a
// resent start is the same request (AGENTS.md: a new Request field needs a visibility decision).
func TestHandoffFieldsStayOutOfTheRequest(t *testing.T) {
	req := Request{DeployRequest: api.DeployRequest{RequestID: "start", App: "db", Kind: "rollback", TargetRelease: 7}}
	started := req.forHandoff(startPins)
	if !slices.Equal(started.handoffServices, []string{"database", "worker"}) || started.handoffPins["worker"] != workerPin {
		t.Fatalf("forHandoff set %v %v", started.handoffServices, started.handoffPins)
	}
	if none := req.forHandoff(nil); none.handoffServices == nil || len(none.handoffServices) != 0 {
		t.Fatalf("a start with no pins has services %#v, want a non-nil empty list", none.handoffServices)
	}
	plain, err := requestSum(req)
	if err != nil {
		t.Fatal(err)
	}
	if sum, err := requestSum(started); err != nil || sum != plain {
		t.Fatalf("the request hash changed with the handoff fields: %v", err)
	}
	a, err1 := req.publicRequest()
	b, err2 := started.publicRequest()
	if err1 != nil || err2 != nil || string(a) != string(b) {
		t.Fatalf("public request %s, with the handoff fields %s", a, b)
	}
}
