package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// An agent's first start finds no cluster store yet: ReadServers answers no servers and no error, and creates nothing.
func TestReadServersStartsWithNoneOnAFreshStore(t *testing.T) {
	dir := t.TempDir()
	c := ClusterConfig{StateDir: filepath.Join(dir, "cluster"), KeyFile: filepath.Join(dir, "cluster.key")}
	if remotes, err := ReadServers(t.Context(), c); err != nil || remotes != nil {
		t.Fatalf("ReadServers = %+v, %v, want none", remotes, err)
	}
	if _, err := os.Lstat(c.StateDir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the state directory after ReadServers: %v, want none", err)
	}
}
