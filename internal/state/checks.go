package state

import (
	"context"
	"errors"
	"time"
)

// CheckState is the stored state of one monitored check. State is ok, warning, critical or unknown, and Since is when
// State began. NotifiedState is the last state an alert was delivered for, empty when none was; Notified is when that
// alert, or the latest reminder for it, was delivered.
type CheckState struct {
	Name, State, Detail string
	Since               time.Time
	NotifiedState       string
	Notified            time.Time
	Incident            CheckIncident
	Summary             CheckSummary
}

// CheckIncident records an ongoing failure and whether any channel received an alert for it.
type CheckIncident struct {
	State     string
	Started   time.Time
	Delivered bool
}

// CheckSummary combines recovered, unreported incidents while their delivery is pending.
type CheckSummary struct {
	State          string
	Started, Ended time.Time
	Count          int
}

// maxCheckDetail bounds the detail stored for one check.
const maxCheckDetail = 1024

var checkStates = map[string]bool{"ok": true, "warning": true, "critical": true, "unknown": true}

func fromMilli(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func toMilli(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

// Checks returns the stored state of every check, sorted by name.
func (s *Store) Checks(ctx context.Context) ([]CheckState, error) {
	rows, err := s.query(ctx, `SELECT name,state,detail,since,notified_state,notified,incident_state,incident_started,incident_delivered,
		summary_state,summary_started,summary_ended,summary_count FROM checks WHERE environment=? ORDER BY name`, s.env)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CheckState
	for rows.Next() {
		var c CheckState
		var since, notified, started, summaryStarted, summaryEnded int64
		if err = rows.Scan(&c.Name, &c.State, &c.Detail, &since, &c.NotifiedState, &notified, &c.Incident.State, &started, &c.Incident.Delivered,
			&c.Summary.State, &summaryStarted, &summaryEnded, &c.Summary.Count); err != nil {
			return nil, err
		}
		c.Since = fromMilli(since)
		c.Notified = fromMilli(notified)
		c.Incident.Started = fromMilli(started)
		c.Summary.Started, c.Summary.Ended = fromMilli(summaryStarted), fromMilli(summaryEnded)
		out = append(out, c)
	}
	return out, rows.Err()
}

// PutCheck stores the state of a check, replacing any stored state with the same name. Monitoring is not an operation,
// so it needs no environment lock.
func (s *Store) PutCheck(ctx context.Context, c CheckState) error {
	if c.Name == "" || len(c.Name) > 200 || !checkStates[c.State] || c.NotifiedState != "" && !checkStates[c.NotifiedState] || len(c.Detail) > maxCheckDetail {
		return errors.New("invalid check state")
	}
	_, err := s.exec(ctx, `INSERT INTO checks(environment,name,state,detail,since,notified_state,notified,incident_state,incident_started,incident_delivered,
		summary_state,summary_started,summary_ended,summary_count)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(environment,name) DO UPDATE SET state=excluded.state,detail=excluded.detail,
		since=excluded.since,notified_state=excluded.notified_state,notified=excluded.notified,
		incident_state=excluded.incident_state,incident_started=excluded.incident_started,incident_delivered=excluded.incident_delivered,
		summary_state=excluded.summary_state,summary_started=excluded.summary_started,summary_ended=excluded.summary_ended,summary_count=excluded.summary_count`,
		s.env, c.Name, c.State, c.Detail, toMilli(c.Since), c.NotifiedState, toMilli(c.Notified),
		c.Incident.State, toMilli(c.Incident.Started), c.Incident.Delivered,
		c.Summary.State, toMilli(c.Summary.Started), toMilli(c.Summary.Ended), c.Summary.Count)
	return err
}

// DeleteCheck removes the stored state of a check that is no longer configured. A missing check is not an error.
func (s *Store) DeleteCheck(ctx context.Context, name string) error {
	_, err := s.exec(ctx, `DELETE FROM checks WHERE environment=? AND name=?`, s.env, name)
	return err
}

// RecordAudit records an action that starts no operation, such as a test alert. outcome is succeeded or failed.
func (s *Store) RecordAudit(ctx context.Context, actor Actor, action, outcome string) error {
	if actor.ID == "" || action == "" || outcome == "" {
		return errors.New("actor, action and outcome required")
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = auditTx(ctx, tx, s.env, "", Admission{ActorID: actor.ID, ActorName: actor.Name, Remote: actor.Remote, Kind: action}, outcome); err != nil {
		return err
	}
	return tx.Commit()
}
