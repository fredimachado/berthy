package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"kedgr/internal/api"
	"kedgr/internal/manifest"
	"kedgr/internal/monitor"
	"kedgr/internal/schedule"
	"kedgr/internal/state"
	"kedgr/internal/statebackup"
)

// stateBackupGrace is how late the state backup may be after its next occurrence before its check is critical.
const stateBackupGrace = 2 * time.Hour

// stateBackupResult decides the state of the state backup's check from its history. loc is the zone its schedule is read in. firstSeen is when the agent first saw the
// block, from which a state backup that never succeeded is given time. In this order: the newest finished run failed:
// critical; the occurrence after the last success, plus the grace, has passed: critical; no success yet: unknown; any
// other: ok.
func stateBackupResult(sb manifest.StateBackup, loc *time.Location, h state.StateBackupHistory, firstSeen, now time.Time) monitor.Result {
	if h.Last != nil && h.Last.Status == "failed" {
		return monitor.Result{State: monitor.Critical, Detail: h.Last.Detail}
	}
	since := firstSeen
	if h.Success != nil {
		since = h.Success.Finished
	}
	if sched, err := schedule.ParseIn(statebackup.Schedule(sb), loc); err == nil {
		if next := sched.Next(since); !next.IsZero() && now.After(next.Add(stateBackupGrace)) {
			if h.Success == nil {
				return monitor.Result{State: monitor.Critical, Detail: fmt.Sprintf("overdue: no snapshot yet, first seen %s (expected by %s)",
					firstSeen.UTC().Format(time.RFC3339), next.Format(time.RFC3339))}
			}
			return monitor.Result{State: monitor.Critical, Detail: fmt.Sprintf("overdue: last snapshot %s (expected by %s)",
				h.Success.Finished.UTC().Format(time.RFC3339), next.Format(time.RFC3339))}
		}
	}
	if h.Success == nil {
		return monitor.Result{State: monitor.Unknown, Detail: "not run yet"}
	}
	return monitor.Result{State: monitor.OK, Detail: fmt.Sprintf("last snapshot %s ago, %s", api.HumanAge(now.Sub(h.Success.Finished)), api.HumanSize(h.Success.Size))}
}

// stateBackupCheck returns the monitor check of the state backup. It exists only while the running manifest has the block.
func stateBackupCheck(store *state.Store, sb manifest.StateBackup, loc *time.Location, seen *backupSeen, now func() time.Time) monitor.Check {
	first := seen.first("state_backup", now())
	return monitor.NewFunc("state_backup", backupCheckEvery, 1, func(ctx context.Context) monitor.Result {
		h, err := store.StateBackupHistory(ctx)
		if err != nil {
			return monitor.Result{State: monitor.Unknown, Detail: "state backup runs unavailable"}
		}
		return stateBackupResult(sb, loc, h, first, now())
	})
}

// startState continues an admitted state backup in the background, on a context that ends with the agent. The start and the
// outcome are audited as the actor that asked.
func (b *Backups) startState(p *statebackup.Pending, actor state.Actor) {
	b.mu.Lock()
	base := b.base
	b.mu.Unlock()
	if base == nil {
		base = context.Background()
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.auditState(base, actor, "started")
		res := p.Execute(base)
		b.auditState(base, actor, res.Run.Status)
	}()
}

// auditState records one step of a state backup in the audit log.
func (b *Backups) auditState(ctx context.Context, actor state.Actor, outcome string) {
	if err := b.store.RecordAudit(context.WithoutCancel(ctx), actor, "state_backup", outcome); err != nil {
		b.logf("state backup: cannot audit the run")
	}
}

// stateBackupError answers a request that the state backup refused.
func stateBackupError(w http.ResponseWriter, err error) {
	var refusal statebackup.Refusal
	moving, isMoving := handoffRefusal(err)
	switch {
	case isMoving:
		writeAPIError(w, moving)
	case errors.Is(err, statebackup.ErrNotConfigured):
		writeError(w, 404, "not_found", string(statebackup.ErrNotConfigured))
	case errors.Is(err, statebackup.ErrRunning):
		writeError(w, 409, "conflict", string(statebackup.ErrRunning))
	case errors.As(err, &refusal):
		writeError(w, 400, "operation_failed", string(refusal))
	default:
		writeError(w, 503, "state_unavailable", "state unavailable")
	}
}

func (rt *routeRuntime) requireStateBackups(w http.ResponseWriter) bool {
	if rt.backups == nil || rt.backups.State == nil {
		writeError(w, 503, "backups_unavailable", "backups unavailable")
		return false
	}
	return true
}

func (rt *routeRuntime) handleStateBackupRuns(call routeCall) {
	w, r := call.w, call.r
	if !rt.requireStateBackups(w) {
		return
	}
	ctx, d := r.Context(), rt.d
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			writeError(w, 400, "bad_request", "invalid limit")
			return
		}
		limit = n
	}
	runs, err := d.Store.StateBackupRuns(ctx, limit)
	if err != nil {
		writeError(w, 503, "state_unavailable", "state unavailable")
		return
	}
	out := make([]api.StateBackupRun, 0, len(runs))
	for _, run := range runs {
		out = append(out, stateBackupRunStatus(run))
	}
	json.NewEncoder(w).Encode(out) //nolint:errcheck // This final HTTP response has no remaining error-reporting channel.
}

func (rt *routeRuntime) handleStateBackupRun(call routeCall) {
	w, ctx := call.w, call.r.Context()
	if refusedByHandoff(w, rt.d.Store.Gate(ctx)) {
		return
	}
	if !rt.requireStateBackups(w) {
		return
	}
	d, b, actor := rt.d, rt.backups, call.stateActor()
	m, err := recordedManifest(ctx, d.Store)
	if err != nil {
		writeError(w, 503, "state_unavailable", "state unavailable")
		return
	}
	p, err := b.State.Begin(ctx, m, "manual", time.Time{})
	if err != nil {
		stateBackupError(w, err)
		return
	}
	b.startState(p, actor)
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(api.StateBackupStarted{RunID: p.ID()}) //nolint:errcheck // This final HTTP response has no remaining error-reporting channel.
}

func stateBackupRunStatus(r state.StateBackupRun) api.StateBackupRun {
	out := api.StateBackupRun{ID: r.ID, Key: r.Key, Trigger: r.Trigger, Started: r.Started, Status: r.Status, Size: r.Size, SHA256: r.SHA256, Detail: r.Detail}
	if !r.Finished.IsZero() {
		t := r.Finished
		out.Finished = &t
	}
	if !r.Scheduled.IsZero() {
		t := r.Scheduled
		out.Scheduled = &t
	}
	return out
}
