package deploy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/api"

	"kedgr/internal/engine"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// The text of each refusal that keeps an app's data on the server that holds it.
const (
	movedData        = "app web keeps its data on server a; moving it to b is not supported. Back up its volumes, remove the app with its volumes, then deploy it on b and restore"
	unlabelledHere   = `app web: volume proj-test_data on server b was not created by Kedgr and may hold data; Kedgr will not mount it. Give the app's volume a new name in the manifest and copy the data into it by hand; see "Copy an unlabelled volume into a Kedgr volume" in the user guide`
	unlabelledThere  = `app web: volume proj-test_data on server d was not created by Kedgr and may hold this app's data; Kedgr will not place the app on b. Give the app's volume a new name in the manifest and copy the data into it by hand; see "Copy an unlabelled volume into a Kedgr volume" in the user guide`
	movedComposeData = "app db keeps its data on server a; moving it to b is not supported. Back up its volumes, remove the app with its volumes, then deploy it on b and restore"
)

// In a cluster of several servers, a deploy never moves an app's data to another server than the one that holds it.
// An image role asks every server whether its volume exists: a yes on another server, or an unlabelled volume there that
// may be this role's data from before placement, refuses the deploy, as does a server that cannot answer. An unlabelled
// volume on the proposed server is never mounted. Each refusal comes before any change. A Compose app keeps the server of
// its applied release, or the agent's server when that release named none.
func TestDataDoesNotMove(t *testing.T) {
	for _, tc := range []struct {
		name    string
		volume  string
		volumes map[string]map[string]string
		fault   map[string]error
		refuse  string
	}{
		{name: "the volume on another server", volume: "data:/data", volumes: map[string]map[string]string{"a": {"proj-test_data": "yes"}}, refuse: movedData},
		{name: "the volume nowhere", volume: "data:/data"},
		{name: "the volume on the proposed server", volume: "data:/data", volumes: map[string]map[string]string{"b": {"proj-test_data": "yes"}}},
		{name: "a server that cannot answer", volume: "data:/data", fault: map[string]error{"c": &engine.ServerError{Server: "c", Fault: engine.ServerUnreachable}}, refuse: "server c is unreachable"},
		{name: "an unlabelled volume on the proposed server", volume: "data:/data", volumes: map[string]map[string]string{"b": {"proj-test_data": "unlabelled"}}, refuse: unlabelledHere},
		// The upgrade case: a role deployed before placement, with no placement, had Swarm create its volume on worker d,
		// unlabelled. Pinned now to b, it is refused, and renaming the volume in the manifest ends the refusal.
		{name: "an unlabelled volume on another server", volume: "data:/data", volumes: map[string]map[string]string{"d": {"proj-test_data": "unlabelled"}}, refuse: unlabelledThere},
		{name: "the volume renamed", volume: "data2:/data", volumes: map[string]map[string]string{"d": {"proj-test_data": "unlabelled"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, e, hs := placementCluster(t)
			hs.volumes = tc.volumes
			for s, err := range tc.fault {
				hs.faults[s] = err
			}
			planErr, state, opErr := deployPlaced(t, c, "placed", placedManifest(onServer("b"), true, tc.volume))
			if tc.refuse == "" {
				if planErr != nil || state != "succeeded" {
					t.Fatalf("plan %v, deploy %s %q, want it to pass", planErr, state, opErr)
				}
				return
			}
			if planErr == nil || planErr.Error() != tc.refuse || !PublicMessage(tc.refuse) {
				t.Errorf("plan: %v, want %q", planErr, tc.refuse)
			}
			if state != "failed" || opErr != tc.refuse {
				t.Errorf("deploy %s %q, want failed %q", state, opErr, tc.refuse)
			}
			if got := e.changes(); len(got) != 0 {
				t.Errorf("the refused deploy made changes: %q", got)
			}
		})
	}

	t.Run("one node", func(t *testing.T) {
		c, e, hs := placementCluster(t)
		e.nodes = e.nodes[:1]
		hs.volumes = map[string]map[string]string{"b": {"proj-test_data": "yes"}}
		if planErr, state, opErr := deployPlaced(t, c, "one", placedManifest(onServer("a"), true, "data:/data")); planErr != nil || state != "succeeded" {
			t.Fatalf("plan %v, deploy %s %q", planErr, state, opErr)
		}
		if len(e.volumeQueries) != 0 {
			t.Fatalf("a cluster of one node asked for volumes: %q", e.volumeQueries)
		}
	})

	for _, tc := range []struct {
		name    string
		applied *manifest.Placement
		refuse  string
	}{
		{"applied with no placement", nil, movedComposeData},
		{"applied on the proposed server", onServer("b"), ""},
	} {
		t.Run("compose "+tc.name, func(t *testing.T) {
			c, _, _ := placementCluster(t)
			seedComposeRelease(t, c.Store, placedCompose(tc.applied))
			err := c.checkPlacement(context.Background(), placedCompose(onServer("b")), []string{"db"})
			if tc.refuse == "" && err != nil || tc.refuse != "" && (err == nil || err.Error() != tc.refuse || !PublicMessage(tc.refuse)) {
				t.Fatalf("check: %v, want %q", err, tc.refuse)
			}
		})
	}
	t.Run("compose never applied", func(t *testing.T) {
		c, _, _ := placementCluster(t)
		if err := c.checkPlacement(context.Background(), placedCompose(onServer("b")), []string{"db"}); err != nil {
			t.Fatalf("check: %v", err)
		}
	})
}

// A plan of a placed role comes out byte-identical when it is re-planned at approval, even after every node rejoined the
// cluster under a new ID and in another order: the plan names servers and labels, never node IDs, and so does the
// service's constraint.
func TestPlanWithPlacementIsByteIdentical(t *testing.T) {
	ctx := context.Background()
	c, e, hs := placementCluster(t)
	rejoin := func(prefix string) {
		slices.Reverse(e.nodes)
		for i := range e.nodes {
			id := prefix + e.nodes[i].Hostname
			hs.byNode[id] = hs.byNode[e.nodes[i].ID]
			e.nodes[i].ID = id
		}
	}
	if planErr, state, opErr := deployPlaced(t, c, "first", placedManifest(onServer("a"), true)); planErr != nil || state != "succeeded" {
		t.Fatalf("first release: plan %v, deploy %s %q", planErr, state, opErr)
	}
	req := Request{DeployRequest: api.DeployRequest{RequestID: "moved", App: "web", Version: "sha256:" + strings.Repeat("c", 64), Manifest: placedManifest(onLabels(map[string]string{"tier": "db"}), true), DryRun: true}}
	rejoin("nodeid-before-")
	before, err := c.Plan(ctx, Actor{ID: "admin", Admin: true}, req)
	if err != nil {
		t.Fatal(err)
	}
	rejoin("nodeid-after-")
	after, err := c.Plan(ctx, Actor{ID: "admin", Admin: true}, req)
	if err != nil {
		t.Fatal(err)
	}
	a, errA := json.Marshal(before)
	b, errB := json.Marshal(after)
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	if string(a) != string(b) || strings.Contains(string(a), "nodeid-") {
		t.Fatalf("the re-plan changed, or names a node:\n%s\n%s", a, b)
	}
	req.DryRun = false
	if op := runBound(t, c.Store, c, req); op.State != "succeeded" {
		t.Fatalf("deploy %s %q", op.State, op.Err)
	}
	if !strings.Contains(string(e.spec), `"Constraints":["node.labels.tier==db"]`) || strings.Contains(string(e.spec), "nodeid-") {
		t.Fatalf("service spec %s", e.spec)
	}
}

// placedCompose is composeApp with servers a to d and the app placed by place.
func placedCompose(place *manifest.Placement) manifest.Manifest {
	m := composeApp(true)
	m.Servers = map[string]manifest.Server{}
	for _, s := range []string{"a", "b", "c", "d"} {
		m.Servers[s] = manifest.Server{SSH: "ops@" + s}
	}
	app := m.Apps["db"]
	app.Placement = place
	m.Apps["db"] = app
	return m
}

// seedComposeRelease records a succeeded deploy of the Compose app db of m as its applied release.
func seedComposeRelease(t *testing.T, s *state.Store, m manifest.Manifest) {
	t.Helper()
	ctx := context.Background()
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "applied", ActorID: "admin", Kind: "deploy", App: "db", PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: "db", Digest: digestOf("compose"), Manifest: raw}}); err != nil {
		t.Fatal(err)
	}
}
