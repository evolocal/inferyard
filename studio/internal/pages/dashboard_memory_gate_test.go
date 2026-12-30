package pages

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type memOverrideBenchBackend struct {
	t3TaskBackend
	preparedReq core.LocalCandidateRequest
	startedReq  core.CandidateRunsRequest
}

func (f *memOverrideBenchBackend) PrepareLocalCandidates(ctx context.Context, req core.LocalCandidateRequest) ([]core.CandidateRun, *core.ApiError) {
	f.preparedReq = req
	return f.t3TaskBackend.PrepareLocalCandidates(ctx, req)
}

func (f *memOverrideBenchBackend) StartCandidateRuns(req core.CandidateRunsRequest) ([]core.RunTask, *core.ApiError) {
	f.startedReq = req
	return f.t3TaskBackend.StartCandidateRuns(req)
}

func TestServiceRescueForceLaunchAndNodeSwitchHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	huge := core.ModelAsset{Name: "Qwen3-32B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(34) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-32B-Q8_0.gguf"}
	tiny := core.ModelAsset{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640) << 20), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-0.6B-Q8_0.gguf"}

	t.Run("remote_drawer_rescue_force_launch_passes_force_memory_override", func(t *testing.T) {
		s := seedHeadlessNodesState("services", false)
		win := &s.nodes.snapshots[1]
		win.Services = nil
		win.DeviceSnapshot.Snapshot = testNodeDeviceJSON("windows", "amd64", "Ryzen 9", 16, "NVIDIA RTX 4060", 8, 1)
		win.AssetsSnapshot.Snapshot = testNodeAssetsJSON(`D:\models`,
			[]inferyard.ScannedModel{
				{Name: huge.Name, Format: "gguf", Available: true, SizeBytes: huge.SizeBytes, ContextLength: huge.ContextLength, Path: `D:\models\` + huge.Name},
				{Name: tiny.Name, Format: "gguf", Available: true, SizeBytes: tiny.SizeBytes, ContextLength: tiny.ContextLength, Path: `D:\models\` + tiny.Name},
			},
			[]inferyard.ScannedEngine{{Path: `D:\engines\llama-server.exe`, Family: "llama-cpp", Version: "b9000", Distribution: "b9000-cuda", InstallMode: "binary", Managed: ptr(true)}},
		)
		var captured core.StandaloneStartRequest
		var called bool
		s.nodes.startTargetServiceFn = func(_ context.Context, _ string, r core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
			captured = r
			called = true
			return core.EngineState{ServiceID: "svc-force", State: "running", ModelName: r.Model, EngineName: r.Engine}, nil
		}
		updates := t2BindRefresh(s, nil)
		s.openServiceParamsDrawerForModelEngine(huge, s.activeRegistry().Engines[0].Name)
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		requireTexts(t, tt, tr("models.launch.rescue.title"), tr("models.launch.rescue.force_launch"))
		t2Assert(t, requireRole(t, tt, ui.RoleButton, tr("common.action.start_service")).Disabled, "primary start must be disabled on over-budget remote model")

		overlayClickSettle(t, tt, tr("models.launch.rescue.force_launch"))
		drainNodeUpdates(t, updates, "remote force launch", func() bool { return called })
		t2Assert(t, captured.ForceMemoryOverride && captured.Model == huge.Name, "expected ForceMemoryOverride=true on remote start, got %+v", captured)
	})

	t.Run("local_exceeds_hardware_offers_switch_to_fitting_remote_node_and_preflight_keeps_security", func(t *testing.T) {
		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{huge, tiny}, c2Snap16G14Free)
		s.nodes.activeID = core.LocalNodeID
		s.nodes.setActiveNodeFn = func(string) *core.ApiError { return nil }
		s.nodes.snapshots = []core.NodeSnapshot{
			{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Mac-16G"}, Online: true, DeviceSnapshot: core.DeviceResponse{Snapshot: json.RawMessage(c2Snap16G14Free)}},
			{Record: core.NodeRecord{NodeID: "gpu-h100", DisplayName: "Lab-H100"}, Online: true, DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("linux", "amd64", "EPYC", 256, "NVIDIA H100", 80, 1)}},
		}
		s.openServiceParamsDrawerForModelEngine(huge, eng.Name)
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		switchLbl := trf("models.launch.rescue.switch_node", "node", "Lab-H100")
		requireRole(t, tt, ui.RoleButton, switchLbl)
		overlayClickSettle(t, tt, switchLbl)
		t2Assert(t, s.activeNodeID() == "gpu-h100", "expected switch to gpu-h100, got %q", s.activeNodeID())

		s2 := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{huge}, c2Snap16G14Free)
		t2Assert(t, !s2.preflightStandaloneStart("services", "", core.StandaloneStartRequest{Model: huge.Name, Engine: eng.Name, ContextSize: 8192}), "preflight without override must block over-budget model")
		t2Assert(t, s2.preflightStandaloneStart("services", "", core.StandaloneStartRequest{Model: huge.Name, Engine: eng.Name, ContextSize: 8192, ForceMemoryOverride: true}), "preflight with ForceMemoryOverride must pass memory check")

		blocked := huge
		blocked.Security = &inferyard.ModelSecurityReport{Verdict: modelguard.VerdictBlock, CanOverride: false}
		s2.registry.Models = []core.ModelAsset{blocked}
		t2Assert(t, !s2.preflightStandaloneStart("services", "", core.StandaloneStartRequest{Model: huge.Name, Engine: eng.Name, ContextSize: 8192, ForceMemoryOverride: true}), "ForceMemoryOverride must NEVER bypass security audit block")
	})
}

func TestDashboardMemoryGateOverrideAndReportBadgeHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	huge := core.ModelAsset{Name: "Qwen3-32B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(34) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-32B-Q8_0.gguf"}
	tiny := core.ModelAsset{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640) << 20), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-0.6B-Q8_0.gguf"}

	t.Run("local_benchmark_blocks_over_budget_and_unlocks_with_override_or_smaller_model", func(t *testing.T) {
		s := newLOCA24TestState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{huge, tiny}, c2Snap16G14Free)
		s.benchFlowOpen = true
		s.engine, s.model = eng.Name, huge.Name
		s.progress = &inferyard.WorkspaceProgress{NextAction: "prepare_candidate", Bundles: []inferyard.BundleProgress{{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"}}}
		s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true}
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		requireTexts(t, tt, tr("dashboard.memory_rescue.title"), tr("dashboard.memory_rescue.switch_lighter"), tr("dashboard.memory_rescue.force_override"))
		startBtn := func() ui.AccessInfo { return requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start")) }
		t2Assert(t, startBtn().Disabled, "start benchmark must be disabled when selected model exceeds budget")

		clickMatchedRole(t, tt, ui.RoleCheckBox, tr("dashboard.memory_rescue.force_override"), false)
		settleFrames(tt)
		t2Assert(t, s.benchForceMemoryOverride, "checkbox must set benchForceMemoryOverride")
		t2Assert(t, !startBtn().Disabled, "checking memory override must unlock start benchmark")

		req := s.localCandidateRequest([]string{inferyard.DefaultBundleCore}, nil)
		t2Assert(t, req != nil && req.ForceMemoryOverride, "localCandidateRequest must carry ForceMemoryOverride=true, got %+v", req)

		runDir := t.TempDir()
		t2Assert(t, os.WriteFile(filepath.Join(runDir, "manifest.json"), []byte(`{}`), 0o600) == nil, "write manifest")
		backend := &memOverrideBenchBackend{
			t3TaskBackend: t3TaskBackend{
				tasks: []core.RunTask{{TaskId: "t-ov", Kind: "run", State: "done", Bundle: ptr(inferyard.DefaultBundleCore), RunPath: ptr(runDir), Exit: &core.RunExit{ExitCode: 0, Completeness: ptr("complete")}}},
			},
		}
		err := runBenchmarkFlow(t.Context(), benchmarkFlowRequest{
			backend:  backend,
			names:    []string{inferyard.DefaultBundleCore},
			bindings: &benchmarkBindings{},
			result: startChainResult{
				workspace:       t.TempDir(),
				localCandidates: []core.CandidateRun{{CandidatePath: "/ws/c1.json", Bundle: inferyard.DefaultBundleCore, ForceMemoryOverride: true}},
				localRequest:    req,
			},
			queued:   func([]string) {},
			announce: func(string) {},
			report:   func([]string, string) {},
		})
		t2Assert(t, err == nil && backend.startedReq.ForceMemoryOverride, "StartCandidateRuns must receive ForceMemoryOverride=true, err=%v req=%+v", err, backend.startedReq)

		overlayClickSettle(t, tt, tr("dashboard.memory_rescue.switch_lighter"))
		settleFrames(tt)
		t2Assert(t, s.model == tiny.Name && !s.benchForceMemoryOverride, "switching to smaller model must update selection and reset override")
		t2Assert(t, !startBtn().Disabled, "smaller runnable model must allow starting benchmark without override")
	})

	t.Run("remote_benchmark_blocks_over_budget_and_passes_override", func(t *testing.T) {
		s := seedHeadlessNodesState("benchmarks", false)
		win := &s.nodes.snapshots[1]
		win.Services = nil
		win.DeviceSnapshot.Snapshot = testNodeDeviceJSON("windows", "amd64", "Ryzen 9", 16, "NVIDIA RTX 4060", 8, 1)
		win.AssetsSnapshot.Snapshot = testNodeAssetsJSON(`D:\models`,
			[]inferyard.ScannedModel{{Name: huge.Name, Format: "gguf", Available: true, SizeBytes: huge.SizeBytes, ContextLength: huge.ContextLength, Path: `D:\models\` + huge.Name}},
			[]inferyard.ScannedEngine{{Path: `D:\engines\llama-server.exe`, Family: "llama-cpp", Version: "b9000", Distribution: "b9000-cuda", InstallMode: "binary", Managed: ptr(true)}},
		)
		var captured core.RemoteCandidateBenchmarkRequest
		var started bool
		s.nodes.startCandidateBenchmarkFn = func(_ context.Context, _ string, r core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError) {
			captured, started = r, true
			return core.RunTask{TaskId: "rem-ov-1", Kind: "run", State: "running", Bundle: ptr(r.Bundles[0])}, nil
		}
		updates := t2BindRefresh(s, nil)
		s.openRemoteNewBenchmark()
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		t2Assert(t, requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start")).Disabled, "remote benchmark start must be disabled for over-budget model")
		clickMatchedRole(t, tt, ui.RoleCheckBox, tr("dashboard.memory_rescue.force_override"), false)
		settleFrames(tt)
		t2Assert(t, !requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start")).Disabled, "remote benchmark start must unlock after override")
		overlayClickSettle(t, tt, tr("dashboard.candidate.start"))
		drainNodeUpdates(t, updates, "remote override benchmark", func() bool { return started && !s.busy })
		t2Assert(t, captured.ForceMemoryOverride && captured.ModelName == huge.Name, "remote benchmark must pass ForceMemoryOverride=true, got %+v", captured)
	})

	t.Run("report_detail_and_share_card_show_memory_override_badge", func(t *testing.T) {
		runs := t3SampleBatchRuns()
		runs[0].MemoryOverride = true
		s := readyState("reports")
		s.openedReport = &reportViewState{reference: "rep-override", index: &core.ReportIndex{Runs: runs}}
		tt := renderThemed(s.view, 1280, 1200)
		defer tt.Close()

		requireTexts(t, tt, tr("reports.detail.memory_override_badge"))
		spec := buildSingleRunShareCard(l10n.LanguageZhHans, runs[0], "")
		t2Assert(t, strings.Contains(spec.Subtitle, l10n.T(l10n.LanguageZhHans, "reports.detail.memory_override_badge")), "share card subtitle must include memory override label, got %q", spec.Subtitle)
	})
}

func TestCatalogIncompatibleDownloadConfirmHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	s := newLOCA24TestState("models", []core.EngineAsset{eng}, nil, c2Snap16G14Free)
	var dlCalls int
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		createModelDownload: func(context.Context, core.CreateDownloadRequest, string) (core.DownloadTask, *core.ApiError) {
			dlCalls++
			return core.DownloadTask{TaskId: "dl-big", Kind: "model", State: "downloading"}, nil
		},
	}
	updates := t2BindRefresh(s, nil)
	fit := inferyard.ModelCatalogFit{
		Level:        catalog.FitIncompatible,
		ReasonCode:   "insufficient_vram",
		MemUsedBytes: 42 << 30,
		MemCapBytes:  12 << 30,
	}
	intent := modelDownloadIntent{
		Title:           "Qwen3-72B-Q4_K_M",
		ModelID:         "model-qwen3-72b-q4km",
		Format:          "gguf",
		PreferredEngine: "llama-cpp",
		SourceURL:       "https://huggingface.co/Qwen/Qwen3-72B-GGUF/resolve/main/Qwen3-72B-Q4_K_M.gguf",
		CatalogFit:      &fit,
	}
	s.requestModelDownload(intent)
	t2Assert(t, s.pendingModelDownload != nil && s.pendingModelDownload.plan.Kind == modelDownloadMemoryIncompatible, "incompatible catalog model must open confirm dialog even when engine is installed")

	tt := renderThemed(s.view, 1280, 1200)
	defer tt.Close()

	warnText := trf("downloads.confirm.memory_warning_cap", "est", formatMemoryGiB(42.0), "cap", formatMemoryGiB(12.0))
	saveOnlyLbl := tr("downloads.confirm.action.save_only")
	requireTexts(t, tt, tr("downloads.confirm.title.memory_incompatible"), warnText, saveOnlyLbl)
	click(t, tt, saveOnlyLbl)
	drainNodeUpdates(t, updates, "save-only download", func() bool { return !s.busy && dlCalls == 1 })
	t2Assert(t, dlCalls == 1 && s.pendingModelDownload == nil, "clicking save-only must trigger download and close dialog")
}
