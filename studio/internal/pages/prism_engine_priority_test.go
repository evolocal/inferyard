package pages

import (
	"testing"

	"inferyard/studio/internal/core"
)

func TestOrderEnginesWithinTracksAndServiceChoicePreferOfficialLlama(t *testing.T) {
	prism := core.EngineAsset{
		Name:         "llama.cpp · PrismML · b12397",
		Family:       "llama-cpp",
		Version:      "prism-b12397-30256a2",
		Distribution: "PrismML",
		Backend:      "metal",
		IsDefault:    true,
	}
	official := core.EngineAsset{
		Name:         "llama.cpp · b13722",
		Family:       "llama-cpp",
		Version:      "b13722",
		Distribution: "ggml-org",
		Backend:      "metal",
		IsDefault:    true,
	}
	mlx := core.EngineAsset{
		Name:      "mlx-lm · 0.32.2",
		Family:    "mlx-lm",
		Backend:   "metal",
		IsDefault: true,
	}

	ordered := orderEnginesWithinTracks([]core.EngineAsset{prism, mlx, official})
	if len(ordered) != 3 || ordered[0].Name != official.Name || ordered[2].Name != prism.Name {
		t.Fatalf("expected official llama.cpp before PrismML, got %+v", ordered)
	}

	muse := core.ModelAsset{
		Name:         "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf",
		Format:       "gguf",
		Architecture: "muse-glimmer",
		TokenizerPre: "inkling2",
		Available:    true,
	}
	qwen3 := core.ModelAsset{
		Name:         "Qwen3-8B-Q4_K_M.gguf",
		Format:       "gguf",
		Architecture: "qwen3",
		Available:    true,
	}

	if compatibleBenchmarkEngine(muse, prism) {
		t.Fatal("expected Muse-Glimmer-1.5 to reject PrismML for benchmark")
	}
	if !compatibleBenchmarkEngine(muse, official) {
		t.Fatal("expected Muse-Glimmer-1.5 to accept official llama.cpp b13722 for benchmark")
	}

	s := &viewState{
		registry: core.Registry{
			Engines: []core.EngineAsset{prism, official},
			Models:  []core.ModelAsset{qwen3, muse},
		},
		checks: core.EngineCheckOverview{
			Engines: map[string]core.EngineEligibility{
				prism.Name:    {State: core.EngineCheckEligible, Family: "llama-cpp"},
				official.Name: {State: core.EngineCheckEligible, Family: "llama-cpp"},
			},
		},
	}
	// Even if PrismML appears first in options, svcDefEngChoice prefers official llama.cpp.
	got := s.svcDefEngChoice([]selectOpt{svcOpt(prism.Name, prism.Name), svcOpt(official.Name, official.Name)})
	if got != official.Name {
		t.Fatalf("svcDefEngChoice = %q, want %q", got, official.Name)
	}
}
