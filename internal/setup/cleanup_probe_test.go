package setup

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/state"
)

// cleanupProbeRunner answers the scripts ProbeCleanup may send, and fails any other.
type cleanupProbeRunner struct {
	t       *testing.T
	config  []byte // agent.json; nil when absent
	stateDB string // the state directory that holds a state.db, or ""
	line    []byte // the handoff-state helper's line
	lose    string // a first line whose answer is lost
	firsts  []string
}

func (*cleanupProbeRunner) Target() string { return "fixture" }

func (r *cleanupProbeRunner) Run(_ context.Context, script string, _ io.Reader) (Result, error) {
	first, _, _ := strings.Cut(script, "\n")
	r.firsts = append(r.firsts, first)
	if first == r.lose {
		return Result{}, &SSHTransportError{Target: "fixture"}
	}
	switch {
	case first == "# inspect cleanup configuration":
		if r.config == nil {
			return Result{Stdout: []byte("absent\n")}, nil
		}
		return Result{Stdout: []byte("present\n")}, nil
	case first == "# inspect removal configuration":
		return Result{Stdout: []byte("present\n")}, nil
	case script == "cat "+configPath:
		return Result{Stdout: r.config}, nil
	case first == "# hosted path probe":
		if r.stateDB != "" && strings.Contains(script, "s="+shellQuote(r.stateDB)+"\n") {
			return Result{Stdout: []byte("state_dir_stat=kedgr:kedgr 700\nstate_db=yes\n")}, nil
		}
		return Result{}, nil
	case first == "# read handoff state":
		return Result{Stdout: r.line}, nil
	}
	return Result{Code: 1}, nil
}

// ProbeCleanup reads, without changing anything, whether the server hosts the environment, alone or not, whether it has
// its state and what that says of a move, and the agent's listen address. It reads agent.json only once it knows the file
// is there, and never runs setup's full probe (plan-39 slice 9 step 3).
func TestProbeCleanupReadsWhatTheServerHolds(t *testing.T) {
	cleared := handoffLineOf(t, state.HandoffCleared, state.HandoffSource)
	alone := decomConfig
	shared := []byte(decomConfigOf(removalHostedJSON("alpha", "dev", "/custom/target", "1"), removalHostedJSON("peer", "dev", "/peer", "2")))
	other := []byte(decomConfigOf(removalHostedJSON("peer", "dev", "/peer", "2")))
	for _, tc := range []struct {
		name    string
		config  []byte
		stateDB string
		want    CleanupCopy
		firsts  []string
	}{
		{"the last environment", alone, "/custom/target/state", CleanupCopy{TargetCopy: TargetCopy{Hosted: true, OnlyHosted: true, HasState: true}, Listen: "127.0.0.1:7710"},
			[]string{"# inspect cleanup configuration", "# inspect removal configuration", "cat " + configPath, "# hosted path probe", "# read handoff state"}},
		{"one of two", shared, "/custom/target/state", CleanupCopy{TargetCopy: TargetCopy{Hosted: true, HasState: true}, Listen: "127.0.0.1:7710"},
			[]string{"# inspect cleanup configuration", "# inspect removal configuration", "cat " + configPath, "# hosted path probe", "# read handoff state"}},
		{"not hosted, state left", other, "/var/lib/kedgr/environments/alpha/dev/state", CleanupCopy{TargetCopy: TargetCopy{HasState: true}, Listen: "127.0.0.1:7710"},
			[]string{"# inspect cleanup configuration", "# inspect removal configuration", "cat " + configPath, "# hosted path probe", "# read handoff state"}},
		{"no agent configuration", nil, "", CleanupCopy{},
			[]string{"# inspect cleanup configuration", "# hosted path probe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &cleanupProbeRunner{t: t, config: tc.config, stateDB: tc.stateDB, line: cleared}
			got, err := ProbeCleanup(context.Background(), &Session{R: r, Opts: Options{Project: "alpha", Env: "dev"}})
			if tc.want.HasState {
				tc.want.Probe, err = decodeHandoffState(cleared)
			}
			if err != nil || !slices.Equal(r.firsts, tc.firsts) {
				t.Fatalf("ProbeCleanup: %v after %q", err, r.firsts)
			}
			if got.Hosted != tc.want.Hosted || got.OnlyHosted != tc.want.OnlyHosted || got.HasState != tc.want.HasState ||
				got.Listen != tc.want.Listen || got.Probe.Handoff.Phase != tc.want.Probe.Handoff.Phase {
				t.Fatalf("ProbeCleanup = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A lost answer is the transport's error, so the caller can say the run may be resumed; an answer ProbeCleanup cannot
// read is refused with a fixed text.
func TestProbeCleanupFailures(t *testing.T) {
	r := &cleanupProbeRunner{t: t, config: decomConfig, lose: "# inspect cleanup configuration"}
	var transport *SSHTransportError
	if _, err := ProbeCleanup(context.Background(), &Session{R: r, Opts: Options{Project: "alpha", Env: "dev"}}); !errors.As(err, &transport) {
		t.Fatalf("lost answer: %v", err)
	}
	bad := &badConfigRunner{cleanupProbeRunner: &cleanupProbeRunner{t: t}}
	if _, err := ProbeCleanup(context.Background(), &Session{R: bad, Opts: Options{Project: "alpha", Env: "dev"}}); err == nil ||
		err.Error() != "could not read whether the server has an agent configuration" {
		t.Fatalf("unreadable answer: %v", err)
	}
}

// badConfigRunner answers the configuration check with something other than its two answers.
type badConfigRunner struct{ *cleanupProbeRunner }

func (r *badConfigRunner) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	if strings.HasPrefix(script, "# inspect cleanup configuration\n") {
		return Result{Stdout: []byte("present\nabsent\n")}, nil
	}
	return r.cleanupProbeRunner.Run(ctx, script, stdin)
}
