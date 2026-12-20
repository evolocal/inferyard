package community

import (
	"context"
	"math"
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

	// 1. Seed a sealed non-diagnostic zh-svg-pelican run purely in workspace.db (zero disk run directory!).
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

	svgText := "```svg\n<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 200 200\"><circle cx=\"100\" cy=\"100\" r=\"40\"/></svg>\n```"
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, store.RunCaseRecord{
		RunID:           "db-svg-run-1",
		Ord:             0,
		CaseID:          "svg-pelican-01",
		RequestID:       "req-svg-1",
		Category:        "svg",
		ExecutionState:  "completed",
		QualityState:    "not_applicable",
		RawFinishReason: "stop",
		ResponseText:    svgText,
	}, nil); err != nil {
		t.Fatalf("UpsertRunCaseWithTelemetry: %v", err)
	}

	// Before sealing, ProjectStoreRun must reject as run_not_sealed.
	if _, err := ProjectStoreRun(ctx, wdb, "db-svg-run-1", ProjectOptions{Visibility: "public"}); err == nil || !strings.Contains(err.Error(), "run_not_sealed") {
		t.Fatalf("expected run_not_sealed before SealRun, got %v", err)
	}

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
	if len(sub.SVGOutputs) != 1 || !strings.Contains(sub.SVGOutputs[0].SVG, "<svg") {
		t.Fatalf("expected 1 extracted pelican SVG directly from workspace.db, got %+v", sub.SVGOutputs)
	}

	// 2. Diagnostic run must be rejected.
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

func TestProjectStoreRunSkipsListRunCasesWhenMetricsAndCategoriesIndexed(t *testing.T) {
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

	// Verify ProjectStoreRun succeeds even with 0 rows in run_cases (skipping ListRunCases).
	sub, err := ProjectStoreRun(ctx, wdb, "db-fast-run", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	if sub.SourceManifestSHA256 != digest || sub.LatencyP50Ms == nil || *sub.LatencyP50Ms != 22.5 || sub.CategoryScores["math"].Passed != 2 {
		t.Fatalf("unexpected fast-path projection: %+v", sub)
	}
}

func TestProjectStoreRunFallsBackOnInvalidMetricsAndUnscorableCase(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	cfgJSON := `{"model":{"artifact_id":"Qwen3-4B-Q4_K_M.gguf"},"engine":{"family":"llama-cpp","backend":"metal"}}`
	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID:              "db-fallback-run",
		RunPath:            "db://runs/db-fallback-run",
		BundleID:           "zh-smoke-v3",
		BundleVersion:      "3.0.0",
		ModelName:          "Qwen3-4B-Q4_K_M",
		EngineFamily:       "llama-cpp",
		Backend:            "metal",
		TotalCases:         1,
		ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	dur := 33.5
	passed := true
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, store.RunCaseRecord{
		RunID:          "db-fallback-run",
		Ord:            0,
		CaseID:         "math-01",
		Category:       "math",
		ExecutionState: "completed",
		QualityState:   "fail",
		Passed:         &passed, // inconsistent legacy bool must not override QualityState=="fail"
		DurationMS:     &dur,
	}, nil); err != nil {
		t.Fatalf("UpsertRunCaseWithTelemetry: %v", err)
	}
	negLat := -5.0
	if _, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID:              "db-fallback-run",
		Status:             "complete",
		Completeness:       "complete",
		StopReason:         "plan_finished",
		BundleVersion:      "3.0.0",
		PassedCases:        0,
		ValidCases:         1,
		TotalCases:         1,
		LatencyP50MS:       &negLat,
		CategoryScoresJSON: `{"BAD-KEY":{"passed":1,"total":1,"pass_rate":1}}`,
		ConfigSnapshotJSON: cfgJSON,
	}); err != nil {
		t.Fatalf("SealRun: %v", err)
	}
	sub, err := ProjectStoreRun(ctx, wdb, "db-fallback-run", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun fallback: %v", err)
	}
	if sub.LatencyP50Ms == nil || math.Abs(*sub.LatencyP50Ms-33.5) > 1e-9 {
		t.Fatalf("expected fallback latency 33.5 from run_cases, got %v", sub.LatencyP50Ms)
	}
	if got := sub.CategoryScores["math"]; got.Passed != 0 || got.Total != 1 {
		t.Fatalf("expected QualityState==fail to yield 0/1, got %+v", got)
	}

	// Unscorable completed case yields nil category scores.
	cats := extractStoreCategoryScores(store.RunRecord{}, []store.RunCaseRecord{
		{Category: "math", ExecutionState: "completed", QualityState: "unscorable", Passed: &passed},
	}, true)
	if cats != nil {
		t.Fatalf("expected nil category scores when case is unscorable, got %+v", cats)
	}
}
