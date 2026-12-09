package engine

import (
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"kedgr/internal/nodeproto"
)

// A Resolver keeps a server's failed lookup for the rest of the request: the second lookup gets the same fault without
// a second hello.
func TestAResolverKeepsAFailedLookup(t *testing.T) {
	d := appsCluster()
	e := d.engine()
	var hellos atomic.Int32
	l := newPipeListener()
	serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hellos.Add(1)
		fmt.Fprintf(w, `{"protocol":%d,"node_id":"another"}`, nodeproto.Protocol)
	}))
	remote := newRemoteHost(Remote{NodeID: "n2", Token: []byte("token")}, l.connect)
	t.Cleanup(remote.http.CloseIdleConnections)
	e.Hosts().remotes = map[string]*daemon{"n2": remote}
	r := e.Hosts().Resolver()
	for range 2 {
		var fault *ServerError
		if _, err := r.Host(t.Context(), "api2"); !errors.As(err, &fault) || fault.Fault != ServerMismatch {
			t.Fatalf("lookup: %v, want the mismatch", err)
		}
	}
	if n := hellos.Load(); n != 1 {
		t.Errorf("%d hellos, want 1", n)
	}
}
