//go:build !linux

package state

import (
	"context"
	"errors"

	"kedgr/internal/scope"
)

var errHostedStateLinux = errors.New("reading hosted state requires Linux")

// ProbeHandoff runs on the Linux server, where the SQLite probe has read-only WAL support.
func ProbeHandoff(context.Context, string, scope.ID) (HandoffProbe, error) {
	return HandoffProbe{}, errHostedStateLinux
}

// HandoffClosed runs on the Linux server, where the SQLite probe has read-only WAL support.
func HandoffClosed(context.Context, string, scope.ID) (bool, error) {
	return false, errHostedStateLinux
}

// SwapCopy runs on the Linux server, in the agent's handoff helper.
func SwapCopy(context.Context, string, string, string) error {
	return errHostedStateLinux
}

// PublishCopy runs on the Linux server, in the agent's handoff helper.
func PublishCopy(string, string) error {
	return errHostedStateLinux
}
