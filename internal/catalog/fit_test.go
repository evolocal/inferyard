package catalog

import (
	"reflect"
	"testing"
)

func ptrInt64(v int64) *int64       { return &v }
func ptrInt(v int) *int             { return &v }
func ptrFloat64(v float64) *float64 { return &v }

func TestExtractHardwareProfile(t *testing.T) {
	t.Run("apple silicon unified memory 0.75x", func(t *testing.T) {
		raw := []byte(`{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":42949672960,"models_disk_free_bytes":214748364800,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M3 Max","metal_supported":true}]}}}`)
		hw := ExtractHardwareProfile(raw)
		if hw.Platform != "Darwin" || hw.Backend != "metal" || hw.GPULabel != "Apple M3 Max" {
			t.Fatalf("unexpected apple profile: %+v", hw)
		}
		if want := int64(float64(64*GiB) * 0.75); hw.VRAMBytes != want {
			t.Fatalf("VRAMBytes = %d, want %d", hw.VRAMBytes, want)
		}
		if hw.DiskFreeBytes == nil || *hw.DiskFreeBytes != 200*GiB {
			t.Fatalf("DiskFreeBytes = %v, want %d", hw.DiskFreeBytes, 200*GiB)
		}
	})

	t.Run("macos below 15 rejects metal", func(t *testing.T) {
		raw := []byte(`{"platform":"Darwin","os_version":"14.7","apple_silicon":true,"memory_total_bytes":34359738368,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M2","metal_supported":true}]}}`)
		hw := ExtractHardwareProfile(raw)
		if hw.Backend != "cpu" || hw.VRAMBytes != 0 {
			t.Fatalf("expected macOS 14 fallback to cpu, got %+v", hw)
		}
	})

	t.Run("nvidia compute capability and single best gpu", func(t *testing.T) {
		raw := []byte(`{"platform":"Linux","memory":{"total_bytes":68719476736},"gpu":{"devices":[
			{"vendor":"NVIDIA","name":"GTX 1080 Ti","memory_total_bytes":11811160064,"compute_capability":"6.1"},
			{"vendor":"NVIDIA","name":"RTX 3060","memory_total_bytes":12884901888,"compute_capability":"8.6"},
			{"vendor":"NVIDIA","name":"RTX 4090","memory_total_bytes":25769803776,"compute_capability":"8.9"},
			{"vendor":"AMD","name":"RX 7900 XTX","memory_total_bytes":25769803776}
		]}}`)
		hw := ExtractHardwareProfile(raw)
		if hw.Backend != "cuda" || hw.VRAMBytes != 24*GiB || hw.GPULabel != "RTX 4090" {
			t.Fatalf("expected single best RTX 4090 24 GiB, got %+v", hw)
		}
	})

	t.Run("nvidia ineligible compute capability falls back to amd hip", func(t *testing.T) {
		raw := []byte(`{"platform":"Linux","memory_total_bytes":34359738368,"gpu":{"devices":[
			{"vendor":"NVIDIA","name":"GTX 1080","memory_total_bytes":8589934592,"compute_capability":"6.1"},
			{"vendor":"AMD","name":"Radeon RX 7800 XT","memory_total_bytes":17179869184}
		]}}`)
		hw := ExtractHardwareProfile(raw)
		if hw.Backend != "hip" || hw.VRAMBytes != 16*GiB || hw.GPULabel != "Radeon RX 7800 XT" {
			t.Fatalf("expected AMD HIP 16 GiB, got %+v", hw)
		}
	})
}

func TestEvaluateArtifactFitTiersAndSpecialRules(t *testing.T) {
	t.Run("cpu fallback when gpu backend unsupported", func(t *testing.T) {
		art := RawArtifact{ID: "cpu-ok", Platform: "linux/amd64", DownloadBytes: 4 * GiB}
		prof := RawProfile{
			Engine:             "llama-cpp",
			EstimatedMemBytes:  6 * GiB,
			MinRAMBytes:        6 * GiB,
			Platforms:          map[string][]string{"Linux": {"cuda", "cpu"}},
			RecommendedArgs:    []string{"-ngl", "99"},
			CPURecommendedArgs: []string{"-t", "8"},
		}
		hw := HardwareProfile{Platform: "Linux", Backend: "hip", VRAMBytes: 16 * GiB, RAMTotalBytes: 32 * GiB}
		fit := EvaluateArtifactFit(art, prof, hw)
		if fit.Level != FitFits || fit.Backend != "cpu" || fit.ReasonCode != "cpu_runs" || fit.MemCapBytes != 32*GiB {
			t.Fatalf("unexpected CPU fallback fit: %+v", fit)
		}
		if args := profileArgsForBackend(prof, fit.Backend); !reflect.DeepEqual(args, []string{"-t", "8"}) {
			t.Fatalf("cpu args = %v, want [-t 8]", args)
		}
	})

	t.Run("amd hip and rocm match default linux and windows gpu platforms", func(t *testing.T) {
		for _, tc := range []struct {
			artPlat, sys, backend string
			explicitPlatforms     map[string][]string
		}{
			{"linux/amd64", "Linux", "hip", nil},
			{"linux/amd64", "Linux", "rocm", nil},
			{"windows/amd64", "Windows", "hip", nil},
			{"windows/amd64", "Windows", "rocm", nil},
			{"any", "Linux", "hip", map[string][]string{"Linux": {"cuda", "rocm", "cpu"}}},
			{"any", "Windows", "rocm", map[string][]string{"Windows": {"cuda", "hip", "cpu"}}},
		} {
			art := RawArtifact{ID: "amd-gpu", Platform: tc.artPlat, DownloadBytes: 4 * GiB}
			prof := RawProfile{
				Engine:             "llama-cpp",
				EstimatedMemBytes:  6 * GiB,
				MinRAMBytes:        6 * GiB,
				Platforms:          tc.explicitPlatforms,
				RecommendedArgs:    []string{"-ngl", "99"},
				CPURecommendedArgs: []string{"-t", "8"},
			}
			hw := HardwareProfile{Platform: tc.sys, Backend: tc.backend, VRAMBytes: 16 * GiB, RAMTotalBytes: 32 * GiB}
			fit := EvaluateArtifactFit(art, prof, hw)
			if fit.Level != FitOptimal || fit.Backend != tc.backend || fit.MemCapBytes != 16*GiB || !fit.UsesVRAMBudget() {
				t.Fatalf("AMD GPU (%+v) unexpectedly degraded or failed: %+v", tc, fit)
			}
		}
	})

	t.Run("max_vram_bytes caps tier to fits", func(t *testing.T) {
		art := RawArtifact{ID: "small-tier", Platform: "any", DownloadBytes: 4 * GiB}
		prof := RawProfile{Engine: "llama-cpp", EstimatedMemBytes: 5 * GiB, MaxVRAMBytes: ptrInt64(6 * GiB)}
		hw := HardwareProfile{Platform: "Linux", Backend: "cuda", VRAMBytes: 24 * GiB, RAMTotalBytes: 64 * GiB}
		fit := EvaluateArtifactFit(art, prof, hw)
		if fit.Level != FitFits || fit.ReasonCode != "smaller_tier_available" {
			t.Fatalf("expected max_vram cap fits/smaller_tier_available, got %+v", fit)
		}
	})

	t.Run("polystrata mac and pc hybrid sizing", func(t *testing.T) {
		art := RawArtifact{ID: "ps-1", Platform: "any", Format: "strata_pack", DownloadBytes: 50 * GiB}
		prof := RawProfile{
			Engine:            "strata",
			EstimatedMemBytes: 45 * GiB,
			MinRAMBytes:       48 * GiB,
			MinVRAMBytes:      ptrInt64(12 * GiB),
			Platforms:         map[string][]string{"Darwin": {"metal"}, "Windows": {"cuda", "hip"}},
			PolystrataSizing:  &PolystrataSizing{MacResidentBytes: 44 * GiB, RAMNeededBytes: 33 * GiB},
		}
		mac64 := HardwareProfile{Platform: "Darwin", Backend: "metal", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB}
		if fit := EvaluateArtifactFit(art, prof, mac64); fit.Level != FitHybrid || fit.ReasonCode != "hybrid_offload" {
			t.Fatalf("mac64 hybrid fit = %+v", fit)
		}
		mac32 := HardwareProfile{Platform: "Darwin", Backend: "metal", RAMTotalBytes: 32 * GiB, VRAMBytes: 24 * GiB}
		wantNeed44 := int64(float64(prof.PolystrataSizing.MacResidentBytes) / HostMemoryFraction)
		if fit := EvaluateArtifactFit(art, prof, mac32); fit.Level != FitIncompatible || fit.ReasonCode != "insufficient_ram" || fit.ReasonBytes == nil || *fit.ReasonBytes != wantNeed44 {
			t.Fatalf("mac32 should be incompatible/insufficient_ram with 0.75 threshold, got %+v", fit)
		}
		smallProf := prof
		smallProf.PolystrataSizing = &PolystrataSizing{MacResidentBytes: 24 * GiB, RAMNeededBytes: 32 * GiB}
		if fit := EvaluateArtifactFit(art, smallProf, mac32); fit.Level != FitHybrid || fit.ReasonCode != "hybrid_offload" {
			t.Fatalf("mac32 at exact 0.75 boundary should fit hybrid, got %+v", fit)
		}
		overProf := prof
		overProf.PolystrataSizing = &PolystrataSizing{MacResidentBytes: 25 * GiB, RAMNeededBytes: 32 * GiB}
		wantNeed25 := int64(float64(overProf.PolystrataSizing.MacResidentBytes) / HostMemoryFraction)
		if fit := EvaluateArtifactFit(art, overProf, mac32); fit.Level != FitIncompatible || fit.ReasonCode != "insufficient_ram" || fit.ReasonBytes == nil || *fit.ReasonBytes != wantNeed25 {
			t.Fatalf("mac32 above 0.75 should report need using 0.75, got %+v", fit)
		}
		pc := HardwareProfile{Platform: "Windows", Backend: "cuda", RAMTotalBytes: 32 * GiB, VRAMBytes: 12*GiB - 256*1024*1024}
		if fit := EvaluateArtifactFit(art, prof, pc); fit.Level != FitHybrid || fit.ReasonCode != "hybrid_offload" {
			t.Fatalf("pc hybrid tolerance fit = %+v", fit)
		}
	})

	t.Run("default min_disk_bytes derived when omitted", func(t *testing.T) {
		art := RawArtifact{ID: "disk-check", Platform: "any", DownloadBytes: 10 * GiB}
		prof := RawProfile{Engine: "llama-cpp", EstimatedMemBytes: 12 * GiB}
		hw := HardwareProfile{Platform: "Linux", Backend: "cuda", VRAMBytes: 24 * GiB, RAMTotalBytes: 64 * GiB, DiskFreeBytes: ptrInt64(12 * GiB)}
		fit := EvaluateArtifactFit(art, prof, hw)
		wantMinDisk := DefaultMinDiskBytes(10 * GiB)
		if fit.Level != FitIncompatible || fit.ReasonCode != "insufficient_disk" || fit.ReasonBytes == nil || *fit.ReasonBytes != wantMinDisk {
			t.Fatalf("expected insufficient_disk %d, got %+v", wantMinDisk, fit)
		}
	})

	t.Run("recommended_args_backends filtering", func(t *testing.T) {
		prof := RawProfile{RecommendedArgs: []string{"-fa", "on"}, RecommendedArgsBackends: []string{"cuda"}}
		if got := profileArgsForBackend(prof, "cuda"); !reflect.DeepEqual(got, []string{"-fa", "on"}) {
			t.Fatalf("cuda args = %v", got)
		}
		if got := profileArgsForBackend(prof, "metal"); len(got) != 0 {
			t.Fatalf("metal should drop cuda-only args, got %v", got)
		}
	})
}

func TestClassifyArtifactFit(t *testing.T) {
	mac16 := HardwareProfile{Platform: "Darwin", Backend: "metal", RAMTotalBytes: 16 * GiB, VRAMBytes: 12 * GiB}
	if got := ClassifyArtifactFit(mac16, 6*GiB); got != FitOptimal {
		t.Fatalf("mac16 6GiB = %q, want optimal", got)
	}
	if got := ClassifyArtifactFit(mac16, 8*GiB); got != FitFits {
		t.Fatalf("mac16 8GiB = %q, want fits", got)
	}
	if got := ClassifyArtifactFit(mac16, 10*GiB); got != FitTight {
		t.Fatalf("mac16 10GiB = %q, want tight", got)
	}
	if got := ClassifyArtifactFit(mac16, 12*GiB); got != FitIncompatible {
		t.Fatalf("mac16 12GiB must not claim hybrid on unified memory, got %q", got)
	}

	rtx3060 := HardwareProfile{Platform: "Windows", Backend: "cuda", VRAMBytes: 12 * GiB, RAMTotalBytes: 64 * GiB}
	if got := ClassifyArtifactFit(rtx3060, 15*GiB); got != FitHybrid {
		t.Fatalf("rtx3060 15GiB with 64GiB RAM = %q, want hybrid", got)
	}
	if got := ClassifyArtifactFit(rtx3060, 60*GiB); got != FitIncompatible {
		t.Fatalf("rtx3060 60GiB = %q, want incompatible", got)
	}

	cpu32 := HardwareProfile{Platform: "Linux", Backend: "cpu", RAMTotalBytes: 32 * GiB}
	if got := ClassifyArtifactFit(cpu32, 10*GiB); got != FitFits {
		t.Fatalf("cpu32 10GiB = %q, want fits", got)
	}
	if got := ClassifyArtifactFit(cpu32, 20*GiB); got != FitTight {
		t.Fatalf("cpu32 20GiB = %q, want tight", got)
	}
	if got := ClassifyArtifactFit(cpu32, 30*GiB); got != FitIncompatible {
		t.Fatalf("cpu32 30GiB = %q, want incompatible", got)
	}
}

func TestSplashHardwareGateAndDualFormatRecommendation(t *testing.T) {
	artGGUF := RawArtifact{
		ID: "qwen-gguf", Format: "gguf", Platform: "any", DownloadBytes: 4 * GiB,
		Profiles: []RawProfile{{Engine: "llama-cpp", EstimatedMemBytes: 6 * GiB, QualityRank: 80}},
	}
	artMLX := RawArtifact{
		ID: "qwen-mlx", Format: "directory", Platform: "darwin/arm64", DownloadBytes: 4 * GiB,
		Profiles: []RawProfile{{Engine: "mlx-lm", EstimatedMemBytes: 6 * GiB, QualityRank: 90}},
	}
	artStrata := RawArtifact{
		ID: "qwen-strata", Format: "strata_pack", Platform: "any", DownloadBytes: 4 * GiB,
		Profiles: []RawProfile{{Engine: "strata", EstimatedMemBytes: 6 * GiB, QualityRank: 95}},
	}
	splashProf := RawProfile{Engine: "splash", EstimatedMemBytes: 6 * GiB, Platforms: map[string][]string{"Darwin": {"metal"}}}

	m3OK := HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "26.4", GPULabel: "Apple M3 Max", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB}
	m2Bad := HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "26.4", GPULabel: "Apple M2 Max", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB}
	osBad := HardwareProfile{Platform: "Darwin", Backend: "metal", OSVersion: "26.3", GPULabel: "Apple M4 Pro", RAMTotalBytes: 64 * GiB, VRAMBytes: 48 * GiB}

	if fit := EvaluateArtifactFit(artGGUF, splashProf, m3OK); fit.Level == FitIncompatible {
		t.Fatalf("expected M3/26.4 splash fit, got %+v", fit)
	}
	if fit := EvaluateArtifactFit(artGGUF, splashProf, m2Bad); fit.Level != FitIncompatible || fit.ReasonCode != "apple_silicon_gen_unsupported" {
		t.Fatalf("expected M2 apple_silicon_gen_unsupported, got %+v", fit)
	}
	if fit := EvaluateArtifactFit(artGGUF, splashProf, osBad); fit.Level != FitIncompatible || fit.ReasonCode != "macos_version_unsupported" {
		t.Fatalf("expected macOS 26.3 macos_version_unsupported, got %+v", fit)
	}

	cat := &RawCatalog{Models: []RawModel{{
		ID: "qwen3", FeaturedRank: 100, MaxContext: 32768,
		Artifacts: []RawArtifact{artGGUF, artMLX, artStrata},
	}}}
	snapOK := RecommendCatalog(cat, nil, m3OK, RecommendOptions{Engine: "splash", OnlyCompatible: true})
	if len(snapOK.Families) != 1 || len(snapOK.Families[0].Variants) != 2 {
		t.Fatalf("expected splash to match both GGUF and MLX directory variants (2 total), got %+v", snapOK.Families)
	}
	gotIDs := map[string]bool{}
	for _, v := range snapOK.Families[0].Variants {
		gotIDs[v.ID] = true
		if v.Engine != "splash" {
			t.Fatalf("variant %s engine = %q, want splash", v.ID, v.Engine)
		}
	}
	if !gotIDs["qwen-gguf"] || !gotIDs["qwen-mlx"] || gotIDs["qwen-strata"] {
		t.Fatalf("unexpected matched splash variants: %v", gotIDs)
	}

	if snapM2 := RecommendCatalog(cat, nil, m2Bad, RecommendOptions{Engine: "splash", OnlyCompatible: true}); len(snapM2.Families) != 0 {
		t.Fatalf("expected 0 splash families on M2, got %d", len(snapM2.Families))
	}
	if snapOldOS := RecommendCatalog(cat, nil, osBad, RecommendOptions{Engine: "splash", OnlyCompatible: true}); len(snapOldOS.Families) != 0 {
		t.Fatalf("expected 0 splash families on macOS 26.3, got %d", len(snapOldOS.Families))
	}

	genericAppleRaw := []byte(`{"platform":"Darwin","os_version":"26.4","apple_silicon":true,"memory_total_bytes":68719476736,"gpu":{"devices":[{"vendor":"Apple","name":"","metal_supported":true}]}}`)
	genericApple := ExtractHardwareProfile(genericAppleRaw)
	if genericApple.GPULabel != "Apple Silicon" || genericApple.Backend != "metal" {
		t.Fatalf("unexpected generic Apple Silicon profile: %+v", genericApple)
	}
	if fit := EvaluateArtifactFit(artGGUF, splashProf, genericApple); fit.Level == FitIncompatible {
		t.Fatalf("generic Apple Silicon GPU label must not falsely fail splash gen gate: %+v", fit)
	}
}

func TestEstimateCalibratedModelMemoryGBGuardrails(t *testing.T) {
	gib := func(v float64) int64 { return int64(v * float64(GiB)) }

	if _, _, _, ok := EstimateCalibratedModelMemoryGB(gib(33.13), gib(16.22), 8192, 8192, 1.0, 1.0); ok {
		t.Fatal("calibrated < downloadBytes must fall back to heuristic")
	}
	if _, _, _, ok := EstimateCalibratedModelMemoryGB(gib(16.45), gib(27.76), 8192, 8192, 1.0, 1.0); ok {
		t.Fatal("calibrated > heuristic must fall back to heuristic")
	}
	if _, _, _, ok := EstimateCalibratedModelMemoryGB(gib(10), 0, 8192, 8192, 1.0, 1.0); ok {
		t.Fatal("zero calibratedMemBytes must return ok=false")
	}
	w, kv, tot, ok := EstimateCalibratedModelMemoryGB(gib(40.0), gib(46.0), 8192, 8192, 1.0, 1.0)
	if !ok || tot != 46.0 || roundMemoryGB(w+kv) != tot {
		t.Fatalf("in-range calibrated memory failed: w=%.2f kv=%.2f tot=%.2f ok=%v", w, kv, tot, ok)
	}
	_, _, tot64k, ok64k := EstimateCalibratedModelMemoryGB(gib(40.0), gib(46.0), 8192, 65536, 1.0, 1.0)
	if !ok64k || tot64k <= 46.0 {
		t.Fatalf("in-range context scaling failed: tot64k=%.2f ok=%v", tot64k, ok64k)
	}
}

func TestDiscreteGPUAndLaunchMemoryPoolsOrderIndependent(t *testing.T) {
	devAMD := `{"vendor":"AMD","name":"RX 7900 XTX","memory_kind":"dedicated","memory_total_bytes":25769803776,"memory_free_bytes":23622320128}`
	devNV := `{"vendor":"NVIDIA","name":"RTX 3060","memory_kind":"dedicated","memory_total_bytes":12884901888,"memory_free_bytes":11811160064,"compute_capability":"8.6"}`
	devOldNV := `{"vendor":"NVIDIA","name":"GTX 1080 Ti","memory_kind":"dedicated","memory_total_bytes":11811160064,"memory_free_bytes":10737418240,"compute_capability":"6.1"}`
	devShared := `{"vendor":"AMD","name":"Radeon Graphics","memory_kind":"shared_host","memory_total_bytes":34359738368,"memory_free_bytes":30064771072}`

	orders := [][]string{
		{devAMD, devNV, devOldNV, devShared},
		{devNV, devAMD, devShared, devOldNV},
		{devShared, devOldNV, devAMD, devNV},
		{devOldNV, devShared, devNV, devAMD},
	}
	for idx, devs := range orders {
		raw := []byte(`{"platform":"Linux","memory_total_bytes":68719476736,"memory_available_bytes":51539607552,"gpu":{"devices":[` +
			devs[0] + `,` + devs[1] + `,` + devs[2] + `,` + devs[3] + `]}}`)
		hw := ExtractHardwareProfile(raw)
		if hw.Backend != "cuda" || hw.VRAMBytes != 12*GiB || hw.GPULabel != "RTX 3060" {
			t.Fatalf("order %d: ExtractHardwareProfile = %+v, want cuda/RTX 3060/12GiB", idx, hw)
		}
		_, primary := LaunchMemoryPools(raw)
		if !primary.Known || primary.UsingHostPool || primary.TotalGB != 12.0 {
			t.Fatalf("order %d: LaunchMemoryPools primary = %+v, want dedicated 12.0 GiB", idx, primary)
		}
	}

	tieA := `{"platform":"Linux","memory_total_bytes":68719476736,"gpu":{"devices":[{"vendor":"NVIDIA","name":"RTX 4090","memory_total_bytes":25769803776,"compute_capability":"8.9"},{"vendor":"NVIDIA","name":"RTX 3090","memory_total_bytes":25769803776,"compute_capability":"8.6"}]}}`
	tieB := `{"platform":"Linux","memory_total_bytes":68719476736,"gpu":{"devices":[{"vendor":"NVIDIA","name":"RTX 3090","memory_total_bytes":25769803776,"compute_capability":"8.6"},{"vendor":"NVIDIA","name":"RTX 4090","memory_total_bytes":25769803776,"compute_capability":"8.9"}]}}`
	hwA, hwB := ExtractHardwareProfile([]byte(tieA)), ExtractHardwareProfile([]byte(tieB))
	if hwA.GPULabel != hwB.GPULabel || hwA.VRAMBytes != hwB.VRAMBytes || hwA.Backend != hwB.Backend {
		t.Fatalf("tie-breaking depended on order: A=%+v B=%+v", hwA, hwB)
	}
}
