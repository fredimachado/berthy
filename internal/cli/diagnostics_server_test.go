package cli

import (
	"bytes"
	"strings"
	"testing"
)

// A task diagnostic names the server that ran the task on its header line.
func TestDiagnosticsPrintTheTasksServer(t *testing.T) {
	body := `{"operation_id":"op1","reason":"failed","diagnostics":[{"kind":"task","name":"api-web","role":"web","task_id":"t1","server":"b","state":"failed","captured":"2026-01-01T00:00:00Z"}]}`
	var out, errout bytes.Buffer
	if code := printDiagnostics(&out, &errout, []byte(body)); code != 0 || !strings.Contains(out.String(), "[1] task web (api-web) server b\n") {
		t.Fatalf("exit %d, output %q, stderr %q", code, out.String(), errout.String())
	}
}
