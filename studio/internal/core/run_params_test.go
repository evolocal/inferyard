package core

import (
	"slices"
	"testing"
)

func TestRunParamsNewLlamaAndMLXFieldsRoundtripAndTierInference(t *testing.T) {
	// llama-cpp: aliases parse into structured fields and compose canonically.
	llamaReq := StandaloneStartRequest{
		ContextSize: 8192,
		ExtraArgs:   []string{"--batch-size", "2048", "--ubatch-size=512", "--draft-max", "4", "--flash-attn", "on"},
	}
	lp := ParseRunParams("llama-cpp", llamaReq)
	if lp.BatchSize != "2048" || lp.UBatchSize != "512" || lp.SpecDraftMax != "4" || lp.FlashAttn != "on" || len(lp.ExtraArgs) != 0 {
		t.Fatalf("ParseRunParams llama-cpp = %+v", lp)
	}
	wantLlama := []string{"-fa", "on", "-b", "2048", "-ub", "512", "--spec-draft-n-max", "4"}
	if got := lp.ComposeExtraArgs("llama-cpp"); !slices.Equal(got, wantLlama) {
		t.Fatalf("ComposeExtraArgs llama-cpp = %v, want %v", got, wantLlama)
	}

	// Draft aliases (--draft-n, --draft) also parse cleanly.
	for _, alias := range []string{"--draft-n", "--draft", "--spec-draft-n-max"} {
		parsed := ParseRunParams("llama-cpp", StandaloneStartRequest{ExtraArgs: []string{alias, "8"}})
		if parsed.SpecDraftMax != "8" || len(parsed.ExtraArgs) != 0 {
			t.Fatalf("alias %s parsed = %+v", alias, parsed)
		}
	}

	// mlx-lm: all 5 formal flags + --max-tokens roundtrip via mlxSpecs.
	mlxReq := StandaloneStartRequest{
		ContextSize: 16384,
		ExtraArgs: []string{
			"--max-tokens", "4096",
			"--kv-bits", "8",
			"--kv-group-size=64",
			"--quantized-kv-start", "0",
			"--prefill-step-size", "2048",
			"--max-kv-size", "8192",
		},
	}
	mp := ParseRunParams("mlx-lm", mlxReq)
	if mp.MaxTokens != "4096" || mp.MLXKVBits != "8" || mp.MLXKVGroupSize != "64" ||
		mp.MLXQuantizedKVStart != "0" || mp.MLXPrefillStepSize != "2048" || mp.MLXMaxKVSize != "8192" || len(mp.ExtraArgs) != 0 {
		t.Fatalf("ParseRunParams mlx-lm = %+v", mp)
	}
	wantMLX := []string{
		"--max-tokens", "4096", "--kv-bits", "8", "--kv-group-size", "64",
		"--quantized-kv-start", "0", "--prefill-step-size", "2048", "--max-kv-size", "8192",
	}
	if got := mp.ComposeExtraArgs("mlx-lm"); !slices.Equal(got, wantMLX) {
		t.Fatalf("ComposeExtraArgs mlx-lm = %v, want %v", got, wantMLX)
	}

	// Sentinel "off" on MLXKVBits must never emit --kv-bits off.
	offParams := RunParams{MLXKVBits: "off", MLXPrefillStepSize: "1024"}
	if got := offParams.ComposeExtraArgs("mlx-lm"); !slices.Equal(got, []string{"--prefill-step-size", "1024"}) {
		t.Fatalf("ComposeExtraArgs mlx_kv_bits=off = %v", got)
	}

	// DropShadowedFlags drops each MLX field cleanly, not just --max-tokens.
	dropped := RunParams{ExtraArgs: []string{"--kv-bits", "8", "--kv-group-size", "64", "--keep", "1"}}.
		DropShadowedFlags("mlx-lm", RunParamMLXKVBits, RunParamMLXKVGroupSize)
	if !slices.Equal(dropped.ExtraArgs, []string{"--keep", "1"}) {
		t.Fatalf("DropShadowedFlags mlx-lm = %v", dropped.ExtraArgs)
	}

	// InferRunParamsTier must classify any of the 8 new fields as custom (never balanced).
	customCases := []struct {
		family string
		p      RunParams
	}{
		{"llama-cpp", RunParams{BatchSize: "1024"}},
		{"llama-cpp", RunParams{UBatchSize: "512"}},
		{"llama-cpp", RunParams{SpecDraftMax: "4"}},
		{"mlx-lm", RunParams{MLXKVBits: "8"}},
		{"mlx-lm", RunParams{MLXKVGroupSize: "64"}},
		{"mlx-lm", RunParams{MLXQuantizedKVStart: "0"}},
		{"mlx-lm", RunParams{MLXPrefillStepSize: "1024"}},
		{"mlx-lm", RunParams{MLXMaxKVSize: "8192"}},
	}
	for _, tc := range customCases {
		if got := InferRunParamsTier(tc.family, tc.p); got != RunParamsTierCustom {
			t.Fatalf("InferRunParamsTier(%q, %+v) = %q, want %q", tc.family, tc.p, got, RunParamsTierCustom)
		}
	}
	if got := InferRunParamsTier("mlx-lm", RunParams{}); got != RunParamsTierBalanced {
		t.Fatalf("empty mlx-lm RunParams tier = %q, want balanced", got)
	}

	// MergeExtraFlags deduplicates new llama-cpp and mlx-lm flags.
	mergedMLX := MergeExtraFlags("mlx-lm",
		[]string{"mlx_server.py", "--kv-bits", "8", "--prefill-step-size", "512"},
		[]string{"--kv-bits=4", "--prefill-step-size", "2048", "--kv-group-size", "32"},
	)
	if !slices.Equal(mergedMLX, []string{"mlx_server.py", "--kv-bits", "4", "--prefill-step-size", "2048", "--kv-group-size", "32"}) {
		t.Fatalf("MergeExtraFlags mlx-lm = %v", mergedMLX)
	}
	mergedLlama := MergeExtraFlags("llama-cpp",
		[]string{"-b", "512", "-ub", "256", "--draft", "2"},
		[]string{"--batch-size", "1024", "--ubatch-size", "512", "--draft-n=8"},
	)
	if !slices.Equal(mergedLlama, []string{"-b", "1024", "-ub", "512", "--spec-draft-n-max", "8"}) {
		t.Fatalf("MergeExtraFlags llama-cpp = %v", mergedLlama)
	}

	// ParseDrawerRunParams leaves sweep-only flags untouched in ExtraArgs.
	drawer := ParseDrawerRunParams("llama-cpp", StandaloneStartRequest{ExtraArgs: []string{"-b", "1024", "-fa", "on"}})
	if drawer.FlashAttn != "on" || drawer.BatchSize != "" || !slices.Equal(drawer.ExtraArgs, []string{"-b", "1024"}) {
		t.Fatalf("ParseDrawerRunParams should preserve sweep-only flags in ExtraArgs: %+v", drawer)
	}
}
