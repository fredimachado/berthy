package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcceptedResponseWire(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return []byte(strings.ReplaceAll(string(b), "{{ID}}", "0123456789abcdef0123456789abcdef"))
	}
	var out, errout bytes.Buffer
	code, held := reportHeldMarkers(read("accepted-held.golden"), &out, &errout, false, nil)
	if !held || code != exitHeld || !strings.Contains(out.String(), "held for approval: 0123456789abcdef0123456789abcdef") || !strings.Contains(out.String(), "lock acquire") {
		t.Fatalf("held=%v code=%d out=%q err=%q", held, code, out.String(), errout.String())
	}
	out.Reset()
	errout.Reset()
	if code := printApprovals(&out, &errout, read("approval-list-deploy.golden"), false, false); code != 0 || !strings.Contains(out.String(), "0123456789abcdef0123456789abcdef") || !strings.Contains(out.String(), "lock acquire") {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errout.String())
	}
}
