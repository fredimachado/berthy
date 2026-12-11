//go:build linux

package state

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"kedgr/internal/scope"
)

func TestAppliedPlacementsReadsWhileOwned(t *testing.T) {
	s, dir, _ := testStoreEnv(t, "dev")
	ctx := context.Background()
	id := scope.ID{Project: "alpha", Environment: "dev"}
	if err := s.Claim(ctx, id.Project); err != nil {
		t.Fatal(err)
	}
	seed := func(app, raw string) {
		t.Helper()
		op, _, err := s.Admit(ctx, Admission{RequestID: "deploy-" + app, ActorID: "a", Kind: "deploy", App: app, PublicRequest: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Finish(ctx, op.ID, Outcome{State: "succeeded", Release: &Release{App: app, Digest: "d", Manifest: []byte(raw)}}); err != nil {
			t.Fatal(err)
		}
	}
	seed("api", `{"project":"alpha","network":"alpha","apps":{"api":{"kind":"image","image":"ghcr.io/x/api","placement":{"labels":{"tier":"api"}},"roles":{"web":{"replicas":1,"volumes":["data:/data"]}}}}}`)
	seed("db", `{"project":"alpha","network":"alpha","servers":{"pg":{"ssh":"ops@pg","address":"10.0.0.1","agent":true}},"apps":{"db":{"kind":"compose","file":"compose.yml","placement":{"server":"pg"}}}}`)
	seed("web", `{"project":"alpha","network":"alpha","apps":{"web":{"kind":"image","image":"ghcr.io/x/web","roles":{"web":{"replicas":1}}}}}`)
	seed("old", `{"project":"alpha","network":"alpha","servers":{"pg":{"ssh":"ops@pg","address":"10.0.0.1","agent":true}},"apps":{"old":{"kind":"compose","file":"compose.yml","placement":{"server":"pg"}}}}`)
	rmOp, _, err := s.Admit(ctx, Admission{RequestID: "rm-old", ActorID: "a", Kind: "remove", App: "old", PublicRequest: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ForgetAppRetaining(ctx, rmOp.ID, "old", []RetainedData{{App: "old", Volume: "alpha-prod-old_data", Server: "pg", Kind: "compose", Project: "alpha-prod-old"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, rmOp.ID, Outcome{State: "succeeded"}); err != nil {
		t.Fatal(err)
	}

	got, err := AppliedPlacements(ctx, dir, id)
	if err != nil {
		t.Fatalf("AppliedPlacements: %v", err)
	}
	want := []AppliedPlacement{
		{App: "api", HasData: true, Pinned: false},
		{App: "db", HasData: true, Pinned: true, Servers: []string{"pg"}},
		{App: "web", HasData: false, Pinned: false},
	}
	if len(got.Apps) != len(want) {
		t.Fatalf("got %+v, want %+v", got.Apps, want)
	}
	for i := range want {
		if got.Apps[i].App != want[i].App || got.Apps[i].HasData != want[i].HasData || got.Apps[i].Pinned != want[i].Pinned || !slices.Equal(got.Apps[i].Servers, want[i].Servers) {
			t.Errorf("app[%d] = %+v, want %+v", i, got.Apps[i], want[i])
		}
	}
	wantRetained := []RetainedData{{App: "old", Volume: "alpha-prod-old_data", Server: "pg", Kind: "compose", Project: "alpha-prod-old"}}
	if !reflect.DeepEqual(got.Retained, wantRetained) {
		t.Errorf("retained = %+v, want %+v", got.Retained, wantRetained)
	}
}
