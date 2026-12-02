package api

import "time"

type DryRunRequest struct {
	DryRun bool `json:"dry_run"`
}
type ResolveRequest struct {
	DryRun bool   `json:"dry_run"`
	Reason string `json:"reason"`
}
type RejectRequest struct {
	Reason string `json:"reason"`
}
type TokenCreateRequest struct {
	Agent   bool   `json:"agent"`
	DryRun  bool   `json:"dry_run"`
	Expires string `json:"expires,omitempty"`
	Name    string `json:"name"`
	Scope   string `json:"scope"`
}
type TokenInfo struct {
	Name     string     `json:"name"`
	Scope    string     `json:"scope"`
	Agent    bool       `json:"agent"`
	Origin   string     `json:"origin"`
	Created  *time.Time `json:"created,omitempty"`
	Expires  *time.Time `json:"expires,omitempty"`
	LastUsed *time.Time `json:"last_used,omitempty"`
}

// CallerInfo answers GET whoami: the scope and agent mark of the token the request carries. It names nothing that identifies
// the token.
type CallerInfo struct {
	Scope string `json:"scope"`
	Agent bool   `json:"agent"`
}

type TokenCreateResult struct {
	Action  string     `json:"action,omitempty"`
	Agent   bool       `json:"agent"`
	Expires *time.Time `json:"expires,omitempty"`
	Name    string     `json:"name"`
	Scope   string     `json:"scope"`
	Token   string     `json:"token,omitempty"`
}
type TokenRevokePlan struct {
	Action string `json:"action"`
	Agent  bool   `json:"agent"`
	Name   string `json:"name"`
	Scope  string `json:"scope"`
}
type TokenRevoked struct {
	Name string `json:"name"`
	OK   bool   `json:"ok"`
}

// CancelPlan is what a cancel does, or would do: the operation, and whether the cancel is accepted. A cancel that is not
// accepted says why.
type CancelPlan struct {
	OperationID string `json:"operation_id"`
	Kind        string `json:"kind"`
	App         string `json:"app,omitempty"`
	Accepted    bool   `json:"accepted"`
	Reason      string `json:"reason,omitempty"`
}

// RecoveryStep is the public view of a journaled step; specs and receipts are never included.
type RecoveryStep struct {
	Ordinal   int    `json:"ordinal"`
	Kind      string `json:"kind"`
	Role      string `json:"role,omitempty"`
	Name      string `json:"name,omitempty"`
	ServiceID string `json:"service_id,omitempty"`
	Phase     string `json:"phase,omitempty"`
}

// RecoveryReport is what an administrator sees about an operation stuck in recovery, before and after resolving it.
type RecoveryReport struct {
	OperationID  string         `json:"operation_id"`
	Kind         string         `json:"kind"`
	App          string         `json:"app"`
	Error        string         `json:"error"`
	SchemaBefore string         `json:"schema_before,omitempty"`
	SchemaAfter  string         `json:"schema_after,omitempty"`
	Steps        []RecoveryStep `json:"steps"`
	Resolved     bool           `json:"resolved"`
}
