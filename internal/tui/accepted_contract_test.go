package tui

import (
	"encoding/json"
	"testing"

	"kedgr/internal/api"
)

func TestHeldMarkerUsesSharedContract(t *testing.T) {
	b, err := json.Marshal(api.ApprovalHeld{})
	if err != nil {
		t.Fatal(err)
	}
	if !hasApprovalMarker(b) {
		t.Fatalf("missing held marker in %s", b)
	}
}
