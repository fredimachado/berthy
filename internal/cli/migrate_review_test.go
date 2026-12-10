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
	"reflect"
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
	m.copyVol = func(c context.Context, _, _ handoffAgent, volume, _ string) error {
		h.record("work:copy " + volume)
		cancel() // Ctrl-C while the archive streams
		return c.Err()
	}
	if m.run(ctx) {
		t.Fatal("an interrupted move succeeded")
	}
	if want := []string{migrateRestored, migrateParkedLeft, migrateStatefulLine + "db"}; !slices.Equal(m.lines, want) {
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
	for i, s := range servers {
		f := strings.Fields(s)
		text += "  " + f[0] + ":\n    ssh: " + f[1] + "\n    address: " + f[2] + "\n"
		if len(servers) > 1 && i == 0 {
			text += "    agent: true\n"
		}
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
// that needs none. --abort needs a selector before anything is read (review S8-F2). A --server the manifest does not list
// is a usage mistake found before the configured agent is asked (review r2 F8).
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
		{"--server names none", []string{"b ops@b 10.0.0.2"}, []string{"--server", "x"}, false, false, 2, "x", "", false},
		{"--server without servers", nil, []string{"--server", "x"}, false, false, 2, "lists no servers", "", false},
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

// The volume section reaches both outputs: lines after the summary in text, and a "volumes" object in JSON, and the
// After the retire fence every movable volume has been copied, whatever the target's statuses say: a sealed target's GET
// handoff lists its live volumes without import statuses. With the completion still to relay, the preview reports them
// copied; once only the CLI configuration is left, it has no volume section (review S8-F3, third round).
func TestMigrateDryRunVolumesAfterTheFence(t *testing.T) {
	stay := []migrateVolumeStay{{Name: "binds", Reason: "bind-backed"}}
	for _, tc := range []struct {
		name     string
		cut      func(h *moveHarness) // how the first run stops after the fence
		step     string               // the dry run's first step
		noReport bool
	}{
		{"the completion still to relay", func(h *moveHarness) { h.src.drop = "POST handoff/complete" }, "complete", false},
		{"only the configuration left", func(h *moveHarness) { h.failConfig = true }, "cli_config", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := volumeRetry(t, -1)
			tc.cut(h)
			if h.newRun(false, false).run(context.Background()) {
				t.Fatal("the cut move succeeded")
			}
			h.failConfig = false
			// What a sealed target answers: its live volumes, each without an import status.
			h.dst.locked(func() {
				if h.dst.row.Phase != "arrived" {
					t.Fatalf("target %+v", h.dst.row)
				}
				for i := range h.dst.row.Volumes {
					h.dst.row.Volumes[i].Status, h.dst.row.Volumes[i].Size, h.dst.row.Volumes[i].SHA256 = "", 0, ""
				}
			})
			m := h.newRun(false, true)
			if !m.run(context.Background()) {
				t.Fatalf("dry run failed: %s %v", h.stepLine(), m.lines)
			}
			if first := h.steps[slices.IndexFunc(h.steps, func(r setup.StepResult) bool { return r.Status == setup.StatusWouldChange })]; first.Step != tc.step {
				t.Fatalf("steps %s, want the first change at %s", h.stepLine(), tc.step)
			}
			if tc.noReport {
				if m.volumeReport != nil {
					t.Errorf("volume report %+v, want none", m.volumeReport)
				}
				return
			}
			want := migrateVolumeReport{Copy: []string{}, Copied: []string{"shop-dev-data", "shop-dev-logs"}, Stay: stay}
			if m.volumeReport == nil || !reflect.DeepEqual(*m.volumeReport, want) {
				t.Errorf("volume report %+v, want %+v", m.volumeReport, want)
			}
		})
	}
}

// volumes that stay are no longer messages (review S8-F3).
func TestMigrateDryRunVolumeSectionOutput(t *testing.T) {
	row := movingRow()
	row.Volumes = append(row.Volumes, api.HandoffVolumeStatus{Name: "binds", Reason: "bind-backed"})
	want := migrateVolumeReport{Copy: []string{"shop-dev-data"}, Copied: []string{},
		Stay: []migrateVolumeStay{{Name: "shared", Reason: "created outside this environment"}, {Name: "binds", Reason: "bind-backed"}}}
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
			for _, line := range want.text() {
				if !strings.Contains(out, line+"\n") {
					t.Fatalf("text output lacks %q:\n%s", line, out)
				}
			}
			continue
		}
		var report migrateReport
		if err := json.Unmarshal([]byte(out), &report); err != nil || report.Volumes == nil || !reflect.DeepEqual(*report.Volumes, want) ||
			stepOf(report.Steps, "volumes").Detail != "would copy shop-dev-data" || len(report.Messages) != 0 {
			t.Fatalf("report %+v, volumes %+v, %v", report, report.Volumes, err)
		}
	}
}

// The volume section is redacted with the rest of the report: a source that echoes the token in a volume's name or in the
// reason it stays shows neither, in text or JSON (review S8-F13).
func TestMigrateVolumeSectionIsRedacted(t *testing.T) {
	row := movingRow()
	row.Volumes = []api.HandoffVolumeStatus{{Name: "data-secret-token", Movable: true}, {Name: "binds", Reason: "bind-backed by secret-token"}}
	for _, asJSON := range []bool{false, true} {
		src, _, cfg := migrateCommandFixture(t, row)
		src.running["web"], src.running["db"] = true, true
		src.images = api.HandoffImages{Apps: []api.HandoffAppImages{{Name: "web", Reproducible: true}, {Name: "db", Reproducible: true}}}
		args := []string{"-e", "dev", "--host", "op@c", "--listen", "172.31.250.10:7710", "--config", cfg, "--manifest-dir", t.TempDir(), "--dry-run"}
		if asJSON {
			args = append(args, "--json")
		}
		code, out, errs := runMigrateCmd(args...)
		if code != 0 || strings.Contains(out+errs, "secret-token") {
			t.Fatalf("json %v: exit %d\nstdout %s\nstderr %s", asJSON, code, out, errs)
		}
		if !asJSON {
			if !strings.Contains(out, "volumes to copy: data-") || !strings.Contains(out, "volume binds stays on the old server: bind-backed by ") {
				t.Fatalf("text output lacks the volume section:\n%s", out)
			}
			continue
		}
		var report migrateReport
		if err := json.Unmarshal([]byte(out), &report); err != nil || report.Volumes == nil || len(report.Volumes.Copy) != 1 || len(report.Volumes.Stay) != 1 {
			t.Fatalf("report %+v, volumes %+v, %v", report, report.Volumes, err)
		}
	}
}

// Every string the public report holds passes the redactor, however deeply it is nested: the test sets each one, through
// every pointer and slice, to text that echoes the token, and finds the token in neither rendering (review S8-F13). A new
// string field the redactor cannot reach fails here.
func TestMigrateReportRedactsEveryString(t *testing.T) {
	const token = "secret-token"
	var report migrateReport
	filled := fillStrings(reflect.ValueOf(&report).Elem(), "echo "+token+" back")
	if filled < 10 {
		t.Fatalf("filled %d strings; the walk misses the report's fields", filled)
	}
	redactStrings(reflect.ValueOf(&report), token)
	for _, asJSON := range []bool{false, true} {
		var out strings.Builder
		if err := writeMigrateReport(&out, report, asJSON, "--host"); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), token) || !strings.Contains(out.String(), "echo ") {
			t.Fatalf("json %v: %s", asJSON, out.String())
		}
	}
}

// fillStrings sets every string v reaches to s, making each nil pointer and a one-element slice on the way, and counts them.
func fillStrings(v reflect.Value, s string) int {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		return fillStrings(v.Elem(), s)
	case reflect.Struct:
		n := 0
		for i := range v.NumField() {
			n += fillStrings(v.Field(i), s)
		}
		return n
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		return fillStrings(v.Index(0), s)
	case reflect.String:
		v.SetString(s)
		return 1
	}
	return 0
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
		name      string
		target    bool // the target's request, not the source's
		at        int  // the request's position, from 1
		after     bool // the route ran before the answer was lost
		other     bool // meanwhile the source holds another attempt of a move, still parked
		crossed   bool // the fence was crossed
		second    bool // the source is the sealed arrival of an earlier move, A to B, and this run moves it on, B to C
		hold      bool // the park keeps running, holding the deploy lock, until recovery's first pause releases it
		elsewhere bool // the source's park records another destination than the one this run asked for
		// With hold: the park has committed parked when the request is cut, and still holds the lock until recovery's first
		// pause releases it.
		parkedHeld bool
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
	// A lost park answer on the second of two moves: the source still reports the earlier move's attempt until the park
	// replaces it, and that attempt is never this run's (review S8-F1, third round).
	second := newMoveHarness(t)
	sealedArrival(second)
	if !second.newRun(false, false).run(context.Background()) {
		t.Fatalf("the probe of a second move failed: %s", second.stepLine())
	}
	srcPark := len(upTo(second.src.requests(), "POST handoff/park"))
	// A park admitted and still running when the poll of its operation is interrupted: recovery must not resume while the
	// park holds the deploy lock (review S8-F12).
	pollAfter := func(calls []string, park int) int {
		if len(calls) <= park || !strings.HasPrefix(calls[park], "GET operations/") {
			t.Fatalf("no operation poll after the park in %q", calls)
		}
		return park + 1
	}
	cases = append(cases,
		cutCase{name: "park still running when its poll is interrupted", at: pollAfter(probe.src.requests(), len(upTo(probe.src.requests(), "POST handoff/park"))), hold: true},
		cutCase{name: "park still running on a second move", at: pollAfter(second.src.requests(), srcPark), second: true, hold: true},
		// The park has committed parked and still holds the lock: the phase does not say the park ended (review S8-F12,
		// second round).
		cutCase{name: "park parked and still holding the lock", at: pollAfter(probe.src.requests(), len(upTo(probe.src.requests(), "POST handoff/park"))), hold: true, parkedHeld: true},
		cutCase{name: "park parked and still holding the lock on a second move", at: pollAfter(second.src.requests(), srcPark), second: true, hold: true, parkedHeld: true})
	cases = append(cases, cutCase{name: "park answer lost on a second move", at: srcPark, after: true, second: true},
		cutCase{name: "park answer lost on a second move parked elsewhere", at: srcPark, after: true, second: true, elsewhere: true})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMoveHarness(t)
			if tc.second {
				sealedArrival(h)
			}
			if tc.elsewhere {
				h.src.parkTo = "10.0.0.7:7443"
			}
			h.src.holdPark = tc.hold
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			f := h.src
			if tc.target {
				f = h.dst
			}
			f.interruptAt, f.interruptAfter = tc.at, tc.after
			f.interrupt = func() { // under f's lock
				cancel() // Ctrl-C while the request is out
				if tc.parkedHeld {
					h.src.finishPark()
				}
				switch {
				case tc.other && f == h.src:
					h.src.row.Attempt = "00000000000000aa"
				case tc.other:
					h.src.locked(func() { h.src.row.Attempt = "00000000000000aa" })
				}
			}
			m := h.newRun(false, false)
			pauses := 0
			if tc.hold {
				// Recovery's first pause is the moment the park ends; until then the fake holds the lock.
				m.pause = func(context.Context) error {
					if pauses++; pauses == 1 {
						h.src.locked(h.src.releasePark)
					}
					return nil
				}
			}
			if m.run(ctx) {
				t.Fatal("an interrupted move succeeded")
			}
			if tc.hold && pauses != 1 {
				t.Errorf("recovery paused %d times for the running park, want once", pauses)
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
				case tc.elsewhere:
					if h.src.row.Phase != "parked" || resumed || !slices.Contains(m.lines, "stopped at: park; "+migrateNotThisRun) {
						t.Errorf("a park for another destination: source %+v, resumed %v, lines %q", h.src.row, resumed, m.lines)
					}
				case h.src.row.Phase != "" || !h.src.running["web"] || !h.src.running["db"]:
					t.Errorf("before the fence: source %+v running %v, lines %q", h.src.row, h.src.running, m.lines)
				}
			})
		})
	}
}

// sealedArrival makes h's source the sealed arrival of an earlier move to it, from another server, so the run under test is
// that environment's second move.
func sealedArrival(h *moveHarness) {
	r := &h.src.row
	r.Phase, r.Side, r.Attempt, r.From, r.To, r.Completed = "arrived", "target", "00000000000000ab", "10.0.0.9:7443", h.src.addr(), true
}

// A park that still runs when recovery's budget ends is left to finish: recovery sends no resume while it holds the deploy
// lock, and says to abort once it has ended (review S8-F12).
func TestRecoveryLeavesAParkThatKeepsRunning(t *testing.T) {
	h := newMoveHarness(t)
	h.src.holdPark = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.src.interruptAt = len(h.src.requests()) + 4 // GET handoff, GET handoff/images, POST handoff/park, GET operations/
	h.src.interrupt = cancel
	m := h.newRun(false, false)
	pauses := 0
	m.pause = func(context.Context) error {
		pauses++
		events := h.recordedEvents()
		want := []string{"start:restore", "label:" + migrateParkWait}
		if len(events) < len(want) || !slices.Equal(events[len(events)-len(want):], want) {
			t.Errorf("events at the recovery pause = %q, want suffix %q", events, want)
		}
		return context.DeadlineExceeded // the recovery budget ends while the park runs
	}
	if m.run(ctx) {
		t.Fatal("an interrupted move succeeded")
	}
	if pauses != 1 || !slices.Contains(m.lines, "stopped at: restore; "+refuseAbortStopping) {
		t.Fatalf("pauses %d, lines %q", pauses, m.lines)
	}
	h.src.locked(func() {
		if h.src.row.Phase != "stopping" || slices.Contains(h.src.calls, "POST handoff/resume") {
			t.Fatalf("source %+v, requests %q", h.src.row, h.src.calls)
		}
	})
}

func TestRecoveryWaitStartsTheRestoreOnce(t *testing.T) {
	h := newMoveHarness(t)
	h.src.holdPark = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.src.interruptAt = 4 // GET handoff, GET handoff/images, POST handoff/park, GET operations/
	h.src.interrupt = cancel
	m := h.newRun(false, false)
	pauses := 0
	m.pause = func(context.Context) error {
		pauses++
		if pauses == 2 {
			events := h.recordedEvents()
			starts := 0
			for _, event := range events {
				if event == "start:restore" {
					starts++
				}
			}
			if starts != 1 || events[len(events)-1] != "label:"+migrateParkWait {
				t.Errorf("restore started %d times before the second pause, events %q", starts, events)
			}
			h.src.locked(h.src.releasePark)
		}
		if pauses > 2 {
			return errors.New("the park did not end after the second pause")
		}
		return nil
	}
	if m.run(ctx) {
		t.Fatal("an interrupted move succeeded")
	}
	if pauses != 2 || !slices.Contains(m.lines, migrateRestored) {
		t.Fatalf("pauses %d, lines %q", pauses, m.lines)
	}
	h.src.locked(func() {
		if h.src.row.Phase != "" || !h.src.running["web"] || !h.src.running["db"] || !slices.Contains(h.src.calls, "POST handoff/resume") {
			t.Errorf("source %+v, workloads %v, requests %q", h.src.row, h.src.running, h.src.calls)
		}
	})
}

// A budget that ends during a read, after the park was seen running, is the same refusal as one that ends in the pause:
// recovery could not confirm that the park ended, and sent nothing (review S8-F14).
func TestRecoveryBudgetEndsDuringARead(t *testing.T) {
	reads := []string{"GET handoff", "GET lock", "GET operations/op9"}
	for _, read := range reads {
		for _, phase := range []string{"stopping", "parked"} {
			t.Run(read+" "+phase, func(t *testing.T) {
				h := newMoveHarness(t)
				h.src.locked(func() {
					r := &h.src.row
					r.Phase, r.Side, r.Attempt = phase, "source", "00000000000000a1"
					h.src.ops["op9"] = api.Operation{ID: "op9", Kind: "park", State: "running"}
					h.src.parkLock = "op9"
				})
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				m := h.newRun(false, false)
				pauses, at := 0, 0
				m.pause = func(context.Context) error {
					pauses++
					// The next round's read is cut as the budget ends; the park still runs.
					h.src.locked(func() {
						at = len(h.src.calls) + 1 + slices.Index(reads, read)
						h.src.interruptAt, h.src.interrupt = at, func() { cancel(context.DeadlineExceeded) }
					})
					return nil
				}
				start := len(h.src.requests())
				m.recoverSource(ctx, "00000000000000a1")
				calls := h.src.requests()
				if len(calls) != at || calls[at-1] != read {
					t.Fatalf("the cut request is not %s: %q", read, calls)
				}
				if want := append(slices.Clone(reads), reads[:slices.Index(reads, read)+1]...); !slices.Equal(calls[start:], want) {
					t.Fatalf("requests %q, want %q up to the cut", calls[start:], want)
				}
				if want := []string{"stopped at: restore; " + refuseAbortStopping}; !slices.Equal(m.lines, want) || pauses != 1 {
					t.Fatalf("lines %q after %d pauses, want %q after one", m.lines, pauses, want)
				}
				if slices.Contains(calls, "POST handoff/resume") {
					t.Fatalf("recovery sent a resume: %q", calls)
				}
			})
		}
	}
}

// A read that fails in restore before any resume is sent, with no park seen running, gets one fixed text: recovery could
// not confirm the source's state and sent nothing (review S8-F15).
func TestRestoreReadFailureSendsNothing(t *testing.T) {
	reads := []string{"GET handoff", "GET lock", "GET operations/op9"}
	for _, read := range reads {
		for _, phase := range []string{"stopping", "parked"} {
			t.Run(read+" "+phase, func(t *testing.T) {
				h := newMoveHarness(t)
				at := 0
				h.src.locked(func() {
					r := &h.src.row
					r.Phase, r.Side, r.Attempt = phase, "source", "00000000000000a1"
					h.src.ops["op9"] = api.Operation{ID: "op9", Kind: "park", State: "running"}
					h.src.parkLock = "op9"
					// The read fails without an answer the first time restore makes it, and the agent stays away, so a retry
					// fails too.
					at = len(h.src.calls) + 1 + slices.Index(reads, read)
					h.src.interruptAt, h.src.interrupt = at, func() { h.src.down = true }
				})
				m := h.newRun(false, false)
				// The agent stays away, so the operation read's retries would only wait out their budget on the real
				// clock; one attempt stands for them giving up. TestHandoffWaitRetriesATransientRead covers the retry.
				m.source.readOperation = agentclient.ReadOperation
				m.stoppedAt = "park"
				m.restore(context.Background(), "00000000000000a1")
				calls := h.src.requests()
				if len(calls) < at || calls[at-1] != read {
					t.Fatalf("the failed request is not %s: %q", read, calls)
				}
				if want := []string{"stopped at: restore; " + migrateRecoveryUnconfirmed}; !slices.Equal(m.lines, want) {
					t.Fatalf("lines = %q", m.lines)
				}
				if slices.Contains(calls, "POST handoff/resume") {
					t.Fatalf("restore sent a resume: %q", calls)
				}
			})
		}
	}
}

// Recovery's own pause is one operationPoll, or less when its context ends first.
func TestRecoveryPauseFollowsTheOperationPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &migrateRun{}
		start := time.Now()
		if err := m.pauseFor(t.Context()); err != nil || time.Since(start) != operationPoll {
			t.Fatalf("pause = %v after %v, want nil after %v", err, time.Since(start), operationPoll)
		}
		ctx, cancel := context.WithTimeout(t.Context(), operationPoll/2)
		defer cancel()
		start = time.Now()
		if err := m.pauseFor(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != operationPoll/2 {
			t.Fatalf("pause = %v after %v, want the deadline after %v", err, time.Since(start), operationPoll/2)
		}
	})
}

// volumeRetry is a harness whose source has two movable volumes and one bind-backed volume. With imported < 0 the move is
// new; otherwise the source is parked and the selected server holds its copy, with the first imported volumes done and,
// once every volume is, every image pulled.
func volumeRetry(t *testing.T, imported int) *moveHarness {
	t.Helper()
	h := newMoveHarness(t)
	r := &h.src.row
	r.Volumes = []api.HandoffVolumeStatus{{Name: "binds", Reason: "bind-backed"}, {Name: "shop-dev-data", Movable: true}, {Name: "shop-dev-logs", Movable: true}}
	if imported < 0 {
		return h
	}
	r.Phase, r.Side, r.Attempt, r.From, r.To = "parked", "source", moveAttempt, h.src.addr(), h.dst.addr()
	for i := range r.Apps {
		r.Apps[i].Target = r.Apps[i].Release
	}
	h.src.running = map[string]bool{}
	h.dst.adopt(h.src)
	done := 0
	for i := range h.dst.row.Volumes {
		if v := &h.dst.row.Volumes[i]; v.Movable && done < imported {
			v.Status, done = "done", done+1
		}
	}
	if done == 2 {
		for i := range h.dst.row.Apps {
			h.dst.row.Apps[i].Pulled = true
		}
	}
	return h
}

// Every dry run reports the volumes, whatever its next step: those that stay on the old server with the source's reason,
// those the selected server already holds, and the rest to copy (review S8-F3, second round).
func TestMigrateDryRunVolumeReport(t *testing.T) {
	stay := []migrateVolumeStay{{Name: "binds", Reason: "bind-backed"}}
	for _, tc := range []struct {
		name         string
		imported     int
		copy, copied []string
		step         string // the volumes step's detail; "" when the run would not copy volumes
		other        bool   // the selected server's copy is another attempt's, which the run would discard
	}{
		{"a new move", -1, []string{"shop-dev-data", "shop-dev-logs"}, []string{}, "would copy shop-dev-data, shop-dev-logs", false},
		{"a retry with one volume imported", 1, []string{"shop-dev-logs"}, []string{"shop-dev-data"}, "would copy shop-dev-logs", false},
		{"a retry with every volume imported", 2, []string{}, []string{"shop-dev-data", "shop-dev-logs"}, "", false},
		{"a copy of another attempt", 2, []string{"shop-dev-data", "shop-dev-logs"}, []string{}, "would copy shop-dev-data, shop-dev-logs", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := volumeRetry(t, tc.imported)
			if tc.other {
				h.dst.row.Attempt = otherAttempt
			}
			m := h.newRun(false, true)
			if !m.run(context.Background()) {
				t.Fatalf("dry run failed: %s %v", h.stepLine(), m.lines)
			}
			want := migrateVolumeReport{Copy: tc.copy, Copied: tc.copied, Stay: stay}
			if m.volumeReport == nil || !reflect.DeepEqual(*m.volumeReport, want) {
				t.Errorf("volume report %+v, want %+v", m.volumeReport, want)
			}
			if r := stepOf(h.steps, "volumes"); r.Detail != tc.step {
				t.Errorf("steps %s: volumes %+v, want %q", h.stepLine(), r, tc.step)
			}
			if len(m.lines) != 0 {
				t.Errorf("lines %q", m.lines)
			}
		})
	}
}
