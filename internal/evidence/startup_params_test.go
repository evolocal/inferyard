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
	mismatches, _ := badSum["mismatches"].([]string)
	if len(mismatches) != 1 || mismatches[0] != "kv_cache_type_k" {
		t.Fatalf("mismatches = %#v, want [kv_cache_type_k]", badSum["mismatches"])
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
				"body":      `{"version":"0.32.2","max_model_len":32768,"effective_tuning":{"kv_bits":4,"kv_group_size":null,"quantized_kv_start":null,"prefill_step_size":1024,"max_kv_size":null}}`,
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
