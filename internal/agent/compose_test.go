package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/engine"
	"kedgr/internal/state"
)

type taggedPostgresCompose struct{ generateComposeEngine }

func (*taggedPostgresCompose) Run(_ context.Context, r engine.ComposeRun) ([]byte, []byte, error) {
	switch strings.Join(r.Args(), " ") {
	case "config --format json --no-env-resolution":
		return []byte(`{"services":{"postgres":{"image":"postgres:17.2-alpine"}}}`), nil, nil
	case "config --hash *":
		return []byte("postgres hash-postgres\n"), nil, nil
	case "up -d --remove-orphans":
		return nil, nil, nil
	case "ps --all --no-trunc --format json":
		return []byte(`{"ID":"postgres-1","ExitCode":0,"Service":"postgres","State":"running"}`), nil, nil
	default:
		return nil, nil, fmt.Errorf("unexpected Compose arguments: %v", r.Args())
	}
}

func (*taggedPostgresCompose) InspectContainer(_ context.Context, id string) (engine.ContainerSnapshot, error) {
	zero := 0
	return engine.ContainerSnapshot{ID: id, State: "running", Running: true, Health: "none", RestartCount: &zero}, nil
}

func TestProtectedComposeDeployAcceptsTaggedImageWithDeployToken(t *testing.T) {
	f := newApprovalFixtureWithOpener(t, true, nil, state.Open)
	f.ctrl.StateDir = f.dir
	compose := &taggedPostgresCompose{}
	f.ctrl.Engine, f.ctrl.Compose = compose, compose
	f.ctrl.Hosts = hostOf(compose)
	body := `{"app":"db","request_id":"deploy-tagged-postgres","compose_file":"services:\n  postgres:\n    image: postgres:17.2-alpine\n","manifest":{"project":"demo","network":"overlay","apps":{"db":{"kind":"compose","file":"compose.yaml"}}}}`
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(func() { drainApprovalController(t, f.ctrl) })
		w := f.callWithContext(t.Context(), http.MethodPost, "/deploys", apDeployToken, body)
		var accepted api.OperationAccepted
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &accepted) != nil || accepted.OperationID == "" {
			t.Fatalf("deploy admission: %d %s", w.Code, w.Body.String())
		}
		drainApprovalController(t, f.ctrl)
		op, err := f.s.Operation(t.Context(), accepted.OperationID)
		if err != nil || op.State != "succeeded" {
			t.Fatalf("deploy state %q: %s (%v)", op.State, op.Err, err)
		}
	})
}

func TestComposeCommandConfig(t *testing.T) {
	if got := strings.Join((Config{}).composeCommand(), " "); got != "docker compose" {
		t.Fatalf("default command %q", got)
	}
	if got := (Config{ComposeCommand: []string{"/opt/compose"}}).composeCommand(); len(got) != 1 || got[0] != "/opt/compose" {
		t.Fatalf("configured command %q", got)
	}
	if got := dockerHost(""); got != "unix:///var/run/docker.sock" {
		t.Fatalf("default host %q", got)
	}
	if got := dockerHost("/srv/docker.sock"); got != "unix:///srv/docker.sock" {
		t.Fatalf("host %q", got)
	}
	base := Config{Project: "demo", Environment: "lab", Listen: "127.0.0.1:19387", Tokens: []Token{{Digest: Digest("bty.demo.lab.x"), Scope: "read"}}}
	base.ComposeCommand = []string{"docker", ""}
	if err := base.Validate(); err == nil {
		t.Fatal("empty compose_command element accepted")
	}
	base.ComposeCommand = []string{"/usr/libexec/docker/cli-plugins/docker-compose"}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid compose_command refused: %v", err)
	}
}

func TestRecreateFlagNeedsAdministratorAtTheHandler(t *testing.T) {
	s := openIngressStore(t)
	readToken := "bty.demo.lab." + strings.Repeat("a", 64)
	deployToken := "bty.demo.lab." + strings.Repeat("b", 64)
	adminToken := "bty.demo.lab." + strings.Repeat("c", 64)
	cfg := Config{Project: "demo", Environment: "lab", Tokens: []Token{{Digest: Digest(readToken), Scope: "read"}, {Digest: Digest(deployToken), Scope: "deploy"}, {Digest: Digest(adminToken), Scope: "admin"}}}
	h := NewDeploymentHandler(cfg, nil, nil, &deploy.Controller{Store: s, Environment: "lab"})
	body := `{"app":"db","dry_run":true,"allow_recreate":true,"compose_file":"services: {}\n","manifest":{"project":"demo","network":"kedgr","apps":{"db":{"kind":"compose","file":"compose.yaml"}}}}`
	call := func(token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/v1/projects/demo/environments/lab/deploys", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := call(deployToken); w.Code != http.StatusForbidden {
		t.Fatalf("deploy scope with --allow-recreate: %d %s", w.Code, w.Body.String())
	}
	// The administrator gets past the scope check; without a Compose runner the dry run then refuses.
	if w := call(adminToken); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "Compose unavailable") {
		t.Fatalf("administrator dry run: %d %s", w.Code, w.Body.String())
	}
}

func TestDoctorListsComposeCheckAsNonCritical(t *testing.T) {
	s := openIngressStore(t)
	readToken := "bty.demo.lab." + strings.Repeat("a", 64)
	cfg := Config{Project: "demo", Environment: "lab", StateDir: t.TempDir(), DockerSocket: "/nonexistent/kedgr-test.sock", Tokens: []Token{{Digest: Digest(readToken), Scope: "read"}}}
	h := NewDeploymentHandler(cfg, nil, nil, &deploy.Controller{Store: s, Environment: "lab"})
	r := httptest.NewRequest(http.MethodGet, "/v1/projects/demo/environments/lab/doctor", nil)
	r.Header.Set("Authorization", "Bearer "+readToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var body struct {
		Checks []api.Check `json:"checks"`
	}
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"name":"compose"`) {
		t.Fatalf("doctor %d %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, c := range body.Checks {
		if c.Name == "compose" && c.Critical {
			t.Fatal("compose check is critical")
		}
	}
}
