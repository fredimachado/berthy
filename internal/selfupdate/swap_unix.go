//go:build !windows

package selfupdate

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"kedgr/internal/fsretry"
)

func swap(target, temp, old string, mode fs.FileMode) error {
	if err := removeStale(old); err != nil {
		return err
	}
	copyPath, err := copyTargetAside(target, mode)
	if err != nil {
		return err
	}
	if err := rename(copyPath, old); err != nil {
		_ = fsretry.Remove(copyPath) //nolint:errcheck // The failed rename of the backup copy determines the error.
		return err
	}
	if err := rename(temp, target); err != nil {
		_ = fsretry.Remove(old) //nolint:errcheck // The failed target rename determines the error.
		return err
	}
	return nil
}

func copyTargetAside(target string, mode fs.FileMode) (string, error) {
	src, err := os.Open(target)
	if err != nil {
		return "", err
	}
	defer src.Close()

	dst, err := os.CreateTemp(filepath.Dir(target), ".kedgr-old-*")
	if err != nil {
		return "", err
	}
	dstPath := dst.Name()
	closed := false
	ok := false
	defer func() {
		if !closed {
			_ = dst.Close() //nolint:errcheck // The copy or sync error already determines the outcome.
		}
		if !ok {
			_ = fsretry.Remove(dstPath) //nolint:errcheck // The copy, sync, or chmod error already determines the outcome.
		}
	}()
	if _, err := io.Copy(dst, src); err != nil {
		return "", err
	}
	if err := dst.Sync(); err != nil {
		return "", err
	}
	closed = true
	if err := dst.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(dstPath, mode); err != nil {
		return "", err
	}
	ok = true
	return dstPath, nil
}
