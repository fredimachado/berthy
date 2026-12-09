package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"

	"kedgr/internal/deploy"
	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// errOneServer is the fixed refusal of a move on a cluster of several servers (plan section 2.7).
const errOneServer = "kedgr migrate moves an environment whose cluster has one server"

// listedNodes is a Cluster that lists n ready nodes, a cluster of n servers, and otherwise is Engine.
type listedNodes struct {
	deploy.Engine
	n int
}

func (l listedNodes) Nodes(context.Context) ([]engine.Node, error) {
	nodes := make([]engine.Node, 0, l.n)
	for i := range l.n {
		server := string(rune('a' + i))
		nodes = append(nodes, engine.Node{ID: "n-" + server, Hostname: server, State: "ready", Availability: "active",
			Labels: map[string]string{"kedgr.server": server}})
	}
	return nodes, nil
}

// twoNodes is Engine in a cluster that has grown a second server.
func twoNodes(e deploy.Engine) listedNodes { return listedNodes{Engine: e, n: 2} }

// wantOneServer asserts that a route answered the fixed refusal of a move on several servers.
func wantOneServer(t *testing.T, what string, code int, body []byte) {
	t.Helper()
	var got struct{ Code, Message string }
	if err := json.Unmarshal(body, &got); err != nil || code != http.StatusBadRequest || got.Message != errOneServer {
		t.Fatalf("%s = %d %s, want 400 %q", what, code, body, errOneServer)
	}
}

// handoffRow is the environment's move as the store holds it.
func handoffRow(t *testing.T, s *state.Store) state.Handoff {
	t.Helper()
	h, ok, err := s.Handoff(t.Context())
	if err != nil || !ok {
		t.Fatalf("handoff row %+v %v %v, want one", h, ok, err)
	}
	return h
}

// With two nodes the move's routes refuse with the fixed text before they read or write its state: a park records
// nothing and closes no worker, a resume leaves the move as it was and starts no worker, and an import or an archive
// creates no volume and runs no helper (plan section 2.7).
func TestHandoffRoutesRefuseSeveralServers(t *testing.T) {
	t.Run("park, status and resume", func(t *testing.T) {
		f := newApprovalFixture(t, false, nil)
		recordAppRelease(t, f.s, "r1", "api", monitoredManifest(""))
		one := f.ctrl.Engine
		var changed atomic.Int32
		f.ctrl.HandoffChanged = func(context.Context) { changed.Add(1) }
		f.ctrl.Engine = twoNodes(one)
		w := f.call("POST", "/handoff/park", apAdminToken, parkBody)
		wantOneServer(t, "park", w.Code, w.Body.Bytes())
		noHandoffRow(t, f.s)
		w = f.call("GET", "/handoff", apAdminToken, "")
		wantOneServer(t, "status", w.Code, w.Body.Bytes())
		w = f.call("GET", "/handoff/images", apAdminToken, "")
		wantOneServer(t, "images", w.Code, w.Body.Bytes())
		if n := changed.Load(); n != 0 {
			t.Fatalf("a refused park told the workers %d times", n)
		}
		// A move parked while the cluster had one server. The fixture's Docker cannot list containers, so the park stops.
		f.ctrl.Engine = one
		if op := f.parkAndWait(); op.State != "failed" {
			t.Fatalf("park on one server %+v, want it to fail", op)
		}
		before := handoffRow(t, f.s)
		f.ctrl.Engine = twoNodes(one)
		changed.Store(0)
		w = f.call("POST", "/handoff/resume", apAdminToken, `{"attempt":"`+before.Attempt+`"}`)
		wantOneServer(t, "resume", w.Code, w.Body.Bytes())
		if after := handoffRow(t, f.s); !reflect.DeepEqual(after, before) {
			t.Fatalf("a refused resume changed the move: %+v, want %+v", after, before)
		}
		if n := changed.Load(); n != 0 {
			t.Fatalf("a refused resume told the workers %d times", n)
		}
	})

	t.Run("import and discard on the target", func(t *testing.T) {
		f := newTransferFixture(t, state.HandoffTarget)
		f.ctrl.Engine = twoNodes(f.ctrl.Engine)
		before := handoffRow(t, f.s)
		c := startImport(t, f.h, movedVolume, `{"attempt":"`+f.attempt+`"}`, true)
		c.refused(t, "import", http.StatusBadRequest, errOneServer)
		w := f.discard(f.attempt)
		wantOneServer(t, "discard", w.Code, w.Body.Bytes())
		if _, ok := f.docker.volume(movedVolume); ok || len(f.docker.drivers()) != 0 {
			t.Fatalf("a refused import made volume %v and helpers %v", ok, f.docker.drivers())
		}
		if after := handoffRow(t, f.s); !reflect.DeepEqual(after, before) {
			t.Fatalf("a refused import changed the move: %+v, want %+v", after, before)
		}
		vols, err := f.s.HandoffVolumes(t.Context())
		if err != nil || len(vols) != 1 || vols[0].Status != "" {
			t.Fatalf("recorded volumes %+v %v, want the one not imported", vols, err)
		}
	})

	t.Run("archive on the source", func(t *testing.T) {
		f := newTransferFixture(t, state.HandoffSource)
		f.ctrl.Engine = twoNodes(f.ctrl.Engine)
		resp := f.get("/handoff/volumes/" + movedVolume + "/archive")
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		wantOneServer(t, "archive", resp.StatusCode, body)
		if n := len(f.docker.drivers()); n != 0 {
			t.Fatalf("a refused archive ran %d helpers", n)
		}
	})
}
