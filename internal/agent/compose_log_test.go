package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/deploy"
	"kedgr/internal/engine"
	"kedgr/internal/manifest"
)

// logLimitRunner answers every Compose call with one `compose config` output, or with err.
type logLimitRunner struct {
	config string
	err    error
}

func (r logLimitRunner) Run(context.Context, engine.ComposeRun) ([]byte, []byte, error) {
	if r.err != nil {
		return nil, nil, r.err
	}
	return []byte(r.config), nil, nil
}

// withDaemonConfig makes the doctor read content as the daemon configuration. An empty content leaves the file missing.
// The doctor's daemonConfigPath is restored when the test ends.
func withDaemonConfig(t *testing.T, content string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.json")
	if content != "" {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	saved := daemonConfigPath
	daemonConfigPath = path
	t.Cleanup(func() { daemonConfigPath = saved })
}

// stackConfig is `compose config --format json` of the Compose app "stack": one service that sets no logging and one
// that caps its logs.
const stackConfig = `{"services":{"bare":{"image":"alpine:3.20"},"capped":{"image":"alpine:3.20","logging":{"driver":"json-file","options":{"max-size":"5m"}}}}}`

// stackManifest declares one Compose app, "stack", which runs as the project shop-lab-stack.
func stackManifest() manifest.Manifest {
	return manifest.Manifest{Project: "shop", Network: "overlay", Apps: map[string]manifest.App{"stack": {Kind: "compose", File: "compose.yml"}}}
}

func TestDaemonLogMaxSizeReadsLogOpts(t *testing.T) {
	for _, tc := range []struct{ name, content, want string }{
		{"missing file", "", ""},
		{"max-size set", `{"log-opts":{"max-size":"20m"}}`, "20m"},
		{"other log-opts only", `{"log-opts":{"max-file":"3"}}`, ""},
		{"no log-opts", `{"storage-driver":"overlay2"}`, ""},
		{"not JSON", `{"log-opts":`, ""},
		{"max-size not a string", `{"log-opts":{"max-size":20}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withDaemonConfig(t, tc.content)
			if got := daemonLogMaxSize(); got != tc.want {
				t.Fatalf("max-size %q, want %q", got, tc.want)
			}
		})
	}
}

func TestComposeLogCheckNamesOnlyServicesWithoutALimit(t *testing.T) {
	withDaemonConfig(t, "")
	e, _ := doctorDocker(t, nil)
	d := &deploy.Controller{Environment: "lab", Compose: logLimitRunner{config: stackConfig}, StateDir: t.TempDir(), Engine: e.Cluster(), Hosts: deploy.EngineHosts(e.Hosts())}
	check, ok := composeLogCheck(context.Background(), d, stackManifest())
	if !ok || check.Name != "compose_log_limit" || check.OK || check.Critical {
		t.Fatalf("check %+v, reported %v", check, ok)
	}
	if !strings.Contains(check.Detail, "shop-lab-stack/bare") || strings.Contains(check.Detail, "capped") {
		t.Fatalf("detail %q", check.Detail)
	}
}

func TestComposeLogCheckIsSilentWhenNothingIsUnlimited(t *testing.T) {
	e, _ := doctorDocker(t, nil)
	t.Run("the daemon sets a max-size", func(t *testing.T) {
		withDaemonConfig(t, `{"log-opts":{"max-size":"20m"}}`)
		d := &deploy.Controller{Environment: "lab", Compose: logLimitRunner{config: stackConfig}, StateDir: t.TempDir(), Engine: e.Cluster(), Hosts: deploy.EngineHosts(e.Hosts())}
		if check, ok := composeLogCheck(context.Background(), d, stackManifest()); ok {
			t.Fatalf("warned although the daemon limits every service: %+v", check)
		}
	})
	t.Run("no Compose app", func(t *testing.T) {
		withDaemonConfig(t, "")
		d := &deploy.Controller{Environment: "lab", Compose: logLimitRunner{config: stackConfig}, StateDir: t.TempDir(), Engine: e.Cluster(), Hosts: deploy.EngineHosts(e.Hosts())}
		image := manifest.Manifest{Project: "shop", Network: "overlay", Apps: map[string]manifest.App{"web": {Kind: "image", Image: "example/web"}}}
		if check, ok := composeLogCheck(context.Background(), d, image); ok {
			t.Fatalf("warned without a Compose app: %+v", check)
		}
	})
	t.Run("the configuration cannot be read", func(t *testing.T) {
		withDaemonConfig(t, "")
		d := &deploy.Controller{Compose: logLimitRunner{err: os.ErrNotExist}, StateDir: t.TempDir(), Engine: e.Cluster(), Hosts: deploy.EngineHosts(e.Hosts())}
		if check, ok := composeLogCheck(context.Background(), d, stackManifest()); ok {
			t.Fatalf("reported a project it could not read: %+v", check)
		}
	})
}

// placedStackManifest is stackManifest with servers a and b, and stack placed on b.
func placedStackManifest() manifest.Manifest {
	m := stackManifest()
	b := "b"
	app := m.Apps["stack"]
	app.Placement = &manifest.Placement{Server: &b}
	m.Apps["stack"] = app
	m.Servers = map[string]manifest.Server{"a": {SSH: "ops@a", Address: "10.0.0.5", Agent: true}, "b": {SSH: "ops@b", Address: "10.0.0.6"}}
	return m
}

// The doctor reads each Compose app's configuration on the app's server, where its project runs (4d, S35-11): for stack
// on b, config runs on b and the agent's own Compose runs nothing. The agent's daemon.json is not b's, so its max-size
// does not limit a service on b. When b cannot be reached, the check says it could not check stack, with b's text: never
// a pass.
func TestComposeLogCheckReadsEachAppOnItsServer(t *testing.T) {
	withDaemonConfig(t, `{"log-opts":{"max-size":"20m"}}`)
	d := &deploy.Controller{Environment: "lab", Compose: logLimitRunner{config: stackConfig}, StateDir: t.TempDir()}
	down := map[string]bool{}
	useServers(d, map[string]*fakeArchiveEngine{"a": newFakeArchiveEngine(), "b": newFakeArchiveEngine()}, down)
	d.Compose = logLimitRunner{err: errors.New("the agent's Compose ran")}
	check, ok := composeLogCheck(context.Background(), d, placedStackManifest())
	if !ok || check.Name != "compose_log_limit" || check.OK || check.Critical || !strings.Contains(check.Detail, "shop-lab-stack/bare") || strings.Contains(check.Detail, "capped") {
		t.Fatalf("stack on b: check %+v, reported %v; want a warning naming shop-lab-stack/bare", check, ok)
	}
	if got := composedOn(d); !slices.Equal(got, []string{"b config"}) {
		t.Errorf("Compose ran %q, want config on b", got)
	}
	down["b"] = true
	check, ok = composeLogCheck(context.Background(), d, placedStackManifest())
	const want = "could not check the logs of shop-lab-stack (server b is unreachable)"
	if !ok || check.Name != "compose_log_limit" || check.OK || check.Detail != want {
		t.Fatalf("b unreachable: check %+v, reported %v; want a warning %q", check, ok, want)
	}
}
