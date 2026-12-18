//go:build darwin

package proctree

import base "inferyard/internal/supervisor/proctree"

func ClassifyDarwinPSState(raw string) (deadOrZombie bool, exiting bool) {
	return base.ClassifyDarwinPSState(raw)
}

func IsZombieOrExitedDarwinPID(pid int64) bool {
	return base.IsZombieOrExitedDarwinPID(pid)
}
