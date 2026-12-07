package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

// apDeployTokenTwo is a second deploy token, held by ci-two in the run lease tests.
var apDeployTokenTwo = "bty.demo.lab." + strings.Repeat("8", 64)

// runDeployBody is deployBody (approvals_test.go) with its own request id, so that each admission attempt is a new request
// and a 409 comes from the lock, not from request-id ownership.
func runDeployBody(t *testing.T, requestID string) string {
	t.Helper()
	m, err := manifest.DecodeJSON([]byte(apManifestSource))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(api.DeployRequest{App: "api", Version: apDigest, Manifest: *m, RequestID: requestID})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// runFixture is an agent whose deploys end at the engine, so each admitted operation reaches a terminal write.
func runFixture(t *testing.T, protected bool, mutate func(*Config)) *approvalFixture {
	t.Helper()
	f := newApprovalFixtureWithOpener(t, protected, mutate, state.Open)
	engine1 := gateEngine{}
	f.ctrl.Engine = engine1
	f.ctrl.Hosts = hostOf(engine1)
	t.Cleanup(func() { drainApprovalController(t, f.ctrl) })
	return f
}

func (f *approvalFixture) drain() {
	f.t.Helper()
	if err := f.ctrl.Drain(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

// accepted is the body of a 202 admission, with every key it holds.
type accepted struct {
	OperationID string `json:"operation_id"`
	Lease       string `json:"lease"`
	keys        map[string]json.RawMessage
}

func (f *approvalFixture) admitted(w *httptest.ResponseRecorder) accepted {
	f.t.Helper()
	var a accepted
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &a) != nil || json.Unmarshal(w.Body.Bytes(), &a.keys) != nil || a.OperationID == "" {
		f.t.Fatalf("not admitted: %d %s", w.Code, w.Body.String())
	}
	return a
}

func wantAnswer(t *testing.T, w *httptest.ResponseRecorder, code int, body string) {
	t.Helper()
	if w.Code != code || w.Body.String() != body {
		t.Fatalf("answer %d %q, want %d %q", w.Code, w.Body.String(), code, body)
	}
}

// lockRun reads GET /lock and returns its holder, operation id and run.
func (f *approvalFixture) lockRun() (holder, op string, run *api.LockRun) {
	f.t.Helper()
	w := f.call("GET", "/lock", apReadToken, "")
	var l api.LockStatus
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &l) != nil || !l.Locked || l.Holder == nil || l.OperationID == nil {
		f.t.Fatalf("lock: %d %s, want a held lock", w.Code, w.Body.String())
	}
	return *l.Holder, *l.OperationID, l.Run
}

const (
	unlocked     = "{\"locked\":false}\n"
	acknowledged = "{\"ok\":true}\n"
	conflict     = "{\"code\":\"conflict\",\"message\":\"environment or request conflict\"}\n"
	leaseLost    = "{\"code\":\"lease_lost\",\"message\":\"the deploy run no longer holds the deploy lock\"}\n"
	badRequest   = "{\"code\":\"bad_request\",\"message\":\"invalid request\"}\n"
)

func TestRunLeaseWire(t *testing.T) {
	f := runFixture(t, false, nil)
	first := f.admitted(f.call("POST", "/deploys?run=2", apDeployToken, runDeployBody(t, "run-1")))
	if first.Lease != first.OperationID {
		t.Fatalf("lease %q, want the first operation %s", first.Lease, first.OperationID)
	}
	f.drain()
	if holder, op, run := f.lockRun(); holder != "ci" || op != "" || run == nil || *run != (api.LockRun{Apps: 2, Done: 1}) {
		t.Fatalf("lock between the run's deploys: holder %q, operation %q, run %+v", holder, op, run)
	}
	wantAnswer(t, f.call("POST", "/deploys", apAdminToken, runDeployBody(t, "plain-1")), http.StatusConflict, conflict)
	wantAnswer(t, f.call("POST", "/deploys?lease="+first.Lease, apAdminToken, runDeployBody(t, "steal-1")), http.StatusGone, leaseLost)
	second := f.admitted(f.call("POST", "/deploys?lease="+first.Lease, apDeployToken, runDeployBody(t, "run-2")))
	if second.OperationID == first.OperationID || second.Lease != first.Lease {
		t.Fatalf("second deploy: operation %s lease %q, want a new operation under lease %s", second.OperationID, second.Lease, first.Lease)
	}
	f.drain()
	if _, _, run := f.lockRun(); run == nil || *run != (api.LockRun{Apps: 2, Done: 2}) {
		t.Fatalf("run after the second deploy: %+v", run)
	}
	wantAnswer(t, f.call("POST", "/lock/release", apDeployToken, `{"dry_run":false,"message":"","lease":"`+first.Lease+`"}`), http.StatusOK, acknowledged)
	wantAnswer(t, f.call("GET", "/lock", apReadToken, ""), http.StatusOK, unlocked)
}

func TestRunLeaseReleaseNeedsTheOwnerOrAnAdmin(t *testing.T) {
	f := runFixture(t, false, func(c *Config) {
		c.Tokens = append(c.Tokens, Token{Name: "ci-two", Digest: Digest(apDeployTokenTwo), Scope: "deploy"})
	})
	lease := f.admitted(f.call("POST", "/deploys?run=2", apDeployToken, runDeployBody(t, "run-a"))).Lease
	f.drain()
	wantAnswer(t, f.call("POST", "/lock/release", apDeployTokenTwo, `{"dry_run":false,"message":""}`), http.StatusConflict, conflict)
	if _, _, run := f.lockRun(); run == nil {
		t.Fatal("another deploy token's plain release ended the run's lease")
	}
	wantAnswer(t, f.call("POST", "/lock/release", apDeployTokenTwo, `{"dry_run":false,"message":"","lease":"`+lease+`"}`), http.StatusConflict, conflict)
	wantAnswer(t, f.call("POST", "/deploys", apDeployTokenTwo, runDeployBody(t, "other-1")), http.StatusConflict, conflict)
	wantAnswer(t, f.call("POST", "/lock/release", apAdminToken, `{"dry_run":false,"message":""}`), http.StatusOK, acknowledged)
	wantAnswer(t, f.call("GET", "/lock", apReadToken, ""), http.StatusOK, unlocked)
	wantAnswer(t, f.call("POST", "/deploys?lease="+lease, apDeployToken, runDeployBody(t, "run-b")), http.StatusGone, leaseLost)
}

func TestRunQueryRefused(t *testing.T) {
	f := runFixture(t, false, nil)
	hex := strings.Repeat("ab", 16)
	for _, path := range []string{
		"/rollback?run=2", "/deploys?run=0", "/deploys?run=x", "/deploys?run=1001", "/deploys?run=+2", "/deploys?run=02",
		"/deploys?run=2&run=3", "/deploys?run=2&lease=" + hex, "/deploys?lease=ABC", "/deploys?lease=" + strings.ToUpper(hex),
		"/deploys?lease=" + hex + "&lease=" + hex,
		// A pair that does not decode is refused, not dropped: dropped, it would leave a plain deploy.
		"/deploys?lease=%ZZ", "/deploys?run=%ZZ", "/deploys?lease=" + hex + "&x=%ZZ", "/deploys?run=2;x=1",
	} {
		t.Run(path, func(t *testing.T) {
			wantAnswer(t, f.call("POST", path, apDeployToken, runDeployBody(t, "refused")), http.StatusBadRequest, badRequest)
		})
	}
	wantAnswer(t, f.call("POST", "/lock/acquire", apDeployToken, `{"dry_run":false,"message":"m","lease":"`+hex+`"}`), http.StatusBadRequest, badRequest)
	for _, lease := range []string{"ABC", strings.ToUpper(hex)} {
		wantAnswer(t, f.call("POST", "/lock/release", apDeployToken, `{"dry_run":false,"message":"","lease":"`+lease+`"}`), http.StatusBadRequest, badRequest)
	}
	f.noOperation()
	wantAnswer(t, f.call("GET", "/lock", apReadToken, ""), http.StatusOK, unlocked)
	// A read route keeps its own query keys.
	wantAnswer(t, f.call("GET", "/jobs/web/logs?run=1", apDeployToken, ""), http.StatusNotFound, "{\"code\":\"not_found\",\"message\":\"no output kept\"}\n")
}

func TestRunQueryIsCheckedBeforeTheApprovalGate(t *testing.T) {
	f := runFixture(t, true, nil)
	wantAnswer(t, f.call("POST", "/deploys?run=0", apAgentDeploy, runDeployBody(t, "held-0")), http.StatusBadRequest, badRequest)
	wantAnswer(t, f.call("POST", "/deploys?lease=%ZZ", apAgentDeploy, runDeployBody(t, "held-1")), http.StatusBadRequest, badRequest)
	w := f.call("GET", "/approvals?status=pending", apAdminToken, "")
	var pending []json.RawMessage
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &pending) != nil || len(pending) != 0 {
		t.Fatalf("pending approvals: %d %s, want none", w.Code, w.Body.String())
	}
}

func TestHeldRunDeployIsApprovedAsAPlainDeploy(t *testing.T) {
	f := runFixture(t, true, nil)
	h := f.hold("POST", "/deploys?run=2", apAgentDeploy, runDeployBody(t, "held-1"))
	replay := f.admitted(f.call("POST", "/approvals/"+h.ID+"/approve", apAdminToken, ""))
	if _, ok := replay.keys["lease"]; ok {
		t.Fatalf("the approved replay holds a lease: %v", replay.keys)
	}
	if err := f.ctrl.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, f.call("GET", "/lock", apReadToken, ""), http.StatusOK, unlocked)
}

// The CLI resends a change whose answer may have been lost, with the same URL and body (agentclient.SendChange). The agent
// answers a resend with the operation it admitted first, so a resent admission names the lease its run holds: answered without
// one, the CLI would take the agent for one without run leases and drop the run.
func TestResentRunAdmissionNamesItsLease(t *testing.T) {
	f := runFixture(t, false, nil)
	first := f.admitted(f.call("POST", "/deploys?run=2", apDeployToken, runDeployBody(t, "run-1")))
	f.drain()
	if again := f.admitted(f.call("POST", "/deploys?run=2", apDeployToken, runDeployBody(t, "run-1"))); again.OperationID != first.OperationID || again.Lease != first.Lease {
		t.Fatalf("resent run start: operation %s lease %q, want %s and lease %s", again.OperationID, again.Lease, first.OperationID, first.Lease)
	}
	second := f.admitted(f.call("POST", "/deploys?lease="+first.Lease, apDeployToken, runDeployBody(t, "run-2")))
	f.drain()
	if again := f.admitted(f.call("POST", "/deploys?lease="+first.Lease, apDeployToken, runDeployBody(t, "run-2"))); again.OperationID != second.OperationID || again.Lease != first.Lease {
		t.Fatalf("resent run deploy: operation %s lease %q, want %s and lease %s", again.OperationID, again.Lease, second.OperationID, first.Lease)
	}
	if _, _, run := f.lockRun(); run == nil || *run != (api.LockRun{Apps: 2, Done: 2}) {
		t.Fatalf("run after two resent admissions: %+v, want 2 apps and 2 done", run)
	}
}
