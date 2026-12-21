package matrix

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func sampleContextSpeedPlan(overrides map[string]any) map[string]any {
	plan := map[string]any{
		"schema_version": 3, "run_id": "mx-cs-test", "node": "test-node",
		"suite": "zh-context-speed", "preflight": map[string]any{"min_available_ram_gib": 4},
		"groups": []any{map[string]any{
			"id": "cs64k", "engines": []any{map[string]any{"name": "Prism", "path": "/e/llama-server", "family": "llama-cpp"}},
			"models": []any{map[string]any{"name": "M", "path": "/m/m.gguf"}}, "context_sizes": []any{65536},
			"variants": []any{
				map[string]any{"label": "baseline", "args": []any{}},
				map[string]any{"label": "kv-q8", "args": []any{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "1024"}},
			},
		}},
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

func TestContextSpeedPlanValidationAndRouting(t *testing.T) {
	p := sampleContextSpeedPlan(map[string]any{"smoke": map[string]any{"suite": "zh-smoke", "min_pass_rate": 0.75}})
	p["groups"].([]any)[0].(map[string]any)["context_sizes"] = []any{65536, 131072, 262144}
	checked, err := CheckPlan(p)
	if err != nil || effectiveReasoningMode(checked) != "off" {
		t.Fatalf("valid context-speed plan failed: err=%v mode=%q", err, effectiveReasoningMode(checked))
	}
	if isContextSpeedTrialParams(map[string]any{"bundles": []string{"zh-smoke"}}) || !isContextSpeedTrialParams(map[string]any{"bundles": []string{"zh-context-speed"}}) {
		t.Fatal("context-speed routing predicate mismatch")
	}

	rejectCases := map[string]func(map[string]any){
		"non_llama_family":    func(p map[string]any) { p["groups"].([]any)[0].(map[string]any)["engines"].([]any)[0].(map[string]any)["family"] = "mlx-lm" },
		"invalid_ctx":         func(p map[string]any) { p["groups"].([]any)[0].(map[string]any)["context_sizes"] = []any{32768} },
		"reasoning_on":        func(p map[string]any) { p["reasoning_mode"] = "on" },
		"smoke_context_speed": func(p map[string]any) { p["smoke"] = map[string]any{"suite": "zh-context-speed", "min_pass_rate": 0.5} },
		"disallowed_flag": func(p map[string]any) {
			p["groups"].([]any)[0].(map[string]any)["variants"] = []any{map[string]any{"label": "bad", "args": []any{"-c", "65536"}}}
		},
		"dup_alias_flag": func(p map[string]any) {
			p["groups"].([]any)[0].(map[string]any)["variants"] = []any{map[string]any{"label": "bad", "args": []any{"-b", "512", "--batch-size", "1024"}}}
		},
	}
	for name, mutate := range rejectCases {
		bad := sampleContextSpeedPlan(nil)
		mutate(bad)
		var ce *evidence.ContractError
		if _, err := CheckPlan(bad); !errors.As(err, &ce) {
			t.Fatalf("%s: expected ContractError, got %v", name, err)
		}
	}
}

func TestContextSpeedMetricsReportAndStartupAggregation(t *testing.T) {
	proj := map[string]any{
		"metadata":    map[string]any{"selected_context_tokens": 65536, "model": map[string]any{"display_name": "Qwen-4B"}},
		"measurement": map[string]any{"status": "complete", "valid_count": 5},
		"summary": map[string]any{"columns": map[string]any{
			"prompt_length": map[string]any{"value": 65000},
			"prefill":       map[string]any{"median": 1200.5, "min": 1150.0, "max": 1250.0},
			"decode":        map[string]any{"median": 42.25, "min": 40.0, "max": 44.0},
			"time":          map[string]any{"median": 54.1, "min": 52.0, "max": 56.0},
		}},
	}
	metrics, ok, reason := ExtractContextSpeedMetrics(nil, proj)
	if !ok || reason != "" || metrics["decode_tokens_per_second"] != 42.25 || metrics["prompt_tokens"] != int64(65000) {
		t.Fatalf("ExtractContextSpeedMetrics: ok=%v reason=%q metrics=%+v", ok, reason, metrics)
	}
	if _, ok, r := ExtractContextSpeedMetrics(nil, map[string]any{"measurement": map[string]any{"status": "incomplete", "reasons": []any{"timeout"}}}); ok || r != "timeout" {
		t.Fatalf("incomplete extract: ok=%v r=%q", ok, r)
	}
	repDir := filepath.Join(t.TempDir(), "rep")
	if err := WriteContextSpeedTrialReport(repDir, "t-cs", proj, float64(4*GiB)); err != nil {
		t.Fatal(err)
	}
	mdBytes, err := os.ReadFile(filepath.Join(repDir, "summary.md"))
	if err != nil || !strings.Contains(string(mdBytes), "42.25") || !strings.Contains(string(mdBytes), "4.00") {
		t.Fatalf("unexpected summary.md: err=%v body=%q", err, string(mdBytes))
	}

	// Batch startup_parameters aggregation across sub-runs.
	batchDir := filepath.Join(t.TempDir(), "agg-batch")
	writeJSONTestFile(t, filepath.Join(batchDir, "batch.json"), map[string]any{"schema_version": 3})
	writeObs := func(runName string, payload map[string]any) {
		dir := filepath.Join(batchDir, "runs", runName)
		_ = os.MkdirAll(dir, 0o755)
		line, _ := json.Marshal(map[string]any{"kind": "startup_parameters", "stage": "pre_idle", "payload": payload})
		_ = os.WriteFile(filepath.Join(dir, "observations.jsonl"), append(line, '\n'), 0o644)
	}
	writeObs("run-1", map[string]any{
		"family":     "llama-cpp",
		"parameters": map[string]any{"kv_cache_type_k": map[string]any{"requested": "q4_0", "observed": "q4_0", "status": "verified"}},
		"summary":    map[string]any{"verified_count": 1, "unverified_count": 0, "mismatch_count": 0},
	})
	writeObs("run-2", map[string]any{
		"family":  "llama-cpp",
		"summary": map[string]any{"verified_count": 0, "unverified_count": 1, "mismatch_count": 2},
	})
	ev := collectTrialTuningEvidence("llama-cpp", nil, batchDir, nil)
	if ev.StartupParamsStatus == nil || *ev.StartupParamsStatus != "mismatch" ||
		ev.StartupParamsMismatchCount == nil || *ev.StartupParamsMismatchCount != 2 ||
		ev.Lossy == nil || !*ev.Lossy || !slices.Equal(ev.LossyReasons, []string{"kv_cache_quantized:k=q4_0"}) {
		t.Fatalf("unexpected aggregated batch tuning evidence: %+v", ev)
	}
}
