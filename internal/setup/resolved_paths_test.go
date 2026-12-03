package setup

import (
	"context"
	"io"
	"path"
	"strings"
	"testing"

	"berthy/internal/agent"
	"berthy/internal/setuptest"
)

// realpathAnswer is the server's answer to a resolve script when resolve stands for its symlinks.
func realpathAnswer(script string, resolve func(string) string) Result {
	return Result{Stdout: setuptest.RealpathAnswer(script, resolve)}
}

// resolveRunner answers the resolve script itself and passes every other script on.
type resolveRunner struct {
	Runner
	answer func(script string) (Result, error)
}

func (r *resolveRunner) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	if setuptest.IsResolveScript(script) {
		return r.answer(script)
	}
	return r.Runner.Run(ctx, script, stdin)
}

// srvHostedServer is a server where /srv/hosted is a symlink to /var/lib/berthy/environments. Like the kernel, it follows
// the link before a .. that comes after it.
func srvHostedServer(p string) string {
	resolved := "/"
	for _, c := range strings.Split(p, "/") {
		switch c {
		case "", ".":
			continue
		case "..":
			resolved = path.Dir(resolved)
			continue
		}
		if resolved = path.Join(resolved, c); resolved == "/srv/hosted" {
			resolved = "/var/lib/berthy/environments"
		}
	}
	return resolved
}

// aliasedSession adds shop/p6 to a server whose shop/p5 keeps its key at /srv/hosted/shop/p6/key.next: through the symlink,
// that is the rotation file of shop/p6's key.
func aliasedSession(t *testing.T, dry bool) (*Session, *agentFake) {
	t.Helper()
	exe := elfFile(t, emX86)
	f := setUpAgent(t, exe)
	// shop/p6 has no state or key yet, so the key step would prepare its directories and generate its key.
	f.probe = without(setuptest.NewProbeFacts("p6net").Installed(fileHash(t, exe), sha256Hex(unitContent())).Lines(),
		"state_dir_stat=", "state_db=", "key_sha=", "key_stat=")
	f.config, _ = existingConfig(t, func(c *agent.Config) { c.KeyFile = "/srv/hosted/shop/p6/key.next" })
	s := agentSession(t, f, exe, dry, func(o *Options) { o.Env, o.Network = "p6", "p6net" })
	return s, f
}

// runResolved runs setup against the aliased server with answer as its realpath answers. It returns the step results, and
// the scripts that changed the server.
func runResolved(t *testing.T, dry bool, answer func(script string) (Result, error)) ([]StepResult, bool, []string) {
	t.Helper()
	s, f := aliasedSession(t, dry)
	s.R = &resolveRunner{Runner: f, answer: answer}
	got, ok := runSteps(s)
	var writes []string
	for _, c := range f.calls {
		if agentChange(c.script) {
			writes = append(writes, c.script)
		}
	}
	return got, ok, writes
}

// checkRefusedBeforeAnyWrite asserts that setup stopped at the check step with want, before any script changed the server.
func checkRefusedBeforeAnyWrite(t *testing.T, got []StepResult, ok bool, writes []string, want string) {
	t.Helper()
	if ok || len(got) == 0 {
		t.Fatalf("setup succeeded: %s", statuses(got))
	}
	if len(writes) != 0 {
		t.Errorf("setup changed the server before the refusal: %q", writes)
	}
	if last := got[len(got)-1]; last.Step != "check" || last.Status != StatusFailed || last.Detail != want {
		t.Errorf("stopped at %+v, want check failed with %q", last, want)
	}
}

func TestSetupRefusesEnvironmentsThatOverlapOnTheServerBeforeAnyWrite(t *testing.T) {
	for _, dry := range []bool{false, true} {
		t.Run(map[bool]string{false: "real", true: "dry run"}[dry], func(t *testing.T) {
			got, ok, writes := runResolved(t, dry, func(script string) (Result, error) { return realpathAnswer(script, srvHostedServer), nil })
			checkRefusedBeforeAnyWrite(t, got, ok, writes, "the agent configuration would not be valid on the server: hosted environment paths overlap: shop/p5 and shop/p6")
		})
	}
}

func TestSetupAcceptsPathsThatDoNotOverlapOnTheServer(t *testing.T) {
	s, f := aliasedSession(t, false)
	asked := 0
	s.R = &resolveRunner{Runner: f, answer: func(script string) (Result, error) { asked++; return realpathAnswer(script, nil), nil }}
	got, ok := runSteps(s)
	if !ok || asked != 1 || !f.ran(configPath+".new") {
		t.Fatalf("ok=%t asked=%d: %s", ok, asked, statuses(got))
	}
}

func TestSetupRefusesAnIncompleteResolveAnswer(t *testing.T) {
	transport := &SSHTransportError{Target: "ops@s1"}
	identity := func(script string) Result { return realpathAnswer(script, nil) }
	for _, tc := range []struct {
		name   string
		answer func(script string) (Result, error)
		want   string
	}{
		{"transport", func(string) (Result, error) { return Result{}, transport }, "resolving the agent's paths: " + transport.Error()},
		{"nonzero exit", func(script string) (Result, error) { r := identity(script); r.Code = 1; return r, nil }, resolveFailure},
		{"diagnostics", func(script string) (Result, error) {
			r := identity(script)
			r.Stderr = []byte("realpath: x\n")
			return r, nil
		}, resolveFailure},
		{"nothing", func(string) (Result, error) { return Result{}, nil }, resolveFailure},
		{"one path short", func(script string) (Result, error) {
			r := identity(script)
			r.Stdout = r.Stdout[:strings.LastIndexByte(strings.TrimSuffix(string(r.Stdout), "\x00"), 0)+1]
			return r, nil
		}, resolveFailure},
		{"no final terminator", func(script string) (Result, error) {
			r := identity(script)
			r.Stdout = r.Stdout[:len(r.Stdout)-1]
			return r, nil
		}, resolveFailure},
		{"trailing data", func(script string) (Result, error) {
			r := identity(script)
			r.Stdout = append(r.Stdout, "/extra\x00"...)
			return r, nil
		}, resolveFailure},
		{"a relative path", func(script string) (Result, error) {
			return realpathAnswer(script, func(p string) string { return strings.TrimPrefix(p, "/") }), nil
		}, resolveFailure},
		{"an unclean path", func(script string) (Result, error) {
			return realpathAnswer(script, func(p string) string { return p + "/." }), nil
		}, resolveFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, writes := runResolved(t, false, tc.answer)
			checkRefusedBeforeAnyWrite(t, got, ok, writes, tc.want)
		})
	}
}

// The agent service sets no working directory, so setup cannot tell where a relative path points. Here realpath answers from
// the SSH user's home, while from / shop/p5's key srv/hosted/shop/p6/key.next would be shop/p6's key.next through the
// symlink. Setup refuses the relative path before any write.
func TestSetupRefusesARelativeAgentPathBeforeAnyWrite(t *testing.T) {
	fromHome := func(p string) string {
		if !strings.HasPrefix(p, "/") {
			return "/home/ops/" + p
		}
		return srvHostedServer(p)
	}
	for _, dry := range []bool{false, true} {
		t.Run(map[bool]string{false: "real", true: "dry run"}[dry], func(t *testing.T) {
			s, f := aliasedSession(t, dry)
			f.config, _ = existingConfig(t, func(c *agent.Config) { c.KeyFile = "srv/hosted/shop/p6/key.next" })
			s.R = &resolveRunner{Runner: f, answer: func(script string) (Result, error) { return realpathAnswer(script, fromHome), nil }}
			got, ok := runSteps(s)
			var writes []string
			for _, c := range f.calls {
				if agentChange(c.script) {
					writes = append(writes, c.script)
				}
			}
			checkRefusedBeforeAnyWrite(t, got, ok, writes, "shop/p5 has a relative state_dir or key_file in /etc/berthy/agent.json: make it absolute")
		})
	}
}

// shop/p5's state_dir /srv/hosted/../hosted/shop/p6/state is /var/lib/berthy/hosted/shop/p6/state to the kernel, apart from
// shop/p6's. The agent's store opens it cleaned, /srv/hosted/shop/p6/state, which is shop/p6's state. Setup refuses the
// spelling before any write, from the same realpath answers.
func TestSetupRefusesAStateDirWhoseDotDotFollowsASymlinkBeforeAnyWrite(t *testing.T) {
	for _, dry := range []bool{false, true} {
		t.Run(map[bool]string{false: "real", true: "dry run"}[dry], func(t *testing.T) {
			s, f := aliasedSession(t, dry)
			f.config, _ = existingConfig(t, func(c *agent.Config) { c.StateDir = "/srv/hosted/../hosted/shop/p6/state" })
			asked := 0
			s.R = &resolveRunner{Runner: f, answer: func(script string) (Result, error) {
				asked++
				return realpathAnswer(script, srvHostedServer), nil
			}}
			got, ok := runSteps(s)
			var writes []string
			for _, c := range f.calls {
				if agentChange(c.script) {
					writes = append(writes, c.script)
				}
			}
			checkRefusedBeforeAnyWrite(t, got, ok, writes,
				"the agent configuration would not be valid on the server: shop/p5 has a state_dir or key_file whose .. follows a symlink: write it without a .. component")
			if asked != 1 {
				t.Errorf("setup asked realpath %d times, want once", asked)
			}
		})
	}
}

func TestSetupAcceptsADotDotThatFollowsNoSymlink(t *testing.T) {
	s, f := aliasedSession(t, false)
	f.config, _ = existingConfig(t, func(c *agent.Config) {
		c.StateDir = "/var/lib/berthy/environments/shop/x/../p5/state"
		c.KeyFile = keyPath
	})
	s.R = &resolveRunner{Runner: f, answer: func(script string) (Result, error) { return realpathAnswer(script, srvHostedServer), nil }}
	if got, ok := runSteps(s); !ok || !f.ran(configPath+".new") {
		t.Fatalf("ok=%t: %s", ok, statuses(got))
	}
}
