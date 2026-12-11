package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/engine"
	"kedgr/internal/logctx"
	"kedgr/internal/metrics"
	"kedgr/internal/node"
	"kedgr/internal/nodeproto"
	"kedgr/internal/scope"
)

// The containers on the registered server s2 (node n2): Kedgr's replica of web, Kedgr's container of another environment,
// and two that are not Kedgr's at all, a Swarm task's container and a Compose container.
const (
	kedgrReplica = "c2"
	otherEnv     = "o1"
	foreignTask  = "f1"
	foreignCmp   = "fc"
)

// pathLog records the path of every request a handler is asked.
type pathLog struct {
	mu    sync.Mutex
	paths []string
}

func (l *pathLog) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.paths = append(l.paths, r.URL.Path)
		l.mu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func (l *pathLog) asked(path string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Contains(l.paths, path)
}

// foreignDocker is s2's Docker behind its kedgr node.
func foreignDocker(w http.ResponseWriter, r *http.Request) {
	scoped := func(project string, more string) string {
		return `"kedgr.project":"` + project + `","kedgr.environment":"lab"` + more
	}
	labels := map[string]string{
		kedgrReplica: `{` + scoped("demo", `,"com.docker.swarm.task.id":"T2"`) + `}`,
		otherEnv:     `{` + scoped("shop", "") + `}`,
		foreignTask:  `{"com.docker.swarm.task.id":"T9"}`,
		foreignCmp:   `{"com.docker.compose.project":"theirs","com.docker.compose.service":"db"}`,
	}
	switch path := r.URL.Path; {
	case path == "/v1.44/info":
		io.WriteString(w, `{"Swarm":{"NodeID":"n2"}}`) //nolint:errcheck // The node's decode determines the result.
	case path == "/v1.44/containers/json":
		var list []string
		for _, id := range []string{kedgrReplica, otherEnv, foreignTask, foreignCmp} {
			list = append(list, `{"Id":"`+id+`","Image":"img","State":"running","Labels":`+labels[id]+`}`)
		}
		io.WriteString(w, "["+strings.Join(list, ",")+"]") //nolint:errcheck // The agent's decode determines the result.
	case strings.HasSuffix(path, "/json") && strings.HasPrefix(path, "/v1.44/containers/"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/v1.44/containers/"), "/json")
		if labels[id] == "" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"Id":"`+id+`","RestartCount":3,"Config":{"Labels":`+labels[id]+`},"State":{"Health":{"Status":"healthy"}}}`) //nolint:errcheck // The agent's decode determines the result.
	case path == "/v1.44/containers/"+kedgrReplica+"/stats":
		io.WriteString(w, `{"cpu_stats":{"cpu_usage":{"total_usage":10},"system_cpu_usage":100,"online_cpus":1},"memory_stats":{"usage":20,"limit":100}}`) //nolint:errcheck // The agent's decode determines the result.
	default:
		http.Error(w, "{}", http.StatusInternalServerError)
	}
}

// foreignCluster is the agent's node n1 (server box) and n2 (server s2), and the Swarm tasks on n2: web's T2 in Kedgr's
// replica, and T9 of a service that is not Kedgr's.
type foreignCluster struct{ engine.Cluster }

func (foreignCluster) Nodes(context.Context) ([]engine.Node, error) {
	return []engine.Node{{ID: "n1", Hostname: "box"}, {ID: "n2", Hostname: "s2"}}, nil
}

func (foreignCluster) SwarmApps(context.Context) ([]api.App, map[string]string, error) {
	app := func(name, task, container string) api.App {
		r := api.Replica{TaskID: task, ContainerID: container, State: "running", Health: "unknown"}
		return api.App{Ref: api.AppRef{Kind: "swarm", Name: name}, Roles: []api.Role{{Name: name, Running: 1, Replicas: []api.Replica{r}}}}
	}
	return []api.App{app("web", "T2", kedgrReplica), app("theirs", "T9", foreignTask)}, map[string]string{"T2": "n2", "T9": "n2"}, nil
}

// emptyDaemon is the agent's own server, which runs nothing.
type emptyDaemon struct{ nodeDaemon }

func (emptyDaemon) ReplicaInventory(context.Context) (engine.HostReplicas, error) {
	return engine.HostReplicas{TaskContainers: map[string]string{}}, nil
}
func (emptyDaemon) FillReplicaDetails(context.Context, []*api.Replica) error { return nil }

// foreignEngine is the agent's engine with s2 registered, reached through a real kedgr node over foreignDocker. asked
// records every request the agent sends the node.
func foreignEngine(t *testing.T, asked *pathLog) *engine.Engine {
	t.Helper()
	return remoteEngine(t, asked, http.HandlerFunc(foreignDocker))
}

// remoteEngine is foreignEngine with s2's Docker served by docker.
func remoteEngine(t *testing.T, asked *pathLog, docker http.Handler) *engine.Engine {
	t.Helper()
	dockerSrv := httptest.NewServer(docker)
	t.Cleanup(dockerSrv.Close)
	allow, err := nodeproto.NewAllowlist(nodeproto.Routes)
	if err != nil {
		t.Fatal(err)
	}
	token := make([]byte, 32)
	rand.Read(token) //nolint:errcheck // crypto/rand.Read never fails.
	dial := func(address string) func(context.Context) (net.Conn, error) {
		return func(ctx context.Context) (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, "tcp", address) }
	}
	f := node.File{Listen: "127.0.0.1:7711", TokenDigest: nodeproto.TokenDigest(token)}
	handler, err := node.Handler(f, allow, dial(dockerSrv.Listener.Addr().String()), statsHost{}, engine.Compose{}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(asked.record(handler))
	t.Cleanup(srv.Close)
	hs, err := engine.HostsOf("box", map[string]engine.Host{"box": emptyDaemon{nodeDaemon{node: "n1"}}})
	if err != nil {
		t.Fatal(err)
	}
	hs.RegisterForTest(engine.Remote{NodeID: "n2", Token: token}, dial(srv.Listener.Addr().String()))
	return engine.Assemble(foreignCluster{}, hs)
}

// A Kedgr replica on a registered server whose inspect Docker fails is a failed read of that server, not a container that
// is not Kedgr's: Apps reports s2 unavailable and the replica's details unknown, rather than dropping them in silence.
func TestAFailedInspectOnARegisteredServerIsAFailedRead(t *testing.T) {
	e := remoteEngine(t, &pathLog{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1.44/containers/"+kedgrReplica+"/json" {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
			return
		}
		foreignDocker(w, r)
	}))
	var log bytes.Buffer
	ctx, cancel := context.WithTimeout(logctx.With(t.Context(), slog.New(slog.NewJSONHandler(&log, nil))), time.Minute)
	defer cancel()
	apps, err := e.Apps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range apps {
		for _, role := range a.Roles {
			for _, r := range role.Replicas {
				if r.ContainerID == kedgrReplica && (r.Health != "unknown" || r.RestartCount != nil) {
					t.Errorf("replica %s: health %s, restarts %v; want unknown details", kedgrReplica, r.Health, r.RestartCount)
				}
			}
		}
	}
	if !strings.Contains(log.String(), "server unavailable") {
		t.Errorf("s2 was not reported unavailable: %s", log.String())
	}
}

// Containers that are not Kedgr's on a registered server, which its node refuses to show, cost the server nothing: Apps
// keeps the details of Kedgr's replica there and does not report the server failed, lists no foreign Compose app, and the
// stats of the environment are fresh. The agent never asks for the stats of a container without Kedgr's scope labels, and a
// failed row of another environment does not make this environment's stats stale.
func TestForeignContainersOnARegisteredServer(t *testing.T) {
	t.Run("apps", func(t *testing.T) {
		e := foreignEngine(t, &pathLog{})
		var log bytes.Buffer
		ctx, cancel := context.WithTimeout(logctx.With(t.Context(), slog.New(slog.NewJSONHandler(&log, nil))), time.Minute)
		defer cancel()
		apps, err := e.Apps(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, a := range apps {
			for _, role := range a.Roles {
				for _, r := range role.Replicas {
					restarts := "-"
					if r.RestartCount != nil {
						restarts = strconv.Itoa(*r.RestartCount)
					}
					got[a.Ref.Kind+":"+a.Ref.Name+"/"+r.TaskID+r.ContainerID] = r.Server + " " + r.Health + " " + restarts
				}
			}
		}
		// The foreign Compose container is no app, and o1 carries no Compose labels, so it is none either.
		want := map[string]string{"swarm:web/T2" + kedgrReplica: "s2 healthy 3", "swarm:theirs/T9" + foreignTask: "s2 unknown -"}
		if len(got) != len(want) {
			t.Errorf("replicas %v, want %v", got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Errorf("replica %s: %q, want %q (all %v)", k, got[k], v, got)
			}
		}
		if strings.Contains(log.String(), "server unavailable") {
			t.Errorf("s2 was reported unavailable: %s", log.String())
		}
	})
	t.Run("stats", func(t *testing.T) {
		asked := &pathLog{}
		e := foreignEngine(t, asked)
		ctx, cancel := context.WithCancel(t.Context())
		var running sync.WaitGroup
		defer running.Wait()
		defer cancel()
		collect := func(c *metrics.Collector) {
			first, unsubscribe := c.Subscribe()
			defer unsubscribe()
			running.Go(func() { c.Run(ctx) })
			select {
			case <-first:
			case <-time.After(time.Minute):
				t.Fatal("no sample within a minute")
			}
		}
		agentCol := metrics.New(statsHost{}, statsDocker{id: "c-a", mem: 10})
		collect(agentCol)
		remote := map[string]*metrics.Collector{}
		for nodeID, m := range e.Hosts().RemoteMetrics() {
			remote[nodeID] = metrics.New(m.Host, m.Docker)
			collect(remote[nodeID])
		}
		lab := scope.ID{Project: "demo", Environment: "lab"}
		keep := func() func(map[string]string) bool { return lab.Owns }
		h := newDeploymentHandler(monitoringConfig(""), e, agentCol, nil, nil, nil, nil, newLimits(), keep, nil, remote)
		w := serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/stats", monitoringToken("a"))
		var sample metrics.Sample
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &sample) != nil {
			t.Fatalf("stats: %d %s", w.Code, w.Body.String())
		}
		if len(sample.Containers) != 1 || sample.Containers[0].ID != kedgrReplica || sample.Containers[0].Server != "s2" || sample.Containers[0].Error != "" {
			t.Errorf("rows %+v, want only %s on s2", sample.Containers, kedgrReplica)
		}
		if !sample.ContainersFresh {
			t.Error("the stats are not fresh")
		}
		for _, id := range []string{foreignTask, foreignCmp} {
			if asked.asked("/v1.44/containers/" + id + "/stats") {
				t.Errorf("the agent asked for the stats of %s, which is not Kedgr's", id)
			}
		}
	})
}
