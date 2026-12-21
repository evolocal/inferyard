//go:build windows

package runtime

import (
	"context"

	"inferyard/internal/platforms"
)

func backendGPUPlatform(ctx context.Context, _, backend string) (M, error) {
	switch backend {
	case "cuda":
		return gpuBackendResult("cuda", "nvidia-smi", platforms.NVIDIASnapshot(ctx), "cuda_device_unavailable")
	case "hip":
		return gpuBackendResult("hip", "rocm", platforms.AMDWindowsSnapshot(ctx, true), "hip_device_unavailable")
	}
	return nil, nil
}

func hasMappedInodePlatform(int, uint32, uint64) (bool, error) { return false, nil }

type noopTempSensors struct{}

func newDefaultTempSensors(_ string) (SafetySensorSource, bool) { return &noopTempSensors{}, false }
func (*noopTempSensors) Metadata() M {
	return M{"sources": []M{}, "discovery_issues": []M{}, "missing_metrics": []string{"temperature"}}
}
func (*noopTempSensors) Collect(string, any) []M { return []M{} }
func (*noopTempSensors) Close()                  {}

func defaultMemAvailableBytes(ctx context.Context) (int64, error) {
	if snap, err := platforms.EnvironmentSnapshot(ctx, nil); err == nil {
		if avail, ok := strictInt64(snap["mem_available_bytes"]); ok && avail >= 0 {
			return avail, nil
		}
	}
	return 0, preflightErr("system_memory_unavailable")
}
