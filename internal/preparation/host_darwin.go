//go:build darwin

package preparation

import (
	"context"
	"runtime"
	"strings"

	"golang.org/x/sys/unix"

	"inferyard/internal/platforms"
)

func darwinConfirmedNoMetalHost(ctx context.Context) bool {
	if runtime.GOARCH != "arm64" {
		v, err := unix.SysctlUint32("hw.optional.arm64")
		if err != nil || (v != 0 && v != 1) {
			return false
		}
		if v == 0 {
			return true
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	gpu := platforms.AppleGPUSnapshot(ctx, true)
	if strVal(gpu["status"]) != "observed" {
		return strVal(gpu["reason"]) == "no_accelerator_devices"
	}
	for _, d := range mapSliceFromAny(gpu["devices"]) {
		if ok, _ := d["metal_supported"].(bool); ok && strings.HasPrefix(strVal(d["name"]), "Apple") {
			return false
		}
	}
	return true
}

func amdSnapshotHost(_ context.Context, _ string) map[string]any {
	return map[string]any{"status": "unavailable", "reason": "unsupported_platform"}
}
