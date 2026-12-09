package engine

import (
	"io"
	"net/http"
	"testing"
	"testing/synctest"

	"kedgr/internal/nodeproto"
)

// metricsNode is a node of Swarm node nodeID that answers its hello, a host sample with 4 CPUs and one container, c9.
func metricsNode(nodeID string) http.Handler {
	bodies := map[string]string{
		nodeproto.HelloPath:      `{"protocol":1,"node_id":"` + nodeID + `"}`,
		nodeproto.HostPath:       `{"cpu_count":4,"load":[0.5]}`,
		"/v1.44/containers/json": `[{"Id":"c9","Labels":{"kedgr.project":"demo","kedgr.environment":"lab"}}]`,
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

// A registered server's metrics come from its node, after its hello: the host sample from HostPath and the containers
// through the node. A node that answers as another node gives the zero host sample and a Docker error in fixed text.
func TestRemoteMetricsReadTheServersNode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		right, wrong := newPipeListener(), newPipeListener()
		serveOn(t, right, metricsNode("n2"))
		serveOn(t, wrong, metricsNode("n9"))
		hs := &Hosts{remotes: map[string]*daemon{
			"n2": newRemoteHost(Remote{NodeID: "n2", Token: nodeToken}, right.connect),
			"n3": newRemoteHost(Remote{NodeID: "n3", Token: nodeToken}, wrong.connect),
		}}
		sources := hs.RemoteMetrics()
		if len(sources) != 2 {
			t.Fatalf("sources %v, want n2 and n3", sources)
		}
		host := sources["n2"].Host.Read(t.Context())
		if host.CPUCount == nil || *host.CPUCount != 4 || len(host.Load) != 1 {
			t.Errorf("n2 host sample %+v, want 4 CPUs and one load value", host)
		}
		refs, err := sources["n2"].Docker.Containers(t.Context())
		if err != nil || len(refs) != 1 || refs[0].ID != "c9" || refs[0].Labels["kedgr.project"] != "demo" {
			t.Errorf("n2 containers %+v, %v, want c9", refs, err)
		}
		if host := sources["n3"].Host.Read(t.Context()); host.CPUCount != nil || host.Load != nil {
			t.Errorf("n3, which answers as another node, gave the host sample %+v", host)
		}
		if refs, err := sources["n3"].Docker.Containers(t.Context()); err == nil || err.Error() != "registered server unavailable" {
			t.Errorf("n3 containers %+v, %v, want registered server unavailable", refs, err)
		}
	})
}
