package setup

import (
	"context"
	"errors"
	"io"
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
	asked  bool
}

func (r *resolveRunner) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	if setuptest.IsResolveScript(script) {
		r.asked = true
		return r.answer(script)
	}
	return r.Runner.Run(ctx, script, stdin)
}

// srvHostedServer is a server where /srv/hosted is a symlink to /var/lib/berthy/environments.
func srvHostedServer(p string) string {
	if rest, ok := strings.CutPrefix(p, "/srv/hosted/"); ok {
		return "/var/lib/berthy/environments/" + rest
	}
	return p
}

// aliasedSession adds shop/p6 to a server whose shop/p5 keeps its key at /srv/hosted/shop/p6/key.next: through the symlink,
// that is the rotation file of shop/p6's key.
func aliasedSession(t *testing.T, dry bool) (*Session, *agentFake) {
	t.Helper()
	exe := elfFile(t, emX86)
	f := setUpAgent(t, exe)
	f.config, _ = existingConfig(t, func(c *agent.Config) { c.KeyFile = "/srv/hosted/shop/p6/key.next" })
	s := agentSession(t, f, exe, dry, func(o *Options) { o.Env, o.Network = "p6", "p6net" })
	return s, f
}

func TestConfigStepRefusesEnvironmentsThatOverlapOnTheServer(t *testing.T) {
	for _, dry := range []bool{false, true} {
		s, f := aliasedSession(t, dry)
		r := &resolveRunner{Runner: f, answer: func(script string) (Result, error) { return realpathAnswer(script, srvHostedServer), nil }}
		s.R = r
		_, _, err := configStep(context.Background(), s)
		want := "the agent configuration would not be valid on the server: hosted environment paths overlap: shop/p5 and shop/p6"
		if err == nil || err.Error() != want {
			t.Fatalf("dry run %t: got %v, want %q", dry, err, want)
		}
		if f.ran(configPath+".new") || s.staged.Config {
			t.Errorf("dry run %t: the configuration was staged", dry)
		}
	}
}

func TestConfigStepAcceptsPathsThatDoNotOverlapOnTheServer(t *testing.T) {
	s, f := aliasedSession(t, false)
	r := &resolveRunner{Runner: f, answer: func(script string) (Result, error) {
		return realpathAnswer(script, nil), nil
	}}
	s.R = r
	if _, _, err := configStep(context.Background(), s); err != nil || !r.asked || !f.ran(configPath+".new") {
		t.Fatalf("err=%v asked=%t", err, r.asked)
	}
}

func TestConfigStepRefusesAnIncompleteResolveAnswer(t *testing.T) {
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
			s, f := aliasedSession(t, false)
			s.R = &resolveRunner{Runner: f, answer: tc.answer}
			_, _, err := configStep(context.Background(), s)
			if err == nil || err.Error() != tc.want || tc.name == "transport" && !errors.Is(err, transport) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if f.ran(configPath + ".new") {
				t.Error("the configuration was written")
			}
		})
	}
}
