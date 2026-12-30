package pages

import (
	"slices"
	"testing"

	"inferyard/internal/community"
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

	s.registry.Models = []core.ModelAsset{{Name: "Qwen3-0.6B-4bit", Format: "directory", Path: "/models/Qwen3-0.6B-4bit"}}
	if s.consumePendingDeepLinkRecipeIfReady() {
		t.Fatal("expected unrelated MLX 4-bit directory model NOT to satisfy GGUF Q8 catalog artifact")
	}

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

func TestDeepLinkLaunchStrataOverlayAndDrawerClear(t *testing.T) {
	s := newRegistryState("overview",
		[]core.EngineAsset{{Name: "strata-v0.2.40", Family: "strata", Backend: "metal"}},
		[]core.ModelAsset{{Name: "qwen4-35b-a3b-strata", Format: "strata_pack", Available: true, Path: "/models/qwen4/strata-qwen4.json"}},
	)
	s.handleLaunchDeepLink("inferyard://launch?artifact_id=qwen4-35b-a3b-strata&engine=strata&context_size=32768&arg=--kv-grow&arg=--prefill&arg=8192&env=STRATA_CUDA_GRAPHS%3D1&req_param=draft_len%3D4&tune_source=strata_auto&tune_class=placement&tune_mode=quick")
	if s.selected != "services" || !s.serviceParams.open {
		t.Fatalf("expected services page with params drawer open, got page=%q open=%v", s.selected, s.serviceParams.open)
	}
	ov := s.serviceParams.strataTuning
	if ov == nil || ov.Source != "strata_auto" || ov.AnswerClass != "placement" || ov.Mode != "quick" {
		t.Fatalf("unexpected strata tuning provenance: %+v", ov)
	}
	if ov.Args["--kv-grow"] != true || ov.Args["--prefill"] != int64(8192) || ov.Env["STRATA_CUDA_GRAPHS"] != "1" || ov.PerRequest["draft_len"] != int64(4) {
		t.Fatalf("unexpected strata tuning payload: %+v", ov)
	}
	if s.serviceParams.extraArgsText != "" {
		t.Fatalf("expected Strata engine flags moved into StrataTuning rather than extraArgsText, got %q", s.serviceParams.extraArgsText)
	}

	tt := t3Render(t, func() { s.serviceParamsDrawer() }, 1200, 1200)
	requireTexts(t, tt, tr("services.params.strata_tuning.title"), tr("sweep.strata.answer.placement"), "--kv-grow", "--prefill=8192", "STRATA_CUDA_GRAPHS=1", "draft_len=4")
	click(t, tt, tr("services.params.strata_tuning.clear"))
	if s.serviceParams.strataTuning != nil {
		t.Fatalf("expected Clear Tuning to clear serviceParams.strataTuning, got %+v", s.serviceParams.strataTuning)
	}

	s.handleLaunchDeepLink("inferyard://launch?artifact_id=qwen4-35b-a3b-strata&engine=strata&context_size=32768&arg=--prefill&arg=4096")
	plain := s.serviceParams.strataTuning
	if plain == nil || plain.Source != "" || plain.Args["--prefill"] != int64(4096) {
		t.Fatalf("expected untuned Strata deep link to keep empty Source and --prefill=4096, got %+v", plain)
	}
}

func TestDeepLinkLaunchSplashHydratesDrawerControlsNotStrataOverlay(t *testing.T) {
	s := newRegistryState("overview",
		[]core.EngineAsset{{Name: "Splash · 1.9.1", Family: "splash", Backend: "metal", Path: "/engines/splash-1.9.1/splash"}},
		[]core.ModelAsset{{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-8B-Q4_K_M.gguf"}},
	)
	s.handleLaunchDeepLink("inferyard://launch?artifact_id=Qwen3-8B-Q4_K_M.gguf&engine=splash&context_size=16384&arg=--kv-format&arg=bf16&arg=--state-format&arg=bf16&arg=--disable-ane&arg=--ple-memory&arg=off&tune_source=splash_auto&tune_class=placement&tune_mode=quick")
	if s.selected != "services" || !s.serviceParams.open {
		t.Fatalf("expected services page with params drawer open, got page=%q open=%v", s.selected, s.serviceParams.open)
	}
	if s.serviceParams.strataTuning != nil {
		t.Fatalf("expected Splash deep link NOT to populate strataTuning overlay, got %+v", s.serviceParams.strataTuning)
	}
	if s.serviceParams.engine != "Splash · 1.9.1" || s.serviceParams.model != "Qwen3-8B-Q4_K_M.gguf" {
		t.Fatalf("unexpected prefilled Splash engine/model: engine=%q model=%q", s.serviceParams.engine, s.serviceParams.model)
	}
	if s.serviceParams.contextPreset != "16384" && s.serviceParams.customContext != "16384" {
		t.Fatalf("unexpected prefilled context: preset=%q custom=%q", s.serviceParams.contextPreset, s.serviceParams.customContext)
	}
	if s.serviceParams.splashKVFormat != "bf16" || s.serviceParams.splashStateFormat != "bf16" || !s.serviceParams.splashDisableANE {
		t.Fatalf("expected Splash drawer controls hydrated from ExtraArgs, got kv=%q state=%q disableANE=%v",
			s.serviceParams.splashKVFormat, s.serviceParams.splashStateFormat, s.serviceParams.splashDisableANE)
	}
	if s.serviceParams.extraArgsText != "--ple-memory off" {
		t.Fatalf("expected non-drawer Splash flag preserved in extraArgsText, got %q", s.serviceParams.extraArgsText)
	}
}

func TestDeepLinkLaunchMultiEngineCLIAutoTuneHydratesDrawerNotStrataOverlay(t *testing.T) {
	t.Run("llama_cpp_auto", func(t *testing.T) {
		s := newRegistryState("overview",
			[]core.EngineAsset{{Name: "llama.cpp · b5000", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama/llama-server"}},
			[]core.ModelAsset{{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-8B-Q4_K_M.gguf"}},
		)
		s.handleLaunchDeepLink("inferyard://launch?artifact_id=Qwen3-8B-Q4_K_M.gguf&engine=llama-cpp&context_size=16384&gpu_layers=99&threads=8&arg=-fa&arg=on&arg=-ctk&arg=q8_0&arg=-ctv&arg=q8_0&arg=-b&arg=2048&tune_source=llama_cpp_auto&tune_class=quality&tune_mode=quick")
		if s.selected != "services" || !s.serviceParams.open {
			t.Fatalf("expected services page with params drawer open, got page=%q open=%v", s.selected, s.serviceParams.open)
		}
		if s.serviceParams.strataTuning != nil {
			t.Fatalf("expected llama_cpp_auto deep link NOT to populate strataTuning, got %+v", s.serviceParams.strataTuning)
		}
		if s.serviceParams.gpuLayersText != "99" || s.serviceParams.threadsText != "8" || !s.serviceParams.flashAttn || s.serviceParams.kvCacheType != "q8_0" || s.serviceParams.extraArgsText != "-b 2048" {
			t.Fatalf("unexpected llama-cpp drawer hydration: ngl=%q thr=%q fa=%v kv=%q extra=%q",
				s.serviceParams.gpuLayersText, s.serviceParams.threadsText, s.serviceParams.flashAttn, s.serviceParams.kvCacheType, s.serviceParams.extraArgsText)
		}
	})

	t.Run("mlx_lm_auto", func(t *testing.T) {
		s := newRegistryState("overview",
			[]core.EngineAsset{{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Path: "/engines/mlx-lm/installation.json"}},
			[]core.ModelAsset{{Name: "Qwen3-8B-MLX", Format: "directory", QuantFormat: "mlx", Available: true, Path: "/models/Qwen3-8B-MLX"}},
		)
		s.handleLaunchDeepLink("inferyard://launch?artifact_id=Qwen3-8B-MLX&engine=mlx-lm&context_size=32768&formal=1&arg=--prefill-step-size&arg=2048&arg=--kv-bits&arg=8&tune_source=mlx_lm_auto&tune_class=quality&tune_mode=quick")
		if s.selected != "services" || !s.serviceParams.open {
			t.Fatalf("expected services page with params drawer open, got page=%q open=%v", s.selected, s.serviceParams.open)
		}
		if s.serviceParams.strataTuning != nil {
			t.Fatalf("expected mlx_lm_auto deep link NOT to populate strataTuning, got %+v", s.serviceParams.strataTuning)
		}
		if !s.serviceParams.formal || (s.serviceParams.contextPreset != "32768" && s.serviceParams.customContext != "32768") || s.serviceParams.extraArgsText != "--prefill-step-size 2048 --kv-bits 8" {
			t.Fatalf("unexpected mlx-lm drawer hydration: formal=%v ctx=%q/%q extra=%q",
				s.serviceParams.formal, s.serviceParams.contextPreset, s.serviceParams.customContext, s.serviceParams.extraArgsText)
		}
	})

	t.Run("vllm_auto", func(t *testing.T) {
		s := newRegistryState("overview",
			[]core.EngineAsset{{Name: "vLLM · 0.8.5", Family: "vllm", Backend: "cuda", Path: "/engines/vllm/installation.json"}},
			[]core.ModelAsset{{Name: "Qwen3-8B-HF", Format: "directory", Available: true, Path: "/models/Qwen3-8B-HF"}},
		)
		s.handleLaunchDeepLink("inferyard://launch?artifact_id=Qwen3-8B-HF&engine=vllm&context_size=16384&arg=--gpu-memory-utilization&arg=0.90&arg=--kv-cache-dtype&arg=fp8&arg=--enable-chunked-prefill&tune_source=vllm_auto&tune_class=quality&tune_mode=thorough")
		if s.selected != "services" || !s.serviceParams.open {
			t.Fatalf("expected services page with params drawer open, got page=%q open=%v", s.selected, s.serviceParams.open)
		}
		if s.serviceParams.strataTuning != nil {
			t.Fatalf("expected vllm_auto deep link NOT to populate strataTuning, got %+v", s.serviceParams.strataTuning)
		}
		if s.serviceParams.vllmMemUtil != "0.90" || s.serviceParams.vllmKVDtype != "fp8" || s.serviceParams.extraArgsText != "--enable-chunked-prefill" {
			t.Fatalf("unexpected vLLM drawer hydration: mem=%q kv=%q extra=%q",
				s.serviceParams.vllmMemUtil, s.serviceParams.vllmKVDtype, s.serviceParams.extraArgsText)
		}
	})
}

func TestDeepLinkAndLeaderboardMemoryOverridePropagation(t *testing.T) {
	s := &viewState{
		ctx:                 t.Context(),
		navigationViewState: navigationViewState{selected: "overview"},
		assetsViewState: assetsViewState{
			registry: core.Registry{
				Engines: []core.EngineAsset{{Name: "llama-cpp-b5000", Family: "llama-cpp"}},
			},
		},
	}

	s.handleLaunchDeepLink("inferyard://launch?artifact_id=missing-big-model&engine=llama-cpp&context_size=16384&memory_override=1")
	if s.community.pendingLaunchRecipe == nil || !s.community.pendingLaunchRecipe.MemoryOverride {
		t.Fatalf("expected pendingLaunchRecipe.MemoryOverride=true, got %+v", s.community.pendingLaunchRecipe)
	}

	model := core.ModelAsset{Name: "big-model.gguf", Format: "gguf", Path: "/models/big-model.gguf"}
	_, req := s.buildLaunchRecipePresetAndRequest(model, "llama-cpp-b5000", "llama-cpp", *s.community.pendingLaunchRecipe)
	if !req.ForceMemoryOverride {
		t.Fatalf("expected StandaloneStartRequest.ForceMemoryOverride=true, got %+v", req)
	}

	chips := launchConfigSummaryChips(&community.LaunchConfig{MemoryOverride: true}, nil)
	if !slices.Contains(chips, tr("reports.detail.memory_override_badge")) {
		t.Fatalf("expected localized memory override chip %q, got %v", tr("reports.detail.memory_override_badge"), chips)
	}

	s.launchFromLeaderboardRow(leaderboardRow{
		ArtifactID:   "missing-row-model",
		Engine:       "llama-cpp",
		LaunchConfig: &community.LaunchConfig{MemoryOverride: true},
	})
	if s.community.pendingLaunchRecipe == nil || !s.community.pendingLaunchRecipe.MemoryOverride {
		t.Fatalf("expected launchFromLeaderboardRow to propagate MemoryOverride, got %+v", s.community.pendingLaunchRecipe)
	}
}
