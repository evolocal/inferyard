package community

import "testing"

func TestDeriveHardwareSpec(t *testing.T) {
	apple := DeriveHardwareSpec("Apple M5 Pro 64GB", "apple-m5-pro-64gb")
	if apple == nil || apple.Vendor != "apple" || apple.Accelerator != "unified" || apple.RAMGB == nil || *apple.RAMGB != 64 || apple.VRAMGB != nil {
		t.Fatalf("unexpected apple spec: %+v", apple)
	}

	nvidia := DeriveHardwareSpec("RTX 4060 Laptop 8GB + 16GB RAM", "rtx-4060-laptop-8gb-16gb-ram")
	if nvidia == nil || nvidia.Vendor != "nvidia" || nvidia.Accelerator != "gpu" || nvidia.VRAMGB == nil || *nvidia.VRAMGB != 8 || nvidia.RAMGB == nil || *nvidia.RAMGB != 16 {
		t.Fatalf("unexpected nvidia spec: %+v", nvidia)
	}

	rtxHostRAM := DeriveHardwareSpec("NVIDIA GeForce RTX 4090 · Intel Core i9-14900K · 64GB", "nvidia-geforce-rtx-4090-intel-core-i9-14900k-64gb")
	if rtxHostRAM == nil || rtxHostRAM.Vendor != "nvidia" || rtxHostRAM.Accelerator != "gpu" || rtxHostRAM.ChipFamily != "RTX 4090" || rtxHostRAM.RAMGB == nil || *rtxHostRAM.RAMGB != 64 || rtxHostRAM.VRAMGB != nil {
		t.Fatalf("unexpected rtx host ram spec: %+v", rtxHostRAM)
	}

	rtxShareCard := DeriveHardwareSpec("Intel Core i9-14900K · NVIDIA GeForce RTX 4090 · 64GB", "intel-core-i9-14900k-nvidia-geforce-rtx-4090-64gb")
	if rtxShareCard == nil || rtxShareCard.Vendor != "nvidia" || rtxShareCard.Accelerator != "gpu" || rtxShareCard.RAMGB == nil || *rtxShareCard.RAMGB != 64 || rtxShareCard.VRAMGB != nil {
		t.Fatalf("unexpected share card host ram spec: %+v", rtxShareCard)
	}

	rtxExplicitRAM := DeriveHardwareSpec("NVIDIA GeForce RTX 4090 (64GB RAM)", "nvidia-geforce-rtx-4090-64gb-ram")
	if rtxExplicitRAM == nil || rtxExplicitRAM.RAMGB == nil || *rtxExplicitRAM.RAMGB != 64 || rtxExplicitRAM.VRAMGB != nil {
		t.Fatalf("unexpected explicit ram spec: %+v", rtxExplicitRAM)
	}

	rxGPU := DeriveHardwareSpec("RX 7900 XTX · Ryzen 7 · 64GB", "rx-7900-xtx-ryzen-7-64gb")
	if rxGPU == nil || rxGPU.Vendor != "amd" || rxGPU.Accelerator != "gpu" || rxGPU.ChipFamily != "RX 7900 XTX" || rxGPU.RAMGB == nil || *rxGPU.RAMGB != 64 || rxGPU.VRAMGB != nil {
		t.Fatalf("unexpected rx 7900 xtx spec: %+v", rxGPU)
	}

	rxWithVRAM := DeriveHardwareSpec("Ubuntu 24.04 · RX 7900 XTX 24GB", "ubuntu-24-04-rx-7900-xtx-24gb")
	if rxWithVRAM == nil || rxWithVRAM.Vendor != "amd" || rxWithVRAM.Accelerator != "gpu" || rxWithVRAM.VRAMGB == nil || *rxWithVRAM.VRAMGB != 24 || rxWithVRAM.RAMGB != nil {
		t.Fatalf("unexpected rx 7900 xtx vram spec: %+v", rxWithVRAM)
	}

	strixHalo := DeriveHardwareSpec("AMD Radeon 8060S Graphics · AMD Ryzen AI Max+ 395 · 128GB", "amd-radeon-8060s-graphics-amd-ryzen-ai-max-395-128gb")
	if strixHalo == nil || strixHalo.Vendor != "amd" || strixHalo.Accelerator != "unified" || strixHalo.ChipFamily != "RYZEN AI MAX+ 395" || strixHalo.RAMGB == nil || *strixHalo.RAMGB != 128 || strixHalo.VRAMGB != nil {
		t.Fatalf("unexpected strix halo spec: %+v", strixHalo)
	}

	arc := DeriveHardwareSpec("Arc A770 16GB VRAM + 32GB RAM", "arc-a770-16gb-vram-32gb-ram")
	if arc == nil || arc.Vendor != "intel" || arc.Accelerator != "gpu" || arc.ChipFamily != "Intel ARC A770" || arc.VRAMGB == nil || *arc.VRAMGB != 16 || arc.RAMGB == nil || *arc.RAMGB != 32 {
		t.Fatalf("unexpected arc spec: %+v", arc)
	}

	cpu := DeriveHardwareSpec("Intel Core i7-1255U + 38.8 GiB RAM", "intel-core-i7-1255u")
	if cpu == nil || cpu.Vendor != "intel" || cpu.Accelerator != "cpu" || cpu.RAMGB == nil || *cpu.RAMGB != 38.8 || cpu.VRAMGB != nil {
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
