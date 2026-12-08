package cli

import (
	"context"
	"errors"

	"kedgr/internal/api"
)

// startApps is the start loop of a move's arrived target and of a restoring source (plan-39 slice 8, R5-1, R5-2, N39-3,
// A8-11). It reads GET handoff?running=1 at the start and again after a reset, then for each recorded app in order:
//   - on an arrived target, a done app whose workload is gone is reset, so it starts again;
//   - a done app is skipped;
//   - a handoff start that succeeded and has no done yet is marked done with its operation;
//   - an app that runs already is marked done with no operation, which changes nothing;
//   - any other app gets a handoff start at its target release, and is marked done with that operation once it succeeded.
//
// It returns the stateful Compose apps a handoff start restarted, read from the agent just before the last done of the run,
// since on a source that done deletes the move's rows (R5-3, R6-2).
func startApps(ctx context.Context, a handoffAgent, attempt string, newID func() (string, error)) ([]string, error) {
	view, err := a.status(ctx, true)
	if err != nil {
		return nil, err
	}
	arrived := view.Phase == "arrived" && view.Side == "target"
	stateful := restartedStateful(view, "", "")
	for i := 0; i < len(view.Apps); i++ {
		app := view.Apps[i]
		if arrived && app.Done && !app.Running {
			if err := a.reset(ctx, app.Name, attempt); err != nil {
				return nil, err
			}
			if view, err = a.status(ctx, true); err != nil {
				return nil, err
			}
			if i >= len(view.Apps) || view.Apps[i].Name != app.Name {
				return nil, errAgentUnreachable
			}
			app = view.Apps[i]
		}
		if app.Done {
			continue
		}
		operation := app.Reconcile
		if operation == "" && !app.Running {
			if operation, err = startOne(ctx, a, app, attempt, newID); err != nil {
				return nil, err
			}
		}
		if lastNotDone(view, i) {
			// The last done of the run: on a source it deletes the rows, so the list is read first.
			now, err := a.status(ctx, false)
			if err != nil {
				return nil, err
			}
			stateful = restartedStateful(now, app.Name, operation)
		}
		if err := a.done(ctx, app.Name, attempt, operation); err != nil {
			return nil, err
		}
		view.Apps[i].Done = true
	}
	return stateful, nil
}

// startOne admits a handoff start of app and waits for it. A start whose answer was lost is sent again once with the same
// request id, which the agent answers with the operation it admitted first.
func startOne(ctx context.Context, a handoffAgent, app api.HandoffAppStatus, attempt string, newID func() (string, error)) (string, error) {
	id, err := newID()
	if err != nil {
		return "", err
	}
	op, err := a.start(ctx, app.Name, attempt, app.Target, id)
	if errors.Is(err, errAgentUnreachable) {
		op, err = a.start(ctx, app.Name, attempt, app.Target, id)
	}
	if err != nil {
		return "", err
	}
	return op, a.wait(ctx, op)
}

// lastNotDone reports whether the app at i is the only recorded app not done.
func lastNotDone(view api.HandoffStatus, i int) bool {
	for j, app := range view.Apps {
		if j != i && !app.Done {
			return false
		}
	}
	return true
}

// restartedStateful names, in recorded order, the stateful Compose apps a handoff start restarted, with app counted as
// restarted when operation, the operation its coming done names, is not empty.
func restartedStateful(view api.HandoffStatus, app, operation string) []string {
	var names []string
	for _, a := range view.Apps {
		if a.Stateful && (a.Restarted || a.Name == app && operation != "") {
			names = append(names, a.Name)
		}
	}
	return names
}
