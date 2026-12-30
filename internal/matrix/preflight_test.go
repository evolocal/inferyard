package matrix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestPreflightAdmitFailFastBackoffAndHelpers(t *testing.T) {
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

func TestPreflightRAMErrorAndNonNVIDIAVRAMProbes(t *testing.T) {
	ctx := context.Background()
	minRAM := 8.0
	sleeps := 0
	errEnv := func(context.Context, map[string]any) (map[string]any, error) {
		return nil, errors.New("env snapshot failed")
	}
	probes := Probes{
		HostDirty:    func(context.Context) bool { return false },
		AvailableRAM: func(c context.Context) int64 { return availableRAMFromEnv(c, errEnv) },
		FreeVRAM:     func(context.Context) *int64 { return nil },
		ProcessNames: func(context.Context) map[string]struct{} { return nil },
		Sleep:        func(context.Context, time.Duration) error { sleeps++; return nil },
	}
	if reason, err := Admit(ctx, PreflightPolicy{MinAvailableRAMGiB: &minRAM}, probes, 0, -1); err != nil || reason != "ram_unobservable" || sleeps != 0 {
		t.Fatalf("RAM snapshot error must return ram_unobservable fail-fast: reason=%q err=%v sleeps=%d", reason, err, sleeps)
	}
	missingRAMEnv := func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"platform": "Linux"}, nil
	}
	if got := availableRAMFromEnv(ctx, missingRAMEnv); got >= 0 {
		t.Fatalf("missing mem_available_bytes should return <0, got %d", got)
	}
	zeroRAMEnv := func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"mem_available_bytes": int64(0)}, nil
	}
	probes.AvailableRAM = func(c context.Context) int64 { return availableRAMFromEnv(c, zeroRAMEnv) }
	if reason := CheckOnce(ctx, PreflightPolicy{MinAvailableRAMGiB: &minRAM}, probes); reason != "available_ram_below_threshold" {
		t.Fatalf("zero observed RAM should return available_ram_below_threshold, got %q", reason)
	}

	noNV := func(context.Context) map[string]any {
		return map[string]any{"status": "unavailable", "reason": "nvidia_smi_not_found"}
	}
	metalEnv := func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{
			"platform":            "Darwin",
			"architecture":        "arm64",
			"cpu_model":           "Apple M4 Max",
			"mem_available_bytes": int64(24 * GiB),
		}, nil
	}
	metalFree := freeVRAMFromProbes(ctx, "Darwin", noNV, nil, metalEnv)
	if metalFree == nil || *metalFree != 24*GiB {
		t.Fatalf("expected Apple Metal unified memory 24GiB, got %v", metalFree)
	}

	amdDetect := func(context.Context, string) map[string]any {
		return map[string]any{
			"status": "observed",
			"devices": []map[string]any{
				{"vendor": "amd", "memory_free_bytes": int64(16 * GiB)},
			},
		}
	}
	amdFree := freeVRAMFromProbes(ctx, "Linux", noNV, amdDetect, nil)
	if amdFree == nil || *amdFree != 16*GiB {
		t.Fatalf("expected AMD ROCm VRAM 16GiB, got %v", amdFree)
	}

	brokenNV := func(context.Context) map[string]any {
		return map[string]any{"status": "unavailable", "reason": "nvidia_driver_query_failed"}
	}
	if brokenFree := freeVRAMFromProbes(ctx, "Linux", brokenNV, func(context.Context, string) map[string]any {
		return map[string]any{"status": "unavailable", "reason": "no_amd_devices"}
	}, metalEnv); brokenFree != nil {
		t.Fatalf("broken NVIDIA probe must not fall back to host RAM, got %d", *brokenFree)
	}

	cpuLinuxEnv := func(context.Context, map[string]any) (map[string]any, error) {
		return map[string]any{"platform": "Linux", "architecture": "x86_64", "mem_available_bytes": int64(32 * GiB)}, nil
	}
	if cpuOnly := freeVRAMFromProbes(ctx, "Linux", noNV, func(context.Context, string) map[string]any {
		return map[string]any{"status": "unavailable", "reason": "no_amd_devices"}
	}, cpuLinuxEnv); cpuOnly != nil {
		t.Fatalf("CPU-only Linux host must return nil VRAM, got %d", *cpuOnly)
	}
}
