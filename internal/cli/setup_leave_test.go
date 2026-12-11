package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"kedgr/internal/engine"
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
	nodeRoles      map[string]string
	resolveNodes   []engine.Node
	resolveRemotes []engine.Remote
	onResolve      func()
	peerLeft       *bool
	leftDownAt     int
	unregisteredID string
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
		if code == 0 && h.leftDownAt > 0 {
			code = 1
			errout = "api1 is ready; drain it and stop it, or use setup --leave\n"
		}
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
		if h.peerLeft != nil {
			*h.peerLeft = true
		}
		h.mu.Unlock()
		return h.fake.runHelper(h.isManager, "swarm-leave", nil, in), nil

	case strings.Contains(script, "systemctl disable --now kedgr-node"):
		h.record("disable-node")
		h.unitDisabled = true
		h.nodeActive = false
		h.nodeEnabled = false
		h.mu.Unlock()
		return setup.Result{}, nil

	case strings.Contains(script, " agent node-resolve "):
		_, after, _ := strings.Cut(script, " agent node-resolve ")
		fields := strings.Fields(after)
		var args []string
		for _, f := range fields {
			if strings.HasPrefix(f, "<") {
				break
			}
			args = append(args, strings.Trim(f, "'"))
		}
		name, addr, hasAddr, ok := parseNodeResolveArgs(args)
		if !ok {
			h.mu.Unlock()
			return setup.Result{Code: 2, Stderr: []byte(nodeResolveUsage + "\n")}, nil
		}
		if h.onResolve != nil {
			h.onResolve()
		}
		var nodes []engine.Node
		if h.resolveNodes != nil {
			nodes = slices.Clone(h.resolveNodes)
		} else {
			nodes = append(nodes, engine.Node{ID: h.nodeID, Hostname: "pg", Role: "manager", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "pg"}})
			h.fake.mu.Lock()
			for id, labels := range h.fake.managerNodes {
				if id == h.nodeID {
					continue
				}
				role := "worker"
				if r, ok := h.nodeRoles[id]; ok {
					role = r
				}
				nodeState := "ready"
				if id == h.fake.joinNodeID && h.peerLeft != nil && *h.peerLeft {
					if h.leftDownAt > 0 {
						h.leftDownAt--
					} else {
						nodeState = "down"
					}
				}
				nodes = append(nodes, engine.Node{
					ID:           id,
					Hostname:     labels["kedgr.server"],
					Role:         role,
					State:        nodeState,
					Availability: "active",
					Labels:       labels,
				})
			}
			h.fake.mu.Unlock()
		}
		var remotes []engine.Remote
		if h.resolveRemotes != nil {
			remotes = slices.Clone(h.resolveRemotes)
		} else if h.serverDigest != "" {
			remotes = append(remotes, engine.Remote{
				NodeID:  h.fake.joinNodeID,
				Address: netip.MustParseAddrPort("172.31.250.11:7711"),
			})
		}
		h.mu.Unlock()
		reply := resolveNodeForLeave(name, addr, hasAddr, h.nodeID, "pg", nodes, remotes)
		body, _ := json.Marshal(reply)
		return setup.Result{Stdout: append(body, '\n')}, nil

	case strings.Contains(script, " agent server-unregister "):
		h.record("unregister")
		h.unregistered = true
		if _, after, ok := strings.Cut(script, " agent server-unregister "); ok {
			fields := strings.Fields(after)
			if len(fields) > 0 {
				h.unregisteredID = strings.Trim(fields[0], "'")
			}
		}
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
	peerLeft := false
	mgr := &leaveFakeHost{nodeFakeHost: mgrNode, events: &events, peerLeft: &peerLeft}
	box := &leaveFakeHost{nodeFakeHost: boxNode, events: &events, peerLeft: &peerLeft}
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

func TestLeaveIdentityStateRetryAndManagerRefusals(t *testing.T) {
	const (
		api1NodeID = "nodeapi100000000000000001"
		api2NodeID = "nodeapi200000000000000002"
	)
	dir := writeClusterManifest(t, twoServerNodeOverlay)

	t.Run("J2-1/SSH host reaching another node in same Swarm is refused before drain", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			name := "real"
			if dry {
				name = "dry-run"
			}
			t.Run(name, func(t *testing.T) {
				mgr, box, fake, events, _ := makeLeavePair(t, api1NodeID)
				// Both api1 and api2 are members of the Swarm, but SSH for api1 reaches api2!
				fake.mu.Lock()
				fake.managerNodes[api2NodeID] = map[string]string{"kedgr.server": "api2"}
				fake.mu.Unlock()
				box.nodeID = api2NodeID
				_ = mgr

				args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
				if dry {
					args = append(args, "--dry-run")
				}
				code, out, errout := runSetupCtx(t.Context(), args...)
				if code != 1 || errout != "" {
					t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
				}
				var report setupReport
				if err := json.Unmarshal([]byte(out), &report); err != nil {
					t.Fatalf("decode: %v\n%s", err, out)
				}
				last := report.Steps[len(report.Steps)-1]
				want := "SSH host does not match Swarm node for api1; check servers.api1.ssh before leaving"
				if last.Step != "cluster" || last.Status != setup.StatusFailed || last.Detail != want {
					t.Fatalf("last step = %+v, want failed cluster %q", last, want)
				}
				if len(*events) != 0 {
					t.Fatalf("mutations ran on mismatched SSH host: %v", *events)
				}
			})
		}
	})

	t.Run("J2-2/unreadable or transitional Swarm state stops without entering recovery", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(*setupServer)
			want   string
		}{
			{
				name: "docker stopped",
				mutate: func(s *setupServer) {
					s.probe = strings.ReplaceAll(s.probe, "docker_active=active", "docker_active=inactive")
					s.probe = strings.ReplaceAll(s.probe, "swarm=active false", "swarm=")
				},
				want: "cannot read this server's Swarm state; Docker is not running",
			},
			{
				name: "empty swarm state",
				mutate: func(s *setupServer) {
					s.probe = strings.ReplaceAll(s.probe, "swarm=active false", "swarm=")
				},
				want: "cannot read this server's Swarm state",
			},
			{
				name: "locked swarm state",
				mutate: func(s *setupServer) {
					s.probe = strings.ReplaceAll(s.probe, "swarm=active false", "swarm=locked false")
				},
				want: "cannot leave while this server's Swarm state is locked",
			},
			{
				name: "pending swarm state",
				mutate: func(s *setupServer) {
					s.probe = strings.ReplaceAll(s.probe, "swarm=active false", "swarm=pending false")
				},
				want: "cannot leave while this server's Swarm state is pending",
			},
			{
				name: "error swarm state",
				mutate: func(s *setupServer) {
					s.probe = strings.ReplaceAll(s.probe, "swarm=active false", "swarm=error false")
				},
				want: "cannot leave while this server's Swarm state is error",
			},
		}
		for _, tc := range cases {
			for _, dry := range []bool{false, true} {
				mode := "real"
				if dry {
					mode = "dry-run"
				}
				t.Run(tc.name+"/"+mode, func(t *testing.T) {
					_, box, _, events, _ := makeLeavePair(t, api1NodeID)
					tc.mutate(box.base)
					args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
					if dry {
						args = append(args, "--dry-run")
					}
					code, out, errout := runSetupCtx(t.Context(), args...)
					if code != 1 || errout != "" {
						t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
					}
					var report setupReport
					if err := json.Unmarshal([]byte(out), &report); err != nil {
						t.Fatalf("decode: %v\n%s", err, out)
					}
					last := report.Steps[len(report.Steps)-1]
					if last.Step != "cluster" || last.Status != setup.StatusFailed || last.Detail != tc.want {
						t.Fatalf("last step = %+v, want failed cluster %q", last, tc.want)
					}
					if len(*events) != 0 {
						t.Fatalf("mutations ran with uncertain Swarm state: %v", *events)
					}
				})
			}
		}
	})

	t.Run("J2-3/inactive retry with zero matches refuses instead of succeeding", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				mgr, box, fake, events, _ := makeLeavePair(t, api1NodeID)
				box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=active false", "swarm=inactive false")
				fake.mu.Lock()
				delete(fake.managerNodes, api1NodeID)
				fake.mu.Unlock()
				mgr.serverDigest = ""

				args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
				if dry {
					args = append(args, "--dry-run")
				}
				code, out, errout := runSetupCtx(t.Context(), args...)
				if code != 1 || errout != "" {
					t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
				}
				var report setupReport
				if err := json.Unmarshal([]byte(out), &report); err != nil {
					t.Fatalf("decode: %v\n%s", err, out)
				}
				last := report.Steps[len(report.Steps)-1]
				want := "server api1 was not found in the Swarm or registration store; cannot verify leave cleanup"
				if last.Step != "cluster" || last.Status != setup.StatusFailed || last.Detail != want {
					t.Fatalf("last step = %+v, want failed cluster %q", last, want)
				}
				if len(*events) != 0 {
					t.Fatalf("mutations ran when retry lookup found zero matches: %v", *events)
				}
			})
		}
	})

	t.Run("J2-4/non-agent manager is refused before drain in real and dry-run", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				mgr, box, _, events, _ := makeLeavePair(t, api1NodeID)
				mgr.nodeRoles = map[string]string{api1NodeID: "manager"}
				box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=active false", "swarm=active true")
				args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
				if dry {
					args = append(args, "--dry-run")
				}
				code, out, errout := runSetupCtx(t.Context(), args...)
				if code != 1 || errout != "" {
					t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
				}
				var report setupReport
				if err := json.Unmarshal([]byte(out), &report); err != nil {
					t.Fatalf("decode: %v\n%s", err, out)
				}
				last := report.Steps[len(report.Steps)-1]
				want := "api1 is a Swarm manager; demote it with docker node demote before leaving"
				if last.Step != "cluster" || last.Status != setup.StatusFailed || last.Detail != want {
					t.Fatalf("last step = %+v, want failed cluster %q", last, want)
				}
				if len(*events) != 0 {
					t.Fatalf("drain or mutations ran on non-agent manager: %v", *events)
				}
			})
		}
	})

	t.Run("J2-1/ambiguous Swarm nodes are refused before drain", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				mgr, _, _, events, _ := makeLeavePair(t, api1NodeID)
				mgr.resolveNodes = []engine.Node{
					{ID: mgr.nodeID, Hostname: "pg", Role: "manager", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "pg"}},
					{ID: api1NodeID, Hostname: "api1", Role: "worker", State: "ready", Availability: "active"},
					{ID: api2NodeID, Hostname: "api1", Role: "worker", State: "down", Availability: "active"},
				}
				args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
				if dry {
					args = append(args, "--dry-run")
				}
				code, out, errout := runSetupCtx(t.Context(), args...)
				if code != 1 || errout != "" {
					t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
				}
				var report setupReport
				if err := json.Unmarshal([]byte(out), &report); err != nil {
					t.Fatalf("decode: %v\n%s", err, out)
				}
				last := report.Steps[len(report.Steps)-1]
				want := "server api1 matches more than one Swarm node; resolve the name conflict before leaving"
				if last.Step != "cluster" || last.Status != setup.StatusFailed || last.Detail != want {
					t.Fatalf("last step = %+v, want failed cluster %q", last, want)
				}
				if len(*events) != 0 {
					t.Fatalf("mutations ran on ambiguous Swarm nodes: %v", *events)
				}
			})
		}
	})

	t.Run("J2-3/inactive retry resolves unlabeled hostname node and completes cleanup", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				mgr, box, _, events, _ := makeLeavePair(t, api1NodeID)
				box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=active false", "swarm=inactive false")
				// Unlabeled down node named only by hostname "api1".
				mgr.resolveNodes = []engine.Node{
					{ID: mgr.nodeID, Hostname: "pg", Role: "manager", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "pg"}},
					{ID: api1NodeID, Hostname: "api1", Role: "worker", State: "down", Availability: "drain"},
				}
				args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
				if dry {
					args = append(args, "--dry-run")
				}
				code, out, errout := runSetupCtx(t.Context(), args...)
				if code != 0 || errout != "" {
					t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
				}
				var report setupReport
				if err := json.Unmarshal([]byte(out), &report); err != nil {
					t.Fatalf("decode: %v\n%s", err, out)
				}
				byName := map[string]setup.StepResult{}
				for _, st := range report.Steps {
					byName[st.Step] = st
				}
				if byName["drain"].Status != setup.StatusOK || byName["swarm"].Status != setup.StatusOK {
					t.Fatalf("expected drain and swarm skipped as ok on inactive retry: %+v", report.Steps)
				}
				if dry {
					if byName["unregister"].Status != setup.StatusWouldChange || byName["remove"].Status != setup.StatusWouldChange {
						t.Fatalf("dry-run retry steps = %+v", report.Steps)
					}
					if len(*events) != 0 {
						t.Fatalf("dry-run mutated: %v", *events)
					}
				} else {
					if mgr.unregisteredID != api1NodeID || !mgr.managerRemoved {
						t.Fatalf("unregisteredID=%q managerRemoved=%v, want %q and true", mgr.unregisteredID, mgr.managerRemoved, api1NodeID)
					}
					if !slices.Equal(*events, []string{"disable-node", "unregister", "remove"}) {
						t.Fatalf("events = %v, want [disable-node unregister remove]", *events)
					}
				}
			})
		}
	})

	t.Run("J2-3/inactive retry finds registration-only node and unregisters verified ID", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				mgr, box, fake, events, _ := makeLeavePair(t, api1NodeID)
				box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=active false", "swarm=inactive false")
				fake.mu.Lock()
				delete(fake.managerNodes, api1NodeID)
				fake.mu.Unlock()
				// Not in Swarm anymore, but still in the registration store for 172.31.250.11.
				mgr.resolveRemotes = []engine.Remote{{NodeID: api1NodeID, Address: netip.MustParseAddrPort("172.31.250.11:7711")}}

				args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
				if dry {
					args = append(args, "--dry-run")
				}
				code, out, errout := runSetupCtx(t.Context(), args...)
				if code != 0 || errout != "" {
					t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
				}
				if !dry {
					if mgr.unregisteredID != api1NodeID {
						t.Fatalf("unregisteredID=%q, want %q", mgr.unregisteredID, api1NodeID)
					}
					if !slices.Equal(*events, []string{"disable-node", "unregister"}) {
						t.Fatalf("events = %v, want [disable-node unregister]", *events)
					}
				}
			})
		}
	})

	t.Run("J2-3/inactive retry with multiple matches refuses instead of succeeding", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				mgr, box, _, events, _ := makeLeavePair(t, api1NodeID)
				box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=active false", "swarm=inactive false")
				// Swarm has api1NodeID, registration store has a conflicting api2NodeID at the same address.
				mgr.resolveRemotes = []engine.Remote{{NodeID: api2NodeID, Address: netip.MustParseAddrPort("172.31.250.11:7711")}}

				args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
				if dry {
					args = append(args, "--dry-run")
				}
				code, out, errout := runSetupCtx(t.Context(), args...)
				if code != 1 || errout != "" {
					t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
				}
				var report setupReport
				if err := json.Unmarshal([]byte(out), &report); err != nil {
					t.Fatalf("decode: %v\n%s", err, out)
				}
				last := report.Steps[len(report.Steps)-1]
				want := "server api1 matches more than one Swarm node or registration; resolve the conflict before retrying leave"
				if last.Step != "cluster" || last.Status != setup.StatusFailed || last.Detail != want {
					t.Fatalf("last step = %+v, want failed cluster %q", last, want)
				}
				if len(*events) != 0 {
					t.Fatalf("mutations ran on ambiguous retry: %v", *events)
				}
			})
		}
	})
}

func TestLeaveWaitsForNodeDownBeforeRemove(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const joinNodeID = "nodeapi100000000000000001"
		dir := writeClusterManifest(t, twoServerNodeOverlay)
		mgr, _, _, events, _ := makeLeavePair(t, joinNodeID)
		// Swarm reports api1 as still ready for 2 polls after swarm-leave before marking it down.
		mgr.leftDownAt = 2

		code, out, errout := runSetupCtx(t.Context(), "-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json")
		if code != 0 || errout != "" {
			t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
		}
		if !mgr.managerRemoved || !slices.Equal(*events, []string{"drain", "swarm-leave", "disable-node", "unregister", "remove"}) {
			t.Fatalf("managerRemoved=%v events=%v", mgr.managerRemoved, *events)
		}
	})
}

func TestLeaveInactiveBranchRequiresDownNode(t *testing.T) {
	const (
		api1NodeID = "nodeapi100000000000000001"
		api2NodeID = "nodeapi200000000000000002"
	)
	dir := writeClusterManifest(t, twoServerNodeOverlay)

	t.Run("live ready node with inactive SSH host is refused before unregister", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					mgr, box, _, events, _ := makeLeavePair(t, api1NodeID)
					// SSH host is in no Swarm, while Swarm still reports api1 as ready.
					box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=active false", "swarm=inactive false")
					mgr.resolveNodes = []engine.Node{
						{ID: mgr.nodeID, Hostname: "pg", Role: "manager", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "pg"}},
						{ID: api1NodeID, Hostname: "api1", Role: "worker", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "api1"}},
					}

					args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
					if dry {
						args = append(args, "--dry-run")
					}
					code, out, errout := runSetupCtx(t.Context(), args...)
					if code != 1 || errout != "" {
						t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
					}
					var report setupReport
					if err := json.Unmarshal([]byte(out), &report); err != nil {
						t.Fatalf("decode: %v\n%s", err, out)
					}
					last := report.Steps[len(report.Steps)-1]
					want := "api1 is still up in the Swarm but its SSH host is in no Swarm; check servers.api1.ssh"
					if last.Step != "cluster" || last.Status != setup.StatusFailed || last.Detail != want {
						t.Fatalf("last step = %+v, want failed cluster %q", last, want)
					}
					if len(*events) != 0 || mgr.unregistered || mgr.managerRemoved || box.unitDisabled {
						t.Fatalf("mutations ran while node was still up: events=%v unreg=%v removed=%v disabled=%v",
							*events, mgr.unregistered, mgr.managerRemoved, box.unitDisabled)
					}
				})
			})
		}
	})

	t.Run("inactive host waits for node to become down with same ID then completes cleanup", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					mgr, box, _, events, _ := makeLeavePair(t, api1NodeID)
					box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=active false", "swarm=inactive false")
					// Simulate node that just left and transitions ready -> down after 2 polls.
					*mgr.peerLeft = true
					mgr.leftDownAt = 2

					args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
					if dry {
						args = append(args, "--dry-run")
					}
					code, out, errout := runSetupCtx(t.Context(), args...)
					if code != 0 || errout != "" {
						t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
					}
					if dry {
						if len(*events) != 0 || mgr.unregistered || mgr.managerRemoved {
							t.Fatalf("dry-run mutated: events=%v unreg=%v removed=%v", *events, mgr.unregistered, mgr.managerRemoved)
						}
					} else {
						if mgr.unregisteredID != api1NodeID || !mgr.managerRemoved || !slices.Equal(*events, []string{"disable-node", "unregister", "remove"}) {
							t.Fatalf("unregID=%q removed=%v events=%v", mgr.unregisteredID, mgr.managerRemoved, *events)
						}
					}
				})
			})
		}
	})

	t.Run("inactive host refuses if node ID changes while waiting for down", func(t *testing.T) {
		for _, dry := range []bool{false, true} {
			mode := "real"
			if dry {
				mode = "dry-run"
			}
			t.Run(mode, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					mgr, box, _, events, _ := makeLeavePair(t, api1NodeID)
					box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=active false", "swarm=inactive false")
					polls := 0
					mgr.onResolve = func() {
						polls++
						if polls == 1 {
							mgr.resolveNodes = []engine.Node{
								{ID: mgr.nodeID, Hostname: "pg", Role: "manager", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "pg"}},
								{ID: api1NodeID, Hostname: "api1", Role: "worker", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "api1"}},
							}
						} else {
							mgr.resolveNodes = []engine.Node{
								{ID: mgr.nodeID, Hostname: "pg", Role: "manager", State: "ready", Availability: "active", Labels: map[string]string{"kedgr.server": "pg"}},
								{ID: api2NodeID, Hostname: "api1", Role: "worker", State: "down", Availability: "active", Labels: map[string]string{"kedgr.server": "api1"}},
							}
						}
					}

					args := []string{"-e", "p5", "--server", "api1", "--leave", "--manifest-dir", dir, "--json"}
					if dry {
						args = append(args, "--dry-run")
					}
					code, out, errout := runSetupCtx(t.Context(), args...)
					if code != 1 || errout != "" {
						t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
					}
					var report setupReport
					if err := json.Unmarshal([]byte(out), &report); err != nil {
						t.Fatalf("decode: %v\n%s", err, out)
					}
					last := report.Steps[len(report.Steps)-1]
					want := "server api1 no longer resolves to its verified Swarm node"
					if last.Step != "cluster" || last.Status != setup.StatusFailed || last.Detail != want {
						t.Fatalf("last step = %+v, want failed cluster %q", last, want)
					}
					if len(*events) != 0 || mgr.unregistered || mgr.managerRemoved {
						t.Fatalf("mutations ran after node ID changed: events=%v", *events)
					}
				})
			})
		}
	})
}
