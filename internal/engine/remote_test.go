package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"testing"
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
