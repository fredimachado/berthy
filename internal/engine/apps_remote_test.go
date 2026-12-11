package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"

	"kedgr/internal/api"
	"kedgr/internal/logctx"
	"kedgr/internal/nodeproto"
)

// appsCluster is the agent's fake Docker in a cluster of the agent's n1, n2 (api2, registered) and n3 (api3, never
// registered). The service web has a replica on each node; the agent also runs Compose project shop's db.
func appsCluster() *recordedDocker {
	return &recordedDocker{bodies: map[string]string{
		"/v1.44/info": `{"Swarm":{"NodeID":"n1"}}`,
		"/v1.44/nodes": `[{"ID":"n1","Description":{"Hostname":"box"}},{"ID":"n2","Spec":{"Labels":{"kedgr.server":"api2"}}},` +
			`{"ID":"n3","Spec":{"Labels":{"kedgr.server":"api3"}}}]`,
		"/v1.44/containers/json": `[{"Id":"c1","Labels":{"com.docker.swarm.task.id":"T1"}},` +
			`{"Id":"k1","Image":"img","State":"running","Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"db"}}]`,
		"/v1.44/services": `[{"ID":"web-id","Spec":{"Name":"web","Mode":{"Replicated":{"Replicas":3}}}}]`,
		"/v1.44/tasks": `[{"ID":"T1","ServiceID":"web-id","NodeID":"n1","DesiredState":"running","Status":{"State":"running","ContainerStatus":{"ContainerID":"c1"}}},` +
			`{"ID":"T2","ServiceID":"web-id","NodeID":"n2","DesiredState":"running","Status":{"State":"running","ContainerStatus":{"ContainerID":"c2"}}},` +
			`{"ID":"T3","ServiceID":"web-id","NodeID":"n3","DesiredState":"running","Status":{"State":"running","ContainerStatus":{"ContainerID":"c3"}}}]`,
		"/v1.44/containers/c1/json": `{"RestartCount":1,"State":{"Health":{"Status":"healthy"}}}`,
		"/v1.44/containers/k1/json": `{"State":{}}`,
	}}
}

// api2Node is the node of api2: its hello, its containers (web's T2, shop's db with only Compose labels, and a foreign
// Compose container f9 the node refuses with 403 scope), and their inspects. A path in fail answers 500; c2, when set,
// is the answer to c2's inspect, and "404" a 404.
func api2Node(fail, c2 string) http.Handler {
	bodies := map[string]string{
		nodeproto.HelloPath: `{"protocol":1,"node_id":"n2"}`,
		"/v1.44/containers/json": `[{"Id":"c2","Labels":{"kedgr.project":"demo","kedgr.environment":"lab","com.docker.swarm.task.id":"T2"}},` +
			`{"Id":"k2","Image":"img","State":"running","Labels":{"com.docker.compose.project":"shop","com.docker.compose.service":"db"}},` +
			`{"Id":"f9","Image":"img","State":"running","Labels":{"com.docker.compose.project":"theirs","com.docker.compose.service":"db"}}]`,
		"/v1.44/containers/c2/json": `{"Id":"c2","RestartCount":4,"State":{"Health":{"Status":"healthy"}}}`,
		"/v1.44/containers/k2/json": `{"Id":"k2","State":{}}`,
	}
	if c2 != "" {
		bodies["/v1.44/containers/c2/json"] = c2
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == fail {
			http.Error(w, "{}", http.StatusInternalServerError)
			return
		}
		if r.URL.Path == "/v1.44/containers/f9/json" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"fault":"scope"}`) //nolint:errcheck // The agent's decode determines the result.
			return
		}
		body, ok := bodies[r.URL.Path]
		if body == "404" {
			http.NotFound(w, r)
			return
		}
		if !ok {
			http.Error(w, "{}", http.StatusInternalServerError)
			return
		}
		io.WriteString(w, body) //nolint:errcheck // The agent's decode determines the result.
	})
}

// appsReplicas is each replica of apps by app and task or container ID, as "server health restarts".
func appsReplicas(apps []api.App) map[string]string {
	out := map[string]string{}
	for _, a := range apps {
		for _, role := range a.Roles {
			for _, r := range role.Replicas {
				restarts := "-"
				if r.RestartCount != nil {
					restarts = strconv.Itoa(*r.RestartCount)
				}
				id := r.TaskID
				if id == "" {
					id = r.ContainerID
				}
				out[a.Ref.Name+"/"+id] = r.Server + " " + r.Health + " " + restarts
			}
		}
	}
	return out
}

// Apps reads every server with a kedgr node. A registered server that cannot be read, at its hello, its inventory or its
// inspects, leaves its Swarm replicas without details and its Compose replicas out, with one log line naming it; an
// unregistered node's replicas keep their server and no details. An inspect that is null, or names another container,
// is a failed read, never details; a container the node has no record of (404) only leaves its replica without details.
// The agent's own server failing is still Apps' error.
func TestAppsSurvivesAnUnreachableServer(t *testing.T) {
	healthy := map[string]string{"web/T1": "agent healthy 1", "web/T2": "api2 healthy 4", "web/T3": "api3 unknown -",
		"shop/k1": "agent none 0", "shop/k2": "api2 none 0"}
	degraded := map[string]string{"web/T1": "agent healthy 1", "web/T2": "api2 unknown -", "web/T3": "api3 unknown -",
		"shop/k1": "agent none 0"}
	for _, tc := range []struct {
		name   string
		listen bool   // false: api2's listener never accepts
		fail   string // the path api2's node answers 500
		c2     string // api2's answer to c2's inspect, when set
		want   map[string]string
	}{
		{"every server answers", true, "", "", healthy},
		{"api2 unreachable", false, "", "", degraded},
		{"api2's inventory fails", true, "/v1.44/containers/json", "", degraded},
		{"api2's inspect fails", true, "/v1.44/containers/c2/json", "", degraded},
		{"api2's Compose ownership inspect fails", true, "/v1.44/containers/k2/json", "", degraded},
		{"api2's inspect is null", true, "", "null", degraded},
		{"api2's inspect names another container", true, "", `{"Id":"k2","RestartCount":4,"State":{"Health":{"Status":"healthy"}}}`, degraded},
		{"api2 has no record of c2", true, "", "404", map[string]string{"web/T1": "agent healthy 1", "web/T2": "api2 unknown -",
			"web/T3": "api3 unknown -", "shop/k1": "agent none 0", "shop/k2": "api2 none 0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := appsCluster()
				e := d.engine()
				l := newPipeListener()
				if tc.listen {
					serveOn(t, l, api2Node(tc.fail, tc.c2))
				}
				remote := newRemoteHost(Remote{NodeID: "n2", Token: []byte("token")}, l.connect)
				t.Cleanup(remote.http.CloseIdleConnections)
				e.Hosts().remotes = map[string]*daemon{"n2": remote}
				var log bytes.Buffer
				ctx := logctx.With(t.Context(), slog.New(slog.NewJSONHandler(&log, nil)))
				apps, err := e.Apps(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if got := appsReplicas(apps); !maps.Equal(got, tc.want) {
					t.Fatalf("replicas %v\nwant %v", got, tc.want)
				}
				var records []map[string]any
				for dec := json.NewDecoder(&log); dec.More(); {
					var r map[string]any
					if err := dec.Decode(&r); err != nil {
						t.Fatal(err)
					}
					records = append(records, r)
				}
				if tc.listen && tc.fail == "" && (tc.c2 == "" || tc.c2 == "404") {
					if len(records) != 0 {
						t.Fatalf("log %v, want nothing", records)
					}
					return
				}
				if len(records) != 1 || records[0]["msg"] != "server unavailable for apps" || records[0]["server"] != "api2" || len(records[0]) != 4 {
					t.Fatalf("log %v, want one line naming api2", records)
				}
			})
		})
	}
	t.Run("the agent's server fails", func(t *testing.T) {
		d := appsCluster()
		delete(d.bodies, "/v1.44/containers/json")
		if apps, err := d.engine().Apps(context.Background()); err == nil || apps != nil {
			t.Fatalf("Apps = %v, %v, want the agent's error", apps, err)
		}
	})
}
