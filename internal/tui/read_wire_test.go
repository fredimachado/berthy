package tui

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/api"
)

func TestReadResponseWire(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		s := strings.ReplaceAll(string(b), "{{SUCCESS}}", "op1")
		return strings.ReplaceAll(s, "{{FAIL}}", "op2")
	}
	c, _ := agentServer(t, map[string]http.HandlerFunc{
		"/v1/projects/demo/environments/prod/history/api": jsonReply(read("history-read.golden")),
	})
	history, ok := c.fetchHistory("api")().(historyMsg)
	if !ok || len(history.rows) != 2 || history.rows[0].Reason != "role web failed" || history.rows[1].Digest != "sha256:wire" {
		t.Fatalf("history: %+v", history)
	}
	stream := read("events-read.golden")
	_, terminal, ok := strings.Cut(stream, "event: terminal\ndata: ")
	if !ok {
		t.Fatal("missing terminal frame")
	}
	terminal, _, _ = strings.Cut(terminal, "\n")
	var result api.TerminalEvent
	if err := json.Unmarshal([]byte(terminal), &result); err != nil {
		t.Fatal(err)
	}
	done, err := c.doneMsg(1, result)
	if err != nil || done.state != "failed" || done.reason != "role web failed" {
		t.Fatalf("terminal: %+v %v", done, err)
	}
	if text := eventText("verify", `{"check":"network","role":"web","status":"ok","step":"ready"}`); text != "ready" {
		t.Fatalf("verify: %q", text)
	}
}
