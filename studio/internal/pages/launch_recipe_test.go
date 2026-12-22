package pages

import (
	"testing"

	"inferyard/studio/internal/core"
)

func TestDeepLinkLaunchPrefillsSearchAndHandoffsWhenModelArrives(t *testing.T) {
	s := &viewState{
		ctx: t.Context(),
		navigationViewState: navigationViewState{
			selected: "overview",
		},
		assetsViewState: assetsViewState{
			registry: core.Registry{
				Engines: []core.EngineAsset{{Name: "llama-cpp-b5000", Family: "llama-cpp"}},
			},
		},
	}

	// 1. Model missing: navigates to Models -> Downloadable, fills catalogQuery, and stores pending recipe.
	s.handleLaunchDeepLink("inferyard://launch?artifact_id=model-qwen3-0.6b-q8&title=Qwen3-0.6B&engine=llama-cpp&context_size=16384&gpu_layers=99&arg=-fa&arg=on")
	if s.selected != "models" || s.modelsTab != modelsTabDownloadable {
		t.Fatalf("expected models downloadable tab, got page=%q tab=%d", s.selected, s.modelsTab)
	}
	if s.modelLibrary.catalogQuery != "Qwen3-0.6B" {
		t.Fatalf("expected catalogQuery=Qwen3-0.6B, got %q", s.modelLibrary.catalogQuery)
	}
	if s.community.pendingLaunchRecipe == nil || s.community.pendingLaunchRecipe.ContextSize != 16384 {
		t.Fatalf("expected pendingLaunchRecipe to be saved, got %+v", s.community.pendingLaunchRecipe)
	}

	// 2. Installing a different format/quant (MLX 4-bit) must NOT falsely trigger the pending GGUF Q8 recipe.
	s.registry.Models = []core.ModelAsset{{Name: "Qwen3-0.6B-4bit", Format: "directory", Path: "/models/Qwen3-0.6B-4bit"}}
	if s.consumePendingDeepLinkRecipeIfReady() {
		t.Fatal("expected unrelated MLX 4-bit directory model NOT to satisfy GGUF Q8 catalog artifact")
	}

	// 3. Once the matching catalog GGUF Q8 model is installed, consuming pending recipe opens Services params drawer with exact args.
	s.registry.Models = append(s.registry.Models, core.ModelAsset{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Path: "/models/Qwen3-0.6B-Q8_0.gguf"})
	if !s.consumePendingDeepLinkRecipeIfReady() {
		t.Fatal("expected pending recipe to be consumed after model installation")
	}
	if s.selected != "services" || !s.serviceParams.open {
		t.Fatalf("expected services page with params drawer open, got page=%q open=%v", s.selected, s.serviceParams.open)
	}
	if s.serviceParams.model != "Qwen3-0.6B-Q8_0.gguf" || s.serviceParams.engine != "llama-cpp-b5000" {
		t.Fatalf("unexpected prefilled model/engine: model=%q engine=%q", s.serviceParams.model, s.serviceParams.engine)
	}
	if s.serviceParams.contextPreset != "16384" && s.serviceParams.customContext != "16384" {
		t.Fatalf("unexpected prefilled context: preset=%q custom=%q", s.serviceParams.contextPreset, s.serviceParams.customContext)
	}
	if !s.serviceParams.flashAttn {
		t.Fatal("expected flashAttn to be enabled from -fa on")
	}
	if s.community.pendingLaunchRecipe != nil {
		t.Fatal("expected pendingLaunchRecipe to be cleared after consumption")
	}
}
