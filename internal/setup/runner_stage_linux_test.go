package setup

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A stager killed after it took the whole moved state, while sudo runs, leaves no named copy of the state on disk: its EXIT
// trap never runs, so nothing may hold the state under a name at that point (review S6-F5).
func TestKilledDiskStagerLeavesNoNamedSnapshot(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	ready, hold := filepath.Join(dir, "ready"), filepath.Join(dir, "hold")
	for _, fifo := range []string{ready, hold} {
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The fake sudo says it runs, then waits on a FIFO nobody writes until the test kills the stager's process group.
	fake := "#!/bin/sh\necho running > " + shellQuote(ready) + "\nread x < " + shellQuote(hold) + "\n"
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := diskStageParent
	diskStageParent = t.TempDir()
	t.Cleanup(func() { diskStageParent = old })

	const snapshot = "moved-state-snapshot"
	cmd := exec.Command("sh", "-c", remoteCommand(true, diskStageParent, "cat >/dev/null"))
	cmd.Stdin = strings.NewReader(snapshot)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck // The group may be gone already; the test asserted what it needed.
		<-exited
	})
	// Opened read-write, the FIFO opens without a writer, so a stager that fails before sudo cannot block the test.
	r, err := os.OpenFile(ready, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	line := make(chan string, 1)
	go func() {
		s, _ := bufio.NewReader(r).ReadString('\n') //nolint:errcheck // An empty line fails the test below.
		line <- s
	}()
	select {
	case got := <-line:
		if got != "running\n" {
			t.Fatalf("the fake sudo said %q", got)
		}
	case err := <-exited:
		exited <- err
		t.Fatalf("the stager ended before sudo ran: %v", err)
	case <-time.After(time.Minute): // failure-only watchdog
		t.Fatal("the fake sudo never ran")
	}

	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	<-exited
	exited <- nil
	err = filepath.Walk(diskStageParent, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if path != diskStageParent {
			t.Errorf("the killed stager left %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
