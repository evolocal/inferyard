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

	// 3. Hybrid per-layer array head_count_kv ([0,0,0,8] -> active mean 8, exact kv_elements_per_token=2048)
	// and single-side key_length ([0,0,0,128] -> pos mean 128).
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

	// 3b. Qwen3.5-0.8B hybrid GGUF: 24 layers, only 6 layers with 2 KV heads (rest 0), head_dim=256 -> kv_elements_per_token=6144.
	qwen35KV := make([]uint32, 24)
	for i := 3; i < 24; i += 4 {
		qwen35KV[i] = 2
	}
	qwen35GGUF := filepath.Join(modelsRoot, "qwen35-0.8b.gguf")
	writeTestGGUFWithArrays(t, qwen35GGUF, map[string]any{
		"general.name":                   "Qwen3.5-0.8B",
		"general.architecture":           "qwen35",
		"qwen35.context_length":          uint32(32768),
		"qwen35.block_count":             uint32(24),
		"qwen35.attention.head_count":    uint32(8),
		"qwen35.attention.head_count_kv": qwen35KV,
		"qwen35.attention.key_length":    uint32(256),
		"qwen35.attention.value_length":  uint32(256),
		"tokenizer.chat_template":        "{{ messages }}",
	}, 48)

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

	// 8. Qwen3.5-0.8B HF/MLX directory with text_config.layer_types (6 full_attention + 18 linear_attention).
	layerTypes := make([]string, 24)
	for i := range layerTypes {
		if (i+1)%4 == 0 {
			layerTypes[i] = "full_attention"
		} else {
			layerTypes[i] = "linear_attention"
		}
	}
	dirQwen35 := filepath.Join(modelsRoot, "qwen35-0.8b-hf")
	writeTestJSON(t, filepath.Join(dirQwen35, "config.json"), map[string]any{
		"model_type": "qwen3_5",
		"text_config": map[string]any{
			"num_hidden_layers":   24,
			"num_attention_heads": 8,
			"num_key_value_heads": 2,
			"head_dim":            256,
			"layer_types":         layerTypes,
		},
	})
	writeTestJSON(t, filepath.Join(dirQwen35, "tokenizer.json"), map[string]any{})
	_ = os.WriteFile(filepath.Join(dirQwen35, "chat_template.jinja"), []byte("{{ messages }}"), 0o600)
	_ = os.WriteFile(filepath.Join(dirQwen35, "model.safetensors"), []byte("W"), 0o600)

	res, err := ScanAssets(context.Background(), ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", res, err)
	}
	byPath := map[string]map[string]any{}
	for _, m := range asMapSlice(res.Details["models"]) {
		byPath[asString(m["path"])] = m
	}

	assertArch := func(p string, wantBC, wantKV, wantHD, wantElems int64) {
		t.Helper()
		m := byPath[safeResolveText(p)]
		if m == nil {
			t.Fatalf("missing model entry for %s", p)
		}
		if m["block_count"] != wantBC || m["head_count_kv"] != wantKV || m["head_dim"] != wantHD || m["kv_elements_per_token"] != wantElems {
			t.Fatalf("%s kv arch = (bc=%v, kv=%v, hd=%v, elems=%v), want (%d, %d, %d, %d)",
				filepath.Base(p), m["block_count"], m["head_count_kv"], m["head_dim"], m["kv_elements_per_token"], wantBC, wantKV, wantHD, wantElems)
		}
	}
	assertOmitted := func(p string) {
		t.Helper()
		m := byPath[safeResolveText(p)]
		if m == nil {
			t.Fatalf("missing model entry for %s", p)
		}
		for _, k := range []string{"block_count", "head_count_kv", "head_dim", "kv_elements_per_token"} {
			if _, exists := m[k]; exists {
				t.Fatalf("%s unexpectedly has %q=%v", filepath.Base(p), k, m[k])
			}
		}
	}

	assertArch(mlaGGUF, 60, 128, 160, 60*128*(192+128))
	assertArch(fallbackGGUF, 32, 32, 128, 32*32*2*128)
	assertArch(hybridGGUF, 4, 8, 128, 8*2*128)
	assertArch(qwen35GGUF, 24, 2, 256, 6*2*2*256)
	assertOmitted(legacyGGUF)
	assertArch(dirTop, 64, 8, 128, 64*8*2*128)
	assertArch(dirNested, 48, 32, 128, 48*32*2*128)
	assertArch(dirQwen35, 24, 2, 256, 6*2*2*256)
	assertOmitted(dirBare)
}

func TestParseGGUFKVArchEdgeCases(t *testing.T) {
	// Variable GQA slice: [8, 4, 8, 4] -> mean 6; value_length only -> 96; exact sum = 24 * 192 = 4608.
	kv := parseGGUFKVArch(map[string]any{
		"llama.block_count":             int64(4),
		"llama.attention.head_count_kv": []any{int64(8), int64(4), int64(8), int64(4)},
		"llama.attention.value_length":  int64(96),
	}, "llama")
	if kv.blockCount != int64(4) || kv.headCountKV != int64(6) || kv.headDim != int64(96) || kv.kvElementsPerToken != int64(4608) {
		t.Fatalf("unexpected variable GQA kv = %+v", kv)
	}

	// Per-layer heterogeneous key/value lengths sum exact per active layer without averaging loss.
	kvHet := parseGGUFKVArch(map[string]any{
		"hybrid.block_count":             int64(4),
		"hybrid.attention.head_count_kv": []any{int64(0), int64(2), int64(0), int64(4)},
		"hybrid.attention.key_length":    []any{int64(0), int64(128), int64(0), int64(256)},
		"hybrid.attention.value_length":  []any{int64(0), int64(128), int64(0), int64(128)},
	}, "hybrid")
	if kvHet.blockCount != int64(4) || kvHet.headCountKV != int64(3) || kvHet.kvElementsPerToken != int64(2*(128+128)+4*(256+128)) {
		t.Fatalf("heterogeneous per-layer kv = %+v", kvHet)
	}

	// All-zero head_count_kv slice falls back to head_count.
	kvZero := parseGGUFKVArch(map[string]any{
		"llama.block_count":             int64(4),
		"llama.attention.head_count_kv": []any{int64(0), int64(0)},
		"llama.attention.head_count":    int64(16),
	}, "llama")
	if kvZero.headCountKV != int64(16) || kvZero.headDim != nil || kvZero.kvElementsPerToken != nil {
		t.Fatalf("all-zero kv fallback = %+v, want headCountKV=16 headDim=nil kvElementsPerToken=nil", kvZero)
	}

	// HF config layer_types skips mamba/ssm/deltanet/conv/rwkv/recurrent and counts sliding/full attention.
	cfgHybrid := extractConfigKVArch(map[string]any{
		"num_hidden_layers":   9,
		"num_key_value_heads": 4,
		"head_dim":            128,
		"layer_types": []any{
			"full_attention", "linear_attention", "mamba", "sliding_attention",
			"deltanet", "delta_net", "ssm", "conv", "recurrent",
		},
	})
	if cfgHybrid.blockCount != int64(9) || cfgHybrid.kvElementsPerToken != int64(2*4*2*128) {
		t.Fatalf("mixed layer_types kv = %+v, want bc=9 elems=%d", cfgHybrid, 2*4*2*128)
	}

	// HF config full_attention_interval fallback when layer_types is absent.
	cfgInterval := extractConfigKVArch(map[string]any{
		"num_hidden_layers":       40,
		"num_key_value_heads":     2,
		"head_dim":                256,
		"full_attention_interval": 4,
	})
	if cfgInterval.blockCount != int64(40) || cfgInterval.kvElementsPerToken != int64(10*2*2*256) {
		t.Fatalf("config full_attention_interval kv = %+v, want bc=40 elems=%d", cfgInterval, 10*2*2*256)
	}
}

func TestGGUFFullAttentionIntervalKVAnd256KRecommendation(t *testing.T) {
	tmp := t.TempDir()
	hybridPath := filepath.Join(tmp, "qwen4-hybrid.gguf")
	writeTestGGUFWithArrays(t, hybridPath, map[string]any{
		"general.name":                     "Qwen4-35B-A3B",
		"general.architecture":             "qwen4exp",
		"qwen4exp.context_length":          uint32(262144),
		"qwen4exp.block_count":             uint32(40),
		"qwen4exp.full_attention_interval": uint32(4),
		"qwen4exp.attention.head_count":    uint32(16),
		"qwen4exp.attention.head_count_kv": uint32(2),
		"qwen4exp.attention.key_length":    uint32(256),
		"qwen4exp.attention.value_length":  uint32(256),
		"tokenizer.chat_template":          "{{ messages }}",
	}, 80)

	// Per-layer zero-masked array + full_attention_interval must not double-divide.
	maskedKV := make([]uint32, 40)
	for i := 3; i < 40; i += 4 {
		maskedKV[i] = 2
	}
	maskedPath := filepath.Join(tmp, "qwen4-masked.gguf")
	writeTestGGUFWithArrays(t, maskedPath, map[string]any{
		"general.name":                     "Qwen4-35B-A3B-Masked",
		"general.architecture":             "qwen4exp",
		"qwen4exp.context_length":          uint32(262144),
		"qwen4exp.block_count":             uint32(40),
		"qwen4exp.full_attention_interval": uint32(4),
		"qwen4exp.attention.head_count":    uint32(16),
		"qwen4exp.attention.head_count_kv": maskedKV,
		"qwen4exp.attention.key_length":    uint32(256),
		"qwen4exp.attention.value_length":  uint32(256),
		"tokenizer.chat_template":          "{{ messages }}",
	}, 80)

	densePath := filepath.Join(tmp, "dense-40l.gguf")
	writeTestGGUFWithArrays(t, densePath, map[string]any{
		"general.name":                  "Dense-40L",
		"general.architecture":          "llama",
		"llama.context_length":          uint32(262144),
		"llama.block_count":             uint32(40),
		"llama.attention.head_count":    uint32(16),
		"llama.attention.head_count_kv": uint32(2),
		"llama.attention.key_length":    uint32(256),
		"llama.attention.value_length":  uint32(256),
		"tokenizer.chat_template":       "{{ messages }}",
	}, 80)

	hybridInfo := InspectGGUFFile(hybridPath, "")
	maskedInfo := InspectGGUFFile(maskedPath, "")
	denseInfo := InspectGGUFFile(densePath, "")

	const wantHybridElems = int64(10 * 2 * (256 + 256))
	const wantDenseElems = int64(40 * 2 * (256 + 256))
	if hybridInfo["kv_elements_per_token"] != wantHybridElems {
		t.Fatalf("hybrid kv_elements_per_token = %v, want %d", hybridInfo["kv_elements_per_token"], wantHybridElems)
	}
	if maskedInfo["kv_elements_per_token"] != wantHybridElems {
		t.Fatalf("masked+interval kv_elements_per_token = %v, want %d (must not double-divide)", maskedInfo["kv_elements_per_token"], wantHybridElems)
	}
	if denseInfo["kv_elements_per_token"] != wantDenseElems {
		t.Fatalf("dense kv_elements_per_token = %v, want %d", denseInfo["kv_elements_per_token"], wantDenseElems)
	}

	// Simulate 33.75 GiB model on 64 GiB Apple Silicon host with 48 GiB available RAM at 256K context:
	// Hybrid model (5 GiB KV -> ~43.8 GiB startup) fits; dense model (20 GiB KV -> ~58.8 GiB startup) is blocked.
	const modelBytes = int64(36_239_364_384)
	hybridInfo["size_bytes"] = modelBytes
	denseInfo["size_bytes"] = modelBytes
	hw := map[string]any{
		"platform":               "Darwin",
		"apple_silicon":          true,
		"logical_cpus":           int64(14),
		"memory_available_bytes": int64(48) * GIB,
		"disk_free_bytes":        int64(100) * GIB,
		"gpu": map[string]any{
			"devices": []map[string]any{{"name": "Apple M5 Pro", "metal_supported": true}},
		},
	}

	recHybrid := RecommendWithContext(hw, []map[string]any{hybridInfo}, false, 262144)
	if recHybrid["status"] != "recommended" {
		t.Fatalf("expected hybrid 256K recommendation to succeed, got %+v", recHybrid)
	}
	recDense := RecommendWithContext(hw, []map[string]any{denseInfo}, false, 262144)
	if recDense["status"] != "blocked" || recDense["reason"] != "insufficient_host_memory" {
		t.Fatalf("expected dense 256K recommendation to block on insufficient_host_memory, got %+v", recDense)
	}
}

func TestKVArchHybridZeroAndIntervalEdgeCases(t *testing.T) {
	// D3-02: Explicit zero KV layers from hybrid/interval metadata must omit fallback fields
	// so callers do not fall back to full-attention 2 * block_count * head_count_kv * head_dim.
	assertEmptyKV := func(name string, got ggufKVArch) {
		t.Helper()
		if got != (ggufKVArch{}) {
			t.Fatalf("%s = %+v, want empty ggufKVArch", name, got)
		}
	}
	assertEmptyKV("gguf bc < full_attention_interval", parseGGUFKVArch(map[string]any{
		"qwen4exp.block_count":             int64(2),
		"qwen4exp.full_attention_interval": int64(4),
		"qwen4exp.attention.head_count_kv": int64(2),
		"qwen4exp.attention.key_length":    int64(256),
		"qwen4exp.attention.value_length":  int64(256),
	}, "qwen4exp"))
	assertEmptyKV("gguf non-overlapping masked slices", parseGGUFKVArch(map[string]any{
		"hybrid.block_count":             int64(4),
		"hybrid.attention.head_count_kv": []any{int64(8), int64(0), int64(0), int64(0)},
		"hybrid.attention.key_length":    []any{int64(0), int64(128), int64(0), int64(0)},
	}, "hybrid"))
	assertEmptyKV("config layer_types with zero kv attention", extractConfigKVArch(map[string]any{
		"num_hidden_layers":   4,
		"num_key_value_heads": 4,
		"head_dim":            128,
		"layer_types":         []any{"linear_attention", "mamba", "ssm", "recurrent"},
	}))
	assertEmptyKV("config bc < full_attention_interval", extractConfigKVArch(map[string]any{
		"num_hidden_layers":       2,
		"num_key_value_heads":     2,
		"head_dim":                256,
		"full_attention_interval": 4,
	}))
	assertEmptyKV("config non-zero kv slice shorter than interval", extractConfigKVArch(map[string]any{
		"num_hidden_layers":       2,
		"num_key_value_heads":     []any{int64(2), int64(2)},
		"head_dim":                256,
		"full_attention_interval": 4,
	}))

	// D3-03: extractConfigKVArch applies full_attention_interval when num_key_value_heads slice has no zeros.
	cfgSliceInterval := extractConfigKVArch(map[string]any{
		"num_hidden_layers":       8,
		"num_key_value_heads":     []any{int64(2), int64(2), int64(2), int64(2), int64(2), int64(2), int64(2), int64(2)},
		"head_dim":                256,
		"full_attention_interval": 4,
	})
	if cfgSliceInterval.kvElementsPerToken != int64(2*2*2*256) {
		t.Fatalf("config slice full_attention_interval = %+v, want kvElementsPerToken=%d", cfgSliceInterval, 2*2*2*256)
	}

	// D3-04: computeGGUFKVElementsPerToken must not apply 1-based fullAttnInterval when key/val slice encodes zeros.
	ggufKeyMasked := parseGGUFKVArch(map[string]any{
		"hybrid.block_count":             int64(4),
		"hybrid.full_attention_interval": int64(4),
		"hybrid.attention.head_count_kv": int64(2),
		"hybrid.attention.key_length":    []any{int64(128), int64(0), int64(0), int64(0)},
	}, "hybrid")
	if ggufKeyMasked.kvElementsPerToken != int64(2*2*128) {
		t.Fatalf("gguf key-masked + interval = %+v, want kvElementsPerToken=%d", ggufKeyMasked, 2*2*128)
	}
	ggufValMasked := parseGGUFKVArch(map[string]any{
		"hybrid.block_count":             int64(4),
		"hybrid.full_attention_interval": int64(4),
		"hybrid.attention.head_count_kv": int64(2),
		"hybrid.attention.key_length":    []any{int64(128), int64(0), int64(0), int64(0)},
		"hybrid.attention.value_length":  []any{int64(128), int64(0), int64(0), int64(0)},
	}, "hybrid")
	if ggufValMasked.kvElementsPerToken != int64(2*(128+128)) {
		t.Fatalf("gguf key+val-masked + interval = %+v, want kvElementsPerToken=%d", ggufValMasked, 2*(128+128))
	}
}
