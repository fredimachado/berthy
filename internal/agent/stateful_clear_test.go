package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"berthy/internal/state"
)

const statefulDBManifest = `{"project":"demo","network":"overlay","apps":{"db":{"kind":"compose","file":"db.yml","stateful":true}}}`

// designateDB admits and finishes a release of the stateful Compose app db, which designates it.
func designateDB(t *testing.T, s *state.Store) {
	t.Helper()
	ctx := context.Background()
	op, _, err := s.Admit(ctx, state.Admission{RequestID: "db-1", ActorID: "seed", Kind: "deploy", App: "db", PublicRequest: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(ctx, op.ID, state.Outcome{State: "succeeded", Release: &state.Release{App: "db", Manifest: json.RawMessage(statefulDBManifest)}}); err != nil {
		t.Fatal(err)
	}
}

func TestStatefulClearNeedsAnAdminAndIsAudited(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	designateDB(t, f.s)
	designated := func(want bool) {
		t.Helper()
		got, err := f.s.IsStateful(context.Background(), "db")
		if err != nil || got != want {
			t.Fatalf("IsStateful(db) = %t, error %v, want %t", got, err, want)
		}
	}
	answer := func(token, body string, code int, want string) {
		t.Helper()
		w := f.call("POST", "/stateful/db/clear", token, body)
		if w.Code != code || code == http.StatusOK && w.Body.String() != want {
			t.Fatalf("clear with %s: %d %q, want %d %q", body, w.Code, w.Body.String(), code, want)
		}
	}
	audit0 := f.audit()

	answer(apDeployToken, `{"dry_run":false}`, http.StatusForbidden, "")
	designated(true)

	answer(apAdminToken, `{"dry_run":true}`, http.StatusOK, `{"app":"db","designated":true,"cleared":false}`+"\n")
	designated(true)
	if got := f.audit(); !slices.Equal(got, audit0) {
		t.Fatalf("a dry run changed the audit: %v, want %v", got, audit0)
	}

	answer(apAdminToken, `{"dry_run":false}`, http.StatusOK, `{"app":"db","designated":true,"cleared":true}`+"\n")
	designated(false)
	if got := f.audit(); !slices.Contains(got, "alice stateful_clear:db succeeded") {
		t.Fatalf("audit %v, want alice's stateful_clear:db", got)
	}

	answer(apAdminToken, `{"dry_run":false}`, http.StatusOK, `{"app":"db","designated":false,"cleared":false}`+"\n")

	if w := f.call("POST", "/stateful/DB%20x/clear", apAdminToken, `{"dry_run":true}`); w.Code != http.StatusBadRequest {
		t.Fatalf("an invalid app name: %d %q, want 400", w.Code, w.Body.String())
	}
}
