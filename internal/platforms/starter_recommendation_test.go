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
