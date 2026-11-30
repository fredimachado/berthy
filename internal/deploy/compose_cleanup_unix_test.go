//go:build !windows

package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

func refuseComposeCleanup(t *testing.T, dir string) error {
	if os.Geteuid() == 0 {
		t.Skip("requires directory write permissions enforced against a non-root user")
	}
	parent := filepath.Dir(dir)
	if err := os.Chmod(parent, 0500); err != nil {
		return err
	}
	t.Cleanup(func() {
		if err := os.Chmod(parent, 0700); err != nil {
			t.Error(err)
		}
	})
	return nil
}
