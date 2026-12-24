package matrix

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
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

func writeMinimalContextSpeedGGUF(t *testing.T, p, name string, ctxLen uint32) string {
	t.Helper()
	var buf []byte
	putStr := func(s string) {
		buf = binary.LittleEndian.AppendUint64(buf, uint64(len(s)))
		buf = append(buf, s...)
	}
	buf = append(buf, "GGUF"...)
	buf = binary.LittleEndian.AppendUint32(buf, 3)
	buf = binary.LittleEndian.AppendUint64(buf, 12)
	buf = binary.LittleEndian.AppendUint64(buf, 6)
	for _, kv := range []struct {
		k, s string
		u32  uint32
		isU  bool
	}{
		{k: "general.name", s: name},
		{k: "general.architecture", s: "llama"},
		{k: "general.file_type", u32: 15, isU: true},
		{k: "llama.context_length", u32: ctxLen, isU: true},
		{k: "llama.block_count", u32: 8, isU: true},
		{k: "tokenizer.chat_template", s: "{{ messages }}"},
	} {
		putStr(kv.k)
		if kv.isU {
			buf = binary.LittleEndian.AppendUint32(buf, 4)
			buf = binary.LittleEndian.AppendUint32(buf, kv.u32)
		} else {
			buf = binary.LittleEndian.AppendUint32(buf, 8)
			putStr(kv.s)
		}
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestContextSpeedSplashPlanValidationAndCandidateDispatch(t *testing.T) {
	// 1. CheckPlan accepts Splash with valid tuning flags and rejects fixed-invariant overrides.
	splashPlan := sampleContextSpeedPlan(nil)
	grp := splashPlan["groups"].([]any)[0].(map[string]any)
	grp["engines"] = []any{map[string]any{"name": "Splash", "path": "/e/splash", "family": "splash"}}
	grp["context_sizes"] = []any{65536, 131072, 262144}
	grp["variants"] = []any{
		map[string]any{"label": "default", "args": []any{}},
		map[string]any{"label": "bf16-no-ane", "args": []any{"--kv-format", "bf16", "--disable-ane"}},
	}
	if _, err := CheckPlan(splashPlan); err != nil {
		t.Fatalf("valid splash context-speed plan rejected: %v", err)
	}
	for _, badArgs := range [][]any{
		{"--max-context", "131072"},
		{"--max-cache-disk", "1G"},
		{"--persistent-cache"},
		{"--model-dir", "/other.gguf"},
		{"--reasoning-effort", "high"},
	} {
		bad := sampleContextSpeedPlan(nil)
		bg := bad["groups"].([]any)[0].(map[string]any)
		bg["engines"] = []any{map[string]any{"name": "Splash", "path": "/e/splash", "family": "splash"}}
		bg["variants"] = []any{map[string]any{"label": "bad", "args": badArgs}}
		var ce *evidence.ContractError
		if _, err := CheckPlan(bad); !errors.As(err, &ce) {
			t.Fatalf("splash bad args %v: expected ContractError, got %v", badArgs, err)
		}
	}

	// 2. Unsupported engine family fails fast before creating candidates.
	tmp := t.TempDir()
	if _, _, err := prepareContextSpeedCandidateAndPlan(context.Background(), filepath.Join(tmp, "u"), filepath.Join(tmp, "rb"), 48857, 65536, "mlx-lm", map[string]any{}, nil, nil); err == nil || !strings.Contains(err.Error(), "context_speed_engine_unsupported") {
		t.Fatalf("unsupported family err = %v", err)
	}

	// 3. llama-cpp keeps prism_llama_server_v1 without serve subcommand.
	gguf := writeMinimalContextSpeedGGUF(t, filepath.Join(tmp, "models", "Muse-Glimmer.gguf"), "Muse-Glimmer", 131072)
	fakeLlama := filepath.Join(tmp, "engines", "llama-server")
	if err := os.MkdirAll(filepath.Dir(fakeLlama), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakeLlama, []byte("#!/bin/sh\necho 'version: b10743 (adfffbe41)'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	llamaOps := filepath.Join(tmp, "llama-ops")
	if err := os.MkdirAll(filepath.Join(llamaOps, "candidates"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, llamaPlan, err := prepareContextSpeedCandidateAndPlan(
		context.Background(), llamaOps, filepath.Join(tmp, "llama-res"), 48857, 65536, "llama-cpp",
		map[string]any{"engine_path": fakeLlama, "model_path": gguf, "model_name": "muse-glimmer"},
		nil,
		func(o *preparation.ContextSpeedCandidateOptions) {
			o.VersionProbe = func(context.Context, string, time.Duration) (string, string, error) {
				return "version: b10743 (adfffbe41)", "", nil
			}
			o.EnvSnapshot = func(context.Context) (map[string]any, error) { return map[string]any{"platform": "Darwin"}, nil }
		},
	)
	if err != nil {
		t.Fatalf("llama-cpp prepareContextSpeedCandidateAndPlan: %v", err)
	}
	llamaArgv := llamaPlan["argv"].([]string)
	if llamaPlan["adapter"] != preparation.PrismLlamaServerAdapter || llamaPlan["family"] != "llama-cpp" || (len(llamaArgv) > 1 && llamaArgv[1] == "serve") || !slices.Contains(llamaArgv, "--no-cache-prompt") {
		t.Fatalf("unexpected llama-cpp plan: adapter=%v family=%v argv=%v", llamaPlan["adapter"], llamaPlan["family"], llamaArgv)
	}

	// 4. splash uses local_openai_v1, serve subcommand, served-model alias, --max-cache-disk 0, and HF_HUB_OFFLINE=1.
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return
	}
	fakeSplash := filepath.Join(tmp, "engines", "splash")
	if err := os.WriteFile(fakeSplash, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	splashOps := filepath.Join(tmp, "splash-ops")
	if err := os.MkdirAll(filepath.Join(splashOps, "candidates"), 0o755); err != nil {
		t.Fatal(err)
	}
	splashCand, splashPlan, err := prepareContextSpeedCandidateAndPlan(
		context.Background(), splashOps, filepath.Join(tmp, "splash-res"), 48858, 65536, "splash",
		map[string]any{"engine_path": fakeSplash, "model_path": gguf, "model_name": "model-muse-glimmer-1.5-30b-ud-q4kxl"},
		[]string{"--kv-format", "bf16"},
		nil,
	)
	if err != nil {
		t.Fatalf("splash prepareContextSpeedCandidateAndPlan: %v", err)
	}
	splashArgv := splashPlan["argv"].([]string)
	splashEnv := splashPlan["environment"].(map[string]any)
	if splashPlan["adapter"] != preparation.LocalAdapter || splashPlan["family"] != "splash" {
		t.Fatalf("unexpected splash plan identity: adapter=%v family=%v", splashPlan["adapter"], splashPlan["family"])
	}
	if len(splashArgv) < 6 || splashArgv[1] != "serve" || !slices.Contains(splashArgv, "--model-dir") || !slices.Contains(splashArgv, "--served-model-name") || !slices.Contains(splashArgv, "--announce-served-name") || !slices.Contains(splashArgv, "--max-cache-disk") || !slices.Contains(splashArgv, "0") || !slices.Contains(splashArgv, "--kv-format") || !slices.Contains(splashArgv, "bf16") {
		t.Fatalf("unexpected splash argv: %v", splashArgv)
	}
	if !slices.Contains(mergeProcessEnv("splash", splashEnv), "HF_HUB_OFFLINE=1") {
		t.Fatalf("expected HF_HUB_OFFLINE=1 in merged splash process env, got %+v", mergeProcessEnv("splash", splashEnv))
	}
	if _, err := config.WriteContextSpeedPlan(config.ContextSpeedPlanOptions{
		ConfigPath: splashCand, OutDir: filepath.Join(tmp, "splash-plan-out"),
	}); err != nil {
		t.Fatalf("WriteContextSpeedPlan(splash candidate): %v", err)
	}
	if got := resolveContextSpeedEngineFamily(map[string]any{"engine_path": fakeSplash}); got != "splash" {
		t.Fatalf("resolveContextSpeedEngineFamily(fakeSplash) = %q, want splash", got)
	}
}
