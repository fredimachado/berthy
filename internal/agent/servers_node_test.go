package agent

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/nodeproto"
)

// helloNode is a kedgr node that answers its hello with status and body, and nothing else.
func helloNode(t *testing.T, status int, body string) netip.AddrPort {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != nodeproto.HelloPath {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body) //nolint:errcheck // The agent's read determines the result.
	}))
	t.Cleanup(srv.Close)
	return netip.MustParseAddrPort(srv.Listener.Addr().String())
}

// The servers route says, for each server, how its kedgr node answers: the agent's own server has none, a registered
// node answers its hello at this protocol, refuses the token, names another node, speaks a protocol the agent does not,
// or does not answer, and a node without a registered server has none.
func TestServersRouteReportsNodeState(t *testing.T) {
	hello := func(protocol int, nodeID string) string {
		return fmt.Sprintf(`{"protocol":%d,"node_id":%q}`, protocol, nodeID)
	}
	registered := map[string]netip.AddrPort{
		"n2": helloNode(t, http.StatusOK, hello(nodeproto.Protocol, "n2")),
		"n3": helloNode(t, http.StatusUnauthorized, `{"fault":"token"}`),
		"n4": helloNode(t, http.StatusOK, hello(nodeproto.Protocol, "n9")),
		"n5": helloNode(t, http.StatusOK, hello(nodeproto.Protocol+5, "n5")),
		"n6": helloNode(t, http.StatusInternalServerError, `{}`),
	}
	nodes := []engine.Node{{ID: "n1", Hostname: "box", Role: "manager"}}
	for id, name := range map[string]string{"n2": "current", "n3": "refused", "n4": "mismatch", "n5": "unsupported", "n6": "unreachable", "n7": "unregistered"} {
		nodes = append(nodes, engine.Node{ID: id, Hostname: name, Role: "worker"})
	}
	sh, f, ids, readers := clusterRouteFile(t)
	hs, err := engine.HostsOf("box", map[string]engine.Host{"box": nodeDaemon{node: "n1"}})
	if err != nil {
		t.Fatal(err)
	}
	for id, addr := range registered {
		hs.RegisterForTest(engine.Remote{NodeID: id, Address: addr, Token: []byte("node-token")}, nil)
	}
	sh.Engine = engine.Assemble(&serverCluster{nodes: nodes}, hs)
	h := openClusterRouteHost(t, sh, f)
	w := serve(h, "GET", ids[0].APIPath()+"servers", readers[0], "")
	if w.Code != http.StatusOK {
		t.Fatalf("servers: %d %s", w.Code, w.Body.String())
	}
	got := map[string]string{}
	for _, row := range decodeServers(t, w.Body.String()) {
		got[row.Name] = row.Node
	}
	want := map[string]string{"box": "agent", "current": "current", "refused": "refused", "mismatch": "mismatch",
		"unsupported": "unsupported", "unreachable": "unreachable", "unregistered": "unregistered"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("node states %v\nwant %v", got, want)
	}
}

// A registered node one protocol behind is reported as behind. No hello can name it while the protocol is 1, so the
// mapping is checked on its own.
func TestNodeStateOneProtocolBehind(t *testing.T) {
	if got := nodeState(nodeproto.Protocol-1, nil); got != "behind" {
		t.Errorf("node state at protocol %d = %q, want behind", nodeproto.Protocol-1, got)
	}
	if got := nodeState(nodeproto.Protocol, nil); got != "current" {
		t.Errorf("node state at protocol %d = %q, want current", nodeproto.Protocol, got)
	}
}
