//go:build windows

package deploy

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/windows"
)

func TestReplaceProjectDirKeepsTryingWhileAStagedFileIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &Controller{StateDir: t.TempDir()}
		stage, err := c.newComposeDir(".plan-")
		if err != nil {
			t.Fatal(err)
		}
		held := writeComposeFixture(t, stage)
		hold(t, held)
		checkHeldComposeReplacement(t, c, stage, "shop-test-db", held)
	})
}

func TestReplaceProjectDirKeepsTryingWhileAnOldFileIsHeld(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const project = "shop-test-db"
		c := &Controller{StateDir: t.TempDir()}
		stage, err := c.newComposeDir(".plan-")
		if err != nil {
			t.Fatal(err)
		}
		writeComposeFixture(t, stage)
		dir := c.composeDir(project)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		held := writeComposeFixture(t, dir)
		hold(t, held)
		checkHeldComposeReplacement(t, c, stage, project, held)
		if _, err := os.Stat(filepath.Join(c.composeRoot(), project+".next", "compose.yaml")); err != nil {
			t.Errorf("staged Compose file should have reached the next directory: %v", err)
		}
	})
}

func checkHeldComposeReplacement(t *testing.T, c *Controller, stage, project, held string) {
	t.Helper()
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := c.replaceProjectDir(stage, project)
		done <- err
	}()
	synctest.Wait()
	select {
	case err := <-done:
		t.Fatalf("replaceProjectDir returned before any retry: %v", err)
	default:
	}
	select {
	case err := <-done:
		if !errors.Is(err, errComposeFiles) {
			t.Fatalf("replaceProjectDir = %v, want %v", err, errComposeFiles)
		}
	case <-time.After(time.Minute):
		t.Fatal("replaceProjectDir did not finish")
	}
	if elapsed := time.Now().Sub(start); elapsed < 2*time.Second {
		t.Errorf("replaceProjectDir elapsed = %s, want at least 2s", elapsed)
	}
	if _, err := os.Stat(held); err != nil {
		t.Errorf("held Compose file should still exist: %v", err)
	}
}

func writeComposeFixture(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(path, []byte("services: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func hold(t *testing.T, path string) (release func()) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() {
		if err := windows.CloseHandle(handle); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(release)
	return release
}
