package pages

import (
	"encoding/json"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestWorkspaceSwitcherSeparatesInferenceAndBenchmarkAndRemembersPages(t *testing.T) {
	s := readyState("overview")
	tt := testUI(s.view, 1280, 900)
	tt.Frame()
	if s.activeWorkspace() != workspaceInference {
		t.Fatalf("expected default workspace inference, got %q", s.activeWorkspace())
	}
	for _, want := range []string{"nav.overview", "nav.services", "nav.models", "nav.engines"} {
		if _, ok := tt.Access(l10n.TR(want)); !ok {
			t.Fatalf("missing inference nav item %q", want)
		}
	}
	if _, ok := tt.Access(l10n.TR("nav.reports")); ok {
		t.Fatal("nav.reports must stay hidden in inference workspace")
	}

	click(t, tt, l10n.TR("nav.models"))
	tt.Frame()
	if s.selected != "models" || s.lastInferencePage != "models" {
		t.Fatalf("selected=%q lastInf=%q", s.selected, s.lastInferencePage)
	}
	click(t, tt, l10n.TR("workspace.benchmark.aria"))
	tt.Frame()
	if s.selected != "benchmarks" || s.activeWorkspace() != workspaceBenchmark {
		t.Fatalf("selected=%q ws=%q", s.selected, s.activeWorkspace())
	}
	for _, want := range []string{"nav.benchmarks", "nav.reports"} {
		if _, ok := tt.Access(l10n.TR(want)); !ok {
			t.Fatalf("missing benchmark nav item %q", want)
		}
	}
	if _, ok := tt.Access(l10n.TR("nav.overview")); ok {
		t.Fatal("nav.overview must stay hidden in benchmark workspace")
	}

	click(t, tt, l10n.TR("nav.reports"))
	tt.Frame()
	if s.selected != "reports" || s.lastBenchmarkPage != "reports" {
		t.Fatalf("selected=%q lastBench=%q", s.selected, s.lastBenchmarkPage)
	}
	click(t, tt, l10n.TR("workspace.inference.aria"))
	tt.Frame()
	if s.selected != "models" || s.activeWorkspace() != workspaceInference {
		t.Fatalf("expected models restored, got %q", s.selected)
	}
	click(t, tt, l10n.TR("workspace.benchmark.aria"))
	tt.Frame()
	if s.selected != "reports" || s.activeWorkspace() != workspaceBenchmark {
		t.Fatalf("expected reports restored, got %q", s.selected)
	}
	click(t, tt, l10n.TR("nav.settings"))
	tt.Frame()
	if s.selected != "settings" || s.activeWorkspace() != workspaceBenchmark {
		t.Fatalf("settings did not preserve benchmark workspace: selected=%q ws=%q", s.selected, s.activeWorkspace())
	}
	click(t, tt, l10n.TR("workspace.inference.aria"))
	tt.Frame()
	if s.selected != "models" {
		t.Fatalf("expected models from settings, got %q", s.selected)
	}
	s.selected = "benchmarks"
	tt.Frame()
	click(t, tt, l10n.TR("nav.settings"))
	tt.Frame()
	if s.selected != "settings" || s.activeWorkspace() != workspaceBenchmark {
		t.Fatalf("settings after direct page mutation lost benchmark workspace: selected=%q ws=%q", s.selected, s.activeWorkspace())
	}
}

func TestWorkspaceActivityIndicatorsTrackCrossWorkspaceWork(t *testing.T) {
	s := readyState("overview")
	if s.inferenceWorkspaceActive() || s.benchmarkWorkspaceActive() {
		t.Fatal("expected idle workspaces inactive")
	}
	s.managedServices = []core.EngineState{{ServiceID: "svc-1", State: "running"}}
	if !s.inferenceWorkspaceActive() {
		t.Fatal("running service must mark inference active")
	}
	s.managedServices, s.downloads = nil, []core.DownloadTask{{TaskId: "dl-1", State: "downloading"}}
	if !s.inferenceWorkspaceActive() {
		t.Fatal("active download must mark inference active")
	}
	s.tasks = []core.RunTask{{TaskId: "run-1", State: "running"}}
	if !s.benchmarkWorkspaceActive() {
		t.Fatal("running benchmark task must mark benchmark active")
	}
}

func TestOverviewInstalledRecommendationAndBenchmarkBridges(t *testing.T) {
	engines := []core.EngineAsset{{Name: "llama-cpp · Metal", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}}
	models := []core.ModelAsset{{Name: "Qwen3-8B-Q4_K_M.gguf", Path: "/models/Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true}}
	s := newRegistryState("overview", engines, models)
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"macOS","architecture":"arm64","memory_total_bytes":34359738368}}`)
	qwenVar := inferyard.ModelCatalogVariant{
		ID: "model-qwen3-8b-q4km", Title: inferyard.LocalizedText{En: "Qwen3-8B-Q4_K_M (GGUF)", ZhHans: "Qwen3-8B-Q4_K_M (GGUF)"},
		Format: "gguf", Quantization: "Q4_K_M", Engine: "llama-cpp", RecommendedContext: 16384,
		RecommendedArgs: []string{"-fa", "on", "-ctk", "q8_0"}, CurationTier: "verified",
		Fit: inferyard.ModelCatalogFit{Level: "fits", Backend: "metal", ReasonCode: "fits_recommended_context", MemUsedBytes: 6 * (1 << 30), MemCapBytes: 24 * (1 << 30), MemRatio: 0.25},
	}
	s.ensureModelCatalogUI().snapshots["local"] = inferyard.ModelCatalogSnapshot{
		SchemaVersion: 1, Definition: inferyard.ModelCatalogRecommendationDefinition,
		Spotlight: inferyard.ModelCatalogSpotlight{Primary: &inferyard.ModelCatalogSpotlightPick{Role: "primary", FamilyID: "qwen3-8b", ArtifactID: qwenVar.ID}},
		Families: []inferyard.ModelCatalogFamily{{
			ID: "qwen3-8b", Title: "Qwen3-8B", Publisher: "Qwen", Params: "8B", Architecture: "Qwen3",
			CurationTier: "verified", BestVariant: qwenVar, Variants: []inferyard.ModelCatalogVariant{qwenVar},
		}},
	}

	tt := testUI(s.view, 1280, 1100)
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("overview.rec.action.run_now"), l10n.TR("overview.rec.action.configure_run"))
	click(t, tt, l10n.TR("overview.rec.action.configure_run"))
	tt.Frame()
	if s.selected != "overview" || !s.serviceParams.open || s.serviceParams.engine != "llama-cpp · Metal" || s.serviceParams.model != "Qwen3-8B-Q4_K_M.gguf" || s.serviceParams.contextPreset != "16384" {
		t.Fatalf("unexpected overview configure drawer state: page=%q params=%+v", s.selected, s.serviceParams)
	}
	requireTexts(t, tt, l10n.TR("common.action.start_service"))

	s.serviceParams.open, s.selected = false, "overview"
	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4_K_M.gguf", "llama-cpp · Metal", "llama-cpp", 16384, 8080)
	svc.Model = "/models/Qwen3-8B-Q4_K_M.gguf"
	s.managedServices = []core.EngineState{svc}
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt,
		l10n.TR("overview.rec.action.view_service"),
		l10n.TR("overview.live.manage_services"),
		l10n.TR("services.section.managed"),
		l10n.TR("common.stop"),
		l10n.TR("common.params"),
		l10n.TR("services.card.action.usage_short"),
	)
	// Quick action directly on Overview's live service card opens Params drawer without leaving Overview.
	click(t, tt, l10n.TR("services.card.action.params"))
	tt.Frame()
	if s.selected != "overview" || !s.serviceParams.open || s.serviceParams.mode != serviceParamsModeRunning || s.serviceParams.serviceID != "svc-qwen" {
		t.Fatalf("expected Overview live service card params drawer, page=%q params=%+v", s.selected, s.serviceParams)
	}
	s.serviceParams.open = false
	tt.Frame()
	// Quick Stop on Overview's live service card opens stop confirmation dialog.
	click(t, tt, l10n.TR("common.stop"))
	tt.Frame()
	if s.pendingDestructive.kind != string(destructiveStopService) || s.pendingDestructive.id != "svc-qwen" {
		t.Fatalf("expected Overview live service card stop confirmation, got %+v", s.pendingDestructive)
	}
	s.pendingDestructive = destructiveRequest{}
	tt.Frame()
	click(t, tt, l10n.TR("overview.rec.action.view_service"))
	tt.Frame()
	if s.selected != "services" {
		t.Fatalf("expected View Service CTA to navigate to services, got %q", s.selected)
	}

	s2 := newRegistryState("benchmarks", engines, models)
	s2.openServiceParamsFromSweepItem(core.SweepRecord{}, core.SweepItem{
		SweepPlanItem: core.SweepPlanItem{Request: core.StandaloneStartRequest{Engine: "llama-cpp · Metal", Model: "Qwen3-8B-Q4_K_M.gguf", ContextSize: 32768, ExtraArgs: []string{"-fa", "on"}}},
	})
	if s2.selected != "services" || s2.activeWorkspace() != workspaceInference || !s2.serviceParams.open || s2.serviceParams.contextPreset != "32768" {
		t.Fatalf("sweep Run with Config failed: page=%q ws=%q params=%+v", s2.selected, s2.activeWorkspace(), s2.serviceParams)
	}
	s2.serviceParams.open, s2.selected = false, "reports"
	run := core.ReportRun{Model: "Qwen3-8B-Q4_K_M.gguf", ContextSize: ptr(int64(16384)), Profile: inferyard.StudioProfile{Engine: inferyard.StudioEngine{Family: ptr("llama-cpp")}}}
	if !s2.canRunReportRun("local-report-1", run) {
		t.Fatal("expected matching report run to be runnable")
	}
	s2.openServiceParamsFromReportRun("local-report-1", run)
	if s2.selected != "services" || s2.activeWorkspace() != workspaceInference || !s2.serviceParams.open || s2.serviceParams.contextPreset != "16384" {
		t.Fatalf("report Run with Config failed: page=%q ws=%q params=%+v", s2.selected, s2.activeWorkspace(), s2.serviceParams)
	}

	s3 := readyState("engines")
	s3.device.Snapshot = json.RawMessage(`{"starter_recommendation":{"definition":"starter-recommendation.v1","status":"recommended","engine":"mlx-lm","model_id":"model-qwen3-8b-mlx-4bit","model_title":"Qwen3-8B-MLX-4bit","model_format":"directory"}}`)
	if !s3.recommendedEngineFamilies()["mlx-lm"] || s3.recommendedEngineFamilies()["vllm"] {
		t.Fatal("starter recommended engine family mismatch")
	}
}

func TestAboutCLIVersionFormattingAndSettingsDisplay(t *testing.T) {
	for _, tc := range []struct {
		name, locale string
		probe        core.InferyardProbe
		want         string
	}{
		{"ok en", "en", core.InferyardProbe{Status: "ok", Version: ptr("0.0.35")}, "v0.0.35"},
		{"ok zh", "zh-Hans", core.InferyardProbe{Status: "ok", Version: ptr("0.0.35")}, "v0.0.35"},
		{"outdated en", "en", core.InferyardProbe{Status: "outdated", Version: ptr("0.0.33")}, "v0.0.33 (outdated)"},
		{"outdated zh", "zh-Hans", core.InferyardProbe{Status: "outdated", Version: ptr("0.0.33")}, "v0.0.33（版本过旧）"},
		{"not found en", "en", core.InferyardProbe{Status: "not_found"}, l10n.T("en", "common.not_installed")},
		{"not found zh", "zh-Hans", core.InferyardProbe{Status: "not_found"}, l10n.T("zh-Hans", "common.not_installed")},
		{"not executable en", "en", core.InferyardProbe{Status: "not_executable"}, l10n.T("en", "common.unknown")},
		{"not executable zh", "zh-Hans", core.InferyardProbe{Status: "not_executable"}, l10n.T("zh-Hans", "common.unknown")},
		{"unknown en", "en", core.InferyardProbe{Status: "version_failed"}, l10n.T("en", "common.unknown")},
	} {
		if got := formatAboutCLIVersion(tc.locale, tc.probe); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}

	setTestCoreVersion(t, "0.0.35")
	s := readyState("settings")
	s.ready.CLI = core.InferyardProbe{Status: "ok", Version: ptr("0.0.36")}
	s.buildInfo = func() core.BuildInfo {
		return core.BuildInfo{Version: "0.0.35", BuildTime: "2026-12-04T02:47:55Z", GitCommit: "606074dc"}
	}
	tt := testUI(s.contentView, 1120, 800)
	tt.Frame()
	requireTexts(t, tt, "· CLI v0.0.36")
	requireNoTexts(t, tt, "· CLI v0.0.35")
	s.settingsTab = settingsTabAbout
	tt.Frame()
	requireTexts(t, tt, l10n.TR("common.cli_version_label"), "v0.0.35", "v0.0.36")
	s.ready.CLI, s.settingsTab = core.InferyardProbe{Status: "not_executable"}, settingsTabGeneral
	tt.Frame()
	requireNoTexts(t, tt, "· "+l10n.TR("update.cli_not_installed"))
}

func TestLocalNodeCLIVersionAndRefreshEpochGuard(t *testing.T) {
	s := readyState("services")
	s.ready.CLI = core.InferyardProbe{Status: "ok", Version: ptr("0.0.35"), Source: "builtin"}
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Local Mac", CLIVersion: "0.0.35", Transport: core.NodeTransportLocal},
		Online: true,
	}}
	if got := s.nodeCLIVersion(s.nodes.snapshots[0]); got != "0.0.35" {
		t.Fatalf("nodeCLIVersion(local) = %q, want 0.0.35", got)
	}
	s.ready.CLI = core.InferyardProbe{Status: "not_found"}
	if s.nodeCLIVersion(s.nodes.snapshots[0]) != "" || !strings.Contains(formatAboutCopyText("en", core.BuildInfo{Version: "0.0.35"}, s.ready.CLI), "CLI Version: Not installed") {
		t.Fatal("not_found CLI state mismatch")
	}

	svc, _ := newTestService(t, core.UserSettings{})
	s2 := readyState("overview")
	s2.service, s2.discovering = svc, true
	s2.envState = core.EnvironmentState{Seq: 1, Phase: core.EnvPhaseRunning, TargetVersion: "0.0.35"}
	staleEpoch := s2.settingsSequence()
	rawSource, _ := json.Marshal(core.DownloadSourceHuggingFace)
	updated, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"download_source": rawSource})
	if apiErr != nil {
		t.Fatalf("UpdateSettings failed: %+v", apiErr)
	}
	s2.syncSavedGroups(map[string]json.RawMessage{"download_source": rawSource}, s2.settingsDraft(), updated)
	currentEpoch := s2.settingsSequence()
	if currentEpoch <= staleEpoch {
		t.Fatalf("settings epoch did not advance: stale=%d current=%d", staleEpoch, currentEpoch)
	}
	staleBatch := refreshBatch{
		epoch: staleEpoch, mask: refreshAll,
		device:   core.DeviceResponse{LastError: &core.ApiError{Code: "internal_error", Message: "stale error"}},
		envState: core.EnvironmentState{Seq: 2, Phase: core.EnvPhaseReady},
		ready:    core.Readiness{CLI: core.InferyardProbe{Status: "ok", Version: ptr("0.0.35")}},
	}
	if s2.applyRefreshBatch(staleBatch) || s2.device.LastError != nil || s2.envState.Phase != core.EnvPhaseRunning {
		t.Fatalf("stale-epoch refresh batch leaked stale state: dev=%+v env=%+v", s2.device.LastError, s2.envState)
	}
	freshBatch := staleBatch
	freshBatch.epoch, freshBatch.device = currentEpoch, core.DeviceResponse{}
	if !s2.applyRefreshBatch(freshBatch) || s2.device.LastError != nil || s2.envState.Phase != core.EnvPhaseReady {
		t.Fatalf("fresh refresh batch failed: dev=%+v env=%+v", s2.device.LastError, s2.envState)
	}
}

func TestBuiltinCoreVersionLabelsLocalVsRemote(t *testing.T) {
	setTestCoreVersion(t, "0.0.52")
	s := readyState("settings")
	s.ready.CLI = core.InferyardProbe{Status: "ok", Version: ptr("0.0.52"), Source: "builtin"}
	s.buildInfo = func() core.BuildInfo {
		return core.BuildInfo{Version: "0.0.52", BuildTime: "2026-12-13T00:00:00Z", GitCommit: "abcdef12"}
	}
	tt := testUI(s.contentView, 1120, 800)
	tt.Frame()
	requireTexts(t, tt, "· "+l10n.TRf("common.builtin_core_version", "version", "0.0.52"))
	requireNoTexts(t, tt, "· CLI v0.0.52")

	s.settingsTab = settingsTabAbout
	tt.Frame()
	requireTexts(t, tt, l10n.TR("common.builtin_core_version_label"), "v0.0.52")
	requireNoTexts(t, tt, l10n.TR("common.cli_version_label"))

	// Node config drawer: local node shows Built-in Core label & badge, remote node keeps CLI v{version}.
	sNodes := seedHeadlessNodesState("overview", false)
	sNodes.ready.CLI = core.InferyardProbe{Status: "ok", Version: ptr("0.0.52"), Source: "builtin"}
	sNodes.openNodeConfig(core.LocalNodeID)
	ttNodes := renderThemed(sNodes.view, 1200, 1800)
	requireTexts(t, ttNodes, l10n.TRf("common.builtin_core_version", "version", "0.0.52"), l10n.TR("common.builtin_core_version_label"))
	requireNoTexts(t, ttNodes, "CLI v0.0.52")

	sNodes.openNodeConfig(testWinNodeID)
	ttNodes.Frame()
	requireTexts(t, ttNodes, l10n.TRf("common.cli_version", "version", "0.0.52"), l10n.TR("common.cli_version_label"))
}
