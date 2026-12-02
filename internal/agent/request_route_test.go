package agent

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"berthy/internal/api"
	"berthy/internal/state"
)

func requestRouteAdmit(t *testing.T, f *approvalFixture, requestID, token string) state.Operation {
	t.Helper()
	op, _, err := f.s.Admit(t.Context(), state.Admission{RequestID: requestID, ActorID: tokenID(sha256.Sum256([]byte(token))), Kind: "restart", App: "api", PublicRequest: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.Finish(t.Context(), op.ID, state.Outcome{State: "failed"}); err != nil {
		t.Fatal(err)
	}
	return op
}

// A command whose answer was lost finds the operation it admitted by its request id, and nobody else's.
func TestRequestRouteFindsOnlyTheCallersOperation(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	own := requestRouteAdmit(t, f, "own-request", apDeployToken)
	requestRouteAdmit(t, f, "other-request", apAdminToken)
	const notFound = `{"code":"not_found","message":"operation not found"}`
	const invalid = `{"code":"bad_request","message":"invalid request id"}`
	for _, tc := range []struct {
		name, path, token string
		status            int
		body              string
	}{
		{"another actor's request", "other-request", apDeployToken, http.StatusNotFound, notFound},
		{"unknown request", "unknown-request", apDeployToken, http.StatusNotFound, notFound},
		{"space", "a%20b", apDeployToken, http.StatusBadRequest, invalid},
		{"too long", strings.Repeat("a", 129), apDeployToken, http.StatusBadRequest, invalid},
		{"read token", "own-request", apReadToken, http.StatusForbidden, `{"code":"forbidden","message":"forbidden"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.call("GET", "/requests/"+tc.path, tc.token, "")
			if w.Code != tc.status || strings.TrimSpace(w.Body.String()) != tc.body {
				t.Errorf("got %d %q, want %d %s", w.Code, w.Body.String(), tc.status, tc.body)
			}
		})
	}
	t.Run("own request", func(t *testing.T) {
		w := f.call("GET", "/requests/own-request", apDeployToken, "")
		var got api.Operation
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.ID != own.ID || got.State != "failed" || got.Kind != "restart" {
			t.Errorf("got %d %s, want 200 with operation %s failed", w.Code, w.Body.String(), own.ID)
		}
	})
}

// Finding an operation changes nothing, so a protected environment answers an agent token at once instead of holding the read.
func TestRequestRouteIsNotHeldForApproval(t *testing.T) {
	f := newApprovalFixture(t, true, nil)
	own := requestRouteAdmit(t, f, "agent-request", apAgentDeploy)
	w := f.call("GET", "/requests/agent-request", apAgentDeploy, "")
	var got api.Operation
	if w.Code != http.StatusOK || w.Header().Get("Berthy-Approval") != "" || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.ID != own.ID {
		t.Fatalf("got %d %v %s, want 200 with operation %s", w.Code, w.Header(), w.Body.String(), own.ID)
	}
	if list := f.call("GET", "/approvals", apReadToken, ""); strings.TrimSpace(list.Body.String()) != "[]" {
		t.Fatalf("approvals after the read: %s", list.Body.String())
	}
}
