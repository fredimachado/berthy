package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	"kedgr/internal/engine"
	"kedgr/internal/metrics"
)

// statsHost is a host sample of one CPU.
type statsHost struct{}

func (statsHost) Read(context.Context) metrics.Host {
	n := uint64(1)
	return metrics.Host{CPUCount: &n}
}

// statsDocker runs the one container id, using mem bytes of memory.
type statsDocker struct {
	id  string
	mem uint64
}

func (d statsDocker) Containers(context.Context) ([]metrics.ContainerRef, error) {
	return []metrics.ContainerRef{{ID: d.id}}, nil
}
func (d statsDocker) Stats(context.Context, string) (metrics.RawContainer, error) {
	return metrics.RawContainer{MemoryUsage: d.mem}, nil
}

// statsCluster is the cluster of the agent's node n1, server a, and node n2, server b.
type statsCluster struct{ engine.Cluster }

func (statsCluster) Nodes(context.Context) ([]engine.Node, error) {
	return []engine.Node{{ID: "n1", Hostname: "a"}, {ID: "n2", Hostname: "b"}}, nil
}

// The stats route lists the containers of every server: the agent's collector gives a's, and the collector of the
// registered server on node n2 gives b's. Each row names its server; the host section stays the agent's.
func TestStatsListRemoteContainers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer synctest.Wait()
		defer cancel()
		agentCol := metrics.New(statsHost{}, statsDocker{id: "c-a", mem: 10})
		remote := map[string]*metrics.Collector{"n2": metrics.New(statsHost{}, statsDocker{id: "c-b", mem: 20})}
		go agentCol.Run(ctx)
		go remote["n2"].Run(ctx)
		synctest.Wait()
		hs, err := engine.HostsOf("a", map[string]engine.Host{"a": nodeDaemon{node: "n1"}})
		if err != nil {
			t.Fatal(err)
		}
		h := newDeploymentHandler(monitoringConfig(""), engine.Assemble(statsCluster{}, hs), agentCol, nil, nil, nil, nil, newLimits(), nil, nil, remote)
		w := serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/stats", monitoringToken("a"))
		var sample metrics.Sample
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &sample) != nil {
			t.Fatalf("stats: %d %s", w.Code, w.Body.String())
		}
		got := map[string]string{}
		for _, c := range sample.Containers {
			got[c.ID] = c.Server
		}
		if len(got) != 2 || got["c-a"] != "a" || got["c-b"] != "b" {
			t.Errorf("rows by server %v, want c-a on a and c-b on b", got)
		}
		if sample.Host.CPUCount == nil || *sample.Host.CPUCount != 1 {
			t.Errorf("host %+v, want the agent's", sample.Host)
		}
		if !sample.ContainersFresh {
			t.Error("the sample is not fresh, want fresh: every collector read every container")
		}
	})
}

// failingDocker is b's Docker: its listing fails, or else its one container c-b gives no stats.
type failingDocker struct{ listing bool }

func (d failingDocker) Containers(context.Context) ([]metrics.ContainerRef, error) {
	if d.listing {
		return nil, errors.New("listing failed")
	}
	return []metrics.ContainerRef{{ID: "c-b"}}, nil
}
func (failingDocker) Stats(context.Context, string) (metrics.RawContainer, error) {
	return metrics.RawContainer{}, errors.New("stats failed")
}

// A merged sample is fresh only when every collector in it is: a registered server whose listing failed, or one of
// whose rows failed, makes the stats snapshot and the watch stream's event not fresh, though the agent's own are.
func TestStatsFreshOnlyWhenEveryServerIs(t *testing.T) {
	for name, docker := range map[string]failingDocker{"listing": {listing: true}, "row": {}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer synctest.Wait()
				defer cancel()
				agentCol := metrics.New(statsHost{}, statsDocker{id: "c-a", mem: 10})
				remote := map[string]*metrics.Collector{"n2": metrics.New(statsHost{}, docker)}
				go agentCol.Run(ctx)
				go remote["n2"].Run(ctx)
				synctest.Wait()
				if s, _ := agentCol.Latest(); !s.ContainersFresh {
					t.Fatal("the agent's own sample is not fresh")
				}
				hs, err := engine.HostsOf("a", map[string]engine.Host{"a": nodeDaemon{node: "n1"}})
				if err != nil {
					t.Fatal(err)
				}
				h := newDeploymentHandler(monitoringConfig(""), engine.Assemble(statsCluster{}, hs), agentCol, nil, nil, nil, nil, newLimits(), nil, nil, remote)
				path := "/v1/projects/demo/environments/lab/stats"
				w := serveRequest(t, h, http.MethodGet, path, monitoringToken("a"))
				var snapshot metrics.Sample
				if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil {
					t.Fatalf("stats: %d %s", w.Code, w.Body.String())
				}
				if snapshot.ContainersFresh {
					t.Error("the snapshot is fresh, want not fresh")
				}

				watchCtx, stop := context.WithCancel(ctx)
				r := httptest.NewRequest(http.MethodGet, path+"?watch=1", nil).WithContext(watchCtx)
				r.Header.Set("Authorization", "Bearer "+monitoringToken("a"))
				fw := &flushRecorder{ResponseRecorder: httptest.NewRecorder(), flushed: make(chan struct{}, 1)}
				done := make(chan struct{})
				go func() { h.ServeHTTP(fw, r); close(done) }()
				synctest.Wait()
				stop()
				<-done
				event, _, ok := strings.Cut(fw.Body.String(), "\n\n")
				var streamed metrics.Sample
				if !ok || json.Unmarshal([]byte(strings.TrimPrefix(event, "event: stats\ndata: ")), &streamed) != nil {
					t.Fatalf("stream: %q", fw.Body.String())
				}
				if streamed.ContainersFresh {
					t.Error("the streamed sample is fresh, want not fresh")
				}
			})
		})
	}
}
