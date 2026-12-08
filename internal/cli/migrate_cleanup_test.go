package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/agent"
	"kedgr/internal/agentclient"
	"kedgr/internal/api"
	"kedgr/internal/credstore/credtest"
	"kedgr/internal/scope"
	"kedgr/internal/setup"
	"kedgr/internal/setup/setuptest"
	"kedgr/internal/state"
)

const cleanupAttempt = "00000000000000c1"

// cleanupHarness is kedgr migrate --cleanup against an old server a finished move left behind: its setup scripts answered
// by setuptest.Server, its agent by a fakeMoveAgent, and a local CLI entry that names the new server.
type cleanupHarness struct {
	t      *testing.T
	srv    *setuptest.Server
	agent  *fakeMoveAgent
	config string // the local CLI configuration
	dir    string // the manifest directory
}

// newCleanupHarness is the old server of a finished move, its volumes still there. With last, the environment is the only
// one the server hosts; otherwise a peer stays.
func newCleanupHarness(t *testing.T, last bool) *cleanupHarness {
	t.Helper()
	row := movingRow()
	row.Volumes = append(row.Volumes, api.HandoffVolumeStatus{Name: "shop-dev-cache", Movable: true})
	a := newFakeMoveAgent(t, row)
	a.foreign = map[string]bool{"shop-dev-cache": true}
	newServer := "10.0.0.9:7710"
	a.locked(func() {
		r := &a.row
		r.Phase, r.Side, r.Attempt, r.From, r.To, r.Completed = "moved", "source", cleanupAttempt, a.addr(), newServer, true
	})
	hosted := []agent.Hosted{{Project: "shop", Environment: "dev", StateDir: "/var/lib/kedgr/environments/shop/dev/state",
		KeyFile: "/var/lib/kedgr/environments/shop/dev/key", Tokens: []agent.Token{{Digest: strings.Repeat("a", 64), Scope: "admin"}}}}
	if !last {
		hosted = append(hosted, agent.Hosted{Project: "peer", Environment: "dev", StateDir: "/peer/state", KeyFile: "/peer/key",
			Tokens: []agent.Token{{Digest: strings.Repeat("b", 64), Scope: "admin"}}})
	}
	raw, err := json.Marshal(agent.File{Listen: a.addr(), Cluster: agent.ClusterConfig{StateDir: "/var/lib/kedgr/cluster/state",
		KeyFile: "/var/lib/kedgr/cluster/key"}, Environments: hosted})
	if err != nil {
		t.Fatal(err)
	}
	// What kedgr agent handoff-state says; it carries no completion, which the agent shows instead.
	probe := state.HandoffProbe{HasRow: true, KeyID: "c42f09266aabacab", Tokens: []state.FileToken{}, Handoff: state.Handoff{
		Phase: state.HandoffMoved, Side: state.HandoffSource, Attempt: cleanupAttempt}}
	srv := setuptest.NewServer(t, append(raw, '\n'), probe)
	if !last {
		srv.Peers = [][2]string{{"/peer/state", "/peer/key"}}
	}
	a.onPurge = func() { srv.Locked(func(s *setuptest.Server) { s.Handoff.Handoff.Phase = state.HandoffCleared }) }
	h := &cleanupHarness{t: t, srv: srv, agent: a, config: filepath.Join(t.TempDir(), "config.json"), dir: t.TempDir()}
	h.entry("http://" + newServer)
	t.Setenv("CLEANUP_TOKEN", "secret-token")

	runner, build, home, input, tokens := newSetupRunner, setupBuild, KeyHome, hiddenInput, agentclient.TokenStore
	t.Cleanup(func() {
		newSetupRunner, setupBuild, KeyHome, hiddenInput, agentclient.TokenStore = runner, build, home, input, tokens
	})
	newSetupRunner = func(host string, local bool) (setup.Runner, error) {
		if host != "ops@old" || local {
			t.Errorf("cleanup reached %q (local %v), want ops@old", host, local)
		}
		return srv, nil
	}
	setupBuild = func() setup.Build { t.Error("cleanup selected an install binary"); return setup.Build{} }
	KeyHome = func() (string, error) { t.Error("cleanup looked up a home for a key copy"); return "", errNoKeyHome }
	hiddenInput = func() (func(context.Context) ([]byte, error), bool) {
		t.Error("cleanup tried to prompt for a secret")
		return nil, false
	}
	agentclient.TokenStore = credtest.NewMemory()
	return h
}

// entry writes the local CLI entry for shop/dev with url.
func (h *cleanupHarness) entry(url string) {
	h.t.Helper()
	body := fmt.Sprintf(`{"projects":{"shop":{"environments":{"dev":{"url":%q,"token_env":"CLEANUP_TOKEN"}}}}}`, url)
	if err := os.WriteFile(h.config, []byte(body), 0600); err != nil {
		h.t.Fatal(err)
	}
}

// run is one kedgr migrate --cleanup with --json, and its exit code and report.
func (h *cleanupHarness) run(extra ...string) (int, migrateReport) {
	h.t.Helper()
	args := append([]string{"--cleanup", "--host", "ops@old", "-e", "dev", "--project", "shop", "--manifest-dir", h.dir,
		"--config", h.config, "--json"}, extra...)
	var out, errout bytes.Buffer
	code := runMigrateWithContext(context.Background(), args, &out, &errout)
	var report migrateReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		h.t.Fatalf("exit %d, no report: %v; out %q, errout %q", code, err, out.String(), errout.String())
	}
	if strings.Contains(out.String()+errout.String(), "secret-token") {
		h.t.Fatalf("the token reached the output: %q %q", out.String(), errout.String())
	}
	return code, report
}

// failure is the report's failed step's detail.
func failure(r migrateReport) string {
	for _, s := range r.Steps {
		if s.Status == setup.StatusFailed {
			return s.Step + ": " + s.Detail
		}
	}
	return ""
}

// converged checks that the copy is gone: no record, no state, and the configuration and service as the path leaves them.
func (h *cleanupHarness) converged(last bool) {
	h.t.Helper()
	h.srv.Locked(func(s *setuptest.Server) {
		if s.RemovalRecord != nil || s.DecomRecord != nil || s.StateDB || s.StateID != "" || s.KeyID != "" {
			h.t.Fatalf("records or state left: %+v", s)
		}
		if last {
			if s.Config != nil || s.Retired == nil || s.Active || s.Enabled {
				h.t.Fatalf("the agent was not retired: config %q, retired %v, active %v, enabled %v", s.Config, s.Retired != nil, s.Active, s.Enabled)
			}
			return
		}
		var cfg agent.File
		if err := json.Unmarshal(s.Config, &cfg); err != nil {
			h.t.Fatal(err)
		}
		if len(cfg.Environments) != 1 || cfg.Environments[0].Project != "peer" || !s.Active || s.Guard != "confirmed" {
			h.t.Fatalf("after the removal: config %s, active %v, guard %q", s.Config, s.Active, s.Guard)
		}
	})
	h.agent.locked(func() {
		if h.agent.row.Phase != "cleared" {
			h.t.Fatalf("the move was not cleared: %+v", h.agent.row)
		}
	})
}

// A cleanup cut after the mutation of each of its steps converges when it is run again, and a third run finds nothing to
// clean up (plan-39 slice 9).
func TestCleanupInterruptedAfterEachStep(t *testing.T) {
	for _, last := range []bool{false, true} {
		probe := newCleanupHarness(t, last)
		if code, r := probe.run(); code != 0 {
			t.Fatalf("last=%v: an uninterrupted cleanup failed: %s", last, failure(r))
		}
		probe.converged(last)
		mutations := slices.Clone(probe.srv.Mutations)
		want := "removal record,stage,swap,restart,removal record,state,clear removal record"
		if last {
			want = "decommission record,service,retire,state,clear decommission record"
		}
		if got := strings.Join(mutations, ","); got != want {
			t.Fatalf("last=%v: mutations %s, want %s", last, got, want)
		}
		type cut struct {
			name  string
			at    int  // the server mutation whose answer is lost
			purge bool // the purge's answer is lost instead
		}
		cuts := []cut{{name: "purge", purge: true}}
		for i, m := range mutations {
			cuts = append(cuts, cut{name: fmt.Sprintf("%d %s", i+1, m), at: i + 1})
		}
		for _, c := range cuts {
			t.Run(fmt.Sprintf("last=%v %s", last, c.name), func(t *testing.T) {
				h := newCleanupHarness(t, last)
				if c.purge {
					h.agent.drop, h.agent.dropAfter = "POST handoff/purge", true
				}
				h.srv.LoseAt = c.at
				if code, r := h.run(); code != 1 {
					t.Fatalf("the interrupted run exited %d: %+v", code, r)
				}
				if code, r := h.run(); code != 0 {
					t.Fatalf("the second run failed: %s", failure(r))
				}
				h.converged(last)
				code, r := h.run()
				if code != 0 || !slices.Contains(r.Messages, cleanupNothing(scope.ID{Project: "shop", Environment: "dev"})) {
					t.Fatalf("the third run: exit %d, messages %q, %s", code, r.Messages, failure(r))
				}
			})
		}
	}
}

// Cleanup refuses while the move is not finished on the new server, and asks no purge (plan-39 N39-1, N39-7).
func TestCleanupRefusedWhileTargetIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase state.HandoffPhase
	}{
		{"parked", state.HandoffParked},
		{"stopping", state.HandoffStopping},
		{"moved without the new server's completion", state.HandoffMoved}, // partly started, or a lost retire answer
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCleanupHarness(t, false)
			h.srv.Locked(func(s *setuptest.Server) { s.Handoff.Handoff.Phase = tc.phase })
			h.agent.locked(func() { h.agent.row.Phase, h.agent.row.Completed = string(tc.phase), false })
			code, r := h.run()
			if code != 1 || failure(r) != "check: "+setup.ErrMoveNotFinished.Error() {
				t.Fatalf("exit %d, failure %q", code, failure(r))
			}
			if len(h.srv.Mutations) != 0 || slices.Contains(h.agent.requests(), "POST handoff/purge") {
				t.Fatalf("mutations %q, agent requests %q", h.srv.Mutations, h.agent.requests())
			}
		})
	}
}

// Cleanup refuses while the local CLI entry still names the old server, by its normalised address, and asks no purge
// (plan-39 N39-7, R5-7, n3).
func TestCleanupRefusedWhileEntryNamesOldServer(t *testing.T) {
	for _, tc := range []struct {
		name, url string
		port80    bool // the old agent listens on port 80
		want      error
	}{
		{name: "same address", url: "http://%s", want: setup.ErrEntryNamesThisServer},
		{name: "path prefix", url: "http://%s/kedgr", want: setup.ErrEntryNamesThisServer},
		{name: "default port", url: "http://127.0.0.1", port80: true, want: setup.ErrEntryNamesThisServer},
		{name: "host name", url: "http://localhost:7710", want: setup.ErrEntryNamesHost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCleanupHarness(t, false)
			url := tc.url
			if strings.Contains(url, "%s") {
				url = fmt.Sprintf(url, h.agent.addr())
			}
			h.entry(url)
			if tc.port80 {
				h.srv.Locked(func(s *setuptest.Server) {
					s.Config = bytes.Replace(s.Config, []byte(`"listen":"`+h.agent.addr()+`"`), []byte(`"listen":"127.0.0.1:80"`), 1)
				})
			}
			code, r := h.run()
			if code != 1 || failure(r) != "check: "+tc.want.Error() {
				t.Fatalf("exit %d, failure %q", code, failure(r))
			}
			if len(h.srv.Mutations) != 0 || slices.Contains(h.agent.requests(), "POST handoff/purge") {
				t.Fatalf("mutations %q, agent requests %q", h.srv.Mutations, h.agent.requests())
			}
		})
	}
}

// The last environment on the old server retires its agent, after the purge, which lists a volume it kept.
func TestCleanupLastEnvironmentDecommissions(t *testing.T) {
	h := newCleanupHarness(t, true)
	if code, r := h.run("--dry-run"); code != 0 || len(h.srv.Mutations) != 0 || slices.Contains(h.agent.requests(), "POST handoff/purge") {
		t.Fatalf("dry run: exit %d, %s, mutations %q", code, failure(r), h.srv.Mutations)
	}
	code, r := h.run()
	if code != 0 || !r.OK || !r.Cleanup {
		t.Fatalf("exit %d, report %+v", code, r)
	}
	h.converged(true)
	if !slices.Contains(r.Messages, "volume shop-dev-cache "+cleanupKeptVolume) {
		t.Fatalf("messages %q", r.Messages)
	}
	var steps []string
	for _, s := range r.Steps {
		steps = append(steps, s.Step)
	}
	if got, want := strings.Join(steps, ","), "connect,records,probe,check,purge,check,service,config,state,finish"; got != want {
		t.Fatalf("steps %s, want %s", got, want)
	}
}

// A copy cleanup did not leave half removed, hosted without state or state without an entry, is refused before any change.
func TestCleanupRefusesAPartialCopy(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*setuptest.Server)
	}{
		{"hosted without state", func(s *setuptest.Server) { s.StateDB = false }},
		{"state without an entry", func(s *setuptest.Server) { s.Config = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCleanupHarness(t, false)
			h.srv.Locked(tc.edit)
			code, r := h.run()
			want := "probe: " + cleanupPartial(scope.ID{Project: "shop", Environment: "dev"}).Error()
			if code != 1 || failure(r) != want {
				t.Fatalf("exit %d, failure %q", code, failure(r))
			}
			if len(h.srv.Mutations) != 0 || slices.Contains(h.agent.requests(), "POST handoff/purge") {
				t.Fatalf("mutations %q, agent requests %q", h.srv.Mutations, h.agent.requests())
			}
		})
	}
}
