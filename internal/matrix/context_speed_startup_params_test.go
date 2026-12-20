package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/tuning"
)

func TestContextSpeedBatchStartupParametersEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	tmp := t.TempDir()
	kvArgs := []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}

	baseLog := strings.Join([]string{
		"llm_load_tensors: offloaded 0/32 layers to GPU",
		"llama_context: n_ctx = 65536",
	}, "\n")
	verifiedLog := strings.Join([]string{
		"llm_load_tensors: offloaded 0/32 layers to GPU",
		"llama_context: n_ctx = 65536",
		"llama_context: flash_attn = enabled",
		"llama_kv_cache_unified: KV self size = 512.00 MiB, K (q8_0): 256.00 MiB, V (q8_0): 256.00 MiB",
	}, "\n")
	partialUnverifiedLog := strings.Join([]string{
		"llm_load_tensors: offloaded 0/32 layers to GPU",
		"llama_context: n_ctx = 65536",
		"llama_kv_cache: type_k = q8_0",
	}, "\n")
	mismatchLog := strings.Join([]string{
		"llm_load_tensors: offloaded 0/32 layers to GPU",
		"llama_context: n_ctx = 65536",
		"llama_context: flash_attn = enabled",
		"llama_kv_cache: type_k = f16, type_v = q8_0",
	}, "\n")

	// Run real rt.ExecuteBatchRun (5 repeats each) with real EngineLogPath files and loopback fake Prism servers.
	baseBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "b-base"), fakeCSBatchSpec{
		ContextSize: 65536, PromptTokens: 100, PromptMS: 400.0, PredictedMS: 500.0,
		StartupLog: baseLog,
	})
	verifiedBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "b-verified"), fakeCSBatchSpec{
		ContextSize: 65536, PromptTokens: 100, PromptMS: 400.0, PredictedMS: 400.0, // +25% decode speedup
		ExtraStartup: kvArgs,
		StartupLog:   verifiedLog,
	})
	unverifiedBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "b-unverified"), fakeCSBatchSpec{
		ContextSize: 65536, PromptTokens: 100, PromptMS: 400.0, PredictedMS: 400.0,
		ExtraStartup: kvArgs,
		StartupLog:   partialUnverifiedLog,
	})
	mismatchBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "b-mismatch"), fakeCSBatchSpec{
		ContextSize: 65536, PromptTokens: 100, PromptMS: 400.0, PredictedMS: 400.0,
		ExtraStartup: kvArgs,
		StartupLog:   mismatchLog,
	})

	// Verify all 5 sealed sub-trials per batch contain real startup_parameters observations.
	assertBatchSubTrialStartupParams(t, verifiedBatch, 6, 0, 0, map[string]string{
		"flash_attention": "verified",
		"kv_cache_type_k": "verified",
		"kv_cache_type_v": "verified",
	})
	assertBatchSubTrialStartupParams(t, unverifiedBatch, 4, 2, 0, map[string]string{
		"kv_cache_type_k": "verified",
		"flash_attention": "unverified",
		"kv_cache_type_v": "unverified",
	})
	assertBatchSubTrialStartupParams(t, mismatchBatch, 5, 0, 1, map[string]string{
		"flash_attention": "verified",
		"kv_cache_type_k": "mismatch",
		"kv_cache_type_v": "verified",
	})

	planDoc := sampleContextSpeedPlan(nil)
	planDoc["groups"].([]any)[0].(map[string]any)["variants"] = []any{
		map[string]any{"label": "baseline", "args": []any{}},
		map[string]any{"label": "kv-q8-verified", "args": []any{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}},
		map[string]any{"label": "kv-q8-unverified", "args": []any{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}},
		map[string]any{"label": "kv-q8-mismatch", "args": []any{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}},
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), planDoc)
	outDir := filepath.Join(tmp, "out")

	batchByLabel := map[string]string{
		"baseline":         baseBatch,
		"kv-q8-verified":   verifiedBatch,
		"kv-q8-unverified": unverifiedBatch,
		"kv-q8-mismatch":   mismatchBatch,
	}
	execFn := TrialFunc(func(ctx context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
		if err := os.MkdirAll(jobDir, 0o755); err != nil {
			return TrialOutcome{}, err
		}
		trialID := filepath.Base(filepath.Dir(jobDir))
		parts := strings.Split(trialID, "--")
		label := parts[len(parts)-1]
		extraArgs, _ := asStringSlice(params["extra_args"])
		return finalizeContextSpeedTrial(
			ctx, batchByLabel[label], asString(params["context_speed_report_dir"]), trialID, extraArgs,
		)
	})

	var stderr bytes.Buffer
	code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath,
		OutDir:   outDir,
		Version:  DefaultVersion,
		Stderr:   &stderr,
		Deps: &MatrixDeps{
			Executor:       execFn,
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

	summaryPath := filepath.Join(outDir, "matrix-summary.json")
	if err := schemas.ValidateJSONFile("matrix_summary", summaryPath); err != nil {
		t.Fatalf("matrix-summary.json schema validation failed: %v", err)
	}
	rawSum, err := os.ReadFile(summaryPath)
	if err != nil {
		t.Fatal(err)
	}
	var sumDoc map[string]any
	if err := json.Unmarshal(rawSum, &sumDoc); err != nil {
		t.Fatal(err)
	}
	byVariant := map[string]map[string]any{}
	for _, row := range sumDoc["trials"].([]any) {
		m := row.(map[string]any)
		byVariant[asString(m["variant"])] = m
	}

	// Case A: normal verified -> verified, mismatch=0, lossy=true, verdict=passed.
	verRow := byVariant["kv-q8-verified"]
	if verRow["startup_params_status"] != "verified" ||
		optionalInt64Val(verRow["startup_params_mismatch_count"]) != 0 ||
		verRow["startup_params_mismatch_count"] == nil ||
		verRow["lossy"] != true ||
		verRow["verdict"] != tuning.VerdictPassed {
		t.Fatalf("Case A summary mismatch: %+v", verRow)
	}

	// Case B: partial unverified -> unverified, mismatch=0 (never fabricated verified).
	unvRow := byVariant["kv-q8-unverified"]
	if unvRow["startup_params_status"] != "unverified" ||
		optionalInt64Val(unvRow["startup_params_mismatch_count"]) != 0 ||
		unvRow["startup_params_mismatch_count"] == nil ||
		unvRow["verdict"] != tuning.VerdictPassed {
		t.Fatalf("Case B summary mismatch: %+v", unvRow)
	}

	// Case C: parameter mismatch -> mismatch, mismatch_count > 0, verdict=blocked (startup_parameter_mismatch).
	mmRow := byVariant["kv-q8-mismatch"]
	mmReasons, _ := asStringSlice(mmRow["verdict_reasons"])
	if mmRow["startup_params_status"] != "mismatch" ||
		optionalInt64Val(mmRow["startup_params_mismatch_count"]) != 5 ||
		mmRow["verdict"] != tuning.VerdictBlocked ||
		!slices.Contains(mmReasons, "startup_parameter_mismatch") {
		t.Fatalf("Case C summary mismatch: %+v", mmRow)
	}

	// Verify tuning-ledger.jsonl mirrors all three cases accurately.
	entries, err := tuning.ReadLedger(filepath.Join(outDir, tuningLedgerFilename))
	if err != nil {
		t.Fatalf("ReadLedger: %v", err)
	}
	ledgerByVariant := map[string]tuning.LedgerEntry{}
	for _, entry := range entries {
		ledgerByVariant[entry.Variant] = entry
	}
	verLed := ledgerByVariant["kv-q8-verified"]
	if verLed.ParamStatus != "verified" || verLed.ParamMismatchCount == nil || *verLed.ParamMismatchCount != 0 ||
		!verLed.Lossy || verLed.Verdict != tuning.VerdictPassed {
		t.Fatalf("Case A ledger mismatch: %+v", verLed)
	}
	unvLed := ledgerByVariant["kv-q8-unverified"]
	if unvLed.ParamStatus != "unverified" || unvLed.ParamMismatchCount == nil || *unvLed.ParamMismatchCount != 0 {
		t.Fatalf("Case B ledger mismatch: %+v", unvLed)
	}
	mmLed := ledgerByVariant["kv-q8-mismatch"]
	if mmLed.ParamStatus != "mismatch" || mmLed.ParamMismatchCount == nil || *mmLed.ParamMismatchCount != 5 ||
		mmLed.Verdict != tuning.VerdictBlocked || !slices.Contains(mmLed.VerdictReasons, "startup_parameter_mismatch") {
		t.Fatalf("Case C ledger mismatch: %+v", mmLed)
	}
}

func assertBatchSubTrialStartupParams(
	t *testing.T,
	batchDir string,
	wantVerified, wantUnverified, wantMismatch int64,
	wantParamStatus map[string]string,
) {
	t.Helper()
	inputs, err := analysis.ReadContextSpeedInputs(context.Background(), batchDir)
	if err != nil {
		t.Fatalf("ReadContextSpeedInputs(%s): %v", batchDir, err)
	}
	if len(inputs.Runs) != 5 {
		t.Fatalf("expected 5 sub-trials in %s, got %d", batchDir, len(inputs.Runs))
	}
	for i, run := range inputs.Runs {
		obs, err := run.Trial.Evidence.Observation("startup_parameters", "pre_idle", "")
		if err != nil || len(obs) == 0 {
			t.Fatalf("%s sub-trial[%d] missing startup_parameters: err=%v", batchDir, i, err)
		}
		if asString(obs["family"]) != "llama-cpp" || !asBool(obs["has_startup_log"]) {
			t.Fatalf("%s sub-trial[%d] unexpected startup_parameters header: %#v", batchDir, i, obs)
		}
		sum := asMap(obs["summary"])
		gotV, _ := optionalInt64(sum["verified_count"])
		gotU, _ := optionalInt64(sum["unverified_count"])
		gotM, _ := optionalInt64(sum["mismatch_count"])
		if gotV != wantVerified || gotU != wantUnverified || gotM != wantMismatch {
			t.Fatalf("%s sub-trial[%d] counts=(v=%d,u=%d,m=%d), want (%d,%d,%d); params=%#v",
				batchDir, i, gotV, gotU, gotM, wantVerified, wantUnverified, wantMismatch, obs["parameters"])
		}
		params := asMap(obs["parameters"])
		for k, wantSt := range wantParamStatus {
			if gotSt := asString(asMap(params[k])["status"]); gotSt != wantSt {
				t.Fatalf("%s sub-trial[%d] param %s status=%q, want %q (%#v)", batchDir, i, k, gotSt, wantSt, params[k])
			}
		}
	}
}
