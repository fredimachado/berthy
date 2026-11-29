package tui

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestControlRequestWire(t *testing.T) {
	var got string
	handler := func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		got = string(b)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
	c, _ := agentServer(t, map[string]http.HandlerFunc{
		"/v1/projects/demo/environments/prod/operations/op1/cancel": handler,
		"/v1/projects/demo/environments/prod/approvals/a1/reject":   handler,
	})
	fixture := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	c.cancelOperation(1, "op1")()
	if want := fixture("control-execute.json"); got != want {
		t.Fatalf("cancel: %q want %q", got, want)
	}
	for _, tc := range []struct{ reason, want string }{{"freeze", fixture("control-reject.json")}, {"", ""}} {
		o := &actionOverlay{c: c, kind: actReject, appr: approvalRow{ID: "a1"}, reason: tc.reason}
		cmds := o.run()().(tea.BatchMsg)
		cmds[1]()
		if got != tc.want {
			t.Fatalf("reject %q: %q want %q", tc.reason, got, tc.want)
		}
	}
}
