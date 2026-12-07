package agent

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/api"
	"kedgr/internal/deploy"
	"kedgr/internal/jobs"
	"kedgr/internal/manifest"
	"kedgr/internal/state"
)

type acceptedWireRunner struct {
	started chan struct{}
	release chan struct{}
}

func (r *acceptedWireRunner) Run(_ context.Context, _ manifest.Manifest, _ string, _ manifest.Job, _ int64) (jobs.Outcome, error) {
	select {
	case r.started <- struct{}{}:
	default:
		return jobs.Outcome{}, errors.New("duplicate job start")
	}
	<-r.release
	code := 0
	return jobs.Outcome{Exit: &code}, nil
}

func TestAcceptedResponseWire(t *testing.T) {
	fixture := func(t *testing.T, name, id string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(b), "{{ID}}", id)
	}
	check := func(t *testing.T, w *httptest.ResponseRecorder, status int, name, id string) {
		t.Helper()
		want := fixture(t, name, id)
		if w.Code != status || w.Body.String() != want {
			t.Fatalf("%s: %d %q want %d %q", name, w.Code, w.Body.String(), status, want)
		}
	}
	validID := func(t *testing.T, id string) {
		t.Helper()
		if _, err := hex.DecodeString(id); err != nil || len(id) != 32 {
			t.Fatalf("invalid id %q", id)
		}
	}
	t.Run("operation", func(t *testing.T) {
		f := newApprovalFixtureWithOpener(t, false, nil, state.Open)
		engine1 := gateEngine{}
		f.ctrl.Engine = engine1
		f.ctrl.Hosts = hostOf(engine1)
		t.Cleanup(func() {
			if err := f.ctrl.Drain(context.Background()); err != nil {
				t.Error(err)
			}
		})
		w := f.call("POST", "/prune", apAdminToken, `{"request_id":"wire"}`)
		var a struct {
			ID string `json:"operation_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || a.ID == "" {
			t.Fatalf("admission: %d %s %v", w.Code, w.Body.String(), err)
		}
		validID(t, a.ID)
		check(t, w, 202, "accepted-operation.golden", a.ID)
		if want := "/v1/projects/demo/environments/lab/operations/" + a.ID + "/events"; w.Header().Get("Location") != want {
			t.Fatalf("location %q want %q", w.Header().Get("Location"), want)
		}
		if err := f.ctrl.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
		op, err := f.s.Operation(t.Context(), a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if op.State != "succeeded" && op.State != "failed" && op.State != "rolled_back" && op.State != "interrupted" && op.State != "recovery_required" {
			t.Fatalf("operation did not reach a terminal state: %q", op.State)
		}
	})
	t.Run("approval", func(t *testing.T) {
		f := newApprovalFixtureWithOpener(t, true, nil, state.Open)
		w := f.call("POST", "/lock/acquire", apAgentDeploy, `{"dry_run":false,"message":"freeze"}`)
		var h struct {
			ID string `json:"approval_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &h); err != nil || h.ID == "" {
			t.Fatalf("held: %d %s %v", w.Code, w.Body.String(), err)
		}
		validID(t, h.ID)
		check(t, w, 202, "accepted-held.golden", h.ID)
		if w.Header().Get("Kedgr-Approval") != "pending" {
			t.Fatalf("approval header %q", w.Header().Get("Kedgr-Approval"))
		}
		for _, tc := range []struct{ token, fixture string }{{apReadToken, "approval-list-read.golden"}, {apDeployToken, "approval-list-deploy.golden"}} {
			check(t, f.call("GET", "/approvals", tc.token, ""), 200, tc.fixture, h.ID)
		}
		reject := f.call("POST", "/approvals/"+h.ID+"/reject", apAdminToken, `{"reason":"freeze"}`)
		check(t, reject, 200, "approval-rejected.golden", h.ID)
		check(t, f.call("GET", "/approvals", apDeployToken, ""), 200, "approval-list-rejected.golden", h.ID)
	})
	t.Run("job", func(t *testing.T) {
		s := openIngressStoreWithOpener(t, state.Open)
		recordRelease(t, s, "release-jobs", jobsManifest)
		runner := &acceptedWireRunner{started: make(chan struct{}, 1), release: make(chan struct{})}
		sched := jobScheduler(s, runner)
		var once sync.Once
		release := func() { once.Do(func() { close(runner.release) }) }
		var done chan struct{}
		t.Cleanup(func() {
			release()
			if done == nil {
				sched.Wait()
			} else {
				<-done
			}
		})
		h := NewDeploymentHandlerWithJobs(monitoringConfig(""), nil, nil, &deploy.Controller{Store: s, Environment: "lab"}, nil, sched)
		path := "/v1/projects/demo/environments/lab/jobs/tick/"
		w := serveRequest(t, h, "POST", path+"run", monitoringToken("b"))
		done = make(chan struct{})
		go func() {
			sched.Wait()
			close(done)
		}()
		var started struct {
			RunID int64 `json:"run_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &started); err != nil || started.RunID <= 0 {
			t.Fatalf("job id: %d %q %v", w.Code, w.Body.String(), err)
		}
		check(t, w, 202, "job-started.golden", fmt.Sprint(started.RunID))
		select {
		case <-runner.started:
		case <-done:
			t.Fatal("scheduler finished without starting the runner")
		}
		w = serveRequest(t, h, "POST", path+"cancel", monitoringToken("b"))
		check(t, w, 200, "job-cancelled.golden", "")
		release()
		<-done
	})
	t.Run("backup", func(t *testing.T) {
		g := newBackupRigWithOpener(t, state.Open)
		w := g.call("POST", "/v1/projects/demo/environments/lab/backups/uploads/run", deployToken, "")
		var started struct {
			RunID int64 `json:"backup_run_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &started); err != nil || started.RunID <= 0 {
			t.Fatalf("backup id: %d %q %v", w.Code, w.Body.String(), err)
		}
		check(t, w, 202, "backup-started.golden", fmt.Sprint(started.RunID))
		g.cancel()
		g.backups.Wait()
	})
	t.Run("state backup", func(t *testing.T) {
		g := newBackupRigWithOpener(t, state.Open)
		recordAppRelease(t, g.store, "r-state", "api", stateBackupManifest(g.url))
		w := g.call("POST", "/v1/projects/demo/environments/lab/state-backup", adminToken, "")
		var started struct {
			RunID int64 `json:"state_backup_run_id"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &started); err != nil || started.RunID <= 0 {
			t.Fatalf("state backup id: %d %q %v", w.Code, w.Body.String(), err)
		}
		check(t, w, 202, "state-backup-started.golden", fmt.Sprint(started.RunID))
		g.cancel()
		g.backups.Wait()
	})

}

func TestApprovalReplaysFrozenRequest(t *testing.T) {
	f := newApprovalFixtureWithOpener(t, true, nil, state.Open)
	original := f.hold("POST", "/lock/acquire", apAgentDeploy, `{"dry_run":false,"message":"freeze"}`)
	saved, err := f.s.Approval(t.Context(), original.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os.ReadFile(filepath.Join("..", "api", "testdata", "approval-replay-plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	request, err := os.ReadFile(filepath.Join("..", "api", "testdata", "approval-replay-request.json"))
	if err != nil {
		t.Fatal(err)
	}
	saved.Plan = json.RawMessage(plan)
	seeded, err := f.s.CreateApproval(t.Context(), saved, request)
	if err != nil {
		t.Fatal(err)
	}
	w := f.call("POST", "/approvals/"+seeded.ID+"/approve", apAdminToken, "")
	if w.Code != 200 || w.Body.String() != "{\"ok\":true}\n" {
		t.Fatalf("approved: %d %q", w.Code, w.Body.String())
	}
	a, err := f.s.Approval(t.Context(), seeded.ID)
	if err != nil || a.Status != "approved" || a.Result != "done" {
		t.Fatalf("approval: %+v %v", a, err)
	}
	l, err := f.s.Lock(t.Context())
	if err != nil || !strings.Contains(l.Reason, "freeze") {
		t.Fatalf("lock: %+v %v", l, err)
	}
}

func TestApprovalResultWire(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"operation_id":"op1"}`, "operation op1"},
		{`{"run_id":1}`, "run 1"},
		{`{"backup_run_id":2}`, "run 2"},
		{`{"state_backup_run_id":3}`, "run 3"},
		{`{"run_id":0}`, "run 0"},
		{`{"run_id":1.5}`, "run 1.5"},
		{`{"run_id":1e9}`, "run 1e9"},
		{`{"run_id":999999999999999999999999}`, "run 999999999999999999999999"},
		{`{"operation_id":42,"backup_run_id":4}`, "run 4"},
		{`{"run_id":"3"}`, "done"},
		{`{"run_id":null}`, "done"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			c := newCapture()
			c.WriteHeader(202)
			_, _ = c.Write([]byte(tc.body))
			if got := approvalResult(c); got != tc.want {
				t.Fatalf("result %q want %q", got, tc.want)
			}
		})
	}
}

func TestAcceptedSharedContracts(t *testing.T) {
	var _ func(state.Approval) api.ApprovalInfo = viewApproval //nolint:staticcheck // The explicit signature checks the wire contract.
	var _ func([]string, string) api.ActionPlan = describe     //nolint:staticcheck // The explicit signature checks the wire contract.
	_ = api.OperationAccepted{}
	_ = api.ApprovalHeld{}
	_ = api.ApprovalRejected{}
	_ = api.JobStarted{}
	_ = api.BackupStarted{}
	_ = api.StateBackupStarted{}
	_ = api.JobCancelled{}
}
