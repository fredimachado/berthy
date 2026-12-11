package engine

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"
)

// OwnNode reads the node of the manager's own daemon, and UpdateNode sends the spec at its version. Swarm's exact
// out-of-sequence refusal is ErrNodeVersionConflict; any other refusal keeps its status.
func TestOwnNodeAndItsUpdate(t *testing.T) {
	const refusal = `{"message":"rpc error: code = Unknown desc = update out of sequence"}`
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		conflict bool
	}{
		{"accepted", 200, ``, false},
		{"exact refusal", 500, refusal, true},
		{"other server error", 500, `{"message":"internal error"}`, false},
		{"different HTTP status", 503, refusal, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []string
			e := fakeEngine(func(r *http.Request) (*http.Response, error) {
				sent = append(sent, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
				switch r.Method + " " + r.URL.Path {
				case "GET /v1.44/info":
					return response(200, `{"Swarm":{"NodeID":"abc123"}}`), nil
				case "GET /v1.44/nodes/abc123":
					return response(200, `{"ID":"abc123","Version":{"Index":42},"Spec":{"Labels":{"a":"b"},"Role":"manager"}}`), nil
				case "POST /v1.44/nodes/abc123/update":
					return response(tc.status, tc.body), nil
				}
				return response(404, `{}`), nil
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			node, err := e.OwnNode(ctx)
			if err != nil || node.ID != "abc123" || node.Version != 42 || string(node.Spec) != `{"Labels":{"a":"b"},"Role":"manager"}` {
				t.Fatalf("OwnNode = %+v, %v", node, err)
			}
			err = e.UpdateNode(ctx, node.ID, node.Version, node.Spec)
			if want := "POST /v1.44/nodes/abc123/update?version=42"; sent[len(sent)-1] != want {
				t.Fatalf("sent %q, want %q last", sent, want)
			}
			if errors.Is(err, ErrNodeVersionConflict) != tc.conflict || (tc.status == 200) != (err == nil) {
				t.Fatalf("UpdateNode error = %v", err)
			}
			var status *StatusError
			if tc.status != 200 && !tc.conflict && (!errors.As(err, &status) || status.Code != tc.status) {
				t.Fatalf("UpdateNode error = %v, want HTTP status %d", err, tc.status)
			}
		})
	}
}

func TestInspectNodeAndRemoveNode(t *testing.T) {
	var sent []string
	e := fakeEngine(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.Method+" "+r.URL.RequestURI())
		switch r.Method + " " + r.URL.Path {
		case "GET /v1.44/nodes/worker1":
			return response(200, `{"ID":"worker1","Version":{"Index":7},"Spec":{"Availability":"active","Role":"worker"}}`), nil
		case "DELETE /v1.44/nodes/worker1":
			return response(200, ``), nil
		}
		return response(404, `{}`), nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	snap, err := e.InspectNode(ctx, "worker1")
	if err != nil || snap.ID != "worker1" || snap.Version != 7 || string(snap.Spec) != `{"Availability":"active","Role":"worker"}` {
		t.Fatalf("InspectNode = %+v, %v", snap, err)
	}
	if err := e.RemoveNode(ctx, "worker1"); err != nil {
		t.Fatalf("RemoveNode: %v", err)
	}
	if len(sent) != 2 || sent[0] != "GET /v1.44/nodes/worker1" || sent[1] != "DELETE /v1.44/nodes/worker1" {
		t.Fatalf("sent = %q, want GET then non-force DELETE", sent)
	}
}
