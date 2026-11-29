package mcp

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPlanResponseWire(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "api", "testdata", "plan-field-first.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := withChanges("preview", b), "preview\nchanges of api:\n  new app"; got != want {
		t.Fatalf("summary %q want %q", got, want)
	}
}
