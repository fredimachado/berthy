package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"kedgr/internal/agentclient"
	"kedgr/internal/api"
	"kedgr/internal/session"
	"kedgr/internal/setup"
)

// An interrupt during a volume copy, after the source parked, still restores the source: the restore runs with a context
// of its own, re-reads the source and resumes it, because the interrupted run's context would fail every request
// (review S8-F1).
func TestInterruptDuringCopyRestoresTheSource(t *testing.T) {
	h := newMoveHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := h.newRun(false, false)
	m.copyVol = func(c context.Context, _, _ handoffAgent, _, _ string) error {
		cancel() // Ctrl-C while the archive streams
		return c.Err()
	}
	if m.run(ctx) {
		t.Fatal("an interrupted move succeeded")
	}
	if want := []string{migrateRestored, migrateStatefulLine + "db"}; !slices.Equal(m.lines, want) {
		t.Fatalf("lines = %q, want %q", m.lines, want)
	}
	got := posts(h.src)
	if !slices.Contains(got, "POST handoff/resume") || slices.Contains(got, "POST handoff/retire") {
		t.Fatalf("source requests = %q", got)
	}
	h.src.locked(func() {
		if h.src.row.Phase != "" || !h.src.running["web"] || !h.src.running["db"] {
			t.Errorf("source %+v running %v", h.src.row, h.src.running)
		}
	})
}

// The restore's context outlives the interrupted run's and ends at its own deadline, migrateRecoveryBudget after it
// starts (review S8-F1).
func TestRecoveryContextHasItsOwnDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		parent, cancel := context.WithCancel(context.WithValue(context.Background(), recoveryKey{}, "kept"))
		cancel()
		start := time.Now()
		ctx, stop := recoveryContext(parent)
		defer stop()
		if ctx.Err() != nil || ctx.Value(recoveryKey{}) != "kept" {
			t.Fatalf("recovery context: %v, value %v", ctx.Err(), ctx.Value(recoveryKey{}))
		}
		<-ctx.Done()
		if elapsed := time.Since(start); elapsed != migrateRecoveryBudget || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("recovery context ended after %v: %v", elapsed, ctx.Err())
		}
	})
}

type recoveryKey struct{}

// manifestWithServers is a manifest directory for project shop listing the servers named, each "NAME ssh ADDRESS".
func manifestWithServers(t *testing.T, servers ...string) string {
	t.Helper()
	dir := projectDir(t)
	text := ""
	for _, s := range servers {
		f := strings.Fields(s)
		text += "  " + f[0] + ":\n    ssh: " + f[1] + "\n    address: " + f[2] + "\n"
	}
	if text != "" {
		data, err := os.ReadFile(filepath.Join(dir, "kedgr.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "kedgr.yml"), append(data, "servers:\n"+text...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The destination is resolved after step 1 shows the run needs one, and before the key copy is checked. Only --host or
// --server selects it, as the usage says: one server in the manifest is not taken silently, and several do not stop a run
// that needs none. --abort needs a selector before anything is read (review S8-F2).
func TestMigrateDestinationSelection(t *testing.T) {
	const needs = "migrate needs --host USER@SERVER or --server NAME"
	arrived := func(src *fakeMoveAgent) {
		src.row.Phase, src.row.Side, src.row.Attempt, src.row.From, src.row.To = "arrived", "target", moveAttempt, addrA, src.addr()
		src.row.Apps[0].Target, src.row.Apps[1].Target = 3, 5
	}
	for _, tc := range []struct {
		name    string
		servers []string
		args    []string
		row0    bool // the configured agent holds an unsealed arrival
		noKey   bool // this machine has no key copy
		code    int
		text    string // in stderr for exit 2, in stdout otherwise
		host    string // the host the setup runner was made for, or ""
		asked   bool   // the configured agent was asked
	}{
		{"no servers, no key copy", nil, nil, false, true, 2, needs, "", true},
		{"one server, no selector", []string{"b ops@b 10.0.0.2"}, nil, false, false, 2, needs, "", true},
		{"several servers, row 0", []string{"b ops@b 10.0.0.2", "c ops@c 10.0.0.3"}, nil, true, false, 0, migrateRowZeroLine, "", true},
		{"several servers, a new move", []string{"b ops@b 10.0.0.2", "c ops@c 10.0.0.3"}, nil, false, false, 2, needs, "", true},
		{"--server names one", []string{"b ops@b 10.0.0.2", "c ops@c 10.0.0.3"}, []string{"--server", "c"}, false, false, 1, "", "ops@c", true},
		{"--server names none", []string{"b ops@b 10.0.0.2"}, []string{"--server", "x"}, false, false, 2, "x", "", true},
		{"--server without servers", nil, []string{"--server", "x"}, false, false, 2, "lists no servers", "", true},
		{"--abort without a selector", []string{"b ops@b 10.0.0.2"}, []string{"--abort"}, false, false, 2, "migrate --abort needs --host USER@SERVER or --server NAME", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, srv, cfg := migrateCommandFixture(t, movingRow())
			made := withSetupRunner(t, srv)
			if tc.row0 {
				arrived(src)
			}
			if tc.noKey {
				empty := t.TempDir()
				KeyHome = func() (string, error) { return empty, nil }
			}
			args := append([]string{"-e", "dev", "--config", cfg, "--manifest-dir", manifestWithServers(t, tc.servers...)}, tc.args...)
			code, out, errs := runMigrateCmd(args...)
			where := out
			if code == 2 {
				where = errs
				if !strings.Contains(errs, migrateUsage) {
					t.Errorf("no usage line: %q", errs)
				}
			}
			if code != tc.code || !strings.Contains(where, tc.text) {
				t.Fatalf("exit %d, want %d with %q\nstdout %s\nstderr %s", code, tc.code, tc.text, out, errs)
			}
			if host, _ := made[0].(string); host != tc.host {
				t.Fatalf("setup runner made for %q, want %q", host, tc.host)
			}
			if asked := len(src.requests()) != 0; asked != tc.asked {
				t.Fatalf("configured agent asked %v: %q", asked, src.requests())
			}
		})
	}
}

// A dry run lists the source's volumes: those the move copies, and each one that stays on the old server with the reason
// the source gave. The move stays admissible (A9-1, review S8-F3).
func TestMigrateDryRunListsTheVolumes(t *testing.T) {
	stays := []string{"volume shared stays on the old server: created outside this environment", "volume binds stays on the old server: bind-backed"}
	t.Run("driver", func(t *testing.T) {
		h := newMoveHarness(t)
		h.src.row.Volumes = append(h.src.row.Volumes, api.HandoffVolumeStatus{Name: "binds", Reason: "bind-backed"})
		m := h.newRun(false, true)
		if !m.run(context.Background()) {
			t.Fatalf("dry run failed: %s", h.stepLine())
		}
		if r := stepOf(h.steps, "volumes"); r.Status != setup.StatusWouldChange || r.Detail != "would copy shop-dev-data" {
			t.Fatalf("volumes step = %+v", r)
		}
		if !slices.Equal(m.lines, stays) {
			t.Fatalf("lines = %q", m.lines)
		}
	})
	t.Run("command", func(t *testing.T) {
		row := movingRow()
		row.Volumes = append(row.Volumes, api.HandoffVolumeStatus{Name: "binds", Reason: "bind-backed"})
		for _, asJSON := range []bool{false, true} {
			src, _, cfg := migrateCommandFixture(t, row)
			src.running["web"], src.running["db"] = true, true
			src.images = api.HandoffImages{Apps: []api.HandoffAppImages{{Name: "web", Reproducible: true}, {Name: "db", Reproducible: true}}}
			args := []string{"-e", "dev", "--host", "op@c", "--listen", "172.31.250.10:7710", "--config", cfg, "--manifest-dir", t.TempDir(), "--dry-run"}
			if asJSON {
				args = append(args, "--json")
			}
			code, out, errs := runMigrateCmd(args...)
			if code != 0 {
				t.Fatalf("exit %d\nstdout %s\nstderr %s", code, out, errs)
			}
			if !asJSON {
				for _, line := range stays {
					if !strings.Contains(out, line) {
						t.Fatalf("text output lacks %q:\n%s", line, out)
					}
				}
				continue
			}
			var report migrateReport
			if err := json.Unmarshal([]byte(out), &report); err != nil || !slices.Equal(report.Messages, stays) ||
				stepOf(report.Steps, "volumes").Detail != "would copy shop-dev-data" {
				t.Fatalf("report %+v, %v", report, err)
			}
		}
	})
}

func stepOf(steps []setup.StepResult, name string) setup.StepResult {
	for _, s := range steps {
		if s.Step == name {
			return s
		}
	}
	return setup.StepResult{}
}

// The stateful Compose line comes from the unsealed target's recorded status, and is replaced, never appended: a retry
// that goes straight to the seal keeps it, and a seal refused once and made on the next pass lists db once (review S8-F4).
func TestStatefulLineAtTheSeal(t *testing.T) {
	want := migrateStatefulLine + "db"
	t.Run("an interruption just before the seal", func(t *testing.T) {
		h := newMoveHarness(t)
		h.dst.drop = "POST handoff/seal"
		if h.newRun(false, false).run(context.Background()) {
			t.Fatal("an interrupted seal succeeded")
		}
		m := h.newRun(false, false)
		if !m.run(context.Background()) {
			t.Fatalf("re-run failed: %s %v", h.stepLine(), m.lines)
		}
		if !slices.Contains(m.lines, want) {
			t.Fatalf("lines = %q, want %q", m.lines, want)
		}
	})
	t.Run("a single refused seal", func(t *testing.T) {
		h := newMoveHarness(t)
		h.dst.failSeal = 1
		m := h.newRun(false, false)
		if !m.run(context.Background()) {
			t.Fatalf("run failed: %s %v", h.stepLine(), m.lines)
		}
		var stateful []string
		for _, line := range m.lines {
			if strings.HasPrefix(line, migrateStatefulLine) {
				stateful = append(stateful, line)
			}
		}
		if !slices.Equal(stateful, []string{want}) {
			t.Fatalf("stateful lines = %q, want %q", stateful, want)
		}
	})
}

// An operation that fails keeps its public error, with the token redacted; only one that gives none gets the generic text
// (review S8-F5).
func TestFailedOperationKeepsItsPublicError(t *testing.T) {
	for _, tc := range []struct{ public, want string }{
		{"image pull failed", "image pull failed"},
		{"", errOperationFailed.Error()},
	} {
		h := newMoveHarness(t)
		h.dst.failPull, h.dst.pullError = true, tc.public
		if h.newRun(false, false).run(context.Background()) {
			t.Fatal("a failed pull succeeded")
		}
		if r := stepOf(h.steps, "pull"); r.Status != setup.StatusFailed || r.Detail != tc.want {
			t.Fatalf("pull step = %+v, want %q", r, tc.want)
		}
	}
	a := handoffAgent{t: &agentclient.Target{Token: "secret-token"}}
	if err := a.operationFailure(api.Operation{State: "failed", Error: "registry secret-token refused"}); strings.Contains(err.Error(), "secret-token") ||
		!strings.HasPrefix(err.Error(), "registry ") {
		t.Fatalf("operation failure = %q", err)
	}
}

// A token an agent echoes in a field of a successful answer, here an image's reason in GET handoff/images, is redacted in
// the step detail of both the text and the JSON output (review S8-F6).
func TestStepDetailsAreRedacted(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		src, _, cfg := migrateCommandFixture(t, movingRow())
		src.running["web"], src.running["db"] = true, true
		src.images = api.HandoffImages{Apps: []api.HandoffAppImages{{Name: "web", Reproducible: true}, {Name: "db", Reason: "pulled with secret-token"}}}
		args := []string{"-e", "dev", "--host", "op@c", "--listen", "172.31.250.10:7710", "--config", cfg, "--manifest-dir", t.TempDir()}
		if asJSON {
			args = append(args, "--json")
		}
		code, out, errs := runMigrateCmd(args...)
		if code != 1 || strings.Contains(out+errs, "secret-token") || !strings.Contains(out, "app db: pulled with ") {
			t.Fatalf("json %v: exit %d\nstdout %s\nstderr %s", asJSON, code, out, errs)
		}
	}
}

// A dry run of row 0 with a selector says, in fixed text, that the selector was not used and that the preview finishes the
// earlier move on the configured server; without a selector it says nothing of one (A8-23, review S8-F8).
func TestRowZeroDryRunNamesTheUnusedSelector(t *testing.T) {
	for _, selector := range []string{"--host", ""} {
		h := newMoveHarness(t)
		r := movingRow()
		r.Phase, r.Side, r.Attempt, r.From, r.To = "arrived", "target", moveAttempt, addrA, h.src.addr()
		r.Apps[0].Target, r.Apps[1].Target = 3, 5
		h.src.row = r
		m := h.newRun(false, true)
		m.selector = selector
		if !m.run(context.Background()) {
			t.Fatalf("dry run failed: %s %v", h.stepLine(), m.lines)
		}
		var want []string
		if selector != "" {
			want = []string{"--host was not used: " + migrateRowZeroPreview}
		}
		if !slices.Equal(m.lines, want) || len(posts(h.src)) != 0 {
			t.Fatalf("selector %q: lines = %q, requests %q", selector, m.lines, posts(h.src))
		}
	}
}

// The import's exit frame counts as success only with an explicit numeric code 0: a missing or null code is not one
// (AGENTS.md, review S8-F9).
func TestImportExitNeedsAnExplicitZero(t *testing.T) {
	for payload, ok := range map[string]bool{`{"code":0}`: true, `{}`: false, `{"code":null}`: false, `{"code":3}`: false, `{"code":"0"}`: false} {
		var frames bytes.Buffer
		if err := session.WriteFrame(&frames, session.Exit, []byte(payload)); err != nil {
			t.Fatal(err)
		}
		if err := importResult(bufio.NewReader(&frames), "secret-token"); (err == nil) != ok {
			t.Errorf("exit frame %s: %v", payload, err)
		}
	}
}

// An interrupt during any request before the fence leaves the source running its apps again, and one after the fence
// only goes forward. The restore, and the read that judges a retire whose answer was lost, run on a context of their own
// whatever context they are given, and resume only the attempt this run parked (review S8-F1, second round).
func TestInterruptBeforeTheFenceRestoresTheSource(t *testing.T) {
	// The requests of a move up to the fence: the source's through its retire, the target's through its inventory.
	probe := newMoveHarness(t)
	if !probe.newRun(false, false).run(context.Background()) {
		t.Fatalf("the probe move failed: %s", probe.stepLine())
	}
	upTo := func(calls []string, last string) []string {
		i := slices.Index(calls, last)
		if i < 0 {
			t.Fatalf("no %s in %q", last, calls)
		}
		return calls[:i+1]
	}
	type cutCase struct {
		name    string
		target  bool // the target's request, not the source's
		at      int  // the request's position, from 1
		after   bool // the route ran before the answer was lost
		other   bool // meanwhile the source holds another attempt of a move, still parked
		crossed bool // the fence was crossed
	}
	var cases []cutCase
	for side, calls := range [][]string{upTo(probe.src.requests(), "POST handoff/retire"), upTo(probe.dst.requests(), "GET handoff/inventory")} {
		for i, key := range calls {
			for _, after := range []bool{false, true} {
				crossed := side == 0 && after && key == "POST handoff/retire"
				cases = append(cases, cutCase{name: fmt.Sprintf("%s %d %s after=%v", []string{"source", "target"}[side], i+1, key, after), target: side == 1, at: i + 1,
					after: after, crossed: crossed})
			}
		}
	}
	srcRetire := len(upTo(probe.src.requests(), "POST handoff/retire"))
	dstInventory := len(upTo(probe.dst.requests(), "GET handoff/inventory"))
	dstPull := len(upTo(probe.dst.requests(), "POST handoff/images/pull"))
	cases = append(cases, cutCase{name: "retire, another attempt parked", at: srcRetire, other: true},
		cutCase{name: "inventory, another attempt parked", target: true, at: dstInventory, other: true},
		cutCase{name: "pull, another attempt parked", target: true, at: dstPull, other: true})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMoveHarness(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := h.src
			if tc.target {
				f = h.dst
			}
			f.interruptAt, f.interruptAfter = tc.at, tc.after
			f.interrupt = func() { // under f's lock
				cancel() // Ctrl-C while the request is out
				switch {
				case tc.other && f == h.src:
					h.src.row.Attempt = "00000000000000aa"
				case tc.other:
					h.src.locked(func() { h.src.row.Attempt = "00000000000000aa" })
				}
			}
			m := h.newRun(false, false)
			if m.run(ctx) {
				t.Fatal("an interrupted move succeeded")
			}
			resumed := slices.Contains(posts(h.src), "POST handoff/resume")
			h.src.locked(func() {
				switch {
				case tc.crossed:
					if h.src.row.Phase != "moved" || resumed || !slices.Contains(m.lines, "stopped at: retire; "+migrateRunAgain) {
						t.Errorf("after the fence: source %+v, resumed %v, lines %q", h.src.row, resumed, m.lines)
					}
				case tc.other:
					if h.src.row.Phase != "parked" || resumed || slices.Contains(m.lines, migrateRestored) {
						t.Errorf("another attempt: source %+v, resumed %v, lines %q", h.src.row, resumed, m.lines)
					}
				case h.src.row.Phase != "" || !h.src.running["web"] || !h.src.running["db"]:
					t.Errorf("before the fence: source %+v running %v, lines %q", h.src.row, h.src.running, m.lines)
				}
			})
		})
	}
}
