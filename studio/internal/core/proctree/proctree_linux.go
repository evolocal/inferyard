//go:build linux

package proctree

import base "inferyard/internal/supervisor/proctree"

func ParseProcStat(raw []byte) (int64, error) {
	return base.ParseProcStat(raw)
}
