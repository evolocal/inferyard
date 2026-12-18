package analysis

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

func TestRescoreRunInStoreFastOfflineAndPreservesDigest(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	bundleDoc := map[string]any{
		"schema_version": 3,
		"bundle_id":      "zh-smoke",
		"version":        "1.0.0",
		"answer_policy": map[string]any{
			"ignore_empty_lines":    true,
			"instruction_newlines":  "crlf_to_lf",
			"reasoning":             "separate_channel_excluded_content_unchanged",
			"strip_line_edges":      true,
			"unicode_normalization": "none",
		},
		"cases": []map[string]any{
			{
				"case_id":          "qa-01",
				"category":         "qa",
				"prompt":           "请回答北京",
				"reference_answer": "北京",
				"rules":            map[string]any{"answers": []string{"北京"}, "normalization": "zh_strict"},
			},
			{
				"case_id":          "math-01",
				"category":         "math",
				"prompt":           "计算2+2米",
				"reference_answer": "4米",
				"rules":            map[string]any{"expected": 4, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0},
			},
		},
	}
	bundleRaw, err := canonicaljson.MarshalCompact(bundleDoc)
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}
	bundleSHA, err := wdb.UpsertBundle(ctx, store.BundleRecord{
		BundleID:    "zh-smoke",
		Version:     "1.0.0",
		CaseCount:   2,
		PayloadJSON: bundleRaw,
	})
	if err != nil {
		t.Fatalf("UpsertBundle: %v", err)
	}

	if err := wdb.BeginRun(ctx, store.RunRecord{
		RunID:              "rescore-run-1",
		RunPath:            "db://runs/rescore-run-1",
		BundleID:           "zh-smoke",
		BundleVersion:      "1.0.0",
		BundleSHA256:       bundleSHA,
		ModelName:          "Test-Model",
		EngineName:         "llama-cpp",
		ScorerVersion:      "phase2.v2",
		TotalCases:         2,
		ConfigSnapshotJSON: `{"generation":{"reasoning_mode":"default"}}`,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}

	// Intentionally store stale/wrong initial scores (0/2 passed) for responses that actually pass.
	passFalse := false
	for ord, tc := range []struct {
		cid, cat, resp string
	}{
		{"qa-01", "qa", "北京"},
		{"math-01", "math", "4米"},
	} {
		if err := wdb.UpsertRunCaseWithTelemetry(ctx, store.RunCaseRecord{
			RunID:           "rescore-run-1",
			Ord:             ord,
			CaseID:          tc.cid,
			RequestID:       tc.cid + "-req",
			Category:        tc.cat,
			ExecutionState:  "completed",
			QualityState:    "fail",
			Passed:          &passFalse,
			RawFinishReason: "stop",
			ResponseText:    tc.resp,
			ScoreDetailJSON: `{"quality_state":"fail","category":"` + tc.cat + `"}`,
		}, nil); err != nil {
			t.Fatalf("UpsertRunCaseWithTelemetry %s: %v", tc.cid, err)
		}
	}

	zeroRate := 0.0
	origDigest, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID:         "rescore-run-1",
		Status:        "complete",
		Completeness:  "complete",
		StopReason:    "plan_finished",
		ScorerVersion: "phase2.v2",
		PassedCases:   0,
		ValidCases:    2,
		TotalCases:    2,
		PassRate:      &zeroRate,
	})
	if err != nil {
		t.Fatalf("SealRun: %v", err)
	}

	// 1. Millisecond offline rescore using default scoring.Context.Score (no disk files exist at all!).
	start := time.Now()
	res, err := RescoreRunInStore(ctx, wdb, "rescore-run-1", scoring.ScorerVersion)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("RescoreRunInStore: %v", err)
	}
	if res.Passed != 2 || res.Valid != 2 || res.PassRate == nil || *res.PassRate != 1.0 {
		t.Fatalf("unexpected rescore totals: %+v", res)
	}
	if res.RunDigest != origDigest {
		t.Fatalf("run_digest mutated on rescore: got %q want %q", res.RunDigest, origDigest)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("expected fast millisecond offline rescore, took %v", elapsed)
	}

	// Verify DB rows updated and run_digest intact.
	runAfter, found, err := wdb.GetRun(ctx, "rescore-run-1")
	if err != nil || !found {
		t.Fatalf("GetRun after rescore: found=%v err=%v", found, err)
	}
	if runAfter.PassedCases != 2 || runAfter.ValidCases != 2 || runAfter.PassRate == nil || *runAfter.PassRate != 1.0 {
		t.Fatalf("DB run scores not updated: %+v", runAfter)
	}
	if runAfter.RunDigest != origDigest {
		t.Fatalf("DB run_digest changed: got %q want %q", runAfter.RunDigest, origDigest)
	}
	if runAfter.ScorerVersion != scoring.ScorerVersion {
		t.Fatalf("DB scorer_version=%q want %q", runAfter.ScorerVersion, scoring.ScorerVersion)
	}
	var catScores map[string]CategoryScoreSummary
	if err := json.Unmarshal([]byte(runAfter.CategoryScoresJSON), &catScores); err != nil {
		t.Fatalf("CategoryScoresJSON invalid: %v (%s)", err, runAfter.CategoryScoresJSON)
	}
	if catScores["qa"].Passed != 1 || catScores["math"].Passed != 1 {
		t.Fatalf("unexpected category scores: %+v", catScores)
	}

	// 2. Modified scorer rule via RescoreRunInStoreWithScorer flips math-01 to fail cleanly.
	customRes, err := RescoreRunInStoreWithScorer(ctx, wdb, "rescore-run-1", "custom.v4", func(caseDoc map[string]any, answer string, policy map[string]any, version, finishReason string) (map[string]any, error) {
		cat := asString(caseDoc["category"])
		qs := "pass"
		if cat == "math" {
			qs = "fail"
		}
		return map[string]any{
			"category":      cat,
			"quality_state": qs,
			"scorer":        version,
		}, nil
	})
	if err != nil {
		t.Fatalf("RescoreRunInStoreWithScorer: %v", err)
	}
	if customRes.Passed != 1 || customRes.Valid != 2 || customRes.PassRate == nil || *customRes.PassRate != 0.5 {
		t.Fatalf("unexpected custom rescore totals: %+v", customRes)
	}
	if customRes.RunDigest != origDigest {
		t.Fatalf("run_digest mutated on custom rescore: got %q want %q", customRes.RunDigest, origDigest)
	}
	casesAfter, err := wdb.ListRunCases(ctx, "rescore-run-1", store.Budget{})
	if err != nil || len(casesAfter) != 2 {
		t.Fatalf("ListRunCases: %v", err)
	}
	if casesAfter[0].Passed == nil || !*casesAfter[0].Passed || casesAfter[1].Passed == nil || *casesAfter[1].Passed {
		t.Fatalf("expected qa=pass, math=fail in run_cases, got %+v", casesAfter)
	}
}
