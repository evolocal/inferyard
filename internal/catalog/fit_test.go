package catalog

import (
	"os"
	"path/filepath"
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
		if fit := EvaluateArtifactFit(art, prof, mac32); fit.Level != FitIncompatible || fit.ReasonCode != "insufficient_ram" {
			t.Fatalf("mac32 should be incompatible/insufficient_ram, got %+v", fit)
		}
		// PC 32 GiB RAM + 1.5 GiB tolerance (33.5 GiB) >= 33 GiB need, and 11.6 GiB + 512 MiB >= 12 GiB VRAM.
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

func TestRecommendCatalogSpotlightBalancedFillAndPassRate(t *testing.T) {
	cat := &RawCatalog{
		SourceKind: "bundled",
		Models: []RawModel{
			{ID: "fam-a", Title: "A", FeaturedRank: 50, Intents: []string{"balanced"}, Artifacts: []RawArtifact{{ID: "a1", Platform: "any", DownloadBytes: 4 * GiB, Profiles: []RawProfile{{Engine: "llama-cpp", EstimatedMemBytes: 5 * GiB}}}}},
			{ID: "fam-b", Title: "B", FeaturedRank: 40, Intents: []string{"balanced"}, Artifacts: []RawArtifact{{ID: "b1", Platform: "any", DownloadBytes: 4 * GiB, Profiles: []RawProfile{{Engine: "llama-cpp", EstimatedMemBytes: 5 * GiB}}}}},
			{ID: "fam-c", Title: "C", FeaturedRank: 30, Intents: []string{"coding"}, Artifacts: []RawArtifact{{ID: "c1", Platform: "any", DownloadBytes: 4 * GiB, Profiles: []RawProfile{{Engine: "llama-cpp", EstimatedMemBytes: 5 * GiB}}}}},
			{ID: "fam-d", Title: "D", FeaturedRank: 20, Intents: []string{"balanced"}, Artifacts: []RawArtifact{{ID: "d1", Platform: "any", DownloadBytes: 4 * GiB, Profiles: []RawProfile{{Engine: "llama-cpp", EstimatedMemBytes: 5 * GiB}}}}},
		},
	}
	ev := map[string][]RawEvidence{
		"a1": {{Engine: "llama-cpp", Backends: []string{"cuda"}, ReasoningMode: "on", Passed: ptrInt(80), Total: ptrInt(100), PassRate: ptrFloat64(0.80), SpeedTPS: ptrFloat64(50)}},
		"b1": {{Engine: "llama-cpp", Backends: []string{"cuda"}, ReasoningMode: "on", Passed: ptrInt(95), Total: ptrInt(100), PassRate: ptrFloat64(0.95), SpeedTPS: ptrFloat64(45)}},
		"c1": {{Engine: "llama-cpp", Backends: []string{"cuda"}, ReasoningMode: "on", Passed: ptrInt(85), Total: ptrInt(100), PassRate: ptrFloat64(0.85), SpeedTPS: ptrFloat64(40)}},
		"d1": {{Engine: "llama-cpp", Backends: []string{"cuda"}, ReasoningMode: "on", Passed: ptrInt(70), Total: ptrInt(100), PassRate: ptrFloat64(0.70), SpeedTPS: ptrFloat64(60)}},
	}
	hw := HardwareProfile{Platform: "Linux", Backend: "cuda", VRAMBytes: 24 * GiB, RAMTotalBytes: 64 * GiB}
	snap := RecommendCatalog(cat, ev, hw, RecommendOptions{})
	if snap.Spotlight.Primary == nil || snap.Spotlight.Primary.FamilyID != "fam-b" {
		t.Fatalf("expected highest pass_rate fam-b as primary, got %+v", snap.Spotlight.Primary)
	}
	wantRoles := []string{"coding", "balanced", "balanced"}
	if len(snap.Spotlight.SidePicks) != len(wantRoles) {
		t.Fatalf("side_picks = %+v, want 3 picks", snap.Spotlight.SidePicks)
	}
	for i, role := range wantRoles {
		if snap.Spotlight.SidePicks[i].Role != role {
			t.Fatalf("side_picks[%d].Role = %q, want %q (all=%+v)", i, snap.Spotlight.SidePicks[i].Role, role, snap.Spotlight.SidePicks)
		}
	}
}

func TestFindModelsDirFromBundleAndDeepExecutable(t *testing.T) {
	t.Run("app bundle Resources/models when cwd is root", func(t *testing.T) {
		root := t.TempDir()
		bundleModels := filepath.Join(root, "PreviewHost.app", "Contents", "Resources", "models")
		if err := os.MkdirAll(bundleModels, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bundleModels, "catalog.json"), []byte(`{"models":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(root, "PreviewHost.app", "Contents", "MacOS", "PreviewHost")
		if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := findModelsDirFrom(string(filepath.Separator), exe); got != bundleModels {
			t.Fatalf("findModelsDirFrom(/, bundle exe) = %q, want %q", got, bundleModels)
		}
	})

	t.Run("9-level deep DerivedData PreviewHost executable walks up to repo models", func(t *testing.T) {
		repo := t.TempDir()
		repoModels := filepath.Join(repo, "models")
		if err := os.MkdirAll(repoModels, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repoModels, "catalog.json"), []byte(`{"models":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		exe := filepath.Join(repo, "studio", "build", "ui-derived-data", "Build", "Products", "Debug", "PreviewHost.app", "Contents", "MacOS", "PreviewHost")
		if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := findModelsDirFrom(string(filepath.Separator), exe); got != repoModels {
			t.Fatalf("findModelsDirFrom(/, 9-level exe) = %q, want %q", got, repoModels)
		}
	})
}

func TestCacheDirAndHasCachedBundle(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", dir)
	if got := CacheDir(); got != dir {
		t.Fatalf("CacheDir() = %q, want %q", got, dir)
	}
	if HasCachedBundle() {
		t.Fatal("expected HasCachedBundle()=false on empty cache dir")
	}
	bundlePath := filepath.Join(dir, cacheBundleName)
	if err := os.Mkdir(bundlePath, 0o755); err != nil {
		t.Fatal(err)
	}
	if HasCachedBundle() {
		t.Fatal("expected HasCachedBundle()=false when catalog.bundle.json is a directory")
	}
	if err := os.Remove(bundlePath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundlePath, []byte(`{"catalog":{"models":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if !HasCachedBundle() {
		t.Fatal("expected HasCachedBundle()=true when catalog.bundle.json exists")
	}
	fp1 := CachedBundleFingerprint()
	if fp1 == "" {
		t.Fatal("expected non-empty CachedBundleFingerprint() when catalog.bundle.json exists")
	}
	if err := os.WriteFile(bundlePath, []byte(`{"catalog":{"models":[{"id":"m1"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fp2 := CachedBundleFingerprint()
	if fp2 == "" || fp2 == fp1 {
		t.Fatalf("expected fingerprint to change after catalog.bundle.json update: before=%q after=%q", fp1, fp2)
	}
	if err := os.Remove(bundlePath); err != nil {
		t.Fatal(err)
	}
	if HasCachedBundle() || CachedBundleFingerprint() != "" {
		t.Fatal("expected empty fingerprint after removing catalog.bundle.json")
	}
}
