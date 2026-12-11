package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	registerNodeID = "abcdefghijklmnopqrstuvwxy"
	registerDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// registerServerFake answers the server-register maintenance script with answer, and everything else as agentFake does.
type registerServerFake struct {
	*agentFake
	answer Result
	err    error
}

func (f registerServerFake) Run(ctx context.Context, script string, stdin io.Reader) (Result, error) {
	res, err := f.agentFake.Run(ctx, script, stdin)
	if strings.Contains(script, " agent server-register ") || strings.Contains(script, " agent server-unregister ") {
		return f.answer, f.err
	}
	return res, err
}

// RegisterServer stops the agent, registers the server as the agent user, starts the agent again, and returns the digest
// line the writer printed.
func TestRegisterServerReadsTheDigest(t *testing.T) {
	server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86)), answer: Result{Stdout: []byte("sha256:" + registerDigest + "\n")}}
	digest, err := RegisterServer(context.Background(), server, registerNodeID, netip.MustParseAddrPort("10.0.0.5:7711"))
	if err != nil || digest != registerDigest {
		t.Fatalf("RegisterServer = %q, %v", digest, err)
	}
	c, ok := server.find(" agent server-register ")
	if !ok || len(c.stdin) != 0 {
		t.Fatal("RegisterServer did not send the writer without input")
	}
	for _, want := range []string{"systemctl stop kedgr", "setpriv --reuid=kedgr --regid=kedgr --init-groups " + binPath + " agent server-register " + registerNodeID + " '10.0.0.5:7711' </dev/null 2>/dev/null;",
		"systemctl start kedgr", "agent setup-probe health"} {
		if !strings.Contains(c.script, want) {
			t.Errorf("the maintenance script lacks %q", want)
		}
	}
}

// Each exit status gets its fixed text, and no error carries what the writer printed.
func TestRegisterServerReportsEachOutcome(t *testing.T) {
	printed := []byte("sha256:" + registerDigest + "\n")
	for _, tc := range []struct {
		name   string
		answer Result
		err    error
		want   string
	}{
		{"stop failed", Result{Code: 21}, nil, "could not stop kedgr.service; the server was not registered"},
		{"write failed", Result{Code: 22}, nil, "the server was not registered; kedgr.service is running"},
		{"start failed after the write", Result{Code: 23, Stdout: printed}, nil, "the server was registered, but kedgr.service did not come up"},
		{"write and start failed", Result{Code: 24}, nil, "the server was not registered and kedgr.service did not come up"},
		{"stopped before the write", Result{Code: 25}, nil, "kedgr.service stopped before the server could be registered"},
		{"other status", Result{Code: 1, Stdout: printed}, nil, "could not confirm the server registration or service startup"},
		{"transport", Result{}, errors.New("ssh: " + registerDigest), "could not confirm the server registration or service startup"},
		{"no digest", Result{}, nil, "the server was registered, but its token digest could not be read"},
		{"no prefix", Result{Stdout: []byte(registerDigest + "\n")}, nil, "the server was registered, but its token digest could not be read"},
		{"no newline", Result{Stdout: printed[:len(printed)-1]}, nil, "the server was registered, but its token digest could not be read"},
		{"two lines", Result{Stdout: append(append([]byte{}, printed...), printed...)}, nil, "the server was registered, but its token digest could not be read"},
		{"uppercase", Result{Stdout: []byte("sha256:" + strings.ToUpper(registerDigest) + "\n")}, nil, "the server was registered, but its token digest could not be read"},
		{"short", Result{Stdout: []byte("sha256:" + registerDigest[1:] + "\n")}, nil, "the server was registered, but its token digest could not be read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86)), answer: tc.answer, err: tc.err}
			digest, err := RegisterServer(context.Background(), server, registerNodeID, netip.MustParseAddrPort("10.0.0.5:7711"))
			if digest != "" || err == nil || err.Error() != tc.want {
				t.Fatalf("RegisterServer = %q, %v, want %q", digest, err, tc.want)
			}
		})
	}
}

// RegisterServer refuses a malformed node ID or address before it connects.
func TestRegisterServerChecksItsArgumentsFirst(t *testing.T) {
	for _, tc := range []struct {
		node    string
		address netip.AddrPort
	}{
		{strings.ToUpper(registerNodeID), netip.MustParseAddrPort("10.0.0.5:7711")},
		{registerNodeID[:24], netip.MustParseAddrPort("10.0.0.5:7711")},
		{"", netip.MustParseAddrPort("10.0.0.5:7711")},
		{registerNodeID, netip.AddrPort{}},
		{registerNodeID, netip.MustParseAddrPort("0.0.0.0:7711")},
		{registerNodeID, netip.MustParseAddrPort("203.0.113.5:7711")},
		{registerNodeID, netip.MustParseAddrPort("10.0.0.5:0")},
		{registerNodeID, netip.MustParseAddrPort("[ff02::1]:7711")},
	} {
		server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86))}
		_, err := RegisterServer(context.Background(), server, tc.node, tc.address)
		if err == nil || err.Error() != "the server needs a Swarm node ID and a private ADDRESS:PORT" || len(server.calls) != 0 {
			t.Errorf("%q %v: %v after %d calls", tc.node, tc.address, err, len(server.calls))
		}
	}
}

// Without a cluster store in the live configuration, RegisterServer stops before the service.
func TestRegisterServerRefusesMissingCluster(t *testing.T) {
	server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86))}
	server.config = configWithoutCluster(t, server.config)
	_, err := RegisterServer(context.Background(), server, registerNodeID, netip.MustParseAddrPort("10.0.0.5:7711"))
	if err == nil || err.Error() != missingClusterError || !server.ran("cat "+configPath) {
		t.Fatalf("RegisterServer returned %v, want the live config refusal", err)
	}
	if server.ran("systemctl stop kedgr") {
		t.Fatal("RegisterServer sent a service stop command")
	}
}

func TestUnregisterServerRunsTheMaintenanceScript(t *testing.T) {
	server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86)), answer: Result{Code: 0}}
	if err := UnregisterServer(context.Background(), server, registerNodeID); err != nil {
		t.Fatalf("UnregisterServer: %v", err)
	}
	c, ok := server.find(" agent server-unregister ")
	if !ok || len(c.stdin) != 0 {
		t.Fatal("UnregisterServer did not send the writer without input")
	}
	for _, want := range []string{"systemctl stop kedgr", probeAsAgent + binPath + " agent server-unregister " + registerNodeID + " </dev/null >/dev/null 2>&1;",
		"systemctl start kedgr", "agent setup-probe health"} {
		if !strings.Contains(c.script, want) {
			t.Errorf("the maintenance script lacks %q", want)
		}
	}
}

func TestUnregisterServerReportsEachOutcome(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  Result
		err     error
		want    string
		outcome UnregisterOutcome
	}{
		{"stop failed", Result{Code: 21}, nil, "could not stop kedgr.service; the server was not unregistered", UnregisterNotRemoved},
		{"write failed", Result{Code: 22}, nil, "the server was not unregistered; kedgr.service is running", UnregisterNotRemoved},
		{"start failed after the write", Result{Code: 23}, nil, "the server was unregistered, but kedgr.service did not come up", UnregisterRestartFailed},
		{"write and start failed", Result{Code: 24}, nil, "the server was not unregistered and kedgr.service did not come up", UnregisterNotRemoved},
		{"stopped before the write", Result{Code: 25}, nil, "kedgr.service stopped before the server could be unregistered", UnregisterNotRemoved},
		{"other status", Result{Code: 1}, nil, "could not confirm the server removal or service startup", UnregisterUnconfirmed},
		{"transport", Result{}, errors.New("ssh failed"), "could not confirm the server removal or service startup", UnregisterUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86)), answer: tc.answer, err: tc.err}
			err := UnregisterServer(context.Background(), server, registerNodeID)
			var ue *UnregisterError
			if err == nil || err.Error() != tc.want || !errors.As(err, &ue) || ue.Outcome != tc.outcome {
				t.Fatalf("UnregisterServer = %v (outcome %v), want %q (%v)", err, ue, tc.want, tc.outcome)
			}
		})
	}
}

func TestUnregisterServerChecksItsArgumentFirst(t *testing.T) {
	for _, node := range []string{"", registerNodeID[:24], strings.ToUpper(registerNodeID)} {
		server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86))}
		err := UnregisterServer(context.Background(), server, node)
		if err == nil || err.Error() != "the server needs a Swarm node ID" || len(server.calls) != 0 {
			t.Errorf("%q: %v after %d calls", node, err, len(server.calls))
		}
	}
}

// The maintenance script passes the writer's digest line, and nothing else, to its standard output, and restores the
// service in the same order as the cluster credential writer.
func TestRegisterServerScriptPrintsOnlyTheDigest(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs the maintenance script in sh")
	}
	server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86)), answer: Result{Stdout: []byte("sha256:" + registerDigest + "\n")}}
	if _, err := RegisterServer(context.Background(), server, registerNodeID, netip.MustParseAddrPort("10.0.0.5:7711")); err != nil {
		t.Fatal(err)
	}
	c, _ := server.find(" agent server-register ")
	for _, tc := range []struct {
		name       string
		write      int
		code       int
		trace, out string
	}{
		{"registered", 0, 0, "stop\nwrite\nstart\nhealth\n", "sha256:" + registerDigest + "\n"},
		{"write failed", 1, 22, "stop\nwrite\nstart\nhealth\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "service-trace")
			prelude := fmt.Sprintf(`
systemctl() {
  case "$1" in
    is-active) return 0 ;;
    stop) echo stop >> "$TRACE"; echo stopped ;;
    start) echo start >> "$TRACE"; echo started ;;
    show) echo active ;;
    *) return 1 ;;
  esac
}
setpriv() {
  case "$6" in
    server-register) echo write >> "$TRACE"; echo noise >&2; [ %d -eq 0 ] && echo "sha256:%s"; return %d ;;
    setup-probe) echo health >> "$TRACE"; echo probed; return 0 ;;
    *) return 1 ;;
  esac
}
date() { echo 0; }
sleep() { exit 99; }
`, tc.write, registerDigest, tc.write)
			cmd := exec.Command("sh", "-c", prelude+strings.ReplaceAll(c.script, "test -x "+binPath, ":"))
			cmd.Env = append(os.Environ(), "TRACE="+trace)
			var stdout, stderr strings.Builder
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err := cmd.Run()
			code := 0
			if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			got, readErr := os.ReadFile(trace)
			if code != tc.code || stdout.String() != tc.out || stderr.Len() != 0 || readErr != nil || string(got) != tc.trace {
				t.Fatalf("exit %d, stdout %q, stderr %q, trace %q (%v)", code, stdout.String(), stderr.String(), got, readErr)
			}
		})
	}
}

// server-register keeps the agent user's supplementary groups so it can query Docker for the local node ID;
// setup-cluster-secret and server-unregister touch only SQLite and drop supplementary groups.
func TestClusterWriterPrivilegeFlags(t *testing.T) {
	t.Run("server-register keeps supplementary groups", func(t *testing.T) {
		server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86)), answer: Result{Stdout: []byte("sha256:" + registerDigest + "\n")}}
		if _, err := RegisterServer(context.Background(), server, registerNodeID, netip.MustParseAddrPort("10.0.0.5:7711")); err != nil {
			t.Fatalf("RegisterServer: %v", err)
		}
		c, ok := server.find(" agent server-register ")
		if !ok {
			t.Fatal("RegisterServer did not send server-register")
		}
		want := "setpriv --reuid=kedgr --regid=kedgr --init-groups " + binPath + " agent server-register "
		if !strings.Contains(c.script, want) {
			t.Errorf("server-register script lacks %q:\n%s", want, c.script)
		}
		forbid := "--clear-groups " + binPath + " agent server-register "
		if strings.Contains(c.script, forbid) {
			t.Errorf("server-register script must not drop groups (%q):\n%s", forbid, c.script)
		}
	})
	t.Run("setup-cluster-secret drops supplementary groups", func(t *testing.T) {
		server := setUpAgent(t, elfFile(t, emX86))
		if err := SetClusterSecret(context.Background(), server, "TELEGRAM_TOKEN", []byte("fixture-value")); err != nil {
			t.Fatalf("SetClusterSecret: %v", err)
		}
		c, ok := server.find(" agent setup-cluster-secret ")
		if !ok {
			t.Fatal("SetClusterSecret did not send setup-cluster-secret")
		}
		want := "setpriv --reuid=kedgr --regid=kedgr --clear-groups " + binPath + " agent setup-cluster-secret "
		if !strings.Contains(c.script, want) {
			t.Errorf("setup-cluster-secret script lacks %q:\n%s", want, c.script)
		}
		if strings.Contains(c.script, "--init-groups") {
			t.Errorf("setup-cluster-secret script must not use --init-groups:\n%s", c.script)
		}
	})
	t.Run("server-unregister drops supplementary groups", func(t *testing.T) {
		server := registerServerFake{agentFake: setUpAgent(t, elfFile(t, emX86)), answer: Result{Code: 0}}
		if err := UnregisterServer(context.Background(), server, registerNodeID); err != nil {
			t.Fatalf("UnregisterServer: %v", err)
		}
		c, ok := server.find(" agent server-unregister ")
		if !ok {
			t.Fatal("UnregisterServer did not send server-unregister")
		}
		want := "setpriv --reuid=kedgr --regid=kedgr --clear-groups " + binPath + " agent server-unregister "
		if !strings.Contains(c.script, want) {
			t.Errorf("server-unregister script lacks %q:\n%s", want, c.script)
		}
		if strings.Contains(c.script, "--init-groups") {
			t.Errorf("server-unregister script must not use --init-groups:\n%s", c.script)
		}
	})
}
