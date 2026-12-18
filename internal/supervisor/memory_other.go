//go:build !darwin && !linux && !windows

package supervisor

import "context"

func samplePIDsRSSBytesPlatform(ctx context.Context, pids []int) (int64, bool) {
	return samplePSRSSBytes(ctx, pids)
}
