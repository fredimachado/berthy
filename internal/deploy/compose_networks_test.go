package deploy

import (
	"context"
	"slices"
	"sync"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

const (
	netNodeA = "netnodeaaaaaaaaaaaaaaaaaa"
	netNodeB = "netnodebbbbbbbbbbbbbbbbbb"
)

// networkReads records the network inspects of a two-server cluster: "cluster NAME" for the Cluster's InspectNetwork and
// "SERVER NAME" for a Host's LocalNetwork.
type networkReads struct {
	mu    sync.Mutex
	reads []string
	// local are the networks each server's daemon knows.
	local map[string]map[string]bool
	// cluster, when set, are the only networks the Cluster knows.
	cluster map[string]bool
}

func (r *networkReads) record(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, s)
}
func (r *networkReads) taken() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads)
}

// networkCluster is the Cluster of servers a (the agent's) and b: Compose's docker on a, and the Swarm overlay.
type networkCluster struct {
	*composeDocker
	reads *networkReads
	nodes []engine.Node
}

func (e networkCluster) Nodes(context.Context) ([]engine.Node, error) { return e.nodes, nil }
func (e networkCluster) InspectNetwork(ctx context.Context, name string) (engine.Network, error) {
	e.reads.record("cluster " + name)
	if e.reads.cluster != nil && !e.reads.cluster[name] {
		return engine.Network{}, &engine.StatusError{Code: 404}
	}
	return e.composeDocker.InspectNetwork(ctx, name)
}

// networkHost is one server's Host: a local network inspect answers from what that daemon knows.
type networkHost struct {
	*composeDocker
	server string
	reads  *networkReads
}

func (h networkHost) InspectNetwork(context.Context, string) (engine.Network, error) {
	panic("a Host's network is read with LocalNetwork")
}
func (h networkHost) LocalNetwork(_ context.Context, name string) (engine.Network, error) {
	h.reads.record(h.server + " " + name)
	if !h.reads.local[h.server][name] {
		return engine.Network{}, &engine.StatusError{Code: 404}
	}
	return engine.Network{ID: "id-" + name, Name: name, Driver: "bridge", Scope: "local"}, nil
}

type networkHosts struct {
	by    map[string]Host
	fault map[string]error
}

func (h networkHosts) Host(_ context.Context, server string) (Host, error) {
	if err := h.fault[server]; err != nil {
		return nil, err
	}
	if found, ok := h.by[server]; ok {
		return found, nil
	}
	return nil, &engine.UnknownServerError{Server: server}
}
func (networkHosts) Servers(context.Context) ([]string, error) { return []string{"a", "b"}, nil }
func (networkHosts) AgentServer() string                       { return "a" }
func (networkHosts) ServerOf(_ context.Context, node string) (string, error) {
	if node == netNodeB {
		return "b", nil
	}
	return "a", nil
}

// networkController is servers a and b, with Compose's docker on a; b's daemon knows appnet.
func networkController(t *testing.T, config, hashes string) (*Controller, *networkReads, networkHosts) {
	t.Helper()
	runner := &fakeCompose{config: config, hashes: hashes}
	docker := newComposeDocker()
	c, _ := composeController(t, runner, docker)
	reads := &networkReads{local: map[string]map[string]bool{"b": {"appnet": true}}}
	c.Engine = networkCluster{composeDocker: docker, reads: reads, nodes: []engine.Node{
		readyNode(netNodeA, "host-a", map[string]string{"kedgr.server": "a"}),
		readyNode(netNodeB, "host-b", map[string]string{"kedgr.server": "b"}),
	}}
	hs := networkHosts{fault: map[string]error{}, by: map[string]Host{
		"a": networkHost{docker, "a", reads},
		"b": networkHost{docker, "b", reads},
	}}
	c.Hosts = hs
	return c, reads, hs
}

// A Compose app's networks are its server's: a bridge network Compose made on b is known to b's daemon, and to neither the
// agent's nor the Swarm manager's view (4d, S35-8). So the plan reads appnet, for the network_mode and for the network
// IDs a stateful app's plan compares, with LocalNetwork on b only. The environment overlay is the Cluster's, read there once.
func TestComposeNetworksAreReadOnTheAppsServer(t *testing.T) {
	config := `{"services":{"database":{"image":"alpine:3.20","network_mode":"appnet"},"web":{"image":"alpine:3.20","networks":{"appnet":{}}}},"networks":{"appnet":{"name":"appnet","external":true},"env":{"name":"kedgr","external":true}}}`
	c, reads, _ := networkController(t, config, "database hash-0000000000000001\nweb hash-0000000000000002\n")
	m := composeApp(true)
	app := m.Apps["db"]
	app.Placement = onServer("b")
	m.Apps["db"] = app
	m.Servers = map[string]manifest.Server{"a": {SSH: "ops@a"}, "b": {SSH: "ops@b"}}
	if _, err := c.Plan(context.Background(), Actor{ID: "admin", Admin: true}, composeReq("net", composeFileOne, m)); err != nil {
		t.Fatalf("plan: %v", err)
	}
	// The overlay, then appnet as a declared network, as database's network_mode, and as web's network for the IDs a
	// stateful app's plan compares. The overlay, declared too, is not read on b, which has no task on it.
	want := []string{"cluster " + m.NetworkName(c.Environment), "b appnet", "b appnet", "b appnet"}
	if got := reads.taken(); !slices.Equal(got, want) {
		t.Errorf("network reads %q, want %q", got, want)
	}
}

// A network claim is absent only when the Cluster and every server's daemon answer 404 (4d, S35-29): a Compose network is
// local to the server that made it, so the Cluster alone cannot tell. A server that holds it, or that cannot answer, keeps
// the claim, as does a Cluster that knows it.
func TestNetworkClaimAbsentOnlyWhenEveryHostAgrees(t *testing.T) {
	claim := state.Claim{Kind: state.ClaimNetwork, Name: "appnet"}
	for _, tc := range []struct {
		name    string
		cluster bool // the Cluster knows appnet
		onB     bool // b's daemon knows appnet
		fault   error
		absent  bool
	}{
		{"b holds it", false, true, nil, false},
		{"no server holds it", false, false, nil, true},
		{"b unreachable", false, false, &engine.ServerError{Server: "b", Fault: engine.ServerUnreachable}, false},
		{"the Cluster holds it", true, false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, reads, hs := networkController(t, configOne, hashOne)
			reads.local = map[string]map[string]bool{"b": {"appnet": tc.onB}}
			reads.cluster = map[string]bool{"appnet": tc.cluster}
			if tc.fault != nil {
				hs.fault["b"] = tc.fault
			}
			gone := c.absentClaims(context.Background(), []state.Claim{claim})
			if absent := len(gone) == 1; absent != tc.absent {
				t.Fatalf("absent %v, want %v", gone, tc.absent)
			}
		})
	}
}
