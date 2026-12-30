package platforms

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPropKVArchExplicitZeroHybridAndFullAttentionInterval(t *testing.T) {
	t.Run("interval_exceeds_layers_yields_empty_arch", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			bc := rapid.Int64Range(1, 64).Draw(rt, "blockCount")
			interval := rapid.Int64Range(bc+1, 128).Draw(rt, "interval")
			kvHeads := rapid.Int64Range(1, 32).Draw(rt, "kvHeads")
			headDim := rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "headDim")
			useSlice := rapid.Bool().Draw(rt, "useSlice")

			var kvVal any = kvHeads
			if useSlice {
				sl := make([]any, bc)
				for i := range sl {
					sl[i] = kvHeads
				}
				kvVal = sl
			}

			ggufMeta := map[string]any{
				"hybrid.block_count":             bc,
				"hybrid.full_attention_interval": interval,
				"hybrid.attention.head_count_kv": kvVal,
				"hybrid.attention.key_length":    headDim,
				"hybrid.attention.value_length":  headDim,
			}
			if got := parseGGUFKVArch(ggufMeta, "hybrid"); got != (ggufKVArch{}) {
				rt.Fatalf("parseGGUFKVArch(bc=%d < interval=%d, slice=%v) leaked dense fields: %+v", bc, interval, useSlice, got)
			}

			cfgMeta := map[string]any{
				"num_hidden_layers":       bc,
				"full_attention_interval": interval,
				"num_key_value_heads":     kvVal,
				"head_dim":                headDim,
			}
			if got := extractConfigKVArch(cfgMeta); got != (ggufKVArch{}) {
				rt.Fatalf("extractConfigKVArch(bc=%d < interval=%d, slice=%v) leaked dense fields: %+v", bc, interval, useSlice, got)
			}
		})
	})

	t.Run("gguf_and_config_positive_slice_interval_parity", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			bc := rapid.IntRange(1, 32).Draw(rt, "bc")
			interval := rapid.Int64Range(1, 16).Draw(rt, "interval")
			headDim := rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "headDim")
			hasSparseZeros := rapid.Bool().Draw(rt, "hasSparseZeros")

			kvSlice := make([]any, bc)
			kvInts := make([]int64, bc)
			anyPos := false
			for i := 0; i < bc; i++ {
				if hasSparseZeros && rapid.Bool().Draw(rt, "zero_"+strconv.Itoa(i)) {
					kvInts[i] = 0
				} else {
					kvInts[i] = rapid.Int64Range(1, 16).Draw(rt, "h_"+strconv.Itoa(i))
					anyPos = true
				}
				kvSlice[i] = kvInts[i]
			}
			if !anyPos {
				kvInts[0] = 2
				kvSlice[0] = int64(2)
			}

			ggufMeta := map[string]any{
				"m.block_count":             int64(bc),
				"m.full_attention_interval": interval,
				"m.attention.head_count_kv": kvSlice,
				"m.attention.key_length":    headDim,
				"m.attention.value_length":  headDim,
			}
			cfgMeta := map[string]any{
				"num_hidden_layers":       int64(bc),
				"full_attention_interval": interval,
				"num_key_value_heads":     kvSlice,
				"head_dim":                headDim,
			}

			gotGGUF := parseGGUFKVArch(ggufMeta, "m")
			gotCfg := extractConfigKVArch(cfgMeta)
			refArch := computeKVArch(
				int64(bc), true,
				parseKVIntField(kvSlice), kvIntField{},
				parseKVIntField(headDim), parseKVIntField(headDim),
				0, false, interval, nil, false,
			)

			applyInt := interval > 1 && !slices.Contains(kvInts, int64(0))
			var refElems int64
			for i, h := range kvInts {
				if applyInt && (int64(i)+1)%interval != 0 {
					continue
				}
				if h > 0 {
					refElems += h * 2 * headDim
				}
			}
			if refElems == 0 && applyInt {
				if gotGGUF != (ggufKVArch{}) || gotCfg != (ggufKVArch{}) || refArch != (ggufKVArch{}) {
					rt.Fatalf("explicit zero mismatch: gguf=%+v cfg=%+v ref=%+v", gotGGUF, gotCfg, refArch)
				}
				return
			}
			if gotGGUF.kvElementsPerToken != refElems || gotCfg.kvElementsPerToken != refElems || refArch.kvElementsPerToken != refElems {
				rt.Fatalf("slice parity mismatch (bc=%d interval=%d kv=%v): ref=%d gguf=%+v cfg=%+v direct=%+v",
					bc, interval, kvInts, refElems, gotGGUF, gotCfg, refArch)
			}
		})
	})

	t.Run("gguf_non_overlapping_and_config_layer_types_zero", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			bc := rapid.IntRange(2, 16).Draw(rt, "bc")
			split := rapid.IntRange(1, bc-1).Draw(rt, "split")
			kvSlice := make([]any, bc)
			dimSlice := make([]any, bc)
			for i := 0; i < bc; i++ {
				if i < split {
					kvSlice[i] = rapid.Int64Range(1, 8).Draw(rt, "kv_"+strconv.Itoa(i))
					dimSlice[i] = int64(0)
				} else {
					kvSlice[i] = int64(0)
					dimSlice[i] = rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "dim_"+strconv.Itoa(i))
				}
			}

			ggufMeta := map[string]any{
				"h.block_count":             int64(bc),
				"h.attention.head_count_kv": kvSlice,
				"h.attention.key_length":    dimSlice,
			}
			if got := parseGGUFKVArch(ggufMeta, "h"); got != (ggufKVArch{}) {
				rt.Fatalf("GGUF non-overlapping masked slices leaked fields: %+v", got)
			}

			nonKVTypes := []string{"linear_attention", "mamba", "deltanet", "ssm", "recurrent", "conv"}
			lt := make([]any, bc)
			for i := 0; i < bc; i++ {
				lt[i] = rapid.SampledFrom(nonKVTypes).Draw(rt, "lt_"+strconv.Itoa(i))
			}
			cfgLayerTypes := map[string]any{
				"num_hidden_layers":   int64(bc),
				"num_key_value_heads": int64(4),
				"head_dim":            int64(128),
				"layer_types":         lt,
			}
			if got := extractConfigKVArch(cfgLayerTypes); got != (ggufKVArch{}) {
				rt.Fatalf("config.json zero-KV layer_types leaked fields: %+v", got)
			}
		})
	})

	t.Run("config_non_overlapping_head_dim_slice_zero", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			bc := rapid.IntRange(2, 16).Draw(rt, "bc")
			split := rapid.IntRange(1, bc-1).Draw(rt, "split")
			kvSlice := make([]any, bc)
			dimSlice := make([]any, bc)
			for i := 0; i < bc; i++ {
				if i < split {
					kvSlice[i] = rapid.Int64Range(1, 8).Draw(rt, "kv_"+strconv.Itoa(i))
					dimSlice[i] = int64(0)
				} else {
					kvSlice[i] = int64(0)
					dimSlice[i] = rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "dim_"+strconv.Itoa(i))
				}
			}

			cfgMasked := map[string]any{
				"num_hidden_layers":   int64(bc),
				"num_key_value_heads": kvSlice,
				"head_dim":            dimSlice,
			}
			if got := extractConfigKVArch(cfgMasked); got != (ggufKVArch{}) {
				rt.Fatalf("config.json non-overlapping num_key_value_heads=%v and head_dim=%v leaked fields: %+v (want empty ggufKVArch)",
					kvSlice, dimSlice, got)
			}
		})
	})

	t.Run("key_or_val_zero_masked_slice_ignores_interval", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			bc := rapid.IntRange(2, 16).Draw(rt, "bc")
			interval := rapid.Int64Range(2, 8).Draw(rt, "interval")
			kvHeads := rapid.Int64Range(1, 8).Draw(rt, "kvHeads")
			keySlice := make([]any, bc)
			valSlice := make([]any, bc)
			var wantTotal int64
			hasZero := false
			hasPos := false
			for i := 0; i < bc; i++ {
				isZero := rapid.Bool().Draw(rt, "z_"+strconv.Itoa(i))
				if i == 0 {
					isZero = false
				}
				if i == bc-1 && !hasZero {
					isZero = true
				}
				if isZero {
					keySlice[i] = int64(0)
					valSlice[i] = int64(0)
					hasZero = true
				} else {
					k := rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "k_"+strconv.Itoa(i))
					v := rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "v_"+strconv.Itoa(i))
					keySlice[i] = k
					valSlice[i] = v
					wantTotal += kvHeads * (k + v)
					hasPos = true
				}
			}
			if !hasPos || !hasZero {
				return
			}
			meta := map[string]any{
				"h.block_count":             int64(bc),
				"h.full_attention_interval": interval,
				"h.attention.head_count_kv": kvHeads,
				"h.attention.key_length":    keySlice,
				"h.attention.value_length":  valSlice,
			}
			got := parseGGUFKVArch(meta, "h")
			if got.kvElementsPerToken != wantTotal {
				rt.Fatalf("key/val zero-masked slice with interval=%d: got %+v, want kvElementsPerToken=%d", interval, got, wantTotal)
			}
		})
	})
}

func TestPropHybridFullAttentionIntervalKVEstimateParity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		bc := rapid.Int64Range(1, 96).Draw(rt, "blockCount")
		interval1 := rapid.Int64Range(1, 8).Draw(rt, "interval1")
		interval2 := rapid.Int64Range(interval1, 8).Draw(rt, "interval2")
		kvHeads := rapid.Int64Range(1, 32).Draw(rt, "kvHeads")
		keyDim := rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "keyDim")
		valDim := rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "valDim")

		denseArch := computeKVArch(
			bc, true,
			parseKVIntField(kvHeads), kvIntField{}, parseKVIntField(keyDim), parseKVIntField(valDim),
			0, false, 1, nil, false,
		)
		arch1 := computeKVArch(
			bc, true,
			parseKVIntField(kvHeads), kvIntField{}, parseKVIntField(keyDim), parseKVIntField(valDim),
			0, false, interval1, nil, false,
		)
		arch2 := computeKVArch(
			bc, true,
			parseKVIntField(kvHeads), kvIntField{}, parseKVIntField(keyDim), parseKVIntField(valDim),
			0, false, interval2, nil, false,
		)
		elemsDense, elems1, elems2 := denseArch.kvElementsPerToken, arch1.kvElementsPerToken, arch2.kvElementsPerToken
		want1 := (bc / interval1) * kvHeads * (keyDim + valDim)
		if elems1 != want1 {
			rt.Fatalf("scalar interval=%d: got %d, want %d", interval1, elems1, want1)
		}
		if elems1 > elemsDense || elems2 > elems1 {
			rt.Fatalf("non-monotonic in interval: dense=%d i1(%d)=%d i2(%d)=%d", elemsDense, interval1, elems1, interval2, elems2)
		}
		expZero1 := arch1 == (ggufKVArch{})
		if (bc/interval1 == 0 && interval1 > 1) != expZero1 {
			rt.Fatalf("explicitZero=%v mismatch for bc=%d interval=%d arch1=%+v", expZero1, bc, interval1, arch1)
		}

		if bc >= 2 {
			masked := make([]any, bc)
			masked[0] = kvHeads
			masked[1] = int64(0)
			for i := int64(2); i < bc; i++ {
				if rapid.Bool().Draw(rt, "active_"+strconv.FormatInt(i, 10)) {
					masked[i] = kvHeads
				} else {
					masked[i] = int64(0)
				}
			}
			fMasked := parseKVIntField(masked)
			eNoInt := computeKVArch(bc, true, fMasked, kvIntField{}, parseKVIntField(keyDim), parseKVIntField(valDim), 0, false, 1, nil, false).kvElementsPerToken
			eWithInt := computeKVArch(bc, true, fMasked, kvIntField{}, parseKVIntField(keyDim), parseKVIntField(valDim), 0, false, interval2, nil, false).kvElementsPerToken
			if eNoInt != eWithInt {
				rt.Fatalf("masked slice double-applied fullAttnInterval=%d: noInt=%d withInt=%d", interval2, eNoInt, eWithInt)
			}
		}

		ggufArch := parseGGUFKVArch(map[string]any{
			"qwen.block_count":             bc,
			"qwen.full_attention_interval": interval1,
			"qwen.attention.head_count_kv": kvHeads,
			"qwen.attention.key_length":    keyDim,
			"qwen.attention.value_length":  keyDim,
		}, "qwen")
		cfgArch := extractConfigKVArch(map[string]any{
			"num_hidden_layers":       bc,
			"full_attention_interval": interval1,
			"num_key_value_heads":     kvHeads,
			"head_dim":                keyDim,
		})
		if ggufArch.kvElementsPerToken != cfgArch.kvElementsPerToken {
			rt.Fatalf("GGUF/config parity mismatch (bc=%d i=%d h=%d d=%d): gguf=%+v cfg=%+v",
				bc, interval1, kvHeads, keyDim, ggufArch, cfgArch)
		}
	})
}

func TestPropSplitGGUFShardFilenameAndCompletenessGate(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "sh_"+strconv.Itoa(seq))
		if err := os.MkdirAll(caseDir, 0o755); err != nil {
			rt.Fatalf("mkdir: %v", err)
		}

		prefix := rapid.StringMatching(`[a-zA-Z0-9][a-zA-Z0-9._-]{1,12}`).Draw(rt, "prefix")
		rawIdx := rapid.IntRange(0, 8).Draw(rt, "rawIdx")
		rawTot := rapid.IntRange(0, 6).Draw(rt, "rawTot")
		ext := rapid.SampledFrom([]string{".gguf", ".GGUF", ".GgUf"}).Draw(rt, "ext")
		fname := fmt.Sprintf("%s-%05d-of-%05d%s", prefix, rawIdx, rawTot, ext)

		gotPrefix, gotIdx, gotTot, gotOK := ParseGGUFShardFilename(fname)
		wantOK := rawTot >= 2 && rawIdx >= 1 && rawIdx <= rawTot
		if gotOK != wantOK {
			rt.Fatalf("ParseGGUFShardFilename(%q) ok=%v, want %v", fname, gotOK, wantOK)
		}
		if wantOK && (gotPrefix != prefix || gotIdx != rawIdx || gotTot != rawTot) {
			rt.Fatalf("ParseGGUFShardFilename(%q) = (%q,%d,%d), want (%q,%d,%d)",
				fname, gotPrefix, gotIdx, gotTot, prefix, rawIdx, rawTot)
		}

		isShardName := rapid.Bool().Draw(rt, "isShardName")
		total := rapid.IntRange(2, 5).Draw(rt, "total")
		targetIdx := rapid.IntRange(1, total).Draw(rt, "targetIdx")

		present := make(map[int]bool, total)
		allPresent := true
		for i := 1; i <= total; i++ {
			if rapid.Bool().Draw(rt, "present_"+strconv.Itoa(i)) {
				present[i] = true
				p := filepath.Join(caseDir, fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, i, total))
				if err := os.WriteFile(p, []byte("gguf"), 0o644); err != nil {
					rt.Fatalf("write shard %d: %v", i, err)
				}
			} else {
				allPresent = false
			}
		}

		var modelPath string
		if isShardName {
			modelPath = filepath.Join(caseDir, fmt.Sprintf("%s-%05d-of-%05d.gguf", prefix, targetIdx, total))
		} else {
			modelPath = filepath.Join(caseDir, prefix+".gguf")
			if err := os.WriteFile(modelPath, []byte("gguf"), 0o644); err != nil {
				rt.Fatalf("write standalone: %v", err)
			}
		}

		meta := map[string]any{}
		splitNo := int64(0)
		if rapid.Bool().Draw(rt, "hasSplitNo") {
			splitNo = rapid.Int64Range(0, 3).Draw(rt, "splitNo")
			meta["split.no"] = splitNo
		}
		hasSplitCount := rapid.Bool().Draw(rt, "hasSplitCount")
		splitCount := int64(0)
		if hasSplitCount {
			splitCount = rapid.Int64Range(1, 6).Draw(rt, "splitCount")
			meta["split.count"] = splitCount
		}

		gotComplete := HasCompleteGGUFShards(modelPath, meta)
		var wantComplete bool
		if hasSplitCount && splitCount > 1 && splitNo > 0 {
			wantComplete = false
		} else if !isShardName {
			wantComplete = !hasSplitCount || splitCount <= 1
		} else {
			wantComplete = targetIdx == 1 && (!hasSplitCount || splitCount == int64(total)) && allPresent
		}
		if gotComplete != wantComplete {
			rt.Fatalf("HasCompleteGGUFShards(path=%s, isShard=%v, idx=%d/%d, present=%v, meta=%+v) = %v, want %v",
				strings.TrimPrefix(modelPath, caseDir), isShardName, targetIdx, total, present, meta, gotComplete, wantComplete)
		}
	})
}
