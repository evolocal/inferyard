package matrix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

func sampleContextSpeedPlan(overrides map[string]any) map[string]any {
	plan := map[string]any{
		"schema_version": 3,
		"run_id":         "mx-cs-test",
		"node":           "test-node",
		"suite":          "zh-context-speed",
		"preflight":      map[string]any{"min_available_ram_gib": 4},
		"groups": []any{
			map[string]any{
				"id":            "cs64k",
				"engines":       []any{map[string]any{"name": "Prism", "path": "/e/llama-server", "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": "/m/m.gguf"}},
				"context_sizes": []any{65536},
				"variants": []any{
					map[string]any{"label": "baseline", "args": []any{}},
					map[string]any{"label": "kv-q8", "args": []any{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "1024"}},
				},
			},
		},
	}
	for k, v := range overrides {
		if v == nil {
			delete(plan, k)
		} else {
			plan[k] = v
		}
	}
	return plan
}

func TestContextSpeedCheckPlanValidationMatrix(t *testing.T) {
	t.Run("accepts 64K/128K/256K llama-cpp default off and zh-smoke", func(t *testing.T) {
		p := sampleContextSpeedPlan(map[string]any{
			"smoke": map[string]any{"suite": "zh-smoke", "min_pass_rate": 0.75},
		})
		p["groups"].([]any)[0].(map[string]any)["context_sizes"] = []any{65536, 131072, 262144}
		checked, err := CheckPlan(p)
		if err != nil {
			t.Fatalf("expected valid zh-context-speed plan, got err=%v", err)
		}
		if effectiveReasoningMode(checked) != "off" {
			t.Fatalf("expected omitted reasoning_mode to default off, got %q", effectiveReasoningMode(checked))
		}
		pOff := sampleContextSpeedPlan(map[string]any{"reasoning_mode": "off"})
		if _, err := CheckPlan(pOff); err != nil {
			t.Fatalf("expected explicit reasoning_mode=off to pass, got %v", err)
		}
	})

	rejectCases := []struct {
		name   string
		mutate func(map[string]any)
	}{
		{
			name: "non_llama_cpp_family",
			mutate: func(p map[string]any) {
				p["groups"].([]any)[0].(map[string]any)["engines"].([]any)[0].(map[string]any)["family"] = "mlx-lm"
			},
		},
		{
			name: "omitted_engine_family",
			mutate: func(p map[string]any) {
				delete(p["groups"].([]any)[0].(map[string]any)["engines"].([]any)[0].(map[string]any), "family")
			},
		},
		{
			name: "invalid_context_32768",
			mutate: func(p map[string]any) {
				p["groups"].([]any)[0].(map[string]any)["context_sizes"] = []any{32768}
			},
		},
		{
			name: "reasoning_mode_on",
			mutate: func(p map[string]any) {
				p["reasoning_mode"] = "on"
			},
		},
		{
			name: "smoke_suite_context_speed",
			mutate: func(p map[string]any) {
				p["smoke"] = map[string]any{"suite": "zh-context-speed", "min_pass_rate": 0.5}
			},
		},
		{
			name: "ordinary_suite_with_smoke_context_speed",
			mutate: func(p map[string]any) {
				p["suite"] = "zh-core"
				p["smoke"] = map[string]any{"suite": "zh-context-speed", "min_pass_rate": 0.5}
			},
		},
		{
			name: "variant_alias_flag",
			mutate: func(p map[string]any) {
				p["groups"].([]any)[0].(map[string]any)["variants"] = []any{
					map[string]any{"label": "bad", "args": []any{"--alias", "foo"}},
				}
			},
		},
		{
			name: "variant_reasoning_flag",
			mutate: func(p map[string]any) {
				p["groups"].([]any)[0].(map[string]any)["variants"] = []any{
					map[string]any{"label": "bad", "args": []any{"--reasoning", "off"}},
				}
			},
		},
		{
			name: "variant_parallel_flag",
			mutate: func(p map[string]any) {
				p["groups"].([]any)[0].(map[string]any)["variants"] = []any{
					map[string]any{"label": "bad", "args": []any{"-np", "2"}},
				}
			},
		},
		{
			name: "variant_ctx_flag",
			mutate: func(p map[string]any) {
				p["groups"].([]any)[0].(map[string]any)["variants"] = []any{
					map[string]any{"label": "bad", "args": []any{"-c", "65536"}},
				}
			},
		},
		{
			name: "variant_non_whitelist_flag",
			mutate: func(p map[string]any) {
				p["groups"].([]any)[0].(map[string]any)["variants"] = []any{
					map[string]any{"label": "bad", "args": []any{"--spec-type", "draft-mtp"}},
				}
			},
		},
		{
			name: "variant_duplicate_flag_alias",
			mutate: func(p map[string]any) {
				p["groups"].([]any)[0].(map[string]any)["variants"] = []any{
					map[string]any{"label": "bad", "args": []any{"-b", "512", "--batch-size", "1024"}},
				}
			},
		},
	}
	for _, tc := range rejectCases {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			p := sampleContextSpeedPlan(nil)
			tc.mutate(p)
			_, err := CheckPlan(p)
			var ce *evidence.ContractError
			if !errors.As(err, &ce) {
				t.Fatalf("expected ContractError for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestContextSpeedBatchNoiseStartupAggregationAndIncompleteFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	tmp := t.TempDir()

	t.Run("incomplete batch fails with reason", func(t *testing.T) {
		incBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "inc"), fakeCSBatchSpec{
			ContextSize: 65536, FailAfterRuns: 2,
		})
		inputs, err := analysis.ReadContextSpeedInputs(context.Background(), incBatch)
		if err != nil {
			t.Fatalf("ReadContextSpeedInputs: %v", err)
		}
		proj, err := analysis.ProjectContextSpeed(context.Background(), inputs)
		if err != nil {
			t.Fatalf("ProjectContextSpeed: %v", err)
		}
		_, complete, reason := ExtractContextSpeedMetrics(inputs, proj)
		if complete || reason == "" {
			t.Fatalf("expected incomplete batch to fail with reason, got complete=%v reason=%q", complete, reason)
		}
	})

	t.Run("unstable batch env surfaces noisy status via ReadContextSpeedInputs", func(t *testing.T) {
		noisyBatch := createSealedContextSpeedBatch(t, filepath.Join(tmp, "noisy"), fakeCSBatchSpec{
			ContextSize: 65536, UnstableEnv: true,
		})
		ev := collectTrialTuningEvidence("llama-cpp", nil, noisyBatch, nil)
		if ev.NoiseStatus == nil || *ev.NoiseStatus != tuning.NoiseNoisy {
			t.Fatalf("expected noisy status from batch, got %+v", ev)
		}
		if !slices.Contains(ev.NoiseReasons, "unstable_environment") {
			t.Fatalf("expected unstable_environment reason, got %v", ev.NoiseReasons)
		}
	})

	t.Run("batch startup_parameters aggregates mismatch sum, worst status, and ClassifyObserved", func(t *testing.T) {
		batchDir := filepath.Join(tmp, "agg-batch")
		if err := os.MkdirAll(filepath.Join(batchDir, "runs"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeJSONTestFile(t, filepath.Join(batchDir, "batch.json"), map[string]any{"schema_version": 3})

		writeStartupParamsObs(t, filepath.Join(batchDir, "runs", "run-1"), true, map[string]any{
			"family": "llama-cpp",
			"parameters": map[string]any{
				"kv_cache_type_k": map[string]any{"requested": "q4_0", "observed": "q4_0", "status": "verified"},
			},
			"summary": map[string]any{"verified_count": 1, "unverified_count": 0, "mismatch_count": 0},
		})
		writeStartupParamsObs(t, filepath.Join(batchDir, "runs", "run-2"), false, map[string]any{
			"family": "llama-cpp",
			"parameters": map[string]any{
				"flash_attention": map[string]any{"requested": "on", "observed": nil, "status": "unverified"},
			},
			"summary": map[string]any{"verified_count": 0, "unverified_count": 1, "mismatch_count": 1},
		})
		writeStartupParamsObs(t, filepath.Join(batchDir, "runs", "run-3"), true, map[string]any{
			"family":     "llama-cpp",
			"parameters": map[string]any{},
			"summary":    map[string]any{"verified_count": 0, "unverified_count": 0, "mismatch_count": 2},
		})

		ev := collectTrialTuningEvidence("llama-cpp", nil, batchDir, nil)
		if ev.StartupParamsStatus == nil || *ev.StartupParamsStatus != "mismatch" {
			t.Fatalf("expected aggregated status=mismatch, got %v", ev.StartupParamsStatus)
		}
		if ev.StartupParamsMismatchCount == nil || *ev.StartupParamsMismatchCount != 3 {
			t.Fatalf("expected aggregated mismatch_count=3, got %v", ev.StartupParamsMismatchCount)
		}
		if ev.Lossy == nil || !*ev.Lossy || !slices.Equal(ev.LossyReasons, []string{"kv_cache_quantized:k=q4_0"}) {
			t.Fatalf("expected ClassifyObserved on first valid obs -> lossy kv_cache_quantized:k=q4_0, got %+v", ev)
		}

		// Verified + unverified (no mismatch) -> unverified, mismatch_count=0.
		unvBatch := filepath.Join(tmp, "unv-batch")
		writeJSONTestFile(t, filepath.Join(unvBatch, "batch.json"), map[string]any{"schema_version": 3})
		writeStartupParamsObs(t, filepath.Join(unvBatch, "runs", "run-1"), true, map[string]any{
			"family":  "llama-cpp",
			"summary": map[string]any{"verified_count": 2, "unverified_count": 0, "mismatch_count": 0},
		})
		writeStartupParamsObs(t, filepath.Join(unvBatch, "runs", "run-2"), false, map[string]any{
			"family":  "llama-cpp",
			"summary": map[string]any{"verified_count": 0, "unverified_count": 1, "mismatch_count": 0},
		})
		evUnv := collectTrialTuningEvidence("llama-cpp", nil, unvBatch, nil)
		if evUnv.StartupParamsStatus == nil || *evUnv.StartupParamsStatus != "unverified" ||
			evUnv.StartupParamsMismatchCount == nil || *evUnv.StartupParamsMismatchCount != 0 {
			t.Fatalf("expected unverified/0, got %+v", evUnv)
		}
	})

	t.Run("routing predicate separates zh-smoke from zh-context-speed", func(t *testing.T) {
		if isContextSpeedTrialParams(map[string]any{"bundles": []string{"zh-smoke"}}) {
			t.Fatal("zh-smoke must stay on ordinary single-trial path")
		}
		if !isContextSpeedTrialParams(map[string]any{"bundles": []string{"zh-context-speed"}}) {
			t.Fatal("zh-context-speed must route to context-speed batch path")
		}
	})
}
