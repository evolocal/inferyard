//go:build !darwin && !linux && !windows

package preparation

import "context"

func darwinConfirmedNoMetalHost(_ context.Context) bool { return false }

func amdSnapshotHost(_ context.Context, _ string) map[string]any {
	return map[string]any{"status": "unavailable", "reason": "unsupported_platform"}
}
