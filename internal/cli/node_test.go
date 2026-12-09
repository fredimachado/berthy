package cli

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"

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
