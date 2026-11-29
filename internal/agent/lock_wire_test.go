package agent

import (
	"fmt"
	"net/http"
	"testing"

	"berthy/internal/api"
)

func TestLockWire(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	check := func(method, path, body, want string) {
		t.Helper()
		w := f.call(method, path, apAdminToken, body)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("%s %s: %d %q, want %q", method, path, w.Code, w.Body.String(), want)
		}
	}
	check("GET", "/lock", "", "{\"locked\":false}\n")
	check("POST", "/lock/release", `{"dry_run":true,"message":""}`, "{\"action\":\"lock release\",\"currently_locked\":false}\n")
	check("POST", "/lock/acquire", `{"dry_run":true,"message":"compat"}`, "{\"action\":\"lock acquire\",\"currently_locked\":false,\"message\":\"compat\"}\n")
	check("POST", "/lock/acquire", `{"dry_run":false,"message":"compat"}`, "{\"ok\":true}\n")
	l, err := f.s.Lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check("GET", "/lock", "", fmt.Sprintf("{\"acquired\":%q,\"holder\":\"alice\",\"locked\":true,\"operation_id\":\"\",\"reason\":\"compat\"}\n", l.Acquired.Format("2006-01-02T15:04:05.999999999Z07:00")))
	check("POST", "/lock/release", `{"dry_run":true,"message":""}`, "{\"action\":\"lock release\",\"currently_locked\":true}\n")
	check("POST", "/lock/release", `{"dry_run":false,"message":""}`, "{\"ok\":true}\n")
}

func TestLockDriftRefused(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	w := f.call("POST", "/lock/acquire", apAdminToken, `{"dry_run":false,"message_renamed":"compat"}`)
	if w.Code != 400 || w.Body.String() != "{\"code\":\"bad_request\",\"message\":\"invalid request\"}\n" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
}

func TestLockSharedContract(t *testing.T) {
	var _ func(*routeRuntime, routeCall, readRouteBody[api.LockRequest]) = (*routeRuntime).handleLockAcquire
	var _ func(*routeRuntime, routeCall, readRouteBody[api.LockRequest]) = (*routeRuntime).handleLockRelease
	_ = api.LockPlan{Action: "lock release"}
	_ = api.LockStatus{Locked: false}
	_ = api.OK{OK: true}
}
