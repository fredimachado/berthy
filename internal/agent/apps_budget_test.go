package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// budgetCluster's SwarmApps answers only once the caller's context has ended, as Apps does after a registered server
// stalled for the caller's whole budget: the server degrades, and Apps still answers.
type budgetCluster struct{ engine.Cluster }

func (budgetCluster) SwarmApps(ctx context.Context) ([]api.App, map[string]string, error) {
	<-ctx.Done()
	app := api.App{Ref: api.AppRef{Kind: "swarm", Name: "lab-api-web"}, ServiceID: "svc-1", Roles: []api.Role{{Name: "lab-api-web"}}}
	return []api.App{app}, map[string]string{}, nil
}

func (budgetCluster) InspectService(context.Context, string) (engine.ServiceSnapshot, error) {
	return engine.ServiceSnapshot{ID: "svc-1", Spec: []byte(`{}`)}, nil
}

// budgetHost is the agent's own server with no containers.
type budgetHost struct{ engine.Host }

func (budgetHost) ReplicaInventory(context.Context) (engine.HostReplicas, error) {
	return engine.HostReplicas{TaskContainers: map[string]string{}}, nil
}

// The apps route reads its state before the apps, so an Apps that used up the 5 s read budget still gets a managed
// inventory: the state reads do not fail on the expired context.
func TestAppsRouteReadsItsStateBeforeTheApps(t *testing.T) {
	s := openIngressStore(t)
	recordBoundRelease(t, s, "release-budget", statusManifest, []state.Binding{{App: "api", Role: "web", Name: "lab-api-web", ServiceID: "svc-1"}})
	hs, err := engine.HostsOf("a", map[string]engine.Host{"a": budgetHost{}})
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		h := NewDeploymentHandler(monitoringConfig(""), engine.Assemble(budgetCluster{}, hs), nil, &deploy.Controller{Store: s, Environment: "lab"})
		w := serveRequest(t, h, http.MethodGet, "/v1/projects/demo/environments/lab/apps", monitoringToken("a"))
		var apps []api.App
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &apps) != nil {
			t.Fatalf("apps: %d %s", w.Code, w.Body.String())
		}
		if len(apps) != 1 || apps[0].Ref != (api.AppRef{Kind: "image", Name: "api"}) || apps[0].Managed == nil || !*apps[0].Managed {
			t.Fatalf("apps %+v, want the managed app api", apps)
		}
	})
}
