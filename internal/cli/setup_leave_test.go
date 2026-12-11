package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/setup"
)

type leaveFakeHost struct {
	*nodeFakeHost
	mu             sync.Mutex
	events         *[]string
	drainCode      int
	drainOut       string
	drainErr       string
	removeCode     int
	removeOut      string
	removeErr      string
	swarmLeft      bool
	unitDisabled   bool
	unregistered   bool
	managerRemoved bool
}

func (h *leaveFakeHost) record(ev string) {
	if h.events != nil {
		*h.events = append(*h.events, ev)
	}
}

func (h *leaveFakeHost) Run(ctx context.Context, script string, stdin io.Reader) (setup.Result, error) {
	var in []byte
	if stdin != nil {
		var err error
		in, err = io.ReadAll(stdin)
		if err != nil {
			return setup.Result{}, err
		}
	}
	h.mu.Lock()
	switch {
	case strings.Contains(script, " agent server-op drain "):
		dry := strings.Contains(script, "--dry-run")
		if dry {
			h.record("drain-dry-run")
		} else {
			h.record("drain")
		}
		code, out, errout := h.drainCode, h.drainOut, h.drainErr
		h.mu.Unlock()
		if code != 0 {
			return setup.Result{Code: code, Stderr: []byte(errout)}, nil
		}
		if out == "" {
			if dry {
				out = "would drain api1\n"
			} else {
				out = "drained api1; every moved task is ready elsewhere\n"
			}
		}
		return setup.Result{Stdout: []byte(out)}, nil

	case strings.Contains(script, " agent server-op remove "):
		h.record("remove")
		code, out, errout := h.removeCode, h.removeOut, h.removeErr
		if code == 0 {
			h.managerRemoved = true
			h.fake.mu.Lock()
			delete(h.fake.managerNodes, h.fake.joinNodeID)
			h.fake.mu.Unlock()
		}
		h.mu.Unlock()
		if code != 0 {
			return setup.Result{Code: code, Stderr: []byte(errout)}, nil
		}
		if out == "" {
			out = "removed api1 node " + h.fake.joinNodeID + "\n"
		}
		return setup.Result{Stdout: []byte(out)}, nil

	case strings.Contains(script, " agent swarm-leave"):
		h.record("swarm-leave")
		h.swarmLeft = true
		h.mu.Unlock()
		return h.fake.runHelper(h.isManager, "swarm-leave", nil, in), nil

	case strings.Contains(script, "systemctl disable --now kedgr-node"):
		h.record("disable-node")
		h.unitDisabled = true
		h.nodeActive = false
		h.nodeEnabled = false
		h.mu.Unlock()
		return setup.Result{}, nil

	case strings.Contains(script, " agent server-unregister "):
		h.record("unregister")
		h.unregistered = true
		h.mu.Unlock()
		return h.nodeFakeHost.Run(ctx, script, bytes.NewReader(in))
	}
	h.mu.Unlock()
	return h.nodeFakeHost.Run(ctx, script, bytes.NewReader(in))
}

func makeLeavePair(t *testing.T, joinNodeID string) (*leaveFakeHost, *leaveFakeHost, *joinClusterFake, *[]string, map[string]*recordingRunner) {
	t.Helper()
	fake := newJoinClusterFake(t, joinNodeID)
	var events []string
	mgrNode := &nodeFakeHost{
		joinFakeHost: &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"},
		serverDigest: testNodeDigest,
	}
	boxNode := makeExistingNodeBox(t, fake, joinNodeID, "")
	mgr := &leaveFakeHost{nodeFakeHost: mgrNode, events: &events}
	box := &leaveFakeHost{nodeFakeHost: boxNode, events: &events}
	rec := withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
	return mgr, box, fake, &events, rec
}

func TestLeaveUsageValidation(t *testing.T) {
	dir := writeClusterManifest(t, twoServerNodeOverlay)
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"missing --server", []string{"--leave", "-e", "p5", "--manifest-dir", dir}, "--leave requires --server"},
		{"with --host", []string{"--leave", "-e", "p5", "--host", "ops@api1", "--manifest-dir", dir}, "--leave requires --server"},
		{"with --local", []string{"--leave", "-e", "p5", "--local", "--manifest-dir", dir}, "--leave requires --server"},
		{"targeting agent server", []string{"--leave", "-e", "p5", "--server", "pg", "--manifest-dir", dir}, "agent's server"},
		{"with --remove", []string{"--leave", "--remove", "-e", "p5", "--server", "api1", "--manifest-dir", dir}, "--leave"},
		{"with --new-token", []string{"--leave", "--new-token", "-e", "p5", "--server", "api1", "--manifest-dir", dir}, "--new-token"},
		{"with --binary", []string{"--leave", "--binary", "/tmp/k", "-e", "p5", "--server", "api1", "--manifest-dir", dir}, "--binary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolatedUserConfig(t)
			saved := newSetupRunner
			t.Cleanup(func() { newSetupRunner = saved })
			newSetupRunner = func(host string, _ bool) (setup.Runner, error) {
				t.Fatalf("opened SSH runner for %q on invalid --leave command", host)
				return nil, nil
			}
			code, out, errout := runSetupCtx(t.Context(), tc.args...)
			if code != 2 || out != "" || !strings.Contains(errout, tc.want) || !strings.Contains(errout, "usage: kedgr setup") {
				t.Fatalf("%s: exit %d, out %q, err %q, want exit 2 containing %q", tc.name, code, out, errout, tc.want)
			}
		})
	}
}

func TestLeaveRefusesPinnedOrAnywhereData(t *testing.T) {
	const joinNodeID = "nodeapi100000000000000001"
	dir := writeClusterManifest(t, twoServerNodeOverlay)
	for _, tc := range []struct {
		name       string
		hasApplied string
		placements string
		want       string
	}{
		{
			name:       "pinned app on server",
			hasApplied: "applied",
			placements: `{"apps":[{"app":"web","kind":"image","has_data":false,"pinned":true,"servers":["api1"]}]}`,
			want:       "app shop/p5/web is placed on api1; move it first",
		},
		{
			name:       "applied Anywhere app with data",
			hasApplied: "applied",
			placements: `{"apps":[{"app":"db","kind":"image","has_data":true,"pinned":false,"roles":[{"role":"db","has_data":true}]}]}`,
			want:       "app shop/p5/db has data and names no server; set placement.server before draining a server",
		},
		{
			name:       "applied OnLabels app with data",
			hasApplied: "applied",
			placements: `{"apps":[{"app":"db","kind":"image","has_data":true,"pinned":false,"roles":[{"role":"db","has_data":true,"labels":{"tier":"db"}}]}]}`,
			want:       "app shop/p5/db has data and names no server; set placement.server before draining a server",
		},
		{
			name:       "retained data on server",
			hasApplied: "empty",
			placements: `{"apps":[],"retained":[{"app":"pg","server":"api1"}]}`,
			want:       "app shop/p5/pg kept its data on api1; remove its volumes or deploy it there first",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, _, _, events, _ := makeLeavePair(t, joinNodeID)
			mgr.hasApplied = tc.hasApplied
			mgr.appliedPlacements = tc.placements

			code, out, errout := runSetupCtx(t.Context(), "-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json")
			if code != 1 || errout != "" {
				t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
			}
			var report setupReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatalf("decode report: %v\n%s", err, out)
			}
			last := report.Steps[len(report.Steps)-1]
			if last.Step != "placement" || last.Status != setup.StatusFailed || last.Detail != tc.want {
				t.Fatalf("last step = %+v, want failed placement %q", last, tc.want)
			}
			if len(*events) != 0 {
				t.Fatalf("mutating events ran after placement refusal: %v", *events)
			}
		})
	}
}

func TestLeaveExecutesStepsInOrder(t *testing.T) {
	const joinNodeID = "nodeapi100000000000000001"
	dir := writeClusterManifest(t, twoServerNodeOverlay)
	mgr, box, fake, events, rec := makeLeavePair(t, joinNodeID)
	fake.handleLeave = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			http.Error(w, "unexpected force query: "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
	}

	code, out, errout := runSetupCtx(t.Context(), "-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json")
	if code != 0 || errout != "" {
		t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
	}
	var report struct {
		Server string             `json:"server"`
		DryRun bool               `json:"dry_run"`
		Leave  bool               `json:"leave"`
		Steps  []setup.StepResult `json:"steps"`
		OK     bool               `json:"ok"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out)
	}
	if !report.OK || !report.Leave || report.Server != "api1" {
		t.Fatalf("report = %+v", report)
	}
	wantSteps := []string{"connect", "cluster", "placement", "drain", "swarm", "node", "unregister", "remove"}
	var gotSteps []string
	for _, st := range report.Steps {
		gotSteps = append(gotSteps, st.Step)
	}
	if !slices.Equal(gotSteps, wantSteps) {
		t.Fatalf("steps = %v, want %v", gotSteps, wantSteps)
	}
	wantEvents := []string{"drain", "swarm-leave", "disable-node", "unregister", "remove"}
	if !slices.Equal(*events, wantEvents) {
		t.Fatalf("event order = %v, want %v", *events, wantEvents)
	}
	if scriptIndex(rec["ops@pg"].scripts, "agent server-op drain 'api1' 'root'") < 0 {
		t.Errorf("drain did not invoke kedgr agent server-op drain on ops@pg: %v", rec["ops@pg"].scripts)
	}
	if scriptIndex(rec["ops@pg"].scripts, "agent server-op remove 'api1' 'root'") < 0 {
		t.Errorf("remove did not invoke kedgr agent server-op remove on ops@pg: %v", rec["ops@pg"].scripts)
	}
	if !box.swarmLeft || !box.unitDisabled || !mgr.unregistered || !mgr.managerRemoved {
		t.Fatalf("state: swarmLeft=%v unitDisabled=%v unregistered=%v managerRemoved=%v", box.swarmLeft, box.unitDisabled, mgr.unregistered, mgr.managerRemoved)
	}
}

func TestLeaveDryRunListsStepsWithoutMutating(t *testing.T) {
	const joinNodeID = "nodeapi100000000000000001"
	dir := writeClusterManifest(t, twoServerNodeOverlay)
	_, _, _, events, _ := makeLeavePair(t, joinNodeID)

	code, out, errout := runSetupCtx(t.Context(), "-e", "p5", "--server", "api1", "--leave", "--dry-run", "--manifest-dir", dir, "--json")
	if code != 0 || errout != "" {
		t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
	}
	var report struct {
		Server string             `json:"server"`
		DryRun bool               `json:"dry_run"`
		Leave  bool               `json:"leave"`
		Steps  []setup.StepResult `json:"steps"`
		OK     bool               `json:"ok"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out)
	}
	if !report.OK || !report.DryRun || !report.Leave {
		t.Fatalf("report = %+v", report)
	}
	byName := map[string]setup.StepResult{}
	for _, st := range report.Steps {
		byName[st.Step] = st
	}
	for _, step := range []string{"drain", "swarm", "node", "unregister", "remove"} {
		if byName[step].Status != setup.StatusWouldChange {
			t.Errorf("dry-run step %s = %+v, want would_change", step, byName[step])
		}
	}
	if !slices.Equal(*events, []string{"drain-dry-run"}) {
		t.Fatalf("dry-run events = %v, want [drain-dry-run]", *events)
	}
}

func TestLeaveStopsIfDrainFails(t *testing.T) {
	const joinNodeID = "nodeapi100000000000000001"
	dir := writeClusterManifest(t, twoServerNodeOverlay)
	mgr, _, _, events, _ := makeLeavePair(t, joinNodeID)
	mgr.drainCode = 1
	mgr.drainErr = "drained api1, but shop/p5/web role web is not confirmed ready elsewhere after 10m0s\n"

	code, out, errout := runSetupCtx(t.Context(), "-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json")
	if code != 1 || errout != "" {
		t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
	}
	var report struct {
		Server string             `json:"server"`
		DryRun bool               `json:"dry_run"`
		Leave  bool               `json:"leave"`
		Steps  []setup.StepResult `json:"steps"`
		OK     bool               `json:"ok"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out)
	}
	last := report.Steps[len(report.Steps)-1]
	want := "drained api1, but shop/p5/web role web is not confirmed ready elsewhere after 10m0s"
	if last.Step != "drain" || last.Status != setup.StatusFailed || last.Detail != want {
		t.Fatalf("last step = %+v, want failed drain %q", last, want)
	}
	if !slices.Equal(*events, []string{"drain"}) {
		t.Fatalf("events after drain failure = %v, want [drain]", *events)
	}
}
