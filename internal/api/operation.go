package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"time"
)

type Operation struct {
	ID           string    `json:"id"`
	State        string    `json:"state"`
	Kind         string    `json:"kind"`
	App          string    `json:"app"`
	Commit       string    `json:"commit"`
	Started      time.Time `json:"started"`
	Error        string    `json:"error,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	SchemaBefore string    `json:"schema_before,omitempty"`
	SchemaAfter  string    `json:"schema_after,omitempty"`
}
type OperationOutput struct {
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
}
type TerminalEvent struct {
	Status    string    `json:"status"`
	Operation Operation `json:"operation"`
}
type Diagnostics struct {
	OperationID string            `json:"operation_id"`
	Reason      string            `json:"reason"`
	Diagnostics []json.RawMessage `json:"diagnostics"`
}
type HealthProbe struct {
	Start    time.Time `json:"start"`
	ExitCode int       `json:"exit_code"`
	Output   string    `json:"output,omitempty"`
}
type Diagnostic struct {
	Kind        string        `json:"kind"`
	Name        string        `json:"name"`
	Role        string        `json:"role,omitempty"`
	Index       int           `json:"index,omitempty"`
	TaskID      string        `json:"task_id,omitempty"`
	Server      string        `json:"server,omitempty"`
	Container   string        `json:"container,omitempty"`
	State       string        `json:"state,omitempty"`
	Error       string        `json:"error,omitempty"`
	ExitCode    *int          `json:"exit_code,omitempty"`
	OOMKilled   bool          `json:"oom_killed,omitempty"`
	Attempts    int           `json:"attempts,omitempty"`
	GaveUpAfter int           `json:"gave_up_after,omitempty"`
	Health      string        `json:"health,omitempty"`
	HealthLog   []HealthProbe `json:"health_log,omitempty"`
	Logs        string        `json:"logs,omitempty"`
	Truncated   bool          `json:"truncated,omitempty"`
	Captured    time.Time     `json:"captured"`
}
type HistoryEntry struct {
	App          string    `json:"app"`
	Commit       string    `json:"commit"`
	Created      time.Time `json:"created"`
	Digest       string    `json:"digest,omitempty"`
	ID           int64     `json:"id,omitempty"`
	Kind         string    `json:"kind,omitempty"`
	Modified     bool      `json:"modified,omitempty"`
	OperationID  string    `json:"operation_id,omitempty"`
	Reason       string    `json:"reason,omitempty"`
	SchemaAfter  string    `json:"schema_after,omitempty"`
	SchemaBefore string    `json:"schema_before,omitempty"`
	State        string    `json:"state,omitempty"`
	Tag          string    `json:"tag,omitempty"`
}

// MarshalJSON retains an empty digest on release rows and omits it on failed operations.
func (h HistoryEntry) MarshalJSON() ([]byte, error) {
	type plain HistoryEntry
	b, err := json.Marshal(plain(h))
	if err != nil {
		return nil, err
	}
	if h.State != "" || (h.ID != 0 && h.Digest != "") {
		return b, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	typ := reflect.TypeFor[HistoryEntry]()
	name := func(field string) string {
		f, _ := typ.FieldByName(field)
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		return key
	}
	if h.Digest == "" {
		fields[name("Digest")] = json.RawMessage(`""`)
	}
	if h.ID == 0 {
		fields[name("ID")] = json.RawMessage(`0`)
	}
	return json.Marshal(fields)
}

type AppliedRelease struct {
	Digest string `json:"digest"`
	ID     int64  `json:"id"`
	Tag    string `json:"tag,omitempty"`
}
type AuditEntry struct {
	Action      string    `json:"action"`
	ActorID     string    `json:"actor_id"`
	ActorName   string    `json:"actor_name"`
	OperationID string    `json:"operation_id"`
	Outcome     string    `json:"outcome"`
	Remote      string    `json:"remote"`
	Tag         string    `json:"tag,omitempty"`
	Time        time.Time `json:"time"`
}
type WaitResult struct {
	Status string `json:"status"`
}
type EmptyEvent struct{}
type StepEvent struct {
	Step string `json:"step"`
}
type ReasonEvent struct {
	Reason string `json:"reason"`
}
type ExitCodeEvent struct {
	ExitCode int `json:"exit_code"`
}
type RolloutEvent struct {
	Role   string `json:"role"`
	Status string `json:"status"`
}
type VerifyEvent struct {
	Check  string `json:"check"`
	Role   string `json:"role"`
	Status string `json:"status"`
	Step   string `json:"step"`
}
type OutcomeEvent struct {
	Reason string `json:"reason"`
	State  string `json:"state"`
}

// LegacyEvent is the display fallback for older operation event payloads.
type LegacyEvent struct {
	Message string `json:"message"`
	Detail  string `json:"detail"`
	Name    string `json:"name"`
}
