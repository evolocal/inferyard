package platforms

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundaryGuardReusesEnvConstants(t *testing.T) {
	procRoot := makeFakeProcRoot(t, 700, 5555, 1024, 10, 5, []int64{100, 0, 20, 880, 0, 0, 0, 0}, 1, 2, "boot-bg")
	sink := newRecordingSink(nil)
	startEnv := map[string]any{
		"platform":           "Linux",
		"kernel":             "6.8.0",
		"architecture":       "x86_64",
		"cpu_model":          "Cached CPU",
		"logical_cpus":       16,
		"memory_total_bytes": int64(32 * GIB),
		"os_release":         map[string]any{"ID": "ubuntu"},
		"cpu_flags":          []string{"avx2"},
		"page_size_bytes":    int64(4096),
	}

	var receivedConsts []map[string]any
	envFn := func(_ context.Context, consts map[string]any) (map[string]any, error) {
		receivedConsts = append(receivedConsts, cloneMap(consts))
		return stubEnvSnapshot("Linux")(context.Background(), consts)
	}

	// 1. Explicit StartEnvironment -> first Observe already receives non-nil constants.
	bg := NewBoundaryGuard(BoundaryGuardOptions{
		Sink:              sink,
		ServerPID:         700,
		ProcessStartTicks: 5555,
		ProcRoot:          procRoot,
		EnvironmentFn:     envFn,
		StartEnvironment:  startEnv,
	})
	if err := bg.Observe(context.Background(), "formal", "r1", "before_send"); err != nil {
		t.Fatalf("Observe 1: %v", err)
	}
	if len(receivedConsts) != 1 || receivedConsts[0] == nil || receivedConsts[0]["cpu_model"] != "Cached CPU" {
		t.Fatalf("expected startup env constants on Observe 1, got %#v", receivedConsts)
	}

	// 2. Without explicit StartEnvironment -> call 1 captures constants, call 2 reuses them.
	receivedConsts = nil
	bgLazy := NewBoundaryGuard(BoundaryGuardOptions{
		Sink:              sink,
		ServerPID:         700,
		ProcessStartTicks: 5555,
		ProcRoot:          procRoot,
		EnvironmentFn:     envFn,
	})
	if err := bgLazy.Observe(context.Background(), "formal", "r1", "before_send"); err != nil {
		t.Fatalf("lazy Observe 1: %v", err)
	}
	if err := bgLazy.Observe(context.Background(), "formal", "r1", "after_terminal"); err != nil {
		t.Fatalf("lazy Observe 2: %v", err)
	}
	if len(receivedConsts) != 2 || receivedConsts[0] != nil || receivedConsts[1] == nil || receivedConsts[1]["cpu_model"] != "Test CPU" {
		t.Fatalf("expected lazy capture then reuse of env constants, got %#v", receivedConsts)
	}
}

func TestLiveSamplerReusesBootIDAndEnvConsts(t *testing.T) {
	procRoot := makeFakeProcRoot(t, 700, 5555, 1024, 10, 5, []int64{100, 0, 20, 880, 0, 0, 0, 0}, 1, 2, "boot-cached-uuid")
	sink := newRecordingSink(nil)
	startEnv := map[string]any{
		"platform":           "Linux",
		"cpu_model":          "Start CPU",
		"memory_total_bytes": int64(64 * GIB),
	}

	var mu sync.Mutex
	var boundaryConstsSeen []map[string]any
	envFn := func(ctx context.Context, consts map[string]any) (map[string]any, error) {
		mu.Lock()
		boundaryConstsSeen = append(boundaryConstsSeen, cloneMap(consts))
		mu.Unlock()
		return stubEnvSnapshot("Linux")(ctx, consts)
	}

	raw := newLiveSampler(SamplerModeResource, LiveSamplerOptions{
		Sink:              sink,
		ServerPID:         700,
		ProcessStartTicks: 5555,
		IntervalMS:        1000,
		ProcRoot:          procRoot,
		DisableGPU:        true,
		DisableSensors:    true,
		StartEnvironment:  startEnv,
		EnvironmentFn:     envFn,
	})
	if err := raw.initAndPrepare(); err != nil {
		t.Fatalf("initAndPrepare: %v", err)
	}
	defer raw.cleanupResources()

	if !raw.hasBootID || raw.bootID != "boot-cached-uuid" {
		t.Fatalf("expected cached bootID, got (%q, %v)", raw.bootID, raw.hasBootID)
	}

	// Remove boot_id file after initialization to prove hot-path counter and external CPU reads
	// reuse the cached bootID instead of re-reading /proc/sys/kernel/random/boot_id.
	if err := os.Remove(filepath.Join(procRoot, "sys", "kernel", "random", "boot_id")); err != nil {
		t.Fatalf("remove boot_id: %v", err)
	}

	counterRows := raw.collectCounters("formal", "req-1", "periodic")
	if len(counterRows) != 3 {
		t.Fatalf("expected 3 counter rows, got %d", len(counterRows))
	}
	for _, row := range counterRows {
		if row["missing_reason"] != nil || row["boot_id"] != "boot-cached-uuid" {
			t.Fatalf("counter row should reuse cached bootID without missing_reason, got %#v", row)
		}
	}
	if err := raw.emitExternalCPU("formal", "req-1"); err != nil {
		t.Fatalf("emitExternalCPU: %v", err)
	}
	raw.OnBoundary("before_request", "req-1", nil)

	_, logs, _ := sink.snapshot()
	if len(logs["external-cpu.jsonl"]) != 1 || logs["external-cpu.jsonl"][0]["missing_reason"] != nil ||
		logs["external-cpu.jsonl"][0]["boot_id"] != "boot-cached-uuid" {
		t.Fatalf("external-cpu row should reuse cached bootID: %#v", logs["external-cpu.jsonl"])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(boundaryConstsSeen) == 0 || boundaryConstsSeen[0] == nil || boundaryConstsSeen[0]["cpu_model"] != "Start CPU" {
		t.Fatalf("expected BoundaryGuard inside liveSampler to receive startup envConsts, got %#v", boundaryConstsSeen)
	}
}

func TestLiveSamplerOnBoundaryNotBlockedByPeriodicTick(t *testing.T) {
	procRoot := makeFakeProcRoot(t, 700, 5555, 1024, 10, 5, []int64{100, 0, 20, 880, 0, 0, 0, 0}, 1, 2, "boot-lock")
	sink := newRecordingSink(nil)

	raw := newLiveSampler(SamplerModeResource, LiveSamplerOptions{
		Sink:              sink,
		ServerPID:         700,
		ProcessStartTicks: 5555,
		IntervalMS:        1000,
		ProcRoot:          procRoot,
		DisableGPU:        true,
		DisableSensors:    true,
		EnvironmentFn:     stubEnvSnapshot("Linux"),
	})
	if err := raw.initAndPrepare(); err != nil {
		t.Fatalf("initAndPrepare: %v", err)
	}
	defer raw.cleanupResources()

	// Hold periodicMu to simulate an in-progress slow periodic tick.
	raw.periodicMu.Lock()
	var boundaryDone atomic.Bool
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		raw.OnBoundary("before_request", "req-fast", nil)
		raw.OnBoundary("request_start", "req-fast", nil)
		raw.OnBoundary("request_end", "req-fast", nil)
		boundaryDone.Store(true)
	}()

	select {
	case <-doneCh:
		// Success: OnBoundary completed while periodicMu was held.
	case <-time.After(1 * time.Second):
		raw.periodicMu.Unlock()
		t.Fatal("OnBoundary blocked waiting for periodicMu held by runPeriodicTick")
	}
	raw.periodicMu.Unlock()

	if !boundaryDone.Load() {
		t.Fatal("expected boundary calls to complete")
	}
	_, logs, _ := sink.snapshot()
	if len(logs["request-environment.jsonl"]) != 2 || len(logs["schedule.jsonl"]) != 2 {
		t.Fatalf("unexpected boundary log counts: req-env=%d schedule=%d",
			len(logs["request-environment.jsonl"]), len(logs["schedule.jsonl"]))
	}
}
