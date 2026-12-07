package deploy

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/api"
)

// A controller has Docker only as a cluster together with the hosts of its servers. With the cluster and no hosts, an
// operation refuses as Docker unavailable before it changes or waits on anything; it never reads the missing hosts as a
// cluster without tasks.

func TestRestartWithoutHostsRefusesBeforeAnyUpdate(t *testing.T) {
	c, f := runtimeSwarmFixtureWithStore(t, openDurableStore(t))
	c.Hosts = nil
	restart := admitSwarmRuntime(t, f, "restart")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		out := c.runOperation(t.Context(), restart, Actor{}, Request{DeployRequest: api.DeployRequest{Kind: "restart", App: "app"}})
		if out.State != "failed" || out.Err != "operation preflight failed" || f.updates != 0 {
			t.Fatalf("restart without hosts = %s: %s after %d service updates; want a refusal before any", out.State, out.Err, f.updates)
		}
		if waited := time.Since(start); waited != 0 {
			t.Fatalf("restart without hosts refused after %v; want at once", waited)
		}
	})
}

func TestWaitWithoutHostsRefusesAtOnce(t *testing.T) {
	c, f := runtimeSwarmFixtureWithStore(t, openDurableStore(t))
	// The role runs one task of the service's current generation, healthy on its host: only the missing hosts keep it from
	// being ready.
	f.op = "gen"
	f.spec = json.RawMessage(`{"Name":"app-web","TaskTemplate":{"ContainerSpec":{"Image":"example/app:tag","Labels":{"kedgr.operation":"gen"}}},"Mode":{"Replicated":{"Replicas":1}}}`)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
		defer cancel()
		if err := c.Wait(ctx, "app", ""); err != nil {
			t.Fatalf("wait with hosts: %v", err)
		}
		c.Hosts = nil
		start := time.Now()
		err := c.Wait(ctx, "app", "")
		if err == nil || err.Error() != "managed app unavailable" {
			t.Fatalf("wait without hosts = %v; want managed app unavailable", err)
		}
		if waited := time.Since(start); waited != 0 {
			t.Fatalf("wait without hosts refused after %v; want at once, not at the deadline", waited)
		}
	})
}

func TestIngressStatusWithoutHostsIsDockerUnavailable(t *testing.T) {
	f := newIngressFixture(t)
	ctx := context.Background()
	seedDeployed(t, f.store, "api", apiBinding())
	if op := f.run(Request{DeployRequest: api.DeployRequest{RequestID: "apply", Kind: "ingress", Manifest: ingressManifest(t, "")}}); op.State != "succeeded" {
		t.Fatalf("apply %s: %s", op.State, op.Err)
	}
	f.ctrl.Hosts = nil
	status, err := f.ctrl.IngressStatus(ctx)
	if err == nil || err.Error() != "Docker unavailable" {
		t.Fatalf("ingress status without hosts = %+v, %v; want Docker unavailable", status, err)
	}
}
