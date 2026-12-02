package api

import (
	"encoding/json"
	"time"
)

type OperationAccepted struct {
	EventsURL   string `json:"events_url"`
	OperationID string `json:"operation_id"`
	// Lease is the deploy run lease this admission holds; absent outside a run.
	Lease string `json:"lease,omitempty"`
}
type ApprovalHeld struct {
	ID      string          `json:"approval_id"`
	Expires time.Time       `json:"expires"`
	Plan    json.RawMessage `json:"plan"`
}

// ApprovalInfo omits the request, which can hold a secret value.
type ApprovalInfo struct {
	ID        string          `json:"id"`
	Actor     string          `json:"actor"`
	Kind      string          `json:"kind"`
	Summary   string          `json:"summary"`
	Plan      json.RawMessage `json:"plan,omitempty"`
	Created   time.Time       `json:"created"`
	Expires   time.Time       `json:"expires"`
	Status    string          `json:"status"`
	DecidedBy string          `json:"decided_by,omitempty"`
	DecidedAt *time.Time      `json:"decided_at,omitempty"`
	Result    string          `json:"result,omitempty"`
}
type ApprovalRejected struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}
type ActionPlan struct {
	Action string `json:"action"`
	Target string `json:"target,omitempty"`
}
type JobStarted struct {
	RunID int64 `json:"run_id"`
}
type BackupStarted struct {
	RunID int64 `json:"backup_run_id"`
}
type StateBackupStarted struct {
	RunID int64 `json:"state_backup_run_id"`
}
type JobCancelled struct {
	Accepted bool   `json:"accepted"`
	Job      string `json:"job"`
}
