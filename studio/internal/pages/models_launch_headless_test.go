package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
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

	t.Run("remote_budget_fallback_running_guard_and_catalog_isolation", func(t *testing.T) {
		// 1. Remote over-budget opens preselected drawer instead of launching directly.
		s := seedHeadlessNodesState("models", false)
		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()
		reg := s.activeRegistry()
		m, e := reg.Models[0], reg.Engines[0]
		sent := make(chan string, 1)
		s.nodes.startTargetServiceFn = func(_ context.Context, _ string, r core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
			sent <- r.Model
			return core.EngineState{}, core.Err("internal_error")
		}
		t2BindRefresh(s, nil)
		overlayClickSettle(t, tt, tr("nodes.lib.serve_on_node")+" · "+m.Name)
		select {
		case got := <-sent:
			t.Fatalf("remote over-budget should not launch %s directly", got)
		case <-time.After(150 * time.Millisecond):
		}
		t2Assert(t, s.serviceParams.open && s.serviceParams.model == m.Name && s.serviceParams.engine == e.Name, "remote over-budget must open preselected params drawer")

		// 2. Running remote service shows View Service and never implicitly stops it.
		s.serviceParams.open = false
		id := core.ServiceIDFor(m.Name, e.Name)
		s.nodes.snapshots[1].Services = []core.EngineState{runningStandaloneSvc(id, m.Name, e.Name, e.Family, 8192, 48857)}
		stop := make(chan string, 1)
		s.nodes.stopTargetServiceFn = func(_ context.Context, _ string, sid string) (core.EngineState, *core.ApiError) {
			stop <- sid
			return core.EngineState{}, core.Err("internal_error")
		}
		settleFrames(tt)
		requireRole(t, tt, ui.RoleButton, tr("overview.rec.action.view_service")+" · "+m.Name)
		s.launchModelWithBudgetFallback(m, e.Name)
		select {
		case sid := <-stop:
			t.Fatalf("one-click launch must not implicitly stop running remote service %s", sid)
		case <-time.After(150 * time.Millisecond):
		}
		t2Assert(t, s.selected == "services", "one-click launch on already running service should navigate to services")

		// 3. Local installed models must not hide remote downloadable CTA.
		sIso := seedHeadlessNodesState("models", false)
		entry, ok := core.CatalogEntryByID("model-qwen3-0.6b-q8")
		t2Assert(t, ok, "missing catalog entry")
		sIso.device = sIso.nodes.snapshots[1].DeviceSnapshot
		sIso.nodes.snapshots[0].DeviceSnapshot = sIso.device
		sIso.nodes.snapshots[0].Record.OS, sIso.nodes.snapshots[0].Record.Platform, sIso.nodes.snapshots[0].Record.Arch = "windows", "windows/amd64", "amd64"
		sIso.registry.Models = []core.ModelAsset{{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-0.6B-Q8_0.gguf", SourceURL: entry.URL, SizeBytes: ptr(int64(700 << 20))}}
		sIso.registry.Engines = []core.EngineAsset{{Name: "llama.cpp · b12973 CUDA", Family: "llama-cpp", Backend: "cuda", Version: "b12973", Path: "/engines/llama-cuda"}}
		sIso.checks = eligibleChecks(sIso.registry.Engines...)
		sIso.modelLibrary.catalogQuery = "Qwen3-0.6B"
		ttIso := renderThemed(sIso.view, 1280, 2000)
		defer ttIso.Close()
		overlayClickSettle(t, ttIso, tr("models.tab.downloadable"))
		requireRole(t, ttIso, ui.RoleButton, trf("downloads.model_drawer.download_this_label", "id", entry.ID))
	})

	t.Run("loca21_origin_engine_empty_tab_switch_node_switch_and_focus_pagination", func(t *testing.T) {
		// 1. LOCA-21 preserves the originating benchmark engine even after user switches engines.
		engA := core.EngineAsset{Name: "llama.cpp · b12973", Family: "llama-cpp", Backend: "metal", Version: "b12973", Path: "/engines/llama-a"}
		engB := core.EngineAsset{Name: "llama.cpp · b12974", Family: "llama-cpp", Backend: "metal", Version: "b12974", Path: "/engines/llama-b"}
		sEng := newLOCA24TestState("benchmarks", []core.EngineAsset{engA, engB}, nil, testAppleSiliconSnapshot)
		sEng.engine = engA.Name
		sEng.browseModelsForEngine(engA.Name, sEng.modelsReturnToBenchmark())
		up := t2BindRefresh(sEng, nil)
		entry, ok := core.CatalogEntryByID("model-qwen3-0.6b-q8")
		t2Assert(t, ok, "missing catalog entry")
		task := core.DownloadTask{TaskId: "bench-orig-eng", State: "downloading", Kind: "model", SourceUrl: entry.URL, OutName: "Qwen3-0.6B-Q8_0.gguf"}
		sEng.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
			createModelDownload: func(context.Context, core.CreateDownloadRequest, string) (core.DownloadTask, *core.ApiError) {
				return task, nil
			},
		}
		sEng.requestModelDownload(localCatalogEntryDownloadIntent(entry, core.DownloadSourceHuggingFace, entry.URL))
		drainNodeUpdates(t, up, "queue", func() bool { return !sEng.busy })
		sEng.newBenchmarkWithSelection(engB.Name, "")
		task.State = "done"
		sEng.registry.Models = []core.ModelAsset{{Name: task.OutName, Format: "gguf", Available: true, Path: "/models/" + task.OutName, SourceURL: entry.URL}}
		sEng.navigateToNow("overview", "")
		sEng.pushDownloadDoneNotification("done-orig-eng", task)
		notifs := sEng.notifications().items
		t2Assert(t, len(notifs) == 1 && notifs[0].Primary != nil && notifs[0].Primary.Label == tr("notif.action.go_benchmark"), "expected benchmark notification")
		notifs[0].Primary.OnClick()
		t2Assert(t, sEng.engine == engA.Name && sEng.model == task.OutName, "expected origin engine %q and model %q, got engine=%q model=%q", engA.Name, task.OutName, sEng.engine, sEng.model)

		// 2. Empty Installed tab 'View Recommendations' button switches back to Recommended cleanly.
		sTab := newLOCA24TestState("models", nil, nil, testAppleSiliconSnapshot)
		ttTab := renderThemed(sTab.view, 1280, 1700)
		defer ttTab.Close()
		overlayClickSettle(t, ttTab, tr("models.tab.installed"))
		overlayClickSettle(t, ttTab, tr("overview.action.view_recommendations"))
		t2Assert(t, sTab.modelsTab == modelsTabRecommended, "View Recommendations from empty Installed tab must switch to Recommended")

		// 3. First switch to remote node initializes tab from remote inventory instead of leaking local tab.
		sNode := seedHeadlessNodesState("models", false)
		sNode.selectViewNode(core.LocalNodeID)
		ttNode := renderThemed(sNode.view, 1280, 1800)
		defer ttNode.Close()
		overlayClickSettle(t, ttNode, tr("models.tab.downloadable"))
		sNode.selectViewNode(testWinNodeID)
		settleFrames(ttNode)
		t2Assert(t, sNode.modelsTab == modelsTabInstalled, "first switch to remote node with models must land on Installed, got %d", sNode.modelsTab)

		// 4. Installed tab tiles all models without pagination; focusing the 16th model scrolls it into the 900px viewport once without hijacking subsequent manual scroll.
		var ms []core.ModelAsset
		for i := 0; i < 16; i++ {
			n := fmt.Sprintf("Demo-%02d-Q4.gguf", i)
			ms = append(ms, core.ModelAsset{Name: n, Format: "gguf", Path: "/models/" + n, Available: true, SizeBytes: ptr(int64(2 << 30))})
		}
		target := ms[len(ms)-1]
		sPage := newLOCA24TestState("overview", nil, ms, testAppleSiliconSnapshot)
		sPage.downloads = []core.DownloadTask{{TaskId: "d-page", State: "done", Kind: "model", OutName: target.Name}}
		ttPage := renderThemed(sPage.view, 1280, 900)
		defer ttPage.Close()
		overlayClickSettle(t, ttPage, tr("downloads.action.view_installed"))
		t2Assert(t, sPage.installedFocusModel == installedModelKey(target), "focused model should stay highlighted on installed tab")
		t2Assert(t, !sPage.installedFocusScroll, "one-shot focus scroll must be consumed after mount")
		tb := requireRole(t, ttPage, ui.RoleGroup, target.Name).Bounds
		t2Assert(t, tb.H > 0 && tb.Y >= 0 && tb.Y+tb.H <= 900, "focused model must scroll into 900px viewport, got %+v", tb)
		if _, ok := ttPage.AccessNamed(tr("models.pagination.prev") + " · " + tr("models.section.installed_models")); ok {
			t.Fatalf("installed tab must not render pagination")
		}
		// Manual scroll back to top must stick across subsequent frames while highlight remains.
		ttPage.Scroll(ui.Point{X: 760, Y: 500}, 0, -2000)
		settleFrames(ttPage)
		fb := requireRole(t, ttPage, ui.RoleGroup, ms[0].Name).Bounds
		t2Assert(t, fb.H > 0 && fb.Y >= 0 && fb.Y < 450, "manual scroll back to top must not be hijacked, first card bounds=%+v", fb)
	})

	t.Run("installed_card_engine_scoped_remote_and_checking_chat", func(t *testing.T) {
		// 1. Remote card scopes View Service to the selected engine (running/starting) and keeps Launch when switching engines.
		sRem := seedHeadlessNodesState("models", false)
		node := &sRem.nodes.snapshots[1]
		node.AssetsSnapshot.Snapshot = testNodeAssetsJSON(`D:\models`,
			[]inferyard.ScannedModel{{Name: "Gemma-4-26B-Q4_K_M", Format: "gguf", Architecture: ptr("gemma4"), Path: `D:\models\Gemma-4-26B-Q4_K_M.gguf`, SizeBytes: ptr(int64(14 << 30)), Available: true}},
			[]inferyard.ScannedEngine{
				{Path: `D:\engines\llama\llama-server.exe`, Family: "llama-cpp", Version: "b12973", Distribution: "b12973-cuda", InstallMode: "binary", Managed: ptr(true)},
				{Path: `D:\engines\polystrata\polystrata.exe`, Family: "polystrata", Version: "1.0", Distribution: "1.0-cuda", InstallMode: "binary", Managed: ptr(true)},
			},
		)
		reg := sRem.activeRegistry()
		rm := reg.Models[0]
		ch := sRem.modelEngineChoices(rm, sRem.modelEngineInventory(reg.Engines))
		t2Assert(t, len(ch.ready) == 2, "expected 2 ready remote engines, got %d", len(ch.ready))
		engA, engB := ch.ready[0], ch.ready[1]
		startingSvc := runningStandaloneSvc("", rm.Name, engA.Name, engA.Family, 8192, 48857)
		startingSvc.State = "starting"
		node.Services = []core.EngineState{startingSvc}
		ttRem := renderThemed(sRem.view, 1400, 1400)
		defer ttRem.Close()
		requireRole(t, ttRem, ui.RoleButton, tr("overview.rec.action.view_service")+" · "+rm.Name)

		node.Services = []core.EngineState{runningStandaloneSvc("", rm.Name, engA.Name, engA.Family, 8192, 48857)}
		settleFrames(ttRem)
		overlayClickSettle(t, ttRem, tr("models.card.compare")+" · "+rm.Name)
		overlayClickSettle(t, ttRem, trf("models.card.select_engine", "engine", modelEngineLabel(engB)))
		requireRole(t, ttRem, ui.RoleButton, tr("nodes.lib.serve_on_node")+" · "+rm.Name)
		requireRole(t, ttRem, ui.RoleButton, tr("models.serve.action.chat")+" · "+rm.Name)

		// 2. Local running card retains Stop and Chat while the sole engine is re-checking.
		sChk := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{smallMod}, testAppleSiliconSnapshot)
		sChk.managedServices = []core.EngineState{runningStandaloneSvc("", smallMod.Name, eng.Name, eng.Family, 8192, 48857)}
		sChk.checks.Engines[eng.Name] = core.EngineEligibility{State: core.EngineCheckChecking}
		ttChk := renderThemed(sChk.view, 1280, 1400)
		defer ttChk.Close()
		requireRole(t, ttChk, ui.RoleButton, tr("common.stop")+" · "+smallMod.Name)
		requireRole(t, ttChk, ui.RoleButton, tr("models.serve.action.chat")+" · "+smallMod.Name)
	})
}
