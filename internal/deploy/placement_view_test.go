package deploy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/nodeproto"
)

// countedCluster is a Swarm manager whose node list is nodes. It counts its reads of the list.
type countedCluster struct {
	engine.Cluster
	nodes []engine.Node
	mu    sync.Mutex
	reads int
}

func (c *countedCluster) Nodes(context.Context) ([]engine.Node, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	return c.nodes, nil
}

func (c *countedCluster) listed() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reads
}

// agentNodeHost is the agent's daemon on node n1. It has no volumes.
type agentNodeHost struct{ engine.Host }

func (agentNodeHost) NodeID(context.Context) (string, error)             { return "n1", nil }
func (agentNodeHost) VolumeExists(context.Context, string) (bool, error) { return false, nil }

// fakeNode is a registered server's kedgr node: it answers its hello for nodeID, and a volume inspect with the answer
// volumes gives that volume, or 404. It counts the hellos it answers.
type fakeNode struct {
	mu      sync.Mutex
	hellos  int
	volumes map[string]nodeAnswer
}

// nodeAnswer is a node's HTTP answer: its status and body. A dropping answer first calls before, if set, then closes the
// connection with no answer at all.
type nodeAnswer struct {
	status int
	body   string
	drop   bool
	before func()
}

func (f *fakeNode) serve(t *testing.T, nodeID string) netip.AddrPort {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == nodeproto.HelloPath {
			f.mu.Lock()
			f.hellos++
			f.mu.Unlock()
			fmt.Fprintf(w, `{"protocol":%d,"node_id":%q}`, nodeproto.Protocol, nodeID) //nolint:errcheck // The agent's read determines the result.
			return
		}
		if _, name, ok := strings.Cut(r.URL.Path, "/volumes/"); ok {
			if a, ok := f.volumes[name]; ok && a.drop {
				if a.before != nil {
					a.before()
				}
				conn, _, err := http.NewResponseController(w).Hijack()
				if err == nil {
					conn.Close() //nolint:errcheck // The agent sees the connection end with no answer either way.
				}
				return
			}
			if a, ok := f.volumes[name]; ok {
				w.WriteHeader(a.status)
				fmt.Fprint(w, a.body) //nolint:errcheck // The agent's read determines the result.
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return netip.MustParseAddrPort(srv.Listener.Addr().String())
}

func (f *fakeNode) answered() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hellos
}

func readyLabelled(id, hostname string, labels map[string]string) engine.Node {
	return engine.Node{ID: id, Hostname: hostname, Role: "worker", Availability: "active", State: "ready", Labels: labels}
}

// productionPlacement is a controller whose Hosts are the engine's own, over cluster: the agent's server a on node n1,
// and each other node registered with a fake kedgr node, which answers the volume inspects volumes gives it by node ID.
func productionPlacement(t *testing.T, cluster *countedCluster, volumes ...map[string]map[string]nodeAnswer) (*Controller, map[string]*fakeNode) {
	t.Helper()
	hs, err := engine.HostsOf("a", map[string]engine.Host{"a": agentNodeHost{}})
	if err != nil {
		t.Fatal(err)
	}
	nodes := map[string]*fakeNode{}
	for _, n := range cluster.nodes {
		if n.ID == "n1" {
			continue
		}
		nodes[n.ID] = &fakeNode{}
		for _, v := range volumes {
			nodes[n.ID].volumes = v[n.ID]
		}
		hs.RegisterForTest(engine.Remote{NodeID: n.ID, Address: nodes[n.ID].serve(t, n.ID), Token: []byte("node-token")}, nil)
	}
	e := engine.Assemble(cluster, hs)
	return &Controller{Engine: cluster, Hosts: EngineHosts(e.Hosts()), Store: openStore(t), Environment: "test"}, nodes
}

// The constraint of a placement on a server, node.labels.kedgr.server==SERVER, must select that server's node and no
// other, compared as Swarm compares a label value, without case. The agent owns its server's name even when labelling
// its node failed, so a worker that carries the agent's name would otherwise take the agent's role.
func TestPlacementOnServerSelectsOnlyItsNode(t *testing.T) {
	const elsewhere = "app web: a node other than server a carries its kedgr.server label; remove the label there"
	const unlabelled = "app web: server a has no kedgr.server label; set it up with kedgr setup"
	for _, tc := range []struct {
		name          string
		agent, worker map[string]string
		refuse        string
	}{
		{"a worker labelled with the agent's name", nil, map[string]string{"kedgr.server": "a"}, elsewhere},
		{"the label on both, in another case", map[string]string{"kedgr.server": "a"}, map[string]string{"kedgr.server": "A"}, elsewhere},
		{"no node labelled", nil, map[string]string{"kedgr.server": "w2"}, unlabelled},
		{"only the agent's node labelled", map[string]string{"kedgr.server": "a"}, map[string]string{"kedgr.server": "w2"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &countedCluster{nodes: []engine.Node{readyLabelled("n1", "a", tc.agent), readyLabelled("n2", "w2", tc.worker)}}
			c, _ := productionPlacement(t, cluster)
			err := c.checkPlacement(context.Background(), placedManifest(onServer("a"), true), []string{"web"})
			if tc.refuse == "" && err != nil || tc.refuse != "" && (err == nil || err.Error() != tc.refuse || !PublicMessage(tc.refuse)) {
				t.Fatalf("check: %v, want %q", err, tc.refuse)
			}
		})
	}
}

// A placement check reads the cluster's node list once, and asks each registered server's node for its hello at most
// once, however many volumes it scans.
func TestPlacementReadsTheClusterOnce(t *testing.T) {
	cluster := &countedCluster{nodes: []engine.Node{
		readyLabelled("n1", "a", map[string]string{"kedgr.server": "a"}),
		readyLabelled("n2", "b", map[string]string{"kedgr.server": "b"}),
		readyLabelled("n3", "c", map[string]string{"kedgr.server": "c"}),
	}}
	c, nodes := productionPlacement(t, cluster)
	if err := c.checkPlacement(context.Background(), placedManifest(onServer("b"), true, "data:/data", "logs:/logs"), []string{"web"}); err != nil {
		t.Fatalf("check: %v", err)
	}
	if got := cluster.listed(); got != 1 {
		t.Errorf("the check listed the nodes %d times, want once", got)
	}
	for id, n := range nodes {
		if got := n.answered(); got > 1 {
			t.Errorf("node %s answered %d hellos, want at most one", id, got)
		}
	}
}

// A registered server's node refuses an unlabelled volume with its 403 scope fault, and the check reads that answer
// through the engine's own client: on the proposed server the volume is never mounted, on another server it may be the
// role's data. A 403 with any other fault is not a scope refusal, and stays the fixed failure.
func TestUnlabelledVolumesThroughTheEngineClient(t *testing.T) {
	const (
		here  = `app web: volume proj-test_data on server b was not created by Kedgr and may hold data; Kedgr will not mount it. Give the app's volume a new name in the manifest and copy the data into it by hand; see "Copy an unlabelled volume into a Kedgr volume" in the user guide`
		there = `app web: volume proj-test_data on server c was not created by Kedgr and may hold this app's data; Kedgr will not place the app on b. Give the app's volume a new name in the manifest and copy the data into it by hand; see "Copy an unlabelled volume into a Kedgr volume" in the user guide`
	)
	scope := nodeAnswer{status: http.StatusForbidden, body: `{"fault":"scope"}`}
	for _, tc := range []struct {
		name   string
		node   string
		answer nodeAnswer
		refuse string
	}{
		{"on the proposed server", "n2", scope, here},
		{"on another server", "n3", scope, there},
		{"another refusal", "n3", nodeAnswer{status: http.StatusForbidden, body: `{"fault":"route"}`}, string(errPlacementCheck)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &countedCluster{nodes: []engine.Node{
				readyLabelled("n1", "a", map[string]string{"kedgr.server": "a"}),
				readyLabelled("n2", "b", map[string]string{"kedgr.server": "b"}),
				readyLabelled("n3", "c", map[string]string{"kedgr.server": "c"}),
			}}
			c, _ := productionPlacement(t, cluster, map[string]map[string]nodeAnswer{tc.node: {"proj-test_data": tc.answer}})
			err := c.checkPlacement(context.Background(), placedManifest(onServer("b"), true, "data:/data"), []string{"web"})
			if err == nil || err.Error() != tc.refuse || !PublicMessage(tc.refuse) {
				t.Fatalf("check: %v, want %q", err, tc.refuse)
			}
		})
	}
}

// A server that answers its hello and then loses the volume request in transport is unreachable, with its fixed text. A
// check whose context ends meanwhile is cancelled, not a refusal, and any other failure stays the fixed failure.
func TestVolumeRequestLostAfterHello(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(cancel context.CancelFunc) nodeAnswer
		want   func(error) bool
	}{
		{"the connection drops", func(context.CancelFunc) nodeAnswer { return nodeAnswer{drop: true} },
			func(err error) bool {
				return err != nil && err.Error() == "server c is unreachable" && PublicMessage(err.Error())
			}},
		{"the check is cancelled", func(cancel context.CancelFunc) nodeAnswer { return nodeAnswer{drop: true, before: cancel} },
			func(err error) bool {
				var refusal Refusal
				return errors.Is(err, context.Canceled) && !errors.As(err, &refusal)
			}},
		{"the node fails", func(context.CancelFunc) nodeAnswer {
			return nodeAnswer{status: http.StatusInternalServerError, body: `{}`}
		},
			func(err error) bool { return err != nil && err.Error() == string(errPlacementCheck) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cluster := &countedCluster{nodes: []engine.Node{
				readyLabelled("n1", "a", map[string]string{"kedgr.server": "a"}),
				readyLabelled("n2", "b", map[string]string{"kedgr.server": "b"}),
				readyLabelled("n3", "c", map[string]string{"kedgr.server": "c"}),
			}}
			c, nodes := productionPlacement(t, cluster, map[string]map[string]nodeAnswer{"n3": {"proj-test_data": tc.answer(cancel)}})
			err := c.checkPlacement(ctx, placedManifest(onServer("b"), true, "data:/data"), []string{"web"})
			if !tc.want(err) {
				t.Fatalf("check: %v", err)
			}
			if got := nodes["n3"].answered(); got != 1 {
				t.Fatalf("node n3 answered %d hellos, want one before its volume request", got)
			}
		})
	}
}

// The volume scan needs a server name for every listed node: a node ServerNames cannot name, here a worker whose ID
// prefix and full ID are both other nodes' kedgr.server labels, is never asked, and could hold the role's only volume.
// The check fails closed instead, even when every named server answers that it has no such volume.
func TestVolumeScanNeedsEveryNodeNamed(t *testing.T) {
	const unnamed = "abcdefghijklmnop"
	cluster := &countedCluster{nodes: []engine.Node{
		readyLabelled("n1", "a", map[string]string{"kedgr.server": "a"}),
		readyLabelled("n2", "b", map[string]string{"kedgr.server": "b"}),
		readyLabelled("n3", "c", map[string]string{"kedgr.server": unnamed[:12]}),
		readyLabelled("n4", "d", map[string]string{"kedgr.server": unnamed}),
		readyLabelled(unnamed, "", nil),
	}}
	if names := engine.ServerNames("n1", "a", cluster.nodes); len(names) != 4 || names[unnamed] != "" {
		t.Fatalf("server names %v, want node %s unnamed", names, unnamed)
	}
	c, _ := productionPlacement(t, cluster)
	err := c.checkPlacement(context.Background(), placedManifest(onServer("b"), true, "data:/data"), []string{"web"})
	if errText(err) != string(errPlacementCheck) {
		t.Fatalf("check: %v, want the fixed failure", err)
	}
}

// Swarm looks a constraint's label key up exactly and compares its value without case, and the check does the same:
// tier=DB is the only node tier==db selects, and its server's Host is asked like any other.
func TestPlacementMatchesLabelValuesAsSwarmDoes(t *testing.T) {
	place := placedManifest(onLabels(map[string]string{"tier": "db"}), false)
	c, e, _ := placementCluster(t)
	e.nodes[1].Labels["tier"] = "DB"
	delete(e.nodes[3].Labels, "tier")
	if state, opErr, planErr := deployPlaced(t, c, "mixed", place); planErr != nil || state != "succeeded" {
		t.Fatalf("a sole node labelled tier=DB: plan %v, deploy %s %q", planErr, state, opErr)
	}
	const refuse = "server b is unreachable"
	c, e, hs := placementCluster(t)
	e.nodes[1].Labels["tier"] = "DB"
	hs.faults["b"] = &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable}
	if err := c.checkPlacement(context.Background(), place, []string{"web"}); err == nil || err.Error() != refuse {
		t.Fatalf("tier=DB on an unreachable server beside a reachable tier=db: %v, want %q", err, refuse)
	}
}
