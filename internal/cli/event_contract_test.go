package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"berthy/internal/agentclient"
)

func TestEventReaderUsesRolloutAndStepContracts(t *testing.T) {
	var out bytes.Buffer
	progress := &progressLine{out: &out, enabled: true}
	r := watchRender{cmd: "deploy", out: &out, errout: &out, progress: progress, started: map[string]bool{}, ready: map[string]bool{}, finals: map[string]bool{}}
	r.accept(agentclient.OperationEvent{ID: 1, Kind: "rollout", Data: json.RawMessage(`{"role":"web","status":"ready"}`)})
	if r.progress.label != "deploying 1 ready of 1 started" {
		t.Fatalf("rollout progress: %q", r.progress.label)
	}
	r.cmd = "remove"
	r.accept(agentclient.OperationEvent{ID: 2, Kind: "step", Data: json.RawMessage(`{"step":"removed service"}`)})
	if !strings.Contains(out.String(), "removed service") {
		t.Fatalf("step: %q", out.String())
	}
}
