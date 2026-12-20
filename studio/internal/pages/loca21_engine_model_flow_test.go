package pages

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestLoca21MissingCompatibleModelsAllFiveEntryPoints(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx-lm/installation.json"}
	omlxEng := core.EngineAsset{Name: "oMLX · 0.4.0", Family: "omlx", Backend: "metal", Version: "0.4.0", Path: "/engines/omlx/installation.json"}
	llamaEng := core.EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Path: "/engines/llama-server"}
	ggufModel := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Path: "/models/qwen3.gguf", Available: true}
	mlxModel := core.ModelAsset{Name: "Qwen3-8B-MLX", Format: "directory", QuantFormat: "mlx", Path: "/models/qwen3-mlx", Available: true}

	t.Run("1_standard_benchmark", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{mlxEng}, []core.ModelAsset{ggufModel})
		s.benchFlowOpen, s.engine = true, mlxEng.Name
		s.progress = &inferyard.WorkspaceProgress{}
		tt := renderThemed(func() { s.candidateFields() }, 1040, 820)
		defer tt.Close()

		requireTexts(t, tt, l10n.TR("dashboard.candidate.no_compatible_models_hint"), l10n.TR("downloads.action.download_compatible_models"))
		click(t, tt, l10n.TR("downloads.action.download_compatible_models"))
		if s.selected != "models" || s.modelsTab != modelsTabDownloadable || s.modelCatalog.engineFilter != "mlx-lm" || s.modelCatalog.engineName != mlxEng.Name {
			t.Fatalf("standard benchmark jump failed: page=%q tab=%d filter=%q eng=%q", s.selected, s.modelsTab, s.modelCatalog.engineFilter, s.modelCatalog.engineName)
		}
		if s.modelsReturn == nil || s.modelsReturn.page != "benchmarks" {
			t.Fatalf("expected modelsReturn to benchmarks, got %+v", s.modelsReturn)
		}
	})

	t.Run("2_long_context_speed", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{mlxEng}, []core.ModelAsset{ggufModel})
		s.benchFlowOpen, s.engine = true, mlxEng.Name
		s.progress = &inferyard.WorkspaceProgress{}
		s.speed = &speedWorkspace{selected: true, context: inferyard.ContextSpeed64K, typeTab: 1, typeTabSeen: 1}
		tt := renderThemed(func() { _ = s.speedSelection() }, 1040, 620)
		defer tt.Close()

		requireTexts(t, tt, l10n.TR("dashboard.candidate.no_compatible_models_hint"), l10n.TR("downloads.action.download_compatible_models"))
		click(t, tt, l10n.TR("downloads.action.download_compatible_models"))
		if s.selected != "models" || s.modelsTab != modelsTabDownloadable || s.modelCatalog.engineFilter != "mlx-lm" || s.modelCatalog.engineName != mlxEng.Name {
			t.Fatalf("long-context speed jump failed: page=%q tab=%d filter=%q eng=%q", s.selected, s.modelsTab, s.modelCatalog.engineFilter, s.modelCatalog.engineName)
		}

		sLocked := newRegistryState("benchmarks", []core.EngineAsset{mlxEng}, []core.ModelAsset{ggufModel})
		sLocked.engine = mlxEng.Name
		sLocked.engineState.State = "running"
		sLocked.speed = &speedWorkspace{selected: true, context: inferyard.ContextSpeed64K}
		ttLocked := renderThemed(func() { _ = sLocked.speedSelection() }, 1040, 620)
		defer ttLocked.Close()
		requireNoTexts(t, ttLocked, l10n.TR("downloads.action.download_compatible_models"))
	})

	t.Run("3_sweep_tune_params", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{llamaEng}, []core.ModelAsset{mlxModel})
		s.benchFlowOpen, s.engine = true, llamaEng.Name
		s.progress = &inferyard.WorkspaceProgress{}
		s.speed = &speedWorkspace{sweep: true, typeTab: 2, typeTabSeen: 2}
		s.sweepState().mode = sweepModeParams

		if reason := s.sweepStartBlockReason(); reason != l10n.TR("dashboard.candidate.no_compatible_models_hint") {
			t.Fatalf("expected no_compatible_models_hint in tune-params sweep, got %q", reason)
		}
		tt := renderThemed(func() { _ = s.sweepSelection() }, 1120, 1200)
		defer tt.Close()

		requireTexts(t, tt, l10n.TR("dashboard.candidate.no_compatible_models_hint"), l10n.TR("downloads.action.download_compatible_models"))
		click(t, tt, l10n.TR("downloads.action.download_compatible_models"))
		if s.selected != "models" || s.modelsTab != modelsTabDownloadable || s.modelCatalog.engineFilter != "llama-cpp" || s.modelCatalog.engineName != llamaEng.Name {
			t.Fatalf("sweep tune-params jump failed: page=%q tab=%d filter=%q eng=%q", s.selected, s.modelsTab, s.modelCatalog.engineFilter, s.modelCatalog.engineName)
		}
	})

	t.Run("4_services_start_model_drawer", func(t *testing.T) {
		s := newRegistryState("services", []core.EngineAsset{omlxEng}, []core.ModelAsset{ggufModel})
		s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: omlxEng.Name}
		tt := renderThemed(func() { s.serviceParamsDrawer() }, 1120, 900)
		defer tt.Close()

		requireTexts(t, tt, l10n.TR("downloads.action.download_compatible_models"))
		click(t, tt, l10n.TR("downloads.action.download_compatible_models"))
		if s.serviceParams.open || s.selected != "models" || s.modelsTab != modelsTabDownloadable || s.modelCatalog.engineFilter != "omlx" || s.modelCatalog.engineName != omlxEng.Name {
			t.Fatalf("services drawer jump failed: open=%v page=%q tab=%d filter=%q eng=%q",
				s.serviceParams.open, s.selected, s.modelsTab, s.modelCatalog.engineFilter, s.modelCatalog.engineName)
		}
		if s.modelsReturn == nil || s.modelsReturn.page != "services" || !s.modelsReturn.reopenServiceDrawer {
			t.Fatalf("expected modelsReturn to reopen service drawer, got %+v", s.modelsReturn)
		}
	})

	t.Run("5_remote_benchmark_missing_models", func(t *testing.T) {
		makeRemote := func(engines []inferyard.ScannedEngine) *viewState {
			s := remoteFormTestState("benchmarks", true)
			s.benchFlowOpen = true
			s.nodes.snapshots[0].AssetsSnapshot.Parsed = &inferyard.AssetScan{Engines: engines}
			return s
		}

		sOne := makeRemote([]inferyard.ScannedEngine{{Family: "vllm", Version: "0.8.5", Path: "/opt/vllm/installation.json"}})
		wantOneName := sOne.activeRegistry().Engines[0].Name
		ttOne := renderThemed(func() { sOne.remoteBenchmarkFlowView() }, 1040, 620)
		defer ttOne.Close()
		requireTexts(t, ttOne, l10n.TR("downloads.action.download_compatible_models"))
		click(t, ttOne, l10n.TR("downloads.action.download_compatible_models"))
		if sOne.nodes.activeID != "node-a" || sOne.selected != "models" || sOne.modelsTab != modelsTabDownloadable || sOne.modelCatalog.engineFilter != "vllm" || sOne.modelCatalog.engineName != wantOneName {
			t.Fatalf("remote single-engine jump mismatch: node=%q page=%q tab=%d filter=%q eng=%q wantEng=%q",
				sOne.nodes.activeID, sOne.selected, sOne.modelsTab, sOne.modelCatalog.engineFilter, sOne.modelCatalog.engineName, wantOneName)
		}

		multi := []inferyard.ScannedEngine{
			{Family: "llama-cpp", Version: "b12977", Path: "/opt/llama/llama-server"},
			{Family: "vllm", Version: "0.8.5", Path: "/opt/vllm/installation.json"},
		}
		sPicked := makeRemote(multi)
		wantPickedName := sPicked.activeRegistry().Engines[1].Name
		sPicked.engine = wantPickedName
		ttPicked := renderThemed(func() { sPicked.remoteBenchmarkFlowView() }, 1040, 620)
		defer ttPicked.Close()
		requireTexts(t, ttPicked, l10n.TR("downloads.action.download_compatible_models"))
		click(t, ttPicked, l10n.TR("downloads.action.download_compatible_models"))
		if sPicked.nodes.activeID != "node-a" || sPicked.modelCatalog.engineFilter != "vllm" || sPicked.modelCatalog.engineName != wantPickedName {
			t.Fatalf("remote explicit-engine jump mismatch: node=%q filter=%q eng=%q wantEng=%q",
				sPicked.nodes.activeID, sPicked.modelCatalog.engineFilter, sPicked.modelCatalog.engineName, wantPickedName)
		}

		sMulti := makeRemote(multi)
		ttMulti := renderThemed(func() { sMulti.remoteBenchmarkFlowView() }, 1040, 620)
		defer ttMulti.Close()
		requireTexts(t, ttMulti, l10n.TR("common.action.download_model"))
		click(t, ttMulti, l10n.TR("common.action.download_model"))
		if sMulti.nodes.activeID != "node-a" || sMulti.selected != "models" || sMulti.modelsTab != modelsTabDownloadable || sMulti.modelCatalog.engineFilter != "all" || sMulti.modelCatalog.engineName != "" {
			t.Fatalf("remote multi-engine jump mismatch: node=%q page=%q filter=%q eng=%q",
				sMulti.nodes.activeID, sMulti.selected, sMulti.modelCatalog.engineFilter, sMulti.modelCatalog.engineName)
		}

		sNoEng := makeRemote(nil)
		ttNoEng := renderThemed(func() { sNoEng.remoteBenchmarkFlowView() }, 1040, 620)
		defer ttNoEng.Close()
		requireTexts(t, ttNoEng, l10n.TR("overview.action.view_recommendations"))
		click(t, ttNoEng, l10n.TR("overview.action.view_recommendations"))
		if sNoEng.selected != "overview" {
			t.Fatalf("expected 0-engine remote fallback to overview, got %q", sNoEng.selected)
		}
	})
}

func TestLoca21LegacyEngineFallbackAndStrataZeroMatch(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("legacy_engine_without_family_keeps_version_pill", func(t *testing.T) {
		legacy := core.EngineAsset{Name: "custom-server", Family: "", Kind: "", Path: "/engines/custom-server"}
		s := newRegistryState("benchmarks", []core.EngineAsset{legacy}, nil)
		s.engine = legacy.Name

		fam, resolved := s.resolveEngineCatalogFilter(legacy.Name)
		if fam != "llama-cpp" || resolved != legacy.Name {
			t.Fatalf("expected legacy engine to resolve to (llama-cpp, %q), got (%q, %q)", legacy.Name, fam, resolved)
		}
		s.browseModelsForEngine(legacy.Name, s.modelsReturnToBenchmark())
		st := s.ensureModelCatalogUI()
		engines := s.catalogFilterEngines(st)
		if st.engineFilter != "llama-cpp" || st.engineName != legacy.Name || len(engines) != 1 || engines[0].Name != legacy.Name {
			t.Fatalf("expected legacy engine version pill retained, got filter=%q name=%q engines=%+v", st.engineFilter, st.engineName, engines)
		}
	})

	t.Run("strata_zero_catalog_match_empty_state_and_browse_all", func(t *testing.T) {
		strataEng := core.EngineAsset{Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Backend: "metal", Version: "v0.2.26", Path: "/engines/strata/installation.json"}
		s := newRegistryState("benchmarks", []core.EngineAsset{strataEng}, nil)
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		nonStrataSnap := inferyard.ModelCatalogSnapshot{
			Families: []inferyard.ModelCatalogFamily{
				engineTestFamily("Qwen3-8B", "Qwen3", inferyard.ModelCatalogVariant{
					ID: "qwen3-8b-q4", Engine: "llama-cpp", Format: "gguf", Quantization: "Q4_K_M",
					URL: "https://example.com/qwen3-8b.gguf", Fit: inferyard.ModelCatalogFit{Level: "optimal", Backend: "metal"},
				}),
			},
		}
		st := s.ensureModelCatalogUI()
		st.snapshots["local"] = nonStrataSnap
		st.snapshotHashes["local"] = ""

		s.browseModelsForEngine(strataEng.Name, s.modelsReturnToBenchmark())
		tt := renderThemed(s.view, 1280, 1200)
		defer tt.Close()

		requireTexts(t, tt, l10n.TR("models.catalog.engine.strata_empty_title"), l10n.TR("models.catalog.engine.strata_empty_desc"))
		click(t, tt, l10n.TR("models.catalog.browse_all"))
		tt.Frame()
		if s.modelCatalog.engineFilter != "all" || s.modelCatalog.engineName != "" {
			t.Fatalf("expected Browse All to reset filter, got filter=%q name=%q", s.modelCatalog.engineFilter, s.modelCatalog.engineName)
		}
	})
}

func TestLoca21CheckingStateSpotlightPreservation(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	eng := core.EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Distribution: "ggml-org", Path: "/engines/llama-server"}
	snap := inferyard.ModelCatalogSnapshot{
		Families: []inferyard.ModelCatalogFamily{
			engineTestFamily("Qwen3-8B", "Qwen3", inferyard.ModelCatalogVariant{
				ID: "qwen3-8b-q4", Engine: "llama-cpp", Format: "gguf", Quantization: "Q4_K_M",
				URL: "https://example.com/qwen3-8b.gguf", DownloadBytes: 5 << 30,
				Fit: inferyard.ModelCatalogFit{Level: "optimal", Backend: "metal"},
			}),
		},
	}

	makeState := func(checks core.EngineCheckOverview, verifyPending bool, models []core.ModelAsset) *viewState {
		s := readyState("models")
		s.modelsTab = modelsTabDownloadable
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		s.registry = core.Registry{Engines: []core.EngineAsset{eng}, Models: models}
		s.checks = checks
		s.engineVerifyPending = verifyPending
		st := s.ensureModelCatalogUI()
		st.engineFilter, st.engineName = "llama-cpp", eng.Name
		st.snapshots["local"] = snap
		st.snapshotHashes["local"] = ""
		return s
	}

	t.Run("checking_keeps_spotlight_and_avoids_install_engine_step", func(t *testing.T) {
		s := makeState(core.EngineCheckOverview{
			Supported: true,
			Engines:   map[string]core.EngineEligibility{eng.Name: {State: core.EngineCheckChecking}},
		}, false, nil)
		if idx := s.filteredRecommendation(snap.Families, s.ensureModelCatalogUI()); idx != 0 {
			t.Fatalf("expected checking engine to preserve spotlight pick, got idx=%d", idx)
		}
		tt := renderThemed(s.view, 1280, 1200)
		defer tt.Close()
		requireTexts(t, tt, l10n.TR("models.catalog.spot.engine_badge"), l10n.TR("engine.badge.checking"))
		requireNoTexts(t, tt, l10n.TRf("models.card.install_engine", "engine", "llama.cpp"))
	})

	t.Run("checking_with_installed_model_disables_checking_cta", func(t *testing.T) {
		inst := core.ModelAsset{Name: "qwen3-8b.gguf", Format: "gguf", Path: filepath.Join("/models", "qwen3-8b.gguf"), SourceURL: "https://example.com/qwen3-8b.gguf", Available: true}
		s := makeState(core.EngineCheckOverview{
			Supported: true,
			Engines:   map[string]core.EngineEligibility{eng.Name: {State: core.EngineCheckChecking}},
		}, false, []core.ModelAsset{inst})
		tt := renderThemed(s.view, 1280, 1200)
		defer tt.Close()
		btn := requireRole(t, tt, ui.RoleButton, l10n.TR("engine.badge.checking"))
		if !btn.Disabled {
			t.Fatalf("expected verifying CTA button to be disabled while engine is checking")
		}
		requireNoTexts(t, tt, l10n.TRf("models.card.install_engine", "engine", "llama.cpp"))
	})

	t.Run("unknown_with_verify_pending_keeps_spotlight", func(t *testing.T) {
		s := makeState(core.EngineCheckOverview{Supported: true}, true, nil)
		if idx := s.filteredRecommendation(snap.Families, s.ensureModelCatalogUI()); idx != 0 {
			t.Fatalf("expected unknown+engineVerifyPending to preserve spotlight, got idx=%d", idx)
		}
	})

	t.Run("ineligible_still_hides_spotlight", func(t *testing.T) {
		s := makeState(core.EngineCheckOverview{
			Supported: true,
			Engines:   map[string]core.EngineEligibility{eng.Name: {State: core.EngineCheckIneligible, Reason: "missing_binary"}},
		}, false, nil)
		if idx := s.filteredRecommendation(snap.Families, s.ensureModelCatalogUI()); idx != -1 {
			t.Fatalf("expected ineligible engine to hide spotlight, got idx=%d", idx)
		}
		tt := renderThemed(s.view, 1280, 1200)
		defer tt.Close()
		requireNoTexts(t, tt, l10n.TR("models.catalog.spot.engine_badge"))
	})
}

func TestLoca21CrossWorkspaceUnifiedBackNavigation(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	llamaEng := core.EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Path: "/engines/mlx/installation.json"}

	t.Run("local_standard_speed_and_sweep_return_intact", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{llamaEng, mlxEng}, nil)
		tt := renderThemed(s.shellLeftHeader, 240, 80)
		defer tt.Close()

		s.benchFlowOpen, s.engine = true, mlxEng.Name
		s.selectedBundles = map[string]bool{"zh-core": true, "zh-svg-pelican": true}
		s.browseModelsForEngine(s.engine, s.modelsReturnToBenchmark())
		s.notify()
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.TR("models.back.benchmarks"))
		if s.selected != "benchmarks" || !s.benchFlowOpen || s.engine != mlxEng.Name || !s.selectedBundles["zh-svg-pelican"] || s.modelsReturn != nil {
			t.Fatalf("standard benchmark return lost state: page=%q flow=%v eng=%q bundles=%v ret=%+v",
				s.selected, s.benchFlowOpen, s.engine, s.selectedBundles, s.modelsReturn)
		}

		s.speed = &speedWorkspace{selected: true, context: inferyard.ContextSpeed128K, typeTab: 1, typeTabSeen: 1}
		s.browseModelsForEngine(s.engine, s.modelsReturnToBenchmark())
		s.notify()
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.TR("models.back.benchmarks"))
		if s.selected != "benchmarks" || !s.benchFlowOpen || !s.speed.selected || s.speed.context != inferyard.ContextSpeed128K {
			t.Fatalf("speed benchmark return lost state: page=%q flow=%v speed=%+v", s.selected, s.benchFlowOpen, s.speed)
		}

		s.speed = &speedWorkspace{sweep: true, typeTab: 2, typeTabSeen: 2}
		s.sweepState().mode = sweepModeParams
		s.sweepState().speedFloor = "35"
		s.engine = llamaEng.Name
		s.browseModelsForEngine(s.engine, s.modelsReturnToBenchmark())
		s.notify()
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.TR("models.back.benchmarks"))
		if s.selected != "benchmarks" || !s.benchFlowOpen || !s.speed.sweep || s.sweepState().mode != sweepModeParams || s.sweepState().speedFloor != "35" {
			t.Fatalf("sweep return lost state: page=%q flow=%v sweep=%+v", s.selected, s.benchFlowOpen, s.sweepState())
		}
	})

	t.Run("remote_benchmark_returns_to_same_node", func(t *testing.T) {
		s := remoteFormTestState("benchmarks", true)
		s.benchFlowOpen = true
		s.nodes.snapshots[0].AssetsSnapshot.Parsed = &inferyard.AssetScan{
			Engines: []inferyard.ScannedEngine{{Family: "vllm", Version: "0.8.5", Path: "/opt/vllm/installation.json"}},
		}
		engName := s.activeRegistry().Engines[0].Name

		s.browseModelsForEngine(engName, s.modelsReturnToBenchmark())
		tt := renderThemed(s.shellLeftHeader, 240, 80)
		defer tt.Close()
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.TR("models.back.benchmarks"))
		if s.selected != "benchmarks" || !s.benchFlowOpen || s.nodes.activeID != "node-a" {
			t.Fatalf("remote benchmark return failed: page=%q flow=%v node=%q", s.selected, s.benchFlowOpen, s.nodes.activeID)
		}
	})

	t.Run("services_drawer_returns_and_reopens_drawer", func(t *testing.T) {
		s := newRegistryState("services", []core.EngineAsset{mlxEng}, nil)
		s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: mlxEng.Name}
		s.serviceParams.open = false
		s.browseModelsForEngine(mlxEng.Name, s.modelsReturnToServiceDrawer())

		tt := renderThemed(s.shellLeftHeader, 240, 80)
		defer tt.Close()
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.TR("models.back.services"))
		if s.selected != "services" || !s.serviceParams.open || s.serviceParams.engine != mlxEng.Name {
			t.Fatalf("services drawer return failed: page=%q open=%v eng=%q", s.selected, s.serviceParams.open, s.serviceParams.engine)
		}
	})

	t.Run("manual_nav_workspace_and_node_switch_clear_back_button", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{mlxEng}, nil)
		tt := renderThemed(s.shellLeftHeader, 240, 80)
		defer tt.Close()

		assertCleared := func(name string, trigger func()) {
			t.Helper()
			s.selected, s.benchFlowOpen = "benchmarks", true
			s.browseModelsForEngine(mlxEng.Name, s.modelsReturnToBenchmark())
			if label, fn := s.activeBackAction(); label == "" || fn == nil {
				t.Fatalf("%s: expected active back action before trigger", name)
			}
			trigger()
			s.notify()
			settleFrames(tt)
			if s.modelsReturn != nil {
				t.Fatalf("%s: expected modelsReturn cleared, got %+v", name, s.modelsReturn)
			}
			if _, ok := tt.AccessNamed(l10n.TR("models.back.benchmarks")); ok {
				t.Fatalf("%s: expected LeftHeader back button to disappear", name)
			}
		}

		assertCleared("sidebar_nav_other_page", func() { s.selectPage("engines") })
		assertCleared("sidebar_reset_models", func() { s.selectPage("models") })
		assertCleared("workspace_switch", func() { s.switchWorkspace(workspaceBenchmark) })
		assertCleared("node_switch_reset", func() { s.resetTargetTransientSelections() })
	})
}
