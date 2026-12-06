//go:build linux

package agent

import "kedgr/internal/metrics"

func hostDisk() ([]metrics.Mount, error) { return metrics.ReadMounts() }
