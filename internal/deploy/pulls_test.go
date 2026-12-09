package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// The nodes of pullServers, each with a Swarm node ID's form.
const (
	pullNodeA = "pullnodeaaaaaaaaaaaaaaaaa"
	pullNodeB = "pullnodebbbbbbbbbbbbbbbbb"
	pullNodeC = "pullnodeccccccccccccccccc"
)

// pullServers is servers a (the agent's), b and c of a placementEngine. Each server's Host holds an image only once it
// was pulled there, and records the pull. A server in faults answers that error. A task's node is a's unless it is b's
// or c's.
type pullServers struct {
	e      *placementEngine
	faults map[string]error
	mu     sync.Mutex
	held   map[string]bool // by server
	reads  []string        // the servers whose image was inspected, in order
	// incomplete servers answer an inspect of an image they do not hold with 200 and {}, an image with no ID.
	incomplete map[string]bool
	// healthcheck is the HEALTHCHECK of the image a server holds, or none.
	healthcheck json.RawMessage
}

func (s *pullServers) Host(_ context.Context, server string) (Host, error) {
	if err := s.faults[server]; err != nil {
		return nil, err
	}
	if server != "a" && server != "b" && server != "c" {
		return nil, &engine.UnknownServerError{Server: server}
	}
	return pullHost{s.e, s, server}, nil
}
func (s *pullServers) Servers(context.Context) ([]string, error) { return []string{"a", "b", "c"}, nil }
func (s *pullServers) AgentServer() string                       { return "a" }
func (s *pullServers) ServerOf(_ context.Context, node string) (string, error) {
	switch node {
	case pullNodeB:
		return "b", nil
	case pullNodeC:
		return "c", nil
	}
	return "a", nil
}

// pullHost is one server's Host in pullServers.
type pullHost struct {
	*placementEngine
	servers *pullServers
	server  string
}

func (h pullHost) InspectImage(context.Context, string) (engine.Image, error) {
	h.servers.mu.Lock()
	defer h.servers.mu.Unlock()
	h.servers.reads = append(h.servers.reads, h.server)
	if !h.servers.held[h.server] && h.servers.incomplete[h.server] {
		return engine.Image{}, nil
	}
	if !h.servers.held[h.server] {
		return engine.Image{}, &engine.StatusError{Code: 404}
	}
	return engine.Image{ID: "sha256:image-" + h.server, Healthcheck: h.servers.healthcheck}, nil
}

func (h pullHost) PullImage(context.Context, string, *engine.RegistryAuth) error {
	h.record("pull " + h.server)
	h.servers.mu.Lock()
	defer h.servers.mu.Unlock()
	h.servers.held[h.server] = true
	return nil
}

// pullCluster is servers a, b and c, all ready and active, with nothing pulled yet.
func pullCluster(t *testing.T) (*Controller, *placementEngine, *pullServers) {
	t.Helper()
	e := &placementEngine{positiveEngine: &positiveEngine{}, nodes: []engine.Node{
		readyNode(pullNodeA, "host-a", map[string]string{"kedgr.server": "a"}),
		readyNode(pullNodeB, "host-b", map[string]string{"kedgr.server": "b"}),
		readyNode(pullNodeC, "host-c", map[string]string{"kedgr.server": "c"}),
	}}
	hs := &pullServers{e: e, faults: map[string]error{}, held: map[string]bool{}}
	c := &Controller{rolloutHold: zeroTestRolloutHold(), Engine: e, Hosts: hs, Store: openStore(t), Environment: "test"}
	return c, e, hs
}

// A deploy pulls its image on every server that may run it, and records it there under that server's node ID (4c). For
// Anywhere a node with no kedgr node is skipped: Swarm pulls there itself. Any other fault of a matching server refuses
// the deploy before anything is pulled or any service changes.
func TestPullsReachEveryRegisteredMatchingServer(t *testing.T) {
	version := "sha256:" + strings.Repeat("b", 64)
	deploy := func(t *testing.T, c *Controller) state.Operation {
		t.Helper()
		return runBound(t, c.Store, c, Request{DeployRequest: api.DeployRequest{RequestID: "pull", App: "web", Version: version, Manifest: placedManifest(nil, false)}})
	}
	t.Run("pulled on a and b, c unregistered", func(t *testing.T) {
		c, e, hs := pullCluster(t)
		hs.faults["c"] = &engine.ServerError{Server: "c", Fault: engine.ServerUnregistered}
		if op := deploy(t, c); op.State != "succeeded" {
			t.Fatalf("deploy %s %q", op.State, op.Err)
		}
		changes := e.changes()
		if i := slices.Index(changes, "create service"); i < 0 || !slices.Equal(changes[:i], []string{"pull a", "pull b"}) {
			t.Fatalf("changes %q, want pulls on a and b before the service", changes)
		}
		for node, want := range map[string]string{pullNodeA: "sha256:image-a", pullNodeB: "sha256:image-b", pullNodeC: ""} {
			images, err := c.Store.AcquiredImages(context.Background(), node)
			if err != nil {
				t.Fatal(err)
			}
			if want == "" && len(images) != 0 || want != "" && (len(images) != 1 || images[0].ID != want || !strings.HasSuffix(images[0].Ref, "@"+version)) {
				t.Errorf("node %s acquired %v, want %q", node, images, want)
			}
		}
	})
	t.Run("b unreachable", func(t *testing.T) {
		c, e, hs := pullCluster(t)
		hs.faults["b"] = &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable}
		if op := deploy(t, c); op.State != "failed" || op.Err != "server b is unreachable" {
			t.Fatalf("deploy %s %q, want failed: server b is unreachable", op.State, op.Err)
		}
		if changes := e.changes(); len(changes) != 0 {
			t.Fatalf("the refused deploy made changes: %q", changes)
		}
	})
}

// Swarm's drain moves only tasks: a one-off of an Anywhere release still runs on the agent's server, as a plain container,
// even when its node is drained (r1 F1). So the agent's server gets the image too, with a cold cache, and a cluster whose
// only active servers have no kedgr node is no refusal: Swarm pulls there itself, and the agent's server has the image.
func TestADrainedAgentStillGetsTheImageItsOneOffsUse(t *testing.T) {
	version := "sha256:" + strings.Repeat("b", 64)
	deploy := func(t *testing.T, c *Controller) state.Operation {
		t.Helper()
		return runBound(t, c.Store, c, Request{DeployRequest: api.DeployRequest{RequestID: "pull", App: "web", Version: version, Manifest: placedManifest(nil, false)}})
	}
	for _, tc := range []struct {
		name         string
		unregistered []string
		pulls        []string
	}{
		{"b registered", []string{"c"}, []string{"pull a", "pull b"}},
		{"no active server registered", []string{"b", "c"}, []string{"pull a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, e, hs := pullCluster(t)
			e.nodes[0].Availability = "drain"
			for _, s := range tc.unregistered {
				hs.faults[s] = &engine.ServerError{Server: s, Fault: engine.ServerUnregistered}
			}
			if op := deploy(t, c); op.State != "succeeded" {
				t.Fatalf("deploy %s %q", op.State, op.Err)
			}
			changes := e.changes()
			if i := slices.Index(changes, "create service"); i < 0 || !slices.Equal(changes[:i], tc.pulls) {
				t.Fatalf("changes %q, want %q before the service", changes, tc.pulls)
			}
		})
	}
}

// Each server must show the image it holds: an inspect that answers 200 with no image ID establishes nothing (r1 F4). The
// agent's server a answers in full; b answers {} until it pulls, so the deploy pulls on b too and records it there.
func TestAnIncompleteInspectOnAnotherServerStillPulls(t *testing.T) {
	c, e, hs := pullCluster(t)
	hs.faults["c"] = &engine.ServerError{Server: "c", Fault: engine.ServerUnregistered}
	hs.held["a"] = true
	hs.incomplete = map[string]bool{"b": true}
	version := "sha256:" + strings.Repeat("b", 64)
	if op := runBound(t, c.Store, c, Request{DeployRequest: api.DeployRequest{RequestID: "pull", App: "web", Version: version, Manifest: placedManifest(nil, false)}}); op.State != "succeeded" {
		t.Fatalf("deploy %s %q", op.State, op.Err)
	}
	changes := e.changes()
	if i := slices.Index(changes, "create service"); i < 0 || !slices.Equal(changes[:i], []string{"pull b"}) {
		t.Fatalf("changes %q, want a pull on b before the service", changes)
	}
	if images, err := c.Store.AcquiredImages(context.Background(), pullNodeB); err != nil || len(images) != 1 || images[0].ID != "sha256:image-b" {
		t.Fatalf("b acquired %v %v, want the pulled image", images, err)
	}
}
