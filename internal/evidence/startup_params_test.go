package evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyStartupParametersLlamaCppVerifiedAndMismatch(t *testing.T) {
	cfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/qwen.gguf", "-ngl", "99", "-c", "16384",
				"-np", "1", "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "1024",
			},
		},
		"conditions": map[string]any{"context_size": int64(16384)},
	}
	caps := map[string]any{
		"endpoints": map[string]any{
			"/props": map[string]any{
				"available": true,
				"body":      `{"total_slots":1,"default_generation_settings":{"n_ctx":16384}}`,
			},
		},
	}
	goodLog := strings.Join([]string{
		"llm_load_tensors: offloaded 41/41 layers to GPU",
		"llama_context: n_ctx = 16384",
		"llama_context: n_batch = 1024",
		"llama_context: flash_attn = enabled",
		"llama_kv_cache_unified: KV self size = 512.00 MiB, K (q8_0): 256.00 MiB, V (q8_0): 256.00 MiB",
	}, "\n")

	res := VerifyStartupParameters(cfg, caps, goodLog)
	if res["definition"] != StartupParametersDefinition || res["has_startup_log"] != true {
		t.Fatalf("unexpected header: %#v", res)
	}
	sum, _ := asMap(res["summary"])
	if got, _ := asInt64(sum["mismatch_count"]); got != 0 {
		t.Fatalf("mismatch_count = %d, want 0 (%#v)", got, res)
	}
	if got, _ := asInt64(sum["verified_count"]); got != 7 {
		t.Fatalf("verified_count = %d, want 7 (%#v)", got, res["parameters"])
	}

	// Simulate silent fallback where engine loaded f16 KV despite -ctk q8_0.
	badLog := strings.ReplaceAll(goodLog, "K (q8_0)", "K (f16)")
	badRes := VerifyStartupParameters(cfg, caps, badLog)
	badSum, _ := asMap(badRes["summary"])
	if got, _ := asInt64(badSum["mismatch_count"]); got != 1 {
		t.Fatalf("bad mismatch_count = %d, want 1 (%#v)", got, badRes)
	}
	mismatches, _ := badSum["mismatches"].([]any)
	if len(mismatches) != 1 || mismatches[0] != "kv_cache_type_k" {
		t.Fatalf("mismatches = %#v, want [kv_cache_type_k]", badSum["mismatches"])
	}

	// Simulate partial GPU layers request (10) where engine offloaded all 41/41 layers.
	nglCfg := map[string]any{
		"engine": map[string]any{
			"family":       "llama-cpp",
			"startup_args": []any{"-m", "/models/qwen.gguf", "-ngl", "10", "-c", "16384"},
		},
		"conditions": map[string]any{"context_size": int64(16384)},
	}
	nglRes := VerifyStartupParameters(nglCfg, caps, goodLog)
	nglParams, _ := asMap(nglRes["parameters"])
	if gl, _ := asMap(nglParams["gpu_layers"]); gl["status"] != "mismatch" {
		t.Fatalf("partial -ngl 10 vs 41/41 = %#v, want status=mismatch", gl)
	}
}

func TestVerifyStartupParametersLlamaB13171RealLogAndDraft(t *testing.T) {
	cfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/Qwen4-35B-A3B-UD-IQ4_XS.gguf", "-ngl", "99", "-c", "32768",
				"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0",
				"-md", "/models/mtp-Qwen4-35B-A3B-Q8_0.gguf", "--spec-draft-n-max", "4", "--spec-type", "draft-mtp",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	b13171Log := strings.Join([]string{
		"0.00.929.329 I load_tensors: offloaded 42/42 layers to GPU",
		"0.00.931.367 I llama_context: flash_attn            = enabled",
		"0.00.947.311 I llama_kv_cache: size =  340.00 MiB ( 32768 cells,  10 layers,  4/1 seqs), K (q8_0):  170.00 MiB, V (q8_0):  170.00 MiB",
		"0.00.964.756 W resolve_fused_ops: Flash Attention over K/V rows not supported, set to disabled",
		"0.01.044.217 I srv    load_model: initializing, n_slots = 4, n_ctx_slot = 32768, kv_unified = 'true'",
		"0.03.805.711 I common_speculative_init_result: loading draft model '/models/mtp-Qwen4-35B-A3B-Q8_0.gguf'",
	}, "\n")

	res := VerifyStartupParameters(cfg, nil, b13171Log)
	sum, _ := asMap(res["summary"])
	if got, _ := asInt64(sum["mismatch_count"]); got != 0 {
		t.Fatalf("b13171 mismatch_count = %d, want 0 (%#v)", got, res["parameters"])
	}
	params, _ := asMap(res["parameters"])
	for _, key := range []string{"context_size", "gpu_layers", "flash_attention", "kv_cache_type_k", "kv_cache_type_v", "draft_model"} {
		entry, _ := asMap(params[key])
		if entry["status"] != "verified" {
			t.Fatalf("b13171 param %s = %#v, want status=verified", key, entry)
		}
	}
	dm, _ := asMap(params["draft_model"])
	if dm["observed"] != "mtp-Qwen4-35B-A3B-Q8_0.gguf" {
		t.Fatalf("draft_model observed = %#v, want basename only", dm["observed"])
	}
}

func TestVerifyStartupParametersLlamaDraftDoesNotOverwriteTarget(t *testing.T) {
	cfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/Qwen4-35B-A3B-Uncensored-AD-Q4_K_M.gguf",
				"-ngl", "99", "-c", "32768", "-np", "1",
				"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "2048", "-ub", "512",
				"-md", "/models/mtp-Qwen4-35B-A3B-Q8_0.gguf", "--spec-draft-n-max", "2", "--spec-type", "draft-mtp",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	fullLog := strings.Join([]string{
		"0.04.532.806 I load_tensors: offloaded 42/42 layers to GPU",
		"0.04.535.169 I llama_context: n_ctx                 = 32768",
		"0.04.535.169 I llama_context: n_batch               = 2048",
		"0.04.535.169 I llama_context: n_ubatch              = 512",
		"0.04.535.170 I llama_context: flash_attn            = enabled",
		"0.04.549.913 I llama_kv_cache: size =  340.00 MiB ( 32768 cells,  10 layers,  1/1 seqs), K (q8_0):  170.00 MiB, V (q8_0):  170.00 MiB",
		"0.04.556.832 I llama_kv_cache: size =   85.00 MiB ( 32768 cells,  10 layers,  1/1 seqs), K (q8_0):   85.00 MiB, V (q8_0):    0.00 MiB",
		"0.04.619.454 I common_speculative_init_result: loading draft model '/models/mtp-Qwen4-35B-A3B-Q8_0.gguf'",
		"0.04.750.170 I load_tensors: offloaded 0/42 layers to GPU",
		"0.04.750.989 I llama_context: n_ctx                 = 4096",
		"0.04.750.990 I llama_context: n_batch               = 512",
		"0.04.750.990 I llama_context: n_ubatch              = 128",
		"0.04.750.990 I llama_context: flash_attn            = disabled",
		"0.04.753.860 I llama_kv_cache: size =   64.00 MiB ( 4096 cells,   1 layers,  1/1 seqs), K (f16):   32.00 MiB, V (f16):   32.00 MiB",
		"0.04.757.530 I srv    load_model: initializing, n_slots = 1, n_ctx_slot = 32768, kv_unified = 'false'",
	}, "\n")

	res := VerifyStartupParameters(cfg, nil, fullLog)
	sum, _ := asMap(res["summary"])
	if got, _ := asInt64(sum["mismatch_count"]); got != 0 {
		t.Fatalf("mismatch_count = %d, want 0 (%#v)", got, res["parameters"])
	}
	params, _ := asMap(res["parameters"])
	wantObserved := map[string]string{
		"context_size":    "32768",
		"gpu_layers":      "42/42",
		"flash_attention": "on",
		"kv_cache_type_k": "q8_0",
		"kv_cache_type_v": "q8_0",
		"batch_size":      "2048",
		"ubatch_size":     "512",
		"parallel":        "1",
		"draft_model":     "mtp-Qwen4-35B-A3B-Q8_0.gguf",
	}
	for key, want := range wantObserved {
		entry, _ := asMap(params[key])
		if entry["status"] != "verified" || entry["observed"] != want {
			t.Fatalf("param %s = %#v, want status=verified observed=%q", key, entry, want)
		}
	}

	// Without target-level KV logs (e.g., default verbosity), draft model's f16 KV and smaller n_ctx
	// must not leak into target verification, while post-draft srv n_slots / n_ctx_slot still parse.
	quietTargetLog := strings.Join([]string{
		"0.04.619.454 I common_speculative_init_result: loading draft model '/models/mtp-Qwen4-35B-A3B-Q8_0.gguf'",
		"0.04.750.989 I llama_context: n_ctx = 4096",
		"0.04.753.860 I llama_kv_cache: size = 64.00 MiB, K (f16): 32.00 MiB, V (f16): 32.00 MiB",
		"0.04.757.530 I srv    load_model: initializing, n_slots = 1, n_ctx_slot = 32768, kv_unified = 'false'",
	}, "\n")
	quietRes := VerifyStartupParameters(cfg, nil, quietTargetLog)
	quietParams, _ := asMap(quietRes["parameters"])
	for _, key := range []string{"kv_cache_type_k", "kv_cache_type_v"} {
		if entry, _ := asMap(quietParams[key]); entry["status"] != "unverified" || entry["observed"] != nil {
			t.Fatalf("quiet target %s = %#v, want unverified with nil observed", key, entry)
		}
	}
	if entry, _ := asMap(quietParams["context_size"]); entry["status"] != "verified" || entry["observed"] != "32768" {
		t.Fatalf("quiet target context_size = %#v, want verified 32768", entry)
	}
	if entry, _ := asMap(quietParams["parallel"]); entry["status"] != "verified" || entry["observed"] != "1" {
		t.Fatalf("quiet target parallel = %#v, want verified 1", entry)
	}

	// Genuine target-side fallback to f16 before draft loading must still report mismatch.
	fallbackLog := strings.Replace(fullLog, "K (q8_0):  170.00 MiB", "K (f16):  340.00 MiB", 1)
	fallbackLog = strings.Replace(fallbackLog, "K (q8_0):   85.00 MiB", "K (f16):  170.00 MiB", 1)
	fbRes := VerifyStartupParameters(cfg, nil, fallbackLog)
	fbParams, _ := asMap(fbRes["parameters"])
	if entry, _ := asMap(fbParams["kv_cache_type_k"]); entry["status"] != "mismatch" || entry["observed"] != "f16" {
		t.Fatalf("target fallback kv_cache_type_k = %#v, want mismatch f16", entry)
	}
}

func TestVerifyStartupParametersLlamaTruncatedExcerptAndBuiltinMTP(t *testing.T) {
	cfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/target.gguf", "-ngl", "99", "-c", "32768", "-np", "1",
				"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0",
				"-md", "/models/draft.gguf", "--spec-type", "draft-mtp",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}

	// Build a >80 KiB log where target offload sits in head, "loading draft model" lands in the
	// omitted middle gap, and draft offload + f16 KV + server n_slots sit in the 16 KiB tail.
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
	}, "\n") + "\n"

	logPath := filepath.Join(t.TempDir(), "engine.log")
	if err := os.WriteFile(logPath, []byte(head+middle+tail), 0o644); err != nil {
		t.Fatalf("write truncated log: %v", err)
	}
	excerpt, ok := ReadStartupLogExcerpt(logPath)
	if !ok {
		t.Fatalf("ReadStartupLogExcerpt returned ok=false")
	}
	if strings.Contains(excerpt, "loading draft model") {
		t.Fatalf("test fixture bug: draft marker should fall in the omitted middle gap")
	}

	res := VerifyStartupParameters(cfg, nil, excerpt)
	sum, _ := asMap(res["summary"])
	if got, _ := asInt64(sum["mismatch_count"]); got != 0 {
		t.Fatalf("truncated excerpt mismatch_count = %d, want 0 (%#v)", got, res["parameters"])
	}
	params, _ := asMap(res["parameters"])
	for key, want := range map[string]string{
		"gpu_layers":      "49/49",
		"flash_attention": "on",
		"kv_cache_type_k": "q8_0",
		"kv_cache_type_v": "q8_0",
		"context_size":    "32768",
		"parallel":        "1",
	} {
		if entry, _ := asMap(params[key]); entry["status"] != "verified" || entry["observed"] != want {
			t.Fatalf("truncated excerpt %s = %#v, want verified %q", key, entry, want)
		}
	}

	// If target KV also fell into the dropped gap, missing target observations stay unverified
	// rather than reading draft f16 from the ambiguous tail.
	noHeadKVPath := filepath.Join(t.TempDir(), "engine-no-head-kv.log")
	headNoKV := "0.01.000.001 I load_tensors: offloaded 49/49 layers to GPU\n" + strings.Repeat(padLine, 900)
	if err := os.WriteFile(noHeadKVPath, []byte(headNoKV+middle+tail), 0o644); err != nil {
		t.Fatalf("write no-head-kv log: %v", err)
	}
	noHeadKVExcerpt, ok := ReadStartupLogExcerpt(noHeadKVPath)
	if !ok {
		t.Fatalf("ReadStartupLogExcerpt returned ok=false")
	}
	noHeadRes := VerifyStartupParameters(cfg, nil, noHeadKVExcerpt)
	noHeadParams, _ := asMap(noHeadRes["parameters"])
	for _, key := range []string{"kv_cache_type_k", "kv_cache_type_v"} {
		if entry, _ := asMap(noHeadParams[key]); entry["status"] != "unverified" || entry["observed"] != nil {
			t.Fatalf("truncated missing target %s = %#v, want unverified nil", key, entry)
		}
	}
	if entry, _ := asMap(noHeadParams["gpu_layers"]); entry["status"] != "verified" || entry["observed"] != "49/49" {
		t.Fatalf("truncated head gpu_layers = %#v, want verified 49/49", entry)
	}

	// Built-in MTP (no -md flag) emits "creating MTP draft context" before draft context setup.
	builtinCfg := map[string]any{
		"engine": map[string]any{
			"family": "llama-cpp",
			"startup_args": []any{
				"-m", "/models/target-with-mtp.gguf", "-ngl", "99", "-c", "32768",
				"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "--spec-type", "draft-mtp",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	builtinLog := strings.Join([]string{
		"0.01.000.001 I load_tensors: offloaded 42/42 layers to GPU",
		"0.01.000.002 I llama_kv_cache: size = 340.00 MiB, K (q8_0): 170.00 MiB, V (q8_0): 170.00 MiB",
		"0.02.000.001 I common_speculative_init_result: creating MTP draft context against the target model",
		"0.02.000.002 I llama_kv_cache: size = 64.00 MiB, K (f16): 32.00 MiB, V (f16): 32.00 MiB",
		"0.03.000.001 I srv    load_model: initializing, n_slots = 1, n_ctx_slot = 32768",
	}, "\n")
	builtinRes := VerifyStartupParameters(builtinCfg, nil, builtinLog)
	builtinParams, _ := asMap(builtinRes["parameters"])
	for _, key := range []string{"kv_cache_type_k", "kv_cache_type_v"} {
		if entry, _ := asMap(builtinParams[key]); entry["status"] != "verified" || entry["observed"] != "q8_0" {
			t.Fatalf("builtin MTP %s = %#v, want verified q8_0", key, entry)
		}
	}
}

func TestVerifyStartupParametersMLXVersionAndLog(t *testing.T) {
	cfg := map[string]any{
		"engine": map[string]any{
			"family": "mlx-lm",
			"startup_args": []any{
				"/tmp/mlx_server.py", "--model", "/models/qwen4", "--max-model-len", "32768",
				"--kv-bits", "4", "--prefill-step-size", "1024",
			},
		},
		"conditions": map[string]any{"context_size": int64(32768)},
	}
	caps := map[string]any{
		"endpoints": map[string]any{
			"/version": map[string]any{
				"available": true,
				"body":      `{"version":"0.32.2","max_model_len":32768,"verified_tuning":{"kv_bits":4,"prefill_step_size":1024}}`,
			},
		},
	}
	res := VerifyStartupParameters(cfg, caps, "")
	sum, _ := asMap(res["summary"])
	if got, _ := asInt64(sum["verified_count"]); got != 3 {
		t.Fatalf("mlx verified_count = %d, want 3 (%#v)", got, res["parameters"])
	}
	if got, _ := asInt64(sum["mismatch_count"]); got != 0 {
		t.Fatalf("mlx mismatch_count = %d, want 0", got)
	}
	params, _ := asMap(res["parameters"])
	kvBits, _ := asMap(params["kv_bits"])
	if kvBits["source"] != "http_version" || kvBits["status"] != "verified" {
		t.Fatalf("kv_bits entry = %#v", kvBits)
	}

	// When backend cannot confirm tuning params (empty verified_tuning), keep them unverified.
	unverifiedCaps := map[string]any{
		"endpoints": map[string]any{
			"/version": map[string]any{
				"available": true,
				"body":      `{"version":"0.32.2","max_model_len":32768,"verified_tuning":{}}`,
			},
		},
	}
	unvRes := VerifyStartupParameters(cfg, unverifiedCaps, "")
	unvParams, _ := asMap(unvRes["parameters"])
	if e, _ := asMap(unvParams["kv_bits"]); e["status"] != "unverified" || e["observed"] != nil {
		t.Fatalf("unverified kv_bits = %#v, want status=unverified observed=nil", e)
	}
	if e, _ := asMap(unvParams["context_size"]); e["status"] != "verified" {
		t.Fatalf("context_size = %#v, want status=verified", e)
	}
}

func TestReadStartupLogExcerptBoundsLargeFiles(t *testing.T) {
	dir := t.TempDir()
	if _, ok := ReadStartupLogExcerpt(filepath.Join(dir, "missing.log")); ok {
		t.Fatalf("missing log returned ok=true")
	}
	p := filepath.Join(dir, "engine.log")
	head := "HEAD_MARKER\n" + strings.Repeat("a", startupLogHeadBytes+4096)
	tail := strings.Repeat("b", startupLogTailBytes-20) + "\nTAIL_MARKER"
	if err := os.WriteFile(p, []byte(head+tail), 0o644); err != nil {
		t.Fatalf("write log: %v", err)
	}
	got, ok := ReadStartupLogExcerpt(p)
	if !ok {
		t.Fatalf("ReadStartupLogExcerpt returned ok=false")
	}
	if !strings.HasPrefix(got, "HEAD_MARKER") || !strings.HasSuffix(got, "TAIL_MARKER") {
		t.Fatalf("bounded excerpt missing head or tail markers (len=%d)", len(got))
	}
	if len(got) > startupLogHeadBytes+startupLogTailBytes+16 {
		t.Fatalf("bounded excerpt too large: %d", len(got))
	}
}
