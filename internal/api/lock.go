package api

import "time"

type LockRequest struct {
	DryRun  bool   `json:"dry_run"`
	Message string `json:"message"`
	// Lease names the deploy run whose lease a lock release ends, instead of a manual lock. Lock acquire refuses it.
	Lease string `json:"lease,omitempty"`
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
	// Run is the progress of the deploy of every app whose lease is the lock; absent for any other lock.
	Run *LockRun `json:"run,omitempty"`
}

// LockRun is the progress of a deploy of every app: how many apps it deploys and how many operations of it ended.
type LockRun struct {
	Apps int `json:"apps"`
	Done int `json:"done"`
}

// ValidLease reports whether s can name a deploy run lease: the id of the run's first operation, 32 lowercase hex characters.
func ValidLease(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}
