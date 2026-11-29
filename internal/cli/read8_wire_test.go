package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemainingReadResponseWire(t *testing.T) {
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var out, errs bytes.Buffer
	if code := printAlertsTest(&out, &errs, read("read8-alerts.golden"), false); code != 1 || !strings.Contains(out.String(), "webhook: failed: webhook url secret missing") {
		t.Fatalf("alerts: %d %q %q", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := printChecks(&out, &errs, read("read8-checks.golden"), false, false); code != 0 || !strings.Contains(out.String(), "disk") || !strings.Contains(out.String(), "ready") {
		t.Fatalf("checks: %d %q %q", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := printChecks(&out, &errs, read("read8-cluster-checks.golden"), false, true); code != 0 || !strings.Contains(out.String(), "node") {
		t.Fatalf("cluster: %d %q %q", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := readStream(context.Background(), strings.NewReader(string(read("read8-log-done.golden"))), &out, &errs, false); code != 0 {
		t.Fatalf("log completion: %d %q %q", code, out.String(), errs.String())
	}

}
