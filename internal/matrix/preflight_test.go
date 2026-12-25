package matrix

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestPreflightAdmitFailFastBackoffAndHelpers(t *testing.T) {
	// Fail fast on non-retryable vram_unobservable and host_lock_dirty.
	minVRAM := 8.0
	sleeps := 0
	probes := Probes{
		HostDirty:    func(context.Context) bool { return false },
		AvailableRAM: func(context.Context) int64 { return 64 * GiB },
		FreeVRAM:     func(context.Context) *int64 { return nil },
		ProcessNames: func(context.Context) map[string]struct{} { return nil },
		Sleep:        func(context.Context, time.Duration) error { sleeps++; return nil },
	}
	if reason, err := Admit(context.Background(), PreflightPolicy{MinFreeVRAMGiB: &minVRAM}, probes, 0, -1); err != nil || reason != "vram_unobservable" || sleeps != 0 {
		t.Fatalf("vram_unobservable fail-fast: reason=%q err=%v sleeps=%d", reason, err, sleeps)
	}
	probes.HostDirty = func(context.Context) bool { return true }
	if reason, err := Admit(context.Background(), PreflightPolicy{}, probes, 0, -1); err != nil || reason != "host_lock_dirty" || sleeps != 0 {
		t.Fatalf("host_lock_dirty fail-fast: reason=%q err=%v sleeps=%d", reason, err, sleeps)
	}

	// Exponential backoff on transient low VRAM.
	var gotSleeps []time.Duration
	lowVRAM := int64(4 * GiB)
	minVRAM16 := 16.0
	probes.HostDirty = func(context.Context) bool { return false }
	probes.FreeVRAM = func(context.Context) *int64 { return &lowVRAM }
	probes.Sleep = func(_ context.Context, d time.Duration) error { gotSleeps = append(gotSleeps, d); return nil }
	reason, err := Admit(context.Background(), PreflightPolicy{MinFreeVRAMGiB: &minVRAM16}, probes, 0, -1)
	wantSleeps := []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}
	if err != nil || reason != "free_vram_below_threshold" || !slices.Equal(gotSleeps, wantSleeps) {
		t.Fatalf("backoff mismatch: reason=%q err=%v sleeps=%v", reason, err, gotSleeps)
	}

	// Transient residual process recovers mid-retry.
	calls := 0
	probes.ProcessNames = func(context.Context) map[string]struct{} {
		calls++
		if calls < 3 {
			return map[string]struct{}{"llama-server": {}}
		}
		return nil
	}
	if r, err := Admit(context.Background(), PreflightPolicy{ForbidProcesses: []string{"llama-server.exe"}}, probes, 0, -1); err != nil || r != "" || calls != 3 {
		t.Fatalf("recovery failed: r=%q err=%v calls=%d", r, err, calls)
	}

	// Startup fingerprint sensitivity + cold_start/agent-interaction bypass.
	base := map[string]any{
		"engine_path": "/e/llama-server", "engine_family": "llama-cpp", "model_path": "/m/m.gguf",
		"context_size": 4096, "gpu_layers": 99, "extra_args": []string{"-fa", "on"}, "reasoning_mode": "off", "bundles": []string{"zh-smoke"},
	}
	fp := engineStartupFingerprint(base)
	if fp == "" {
		t.Fatal("empty startup fingerprint")
	}
	same := map[string]any{}
	for k, v := range base {
		same[k] = v
	}
	same["bundles"] = []string{"zh-core"}
	if engineStartupFingerprint(same) != fp {
		t.Fatal("smoke and formal with identical launch params must share fingerprint")
	}
	same["context_size"] = 8192
	if engineStartupFingerprint(same) == fp {
		t.Fatal("different context_size must change fingerprint")
	}
	same["bundles"] = []string{"agent-interaction"}
	if engineStartupFingerprint(same) != "" {
		t.Fatal("agent-interaction must not reuse engine")
	}

	// removeMatrixDirectChild refuses parent traversal.
	tmp := t.TempDir()
	child := filepath.Join(tmp, "child")
	_ = os.MkdirAll(child, 0o755)
	if err := removeMatrixDirectChild(tmp, filepath.Dir(tmp)); err == nil {
		t.Fatal("expected refusal for path outside parent")
	}
	if err := removeMatrixDirectChild(tmp, child); err != nil {
		t.Fatalf("removeMatrixDirectChild valid child failed: %v", err)
	}
}
