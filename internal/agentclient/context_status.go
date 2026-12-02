package agentclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"berthy/internal/api"
)

// ErrLastOperationUnknown means the bounded audit window holds entries but none names an operation.
var ErrLastOperationUnknown = errors.New("last operation unavailable")

// ContextStatus is what one configured pair's own agent says about it.
type ContextStatus struct {
	Apps    []api.App // meaningful only when AppsErr is nil
	AppsErr error
	// Operation is the newest operation the environment audit names. Nil with a nil OperationErr means the audit is empty.
	Operation    *api.Operation
	OperationErr error
}

// DecodeApps reads an apps answer: a JSON array whose every row has a complete reference.
func DecodeApps(data []byte) ([]api.App, error) {
	var apps []api.App
	if json.Unmarshal(data, &apps) != nil || apps == nil {
		return nil, ErrInvalidResponse
	}
	for _, app := range apps {
		if !app.Ref.Complete() {
			return nil, ErrInvalidResponse
		}
	}
	return apps, nil
}

// ReadContextStatus checks the agent's identity for t, then reads its apps and latest operation using t's prefix and token.
// Apps and operation errors are reported separately in the result.
func ReadContextStatus(ctx context.Context, c *http.Client, t *Target) (ContextStatus, error) {
	if err := CheckContext(ctx, c, t); err != nil {
		return ContextStatus{}, err
	}
	var s ContextStatus
	s.Apps, s.AppsErr = readApps(ctx, c, t)
	s.Operation, s.OperationErr = latestOperation(ctx, c, t)
	return s, nil
}

func readApps(ctx context.Context, c *http.Client, t *Target) ([]api.App, error) {
	data, status, err := Do(ctx, c, t.Base, t.Prefix, t.Token, http.MethodGet, "apps", "", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &HTTPStatusError{Status: status}
	}
	return DecodeApps(data)
}

func latestOperation(ctx context.Context, c *http.Client, t *Target) (*api.Operation, error) {
	data, status, err := Do(ctx, c, t.Base, t.Prefix, t.Token, http.MethodGet, "audit", "", nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &HTTPStatusError{Status: status}
	}
	var entries []api.AuditEntry
	if json.Unmarshal(data, &entries) != nil || entries == nil {
		return nil, ErrInvalidResponse
	}
	if len(entries) == 0 {
		return nil, nil
	}
	for _, entry := range entries { // The agent returns the audit window newest first.
		if entry.OperationID == "" {
			continue
		}
		op, result, err := ReadOperation(ctx, c, t, entry.OperationID)
		if err != nil {
			return nil, err
		}
		if result.Status != http.StatusOK {
			return nil, &HTTPStatusError{Status: result.Status}
		}
		if op.ID != entry.OperationID {
			return nil, ErrInvalidResponse
		}
		return &op, nil
	}
	return nil, ErrLastOperationUnknown
}
