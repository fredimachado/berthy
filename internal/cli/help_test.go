package cli

import (
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/agentclient"
)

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
