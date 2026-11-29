package mcp

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestoreRequestWire(t *testing.T) {
	want, err := os.ReadFile(filepath.Join("..", "api", "testdata", "restore-volume.json"))
	if err != nil {
		t.Fatal(err)
	}
	agent, u := newFakeAgent(t)
	agent.on("POST", "restore", 200, `{}`)
	cs := connect(t, testConfig(u, t.TempDir()))
	okResult(t, call(t, cs, "execute_resource_command", map[string]any{"command": "restore", "backup_key": "demo/lab/api/uploads/uploads/20261116T120000Z-1.tar.gz", "into_volume": "restored-1", "dry_run": true}))
	req := agent.only(t)
	id, _ := req.Body["request_id"].(string)
	if _, err := hex.DecodeString(id); err != nil || len(id) != 32 {
		t.Fatalf("invalid request ID %q", id)
	}
	expected := strings.Replace(string(want), `"request_id":"r"`, `"request_id":"`+id+`"`, 1)
	if req.RawBody != expected {
		t.Fatalf("body %q want %q", req.RawBody, expected)
	}
}
