package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// legacyDataManifest declares a cluster of two servers (agent: true on a), and a role that mounts a volume and names none.
func legacyDataManifest() manifest.Manifest {
	m := dockerManifest(nil)
	m.Servers = map[string]manifest.Server{"a": {SSH: "ops@10.0.0.5", Address: "10.0.0.5", Agent: true}, "b": {SSH: "ops@10.0.0.6", Address: "10.0.0.6"}}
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
	const appData = "an app with data must name its server when the manifest declares a cluster of several servers"
	deploy := Request{DeployRequest: api.DeployRequest{App: "web", Version: "sha256:" + strings.Repeat("a", 64), Manifest: legacyDataManifest()}}
	var ps manifest.Problems
	if _, err := c.Plan(ctx, admin, deploy); !errors.As(err, &ps) || !slices.ContainsFunc(ps, func(p manifest.Problem) bool { return strings.Contains(p.Message, appData) }) {
		t.Fatalf("deploy plan: %v, want the data problem", err)
	}
	if _, err := c.Plan(ctx, admin, Request{DeployRequest: api.DeployRequest{App: "web", Kind: "rollback"}}); err != nil {
		t.Fatalf("rollback plan: %v", err)
	}
	if got := runBound(t, s, c, Request{DeployRequest: api.DeployRequest{RequestID: "rollback", App: "web", Kind: "rollback"}}); got.State != "succeeded" {
		t.Fatalf("rollback: %s: %s", got.State, got.Err)
	}
}

// A Compose rollback returns to a release from before the data rules: two servers, and a Compose app that names none.
// The plan, the Compose plan and the Compose run each check the manifest.
func TestAComposeRollbackReturnsToAReleaseFromBeforeTheDataRules(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	dir := t.TempDir()
	c, _ := composeControllerWithStore(t, runner, newComposeDocker(), openStoreAt(t, dir))
	ctx := context.Background()
	actor := Actor{ID: "admin", Admin: true}
	for _, tc := range []struct{ id, file string }{{"first", composeFileOne}, {"second", composeFileTwo}} {
		op, _, err := admit(t, c, ctx, actor, composeReq(tc.id, tc.file, composeApp(false)))
		if err != nil {
			t.Fatal(err)
		}
		if got := waitOperation(t, c, op.ID); got.State != "succeeded" {
			t.Fatalf("%s: %+v", tc.id, got)
		}
	}
	// The first release was stored before the data rules: its manifest lists two servers.
	legacy := composeApp(false)
	legacy.Servers = map[string]manifest.Server{"a": {SSH: "ops@10.0.0.5", Address: "10.0.0.5", Agent: true}, "b": {SSH: "ops@10.0.0.6", Address: "10.0.0.6"}}
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() }) // The store, not this handle, holds the state the test reads.
	res, err := db.Exec(`UPDATE releases SET manifest=? WHERE digest=?`, raw, composeDigest(composeFileOne))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("rewrite the first release: %d rows, %v", n, err)
	}
	if err := legacy.Validate(); err == nil {
		t.Fatal("the legacy manifest is valid as a submission")
	}
	req := Request{DeployRequest: api.DeployRequest{RequestID: "back", App: "db", Kind: "rollback", Manifest: composeApp(false)}}
	if _, err := c.Plan(ctx, actor, req); err != nil {
		t.Fatalf("plan: %v", err)
	}
	op, _, err := admit(t, c, ctx, actor, req)
	if err != nil {
		t.Fatal(err)
	}
	if got := waitOperation(t, c, op.ID); got.State != "succeeded" {
		t.Fatalf("rollback: %+v", got)
	}
}

// A schema revert reads the manifest its source deploy journaled, which can come from before the data rules.
func TestASchemaRevertReadsASourceFromBeforeTheDataRules(t *testing.T) {
	s := openStore(t)
	ctx := context.Background()
	seedDeploy(t, s, "old", "", state.Outcome{State: "succeeded", Release: releaseOf(oldImage)})
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "bad", ActorID: "admin", Kind: "deploy", App: "app", PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	legacy := revertManifest()
	legacy.Servers = map[string]manifest.Server{"a": {SSH: "ops@10.0.0.5", Address: "10.0.0.5", Agent: true}, "b": {SSH: "ops@10.0.0.6", Address: "10.0.0.6"}}
	app := legacy.Apps["app"]
	role := app.Roles["web"]
	role.Volumes = []string{"data:/data"}
	app.Roles = map[string]manifest.Role{"web": role}
	legacy.Apps["app"] = app
	if err := legacy.Validate(); err == nil {
		t.Fatal("the legacy manifest is valid as a submission")
	}
	source, err := json.Marshal(struct {
		Manifest manifest.Manifest `json:"manifest"`
		Image    string            `json:"image"`
	}{legacy, newImage})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordIntent(ctx, op.ID, state.Intent{Ordinal: 9000, Kind: "schema_source", Desired: source}); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, op.ID, state.Outcome{State: "failed", SchemaBefore: "v1", SchemaAfter: "v2"}); err != nil {
		t.Fatal(err)
	}
	revert := admitRevert(t, s)
	f := newRevertFake(s, revert.ID, []int{0, 0, 0}, "v2", "v1")
	c := &Controller{Engine: f, Hosts: hostOf(f), Store: s, Environment: "test"}
	c.execute(ctx, revert, Actor{ID: "admin", Admin: true}, Request{DeployRequest: api.DeployRequest{Kind: "rollback", App: "app", RevertSchema: true}})
	got, err := s.Operation(ctx, revert.ID)
	if err != nil || got.State != "succeeded" || got.SchemaAfter != "v1" {
		t.Fatalf("operation %+v: %v", got, err)
	}
}
