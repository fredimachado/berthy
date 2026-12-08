package setup

import (
	"reflect"
	"strings"
	"testing"

	"kedgr/internal/state"
)

// Setup reads back exactly what handoff-state prints, and refuses a line that misses a field or carries a malformed
// attempt; the refusal shows nothing of the line.
func TestHandoffStateLineRoundTrip(t *testing.T) {
	p := state.HandoffProbe{HasRow: true, Handoff: state.Handoff{Phase: state.HandoffParked, Side: state.HandoffTarget, Attempt: "00112233445566ff"},
		Importing: 1, Done: 2, Purged: 3, Foreign: 4, KeyID: "c42f09266aabacab",
		Tokens: []state.FileToken{{Name: "alice", Digest: strings.Repeat("d", 64), Scope: "admin"}, {Name: "claude", Digest: strings.Repeat("e", 64), Scope: "deploy", Agent: true}}}
	line, err := EncodeHandoffState(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeHandoffState(line)
	if err != nil || !reflect.DeepEqual(got, p) {
		t.Fatalf("decoded %+v %v, want %+v", got, err, p)
	}
	empty, err := EncodeHandoffState(state.HandoffProbe{KeyID: "c42f09266aabacab"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := decodeHandoffState(empty); err != nil || got.HasRow || got.Tokens == nil {
		t.Fatalf("no move: %+v %v", got, err)
	}
	for _, bad := range []string{
		"",
		"not json",
		strings.Replace(string(line), `"foreign":4,`, "", 1),
		strings.Replace(string(line), `"attempt":"00112233445566ff"`, `"attempt":"0011"`, 1),
		strings.Replace(string(line), `"tokens":[`, `"tokens":null,"x":[`, 1),
		strings.Replace(string(line), `"done":2`, `"done":-2`, 1),
		// Each decision field by its exact name, never null, never twice (review S6-F3).
		strings.Replace(string(line), `"done":2`, `"other":2`, 1),
		strings.Replace(string(line), `"done":2`, `"Done":2`, 1),
		strings.Replace(string(line), `"done":2`, `"done":null`, 1),
		strings.Replace(string(line), `"importing":1`, `"importing":null`, 1),
		strings.Replace(string(line), `"has_row":true`, `"has_row":null`, 1),
		strings.Replace(string(line), `"phase":"parked"`, `"phase":null`, 1),
		strings.Replace(string(line), `"key_id":"c42f09266aabacab"`, `"key_id":null`, 1),
		strings.Replace(string(line), `"agent":true`, `"agent":null`, 1),
		strings.Replace(string(line), `"agent":true`, `"name":"x"`, 1),
		strings.Replace(string(line), `"scope":"deploy",`, ``, 1),
		strings.Replace(string(line), `"purged":3`, `"done":2,"purged":3`, 1),
		strings.Replace(string(line), `"name":"alice"`, `"name":"alice","name":"bob"`, 1),
		// A row's key ID follows the key-ID grammar (review S7-F4).
		strings.Replace(string(line), `"key_id":"c42f09266aabacab"`, `"key_id":""`, 1),
		strings.Replace(string(line), `"key_id":"c42f09266aabacab"`, `"key_id":"C42F09266AABACAB"`, 1),
		strings.Replace(string(line), `"key_id":"c42f09266aabacab"`, `"key_id":"c42f0926"`, 1),
	} {
		if _, err := decodeHandoffState([]byte(bad)); err != errHandoffState {
			t.Errorf("decoded %q: %v, want the fixed refusal", bad, err)
		}
	}
}
