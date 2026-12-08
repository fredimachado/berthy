package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/agent"
	"kedgr/internal/setuptest"
	"kedgr/internal/state"
)

func stepNames(steps []Step) []string {
	names := make([]string, len(steps))
	for i, s := range steps {
		names[i] = s.Name
	}
	return names
}

// Setup's steps are composed from named lists that a move reuses, and the composition keeps the order setup has always
// run in: verify after cli_config and cli_token, cli_key last (plan-39 C39-13).
func TestStepsOrderUnchanged(t *testing.T) {
	want := []string{"connect", "check", "docker", "swarm", "network", "user", "binary", "key", "token", "config", "service",
		"cli_config", "cli_token", "verify", "cli_key"}
	if got := stepNames(Steps()); !slices.Equal(got, want) {
		t.Fatalf("steps %v, want %v", got, want)
	}
	lists := map[string][]string{
		"probe":     stepNames(ProbeSteps()),
		"provision": stepNames(ProvisionSteps()),
		"prepare":   stepNames(PrepareSteps()),
		"install":   stepNames(InstallSteps()),
		"verify":    {VerifyStep().Name},
	}
	wantLists := map[string][]string{
		"probe":     {"connect", "check"},
		"provision": {"docker", "swarm", "network", "user", "binary"},
		"prepare":   {"connect", "check", "docker", "swarm", "network", "user", "binary"},
		"install":   {"key", "token", "config", "service"},
		"verify":    {"verify"},
	}
	for name, got := range lists {
		if !slices.Equal(got, wantLists[name]) {
			t.Errorf("%s steps %v, want %v", name, got, wantLists[name])
		}
	}
}

// A move prepares the target in one run and installs in a second run of the same session. The network it takes from the
// source is set before the first run, so check probes for it and the configuration names it (plan-39 C39-7, R6-4).
func TestPrepareThenInstallFreshTargetCustomNetwork(t *testing.T) {
	exe := elfFile(t, emX86)
	f := &agentFake{probe: setuptest.NewProbeFacts("shopnet").Lines()}
	s := agentSession(t, f, exe, false, func(o *Options) {
		o.Network, o.CLIConfig = "shopnet", filepath.Join(t.TempDir(), "cli.json")
	})
	var got []StepResult
	report := func(r StepResult) { got = append(got, r) }
	if !Run(context.Background(), s, PrepareSteps(), report) {
		t.Fatalf("prepare failed: %s", statuses(got))
	}
	if !Run(context.Background(), s, slices.Concat(InstallSteps(), []Step{VerifyStep()}), report) {
		t.Fatalf("install failed: %s", statuses(got))
	}
	want := "connect=ok check=ok docker=ok swarm=ok network=ok user=changed binary=changed key=changed token=changed config=changed service=changed verify=ok"
	if statuses(got) != want {
		t.Fatalf("statuses = %s\nwant       %s", statuses(got), want)
	}
	c, ok := f.find("cat > " + configPath + ".new")
	if !ok {
		t.Fatal("no configuration was written")
	}
	file, err := agent.ParseFile(c.stdin)
	if err != nil {
		t.Fatal(err)
	}
	if cfg := file.Configs()[0]; cfg.Network != "shopnet" {
		t.Fatalf("configuration network %q, want shopnet", cfg.Network)
	}
}

// stateHeld is a fresh server whose environment directory already holds a state.db, as after an install run that put
// the moved state in place and failed before activation.
type stateHeld struct{ *agentFake }

func (r stateHeld) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	if strings.HasPrefix(script, "# hosted path probe") && strings.Contains(script, "/environments/shop/p5/") {
		return Result{Stdout: []byte("state_dir_stat=kedgr:kedgr 700\nkey_stat=32 kedgr:kedgr 600\nstate_db=yes\n")}, nil
	}
	return r.agentFake.Run(ctx, script, stdin)
}

// A move to a fresh server runs its state helpers before activation puts the new binary in place, when the only kedgr on
// the server is the staged kedgr.new. Every helper of the install run, and of a re-run before activation, runs that
// kedgr.new once its SHA-256 is the one the run verified (review S6-F1).
func TestMoveToAFreshServerRunsTheStagedHelper(t *testing.T) {
	ctx := context.Background()
	exe := elfFile(t, emX86)
	sha, err := fileSHA(exe)
	if err != nil {
		t.Fatal(err)
	}
	key := bytes.Repeat([]byte{7}, 32)
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, key, 0o600); err != nil {
		t.Fatal(err)
	}
	keyID, err := state.KeyIDOfBytes(key)
	if err != nil {
		t.Fatal(err)
	}
	line, err := EncodeHandoffState(parkedCopy(movedAttempt, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	f := &agentFake{probe: setuptest.NewProbeFacts("p5net").Lines(), handoff: line}
	mod := func(o *Options) {
		o.CLIConfig, o.KeyFile, o.StateKeyID = filepath.Join(t.TempDir(), "cli.json"), keyFile, keyID
		o.StateAttempt, o.StateSHA256 = movedAttempt, movedSHA()
	}
	// helpers checks the helper runs since call from and returns how many there were.
	pick := shellQuote(sha) + " ]; then h=" + binPath + ".new; fi\n"
	helpers := func(from int) int {
		t.Helper()
		n := 0
		for _, c := range f.calls[from:] {
			if !strings.Contains(c.script, " agent handoff-") {
				continue
			}
			n++
			if !strings.Contains(c.script, pick) || !strings.Contains(c.script, "\"$h\" agent handoff-") {
				t.Errorf("a helper does not run the verified kedgr.new: %q", c.script)
			}
		}
		return n
	}
	var got []StepResult
	report := func(r StepResult) { got = append(got, r) }

	s := agentSession(t, f, exe, false, mod)
	if !Run(ctx, s, PrepareSteps(), report) {
		t.Fatalf("prepare failed: %s", statuses(got))
	}
	// Run forgets the moved state when a run ends, so the move hands it to the install run.
	s.Opts.State = bytes.Clone(movedBytes)
	if !Run(ctx, s, slices.Concat([]Step{LoadKeyStep()}, InstallSteps()), report) {
		t.Fatalf("install failed: %s", statuses(got))
	}
	// handoff-adopt and handoff-publish in the upload, handoff-state for the tokens.
	if n := helpers(0); n != 2 {
		t.Fatalf("%d helper scripts in the install run, want the upload and the token read", n)
	}

	// The re-run reads what the server holds before its binary step stages kedgr.new again.
	from := len(f.calls)
	s = agentSession(t, stateHeld{f}, exe, false, mod)
	got = nil
	if !Run(ctx, s, ProbeSteps(), report) {
		t.Fatalf("probe failed: %s", statuses(got))
	}
	if c, err := ProbeTarget(ctx, s); err != nil || !c.HasState || c.Probe.Handoff.Attempt != movedAttempt {
		t.Fatalf("probe target = %+v, %v", c, err)
	}
	if !Run(ctx, s, ProvisionSteps(), report) {
		t.Fatalf("provision failed: %s", statuses(got))
	}
	s.Opts.State = bytes.Clone(movedBytes)
	if changed, detail, err := s.installMovedState(ctx); err != nil || changed {
		t.Fatalf("re-run install = %t %q %v", changed, detail, err)
	}
	// handoff-state from the target probe and from the install, then handoff-publish.
	if n := helpers(from); n != 3 {
		t.Fatalf("%d helper scripts in the re-run, want 3", n)
	}
}

// stagedOnly is stateHeld where the helper that answers depends on the binaries on the server. handoff-state answers
// only when its script runs the staged kedgr.new after checking it against staged, the staged binary's SHA-256; otherwise
// the live helper answers 2 when old is set (it has no handoff-state), and exec answers 127 when there is no live kedgr.
// staged is empty when there is no kedgr.new.
type stagedOnly struct {
	stateHeld
	staged string
	old    bool
}

func (r stagedOnly) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	verified := r.staged != "" && strings.Contains(script, shellQuote(r.staged)+" ]; then h="+binPath+".new")
	switch {
	case strings.HasPrefix(script, "# read handoff state") && !verified:
		r.calls = append(r.calls, call{script, nil})
		if r.old {
			return Result{Code: 2}, nil
		}
		return Result{Code: 127}, nil
	case strings.HasPrefix(script, "# staged binary probe"):
		r.calls = append(r.calls, call{script, nil})
		if script != "# staged binary probe\nif [ -x "+binPath+".new ]; then printf 'staged\\n'; else printf 'absent\\n'; fi\n" {
			return Result{Code: 9}, nil
		}
		if r.staged == "" {
			return Result{Stdout: []byte("absent\n")}, nil
		}
		return Result{Stdout: []byte("staged\n")}, nil
	}
	return r.stateHeld.Run(ctx, script, stdin)
}

// A release-based dry run verifies no release digest: it reads nothing from the release site. Its plan therefore holds no
// digest, never the placeholder it shows, so no helper is chosen by one. On a fresh server whose interrupted install left
// a published state and a staged kedgr.new, the dry run says the copy can only be checked by a real run, never that the
// server's kedgr is too old (review S6-F10).
func TestReleaseDryRunCannotCheckAStagedHelper(t *testing.T) {
	ctx := context.Background()
	line, err := EncodeHandoffState(parkedCopy(movedAttempt, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	f := &agentFake{probe: setuptest.NewProbeFacts("p5net").Lines(), handoff: line}
	r := stagedOnly{stateHeld: stateHeld{f}, staged: sha256Hex(releaseBinary)}
	s := agentSession(t, r, elfFile(t, emX86), true, func(o *Options) {
		o.Build = Build{OS: "windows", Arch: "amd64", Version: "v1.2.3", Release: true}
		o.StateAttempt, o.StateSHA256 = movedAttempt, movedSHA()
	})
	var got []StepResult
	if !Run(ctx, s, ProbeSteps(), func(res StepResult) { got = append(got, res) }) {
		t.Fatalf("probe failed: %s", statuses(got))
	}
	if _, err := ProbeTarget(ctx, s); !errors.Is(err, ErrHelperNeedsRealRun) {
		t.Fatalf("probe target = %v, want %v", err, ErrHelperNeedsRealRun)
	}
	for _, sc := range f.scripts() {
		if strings.Contains(sc, dryRunDigest) || strings.Contains(sc, "h="+binPath+".new") || releaseScript.MatchString(sc) {
			t.Errorf("the dry run chose a helper by a digest it never verified, or read the release site: %q", sc)
		}
	}
}

// The same dry run against a server with an old live kedgr and nothing staged: a real run would stop at the same old
// helper before it provisions anything, so the dry run already says to upgrade (review S6-F11).
func TestReleaseDryRunWithAnOldHelperAndNothingStaged(t *testing.T) {
	ctx := context.Background()
	f := &agentFake{probe: setuptest.NewProbeFacts("p5net").Lines()}
	r := stagedOnly{stateHeld: stateHeld{f}, old: true}
	s := agentSession(t, r, elfFile(t, emX86), true, func(o *Options) {
		o.Build = Build{OS: "windows", Arch: "amd64", Version: "v1.2.3", Release: true}
		o.StateAttempt, o.StateSHA256 = movedAttempt, movedSHA()
	})
	var got []StepResult
	if !Run(ctx, s, ProbeSteps(), func(res StepResult) { got = append(got, res) }) {
		t.Fatalf("probe failed: %s", statuses(got))
	}
	if _, err := ProbeTarget(ctx, s); !errors.Is(err, ErrHelperTooOld) {
		t.Fatalf("probe target = %v, want %v", err, ErrHelperTooOld)
	}
}
