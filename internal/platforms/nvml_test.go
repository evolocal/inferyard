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
	// Verify 64-bit C ABI layout of nvmlProcessInfo_v1_t and nvmlProcessInfo_v2_t / nvmlProcessInfo_t.
	if got := unsafe.Sizeof(nvmlProcessInfoV1{}); got != 16 {
		t.Fatalf("sizeof(nvmlProcessInfoV1) = %d, want 16", got)
	}
	if got := unsafe.Offsetof(nvmlProcessInfoV1{}.PID); got != 0 {
		t.Fatalf("offsetof(nvmlProcessInfoV1.PID) = %d, want 0", got)
	}
	if got := unsafe.Offsetof(nvmlProcessInfoV1{}.UsedGPUMemory); got != 8 {
		t.Fatalf("offsetof(nvmlProcessInfoV1.UsedGPUMemory) = %d, want 8", got)
	}

	if got := unsafe.Sizeof(nvmlProcessInfoV2{}); got != 24 {
		t.Fatalf("sizeof(nvmlProcessInfoV2) = %d, want 24", got)
	}
	if got := unsafe.Offsetof(nvmlProcessInfoV2{}.PID); got != 0 {
		t.Fatalf("offsetof(nvmlProcessInfoV2.PID) = %d, want 0", got)
	}
	if got := unsafe.Offsetof(nvmlProcessInfoV2{}.UsedGPUMemory); got != 8 {
		t.Fatalf("offsetof(nvmlProcessInfoV2.UsedGPUMemory) = %d, want 8", got)
	}
	if got := unsafe.Offsetof(nvmlProcessInfoV2{}.GPUInstanceID); got != 16 {
		t.Fatalf("offsetof(nvmlProcessInfoV2.GPUInstanceID) = %d, want 16", got)
	}
	if got := unsafe.Offsetof(nvmlProcessInfoV2{}.ComputeInstanceID); got != 20 {
		t.Fatalf("offsetof(nvmlProcessInfoV2.ComputeInstanceID) = %d, want 20", got)
	}

	v1Procs := decodeNVMLProcessInfoV1([]nvmlProcessInfoV1{
		{PID: 100, UsedGPUMemory: uint64(1024 * MIB)},
		{PID: 0, UsedGPUMemory: 9999},
		{PID: 200, UsedGPUMemory: uint64(512 * MIB)},
	})
	pids := map[int]struct{}{100: {}, 200: {}}
	if val, reason := sumNVMLProcessMemory(v1Procs, pids); reason != "" || val == nil || *val != 1536*MIB {
		t.Fatalf("sumNVMLProcessMemory(v1) = (%v, %q), want (%d, \"\")", val, reason, 1536*MIB)
	}

	v2Procs := decodeNVMLProcessInfoV2([]nvmlProcessInfoV2{
		{PID: 100, UsedGPUMemory: uint64(2048 * MIB), GPUInstanceID: 0xffffffff, ComputeInstanceID: 0xffffffff},
		{PID: 300, UsedGPUMemory: nvmlValueNotAvailable, GPUInstanceID: 0xffffffff, ComputeInstanceID: 0xffffffff},
	})
	if val, reason := sumNVMLProcessMemory(v2Procs, pids); reason != "" || val == nil || *val != 2048*MIB {
		t.Fatalf("sumNVMLProcessMemory(v2 ignoring unattributed N/A) = (%v, %q), want (%d, \"\")", val, reason, 2048*MIB)
	}

	naProcs := []nvmlComputeProc{
		{PID: 100, UsedGPUMemory: nvmlValueNotAvailable},
		{PID: 200, UsedGPUMemory: uint64(512 * MIB)},
	}
	if val, reason := sumNVMLProcessMemory(naProcs, pids); val != nil || reason != "per_process_memory_unavailable" {
		t.Fatalf("sumNVMLProcessMemory(attributed N/A) = (%v, %q), want (nil, per_process_memory_unavailable)", val, reason)
	}

	overflowProcs := []nvmlComputeProc{
		{PID: 100, UsedGPUMemory: math.MaxInt64},
		{PID: 200, UsedGPUMemory: 1},
	}
	if val, reason := sumNVMLProcessMemory(overflowProcs, pids); val != nil || reason != "invalid_memory_value" {
		t.Fatalf("sumNVMLProcessMemory(overflow) = (%v, %q), want (nil, invalid_memory_value)", val, reason)
	}
}

func TestNvidiaGPUPollerNVMLAndSubprocessThrottling(t *testing.T) {
	ticksFn := func(int) (int64, error) { return 7, nil }
	kidsFn := func(int) ([]int, error) { return nil, nil }

	// 1. NVML path runs every tick with zero nvidia-smi spawns.
	var nowNS atomic.Int64
	nowNS.Store(1_000_000_000)
	clk := func() int64 { return nowNS.Load() }

	var nvmlCalls, smiCalls atomic.Int32
	nvmlPoller := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable:       "nvidia-smi",
		MinSubprocessGap: time.Second,
		ClockNS:          clk,
		StartTicksFn:     ticksFn,
		ChildrenFn:       kidsFn,
		NVMLQueryFn: func(pids map[int]struct{}) (*int64, string, bool) {
			nvmlCalls.Add(1)
			v := int64(4096 * MIB)
			return &v, "", true
		},
		RunCmd: func(context.Context, string, []string) (string, int, error) {
			smiCalls.Add(1)
			return "100, 1024\n", 0, nil
		},
	})
	defer nvmlPoller.Stop()

	if !nvmlPoller.Enabled() {
		t.Fatal("NVML poller should be enabled")
	}
	var gotRows []map[string]any
	for i := 0; i < 4; i++ {
		nowNS.Add(int64(200 * time.Millisecond))
		rows := nvmlPoller.Collect(context.Background(), 100, 7, nil, "formal", "req")
		gotRows = append(gotRows, rows...)
		if !nvmlPoller.WaitPending(context.Background()) {
			t.Fatal("WaitPending failed")
		}
	}
	gotRows = append(gotRows, nvmlPoller.Collect(context.Background(), 100, 7, nil, "formal", "req")...)
	nvmlPoller.WaitPending(context.Background())

	if smiCalls.Load() != 0 {
		t.Fatalf("expected 0 nvidia-smi subprocess calls when NVML succeeds, got %d", smiCalls.Load())
	}
	if nvmlCalls.Load() != 5 {
		t.Fatalf("expected 5 NVML queries across 5 ticks, got %d", nvmlCalls.Load())
	}
	if len(gotRows) != 4 || gotRows[0]["value"] != int64(4096*MIB) || gotRows[0]["source"] != NvidiaGPUMemorySource {
		t.Fatalf("unexpected NVML sample rows: %#v", gotRows)
	}

	// 2. Fallback nvidia-smi path throttles subprocess spawns to MinSubprocessGap (1s),
	//    while still delivering completed samples immediately on the next Collect.
	var fbNow atomic.Int64
	fbNow.Store(10_000_000_000)
	var fbCalls atomic.Int32
	fbPoller := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable:       "nvidia-smi",
		DisableNVML:      true,
		MinSubprocessGap: time.Second,
		ClockNS:          func() int64 { return fbNow.Load() },
		StartTicksFn:     ticksFn,
		ChildrenFn:       kidsFn,
		RunCmd: func(context.Context, string, []string) (string, int, error) {
			fbCalls.Add(1)
			return "100, 1024\n", 0, nil
		},
	})
	defer fbPoller.Stop()

	// Simulate 6 ticks at 200ms intervals (t=0, 200ms, 400ms, 600ms, 800ms, 1000ms):
	// Only t=0 and t=1000ms should spawn nvidia-smi (2 calls instead of 6).
	delivered := 0
	for i := 0; i < 6; i++ {
		rows := fbPoller.Collect(context.Background(), 100, 7, nil, "formal", "req")
		delivered += len(rows)
		fbPoller.WaitPending(context.Background())
		fbNow.Add(int64(200 * time.Millisecond))
	}
	if fbCalls.Load() != 2 {
		t.Fatalf("expected throttled nvidia-smi to spawn 2 times over 1.0s at 5Hz, got %d", fbCalls.Load())
	}
	if delivered != 1 {
		t.Fatalf("expected first completed sample delivered before next 1s window, got %d", delivered)
	}

	// 3. When NVML fails mid-run, poller gracefully falls back to nvidia-smi and engages throttle.
	var midNow atomic.Int64
	midNow.Store(20_000_000_000)
	var midSMICalls atomic.Int32
	midPoller := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable:       "nvidia-smi",
		MinSubprocessGap: time.Second,
		ClockNS:          func() int64 { return midNow.Load() },
		StartTicksFn:     ticksFn,
		ChildrenFn:       kidsFn,
		NVMLQueryFn:      func(map[int]struct{}) (*int64, string, bool) { return nil, "", false },
		RunCmd: func(context.Context, string, []string) (string, int, error) {
			midSMICalls.Add(1)
			return "100, 512\n", 0, nil
		},
	})
	defer midPoller.Stop()

	midPoller.Collect(context.Background(), 100, 7, nil, "formal", "r1")
	midPoller.WaitPending(context.Background())
	midNow.Add(int64(200 * time.Millisecond))
	rows := midPoller.Collect(context.Background(), 100, 7, nil, "formal", "r2")
	midPoller.WaitPending(context.Background())
	if len(rows) != 1 || rows[0]["value"] != int64(512*MIB) {
		t.Fatalf("expected fallback nvidia-smi value 512MiB, got %#v", rows)
	}
	if midSMICalls.Load() != 1 {
		t.Fatalf("expected fallback throttle to prevent 2nd spawn after 200ms, got %d calls", midSMICalls.Load())
	}
}

func TestProcessTreeRSSBytesNativeDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		_, _, supported := ProcessTreeRSSBytesNative([]int{os.Getpid()})
		if supported {
			t.Fatalf("expected ProcessTreeRSSBytesNative unsupported on %s", runtime.GOOS)
		}
		return
	}
	total, measured, supported := ProcessTreeRSSBytesNative([]int{os.Getpid()})
	if !supported || !measured || total <= 0 {
		t.Fatalf("ProcessTreeRSSBytesNative(self) = (%d, %v, %v), want (>0, true, true)", total, measured, supported)
	}
}
