package tui

import (
	"errors"
	"net"
	"net/http"
	"testing"

	"berthy/internal/agentclient"
	"berthy/internal/api"
)

func fleetTestApp(health string, managed *bool) api.App {
	return api.App{
		Managed: managed,
		Ref:     api.AppRef{Kind: "image", Name: "web"},
		Roles:   []api.Role{{Replicas: []api.Replica{{Health: health, State: "running"}}}},
	}
}

func TestFleetStatusCells(t *testing.T) {
	managed, unmanaged := true, false
	good := fleetTestApp("healthy", &managed)
	bad := fleetTestApp("unhealthy", &unmanaged)
	rollback := &api.Operation{Kind: "deploy", App: "web", State: "rolled_back"}
	for _, tc := range []struct {
		name    string
		status  agentclient.ContextStatus
		err     error
		health  string
		outcome string
	}{
		{name: "rolled back", status: agentclient.ContextStatus{Apps: []api.App{good}, Operation: rollback}, health: "● healthy · 1 app", outcome: "deploy web: rolled back"},
		{name: "managed only", status: agentclient.ContextStatus{Apps: []api.App{bad, good}}, health: "● healthy · 1 app", outcome: "no operations"},
		{name: "older inventory", status: agentclient.ContextStatus{Apps: []api.App{fleetTestApp("unhealthy", nil), fleetTestApp("healthy", nil)}}, health: "✖ unhealthy · 2 apps", outcome: "no operations"},
		{name: "empty inventory and audit", status: agentclient.ContextStatus{Apps: []api.App{}}, health: "no apps", outcome: "no operations"},
		{name: "apps read failed", status: agentclient.ContextStatus{AppsErr: errors.New("read failed"), Operation: rollback}, health: "health unknown", outcome: "deploy web: rolled back"},
		{name: "operation unknown", status: agentclient.ContextStatus{Apps: []api.App{good}, OperationErr: agentclient.ErrLastOperationUnknown}, health: "● healthy · 1 app", outcome: "last operation unavaila…"},
		{name: "missing token", err: &agentclient.MissingTokenError{}, health: "no token"},
		{name: "network error", err: &net.OpError{Op: "dial", Err: errors.New("unreachable")}, health: "unreachable"},
		{name: "HTTP error", err: &agentclient.HTTPStatusError{Status: http.StatusUnauthorized}, health: "HTTP 401"},
		{name: "invalid response", err: agentclient.ErrInvalidResponse, health: "invalid agent response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, o := newFleetStatus(tc.status, tc.err).cells(24)
			if h != tc.health || o != tc.outcome {
				t.Errorf("cells = (%q, %q), want (%q, %q)", h, o, tc.health, tc.outcome)
			}
		})
	}
	_, unknown := newFleetStatus(agentclient.ContextStatus{OperationErr: agentclient.ErrLastOperationUnknown}, nil).cells(30)
	if unknown != "last operation unavailable" {
		t.Errorf("outcome = %q, want last operation unavailable", unknown)
	}
	if got := outcomeCell("deploy", "payments-worker", "rolled_back", 24); got != "deploy pay…: rolled back" {
		t.Errorf("outcome = %q, want deploy pay…: rolled back", got)
	}
	if got := outcomeCell("deploy", "web", "rolled_back", 8); got != "rolled …" {
		t.Errorf("narrow outcome = %q, want rolled …", got)
	}
}
