package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"berthy/internal/agentclient"
	"berthy/internal/api"
	"berthy/internal/credstore"
	"berthy/internal/scope"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

type fleetReader func(context.Context, scope.ID) fleetStatus

const fleetReadLimit = 4

func fleetCmds(ctx context.Context, ids []scope.ID, limit int, read fleetReader) []tea.Cmd {
	slots := make(chan struct{}, limit)
	cmds := make([]tea.Cmd, 0, len(ids))
	for _, id := range ids {
		cmds = append(cmds, func() tea.Msg {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return nil
			}
			defer func() { <-slots }()
			// The slot and cancellation can both be ready.
			if ctx.Err() != nil {
				return nil
			}
			return fleetMsg{id: id, status: read(ctx, id)}
		})
	}
	return cmds
}

func readFleetRow(path string, client *http.Client) fleetReader {
	return func(ctx context.Context, id scope.ID) fleetStatus {
		store, drain := credstore.BoundedWithDrain(ctx, agentclient.TokenStore, agentclient.StoreWait)
		defer drain()
		target, err := agentclient.ResolveWithStore(path, agentclient.Selector{Project: id.Project, Environment: id.Environment}, store)
		var missing *agentclient.MissingTokenError
		switch {
		case errors.As(err, &missing):
			return fleetStatus{failure: "no token"}
		case err != nil:
			return fleetStatus{failure: "invalid context"}
		}
		status, err := agentclient.ReadContextStatus(ctx, client, target)
		if status.Operation != nil {
			status.Operation.Kind = target.Redact(status.Operation.Kind)
			status.Operation.App = target.Redact(status.Operation.App)
		}
		return newFleetStatus(status, err)
	}
}

// fleetStatus is one configured row's facts.
type fleetStatus struct {
	failure string
	apps    fleetApps
	last    fleetLast
}

type fleetApps struct {
	known  bool
	count  int
	health health
}

type fleetLast struct {
	known bool
	op    *api.Operation
}

type fleetMsg struct {
	id     scope.ID
	status fleetStatus
}

func newFleetStatus(st agentclient.ContextStatus, err error) fleetStatus {
	if err != nil {
		return fleetStatus{failure: fleetFailure(err)}
	}
	s := fleetStatus{last: fleetLast{known: st.OperationErr == nil, op: st.Operation}}
	if st.AppsErr == nil {
		rows, _ := api.InventoryRows(st.Apps, false)
		s.apps.known = true
		s.apps.count = len(rows)
		for _, i := range rows {
			s.apps.health = max(s.apps.health, summarize(st.Apps[i], time.Time{}).health)
		}
	}
	return s
}

func fleetFailure(err error) string {
	var missing *agentclient.MissingTokenError
	var status *agentclient.HTTPStatusError
	switch {
	case errors.As(err, &missing):
		return "no token"
	case errors.As(err, &status):
		return fmt.Sprintf("HTTP %d", status.Status)
	case errors.Is(err, agentclient.ErrInvalidResponse):
		return "invalid agent response"
	default:
		return "unreachable"
	}
}

func (s fleetStatus) cells(outcomeWidth int) (health, outcome string) {
	if s.failure != "" {
		return s.failure, ""
	}
	switch {
	case !s.apps.known:
		health = "health unknown"
	case s.apps.count == 0:
		health = "no apps"
	default:
		h := s.apps.health
		health = fmt.Sprintf("%s %s · %s", h.glyph(), h.label(), plural(s.apps.count, "app"))
	}
	switch {
	case !s.last.known:
		return health, clip("last operation unavailable", outcomeWidth)
	case s.last.op == nil:
		return health, clip("no operations", outcomeWidth)
	default:
		op := s.last.op
		return health, outcomeCell(op.Kind, op.App, op.State, outcomeWidth)
	}
}

// outcomeCell gives the state priority when the operation has a long subject.
func outcomeCell(kind, app, state string, width int) string {
	words := strings.ReplaceAll(state, "_", " ")
	suffix := ": " + words
	subject := sanitize(kind)
	if app != "" {
		subject += " " + sanitize(app)
	}
	room := width - lipgloss.Width(suffix)
	if room < 1 {
		return clip(words, width)
	}
	return clip(subject, room) + suffix
}

const (
	fleetHealthWidth = 20
	fleetGap         = "  "
)

func fleetWidths(rows []targetChoice, budget int) (host, id, outcome int) {
	for _, row := range rows {
		host = max(host, lipgloss.Width(sanitize(row.group)))
		id = max(id, lipgloss.Width(row.id.String()))
	}
	host, id = min(host, 24), min(id, 32)
	const gaps = 3 * len(fleetGap)
	const minOutcome = 24
	excess := max(host+id+fleetHealthWidth+minOutcome+gaps-budget, 0)
	hostCut := min(excess, max(host-8, 0))
	host -= hostCut
	id -= min(excess-hostCut, max(id-12, 0))
	return host, id, max(budget-host-id-fleetHealthWidth-gaps, 0)
}
