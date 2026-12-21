package reporting

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

func TestWriteAndVerifyComparisonAndTamperDetection(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	left, right := filepath.Join(tmp, "left"), filepath.Join(tmp, "right")
	copyDir(t, filepath.Join("testdata", "sealed_run"), left)
	copyDir(t, filepath.Join("testdata", "sealed_run_b"), right)

	outDir := filepath.Join(tmp, "cmp-out")
	doc, err := WriteComparison(ctx, left, right, outDir, BuildComparisonOptions{})
	if err != nil || doc["mode"] != "side-by-side" || doc["format_version"] != ComparisonFormatVersion {
		t.Fatalf("WriteComparison err=%v mode=%v fv=%v", err, doc["mode"], doc["format_version"])
	}
	ver, err := VerifyComparison(ctx, outDir, nil)
	if err != nil || ver["verified"] != true || ver["source_runs"] != 2 {
		t.Fatalf("VerifyComparison err=%v ver=%#v", err, ver)
	}

	// Source-root remap works after moving source trials.
	reloc := filepath.Join(tmp, "relocated")
	if err := os.MkdirAll(reloc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(left, filepath.Join(reloc, "left")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(right, filepath.Join(reloc, "right")); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyComparison(ctx, outDir, [][2]string{{tmp, reloc}}); err != nil {
		t.Fatalf("VerifyComparison with source remap failed: %v", err)
	}

	// Extra file rejected.
	extra := filepath.Join(outDir, "stray.txt")
	if err := os.WriteFile(extra, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyComparison(ctx, outDir, [][2]string{{tmp, reloc}}); err == nil {
		t.Fatal("expected extra file rejection")
	}
	_ = os.Remove(extra)

	// Tampering comparison.json triggers recomputation mismatch.
	compFile := filepath.Join(outDir, "comparison.json")
	saved, err := evidence.ReadJSONObject(compFile)
	if err != nil {
		t.Fatal(err)
	}
	saved["difference_direction"] = "tampered"
	raw, _ := canonicaljson.MarshalCompact(saved)
	_ = os.WriteFile(compFile, raw, 0o644)
	if _, err := VerifyComparison(ctx, outDir, [][2]string{{tmp, reloc}}); !evidence.IsEvidenceCode(err, "comparison_recomputation_mismatch") {
		t.Fatalf("expected recomputation mismatch, got %v", err)
	}

	// Unsupported format_version rejected.
	saved["format_version"] = 5
	raw, _ = canonicaljson.MarshalCompact(saved)
	_ = os.WriteFile(compFile, raw, 0o644)
	var ufe *evidence.UnsupportedFormatError
	if _, err := VerifyComparison(ctx, outDir, [][2]string{{tmp, reloc}}); !errors.As(err, &ufe) {
		t.Fatalf("expected UnsupportedFormatError, got %v", err)
	}
}

func TestEngineComparisonV2VerifyAndLegacyRejection(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	planDir := filepath.Join(tmp, "plan")
	_ = os.MkdirAll(planDir, 0o755)
	planPath, batchDir, outDir := filepath.Join(planDir, "plan.json"), filepath.Join(tmp, "batch"), filepath.Join(tmp, "eng-out")
	_ = os.WriteFile(planPath, []byte(`{"schema_version":3}`), 0o644)
	_ = os.MkdirAll(batchDir, 0o755)

	// Missing input contract error.
	if _, err := WriteEngineComparisonV2WithProducer(ctx, "", batchDir, outDir, nil); err == nil {
		t.Fatal("expected contract error on missing plan")
	}

	// Blocked plan writes valid v2 artifact that verifies cleanly.
	doc, err := WriteEngineComparisonV2WithProducer(ctx, planPath, batchDir, outDir, nil)
	if err != nil || doc["eligible"] != false || doc["format_version"] != EngineComparisonV2FormatVersion {
		t.Fatalf("WriteEngineComparisonV2WithProducer err=%v doc=%#v", err, doc)
	}
	ver, err := VerifyEngineComparisonV2(ctx, outDir, nil)
	if err != nil || ver["verified"] != true {
		t.Fatalf("VerifyEngineComparisonV2 err=%v ver=%#v", err, ver)
	}

	// Legacy v1 artifact raises UnsupportedFormatError.
	legacyDir := filepath.Join(tmp, "legacy-v1")
	_ = os.MkdirAll(legacyDir, 0o755)
	sha := strings.Repeat("a", 64)
	raw, _ := canonicaljson.MarshalCompact(map[string]any{
		"schema_version": 3, "definition": engineComparisonV1Def,
		"source_runs": []any{map[string]any{"run_id": "r1"}},
		"producer":    map[string]any{"tool_source_sha256": sha, "template_sha256": sha},
	})
	_ = os.WriteFile(filepath.Join(legacyDir, engineComparisonResultFile), raw, 0o644)
	var ufe *evidence.UnsupportedFormatError
	if _, err := VerifyEngineComparisonV2(ctx, legacyDir, nil); !errors.As(err, &ufe) {
		t.Fatalf("expected UnsupportedFormatError for legacy v1, got %v", err)
	}
}

func TestTuningComparisonReportHelpersAndContractErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := WriteTuningComparison(ctx, TuningComparisonReportOptions{}); err == nil {
		t.Fatal("expected contract error on empty options")
	}
	if _, err := WriteTuningComparison(ctx, TuningComparisonReportOptions{PlanPath: "p", OutDir: "o"}); err == nil {
		t.Fatal("expected contract error when neither batch nor blocks provided")
	}

	// Verify markdown rendering and ledger entry projection from typed TuningComparisonResult.
	candSpd, baseSpd, deltaPct, passed, total, rss := 55.0, 50.0, 10.0, 18.0, int64(20), int64(2*1024*1024*1024)
	res := &analysis.TuningComparisonResult{
		SchemaVersion: analysis.SchemaVersion, Definition: analysis.TuningComparisonDefinition,
		ExperimentID: "exp-tune-1", EngineFamily: "llama-cpp", Schedule: "abba", SpeedMetric: "decode_tokens_per_second",
		Model: map[string]any{"display_name": "Qwen3-8B"}, Bundle: map[string]any{"bundle_id": "zh-core-v3"},
		SideA: analysis.TuningSideSummary{Role: "baseline", PeakRSSBytes: &rss},
		SideB: analysis.TuningSideSummary{Role: "candidate", StartupArgs: []string{"-fa", "on"}, PeakRSSBytes: &rss},
		ABBA:  tuning.ABBAResult{BaseMedian: &baseSpd, CandMedian: &candSpd, DeltaPct: &deltaPct, RobustWin: true, Stable: true},
		Quality: analysis.TuningQualitySummary{
			BasePassed: &passed, CandPassed: &passed, Total: &total,
			PairedFlips: &tuning.PairedFlips{ComparedCases: 20, NewPass: 1, NewFail: 0, NetDelta: 1},
		},
		Noise:             tuning.NoiseAssessment{Status: tuning.NoiseClean},
		StartupParameters: analysis.TuningStartupSummary{Status: "verified"},
		Blocks:            []analysis.TuningBlockSummary{{Block: 1, Side: "a", RunID: "r1", SpeedTPS: &baseSpd, Total: &total, NoiseStatus: tuning.NoiseClean, ParamStatus: "verified"}},
		PairedDeltas:      []float64{0.10}, Verdict: tuning.VerdictPassed, Reasons: []string{"robust_win"},
	}
	md := renderTuningComparisonMarkdown(res)
	for _, want := range []string{"# Tuning Comparison Report: exp-tune-1", "**PASSED**", "50.00", "55.00", "+10.00%", "18/20", "Pair 1: +10.00%"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown missing %q:\n%s", want, md)
		}
	}
	entry := tuningLedgerEntry(res)
	if entry.Source != "tuning-compare" || entry.Verdict != tuning.VerdictPassed || entry.Model != "Qwen3-8B" || entry.Passed == nil || *entry.Passed != 18 {
		t.Fatalf("unexpected ledger entry: %+v", entry)
	}
}
