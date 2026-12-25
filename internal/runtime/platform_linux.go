//go:build linux

package runtime

import (
	"bufio"
	"context"
	"os"
	"strconv"
	"strings"

	"inferyard/internal/platforms"
)

func backendGPUPlatform(ctx context.Context, _, backend string) (M, error) {
	switch backend {
	case "cuda":
		return gpuBackendResult("cuda", "nvidia-smi", platforms.NVIDIASnapshot(ctx), "cuda_device_unavailable")
	case "hip":
		return gpuBackendResult("hip", "rocm", platforms.AMDLinuxSnapshot(ctx, "", nil), "hip_device_unavailable")
	}
	return nil, nil
}

func hasMappedInodePlatform(int, uint32, uint64) (bool, error) { return false, nil }

func newDefaultTempSensors(sysRoot string) (SafetySensorSource, bool) {
	s := platforms.NewLinuxSensors(sysRoot, 256)
	return &filteredTempSensors{meta: s.Metadata, collect: s.Collect}, false
}

func defaultMemAvailableBytes(_ context.Context) (int64, error) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, preflightErr("system_memory_unavailable")
	}
	defer closeReadOnlyFile(f, "/proc/meminfo")
	for sc := bufio.NewScanner(f); sc.Scan(); {
		if line := sc.Text(); strings.HasPrefix(line, "MemAvailable:") {
			if fields := strings.Fields(line); len(fields) >= 2 {
				if kb, pErr := strconv.ParseInt(fields[1], 10, 64); pErr == nil && kb >= 0 {
					return kb * 1024, nil
				}
			}
			break
		}
	}
	return 0, preflightErr("system_memory_unavailable")
}
