package setup

import (
	"encoding/json"
	"errors"
	"regexp"

	"kedgr/internal/state"
	"kedgr/internal/strictjson"
)

// handoffStateLine is the one JSON line `kedgr agent handoff-state` prints: what a target's state says of a move. It holds
// the token digests the agent configuration needs and never the handoff's completion, receipt or other sealed bytes.
// Every member is a pointer so that the decoder can tell a missing or null member from a zero (review S6-F3).
type handoffStateLine struct {
	HasRow    *bool                `json:"has_row"`
	Phase     *string              `json:"phase"`
	Side      *string              `json:"side"`
	Attempt   *string              `json:"attempt"`
	Importing *int                 `json:"importing"`
	Done      *int                 `json:"done"`
	Purged    *int                 `json:"purged"`
	Foreign   *int                 `json:"foreign"`
	Tokens    *[]handoffStateToken `json:"tokens"`
	KeyID     *string              `json:"key_id"`
}

type handoffStateToken struct {
	Name   *string `json:"name"`
	Digest *string `json:"digest"`
	Scope  *string `json:"scope"`
	Agent  *bool   `json:"agent"`
}

func ref[T any](v T) *T { return &v }

// EncodeHandoffState is the line `kedgr agent handoff-state` prints for p, ending in a newline.
func EncodeHandoffState(p state.HandoffProbe) ([]byte, error) {
	var phase, side, attempt string
	if p.HasRow {
		phase, side, attempt = string(p.Handoff.Phase), string(p.Handoff.Side), p.Handoff.Attempt
	}
	tokens := []handoffStateToken{}
	for _, t := range p.Tokens {
		tokens = append(tokens, handoffStateToken{Name: ref(t.Name), Digest: ref(t.Digest), Scope: ref(t.Scope), Agent: ref(t.Agent)})
	}
	line := handoffStateLine{HasRow: ref(p.HasRow), Phase: &phase, Side: &side, Attempt: &attempt, Importing: ref(p.Importing),
		Done: ref(p.Done), Purged: ref(p.Purged), Foreign: ref(p.Foreign), Tokens: &tokens, KeyID: ref(p.KeyID)}
	b, err := json.Marshal(line)
	return append(b, '\n'), err
}

// moveAttempt is the grammar of a move attempt: 16 lowercase hex digits.
var moveAttempt = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidMoveAttempt reports whether s is a move attempt.
func ValidMoveAttempt(s string) bool { return moveAttempt.MatchString(s) }

// ValidKeyID reports whether s is a state key's public ID, as an agent reports it.
func ValidKeyID(s string) bool { return keyIDPattern.MatchString(s) }

// errHandoffState is any answer of the state helper that setup cannot read. It shows nothing of the answer.
var errHandoffState = errors.New("the server's state for this environment could not be read")

// decodeHandoffState reads the line EncodeHandoffState printed: one object whose members are named exactly, each present
// once and none null, with counts that are not negative, and on a row an attempt and a key ID that follow their grammars
// (review S6-F3, S7-F4).
func decodeHandoffState(b []byte) (state.HandoffProbe, error) {
	var line handoffStateLine
	if strictjson.Unmarshal(b, &line) != nil || line.HasRow == nil || line.Phase == nil || line.Side == nil || line.Attempt == nil ||
		line.Importing == nil || line.Done == nil || line.Purged == nil || line.Foreign == nil || line.Tokens == nil || *line.Tokens == nil ||
		line.KeyID == nil {
		return state.HandoffProbe{}, errHandoffState
	}
	if *line.Importing < 0 || *line.Done < 0 || *line.Purged < 0 || *line.Foreign < 0 ||
		*line.HasRow && (!ValidMoveAttempt(*line.Attempt) || !keyIDPattern.MatchString(*line.KeyID)) {
		return state.HandoffProbe{}, errHandoffState
	}
	p := state.HandoffProbe{HasRow: *line.HasRow, Importing: *line.Importing, Done: *line.Done, Purged: *line.Purged, Foreign: *line.Foreign,
		KeyID: *line.KeyID, Tokens: []state.FileToken{}}
	if p.HasRow {
		p.Handoff = state.Handoff{Phase: state.HandoffPhase(*line.Phase), Side: state.HandoffSide(*line.Side), Attempt: *line.Attempt}
	}
	for _, t := range *line.Tokens {
		if t.Name == nil || t.Digest == nil || t.Scope == nil || t.Agent == nil {
			return state.HandoffProbe{}, errHandoffState
		}
		p.Tokens = append(p.Tokens, state.FileToken{Name: *t.Name, Digest: *t.Digest, Scope: *t.Scope, Agent: *t.Agent})
	}
	return p, nil
}
