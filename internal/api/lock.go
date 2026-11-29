package api

import "time"

type LockRequest struct {
	DryRun  bool   `json:"dry_run"`
	Message string `json:"message"`
}

type LockPlan struct {
	Action          string `json:"action"`
	CurrentlyLocked bool   `json:"currently_locked"`
	Message         string `json:"message,omitempty"`
}

type OK struct {
	OK bool `json:"ok"`
}

type LockStatus struct {
	Acquired    *time.Time `json:"acquired,omitempty"`
	Holder      *string    `json:"holder,omitempty"`
	Locked      bool       `json:"locked"`
	OperationID *string    `json:"operation_id,omitempty"`
	Reason      *string    `json:"reason,omitempty"`
}
