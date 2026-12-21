package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

const t1AppleM4Snap = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4 Max","logical_cpus":16,"memory_total_bytes":68719476736,"memory_available_bytes":51539607552,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4 Max","memory_total_bytes":68719476736}]}}}`

func t1ClickSeq(t *testing.T, tt *ui.Tester, labels ...string) {
	t.Helper()
	for _, lbl := range labels {
		overlayClickSettle(t, tt, lbl)
	}
}
func t1Updates(s *viewState) chan func() {
	ch := make(chan func(), 16)
	s.updateWindow = func(fn func()) { ch <- fn }
	return ch
}
func t1Poll(t *testing.T, desc string, pred func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
		if pred() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", desc)
}
func t1StubAppleDevice(t *testing.T, totalGB, availGB int64, calls *atomic.Int32) {
	t.Helper()
	t.Cleanup(core.SetTestInspectDevice(func(context.Context, platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		if calls != nil {
			calls.Add(1)
		}
		return &platforms.DeviceCheckExecution{ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{}, Details: map[string]any{
			"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
			"hardware": map[string]any{"os": "darwin", "arch": "arm64", "cpu_model": "Apple M4", "logical_cpus": 10, "apple_silicon": true, "memory_total_bytes": totalGB << 30, "memory_available_bytes": availGB << 30},
		}}, nil
	}))
}
func t1StubScanAssets(t *testing.T, models, engines []map[string]any) {
	t.Helper()
	t.Cleanup(core.SetTestScanAssets(func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{ExitCode: 0, Status: "scanned", Completeness: "complete", Limitations: []string{}, Details: map[string]any{
			"definition": inferyard.AssetScanDefinition, "model_requests_sent": 0, "models": models, "engines": engines,
		}}, nil
	}))
}
func t1WaitRegistry(t *testing.T, svc *core.Service, minM, minE int) (reg core.Registry) {
	t.Helper()
	t1Poll(t, "scanned registry", func() bool {
		reg = svc.Registry()
		return !reg.Refreshing && len(reg.Models) >= minM && len(reg.Engines) >= minE
	})
	return reg
}
func t1WriteMLXFixture(t *testing.T, root, modelName, pyBin string) (modelDir, instPath string, inst map[string]any) {
	t.Helper()
	modelDir = filepath.Join(root, "models", modelName)
	writeTestFile(t, filepath.Join(modelDir, "config.json"), []byte(`{"model_type":"qwen3","max_position_embeddings":131072,"quantization":{"bits":4,"group_size":64}}`))
	writeTestFile(t, filepath.Join(modelDir, "model.safetensors"), []byte("weights"))
	if pyBin == "" {
		pyBin = filepath.Join(root, "venv", "bin", "python")
		writeTestFile(t, pyBin, []byte("#!/bin/sh\nexit 0\n"))
		t1Must(t, os.Chmod(pyBin, 0o755) == nil, "chmod pyBin")
	}
	instDir := filepath.Join(root, "engines", "mlx-lm")
	inst = map[string]any{"schema_version": 3, "definition": "local-engine-installation.v1", "family": "mlx-lm", "executable": pyBin, "working_directory": instDir, "runtime_roots": []string{instDir, filepath.Dir(pyBin)}, "environment": map[string]string{}}
	raw, _ := json.Marshal(inst)
	instPath = filepath.Join(instDir, "installation.json")
	writeTestFile(t, instPath, raw)
	return
}
func t1FindPython(t *testing.T) string {
	t.Helper()
	for _, name := range pick(runtime.GOOS == "windows", []string{"python", "python3"}, []string{"python3", "python"}) {
		if p, err := exec.LookPath(name); err == nil {
			out, oErr := exec.Command(p, "-c", "import sys; print(sys.executable)").Output()
			exe := strings.TrimSpace(string(out))
			if st, sErr := os.Stat(exe); oErr == nil && sErr == nil && filepath.IsAbs(exe) && st.Mode().IsRegular() {
				return exe
			}
		}
	}
	t.Skip("real python interpreter not available")
	return ""
}

func TestOverviewAndDashboardFeedbackHeadless(t *testing.T) {
	t.Run("overview_live_services_hardware_retry_and_downloads", func(t *testing.T) {
		const eng, model = "llama.cpp · Metal", "Qwen3-8B-Q4_K_M.gguf"
		var inspectCalls atomic.Int32
		t1StubAppleDevice(t, 64, 48, &inspectCalls)
		svc, _ := newTestService(t, core.UserSettings{})
		s := newRegistryState("overview", []core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}}, []core.ModelAsset{{Name: model, Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), Path: "/models/qwen.gguf"}})
		s.ctx, s.service, s.device = t.Context(), svc, core.DeviceResponse{Snapshot: json.RawMessage(t1AppleM4Snap), LastError: &core.ApiError{Code: "device_inspect_failed", Message: "hardware probe timed out"}}
		updates, tt := t1Updates(s), t1Render(t, s.view, 1240, 1600)
		t1Must(t, tt.HasText(tr("downloads.starter.device_details")) && !tt.HasText(tr("overview.live.manage_services")) && !tt.HasText("hardware probe timed out") && !s.overviewHwExpanded, "initial hw strip")
		overlayClickSettle(t, tt, tr("downloads.starter.device_details"))
		t1Must(t, s.overviewHwExpanded && tt.HasText("hardware probe timed out") && tt.HasText(tr("common.retry")), "hw expanded")
		before := inspectCalls.Load()
		click(t, tt, tr("common.retry"))
		drainNodeUpdates(t, updates, "hardware retry", func() bool { return !s.busy && s.device.LastError == nil })
		settleFrames(tt)
		t1Must(t, inspectCalls.Load() > before && s.device.LastError == nil && !tt.HasText("hardware probe timed out"), "hardware retry")
		overlayClickSettle(t, tt, tr("downloads.starter.device_details"))
		t1Must(t, !s.overviewHwExpanded, "hw re-collapsed")
		s.downloads = []core.DownloadTask{{TaskId: "dl-1", Kind: "model", DisplayName: model, OutName: model, State: "downloading", Stage: "downloading", DownloadedBytes: 512 << 20, TotalBytes: ptr(int64(1 << 30)), BytesPerSecond: ptr(float64(10 << 20))}}
		settleFrames(tt)
		requireTexts(t, tt, tr("downloads.section.tasks"), model, tr("common.action.cancel_download"))
		t1Must(t, strings.Contains(strings.Join(tt.Texts(), "\n"), "512.00 MiB / 1.00 GiB (50.0%)"), "download progress")
		overlayClickSettle(t, tt, tr("common.action.cancel_download"))
		t1Must(t, s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == "dl-1", "cancel confirm")
		click(t, tt, tr("downloads.action.cancel_confirm"))
		drainNodeUpdates(t, updates, "cancel download", func() bool { return !s.busy })
		settleFrames(tt)
		cancelled := core.DownloadTask{TaskId: "dl-c", Kind: "model", DisplayName: "Stopped.gguf", OutName: "Stopped.gguf", State: "cancelled", DownloadedBytes: 512 << 20, TotalBytes: ptr(int64(1 << 30))}
		s.downloads = []core.DownloadTask{cancelled}
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("downloads.action.dismiss")+" · Stopped.gguf")
		t1Must(t, s.pendingDestructive.kind == "" && s.isDownloadDismissed(cancelled) && !tt.HasText("Stopped.gguf"), "cancel/dismiss")
		runSvc := runningStandaloneSvc("", model, eng, "llama-cpp", 8192, 8080)
		runSvc.Endpoint = "http://127.0.0.1:8080"
		s.managedServices, s.engineState = []core.EngineState{runSvc}, runSvc
		settleFrames(tt)
		requireTexts(t, tt, tr("services.section.managed"), tr("overview.live.manage_services"), model)
		t1Must(t, !tt.HasText(tr("downloads.starter.device_details")), "hw strip replaced")
		overlayClickSettle(t, tt, tr("overview.live.manage_services"))
		t1Must(t, canonicalPageID(s.selected) == "services", "selected=%q", s.selected)
	})

	t.Run("dashboard_refresh_banner_scoping_and_stale_candidate", func(t *testing.T) {
		blockedErr := &core.ApiError{Code: "cli_blocked", Limitations: []string{"local_engine_locator_missing"}, Details: map[string]any{"detail": "stale local engine candidate executable missing"}}
		detailBench := readyState("benchmarks")
		detailBench.detailID = "run-1"
		for _, s := range []*viewState{readyState("overview"), readyState("models"), readyState("services"), remoteFormTestState("benchmarks", true), detailBench} {
			s.applyDashboard(dashboardSnapshot{failure: blockedErr}, nil)
			requireNoTexts(t, t1Render(t, s.view, 1120, 820), tr("err.cli_blocked"), tr("err.local.locator_missing"))
		}
		svc, ws := newTestService(t, core.UserSettings{})
		candDir := filepath.Join(ws, "candidates", "zh-core-1")
		writeTestFile(t, filepath.Join(candDir, "candidate.toml"), []byte("schema_version = 3\ndefinition = \"local-engine-config.v1\"\n"))
		prog := &inferyard.WorkspaceProgress{Workspace: ws, Bundles: []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "bound_missing", CandidatePath: &candDir}}}
		s := readyState("benchmarks")
		s.ctx, s.service, s.progress = t.Context(), svc, prog
		waitUpd, cleaned := withWindowUpdates(s, 4), false
		s.cleanWorkspaceArtifactsFn = func() (core.WorkspaceCleanupResult, *core.ApiError) {
			cleaned = true
			return core.WorkspaceCleanupResult{Removed: []string{candDir}}, nil
		}
		tt := t1Render(t, s.view, 1120, 820)
		apply := func(d dashboardSnapshot, e *core.ApiError) { s.applyDashboard(d, e); settleFrames(tt) }
		apply(dashboardSnapshot{failure: blockedErr}, nil)
		requireTexts(t, tt, tr("err.cli_blocked"), tr("err.local.locator_missing"), "stale local engine candidate executable missing", tr("settings.workspace.cleanup.action"), tr("common.error.copy_diagnostics"), tr("common.retry"))
		overlayClickSettle(t, tt, tr("common.error.details"))
		requireTexts(t, tt, "cli_blocked", "local_engine_locator_missing")
		overlayClickSettle(t, tt, tr("dashboard.feedback.close"))
		t1Must(t, s.refreshFailure == nil, "close clears failure")
		apply(dashboardSnapshot{}, core.Err("workspace_artifact_unreadable"))
		requireTexts(t, tt, tr("err.workspace_artifact_unreadable"), tr("settings.workspace.cleanup.action"))
		apply(dashboardSnapshot{failure: core.Err("service_identity_unreadable")}, nil)
		requireNoTexts(t, tt, tr("settings.workspace.cleanup.action"))
		s.selected = "overview"
		apply(s.readDashboard(prog), nil)
		t1Must(t, s.refreshFailure != nil && s.refreshFailure.Code == "cli_blocked" && slices.Equal(s.refreshFailure.Limitations, []string{"invalid_input"}) && stringDetail(s.refreshFailure.Details, "detail") != "", "readDashboard stale")
		requireNoTexts(t, tt, tr("err.cli_blocked"))
		s.selected = "benchmarks"
		settleFrames(tt)
		requireTexts(t, tt, tr("err.cli_blocked"), tr("err.invalid_input"), tr("settings.workspace.cleanup.action"))
		overlayClickSettle(t, tt, tr("settings.workspace.cleanup.action"))
		click(t, tt, tr("settings.workspace.cleanup.confirm"))
		waitUpd(t, 2)
		settleFrames(tt)
		t1Must(t, cleaned && s.refreshFailure == nil, "cleanup clears failure")
		validStartup := core.Startup{Kind: "direct_process", Path: "/engines/llama-server"}
		s.selected, s.progress, s.task = "services", prog, benchmarkTask{stage: "run", start: startChainResult{candidate: filepath.Join(candDir, "candidate.toml")}}
		apply(dashboardSnapshot{candidate: candDir, candidateInvalid: true, failure: blockedErr}, nil)
		t1Must(t, s.managedEngineCandidate() == "" && !s.canStartManagedEngine(), "invalid candidate blocks start")
		requireTexts(t, tt, tr("services.empty.title"))
		requireNoTexts(t, tt, tr("common.action.start_service"), tr("err.cli_blocked"))
		s2 := readyState("services")
		s2.progress = prog
		applyNP := func(d dashboardSnapshot) {
			s2.applyRefreshNodeAndProgress(refreshBatch{ready: s2.ready, dashboard: d}, refreshCore|refreshRegistry|refreshEngineVfy)
		}
		s2.applyDashboard(dashboardSnapshot{candidate: candDir, startup: validStartup}, nil)
		t1Must(t, s2.canStartManagedEngine(), "valid candidate allows start")
		applyNP(dashboardSnapshot{candidate: candDir, candidateInvalid: true, failure: blockedErr})
		t1Must(t, !s2.canStartManagedEngine() && s2.candidateInvalid && !s2.beginStart(), "non-progress invalidation")
		applyNP(dashboardSnapshot{candidate: candDir, startup: validStartup})
		t1Must(t, s2.canStartManagedEngine() && !s2.candidateInvalid && s2.refreshFailure == nil, "non-progress restore")
		otherErr := core.Err("service_identity_unreadable")
		s2.refreshFailure = otherErr
		applyNP(dashboardSnapshot{candidate: candDir, startup: validStartup})
		t1Must(t, s2.refreshFailure == otherErr, "preserve non-candidate failure")
	})
}

func TestServicesLifecycleDiscoveryTunnelAndGuardsHeadless(t *testing.T) {
	t.Run("kpi_cards_usage_probe_discovery_oom_orphan_and_ext_conflict", func(t *testing.T) {
		var fail503 atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if fail503.Load() {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"OK"}}]}`))
		}))
		defer srv.Close()
		srvPort := srv.Listener.Addr().(*net.TCPAddr).Port
		const eng, m1, m2 = "llama.cpp · Metal", "Preview-Model-Q4.gguf", "Preview-Small.gguf"
		realSvc, _ := newTestService(t, core.UserSettings{})
		s := newRegistryState("services", []core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}}, []core.ModelAsset{
			{Name: m1, Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(65536)), Path: "/models/q4.gguf"},
			{Name: m2, Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), Path: "/models/small.gguf"},
		})
		s.ctx, s.engine, s.model, s.device.Snapshot, s.memorySummary = t.Context(), eng, m1, json.RawMessage(t1AppleM4Snap), core.ServiceMemoryBudget{Known: true, TotalGB: 64, AvailableGB: 48, RemainingGB: 48, Enough: true}
		updates, tt := t1Updates(s), t1Render(t, s.view, 1240, 2200)
		requireTexts(t, tt, tr("services.kpi.active"), tr("services.kpi.idle_sub"), trf("services.kpi.memory_total_sub", "total", "64"))
		s.standalone.preparing, s.standalone.lastParams = map[string]bool{m1: true}, map[string]standaloneAttempt{m1: {engine: eng, context: 8192}}
		settleFrames(tt)
		requireTexts(t, tt, tr("sidebar.status.service_starting"), tr("models.serve.badge.preparing"))
		s.standalone.preparing = nil
		for _, tc := range [][3]float64{{20, 20, float64(design.StateSuccess)}, {35, 5, float64(design.StateWarning)}, {39.5, 0.5, float64(design.StateDanger)}} {
			_, bar := knownMemoryKPIItems(core.ServiceMemoryBudget{Known: true, AvailableGB: 40, UsedGB: tc[0], RemainingGB: tc[1]})
			t1Must(t, bar.ShowBar && bar.BarKind == design.StateKind(tc[2]), "bar kind %v", bar)
		}
		svc1, svc2 := runningStandaloneSvc("", m1, eng, "llama-cpp", 32768, 8080), runningStandaloneSvc("", m2, eng, "llama-cpp", 8192, srvPort)
		svc1.Model, svc1.Adopted, svc1.LANAccess, svc1.RequestedPort, svc1.RuntimeMemoryGB, svc1.Pid, svc1.Endpoint = m1, true, true, 8080, ptr(6.1), 42001, "http://0.0.0.0:8080"
		svc2.Model, svc2.EstimatedMemoryGB, svc2.Pid, svc2.Endpoint = m2, 2.6, 42002, srv.URL
		s.managedServices, s.engineState, s.discoveryLoaded, s.memorySummary, s.discovery = []core.EngineState{svc1, svc2}, svc1, true, core.ServiceMemoryBudget{Known: true, AvailableGB: 40, UsedGB: 35, RemainingGB: 5, Enough: true}, inferyard.ServiceDiscovery{Status: "complete", Services: []inferyard.DiscoveredService{{PID: 51802, ProcessName: "ollama", Endpoints: []inferyard.DiscoveredEndpoint{{URL: "http://127.0.0.1:11434", Models: []string{"qwen3:8b-q4_K_M"}}}}}}
		settleFrames(tt)
		requireTexts(t, tt, m1, m2, tr("services.card.badge.adopted"), tr("services.card.badge.lan"), "ollama", "PID 51802 · http://127.0.0.1:11434", "35.0", "5.0")
		click(t, tt, tr("services.card.copy_endpoint")+" · "+trf("services.card.lan_listen", "addr", "0.0.0.0:8080"))
		t1Must(t, strings.Contains(tt.Clipboard(), ":8080"), "LAN copy")
		overlayClickSettle(t, tt, trf("sidebar.status.services_running_count", "count", 2))
		t1Must(t, s.sidebarServiceOpen && tt.HasText(":8080") && tt.HasText(fmt.Sprintf(":%d", srvPort)), "sidebar multi-service")
		s.sidebarServiceOpen = false
		settleFrames(tt)
		t1ClickSeq(t, tt, m2, tr("common.more")+" · "+m2, tr("common.usage_examples"), tr("services.usage.tab.python"))
		t1Must(t, s.serviceUsage.open && s.serviceUsage.baseURL == srv.URL+"/v1", "usage drawer")
		click(t, tt, tr("services.usage.copy_code"))
		t1Must(t, strings.Contains(tt.Clipboard(), "from openai import OpenAI"), "python copy")
		runProbe := func(wantOK bool, wantCode int) {
			click(t, tt, tr("services.usage.test.action"))
			drainNodeUpdates(t, updates, "probe", func() bool {
				return !s.serviceUsage.testing && s.serviceUsage.testResult != nil && s.serviceUsage.testResult.OK == wantOK
			})
			settleFrames(tt)
			t1Must(t, s.serviceUsage.testResult.StatusCode == wantCode, "probe code=%d", s.serviceUsage.testResult.StatusCode)
		}
		runProbe(true, 200)
		requireTexts(t, tt, trf("services.usage.test.ok", "code", "200", "ms", strconv.FormatInt(s.serviceUsage.testResult.LatencyMs, 10)))
		fail503.Store(true)
		runProbe(false, 503)
		requireTexts(t, tt, "service unavailable")
		s.serviceUsage.open = false
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("common.usage_examples"))
		t1Must(t, s.serviceUsage.open && s.serviceUsage.baseURL == "http://127.0.0.1:11434/v1" && s.serviceUsage.model == "qwen3:8b-q4_K_M", "ollama usage")
		s.serviceUsage.open = false
		settleFrames(tt)
		t1ClickSeq(t, tt, tr("common.stop")+" · "+m2, tr("services.card.stop_confirm_action"))
		t1Must(t, s.pendingDestructive.kind == "", "stop confirm")

		// External client conflict dialog, Exited OOM recovery, Failed banner, and Orphan Discard & Stop.
		probeRes := core.ExternalConnProbe{Status: core.ExclusivityExternal, Port: 8080, SelfPID: 42001, Clients: []string{"python3 (PID 4242)"}}
		s.probeServiceConnFunc = func(context.Context, string) core.ExternalConnProbe { return probeRes }
		s.managedServices = []core.EngineState{svc1}
		settleFrames(tt)
		t1ClickSeq(t, tt, tr("common.more"), tr("workspace.benchmark"))
		requireTexts(t, tt, tr("services.ext_check.title"), "python3 (PID 4242)", tr("services.ext_check.action.dedicated_instance"))
		overlayClickSettle(t, tt, tr("common.cancel"))
		t1Must(t, !s.extCheckDialog.open && !s.benchFlowOpen, "conflict cancel")
		t1ClickSeq(t, tt, tr("common.more"), tr("workspace.benchmark"), tr("services.ext_check.action.dedicated_instance"))
		t1Must(t, !s.extCheckDialog.open && s.benchFlowOpen && s.pendingExclusivityMode == "isolated" && s.pendingExclusivity == "", "dedicated")
		s.selected, s.benchFlowOpen, s.extCheckDialog = "services", false, extConnCheckDialogState{open: true, serviceID: svc1.ServiceID, servicePID: svc1.Pid, modelName: m1, engineName: eng, endpoint: svc1.Endpoint, probe: probeRes, hasBudget: true, memoryBudget: core.ServiceMemoryBudget{Known: true, RemainingGB: 2.0, EstimatedGB: 9.5, Enough: false}}
		settleFrames(tt)
		requireTexts(t, tt, trf("services.ext_check.memory_insufficient", "remaining", "2.0", "est", "9.5"))
		requireNoRole(t, tt, ui.RoleButton, tr("services.ext_check.action.dedicated_instance"))
		overlayClickSettle(t, tt, tr("services.ext_check.action.benchmark_anyway"))
		t1Must(t, !s.extCheckDialog.open && s.benchFlowOpen && s.pendingExclusivityMode == "reuse" && s.pendingExclusivity == core.ExclusivityExternal, "benchmark_anyway")
		s.selected, s.benchFlowOpen, probeRes = "services", false, core.ExternalConnProbe{Status: core.ExclusivityExclusive, Port: 8080, SelfPID: 42001}
		settleFrames(tt)
		t1ClickSeq(t, tt, tr("common.more"), tr("workspace.benchmark"))
		t1Must(t, !s.extCheckDialog.open && s.benchFlowOpen && s.pendingExclusivityMode == "reuse" && s.pendingExclusivity == "", "clean recheck")
		s.selected, s.benchFlowOpen, s.managedServices, s.engineState = "services", false, nil, core.EngineState{State: "failed", Error: &core.ApiError{Code: "engine_crashed", Message: "exit status 1"}}
		s.syncExitedNotices([]core.ServiceExitNotice{{ID: "oom-1", ServiceID: svc1.ServiceID, Model: m1, Engine: eng, Port: 8080, ContextSize: 32768, GPULayers: ptr(-1), DetectedAt: time.Now().UTC().Format(time.RFC3339), ExitCode: ptr(137), WhileAway: true, Hint: core.ExitHintOOM, LogTail: []string{"ggml_metal_buffer_init: out of memory"}}})
		settleFrames(tt)
		requireTexts(t, tt, tr("services.page.summary_failed"), tr("services.failed.title"), tr("services.exited.title"), tr("services.exited.while_away_badge"), tr("core.service.exit_hint.oom"), "ggml_metal_buffer_init: out of memory")
		overlayClickSettle(t, tt, tr("services.exited.action.adjust_params"))
		t1Must(t, s.serviceParams.open && s.serviceParams.mode == serviceParamsModePreset && s.serviceParams.contextPreset == "32768", "adjust_params")
		t1ClickSeq(t, tt, tr("common.cancel"), tr("services.exited.action.restart_same"))
		t1Must(t, s.standalone.lastModel == m1 && s.standalone.lastParams[m1].context == 32768, "restart_same")
		overlayClickSettle(t, tt, tr("services.exited.action.dismiss"))
		t1Must(t, len(s.effectiveExitedNotices()) == 0, "dismiss exit")
		orphan := svc1
		orphan.State, orphan.Pid, orphan.Error = "orphaned", 41990, &core.ApiError{Code: "service_identity_unreadable", Message: tr("engine.notice.orphan_unconfirmed")}
		s.service, s.managedServices, s.engineState = realSvc, []core.EngineState{orphan}, orphan
		settleFrames(tt)
		requireTexts(t, tt, tr("services.page.summary_orphaned"), tr("services.orphan.title"), tr("engine.orphan.stop"), tr("engine.orphan.discard"))
		overlayClickSettle(t, tt, tr("engine.orphan.discard"))
		t1Must(t, s.pendingDestructive.kind == string(destructiveDiscardOrphan), "discard confirm")
		requireNoTexts(t, tt, tr("engine.orphan.stop_confirm"))
		click(t, tt, tr("engine.orphan.discard_confirm"))
		drainNodeUpdates(t, updates, "orphan discard", func() bool { return !s.busy })
		settleFrames(tt)
		t1ClickSeq(t, tt, tr("engine.orphan.stop"), tr("engine.orphan.stop_confirm"))
		t1Must(t, s.pendingDestructive.kind == "", "orphan stop cleared")
	})

	t.Run("remote_tunnel_toggle_and_stop_destructive_guards", func(t *testing.T) {
		const nodeID, svcID, model, eng = "node-win", "svc-remote-1", "Qwen3-32B-Q4_K_M.gguf", "llama.cpp · CUDA"
		s := readyState("services")
		rsvc := runningStandaloneSvc(svcID, model, eng, "llama-cpp", 16384, 48857)
		rsvc.Model, rsvc.Pid, rsvc.Endpoint = model, 9100, "http://127.0.0.1:48857"
		s.ctx, s.nodes.activeID, s.nodes.snapshots = t.Context(), nodeID, []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: nodeID, DisplayName: "Win-RTX4090", Platform: "windows/amd64"}, Online: true, Services: []core.EngineState{rsvc}}}
		openedPort, closedID := 0, ""
		s.nodes.openTunnelFn = func(_ context.Context, req remote.OpenTunnelRequest) (remote.TunnelInfo, *core.ApiError) {
			openedPort = req.RemotePort
			tun := remote.TunnelInfo{TunnelID: "tun-1", NodeID: req.NodeID, ServiceID: req.ServiceID, ModelName: req.ModelName, RemotePort: req.RemotePort, LocalPort: 18080, LocalURL: "http://127.0.0.1:18080/v1"}
			s.nodes.tunnels = append(s.nodes.tunnels, tun)
			return tun, nil
		}
		s.nodes.closeTunnelFn = func(id string) *core.ApiError {
			closedID = id
			s.nodes.tunnels = slices.DeleteFunc(s.nodes.tunnels, func(tun remote.TunnelInfo) bool { return tun.TunnelID == id })
			return nil
		}
		tt := t1Render(t, s.view, 1240, 1800)
		overlayClickSettle(t, tt, tr("nodes.tunnels.map_action"))
		t1Must(t, openedPort == 48857 && len(s.nodes.tunnels) == 1 && tt.HasText("http://127.0.0.1:18080/v1"), "tunnel open")
		overlayClickSettle(t, tt, tr("nodes.tunnels.map_action"))
		t1Must(t, closedID == "tun-1" && len(s.nodes.tunnels) == 0 && !tt.HasText("http://127.0.0.1:18080/v1"), "tunnel close")
		gs, stops := testState(), 0
		gs.task.stage, gs.engineState = "bind", core.EngineState{State: "running", Pid: 42, StartTicks: 111, Endpoint: "http://127.0.0.1:48857"}
		gs.stopEngineAPI = func() (core.EngineState, *core.ApiError) { stops++; return gs.engineState, nil }
		gtt := testUI(func() { ui.Column().Children(func() { gs.serviceViewWithBar(true) }) }, 1120, 1200)
		defer gtt.Close()
		click(t, gtt, tr("common.confirm.stop_engine.label"))
		gs.engineState = core.EngineState{State: "running", Pid: 43, StartTicks: 222}
		gtt.Frame()
		_ = gtt.Click(tr("common.confirm.stop_engine.confirm"))
		t1Must(t, stops == 0, "replacement engine stopped %d times", stops)
		rs := readyState("benchmarks")
		rs.nodes.activeID, rs.nodes.snapshots = "node-r1", []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-r1"}, Online: true, Services: []core.EngineState{{ServiceID: "svc-r1", State: "running"}}, Jobs: []core.RemoteNodeJob{{Task: core.RunTask{TaskId: "job-r1", State: "running"}}}}}
		cReq, sReq := destructiveRequest{kind: string(destructiveCancelRun), id: "job-r1"}, destructiveRequest{kind: string(destructiveStopService), id: "svc-r1"}
		t1Must(t, rs.destructiveTargetValid(cReq) && !rs.destructiveTargetValid(sReq), "running remote guard")
		rs.nodes.snapshots[0].Jobs[0].Task.State = "done"
		t1Must(t, !rs.destructiveTargetValid(cReq) && rs.destructiveTargetValid(sReq), "done remote guard")
		rs.nodes.snapshots[0].Jobs[0].Task.State, rs.nodes.snapshots[0].Online = "running", false
		t1Must(t, !rs.destructiveTargetValid(cReq) && !rs.destructiveTargetValid(sReq), "offline remote guard")
	})
}

func TestServicesParamsMemoryPLEAndFormalMLXHeadless(t *testing.T) {
	t.Run("drawer_edit_new_presets_memory_port_conflict_omlx_and_recent", func(t *testing.T) {
		setTestCoreVersion(t, "0.0.46")
		t1StubAppleDevice(t, 16, 14, nil)
		dir := t.TempDir()
		m14, m32, engBin := filepath.Join(dir, "models", "Qwen3-14B-Q4_K_M.gguf"), filepath.Join(dir, "models", "DeepSeek-R1-Distill-32B-Q4_K_M.gguf"), filepath.Join(dir, "engines", "llama-server")
		for p, b := range map[string]string{filepath.Join(dir, "preparation.json"): `{"kind":"community_init.v1","schema_version":3}`, m14: "gguf14", m32: "gguf32", engBin: "#!/bin/sh\nexit 0\n"} {
			writeTestFile(t, p, []byte(b))
		}
		t1Must(t, os.Chmod(engBin, 0o700) == nil, "chmod engine")
		t1StubScanAssets(t, []map[string]any{
			{"name": "Qwen3-14B-Q4_K_M.gguf", "format": "gguf", "available": true, "reason": nil, "size_bytes": int64(9126805504), "context_length": int64(131072), "path": m14},
			{"name": "DeepSeek-R1-Distill-32B-Q4_K_M.gguf", "format": "gguf", "available": true, "reason": nil, "size_bytes": int64(20615843020), "context_length": int64(131072), "path": m32},
		}, []map[string]any{{"path": engBin, "family": "llama-cpp", "version": "b12232", "install_mode": "binary", "managed": true, "deletable": true, "modified_ns": int64(0)}})
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir})
		reg := t1WaitRegistry(t, svc, 2, 1)
		engName := reg.Engines[0].Name
		s := newRegistryState("services", reg.Engines, reg.Models)
		s.ctx, s.service, s.engine, s.model = t.Context(), svc, engName, "Qwen3-14B-Q4_K_M.gguf"
		s.device.Snapshot = json.RawMessage(`{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4","logical_cpus":10,"memory_total_bytes":17179869184,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4","memory_total_bytes":17179869184}]}}}`)
		runSvc := runningStandaloneSvc("", "Qwen3-14B-Q4_K_M.gguf", engName, "llama-cpp", 8192, 8080)
		runSvc.Endpoint = "http://127.0.0.1:8080"
		s.managedServices, s.engineState = []core.EngineState{runSvc}, runSvc
		updates, tt := t1Updates(s), t1Render(t, s.view, 1240, 2200)
		overlayClickSettle(t, tt, tr("services.card.action.params"))
		t1Must(t, s.serviceParams.open && s.serviceParams.mode == serviceParamsModeRunning && s.serviceParams.serviceID == runSvc.ServiceID, "running drawer")
		requireTexts(t, tt, tr("services.params.title.running"), tr("services.params.action.save_restart"))
		rlSelectOption(t, tt, tr("common.context_length"), "32K")
		t1Must(t, s.serviceParams.contextPreset == "32768" && s.serviceParams.tier == serviceParamsTierCustom, "32K")
		overlayClickSettle(t, tt, tr("services.params.lan_label"))
		requireTexts(t, tt, tr("services.params.lan_warning"))
		t1ClickSeq(t, tt, tr("services.params.lan_label"), tr("services.params.advanced_fold"))
		requireNoTexts(t, tt, tr("services.params.lan_warning"))
		requireTexts(t, tt, tr("services.params.threads_label"))
		clickTextField(t, tt, tr("services.params.extra_args_label"))
		tt.Type("--top-p 0.9")
		settleFrames(tt)
		parsedReq, errMsg := s.parseServiceParamsRequest(s.registry.Models[0], true)
		t1Must(t, errMsg == "" && strings.Contains(s.buildServiceParamsCommandPreview(s.registry.Models[0], true, parsedReq), "--top-p 0.9"), "extra args preview")
		s.managedServices, s.engineState = nil, core.EngineState{}
		s.openServiceParamsDrawerForNew()
		settleFrames(tt)
		t1ClickSeq(t, tt, tr("services.params.tier.throughput"), tr("services.params.preset.save_as"))
		s.serviceParams.namedPresetDraft = "Fast-Throughput-Preset"
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("common.save"))
		t1Must(t, s.serviceParams.presetChoice == "Fast-Throughput-Preset" && slices.ContainsFunc(svc.RecentServices(), func(p core.ServicePreset) bool { return p.PresetName == "Fast-Throughput-Preset" }), "named preset saved")
		s.serviceParams.model = "DeepSeek-R1-Distill-32B-Q4_K_M.gguf"
		settleFrames(tt)
		t1Must(t, requireRole(t, tt, ui.RoleButton, tr("common.action.start_service")).Disabled, "32B disabled")
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		t1Must(t, err == nil, "listen: %v", err)
		defer ln.Close()
		s.failure, s.serviceParams.model = nil, "Qwen3-14B-Q4_K_M.gguf"
		settleFrames(tt)
		s.serviceParams.portText = strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
		settleFrames(tt)
		click(t, tt, tr("common.action.start_service"))
		drainNodeUpdates(t, updates, "port conflict", func() bool { return s.failure != nil })
		t1Must(t, s.failure.Code == "engine_port_in_use", "failure=%+v", s.failure)
		const omlxEng, mlxModel = "oMLX · 0.8.5", "Qwen3-4B-MLX"
		s.registry.Engines, s.checks.Engines[omlxEng], s.registry.Models = append(s.registry.Engines, core.EngineAsset{Name: omlxEng, Family: "omlx", Kind: "local_installation", Backend: "metal", Path: "/engines/omlx/installation.json"}), core.EngineEligibility{State: core.EngineCheckEligible, Family: "omlx"}, append(s.registry.Models, core.ModelAsset{Name: mlxModel, Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(3 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-4B-MLX"})
		s.serviceParams.engine, s.serviceParams.model, s.serviceParams.open = omlxEng, mlxModel, true
		settleFrames(tt)
		s.serviceParams.portText, s.serviceParams.omlxMaxConc, s.serviceParams.omlxMemGuard, s.serviceParams.omlxHotCache, s.serviceParams.omlxSSDCache, s.serviceParams.omlxNoCache = "8000", "4", "balanced", "8GB", "20GB", true
		settleFrames(tt)
		t1Must(t, tt.HasText(tr("services.params.tuning.omlx_title")) && s.buildServiceParamsCommandPreview(s.registry.Models[len(s.registry.Models)-1], true, core.StandaloneStartRequest{ContextSize: 8192, Port: 8000}) == "omlx serve --model-dir /models/Qwen3-4B-MLX --host 127.0.0.1 --port 8000 --max-concurrent-requests 4 --memory-guard balanced --hot-cache-max-size 8GB --paged-ssd-cache-max-size 20GB --no-cache", "oMLX preview")
		s.serviceParams.open, s.selected, s.benchFlowOpen, s.engine, s.model, s.progress = false, "benchmarks", true, omlxEng, mlxModel, &inferyard.WorkspaceProgress{NextAction: "prepare_candidate", Bundles: []inferyard.BundleProgress{{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing", NextAction: "prepare_candidate"}}}
		reqCand := s.localCandidateRequest([]string{inferyard.DefaultBundleCore}, &core.EngineState{Pid: 4001, Endpoint: "http://127.0.0.1:8000"})
		t1Must(t, s.localSelectionError() == "" && reqCand != nil && reqCand.EngineName == omlxEng && reqCand.ServicePID == 4001, "oMLX candidate")
		t1Must(t, svc.SaveNodeServicePreset(core.LocalNodeID, core.ServicePreset{NodeID: core.LocalNodeID, Model: "Qwen3-14B-Q4_K_M.gguf", Engine: engName, ContextSize: 16384, GPULayers: ptr(-1), LastStartedAt: "2026-11-28T10:00:00Z"}) == nil && svc.SaveNodeServicePreset(core.LocalNodeID, core.ServicePreset{NodeID: core.LocalNodeID, Model: "Deleted-Model.gguf", Engine: engName, ContextSize: 8192, LastStartedAt: "2026-11-20T08:00:00Z"}) == nil, "save recent presets")
		s.selected, s.benchFlowOpen, s.recentServices = "overview", false, svc.RecentServices()
		settleFrames(tt)
		t1ClickSeq(t, tt, trf("services.recent.action.prune_unavailable", "count", 1), tr("services.recent.action.remove")+" · Qwen3-14B-Q4_K_M.gguf")
		t1Must(t, len(s.recentServices) == 1 && s.pendingDeletePreset == nil, "prune+remove")
		overlayClickSettle(t, tt, tr("services.recent.action.delete_preset")+" · Qwen3-14B-Q4_K_M.gguf · Fast-Throughput-Preset")
		t1Must(t, s.pendingDeletePreset != nil && tt.HasText(tr("services.recent.delete_preset.title")), "delete modal")
		overlayClickSettle(t, tt, tr("services.recent.delete_preset.confirm"))
		t1Must(t, len(s.recentServices) == 0 && len(svc.RecentServices()) == 0 && s.pendingDeletePreset == nil, "delete preset")
	})

	t.Run("exact_kv_memory_bar_and_ple_companion", func(t *testing.T) {
		const gib = int64(1 << 30)
		m := core.ModelAsset{Name: "exact-kv-8b.gguf", Format: "gguf", SizeBytes: ptr(8 * gib), BlockCount: ptr(int64(32)), HeadCountKV: ptr(int64(4)), HeadDim: ptr(int64(128)), Available: true}
		hybrid := core.ModelAsset{Name: "qwen35-0.8b.gguf", Format: "gguf", SizeBytes: ptr(gib), BlockCount: ptr(int64(24)), HeadCountKV: ptr(int64(2)), HeadDim: ptr(int64(256)), KVElementsPerToken: ptr(int64(6144)), Available: true}
		s := readyState("services")
		s.registry.Models, s.registry.Engines = []core.ModelAsset{m, hybrid}, []core.EngineAsset{{Name: "llama-cpp", Family: "llama-cpp"}}
		s.memorySummary = core.ServiceMemoryBudget{TotalGB: 16, AvailableGB: 11.5, RemainingGB: 11.5, Enough: true, Known: true}
		budget, wGB, kvGB := s.estimateLocalMemoryBudgetWithFactor(m.Name, "llama-cpp", 32768, nil, 1.0)
		cw, ckv, ctot, ok := core.EstimateModelWeightsAndKVGBWithArch(8*gib, 32768, 1.0, m.KVArch())
		t1Must(t, ok && budget.Known && budget.Enough && wGB == 9.20 && kvGB == 2.00 && budget.EstimatedGB == 11.20 && wGB == cw && kvGB == ckv && budget.EstimatedGB == ctot, "exact KV")
		s.launchOrRestartService(core.StandaloneStartRequest{Model: m.Name, Engine: "llama-cpp", ContextSize: 32768}, "")
		t1Must(t, s.failure == nil, "pre-start gate blocked: %+v", s.failure)
		_, hKV, hTot, _ := catalog.EstimateModelMemoryWithArch(gib, 65536, 1.0, hybrid.KVArch())
		hBud, _, hPageKV := s.estimateLocalMemoryBudgetWithFactor(hybrid.Name, "llama-cpp", 65536, nil, 1.0)
		t1Must(t, hPageKV == 0.75 && hPageKV == hKV && hBud.EstimatedGB == hTot, "hybrid KV")
		dir := t.TempDir()
		mainPath, plePath := filepath.Join(dir, "Fable-Q4_K_M.gguf"), filepath.Join(dir, "Qwen4-PLE-Q8_0.gguf")
		for _, f := range [][2]string{{mainPath, "main"}, {plePath, "ple"}, {filepath.Join(dir, "source.json"), `{"path":"Fable-Q4_K_M.gguf","companions":[{"role":"ple","path":"Qwen4-PLE-Q8_0.gguf"}]}`}} {
			writeTestFile(t, f[0], []byte(f[1]))
		}
		resolvedPLE, _ := filepath.EvalSymlinks(plePath)
		toks := buildLlamaPreviewTokens(previewTokenArgs{modelArg: mainPath, servedName: "fable5", ctxVal: "32768", host: "127.0.0.1", portStr: "48857", modelAsset: core.ModelAsset{Name: "Fable-Q4_K_M.gguf", Path: mainPath, Format: "gguf"}, hasModel: true})
		t1Must(t, strings.Contains(strings.Join(toks, " "), "--ple "+resolvedPLE), "missing --ple")
	})

	t.Run("formal_mlx_preset_stopped_roundtrip", func(t *testing.T) {
		const mlxEng, omlxEng, mlxModel = "mlx-lm · Metal", "oMLX · 0.8.5", "Qwen3-4B-MLX"
		tmp, wsDir := t.TempDir(), t.TempDir()
		modelDir, instPath, inst := t1WriteMLXFixture(t, tmp, mlxModel, "")
		stateDir := filepath.Join(tmp, "state")
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &wsDir})
		mlxAsset := core.ModelAsset{Name: mlxModel, Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(3 << 30)), ContextLength: ptr(int64(131072)), Path: modelDir}
		s := newRegistryState("services", []core.EngineAsset{{Name: mlxEng, Family: "mlx-lm", Kind: "local_installation", Backend: "metal", Path: instPath}, {Name: omlxEng, Family: "omlx", Kind: "local_installation", Backend: "metal", Path: "/engines/omlx/installation.json"}}, []core.ModelAsset{mlxAsset})
		s.ctx, s.service = t.Context(), svc
		prepPlan := func(req core.StandaloneStartRequest, port int) []string {
			plan, err := preparation.PrepareServePlan(context.Background(), preparation.ServePrepareOptions{ModelPath: modelDir, ContextSize: int(req.ContextSize), Port: &port, OutDir: t.TempDir(), InstallationPath: instPath, System: "Darwin", StateDir: stateDir, Formal: req.Formal, ExtraArgs: req.ExtraArgs})
			t1Must(t, err == nil, "PrepareServePlan: %v", err)
			return plan["argv"].([]string)
		}
		assertFormal := func(label string, argv []string) {
			sp, ok := preparation.FormalMLXScriptPath(argv)
			st, err := os.Stat(sp)
			t1Must(t, ok && preparation.IsFormalMLXArgv(argv) && err == nil && st.Mode().IsRegular() && !slices.Contains(argv, "mlx_lm.server") && !slices.Contains(argv, "-m") && !slices.Contains(argv, "--max-tokens") && slices.Contains(argv, "--max-model-len") && slices.Contains(argv, "8192") && slices.Contains(argv, "--kv-bits") && slices.Contains(argv, "8"), "%s bad formal: %v", label, argv)
		}
		planItems, apiErr := core.BuildSweepItems("mlx-lm", core.StandaloneStartRequest{Model: mlxModel, Engine: mlxEng, ContextSize: 8192, ExtraArgs: []string{"--max-tokens", "4096"}}, []core.SweepAxis{{Field: core.RunParamMLXKVBits, Values: []string{"8"}}}, mlxAsset.ContextLength)
		t1Must(t, apiErr == nil && len(planItems) == 1 && planItems[0].Request.Formal, "BuildSweepItems")
		it := core.SweepItem{SweepPlanItem: planItems[0]}
		it.Status = core.SweepItemDone
		rec := core.SweepRecord{ID: "sweep-mlx-formal", NodeID: core.LocalNodeID, Family: "mlx-lm", Items: []core.SweepItem{it}}
		preset, valErr := buildSweepServicePreset(rec, it, "best-mlx")
		t1Must(t, valErr == "" && preset.Formal && slices.Equal(preset.ExtraArgs, []string{"--kv-bits", "8"}) && svc.SaveNodeServicePresetChecked(core.LocalNodeID, preset, false) == nil, "save preset")
		reloaded := svc.RecentServices()[0]
		s.openServiceParamsDrawerForPreset(reloaded)
		reqA, errMsg := s.parseServiceParamsRequest(mlxAsset, true)
		prevA := s.buildServiceParamsCommandPreview(mlxAsset, true, reqA)
		t1Must(t, errMsg == "" && reqA.Formal && s.serviceParams.mlxMaxTokens == "" && strings.Contains(prevA, "mlx_server.py") && strings.Contains(prevA, "--max-model-len 8192") && strings.Contains(prevA, "--kv-bits 8") && !strings.Contains(prevA, "mlx_lm.server") && !strings.Contains(prevA, "--max-tokens"), "PathA")
		assertFormal("PathA Plan", prepPlan(reqA, 48950))
		specA, err := preparation.BuildLocalLaunchSpec(preparation.LocalLaunchOptions{Installation: inst, ModelPath: modelDir, ServedModel: mlxModel, ContextSize: int(reqA.ContextSize), Port: 48951, Standalone: !reqA.Formal, System: "Darwin", StateDir: stateDir})
		t1Must(t, err == nil, "BuildLocalLaunchSpec: %v", err)
		assertFormal("PathA Spec", preparation.MergeExtraServiceFlags("mlx-lm", specA.Argv, reqA.ExtraArgs))
		t1Must(t, s.saveServicePresetWithName(reqA, "best-mlx-drawer") && slices.ContainsFunc(svc.RecentServices(), func(p core.ServicePreset) bool { return p.PresetName == "best-mlx-drawer" && p.Formal }), "drawer re-save")
		assertFormal("PathB1 Plan", prepPlan(s.startRequestFromPreset(reloaded), 48952))
		capCh, waitR := make(chan core.StandaloneStartRequest, 1), withWindowUpdates(s, 4)
		s.nodes.activeID, s.nodes.snapshots = "remote-mac", []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "remote-mac"}, Online: true}}
		s.nodes.startTargetServiceFn = func(_ context.Context, _ string, req core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
			capCh <- req
			return core.EngineState{ServiceID: "svc-1", State: "running"}, nil
		}
		s.startFromPresetWithRestart(reloaded, "")
		capReq := t1WaitCh(t, capCh, "startFromPresetWithRestart")
		waitR(t, 1)
		t1Must(t, capReq.Formal && capReq.ContextSize == 8192 && slices.Equal(capReq.ExtraArgs, []string{"--kv-bits", "8"}), "PathB1 remote")
		s.nodes.activeID, s.nodes.snapshots, s.nodes.startTargetServiceFn = "", nil, nil
		s.openServiceParamsFromSweepItem(rec, it)
		reqB2, _ := s.parseServiceParamsRequest(mlxAsset, true)
		assertFormal("PathB2 Plan", prepPlan(reqB2, 48953))
		s.openServiceParamsDrawerForPreset(core.ServicePreset{Model: mlxModel, Engine: mlxEng, ContextSize: 8192, ExtraArgs: []string{"--max-tokens", "4096"}})
		reqStd, _ := s.parseServiceParamsRequest(mlxAsset, true)
		stdArgv := prepPlan(reqStd, 48954)
		t1Must(t, !reqStd.Formal && !preparation.IsFormalMLXArgv(stdArgv) && slices.Contains(stdArgv, "mlx_lm.server"), "standalone")
		s.openServiceParamsDrawerForPreset(reloaded)
		s.resetServiceParamsToDefault()
		t1Must(t, !s.serviceParams.formal, "reset")
		s.openServiceParamsDrawerForPreset(reloaded)
		s.serviceParams.engine = omlxEng
		reqOMLX, _ := s.parseServiceParamsRequest(mlxAsset, true)
		s.applyPresetForSelection(mlxModel, omlxEng)
		formalSt := core.EngineState{ServiceID: "sf", Family: "mlx-lm", ModelName: mlxModel, EngineName: mlxEng, ContextSize: 8192, ExtraArgs: []string{"--kv-bits", "8"}, Command: []string{"/venv/bin/python", "/tmp/mlx_server.py"}}
		stdSt := formalSt
		stdSt.ServiceID, stdSt.Command = "ss", []string{"/venv/bin/python", "-m", "mlx_lm.server"}
		t1Must(t, !reqOMLX.Formal && !s.serviceParams.formal && presetMatchesServiceState(reloaded, formalSt, 0) && !presetMatchesServiceState(reloaded, stdSt, 0), "omlx/presetMatches")
		s.openServiceParamsDrawerForService(formalSt)
		t1Must(t, s.serviceParams.formal, "running formal")
		s.openServiceParamsDrawerForService(stdSt)
		t1Must(t, !s.serviceParams.formal, "running std")
	})

	t.Run("formal_mlx_preset_running_local_save", func(t *testing.T) {
		pyBin, runWS := t1FindPython(t), t.TempDir()
		rModelDir, rInstPath, _ := t1WriteMLXFixture(t, runWS, "Qwen3-4B-MLX-4bit", pyBin)
		formalScript := filepath.Join(runWS, "mlx_server.py")
		writeTestFile(t, formalScript, []byte("import http.server, sys\nport = int(sys.argv[sys.argv.index('--port') + 1])\nclass H(http.server.BaseHTTPRequestHandler):\n    def do_GET(self):\n        self.send_response(200); self.end_headers(); self.wfile.write(b'{\"status\":\"ok\"}')\n    def log_message(self, *a): pass\nhttp.server.HTTPServer(('127.0.0.1', port), H).serve_forever()\n"))
		t1StubScanAssets(t, []map[string]any{{"path": rModelDir, "name": "Qwen3-4B-MLX-4bit", "format": "directory", "quant_format": "mlx", "size_bytes": int64(2 << 30), "context_length": int64(32768), "available": true}}, []map[string]any{{"path": rInstPath, "family": "mlx-lm", "backend": "metal", "modified_ns": time.Now().UnixNano()}})
		t.Cleanup(core.SetTestPrepareServePlan(func(_ context.Context, opts preparation.ServePrepareOptions) (preparation.ServePlan, error) {
			pStr := strconv.Itoa(preparation.DefaultServePort)
			if opts.Port != nil {
				pStr = strconv.Itoa(*opts.Port)
			}
			plan := preparation.ServePlan{SchemaVersion: 3, Argv: []string{pyBin, formalScript, "--max-model-len", strconv.Itoa(opts.ContextSize), "--host", "127.0.0.1", "--port", pStr}, Environment: map[string]string{}, WorkingDirectory: filepath.Dir(rInstPath), Endpoint: "http://127.0.0.1:" + pStr, ModelPath: opts.ModelPath, ModelKind: "directory", ContextSize: int64(opts.ContextSize), Family: "mlx-lm", Adapter: "local_openai_v1", Local: true, PlanPath: filepath.Join(opts.OutDir, "serve-plan-formal.json")}
			rawPlan, _ := json.Marshal(plan)
			writeTestFile(t, plan.PlanPath, rawPlan)
			return plan, nil
		}))
		t.Cleanup(core.SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(32) << 30, true }))
		t1StubAppleDevice(t, 32, 28, nil)
		rSvc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &runWS, EngineInstallations: []string{rInstPath}})
		rReg := t1WaitRegistry(t, rSvc, 1, 1)
		rmName, reName := rReg.Models[0].Name, rReg.Engines[0].Name
		t1Must(t, rSvc.SaveNodeServicePresetChecked(core.LocalNodeID, core.ServicePreset{PresetName: "best-mlx", Model: rmName, Engine: reName, ContextSize: 8192, ExtraArgs: []string{"--kv-bits", "8"}, Formal: true}, false) == nil, "save live preset")
		started, startErr := rSvc.StartStandalone(t.Context(), core.StandaloneStartRequest{PresetName: "best-mlx", Model: rmName, Engine: reName, ContextSize: 8192, ExtraArgs: []string{"--kv-bits", "8"}, Formal: true})
		t1Must(t, startErr == nil, "StartStandalone: %+v", startErr)
		t.Cleanup(func() { _ = rSvc.StopManagedServiceAndWait(context.Background(), started.ServiceID) })
		var liveSvc core.EngineState
		t1Poll(t, "local formal running", func() bool {
			rt, _, err := rSvc.ReadNodeRuntime(core.LocalNodeID)
			if i := slices.IndexFunc(rt.Services, func(st core.EngineState) bool { return st.ServiceID == started.ServiceID && st.State == "running" }); err == nil && i >= 0 {
				liveSvc = rt.Services[i]
				return true
			}
			return false
		})
		ls := newRegistryState("services", rReg.Engines, rReg.Models)
		ls.ctx, ls.service, ls.recentServices = t.Context(), rSvc, rSvc.RecentServices()
		ls.openServiceParamsDrawerForService(liveSvc)
		lReq, lErr := ls.parseServiceParamsRequest(rReg.Models[0], true)
		t1Must(t, preparation.IsFormalMLXArgv(liveSvc.Command) && ls.serviceParams.formal && lErr == "" && lReq.Formal && ls.saveServicePresetWithName(lReq, "best-mlx") && slices.ContainsFunc(rSvc.NodeServicePresetsFor(core.LocalNodeID, rmName, reName), func(p core.ServicePreset) bool {
			return p.PresetName == "best-mlx" && p.Formal && slices.Equal(p.ExtraArgs, []string{"--kv-bits", "8"})
		}), "running drawer save lost Formal")
	})
}

func TestServicesMagpieAndGatewayHeadless(t *testing.T) {
	const gwURL, eng, gwErr = "http://127.0.0.1:11435/v1", "llama.cpp · Metal", "listen local gateway: ports 11435-11445 unavailable"
	wantLink, wantCmd := core.MagpieImportDeepLink(gwURL), core.MagpieCLICommand(gwURL)
	mask, all := refreshMaskForEvent(core.Event{Type: "gateway.state"})
	t1Must(t, mask == refreshCore && !all, "gateway.state mask")
	s := newRegistryState("services", []core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}}, []core.ModelAsset{
		{Name: "Qwen3-8B-Q4.gguf", Format: "gguf", Available: true, Path: "/models/qwen3.gguf"},
		{Name: "DeepSeek-R1-8B.gguf", Format: "gguf", Available: true, Path: "/models/deepseek.gguf"},
	})
	s.ctx = t.Context()
	var opened []string
	var openErr error
	var detectCalls atomic.Int32
	baseSt := core.MagpieStatus{Installed: true, Running: true, Version: "0.2.0", Port: 3425, GatewayBaseURL: gwURL, GatewayRunning: true, ImportDeepLink: wantLink, CLICommand: wantCmd}
	nextSt := baseSt
	s.openExternalFn = func(u string) error { opened = append(opened, u); return openErr }
	s.detectMagpieFn = func(context.Context) core.MagpieStatus { detectCalls.Add(1); return nextSt }
	updates, tt := t1Updates(s), t1Render(t, s.view, 1240, 1400)
	probeClick := func(lbl, desc string) {
		click(t, tt, lbl)
		drainNodeUpdates(t, updates, desc, func() bool { return !s.magpie.detecting })
		settleFrames(tt)
	}
	s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", eng)
	settleFrames(tt)
	click(t, tt, tr("services.magpie.copy_cmd"))
	t1Must(t, tt.HasText(gwURL+" · "+core.LocalGatewayCurrentModel) && detectCalls.Load() == 0 && tt.Clipboard() == wantCmd, "drawer copy without probe")
	probeClick(tr("services.magpie.drawer.action"), "drawer guide")
	t1Must(t, s.magpie.dialogOpen && s.serviceUsage.open, "guide overlays drawer")
	overlayClickSettle(t, tt, tr("common.close"))
	t1Must(t, !s.magpie.dialogOpen && s.serviceUsage.open, "close guide keeps drawer")
	s.openExternalServiceUsageDrawer("http://127.0.0.1:11434", "qwen3:8b", "Ollama")
	settleFrames(tt)
	requireNoTexts(t, tt, tr("services.magpie.drawer.action"), "127.0.0.1:11435/v1 · current")
	s.serviceUsage.open = false
	settleFrames(tt)
	probeClick(tr("services.magpie.connect"), "connect")
	requireTexts(t, tt, tr("services.magpie.status.needs_connect"), gwURL+" · "+core.LocalGatewayCurrentModel, wantCmd)
	click(t, tt, tr("services.magpie.action.copy_gateway"))
	click(t, tt, tr("services.magpie.action.connect"))
	t1Must(t, tt.Clipboard() == gwURL && slices.Equal(opened, []string{wantLink}) && !s.magpie.openFailed, "gateway copy + connect link")
	for _, tc := range []struct {
		name          string
		flags         [4]bool
		wants, absent []string
	}{
		{"url_mismatch", [4]bool{true, true, false, true}, []string{tr("services.magpie.status.needs_update"), tr("services.magpie.action.update")}, nil},
		{"missing_current", [4]bool{true, true, true, false}, []string{tr("services.magpie.status.needs_update"), tr("services.magpie.step2.missing_current"), tr("services.magpie.action.update")}, []string{tr("services.magpie.status.ready")}},
		{"disabled", [4]bool{true, false, true, true}, []string{tr("services.magpie.status.provider_disabled")}, nil},
		{"ready", [4]bool{true, true, true, true}, []string{tr("services.magpie.status.ready")}, nil},
	} {
		nextSt = baseSt
		nextSt.ProviderConfigured, nextSt.ProviderEnabled, nextSt.ProviderURLMatches, nextSt.ProviderCurrentExposed = tc.flags[0], tc.flags[1], tc.flags[2], tc.flags[3]
		probeClick(tr("services.magpie.action.recheck"), tc.name)
		requireTexts(t, tt, tc.wants...)
		requireNoTexts(t, tt, tc.absent...)
	}
	openErr = errors.New("no handler")
	overlayClickSettle(t, tt, tr("services.magpie.action.reopen"))
	t1Must(t, s.magpie.dialogOpen && s.magpie.openFailed && tt.HasText(tr("services.magpie.dialog.open_failed_hint")), "openFailed")
	probeClick(tr("services.magpie.action.recheck"), "clear openFailed")
	t1Must(t, !s.magpie.openFailed && !tt.HasText(tr("services.magpie.dialog.open_failed_hint")), "openFailed cleared")
	openErr, opened, nextSt = nil, nil, core.MagpieStatus{Port: 3425, GatewayBaseURL: gwURL, ImportDeepLink: wantLink, CLICommand: wantCmd}
	probeClick(tr("services.magpie.action.recheck"), "not detected")
	click(t, tt, tr("services.magpie.action.copy_cmd"))
	click(t, tt, tr("services.magpie.action.download"))
	click(t, tt, tr("services.magpie.action.try_open"))
	t1Must(t, tt.HasText(tr("services.magpie.status.not_found")) && tt.Clipboard() == wantCmd && slices.Equal(opened, []string{core.MagpieWebsiteURL, wantLink}), "not-found flow")
	s.magpie.dialogOpen, nextSt = false, core.MagpieStatus{Installed: true, Running: true, ProviderConfigured: true, ProviderEnabled: true, ProviderCurrentExposed: true, GatewayError: gwErr}
	s.gatewayStatusFn = func() core.GatewayStatus {
		return core.GatewayStatus{CurrentModel: core.LocalGatewayCurrentModel, Error: gwErr}
	}
	s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", eng)
	settleFrames(tt)
	prevClip := tt.Clipboard()
	click(t, tt, tr("services.magpie.copy_cmd"))
	t1Must(t, tt.HasText(tr("services.magpie.status.gateway_unavailable")) && !tt.HasText("127.0.0.1:11435/v1 · current") && tt.Clipboard() == prevClip, "gateway unavailable drawer")
	probeClick(tr("services.magpie.drawer.action"), "gateway unavailable")
	requireTexts(t, tt, tr("services.magpie.status.gateway_unavailable"), trf("services.magpie.dialog.gateway_unavailable_hint", "error", gwErr))
	requireNoTexts(t, tt, tr("services.magpie.status.ready"), tr("services.magpie.cli_label"), tr("services.magpie.gateway_label"),
		tr("services.magpie.action.connect"), tr("services.magpie.action.update"), tr("services.magpie.action.reopen"), tr("services.magpie.action.try_open"), tr("services.magpie.action.download"))
	svc1, svc2 := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", eng, "llama-cpp", 8192, 8081), runningStandaloneSvc("svc-deepseek", "DeepSeek-R1-8B.gguf", eng, "llama-cpp", 8192, 8082)
	svc1.Model, svc1.ServedModel, svc1.Endpoint, svc2.Model, svc2.ServedModel, svc2.Endpoint = svc1.ModelName, "qwen3-8b", "http://127.0.0.1:8081", svc2.ModelName, "deepseek-r1-8b", "http://127.0.0.1:8082"
	k1, k2 := core.GatewayTargetKeyLocal(svc1.ServiceID, svc1.Port), core.GatewayTargetKeyLocal(svc2.ServiceID, svc2.Port)
	activeKey, switchedTo := k1, []string(nil)
	s.gatewayStatusFn = func() core.GatewayStatus {
		r1, r2 := core.GatewayRoute{ModelID: "qwen3-8b", TargetKey: k1, Scope: "local", ServiceID: svc1.ServiceID, IsCurrent: activeKey == k1}, core.GatewayRoute{ModelID: "deepseek-r1-8b", TargetKey: k2, Scope: "local", ServiceID: svc2.ServiceID, IsCurrent: activeKey == k2}
		return core.GatewayStatus{Running: true, Port: core.LocalGatewayDefaultPort, BaseURL: gwURL, CurrentModel: core.LocalGatewayCurrentModel, CurrentTarget: pick(activeKey == k2, &r2, &r1), Routes: []core.GatewayRoute{r1, r2}}
	}
	s.setCurrentGatewayFn = func(k string) bool { switchedTo = append(switchedTo, k); activeKey = k; return true }
	s.magpie.dialogOpen, s.serviceUsage.open, s.managedServices, s.engineState, s.expandedServices = false, false, []core.EngineState{svc1, svc2}, svc1, map[string]bool{serviceKey(svc1): true, serviceKey(svc2): true}
	settleFrames(tt)
	requireTexts(t, tt, tr("services.magpie.badge.current"))
	for _, m := range []string{"DeepSeek-R1-8B.gguf", "Qwen3-8B-Q4.gguf"} {
		t1ClickSeq(t, tt, tr("common.more")+" · "+m, tr("services.magpie.action.set_current"))
	}
	t1Must(t, slices.Equal(switchedTo, []string{k2, k1}), "switchedTo=%v", switchedTo)
	started, release := make(chan struct{}, 1), make(chan struct{})
	detectCalls.Store(0)
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		detectCalls.Add(1)
		started <- struct{}{}
		<-release
		return core.MagpieStatus{Installed: true, Running: true}
	}
	click(t, tt, tr("services.magpie.connect"))
	<-started
	s.startMagpieConnect()
	close(release)
	drainNodeUpdates(t, updates, "debounce", func() bool { return !s.magpie.detecting })
	t1Must(t, detectCalls.Load() == 1, "debounced probe calls=%d", detectCalls.Load())
}
