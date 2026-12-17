package platforms

import "math"

type ggufKVArch struct {
	blockCount  any
	headCountKV any
	headDim     any
}

func positiveStrictInt(v any) (int64, bool) {
	n, ok := strictInt(v)
	return n, ok && n > 0
}

func sliceInt64Values(v any) ([]int64, bool) {
	switch xs := v.(type) {
	case []any:
		out := make([]int64, 0, len(xs))
		for _, item := range xs {
			n, ok := strictInt(item)
			if !ok || n < 0 {
				return nil, false
			}
			out = append(out, n)
		}
		return out, true
	case []int64:
		for _, n := range xs {
			if n < 0 {
				return nil, false
			}
		}
		return xs, true
	case []int:
		out := make([]int64, len(xs))
		for i, n := range xs {
			if n < 0 {
				return nil, false
			}
			out[i] = int64(n)
		}
		return out, true
	case []uint32:
		out := make([]int64, len(xs))
		for i, n := range xs {
			out[i] = int64(n)
		}
		return out, true
	case []uint64:
		out := make([]int64, len(xs))
		for i, n := range xs {
			if n > math.MaxInt64 {
				return nil, false
			}
			out[i] = int64(n)
		}
		return out, true
	default:
		return nil, false
	}
}

// extractPositiveIntOrMean accepts either a positive integer scalar or a non-negative
// integer slice (e.g. per-layer head_count_kv arrays on hybrid/heterogeneous GGUF models).
// When skipZeros is false, zero entries participate in the mean (appropriate for KV head
// counts so block_count * mean == total KV heads across layers); when skipZeros is true,
// zero entries are excluded (appropriate for per-layer key/value head dims).
func extractPositiveIntOrMean(v any, skipZeros bool) (int64, bool) {
	if n, ok := positiveStrictInt(v); ok {
		return n, true
	}
	vals, ok := sliceInt64Values(v)
	if !ok || len(vals) == 0 {
		return 0, false
	}
	var sum int64
	var denom int64
	for _, n := range vals {
		if skipZeros && n == 0 {
			continue
		}
		sum += n
		denom++
	}
	if sum <= 0 || denom <= 0 {
		return 0, false
	}
	mean := int64(math.Round(float64(sum) / float64(denom)))
	if mean < 1 {
		mean = 1
	}
	return mean, true
}

func parseGGUFKVArch(meta map[string]any, archStr string) ggufKVArch {
	if archStr == "" || meta == nil {
		return ggufKVArch{}
	}
	var out ggufKVArch
	if bc, ok := positiveStrictInt(meta[archStr+".block_count"]); ok {
		out.blockCount = bc
	}
	kvHeads, hasKV := extractPositiveIntOrMean(meta[archStr+".attention.head_count_kv"], false)
	attnHeads, hasAttn := extractPositiveIntOrMean(meta[archStr+".attention.head_count"], false)
	if hasKV {
		out.headCountKV = kvHeads
	} else if hasAttn {
		out.headCountKV = attnHeads
	}

	keyLen, hasKey := extractPositiveIntOrMean(meta[archStr+".attention.key_length"], true)
	valLen, hasVal := extractPositiveIntOrMean(meta[archStr+".attention.value_length"], true)
	switch {
	case hasKey && hasVal:
		out.headDim = (keyLen + valLen) / 2
	case hasKey:
		out.headDim = keyLen
	case hasVal:
		out.headDim = valLen
	default:
		attnHeadsPos, hasAttnPos := extractPositiveIntOrMean(meta[archStr+".attention.head_count"], true)
		if embLen, hasEmb := positiveStrictInt(meta[archStr+".embedding_length"]); hasEmb && hasAttnPos {
			if dim := embLen / attnHeadsPos; dim > 0 {
				out.headDim = dim
			}
		}
	}
	return out
}

func firstConfigKVField(m, textCfg map[string]any, key string) any {
	if m != nil {
		if v, exists := m[key]; exists && v != nil {
			return v
		}
	}
	if textCfg != nil {
		if v, exists := textCfg[key]; exists && v != nil {
			return v
		}
	}
	return nil
}

func extractConfigKVArch(data any) ggufKVArch {
	m := asMap(data)
	if m == nil {
		return ggufKVArch{}
	}
	textCfg := asMap(m["text_config"])
	var out ggufKVArch
	if bc, ok := positiveStrictInt(firstConfigKVField(m, textCfg, "num_hidden_layers")); ok {
		out.blockCount = bc
	}
	kvHeads, hasKV := extractPositiveIntOrMean(firstConfigKVField(m, textCfg, "num_key_value_heads"), false)
	attnHeads, hasAttn := extractPositiveIntOrMean(firstConfigKVField(m, textCfg, "num_attention_heads"), false)
	if hasKV {
		out.headCountKV = kvHeads
	} else if hasAttn {
		out.headCountKV = attnHeads
	}
	if hd, ok := extractPositiveIntOrMean(firstConfigKVField(m, textCfg, "head_dim"), true); ok {
		out.headDim = hd
	} else if hs, hasHS := positiveStrictInt(firstConfigKVField(m, textCfg, "hidden_size")); hasHS {
		if attnPos, hasAttnPos := extractPositiveIntOrMean(firstConfigKVField(m, textCfg, "num_attention_heads"), true); hasAttnPos {
			if dim := hs / attnPos; dim > 0 {
				out.headDim = dim
			}
		}
	}
	return out
}

func applyKVArchFields(dst map[string]any, kv ggufKVArch) {
	if dst == nil {
		return
	}
	if bc, ok := positiveStrictInt(kv.blockCount); ok {
		dst["block_count"] = bc
	}
	if hk, ok := positiveStrictInt(kv.headCountKV); ok {
		dst["head_count_kv"] = hk
	}
	if hd, ok := positiveStrictInt(kv.headDim); ok {
		dst["head_dim"] = hd
	}
}

func copyKVArchFields(dst, src map[string]any) {
	if dst == nil || src == nil {
		return
	}
	applyKVArchFields(dst, ggufKVArch{
		blockCount:  src["block_count"],
		headCountKV: src["head_count_kv"],
		headDim:     src["head_dim"],
	})
}
