//go:build linux

package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The FIFO sends both PIDs only once the grandchild has started.
const processScript = `cat "$1" > /dev/null & echo "$$ $!" > "$0"; wait`

func TestPrepareCommandSetsGroupAndParentDeathSignal(t *testing.T) {
	cmd := exec.Command("true")
	prepareCommand(cmd)
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid || cmd.SysProcAttr.Pdeathsig != syscall.SIGKILL {
		t.Fatalf("process attributes %+v", cmd.SysProcAttr)
	}
}

func processFIFO(t *testing.T, dir, name string) (string, *os.File) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), path)
	t.Cleanup(func() { _ = f.Close() })
	return path, f
}

type processIDs struct {
	shell, grandchild int
	err               error
}

func readPids(t *testing.T, f *os.File) (int, int) {
	t.Helper()
	ready := make(chan processIDs, 1)
	go func() {
		var ids processIDs
		_, ids.err = fmt.Fscan(bufio.NewReader(f), &ids.shell, &ids.grandchild)
		ready <- ids
	}()
	select {
	case ids := <-ready:
		if ids.err != nil {
			t.Fatal(ids.err)
		}
		return ids.shell, ids.grandchild
	case <-time.After(30 * time.Second):
		_ = f.Close()
		<-ready
		t.Fatal("processes did not signal readiness")
		return 0, 0
	}
}

func processDescriptor(t *testing.T, pid int) int {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("open process %d: %v", pid, err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	return fd
}

func waitProcess(fd int) error {
	deadline := time.Now().Add(30 * time.Second)
	p := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errors.New("process exit timed out")
		}
		n, err := unix.Poll(p, int((remaining+time.Millisecond-1)/time.Millisecond))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n == 1 && p[0].Revents&unix.POLLIN != 0 {
			return nil
		}
		if n != 0 {
			return fmt.Errorf("unexpected process events: %v", p[0].Revents)
		}
	}
}

func waitGone(t *testing.T, fd, pid int, what string) {
	t.Helper()
	if err := waitProcess(fd); err != nil {
		t.Fatalf("%s (pid %d) did not exit: %v", what, pid, err)
	}
}

func cleanProcesses(t *testing.T, shellFD, grandchildFD int) {
	t.Helper()
	t.Cleanup(func() {
		_ = unix.PidfdSendSignal(shellFD, unix.SIGKILL, nil, 0)
		_ = unix.PidfdSendSignal(grandchildFD, unix.SIGKILL, nil, 0)
		if err := waitProcess(grandchildFD); err != nil {
			t.Errorf("grandchild cleanup: %v", err)
		}
	})
}

func TestComposeCancelKillsTheWholeProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile, ready := processFIFO(t, dir, "ready")
	hold, _ := processFIFO(t, dir, "hold")
	c := Compose{Command: []string{"sh", "-c", processScript, pidFile, hold}, Host: "unix:///run/docker.sock"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		_, _, err := c.Run(ctx, ComposeRun{Project: "shop-db", Dir: dir, Command: rawCommand{"wait"}})
		done <- err
	}()
	shell, grandchild := readPids(t, ready)
	shellFD, grandchildFD := processDescriptor(t, shell), processDescriptor(t, grandchild)
	cleanProcesses(t, shellFD, grandchildFD)
	cancel()
	select {
	case err := <-done:
		done <- err
		if err == nil {
			t.Fatal("cancelled run reported success")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	waitGone(t, shellFD, shell, "compose shell after cancel")
	waitGone(t, grandchildFD, grandchild, "grandchild after cancel")
}

// TestParentDeathHelper is the agent that TestComposeChildDiesWithItsParent starts and kills. It runs a Compose command
// and waits for it. It does nothing unless the sentinel argument is present.
func TestParentDeathHelper(t *testing.T) {
	at := -1
	for i, a := range os.Args {
		if a == "parent-death-helper" {
			at = i
			break
		}
	}
	if at < 0 || at+1 >= len(os.Args) {
		return
	}
	pidFile := os.Args[at+1]
	c := Compose{Command: []string{"sh", "-c", processScript, pidFile, filepath.Join(filepath.Dir(pidFile), "hold")}, Host: "unix:///run/docker.sock"}
	_, _, _ = c.Run(context.Background(), ComposeRun{Project: "shop-db", Dir: filepath.Dir(pidFile), Command: rawCommand{"wait"}})
	os.Exit(0)
}

func TestComposeChildDiesWithItsParent(t *testing.T) {
	dir := t.TempDir()
	pidFile, ready := processFIFO(t, dir, "ready")
	_, _ = processFIFO(t, dir, "hold")
	helper := exec.Command(os.Args[0], "-test.run=^TestParentDeathHelper$", "--", "parent-death-helper", pidFile)
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helper.Process.Kill(); _, _ = helper.Process.Wait() })
	shell, grandchild := readPids(t, ready)
	shellFD, grandchildFD := processDescriptor(t, shell), processDescriptor(t, grandchild)
	cleanProcesses(t, shellFD, grandchildFD)
	// The agent dies without any chance to clean up, as after SIGKILL or a crash.
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	helper.Wait()
	waitGone(t, shellFD, shell, "compose shell after its agent was killed")
}
