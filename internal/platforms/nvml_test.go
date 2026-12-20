package platforms

import (
	"context"
	"math"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

func TestNVMLStructLayoutsAndSumming(t *testing.T) {
	if unsafe.Sizeof(nvmlProcessInfoV1{}) != 16 || unsafe.Offsetof(nvmlProcessInfoV1{}.UsedGPUMemory) != 8 {
		t.Fatalf("unexpected nvmlProcessInfoV1 layout")
	}
	if unsafe.Sizeof(nvmlProcessInfoV2{}) != 24 || unsafe.Offsetof(nvmlProcessInfoV2{}.GPUInstanceID) != 16 || unsafe.Offsetof(nvmlProcessInfoV2{}.ComputeInstanceID) != 20 {
		t.Fatalf("unexpected nvmlProcessInfoV2 layout")
	}
	pids := map[int]struct{}{100: {}, 200: {}}
	v1 := decodeNVMLProcessInfoV1([]nvmlProcessInfoV1{{PID: 100, UsedGPUMemory: uint64(1024 * MIB)}, {PID: 0, UsedGPUMemory: 9999}, {PID: 200, UsedGPUMemory: uint64(512 * MIB)}})
	if val, reason := sumNVMLProcessMemory(v1, pids); reason != "" || val == nil || *val != 1536*MIB {
		t.Fatalf("sumNVMLProcessMemory(v1) = (%v, %q)", val, reason)
	}
	v2 := decodeNVMLProcessInfoV2([]nvmlProcessInfoV2{{PID: 100, UsedGPUMemory: uint64(2048 * MIB)}, {PID: 300, UsedGPUMemory: nvmlValueNotAvailable}})
	if val, reason := sumNVMLProcessMemory(v2, pids); reason != "" || val == nil || *val != 2048*MIB {
		t.Fatalf("sumNVMLProcessMemory(v2) = (%v, %q)", val, reason)
	}
	if val, reason := sumNVMLProcessMemory([]nvmlComputeProc{{PID: 100, UsedGPUMemory: nvmlValueNotAvailable}}, pids); val != nil || reason != "per_process_memory_unavailable" {
		t.Fatalf("expected per_process_memory_unavailable, got (%v, %q)", val, reason)
	}
	if val, reason := sumNVMLProcessMemory([]nvmlComputeProc{{PID: 100, UsedGPUMemory: math.MaxInt64}, {PID: 200, UsedGPUMemory: 1}}, pids); val != nil || reason != "invalid_memory_value" {
		t.Fatalf("expected invalid_memory_value, got (%v, %q)", val, reason)
	}
}

func TestNvidiaGPUPollerNVMLAndThrottling(t *testing.T) {
	ticksFn := func(int) (int64, error) { return 7, nil }
	kidsFn := func(int) ([]int, error) { return nil, nil }
	var nowNS atomic.Int64
	nowNS.Store(1_000_000_000)
	var nvmlCalls, smiCalls atomic.Int32
	p := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable: "nvidia-smi", MinSubprocessGap: time.Second, ClockNS: nowNS.Load,
		StartTicksFn: ticksFn, ChildrenFn: kidsFn,
		NVMLQueryFn: func(map[int]struct{}) (*int64, string, bool) {
			nvmlCalls.Add(1)
			v := int64(4096 * MIB)
			return &v, "", true
		},
		RunCmd: func(context.Context, string, []string) (string, int, error) {
			smiCalls.Add(1)
			return "100, 1024\n", 0, nil
		},
	})
	var gotRows []map[string]any
	for range 5 {
		nowNS.Add(int64(200 * time.Millisecond))
		gotRows = append(gotRows, p.Collect(context.Background(), 100, 7, nil, "formal", "req")...)
	}
	if smiCalls.Load() != 0 || nvmlCalls.Load() != 5 || len(gotRows) != 5 || gotRows[0]["value"] != int64(4096*MIB) {
		t.Fatalf("unexpected NVML poller stats smi=%d nvml=%d rows=%d", smiCalls.Load(), nvmlCalls.Load(), len(gotRows))
	}
	var fbNow atomic.Int64
	fbNow.Store(10_000_000_000)
	var fbCalls atomic.Int32
	fb := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable: "nvidia-smi", DisableNVML: true, MinSubprocessGap: time.Second,
		ClockNS: fbNow.Load, StartTicksFn: ticksFn, ChildrenFn: kidsFn,
		RunCmd: func(context.Context, string, []string) (string, int, error) {
			fbCalls.Add(1)
			return "100, 1024\n", 0, nil
		},
	})
	delivered := 0
	for range 6 {
		delivered += len(fb.Collect(context.Background(), 100, 7, nil, "formal", "req"))
		fbNow.Add(int64(200 * time.Millisecond))
	}
	if fbCalls.Load() != 2 || delivered != 2 {
		t.Fatalf("expected throttled 2 calls / 2 delivered, got %d / %d", fbCalls.Load(), delivered)
	}
	// Native RSS tree sanity check.
	total, measured, supported := ProcessTreeRSSBytesNative([]int{os.Getpid()})
	if runtime.GOOS == "darwin" && (!supported || !measured || total <= 0) {
		t.Fatalf("ProcessTreeRSSBytesNative(self) = (%d, %v, %v)", total, measured, supported)
	}
	if runtime.GOOS != "darwin" && supported {
		t.Fatalf("expected ProcessTreeRSSBytesNative unsupported on %s", runtime.GOOS)
	}
}
