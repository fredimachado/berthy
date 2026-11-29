package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcceptedResponseWire(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "api", "testdata", "accepted-held.golden"))
	if err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(string(b), "{{ID}}", "0123456789abcdef0123456789abcdef")
	agent, u := newFakeAgent(t)
	agent.onFunc("POST", "restart", func(request) reply {
		return reply{Status: 202, Header: map[string]string{"Berthy-Approval": "pending"}, Body: body}
	})
	cs := connect(t, testConfig(u, t.TempDir()))
	res := okResult(t, call(t, cs, "execute_resource_command", map[string]any{"command": "restart", "resource_name": "api"}))
	got := structured(t, res)
	if got["approval_id"] != "0123456789abcdef0123456789abcdef" || got["status"] != "held for approval" {
		t.Fatalf("result %+v", got)
	}
}
