package engine

import (
	"slices"
	"testing"
)

// rawCommand is a test's own Compose arguments, for the helper process that stands in for the Compose CLI.
type rawCommand []string

func (r rawCommand) composeArgs() []string { return r }

// Each typed Compose command sends exactly the arguments its call site sent as a literal list before the types (4d first
// commit), so the commands Kedgr runs are byte-identical.
func TestComposeCommandArgs(t *testing.T) {
	for _, tc := range []struct {
		site string
		cmd  ComposeCommand
		want []string
	}{
		{"compose.go config reads (planner, compare, restore, handoff)", ComposeConfig{}, []string{"config", "--format", "json", "--no-env-resolution"}},
		{"compose.go project hash", ComposeHash{}, []string{"config", "--hash", "*"}},
		{"compose_refs.go service hashes", ComposeHash{Services: []string{"reader", "writer"}}, []string{"config", "--hash", "reader,writer"}},
		{"compose.go up", ComposeUp{Mode: UpReplace}, []string{"up", "-d", "--remove-orphans"}},
		{"compose.go guarded up", ComposeUp{Mode: UpGuarded}, []string{"up", "-d", "--no-recreate", "--remove-orphans=false"}},
		{"compose.go handoff up", ComposeUp{Mode: UpHandoff, Services: []string{"db", "-x"}}, []string{"up", "-d", "--no-deps", "--pull", "never", "--remove-orphans=false", "--no-recreate", "--", "db", "-x"}},
		{"compose.go restart", ComposeRestart{}, []string{"restart"}},
		{"compose.go and handoff_finish.go ps", ComposePS{}, []string{"ps", "--all", "--no-trunc", "--format", "json"}},
		{"remove.go down", ComposeDown{}, []string{"down", "--remove-orphans"}},
		{"remove.go down with volumes", ComposeDown{Volumes: true}, []string{"down", "--remove-orphans", "--volumes"}},
	} {
		if got := (ComposeRun{Command: tc.cmd}).Args(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.site, got, tc.want)
		}
	}
	// A run with no command, an up with no mode, or a run without files that is not a down is refused.
	for _, bad := range []ComposeRun{{Project: "shop-db", Dir: t.TempDir()}, {Project: "shop-db", Dir: t.TempDir(), Command: ComposeUp{}}, {Project: "shop-db", Dir: t.TempDir(), Command: ComposeRestart{}, NoFiles: true}} {
		if _, _, err := helperCompose().Run(t.Context(), bad); err == nil || err.Error() != "invalid compose command" {
			t.Errorf("%+v: %v, want invalid compose command", bad, err)
		}
	}
}
