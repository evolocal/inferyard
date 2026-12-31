package platforms

import (
	"strings"
	"testing"

	"inferyard/internal/catalog"
)

func TestRecommendStarterAdaptsAcrossHardwareTiers(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	const gib = int64(1024 * 1024 * 1024)
	disk := int64(500) * gib
	cases := []struct {
		name        string
		hw          map[string]any
		wantBackend string
		wantStatus  string
	}{
		{
			name: "mac-m1-8gb",
			hw: map[string]any{
				"platform": "Darwin", "os_version": "15.4", "apple_silicon": true,
				"cpu_model": "Apple M1", "logical_cpus": 8,
				"memory": map[string]any{"total_bytes": 8 * gib}, "models_disk_free_bytes": disk,
				"gpu": map[string]any{"devices": []map[string]any{{"vendor": "Apple", "name": "Apple M1", "metal_supported": true, "cores": 8}}},
			},
			wantBackend: "metal",
			wantStatus:  "blocked",
		},
		{
			name: "mac-m2-16gb",
			hw: map[string]any{
				"platform": "Darwin", "os_version": "15.4", "apple_silicon": true,
				"cpu_model": "Apple M2", "logical_cpus": 8,
				"memory": map[string]any{"total_bytes": 16 * gib}, "models_disk_free_bytes": disk,
				"gpu": map[string]any{"devices": []map[string]any{{"vendor": "Apple", "name": "Apple M2", "metal_supported": true, "cores": 10}}},
			},
			wantBackend: "metal",
			wantStatus:  "recommended",
		},
		{
			name: "mac-m5pro-64gb-26.4",
			hw: map[string]any{
				"platform": "Darwin", "os_version": "26.4", "apple_silicon": true,
				"cpu_model": "Apple M5 Pro", "logical_cpus": 14,
				"memory": map[string]any{"total_bytes": 64 * gib}, "models_disk_free_bytes": disk,
				"gpu": map[string]any{"devices": []map[string]any{{"vendor": "Apple", "name": "Apple M5 Pro", "metal_supported": true, "cores": 20}}},
			},
			wantBackend: "metal",
			wantStatus:  "recommended",
		},
		{
			name: "win-rtx-4090-24gb",
			hw: map[string]any{
				"platform": "Windows", "cpu_model": "Intel Core i9-14900K", "logical_cpus": 32,
				"memory": map[string]any{"total_bytes": 64 * gib}, "models_disk_free_bytes": disk,
				"gpu": map[string]any{"devices": []map[string]any{{"vendor": "NVIDIA", "name": "NVIDIA GeForce RTX 4090", "memory_total_bytes": 24 * gib, "compute_capability": "8.9"}}},
			},
			wantBackend: "cuda",
			wantStatus:  "recommended",
		},
		{
			name: "linux-a100-80gb",
			hw: map[string]any{
				"platform": "Linux", "cpu_model": "AMD EPYC 7763", "logical_cpus": 64,
				"memory": map[string]any{"total_bytes": 256 * gib}, "models_disk_free_bytes": disk,
				"gpu": map[string]any{"devices": []map[string]any{{"vendor": "NVIDIA", "name": "NVIDIA A100-SXM4-80GB", "memory_total_bytes": 80 * gib, "compute_capability": "8.0"}}},
			},
			wantBackend: "cuda",
			wantStatus:  "recommended",
		},
		{
			name: "linux-rx-7900xtx-24gb",
			hw: map[string]any{
				"platform": "Linux", "cpu_model": "AMD Ryzen 9 7950X", "logical_cpus": 32,
				"memory": map[string]any{"total_bytes": 64 * gib}, "models_disk_free_bytes": disk,
				"gpu": map[string]any{"devices": []map[string]any{{"vendor": "AMD", "name": "AMD Radeon RX 7900 XTX", "memory_total_bytes": 24 * gib}}},
			},
			wantBackend: "hip",
			wantStatus:  "recommended",
		},
		{
			name: "linux-cpu-16gb",
			hw: map[string]any{
				"platform": "Linux", "cpu_model": "Intel Core i5-12400", "logical_cpus": 12,
				"memory": map[string]any{"total_bytes": 16 * gib}, "models_disk_free_bytes": disk,
				"gpu": map[string]any{"devices": []map[string]any{}},
			},
			wantBackend: "cpu",
			wantStatus:  "recommended",
		},
	}

	seen := map[string]bool{}
	for _, tc := range cases {
		rec := RecommendStarter(tc.hw, nil)
		if got := asString(rec["status"]); got != tc.wantStatus {
			t.Fatalf("%s: status = %q, want %q (%+v)", tc.name, got, tc.wantStatus, rec)
		}
		if floor, _ := rec["quality_floor"].(float64); floor != catalog.DefaultQualityFloor {
			t.Fatalf("%s: quality_floor = %v, want %.2f", tc.name, rec["quality_floor"], catalog.DefaultQualityFloor)
		}
		frontier, _ := rec["frontier"].([]map[string]any)
		if tc.wantStatus == "blocked" {
			if asString(rec["reason"]) != "no_qualified_frontier" || len(frontier) != 0 {
				t.Fatalf("%s: expected blocked no_qualified_frontier with empty frontier, got %+v", tc.name, rec)
			}
			continue
		}
		if len(frontier) == 0 {
			t.Fatalf("%s: expected non-empty frontier", tc.name)
		}
		var parts []string
		for _, item := range frontier {
			if got := asString(item["backend"]); got != tc.wantBackend {
				t.Fatalf("%s: backend = %q, want %q (model=%v engine=%v)", tc.name, got, tc.wantBackend, item["model_id"], item["engine"])
			}
			bench, _ := item["benchmark"].(map[string]any)
			if rate, _ := bench["pass_rate"].(float64); rate+1e-9 < catalog.DefaultQualityFloor {
				t.Fatalf("%s: frontier item %v pass_rate=%.3f below floor", tc.name, item["model_id"], rate)
			}
			if tc.name == "mac-m2-16gb" {
				if asString(bench["speed_metric"]) != "estimated_tps" || bench["reference_only"] != true || asString(bench["hardware_label"]) == "" {
					t.Fatalf("mac-m2-16gb: expected estimated_tps with provenance, got %+v", bench)
				}
				if spd, _ := bench["speed_tps"].(float64); spd <= 0 || spd >= 40 {
					t.Fatalf("mac-m2-16gb: expected M2 bandwidth-scaled speed < 40 tok/s (well below the 75.62 tok/s M5 Pro reference), got %.2f", spd)
				}
			}
			if tc.name == "linux-cpu-16gb" {
				if asString(bench["reasoning_mode"]) != catalog.RecommendationReasoningMode || asString(bench["speed_metric"]) != "estimated_tps" || bench["reference_only"] != true {
					t.Fatalf("linux-cpu-16gb: expected reasoning_mode=on estimated_tps prior benchmark, got %+v", bench)
				}
			}
			parts = append(parts, asString(item["model_id"])+"|"+asString(item["engine"])+"|"+asString(item["backend"]))
		}
		seen[strings.Join(parts, ",")] = true
	}
	if len(seen) < 5 {
		t.Fatalf("expected at least 5 distinct starter frontiers across 6 recommended devices, got %d: %v", len(seen), seen)
	}
}
