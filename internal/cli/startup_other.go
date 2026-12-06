//go:build !linux

package cli

import (
	"errors"

	"kedgr/internal/agent"
)

func publishStartupResult(*agent.Host, string, string) error { return errors.ErrUnsupported }
