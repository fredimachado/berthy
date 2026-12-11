package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/setup"
	"kedgr/internal/setuptest"
	"kedgr/internal/swarmjoin"
)

// recordingRunner wraps a setup.Runner and records every script, stdin, stdout and stderr that crosses it.
type recordingRunner struct {
	inner   setup.Runner
	mu      sync.Mutex
	scripts []string
	stdins  [][]byte
	stdouts [][]byte
	stderrs [][]byte
}

func (r *recordingRunner) Target() string { return r.inner.Target() }

func (r *recordingRunner) Run(ctx context.Context, script string, stdin io.Reader) (setup.Result, error) {
	var in []byte
	if stdin != nil {
		var err error
		in, err = io.ReadAll(stdin)
		if err != nil {
			return setup.Result{}, err
		}
	}
	res, err := r.inner.Run(ctx, script, bytes.NewReader(in))
	r.mu.Lock()
	r.scripts = append(r.scripts, script)
	r.stdins = append(r.stdins, in)
	r.stdouts = append(r.stdouts, bytes.Clone(res.Stdout))
	r.stderrs = append(r.stderrs, bytes.Clone(res.Stderr))
	r.mu.Unlock()
	return res, err
}

// joinClusterFake backs both the manager's Docker and the joining box's Docker over in-memory pipes,
// dispatching real internal/swarmjoin helpers for join-key, join-token, swarm-join, node-label and join-token-rotate.
type joinClusterFake struct {
	t            *testing.T
	mu           sync.Mutex
	workerToken  string
	managerToken string
	swarmVersion uint64
	rotatedRole  string
	rotations    []string
	managerNodes map[string]map[string]string // nodeID -> labels
	nodeVersions map[string]uint64
	joinNodeID   string
	joined       bool
	joinReq      struct {
		ListenAddr    string
		AdvertiseAddr string
		DataPathAddr  string
		RemoteAddrs   []string
		JoinToken     string
	}
	failJoin    bool
	failLabel   bool
	failRotate  bool
	handleLeave func(http.ResponseWriter, *http.Request)
	keyPath     string
	mgrClient   *swarmjoin.Client
	joinClient  *swarmjoin.Client
}

func newJoinClusterFake(t *testing.T, joinNodeID string) *joinClusterFake {
	t.Helper()
	f := &joinClusterFake{
		t:            t,
		workerToken:  "SWMTKN-1-secret-worker-token-9876543210",
		managerToken: "SWMTKN-1-secret-manager-token-9876543210",
		swarmVersion: 11,
		managerNodes: map[string]map[string]string{
			"nodepg0000000000000000001": {"kedgr.server": "pg"},
		},
		nodeVersions: map[string]uint64{
			"nodepg0000000000000000001": 5,
		},
		joinNodeID: joinNodeID,
		keyPath:    filepath.Join(t.TempDir(), "join.key"),
	}
	f.mgrClient = swarmjoin.New(newPipeDialer(t, http.HandlerFunc(f.handleManager)))
	f.joinClient = swarmjoin.New(newPipeDialer(t, http.HandlerFunc(f.handleJoiner)))
	return f
}

func newPipeDialer(t *testing.T, h http.Handler) func(context.Context) (net.Conn, error) {
	t.Helper()
	conns := make(chan net.Conn)
	done := make(chan struct{})
	var once sync.Once
	pl := &testPipeListener{conns: conns, done: done, closeFn: func() { once.Do(func() { close(done) }) }}
	srv := httptest.NewUnstartedServer(h)
	if err := srv.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	srv.Listener = pl
	srv.Start()
	t.Cleanup(srv.Close)
	return func(ctx context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		select {
		case conns <- b:
			return a, nil
		case <-done:
		case <-ctx.Done():
		}
		_ = a.Close()
		_ = b.Close()
		return nil, net.ErrClosed
	}
}

func (f *joinClusterFake) handleManager(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/swarm":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Version": map[string]any{"Index": f.swarmVersion},
			"Spec":    map[string]any{"Name": "default"},
			"JoinTokens": map[string]any{
				"Worker":  f.workerToken,
				"Manager": f.managerToken,
			},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/swarm/update":
		if f.failRotate {
			http.Error(w, "rotate failed "+f.workerToken, http.StatusInternalServerError)
			return
		}
		if r.URL.Query().Get("rotateWorkerToken") == "true" {
			f.rotatedRole = "worker"
			f.rotations = append(f.rotations, "worker")
		} else if r.URL.Query().Get("rotateManagerToken") == "true" {
			f.rotatedRole = "manager"
			f.rotations = append(f.rotations, "manager")
		}
		f.swarmVersion++
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/nodes/"):
		id := strings.TrimPrefix(r.URL.Path, "/nodes/")
		labels, ok := f.managerNodes[id]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ID":      id,
			"Version": map[string]any{"Index": f.nodeVersions[id]},
			"Spec": map[string]any{
				"Role":         "worker",
				"Availability": "active",
				"Labels":       labels,
			},
		})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/nodes/") && strings.HasSuffix(r.URL.Path, "/update"):
		if f.failLabel {
			http.Error(w, "label update failed", http.StatusInternalServerError)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/nodes/"), "/update")
		var spec struct {
			Labels map[string]string `json:"Labels"`
		}
		if err := json.NewDecoder(r.Body).Decode(&spec); err != nil {
			http.Error(w, "bad spec", http.StatusBadRequest)
			return
		}
		f.managerNodes[id] = maps.Clone(spec.Labels)
		f.nodeVersions[id]++
		w.WriteHeader(http.StatusOK)
	default:
		http.Error(w, "unexpected manager path "+r.URL.Path, http.StatusNotFound)
	}
}

func (f *joinClusterFake) handleJoiner(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodPost && r.URL.Path == "/swarm/join" {
		if f.failJoin {
			http.Error(w, "join failed "+f.workerToken, http.StatusInternalServerError)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&f.joinReq); err != nil {
			http.Error(w, "bad join body", http.StatusBadRequest)
			return
		}
		f.joined = true
		if _, ok := f.managerNodes[f.joinNodeID]; !ok {
			f.managerNodes[f.joinNodeID] = map[string]string{}
			f.nodeVersions[f.joinNodeID] = 1
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/swarm/leave" {
		if f.handleLeave != nil {
			f.handleLeave(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Error(w, "unexpected joiner path "+r.URL.Path, http.StatusNotFound)
}

func (f *joinClusterFake) runHelper(isManager bool, name string, args []string, stdin []byte) setup.Result {
	saved := newSwarmJoinHelper
	newSwarmJoinHelper = func(string, io.Writer) (swarmJoinHelper, bool) {
		client := f.joinClient
		if isManager {
			client = f.mgrClient
		}
		return swarmJoinHelper{keyPath: f.keyPath, docker: client}, true
	}
	defer func() { newSwarmJoinHelper = saved }()
	var out, errout bytes.Buffer
	code := runSwarmJoinCommand(name, args, bytes.NewReader(stdin), &out, &errout)
	return setup.Result{Code: code, Stdout: out.Bytes(), Stderr: errout.Bytes()}
}

// joinFakeHost is a setup.Runner backed by setupServer plus real swarmjoin helper dispatch.
type joinFakeHost struct {
	base              *setupServer
	isManager         bool
	fake              *joinClusterFake
	nodeID            string
	reachFail         string // ADDRESS:PORT to refuse on agent reach
	mtu               string // answer of agent host-mtu
	overlayMTU        string // answer of docker network inspect MTU
	hasApplied        string // answer of agent has-applied-apps
	appliedPlacements string // answer of agent applied-placements
}

func (h *joinFakeHost) Target() string { return h.base.Target() }

func (h *joinFakeHost) Run(ctx context.Context, script string, stdin io.Reader) (setup.Result, error) {
	var in []byte
	if stdin != nil {
		var err error
		in, err = io.ReadAll(stdin)
		if err != nil {
			return setup.Result{}, err
		}
	}
	switch {
	case strings.Contains(script, " agent join-key"):
		return h.fake.runHelper(h.isManager, "join-key", nil, in), nil
	case strings.Contains(script, " agent join-token "):
		_, after, _ := strings.Cut(script, " agent join-token ")
		role := strings.Fields(after)[0]
		return h.fake.runHelper(h.isManager, "join-token", []string{role}, in), nil
	case strings.Contains(script, " agent swarm-join "):
		_, after, _ := strings.Cut(script, " agent swarm-join ")
		fields := strings.Fields(after)
		a := strings.Trim(fields[0], "'")
		b := strings.Trim(fields[1], "'")
		return h.fake.runHelper(h.isManager, "swarm-join", []string{a, b}, in), nil
	case strings.Contains(script, " agent join-token-rotate "):
		_, after, _ := strings.Cut(script, " agent join-token-rotate ")
		role := strings.Fields(after)[0]
		return h.fake.runHelper(h.isManager, "join-token-rotate", []string{role}, in), nil
	case strings.Contains(script, " agent node-label"):
		return h.fake.runHelper(h.isManager, "node-label", nil, in), nil
	case strings.Contains(script, " agent reach "):
		_, after, _ := strings.Cut(script, " agent reach ")
		addr := strings.Trim(strings.Fields(after)[0], "'")
		if h.reachFail != "" && addr == h.reachFail {
			return setup.Result{Code: 1, Stderr: []byte("reach: not reachable\n")}, nil
		}
		return setup.Result{Code: 0}, nil
	case strings.Contains(script, " agent host-mtu "):
		mtu := h.mtu
		if mtu == "" {
			mtu = "1500"
		}
		return setup.Result{Stdout: []byte(mtu + "\n")}, nil
	case strings.Contains(script, "com.docker.network.driver.mtu"):
		return setup.Result{Stdout: []byte(h.overlayMTU + "\n")}, nil
	case strings.Contains(script, " agent has-applied-apps "):
		ans := h.hasApplied
		if ans == "" {
			ans = "empty"
		}
		return setup.Result{Stdout: []byte(ans + "\n")}, nil
	case strings.Contains(script, " agent applied-placements "):
		ans := h.appliedPlacements
		if ans == "" {
			ans = `{"apps":[]}`
		}
		return setup.Result{Stdout: []byte(ans + "\n")}, nil
	case strings.Contains(script, "docker info --format '{{.Swarm.NodeID}}'"):
		return setup.Result{Stdout: []byte(h.nodeID + "\n")}, nil
	case strings.Contains(script, "docker node ls --format '{{.ID}}'"):
		h.fake.mu.Lock()
		ids := slices.Sorted(maps.Keys(h.fake.managerNodes))
		h.fake.mu.Unlock()
		return setup.Result{Stdout: []byte(strings.Join(ids, "\n") + "\n")}, nil
	}
	return h.base.Run(ctx, script, bytes.NewReader(in))
}

func inactiveFreshBox(t *testing.T, target, ip string) *setupServer {
	t.Helper()
	withSetupBuild(t, elfBinary(t))
	p := setuptest.NewProbeFacts(requestedNetwork)
	p["addr"] = []string{ip + "/24"}
	p["swarm"] = []string{"inactive false"}
	return &setupServer{probe: renderProbe(p), target: target}
}

func installedManagerBox(t *testing.T, target, ip string) *setupServer {
	t.Helper()
	s := installedServer(t, target)
	s.probe = strings.ReplaceAll(s.probe, "172.31.250.10", ip)
	s.config = strings.ReplaceAll(s.config, "172.31.250.10", ip)
	return s
}

func withRecordedRunners(t *testing.T, byHost map[string]setup.Runner) map[string]*recordingRunner {
	t.Helper()
	isolatedUserConfig(t)
	saved, savedHidden := newSetupRunner, hiddenInput
	hiddenInput = func() (func(context.Context) ([]byte, error), bool) { return nil, false }
	t.Cleanup(func() { newSetupRunner, hiddenInput = saved, savedHidden })
	rec := map[string]*recordingRunner{}
	for k, r := range byHost {
		rec[k] = &recordingRunner{inner: r}
	}
	newSetupRunner = func(host string, local bool) (setup.Runner, error) {
		r, ok := rec[host]
		if !ok {
			t.Fatalf("unexpected runner target %q", host)
		}
		return r, nil
	}
	return rec
}

func TestJoinNeverSendsTheTokenInClear(t *testing.T) {
	const overlay = `servers:
  pg:
    ssh: ops@pg
    address: 172.31.250.10
    agent: true
  api1:
    ssh: ops@api1
    address: 172.31.250.11
    labels:
      tier: api
`
	dir := writeClusterManifest(t, overlay)
	const joinNodeID = "nodeapi100000000000000001"
	fake := newJoinClusterFake(t, joinNodeID)
	mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
	box := &joinFakeHost{base: inactiveFreshBox(t, "ops@api1", "172.31.250.11"), isManager: false, fake: fake, nodeID: joinNodeID}
	rec := withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
	t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

	code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
	if code != 0 || errout != "" {
		t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
	}
	var report setupReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, out)
	}
	wantSteps := []string{"connect", "check", "docker", "user", "binary", "cluster", "preflight", "placement", "swarm", "label", "rotate", "node", "verify"}
	var gotSteps []string
	byName := map[string]setup.StepResult{}
	for _, st := range report.Steps {
		gotSteps = append(gotSteps, st.Step)
		byName[st.Step] = st
	}
	if !slices.Equal(gotSteps, wantSteps) {
		t.Fatalf("steps = %v, want %v", gotSteps, wantSteps)
	}
	if byName["swarm"].Status != setup.StatusChanged || byName["swarm"].Detail != "joined as worker advertising 172.31.250.11" {
		t.Errorf("swarm step = %+v", byName["swarm"])
	}
	if byName["label"].Status != setup.StatusChanged || byName["label"].Detail != "kedgr.server=api1 tier=api" {
		t.Errorf("label step = %+v", byName["label"])
	}
	if byName["rotate"].Status != setup.StatusChanged || byName["rotate"].Detail != "rotated the worker join token" {
		t.Errorf("rotate step = %+v", byName["rotate"])
	}

	fake.mu.Lock()
	joinReq := fake.joinReq
	joined := fake.joined
	rotated := fake.rotatedRole
	apiLabels := maps.Clone(fake.managerNodes[joinNodeID])
	fake.mu.Unlock()
	if !joined || joinReq.JoinToken != fake.workerToken {
		t.Fatalf("Docker /swarm/join joined=%v req=%+v, want token %q", joined, joinReq, fake.workerToken)
	}
	if joinReq.ListenAddr != "172.31.250.11" || joinReq.AdvertiseAddr != "172.31.250.11" || joinReq.DataPathAddr != "172.31.250.11" || !slices.Equal(joinReq.RemoteAddrs, []string{"172.31.250.10:2377"}) {
		t.Errorf("unexpected join addresses: %+v", joinReq)
	}
	if rotated != "worker" {
		t.Errorf("rotated = %q, want worker", rotated)
	}
	if apiLabels["kedgr.server"] != "api1" || apiLabels["tier"] != "api" {
		t.Errorf("node labels = %v", apiLabels)
	}
	if _, err := os.Stat(fake.keyPath); !os.IsNotExist(err) {
		t.Errorf("join key was not removed: %v", err)
	}

	// Scan every recorded stream, script, stdout, stderr, step detail and JSON line for any token representation.
	needles := []string{"SWMTKN-1-"}
	for _, tok := range []string{fake.workerToken, fake.managerToken} {
		b := []byte(tok)
		needles = append(needles,
			tok,
			hex.EncodeToString(b),
			strings.ToUpper(hex.EncodeToString(b)),
			base64.StdEncoding.EncodeToString(b),
			base64.RawStdEncoding.EncodeToString(b),
			base64.URLEncoding.EncodeToString(b),
			base64.RawURLEncoding.EncodeToString(b),
		)
	}
	checkNoLeak := func(where string, data []byte) {
		s := string(data)
		for _, needle := range needles {
			if strings.Contains(s, needle) {
				t.Errorf("join token form leaked in %s", where)
			}
		}
	}
	checkNoLeak("cli stdout", []byte(out))
	checkNoLeak("cli stderr", []byte(errout))
	for host, r := range rec {
		for i, sc := range r.scripts {
			checkNoLeak(host+" script", []byte(sc))
			checkNoLeak(host+" stdin", r.stdins[i])
			checkNoLeak(host+" stdout", r.stdouts[i])
			checkNoLeak(host+" stderr", r.stderrs[i])
		}
	}
}

func TestHelpersRunFromTheCandidate(t *testing.T) {
	const overlay = `servers:
  pg:
    ssh: ops@pg
    address: 172.31.250.10
    agent: true
  api1:
    ssh: ops@api1
    address: 172.31.250.11
`
	dir := writeClusterManifest(t, overlay)
	for _, tc := range []struct {
		name    string
		fresh   bool
		wantBin string
	}{
		{"first install uses staged candidate", true, "'/usr/local/bin/kedgr.new'"},
		{"nothing staged uses active binary", false, "'/usr/local/bin/kedgr'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const joinNodeID = "nodeapi100000000000000001"
			fake := newJoinClusterFake(t, joinNodeID)
			mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
			var base *setupServer
			if tc.fresh {
				base = inactiveFreshBox(t, "ops@api1", "172.31.250.11")
			} else {
				base = installedManagerBox(t, "ops@api1", "172.31.250.11")
				base.probe = strings.ReplaceAll(base.probe, "swarm=active true", "swarm=inactive false")
			}
			box := &joinFakeHost{base: base, isManager: false, fake: fake, nodeID: joinNodeID}
			rec := withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
			t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

			code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir)
			if code != 0 || errout != "" {
				t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
			}
			seen := map[string]bool{}
			for _, sc := range rec["ops@api1"].scripts {
				for _, helper := range []string{"reach", "host-mtu", "join-key", "swarm-join"} {
					if strings.Contains(sc, " agent "+helper) {
						seen[helper] = true
						if !strings.HasPrefix(sc, tc.wantBin+" agent "+helper) {
							t.Errorf("%s script = %q, want prefix %q", helper, sc, tc.wantBin+" agent "+helper)
						}
					}
				}
			}
			for _, helper := range []string{"reach", "host-mtu", "join-key", "swarm-join"} {
				if !seen[helper] {
					t.Errorf("joining box never ran helper %s", helper)
				}
			}
		})
	}
}

func TestJoinStepRefusals(t *testing.T) {
	const overlay = `servers:
  pg:
    ssh: ops@pg
    address: 172.31.250.10
    agent: true
  api1:
    ssh: ops@api1
    address: 172.31.250.11
`
	const joinNodeID = "nodeapi100000000000000001"
	for _, tc := range []struct {
		name  string
		setup func(mgr, box *joinFakeHost, fake *joinClusterFake)
		step  string
		want  string
	}{
		{
			name: "cluster refuses unset-up agent server",
			setup: func(mgr, _ *joinFakeHost, _ *joinClusterFake) {
				mgr.base.probe = strings.ReplaceAll(mgr.base.probe, "agent_config=yes", "agent_config=")
			},
			step: "cluster",
			want: "the agent's server is not set up; run setup for it first",
		},
		{
			name: "preflight refuses unreachable 2377",
			setup: func(_, box *joinFakeHost, _ *joinClusterFake) {
				box.reachFail = "172.31.250.10:2377"
			},
			step: "preflight",
			want: "172.31.250.10:2377 is not reachable from this server",
		},
		{
			name: "preflight refuses unreachable 7946",
			setup: func(_, box *joinFakeHost, _ *joinClusterFake) {
				box.reachFail = "172.31.250.10:7946"
			},
			step: "preflight",
			want: "172.31.250.10:7946 is not reachable from this server",
		},
		{
			name: "preflight refuses low underlay MTU",
			setup: func(mgr, box *joinFakeHost, _ *joinClusterFake) {
				mgr.overlayMTU = "1450"
				box.mtu = "1400"
			},
			step: "preflight",
			want: "the underlay MTU 1400 is below the overlay's 1450 + 50",
		},
		{
			name: "placement refuses unpinned Anywhere data app",
			setup: func(mgr, _ *joinFakeHost, _ *joinClusterFake) {
				mgr.hasApplied = "applied"
				mgr.appliedPlacements = `{"apps":[{"app":"db","kind":"compose","has_data":true,"pinned":false}]}`
			},
			step: "placement",
			want: "app shop/p5/db has data and names no server; set placement.server before adding a server",
		},
		{
			name: "placement refuses OnLabels data app",
			setup: func(mgr, _ *joinFakeHost, _ *joinClusterFake) {
				mgr.hasApplied = "applied"
				mgr.appliedPlacements = `{"apps":[{"app":"api","kind":"image","has_data":true,"pinned":false,"roles":[{"role":"api","has_data":true,"labels":{"tier":"api"}}]}]}`
			},
			step: "placement",
			want: "app shop/p5/api has data and names no server; set placement.server before adding a server",
		},
		{
			name: "swarm refuses box in another Swarm",
			setup: func(_, box *joinFakeHost, _ *joinClusterFake) {
				box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=inactive false", "swarm=active false")
				box.nodeID = "other00000000000000000001"
			},
			step: "swarm",
			want: "this server is in another Swarm",
		},
		{
			name: "swarm refuses failed join with fixed text",
			setup: func(_, _ *joinFakeHost, fake *joinClusterFake) {
				fake.failJoin = true
			},
			step: "swarm",
			want: "could not join the Swarm",
		},
		{
			name: "label refuses cross-environment node name",
			setup: func(_, box *joinFakeHost, fake *joinClusterFake) {
				box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=inactive false", "swarm=active false")
				fake.managerNodes[joinNodeID] = map[string]string{"kedgr.server": "other"}
				fake.nodeVersions[joinNodeID] = 3
			},
			step: "label",
			want: "server at 172.31.250.11 is named other in the cluster; use that name",
		},
		{
			name: "rotate refuses with fixed guidance",
			setup: func(_, _ *joinFakeHost, fake *joinClusterFake) {
				fake.failRotate = true
			},
			step: "rotate",
			want: "could not rotate the join token; rotate it with docker swarm join-token --rotate",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeClusterManifest(t, overlay)
			fake := newJoinClusterFake(t, joinNodeID)
			mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
			box := &joinFakeHost{base: inactiveFreshBox(t, "ops@api1", "172.31.250.11"), isManager: false, fake: fake, nodeID: joinNodeID}
			tc.setup(mgr, box, fake)
			withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
			t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

			code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
			if code != 1 || errout != "" {
				t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
			}
			var report setupReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatalf("decode report: %v\n%s", err, out)
			}
			last := report.Steps[len(report.Steps)-1]
			if last.Step != tc.step || last.Status != setup.StatusFailed || last.Detail != tc.want {
				t.Fatalf("last step = %+v, want step=%q failed detail=%q", last, tc.step, tc.want)
			}
		})
	}
}

func TestJoinRotationSurvivesFailedLabel(t *testing.T) {
	for _, tc := range []struct {
		role    string
		manager bool
	}{
		{role: "worker", manager: false},
		{role: "manager", manager: true},
	} {
		t.Run(tc.role, func(t *testing.T) {
			managerLine := ""
			if tc.manager {
				managerLine = "    manager: true\n"
			}
			overlay := "servers:\n" +
				"  pg:\n" +
				"    ssh: ops@pg\n" +
				"    address: 172.31.250.10\n" +
				"    agent: true\n" +
				"  api1:\n" +
				"    ssh: ops@api1\n" +
				"    address: 172.31.250.11\n" +
				managerLine +
				"    labels:\n" +
				"      tier: api\n"
			dir := writeClusterManifest(t, overlay)
			const joinNodeID = "nodeapi100000000000000001"
			fake := newJoinClusterFake(t, joinNodeID)
			fake.failLabel = true
			fake.failRotate = true
			mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
			box := &joinFakeHost{base: inactiveFreshBox(t, "ops@api1", "172.31.250.11"), isManager: false, fake: fake, nodeID: joinNodeID}
			withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
			t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

			// Run 1: join succeeds, immediate rotation fails (keeping pending record), and label fails with pending phrase.
			code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
			if code != 1 || errout != "" {
				t.Fatalf("run 1: exit %d, stderr %q\nstdout:\n%s", code, errout, out)
			}
			var r1 setupReport
			if err := json.Unmarshal([]byte(out), &r1); err != nil {
				t.Fatalf("run 1 decode: %v\n%s", err, out)
			}
			last1 := r1.Steps[len(r1.Steps)-1]
			if last1.Step != "label" || last1.Status != setup.StatusFailed || !strings.Contains(last1.Detail, "a join token rotation is pending") {
				t.Fatalf("run 1 last step = %+v, want failed label reporting pending rotation", last1)
			}

			// The box is now active in the Swarm, and labeling works, but rotate fails once.
			swarmLine := "swarm=active false"
			if tc.manager {
				swarmLine = "swarm=active true"
			}
			box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=inactive false", swarmLine)
			fake.mu.Lock()
			fake.failLabel = false
			fake.failRotate = true
			fake.mu.Unlock()

			// Run 2: label succeeds, rotate is still attempted and fails without clearing pending rotation.
			code, out, errout = runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
			if code != 1 || errout != "" {
				t.Fatalf("run 2: exit %d, stderr %q\nstdout:\n%s", code, errout, out)
			}
			var r2 setupReport
			if err := json.Unmarshal([]byte(out), &r2); err != nil {
				t.Fatalf("run 2 decode: %v\n%s", err, out)
			}
			last2 := r2.Steps[len(r2.Steps)-1]
			if last2.Step != "rotate" || last2.Status != setup.StatusFailed {
				t.Fatalf("run 2 last step = %+v, want failed rotate", last2)
			}

			// Run 3: rotation succeeds and clears the pending record.
			fake.mu.Lock()
			fake.failRotate = false
			fake.mu.Unlock()
			code, out, errout = runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
			if code != 0 || errout != "" {
				t.Fatalf("run 3: exit %d, stderr %q\nstdout:\n%s", code, errout, out)
			}
			var r3 setupReport
			if err := json.Unmarshal([]byte(out), &r3); err != nil {
				t.Fatalf("run 3 decode: %v\n%s", err, out)
			}
			byName3 := map[string]setup.StepResult{}
			for _, st := range r3.Steps {
				byName3[st.Step] = st
			}
			wantDetail := "rotated the " + tc.role + " join token"
			if byName3["rotate"].Status != setup.StatusChanged || byName3["rotate"].Detail != wantDetail {
				t.Fatalf("run 3 rotate = %+v, want changed %q", byName3["rotate"], wantDetail)
			}
			fake.mu.Lock()
			rots := slices.Clone(fake.rotations)
			fake.mu.Unlock()
			if !slices.Equal(rots, []string{tc.role}) {
				t.Fatalf("rotations = %v, want [%s]", rots, tc.role)
			}

			// Run 4: pending rotation was cleared, so a steady rerun reports no join token was used.
			code, out, errout = runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
			if code != 0 || errout != "" {
				t.Fatalf("run 4: exit %d, stderr %q\nstdout:\n%s", code, errout, out)
			}
			var r4 setupReport
			if err := json.Unmarshal([]byte(out), &r4); err != nil {
				t.Fatalf("run 4 decode: %v\n%s", err, out)
			}
			byName4 := map[string]setup.StepResult{}
			for _, st := range r4.Steps {
				byName4[st.Step] = st
			}
			if byName4["rotate"].Status != setup.StatusOK || byName4["rotate"].Detail != "no join token was used" {
				t.Fatalf("run 4 rotate = %+v, want ok no join token was used", byName4["rotate"])
			}
		})
	}
}

func TestJoinRotationRecoversAfterManifestRoleChange(t *testing.T) {
	const managerOverlay = `servers:
  pg:
    ssh: ops@pg
    address: 172.31.250.10
    agent: true
  api1:
    ssh: ops@api1
    address: 172.31.250.11
    manager: true
`
	const workerOverlay = `servers:
  pg:
    ssh: ops@pg
    address: 172.31.250.10
    agent: true
  api1:
    ssh: ops@api1
    address: 172.31.250.11
`
	const joinNodeID = "nodeapi100000000000000001"
	dirManager := writeClusterManifest(t, managerOverlay)
	dirWorker := writeClusterManifest(t, workerOverlay)

	fake := newJoinClusterFake(t, joinNodeID)
	fake.failLabel = true
	fake.failRotate = true
	mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
	box := &joinFakeHost{base: inactiveFreshBox(t, "ops@api1", "172.31.250.11"), isManager: false, fake: fake, nodeID: joinNodeID}
	withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
	t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

	// Run 1: joins as manager, immediate rotation fails (keeping pending record), and label fails.
	code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dirManager, "--json")
	if code != 1 || errout != "" {
		t.Fatalf("run 1: exit %d, stderr %q\nstdout:\n%s", code, errout, out)
	}
	var r1 setupReport
	if err := json.Unmarshal([]byte(out), &r1); err != nil {
		t.Fatalf("run 1 decode: %v\n%s", err, out)
	}
	if last := r1.Steps[len(r1.Steps)-1]; last.Step != "label" || last.Status != setup.StatusFailed || !strings.Contains(last.Detail, "a join token rotation is pending") {
		t.Fatalf("run 1 last step = %+v, want failed label with pending rotation", last)
	}

	// Now the node is active in the Swarm, labeling and rotation succeed, and the manifest changes api1 to worker.
	box.base.probe = strings.ReplaceAll(box.base.probe, "swarm=inactive false", "swarm=active true")
	fake.mu.Lock()
	fake.failLabel = false
	fake.failRotate = false
	fake.mu.Unlock()

	// Run 2 with worker manifest: must still rotate the pending manager token!
	code, out, errout = runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dirWorker, "--json")
	if code != 0 || errout != "" {
		t.Fatalf("run 2: exit %d, stderr %q\nstdout:\n%s", code, errout, out)
	}
	var r2 setupReport
	if err := json.Unmarshal([]byte(out), &r2); err != nil {
		t.Fatalf("run 2 decode: %v\n%s", err, out)
	}
	byName2 := map[string]setup.StepResult{}
	for _, st := range r2.Steps {
		byName2[st.Step] = st
	}
	if byName2["rotate"].Status != setup.StatusChanged || byName2["rotate"].Detail != "rotated the manager join token" {
		t.Fatalf("run 2 rotate = %+v, want changed %q", byName2["rotate"], "rotated the manager join token")
	}
	fake.mu.Lock()
	rots := slices.Clone(fake.rotations)
	fake.mu.Unlock()
	if !slices.Equal(rots, []string{"manager"}) {
		t.Fatalf("rotations = %v, want [manager]", rots)
	}

	// Run 3: pending manager rotation was cleared.
	code, out, errout = runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dirWorker, "--json")
	if code != 0 || errout != "" {
		t.Fatalf("run 3: exit %d, stderr %q\nstdout:\n%s", code, errout, out)
	}
	var r3 setupReport
	if err := json.Unmarshal([]byte(out), &r3); err != nil {
		t.Fatalf("run 3 decode: %v\n%s", err, out)
	}
	byName3 := map[string]setup.StepResult{}
	for _, st := range r3.Steps {
		byName3[st.Step] = st
	}
	if byName3["rotate"].Status != setup.StatusOK || byName3["rotate"].Detail != "no join token was used" {
		t.Fatalf("run 3 rotate = %+v, want ok no join token was used", byName3["rotate"])
	}
}

func TestPlacementStepRefusesIncompleteInventory(t *testing.T) {
	const overlay = `servers:
  pg:
    ssh: ops@pg
    address: 172.31.250.10
    agent: true
  api1:
    ssh: ops@api1
    address: 172.31.250.11
`
	const joinNodeID = "nodeapi100000000000000001"
	for _, tc := range []struct {
		name  string
		reply string
	}{
		{"empty object", `{}`},
		{"null", `null`},
		{"null apps", `{"apps":null}`},
		{"empty apps contradicts has-applied-apps", `{"apps":[]}`},
		{"null app entry", `{"apps":[null]}`},
		{"missing app name", `{"apps":[{"has_data":false,"pinned":true}]}`},
		{"missing has_data", `{"apps":[{"app":"db","pinned":true}]}`},
		{"missing pinned", `{"apps":[{"app":"db","has_data":true}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeClusterManifest(t, overlay)
			fake := newJoinClusterFake(t, joinNodeID)
			mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
			mgr.hasApplied = "applied"
			mgr.appliedPlacements = tc.reply
			box := &joinFakeHost{base: inactiveFreshBox(t, "ops@api1", "172.31.250.11"), isManager: false, fake: fake, nodeID: joinNodeID}
			rec := withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
			t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

			code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
			if code != 1 || errout != "" {
				t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
			}
			var report setupReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatalf("decode report: %v\n%s", err, out)
			}
			last := report.Steps[len(report.Steps)-1]
			if last.Step != "placement" || last.Status != setup.StatusFailed || last.Detail != "could not verify applied placements for shop/p5" {
				t.Fatalf("last step = %+v, want failed placement", last)
			}
			for _, sc := range rec["ops@pg"].scripts {
				if strings.Contains(sc, "join-token") {
					t.Errorf("requested join token after invalid placement reply: %q", sc)
				}
			}
		})
	}
}

func TestJoinSwarmStepImmediateRotation(t *testing.T) {
	const overlay = `servers:
  pg:
    ssh: ops@pg
    address: 172.31.250.10
    agent: true
  api1:
    ssh: ops@api1
    address: 172.31.250.11
`
	const joinNodeID = "nodeapi100000000000000001"

	t.Run("refused join rotates token and clears pending record", func(t *testing.T) {
		dir := writeClusterManifest(t, overlay)
		fake := newJoinClusterFake(t, joinNodeID)
		fake.failJoin = true
		mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
		box := &joinFakeHost{base: inactiveFreshBox(t, "ops@api1", "172.31.250.11"), isManager: false, fake: fake, nodeID: joinNodeID}
		withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
		t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

		code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
		if code != 1 || errout != "" {
			t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
		}
		var report setupReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("decode: %v\n%s", err, out)
		}
		last := report.Steps[len(report.Steps)-1]
		if last.Step != "swarm" || last.Status != setup.StatusFailed || last.Detail != "could not join the Swarm" {
			t.Fatalf("last step = %+v, want failed swarm %q", last, "could not join the Swarm")
		}
		fake.mu.Lock()
		rots := slices.Clone(fake.rotations)
		fake.mu.Unlock()
		if !slices.Equal(rots, []string{"worker"}) {
			t.Fatalf("rotations = %v, want [worker] after refused join", rots)
		}
		if mgr.base.pendingRotate["worker"] {
			t.Fatal("pending worker rotation record was not cleared after immediate rotation")
		}
	})

	t.Run("refused join plus failed rotation keeps pending record and reports pending phrase", func(t *testing.T) {
		dir := writeClusterManifest(t, overlay)
		fake := newJoinClusterFake(t, joinNodeID)
		fake.failJoin = true
		fake.failRotate = true
		mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
		box := &joinFakeHost{base: inactiveFreshBox(t, "ops@api1", "172.31.250.11"), isManager: false, fake: fake, nodeID: joinNodeID}
		withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
		t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

		code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
		if code != 1 || errout != "" {
			t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
		}
		var report setupReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("decode: %v\n%s", err, out)
		}
		last := report.Steps[len(report.Steps)-1]
		want := "could not join the Swarm; a join token rotation is pending"
		if last.Step != "swarm" || last.Status != setup.StatusFailed || last.Detail != want {
			t.Fatalf("last step = %+v, want failed swarm %q", last, want)
		}
		fake.mu.Lock()
		rots := slices.Clone(fake.rotations)
		fake.mu.Unlock()
		if len(rots) != 0 {
			t.Fatalf("rotations = %v, want none when rotation fails", rots)
		}
		if !mgr.base.pendingRotate["worker"] {
			t.Fatal("pending worker rotation record was not kept after failed rotation")
		}
	})

	t.Run("failed label after successful join already rotated token and cleared record", func(t *testing.T) {
		dir := writeClusterManifest(t, overlay)
		fake := newJoinClusterFake(t, joinNodeID)
		fake.failLabel = true
		mgr := &joinFakeHost{base: installedManagerBox(t, "ops@pg", "172.31.250.10"), isManager: true, fake: fake, nodeID: "nodepg0000000000000000001"}
		box := &joinFakeHost{base: inactiveFreshBox(t, "ops@api1", "172.31.250.11"), isManager: false, fake: fake, nodeID: joinNodeID}
		withRecordedRunners(t, map[string]setup.Runner{"ops@pg": mgr, "ops@api1": box})
		t.Setenv("KEDGR_SHOP_P5_TOKEN", testNodeAdminTok)

		code, out, errout := runSetupCmd("-e", "p5", "--server", "api1", "--manifest-dir", dir, "--json")
		if code != 1 || errout != "" {
			t.Fatalf("exit %d, stderr %q\nstdout:\n%s", code, errout, out)
		}
		var report setupReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("decode: %v\n%s", err, out)
		}
		last := report.Steps[len(report.Steps)-1]
		if last.Step != "label" || last.Status != setup.StatusFailed {
			t.Fatalf("last step = %+v, want failed label", last)
		}
		if strings.Contains(last.Detail, "a join token rotation is pending") {
			t.Fatalf("label detail unexpectedly claimed pending rotation: %q", last.Detail)
		}
		fake.mu.Lock()
		rots := slices.Clone(fake.rotations)
		fake.mu.Unlock()
		if !slices.Equal(rots, []string{"worker"}) {
			t.Fatalf("rotations = %v, want [worker] already rotated before label failed", rots)
		}
		if mgr.base.pendingRotate["worker"] {
			t.Fatal("pending worker rotation record was not cleared after successful join and rotation")
		}
	})
}
