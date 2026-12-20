//go:build windows

package preparation

import (
	"context"

	"inferyard/internal/platforms"
)

func darwinConfirmedNoMetalHost(_ context.Context) bool { return false }

func amdSnapshotHost(ctx context.Context, system string) map[string]any {
	if system != "Windows" {
		return map[string]any{"status": "unavailable", "reason": "unsupported_platform"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return platforms.AMDWindowsSnapshot(ctx, true)
}
