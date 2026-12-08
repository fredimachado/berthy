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
	}{
		{"the token is refused", http.StatusUnauthorized, `{"fault":"token"}`, ServerRefused},
		{"another node", http.StatusOK, hello(nodeproto.Protocol, "n3"), ServerMismatch},
		{"protocol 0", http.StatusOK, hello(0, "n2"), ServerUnsupported},
		{"a newer protocol", http.StatusOK, hello(nodeproto.Protocol+1, "n2"), ServerUnsupported},
		{"an older protocol than the agent supports", http.StatusOK, hello(nodeproto.Protocol-2, "n2"), ServerUnsupported},
		{"garbage", http.StatusOK, "not a hello", ServerUnreachable},
		{"an unknown key", http.StatusOK, `{"protocol":1,"node_id":"n2","extra":1}`, ServerUnreachable},
		{"a duplicate key", http.StatusOK, `{"protocol":1,"node_id":"n2","node_id":"n2"}`, ServerUnreachable},
		{"another status", http.StatusInternalServerError, `{}`, ServerUnreachable},
		{"no fields", http.StatusOK, `{}`, ServerUnreachable},
		{"no node ID", http.StatusOK, `{"protocol":1}`, ServerUnreachable},
		{"a null node ID", http.StatusOK, `{"protocol":1,"node_id":null}`, ServerUnreachable},
		{"no protocol", http.StatusOK, `{"node_id":"n2"}`, ServerUnreachable},
		{"a null protocol", http.StatusOK, `{"protocol":null,"node_id":"n2"}`, ServerUnreachable},
		{"a closed port", 0, "", ServerUnreachable},
		{"the node", http.StatusOK, hello(nodeproto.Protocol, "n2"), 0},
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
				if tc.fault == 0 {
					if err != nil || h != Host(remote) {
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
