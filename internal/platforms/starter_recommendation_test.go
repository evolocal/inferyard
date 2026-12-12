package platforms

import (
	"encoding/json"
	"testing"

	"inferyard/internal/catalog"
)

func TestRecommendationStarterMatchesCatalog(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	cat, evidence, _, err := catalog.LoadBestCatalog()
	if err != nil {
		t.Fatal(err)
	}
	mac32 := darwinM5Pro64G()
	mac32["memory_total_bytes"], mac32["memory_available_bytes"] = 32*GIB, 24*GIB
	for _, hw := range []map[string]any{darwinM5Pro64G(), mac32, windowsRTX4060(), windowsRTX5090(), linuxMX550(), testHW("Linux", 16, 80, nil, "x64", nil)} {
		raw, err := json.Marshal(hw)
		if err != nil {
			t.Fatal(err)
		}
		snap := catalog.RecommendCatalog(cat, evidence, catalog.ExtractHardwareProfile(raw), catalog.RecommendOptions{})
		rec := RecommendStarter(hw, nil)
		if p := snap.Spotlight.Primary; p == nil || p.ArtifactID != rec["model_id"] {
			t.Errorf("%s RAM=%v catalog=%+v starter=%s", hw["platform"], hw["memory_total_bytes"], p, rec["model_id"])
		}
	}
}

func TestStarterReportsTheBudgetThatBlockedLaunch(t *testing.T) {
	hw := windowsRTX5090()
	gpu := hw["gpu"].(map[string]any)["devices"].([]map[string]any)[0]
	for _, tc := range []struct {
		disk, vram int64
		want       string
	}{
		{500 * GIB, 0, "insufficient_vram"},
		{500 * GIB, 128 * MIB, "insufficient_vram"},
		{100 * GIB, 0, "insufficient_vram"},
		{0, 0, "insufficient_disk_space"},
	} {
		hw["disk_free_bytes"], gpu["memory_free_bytes"] = tc.disk, tc.vram
		rec := RecommendStarter(hw, nil)
		if rec["status"] != "blocked" || rec["reason"] != tc.want || rec["model_id"] != nil {
			t.Errorf("disk=%d VRAM=%d: want %s, got %+v", tc.disk, tc.vram, tc.want, rec)
		}
	}
}

func testHW(platform string, ramGiB, diskGiB int64, gpu map[string]any, arch string, extra map[string]any) map[string]any {
	devs := []map[string]any{}
	if gpu != nil {
		devs = append(devs, gpu)
	}
	hw := map[string]any{
		"platform":           platform,
		"architecture":       arch,
		"memory_total_bytes": ramGiB * GIB,
		"disk_free_bytes":    diskGiB * GIB,
		"gpu":                map[string]any{"devices": devs},
	}
	for k, v := range extra {
		hw[k] = v
	}
	return hw
}

func darwinM5Pro64G() map[string]any {
	return testHW("Darwin", 64, 200, map[string]any{
		"name": "Apple M5 Pro", "vendor": "apple", "metal_supported": true, "memory_kind": "shared_host",
	}, "arm64", map[string]any{
		"apple_silicon": true, "os_version": "26.4", "cpu_model": "Apple M5 Pro",
		"logical_cpus": int64(18), "memory_available_bytes": 52 * GIB, "xcode_clt_installed": false,
	})
}

func windowsRTX4060() map[string]any {
	return testHW("Windows", 16, 150, map[string]any{
		"name": "NVIDIA GeForce RTX 4060", "vendor": "nvidia",
		"memory_total_bytes": 8188 * MIB, "driver_version": "595.79", "compute_capability": "8.9",
	}, "x64", map[string]any{
		"cpu_model": "12th Gen Intel Core i5-12400F", "logical_cpus": int64(12),
		"memory_available_bytes": 11 * GIB, "page_file_total_bytes": 8 * GIB,
		"cpu_features": map[string]any{"avx2": true, "avx512": false},
	})
}

func linuxMX550() map[string]any {
	return testHW("Linux", 39, 180, map[string]any{
		"name": "NVIDIA GeForce MX550", "vendor": "nvidia",
		"memory_total_bytes": 2048 * MIB, "driver_version": "595.58", "compute_capability": "7.5",
	}, "x64", map[string]any{
		"cpu_model": "12th Gen Intel Core i5-1240P", "logical_cpus": int64(16),
		"memory_available_bytes": 34 * GIB,
		"cpu_features":           map[string]any{"avx2": true, "avx512": false},
	})
}

func windowsRTX5090() map[string]any {
	return testHW("Windows", 128, 500, map[string]any{
		"name": "NVIDIA GeForce RTX 5090", "vendor": "nvidia",
		"memory_total_bytes": 32 * GIB, "driver_version": "595.79", "compute_capability": "12.0",
	}, "x64", map[string]any{
		"cpu_model": "AMD Ryzen 9 9950X", "logical_cpus": int64(32),
		"memory_available_bytes": 110 * GIB, "page_file_total_bytes": 32 * GIB,
		"cpu_features": map[string]any{"avx2": true, "avx512": true},
	})
}

func altModelIDs(rec map[string]any) []string {
	alts := asMapSlice(rec["alternatives"])
	ids := make([]string, len(alts))
	for i, a := range alts {
		ids[i] = asString(a["model_id"])
	}
	return ids
}

func assertStringSlice(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("slice len mismatch: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("slice[%d]: got %q, want %q (all=%v)", i, got[i], want[i], got)
		}
	}
}

func TestStarterRecommendProfiles(t *testing.T) {
	t.Run("macos_m5_pro_64g_and_32g", func(t *testing.T) {
		rec := RecommendStarter(darwinM5Pro64G(), nil)
		if asString(rec["status"]) != "recommended" || asString(rec["engine"]) != "llama-cpp" ||
			asString(rec["model_id"]) != "model-qwen4-35b-a3b-gsq-rco-iq3xxs-strata" || asString(rec["reason"]) != "benchmark_hardware_fit" {
			t.Fatalf("unexpected m5 pro 64g rec: %+v", rec)
		}
		bench := asMap(rec["benchmark"])
		if bench["reasoning_mode"] != "on" || asInt64Default(bench["passed"], 0) != 119 || asInt64Default(bench["total"], 0) != 120 || asFloat64Default(bench["speed_tps"], 0) != 63.5 {
			t.Fatalf("unexpected benchmark: %+v", bench)
		}
		if stringSliceContains(asStringSlice(rec["notes"]), "xcode_clt_missing") {
			t.Fatalf("did not expect xcode_clt_missing for llama-cpp choice")
		}
		if len(asMapSlice(rec["polystrata_models"])) == 0 {
			t.Fatalf("expected non-empty polystrata_models")
		}
		assertStringSlice(t, altModelIDs(rec), []string{
			"model-qwen4-35b-a3b-uncensored-atomicchat-ad-q4km", "model-gemma4-26b-a4b-mlx-4bit", "model-qwen3.6-35b-a3b-mlx-4bit",
		})

		hw32 := darwinM5Pro64G()
		hw32["memory_total_bytes"] = 32 * GIB
		hw32["memory_available_bytes"] = 24 * GIB
		rec32 := RecommendStarter(hw32, nil)
		if rec32["engine"] != "vllm" || rec32["model_id"] != "model-gpt-oss-20b-mxfp4-q8" || asInt64Default(rec32["estimated_ram_bytes"], 0) > 24*GIB {
			t.Fatalf("expected the best launchable 32G variant: %v", rec32["model_id"])
		}
		if !stringSliceContains(altModelIDs(rec32), "model-qwen4-35b-a3b-uncensored-mlx-ad-2bit") {
			t.Fatal("the smaller quantization should remain available")
		}
	})

	t.Run("windows_rtx4060_8g_16g", func(t *testing.T) {
		rec := RecommendStarter(windowsRTX4060(), nil)
		if asString(rec["engine"]) != "llama-cpp" || asString(rec["backend"]) != "cuda" ||
			asString(rec["model_id"]) != "model-qwen3-8b-q4km" || asInt64Default(rec["recommended_context"], 0) != 8192 ||
			asString(rec["reason"]) == "benchmark_hardware_fit" {
			t.Fatalf("unexpected rtx4060 rec: %+v", rec)
		}
		if rec["benchmark"] != nil {
			t.Fatalf("off-only CUDA score should be pending: %+v", rec["benchmark"])
		}
		assertStringSlice(t, asStringSlice(rec["recommended_args"]), []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "--no-mmap"})
		assertStringSlice(t, altModelIDs(rec), []string{
			"model-qwen3.5-9b-ud-q4kxl", "model-lfm2-8b-a1b-ud-q4kxl", "model-qwen3.5-4b-ninfer",
		})
		alts := asMapSlice(rec["alternatives"])
		if asString(alts[2]["engine"]) != "ninfer" || alts[2]["benchmark"] != nil {
			t.Fatalf("expected ninfer without benchmark: %+v", alts[2])
		}
	})

	t.Run("linux_mx550_2g_39g", func(t *testing.T) {
		rec := RecommendStarter(linuxMX550(), nil)
		if asString(rec["engine"]) != "llama-cpp" || asString(rec["model_id"]) != "model-qwen3-0.6b-q8" ||
			asInt64Default(rec["recommended_context"], 0) != 8192 ||
			asString(rec["reason"]) != "fallback_llama_cpp_insufficient_vram_for_polystrata" {
			t.Fatalf("unexpected mx550 rec: %+v", rec)
		}
		if rec["benchmark"] != nil {
			t.Fatalf("expected no CPU benchmark for mx550 CUDA: %+v", rec["benchmark"])
		}
		assertStringSlice(t, altModelIDs(rec), []string{
			"model-smollm2-135m",
		})
	})

	t.Run("linux_cpu_high_vram_and_blocked", func(t *testing.T) {
		cpuRec := RecommendStarter(testHW("Linux", 16, 80, nil, "x64", nil), nil)
		if asString(cpuRec["backend"]) != "cpu" || asString(cpuRec["model_id"]) != "model-lfm2-8b-a1b-q4km" ||
			cpuRec["benchmark"] != nil || asString(cpuRec["reason"]) == "benchmark_hardware_fit" {
			t.Fatalf("unexpected cpu rec: %+v", cpuRec)
		}
		pc := RecommendStarter(windowsRTX5090(), nil)
		if asString(pc["engine"]) != "polystrata" || asString(pc["model_id"]) != "polystrata-qwen38-iq3-s" ||
			asString(pc["reason"]) != "polystrata_hardware_fit" || !stringSliceContains(altModelIDs(pc), "model-qwen3.8-27b-ud-q4kxl") {
			t.Fatalf("unexpected rtx5090 rec: %+v", pc)
		}
		if pc["benchmark"] != nil {
			t.Fatal("the starter must not show an off-only score, even as a reference")
		}
		low := RecommendStarter(testHW("Linux", 1, 50, nil, "x64", map[string]any{"memory_total_bytes": 512 * MIB}), nil)
		if asString(low["status"]) != "blocked" || asString(low["reason"]) != "insufficient_host_memory" {
			t.Fatalf("expected insufficient_host_memory: %+v", low)
		}
		noDisk := RecommendStarter(map[string]any{"platform": "Linux", "memory_total_bytes": 16 * GIB}, nil)
		if asString(noDisk["status"]) != "blocked" || asString(noDisk["reason"]) != "disk_space_unavailable" {
			t.Fatalf("expected disk_space_unavailable: %+v", noDisk)
		}
	})
}

func TestStarterPolystrataAccelerators(t *testing.T) {
	accs, notes := CollectPolystrataAccelerators(map[string]any{"platform": "Darwin", "apple_silicon": false})
	if len(accs) != 0 || !stringSliceContains(notes, "apple_silicon_required") {
		t.Fatalf("expected apple_silicon_required, got accs=%v notes=%v", accs, notes)
	}
	accs, notes = CollectPolystrataAccelerators(map[string]any{
		"platform": "Darwin", "apple_silicon": true, "os_version": "14.7",
		"memory_total_bytes": 64 * GIB,
		"gpu":                map[string]any{"devices": []map[string]any{{"name": "Apple M3", "metal_supported": true}}},
	})
	if len(accs) != 0 || !stringSliceContains(notes, "macos_version_below_15") {
		t.Fatalf("expected macos_version_below_15, got accs=%v notes=%v", accs, notes)
	}
	accs, notes = CollectPolystrataAccelerators(map[string]any{
		"platform": "Linux",
		"gpu": map[string]any{"devices": []map[string]any{
			{"vendor": "nvidia", "name": "Old", "memory_total_bytes": 16 * GIB, "compute_capability": "8.9", "driver_version": "550.54"},
			{"vendor": "amd", "name": "RX 7900 XTX", "memory_total_bytes": 24 * GIB, "arch_family": "gfx1100"},
		}},
	})
	if len(accs) != 1 || accs[0].Backend != "hip" || len(notes) != 0 {
		t.Fatalf("expected hip accelerator, got accs=%+v notes=%v", accs, notes)
	}
	accs, notes = CollectPolystrataAccelerators(map[string]any{
		"platform": "Linux",
		"gpu": map[string]any{"devices": []map[string]any{
			{"vendor": "nvidia", "name": "Maxwell", "memory_total_bytes": 8 * GIB, "compute_capability": "5.2", "driver_version": "580.10"},
			{"vendor": "amd", "name": "Old", "memory_total_bytes": 8 * GIB, "arch_family": "gfx900"},
		}},
	})
	if len(accs) != 0 || !stringSliceContains(notes, "nvidia_compute_capability_unsupported") || !stringSliceContains(notes, "amd_arch_unsupported") {
		t.Fatalf("unexpected rejection notes: accs=%+v notes=%v", accs, notes)
	}
}
