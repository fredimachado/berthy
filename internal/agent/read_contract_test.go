package agent

import (
	"berthy/internal/api"
	"berthy/internal/state"
	"testing"
)

func TestReadSharedContracts(t *testing.T) {
	var _ func(state.Operation) api.Operation = publicOperation //nolint:staticcheck // The explicit signature checks the wire contract.
	var _ func(state.Release) api.HistoryEntry = publicRelease  //nolint:staticcheck // The explicit signature checks the wire contract.
	_ = api.TerminalEvent{}
	_ = api.OperationOutput{}
	_ = api.Diagnostics{}
	_ = api.AppliedRelease{}
	_ = api.AuditEntry{}
	_ = api.WaitResult{}
}
