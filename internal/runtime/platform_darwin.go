//go:build darwin

package runtime

import (
	"context"
	"strings"

	"inferyard/internal/platforms"
)

func backendGPUPlatform(ctx context.Context, system, backend string) (M, error) {
	if backend != "metal" {
		return nil, nil
	}
	if system != "Darwin" || platforms.ArchitectureName() != "arm64" {
		return nil, preflightErr("metal_device_unavailable")
	}
	gpu := platforms.AppleGPUSnapshot(ctx, true)
	if asString(gpu["status"]) == "observed" {
		for _, row := range asMapSlice(gpu["devices"]) {
			if asBool(row["metal_supported"]) && strings.HasPrefix(asString(row["name"]), "Apple") {
				merged := compactCopyMap(gpu)
				merged["backend"] = "metal"
				return M{"apple_silicon": true, "apple_gpu": gpu, "gpu": merged}, nil
			}
		}
	}
	return nil, preflightErr("metal_device_unavailable")
}

func hasMappedInodePlatform(pid int, device uint32, inode uint64) (bool, error) {
	return platforms.HasMappedInode(pid, device, inode)
}

func newDefaultTempSensors(_ string) (SafetySensorSource, bool) {
	s := platforms.NewMacOSSensors()
	return &filteredTempSensors{meta: s.Metadata, collect: s.Collect, closeFn: s.Close}, true
}

func defaultMemAvailableBytes(_ context.Context) (int64, error) {
	if avail, ok := platforms.VMAvailableBytes(); ok && avail >= 0 {
		return avail, nil
	}
	return 0, preflightErr("system_memory_unavailable")
}
