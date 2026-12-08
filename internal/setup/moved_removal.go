package setup

import (
	"context"
	"errors"
	"fmt"

	"kedgr/internal/scope"
	"kedgr/internal/state"
)

// MovedRemovalSteps is RemovalSteps(true) for the copy a finished move left behind, with its cli_config step replaced by
// finish, which only clears the removal record: the local CLI entry for the environment names the new server by then,
// and cleanup must not touch it. It resumes from its own record through prepareRemoval (plan-39 slice 7).
func MovedRemovalSteps() []Step {
	steps := RemovalSteps(true)
	for i, step := range steps {
		switch step.Name {
		case "check":
			steps[i].Run = func(ctx context.Context, s *Session) (string, string, error) {
				s.movedRemoval = true
				return prepareRemoval(ctx, s, true)
			}
		case "cli_config":
			steps[i] = Step{"finish", finishMovedRemoval}
		}
	}
	return steps
}

// requireClearedCopy refuses a moved removal of a copy that a finished move has not cleared (plan-39 §10 A9-4, N39-1).
func (s *Session) requireClearedCopy(ctx context.Context, id scope.ID, stateDir string) error {
	_, err := s.clearedCopy(ctx, id, stateDir)
	return err
}

// clearedCopy reads the environment's state and returns its probe when a finished move cleared it, and the refusal
// otherwise.
func (s *Session) clearedCopy(ctx context.Context, id scope.ID, stateDir string) (state.HandoffProbe, error) {
	p, err := s.handoffState(ctx, stateDir)
	if err != nil {
		return p, err
	}
	switch {
	case clearedSourceCopy(p):
		return p, nil
	case p.HasRow && p.Handoff.Side == state.HandoffSource &&
		(p.Handoff.Phase == state.HandoffStopping || p.Handoff.Phase == state.HandoffParked || p.Handoff.Phase == state.HandoffMoved):
		return p, ErrMoveNotFinished
	}
	return p, fmt.Errorf("%s on this server has not moved: use kedgr setup --remove", id)
}

// ErrMoveNotFinished refuses cleanup of a copy whose move is still open: stopping, parked or moved on the source.
var ErrMoveNotFinished = errors.New("the new server has not finished taking over this environment: run kedgr migrate first")

// clearedSourceCopy reports the probe of a source copy whose move finished and was cleared.
func clearedSourceCopy(p state.HandoffProbe) bool {
	return p.HasRow && p.Handoff.Side == state.HandoffSource && p.Handoff.Phase == state.HandoffCleared
}

// finishMovedRemoval clears the removal record and keeps the local CLI entry.
func finishMovedRemoval(ctx context.Context, s *Session) (string, string, error) {
	if err := cleanupReady(s); err != nil {
		return "", "", err
	}
	if s.DryRun {
		return StatusWouldChange, "would clear the removal record and keep the local CLI entry for " + s.removal.ID.String(), nil
	}
	if err := clearRemovalRecord(ctx, s); err != nil {
		return "", "", err
	}
	return StatusChanged, "cleared the removal record and kept the local CLI entry for " + s.removal.ID.String(), nil
}
