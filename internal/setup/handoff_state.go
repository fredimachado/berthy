package setup

import (
	"encoding/json"
	"errors"
	"regexp"

	"kedgr/internal/state"
)

// handoffStateLine is the one JSON line `kedgr agent handoff-state` prints: what a target's state says of a move. It holds
// the token digests the agent configuration needs and never the handoff's completion, receipt or other sealed bytes.
type handoffStateLine struct {
	HasRow    bool                `json:"has_row"`
	Phase     string              `json:"phase"`
	Side      string              `json:"side"`
	Attempt   string              `json:"attempt"`
	Importing int                 `json:"importing"`
	Done      int                 `json:"done"`
	Purged    int                 `json:"purged"`
	Foreign   int                 `json:"foreign"`
	Tokens    []handoffStateToken `json:"tokens"`
	KeyID     string              `json:"key_id"`
}

type handoffStateToken struct {
	Name   string `json:"name"`
	Digest string `json:"digest"`
	Scope  string `json:"scope"`
	Agent  bool   `json:"agent"`
}

// EncodeHandoffState is the line `kedgr agent handoff-state` prints for p, ending in a newline.
func EncodeHandoffState(p state.HandoffProbe) ([]byte, error) {
	line := handoffStateLine{HasRow: p.HasRow, Importing: p.Importing, Done: p.Done, Purged: p.Purged, Foreign: p.Foreign,
		Tokens: []handoffStateToken{}, KeyID: p.KeyID}
	if p.HasRow {
		line.Phase, line.Side, line.Attempt = string(p.Handoff.Phase), string(p.Handoff.Side), p.Handoff.Attempt
	}
	for _, t := range p.Tokens {
		line.Tokens = append(line.Tokens, handoffStateToken{Name: t.Name, Digest: t.Digest, Scope: t.Scope, Agent: t.Agent})
	}
	b, err := json.Marshal(line)
	return append(b, '\n'), err
}

// moveAttempt is the grammar of a move attempt: 16 lowercase hex digits.
var moveAttempt = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidMoveAttempt reports whether s is a move attempt.
func ValidMoveAttempt(s string) bool { return moveAttempt.MatchString(s) }

// errHandoffState is any answer of the state helper that setup cannot read. It shows nothing of the answer.
var errHandoffState = errors.New("the server's state for this environment could not be read")

// decodeHandoffState reads the line EncodeHandoffState printed. Every field must be there, and a row's attempt must be
// one.
func decodeHandoffState(b []byte) (state.HandoffProbe, error) {
	var raw map[string]json.RawMessage
	if json.Unmarshal(b, &raw) != nil || len(raw) != 10 {
		return state.HandoffProbe{}, errHandoffState
	}
	var line handoffStateLine
	if json.Unmarshal(b, &line) != nil || line.Tokens == nil || line.Importing < 0 || line.Done < 0 || line.Purged < 0 || line.Foreign < 0 {
		return state.HandoffProbe{}, errHandoffState
	}
	if line.HasRow && !ValidMoveAttempt(line.Attempt) {
		return state.HandoffProbe{}, errHandoffState
	}
	p := state.HandoffProbe{HasRow: line.HasRow, Importing: line.Importing, Done: line.Done, Purged: line.Purged, Foreign: line.Foreign,
		KeyID: line.KeyID, Tokens: []state.FileToken{}}
	if line.HasRow {
		p.Handoff = state.Handoff{Phase: state.HandoffPhase(line.Phase), Side: state.HandoffSide(line.Side), Attempt: line.Attempt}
	}
	for _, t := range line.Tokens {
		p.Tokens = append(p.Tokens, state.FileToken{Name: t.Name, Digest: t.Digest, Scope: t.Scope, Agent: t.Agent})
	}
	return p, nil
}
