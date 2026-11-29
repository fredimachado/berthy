package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPlanResponseWire(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "api", "testdata", "plan-field-first.golden"))
	if err != nil {
		t.Fatal(err)
	}
	roles, err := planRoles(b)
	if err != nil || !slices.Equal(roles, []string{"web"}) {
		t.Fatalf("roles %v: %v", roles, err)
	}
	lines, rest := splitDiff(b)
	if !slices.Equal(lines, []string{"new app"}) || strings.Contains(string(rest), `"diff"`) {
		t.Fatalf("diff %v rest %s", lines, rest)
	}
}
