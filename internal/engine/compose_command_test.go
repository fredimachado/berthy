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
		{"a node's install check", ComposeValidate{}, []string{"config", "--quiet"}},
	} {
		if got := (ComposeRun{Command: tc.cmd}).Args(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.site, got, tc.want)
		}
	}
	// A run with no command, an up with no mode, a run without files that is not a down, or an install, which only a node
	// carries out, is refused.
	for _, bad := range []ComposeRun{{Project: "shop-db", Dir: t.TempDir()}, {Project: "shop-db", Dir: t.TempDir(), Command: ComposeUp{}}, {Project: "shop-db", Dir: t.TempDir(), Command: ComposeRestart{}, NoFiles: true},
		{Project: "shop-db", Dir: t.TempDir(), Command: ComposeInstall{}}} {
		if _, _, err := helperCompose().Run(t.Context(), bad); err == nil || err.Error() != "invalid compose command" {
			t.Errorf("%+v: %v, want invalid compose command", bad, err)
		}
	}
	// An install crosses the wire as its own kind and comes back as itself.
	if w, ok := WireCommand(ComposeInstall{}); !ok || w.Kind != "install" {
		t.Errorf("install's wire form: %+v %t", w, ok)
	} else if c, ok := CommandOfWire(w); !ok || c != (ComposeInstall{}) {
		t.Errorf("install from the wire: %#v %t", c, ok)
	}
}
