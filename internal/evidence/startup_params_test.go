package evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyStartupParametersAndLogExcerpt(t *testing.T) {
	// 1. llama.cpp: verified, silent KV fallback mismatch, draft isolation, and truncated log excerpt.
	cfg := map[string]any{
		"engine": map[string]any{
			"family":       "llama-cpp",
			"startup_args": []any{"-m", "/models/qwen.gguf", "-ngl", "99", "-c", "16384", "-np", "1", "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "1024"},
		},
		"conditions": map[string]any{"context_size": int64(16384)},
	}
	caps := map[string]any{"endpoints": map[string]any{"/props": map[string]any{"available": true, "body": `{"total_slots":1,"default_generation_settings":{"n_ctx":16384}}`}}}
	goodLog := strings.Join([]string{
		"llm_load_tensors: offloaded 41/41 layers to GPU",
		"llama_context: n_ctx = 16384",
		"llama_context: n_batch = 1024",
		"llama_context: flash_attn = enabled",
		"llama_kv_cache_unified: KV self size = 512.00 MiB, K (q8_0): 256.00 MiB, V (q8_0): 256.00 MiB",
	}, "\n")
	res := VerifyStartupParameters(cfg, caps, goodLog)
	sum := mapAt(res, "summary")
	if res["definition"] != StartupParametersDefinition || sum["mismatch_count"] != 0 || sum["verified_count"] != 7 {
		t.Fatalf("good llama summary = %#v", sum)
	}
	badRes := VerifyStartupParameters(cfg, caps, strings.ReplaceAll(goodLog, "K (q8_0)", "K (f16)"))
	if ms, _ := mapAt(badRes, "summary")["mismatches"].([]any); len(ms) != 1 || ms[0] != "kv_cache_type_k" {
		t.Fatalf("KV fallback mismatches = %#v", mapAt(badRes, "summary"))
	}

	// Truncated >80KiB log keeps target head and ignores draft tail values while still parsing srv n_slots.
	draftCfg := map[string]any{
		"engine": map[string]any{
			"family":       "llama-cpp",
			"startup_args": []any{"-m", "/models/target.gguf", "-ngl", "99", "-c", "32768", "-np", "1", "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-md", "/models/draft.gguf", "--spec-type", "draft-mtp"},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	pad := "0.01.000.000 I print_info: tensor metadata padding line for verbose llama.cpp log\n"
	bigLog := "0.01 I load_tensors: offloaded 49/49 layers to GPU\n0.01 I llama_context: flash_attn = enabled\n0.01 I llama_kv_cache: size = 340.00 MiB, K (q8_0): 170.00 MiB, V (q8_0): 170.00 MiB\n" +
		strings.Repeat(pad, 900) +
		"0.02 I common_speculative_init_result: loading draft model '/models/draft.gguf'\n" +
		strings.Repeat(pad, 300) +
		"0.03 I load_tensors: offloaded 5/5 layers to GPU\n0.03 I llama_kv_cache: size = 64.00 MiB, K (f16): 32.00 MiB, V (f16): 32.00 MiB\n0.03 I srv load_model: initializing, n_slots = 1, n_ctx_slot = 32768\n"
	logPath := filepath.Join(t.TempDir(), "engine.log")
	_ = os.WriteFile(logPath, []byte(bigLog), 0o644)
	excerpt, ok := ReadStartupLogExcerpt(logPath)
	if !ok || strings.Contains(excerpt, "loading draft model") {
		t.Fatalf("ReadStartupLogExcerpt ok=%v len=%d", ok, len(excerpt))
	}
	truncRes := VerifyStartupParameters(draftCfg, nil, excerpt)
	if mapAt(truncRes, "summary")["mismatch_count"] != 0 || mapAt(mapAt(truncRes, "parameters"), "gpu_layers")["observed"] != "49/49" {
		t.Fatalf("truncated draft isolation = %#v", truncRes)
	}

	// 2. omlx & polystrata & mlx-lm smoke checks.
	omlxRes := VerifyStartupParameters(
		map[string]any{"engine": map[string]any{"family": "omlx", "startup_args": []any{"--max-model-len", "8192"}}, "conditions": map[string]any{"context_size": int64(8192)}},
		map[string]any{"endpoints": map[string]any{"/api/status": map[string]any{"available": true, "body": `{"status":"ok","version":"0.2.0"}`}}},
		"max_model_len=8192\n",
	)
	if mapAt(omlxRes, "summary")["mismatch_count"] != 0 {
		t.Fatalf("omlx summary = %#v", omlxRes["summary"])
	}
	mlxRes := VerifyStartupParameters(
		map[string]any{"engine": map[string]any{"family": "mlx-lm", "startup_args": []any{"--max-kv-size", "4096"}}, "conditions": map[string]any{"context_size": int64(8192)}},
		map[string]any{"endpoints": map[string]any{"/version": map[string]any{"available": true, "body": `{"version":"0.20.0","max_model_len":8192}`}}},
		"",
	)
	if mapAt(mlxRes, "summary")["mismatch_count"] != 0 {
		t.Fatalf("mlx-lm summary = %#v", mlxRes["summary"])
	}
}

func TestVerifyStartupParametersEngineTuningProvenance(t *testing.T) {
	// 1. CLI-flag engine (Splash) records tuning_source and tuning_answer_class from engine.tuning.
	splashCfg := map[string]any{
		"engine": map[string]any{
			"family":       "splash",
			"startup_args": []any{"serve", "--model", "local/qwen", "--max-context", "8192", "--kv-format", "bf16"},
			"tuning": map[string]any{
				"source":       "splash_auto",
				"answer_class": "PLACEMENT",
				"mode":         "quick",
				"gain_pct":     18.4,
			},
		},
		"conditions": map[string]any{"context_size": int64(8192)},
	}
	splashCaps := map[string]any{
		"endpoints": map[string]any{
			"/status": map[string]any{
				"available": true,
				"body":      `{"capabilities":{"max_context_tokens":8192},"identity":{"kv":{"format":"bf16"}}}`,
			},
		},
	}
	res := VerifyStartupParameters(splashCfg, splashCaps, "")
	if mapAt(res, "summary")["mismatch_count"] != 0 {
		t.Fatalf("splash summary = %#v", res["summary"])
	}
	params := mapAt(res, "parameters")
	if got := mapAt(params, "tuning_source")["requested"]; got != "splash_auto" {
		t.Fatalf("tuning_source requested = %#v, want splash_auto", got)
	}
	if got := mapAt(params, "tuning_answer_class")["requested"]; got != "placement" {
		t.Fatalf("tuning_answer_class requested = %#v, want placement", got)
	}

	// 2. Runtime config extraction (Strata inferyard_tuning) takes precedence over engine.tuning.
	strataCfgPath := filepath.Join(t.TempDir(), "strata-tuned.json")
	if err := os.WriteFile(strataCfgPath, []byte(`{
		"args": ["--max-context", "8192"],
		"inferyard_tuning": {"source": "strata_auto", "answer_class": "exact"}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	strataRes := VerifyStartupParameters(
		map[string]any{
			"engine": map[string]any{
				"family":                 "strata",
				"polystrata_config_path": strataCfgPath,
				"startup_args":           []any{"serve/server.py", "--engine", "strata", "--config", strataCfgPath},
				"tuning":                 map[string]any{"source": "manual", "answer_class": "quality"},
			},
			"conditions": map[string]any{"context_size": int64(8192)},
		},
		nil,
		"",
	)
	strataParams := mapAt(strataRes, "parameters")
	if got := mapAt(strataParams, "tuning_source")["requested"]; got != "strata_auto" {
		t.Fatalf("strata tuning_source = %#v, want strata_auto (runtime config precedence)", got)
	}
	if got := mapAt(strataParams, "tuning_answer_class")["requested"]; got != "exact" {
		t.Fatalf("strata tuning_answer_class = %#v, want exact (runtime config precedence)", got)
	}
}
