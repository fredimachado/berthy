package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIngressStatusHandlerWire(t *testing.T) {
	f := newApprovalFixture(t, false, nil)
	w := f.call("GET", "/ingress/status", apReadToken, "")
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	want, err := os.ReadFile(filepath.Join("..", "api", "testdata", "read8-ingress-status.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if w.Body.String() != string(want) {
		t.Fatalf("body %q want %q", w.Body.String(), want)
	}
}
