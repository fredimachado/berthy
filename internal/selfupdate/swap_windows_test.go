//go:build windows

package selfupdate

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"kedgr/internal/selfupdate/selfupdatetest"
)

func startWaitingBinary(t *testing.T, binPath string) {
	t.Helper()
	cmd := exec.Command(binPath)
	cmd.Env = append(os.Environ(), "KEDGR_SELFUPDATE_HELPER=wait")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("StdinPipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		t.Fatalf("start %s: %v", binPath, err)
	}

	readyCh := make(chan error, 1)
	go func() {
		line, readErr := bufio.NewReader(stdout).ReadString('\n')
		if readErr != nil {
			readyCh <- readErr
			return
		}
		if strings.TrimSpace(line) != "ready" {
			readyCh <- fmt.Errorf("unexpected ready line %q", line)
			return
		}
		readyCh <- nil
	}()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			_ = stdin.Close()
			if waitErr := cmd.Wait(); waitErr != nil {
				_ = cmd.Process.Kill()
			}
		})
	}
	t.Cleanup(stop)

	watchdog := time.NewTimer(30 * time.Second)
	defer watchdog.Stop()
	select {
	case readyErr := <-readyCh:
		if readyErr != nil {
			stop()
			t.Fatalf("waiting for %s ready line: %v", binPath, readyErr)
		}
	case <-watchdog.C:
		_ = cmd.Process.Kill()
		stop()
		<-readyCh
		t.Fatalf("timed out waiting for %s ready line", binPath)
	}
}

func TestRunningBinaryIsReplaced(t *testing.T) {
	served := testBinaryBytes(t)
	running := append(bytes.Clone(served), []byte("running-target-marker")...)
	if bytesSHA256(running) == bytesSHA256(served) {
		t.Fatal("test fixture error: running and served hashes match")
	}

	dir := t.TempDir()
	target := installTestTarget(t, dir, targetName(), running, 0o755)
	startWaitingBinary(t, target)

	site := selfupdatetest.NewSite(t)
	site.Latest = "v2.1.0"
	site.Publish("v2.1.0", AssetName(runtime.GOOS, runtime.GOARCH), served)
	t.Setenv("KEDGR_SELFUPDATE_HELPER", "v2.1.0")

	res, err := Run(context.Background(), baseConfig(site, target, "v2.0.0"), Request{})
	if err != nil {
		t.Fatalf("Run = %v", err)
	}
	if res.Status != StatusUpdated {
		t.Fatalf("Status = %s, want updated", res.Status)
	}
	if got := fileSHA256(t, target); got != bytesSHA256(served) {
		t.Fatalf("target hash = %s, want %s", got, bytesSHA256(served))
	}
	if got := fileSHA256(t, target+".old"); got != bytesSHA256(running) {
		t.Fatalf(".old hash = %s, want %s", got, bytesSHA256(running))
	}
	for _, name := range dirNames(t, dir) {
		if strings.HasPrefix(name, ".kedgr-update-") {
			t.Fatalf("leftover temp file %q in %s", name, dir)
		}
	}
}

func TestRunningOldRefuses(t *testing.T) {
	served := testBinaryBytes(t)
	prev := append(bytes.Clone(served), []byte("prev-target-marker")...)
	runningOld := append(bytes.Clone(served), []byte("running-old-marker")...)
	if bytesSHA256(prev) == bytesSHA256(served) {
		t.Fatal("test fixture error: installed and served hashes match")
	}

	dir := t.TempDir()
	target := installTestTarget(t, dir, targetName(), prev, 0o755)
	oldPath := installTestTarget(t, dir, targetName()+".old", runningOld, 0o755)
	beforeHash := fileSHA256(t, target)
	startWaitingBinary(t, oldPath)

	site := selfupdatetest.NewSite(t)
	site.Latest = "v2.1.0"
	site.Publish("v2.1.0", AssetName(runtime.GOOS, runtime.GOARCH), served)
	t.Setenv("KEDGR_SELFUPDATE_HELPER", "v2.1.0")

	_, err := Run(context.Background(), baseConfig(site, target, "v2.0.0"), Request{})
	want := "the previous binary " + oldPath + " could not be removed: stop any running kedgr (for example kedgr mcp or kedgr ui) and run kedgr update again"
	assertRefusal(t, err, want)
	if got := fileSHA256(t, target); got != beforeHash {
		t.Fatalf("target hash changed: %s != %s", got, beforeHash)
	}
	if _, err := os.Lstat(oldPath); errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("running .old disappeared")
	}
	for _, name := range dirNames(t, dir) {
		if strings.HasPrefix(name, ".kedgr-update-") {
			t.Fatalf("leftover temp file %q in %s", name, dir)
		}
	}
}

func TestSwapRollbackFailureRefusesWithR15(t *testing.T) {
	served := testBinaryBytes(t)
	prev := []byte("previous kedgr binary")
	if bytesSHA256(prev) == bytesSHA256(served) {
		t.Fatal("test fixture error: installed and served hashes match")
	}

	dir := t.TempDir()
	target := installTestTarget(t, dir, targetName(), prev, 0o755)
	resolvedTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	wantOld := resolvedTarget + ".old"

	origRename := rename
	calls := 0
	rename = func(oldpath, newpath string) error {
		calls++
		if calls >= 2 {
			return fmt.Errorf("simulated rename failure %d", calls)
		}
		return origRename(oldpath, newpath)
	}
	t.Cleanup(func() { rename = origRename })

	site := selfupdatetest.NewSite(t)
	site.Latest = "v2.1.0"
	site.Publish("v2.1.0", AssetName(runtime.GOOS, runtime.GOARCH), served)
	t.Setenv("KEDGR_SELFUPDATE_HELPER", "v2.1.0")

	_, err = Run(context.Background(), baseConfig(site, target, "v2.0.0"), Request{})
	want := "the update stopped between two renames: " + resolvedTarget + " is missing and the previous binary is at " + wantOld + "; rename it back by hand"
	assertRefusal(t, err, want)
	if _, err := os.Lstat(resolvedTarget); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("target still exists after double rename failure: %v", err)
	}
	gotOld, err := os.ReadFile(wantOld)
	if err != nil || !bytes.Equal(gotOld, prev) {
		t.Fatalf(".old = (%q, %v), want %q", gotOld, err, prev)
	}
	for _, name := range dirNames(t, dir) {
		if strings.HasPrefix(name, ".kedgr-update-") {
			t.Fatalf("leftover temp file %q in %s", name, dir)
		}
	}
}
