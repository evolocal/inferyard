package pages

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestLoca21EngineInstallCompletionAllSixEngines(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	type engineCase struct {
		name     string
		family   string
		task     core.DownloadTask
		eng      core.EngineAsset
		compat1  core.ModelAsset
		compat2  core.ModelAsset
		incompat core.ModelAsset
	}

	cases := []engineCase{
		{
			name:   "polystrata",
			family: inferyard.PolystrataFamily,
			task: core.DownloadTask{
				TaskId: "dl-poly", Kind: "polystrata", State: "done",
				DisplayName: "PolyStrata · v0.2.20", OutName: "polystrata-v0.2.20",
				InstallationPath: ptr("/engines/polystrata/installation.json"),
			},
			eng: core.EngineAsset{
				Name: "PolyStrata · v0.2.20", Family: inferyard.PolystrataFamily, Backend: "metal",
				Version: "v0.2.20", Path: "/engines/polystrata/installation.json", Managed: true,
			},
			compat1:  core.ModelAsset{Name: "poly-pack-1", Format: "strata_pack", PackFamily: inferyard.PolystrataFamily, Path: "/models/poly-1.json", Available: true},
			compat2:  core.ModelAsset{Name: "poly-pack-2", Format: "strata_pack", PackFamily: inferyard.PolystrataFamily, Path: "/models/poly-2.json", Available: true},
			incompat: core.ModelAsset{Name: "qwen3-mlx", Format: "directory", QuantFormat: "mlx", Path: "/models/qwen3-mlx", Available: true},
		},
		{
			name:   "strata",
			family: inferyard.StrataFamily,
			task: core.DownloadTask{
				TaskId: "dl-strata", Kind: core.ManagedStrataInstallMode, State: "done",
				DisplayName: "Strata · v0.2.26", OutName: "strata-v0.2.26",
				InstallationPath: ptr("/engines/strata/installation.json"),
			},
			eng: core.EngineAsset{
				Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Backend: "metal",
				Version: "v0.2.26", Path: "/engines/strata/installation.json", Managed: true,
			},
			compat1:  core.ModelAsset{Name: "strata-pack-1", Format: "strata_pack", PackFamily: inferyard.StrataFamily, Path: "/models/strata-1.json", Available: true},
			compat2:  core.ModelAsset{Name: "Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/models/qwen4.gguf", Available: true},
			incompat: core.ModelAsset{Name: "gemma4.gguf", Format: "gguf", Architecture: "gemma4", Path: "/models/gemma4.gguf", Available: true},
		},
		{
			name:   "llama-cpp",
			family: "llama-cpp",
			task: core.DownloadTask{
				TaskId: "dl-llama", Kind: "engine", State: "done",
				DisplayName: "llama.cpp · b12977", OutName: "llama-cpp-b12977",
				EnginePath: ptr("/engines/llama-b12977/llama-server"),
				SourceUrl:  "https://github.com/ggml-org/llama.cpp/releases/download/b12977/llama-b12977-bin-macos-arm64.tar.gz",
			},
			eng: core.EngineAsset{
				Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal",
				Version: "b12977", Distribution: "ggml-org", Path: "/engines/llama-b12977/llama-server",
			},
			compat1:  core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Path: "/models/qwen3.gguf", Available: true},
			compat2:  core.ModelAsset{Name: "Gemma-4-26B.gguf", Format: "gguf", Path: "/models/gemma4.gguf", Available: true},
			incompat: core.ModelAsset{Name: "qwen3-mlx", Format: "directory", QuantFormat: "mlx", Path: "/models/qwen3-mlx", Available: true},
		},
		{
			name:   "mlx-lm",
			family: "mlx-lm",
			task: core.DownloadTask{
				TaskId: "dl-mlx", Kind: "engine", State: "done",
				DisplayName: "mlx-lm · 0.32.2", OutName: "mlx-lm-0.32.2",
				RequestedSourceUrl: "mlx-lm:0.32.2:mlx-lm-darwin-arm64",
				InstallationPath:   ptr("/engines/mlx-lm/installation.json"),
			},
			eng: core.EngineAsset{
				Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal",
				Version: "0.32.2", Path: "/engines/mlx-lm/installation.json", Managed: true,
			},
			compat1:  core.ModelAsset{Name: "Qwen3-8B-4bit", Format: "directory", QuantFormat: "mlx", Path: "/models/qwen3-mlx", Available: true},
			compat2:  core.ModelAsset{Name: "Gemma4-4bit", Format: "directory", QuantFormat: "mlx", Path: "/models/gemma4-mlx", Available: true},
			incompat: core.ModelAsset{Name: "qwen3.gguf", Format: "gguf", Path: "/models/qwen3.gguf", Available: true},
		},
		{
			name:   "omlx",
			family: "omlx",
			task: core.DownloadTask{
				TaskId: "dl-omlx", Kind: "engine_install", State: "done",
				DisplayName: "oMLX · 0.4.0", OutName: "omlx-0.4.0",
				RequestedSourceUrl: "omlx:0.4.0:omlx-darwin-arm64",
				InstallationPath:   ptr("/engines/omlx/installation.json"),
			},
			eng: core.EngineAsset{
				Name: "oMLX · 0.4.0", Family: "omlx", Backend: "metal",
				Version: "0.4.0", Path: "/engines/omlx/installation.json", Managed: true,
			},
			compat1:  core.ModelAsset{Name: "Qwen3-8B-4bit", Format: "directory", QuantFormat: "mlx", Path: "/models/qwen3-mlx", Available: true},
			compat2:  core.ModelAsset{Name: "Gemma4-4bit", Format: "directory", QuantFormat: "mlx", Path: "/models/gemma4-mlx", Available: true},
			incompat: core.ModelAsset{Name: "qwen3.gguf", Format: "gguf", Path: "/models/qwen3.gguf", Available: true},
		},
		{
			name:   "vllm",
			family: "vllm",
			task: core.DownloadTask{
				TaskId: "dl-vllm", Kind: "engine", State: "done",
				DisplayName: "vLLM · 0.8.5", OutName: "vllm-0.8.5",
				RequestedSourceUrl: "vllm:0.8.5:vllm-linux-cuda",
				InstallationPath:   ptr("/engines/vllm/installation.json"),
			},
			eng: core.EngineAsset{
				Name: "vLLM · 0.8.5", Family: "vllm", Backend: "cuda",
				Version: "0.8.5", Path: "/engines/vllm/installation.json", Managed: true,
			},
			compat1:  core.ModelAsset{Name: "Qwen3-8B-HF", Format: "directory", Path: "/models/qwen3-hf", Available: true},
			compat2:  core.ModelAsset{Name: "Llama3-8B-HF", Format: "directory", Path: "/models/llama3-hf", Available: true},
			incompat: core.ModelAsset{Name: "qwen3.gguf", Format: "gguf", Path: "/models/qwen3.gguf", Available: true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/0_compat_models", func(t *testing.T) {
			s := newRegistryState("engines", []core.EngineAsset{tc.eng}, []core.ModelAsset{tc.incompat})
			s.downloads = []core.DownloadTask{tc.task}
			tt := renderThemed(func() { s.downloadsView(downloadsScopeAll) }, 1040, 480)
			defer tt.Close()

			requireTexts(t, tt, l10n.TR("downloads.action.download_compatible_models"))
			requireNoTexts(t, tt, l10n.TR("downloads.polystrata.go_benchmark"))
			requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · "+downloadDisplayName(tc.task))

			click(t, tt, l10n.TR("downloads.action.download_compatible_models"))
			if s.selected != "models" || s.modelsTab != modelsTabDownloadable || s.modelCatalog.engineFilter != tc.family || s.modelCatalog.engineName != tc.eng.Name {
				t.Fatalf("expected models downloadable pinned to (%q, %q), got selected=%q tab=%d filter=%q eng=%q",
					tc.family, tc.eng.Name, s.selected, s.modelsTab, s.modelCatalog.engineFilter, s.modelCatalog.engineName)
			}

			sNotif := newRegistryState("chat", []core.EngineAsset{tc.eng}, []core.ModelAsset{tc.incompat})
			sNotif.nodes.activeID = "node-remote"
			sNotif.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-remote", DisplayName: "Remote"}, Online: true}}
			sNotif.ingestDownloadStateEvent(tc.task)
			items := sNotif.notifications().items
			if len(items) != 1 || items[0].Primary == nil || items[0].Primary.Label != l10n.TR("downloads.action.download_compatible_models") {
				t.Fatalf("unexpected notification for %s with 0 compat models: %+v", tc.name, items)
			}
			items[0].Primary.OnClick()
			if sNotif.remoteView() || sNotif.selected != "models" || sNotif.modelsTab != modelsTabDownloadable || sNotif.modelCatalog.engineFilter != tc.family || sNotif.modelCatalog.engineName != tc.eng.Name {
				t.Fatalf("notification click failed for (%q, %q): remote=%v selected=%q filter=%q eng=%q",
					tc.family, tc.eng.Name, sNotif.remoteView(), sNotif.selected, sNotif.modelCatalog.engineFilter, sNotif.modelCatalog.engineName)
			}
		})

		t.Run(tc.name+"/1_compat_model_preselects_both", func(t *testing.T) {
			s := newRegistryState("engines", []core.EngineAsset{tc.eng}, []core.ModelAsset{tc.compat1, tc.incompat})
			s.checks = core.EngineCheckOverview{
				Supported: true,
				Engines:   map[string]core.EngineEligibility{tc.eng.Name: {State: core.EngineCheckChecking}},
			}
			s.speed = &speedWorkspace{selected: true, sweep: false, typeTab: 1, typeTabSeen: 1}
			s.downloads = []core.DownloadTask{tc.task}
			tt := renderThemed(func() { s.downloadsView(downloadsScopeAll) }, 1040, 480)
			defer tt.Close()

			requireTexts(t, tt, l10n.TR("downloads.polystrata.go_benchmark"))
			click(t, tt, l10n.TR("downloads.polystrata.go_benchmark"))
			if s.selected != "benchmarks" || !s.benchFlowOpen || s.engine != tc.eng.Name || s.model != tc.compat1.Name {
				t.Fatalf("expected standard benchmark (%q, %q), got page=%q flow=%v engine=%q model=%q",
					tc.eng.Name, tc.compat1.Name, s.selected, s.benchFlowOpen, s.engine, s.model)
			}
			if s.speed.selected || s.speed.sweep {
				t.Fatalf("expected standard benchmark mode cleared speed/sweep, got selected=%v sweep=%v", s.speed.selected, s.speed.sweep)
			}

			sNotif := newRegistryState("chat", []core.EngineAsset{tc.eng}, []core.ModelAsset{tc.compat1})
			sNotif.ingestDownloadStateEvent(tc.task)
			items := sNotif.notifications().items
			if len(items) != 1 || items[0].Primary == nil || items[0].Primary.Label != l10n.TR("notif.action.go_benchmark") {
				t.Fatalf("unexpected notification for %s with 1 compat model: %+v", tc.name, items)
			}
			items[0].Primary.OnClick()
			if sNotif.selected != "benchmarks" || !sNotif.benchFlowOpen || sNotif.engine != tc.eng.Name || sNotif.model != tc.compat1.Name {
				t.Fatalf("notification click mismatch: page=%q engine=%q model=%q", sNotif.selected, sNotif.engine, sNotif.model)
			}
		})

		t.Run(tc.name+"/multi_compat_models", func(t *testing.T) {
			s := newRegistryState("engines", []core.EngineAsset{tc.eng}, []core.ModelAsset{tc.compat1, tc.compat2})
			s.model = tc.incompat.Name
			act := s.downloadCompletionActionFor(tc.task)
			if act.mode != completionGoBenchmark {
				t.Fatalf("expected go_benchmark for %s with 2 compat models, got %v", tc.name, act.mode)
			}
			act.onClick()
			if s.selected != "benchmarks" || !s.benchFlowOpen || s.engine != tc.eng.Name || s.model != "" {
				t.Fatalf("expected engine=%q and incompatible model cleared, got engine=%q model=%q", tc.eng.Name, s.engine, s.model)
			}
			s.model = tc.compat2.Name
			s.selected = "engines"
			s.downloadCompletionActionFor(tc.task).onClick()
			if s.engine != tc.eng.Name || s.model != tc.compat2.Name {
				t.Fatalf("expected compatible current model %q preserved, got engine=%q model=%q", tc.compat2.Name, s.engine, s.model)
			}
		})
	}

	t.Run("polystrata_bundled_model", func(t *testing.T) {
		polyEng := core.EngineAsset{Name: "PolyStrata · v0.2.20", Family: inferyard.PolystrataFamily, Path: "/engines/poly/installation.json"}
		bundled := core.ModelAsset{Name: "bundled-pack", Format: "strata_pack", PackFamily: inferyard.PolystrataFamily, Path: "/models/poly/bundled.json", Available: true}
		other := core.ModelAsset{Name: "other-pack", Format: "strata_pack", PackFamily: inferyard.PolystrataFamily, Path: "/models/poly/other.json", Available: true}
		task := core.DownloadTask{
			TaskId: "dl-poly-bundle", Kind: "polystrata", State: "done", DisplayName: "PolyStrata Bundled",
			InstallationPath: ptr(polyEng.Path), ModelConfigPath: ptr(bundled.Path),
		}
		s := newRegistryState("engines", []core.EngineAsset{polyEng}, []core.ModelAsset{other, bundled})
		act := s.downloadCompletionActionFor(task)
		if act.mode != completionGoBenchmark {
			t.Fatalf("expected bundled polystrata go_benchmark, got %v", act.mode)
		}
		act.onClick()
		if s.engine != polyEng.Name || s.model != bundled.Name {
			t.Fatalf("expected bundled pair (%q, %q), got (%q, %q)", polyEng.Name, bundled.Name, s.engine, s.model)
		}
	})

	t.Run("ineligible_engine_routes_to_download_models", func(t *testing.T) {
		eng := core.EngineAsset{Name: "mlx-lm · broken", Family: "mlx-lm", Path: "/engines/mlx/installation.json"}
		m := core.ModelAsset{Name: "Qwen3-MLX", Format: "directory", QuantFormat: "mlx", Path: "/models/qwen3-mlx", Available: true}
		task := core.DownloadTask{TaskId: "dl-bad", Kind: "engine", State: "done", DisplayName: eng.Name, InstallationPath: ptr(eng.Path)}
		s := newRegistryState("engines", []core.EngineAsset{eng}, []core.ModelAsset{m})
		s.checks = core.EngineCheckOverview{
			Supported: true,
			Engines:   map[string]core.EngineEligibility{eng.Name: {State: core.EngineCheckIneligible, Reason: "missing_binary"}},
		}
		if act := s.downloadCompletionActionFor(task); act.mode != completionDownloadModels {
			t.Fatalf("expected ineligible engine to avoid go_benchmark, got mode=%v", act.mode)
		}
	})

	t.Run("engine_update_preserved", func(t *testing.T) {
		upd := core.DownloadTask{TaskId: "upd-1", Kind: "engine_update", State: "done", DisplayName: "mlx-lm · 0.31 -> 0.32", OutName: "mlx-lm"}
		s := newRegistryState("chat", nil, nil)
		s.downloads = []core.DownloadTask{upd}
		tt := renderThemed(func() { s.downloadsView(downloadsScopeAll) }, 960, 400)
		defer tt.Close()
		requireNoTexts(t, tt,
			l10n.TR("downloads.polystrata.go_benchmark"),
			l10n.TR("downloads.action.download_compatible_models"),
			l10n.TR("downloads.action.view_installed"),
		)
		requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · "+upd.DisplayName)

		s.ingestDownloadStateEvent(upd)
		items := s.notifications().items
		if len(items) != 1 || items[0].Primary == nil || items[0].Primary.Label != l10n.TR("notif.action.view_engines") {
			t.Fatalf("expected engine_update done notification to keep view_engines, got %+v", items)
		}
		items[0].Primary.OnClick()
		if s.selected != "engines" {
			t.Fatalf("expected engine_update notification click to open engines, got %q", s.selected)
		}
	})
}

func TestLoca21ModelDownloadCompletionAndTimingRaces(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	llamaEng := core.EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Path: "/engines/llama-server"}
	polyEng := core.EngineAsset{Name: "PolyStrata · v0.2.20", Family: inferyard.PolystrataFamily, Backend: "metal", Path: "/engines/poly/installation.json"}
	ggufModel := core.ModelAsset{
		Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Path: "/models/qwen3/Qwen3-8B-Q4_K_M.gguf",
		SourceURL: "https://huggingface.co/Qwen/Qwen3-8B-GGUF/resolve/main/Qwen3-8B-Q4_K_M.gguf", Available: true,
	}
	polyModel := core.ModelAsset{
		Name: "qwen3-poly-pack", Format: "strata_pack", PackFamily: inferyard.PolystrataFamily,
		Path: "/models/poly/qwen3.json", Available: true,
	}
	ggufTask := core.DownloadTask{
		TaskId: "dl-gguf", Kind: "model", State: "done", DisplayName: "Qwen3-8B Q4_K_M",
		OutName: "qwen3", OutDir: "/models/qwen3", FileName: ptr("Qwen3-8B-Q4_K_M.gguf"),
		SourceUrl: ggufModel.SourceURL,
	}
	polyModelTask := core.DownloadTask{
		TaskId: "dl-poly-m", Kind: "polystrata_model", State: "done", DisplayName: "PolyStrata Qwen3",
		OutName: "qwen3-poly-pack", ModelConfigPath: ptr(polyModel.Path), InstallationPath: ptr(polyEng.Path),
	}

	t.Run("model_done_with_usable_engine", func(t *testing.T) {
		s := newRegistryState("models", []core.EngineAsset{llamaEng, polyEng}, []core.ModelAsset{ggufModel, polyModel})
		s.downloads = []core.DownloadTask{ggufTask, polyModelTask}
		tt := renderThemed(func() { s.downloadsView(downloadsScopeAll) }, 1040, 600)
		defer tt.Close()

		requireTexts(t, tt, l10n.TR("downloads.polystrata.go_benchmark"))
		requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · "+ggufTask.DisplayName)
		requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · "+polyModelTask.DisplayName)

		s.downloadCompletionActionFor(ggufTask).onClick()
		if s.selected != "benchmarks" || !s.benchFlowOpen || s.engine != llamaEng.Name || s.model != ggufModel.Name {
			t.Fatalf("expected GGUF model click to select (%q, %q), got (%q, %q)", llamaEng.Name, ggufModel.Name, s.engine, s.model)
		}

		s.selected = "models"
		s.downloadCompletionActionFor(polyModelTask).onClick()
		if s.selected != "benchmarks" || !s.benchFlowOpen || s.engine != polyEng.Name || s.model != polyModel.Name {
			t.Fatalf("expected polystrata_model click to select (%q, %q), got (%q, %q)", polyEng.Name, polyModel.Name, s.engine, s.model)
		}
	})

	t.Run("model_done_without_compatible_usable_engine", func(t *testing.T) {
		mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32", Family: "mlx-lm", Backend: "metal", Path: "/engines/mlx/installation.json"}
		s := newRegistryState("models", []core.EngineAsset{mlxEng}, []core.ModelAsset{ggufModel})
		s.downloads = []core.DownloadTask{ggufTask}
		tt := renderThemed(func() { s.downloadsView(downloadsScopeAll) }, 1040, 480)
		defer tt.Close()

		requireTexts(t, tt, l10n.TR("downloads.action.view_installed"))
		requireNoTexts(t, tt, l10n.TR("downloads.polystrata.go_benchmark"))
		click(t, tt, l10n.TR("downloads.action.view_installed"))
		if s.selected != "models" || s.modelsTab != modelsTabInstalled || s.modelLibrary.installedEngineFilter != "all" {
			t.Fatalf("expected View Installed to open installed tab, got selected=%q tab=%d filter=%q", s.selected, s.modelsTab, s.modelLibrary.installedEngineFilter)
		}

		sNotif := newRegistryState("chat", []core.EngineAsset{mlxEng}, []core.ModelAsset{ggufModel})
		sNotif.ingestDownloadStateEvent(ggufTask)
		items := sNotif.notifications().items
		if len(items) != 1 || items[0].Primary == nil || items[0].Primary.Label != l10n.TR("downloads.action.view_installed") {
			t.Fatalf("expected View Installed notification when no compatible engine exists, got %+v", items)
		}
		items[0].Primary.OnClick()
		if sNotif.selected != "models" || sNotif.modelsTab != modelsTabInstalled {
			t.Fatalf("expected notification click to open models installed tab, got %q tab=%d", sNotif.selected, sNotif.modelsTab)
		}
	})

	t.Run("timing_race_model_arrives_after_click", func(t *testing.T) {
		s := newRegistryState("chat", []core.EngineAsset{llamaEng}, nil)
		s.ingestDownloadStateEvent(ggufTask)
		items := s.notifications().items
		if len(items) != 1 || items[0].Primary == nil || items[0].Primary.Label != l10n.TR("notif.action.go_benchmark") {
			t.Fatalf("expected inferred go_benchmark notification before registry refresh, got %+v", items)
		}
		items[0].Primary.OnClick()
		if s.selected != "benchmarks" || !s.benchFlowOpen || s.pendingTaskSelection == nil {
			t.Fatalf("expected pendingTaskSelection queued before model refresh, page=%q flow=%v pending=%+v", s.selected, s.benchFlowOpen, s.pendingTaskSelection)
		}

		s.applyRefreshRegistry(refreshBatch{
			registry: core.Registry{Engines: []core.EngineAsset{llamaEng}, Models: []core.ModelAsset{ggufModel}},
		})
		if s.engine != llamaEng.Name || s.model != ggufModel.Name || s.pendingTaskSelection != nil {
			t.Fatalf("expected post-refresh preselection (%q, %q) and cleared pending, got (%q, %q) pending=%+v",
				llamaEng.Name, ggufModel.Name, s.engine, s.model, s.pendingTaskSelection)
		}
	})

	t.Run("timing_race_engine_arrives_after_click_preselects_engine_and_single_model", func(t *testing.T) {
		mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx-lm/installation.json"}
		mlxModel := core.ModelAsset{Name: "Qwen3-8B-MLX", Format: "directory", QuantFormat: "mlx", Path: "/models/qwen3-mlx", Available: true}
		mlxTask := core.DownloadTask{
			TaskId: "dl-mlx-race", Kind: "engine", State: "done", DisplayName: mlxEng.Name, OutName: "mlx-lm-0.32.2",
			RequestedSourceUrl: "mlx-lm:0.32.2:mlx-lm-darwin-arm64", InstallationPath: ptr(mlxEng.Path),
		}
		s := newRegistryState("chat", nil, []core.ModelAsset{mlxModel})
		s.ingestDownloadStateEvent(mlxTask)
		items := s.notifications().items
		if len(items) != 1 || items[0].Primary == nil || items[0].Primary.Label != l10n.TR("notif.action.go_benchmark") {
			t.Fatalf("expected synthetic engine notification go_benchmark, got %+v", items)
		}
		items[0].Primary.OnClick()
		if s.selected != "benchmarks" || !s.benchFlowOpen || s.pendingTaskSelection == nil {
			t.Fatalf("expected pendingTaskSelection waiting for engine refresh")
		}

		s.applyRefreshRegistry(refreshBatch{
			registry: core.Registry{Engines: []core.EngineAsset{mlxEng}, Models: []core.ModelAsset{mlxModel}},
		})
		if s.engine != mlxEng.Name || s.model != mlxModel.Name || s.pendingTaskSelection != nil {
			t.Fatalf("expected post-refresh engine+single-model (%q, %q), got (%q, %q) pending=%+v",
				mlxEng.Name, mlxModel.Name, s.engine, s.model, s.pendingTaskSelection)
		}
	})

	t.Run("timing_race_engine_download_models_resolves_at_click_time", func(t *testing.T) {
		mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx-lm/installation.json"}
		mlxTask := core.DownloadTask{
			TaskId: "dl-mlx-0", Kind: "engine", State: "done", DisplayName: mlxEng.Name, OutName: "mlx-lm-0.32.2",
			RequestedSourceUrl: "mlx-lm:0.32.2:mlx-lm-darwin-arm64", InstallationPath: ptr(mlxEng.Path),
		}
		s := newRegistryState("chat", nil, nil)
		s.ingestDownloadStateEvent(mlxTask)
		items := s.notifications().items
		if len(items) != 1 || items[0].Primary == nil || items[0].Primary.Label != l10n.TR("downloads.action.download_compatible_models") {
			t.Fatalf("expected download_compatible_models notification, got %+v", items)
		}
		s.registry.Engines = []core.EngineAsset{mlxEng}
		items[0].Primary.OnClick()
		if s.modelCatalog.engineFilter != "mlx-lm" || s.modelCatalog.engineName != mlxEng.Name {
			t.Fatalf("expected click-time resolution to pin (%q, %q), got (%q, %q)", "mlx-lm", mlxEng.Name, s.modelCatalog.engineFilter, s.modelCatalog.engineName)
		}

		s2 := newRegistryState("chat", nil, nil)
		s2.ingestDownloadStateEvent(mlxTask)
		s2.notifications().items[0].Primary.OnClick()
		if s2.modelCatalog.engineFilter != "mlx-lm" || s2.modelCatalog.engineName != "" {
			t.Fatalf("expected pre-refresh fallback to (mlx-lm, \"\"), got (%q, %q)", s2.modelCatalog.engineFilter, s2.modelCatalog.engineName)
		}
	})

	t.Run("timing_race_intermediate_render_does_not_clobber_pending_model_selection", func(t *testing.T) {
		mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx-lm/installation.json"}
		oldGGUF := core.ModelAsset{Name: "Old-Model.gguf", Format: "gguf", Path: "/models/old.gguf", Available: true}
		newGGUF := core.ModelAsset{
			Name: "New-Model.gguf", Format: "gguf", Path: "/models/new.gguf",
			SourceURL: "https://huggingface.co/example/new/resolve/main/New-Model.gguf", Available: true,
		}
		newTask := core.DownloadTask{
			TaskId: "dl-new-gguf", Kind: "model", State: "done", DisplayName: "New Model",
			OutName: "New-Model.gguf", OutDir: "/models", FileName: ptr("New-Model.gguf"), SourceUrl: newGGUF.SourceURL,
		}
		s := newRegistryState("chat", []core.EngineAsset{mlxEng, llamaEng}, []core.ModelAsset{oldGGUF})
		s.lastCandidateInit, s.lastCandidateEngine = true, mlxEng.Name
		s.progress = &inferyard.WorkspaceProgress{}
		s.ingestDownloadStateEvent(newTask)
		s.notifications().items[0].Primary.OnClick()

		// Render benchmark form before asset refresh arrives; reconcileCandidateSelection must not adopt oldGGUF.
		tt := renderThemed(func() { s.candidateFields() }, 1040, 820)
		tt.Close()
		if s.model != "" || s.pendingTaskSelection == nil {
			t.Fatalf("intermediate render clobbered pending selection: model=%q pending=%+v", s.model, s.pendingTaskSelection)
		}

		s.applyRefreshRegistry(refreshBatch{
			registry: core.Registry{Engines: []core.EngineAsset{mlxEng, llamaEng}, Models: []core.ModelAsset{oldGGUF, newGGUF}},
		})
		if s.engine != llamaEng.Name || s.model != newGGUF.Name || s.pendingTaskSelection != nil || s.skipAutoModelAdopt {
			t.Fatalf("expected post-refresh (%q, %q) with cleared pending & adopt flag, got (%q, %q) pending=%+v skip=%v",
				llamaEng.Name, newGGUF.Name, s.engine, s.model, s.pendingTaskSelection, s.skipAutoModelAdopt)
		}
	})
}
