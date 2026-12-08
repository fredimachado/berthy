package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/logctx"
)

// callerBudget is the agent's read budget for an apps request (agent readTimeout).
const callerBudget = 5 * time.Second

// A registered server whose node accepts the hello and never answers uses up the caller's whole budget. Apps reads the
// agent's own server and the cluster first, so the local apps still come back, and the stalled server degrades like any
// other failed server: no details for its replicas, its Compose replicas left out, one log line.
func TestAppsReadsLocallyFirstWhenAServerStalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := appsCluster()
		// The daemon cannot answer a caller that has given up: an expired context fails every request.
		e := fakeEngine(func(r *http.Request) (*http.Response, error) {
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			if body, ok := d.bodies[r.URL.Path]; ok {
				return response(200, body), nil
			}
			return response(404, `{}`), nil
		})
		l := newPipeListener()
		serveOn(t, l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		remote := newRemoteHost(Remote{NodeID: "n2", Token: []byte("token")}, l.connect)
		t.Cleanup(remote.http.CloseIdleConnections)
		e.Hosts().remotes = map[string]*daemon{"n2": remote}
		var log bytes.Buffer
		ctx, cancel := context.WithTimeout(logctx.With(t.Context(), slog.New(slog.NewJSONHandler(&log, nil))), callerBudget)
		defer cancel()
		started := time.Now()
		apps, err := e.Apps(ctx)
		if err != nil {
			t.Fatalf("Apps after %v: %v, want the local apps", time.Since(started), err)
		}
		want := map[string]string{"web/T1": "agent healthy 1", "web/T2": "api2 unknown -", "web/T3": "api3 unknown -", "shop/k1": "agent none 0"}
		if got := appsReplicas(apps); !maps.Equal(got, want) {
			t.Fatalf("replicas %v\nwant %v", got, want)
		}
		var record map[string]any
		if err := json.Unmarshal(log.Bytes(), &record); err != nil || record["msg"] != "server unavailable for apps" || record["server"] != "api2" {
			t.Fatalf("log %q, want one line naming api2", log.String())
		}
	})
}
