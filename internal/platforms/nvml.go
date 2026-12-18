package platforms

import (
	"context"
	"math"
	"time"
)

const (
	nvmlSuccess               uint32 = 0
	nvmlErrorInsufficientSize uint32 = 7
	nvmlValueNotAvailable     uint64 = ^uint64(0)

	nvmlInitialProcCapacity = 64
	nvmlMaxProcCapacity     = 4096
	nvmlMaxGrowAttempts     = 4

	nvidiaTreeVRAMFallbackTimeout = 1500 * time.Millisecond
)

type nvmlProcessABI uint8

const (
	nvmlProcABINone nvmlProcessABI = iota
	nvmlProcABIV1
	nvmlProcABIV2
	nvmlProcABIV3
)

// nvmlProcessInfoV1 matches C struct nvmlProcessInfo_v1_t (nvmlDeviceGetComputeRunningProcesses):
//
//	unsigned int       pid;           // offset 0, size 4 (+4 bytes alignment padding)
//	unsigned long long usedGpuMemory; // offset 8, size 8
//
// sizeof == 16 on 64-bit platforms.
type nvmlProcessInfoV1 struct {
	PID           uint32
	_             uint32
	UsedGPUMemory uint64
}

// nvmlProcessInfoV2 matches C struct nvmlProcessInfo_v2_t / nvmlProcessInfo_t
// (nvmlDeviceGetComputeRunningProcesses_v2 and nvmlDeviceGetComputeRunningProcesses_v3):
//
//	unsigned int       pid;               // offset 0, size 4 (+4 bytes alignment padding)
//	unsigned long long usedGpuMemory;     // offset 8, size 8
//	unsigned int       gpuInstanceId;     // offset 16, size 4
//	unsigned int       computeInstanceId; // offset 20, size 4
//
// sizeof == 24 on 64-bit platforms.
type nvmlProcessInfoV2 struct {
	PID               uint32
	_                 uint32
	UsedGPUMemory     uint64
	GPUInstanceID     uint32
	ComputeInstanceID uint32
}

type nvmlComputeProc struct {
	PID           int
	UsedGPUMemory uint64
}

func decodeNVMLProcessInfoV1(entries []nvmlProcessInfoV1) []nvmlComputeProc {
	if len(entries) == 0 {
		return nil
	}
	out := make([]nvmlComputeProc, 0, len(entries))
	for _, e := range entries {
		if e.PID == 0 {
			continue
		}
		out = append(out, nvmlComputeProc{
			PID:           int(e.PID),
			UsedGPUMemory: e.UsedGPUMemory,
		})
	}
	return out
}

func decodeNVMLProcessInfoV2(entries []nvmlProcessInfoV2) []nvmlComputeProc {
	if len(entries) == 0 {
		return nil
	}
	out := make([]nvmlComputeProc, 0, len(entries))
	for _, e := range entries {
		if e.PID == 0 {
			continue
		}
		out = append(out, nvmlComputeProc{
			PID:           int(e.PID),
			UsedGPUMemory: e.UsedGPUMemory,
		})
	}
	return out
}

// sumNVMLProcessMemory sums usedGpuMemory (bytes) for attributed PIDs matching
// ParseNVIDIAComputeApps semantics (including WDDM NVML_VALUE_NOT_AVAILABLE handling).
func sumNVMLProcessMemory(procs []nvmlComputeProc, pids map[int]struct{}) (*int64, string) {
	var total uint64
	for _, proc := range procs {
		if _, ok := pids[proc.PID]; !ok {
			continue
		}
		if proc.UsedGPUMemory == nvmlValueNotAvailable {
			return nil, "per_process_memory_unavailable"
		}
		if proc.UsedGPUMemory > math.MaxInt64 || total > uint64(math.MaxInt64)-proc.UsedGPUMemory {
			return nil, "invalid_memory_value"
		}
		total += proc.UsedGPUMemory
	}
	res := int64(total)
	return &res, ""
}

// NVMLAvailable reports whether native NVML initialized successfully with at least one GPU device.
func NVMLAvailable() bool {
	return nvmlAvailablePlatform()
}

// QueryNVMLComputeProcessMemory queries running compute process VRAM bytes via native NVML
// for attributed pids. When usedNVML is false, NVML is unavailable or failed and callers may
// fall back to nvidia-smi.
func QueryNVMLComputeProcessMemory(pids map[int]struct{}) (*int64, string, bool) {
	procs, ok := queryNVMLComputeProcessesPlatform()
	if !ok {
		return nil, "", false
	}
	val, reason := sumNVMLProcessMemory(procs, pids)
	return val, reason, true
}

// HasNvidiaGPUQuery reports whether NVIDIA per-process GPU memory can be queried via NVML or nvidia-smi.
func HasNvidiaGPUQuery() bool {
	return NVMLAvailable() || FindNVIDIASMI() != ""
}

// QueryNvidiaProcessTreeVRAMBytes returns total NVIDIA compute VRAM bytes for pids,
// preferring in-process NVML and falling back to nvidia-smi only when NVML is unavailable.
func QueryNvidiaProcessTreeVRAMBytes(ctx context.Context, pids []int) int64 {
	if len(pids) == 0 {
		return 0
	}
	pidSet := make(map[int]struct{}, len(pids))
	for _, p := range pids {
		if p > 0 {
			pidSet[p] = struct{}{}
		}
	}
	if len(pidSet) == 0 {
		return 0
	}
	if val, reason, usedNVML := QueryNVMLComputeProcessMemory(pidSet); usedNVML {
		if reason == "" && val != nil && *val > 0 {
			return *val
		}
		return 0
	}
	smi := FindNVIDIASMI()
	if smi == "" {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	qCtx, cancel := context.WithTimeout(ctx, nvidiaTreeVRAMFallbackTimeout)
	defer cancel()
	stdout, exitCode, err := defaultNvidiaGPURun(qCtx, smi, nvidiaGPUQueryArgs)
	if err != nil || exitCode != 0 {
		return 0
	}
	val, reason := ParseNVIDIAComputeApps(stdout, pidSet)
	if reason == "" && val != nil && *val > 0 {
		return *val
	}
	return 0
}
