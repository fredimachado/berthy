package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/api"
	"berthy/internal/scope"

	tea "charm.land/bubbletea/v2"
)

const fleetTestWatchdog = time.Minute

func waitFleetMessage(t *testing.T, done <-chan tea.Msg) tea.Msg {
	t.Helper()
	select {
	case msg := <-done:
		return msg
	case <-time.After(fleetTestWatchdog):
		t.Fatal("fleet read command did not return")
		return nil
	}
}

func TestFleetCmdsRunAtMostTheLimitAtOnce(t *testing.T) {
	const limit = 4
	ids := make([]scope.ID, 6)
	for i := range ids {
		ids[i] = scope.ID{Project: fmt.Sprintf("project%d", i), Environment: "prod"}
	}
	for _, tc := range []struct {
		name        string
		cancelQueue bool
	}{{"release a slot", false}, {"cancel queued work", true}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				release := make(chan struct{})
				releaseAll := sync.OnceFunc(func() { close(release) })
				var reads sync.WaitGroup
				defer func() {
					cancel()
					releaseAll()
					reads.Wait()
				}()
				var mu sync.Mutex
				var started, inFlight, peak int
				read := func(context.Context, scope.ID) fleetStatus {
					mu.Lock()
					started++
					inFlight++
					peak = max(peak, inFlight)
					mu.Unlock()
					<-release
					mu.Lock()
					inFlight--
					mu.Unlock()
					return fleetStatus{}
				}
				done := make(chan tea.Msg, len(ids))
				cmds := fleetCmds(ctx, ids, limit, read)
				if len(cmds) != len(ids) {
					t.Fatalf("got %d commands for %d rows", len(cmds), len(ids))
				}
				for _, cmd := range cmds {
					reads.Go(func() { done <- cmd() })
				}
				synctest.Wait()
				if started != limit || inFlight != limit || peak != limit {
					t.Fatalf("started %d, in flight %d, peak %d, want %d of each", started, inFlight, peak, limit)
				}
				wantSkipped := 0
				if tc.cancelQueue {
					cancel()
					synctest.Wait()
					wantSkipped = len(ids) - limit
					for range wantSkipped {
						if msg := waitFleetMessage(t, done); msg != nil {
							t.Errorf("cancelled queued command returned %#v", msg)
						}
					}
					if started != limit {
						t.Errorf("started %d reads after cancellation, want %d", started, limit)
					}
				} else {
					select {
					case release <- struct{}{}:
					case <-time.After(fleetTestWatchdog):
						t.Fatal("no reader to release")
					}
					synctest.Wait()
					if started != limit+1 || inFlight != limit || peak != limit {
						t.Errorf("after releasing a slot: started %d, in flight %d, peak %d", started, inFlight, peak)
					}
				}
				releaseAll()
				seen := make(map[scope.ID]bool)
				for range len(ids) - wantSkipped {
					msg, ok := waitFleetMessage(t, done).(fleetMsg)
					if !ok || seen[msg.id] {
						t.Errorf("expected a distinct fleet message, got %#v", msg)
					}
					seen[msg.id] = true
				}
			})
		})
	}
	t.Run("cancelled with a free slot", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		cmds := fleetCmds(ctx, ids[:1], limit, func(context.Context, scope.ID) fleetStatus {
			calls++
			return fleetStatus{}
		})
		cancel()
		if len(cmds) != 1 {
			t.Fatalf("got %d commands, want one", len(cmds))
		}
		for range 100 {
			if msg := cmds[0](); msg != nil {
				t.Fatalf("cancelled command returned %#v after %d reads", msg, calls)
			}
		}
		if calls != 0 {
			t.Errorf("cancelled command started %d reads", calls)
		}
	})
}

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
