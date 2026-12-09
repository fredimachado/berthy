package deploy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/nodeproto"
	"kedgr/internal/state"
)

// composeCalls records the Compose commands each server ran, as "SERVER COMMAND".
type composeCalls struct {
	mu   sync.Mutex
	runs []string
	// reads are the Docker reads of readsHost, and failing the reads and Compose commands it answers with no answer.
	// faults counts down the calls of the same kind that get no answer before the server answers again.
	reads   []string
	failing map[string]bool
	faults  map[string]int
	dirs    map[string][]string // the run's Dir by command, for each server
	// deployed holds each server that keeps the project's directory, as a kedgr node does: from an up until a down
	// --volumes or a forget down that succeeds.
	deployed map[string]bool
}

// fail reports whether call, "SERVER METHOD" or "SERVER COMMAND", gets no answer, and counts it. c.mu is held.
func (c *composeCalls) fail(call string) bool {
	if c.failing[call] {
		return true
	}
	if c.faults[call] > 0 {
		c.faults[call]--
		return true
	}
	return false
}

func (c *composeCalls) taken() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.runs)
}

// on is a runner that records each command as server's, then runs it with inner.
func (c *composeCalls) on(server string, inner ComposeRunner) ComposeRunner {
	return recordingRunner{calls: c, server: server, inner: inner}
}

type recordingRunner struct {
	calls  *composeCalls
	server string
	inner  ComposeRunner
}

func (r recordingRunner) Run(ctx context.Context, run engine.ComposeRun) ([]byte, []byte, error) {
	if _, ok := run.Command.(engine.ComposeInstall); ok {
		// The node makes the files the project's directory and runs nothing.
		r.calls.mu.Lock()
		defer r.calls.mu.Unlock()
		r.calls.runs = append(r.calls.runs, r.server+" install")
		if r.calls.deployed == nil {
			r.calls.deployed = map[string]bool{}
		}
		r.calls.deployed[r.server] = true
		return nil, nil, nil
	}
	switch run.Command.(type) {
	case engine.ComposeRestart, engine.ComposePS:
		// As a node answers a project it holds no directory for.
		r.calls.mu.Lock()
		deployed := r.calls.deployed[r.server]
		r.calls.mu.Unlock()
		if !deployed {
			return nil, []byte(nodeproto.ComposeNotDeployed), &engine.ComposeExitError{Code: 1}
		}
	}
	command := run.Args()[0]
	if command == "config" && slices.Contains(run.Args(), "--hash") {
		command = "hash"
	}
	if up, ok := run.Command.(engine.ComposeUp); ok && up.Mode == engine.UpReplace {
		command = "up replace"
	}
	r.calls.mu.Lock()
	r.calls.runs = append(r.calls.runs, r.server+" "+command)
	if r.calls.dirs == nil {
		r.calls.dirs = map[string][]string{}
	}
	r.calls.dirs[r.server+" "+command] = append(r.calls.dirs[r.server+" "+command], run.Dir)
	r.calls.mu.Unlock()
	stdout, stderr, err := r.inner.Run(ctx, run)
	if err == nil {
		r.calls.mu.Lock()
		defer r.calls.mu.Unlock()
		if r.calls.deployed == nil {
			r.calls.deployed = map[string]bool{}
		}
		switch c := run.Command.(type) {
		case engine.ComposeUp:
			r.calls.deployed[r.server] = true
		case engine.ComposeDown:
			if c.Volumes || c.Forget {
				delete(r.calls.deployed, r.server)
			}
		}
	}
	return stdout, stderr, err
}

// failingRunner fails every command: the agent's own Compose, which an app placed on b must never reach.
type failingRunner struct{}

func (failingRunner) Run(context.Context, engine.ComposeRun) ([]byte, []byte, error) {
	return nil, nil, errors.New("the agent's Compose ran")
}

// remoteComposeController is servers a, the agent's, and b, where app db is placed; runner answers b's Compose
// commands, and the agent's own Compose fails. Every command each server runs is recorded.
func remoteComposeController(t *testing.T, runner *fakeCompose) (*Controller, *composeCalls, manifest.Manifest) {
	t.Helper()
	c, reads, hs := networkController(t, runner.config, runner.hashes)
	calls := &composeCalls{}
	c.Compose = calls.on("a", failingRunner{})
	docker := hs.by["b"].(networkHost).composeDocker
	hs.by["b"] = networkHost{docker, "b", reads, calls.on("b", runner)}
	m := composeApp(false)
	app := m.Apps["db"]
	app.Placement = onServer("b")
	m.Apps["db"] = app
	m.Servers = map[string]manifest.Server{"a": {SSH: "ops@a"}, "b": {SSH: "ops@b"}}
	return c, calls, m
}

// A Compose app placed on b plans and deploys on b: config, hash, up and the ps of the wait all run through b's Host,
// and the agent's own Compose runs nothing (4d).
func TestComposeUpRunsOnTheAppsServer(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, calls, m := remoteComposeController(t, runner)
	got := admitAndDrain(t, c, composeReq("up-on-b", composeFileOne, m))
	if got.State != "succeeded" {
		t.Fatalf("deploy: %s %q", got.State, got.Err)
	}
	runs := calls.taken()
	for _, want := range []string{"b config", "b hash", "b up replace", "b ps"} {
		if !slices.Contains(runs, want) {
			t.Errorf("Compose runs %q, want %q among them", runs, want)
		}
	}
	for _, r := range runs {
		if !strings.HasPrefix(r, "b ") {
			t.Errorf("Compose ran %q, not on b", r)
		}
	}
	// up runs from the project's directory on the agent, whose files the remote Host ships to b's node.
	if dirs := calls.dirs["b up replace"]; len(dirs) != 1 || dirs[0] != c.composeDir(m.ComposeProject(c.Environment, "db")) {
		t.Errorf("up ran from %q, want the project's directory", dirs)
	}
}

// The plan of a Compose app placed on b runs config and hash on b, where an absolute env_file only b holds resolves; the
// agent's own Compose, which cannot read it, runs nothing (4d, S35-10).
func TestComposeConfigRunsOnTheAppsServer(t *testing.T) {
	config := `{"services":{"database":{"image":"alpine:3.20","env_file":[{"path":"/etc/app/runtime.env","required":true}]}}}`
	runner := &fakeCompose{config: config, hashes: hashOne}
	c, calls, m := remoteComposeController(t, runner)
	if _, err := c.Plan(context.Background(), Actor{ID: "admin", Admin: true}, composeReq("plan-on-b", composeFileOne, m)); err != nil {
		t.Fatalf("plan: %v", err)
	}
	if runs := calls.taken(); !slices.Equal(runs, []string{"b config", "b hash"}) {
		t.Errorf("Compose runs %q, want config and hash on b", runs)
	}
}

// On b, config runs in the node's stage directory and up in the project's directory there, so a relative bind device
// (device: ./x) that Compose printed inside the stage directory is compared as the same place in ComposeDir, where the
// existing volume's device points; a relative file secret resolves on b too, in the directory up runs in (4d, S35-9).
func TestRemoteComposeRelativeDeviceAndFileSecret(t *testing.T) {
	project := "shop-test-db"
	device := "x"
	runner := &fakeCompose{hashes: hashOne}
	runner.configIn = func(string) string {
		// b's node resolves ./x and ./s.txt against its own stage directory, whatever directory the agent staged in.
		dev, _ := json.Marshal(nodeproto.ComposeStageDir(project) + "/" + device) //nolint:errcheck // A string always marshals.
		secret, _ := json.Marshal(nodeproto.ComposeStageDir(project) + "/s.txt")  //nolint:errcheck // A string always marshals.
		return `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","source":"data","target":"/data"}],"secrets":[{"source":"s"}]}},` +
			`"secrets":{"s":{"name":"s","file":` + string(secret) + `}},` +
			`"volumes":{"data":{"name":"shop-test-db_data","driver":"local","driver_opts":{"type":"none","o":"bind","device":` + string(dev) + `}}}}`
	}
	c, calls, m := remoteComposeController(t, runner)
	if m.ComposeProject(c.Environment, "db") != project {
		t.Fatalf("project %s", m.ComposeProject(c.Environment, "db"))
	}
	docker := c.Hosts.(networkHosts).by["b"].(networkHost).composeDocker
	docker.volumeInfo = map[string]engine.VolumeInfo{"shop-test-db_data": {Driver: "local",
		Options: map[string]string{"type": "none", "o": "bind", "device": nodeproto.ComposeDir(project) + "/x"}, Labels: composeOwned(nil)}}
	admin := Actor{ID: "admin", Admin: true}
	plan, err := c.Plan(context.Background(), admin, composeReq("same", composeFileOne, m))
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Compose.Blockers) != 0 {
		t.Fatalf("unchanged relative device on b: blockers %q", plan.Compose.Blockers)
	}
	op, _, err := admit(t, c, context.Background(), admin, composeReq("deploy", composeFileOne, m))
	if err != nil {
		t.Fatal(err)
	}
	if got := waitOperation(t, c, op.ID); got.State != "succeeded" {
		t.Fatalf("deploy: %s %q", got.State, got.Err)
	}
	if !slices.Contains(calls.taken(), "b up replace") {
		t.Errorf("Compose runs %q, want up on b", calls.taken())
	}
	runner.mu.Lock()
	device = "y"
	runner.mu.Unlock()
	if plan, err = c.Plan(context.Background(), admin, composeReq("moved", composeFileOne, m)); err != nil {
		t.Fatal(err)
	}
	if len(plan.Compose.Blockers) != 1 || plan.Compose.Blockers[0] != composeVolumeBlocker("data") {
		t.Fatalf("changed relative device on b: blockers %q", plan.Compose.Blockers)
	}
}

// A failed Compose up on b reports fixed text: the operation's error and events, and the diagnostic, never hold the .env
// values or the registry auth that crossed to b's node (R-S2), even when the server's answer echoes them.
func TestRemoteComposeFailureHoldsNoSecret(t *testing.T) {
	const envSecret, password = "env-secret-0123456789", "registry-password-0123456789"
	auth := base64.StdEncoding.EncodeToString([]byte("robot:" + password))
	runner := &fakeCompose{config: configOne, hashes: hashOne, upErr: fmt.Errorf("node said DB_PASSWORD=%s auth %s", envSecret, auth),
		upStderr: "DB_PASSWORD=" + envSecret + "\n" + `{"auths":{"registry.example":{"auth":"` + auth + `"}}}` + "\npassword " + password + "\n"}
	c, _, m := remoteComposeController(t, runner)
	c.Store = openDurableStore(t)
	ctx := context.Background()
	for name, value := range map[string]string{"DB_PASSWORD": envSecret, "REGISTRY_TOKEN": password} {
		info := state.SecretInfo{Name: name}
		if name == "REGISTRY_TOKEN" {
			info.Registry = "registry.example"
		}
		if err := c.Store.PutSecret(ctx, state.Actor{ID: "admin"}, info, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	app := m.Apps["db"]
	app.Env = manifest.Env{Secret: []manifest.SecretVar{{Var: "DB_PASSWORD", Secret: "DB_PASSWORD"}}}
	m.Apps["db"] = app
	m.Registries = map[string]manifest.Registry{"registry.example": {Username: "robot", PasswordSecret: "REGISTRY_TOKEN"}}
	got := admitAndDrain(t, c, composeReq("up-fails-on-b", composeFileOne, m))
	if got.State != "failed" || got.Err != "compose up failed" {
		t.Fatalf("deploy: %s %q", got.State, got.Err)
	}
	if !runner.upAuthSeen {
		t.Fatal("up on b had no registry auth, so the test checks nothing")
	}
	events, err := c.Store.EventsAfter(ctx, got.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	public := []string{got.Err, got.Reason}
	for _, e := range events {
		public = append(public, string(e.Data))
	}
	public = append(public, readComposeDiagnostic(t, c.Store, got.ID).Logs)
	for _, text := range public {
		for _, secret := range []string{envSecret, password, auth} {
			if strings.Contains(text, secret) {
				t.Errorf("public text %q holds a secret", text)
			}
		}
	}
}

// The stored diagnostic of a failed up on b holds none of what the agent shipped there and none of what only b holds
// (4d review F1). A secret with a single quote and a dollar sign is written to .env double-quoted with the dollar sign
// escaped, and that spelling is redacted as well as the raw value. A configuration that reads a file the agent did not
// ship, here a file secret only b holds, gets the fixed "logs unavailable" diagnostic, for its stderr may echo bytes the
// agent cannot know.
func TestRemoteComposeUpDiagnosticAccountsForEveryByte(t *testing.T) {
	const quoted = `it's-$ecret-0123456789`
	const escaped = `it's-\$ecret-0123456789`
	const bOnly = "b-only-token-0123456789"
	for _, tc := range []struct {
		name    string
		config  string
		stderr  string
		secrets []string
		error   string
	}{
		{name: "a .env value as .env spells it", config: configOne, stderr: `DB_PASSWORD="` + escaped + `"` + "\n" + "raw " + quoted + "\n",
			secrets: []string{quoted, escaped}},
		{name: "a shipped file's bytes", config: configOne, stderr: "read " + composeFileOne, secrets: []string{composeFileOne}},
		{name: "a file secret only b holds", stderr: "secret file holds " + bOnly + "\n", secrets: []string{bOnly}, error: "logs unavailable",
			config: `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"volume","source":"data","target":"/data"}],"secrets":[{"source":"s"}]}},` +
				`"secrets":{"s":{"name":"s","file":"/etc/b-only/token"}},"volumes":{"data":{"name":"shop-test-db_data"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeCompose{config: tc.config, hashes: hashOne, upErr: errors.New("up failed"), upStderr: tc.stderr}
			c, _, m := remoteComposeController(t, runner)
			c.Store = openDurableStore(t)
			ctx := context.Background()
			if err := c.Store.PutSecret(ctx, state.Actor{ID: "admin"}, state.SecretInfo{Name: "DB_PASSWORD"}, []byte(quoted)); err != nil {
				t.Fatal(err)
			}
			app := m.Apps["db"]
			app.Env = manifest.Env{Secret: []manifest.SecretVar{{Var: "DB_PASSWORD", Secret: "DB_PASSWORD"}}}
			m.Apps["db"] = app
			// An admin deploys: only an admin may read a host file through a secret.
			op, _, err := admit(t, c, ctx, Actor{ID: "admin", Admin: true}, composeReq("up-fails-on-b", composeFileOne, m))
			if err != nil {
				t.Fatal(err)
			}
			got := waitOperation(t, c, op.ID)
			if got.State != "failed" || got.Err != "compose up failed" {
				t.Fatalf("deploy: %s %q", got.State, got.Err)
			}
			d := readComposeDiagnostic(t, c.Store, got.ID)
			for _, secret := range tc.secrets {
				if strings.Contains(d.Logs, secret) {
					t.Errorf("the diagnostic %q holds %q", d.Logs, secret)
				}
			}
			if d.Error != tc.error || tc.error == "" && d.Logs == "" {
				t.Errorf("diagnostic error %q logs %q, want error %q", d.Error, d.Logs, tc.error)
			}
		})
	}
}

// An app placed anywhere, or on the agent's own server by name, runs its Compose commands through composeOn's
// RunCompose with the controller's Compose, the configured one, in the agent's directories (4d).
func TestComposeOnTheAgentsServerRunsTheControllersCompose(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, _ := composeController(t, runner, newComposeDocker())
	calls := &composeCalls{}
	c.Compose = calls.on("agent", runner)
	anywhere := composeApp(false)
	named := composeApp(false)
	app := named.Apps["db"]
	app.Placement = onServer("test")
	named.Apps["db"] = app
	named.Servers = map[string]manifest.Server{"test": {SSH: "ops@test"}}
	for _, m := range []manifest.Manifest{anywhere, named} {
		site, err := c.composeOn(context.Background(), m, "db")
		if err != nil {
			t.Fatal(err)
		}
		if site.dir != c.composeDir(m.ComposeProject(c.Environment, "db")) || site.stage != "" {
			t.Errorf("site %+v, want the agent's directories", site)
		}
		if _, _, err := site.RunCompose(context.Background(), engine.ComposeRun{Project: "shop-test-db", Dir: t.TempDir(), Command: engine.ComposeConfig{}}); err != nil {
			t.Fatal(err)
		}
	}
	if runs := calls.taken(); !slices.Equal(runs, []string{"agent config", "agent config"}) {
		t.Errorf("Compose runs %q, want both through the controller's Compose", runs)
	}
}

// readsHost is a server's Host that records each Docker read of a Compose project as "SERVER METHOD", and answers a read
// or a ps that failing names with an error that got no answer from the server.
type readsHost struct {
	networkHost
	calls *composeCalls
}

func (h readsHost) read(method string) error {
	h.calls.mu.Lock()
	defer h.calls.mu.Unlock()
	h.calls.reads = append(h.calls.reads, h.server+" "+method)
	if h.calls.fail(h.server + " " + method) {
		return fmt.Errorf("no answer: %w", engine.ErrTransport)
	}
	return nil
}

func (h readsHost) ComposeContainers(ctx context.Context, project string) ([]engine.ComposeContainer, error) {
	if err := h.read("ComposeContainers"); err != nil {
		return nil, err
	}
	return h.composeDocker.ComposeContainers(ctx, project)
}

func (h readsHost) InspectVolume(ctx context.Context, name string) (engine.VolumeInfo, error) {
	if err := h.read("InspectVolume"); err != nil {
		return engine.VolumeInfo{}, err
	}
	return h.composeDocker.InspectVolume(ctx, name)
}

func (h readsHost) InspectImageContent(ctx context.Context, ref string) (engine.ImageContent, error) {
	if err := h.read("InspectImageContent"); err != nil {
		return engine.ImageContent{}, err
	}
	return h.composeDocker.InspectImageContent(ctx, ref)
}

func (h readsHost) InspectContainer(ctx context.Context, id string) (engine.ContainerSnapshot, error) {
	if err := h.read("InspectContainer"); err != nil {
		return engine.ContainerSnapshot{}, err
	}
	return h.composeDocker.InspectContainer(ctx, id)
}

// RunCompose runs r on the server, unless the command gets no answer: a ps counts as a read, and any other command that
// fails is still recorded as run, for the server may have run it.
func (h readsHost) RunCompose(ctx context.Context, r engine.ComposeRun) ([]byte, []byte, error) {
	if _, ok := r.Command.(engine.ComposePS); ok {
		if err := h.read("ps"); err != nil {
			return nil, nil, err
		}
		return h.networkHost.RunCompose(ctx, r)
	}
	command := "install"
	if args := r.Args(); len(args) > 0 {
		command = args[0]
	}
	if command == "config" && slices.Contains(r.Args(), "--hash") {
		command = "hash"
	}
	h.calls.mu.Lock()
	lost := h.calls.fail(h.server + " " + command)
	if lost {
		h.calls.runs = append(h.calls.runs, h.server+" "+command)
	}
	h.calls.mu.Unlock()
	if lost {
		return nil, nil, fmt.Errorf("no answer: %w", engine.ErrTransport)
	}
	return h.networkHost.RunCompose(ctx, r)
}

// A stateful Compose app placed on b reads its Docker state on b: the plan's containers, volumes and images, and the
// wait's container inspects, so it compares and waits on what b runs. The agent's Host gets none of these reads. A fault
// on b, at the lookup, in a plan read, or in the wait's ps, refuses or fails the deploy with b's text and reads nothing
// on the agent's Host in its place (4d).
func TestComposeReadsDockerStateOnTheAppsServer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lookup  error  // b's Host lookup fails with it
		failing string // the read on b that gets no answer
		want    string // the deploy's error, or "" for success
		reads   []string
	}{
		{name: "b answers", reads: []string{"b ComposeContainers", "b InspectImageContent", "b InspectVolume", "b ps", "b InspectContainer"}},
		{name: "b cannot be reached", lookup: &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable}, want: "server b is unreachable"},
		{name: "a plan read gets no answer", failing: "b ComposeContainers", want: "server b is unreachable", reads: []string{"b ComposeContainers"}},
		{name: "an image read gets no answer", failing: "b InspectImageContent", want: "server b is unreachable", reads: []string{"b ComposeContainers", "b InspectImageContent"}},
		{name: "the wait's ps gets no answer", failing: "b ps", want: "server b is unreachable", reads: []string{"b ComposeContainers", "b InspectImageContent", "b InspectVolume", "b ps"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeCompose{config: configOne, hashes: hashOne}
			c, calls, m := remoteComposeController(t, runner)
			app := m.Apps["db"]
			app.Stateful = true
			m.Apps["db"] = app
			hs := c.Hosts.(networkHosts)
			calls.failing = map[string]bool{tc.failing: true}
			for _, server := range []string{"a", "b"} {
				h := hs.by[server].(networkHost)
				h.composeDocker = newComposeDocker()
				hs.by[server] = readsHost{h, calls}
			}
			if tc.lookup != nil {
				hs.fault["b"] = tc.lookup
			}
			op, _, err := admit(t, c, context.Background(), Actor{ID: "admin", Admin: true}, composeReq("reads", composeFileOne, m))
			if err != nil {
				t.Fatal(err)
			}
			got := waitOperation(t, c, op.ID)
			if tc.want == "" && got.State != "succeeded" || tc.want != "" && (got.State != "failed" || got.Err != tc.want) {
				t.Fatalf("deploy: %s %q, want %q", got.State, got.Err, tc.want)
			}
			calls.mu.Lock()
			// The plan runs at admission and again before up, so each read is a set member, not a count.
			reads := slices.Compact(slices.Sorted(slices.Values(calls.reads)))
			calls.mu.Unlock()
			if want := slices.Sorted(slices.Values(tc.reads)); !slices.Equal(reads, want) {
				t.Errorf("Docker reads %q, want %q", reads, want)
			}
		})
	}
}

func (h readsHost) ProjectVolumes(ctx context.Context, project string) ([]string, error) {
	if err := h.read("ProjectVolumes"); err != nil {
		return nil, err
	}
	return h.composeDocker.ProjectVolumes(ctx, project)
}

func (h readsHost) ProjectNetworks(context.Context, string) ([]string, error) {
	if err := h.read("ProjectNetworks"); err != nil {
		return nil, err
	}
	return nil, nil
}

// A Compose app placed on b is removed on b: down runs through b's Host, and the project's containers, volumes and
// networks are read on b, never on the agent's Host. When b cannot be reached, at the lookup or when down gets no answer,
// the removal fails with b's text and reports no success: no Compose command runs elsewhere, and the app stays applied
// with its project files, so the removal can be repeated. A removal that succeeds deletes b's copy of the project's
// files, .env included, though it keeps the volumes; a failed one keeps it (4d).
func TestComposeRemoveRunsOnTheAppsServer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lookup  error  // b's Host lookup fails with it during the removal
		failing string // the call on b that gets no answer
		want    string // the removal's error, or "" for success
		runs    []string
	}{
		{name: "b answers", runs: []string{"b config", "b down"}},
		{name: "b cannot be reached", lookup: &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable}, want: "server b is unreachable"},
		{name: "down gets no answer", failing: "b down", want: "server b is unreachable", runs: []string{"b config", "b down"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeCompose{config: configOne, hashes: hashOne}
			c, calls, m := remoteComposeController(t, runner)
			hs := c.Hosts.(networkHosts)
			for _, server := range []string{"a", "b"} {
				h := hs.by[server].(networkHost)
				h.composeDocker = newComposeDocker()
				hs.by[server] = readsHost{h, calls}
			}
			if got := admitAndDrain(t, c, composeReq("deploy", composeFileOne, m)); got.State != "succeeded" {
				t.Fatalf("deploy: %s %q", got.State, got.Err)
			}
			calls.mu.Lock()
			calls.runs, calls.reads = nil, nil
			calls.failing = map[string]bool{tc.failing: true}
			calls.mu.Unlock()
			if tc.lookup != nil {
				hs.fault["b"] = tc.lookup
			}
			op, _, err := admit(t, c, context.Background(), Actor{ID: "admin", Admin: true}, Request{DeployRequest: api.DeployRequest{RequestID: "remove", Kind: "remove", App: "db"}})
			if err != nil {
				t.Fatal(err)
			}
			got := waitOperation(t, c, op.ID)
			if tc.want == "" && got.State != "succeeded" || tc.want != "" && (got.State != "failed" || got.Err != tc.want) {
				t.Fatalf("remove: %s %q, want %q", got.State, got.Err, tc.want)
			}
			if runs := calls.taken(); !slices.Equal(runs, tc.runs) {
				t.Errorf("Compose runs %q, want %q", runs, tc.runs)
			}
			calls.mu.Lock()
			reads := slices.Clone(calls.reads)
			calls.mu.Unlock()
			for _, read := range reads {
				if !strings.HasPrefix(read, "b ") {
					t.Errorf("the removal read %q, not on b", read)
				}
			}
			calls.mu.Lock()
			kept := calls.deployed["b"]
			calls.mu.Unlock()
			if kept != (tc.want != "") {
				t.Errorf("b keeps the project's directory: %t, want %t", kept, tc.want != "")
			}
			if tc.want == "" {
				for _, read := range []string{"b ComposeContainers", "b ProjectVolumes", "b ProjectNetworks"} {
					if !slices.Contains(reads, read) {
						t.Errorf("Docker reads %q, want %q among them", reads, read)
					}
				}
				return
			}
			if _, err := c.Store.Applied(context.Background(), "db"); err != nil {
				t.Errorf("db must stay applied: %v", err)
			}
			if _, err := os.Stat(c.composeDir(m.ComposeProject(c.Environment, "db"))); err != nil {
				t.Errorf("the project's files must stay: %v", err)
			}
		})
	}
}

// behindHost is b's Host when b's node speaks the protocol before the agent's: it answers what that protocol serves, and
// refuses Compose, as engine's Host of such a node does.
type behindHost struct{ readsHost }

func (behindHost) ComposeRefusal() error {
	return &engine.ServerError{Server: "b", Fault: engine.ServerBehind}
}

// A Compose app placed on a server whose node is one protocol behind is refused with that server's fixed text before
// anything changes: the deploy, its dry run, a restart, its dry run and the app's removal run no Compose command and read
// nothing on either server. The text is public (4d).
func TestComposeOnABehindNodeRefusesBeforeAnyChange(t *testing.T) {
	const text = "server b runs an older kedgr node that cannot run Compose; upgrade it with kedgr setup"
	if !PublicMessage(text) {
		t.Fatalf("PublicMessage(%q) = false", text)
	}
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, calls, m := remoteComposeController(t, runner)
	hs := c.Hosts.(networkHosts)
	for _, server := range []string{"a", "b"} {
		h := hs.by[server].(networkHost)
		h.composeDocker = newComposeDocker()
		hs.by[server] = readsHost{h, calls}
	}
	if got := admitAndDrain(t, c, composeReq("deploy", composeFileOne, m)); got.State != "succeeded" {
		t.Fatalf("deploy while b is current: %s %q", got.State, got.Err)
	}
	hs.by["b"] = behindHost{hs.by["b"].(readsHost)}
	calls.mu.Lock()
	calls.runs, calls.reads = nil, nil
	calls.mu.Unlock()
	nothingRan := func(what string) {
		t.Helper()
		calls.mu.Lock()
		defer calls.mu.Unlock()
		if len(calls.runs) != 0 || len(calls.reads) != 0 {
			t.Errorf("%s ran %q and read %q, want nothing", what, calls.runs, calls.reads)
		}
	}
	if _, err := c.Plan(context.Background(), Actor{ID: "admin", Admin: true}, composeReq("plan", composeFileOne, m)); err == nil || err.Error() != text {
		t.Errorf("dry run: %v, want %q", err, text)
	}
	nothingRan("the dry run")
	if got := admitAndDrain(t, c, composeReq("redeploy", composeFileOne, m)); got.State != "failed" || got.Err != text {
		t.Errorf("deploy: %s %q, want %q", got.State, got.Err, text)
	}
	nothingRan("the deploy")
	// A restart's dry run and the restart itself give the same text (4d review F9).
	restart := Request{DeployRequest: api.DeployRequest{RequestID: "restart", Kind: "restart", App: "db"}}
	dry := restart
	dry.DryRun = true
	if _, err := c.Plan(context.Background(), Actor{ID: "admin", Admin: true}, dry); err == nil || err.Error() != text {
		t.Errorf("restart dry run: %v, want %q", err, text)
	}
	nothingRan("the restart's dry run")
	if op, _, err := admit(t, c, context.Background(), Actor{ID: "admin", Admin: true}, restart); err != nil {
		if err.Error() != text {
			t.Errorf("restart refused with %v, want %q", err, text)
		}
	} else if got := waitOperation(t, c, op.ID); got.State != "failed" || got.Err != text {
		t.Errorf("restart: %s %q, want %q", got.State, got.Err, text)
	}
	nothingRan("the restart")
	op, _, err := admit(t, c, context.Background(), Actor{ID: "admin", Admin: true}, Request{DeployRequest: api.DeployRequest{RequestID: "remove", Kind: "remove", App: "db"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := waitOperation(t, c, op.ID); got.State != "failed" || got.Err != text {
		t.Errorf("remove: %s %q, want %q", got.State, got.Err, text)
	}
	nothingRan("the removal")
	if _, err := c.Store.Applied(context.Background(), "db"); err != nil {
		t.Errorf("db must stay applied: %v", err)
	}
}

// shippedValues holds the bytes of every file a remote up shipped, the project's files and its override files alike, and
// accounts for a file the configuration reads only when the node received it: an env_file in any of config's shapes, or
// a secret or config file, inside the stage or project directory and among the shipped names (4d review F1).
func TestShippedValuesAccountsForWhatTheNodeReceived(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"compose.yaml": "services: {}\n", ".env": "A='1'\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pins := filepath.Join(t.TempDir(), "pins.yaml")
	if err := os.WriteFile(pins, []byte("override-content-0123"), 0600); err != nil {
		t.Fatal(err)
	}
	stage, project := nodeproto.ComposeStageDir("shop-test-db"), nodeproto.ComposeDir("shop-test-db")
	site := composeSite{remote: true, server: "b", stage: stage, dir: project}
	for _, tc := range []struct {
		name string
		cfg  string
		ok   bool
	}{
		{"nothing read", `{"services":{"s":{}}}`, true},
		{"the shipped .env as a path", `{"services":{"s":{"env_file":"` + stage + `/.env"}}}`, true},
		{"the shipped .env in a list", `{"services":{"s":{"env_file":["` + project + `/.env"]}}}`, true},
		{"the shipped .env as an object", `{"services":{"s":{"env_file":[{"path":"` + stage + `/.env","required":true}]}}}`, true},
		{"an env_file only the node holds", `{"services":{"s":{"env_file":["/etc/b/env"]}}}`, false},
		{"an env_file of another shape", `{"services":{"s":{"env_file":{"path":"x"}}}}`, false},
		{"a secret file in the stage it did not ship", `{"services":{"s":{}},"secrets":{"x":{"file":"` + stage + `/s.txt"}}}`, false},
		{"a config file only the node holds", `{"services":{"s":{}},"configs":{"x":{"file":"/etc/b/c"}}}`, false},
		{"a shipped secret file", `{"services":{"s":{}},"secrets":{"x":{"file":"` + stage + `/compose.yaml"}}}`, true},
	} {
		var cfg composeConfigFile
		if err := json.Unmarshal([]byte(tc.cfg), &cfg); err != nil {
			t.Fatal(err)
		}
		values, ok := shippedValues(composeShipped{site: site, dir: dir, files: []string{pins}, cfg: cfg})
		if ok != tc.ok {
			t.Errorf("%s: accounted %t, want %t", tc.name, ok, tc.ok)
		}
		if ok && !slices.ContainsFunc(values, func(v []byte) bool { return string(v) == "override-content-0123" }) {
			t.Errorf("%s: values %q lack the override file", tc.name, values)
		}
	}
}

// A relative service bind on b resolves inside the node's Compose root, which the next deploy replaces: an admin's plan
// blocks it as it would on the agent's own server, and the deploy runs no up on b (4d review F5). The bind is judged
// against b's root, not the agent's.
func TestRemoteComposeRelativeServiceBindIsBlocked(t *testing.T) {
	project := "shop-test-db"
	runner := &fakeCompose{hashes: hashOne}
	runner.configIn = func(string) string {
		// b's node resolves ./data against its own stage directory.
		source, _ := json.Marshal(nodeproto.ComposeStageDir(project) + "/data") //nolint:errcheck // A string always marshals.
		return `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"bind","source":` + string(source) + `,"target":"/data"}]}}}`
	}
	c, calls, m := remoteComposeController(t, runner)
	admin := Actor{ID: "admin", Admin: true}
	plan, err := c.Plan(context.Background(), admin, composeReq("bind", composeFileOne, m))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(plan.Compose.Blockers, bindBlocker("database")) {
		t.Fatalf("a relative bind on b: blockers %q, want %q", plan.Compose.Blockers, bindBlocker("database"))
	}
	op, _, err := admit(t, c, context.Background(), admin, composeReq("deploy", composeFileOne, m))
	if err == nil {
		if got := waitOperation(t, c, op.ID); got.State != "failed" {
			t.Fatalf("deploy: %s %q, want failed", got.State, got.Err)
		}
	}
	if slices.Contains(calls.taken(), "b up replace") {
		t.Errorf("Compose runs %q, want no up on b", calls.taken())
	}
}

// On the agent's own server the bind is judged against the agent's Compose root: Compose prints a relative bind there
// as an absolute path under the project's directory, which the next deploy replaces (4d review F5).
func TestComposeBindInsideTheAgentsRootIsBlocked(t *testing.T) {
	runner := &fakeCompose{hashes: hashOne}
	c, _ := composeController(t, runner, newComposeDocker())
	runner.configIn = func(string) string {
		source, _ := json.Marshal(filepath.Join(c.composeDir("shop-test-db"), "data")) //nolint:errcheck // A string always marshals.
		return `{"services":{"database":{"image":"alpine:3.20","volumes":[{"type":"bind","source":` + string(source) + `,"target":"/data"}]}}}`
	}
	plan, err := c.Plan(context.Background(), Actor{ID: "admin", Admin: true}, composeReq("bind", composeFileOne, composeApp(false)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(plan.Compose.Blockers, bindBlocker("database")) {
		t.Fatalf("a bind in the agent's Compose root: blockers %q, want %q", plan.Compose.Blockers, bindBlocker("database"))
	}
}

// An adoption on b installs the adopted project's files on b's node, as the agent installs its own copy, before it
// reports success; it starts and recreates nothing (4d review F7). A restart afterwards finds the project on b. When the
// install gets no answer, the adoption fails with b's text and records no release.
func TestRemoteComposeAdoptionInstallsTheProjectOnTheNode(t *testing.T) {
	for _, tc := range []struct {
		name string
		lost bool
	}{{"b answers", false}, {"the install gets no answer", true}} {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeCompose{config: configOne, hashes: hashOne}
			c, calls, m := remoteComposeController(t, runner)
			hs := c.Hosts.(networkHosts)
			b := hs.by["b"].(networkHost)
			b.composeDocker = newComposeDocker(keptComposeContainer("c1", "database", "hash-0000000000000001"))
			hs.by["b"] = readsHost{b, calls}
			if tc.lost {
				calls.failing = map[string]bool{"b install": true}
			}
			req := composeReq("adopt", composeFileOne, m)
			req.Adopt = true
			admin := Actor{ID: "admin", Admin: true}
			op, _, err := admit(t, c, context.Background(), admin, req)
			if err != nil {
				t.Fatal(err)
			}
			got := waitOperation(t, c, op.ID)
			if runs := calls.taken(); !slices.Contains(runs, "b install") || slices.ContainsFunc(runs, func(r string) bool { return strings.HasPrefix(r, "b up") || !strings.HasPrefix(r, "b ") }) {
				t.Errorf("Compose runs %q, want the install on b and no up", runs)
			}
			if tc.lost {
				if got.State != "failed" || got.Err != "server b is unreachable" {
					t.Fatalf("adoption: %s %q, want b's text", got.State, got.Err)
				}
				if _, err := c.Store.Applied(context.Background(), "db"); err == nil {
					t.Fatal("the failed adoption recorded a release")
				}
				return
			}
			if got.State != "succeeded" {
				t.Fatalf("adoption: %s %q", got.State, got.Err)
			}
			restart, _, err := admit(t, c, context.Background(), admin, Request{DeployRequest: api.DeployRequest{RequestID: "restart", Kind: "restart", App: "db"}})
			if err != nil {
				t.Fatal(err)
			}
			if got := waitOperation(t, c, restart.ID); got.State != "succeeded" {
				t.Fatalf("restart after adoption: %s %q", got.State, got.Err)
			}
		})
	}
}

// The Docker names of a Compose app's volumes, which a backup and a restore resolve, are read with config on the app's
// server, where the project runs, never with the agent's own Compose. When b gives no answer, the lookup fails with b's
// text (4d, S35-11).
func TestComposeVolumeNamesRunOnTheAppsServer(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, calls, m := remoteComposeController(t, runner)
	hs := c.Hosts.(networkHosts)
	for _, server := range []string{"a", "b"} {
		h := hs.by[server].(networkHost)
		h.composeDocker = newComposeDocker()
		hs.by[server] = readsHost{h, calls}
	}
	if got := admitAndDrain(t, c, composeReq("deploy", composeFileOne, m)); got.State != "succeeded" {
		t.Fatalf("deploy: %s %q", got.State, got.Err)
	}
	calls.mu.Lock()
	calls.runs = nil
	calls.mu.Unlock()
	names, err := c.ComposeVolumeNames(context.Background(), m, "db")
	if err != nil || names["data"] != "shop-test-db_data" || len(names) != 1 {
		t.Fatalf("names %v %v, want data as shop-test-db_data", names, err)
	}
	if runs := calls.taken(); !slices.Equal(runs, []string{"b config"}) {
		t.Errorf("Compose runs %q, want config on b", runs)
	}
	calls.mu.Lock()
	calls.faults = map[string]int{"b config": 1}
	calls.mu.Unlock()
	var r Refusal
	if _, err := c.ComposeVolumeNames(context.Background(), m, "db"); !errors.As(err, &r) || string(r) != "server b is unreachable" {
		t.Errorf("b gives no answer: %v, want b's text", err)
	}
}
