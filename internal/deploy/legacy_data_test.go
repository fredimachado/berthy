package deploy

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// legacyDataManifest was valid before the data rules: two servers, and a role that mounts a volume and names none.
func legacyDataManifest() manifest.Manifest {
	m := dockerManifest(nil)
	m.Servers = map[string]manifest.Server{"a": {SSH: "ops@10.0.0.5"}, "b": {SSH: "ops@10.0.0.6"}}
	app := m.Apps["web"]
	role := app.Roles["web"]
	role.Volumes = []string{"data:/data"}
	app.Roles = map[string]manifest.Role{"web": role}
	m.Apps["web"] = app
	return m
}

// A rollback returns to a stored release, which can come from before the data rules. A deploy of that manifest is
// refused for its data; a rollback to the release that holds it is not.
func TestARollbackReturnsToAReleaseFromBeforeTheDataRules(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "older", ActorID: "admin", Kind: "deploy", App: "web", PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(legacyDataManifest())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: "web", Digest: "sha256:" + strings.Repeat("a", 64), Manifest: raw}}); err != nil {
		t.Fatal(err)
	}
	seedRelease(t, s, "current", "sha256:"+strings.Repeat("b", 64))
	f := &boundFake{}
	c := &Controller{rolloutHold: zeroTestRolloutHold(), Engine: f, Hosts: hostOf(f), Store: s, Environment: "test"}
	admin := Actor{ID: "admin", Admin: true}
	const appData = "an app with data must name its server when the manifest lists several servers"
	deploy := Request{DeployRequest: api.DeployRequest{App: "web", Version: "sha256:" + strings.Repeat("a", 64), Manifest: legacyDataManifest()}}
	if _, err := c.Plan(ctx, admin, deploy); err == nil || !strings.Contains(err.Error(), appData) {
		t.Fatalf("deploy plan: %v, want the data problem", err)
	}
	if _, err := c.Plan(ctx, admin, Request{DeployRequest: api.DeployRequest{App: "web", Kind: "rollback"}}); err != nil {
		t.Fatalf("rollback plan: %v", err)
	}
	if got := runBound(t, s, c, Request{DeployRequest: api.DeployRequest{RequestID: "rollback", App: "web", Kind: "rollback"}}); got.State != "succeeded" {
		t.Fatalf("rollback: %s: %s", got.State, got.Err)
	}
}
