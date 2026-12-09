package setup

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/scope"
)

func TestEnvironmentDirsReportsNonDirectoryEntries(t *testing.T) {
	id := scope.ID{Project: "alpha", Environment: "dev"}
	project := projectDir(id.Project)
	env := project + "/dev"
	for _, tc := range []struct {
		name   string
		create func(t *testing.T, path string) error
	}{
		{"symlink", func(t *testing.T, path string) error { return os.Symlink(t.TempDir(), path) }},
		{"dangling symlink", func(t *testing.T, path string) error { return os.Symlink(filepath.Join(t.TempDir(), "missing"), path) }},
		{"regular file", func(_ *testing.T, path string) error { return os.WriteFile(path, []byte("keep"), 0o600) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			entry := filepath.Join(root, "dev")
			if err := tc.create(t, entry); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(entry)
			if err != nil {
				t.Fatal(err)
			}
			// Keep path selection intact, then confine the generated shell command to the fixture.
			loop := "for dir in " + shellQuote(env) + " " + shellQuote(project) + "; do\n"
			fixtureLoop := "for dir in " + shellQuote(entry) + " " + shellQuote(root) + "; do\n"
			s := &Session{
				removal: &removal{ID: id, StateDir: env + "/state", KeyFile: env + "/key", Activated: true},
				R: funcRunner{run: func(script string, stdin io.Reader) Result {
					if strings.Count(script, loop) != 1 {
						t.Fatalf("unexpected directory loop in script: %s", script)
					}
					res, err := (shRunner{bin: root}).Run(t.Context(), strings.Replace(script, loop, fixtureLoop, 1), stdin)
					if err != nil {
						t.Fatal(err)
					}
					return res
				}},
			}
			status, detail, err := removeEnvironmentDirsStep(t.Context(), s)
			want := "kept " + env + " because it could not be removed; kept " + project + " because it is not empty"
			if status != StatusOK || detail != want || err != nil {
				t.Errorf("status %q, detail %q, error %v, want ok and %q", status, detail, err, want)
			}
			after, err := os.Lstat(entry)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("fixture entry changed: %v", err)
			}
		})
	}
}
