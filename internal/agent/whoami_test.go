package agent

import (
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"berthy/internal/state"
)

// sideEffects returns the approvals of every status, the audit rows, and whether the deploy lock is free.
// It fails the test when a query fails, so an empty result always means the query ran.
func sideEffects(t *testing.T, f *approvalFixture) (approvals []state.Approval, audit []state.Audit, lockFree bool) {
	t.Helper()
	ctx := t.Context()
	approvals, err := f.s.Approvals(ctx, "", f.now)
	if err != nil {
		t.Fatalf("list approvals: %v", err)
	}
	audit, err = f.s.AuditLog(ctx, 100)
	if err != nil {
		t.Fatalf("list audit rows: %v", err)
	}
	_, err = f.s.Lock(ctx)
	lockFree = errors.Is(err, sql.ErrNoRows)
	if err != nil && !lockFree {
		t.Fatalf("read deploy lock: %v", err)
	}
	return approvals, audit, lockFree
}

func TestWhoamiDescribesTheCallingToken(t *testing.T) {
	f := newApprovalFixture(t, true, nil)
	beforeApprovals, beforeAudit, beforeFree := sideEffects(t, f)
	for _, tc := range []struct {
		name  string
		token string
		body  string
	}{
		{"read", apReadToken, `{"scope":"read","agent":false}`},
		{"deploy", apDeployToken, `{"scope":"deploy","agent":false}`},
		{"admin", apAdminToken, `{"scope":"admin","agent":false}`},
		{"agent read", apAgentRead, `{"scope":"read","agent":true}`},
		{"agent deploy", apAgentDeploy, `{"scope":"deploy","agent":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.call(http.MethodGet, "/whoami", tc.token, "")
			if w.Code != http.StatusOK || w.Body.String() != tc.body+"\n" {
				t.Errorf("GET whoami = %d %q, want 200 %q", w.Code, w.Body.String(), tc.body+"\n")
			}
		})
	}
	afterApprovals, afterAudit, afterFree := sideEffects(t, f)
	if !reflect.DeepEqual(afterApprovals, beforeApprovals) {
		t.Errorf("approvals changed: before %#v, after %#v", beforeApprovals, afterApprovals)
	}
	if !reflect.DeepEqual(afterAudit, beforeAudit) {
		t.Errorf("audit rows changed: before %#v, after %#v", beforeAudit, afterAudit)
	}
	if !beforeFree || !afterFree {
		t.Errorf("deploy lock free before = %t, after = %t, want both true", beforeFree, afterFree)
	}
}

func TestWhoamiNeedsAValidTokenAndIsNeverHeld(t *testing.T) {
	f := newApprovalFixture(t, true, nil)
	beforeApprovals, beforeAudit, beforeFree := sideEffects(t, f)
	want := `{"code":"unauthorized","message":"unauthorized"}` + "\n"
	if w := f.call(http.MethodGet, "/whoami", "", ""); w.Code != http.StatusUnauthorized || w.Body.String() != want {
		t.Errorf("GET whoami without a token = %d %q, want 401 %q", w.Code, w.Body.String(), want)
	}
	if w := f.call(http.MethodPost, "/whoami", apAgentDeploy, ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST whoami = %d %s, want 405", w.Code, w.Body.String())
	}
	afterApprovals, afterAudit, afterFree := sideEffects(t, f)
	if !reflect.DeepEqual(afterApprovals, beforeApprovals) {
		t.Errorf("approvals changed: before %#v, after %#v", beforeApprovals, afterApprovals)
	}
	if !reflect.DeepEqual(afterAudit, beforeAudit) {
		t.Errorf("audit rows changed: before %#v, after %#v", beforeAudit, afterAudit)
	}
	if !beforeFree || !afterFree {
		t.Errorf("deploy lock free before = %t, after = %t, want both true", beforeFree, afterFree)
	}
}
