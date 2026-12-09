package engine

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/nodeproto"
)

const remoteNodeID = "n2n2n2n2n2n2n2n2n2n2n2n2n"

// New gives each registered server a Host of its own, by Swarm node ID, whose requests reach that server's address and
// not the agent's Docker socket. Without registered servers there are none.
func TestNewBuildsAHostPerRegisteredServer(t *testing.T) {
	paths := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case paths <- r.URL.Path:
		default:
		}
		io.WriteString(w, `{"Name":"n2"}`) //nolint:errcheck // The client's decode determines the result.
	}))
	t.Cleanup(srv.Close)
	sock := filepath.Join(t.TempDir(), "none.sock")
	address := netip.MustParseAddrPort(srv.Listener.Addr().String())
	hs := New(sock, "a", []Remote{{NodeID: remoteNodeID, Address: address, Token: []byte("token")}}).Hosts()
	remote := hs.remotes[remoteNodeID]
	if len(hs.remotes) != 1 || remote == nil {
		t.Fatalf("remote hosts = %v, want one for %s", hs.remotes, remoteNodeID)
	}
	info, err := remote.Info(t.Context())
	if err != nil || info.Name != "n2" {
		t.Fatalf("Info through the remote host = %+v, %v", info, err)
	}
	select {
	case path := <-paths:
		if path != "/v1.44/info" {
			t.Errorf("the server saw %s, want /v1.44/info", path)
		}
	default:
		t.Error("the server saw no request")
	}
	if remotes := New(sock, "a", nil).Hosts().remotes; len(remotes) != 0 {
		t.Errorf("remote hosts without registered servers = %v", remotes)
	}
}

// nodesDocker is the agent server's fake Docker in a cluster of three nodes: the agent's n1, n2 labelled api2 and n3
// labelled api3.
func nodesDocker() *recordedDocker {
	return &recordedDocker{bodies: map[string]string{
		"/v1.44/info": `{"Swarm":{"NodeID":"n1"}}`,
		"/v1.44/nodes": `[{"ID":"n1","Description":{"Hostname":"box"}},{"ID":"n2","Spec":{"Labels":{"kedgr.server":"api2"}}},` +
			`{"ID":"n3","Spec":{"Labels":{"kedgr.server":"api3"}}}]`,
	}}
}

// The agent's own server is its daemon, with no call. Any other name is a node's, through one node list per call: a node
// without a registration is ServerUnregistered, and a name no node has is still an *UnknownServerError. Servers names every
// node, registered or not.
func TestHostOfAnUnregisteredNode(t *testing.T) {
	ctx := t.Context()
	d := nodesDocker()
	e := d.engine()
	hs := e.Hosts()
	if h, err := hs.Host(ctx, "agent"); err != nil || h != Host(e.daemon) || d.asked("/v1.44/info")+d.asked("/v1.44/nodes") != 0 {
		t.Fatalf("Host(agent) = %v, %v after %d info and %d node reads", h, err, d.asked("/v1.44/info"), d.asked("/v1.44/nodes"))
	}
	var unregistered *ServerError
	if h, err := hs.Host(ctx, "api2"); h != nil || !errors.As(err, &unregistered) || *unregistered != (ServerError{Server: "api2", Fault: ServerUnregistered}) {
		t.Fatalf("Host(api2) = %v, %v, want server api2 unregistered", h, err)
	}
	var unknown *UnknownServerError
	if h, err := hs.Host(ctx, "api9"); h != nil || !errors.As(err, &unknown) || unknown.Server != "api9" {
		t.Fatalf("Host(api9) = %v, %v, want an unknown server", h, err)
	}
	if servers, err := hs.Servers(ctx); err != nil || !slices.Equal(servers, []string{"agent", "api2", "api3"}) {
		t.Fatalf("Servers = %v, %v, want every node's name", servers, err)
	}
	if n := d.asked("/v1.44/nodes"); n != 3 {
		t.Errorf("nodes listed %d times, want once for each of api2, api9 and Servers", n)
	}
}

// A connect the node never accepts gives up after remoteConnectTimeout on its own. A raw attach measures it: it dials
// without the HTTP client, whose total timeout would end a hello at the same moment. If the dial outlives a watchdog, the
// test releases it and fails.
func TestARemoteConnectGivesUpAtTheConnectTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newPipeListener()
		h := newRemoteHost(Remote{NodeID: "n2", Token: []byte("node token")}, l.connect)
		type result struct {
			elapsed time.Duration
			err     error
		}
		done := make(chan result, 1)
		started := time.Now()
		go func() {
			out, _, _, err := h.Attach(t.Context(), "c1", false)
			if out != nil {
				out.Close() //nolint:errcheck // The attach's error determines the result.
			}
			done <- result{time.Since(started), err}
		}()
		var r result
		select {
		case r = <-done:
		case <-time.After(remoteConnectTimeout + time.Minute):
			l.Close() //nolint:errcheck // Releasing the blocked dial is all the watchdog does.
			r = <-done
			t.Fatalf("the connect still waited after %v (released: %v)", r.elapsed, r.err)
		}
		if r.err == nil || r.elapsed != remoteConnectTimeout {
			t.Fatalf("Attach = %v after %v, want an error after %v", r.err, r.elapsed, remoteConnectTimeout)
		}
	})
}

// Host of a registered server asks its node for a hello, once per call, and hands out the remote host only when the hello
// names the server's node and a protocol this agent speaks. A node that never accepts the connection is unreachable once
// the connect timeout has passed.
func TestHostChecksTheHello(t *testing.T) {
	hello := func(protocol int, node string) string {
		return fmt.Sprintf(`{"protocol":%d,"node_id":%q}`, protocol, node)
	}
	for _, tc := range []struct {
		name   string
		status int // 0: nothing serves the node, so its listener never accepts
		body   string
		fault  ServerFault // 0: the remote host
		behind bool        // the remote host of a node one protocol behind
	}{
		{"the token is refused", http.StatusUnauthorized, `{"fault":"token"}`, ServerRefused, false},
		{"another node", http.StatusOK, hello(nodeproto.Protocol, "n3"), ServerMismatch, false},
		{"protocol 0", http.StatusOK, hello(0, "n2"), ServerUnsupported, false},
		{"a newer protocol", http.StatusOK, hello(nodeproto.Protocol+1, "n2"), ServerUnsupported, false},
		{"an older protocol than the agent supports", http.StatusOK, hello(nodeproto.Protocol-2, "n2"), ServerUnsupported, false},
		{"garbage", http.StatusOK, "not a hello", ServerUnreachable, false},
		{"an unknown key", http.StatusOK, `{"protocol":1,"node_id":"n2","extra":1}`, ServerUnreachable, false},
		{"a duplicate key", http.StatusOK, `{"protocol":1,"node_id":"n2","node_id":"n2"}`, ServerUnreachable, false},
		{"another status", http.StatusInternalServerError, `{}`, ServerUnreachable, false},
		{"no fields", http.StatusOK, `{}`, ServerUnreachable, false},
		{"no node ID", http.StatusOK, `{"protocol":1}`, ServerUnreachable, false},
		{"a null node ID", http.StatusOK, `{"protocol":1,"node_id":null}`, ServerUnreachable, false},
		{"no protocol", http.StatusOK, `{"node_id":"n2"}`, ServerUnreachable, false},
		{"a null protocol", http.StatusOK, `{"protocol":null,"node_id":"n2"}`, ServerUnreachable, false},
		{"a closed port", 0, "", ServerUnreachable, false},
		{"the node", http.StatusOK, hello(nodeproto.Protocol, "n2"), 0, false},
		{"a node one protocol behind", http.StatusOK, hello(nodeproto.Protocol-1, "n2"), 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				hs := nodesDocker().engine().Hosts()
				l := newPipeListener()
				asked := make(chan string, 1)
				if tc.status != 0 {
					serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						select {
						case asked <- r.Method + " " + r.URL.RequestURI():
						default:
						}
						w.WriteHeader(tc.status)
						io.WriteString(w, tc.body) //nolint:errcheck // The agent's decode determines the result.
					}))
				}
				remote := newRemoteHost(Remote{NodeID: "n2", Token: []byte("node token")}, l.connect)
				t.Cleanup(remote.http.CloseIdleConnections)
				hs.remotes = map[string]*daemon{"n2": remote}
				started := time.Now()
				h, err := hs.Host(t.Context(), "api2")
				elapsed := time.Since(started)
				want := Host(remote)
				if tc.behind {
					want = behindNode{daemon: remote, server: "api2"}
				}
				if tc.fault == 0 {
					if err != nil || h != want {
						t.Fatalf("Host(api2) = %v, %v, want the remote host", h, err)
					}
				} else {
					var se *ServerError
					if h != nil || !errors.As(err, &se) || *se != (ServerError{Server: "api2", Fault: tc.fault}) {
						t.Fatalf("Host(api2) = %v, %v, want fault %d", h, err, tc.fault)
					}
				}
				if tc.status == 0 {
					if elapsed != 5*time.Second {
						t.Errorf("an unreachable node took %v, want the 5 s timeout", elapsed)
					}
					return
				}
				select {
				case got := <-asked:
					if got != "GET "+nodeproto.HelloPath {
						t.Errorf("the node was asked %s, want GET %s", got, nodeproto.HelloPath)
					}
				default:
					t.Error("the node was asked nothing")
				}
			})
		})
	}
}

// A node one protocol behind serves every Docker route of its protocol, so its Host stays in use, but it has neither the
// Compose endpoint nor LocalNetwork's route, which came with protocol 2. RunCompose and LocalNetwork refuse with the
// node's fixed text and send nothing, so nothing changes on the server; any other call still reaches the node.
func TestBehindNodeRefusesCompose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		hs := nodesDocker().engine().Hosts()
		l := newPipeListener()
		var mu sync.Mutex
		var asked []string
		serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			asked = append(asked, r.Method+" "+r.URL.Path)
			mu.Unlock()
			if r.URL.Path == nodeproto.HelloPath {
				fmt.Fprintf(w, `{"protocol":%d,"node_id":"n2"}`, nodeproto.Protocol-1)
				return
			}
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"no such volume"}`) //nolint:errcheck // The agent's decode determines the result.
		}))
		remote := newRemoteHost(Remote{NodeID: "n2", Token: []byte("node token")}, l.connect)
		t.Cleanup(remote.http.CloseIdleConnections)
		hs.remotes = map[string]*daemon{"n2": remote}
		h, err := hs.Host(t.Context(), "api2")
		if err != nil {
			t.Fatal(err)
		}
		const text = "server api2 runs an older kedgr node that cannot run Compose; upgrade it with kedgr setup"
		refused := func(what string, err error) {
			t.Helper()
			var se *ServerError
			if !errors.As(err, &se) || *se != (ServerError{Server: "api2", Fault: ServerBehind}) || err.Error() != text {
				t.Errorf("%s: %v, want %q", what, err, text)
			}
		}
		_, _, err = h.RunCompose(t.Context(), ComposeRun{Project: "shop-test-db", Dir: t.TempDir(), Command: ComposeDown{}, NoFiles: true})
		refused("RunCompose", err)
		_, err = h.LocalNetwork(t.Context(), "shop-test-db_default")
		refused("LocalNetwork", err)
		refused("ComposeRefusal", h.(interface{ ComposeRefusal() error }).ComposeRefusal())
		mu.Lock()
		before := slices.Clone(asked)
		mu.Unlock()
		if !slices.Equal(before, []string{"GET " + nodeproto.HelloPath}) {
			t.Errorf("the node was asked %q, want the hello alone", before)
		}
		if exists, err := h.VolumeExists(t.Context(), "shop-test-db_data"); err != nil || exists {
			t.Errorf("VolumeExists = %t, %v, want an answer from the node", exists, err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(asked) != 2 || asked[1] != "GET /v1.44/volumes/shop-test-db_data" {
			t.Errorf("the node was asked %q, want the volume read after the hello", asked)
		}
	})
}
