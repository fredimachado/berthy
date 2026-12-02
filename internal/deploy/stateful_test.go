package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"berthy/internal/api"
	"berthy/internal/engine"
	"berthy/internal/manifest"
	"berthy/internal/state"
)

// imageDB is a manifest in which app db is an image app that also carries stateful: true, which validation accepts.
func imageDB() manifest.Manifest {
	one := 1
	return manifest.Manifest{Project: "shop", Network: "berthy", Apps: map[string]manifest.App{"db": {Kind: "image", Image: "example/web", Stateful: true,
		Deploy: manifest.Deploy{DeployTimeout: testDeployTimeout, DrainTimeout: "1s"},
		Roles:  map[string]manifest.Role{"web": {Replicas: &one, Health: &manifest.Health{Test: []string{"CMD", "true"}}}}}}}
}

// deployCompose admits a deploy of app db and returns its operation once it has finished.
func deployCompose(t *testing.T, c *Controller, actor Actor, req Request) state.Operation {
	t.Helper()
	op, _, err := admit(t, c, context.Background(), actor, req)
	if err != nil {
		t.Fatal(err)
	}
	return waitOperation(t, c, op.ID)
}

// wantDropRefusal asserts err is exactly the drop refusal for app db.
func wantDropRefusal(t *testing.T, what string, err error) {
	t.Helper()
	var refusal Refusal
	if !errors.As(err, &refusal) || string(refusal) != statefulDropBlocker("db") {
		t.Fatalf("%s: error %v, want %q", what, err, statefulDropBlocker("db"))
	}
}

// wantDropFailure asserts op failed with exactly the drop refusal for app db.
func wantDropFailure(t *testing.T, what string, op state.Operation) {
	t.Helper()
	if op.State != "failed" || op.Err != statefulDropBlocker("db") {
		t.Fatalf("%s: operation %s %q, want failed %q", what, op.State, op.Err, statefulDropBlocker("db"))
	}
}

func appliedID(t *testing.T, s *state.Store) int64 {
	t.Helper()
	r, err := s.Applied(context.Background(), "db")
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func TestRefuseStatefulDropTable(t *testing.T) {
	ctx := context.Background()
	designated := openStore(t)
	raw, err := json.Marshal(composeApp(true))
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := designated.Admit(ctx, state.Admission{RequestID: "seed", ActorID: "admin", Kind: "deploy", App: "db", PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = designated.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: "db", Digest: digestOf(composeFileOne), Manifest: raw}}); err != nil {
		t.Fatal(err)
	}
	missing := composeApp(true)
	missing.Apps = map[string]manifest.App{"other": missing.Apps["db"]}
	rows := []struct {
		name     string
		manifest manifest.Manifest
		refused  bool
	}{
		{"compose and stateful", composeApp(true), false},
		{"compose without stateful", composeApp(false), true},
		{"image with stateful", imageDB(), true},
		{"app missing from the manifest", missing, true},
	}
	for _, store := range []struct {
		name       string
		s          *state.Store
		designated bool
	}{{"designated", designated, true}, {"not designated", openStore(t), false}} {
		c := &Controller{Store: store.s, Environment: "test"}
		for _, row := range rows {
			t.Run(store.name+"/"+row.name, func(t *testing.T) {
				err := c.refuseStatefulDrop(ctx, Request{DeployRequest: api.DeployRequest{App: "db", Manifest: row.manifest}})
				if store.designated && row.refused {
					wantDropRefusal(t, row.name, err)
				} else if err != nil {
					t.Fatalf("%s: error %v, want none", row.name, err)
				}
			})
		}
	}
}

func TestComposeDeployDroppingStatefulIsRefused(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	docker := newComposeDocker()
	c, s := composeController(t, runner, docker)
	ctx := context.Background()
	ci := Actor{ID: "ci"}
	if got := deployCompose(t, c, ci, composeReq("first", composeFileOne, composeApp(true))); got.State != "succeeded" {
		t.Fatalf("first deploy %s: %s", got.State, got.Err)
	}
	first := appliedID(t, s)
	docker.containers = []engine.ComposeContainer{{ID: "c1", Service: "database", ConfigHash: "hash-old-000000000000"}}
	ups := runner.upRuns()

	req := composeReq("drop", composeFileTwo, composeApp(false))
	_, err := c.Plan(ctx, ci, req)
	wantDropRefusal(t, "plan", err)
	wantDropFailure(t, "deploy", deployCompose(t, c, ci, req))

	admin := Actor{ID: "admin", Admin: true}
	req = composeReq("drop-admin", composeFileTwo, composeApp(false))
	req.AllowRecreate = true
	_, err = c.Plan(ctx, admin, req)
	wantDropRefusal(t, "admin plan with --allow-recreate", err)
	wantDropFailure(t, "admin deploy with --allow-recreate", deployCompose(t, c, admin, req))

	if runner.upRuns() != ups {
		t.Fatalf("a refused deploy ran up: %d runs, want %d", runner.upRuns(), ups)
	}
	if got := appliedID(t, s); got != first {
		t.Fatalf("applied release %d, want %d", got, first)
	}
}

func TestDesignatedAppCannotBecomeAnImageApp(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	docker := newComposeDocker()
	c, s := composeController(t, runner, docker)
	ctx := context.Background()
	admin := Actor{ID: "admin", Admin: true}
	if got := deployCompose(t, c, admin, composeReq("first", composeFileOne, composeApp(true))); got.State != "succeeded" {
		t.Fatalf("first deploy %s: %s", got.State, got.Err)
	}
	first := appliedID(t, s)

	req := Request{DeployRequest: api.DeployRequest{RequestID: "image", App: "db", Version: "sha256:" + strings.Repeat("a", 64), Manifest: imageDB()}}
	_, err := c.Plan(ctx, admin, req)
	wantDropRefusal(t, "plan", err)
	wantDropFailure(t, "deploy", deployCompose(t, c, admin, req))
	docker.mu.Lock()
	spec := docker.spec
	docker.mu.Unlock()
	if spec != nil {
		t.Fatalf("a refused deploy created a Swarm service: %s", spec)
	}
	if got := appliedID(t, s); got != first {
		t.Fatalf("applied release %d, want the Compose release %d", got, first)
	}
}

func TestComposeRollbackToAPreStatefulReleaseIsRefused(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, s := composeController(t, runner, newComposeDocker())
	ctx := context.Background()
	admin := Actor{ID: "admin", Admin: true}
	for _, tc := range []struct {
		id, file string
		stateful bool
	}{{"first", composeFileOne, false}, {"second", composeFileTwo, true}} {
		if got := deployCompose(t, c, admin, composeReq(tc.id, tc.file, composeApp(tc.stateful))); got.State != "succeeded" {
			t.Fatalf("%s: %s %s", tc.id, got.State, got.Err)
		}
	}
	second := appliedID(t, s)
	back := Request{DeployRequest: api.DeployRequest{RequestID: "back", App: "db", Kind: "rollback", Manifest: composeApp(true)}}
	dry := back
	dry.DryRun = true
	_, err := c.Plan(ctx, admin, dry)
	wantDropRefusal(t, "rollback dry run", err)
	wantDropFailure(t, "rollback", deployCompose(t, c, admin, back))
	if got := appliedID(t, s); got != second {
		t.Fatalf("applied release %d, want %d", got, second)
	}
}

func TestRollbackToAnImageReleaseOfADesignatedAppIsRefused(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, s := composeController(t, runner, newComposeDocker())
	ctx := context.Background()
	admin := Actor{ID: "admin", Admin: true}
	raw, err := json.Marshal(imageDB())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "image", ActorID: "admin", Kind: "deploy", App: "db", PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: "db", Digest: "example/web@sha256:" + strings.Repeat("a", 64), Manifest: raw}}); err != nil {
		t.Fatal(err)
	}
	if got := deployCompose(t, c, admin, composeReq("compose", composeFileOne, composeApp(true))); got.State != "succeeded" {
		t.Fatalf("compose deploy %s: %s", got.State, got.Err)
	}
	second := appliedID(t, s)
	back := Request{DeployRequest: api.DeployRequest{RequestID: "back", App: "db", Kind: "rollback", Manifest: composeApp(true)}}
	dry := back
	dry.DryRun = true
	_, err = c.Plan(ctx, admin, dry)
	wantDropRefusal(t, "rollback dry run", err)
	wantDropFailure(t, "rollback", deployCompose(t, c, admin, back))
	if got := appliedID(t, s); got != second {
		t.Fatalf("applied release %d, want %d", got, second)
	}
}

func TestAdoptingADesignatedAppAsAnImageAppIsRefused(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	c, _ := composeController(t, runner, newComposeDocker())
	admin := Actor{ID: "admin", Admin: true}
	if got := deployCompose(t, c, admin, composeReq("first", composeFileOne, composeApp(true))); got.State != "succeeded" {
		t.Fatalf("first deploy %s: %s", got.State, got.Err)
	}
	_, err := c.Plan(context.Background(), admin, Request{DeployRequest: api.DeployRequest{RequestID: "adopt", App: "db", Adopt: true, DryRun: true, Manifest: imageDB()}})
	wantDropRefusal(t, "adoption plan", err)
}

func TestStatefulDropBlockerIsPublic(t *testing.T) {
	if !PublicMessage(statefulDropBlocker("db")) {
		t.Fatalf("%q is not public", statefulDropBlocker("db"))
	}
	if PublicMessage(statefulDropBlocker("DB x")) {
		t.Fatalf("%q is public", statefulDropBlocker("DB x"))
	}
}

func TestComposeDryRunIsStableForADesignatedApp(t *testing.T) {
	runner := &fakeCompose{config: configOne, hashes: hashOne}
	docker := newComposeDocker()
	c, _ := composeController(t, runner, docker)
	ci := Actor{ID: "ci"}
	if got := deployCompose(t, c, ci, composeReq("first", composeFileOne, composeApp(true))); got.State != "succeeded" {
		t.Fatalf("first deploy %s: %s", got.State, got.Err)
	}
	docker.containers = []engine.ComposeContainer{{ID: "c1", Service: "database", ConfigHash: "hash-old-000000000000"}}
	req := composeReq("dry", composeFileTwo, composeApp(true))
	req.DryRun = true
	var plans [2][]byte
	for i := range plans {
		p, err := c.Plan(context.Background(), ci, req)
		if err != nil {
			t.Fatal(err)
		}
		if plans[i], err = json.Marshal(p); err != nil {
			t.Fatal(err)
		}
	}
	if string(plans[0]) != string(plans[1]) {
		t.Fatalf("plans differ:\n%s\n%s", plans[0], plans[1])
	}
	if !strings.Contains(string(plans[0]), "would recreate") {
		t.Fatalf("plan %s, want a recreate blocker", plans[0])
	}
}
