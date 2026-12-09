package cli

import (
	"bytes"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"kedgr/internal/node"
	"kedgr/internal/nodeproto"
)

// TestNodeCommandUsage checks that every malformed kedgr node line exits 2 with the usage line before any file is read:
// each names a file that does not exist, which would otherwise fail with exit 1.
func TestNodeCommandUsage(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	for _, args := range [][]string{
		{"node"},
		{"node", "x"},
		{"node", "--config"},
		{"node", "--", "x"},
		{"node", "--config", "--"},
		{"node", "--config", ""},
		{"node", "--config", missing, "x"},
		{"node", "--config", missing, "--", "x"},
		{"node", "--config", missing, "--config", missing},
		{"node", "x", "--config", missing},
		{"node", "--listen", "10.0.0.5:7711", "--config", missing},
		// A help flag does not excuse the rest of the line.
		{"node", "--help", "--", "extra"},
		{"node", "extra", "--help"},
		{"node", "-h", "x"},
		{"node", "--help", "--config"},
		{"node", "--config", missing, "--help", "x"},
		{"node", "--help", "--config", missing, "--config", missing},
	} {
		code, out, errs := runCLI(args...)
		if code != 2 || out != "" || errs != "usage: kedgr node --config PATH\n" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}

	code, out, errs := runCLI("node", "--config", missing)
	if runtime.GOOS != "linux" {
		if code != 1 || out != "" || errs != "node requires Linux\n" {
			t.Errorf("on %s: exit %d, stdout %q, stderr %q", runtime.GOOS, code, out, errs)
		}
		return
	}
	if code != 1 || out != "" || !strings.Contains(errs, "missing.json") {
		t.Errorf("a missing file: exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

// TestNodeCommandHelp checks that a well-formed kedgr node line with a help flag, and kedgr help node, print the command's
// help, whose synopsis shows --config PATH as required.
func TestNodeCommandHelp(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.json")
	for _, args := range [][]string{
		{"node", "--help"},
		{"node", "-h"},
		{"node", "--config", missing, "--help"},
		{"node", "-h", "--config", missing},
		{"help", "node"},
	} {
		code, out, errs := runCLI(args...)
		first, _, _ := strings.Cut(out, "\n")
		if code != 0 || first != "usage: kedgr node --config PATH" || !strings.Contains(out, "--config") || errs != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
}

// TestShippedAllowlistIsValid keeps kedgr node's "node: invalid route table" exit unreachable in a release.
func TestShippedAllowlistIsValid(t *testing.T) {
	if _, err := nodeproto.NewAllowlist(nodeproto.Routes); err != nil {
		t.Fatal(err)
	}
}

// writeProject writes dir with a compose.yaml and, when committed, the commit marker.
func writeProject(t *testing.T, dir string, committed bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if committed {
		if err := os.WriteFile(filepath.Join(dir, nodeproto.ComposeCommitMarker), []byte("committed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// nodeFile is a node file that listens on listen.
func nodeFile(listen string) node.File {
	return node.File{Listen: listen, DockerSocket: node.DefaultDockerSocket, TokenDigest: nodeproto.TokenDigest([]byte("node-test-token"))}
}

// A node started on an address another node serves stops before it touches the Compose root: the serving node's
// in-progress candidate and the P.prev it replaces stay as they are (4d review r3 F16).
func TestNodeOnAnOccupiedAddressLeavesTheComposeRoot(t *testing.T) {
	serving, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer serving.Close()
	root := t.TempDir()
	writeProject(t, filepath.Join(root, "shop"), false)
	writeProject(t, filepath.Join(root, "shop.prev"), true)
	allow, err := nodeproto.NewAllowlist(nodeproto.Routes)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if code := serveNode(nodeFile(serving.Addr().String()), allow, root, slog.New(slog.NewTextHandler(&log, nil))); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, log.String())
	}
	if _, err := os.Stat(filepath.Join(root, "shop", "compose.yaml")); err != nil {
		t.Errorf("the serving node's candidate is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "shop.prev", nodeproto.ComposeCommitMarker)); err != nil {
		t.Errorf("the serving node's P.prev is gone: %v", err)
	}
}

// A node whose Compose root cannot be recovered stops with a fixed line, and closes its listener before it does.
func TestNodeThatCannotRecoverItsComposeRootClosesItsListener(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "root")
	if err := os.WriteFile(root, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	allow, err := nodeproto.NewAllowlist(nodeproto.Routes)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	if code := serveNode(nodeFile(addr), allow, root, slog.New(slog.NewTextHandler(&log, nil))); code != 1 || !strings.Contains(log.String(), "node cannot recover its Compose root") {
		t.Fatalf("exit %d, log %q; want 1 and the fixed line", code, log.String())
	}
	again, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("the listener stayed open: %v", err)
	}
	again.Close() //nolint:errcheck // The test only needed to bind it.
}
