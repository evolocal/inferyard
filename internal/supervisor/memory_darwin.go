//go:build darwin

package supervisor

import (
	"context"

	"inferyard/internal/platforms"
)

func samplePIDsRSSBytesPlatform(ctx context.Context, pids []int) (int64, bool) {
	if total, measured, supported := platforms.ProcessTreeRSSBytesNative(pids); supported {
		return total, measured
	}
	return samplePSRSSBytes(ctx, pids)
}
