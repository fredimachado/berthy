package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/engine"
	"kedgr/internal/logs"
	"kedgr/internal/state"
)

// logCluster is a cluster of the agent's node nA, named a, and node nB labelled b. Its one service, demo-api-web, runs task
// T1 on nB in container cB.
type logCluster struct{ engine.Cluster }

func (logCluster) SwarmApps(context.Context) ([]api.App, map[string]string, error) {
	app := api.App{Ref: api.AppRef{Kind: "swarm", Name: "demo-api-web"}, ServiceID: "service1", Roles: []api.Role{{Name: "demo-api-web",
		Running: 1, Replicas: []api.Replica{{TaskID: "T1", ContainerID: "cB", State: "running", Health: "unknown"}}}}}
	return []api.App{app}, map[string]string{"T1": "nB"}, nil
}
func (logCluster) Nodes(context.Context) ([]engine.Node, error) {
	return []engine.Node{{ID: "nA", Hostname: "a"}, {ID: "nB", Hostname: "wb", Labels: map[string]string{"kedgr.server": "b"}}}, nil
}
func (logCluster) InspectService(context.Context, string) (engine.ServiceSnapshot, error) {
	return engine.ServiceSnapshot{ID: "service1", Spec: []byte(`{}`)}, nil
}

// logHost is one server's daemon on node. When it runs cB it inspects it, holds the secret s3cr3t-B in its environment and
// logs a line that contains it. Otherwise it has no such container. It records the container reads it gets.
type logHost struct {
	engine.Host
	node   string
	runsCB bool
	mu     sync.Mutex
	calls  []string
}

func (h *logHost) record(call string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, call)
}
func (h *logHost) callList() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.calls, ";")
}
func (h *logHost) NodeID(context.Context) (string, error) { return h.node, nil }
func (h *logHost) ReplicaInventory(context.Context) (engine.HostReplicas, error) {
	if h.runsCB {
		return engine.HostReplicas{TaskContainers: map[string]string{"T1": "cB"}}, nil
	}
	return engine.HostReplicas{TaskContainers: map[string]string{}}, nil
}
func (h *logHost) FillReplicaDetails(_ context.Context, replicas []*api.Replica) error {
	for _, r := range replicas {
		h.record("inspect " + r.ContainerID)
		if h.runsCB && r.ContainerID == "cB" {
			r.RestartCount, r.Health = new(int), "none"
		}
	}
	return nil
}
func (h *logHost) Open(_ context.Context, id string, _ logs.OpenOptions) (io.ReadCloser, bool, error) {
	h.record("open " + id)
	if !h.runsCB {
		return nil, false, &engine.StatusError{Code: 404}
	}
	return io.NopCloser(strings.NewReader(string(dockerFrame(1, []byte("2026-01-01T00:00:01Z login with s3cr3t-B\n"))))), false, nil
}
func (h *logHost) ContainerEnv(_ context.Context, id string) ([]string, error) {
	h.record("env " + id)
	if !h.runsCB {
		return []string{"PATH=/bin"}, nil
	}
	return []string{"PATH=/bin", "PASSWORD=s3cr3t-B"}, nil
}

// managedAPIStore is a state store in which app api, image alpine with role web and the secret PASSWORD, is deployed as the
// service demo-api-web with ID service1. The secret's value is not stored: only the container's environment holds it.
func managedAPIStore(t *testing.T) *state.Store {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if err := state.CopyTestDatabase(dir); err != nil {
		t.Fatal(err)
	}
	s, err := state.OpenForTest(dir, key, "lab")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	ctx := context.Background()
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "r", ActorID: "a", Kind: "deploy", App: "api", PublicRequest: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	m := []byte(`{"project":"demo","network":"demo","apps":{"api":{"kind":"image","image":"alpine","roles":{"web":{}},"env":{"secret":["PASSWORD"]}}}}`)
	if err = s.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: "api", Manifest: m, Bindings: []state.Binding{{App: "api", Role: "web", Name: "demo-api-web", ServiceID: "service1"}}}}); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestLogsRefuseANamedReplicaItsServerCannotFind names the one replica of the app, whose server b answers 404 when its host
// inspects the container. The read is refused, in tail and in follow mode, without opening a log stream.
func TestLogsRefuseANamedReplicaItsServerCannotFind(t *testing.T) {
	for _, query := range []string{"?replica=T1", "?replica=T1&follow=1"} {
		a, b := &logHost{node: "nA"}, &logHost{node: "nB"}
		hs, err := engine.HostsOf("a", map[string]engine.Host{"a": a, "b": b})
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		serveLogs(w, httptest.NewRequest("GET", "/logs"+query, nil), engine.Assemble(logCluster{}, hs), "api", &deploy.Controller{Store: managedAPIStore(t)}, newLimits())
		var refusal api.Error
		if w.Code != 404 || json.Unmarshal(w.Body.Bytes(), &refusal) != nil || refusal.Message != "replica container not found on its server" {
			t.Errorf("%s: %d %s; want 404 replica container not found on its server", query, w.Code, w.Body.String())
		}
		if got := a.callList() + ";" + b.callList(); strings.Contains(got, "open") {
			t.Errorf("%s: a log stream was opened: %s", query, got)
		}
	}
}

func TestLogsReadAndRedactOnTheReplicasServer(t *testing.T) {
	a, b := &logHost{node: "nA"}, &logHost{node: "nB", runsCB: true}
	hs, err := engine.HostsOf("a", map[string]engine.Host{"a": a, "b": b})
	if err != nil {
		t.Fatal(err)
	}
	e := engine.Assemble(logCluster{}, hs)
	d := &deploy.Controller{Store: managedAPIStore(t)}
	w := httptest.NewRecorder()
	serveLogs(w, httptest.NewRequest("GET", "/logs", nil), e, "api", d, newLimits())
	if w.Code != 200 {
		t.Fatalf("logs: %d %s", w.Code, w.Body.String())
	}
	var rows []logs.Record
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatalf("logs %s: %v", w.Body.String(), err)
	}
	if len(rows) != 1 || rows[0].Message != "login with [REDACTED]" {
		t.Fatalf("records %+v; want the one line of cB with its secret redacted", rows)
	}
	if got := a.callList(); strings.Contains(got, "open") || strings.Contains(got, "env") {
		t.Fatalf("the agent's host was asked for the logs or the environment of b's container: %s", got)
	}
	if got := b.callList(); !strings.Contains(got, "open cB") || !strings.Contains(got, "env cB") {
		t.Fatalf("b's host calls %q; want the logs and the environment of cB", got)
	}
}
