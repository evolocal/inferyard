package tuning

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestClassifyArgsAllFamilies(t *testing.T) {
	tests := []struct {
		name       string
		family     string
		args       []string
		wantLossy  bool
		wantReason []string
	}{
		{
			name:      "llama-cpp lossless f16 bf16 f32 case-insensitive",
			family:    "llama-cpp",
			args:      []string{"-ctk", "F16", "--cache-type-v=BF16"},
			wantLossy: false,
		},
		{
			name:       "llama-cpp quantized k and v mixed syntax",
			family:     "llama-cpp",
			args:       []string{"--cache-type-v", "Q4_0", "-ctk=q8_0"},
			wantLossy:  true,
			wantReason: []string{"kv_cache_quantized:k=q8_0", "kv_cache_quantized:v=q4_0"},
		},
		{
			name:      "llama family alias repeated flag last lossless wins",
			family:    "llama",
			args:      []string{"-ctk", "q8_0", "--cache-type-k=f16", "-ctv", "q4_0", "--cache-type-v", "f32"},
			wantLossy: false,
		},
		{
			name:       "llama-cpp repeated flag last lossy wins",
			family:     "llama-cpp",
			args:       []string{"-ctk=f16", "--cache-type-k", "Q8_0"},
			wantLossy:  true,
			wantReason: []string{"kv_cache_quantized:k=q8_0"},
		},
		{
			name:      "vllm lossless auto and bfloat16",
			family:    "vllm",
			args:      []string{"--kv-cache-dtype", "fp8", "--kv-cache-dtype=bfloat16"},
			wantLossy: false,
		},
		{
			name:       "vllm fp8_e4m3 lossy",
			family:     "vllm",
			args:       []string{"--kv-cache-dtype", "FP8_E4M3"},
			wantLossy:  true,
			wantReason: []string{"kv_cache_quantized:fp8_e4m3"},
		},
		{
			name:       "vllm fp8_e5m2 inline syntax lossy",
			family:     "vllm",
			args:       []string{"--kv-cache-dtype=fp8_e5m2"},
			wantLossy:  true,
			wantReason: []string{"kv_cache_quantized:fp8_e5m2"},
		},
		{
			name:      "mlx-lm without kv-bits lossless",
			family:    "mlx-lm",
			args:      []string{"--prefill-step-size", "1024"},
			wantLossy: false,
		},
		{
			name:       "mlx-lm kv-bits last wins",
			family:     "mlx-lm",
			args:       []string{"--kv-bits", "4", "--kv-bits=8"},
			wantLossy:  true,
			wantReason: []string{"mlx_kv_bits:8"},
		},
		{
			name:      "ninfer lossless fp16",
			family:    "ninfer",
			args:      []string{"--kv-dtype=FP16"},
			wantLossy: false,
		},
		{
			name:       "ninfer int8 lossy",
			family:     "ninfer",
			args:       []string{"--kv-dtype", "INT8"},
			wantLossy:  true,
			wantReason: []string{"kv_cache_quantized:int8"},
		},
		{
			name:      "unknown family stays lossless",
			family:    "omlx",
			args:      []string{"--kv-bits", "4", "-ctk", "q8_0"},
			wantLossy: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyArgs(tc.family, tc.args)
			if got.Lossy != tc.wantLossy {
				t.Fatalf("ClassifyArgs(%q, %v).Lossy = %v, want %v (reasons=%v)", tc.family, tc.args, got.Lossy, tc.wantLossy, got.Reasons)
			}
			if !slices.Equal(got.Reasons, tc.wantReason) {
				t.Fatalf("ClassifyArgs(%q, %v).Reasons = %v, want %v", tc.family, tc.args, got.Reasons, tc.wantReason)
			}
		})
	}
}

func TestClassifyObservedFlatAndStartupPayload(t *testing.T) {
	t.Run("llama-cpp deduplicates arg and observed and merges both axes", func(t *testing.T) {
		got := ClassifyObserved(
			"llama-cpp",
			[]string{"-ctk", "q8_0"},
			map[string]any{
				"kv_cache_type_k": "q8_0",
				"kv_cache_type_v": "q4_0",
			},
		)
		want := []string{"kv_cache_quantized:k=q8_0", "kv_cache_quantized:v=q4_0"}
		if !got.Lossy || !slices.Equal(got.Reasons, want) {
			t.Fatalf("got = %+v, want lossy=true reasons=%v", got, want)
		}
	})

	t.Run("llama-cpp ignores unverified nil observed entry in startup-parameters payload", func(t *testing.T) {
		got := ClassifyObserved(
			"llama-cpp",
			nil,
			map[string]any{
				"definition": "startup-parameters.v1",
				"parameters": map[string]any{
					"kv_cache_type_k": map[string]any{
						"requested": "q8_0",
						"observed":  nil,
						"status":    "unverified",
					},
					"kv_cache_type_v": map[string]any{
						"requested": "f16",
						"observed":  "f16",
						"status":    "verified",
					},
				},
			},
		)
		if got.Lossy || len(got.Reasons) != 0 {
			t.Fatalf("unverified nil observed should not trigger lossy, got %+v", got)
		}
	})

	t.Run("vllm observed fp8_e4m3 in nested startup parameters", func(t *testing.T) {
		got := ClassifyObserved(
			"vllm",
			nil,
			map[string]any{
				"kv_cache_dtype": map[string]any{
					"observed": "fp8_e4m3",
					"status":   "observed",
				},
			},
		)
		want := []string{"kv_cache_quantized:fp8_e4m3"}
		if !got.Lossy || !slices.Equal(got.Reasons, want) {
			t.Fatalf("got = %+v, want lossy=true reasons=%v", got, want)
		}
	})

	t.Run("vllm observed lossless float16", func(t *testing.T) {
		got := ClassifyObserved("vllm", nil, map[string]any{"kv_cache_dtype": "float16"})
		if got.Lossy || len(got.Reasons) != 0 {
			t.Fatalf("got = %+v, want lossless", got)
		}
	})

	t.Run("mlx-lm observed numeric kv_bits from JSON decoding", func(t *testing.T) {
		got := ClassifyObserved("mlx-lm", nil, map[string]any{"kv_bits": float64(4)})
		want := []string{"mlx_kv_bits:4"}
		if !got.Lossy || !slices.Equal(got.Reasons, want) {
			t.Fatalf("got = %+v, want lossy=true reasons=%v", got, want)
		}

		gotNum := ClassifyObserved("mlx-lm", nil, map[string]any{"kv_bits": json.Number("8")})
		if !gotNum.Lossy || !slices.Equal(gotNum.Reasons, []string{"mlx_kv_bits:8"}) {
			t.Fatalf("got = %+v, want mlx_kv_bits:8", gotNum)
		}
	})

	t.Run("ninfer observed int4 and lossless bf16", func(t *testing.T) {
		lossy := ClassifyObserved("ninfer", nil, map[string]any{"kv_dtype": "int4"})
		if !lossy.Lossy || !slices.Equal(lossy.Reasons, []string{"kv_cache_quantized:int4"}) {
			t.Fatalf("got = %+v, want kv_cache_quantized:int4", lossy)
		}
		lossless := ClassifyObserved("ninfer", nil, map[string]any{"kv_dtype": "bf16"})
		if lossless.Lossy || len(lossless.Reasons) != 0 {
			t.Fatalf("got = %+v, want lossless", lossless)
		}
	})
}
