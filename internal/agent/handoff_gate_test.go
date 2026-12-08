package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kedgr/internal/session"
	"kedgr/internal/state"
)

// gatedRoutes are the ordinary writes an unfinished handoff refuses, each through its real route (amendments A6-6, A8-2,
// A8-7 and A8-13). Each body is the least the route needs to reach the gate.
var gatedRoutes = []struct{ name, method, path, body string }{
	{"deploy", "POST", "/deploys", `{"request_id":"gate-deploy","app":"web"}`},
	{"adopt", "POST", "/deploys", `{"request_id":"gate-adopt","app":"web","adopt":true}`},
	{"rollback", "POST", "/rollback", `{"request_id":"gate-rollback","app":"web"}`},
	{"restart", "POST", "/restart", `{"request_id":"gate-restart","app":"web"}`},
	{"scale", "POST", "/scale", `{"request_id":"gate-scale","app":"web"}`},
	{"destroy", "POST", "/destroy", `{"request_id":"gate-destroy"}`},
	{"remove", "POST", "/remove", `{"request_id":"gate-remove","app":"web"}`},
	{"exec", "POST", "/exec", `{"request_id":"gate-exec","app":"web"}`},
	{"run", "POST", "/run", `{"request_id":"gate-run","app":"web"}`},
	{"prune", "POST", "/prune", `{"request_id":"gate-prune"}`},
	{"ingress apply", "POST", "/ingress/apply", `{"request_id":"gate-ingress"}`},
	{"volume restore", "POST", "/restore", `{"request_id":"gate-restore","key":"demo/lab/web/uploads/a.tar.gz","into":"restored"}`},
	{"settings apply", "POST", "/apply", `{"manifest":{"project":"demo"}}`},
	{"secret set", "POST", "/secrets", `{"name":"TOKEN","value":"v"}`},
	{"secret import", "POST", "/secrets/import", `{"secrets":[{"name":"IMPORTED","value":"v"}]}`},
	{"secret generate", "POST", "/secrets/generate", `{"name":"GENERATED"}`},
	{"secret generate declared", "POST", "/secrets/generate-declared", `{"manifest":{"project":"demo"}}`},
	{"secret delete", "DELETE", "/secrets/KEPT", `{}`},
	{"stateful clear", "POST", "/stateful/web/clear", `{}`},
	{"job run", "POST", "/jobs/tick/run", ``},
	{"backup run", "POST", "/backups/uploads/run", ``},
	{"state backup", "POST", "/state-backup", ``},
	{"key rotation", "POST", "/key/rotate", `{}`},
	{"token create", "POST", "/tokens", `{"name":"gate-token","scope":"read"}`},
	{"token revoke", "DELETE", "/tokens/kept-token", `{}`},
	{"lock acquire", "POST", "/lock/acquire", `{"message":"hold"}`},
	// A release is refused with no lock to release, and with a run lease that is already gone (review F20).
	{"lock release", "POST", "/lock/release", `{}`},
	{"lock lease release", "POST", "/lock/release", `{"lease":"00112233445566778899aabbccddeeff"}`},
}

// keepToken stores an API token for the revoke route to aim at.
func keepToken(t *testing.T, s *state.Store) {
	t.Helper()
	if err := s.CreateToken(t.Context(), state.Actor{ID: "ops"}, state.Token{Name: "kept-token", Digest: Digest("kept-token-value"), Scope: "read", Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

// sessionCall opens an interactive session through the real route, with the upgrade it requires.
func (f *approvalFixture) sessionCall(kind string) *httptest.ResponseRecorder {
	f.t.Helper()
	body := `{"kind":"` + kind + `","app":"web","command":["sh"]}`
	r := httptest.NewRequestWithContext(context.Background(), "POST", "/v1/projects/demo/environments/lab/sessions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+apAdminToken)
	r.Header.Set("Upgrade", session.Upgrade)
	r.Header.Set("Connection", "Upgrade")
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}

func setHandoffRow(t *testing.T, s *state.Store, h state.Handoff) {
	t.Helper()
	h.Attempt, h.From, h.To, h.Since = "00112233445566ff", "10.0.0.1:7443", "10.0.0.2:7443", time.Now()
	if err := s.SetHandoffForTest(t.Context(), h); err != nil {
		t.Fatal(err)
	}
}

func wantMoving(t *testing.T, name string, w *httptest.ResponseRecorder, text string) {
	t.Helper()
	var got struct{ Code, Message string }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusConflict || got.Code != "environment_moving" || got.Message != text {
		t.Fatalf("%s = %d %s, want 409 environment_moving %q", name, w.Code, w.Body, text)
	}
}

func TestHandoffGateRefusesOrdinaryMutations(t *testing.T) {
	const (
		arriving  = "this environment is arriving from another server; finish it with kedgr migrate"
		restoring = "this environment is being restored after a move; finish it with kedgr migrate --abort"
	)
	for _, tc := range []struct {
		name string
		row  state.Handoff
		text string
	}{
		{"an arriving target", state.Handoff{Phase: state.HandoffArrived, Side: state.HandoffTarget}, arriving},
		{"a restoring source", state.Handoff{Phase: state.HandoffRestoring, Side: state.HandoffSource}, restoring},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newApprovalFixture(t, false, nil)
			if err := f.s.PutSecret(t.Context(), state.Actor{ID: "ops"}, state.SecretInfo{Name: "KEPT"}, []byte("v")); err != nil {
				t.Fatal(err)
			}
			keepToken(t, f.s)
			setHandoffRow(t, f.s, tc.row)
			for _, route := range gatedRoutes {
				wantMoving(t, route.name, f.call(route.method, route.path, apAdminToken, route.body), tc.text)
			}
			for _, kind := range []string{"exec", "run"} {
				wantMoving(t, "interactive "+kind, f.sessionCall(kind), tc.text)
			}
			// Reads and dry runs still answer.
			if w := f.call("POST", "/key/rotate", apAdminToken, `{"dry_run":true}`); w.Code != http.StatusOK {
				t.Fatalf("key rotation dry run = %d %s, want an answer", w.Code, w.Body)
			}
			if w := f.call("GET", "/secrets", apAdminToken, ""); w.Code != http.StatusOK {
				t.Fatalf("secret list = %d %s", w.Code, w.Body)
			}
			if infos, err := f.s.Secrets(t.Context()); err != nil || len(infos) != 1 || infos[0].Name != "KEPT" {
				t.Fatalf("secrets after the refusals = %+v, %v, want KEPT only", infos, err)
			}
			for _, dry := range []struct{ method, path, body string }{
				{"POST", "/tokens", `{"name":"gate-token","scope":"read","dry_run":true}`},
				{"DELETE", "/tokens/kept-token", `{"dry_run":true}`},
				{"POST", "/lock/acquire", `{"message":"hold","dry_run":true}`},
				{"POST", "/lock/release", `{"dry_run":true}`},
				{"POST", "/lock/release", `{"lease":"00112233445566778899aabbccddeeff","dry_run":true}`},
			} {
				if w := f.call(dry.method, dry.path, apAdminToken, dry.body); w.Code != http.StatusOK {
					t.Fatalf("%s %s dry run = %d %s, want an answer", dry.method, dry.path, w.Code, w.Body)
				}
			}
			if tokens, err := f.s.Tokens(t.Context()); err != nil || len(tokens) != 1 || tokens[0].Name != "kept-token" {
				t.Fatalf("tokens after the refusals = %+v, %v, want kept-token only", tokens, err)
			}
			if _, err := f.s.Lock(t.Context()); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("lock after the refusals: %v, want none", err)
			}
		})
	}
	t.Run("a target with its completion stored", func(t *testing.T) {
		f := newApprovalFixture(t, false, nil)
		row := state.Handoff{Phase: state.HandoffArrived, Side: state.HandoffTarget, Completion: []byte("sealed"),
			CompletionAttempt: "00112233445566ff", CompletionFrom: "10.0.0.1:7443", CompletionTo: "10.0.0.2:7443"}
		setHandoffRow(t, f.s, row)
		if w := f.call("POST", "/secrets", apAdminToken, `{"name":"TOKEN","value":"v"}`); w.Code != http.StatusOK {
			t.Fatalf("secret set after completion = %d %s, want it stored", w.Code, w.Body)
		}
	})
}

// A closed move answers every change but its own routes with the phase's fixed text, before any other check.
func TestClosedEnvironmentRefusesMutations(t *testing.T) {
	const (
		stopped = "the environment is stopped for a move to another server: run kedgr migrate again, or kedgr migrate --abort"
		moved   = "the environment moved to another server"
	)
	for _, tc := range []struct {
		phase state.HandoffPhase
		side  state.HandoffSide
		text  string
	}{
		{state.HandoffStopping, state.HandoffSource, stopped},
		{state.HandoffParked, state.HandoffSource, stopped},
		{state.HandoffParked, state.HandoffTarget, stopped},
		{state.HandoffMoved, state.HandoffSource, moved},
		{state.HandoffCleared, state.HandoffSource, moved},
	} {
		t.Run(string(tc.phase)+" "+string(tc.side), func(t *testing.T) {
			f := newApprovalFixture(t, false, nil)
			keepToken(t, f.s)
			setHandoffRow(t, f.s, state.Handoff{Phase: tc.phase, Side: tc.side})
			for _, route := range gatedRoutes {
				wantMoving(t, route.name, f.call(route.method, route.path, apAdminToken, route.body), tc.text)
			}
			wantMoving(t, "lock acquire", f.call("POST", "/lock/acquire", apDeployToken, `{"message":"hold"}`), tc.text)
			wantMoving(t, "interactive exec", f.sessionCall("exec"), tc.text)
			if w := f.call("GET", "/secrets", apAdminToken, ""); w.Code != http.StatusOK {
				t.Fatalf("secret list = %d %s", w.Code, w.Body)
			}
		})
	}
}
