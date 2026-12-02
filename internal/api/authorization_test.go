package api

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestAuthorizationAnswerShape(t *testing.T) {
	b, err := json.Marshal(AuthorizationAnswer{Decision: DecisionAllowed, Reason: "", Caller: CallerInfo{Scope: "deploy", Agent: false}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"decision":"allowed","reason":"","caller":{"scope":"deploy","agent":false}}`; string(b) != want {
		t.Errorf("answer = %s, want %s", b, want)
	}
	// An allowed answer still carries its empty reason, so a reader can tell it from an answer without one.
	if !bytes.Contains(b, []byte(`"reason":""`)) {
		t.Errorf("answer %s has no empty reason", b)
	}
}
