//go:build linux

package setup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The configuration check answers present for any entry at the path and absent only when stat says there is none; any
// other stat failure fails the script, so ProbeCleanup never takes an unreadable path for an absent one.
func TestCleanupConfigScriptUnderSh(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "agent.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		path, want string
		fails      bool
	}{
		"present":     {file, "present\n", false},
		"absent":      {filepath.Join(dir, "absent.json"), "absent\n", false},
		"not a path":  {filepath.Join(file, "agent.json"), "", true},
		"a directory": {dir, "present\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			script := strings.ReplaceAll(cleanupConfigScript, configPath, shellQuote(tc.path))
			out, err := exec.Command("sh", "-c", script).Output()
			if tc.fails != (err != nil) || string(out) != tc.want {
				t.Fatalf("script answered %q, %v", out, err)
			}
		})
	}
}
