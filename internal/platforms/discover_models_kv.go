package platforms

import (
	"math"
	"strings"
)

type ggufKVArch struct {
	blockCount         any
	headCountKV        any
	headDim            any
	kvElementsPerToken any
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

type kvIntField struct {
	scalar   int64
	isScalar bool
	slice    []int64
	isSlice  bool
}

func parseKVIntField(v any) kvIntField {
	if n, ok := positiveStrictInt(v); ok {
		return kvIntField{scalar: n, isScalar: true}
	}
	if vals, ok := sliceInt64Values(v); ok && len(vals) > 0 {
		for _, n := range vals {
			if n > 0 {
				return kvIntField{slice: vals, isSlice: true}
			}
		}
	}
	return kvIntField{}
}

func (f kvIntField) present() bool { return f.isScalar || f.isSlice }

func (f kvIntField) hasZero() bool {
	if !f.isSlice {
		return false
	}
	for _, n := range f.slice {
		if n == 0 {
			return true
		}
	}
	return false
}

func (f kvIntField) at(i int) (int64, bool) {
	if f.isScalar {
		return f.scalar, true
	}
	if f.isSlice && i >= 0 && i < len(f.slice) {
		return f.slice[i], true
	}
	return 0, false
}

// positiveMean averages strictly positive entries (active attention layers).
func (f kvIntField) positiveMean() (int64, bool) {
	if f.isScalar {
		return f.scalar, true
	}
	if !f.isSlice {
		return 0, false
	}
	var sum, denom int64
	for _, n := range f.slice {
		if n > 0 {
			sum += n
			denom++
		}
	}
	if sum <= 0 || denom <= 0 {
		return 0, false
	}
	return max(int64(1), int64(math.Round(float64(sum)/float64(denom)))), true
}

func ggufLayerKVDimSum(i int, keyField, valField, attnField kvIntField, embLen int64, hasEmb bool, fallbackDim int64) int64 {
	hasKey, hasVal := keyField.present(), valField.present()
	switch {
	case hasKey && hasVal:
		k, okK := keyField.at(i)
		v, okV := valField.at(i)
		if !okK || !okV || (k <= 0 && v <= 0) {
			return 0
		}
		return k + v
	case hasKey:
		if k, ok := keyField.at(i); ok && k > 0 {
			return 2 * k
		}
		return 0
	case hasVal:
		if v, ok := valField.at(i); ok && v > 0 {
			return 2 * v
		}
		return 0
	default:
		if hasEmb {
			if h, ok := attnField.at(i); ok && h > 0 {
				if dim := embLen / h; dim > 0 {
					return 2 * dim
				}
			}
		}
		if fallbackDim > 0 {
			return 2 * fallbackDim
		}
		return 0
	}
}

func computeGGUFKVElementsPerToken(
	bc int64, hasBC bool,
	fullAttnInterval int64,
	kvField, keyField, valField, attnField kvIntField,
	embLen int64, hasEmb bool, fallbackDim int64,
) (int64, bool) {
	if !kvField.present() {
		return 0, false
	}
	if kvField.isScalar && !keyField.isSlice && !valField.isSlice && (keyField.present() || valField.present() || !attnField.isSlice) {
		if !hasBC {
			return 0, false
		}
		dimSum := ggufLayerKVDimSum(0, keyField, valField, attnField, embLen, hasEmb, fallbackDim)
		if dimSum <= 0 {
			return 0, false
		}
		kvLayers := bc
		if fullAttnInterval > 1 {
			kvLayers = bc / fullAttnInterval
			if kvLayers <= 0 {
				return 0, true
			}
		}
		return kvLayers * kvField.scalar * dimSum, false
	}
	numLayers := 0
	switch {
	case kvField.isSlice:
		numLayers = len(kvField.slice)
	case keyField.isSlice:
		numLayers = len(keyField.slice)
	case valField.isSlice:
		numLayers = len(valField.slice)
	case attnField.isSlice:
		numLayers = len(attnField.slice)
	case hasBC:
		numLayers = int(bc)
	}
	if numLayers <= 0 {
		return 0, false
	}
	applyInterval := fullAttnInterval > 1 && !kvField.hasZero() && !keyField.hasZero() && !valField.hasZero()
	var total int64
	for i := 0; i < numLayers; i++ {
		if applyInterval && (int64(i)+1)%fullAttnInterval != 0 {
			continue
		}
		heads, ok := kvField.at(i)
		if !ok || heads <= 0 {
			continue
		}
		dimSum := ggufLayerKVDimSum(i, keyField, valField, attnField, embLen, hasEmb, fallbackDim)
		if dimSum <= 0 {
			continue
		}
		total += heads * dimSum
	}
	explicitZero := total == 0 &&
		(applyInterval || kvField.hasZero() || keyField.hasZero() || valField.hasZero()) &&
		(keyField.present() || valField.present() || fallbackDim > 0)
	return total, explicitZero
}

func parseGGUFKVArch(meta map[string]any, archStr string) ggufKVArch {
	if archStr == "" || meta == nil {
		return ggufKVArch{}
	}
	var out ggufKVArch
	bc, hasBC := positiveStrictInt(meta[archStr+".block_count"])
	if hasBC {
		out.blockCount = bc
	}
	kvField := parseKVIntField(meta[archStr+".attention.head_count_kv"])
	attnField := parseKVIntField(meta[archStr+".attention.head_count"])
	if !kvField.present() {
		kvField = attnField
	}
	if kvMean, ok := kvField.positiveMean(); ok {
		out.headCountKV = kvMean
	}

	keyField := parseKVIntField(meta[archStr+".attention.key_length"])
	valField := parseKVIntField(meta[archStr+".attention.value_length"])
	embLen, hasEmb := positiveStrictInt(meta[archStr+".embedding_length"])

	keyMean, hasKey := keyField.positiveMean()
	valMean, hasVal := valField.positiveMean()
	var fallbackDim int64
	switch {
	case hasKey && hasVal:
		out.headDim = (keyMean + valMean) / 2
	case hasKey:
		out.headDim = keyMean
	case hasVal:
		out.headDim = valMean
	default:
		if attnMean, hasAttn := attnField.positiveMean(); hasEmb && hasAttn {
			if dim := embLen / attnMean; dim > 0 {
				fallbackDim = dim
				out.headDim = dim
			}
		}
	}

	fullAttnInterval, _ := positiveStrictInt(meta[archStr+".full_attention_interval"])
	if totalElems, explicitZero := computeGGUFKVElementsPerToken(bc, hasBC, fullAttnInterval, kvField, keyField, valField, attnField, embLen, hasEmb, fallbackDim); totalElems > 0 {
		out.kvElementsPerToken = totalElems
	} else if explicitZero {
		return ggufKVArch{}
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

func extractStringSlice(v any) ([]string, bool) {
	switch xs := v.(type) {
	case []string:
		if len(xs) == 0 {
			return nil, false
		}
		for _, s := range xs {
			if strings.TrimSpace(s) == "" {
				return nil, false
			}
		}
		return xs, true
	case []any:
		if len(xs) == 0 {
			return nil, false
		}
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func isKVAttentionLayerType(layerType string) bool {
	lt := strings.ToLower(strings.TrimSpace(layerType))
	if lt == "" {
		return false
	}
	for _, nonKV := range []string{"linear", "mamba", "deltanet", "delta_net", "ssm", "conv", "rwkv", "recurrent"} {
		if strings.Contains(lt, nonKV) {
			return false
		}
	}
	return strings.Contains(lt, "attention")
}

func extractConfigKVArch(data any) ggufKVArch {
	m := asMap(data)
	if m == nil {
		return ggufKVArch{}
	}
	textCfg := asMap(m["text_config"])
	var out ggufKVArch
	bc, hasBC := positiveStrictInt(firstConfigKVField(m, textCfg, "num_hidden_layers"))
	if hasBC {
		out.blockCount = bc
	}
	kvField := parseKVIntField(firstConfigKVField(m, textCfg, "num_key_value_heads"))
	attnField := parseKVIntField(firstConfigKVField(m, textCfg, "num_attention_heads"))
	if !kvField.present() {
		kvField = attnField
	}
	kvMean, hasKV := kvField.positiveMean()
	if hasKV {
		out.headCountKV = kvMean
	}
	var headDim int64
	var hasHD bool
	hdField := parseKVIntField(firstConfigKVField(m, textCfg, "head_dim"))
	if hd, ok := hdField.positiveMean(); ok {
		headDim, hasHD = hd, true
		out.headDim = hd
	} else if hs, hasHS := positiveStrictInt(firstConfigKVField(m, textCfg, "hidden_size")); hasHS {
		if attnPos, hasAttnPos := attnField.positiveMean(); hasAttnPos {
			if dim := hs / attnPos; dim > 0 {
				headDim, hasHD = dim, true
				out.headDim = dim
			}
		}
	}

	layerTypes, hasLayerTypes := extractStringSlice(firstConfigKVField(m, textCfg, "layer_types"))
	if hasLayerTypes && hasBC && int64(len(layerTypes)) != bc {
		hasLayerTypes = false
	}

	if hasKV && hasHD {
		switch {
		case hasLayerTypes:
			var total int64
			for i, lt := range layerTypes {
				if !isKVAttentionLayerType(lt) {
					continue
				}
				heads, ok := kvField.at(i)
				if !ok || heads <= 0 {
					continue
				}
				dim := headDim
				if hdField.isSlice {
					d, ok := hdField.at(i)
					if !ok || d <= 0 {
						continue
					}
					dim = d
				}
				total += heads * 2 * dim
			}
			if total > 0 {
				out.kvElementsPerToken = total
			} else {
				// Omit fallback fields so callers cannot treat zero-KV hybrid metadata as full attention.
				return ggufKVArch{}
			}
		case kvField.isSlice:
			fullAttnInterval, hasInterval := positiveStrictInt(firstConfigKVField(m, textCfg, "full_attention_interval"))
			applyInterval := hasInterval && fullAttnInterval > 1 && !kvField.hasZero() && !hdField.hasZero()
			var total int64
			for i, heads := range kvField.slice {
				if applyInterval && (int64(i)+1)%fullAttnInterval != 0 {
					continue
				}
				if heads <= 0 {
					continue
				}
				dim := headDim
				if hdField.isSlice {
					d, ok := hdField.at(i)
					if !ok || d <= 0 {
						continue
					}
					dim = d
				}
				total += heads * 2 * dim
			}
			if total > 0 {
				out.kvElementsPerToken = total
			} else if applyInterval || kvField.hasZero() || hdField.hasZero() {
				return ggufKVArch{}
			}
		case hasBC:
			kvLayers := bc
			fullAttnInterval, hasInterval := positiveStrictInt(firstConfigKVField(m, textCfg, "full_attention_interval"))
			if hasInterval && fullAttnInterval > 1 {
				kvLayers = bc / fullAttnInterval
			}
			if kvLayers > 0 {
				out.kvElementsPerToken = kvLayers * kvMean * 2 * headDim
			} else if hasInterval && fullAttnInterval > 1 {
				return ggufKVArch{}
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
	if ke, ok := positiveStrictInt(kv.kvElementsPerToken); ok {
		dst["kv_elements_per_token"] = ke
	}
}

func copyKVArchFields(dst, src map[string]any) {
	if dst == nil || src == nil {
		return
	}
	applyKVArchFields(dst, ggufKVArch{
		blockCount:         src["block_count"],
		headCountKV:        src["head_count_kv"],
		headDim:            src["head_dim"],
		kvElementsPerToken: src["kv_elements_per_token"],
	})
}
