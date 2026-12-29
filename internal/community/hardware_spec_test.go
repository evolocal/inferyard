package community

import "testing"

func TestDeriveHardwareSpec(t *testing.T) {
	apple := DeriveHardwareSpec("Apple M5 Pro 64GB", "apple-m5-pro-64gb")
	if apple == nil || apple.Vendor != "apple" || apple.Accelerator != "unified" || apple.RAMGB == nil || *apple.RAMGB != 64 {
		t.Fatalf("unexpected apple spec: %+v", apple)
	}

	nvidia := DeriveHardwareSpec("RTX 4060 Laptop 8GB + 16GB RAM", "rtx-4060-laptop-8gb-16gb-ram")
	if nvidia == nil || nvidia.Vendor != "nvidia" || nvidia.Accelerator != "gpu" || nvidia.VRAMGB == nil || *nvidia.VRAMGB != 8 || nvidia.RAMGB == nil || *nvidia.RAMGB != 16 {
		t.Fatalf("unexpected nvidia spec: %+v", nvidia)
	}

	cpu := DeriveHardwareSpec("Intel Core i7-1255U + 38.8 GiB RAM", "intel-core-i7-1255u")
	if cpu == nil || cpu.Vendor != "intel" || cpu.Accelerator != "cpu" || cpu.RAMGB == nil || *cpu.RAMGB != 38.8 {
		t.Fatalf("unexpected cpu spec: %+v", cpu)
	}

	if unknown := DeriveHardwareSpec("Unknown Hardware", "unknown"); unknown != nil {
		t.Fatalf("expected nil for unknown hardware, got %+v", unknown)
	}
}

func TestBenchmarksTrackWebURL(t *testing.T) {
	t.Setenv("INFERYARD_COMMUNITY_WEBSITE_URL", "https://evolocal.ai")
	cases := []struct {
		suite string
		hw    string
		want  string
	}{
		{"", "", "https://evolocal.ai/benchmarks"},
		{"all", "all", "https://evolocal.ai/benchmarks"},
		{"zh-core", "", "https://evolocal.ai/benchmarks/core"},
		{"zh-vision", "Apple M5 Pro 64GB", "https://evolocal.ai/benchmarks/vision?hw=apple-m5-pro-64gb"},
		{"zh-os-ops", "", "https://evolocal.ai/benchmarks/os-ops"},
		{"agent-interaction", "rtx-4090-24gb", "https://evolocal.ai/benchmarks/agent?hw=rtx-4090-24gb"},
		{"zh-svg-pelican", "rtx-4090-24gb", "https://evolocal.ai/benchmarks/pelican"},
		{"", "Apple M5 Pro 64GB", "https://evolocal.ai/benchmarks/hardware?hw=apple-m5-pro-64gb"},
	}
	for _, tc := range cases {
		if got := BenchmarksTrackWebURL(tc.suite, tc.hw); got != tc.want {
			t.Errorf("BenchmarksTrackWebURL(%q, %q) = %q, want %q", tc.suite, tc.hw, got, tc.want)
		}
	}
}
