package matrix

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/tuning"
)

func TestMatrixSummaryVerdictsPairedFlipsAndStrictSchema(t *testing.T) {
	tmp := t.TempDir()
	plan := map[string]any{
		"schema_version": 3,
		"run_id":         "mx-tuning-verdicts",
		"node":           "test-node",
		"suite":          "zh-core",
		"reasoning_mode": "off",
		"groups": []any{
			map[string]any{
				"id":            "g1",
				"engines":       []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": "/m/m.gguf"}},
				"context_sizes": []any{4096},
				"variants": []any{
					map[string]any{"label": "baseline", "args": []any{}},
					map[string]any{"label": "fast-q8", "args": []any{"-ctk", "q8_0"}},
					map[string]any{"label": "tiny-gain", "args": []any{"-fa", "on"}},
					map[string]any{"label": "mismatch-var", "args": []any{"-b", "2048"}},
					map[string]any{"label": "noisy-pause", "args": []any{"-ub", "512"}},
					map[string]any{"label": "metric-diff", "args": []any{"-t", "8"}},
				},
			},
			map[string]any{
				"id":            "g-no-base",
				"engines":       []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": "/m/m.gguf"}},
				"context_sizes": []any{4096},
				"variants": []any{
					map[string]any{"label": "only-q8", "args": []any{"-ctk", "q8_0"}},
				},
			},
		},
	}

	baseCases := map[string]string{
		"c1": "pass",
		"c2": "pass",
		"c3": "fail",
		"c4": "pass",
	}
	fastQ8Cases := map[string]string{
		"c1": "pass",
		"c2": "fail", // new_fail
		"c3": "pass", // new_pass
		"c4": "pass",
	}

	exec := TrialFunc(func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
		trialID := filepath.Base(filepath.Dir(jobDir))
		runDir := filepath.Join(jobDir, "run")
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		clean := tuning.NoiseClean
		paused := tuning.NoisePaused

		switch {
		case strings.HasSuffix(trialID, "--baseline"):
			writeStartupParamsObs(t, runDir, false, map[string]any{
				"family":  "llama-cpp",
				"summary": map[string]any{"verified_count": 2, "mismatch_count": 0, "unverified_count": 0},
			})
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 3, "total": 4, "decode_tokens_per_second": 40.0, "peak_rss_bytes": 1000},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean, CaseQualities: baseCases},
			}, nil

		case strings.HasSuffix(trialID, "--fast-q8"):
			writeStartupParamsObs(t, runDir, false, map[string]any{
				"family": "llama-cpp",
				"parameters": map[string]any{
					"kv_cache_type_k": map[string]any{"requested": "q8_0", "observed": "q8_0", "status": "verified"},
				},
				"summary": map[string]any{"verified_count": 1, "mismatch_count": 0, "unverified_count": 0},
			})
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 3, "total": 4, "decode_tokens_per_second": 44.0, "peak_rss_bytes": 900},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean, CaseQualities: fastQ8Cases},
			}, nil

		case strings.HasSuffix(trialID, "--tiny-gain"):
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 3, "total": 4, "decode_tokens_per_second": 40.6},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean, CaseQualities: baseCases},
			}, nil

		case strings.HasSuffix(trialID, "--mismatch-var"):
			writeStartupParamsObs(t, runDir, false, map[string]any{
				"family": "llama-cpp",
				"parameters": map[string]any{
					"batch_size": map[string]any{"requested": "2048", "observed": "512", "status": "mismatch"},
				},
				"summary": map[string]any{"verified_count": 0, "mismatch_count": 1, "unverified_count": 0},
			})
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 4, "total": 4, "decode_tokens_per_second": 55.0},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean, CaseQualities: baseCases},
			}, nil

		case strings.HasSuffix(trialID, "--noisy-pause"):
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 4, "total": 4, "decode_tokens_per_second": 52.0},
				Tuning: &TrialTuningEvidence{
					NoiseStatus:   &paused,
					NoiseReasons:  []string{"severe_external_cpu"},
					CaseQualities: baseCases,
				},
			}, nil

		case strings.HasSuffix(trialID, "--metric-diff"):
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 3, "total": 4, "output_tokens_per_second": 48.0},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean, CaseQualities: baseCases},
			}, nil

		default: // g-no-base only-q8
			return TrialOutcome{
				State: "done", RunPath: runDir,
				Metrics: map[string]any{"passed": 3, "total": 4, "decode_tokens_per_second": 46.0},
				Tuning:  &TrialTuningEvidence{NoiseStatus: &clean},
			}, nil
		}
	})

	outDir := filepath.Join(tmp, "out")
	code, summary, err := RunMatrix(
		context.Background(),
		writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan),
		outDir,
		MatrixDeps{
			Executor:       exec,
			ExportReport:   fakeExporter(t),
			Probes:         okProbes(32),
			SettleDuration: zeroDurationPtr(),
		},
	)
	if err != nil || code != ExitComplete {
		t.Fatalf("RunMatrix failed: code=%d err=%v", code, err)
	}

	// Strictly validate matrix-summary.json on disk against schemas/matrix_summary.schema.json.
	summaryPath := filepath.Join(outDir, "matrix-summary.json")
	if err := schemas.ValidateJSONFile("matrix_summary", summaryPath); err != nil {
		t.Fatalf("ValidateJSONFile(matrix_summary) failed: %v", err)
	}
	rawBytes, err := os.ReadFile(summaryPath)
	if err != nil {
		t.Fatalf("read matrix-summary.json: %v", err)
	}
	if strings.Contains(string(rawBytes), "case_qualities") {
		t.Fatalf("matrix-summary.json must never expose per-case case_qualities map")
	}

	byVariant := map[string]map[string]any{}
	for _, row := range summary["trials"].([]map[string]any) {
		byVariant[asString(row["variant"])] = row
	}

	// 1. Baseline keeps lossy/startup/noise, omits paired_flips/speed_delta_pct/verdict.
	base := byVariant["baseline"]
	if base["lossy"] != false || base["startup_params_status"] != "verified" ||
		optionalInt64Val(base["startup_params_mismatch_count"]) != 0 || base["noise_status"] != "clean" {
		t.Fatalf("unexpected baseline tuning evidence: %+v", base)
	}
	for _, forbidden := range []string{"paired_flips", "speed_delta_pct", "verdict", "verdict_reasons"} {
		if _, exists := base[forbidden]; exists {
			t.Fatalf("baseline must omit %s, got %+v", forbidden, base)
		}
	}

	// 2. fast-q8: clear_speedup (+10%), lossy_track, has_quality_flips (+1/-1, c2 failed).
	fast := byVariant["fast-q8"]
	if fast["lossy"] != true || fast["verdict"] != tuning.VerdictPassed {
		t.Fatalf("expected fast-q8 lossy=true verdict=passed, got %+v", fast)
	}
	delta, ok := asFloat64(fast["speed_delta_pct"])
	if !ok || math.Abs(delta-10.0) > 1e-6 {
		t.Fatalf("expected fast-q8 speed_delta_pct=10.0, got %v", fast["speed_delta_pct"])
	}
	fastReasons, _ := asStringSlice(fast["verdict_reasons"])
	wantFastReasons := []string{"clear_speedup", "has_quality_flips", "lossy_track"}
	if !slices.Equal(fastReasons, wantFastReasons) {
		t.Fatalf("fast-q8 verdict_reasons = %v, want %v", fastReasons, wantFastReasons)
	}
	flips := pairedFlipsFromMap(fast["paired_flips"])
	if flips == nil || flips.ComparedCases != 4 || flips.NewPass != 1 || flips.NewFail != 1 || flips.NetDelta != 0 ||
		!slices.Equal(flips.NewFailCases, []string{"c2"}) {
		t.Fatalf("unexpected fast-q8 paired_flips: %+v", flips)
	}

	// 3. tiny-gain: +1.5% within 3% noise band -> leaning (within_noise_band).
	tiny := byVariant["tiny-gain"]
	tinyReasons, _ := asStringSlice(tiny["verdict_reasons"])
	if tiny["verdict"] != tuning.VerdictLeaning || !slices.Contains(tinyReasons, "within_noise_band") {
		t.Fatalf("expected tiny-gain leaning/within_noise_band, got %+v", tiny)
	}

	// 4. mismatch-var: startup parameter mismatch blocks verdict despite +37.5% speedup.
	mm := byVariant["mismatch-var"]
	mmReasons, _ := asStringSlice(mm["verdict_reasons"])
	if mm["startup_params_status"] != "mismatch" || optionalInt64Val(mm["startup_params_mismatch_count"]) != 1 ||
		mm["verdict"] != tuning.VerdictBlocked || !slices.Contains(mmReasons, "startup_parameter_mismatch") {
		t.Fatalf("expected mismatch-var blocked/startup_parameter_mismatch, got %+v", mm)
	}

	// 5. noisy-pause: noise_paused blocks verdict.
	np := byVariant["noisy-pause"]
	npReasons, _ := asStringSlice(np["verdict_reasons"])
	if np["noise_status"] != tuning.NoisePaused || np["verdict"] != tuning.VerdictBlocked ||
		!slices.Contains(npReasons, "noise_paused") {
		t.Fatalf("expected noisy-pause blocked/noise_paused, got %+v", np)
	}

	// 6. metric-diff: mismatched speed_metric -> speed_delta_pct omitted, verdict=leaning (missing_speed).
	md := byVariant["metric-diff"]
	mdReasons, _ := asStringSlice(md["verdict_reasons"])
	if _, hasDelta := md["speed_delta_pct"]; hasDelta {
		t.Fatalf("mismatched speed_metric must omit speed_delta_pct, got %+v", md)
	}
	if md["verdict"] != tuning.VerdictLeaning || !slices.Contains(mdReasons, "missing_speed") {
		t.Fatalf("expected metric-diff leaning/missing_speed, got %+v", md)
	}

	// 7. No-baseline group keeps lossy/noise and omits verdict/paired_flips/speed_delta_pct.
	noBase := byVariant["only-q8"]
	if noBase["lossy"] != true || noBase["noise_status"] != "clean" {
		t.Fatalf("expected only-q8 lossy=true noise=clean, got %+v", noBase)
	}
	for _, forbidden := range []string{"paired_flips", "speed_delta_pct", "verdict", "verdict_reasons"} {
		if _, exists := noBase[forbidden]; exists {
			t.Fatalf("no-baseline trial must omit %s, got %+v", forbidden, noBase)
		}
	}
}

func TestAnchorBaselinePrecedenceAndSchemaRejectsInvalidTuningFields(t *testing.T) {
	records := []map[string]any{
		{
			"trial_id": "g1--e0m0--c4096--empty", "group": "g1", "engine": "E", "model": "M",
			"context_size": 4096, "variant": "empty", "extra_args": []string{}, "status": "done",
			"passed": int64(20), "total": int64(20), "decode_tokens_per_second": 30.0, "speed_metric": "decode_tokens_per_second",
		},
		{
			"trial_id": "g1--e0m0--c4096--baseline", "group": "g1", "engine": "E", "model": "M",
			"context_size": 4096, "variant": "baseline", "extra_args": []string{"-fa", "on"}, "status": "done",
			"passed": int64(20), "total": int64(20), "decode_tokens_per_second": 40.0, "speed_metric": "decode_tokens_per_second",
		},
		{
			"trial_id": "g1--e0m0--c4096--cand", "group": "g1", "engine": "E", "model": "M",
			"context_size": 4096, "variant": "cand", "extra_args": []string{"-fa", "on", "-b", "1024"}, "status": "done",
			"passed": int64(17), "total": int64(20), "decode_tokens_per_second": 50.0, "speed_metric": "decode_tokens_per_second",
		},
	}
	enrichSummaryTuningVerdicts(nil, records, nil, "")

	// variant=="baseline" takes priority over earlier len(extra_args)==0.
	if _, hasVerdict := records[1]["verdict"]; hasVerdict {
		t.Fatalf("baseline variant must be selected as anchor and omit verdict, got %+v", records[1])
	}
	// empty (30 vs baseline 40 = -25%) -> failed speed_regression.
	emptyReasons, _ := asStringSlice(records[0]["verdict_reasons"])
	if records[0]["verdict"] != tuning.VerdictFailed || !slices.Contains(emptyReasons, "speed_regression") {
		t.Fatalf("expected empty variant failed/speed_regression vs baseline, got %+v", records[0])
	}
	// cand (passed 17 vs 20, drop 3 > TieQuestions=2) -> failed quality_regression.
	candReasons, _ := asStringSlice(records[2]["verdict_reasons"])
	if records[2]["verdict"] != tuning.VerdictFailed || !slices.Contains(candReasons, "quality_regression") {
		t.Fatalf("expected cand failed/quality_regression, got %+v", records[2])
	}

	// Schema rejects unknown tuning field and invalid verdict enum.
	badSummary := map[string]any{
		"schema_version": 3, "run_id": "bad", "node": "n", "platform": "darwin",
		"inferyard_version": "0.1.0", "status": "complete", "blocked_reason": nil,
		"studio_report": nil, "started_at": "2026-01-01T00:00:00Z", "finished_at": "2026-01-01T00:01:00Z",
		"smoke": []any{},
		"trials": []map[string]any{{
			"trial_id": "t1", "group": "g1", "engine": "E", "model": "M", "context_size": 4096,
			"variant": "v1", "extra_args": []string{}, "suite": "zh-core", "status": "done",
			"reason": nil, "passed": 10, "total": 10, "decode_tokens_per_second": 20.0,
			"output_tokens_per_second": nil, "speed_metric": "decode_tokens_per_second",
			"below_speed_floor": nil, "peak_rss_bytes": nil, "run_path": nil,
			"verdict": "invalid_verdict",
		}},
	}
	if err := ValidateSummaryDocument(badSummary); err == nil {
		t.Fatal("expected ValidateSummaryDocument to reject invalid verdict enum")
	}
	delete(badSummary["trials"].([]map[string]any)[0], "verdict")
	badSummary["trials"].([]map[string]any)[0]["case_qualities"] = map[string]string{"c1": "pass"}
	if err := ValidateSummaryDocument(badSummary); err == nil {
		t.Fatal("expected ValidateSummaryDocument to reject unexpected case_qualities property")
	}
}

func anchorRec(variant string, args []string, status string, speed float64) map[string]any {
	r := map[string]any{
		"trial_id": "g1--e0m0--c4096--" + variant, "group": "g1", "engine": "E", "model": "M",
		"context_size": 4096, "variant": variant, "extra_args": args, "status": status,
	}
	if status == "done" {
		r["passed"], r["total"] = int64(20), int64(20)
		r["decode_tokens_per_second"], r["speed_metric"] = speed, "decode_tokens_per_second"
	}
	return r
}

func TestAnchorDoesNotFallbackWhenExplicitBaselineNotDone(t *testing.T) {
	for _, st := range []string{"pending", "running", "failed", "smoke_blocked"} {
		records := []map[string]any{
			anchorRec("default", []string{}, "done", 40),
			anchorRec("fast", []string{"--x"}, "done", 48),
			anchorRec("baseline", []string{}, st, 0),
		}
		enrichSummaryTuningVerdicts(nil, records, nil, "")
		for _, idx := range []int{0, 1} {
			for _, f := range []string{"verdict", "verdict_reasons", "speed_delta_pct", "paired_flips"} {
				if _, ok := records[idx][f]; ok {
					t.Fatalf("status=%s rec[%d] must omit %s, got %+v", st, idx, f, records[idx])
				}
			}
		}
	}

	records := []map[string]any{
		anchorRec("default", []string{}, "done", 40),
		anchorRec("fast", []string{"--x"}, "done", 48),
	}
	enrichSummaryTuningVerdicts(nil, records, nil, "")
	if _, ok := records[0]["verdict"]; ok || records[1]["verdict"] != tuning.VerdictPassed {
		t.Fatalf("without explicit baseline expected empty-args anchor + fast=passed, got %+v", records)
	}
}
