package tui

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcceptedResponseWire(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(strings.ReplaceAll(string(b), "{{ID}}", "0123456789abcdef0123456789abcdef"), "/environments/lab/", "/environments/prod/")
	}
	handler := func(body string, held bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if held {
				w.Header().Set("Berthy-Approval", "pending")
			}
			w.WriteHeader(202)
			fmt.Fprint(w, body)
		}
	}
	c, _ := agentServer(t, map[string]http.HandlerFunc{
		"/v1/projects/demo/environments/prod/prune":        handler(read("accepted-operation.golden"), false),
		"/v1/projects/demo/environments/prod/lock/acquire": handler(read("accepted-held.golden"), true),
		"/v1/projects/demo/environments/prod/lock/release": handler(read("accepted-held.golden"), false),
		"/v1/projects/demo/environments/prod/bad-held":     handler(strings.Replace(read("accepted-held.golden"), "0123456789abcdef0123456789abcdef", "", 1), false),
		"/v1/projects/demo/environments/prod/approvals":    jsonReply(read("approval-list-deploy.golden")),
	})
	op, ok := c.send(1, "prune", nil)().(sentMsg)
	if !ok || op.op != "0123456789abcdef0123456789abcdef" || !strings.HasSuffix(op.events, "/events") {
		t.Fatalf("operation %+v", op)
	}
	held, ok := c.send(1, "lock/acquire", nil)().(sentMsg)
	if !ok || held.held != "0123456789abcdef0123456789abcdef" || held.expires.IsZero() {
		t.Fatalf("held %+v", held)
	}
	withoutHeader, ok := c.send(1, "lock/release", nil)().(sentMsg)
	if !ok || withoutHeader.held != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("held without header %+v", withoutHeader)
	}
	invalid, ok := c.send(1, "bad-held", nil)().(actionErrMsg)
	if !ok || invalid.text != "invalid agent response" {
		t.Fatalf("empty held id %+v", invalid)
	}
	rows, ok := c.fetchApprovals()().(approvalsMsg)
	if !ok || len(rows.rows) != 1 || rows.rows[0].ID != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("rows %+v", rows)
	}
}
