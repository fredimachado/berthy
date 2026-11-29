package setup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadResponseWire(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "api", "testdata", "read8-doctor.golden"))
	if err != nil {
		t.Fatal(err)
	}
	checks, err := parseChecks(body)
	if err != nil || len(checks) != 1 || checks[0].Name != "agent" || checks[0].Detail != "v1" {
		t.Fatalf("doctor: %+v %v", checks, err)
	}
}
