package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/tuning"
)

func TestContextSpeedBatchEndToEndSummaryVerdictsLedgerAndPrune(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	tmp := t.TempDir()
	// Create 4 genuine sealed 5-repeat context-speed.v1 batches covering:
	// baseline, kv-q8-fast (passed + lossy), within-band (leaning), slow-reg (failed).
	baseBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "b-base"), fakeCSBatchSpec{
		ContextSize: 65536, PromptTokens: 100, PromptMS: 400.0, PredictedMS: 500.0, // decode=512 tok/s, prefill=250 tok/s, time=0.40s
		PeakRSSByRun: []int64{3 << 30, 4 << 30, 3 << 30, 3 << 30, 3 << 30},         // max 4 GiB
	})
	fastBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "b-fast"), fakeCSBatchSpec{
		ContextSize: 65536, PromptTokens: 100, PromptMS: 450.0, PredictedMS: 400.0, // decode=640 tok/s (+25%), prefill=222.22
		PeakRSSByRun: []int64{2 << 30, 3 << 30, 3 << 30, 2 << 30, 2 << 30},         // max 3 GiB
		ExtraStartup: []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"},
	})
	leanBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "b-lean"), fakeCSBatchSpec{
		ContextSize: 65536, PromptTokens: 100, PromptMS: 400.0, PredictedMS: 495.0, // ~+1% within noise band
		PeakRSSByRun: []int64{4 << 30, 4 << 30, 4 << 30, 4 << 30, 4 << 30},
		ExtraStartup: []string{"-b", "1024"},
	})
	slowBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "b-slow"), fakeCSBatchSpec{
		ContextSize: 65536, PromptTokens: 100, PromptMS: 500.0, PredictedMS: 600.0, // -16.7% regression
		ExtraStartup: []string{"-b", "512"},
	})

	planDoc := sampleContextSpeedPlan(nil)
	planDoc["groups"].([]any)[0].(map[string]any)["variants"] = []any{
		map[string]any{"label": "baseline", "args": []any{}},
		map[string]any{"label": "kv-q8-fast", "args": []any{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}},
		map[string]any{"label": "within-band", "args": []any{"-b", "1024"}},
		map[string]any{"label": "slow-reg", "args": []any{"-b", "512"}},
		map[string]any{"label": "blocked-var", "args": []any{"-ub", "256"}},
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), planDoc)
	outDir := filepath.Join(tmp, "out")

	batchByLabel := map[string]string{
		"baseline":    baseBatch,
		"kv-q8-fast":  fastBatch,
		"within-band": leanBatch,
		"slow-reg":    slowBatch,
		"blocked-var": fastBatch,
	}
	execFn := TrialFunc(func(ctx context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
		if err := os.MkdirAll(jobDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		if asString(params["reasoning_mode"]) != "off" {
			t.Fatalf("expected reasoning_mode=off in params, got %v", params["reasoning_mode"])
		}
		trialID := filepath.Base(filepath.Dir(jobDir))
		parts := strings.Split(trialID, "--")
		label := parts[len(parts)-1]
		extraArgs, _ := asStringSlice(params["extra_args"])
		out, err := finalizeContextSpeedTrial(
			ctx, batchByLabel[label], asString(params["context_speed_report_dir"]), trialID, extraArgs,
		)
		if label == "blocked-var" && out.Tuning != nil {
			paused := tuning.NoisePaused
			out.Tuning.NoiseStatus = &paused
			out.Tuning.NoiseReasons = []string{"severe_external_cpu"}
		}
		return out, err
	})

	exportCalled := false
	var stderr bytes.Buffer
	code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath,
		OutDir:   outDir,
		Version:  DefaultVersion,
		Stderr:   &stderr,
		PruneRaw: true,
		Deps: &MatrixDeps{
			Executor: execFn,
			ExportReport: func(context.Context, []string, string) (string, error) {
				exportCalled = true
				return "", errors.New("studio report should not run for zh-context-speed")
			},
			Probes:         okProbes(32),
			SettleDuration: zeroDurationPtr(),
			Version:        DefaultVersion,
			Stderr:         &stderr,
		},
	})
	if err != nil {
		t.Fatalf("ExecuteMatrixRun: %v", err)
	}
	if code != ExitComplete || env.Status != "complete" {
		t.Fatalf("expected complete exit 0, got code=%d env=%+v stderr=%s", code, env, stderr.String())
	}
	if exportCalled {
		t.Fatal("ExportReport must be skipped for zh-context-speed")
	}
	if env.Details["pruned_raw"] != true {
		t.Fatalf("expected PruneRaw to succeed without studio.json, got details=%+v", env.Details)
	}
	if _, err := os.Stat(filepath.Join(outDir, "trials")); !os.IsNotExist(err) {
		t.Fatalf("expected trials/ pruned, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "report", "studio.json")); !os.IsNotExist(err) {
		t.Fatalf("studio.json must not exist for zh-context-speed")
	}

	summaryPath := filepath.Join(outDir, "matrix-summary.json")
	if err := schemas.ValidateJSONFile("matrix_summary", summaryPath); err != nil {
		t.Fatalf("matrix-summary.json failed strict schema validation: %v", err)
	}
	rawSum, err := os.ReadFile(summaryPath)
	if err != nil {
		t.Fatal(err)
	}
	var sumDoc map[string]any
	if err := json.Unmarshal(rawSum, &sumDoc); err != nil {
		t.Fatal(err)
	}
	if sumDoc["reasoning_mode"] != "off" || sumDoc["studio_report"] != nil {
		t.Fatalf("unexpected top-level summary fields: reasoning=%v studio_report=%v", sumDoc["reasoning_mode"], sumDoc["studio_report"])
	}

	byVariant := map[string]map[string]any{}
	for _, row := range sumDoc["trials"].([]any) {
		m := row.(map[string]any)
		byVariant[asString(m["variant"])] = m
		tid := asString(m["trial_id"])
		for _, f := range []string{"context-speed-result.json", "summary.md"} {
			p := filepath.Join(outDir, "report", "context-speed", tid, f)
			if _, statErr := os.Stat(p); statErr != nil {
				t.Fatalf("expected preserved context-speed report %s: %v", p, statErr)
			}
		}
	}

	baseRow := byVariant["baseline"]
	if baseRow["passed"] != nil || baseRow["total"] != nil || baseRow["output_tokens_per_second"] != nil {
		t.Fatalf("quality/output metrics must stay nil on zh-context-speed: %+v", baseRow)
	}
	if baseRow["speed_metric"] != "decode_tokens_per_second" {
		t.Fatalf("unexpected speed_metric: %v", baseRow["speed_metric"])
	}
	if got, _ := asFloat64(baseRow["prefill_tokens_per_second"]); math.Abs(got-250.0) > 0.1 {
		t.Fatalf("baseline prefill_tokens_per_second=%v, want 250", got)
	}
	if got, _ := asFloat64(baseRow["prefill_time_seconds"]); math.Abs(got-0.4) > 0.01 {
		t.Fatalf("baseline prefill_time_seconds=%v, want 0.4", got)
	}
	if got, _ := optionalInt64(baseRow["prompt_tokens"]); got != 100 {
		t.Fatalf("baseline prompt_tokens=%v, want 100", baseRow["prompt_tokens"])
	}
	if got, _ := optionalInt64(baseRow["valid_samples"]); got != 5 {
		t.Fatalf("baseline valid_samples=%v, want 5", baseRow["valid_samples"])
	}
	if got, _ := asFloat64(baseRow["peak_rss_bytes"]); got != float64(4<<30) {
		t.Fatalf("baseline peak_rss_bytes=%v, want %d", got, int64(4<<30))
	}

	fastRow := byVariant["kv-q8-fast"]
	if fastRow["verdict"] != tuning.VerdictPassed || fastRow["lossy"] != true {
		t.Fatalf("expected kv-q8-fast passed+lossy, got verdict=%v lossy=%v reasons=%v",
			fastRow["verdict"], fastRow["lossy"], fastRow["verdict_reasons"])
	}
	if delta, _ := asFloat64(fastRow["speed_delta_pct"]); delta < 20.0 {
		t.Fatalf("expected kv-q8-fast speed_delta_pct >= 20, got %v", delta)
	}
	if leanRow := byVariant["within-band"]; leanRow["verdict"] != tuning.VerdictLeaning {
		t.Fatalf("expected within-band leaning, got %+v", leanRow)
	}
	if slowRow := byVariant["slow-reg"]; slowRow["verdict"] != tuning.VerdictFailed || slowRow["peak_rss_bytes"] != nil {
		t.Fatalf("expected slow-reg failed with nil missing peak_rss_bytes, got verdict=%v peak=%v",
			slowRow["verdict"], slowRow["peak_rss_bytes"])
	}
	if blkRow := byVariant["blocked-var"]; blkRow["verdict"] != tuning.VerdictBlocked {
		t.Fatalf("expected blocked-var verdict=blocked, got %+v", blkRow)
	}

	// Verify tuning-ledger.jsonl entries preserve nil passed/total.
	entries, err := tuning.ReadLedger(filepath.Join(outDir, tuningLedgerFilename))
	if err != nil {
		t.Fatalf("ReadLedger: %v", err)
	}
	if len(entries) != 5 {
		t.Fatalf("expected 5 ledger entries, got %d", len(entries))
	}
	for _, entry := range entries {
		if entry.Passed != nil || entry.Total != nil {
			t.Fatalf("ledger entry must keep passed/total nil for zh-context-speed: %+v", entry)
		}
		if entry.SpeedMetric != "decode_tokens_per_second" || entry.SpeedTPS == nil {
			t.Fatalf("ledger entry missing decode speed: %+v", entry)
		}
	}

	// Idempotent re-entry after PruneRaw must succeed without studio.json or re-running trials.
	reCode, reEnv, reErr := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath,
		OutDir:   outDir,
		Version:  DefaultVersion,
		PruneRaw: true,
		Deps: &MatrixDeps{
			Executor: TrialFunc(func(context.Context, string, map[string]any) (TrialOutcome, error) {
				t.Fatal("re-entry on complete pruned context-speed matrix must not execute trials")
				return TrialOutcome{}, nil
			}),
			Probes:         okProbes(32),
			SettleDuration: zeroDurationPtr(),
			Version:        DefaultVersion,
		},
	})
	if reErr != nil || reCode != ExitComplete || reEnv.Status != "complete" {
		t.Fatalf("pruned re-entry failed: code=%d env=%+v err=%v", reCode, reEnv, reErr)
	}
}
