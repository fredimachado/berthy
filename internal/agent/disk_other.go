//go:build !linux

package agent

import (
	"fmt"
	"kedgr/internal/metrics"
)

func hostDisk() ([]metrics.Mount, error) {
	return nil, fmt.Errorf("host disk is only available on Linux")
}
