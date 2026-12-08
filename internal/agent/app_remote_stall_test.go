package agent

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// stallManifest has the app api with two roles, only web bound, so its drift names the unbound worker, and one job.
const stallManifest = `{"project":"demo","network":"demo",
	"apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","roles":{"web":{"health":{"test":["CMD","true"]}},"worker":{"health":{"test":["CMD","true"]}}}}},
	"jobs":{"manual":{"app":"api","role":"web","command":["true"]}}}`

// stallCluster is the cluster of the agent's node n1 and node n2, whose registered server b never answers. The app api's
// service lab-api-web is the one its release bound.
type stallCluster struct{ engine.Cluster }

func (stallCluster) Nodes(context.Context) ([]engine.Node, error) {
	return []engine.Node{{ID: "n1", Hostname: "a"}, {ID: "n2", Hostname: "b"}}, nil
}
func (stallCluster) SwarmApps(context.Context) ([]api.App, map[string]string, error) {
	app := api.App{Ref: api.AppRef{Kind: "swarm", Name: "lab-api-web"}, ServiceID: "svc-1", Roles: []api.Role{{Name: "lab-api-web"}}}
	return []api.App{app}, map[string]string{}, nil
}
func (stallCluster) InspectService(context.Context, string) (engine.ServiceSnapshot, error) {
	return engine.ServiceSnapshot{ID: "svc-1", Spec: []byte(`{}`)}, nil
}
func (stallCluster) InspectNetwork(_ context.Context, name string) (engine.Network, error) {
	return engine.Network{ID: "net-1", Name: name, Driver: "overlay", Scope: "swarm", Attachable: true}, nil
}

// stallLocal is the agent's own server a, on node n1, with no containers.
type stallLocal struct{ engine.Host }

func (stallLocal) NodeID(context.Context) (string, error) { return "n1", nil }
func (stallLocal) ReplicaInventory(context.Context) (engine.HostReplicas, error) {
	return engine.HostReplicas{TaskContainers: map[string]string{}}, nil
}
func (stallLocal) FillReplicaDetails(context.Context, []*api.Replica) error { return nil }
func (stallLocal) InspectImage(context.Context, string) (engine.Image, error) {
	return engine.Image{ID: "sha256:img"}, nil
}
func (stallLocal) LoggingDriver(context.Context) (string, error) { return "json-file", nil }

// silentNodes dials a node that accepts the connection and never reads or answers. It holds the far ends until close.
type silentNodes struct {
	mu   sync.Mutex
	held []net.Conn
}

func (s *silentNodes) dial(context.Context) (net.Conn, error) {
	near, far := net.Pipe()
	s.mu.Lock()
	s.held = append(s.held, far)
	s.mu.Unlock()
	return near, nil
}

func (s *silentNodes) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.held {
		c.Close() //nolint:errcheck // a pipe end's close has no failure the test reads.
	}
}

// recordPinnedRelease records the applied release of the app api at a pinned digest, as a deploy of manifestJSON leaves it.
func recordPinnedRelease(t *testing.T, s *state.Store, manifestJSON string, bindings []state.Binding) {
	t.Helper()
	ctx := context.Background()
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "pinned-api", ActorID: "ci", Kind: "deploy", App: "api", PublicRequest: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	release := &state.Release{App: "api", Digest: "ghcr.io/acme/api@sha256:" + sha64, Manifest: []byte(manifestJSON), Bindings: bindings}
	if err = s.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: release, Settings: releaseSettings(t, manifestJSON)}); err != nil {
		t.Fatal(err)
	}
}

const sha64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// A registered server that never answers uses up only its own share of the describe route's read budget: the local app's
// jobs and drift, read after the inventory, are still in the answer.
func TestDescribeKeepsJobsAndDriftWhenAServerStalls(t *testing.T) {
	s := openIngressStore(t)
	recordPinnedRelease(t, s, stallManifest, []state.Binding{{App: "api", Role: "web", Name: "lab-api-web", ServiceID: "svc-1"}})
	synctest.Test(t, func(t *testing.T) {
		nodes := &silentNodes{}
		defer nodes.close()
		hs, err := engine.HostsOf("a", map[string]engine.Host{"a": stallLocal{}})
		if err != nil {
			t.Fatal(err)
		}
		hs.RegisterForTest(engine.Remote{NodeID: "n2", Token: []byte("node-token")}, nodes.dial)
		e := engine.Assemble(stallCluster{}, hs)
		h := NewDeploymentHandler(monitoringConfig(""), e, nil, &deploy.Controller{Store: s, Environment: "lab", Engine: e.Cluster(), Hosts: deploy.EngineHosts(hs)})
		start := time.Now()
		w := serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/apps/api", monitoringToken("a"))
		// The silent node held the inventory for its share of the budget, and the rest was left for the local reads.
		if elapsed := time.Since(start); elapsed <= 0 || elapsed >= readTimeout {
			t.Errorf("describe took %v, want the silent node's share of the %v budget", elapsed, readTimeout)
		}
		var app api.App
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &app) != nil {
			t.Fatalf("describe: %d %s", w.Code, w.Body.String())
		}
		if len(app.Jobs) != 1 || app.Jobs[0].Name != "manual" {
			t.Errorf("jobs %+v, want the job manual", app.Jobs)
		}
		if !slices.Contains(app.Drift, "api/worker: no service is bound") {
			t.Errorf("drift %q, want the unbound worker", app.Drift)
		}
	})
}
