package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/logctx"
	"kedgr/internal/nodeproto"
)

// callerBudget is the agent's read budget for an apps request (agent readTimeout).
const callerBudget = 5 * time.Second

// api3Node is the node of api3: its hello, its containers (web's T3 and shop's db), and their inspects.
func api3Node() http.Handler {
	bodies := map[string]string{
		nodeproto.HelloPath: `{"protocol":1,"node_id":"n3"}`,
		"/v1.44/containers/json": `[{"Id":"c3","Labels":{"com.docker.swarm.task.id":"T3"}},` +
			`{"Id":"k3","Image":"img","State":"running","Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"db"}}]`,
		"/v1.44/containers/c3/json": `{"Id":"c3","RestartCount":2,"State":{"Health":{"Status":"healthy"}}}`,
		"/v1.44/containers/k3/json": `{"Id":"k3","State":{}}`,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.Error(w, "{}", http.StatusInternalServerError)
			return
		}
		io.WriteString(w, body) //nolint:errcheck // The agent's decode determines the result.
	})
}

// Each registered server is read on its own: api2, whose node never answers, uses up its own share of the budget, and
// api3, which answers, still gives its Compose replica and its details. api3 answers its hello only once api2's hello
// is waiting, so the two lookups must run at once. Apps then returns with time left in the caller's budget for the
// reads that follow it.
func TestAppsReadsEachServerOnItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := appsCluster()
		e := fakeEngine(func(r *http.Request) (*http.Response, error) {
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			if body, ok := d.bodies[r.URL.Path]; ok {
				return response(200, body), nil
			}
			return response(404, `{}`), nil
		})
		stalled, answering := newPipeListener(), newPipeListener()
		waiting, wait := make(chan struct{}), sync.Once{}
		serveOn(t, stalled, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == nodeproto.HelloPath {
				wait.Do(func() { close(waiting) })
			}
			<-r.Context().Done()
		}))
		api3 := api3Node()
		serveOn(t, answering, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == nodeproto.HelloPath {
				select {
				case <-waiting:
				case <-r.Context().Done():
					return
				}
			}
			api3.ServeHTTP(w, r)
		}))
		n2 := newRemoteHost(Remote{NodeID: "n2", Token: []byte("token")}, stalled.connect)
		n3 := newRemoteHost(Remote{NodeID: "n3", Token: []byte("token")}, answering.connect)
		t.Cleanup(n2.http.CloseIdleConnections)
		t.Cleanup(n3.http.CloseIdleConnections)
		e.Hosts().remotes = map[string]*daemon{"n2": n2, "n3": n3}
		ctx, cancel := context.WithTimeout(t.Context(), callerBudget)
		defer cancel()
		apps, err := e.Apps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"web/T1": "agent healthy 1", "web/T2": "api2 unknown -", "web/T3": "api3 healthy 2",
			"shop/k1": "agent none 0", "shop/k3": "api3 none 0"}
		if got := appsReplicas(apps); !maps.Equal(got, want) {
			t.Fatalf("replicas %v\nwant %v", got, want)
		}
		if ctx.Err() != nil {
			t.Fatal("Apps used up the caller's whole budget")
		}
	})
}

// A registered server whose node accepts the hello and never answers uses up its share of the caller's budget. Apps
// reads the agent's own server and the cluster first, so the local apps still come back, and the stalled server degrades like any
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
