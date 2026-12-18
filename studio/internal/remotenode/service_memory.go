package remotenode

import (
	"context"
	"time"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/core/proctree"
)

const (
	defaultMemoryInterval = 3 * time.Second
	memoryDeltaThreshold  = 16 * 1024 * 1024
	memoryCmdTimeout      = 1500 * time.Millisecond
)

func sampleServiceTreeMemoryBytes(
	ctx context.Context, ops proctree.Ops, pid, startTicks int64, includeVRAM bool,
) *int64 {
	if pid <= 0 || startTicks <= 0 {
		return nil
	}
	root := proctree.Identity{PID: pid, StartTicks: startTicks}
	same, err := ops.SameProcess(root)
	if err != nil || !same {
		return nil
	}
	var pgid int64
	readGroup := ops.ReadGroup
	if readGroup == nil {
		readGroup = proctree.ReadGroup
	}
	if g, gErr := readGroup(pid); gErr == nil && g == pid {
		pgid = g
	}
	workers, _ := ops.DiscoverWorkers(root, pgid, nil, false)
	pids := make([]int, 0, len(workers)+1)
	pids = append(pids, int(pid))
	for _, w := range workers {
		pids = append(pids, int(w.PID))
	}
	clean := proctree.UniquePositivePIDs(pids)
	rssBytes, measured := samplePIDsRSSBytes(ctx, clean)
	if !measured {
		return nil
	}
	total := rssBytes
	if includeVRAM {
		total += sampleNvidiaVRAMBytes(ctx, clean)
	}
	return &total
}

func sampleNvidiaVRAMBytes(ctx context.Context, pids []int) int64 {
	return platforms.QueryNvidiaProcessTreeVRAMBytes(ctx, pids)
}

func hasNvidiaSMI() bool {
	return platforms.HasNvidiaGPUQuery()
}
