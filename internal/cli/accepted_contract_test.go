package cli

import (
	"encoding/json"
	"testing"

	"berthy/internal/api"
)

func TestPromotionResponseProtectsSharedIdentities(t *testing.T) {
	for _, value := range []any{
		api.ApprovalHeld{ID: "source-secret"},
		api.OperationAccepted{OperationID: "source-secret"},
		api.OperationAccepted{EventsURL: "source-secret"},
	} {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := safePromotionResponse(b, "source-secret"); err == nil {
			t.Fatalf("accepted secret identity in %s", b)
		}
	}
}
