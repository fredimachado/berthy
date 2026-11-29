package mcp

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemainingReadResponseWire(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	agent, u := newFakeAgent(t)
	agent.on("GET", "apps", http.StatusOK, read("read8-apps.golden"))
	agent.on("GET", "doctor", http.StatusOK, read("read8-doctor.golden"))
	agent.on("GET", "apps/api/logs", http.StatusOK, read("read8-logs.golden"))
	cs := connect(t, testConfig(u, t.TempDir()))
	doctor := okResult(t, call(t, cs, "doctor", nil))
	if !strings.HasPrefix(text(t, doctor), "0 of 1 checks failing") {
		t.Fatalf("doctor: %s", text(t, doctor))
	}
	apps := okResult(t, call(t, cs, "list_resources", nil))
	if !strings.HasPrefix(text(t, apps), "1 resource: api\n") {
		t.Fatalf("apps: %s", text(t, apps))
	}
	logs := okResult(t, call(t, cs, "list_console_logs", map[string]any{"resource_name": "api"}))
	if got := text(t, logs); !strings.Contains(got, "2026-01-02T03:04:05.1200Z [web/slot1 stdout] ready") || !strings.Contains(got, "legacy timestamp [db/slot2 stderr] legacy") {
		t.Fatalf("logs: %s", got)
	}
}
