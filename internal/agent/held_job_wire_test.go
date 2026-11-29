package agent

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHeldJobResponseWire(t *testing.T) {
	f := newApprovalFixture(t, true, nil)
	w := f.call("POST", "/jobs/tick/run", apAgentDeploy, "")
	var held struct {
		ID string `json:"approval_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &held); err != nil || held.ID == "" {
		t.Fatalf("held job: %d %s %v", w.Code, w.Body.String(), err)
	}
	b, err := os.ReadFile(filepath.Join("..", "api", "testdata", "accepted-job-held.golden"))
	if err != nil {
		t.Fatal(err)
	}
	want := strings.ReplaceAll(string(b), "{{ID}}", held.ID)
	if w.Code != http.StatusAccepted || w.Header().Get("Berthy-Approval") != "pending" || w.Body.String() != want {
		t.Fatalf("held job: %d %v %q want %q", w.Code, w.Header(), w.Body.String(), want)
	}
}
