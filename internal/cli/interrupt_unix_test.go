//go:build unix

package cli

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const interruptChild = "BERTHY_TEST_INTERRUPT_CHILD"

func newInterruptChild(t *testing.T, test, server string, args ...string) *exec.Cmd {
	t.Helper()
	config := filepath.Join(t.TempDir(), "config.json")
	data := fmt.Sprintf(`{"projects":{"demo":{"environments":{"dev":{"url":%q,"token_env":"BERTHY_TEST_TOKEN"}}}}}`, server)
	if err := os.WriteFile(config, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	child := exec.Command(os.Args[0], append([]string{"-test.run=^" + test + "$", "--"}, append(args, "-e", "dev", "--project", "demo", "--config", config)...)...)
	child.Env = append(os.Environ(), interruptChild+"=1", "BERTHY_TEST_TOKEN=fixture-token", "BERTHY_TOKEN_STORE=none")
	return child
}

func runInterruptChild() {
	signal.Reset(syscall.SIGINT)
	for i, arg := range os.Args {
		if arg == "--" {
			os.Exit(Run(os.Args[i+1:], os.Stdout, os.Stderr))
		}
	}
	os.Exit(2)
}

func stopInterruptChild(t *testing.T, child *exec.Cmd) {
	t.Helper()
	if child.ProcessState == nil {
		_ = child.Process.Kill()
		_ = child.Wait()
	}
}

func requireInterruptExit(t *testing.T, child *exec.Cmd, release func()) {
	t.Helper()
	if err := child.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	err := waitForSignalChild(t, child, release, "child did not exit on SIGINT")
	if child.ProcessState.ExitCode() != 130 {
		t.Errorf("native exit=%d (%v), want 130", child.ProcessState.ExitCode(), err)
	}
}

func TestPSInterruptExits130(t *testing.T) {
	if os.Getenv(interruptChild) == "1" {
		runInterruptChild()
	}
	for _, mode := range []string{"text", "json"} {
		for _, phase := range []string{"headers", "body"} {
			t.Run(mode+"/"+phase, func(t *testing.T) {
				arrived := make(chan struct{}, 1)
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method != http.MethodGet || r.URL.Path != "/v1/projects/demo/environments/dev/apps" {
						t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
						http.Error(w, "unexpected request", http.StatusBadRequest)
						return
					}
					if phase == "body" {
						w.WriteHeader(http.StatusOK)
						w.(http.Flusher).Flush()
					}
					arrived <- struct{}{}
					select {
					case <-release:
					case <-r.Context().Done():
					}
				}))
				defer server.Close()
				defer unblock()
				args := []string{"ps"}
				if mode == "json" {
					args = append(args, "--json")
				}
				child := newInterruptChild(t, "TestPSInterruptExits130", server.URL, args...)
				var out, errs bytes.Buffer
				child.Stdout, child.Stderr = &out, &errs
				if err := child.Start(); err != nil {
					t.Fatal(err)
				}
				defer stopInterruptChild(t, child)
				select {
				case <-arrived:
				case <-time.After(30 * time.Second):
					t.Fatal("child did not request apps")
				}
				requireInterruptExit(t, child, unblock)
				if out.Len() != 0 || errs.Len() != 0 {
					t.Errorf("interrupted ps: stdout=%q stderr=%q", out.String(), errs.String())
				}
			})
		}
	}
}

func TestMCPSignalExit(t *testing.T) {
	if os.Getenv(interruptChild) == "1" {
		signal.Reset(syscall.SIGHUP)
		runInterruptChild()
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) { testMCPSignalExit(t, sig) })
	}
}

func testMCPSignalExit(t *testing.T, sig syscall.Signal) {
	t.Helper()
	child := newInterruptChild(t, "TestMCPSignalExit", "http://127.0.0.1:1", "mcp")
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	var errs bytes.Buffer
	child.Stderr = &errs
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer stopInterruptChild(t, child)
	ready := make(chan string, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		ready <- line
	}()
	defer func() { _ = stdout.Close(); <-readDone }()
	if _, err := io.WriteString(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"v1"}}}`+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-ready:
		if !strings.Contains(line, `"serverInfo"`) {
			t.Fatalf("MCP did not initialize: %q", line)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("MCP did not answer initialize")
	}
	release := func() { _ = stdin.Close() }
	if sig == syscall.SIGINT {
		requireInterruptExit(t, child, release)
	} else {
		if err := child.Process.Signal(sig); err != nil {
			t.Fatal(err)
		}
		err := waitForSignalChild(t, child, release, "MCP did not exit on SIGHUP")
		status := child.ProcessState.Sys().(syscall.WaitStatus)
		if !status.Signaled() || status.Signal() != sig {
			t.Errorf("MCP wait status=%v exit=%d (%v), want termination by SIGHUP", status, child.ProcessState.ExitCode(), err)
		}
	}
	want := "berthy mcp offers read tools only: cannot verify the token: agent connection failed at 127.0.0.1:1: connection refused\n"
	if errs.String() != want {
		t.Errorf("interrupted MCP: stderr=%q, want %q", errs.String(), want)
	}
}
