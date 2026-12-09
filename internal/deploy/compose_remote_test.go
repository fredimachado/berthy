package deploy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/nodeproto"
	"kedgr/internal/state"
)

// composeCalls records the Compose commands each server ran, as "SERVER COMMAND".
type composeCalls struct {
	mu   sync.Mutex
	runs []string
	dirs map[string][]string // the run's Dir by command, for each server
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
	return r.inner.Run(ctx, run)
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
