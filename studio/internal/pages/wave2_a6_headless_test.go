package pages

import (
	"slices"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestBenchmarkDeepLinkHandlingAndResume(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	t.Run("missing_model_then_resume_to_benchmarks", func(t *testing.T) {
		s := readyState("overview")
		s.ctx = t.Context()
		s.registry.Engines = []core.EngineAsset{{Name: "llama-cpp-b5000", Family: "llama-cpp", Backend: "metal"}}
		s.checks = eligibleChecks(s.registry.Engines...)
		s.progress = &inferyard.WorkspaceProgress{
			NextAction: "prepare_candidate",
			Bundles: []inferyard.BundleProgress{
				{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"},
				{Bundle: inferyard.DefaultBundleOSOps, Phase: "candidate_missing"},
				{Bundle: inferyard.DefaultBundleVision, Phase: "candidate_missing"},
			},
		}

		s.handleLaunchDeepLink("inferyard://benchmark?artifact_id=model-qwen3-0.6b-q8&title=Qwen3-0.6B&engine=llama-cpp&suite=zh-os-ops&reasoning_mode=on&memory_override=1")
		if s.selected != "models" || s.modelsTab != modelsTabDownloadable {
			t.Fatalf("expected models downloadable tab, got page=%q tab=%d", s.selected, s.modelsTab)
		}
		if s.modelLibrary.catalogQuery != "Qwen3-0.6B" {
			t.Fatalf("expected catalogQuery=Qwen3-0.6B, got %q", s.modelLibrary.catalogQuery)
		}
		if s.pendingBenchmarkRecipe == nil || s.pendingBenchmarkRecipe.Suite != "zh-os-ops" {
			t.Fatalf("expected pendingBenchmarkRecipe saved, got %+v", s.pendingBenchmarkRecipe)
		}

		s.registry.Models = []core.ModelAsset{{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-0.6B-Q8_0.gguf"}}
		if !s.consumePendingDeepLinkRecipeIfReady() {
			t.Fatal("expected pending benchmark deep link to be consumed on model arrival")
		}
		if s.selected != "benchmarks" || s.model != "Qwen3-0.6B-Q8_0.gguf" || s.engine != "llama-cpp-b5000" {
			t.Fatalf("unexpected benchmark selection: page=%q model=%q engine=%q", s.selected, s.model, s.engine)
		}
		if checked := s.checkedBundles(); !slices.Equal(checked, []string{inferyard.DefaultBundleOSOps}) {
			t.Fatalf("expected only zh-os-ops checked, got %v", checked)
		}
		if s.effectiveReasoningMode() != core.ReasoningModeOn {
			t.Fatalf("expected reasoning mode on, got %q", s.effectiveReasoningMode())
		}
		if !s.benchForceMemoryOverride {
			t.Fatal("expected benchForceMemoryOverride=true from memory_override=1")
		}
		if s.pendingBenchmarkRecipe != nil {
			t.Fatal("expected pendingBenchmarkRecipe cleared after consumption")
		}
	})

	t.Run("agent_interaction_suite_and_security_block", func(t *testing.T) {
		s := newRegistryState("overview",
			[]core.EngineAsset{{Name: "llama-cpp-b5000", Family: "llama-cpp", Backend: "metal"}},
			[]core.ModelAsset{{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-8B-Q4_K_M.gguf"}},
		)
		s.checks = eligibleChecks(s.registry.Engines...)

		s.handleLaunchDeepLink("inferyard://benchmark?artifact_id=Qwen3-8B-Q4_K_M.gguf&engine=llama-cpp&suite=agent-interaction&context_size=131072")
		if s.selected != "benchmarks" || s.agentBench == nil || !s.agentBench.selected || s.agentBench.context != inferyard.AgentInteractionTier128K {
			t.Fatalf("expected agentBench selected with 128K tier, got page=%q ab=%+v", s.selected, s.agentBench)
		}

		s.handleLaunchDeepLink("inferyard://benchmark?artifact_id=AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF&title=AmbreAi+Qwen4&engine=llama-cpp&suite=zh-core")
		if !s.securityModal.open || s.pendingBenchmarkRecipe != nil {
			t.Fatalf("expected blocked model to open security modal without pending recipe, open=%v pending=%+v", s.securityModal.open, s.pendingBenchmarkRecipe)
		}
	})

	t.Run("non_strata_launch_surfaces_unapplied_env_and_request_params", func(t *testing.T) {
		s := newRegistryState("overview",
			[]core.EngineAsset{{Name: "llama-cpp-b5000", Family: "llama-cpp", Backend: "metal"}},
			[]core.ModelAsset{{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-8B-Q4_K_M.gguf"}},
		)
		s.handleLaunchDeepLink("inferyard://launch?artifact_id=Qwen3-8B-Q4_K_M.gguf&engine=llama-cpp&context_size=16384&env=LLAMA_FLASH=1&req_param=draft_len=4")
		var msgs []string
		for _, toast := range s.pendingToasts {
			msgs = append(msgs, toast.Title)
		}
		joined := strings.Join(msgs, "\n")
		if !strings.Contains(joined, "LLAMA_FLASH") || !strings.Contains(joined, "draft_len") {
			t.Fatalf("expected unapplied env/request_params toast containing LLAMA_FLASH and draft_len, got %v", msgs)
		}
	})

	t.Run("placeholder_mmproj_stripped_from_runtime_extra_args_and_pending_slots_do_not_block_each_other", func(t *testing.T) {
		s := newRegistryState("overview",
			[]core.EngineAsset{{Name: "llama-cpp-b5000", Family: "llama-cpp", Backend: "metal"}},
			nil,
		)
		s.ctx = t.Context()
		_, req := s.buildLaunchRecipePresetAndRequest(
			core.ModelAsset{Name: "Qwen3-VL-8B.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-VL-8B.gguf"},
			"llama-cpp-b5000", "llama-cpp",
			community.DeepLinkLaunchTarget{ArtifactID: "Qwen3-VL-8B.gguf", Engine: "llama-cpp", ExtraArgs: []string{"--mmproj", "<mmproj>", "--mmproj=<mmproj>", "-fa", "on"}},
		)
		if slices.Contains(req.ExtraArgs, "--mmproj") || slices.Contains(req.ExtraArgs, "<mmproj>") || slices.Contains(req.ExtraArgs, "--mmproj=<mmproj>") {
			t.Fatalf("placeholder --mmproj leaked into runtime ExtraArgs: %v", req.ExtraArgs)
		}
		if !slices.Equal(req.ExtraArgs, []string{"-fa", "on"}) {
			t.Fatalf("expected remaining flags preserved, got %v", req.ExtraArgs)
		}

		s.handleLaunchDeepLink("inferyard://launch?artifact_id=OldMissing.gguf&engine=llama-cpp")
		s.handleLaunchDeepLink("inferyard://benchmark?artifact_id=Qwen3-8B.gguf&engine=llama-cpp&suite=zh-core")
		if s.community.pendingLaunchRecipe != nil || s.pendingBenchmarkRecipe == nil {
			t.Fatalf("expected benchmark link to replace pending launch link: launch=%v bench=%v", s.community.pendingLaunchRecipe, s.pendingBenchmarkRecipe)
		}
		s.registry.Models = []core.ModelAsset{{Name: "Qwen3-8B.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-8B.gguf"}}
		if !s.consumePendingDeepLinkRecipeIfReady() || s.selected != "benchmarks" {
			t.Fatalf("expected pending benchmark resumed on install, page=%q", s.selected)
		}
	})
}

func TestLeaderboardParitySmokeSecurityAndTrackBadgesHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("leaderboard")
	s.ctx = t.Context()
	lb := s.ensureLeaderboardInited()
	lb.officialLoaded = true
	lb.publicLoaded = true

	validRate := 0.92
	agentID := "dima"
	lb.officialRows = []leaderboardRow{
		{
			Key: "core-1", ArtifactID: "qwen3-8b-q4", ModelTitle: "Qwen3 8B", Quantization: "Q4_K_M",
			HardwareKey: "apple-m4-max-64gb", HardwareLabel: "Apple M4 Max 64GB", Engine: "llama.cpp", Backend: "metal",
			Suite: "zh-core", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.92), SpeedTPS: ptr(58.4), Date: "2026-12-10",
		},
		{
			Key: "smoke-1", ArtifactID: "smoke-model", ModelTitle: "Smoke Only Model", Quantization: "Q4_K_M",
			HardwareKey: "apple-m4-max-64gb", HardwareLabel: "Apple M4 Max 64GB", Engine: "llama.cpp", Backend: "metal",
			Suite: "zh-smoke", ReasoningMode: leaderboardReasonOff, PassRate: ptr(1.0), SpeedTPS: ptr(99.0), Date: "2026-12-10",
		},
		{
			Key: "blocked-1", ArtifactID: "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF", ModelTitle: "Blocked Advisory Model",
			SourceURL:   "https://huggingface.co/AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF/blob/main/model.gguf",
			HardwareKey: "apple-m4-max-64gb", HardwareLabel: "Apple M4 Max 64GB", Engine: "llama.cpp", Backend: "metal",
			Suite: "zh-core", ReasoningMode: leaderboardReasonOn, PassRate: ptr(0.99), SpeedTPS: ptr(80.0), Date: "2026-12-10",
		},
		{
			Key: "vision-1", ArtifactID: "qwen3-vl-8b", ModelTitle: "Qwen3 VL 8B", Quantization: "Q4_K_M",
			HardwareKey: "apple-m4-max-64gb", HardwareLabel: "Apple M4 Max 64GB", Engine: "llama.cpp", Backend: "metal",
			Suite: "zh-vision", ReasoningMode: leaderboardReasonOff, PassRate: ptr(0.85), SpeedTPS: ptr(44.2), Date: "2026-12-10",
		},
	}
	lb.submissions = []community.PublicSubmission{
		{
			ID: 1, ArtifactID: "qwen3-32b-q4", ModelTitle: "Qwen3 32B Agent", ModelQuantization: "Q4_K_M",
			Engine: "llama.cpp", Backend: "metal", Suite: community.AgentInteractionSuite, BundleVersion: "1.0.0",
			ReasoningMode: "on", SpeedTPS: ptr(41.5), PassRate: ptr(0.88), HardwareLabel: "Apple M4 Max 64GB", HardwareClass: "apple-m4-max-64gb",
			AgentID: &agentID,
			AgentMetrics: &agentbench.CommunityAgentMetrics{
				AgentID:           "dima",
				ContextTier:       int64(inferyard.AgentInteractionTier200K),
				TotalToolCalls:    18,
				ValidToolCallRate: &validRate,
			},
		},
		{
			ID: 2, ArtifactID: "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF", ModelTitle: "Blocked Sub Model",
			Engine: "llama.cpp", Backend: "metal", Suite: "zh-core", ReasoningMode: "on", SpeedTPS: ptr(50.0), PassRate: ptr(0.9),
			HardwareLabel: "Apple M4 Max 64GB", HardwareClass: "apple-m4-max-64gb",
		},
	}
	lb.aggregates = []community.AggregateEntry{
		{
			ArtifactID: "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF", HardwareClass: "apple-m4-max-64gb",
			Engine: "llama.cpp", Backend: "metal", Suite: "zh-core", ReasoningMode: "on",
			MedianTPS: ptr(60.0), MedianPassRate: ptr(0.9), SampleCount: 3, ContributorCount: 2,
		},
	}

	tt := renderThemed(s.reactiveSection(s.leaderboardView), 1280, 1100)
	defer tt.Close()
	settleFrames(tt)

	requireTexts(t, tt, "Qwen3 8B", "Qwen3 VL 8B", tr("community.leaderboard.badge.vision"))
	requireNoTexts(t, tt, "Smoke Only Model", "Blocked Advisory Model")

	overlayClickSettle(t, tt, tr("common.filters"))
	overlayClickSettle(t, tt, tr("community.leaderboard.filter.include_smoke"))
	if !lb.filters.IncludeSmoke {
		t.Fatal("expected IncludeSmoke=true after toggling filter")
	}
	requireTexts(t, tt, "Smoke Only Model")
	requireNoTexts(t, tt, "Blocked Advisory Model")

	overlayClickSettle(t, tt, tr("community.leaderboard.filter.include_smoke"))
	rlSelectOption(t, tt, tr("community.leaderboard.filter.suite"), "zh-smoke")
	requireTexts(t, tt, "Smoke Only Model")

	lb.filters = defaultLeaderboardFilters()
	lb.tab = leaderboardTabSubmissions
	s.notify()
	settleFrames(tt)
	requireTexts(t, tt, "Qwen3 32B Agent", tr("community.leaderboard.badge.agent"))
	requireNoTexts(t, tt, "Blocked Sub Model")
	joined := strings.Join(tt.Texts(), "\n")
	if !strings.Contains(joined, "18") {
		t.Fatalf("expected agent tool call metrics in submissions leaderboard row, got texts:\n%s", joined)
	}

	lb.tab = leaderboardTabAggregates
	s.notify()
	settleFrames(tt)
	requireNoTexts(t, tt, "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF")
}
