//go:build !linux

package state

import (
	"context"
	"errors"

	"kedgr/internal/scope"
)

// AppliedPlacements runs on the Linux server, where the SQLite probe has read-only WAL support.
func AppliedPlacements(context.Context, string, scope.ID) (AppliedPlacementsReply, error) {
	return AppliedPlacementsReply{}, errors.New("reading hosted state requires Linux")
}
