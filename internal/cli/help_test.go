package cli

import (
	"flag"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"berthy/internal/agentclient"
	"berthy/internal/mcp"
	"berthy/internal/tui"
)

func TestPublicCommandHelp(t *testing.T) {
	var calls atomic.Int32
	server := countingAgent(&calls)
	t.Cleanup(server.Close)
	t.Chdir(t.TempDir())
	t.Setenv(agentclient.EnvironmentEnv, "dev")
	for _, cfg := range []string{ingressCLIConfig(t, server.URL), filepath.Join(t.TempDir(), "missing.json")} {
		t.Setenv(agentclient.ConfigEnv, cfg)
		for _, name := range publicCommands {
			for _, args := range [][]string{{"help", name}, {name, "--help"}, {name, "-h"}} {
				code, out, errs := runCLI(args...)
				if code != 0 || !strings.HasPrefix(out, "usage: berthy "+name) || errs != "" {
					t.Errorf("%v with %s: exit %d, stdout %q, stderr %q", args, filepath.Base(cfg), code, out, errs)
				}
			}
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("help sent %d requests", n)
	}
}

func TestChangeHelpListsParserFlags(t *testing.T) {
	t.Setenv(agentclient.ConfigEnv, filepath.Join(t.TempDir(), "missing.json"))
	for key, flags := range changeFlags {
		args := strings.Fields(key)
		if len(args) == 3 {
			args = args[:2] // The secret guide and declared generator share their subcommand help.
		}
		code, out, errs := runCLI(append([]string{"help"}, args...)...)
		if code != 0 || errs != "" {
			t.Errorf("%s: exit %d, stderr %q", key, code, errs)
			continue
		}
		for _, flag := range flags {
			if !slices.Contains(strings.Fields(out), flag) {
				t.Errorf("%s help is missing %s", key, flag)
			}
		}
		for short, canonical := range changeFlagAliases {
			if slices.Contains(flags, canonical) && !slices.Contains(strings.Fields(out), short) {
				t.Errorf("%s help is missing %s", key, short)
			}
		}
	}
}

func TestReadAndLocalHelpListsParserFlags(t *testing.T) {
	t.Setenv(agentclient.ConfigEnv, filepath.Join(t.TempDir(), "missing.json"))
	check := func(command []string, flags []string) {
		t.Helper()
		code, out, errs := runCLI(append([]string{"help"}, command...)...)
		if code != 0 || errs != "" {
			t.Errorf("%v: exit %d, stderr %q", command, code, errs)
			return
		}
		_, list, _ := strings.Cut(out, "\nFlags:\n")
		for _, name := range flags {
			if !slices.Contains(strings.Fields(list), name) {
				t.Errorf("%v help is missing %s", command, name)
			}
		}
	}
	for _, command := range append(slices.Clone(readCommandNames), "agent") {
		var flags []string
		for name := range readFlags(command) {
			flags = append(flags, name)
		}
		check([]string{command}, flags)
	}
	check([]string{"mcp"}, mcp.ValueFlags())
	check([]string{"ui"}, tui.ValueFlags())
	check([]string{"agent", agentTokenSubcommand}, append(slices.Clone(agentTokenValueFlags), agentTokenAgentFlag))
	check([]string{"config", configSchemaSubcommand}, []string{configSchemaOverlayFlag})
	check([]string{"version"}, []string{versionJSONFlag})
	sets := []*flag.FlagSet{
		setupFlagSet(&setupCLIFlags{}, io.Discard),
		stateRestoreFlagSet(&stateRestoreCLIFlags{}, io.Discard),
	}
	for name := range contextCommands {
		sets = append(sets, contextFlagSet(name, &contextCLIFlags{}, io.Discard))
	}
	for _, set := range sets {
		var flags []string
		set.VisitAll(func(f *flag.Flag) {
			if len(f.Name) == 1 {
				flags = append(flags, "-"+f.Name)
			} else {
				flags = append(flags, "--"+f.Name)
			}
		})
		check(strings.Fields(set.Name()), flags)
	}
}

func TestSubcommandHelpFormsAgree(t *testing.T) {
	t.Setenv(agentclient.ConfigEnv, filepath.Join(t.TempDir(), "missing.json"))
	for _, command := range [][]string{{"job", "logs"}, {"config", "schema"}, {"context", "list"}, {"agent", "token"}, {"secret", "set"}} {
		code, want, errs := runCLI(append([]string{"help"}, command...)...)
		if code != 0 || !strings.HasPrefix(want, "usage: berthy "+strings.Join(command, " ")+" ") || errs != "" {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", command, code, want, errs)
		}
		for _, arg := range []string{"--help", "-h"} {
			code, out, errs := runCLI(append(slices.Clone(command), arg)...)
			if code != 0 || out != want || errs != "" {
				t.Errorf("%v %s: exit %d, stdout %q, stderr %q", command, arg, code, out, errs)
			}
		}
	}
}

func TestApproveHelpSendsNoRequests(t *testing.T) {
	var calls atomic.Int32
	server := countingAgent(&calls)
	t.Cleanup(server.Close)
	t.Setenv(agentclient.ConfigEnv, ingressCLIConfig(t, server.URL))
	t.Setenv(agentclient.EnvironmentEnv, "dev")
	code, out, errs := runCLI("approve", "abc", "--help")
	if n := calls.Load(); n != 0 {
		t.Errorf("approve help sent %d requests, want 0", n)
	}
	if code != 0 || !strings.HasPrefix(out, "usage: berthy approve ") || errs != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestRunHelpAfterSeparatorReachesRemoteCommand(t *testing.T) {
	var body string
	server := runAgent(t, "succeeded", "hello from run\n", 0, &body)
	t.Cleanup(server.Close)
	code, out, errs := runCLI("run", "web", "-e", "dev", "--config", ingressCLIConfig(t, server.URL), "--", "echo", "--help")
	if code != 0 || !strings.Contains(out, "hello from run") || !strings.Contains(body, `"command":["echo","--help"]`) {
		t.Errorf("exit %d, stdout %q, stderr %q, request %q", code, out, errs, body)
	}
}

func TestHelpSpellingInFlagValue(t *testing.T) {
	t.Setenv(agentclient.ConfigEnv, filepath.Join(t.TempDir(), "missing.json"))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"deploy", "--request-id", "--help"}, "invalid --request-id"},
		{[]string{"deploy", "--request-id", "-h"}, "invalid --request-id"},
		{[]string{"setup", "-e", "--help"}, "setup needs -e ENV"},
		{[]string{"mcp", "-e", "--help"}, "valid -e environment required"},
		{[]string{"ps", "-e", "--help"}, "valid -e environment required"},
	} {
		code, out, errs := runCLI(tc.args...)
		if code != 2 || out != "" || !strings.Contains(errs, tc.want) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", tc.args, code, out, errs)
		}
	}
}

func TestSecretSetHelpSendsNoRequests(t *testing.T) {
	var calls atomic.Int32
	server := countingAgent(&calls)
	t.Cleanup(server.Close)
	t.Setenv(agentclient.ConfigEnv, ingressCLIConfig(t, server.URL))
	t.Setenv(agentclient.EnvironmentEnv, "dev")
	code, out, errs := runCLI("secret", "set", "NAME", "--help")
	if code != 0 || !strings.HasPrefix(out, "usage: berthy secret set NAME ") || errs != "" || calls.Load() != 0 {
		t.Errorf("exit %d, stdout %q, stderr %q, %d requests", code, out, errs, calls.Load())
	}
}

func TestCommandHelpRefusesUnknownCommandAndFlags(t *testing.T) {
	t.Setenv(agentclient.EnvironmentEnv, "dev")
	t.Setenv(agentclient.ConfigEnv, filepath.Join(t.TempDir(), "missing.json"))
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"help", "nosuch"}, "usage: berthy help"},
		{[]string{"deploy", "--bogus", "--help"}, "unknown flag --bogus"},
		{[]string{"deploy", "--help", "--bogus"}, "unknown flag --bogus"},
		{[]string{"setup", "--help", "--bogus"}, "flag provided but not defined: -bogus"},
		{[]string{"ui", "--help", "--bogus"}, "unknown flag --bogus"},
	} {
		code, out, errs := runCLI(tc.args...)
		if code != 2 || out != "" || !strings.Contains(errs, tc.want) {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", tc.args, code, out, errs)
		}
	}
}

func TestCommandSummariesCoverPublicCommands(t *testing.T) {
	if len(commandSummaries) != len(publicCommands) {
		t.Errorf("got %d summaries for %d public commands", len(commandSummaries), len(publicCommands))
	}
	for _, name := range publicCommands {
		if strings.TrimSpace(commandSummaries[name]) == "" {
			t.Errorf("missing summary for %s", name)
		}
	}
}

func TestTopLevelHelpWithMissingConfig(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv(agentclient.EnvironmentEnv, "dev")
	t.Setenv(agentclient.ConfigEnv, filepath.Join(dir, "missing.json"))
	for _, arg := range []string{"help", "-h", "--help"} {
		t.Run(arg, func(t *testing.T) {
			code, out, errs := runCLI(arg)
			if code != 0 || errs != "" {
				t.Fatalf("exit %d, stderr %q", code, errs)
			}
			lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
			if len(lines) != len(publicCommands)+2 || !strings.HasPrefix(lines[0], "usage: berthy ") {
				t.Fatalf("expected usage, one line per public command and a help hint, got %q", out)
			}
			for i, name := range publicCommands {
				fields := strings.Fields(lines[i+1])
				if len(fields) < 2 || fields[0] != name {
					t.Errorf("expected %s and a summary, got %q", name, lines[i+1])
				}
			}
			if hint := lines[len(lines)-1]; !strings.Contains(hint, "berthy help <command>") || !strings.Contains(hint, "berthy docs") {
				t.Errorf("missing help or manifest reference in %q", hint)
			}
		})
	}
}
