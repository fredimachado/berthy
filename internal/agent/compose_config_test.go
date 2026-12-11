package agent

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"kedgr/internal/engine"
	"kedgr/internal/state"
)

// TestAgentComposeHelperProcess is the configured Compose CLI of TestOpenDeploymentGivesBothTheConfiguredCompose. It runs
// only with the sentinel argument, and prints a marker and its arguments.
func TestAgentComposeHelperProcess(t *testing.T) {
	at := slices.Index(os.Args, "agent-compose-sentinel")
	if at < 0 {
		return
	}
	os.Stdout.WriteString("configured compose " + strings.Join(os.Args[at+1:], " ")) //nolint:errcheck // The test reads the output.
	os.Exit(0)
}

// The agent builds one Compose from compose_command and gives it to its deploy controller and to its engine's own Host,
// so a Compose command for an app on the agent's server runs the configured CLI whichever runs it (4d).
func TestOpenDeploymentGivesBothTheConfiguredCompose(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := state.CopyTestDatabase(dir); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Project: "demo", Environment: "lab", StateDir: dir, KeyFile: key,
		ComposeCommand: []string{os.Args[0], "-test.run=^TestAgentComposeHelperProcess$", "--", "agent-compose-sentinel"}}
	e := engine.New(filepath.Join(dir, "docker.sock"), "a", nil)
	d, err := OpenDeployment(cfg, e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Store.Close() })
	host, err := e.Hosts().Host(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	run := engine.ComposeRun{Project: "demo-lab-web", Dir: t.TempDir(), Command: engine.ComposePS{}}
	fromHost, _, err := host.RunCompose(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	fromController, _, err := d.Compose.Run(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(fromHost), "configured compose -p demo-lab-web") || string(fromHost) != string(fromController) {
		t.Fatalf("the engine's Host ran %q and the controller %q, want the configured Compose alike", fromHost, fromController)
	}
}
