package core

import (
	"math"
	"slices"
	"testing"

	"inferyard/studio/internal/inferyard"
)

func thinkingEngineRecord(engine string, speed float64) EngineSpeedRecord {
	return EngineSpeedRecord{Engine: engine, TokensPerSecond: speed, Measurement: &inferyard.ModelCatalogEvidence{
		ReasoningMode: "on", Suite: "zh-core", SpeedTPS: &speed, OutputTPS: &speed, Passed: ptr(90), Total: ptr(120),
	}}
}

func TestRankedModelEnginesUsesEvidenceAfterCompatibility(t *testing.T) {
	inventory := []EngineAsset{
		{Name: "prism", Family: "llama-cpp", Distribution: "PrismML", IsDefault: true},
		{Name: "new", Family: "llama-cpp", Version: "b13000", Distribution: "ggml-org"},
		{Name: "unrelated", Family: "omlx"},
		{Name: "pinned", Family: "llama-cpp", Version: "b12000", Distribution: "ggml-org", IsDefault: true},
		{Name: "poly", Family: "polystrata"},
	}
	initial := slices.Clone(inventory)
	model := ModelAsset{Name: "weights.gguf", Format: "gguf", Architecture: "qwen35moe", Available: true}
	check := func(evidence ModelEvidenceSummary, want ...string) {
		t.Helper()
		var got []string
		for _, e := range RankedModelEngines(model, inventory, evidence) {
			got = append(got, e.Name)
		}
		if !slices.Equal(got, want) || !slices.Equal(inventory, initial) {
			t.Fatalf("got %v, want %v, inventory changed=%v", got, want, !slices.Equal(inventory, initial))
		}
	}
	check(ModelEvidenceSummary{}, "pinned", "new", "prism", "poly")
	evidence := ModelEvidenceSummary{
		Best: ptr(thinkingEngineRecord("oMLX", 100)),
		ByEngine: []EngineSpeedRecord{
			thinkingEngineRecord("llama.cpp", 21), thinkingEngineRecord("strata-poly", 42),
		},
	}
	check(evidence, "poly", "pinned", "new", "prism")
	for _, invalid := range []float64{math.Inf(1), math.NaN(), -10, 0, 21} {
		evidence.ByEngine[1] = thinkingEngineRecord("strata-poly", invalid)
		check(evidence, "pinned", "new", "prism", "poly")
	}
	model.Architecture = "qwen4moe"
	check(evidence, "new")
	model.Name = "weights-PQ2_0.gguf"
	check(evidence, "prism")
}

func TestRankedModelEnginesDirectorySourceAndBackend(t *testing.T) {
	model := ModelAsset{Name: "weights", Format: "directory", Available: true, QuantFormat: "mlx"}
	engines := []EngineAsset{
		{Name: "cuda", Family: "vllm", Backend: "cuda", IsDefault: true},
		{Name: "metal", Family: "vllm", Backend: "metal"},
		{Name: "server", Family: "omlx"},
		{Name: "mlx", Family: "mlx-lm"},
	}
	check := func(ev ModelEvidenceSummary, want string) {
		t.Helper()
		got := RankedModelEngines(model, engines, ev)
		if len(got) != 3 || got[0].Name != want || slices.Contains(got, engines[0]) {
			t.Fatalf("got %+v, want %s first and no CUDA", got, want)
		}
	}
	check(ModelEvidenceSummary{}, "mlx")
	model.SourceURL = "https://huggingface.co/example/weights"
	t.Cleanup(func() { SetLiveModelCatalogSnapshot(nil) })
	SetLiveModelCatalogSnapshot(&inferyard.ModelCatalogSnapshot{Families: []inferyard.ModelCatalogFamily{{
		ID: "test-family", Variants: []inferyard.ModelCatalogVariant{{
			ID: "test-metal", Engine: "vllm", Format: "directory", URL: model.SourceURL + "/tree/revision",
		}},
	}}})
	check(ModelEvidenceSummary{}, "metal")
	check(ModelEvidenceSummary{Best: &EngineSpeedRecord{Engine: "oMLX", TokensPerSecond: 32}}, "metal")
	run := thinkingEngineRecord("oMLX", 32)
	check(ModelEvidenceSummary{Best: &run}, "server")
	run.Measurement.ReasoningMode = "off"
	check(ModelEvidenceSummary{Best: &run}, "metal")
}

func TestCatalogVariantModelRespectsDownloadedFormat(t *testing.T) {
	for _, tc := range []struct {
		arch, format, profile, quant, pack, publisher string
		want                                          []string
	}{
		{"Qwen4-MoE", "gguf", "llama-cpp", "Q4_K_M", "", "", []string{"new"}},
		{"Ternary-Bonsai", "gguf", "llama-cpp", "PTQ1_0", "", "", []string{"prism"}},
		{"Ternary-Bonsai", "ninfer", "ninfer", "PTQ1_0", "", "", []string{"ninfer"}},
		{"LFM2-MoE", "gguf", "llama-cpp", "Q4_K_M", "", "", []string{"new", "old", "prism", "poly"}},
		{"Gemma4-MoE", "gguf", "strata-poly", "Q3", "gemma4", "", []string{"poly"}},
		{"Qwen3.8-MoE", "strata_pack", "strata", "IQ3_S", "qwen38", "", []string{"poly"}},
		{"Other", "strata_pack", "strata", "", "", "", []string{"strata"}},
		{"Qwen3", "directory", "mlx-lm", "4-bit", "", "", []string{"mlx", "omlx", "metal"}},
		{"GPT-OSS", "directory", "vllm", "MXFP4-Q8", "", "mlx-community", []string{"mlx", "omlx", "metal"}},
		{"Other", "directory", "vllm", "AWQ", "", "", []string{"metal", "cuda"}},
	} {
		model := CatalogVariantModel(inferyard.ModelCatalogFamily{Architecture: tc.arch}, inferyard.ModelCatalogVariant{
			Format: tc.format, Engine: tc.profile, Quantization: tc.quant, PolystrataFamily: tc.pack, Publisher: tc.publisher,
		})
		var got []string
		for _, eng := range []EngineAsset{
			{Name: "new", Family: "llama-cpp", Version: "b12969"},
			{Name: "old", Family: "llama-cpp", Version: "b12968"},
			{Name: "prism", Family: "llama-cpp", Distribution: "PrismML"},
			{Name: "strata", Family: "strata"}, {Name: "poly", Family: "polystrata"},
			{Name: "mlx", Family: "mlx-lm"}, {Name: "omlx", Family: "omlx"},
			{Name: "metal", Family: "vllm", Backend: "metal"}, {Name: "cuda", Family: "vllm", Backend: "cuda"},
			{Name: "ninfer", Family: "ninfer"},
		} {
			if CompatibleStandaloneEngine(model, eng) {
				got = append(got, eng.Name)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s %s %s: got %v, want %v", tc.arch, tc.format, tc.profile, got, tc.want)
		}
	}
}
