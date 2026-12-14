package catalog

import (
	"path/filepath"
	"testing"

	"inferyard/internal/contracts/schemas"
)

func TestPlanPendingMatrixCases(t *testing.T) {
	modelsDir := FindRepoModelsDir()
	if modelsDir == "" {
		t.Skip("repo models/ directory not found")
	}
	cat, evMap, err := LoadFromDir(modelsDir)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	planSchema, err := schemas.Compile("matrix_plan")
	if err != nil {
		t.Fatalf("compile matrix_plan schema: %v", err)
	}

	var qwen4b RawArtifact
	for _, fam := range cat.Models {
		for _, art := range fam.Artifacts {
			if art.ID == "model-qwen3-4b-q4km" {
				qwen4b = art
			}
		}
	}
	if qwen4b.ID == "" || qwen4b.Sources.HF == nil {
		t.Skip("model-qwen3-4b-q4km not found in repo catalog")
	}
	qwenName := filepath.Base(qwen4b.Sources.HF.Path)
	qwenLocal := "C:/models/" + qwenName

	winRTX := map[string]any{
		"platform": "Windows", "os_version": "11",
		"memory":  map[string]any{"total_bytes": 64 * GiB, "available_bytes": 50 * GiB},
		"storage": map[string]any{"models_disk_free_bytes": 500 * GiB},
		"gpu": map[string]any{"devices": []any{
			map[string]any{"vendor": "nvidia", "name": "NVIDIA GeForce RTX 5090", "memory_total_bytes": 32 * GiB, "compute_capability": "12.0"},
		}},
	}
	mac64 := map[string]any{
		"platform": "Darwin", "os_version": "15.4",
		"memory":  map[string]any{"total_bytes": 64 * GiB, "available_bytes": 52 * GiB},
		"storage": map[string]any{"models_disk_free_bytes": 400 * GiB},
		"gpu":     map[string]any{"devices": []any{map[string]any{"vendor": "apple", "name": "Apple M4 Max", "metal_supported": true}}},
	}
	zeroDisk := map[string]any{
		"platform": "Windows", "memory_total_bytes": 64 * GiB, "models_disk_free_bytes": 10 * GiB, "disk_free_bytes": 200 * GiB,
		"gpu": map[string]any{"devices": []any{map[string]any{"vendor": "nvidia", "name": "RTX 5090", "memory_total_bytes": 32 * GiB}}},
	}

	budget40G := int64(40 * GiB)
	cases := []struct {
		name         string
		hw           map[string]any
		node         string
		assetsScan   map[string]any
		opts         MatrixPlanOptions
		wantEmpty    bool
		wantReasMode string
	}{
		{
			name: "win_rtx_budget_40g",
			hw:   winRTX, node: "win-rtx5090",
			opts: MatrixPlanOptions{
				RunID: "plan-win-01", ExpectedVersion: "0.0.49",
				DiskBudgetBytes: &budget40G, MaxModels: 4,
			},
			wantReasMode: "on",
		},
		{
			name: "mac_64g_reasoning_off",
			hw:   mac64, node: "mac-m4-max",
			opts: MatrixPlanOptions{
				RunID: "plan-mac-01", ExpectedVersion: "0.0.49",
				ReasoningMode: "off", MaxModels: 6,
			},
			wantReasMode: "off",
		},
		{
			name: "smoke_suite_with_assets_scan_and_engine",
			hw:   winRTX, node: "win-5090",
			assetsScan: map[string]any{
				"models": []any{
					map[string]any{"path": qwenLocal, "name": qwenName, "available": false, "size_bytes": qwen4b.DownloadBytes},
					map[string]any{"path": "C:/models/unknown/" + qwenName, "name": qwenName, "available": true, "size_bytes": nil},
					map[string]any{"path": qwenLocal, "name": qwenName, "available": true, "size_bytes": qwen4b.DownloadBytes},
				},
				"engines": []any{
					map[string]any{"name": "llama-server", "path": "C:/engines/llama-server.exe", "family": "llama-cpp"},
				},
			},
			opts: MatrixPlanOptions{
				Suite: "zh-smoke", RunID: "plan-smoke-01", ExpectedVersion: "0.0.49", MaxModels: 30,
			},
			wantReasMode: "on",
		},
		{
			name: "zero_remaining_disk_budget",
			hw:   zeroDisk, node: "tight-node",
			opts:      MatrixPlanOptions{RunID: "plan-zero-01", ExpectedVersion: "0.0.49"},
			wantEmpty: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := PlanPendingMatrix(cat, evMap, tc.hw, tc.node, tc.assetsScan, tc.opts)
			if got.MatrixPlan.Node != tc.node || got.MatrixPlan.RunID != tc.opts.RunID {
				t.Fatalf("[%s] header mismatch: node=%q run_id=%q", tc.name, got.MatrixPlan.Node, got.MatrixPlan.RunID)
			}
			if tc.wantEmpty {
				if len(got.MatrixPlan.Groups) != 0 {
					t.Fatalf("[%s] expected 0 groups with tight disk budget, got %d", tc.name, len(got.MatrixPlan.Groups))
				}
				return
			}
			if tc.wantReasMode != "" && got.MatrixPlan.ReasoningMode != tc.wantReasMode {
				t.Fatalf("[%s] reasoning_mode = %q, want %q", tc.name, got.MatrixPlan.ReasoningMode, tc.wantReasMode)
			}
			totalPlanned := 0
			for _, g := range got.MatrixPlan.Groups {
				totalPlanned += len(g.Models)
			}
			if tc.opts.MaxModels > 0 && totalPlanned > tc.opts.MaxModels {
				t.Fatalf("[%s] planned models=%d exceeds MaxModels=%d", tc.name, totalPlanned, tc.opts.MaxModels)
			}
			if tc.opts.DiskBudgetBytes != nil && got.PlannedDownloadBytes > *tc.opts.DiskBudgetBytes {
				t.Fatalf("[%s] PlannedDownloadBytes=%d exceeds budget %d", tc.name, got.PlannedDownloadBytes, *tc.opts.DiskBudgetBytes)
			}
			if len(got.MatrixPlan.Groups) > 0 {
				norm, err := normalizeJSONValue(got.MatrixPlan)
				if err != nil {
					t.Fatalf("normalize matrix_plan: %v", err)
				}
				if err := planSchema.Validate(norm); err != nil {
					t.Fatalf("[%s] matrix_plan schema validation failed: %v", tc.name, err)
				}
			}
		})
	}
}
