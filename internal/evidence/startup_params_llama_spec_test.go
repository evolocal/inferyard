package evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyStartupParametersLlamaSpeculativeVerifiedClampedAndMismatch(t *testing.T) {
	cfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/Qwen4-35B-A3B-Q4_K_M.gguf", "-ngl", "99", "-c", "32768", "-np", "1",
				"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0",
				"-md", "/models/mtp-Qwen4-35B-A3B-Q8_0.gguf", "--spec-draft-n-max", "2", "--spec-type", "draft-mtp",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	// Real llama.cpp b13171+ trace log with both target and draft contexts plus SPC_TRC speculative lines.
	verboseLog := strings.Join([]string{
		"0.04.532.806 I load_tensors: offloaded 42/42 layers to GPU",
		"0.04.535.169 I llama_context: n_ctx                 = 32768",
		"0.04.535.170 I llama_context: flash_attn            = enabled",
		"0.04.549.913 I llama_kv_cache: size = 340.00 MiB, K (q8_0): 170.00 MiB, V (q8_0): 170.00 MiB",
		"0.04.619.454 I common_speculative_init_result: loading draft model '/models/mtp-Qwen4-35B-A3B-Q8_0.gguf'",
		"0.04.750.170 I load_tensors: offloaded 0/42 layers to GPU",
		"0.04.750.989 I llama_context: n_ctx                 = 4096",
		"0.04.750.990 I llama_context: flash_attn            = disabled",
		"0.04.753.860 I llama_kv_cache: size = 64.00 MiB, K (f16): 32.00 MiB, V (f16): 32.00 MiB",
		"0.04.757.530 I srv    load_model: initializing, n_slots = 1, n_ctx_slot = 32768, kv_unified = 'false'",
		"0.04.760.001 T spec common_specu: adding speculative implementation 'draft-mtp'",
		"0.04.760.002 T spec common_specu: - n_max=2, n_min=0, p_min=0.75, n_embd=4096, backend_sampling=0",
	}, "\n")

	res := VerifyStartupParameters(cfg, nil, verboseLog)
	sum, _ := asMap(res["summary"])
	if got, _ := asInt64(sum["mismatch_count"]); got != 0 {
		t.Fatalf("mismatch_count = %d, want 0 (%#v)", got, res["parameters"])
	}
	params, _ := asMap(res["parameters"])
	for key, want := range map[string]string{
		"context_size":    "32768",
		"gpu_layers":      "42/42",
		"flash_attention": "on",
		"kv_cache_type_k": "q8_0",
		"kv_cache_type_v": "q8_0",
		"parallel":        "1",
		"draft_model":     "mtp-Qwen4-35B-A3B-Q8_0.gguf",
		"spec_type":       "draft-mtp",
		"draft_max":       "2",
	} {
		entry, _ := asMap(params[key])
		if entry["status"] != "verified" || entry["observed"] != want {
			t.Fatalf("param %s = %#v, want status=verified observed=%q", key, entry, want)
		}
	}

	// Mismatch on both spec_type and draft_max.
	mismatchLog := strings.Replace(verboseLog, "adding speculative implementation 'draft-mtp'", "adding speculative implementation 'draft-simple'", 1)
	mismatchLog = strings.Replace(mismatchLog, "- n_max=2, n_min=0, p_min=0.75", "- n_max=4, n_min=0, p_min=0.75", 1)
	mmRes := VerifyStartupParameters(cfg, nil, mismatchLog)
	mmParams, _ := asMap(mmRes["parameters"])
	if e, _ := asMap(mmParams["spec_type"]); e["status"] != "mismatch" || e["observed"] != "draft-simple" {
		t.Fatalf("spec_type mismatch = %#v, want mismatch draft-simple", e)
	}
	if e, _ := asMap(mmParams["draft_max"]); e["status"] != "mismatch" || e["observed"] != "4" {
		t.Fatalf("draft_max mismatch = %#v, want mismatch 4", e)
	}

	// DFlash block-size clamping must override initial n_max and report mismatch.
	dflashCfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/target.gguf", "-c", "16384",
				"-md", "/models/dflash.gguf", "--spec-type", "draft-dflash", "--spec-draft-n-max", "16",
			},
		},
		"conditions": map[string]any{"context_size": int64(16384)},
	}
	clampedLog := strings.Join([]string{
		"I llama_context: n_ctx = 16384",
		"I common_speculative_init_result: loading draft model '/models/dflash.gguf'",
		"I common_speculative_impl_draft_dflash: adding speculative implementation 'draft-dflash'",
		"I common_speculative_impl_draft_dflash: - n_max=16, n_min=0, p_min=0.75",
		"W common_speculative_impl_draft_dflash: requested draft size (n_max=16, n_min=0) exceeds the trained block size 8 -- clamping to 7",
	}, "\n")
	clampRes := VerifyStartupParameters(dflashCfg, nil, clampedLog)
	clampParams, _ := asMap(clampRes["parameters"])
	if e, _ := asMap(clampParams["spec_type"]); e["status"] != "verified" || e["observed"] != "draft-dflash" {
		t.Fatalf("dflash spec_type = %#v, want verified draft-dflash", e)
	}
	if e, _ := asMap(clampParams["draft_max"]); e["status"] != "mismatch" || e["observed"] != "7" {
		t.Fatalf("clamped draft_max = %#v, want mismatch 7", e)
	}

	// Failed speculative init must keep spec_type and draft_max unverified (never false verified).
	failedLog := verboseLog + "\n0.04.760.100 E srv load_model: failed to initialize speculative decoding context: incompatible vocab\n"
	failRes := VerifyStartupParameters(cfg, nil, failedLog)
	failParams, _ := asMap(failRes["parameters"])
	for _, key := range []string{"spec_type", "draft_max"} {
		if e, _ := asMap(failParams[key]); e["status"] != "unverified" || e["observed"] != nil {
			t.Fatalf("failed spec init %s = %#v, want unverified nil", key, e)
		}
	}

	// Multi-impl (draft-mtp + ngram-mod): ngram-mod n_max must not overwrite draft_max.
	multiCfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/target.gguf", "-c", "16384",
				"-md", "/models/mtp.gguf", "--spec-type", "draft-mtp,ngram-mod", "--spec-draft-n-max", "2",
			},
		},
		"conditions": map[string]any{"context_size": int64(16384)},
	}
	multiLog := strings.Join([]string{
		"I llama_context: n_ctx = 16384",
		"I common_speculative_init_result: loading draft model '/models/mtp.gguf'",
		"T spec common_specu: adding speculative implementation 'draft-mtp'",
		"T spec common_specu: - n_max=2, n_min=0, p_min=0.75, n_embd=4096, backend_sampling=0",
		"T spec common_specu: adding speculative implementation 'ngram-mod'",
		"T spec common_specu: - n_match=12, n_max=64, n_min=4",
	}, "\n")
	multiRes := VerifyStartupParameters(multiCfg, nil, multiLog)
	multiParams, _ := asMap(multiRes["parameters"])
	if e, _ := asMap(multiParams["spec_type"]); e["status"] != "verified" || e["observed"] != "draft-mtp,ngram-mod" {
		t.Fatalf("multi spec_type = %#v, want verified draft-mtp,ngram-mod", e)
	}
	if e, _ := asMap(multiParams["draft_max"]); e["status"] != "verified" || e["observed"] != "2" {
		t.Fatalf("multi draft_max = %#v, want verified 2", e)
	}
}

func TestVerifyStartupParametersLlamaTruncatedTailAndBuiltinMTP(t *testing.T) {
	cfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/target.gguf", "-ngl", "99", "-c", "32768", "-np", "1",
				"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0",
				"-md", "/models/draft.gguf", "--spec-type", "draft-mtp", "--spec-draft-n-max", "2",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	padLine := "0.01.000.000 I print_info: tensor metadata padding line for verbose llama.cpp log\n"
	head := strings.Join([]string{
		"0.01.000.001 I load_tensors: offloaded 49/49 layers to GPU",
		"0.01.000.002 I llama_context: flash_attn = enabled",
		"0.01.000.003 I llama_kv_cache: size = 340.00 MiB, K (q8_0): 170.00 MiB, V (q8_0): 170.00 MiB",
	}, "\n") + "\n" + strings.Repeat(padLine, 900)
	middle := "0.02.000.001 I common_speculative_init_result: loading draft model '/models/draft.gguf'\n" +
		strings.Repeat(padLine, 300)
	tail := strings.Join([]string{
		"0.03.000.001 I load_tensors: offloaded 5/5 layers to GPU",
		"0.03.000.002 I llama_kv_cache: size = 64.00 MiB, K (f16): 32.00 MiB, V (f16): 32.00 MiB",
		"0.03.000.003 I srv    load_model: initializing, n_slots = 1, n_ctx_slot = 32768",
		"0.03.000.004 T spec common_specu: adding speculative implementation 'draft-mtp'",
		"0.03.000.005 T spec common_specu: - n_max=2, n_min=0, p_min=0.75, n_embd=4096, backend_sampling=0",
	}, "\n") + "\n"

	logPath := filepath.Join(t.TempDir(), "engine.log")
	if err := os.WriteFile(logPath, []byte(head+middle+tail), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	excerpt, ok := ReadStartupLogExcerpt(logPath)
	if !ok {
		t.Fatalf("ReadStartupLogExcerpt returned ok=false")
	}
	res := VerifyStartupParameters(cfg, nil, excerpt)
	params, _ := asMap(res["parameters"])
	for key, want := range map[string]string{
		"gpu_layers":      "49/49",
		"kv_cache_type_k": "q8_0",
		"kv_cache_type_v": "q8_0",
		"spec_type":       "draft-mtp",
		"draft_max":       "2",
	} {
		if e, _ := asMap(params[key]); e["status"] != "verified" || e["observed"] != want {
			t.Fatalf("truncated %s = %#v, want verified %q", key, e, want)
		}
	}
	if e, _ := asMap(params["draft_model"]); e["status"] != "unverified" {
		t.Fatalf("omitted-middle draft_model = %#v, want unverified", e)
	}

	// Built-in MTP verifies spec_type=draft-mtp at default verbosity unless creation failed.
	mtpCfg := map[string]any{
		"engine": map[string]any{
			"family":       "llama-cpp",
			"startup_args": []any{"-m", "/models/qwen4.gguf", "-c", "32768", "--spec-type", "draft-mtp"},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	mtpLog := "I common_speculative_init_result: creating MTP draft context against the target model '/models/qwen4.gguf'\n"
	okRes := VerifyStartupParameters(mtpCfg, nil, mtpLog)
	okParams, _ := asMap(okRes["parameters"])
	if e, _ := asMap(okParams["spec_type"]); e["status"] != "verified" || e["observed"] != "draft-mtp" {
		t.Fatalf("builtin MTP spec_type = %#v, want verified draft-mtp", e)
	}
	failRes := VerifyStartupParameters(mtpCfg, nil, mtpLog+"E common_speculative_init_result: failed to create MTP context\n")
	failParams, _ := asMap(failRes["parameters"])
	if e, _ := asMap(failParams["spec_type"]); e["status"] != "unverified" || e["observed"] != nil {
		t.Fatalf("failed builtin MTP spec_type = %#v, want unverified nil", e)
	}
}
