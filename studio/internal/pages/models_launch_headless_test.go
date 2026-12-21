package pages

import (
	"encoding/json"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

const testLowMemorySnapshot = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M2","logical_cpus":8,"memory_total_bytes":8589934592,"memory_available_bytes":4294967296,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M2","memory_total_bytes":8589934592}]}}}`

func newLOCA24TestState(page string, engines []core.EngineAsset, models []core.ModelAsset, snap string) *viewState {
	s := newRegistryState(page, engines, models)
	s.loaded = true
	if snap != "" {
		s.device.Snapshot = json.RawMessage(snap)
	}
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	return s
}

func TestDownloadCompletionRoutingHeadless(t *testing.T) {
	eng := core.EngineAsset{Name: "llama.cpp · b12973", Family: "llama-cpp", Backend: "metal", Version: "b12973", Path: "/engines/llama"}
	modA := core.ModelAsset{Name: "Qwen3-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(3 << 30)), Path: "/models/Qwen3-4B-Q4_K_M.gguf", SourceURL: "https://example.com/qwen3-4b.gguf"}
	modB := core.ModelAsset{Name: "Gemma3-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(3 << 30)), Path: "/models/Gemma3-4B-Q4_K_M.gguf", SourceURL: "https://example.com/gemma3-4b.gguf"}
	doneAt := "2026-12-21T12:00:00Z"

	t.Run("inference_ready_routes_to_start_and_missing_engine_routes_to_installed", func(t *testing.T) {
		task := core.DownloadTask{
			TaskId:      "dl-infer-1",
			Kind:        "model",
			State:       "done",
			DisplayName: modA.Name,
			OutName:     modA.Name,
			SourceUrl:   modA.SourceURL,
			FinishedAt:  &doneAt,
		}
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{modA}, testAppleSiliconSnapshot)
		s.recordDownloadOrigin(task.TaskId, downloadOriginInference)
		s.downloads = []core.DownloadTask{task}

		act := s.downloadCompletionActionFor(task)
		t2Assert(t, act.mode == completionStartModel && act.cardLabelKey == "common.action.start_model" && act.notifLabelKey == "notif.action.start_model", "expected inference ready model completion to start model, got %+v", act)

		s.pushDownloadDoneNotification("dl:infer:done", task)
		notifs := s.notifications().items
		t2Assert(t, len(notifs) == 1 && notifs[0].Primary != nil && notifs[0].Primary.Label == tr("notif.action.start_model"), "expected start model notification action")

		// Missing compatible engine -> view installed + highlight target model.
		sNoEng := newLOCA24TestState("overview", nil, []core.ModelAsset{modA}, testAppleSiliconSnapshot)
		sNoEng.recordDownloadOrigin(task.TaskId, downloadOriginInference)
		sNoEng.downloads = []core.DownloadTask{task}
		actNoEng := sNoEng.downloadCompletionActionFor(task)
		t2Assert(t, actNoEng.mode == completionViewInstalled && actNoEng.cardLabelKey == "downloads.action.view_installed", "expected view installed when engine missing")
		actNoEng.onClick()
		t2Assert(t, sNoEng.selected == "models" && sNoEng.modelsTab == modelsTabInstalled && sNoEng.installedFocusModel == installedModelKey(modA), "expected jump to Installed tab focused on downloaded model")
	})

	t.Run("loca21_benchmark_origin_preserved_across_page_switches_and_concurrent_downloads", func(t *testing.T) {
		benchTask := core.DownloadTask{
			TaskId:      "dl-bench-1",
			Kind:        "model",
			State:       "done",
			DisplayName: modA.Name,
			OutName:     modA.Name,
			SourceUrl:   modA.SourceURL,
			FinishedAt:  &doneAt,
		}
		inferTask := core.DownloadTask{
			TaskId:      "dl-infer-2",
			Kind:        "model",
			State:       "done",
			DisplayName: modB.Name,
			OutName:     modB.Name,
			SourceUrl:   modB.SourceURL,
			FinishedAt:  &doneAt,
		}
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{modA, modB}, testAppleSiliconSnapshot)
		// Simulate LOCA-21: opened Models from Benchmark missing-model CTA.
		s.modelsReturn = s.modelsReturnToBenchmark()
		t2Assert(t, s.currentDownloadOrigin() == downloadOriginBenchmark, "expected benchmark origin from LOCA-21 return context")
		s.recordDownloadOrigin(benchTask.TaskId, s.currentDownloadOrigin())

		// User switches away to Overview (inference workspace) and starts another download concurrently.
		s.navigateToNow("overview", "")
		t2Assert(t, s.currentDownloadOrigin() == downloadOriginInference, "expected inference origin on overview")
		s.recordDownloadOrigin(inferTask.TaskId, s.currentDownloadOrigin())

		s.downloads = []core.DownloadTask{benchTask, inferTask}
		benchAct := s.downloadCompletionActionFor(benchTask)
		inferAct := s.downloadCompletionActionFor(inferTask)
		t2Assert(t, benchAct.mode == completionGoBenchmark, "LOCA-21 task must keep benchmark completion after switching to overview")
		t2Assert(t, inferAct.mode == completionStartModel, "concurrent inference task must route to start model")

		// Clicking LOCA-21 completion returns to Benchmarks and restores engine + model.
		benchAct.onClick()
		t2Assert(t, s.selected == "benchmarks" && s.benchFlowOpen && s.engine == eng.Name && s.model == modA.Name, "LOCA-21 completion must return to benchmarks with engine=%q model=%q, got page=%q engine=%q model=%q", eng.Name, modA.Name, s.selected, s.engine, s.model)

		// Even while on Benchmarks page, the earlier inference-origin task still routes to Start Model.
		t2Assert(t, s.downloadCompletionActionFor(inferTask).mode == completionStartModel, "inference task must not drift to benchmark after switching workspace")

		// Restored legacy task with no recorded origin falls back to current workspace.
		legacyTask := core.DownloadTask{TaskId: "dl-restored-legacy", Kind: "model", State: "done", DisplayName: modB.Name, OutName: modB.Name, SourceUrl: modB.SourceURL}
		t2Assert(t, s.downloadCompletionActionFor(legacyTask).mode == completionGoBenchmark, "restored task on benchmark workspace falls back to benchmark")
		s.navigateToNow("overview", "")
		t2Assert(t, s.downloadCompletionActionFor(legacyTask).mode == completionStartModel, "restored task on inference workspace falls back to start model")
	})
}

func TestModelsEntryAndDownloadableCTAHeadless(t *testing.T) {
	eng := core.EngineAsset{Name: "llama.cpp · b12973", Family: "llama-cpp", Backend: "metal", Version: "b12973", Path: "/engines/llama"}
	mod1 := core.ModelAsset{Name: "Alpha-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), Path: "/models/Alpha-4B-Q4_K_M.gguf", SourceURL: "https://example.com/alpha.gguf"}
	mod2 := core.ModelAsset{Name: "Beta-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), Path: "/models/Beta-4B-Q4_K_M.gguf", SourceURL: "https://example.com/beta.gguf"}

	t.Run("default_tab_empty_vs_installed_and_manual_choice_respected", func(t *testing.T) {
		// Empty machine lands on Recommended.
		emptyS := newLOCA24TestState("overview", nil, nil, testAppleSiliconSnapshot)
		emptyTT := renderThemed(emptyS.view, 1280, 1400)
		defer emptyTT.Close()
		overlayClickSettle(t, emptyTT, tr("nav.models"))
		t2Assert(t, emptyS.modelsTab == modelsTabRecommended, "empty machine should land on Recommended")

		// Machine with installed models lands on Installed and respects manual tab pick.
		s := newLOCA24TestState("overview", []core.EngineAsset{eng}, []core.ModelAsset{mod1}, testAppleSiliconSnapshot)
		tt := renderThemed(s.view, 1280, 1600)
		defer tt.Close()
		overlayClickSettle(t, tt, tr("nav.models"))
		t2Assert(t, s.modelsTab == modelsTabInstalled, "machine with models should land on Installed")
		requireTexts(t, tt, mod1.Name)

		// User manually picks Recommended; navigating away and back or clicking Models again must keep Recommended.
		overlayClickSettle(t, tt, tr("models.tab.recommended"))
		t2Assert(t, s.modelsTab == modelsTabRecommended, "manual switch to Recommended")
		overlayClickSettle(t, tt, tr("nav.services"))
		overlayClickSettle(t, tt, tr("nav.models"))
		t2Assert(t, s.modelsTab == modelsTabRecommended, "manual tab choice must persist across page switches")
		overlayClickSettle(t, tt, tr("nav.models"))
		t2Assert(t, s.modelsTab == modelsTabRecommended, "re-clicking Models sidebar nav must not force reset to Recommended/Installed")

		// Services empty state 'Open Models' goes directly to Installed.
		overlayClickSettle(t, tt, tr("nav.services"))
		overlayClickSettle(t, tt, tr("common.action.open_models"))
		t2Assert(t, s.selected == "models" && s.modelsTab == modelsTabInstalled, "services empty Open Models must jump to Installed")
	})

	t.Run("header_start_model_preselects_latest_downloaded_launchable_model", func(t *testing.T) {
		t1, t2 := "2026-12-21T10:00:00Z", "2026-12-21T11:30:00Z"
		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{mod1, mod2}, testAppleSiliconSnapshot)
		s.downloads = []core.DownloadTask{
			{TaskId: "dl-1", Kind: "model", State: "done", DisplayName: mod1.Name, OutName: mod1.Name, SourceUrl: mod1.SourceURL, FinishedAt: &t1},
			{TaskId: "dl-2", Kind: "model", State: "done", DisplayName: mod2.Name, OutName: mod2.Name, SourceUrl: mod2.SourceURL, FinishedAt: &t2},
		}
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		overlayClickSettle(t, tt, tr("common.action.start_model"))
		t2Assert(t, s.serviceParams.open && s.serviceParams.model == mod2.Name && s.serviceParams.engine == eng.Name, "expected header + Start Model to preselect latest downloaded model %q with %q, got model=%q engine=%q", mod2.Name, eng.Name, s.serviceParams.model, s.serviceParams.engine)
	})

	t.Run("downloadable_installed_card_offers_actionable_start_or_view_installed", func(t *testing.T) {
		qwen06, ok := core.CatalogEntryByID("model-qwen3-0.6b-q8")
		t2Assert(t, ok, "missing catalog entry model-qwen3-0.6b-q8")
		installedQwen := core.ModelAsset{
			Name:      "Qwen3-0.6B-Q8_0.gguf",
			Format:    "gguf",
			Available: true,
			SizeBytes: ptr(int64(700 << 20)),
			Path:      "/models/Qwen3-0.6B-Q8_0.gguf",
			SourceURL: qwen06.URL,
		}

		// With compatible engine missing: downloadable card shows actionable "View Installed" instead of static badge.
		sNoEng := newLOCA24TestState("models", nil, []core.ModelAsset{installedQwen}, testAppleSiliconSnapshot)
		sNoEng.modelsTab = modelsTabDownloadable
		sNoEng.modelLibrary.catalogQuery = "Qwen3-0.6B"
		ttNoEng := renderThemed(sNoEng.view, 1280, 1800)
		defer ttNoEng.Close()
		viewBtn := requireRole(t, ttNoEng, ui.RoleButton, tr("downloads.action.view_installed")+" · Qwen3-0.6B")
		t2Assert(t, !viewBtn.Disabled, "View Installed CTA should be enabled")
		overlayClickSettle(t, ttNoEng, tr("downloads.action.view_installed")+" · Qwen3-0.6B")
		t2Assert(t, sNoEng.modelsTab == modelsTabInstalled && sNoEng.installedFocusModel == installedModelKey(installedQwen), "View Installed CTA should jump to Installed and focus model")

		// With compatible engine ready: downloadable card shows actionable Start button.
		sReady := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{installedQwen}, testAppleSiliconSnapshot)
		sReady.modelsTab = modelsTabDownloadable
		sReady.modelLibrary.catalogQuery = "Qwen3-0.6B"
		ttReady := renderThemed(sReady.view, 1280, 1800)
		defer ttReady.Close()
		startBtn := requireRole(t, ttReady, ui.RoleButton, tr("common.start")+" · Qwen3-0.6B")
		t2Assert(t, !startBtn.Disabled, "Start CTA on downloadable card should be enabled")
	})
}

func TestOverviewLocalModelPriorityHeadless(t *testing.T) {
	eng := core.EngineAsset{Name: "llama.cpp · b12973", Family: "llama-cpp", Backend: "metal", Version: "b12973", Path: "/engines/llama"}
	modDL := core.ModelAsset{Name: "Downloaded-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), Path: "/models/Downloaded-4B-Q4_K_M.gguf", SourceURL: "https://example.com/dl.gguf"}
	modUsed := core.ModelAsset{Name: "Used-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), Path: "/models/Used-4B-Q4_K_M.gguf", SourceURL: "https://example.com/used.gguf"}

	t.Run("shows_recent_download_when_idle_and_hides_when_running", func(t *testing.T) {
		doneAt := "2026-12-21T12:00:00Z"
		s := newLOCA24TestState("overview", []core.EngineAsset{eng}, []core.ModelAsset{modDL, modUsed}, testAppleSiliconSnapshot)
		s.downloads = []core.DownloadTask{{TaskId: "dl-recent", Kind: "model", State: "done", DisplayName: modDL.Name, OutName: modDL.Name, SourceUrl: modDL.SourceURL, FinishedAt: &doneAt}}
		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()

		requireTexts(t, tt, tr("overview.local_ready.heading"), tr("overview.local_ready.badge.recent_download"), modDL.Name)

		// If a more recently used preset exists, Overview prefers Recently Used.
		s.recentServices = []core.ServicePreset{{Model: modUsed.Name, Engine: eng.Name, ContextSize: 8192, LastStartedAt: "2026-12-21T13:00:00Z"}}
		settleFrames(tt)
		requireTexts(t, tt, tr("overview.local_ready.badge.recent_used"), modUsed.Name)

		// Once a managed service is running, hide the idle local model card.
		s.managedServices = []core.EngineState{runningStandaloneSvc("svc-1", modUsed.Name, eng.Name, "llama-cpp", 8192, 48857)}
		settleFrames(tt)
		requireNoTexts(t, tt, tr("overview.local_ready.badge.recent_used"))
	})

	t.Run("offers_install_engine_when_local_model_has_no_compatible_engine", func(t *testing.T) {
		s := newLOCA24TestState("overview", nil, []core.ModelAsset{modDL}, testAppleSiliconSnapshot)
		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()

		requireTexts(t, tt, tr("overview.local_ready.heading"), modDL.Name)
		installPrefix := trf("models.card.install_engine", "engine", modelEngineLabel(core.EngineAsset{Family: "llama-cpp"}))
		requireTexts(t, tt, installPrefix)
	})
}

func TestInstalledModelLaunchAndBudgetFallbackHeadless(t *testing.T) {
	eng := core.EngineAsset{Name: "llama.cpp · b12973", Family: "llama-cpp", Backend: "metal", Version: "b12973", Path: "/engines/llama"}
	smallMod := core.ModelAsset{Name: "Small-2B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Small-2B-Q4_K_M.gguf"}
	hugeMod := core.ModelAsset{Name: "Huge-32B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(18 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Huge-32B-Q4_K_M.gguf"}

	t.Run("direct_launch_within_budget_and_separate_configure_button", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{smallMod}, testAppleSiliconSnapshot)
		tt := renderThemed(s.view, 1280, 1600)
		defer tt.Close()

		// Separate configure button opens preselected serviceParams drawer.
		overlayClickSettle(t, tt, tr("models.card.configure")+" · "+smallMod.Name)
		t2Assert(t, s.serviceParams.open && s.serviceParams.model == smallMod.Name && s.serviceParams.engine == eng.Name, "configure button must open preselected params drawer")
		overlayClickSettle(t, tt, tr("common.cancel"))
		t2Assert(t, !s.serviceParams.open, "drawer closed")

		// Primary launch button within budget launches directly without opening drawer.
		overlayClickSettle(t, tt, tr("common.start")+" · "+smallMod.Name)
		t2Assert(t, !s.serviceParams.open && !s.standalone.drawerOpen, "launch within budget should start directly without opening drawer")
		t2Assert(t, s.standalone.lastModel == smallMod.Name && s.failure == nil, "direct launch should record lastModel without memory failure")
	})

	t.Run("over_budget_opens_preselected_params_drawer_instead_of_failing", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{hugeMod}, testLowMemorySnapshot)
		tt := renderThemed(s.view, 1280, 1600)
		defer tt.Close()

		overlayClickSettle(t, tt, tr("common.start")+" · "+hugeMod.Name)
		t2Assert(t, s.serviceParams.open && s.serviceParams.model == hugeMod.Name && s.serviceParams.engine == eng.Name, "over-budget launch must open preselected params drawer, got open=%v model=%q engine=%q", s.serviceParams.open, s.serviceParams.model, s.serviceParams.engine)
		t2Assert(t, s.failure == nil, "over-budget fallback should open drawer cleanly without error banner")
	})
}
