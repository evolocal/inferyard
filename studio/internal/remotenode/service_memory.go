package remotenode

import (
	"context"
	"time"

	"inferyard/internal/supervisor"
	"inferyard/internal/supervisor/proctree"
)

const (
	defaultMemoryInterval = 3 * time.Second
	memoryDeltaThreshold  = 16 * 1024 * 1024
	memoryCmdTimeout      = 1500 * time.Millisecond
)

func sampleServiceTreeMemoryBytes(
	ctx context.Context, ops proctree.Ops, pid, startTicks int64, includeVRAM bool,
) *int64 {
	return supervisor.SampleVerifiedTreeMemoryBytes(ctx, ops, pid, startTicks, includeVRAM)
}

func hasNvidiaSMI() bool {
	return supervisor.HasNvidiaGPUQuery()
}
