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
