package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kedgr/internal/api"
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
// creates no volume and runs no helper. The fence and its ends refuse valid requests in the phase each expects: the
// state export records no export, the inventory and the completion are not read, a retire leaves the source parked, an
// activate leaves the target parked and tells no worker, and a complete stores nothing (plan section 2.7).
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

	t.Run("fence, state export and completion", func(t *testing.T) {
		f := newApprovalFixture(t, false, nil)
		one := f.ctrl.Engine
		var changed atomic.Int32
		f.ctrl.HandoffChanged = func(context.Context) { changed.Add(1) }
		const attempt = "00112233445566ff"
		sha := strings.Repeat("a", 64)
		target := state.Handoff{Phase: state.HandoffParked, Side: state.HandoffTarget, Attempt: attempt, From: "10.0.0.1:7443", To: "10.0.0.2:7443", Since: time.Now(), SnapshotSHA256: sha}
		source := target
		source.Side, source.SnapshotSHA256 = state.HandoffSource, ""
		setRow := func(h state.Handoff) state.Handoff {
			t.Helper()
			if err := f.s.SetHandoffForTest(t.Context(), h); err != nil {
				t.Fatal(err)
			}
			return handoffRow(t, f.s)
		}
		sealOf := func(what string, w *httptest.ResponseRecorder) string {
			t.Helper()
			var got api.HandoffSealed
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || len(got.Seal) == 0 {
				t.Fatalf("%s = %d %s, want a seal", what, w.Code, w.Body)
			}
			return base64.StdEncoding.EncodeToString(got.Seal)
		}
		body := func(key, seal string) string { return `{"attempt":"` + attempt + `","` + key + `":"` + seal + `"}` }
		unchanged := func(what string, before state.Handoff) {
			t.Helper()
			if after := handoffRow(t, f.s); !reflect.DeepEqual(after, before) {
				t.Fatalf("a refused %s changed the move: %+v, want %+v", what, after, before)
			}
		}

		// A parked target seals what it holds while the cluster has one server; with two it refuses.
		setRow(target)
		inventory := sealOf("inventory", f.call("GET", "/handoff/inventory", apAdminToken, ""))
		f.ctrl.Engine = twoNodes(one)
		w := f.call("GET", "/handoff/inventory", apAdminToken, "")
		wantOneServer(t, "inventory", w.Code, w.Body.Bytes())

		// The parked source holds a recorded state export, so the inventory is one it would retire on.
		setRow(source)
		if err := f.s.RecordExport(t.Context(), attempt, state.HandoffExport{Kind: "state", SHA256: sha, Size: 1}); err != nil {
			t.Fatal(err)
		}
		before := handoffRow(t, f.s)
		exports, err := f.s.HandoffExportsForTest(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		w = f.call("GET", "/handoff/state", apAdminToken, "")
		wantOneServer(t, "state export", w.Code, w.Body.Bytes())
		if after, err := f.s.HandoffExportsForTest(t.Context()); err != nil || !reflect.DeepEqual(after, exports) {
			t.Fatalf("a refused state export recorded %+v (%v), want %+v", after, err, exports)
		}
		w = f.call("POST", "/handoff/retire", apAdminToken, body("inventory", inventory))
		wantOneServer(t, "retire", w.Code, w.Body.Bytes())
		unchanged("retire", before)
		f.ctrl.Engine = one
		receipt := sealOf("retire", f.call("POST", "/handoff/retire", apAdminToken, body("inventory", inventory)))

		// The parked target, given the source's receipt.
		before = setRow(target)
		f.ctrl.Engine = twoNodes(one)
		changed.Store(0)
		w = f.call("POST", "/handoff/activate", apAdminToken, body("receipt", receipt))
		wantOneServer(t, "activate", w.Code, w.Body.Bytes())
		unchanged("activate", before)
		if n := changed.Load(); n != 0 {
			t.Fatalf("a refused activate told the workers %d times", n)
		}
		f.ctrl.Engine = one
		if w = f.call("POST", "/handoff/activate", apAdminToken, body("receipt", receipt)); w.Code != http.StatusNoContent {
			t.Fatalf("activate on one server = %d %s", w.Code, w.Body)
		}
		// The move records no app here, so every app is done and the arrived target seals its completion.
		completion := sealOf("seal", f.call("POST", "/handoff/seal", apAdminToken, `{"attempt":"`+attempt+`"}`))
		f.ctrl.Engine = twoNodes(one)
		w = f.call("GET", "/handoff/completion", apAdminToken, "")
		wantOneServer(t, "completion", w.Code, w.Body.Bytes())

		// The moved source, given the target's completion.
		moved := source
		moved.Phase = state.HandoffMoved
		before = setRow(moved)
		w = f.call("POST", "/handoff/complete", apAdminToken, body("completion", completion))
		wantOneServer(t, "complete", w.Code, w.Body.Bytes())
		unchanged("complete", before)
		if before.Completed() {
			t.Fatal("the moved source already held a completion")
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
