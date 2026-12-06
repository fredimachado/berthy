//go:build !linux

package agent

import (
	"kedgr/internal/metrics"
	"fmt"
)

func hostDisk() ([]metrics.Mount, error) {
	return nil, fmt.Errorf("host disk is only available on Linux")
}
