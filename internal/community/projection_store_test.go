package community

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/store"
)

func TestProjectStoreRunDirectFromWorkspaceDBAndSVGExtraction(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	cfgJSON := `{
		"model": {"display_name": "Qwen3-4B-Q4_K_M", "artifact_id": "Qwen3-4B-Q4_K_M.gguf"},
		"engine": {"adapter": "prism_llama_server_v1", "family": "llama-cpp", "backend": "metal", "version": "b5000"},
		"conditions": {"context_size": 8192},
		"generation": {"reasoning_mode": "default"}
	}`
	envJSON := `{"gpu_model": "Apple M3 Max", "cpu_model": "Apple M3 Max", "memory_total_bytes": 68719476736}`
	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID:              "db-svg-run-1",
		RunPath:            "db://runs/db-svg-run-1",
		BundleID:           "zh-svg-pelican",
		BundleVersion:      "1.0.0",
		ModelName:          "Qwen3-4B-Q4_K_M",
		EngineName:         "prism_llama_server_v1",
		EngineFamily:       "llama-cpp",
		Backend:            "metal",
		ContextSize:        8192,
		TotalCases:         1,
		StartedAt:          "2026-04-01T12:00:00Z",
		ConfigSnapshotJSON: cfgJSON,
		EnvSnapshotJSON:    envJSON,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}

	if _, err := ProjectStoreRun(ctx, wdb, "db-svg-run-1", ProjectOptions{Visibility: "public"}); err == nil || !strings.Contains(err.Error(), "run_not_sealed") {
		t.Fatalf("expected run_not_sealed before SealRun, got %v", err)
	}

	svgJSON := `[{"case_id":"svg-pelican-01","response_text":"` + "```svg\\n<svg xmlns=\\\"http://www.w3.org/2000/svg\\\" viewBox=\\\"0 0 200 200\\\"><circle cx=\\\"100\\\" cy=\\\"100\\\" r=\\\"40\\\"/></svg>\\n```" + `"}]`
	decodeTPS, outputTPS, prefillTPS, latP50 := 52.3, 48.1, 410.0, 18.2
	peakMem := int64(4 * 1024 * 1024 * 1024)
	digest, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID:              "db-svg-run-1",
		Status:             "complete",
		Completeness:       "complete",
		StopReason:         "plan_finished",
		FinishedAt:         "2026-04-01T12:00:10Z",
		ScorerVersion:      "phase2.v3",
		BundleVersion:      "1.0.0",
		TotalCases:         1,
		DecodeTPS:          &decodeTPS,
		OutputTPS:          &outputTPS,
		PrefillTPS:         &prefillTPS,
		LatencyP50MS:       &latP50,
		PeakMemoryBytes:    &peakMem,
		EnvSnapshotJSON:    envJSON,
		ConfigSnapshotJSON: cfgJSON,
		SVGOutputsJSON:     svgJSON,
	})
	if err != nil || !store.IsValidHexSHA256(digest) {
		t.Fatalf("SealRun: digest=%q err=%v", digest, err)
	}

	sub, err := ProjectStoreRun(ctx, wdb, "db-svg-run-1", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	if sub.SchemaVersion != SubmissionSchemaVersion {
		t.Fatalf("unexpected schema_version=%q", sub.SchemaVersion)
	}
	if sub.SourceManifestSHA256 != digest {
		t.Fatalf("source_manifest_sha256=%q want run_digest=%q", sub.SourceManifestSHA256, digest)
	}
	if sub.Suite != "zh-svg-pelican" {
		t.Fatalf("suite=%q want zh-svg-pelican", sub.Suite)
	}
	if sub.PeakMemBytes == nil || *sub.PeakMemBytes != peakMem {
		t.Fatalf("peak_mem_bytes=%v want %d", sub.PeakMemBytes, peakMem)
	}
	if len(sub.SVGOutputs) != 1 || !strings.Contains(sub.SVGOutputs[0].SVG, "<svg") {
		t.Fatalf("expected 1 extracted pelican SVG directly from workspace.db, got %+v", sub.SVGOutputs)
	}

	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID:      "db-diag-run",
		RunPath:    "db://runs/db-diag-run",
		BundleID:   "zh-smoke",
		Diagnostic: true,
	}); err != nil {
		t.Fatalf("BeginRun diag: %v", err)
	}
	if _, err := wdb.SealRun(ctx, store.RunSealParams{RunID: "db-diag-run", Completeness: "complete"}); err != nil {
		t.Fatalf("SealRun diag: %v", err)
	}
	if _, err := ProjectStoreRun(ctx, wdb, "db-diag-run", ProjectOptions{Visibility: "public"}); err == nil || !strings.Contains(err.Error(), "diagnostic_run_not_eligible") {
		t.Fatalf("expected diagnostic_run_not_eligible, got %v", err)
	}
}

func TestProjectStoreRunIndexedMetricsAndInvalidSanitization(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	cfgJSON := `{
		"model": {"display_name": "Qwen3-4B-Q4_K_M", "artifact_id": "Qwen3-4B-Q4_K_M.gguf"},
		"engine": {"adapter": "prism_llama_server_v1", "family": "llama-cpp", "backend": "metal"},
		"conditions": {"context_size": 8192},
		"generation": {"reasoning_mode": "off"}
	}`
	envJSON := `{"gpu_model": "Apple M3 Max", "cpu_model": "Apple M3 Max", "memory_total_bytes": 68719476736}`
	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID:              "db-fast-run",
		RunPath:            "db://runs/db-fast-run",
		BundleID:           "zh-smoke-v3",
		BundleVersion:      "3.0.0",
		ModelName:          "Qwen3-4B-Q4_K_M",
		EngineFamily:       "llama-cpp",
		Backend:            "metal",
		ContextSize:        8192,
		TotalCases:         2,
		StartedAt:          "2026-04-01T12:00:00Z",
		ConfigSnapshotJSON: cfgJSON,
		EnvSnapshotJSON:    envJSON,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}

	decodeTPS, outputTPS, latP50 := 60.0, 55.0, 22.5
	peakMem := int64(2 << 30)
	digest, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID:              "db-fast-run",
		Status:             "complete",
		Completeness:       "complete",
		StopReason:         "plan_finished",
		ScorerVersion:      "phase2.v3",
		BundleVersion:      "3.0.0",
		PassedCases:        2,
		ValidCases:         2,
		TotalCases:         2,
		DecodeTPS:          &decodeTPS,
		OutputTPS:          &outputTPS,
		LatencyP50MS:       &latP50,
		PeakMemoryBytes:    &peakMem,
		CategoryScoresJSON: `{"math":{"passed":2,"total":2,"pass_rate":1}}`,
		ConfigSnapshotJSON: cfgJSON,
		EnvSnapshotJSON:    envJSON,
	})
	if err != nil {
		t.Fatalf("SealRun: %v", err)
	}

	sub, err := ProjectStoreRun(ctx, wdb, "db-fast-run", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	if sub.SourceManifestSHA256 != digest || sub.LatencyP50Ms == nil || *sub.LatencyP50Ms != 22.5 || sub.CategoryScores["math"].Passed != 2 {
		t.Fatalf("unexpected fast-path projection: %+v", sub)
	}
	if sub.PeakMemBytes == nil || *sub.PeakMemBytes != peakMem {
		t.Fatalf("peak_mem_bytes=%v want %d", sub.PeakMemBytes, peakMem)
	}

	negLat := -5.0
	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID: "db-sanitized-run", RunPath: "db://runs/db-sanitized-run", BundleID: "zh-smoke-v3",
		BundleVersion: "3.0.0", ModelName: "Qwen3-4B-Q4_K_M", EngineFamily: "llama-cpp", Backend: "metal",
		TotalCases: 1, ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatalf("BeginRun sanitized: %v", err)
	}
	if _, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID: "db-sanitized-run", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		BundleVersion: "3.0.0", PassedCases: 0, ValidCases: 1, TotalCases: 1,
		LatencyP50MS: &negLat, CategoryScoresJSON: `{"BAD-KEY":{"passed":1,"total":1,"pass_rate":1}}`, ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatalf("SealRun sanitized: %v", err)
	}
	subSan, err := ProjectStoreRun(ctx, wdb, "db-sanitized-run", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun sanitized: %v", err)
	}
	if subSan.LatencyP50Ms != nil || len(subSan.CategoryScores) != 0 {
		t.Fatalf("expected invalid latency and bad category key sanitized out, got lat=%v cats=%+v", subSan.LatencyP50Ms, subSan.CategoryScores)
	}
}

func TestProjectStoreRunEdgeCasesSanitizationAndCategoryCap(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(ws, "empty-cache"))
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	cfgJSON := `{"model":{"display_name":"Test-Model"},"engine":{"adapter":"llama-cpp","family":"llama-cpp","backend":"metal"},"conditions":{"context_size":4096},"generation":{"reasoning_mode":"off"}}`
	envJSON := `{"cpu_model":"Apple M4","memory_total_bytes":34359738368}`

	manyCats := make(map[string]CategoryScore, 22)
	for i := range 20 {
		manyCats[fmt.Sprintf("cat_%02d", i)] = CategoryScore{Passed: 3, Total: 4, PassRate: 9.99}
	}
	manyCats["BAD-KEY"] = CategoryScore{Passed: 1, Total: 1, PassRate: 1.0}
	manyCats["overflow"] = CategoryScore{Passed: 5, Total: 4, PassRate: 1.25}
	manyCatsRaw, err := json.Marshal(manyCats)
	if err != nil {
		t.Fatal(err)
	}

	negMem := int64(-4096)
	negGPUMem := int64(-8192)
	decodeTPS := 42.0

	cases := []struct {
		name           string
		completeness   string
		passedCases    int64
		peakMem        *int64
		peakGPU        *int64
		catsJSON       string
		wantQuality    bool
		wantCatCount   int
		wantNilPeakMem bool
	}{
		{
			name:           "negative_peak_memory_sanitized",
			completeness:   "complete",
			passedCases:    8,
			peakMem:        &negMem,
			peakGPU:        &negGPUMem,
			catsJSON:       `{"qa":{"passed":8,"total":10,"pass_rate":0.8}}`,
			wantQuality:    true,
			wantCatCount:   1,
			wantNilPeakMem: true,
		},
		{
			name:         "complete_zero_score_preserved",
			completeness: "complete",
			passedCases:  0,
			catsJSON:     `{"qa":{"passed":0,"total":10,"pass_rate":0}}`,
			wantQuality:  true,
			wantCatCount: 1,
		},
		{
			name:         "incomplete_omits_quality_and_categories",
			completeness: "incomplete",
			passedCases:  8,
			catsJSON:     `{"qa":{"passed":8,"total":10,"pass_rate":0.8}}`,
			wantQuality:  false,
			wantCatCount: 0,
		},
		{
			name:         "partial_omits_quality_and_categories",
			completeness: "partial",
			passedCases:  8,
			catsJSON:     `{"qa":{"passed":8,"total":10,"pass_rate":0.8}}`,
			wantQuality:  false,
			wantCatCount: 0,
		},
		{
			name:         "empty_completeness_omits_quality_and_categories",
			completeness: "",
			passedCases:  8,
			catsJSON:     `{"qa":{"passed":8,"total":10,"pass_rate":0.8}}`,
			wantQuality:  false,
			wantCatCount: 0,
		},
		{
			name:         "malformed_category_json",
			completeness: "complete",
			passedCases:  8,
			catsJSON:     `{bad json`,
			wantQuality:  true,
			wantCatCount: 0,
		},
		{
			name:         "unsanitizable_categories_dropped",
			completeness: "complete",
			passedCases:  8,
			catsJSON:     `{"qa":{"passed":9,"total":2,"pass_rate":4.5},"BAD-KEY":{"passed":1,"total":1,"pass_rate":1.0},"zero":{"passed":0,"total":0,"pass_rate":0},"huge":{"passed":1,"total":100001,"pass_rate":0},"neg":{"passed":-1,"total":5,"pass_rate":0}}`,
			wantQuality:  true,
			wantCatCount: 0,
		},
		{
			name:         "category_cap_16_recomputes_pass_rate",
			completeness: "complete",
			passedCases:  8,
			catsJSON:     string(manyCatsRaw),
			wantQuality:  true,
			wantCatCount: 16,
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runID := fmt.Sprintf("db-edge-%02d", i)
			if err := wdb.BeginRun(ctx, store.RunRecord{
				RunID: runID, RunPath: "db://runs/" + runID, BundleID: "zh-core", BundleVersion: "3.0.0",
				ModelName: "Test-Model", EngineName: "llama-cpp", EngineFamily: "llama-cpp", Backend: "metal",
				ContextSize: 4096, TotalCases: 10, StartedAt: "2026-04-01T12:00:00Z",
				ConfigSnapshotJSON: cfgJSON, EnvSnapshotJSON: envJSON,
			}); err != nil {
				t.Fatalf("BeginRun: %v", err)
			}
			if _, err := wdb.SealRun(ctx, store.RunSealParams{
				RunID: runID, Status: tc.completeness, Completeness: tc.completeness, StopReason: "plan_finished",
				FinishedAt: "2026-04-01T12:00:10Z", ScorerVersion: "phase2.v3", BundleVersion: "3.0.0",
				PassedCases: tc.passedCases, ValidCases: 10, TotalCases: 10,
				DecodeTPS: &decodeTPS, PeakMemoryBytes: tc.peakMem, PeakGPUMemoryBytes: tc.peakGPU,
				CategoryScoresJSON: tc.catsJSON, EnvSnapshotJSON: envJSON, ConfigSnapshotJSON: cfgJSON,
			}); err != nil {
				t.Fatalf("SealRun: %v", err)
			}

			sub, err := ProjectStoreRun(ctx, wdb, runID, ProjectOptions{Visibility: "public"})
			if err != nil {
				t.Fatalf("ProjectStoreRun(%s): %v", tc.name, err)
			}
			if tc.wantNilPeakMem && (sub.PeakMemBytes != nil || sub.PeakGPUMemBytes != nil) {
				t.Fatalf("negative peak memory leaked: mem=%v gpu=%v", sub.PeakMemBytes, sub.PeakGPUMemBytes)
			}
			if !tc.wantQuality {
				if sub.Passed != nil || sub.Total != nil || sub.PassRate != nil {
					t.Fatalf("incomplete run leaked quality: passed=%v total=%v rate=%v", sub.Passed, sub.Total, sub.PassRate)
				}
			} else {
				wantRate := float64(tc.passedCases) / 10
				if sub.Passed == nil || *sub.Passed != int(tc.passedCases) || sub.Total == nil || *sub.Total != 10 || sub.PassRate == nil || *sub.PassRate != wantRate {
					t.Fatalf("complete run quality mismatch: passed=%v total=%v rate=%v want=(%d,10,%v)", sub.Passed, sub.Total, sub.PassRate, tc.passedCases, wantRate)
				}
			}
			if len(sub.CategoryScores) != tc.wantCatCount {
				t.Fatalf("CategoryScores len = %d, want %d (got=%+v)", len(sub.CategoryScores), tc.wantCatCount, sub.CategoryScores)
			}
			if tc.wantCatCount == 16 {
				for k, sc := range sub.CategoryScores {
					if sc.Passed != 3 || sc.Total != 4 || sc.PassRate != 0.75 {
						t.Fatalf("unexpected capped category %q: %+v", k, sc)
					}
				}
			}
			if _, err := json.Marshal(sub); err != nil {
				t.Fatalf("json.Marshal(%s) failed: %v", tc.name, err)
			}
		})
	}
}
