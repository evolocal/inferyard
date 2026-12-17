package catalog

import (
	"math"
	"testing"
)

func TestModelKVArchComplete(t *testing.T) {
	if !(ModelKVArch{BlockCount: 32, KVHeadCount: 8, HeadDim: 128}).Complete() {
		t.Fatal("expected all-positive arch to be complete")
	}
	if !(ModelKVArch{KVElementsPerToken: 6144}).Complete() {
		t.Fatal("expected KVElementsPerToken-only arch to be complete")
	}
	for _, arch := range []ModelKVArch{
		{},
		{BlockCount: 0, KVHeadCount: 8, HeadDim: 128},
		{BlockCount: 32, KVHeadCount: 0, HeadDim: 128},
		{BlockCount: 32, KVHeadCount: 8, HeadDim: 0},
		{BlockCount: -1, KVHeadCount: 8, HeadDim: 128},
		{KVElementsPerToken: -1},
	} {
		if arch.Complete() {
			t.Fatalf("expected incomplete arch for %+v", arch)
		}
	}
}

func TestEstimateModelWeightsAndKVGBWithArch(t *testing.T) {
	// Qwen3-32B: 64 layers, 8 KV heads, 128 head_dim, 32768 ctx -> 2*64*8*128*32768*2 = 8.00 GiB.
	qwen32B := ModelKVArch{BlockCount: 64, KVHeadCount: 8, HeadDim: 128}
	w, kv := EstimateModelWeightsAndKVGBWithArch(20.0, 32768, 1.0, qwen32B)
	if w != 23.0 || kv != 8.0 {
		t.Fatalf("Qwen3-32B 32K FP16 = (%.2f, %.2f), want (23.00, 8.00)", w, kv)
	}

	// Same model with mlx-lm --kv-bits 4 (factor 0.28) -> 8.0 * 0.28 = 2.24 GiB.
	_, kv4 := EstimateModelWeightsAndKVGBWithArch(20.0, 32768, 0.28, qwen32B)
	if kv4 != 2.24 {
		t.Fatalf("Qwen3-32B 32K kvFactor=0.28 = %.2f, want 2.24", kv4)
	}

	// Llama-3-8B at 131072 ctx: 32 layers, 8 KV heads, 128 dim -> 16.00 GiB (much higher than heuristic).
	llama8B := ModelKVArch{BlockCount: 32, KVHeadCount: 8, HeadDim: 128}
	_, kv128k := EstimateModelWeightsAndKVGBWithArch(4.6, 131072, 1.0, llama8B)
	if kv128k != 16.0 {
		t.Fatalf("Llama-3-8B 128K = %.2f, want 16.00", kv128k)
	}

	// Incomplete arch falls back identically to legacy EstimateModelWeightsAndKVGB.
	sizeBytes := int64(10 * GiB)
	legacyW, legacyKV, legacyTotal, legacyOK := EstimateModelWeightsAndKVGB(sizeBytes, 32768, 0.55)
	archW, archKV, archTotal, archOK := EstimateModelMemoryWithArch(sizeBytes, 32768, 0.55, ModelKVArch{BlockCount: 32})
	if !legacyOK || !archOK || archW != legacyW || archKV != legacyKV || archTotal != legacyTotal {
		t.Fatalf("incomplete fallback mismatch: got (%.2f,%.2f,%.2f,%v), want (%.2f,%.2f,%.2f,%v)",
			archW, archKV, archTotal, archOK, legacyW, legacyKV, legacyTotal, legacyOK)
	}

	// Non-positive contextSize falls back to legacy default 4096 heuristic even with complete arch.
	defW, defKV := EstimateModelWeightsAndKVGBWithArch(10.0, 0, 1.0, qwen32B)
	leg0W, leg0KV, _, _ := EstimateModelWeightsAndKVGB(10*GiB, 0, 1.0)
	if defW != leg0W || defKV != leg0KV {
		t.Fatalf("contextSize<=0 fallback = (%.2f, %.2f), want (%.2f, %.2f)", defW, defKV, leg0W, leg0KV)
	}

	// Non-positive modelGB returns (0, 0).
	if zW, zKV := EstimateModelWeightsAndKVGBWithArch(0, 8192, 1.0, qwen32B); zW != 0 || zKV != 0 {
		t.Fatalf("modelGB<=0 = (%.2f, %.2f), want (0, 0)", zW, zKV)
	}

	// Hybrid model (Qwen3.5-0.8B: 24 total layers, 6 full_attention layers * 2 KV heads * 2 * 256 = 6144 elems/tok).
	// KVElementsPerToken takes precedence over BlockCount*KVHeadCount*HeadDim (which would overestimate 4x).
	qwen35Hybrid := ModelKVArch{BlockCount: 24, KVHeadCount: 2, HeadDim: 256, KVElementsPerToken: 6144}
	_, kv32k := EstimateModelWeightsAndKVGBWithArch(0.8, 32768, 1.0, qwen35Hybrid)
	if kv32k != 0.38 {
		t.Fatalf("Qwen3.5-0.8B 32K FP16 KV = %.2f, want 0.38 (roundMemoryGB(0.375))", kv32k)
	}
	_, kv64k := EstimateModelWeightsAndKVGBWithArch(0.8, 65536, 1.0, qwen35Hybrid)
	if kv64k != 0.75 {
		t.Fatalf("Qwen3.5-0.8B 64K FP16 KV = %.2f, want 0.75", kv64k)
	}
}

func TestExtraArgsKVFactorMLXLMKVBits(t *testing.T) {
	cases := []struct {
		name   string
		family string
		args   []string
		want   float64
	}{
		{name: "mlx default", family: "mlx-lm", args: nil, want: 1.0},
		{name: "mlx unrelated flags", family: "mlx-lm", args: []string{"--max-tokens", "2048"}, want: 1.0},
		{name: "mlx kv-bits 4 split", family: "mlx-lm", args: []string{"--kv-bits", "4"}, want: 0.28},
		{name: "mlx kv-bits=4 inline", family: "mlx-lm", args: []string{"--kv-bits=4"}, want: 0.28},
		{name: "mlx kv-bits 8 split", family: "mlx-lm", args: []string{"--kv-bits", "8"}, want: 0.55},
		{name: "mlx kv-bits=8 inline", family: "mlx-lm", args: []string{"--kv-bits=8"}, want: 0.55},
		{name: "mlx kv-bits last wins", family: "mlx-lm", args: []string{"--kv-bits", "4", "--kv-bits=8"}, want: 0.55},
		{name: "mlx kv-bits unsupported value", family: "mlx-lm", args: []string{"--kv-bits", "16"}, want: 1.0},
		{name: "mlx kv-bits missing value", family: "mlx-lm", args: []string{"--kv-bits"}, want: 1.0},
		{name: "vllm ignores mlx kv-bits", family: "vllm", args: []string{"--kv-bits", "4"}, want: 1.0},
		{name: "llama-cpp ignores mlx kv-bits", family: "llama-cpp", args: []string{"--kv-bits=4"}, want: 1.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtraArgsKVFactor(tc.family, tc.args)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("ExtraArgsKVFactor(%q, %v) = %v, want %v", tc.family, tc.args, got, tc.want)
			}
		})
	}
}
