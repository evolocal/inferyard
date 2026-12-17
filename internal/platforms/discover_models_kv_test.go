package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func writeTestGGUFWithArrays(t *testing.T, path string, kvs map[string]any, tensors uint64) {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, tensors)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	for k, v := range kvs {
		writeStr(k)
		switch val := v.(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			writeStr(val)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, val)
		case []uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, uint64(len(val)))
			for _, x := range val {
				_ = binary.Write(&buf, binary.LittleEndian, x)
			}
		default:
			t.Fatalf("unsupported type %T for %q", v, k)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInspectGGUFAndAssetScanKVArchExtraction(t *testing.T) {
	tmp := t.TempDir()
	modelsRoot := filepath.Join(tmp, "models")

	// 1. Standard GQA GGUF with asymmetric MLA-like key/value lengths (192 & 128 -> avg 160).
	mlaGGUF := filepath.Join(modelsRoot, "mla.gguf")
	writeTestGGUFWithArrays(t, mlaGGUF, map[string]any{
		"general.name":                      "DeepSeek-MLA",
		"general.architecture":              "deepseek2",
		"deepseek2.context_length":          uint32(65536),
		"deepseek2.block_count":             uint32(60),
		"deepseek2.attention.head_count":    uint32(128),
		"deepseek2.attention.head_count_kv": uint32(128),
		"deepseek2.attention.key_length":    uint32(192),
		"deepseek2.attention.value_length":  uint32(128),
		"tokenizer.chat_template":           "{{ messages }}",
	}, 120)

	// 2. GGUF fallback: no head_count_kv -> head_count; no key/value_length -> embedding_length / head_count.
	fallbackGGUF := filepath.Join(modelsRoot, "fallback.gguf")
	writeTestGGUFWithArrays(t, fallbackGGUF, map[string]any{
		"general.name":                  "Fallback-MHA",
		"general.architecture":          "llama",
		"llama.context_length":          uint32(8192),
		"llama.block_count":             uint32(32),
		"llama.embedding_length":        uint32(4096),
		"llama.attention.head_count":    uint32(32),
		"tokenizer.chat_template":       "{{ messages }}",
	}, 64)

	// 3. Hybrid per-layer array head_count_kv ([0,0,0,8] -> mean 2) and single-side key_length ([0,0,0,128] -> pos mean 128).
	hybridGGUF := filepath.Join(modelsRoot, "hybrid.gguf")
	writeTestGGUFWithArrays(t, hybridGGUF, map[string]any{
		"general.name":                   "Hybrid-SSM",
		"general.architecture":           "qwen35",
		"qwen35.context_length":          uint32(32768),
		"qwen35.block_count":             uint32(4),
		"qwen35.attention.head_count_kv": []uint32{0, 0, 0, 8},
		"qwen35.attention.key_length":    []uint32{0, 0, 0, 128},
		"tokenizer.chat_template":        "{{ messages }}",
	}, 24)

	// 4. Legacy GGUF without KV arch fields -> keys must be omitted (not 0).
	legacyGGUF := filepath.Join(modelsRoot, "legacy.gguf")
	writeTestGGUFWithArrays(t, legacyGGUF, map[string]any{
		"general.name":            "Legacy-NoKV",
		"general.architecture":    "llama",
		"tokenizer.chat_template": "{{ messages }}",
	}, 16)

	// 5. HF/MLX directory with explicit top-level KV fields.
	dirTop := filepath.Join(modelsRoot, "hf-top")
	writeTestJSON(t, filepath.Join(dirTop, "config.json"), map[string]any{
		"model_type":          "qwen3",
		"num_hidden_layers":   64,
		"num_attention_heads": 40,
		"num_key_value_heads": 8,
		"head_dim":            128,
		"quantization":        map[string]any{"bits": 4, "group_size": 64},
	})
	writeTestJSON(t, filepath.Join(dirTop, "tokenizer.json"), map[string]any{})
	_ = os.WriteFile(filepath.Join(dirTop, "chat_template.jinja"), []byte("{{ messages }}"), 0o600)
	_ = os.WriteFile(filepath.Join(dirTop, "model.safetensors"), []byte("W"), 0o600)

	// 6. VLM/HF directory with nested text_config + fallbacks (num_attention_heads and hidden_size/num_attention_heads).
	dirNested := filepath.Join(modelsRoot, "hf-nested")
	writeTestJSON(t, filepath.Join(dirNested, "config.json"), map[string]any{
		"model_type": "vlm_test",
		"text_config": map[string]any{
			"num_hidden_layers":   48,
			"num_attention_heads": 32,
			"hidden_size":         4096,
		},
	})
	writeTestJSON(t, filepath.Join(dirNested, "tokenizer.json"), map[string]any{})
	_ = os.WriteFile(filepath.Join(dirNested, "chat_template.jinja"), []byte("{{ messages }}"), 0o600)
	_ = os.WriteFile(filepath.Join(dirNested, "model.safetensors"), []byte("W"), 0o600)

	// 7. Directory without KV fields -> keys omitted (not 0).
	dirBare := filepath.Join(modelsRoot, "hf-bare")
	writeTestJSON(t, filepath.Join(dirBare, "config.json"), map[string]any{"model_type": "bare"})
	writeTestJSON(t, filepath.Join(dirBare, "tokenizer.json"), map[string]any{})
	_ = os.WriteFile(filepath.Join(dirBare, "chat_template.jinja"), []byte("{{ messages }}"), 0o600)
	_ = os.WriteFile(filepath.Join(dirBare, "model.safetensors"), []byte("W"), 0o600)

	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", res, err)
	}
	byPath := map[string]map[string]any{}
	for _, m := range asMapSlice(res.Details["models"]) {
		byPath[asString(m["path"])] = m
	}

	assertArch := func(p string, wantBC, wantKV, wantHD int64) {
		t.Helper()
		m := byPath[safeResolveText(p)]
		if m == nil {
			t.Fatalf("missing model entry for %s", p)
		}
		if m["block_count"] != wantBC || m["head_count_kv"] != wantKV || m["head_dim"] != wantHD {
			t.Fatalf("%s kv arch = (bc=%v, kv=%v, hd=%v), want (%d, %d, %d)",
				filepath.Base(p), m["block_count"], m["head_count_kv"], m["head_dim"], wantBC, wantKV, wantHD)
		}
	}
	assertOmitted := func(p string) {
		t.Helper()
		m := byPath[safeResolveText(p)]
		if m == nil {
			t.Fatalf("missing model entry for %s", p)
		}
		for _, k := range []string{"block_count", "head_count_kv", "head_dim"} {
			if _, exists := m[k]; exists {
				t.Fatalf("%s unexpectedly has %q=%v", filepath.Base(p), k, m[k])
			}
		}
	}

	assertArch(mlaGGUF, 60, 128, 160)
	assertArch(fallbackGGUF, 32, 32, 128)
	assertArch(hybridGGUF, 4, 2, 128)
	assertOmitted(legacyGGUF)
	assertArch(dirTop, 64, 8, 128)
	assertArch(dirNested, 48, 32, 128)
	assertOmitted(dirBare)
}

func TestParseGGUFKVArchEdgeCases(t *testing.T) {
	// Variable GQA slice: [8, 4, 8, 4] -> mean 6; value_length only -> 96.
	kv := parseGGUFKVArch(map[string]any{
		"llama.block_count":             int64(4),
		"llama.attention.head_count_kv": []any{int64(8), int64(4), int64(8), int64(4)},
		"llama.attention.value_length":  int64(96),
	}, "llama")
	if kv.blockCount != int64(4) || kv.headCountKV != int64(6) || kv.headDim != int64(96) {
		t.Fatalf("unexpected variable GQA kv = %+v", kv)
	}

	// All-zero head_count_kv slice falls back to head_count.
	kvZero := parseGGUFKVArch(map[string]any{
		"llama.block_count":             int64(4),
		"llama.attention.head_count_kv": []any{int64(0), int64(0)},
		"llama.attention.head_count":    int64(16),
	}, "llama")
	if kvZero.headCountKV != int64(16) || kvZero.headDim != nil {
		t.Fatalf("all-zero kv fallback = %+v, want headCountKV=16 headDim=nil", kvZero)
	}
}
