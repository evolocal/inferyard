package pages

import (
	"context"
	"encoding/json"
	"inferyard/studio/internal/design"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

const testAppleM4Snapshot = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4 Max","logical_cpus":16,"memory_total_bytes":68719476736,"memory_available_bytes":51539607552,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4 Max","memory_total_bytes":68719476736}]}}}`

func TestOverviewGapsHeadless(t *testing.T) {
	t.Run("live_services_strip_replaces_hardware_and_navigates_to_services", func(t *testing.T) {
		const eng, model = "llama.cpp · Metal", "Qwen3-8B-Q4_K_M.gguf"
		s := newRegistryState("overview",
			[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
			[]core.ModelAsset{{Name: model, Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), Path: "/models/qwen.gguf"}},
		)
		s.device.Snapshot = json.RawMessage(testAppleM4Snapshot)

		tt := renderThemed(s.view, 1240, 1600)
		defer tt.Close()
		settleFrames(tt)

		// Without active services, Hardware strip renders and Live Services CTA is absent.
		requireTexts(t, tt, l10n.TR("downloads.starter.device_details"))
		requireNoTexts(t, tt, l10n.TR("overview.live.manage_services"))

		// When a service is active, Live Services strip replaces Hardware strip.
		svc := runningStandaloneSvc("", model, eng, "llama-cpp", 8192, 8080)
		svc.Endpoint = "http://127.0.0.1:8080"
		s.managedServices, s.engineState = []core.EngineState{svc}, svc
		s.notify()
		settleFrames(tt)

		requireTexts(t, tt, l10n.TR("services.section.managed"), l10n.TR("overview.live.manage_services"), model)
		requireNoTexts(t, tt, l10n.TR("downloads.starter.device_details"))

		// Manage Services CTA navigates to services page.
		click(t, tt, l10n.TR("overview.live.manage_services"))
		settleFrames(tt)
		if canonicalPageID(s.selected) != "services" {
			t.Fatalf("expected navigation to services, got %q", s.selected)
		}
	})

	t.Run("hardware_strip_expand_collapse_and_error_retry_banner", func(t *testing.T) {
		var inspectCalls atomic.Int32
		t.Cleanup(core.SetTestInspectDevice(func(_ context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
			inspectCalls.Add(1)
			return &platforms.DeviceCheckExecution{
				ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{},
				Details: map[string]any{
					"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
					"hardware": map[string]any{
						"os": "darwin", "arch": "arm64", "cpu_model": "Apple M4 Max", "logical_cpus": 16,
						"apple_silicon": true, "memory_total_bytes": int64(64 << 30), "memory_available_bytes": int64(48 << 30),
					},
				},
			}, nil
		}))
		svc, _ := newTestService(t, core.UserSettings{})
		s := readyState("overview")
		s.ctx, s.service = t.Context(), svc
		updates := make(chan func(), 16)
		s.updateWindow = func(fn func()) { updates <- fn }
		s.device = core.DeviceResponse{
			Snapshot:  json.RawMessage(testAppleM4Snapshot),
			LastError: &core.ApiError{Code: "device_inspect_failed", Message: "hardware probe timed out"},
		}

		tt := renderThemed(s.view, 1240, 1600)
		defer tt.Close()
		settleFrames(tt)
		if s.overviewHwExpanded {
			t.Fatal("hardware details should start collapsed")
		}
		requireNoTexts(t, tt, "hardware probe timed out")

		// Expand hardware strip to reveal details and error recovery banner.
		click(t, tt, l10n.TR("downloads.starter.device_details"))
		settleFrames(tt)
		if !s.overviewHwExpanded {
			t.Fatal("expected hardware strip expanded after toggle click")
		}
		requireTexts(t, tt, "hardware probe timed out", l10n.TR("common.retry"))

		// Click Retry in hardware error banner -> calls real service RefreshDevice and clears LastError.
		before := inspectCalls.Load()
		click(t, tt, l10n.TR("common.retry"))
		drainNodeUpdates(t, updates, "device hardware retry", func() bool { return !s.busy && s.device.LastError == nil })
		settleFrames(tt)
		if inspectCalls.Load() <= before || s.device.LastError != nil {
			t.Fatalf("expected hardware refresh retry to succeed: calls=%d->%d err=%+v", before, inspectCalls.Load(), s.device.LastError)
		}
		requireNoTexts(t, tt, "hardware probe timed out")

		// Collapse hardware strip again.
		click(t, tt, l10n.TR("downloads.starter.device_details"))
		settleFrames(tt)
		if s.overviewHwExpanded {
			t.Fatal("expected hardware strip collapsed on second toggle click")
		}
	})

	t.Run("local_active_download_card_progress_cancel_and_dismiss", func(t *testing.T) {
		svc, _ := newTestService(t, core.UserSettings{})
		s := readyState("overview")
		s.ctx, s.service = t.Context(), svc
		updates := make(chan func(), 16)
		s.updateWindow = func(fn func()) { updates <- fn }

		const totalBytes = int64(1 << 30)
		const doneBytes = int64(512 << 20)
		const bps = float64(10 << 20)
		activeTask := core.DownloadTask{
			TaskId: "dl-active-1", Kind: "model", DisplayName: "Qwen3-8B-Q4_K_M.gguf", OutName: "Qwen3-8B-Q4_K_M.gguf",
			State: "downloading", Stage: "downloading", DownloadedBytes: doneBytes, TotalBytes: ptr(totalBytes), BytesPerSecond: ptr(bps),
		}
		s.downloads = []core.DownloadTask{activeTask}

		tt := renderThemed(s.view, 1240, 1600)
		defer tt.Close()
		settleFrames(tt)

		// Progress metadata and Cancel Download action render on Overview.
		requireTexts(t, tt, l10n.TR("downloads.section.tasks"), "Qwen3-8B-Q4_K_M.gguf", l10n.TR("common.action.cancel_download"))
		if !strings.Contains(strings.Join(tt.Texts(), "\n"), "512.00 MiB / 1.00 GiB (50.0%)") {
			t.Fatalf("expected download progress meta on overview, got %v", tt.Texts())
		}

		// Trigger Cancel Download -> confirmation prompt -> confirm dispatches service.CancelDownload.
		click(t, tt, l10n.TR("common.action.cancel_download"))
		settleFrames(tt)
		if s.pendingDestructive.kind != string(destructiveCancelDownload) || s.pendingDestructive.id != "dl-active-1" {
			t.Fatalf("expected cancel confirmation pending, got %+v", s.pendingDestructive)
		}
		click(t, tt, l10n.TR("downloads.action.cancel_confirm"))
		drainNodeUpdates(t, updates, "cancel download dispatched", func() bool { return !s.busy })
		settleFrames(tt)
		if s.pendingDestructive.kind != "" {
			t.Fatalf("expected cancel confirmation cleared, got %+v", s.pendingDestructive)
		}

		// Cancelled task on Overview can be dismissed via UI dismiss button.
		cancelledTask := core.DownloadTask{
			TaskId: "dl-cancelled-1", Kind: "model", DisplayName: "Stopped-Model.gguf", OutName: "Stopped-Model.gguf",
			State: "cancelled", DownloadedBytes: doneBytes, TotalBytes: ptr(totalBytes),
		}
		s.downloads = []core.DownloadTask{cancelledTask}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, "Stopped-Model.gguf")

		click(t, tt, l10n.TR("downloads.action.dismiss")+" · Stopped-Model.gguf")
		settleFrames(tt)
		if !s.isDownloadDismissed(cancelledTask) {
			t.Fatal("expected cancelled download task marked dismissed")
		}
		requireNoTexts(t, tt, "Stopped-Model.gguf")
	})
}

func TestServicesGapsHeadless(t *testing.T) {
	t.Run("kpi_strip_lifecycle_states_and_memory_bar", func(t *testing.T) {
		const eng, model = "llama.cpp · Metal", "Qwen3-14B-Q4.gguf"
		s := newRegistryState("services",
			[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
			[]core.ModelAsset{{Name: model, Format: "gguf", Available: true, SizeBytes: ptr(int64(8 << 30)), Path: "/models/qwen.gguf"}},
		)
		s.memorySummary = core.ServiceMemoryBudget{Known: true, TotalGB: 64, AvailableGB: 48, UsedGB: 0, RemainingGB: 48, Enough: true}

		tt := renderThemed(s.view, 1240, 2000)
		defer tt.Close()
		settleFrames(tt)

		// 1. Idle state.
		requireTexts(t, tt, l10n.TR("services.kpi.active"), l10n.TR("services.kpi.idle_sub"), l10n.TRf("services.kpi.memory_total_sub", "total", "64"))

		// 2. Starting / preparing state.
		s.standalone.preparing = map[string]bool{model: true}
		s.standalone.lastParams = map[string]standaloneAttempt{model: {engine: eng, context: 8192}}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, l10n.TR("sidebar.status.service_starting"), l10n.TR("models.serve.badge.preparing"))

		// 3. Running state with active memory usage.
		s.standalone.preparing = nil
		runSvc := runningStandaloneSvc("", model, eng, "llama-cpp", 16384, 8080)
		runSvc.RuntimeMemoryGB, runSvc.Endpoint = ptr(12.5), "http://127.0.0.1:8080"
		s.managedServices, s.engineState = []core.EngineState{runSvc}, runSvc
		s.memorySummary = core.ServiceMemoryBudget{Known: true, TotalGB: 64, AvailableGB: 48, UsedGB: 12.5, RemainingGB: 35.5, Enough: true}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt,
			l10n.TRf("services.kpi.instances_count", "count", 1),
			l10n.TRf("services.kpi.memory_budget_sub", "available", "48.0"),
			"12.5", "35.5",
		)

		// 4. Orphaned state.
		orphan := core.EngineState{
			ServiceID: core.ServiceIDFor(model, eng), State: "orphaned", Origin: core.EngineOriginStandalone,
			Family: "llama-cpp", EngineName: eng, ModelName: model, Port: 8080, Pid: 41001,
		}
		s.managedServices, s.engineState = []core.EngineState{orphan}, orphan
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, l10n.TR("services.page.summary_orphaned"), l10n.TR("services.orphan.title"))

		// 5. Failed state.
		s.managedServices = nil
		s.engineState = core.EngineState{State: "failed", Error: &core.ApiError{Code: "engine_crashed", Message: "exit status 1"}}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, l10n.TR("services.page.summary_failed"), l10n.TR("services.failed.title"))

		// Memory bar threshold assertions & bar-visible KPI render (when TotalGB == 0).
		_, okBar := knownMemoryKPIItems(core.ServiceMemoryBudget{Known: true, AvailableGB: 40, UsedGB: 20, RemainingGB: 20})
		_, warnBar := knownMemoryKPIItems(core.ServiceMemoryBudget{Known: true, AvailableGB: 40, UsedGB: 35, RemainingGB: 5})
		_, dangerBar := knownMemoryKPIItems(core.ServiceMemoryBudget{Known: true, AvailableGB: 40, UsedGB: 39.5, RemainingGB: 0.5})
		if !okBar.ShowBar || okBar.BarKind != design.StateSuccess || !warnBar.ShowBar || warnBar.BarKind != design.StateWarning || !dangerBar.ShowBar || dangerBar.BarKind != design.StateDanger {
			t.Fatalf("unexpected KPI memory bar states: ok=%+v warn=%+v danger=%+v", okBar, warnBar, dangerBar)
		}
		s.memorySummary = core.ServiceMemoryBudget{Known: true, TotalGB: 0, AvailableGB: 40, UsedGB: 35, RemainingGB: 5, Enough: true}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, "35.0", "5.0")
	})

	t.Run("params_drawer_edit_restart_context_lan_and_advanced_args", func(t *testing.T) {
		const eng, model = "llama.cpp · Metal", "Qwen3-14B-Q4.gguf"
		s := newRegistryState("services",
			[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
			[]core.ModelAsset{{Name: model, Format: "gguf", Available: true, SizeBytes: ptr(int64(8 << 30)), ContextLength: ptr(int64(131072)), Path: "/models/qwen.gguf"}},
		)
		s.device.Snapshot = json.RawMessage(testAppleM4Snapshot)
		svc := runningStandaloneSvc("", model, eng, "llama-cpp", 8192, 8080)
		svc.Endpoint = "http://127.0.0.1:8080"
		s.managedServices, s.engineState = []core.EngineState{svc}, svc

		tt := renderThemed(s.view, 1240, 2200)
		defer tt.Close()
		settleFrames(tt)

		// Open Params Drawer in Edit/Restart mode from the running service card.
		click(t, tt, l10n.TR("services.card.action.params"))
		settleFrames(tt)
		if !s.serviceParams.open || s.serviceParams.mode != serviceParamsModeRunning || s.serviceParams.serviceID != svc.ServiceID {
			t.Fatalf("expected params drawer open in running mode: %+v", s.serviceParams)
		}
		requireTexts(t, tt, l10n.TR("services.params.title.running"), l10n.TR("services.params.action.save_restart"))

		// Click Context Length selector and choose 32K.
		rlSelectOption(t, tt, l10n.TR("common.context_length"), "32K")
		if s.serviceParams.contextPreset != "32768" || s.serviceParams.tier != serviceParamsTierCustom {
			t.Fatalf("expected contextPreset=32768 custom tier, got ctx=%q tier=%q", s.serviceParams.contextPreset, s.serviceParams.tier)
		}

		// Click LAN Access checkbox on and off, verifying LAN warning toggles.
		requireNoTexts(t, tt, l10n.TR("services.params.lan_warning"))
		click(t, tt, l10n.TR("services.params.lan_label"))
		settleFrames(tt)
		if !s.serviceParams.lanAccess {
			t.Fatal("expected lanAccess=true after clicking LAN checkbox")
		}
		requireTexts(t, tt, l10n.TR("services.params.lan_warning"))

		click(t, tt, l10n.TR("services.params.lan_label"))
		settleFrames(tt)
		if s.serviceParams.lanAccess {
			t.Fatal("expected lanAccess=false after second click")
		}
		requireNoTexts(t, tt, l10n.TR("services.params.lan_warning"))

		// Expand Advanced Args fold and edit extra args textbox.
		requireNoRole(t, tt, ui.RoleTextField, l10n.TR("services.params.extra_args_label"))
		click(t, tt, l10n.TR("services.params.advanced_fold"))
		settleFrames(tt)
		requireRole(t, tt, ui.RoleTextField, l10n.TR("services.params.extra_args_label"))
		requireTexts(t, tt, l10n.TR("services.params.threads_label"))

		clickTextField(t, tt, l10n.TR("services.params.extra_args_label"))
		tt.Type("--top-p 0.9")
		settleFrames(tt)
		if s.serviceParams.extraArgsText != "--top-p 0.9" {
			t.Fatalf("expected extraArgsText=--top-p 0.9, got %q", s.serviceParams.extraArgsText)
		}
		req, errMsg := s.parseServiceParamsRequest(s.registry.Models[0], true)
		if errMsg != "" || !strings.Contains(s.buildServiceParamsCommandPreview(s.registry.Models[0], true, req), "--top-p 0.9") {
			t.Fatalf("expected extra args reflected in preview: err=%q req=%+v", errMsg, req)
		}
	})

	t.Run("orphan_service_discard_button_and_confirm", func(t *testing.T) {
		svc, _ := newTestService(t, core.UserSettings{})
		const eng, model = "llama.cpp · Metal", "Qwen3-14B-Q4.gguf"
		s := newRegistryState("services",
			[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
			[]core.ModelAsset{{Name: model, Format: "gguf", Available: true, Path: "/models/qwen.gguf"}},
		)
		s.ctx, s.service = t.Context(), svc
		updates := make(chan func(), 16)
		s.updateWindow = func(fn func()) { updates <- fn }
		orphan := core.EngineState{
			ServiceID: core.ServiceIDFor(model, eng), State: "orphaned", Origin: core.EngineOriginStandalone,
			Family: "llama-cpp", EngineName: eng, ModelName: model, Port: 8080, Pid: 41990,
			Endpoint: "http://127.0.0.1:8080",
			Error:    &core.ApiError{Code: "service_identity_unreadable", Message: l10n.TR("engine.notice.orphan_unconfirmed")},
		}
		s.managedServices, s.engineState = []core.EngineState{orphan}, orphan

		tt := renderThemed(s.view, 1240, 1800)
		defer tt.Close()
		settleFrames(tt)
		requireTexts(t, tt, l10n.TR("engine.orphan.stop"), l10n.TR("engine.orphan.discard"))

		// Click Discard (distinct from Stop) -> opens discard confirm dialog -> confirm executes discard.
		click(t, tt, l10n.TR("engine.orphan.discard"))
		settleFrames(tt)
		if s.pendingDestructive.kind != string(destructiveDiscardOrphan) {
			t.Fatalf("expected pending destructiveDiscardOrphan, got %+v", s.pendingDestructive)
		}
		requireTexts(t, tt, l10n.TR("engine.orphan.discard_confirm"))
		requireNoTexts(t, tt, l10n.TR("engine.orphan.stop_confirm"))

		click(t, tt, l10n.TR("engine.orphan.discard_confirm"))
		drainNodeUpdates(t, updates, "orphan discard finished", func() bool { return !s.busy })
		settleFrames(tt)
		if s.pendingDestructive.kind != "" {
			t.Fatalf("expected discard confirmation cleared, got %+v", s.pendingDestructive)
		}
	})

	t.Run("external_client_conflict_dialog_actions_and_recheck", func(t *testing.T) {
		const eng, model = "llama.cpp · Metal", "Qwen3-14B-Q4.gguf"
		s := newRegistryState("services",
			[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
			[]core.ModelAsset{{Name: model, Format: "gguf", Available: true, SizeBytes: ptr(int64(8 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/qwen.gguf"}},
		)
		s.device.Snapshot = json.RawMessage(testAppleM4Snapshot)
		svc := runningStandaloneSvc("", model, eng, "llama-cpp", 8192, 8080)
		svc.Pid, svc.Endpoint = 5100, "http://127.0.0.1:8080"
		s.managedServices, s.engineState = []core.EngineState{svc}, svc

		probeResult := core.ExternalConnProbe{
			Status: core.ExclusivityExternal, Port: 8080, SelfPID: 5100,
			Clients: []string{"python3 (PID 4242)"},
		}
		var probeCalls int
		s.probeServiceConnFunc = func(_ context.Context, _ string) core.ExternalConnProbe {
			probeCalls++
			return probeResult
		}

		tt := renderThemed(s.view, 1240, 2000)
		defer tt.Close()
		settleFrames(tt)

		triggerBenchmarkFromCard := func() {
			click(t, tt, l10n.TR("common.more"))
			settleFrames(tt)
			click(t, tt, l10n.TR("workspace.benchmark"))
			settleFrames(tt)
		}

		// 1. Conflict detected -> Cancel closes dialog without entering benchmarks flow.
		triggerBenchmarkFromCard()
		if !s.extCheckDialog.open || probeCalls != 1 {
			t.Fatalf("expected extCheckDialog open after probe: open=%v calls=%d", s.extCheckDialog.open, probeCalls)
		}
		requireTexts(t, tt, l10n.TR("services.ext_check.title"), "python3 (PID 4242)", l10n.TR("services.ext_check.action.dedicated_instance"))
		click(t, tt, l10n.TR("common.cancel"))
		settleFrames(tt)
		if s.extCheckDialog.open || s.benchFlowOpen {
			t.Fatalf("Cancel should dismiss conflict dialog without starting flow: open=%v bench=%v", s.extCheckDialog.open, s.benchFlowOpen)
		}

		// 2. Launch Dedicated Instance sets isolated mode and opens benchmark flow.
		triggerBenchmarkFromCard()
		click(t, tt, l10n.TR("services.ext_check.action.dedicated_instance"))
		settleFrames(tt)
		if s.extCheckDialog.open || !s.benchFlowOpen || s.pendingExclusivityMode != "isolated" || s.pendingExclusivity != "" {
			t.Fatalf("dedicated_instance mismatch: open=%v bench=%v mode=%q excl=%q", s.extCheckDialog.open, s.benchFlowOpen, s.pendingExclusivityMode, s.pendingExclusivity)
		}

		// 3. Insufficient memory hides Dedicated Instance and allows Benchmark Anyway.
		s.selected, s.benchFlowOpen = "services", false
		s.extCheckDialog = extConnCheckDialogState{
			open: true, serviceID: svc.ServiceID, servicePID: svc.Pid, modelName: model, engineName: eng, endpoint: svc.Endpoint,
			probe: probeResult, hasBudget: true,
			memoryBudget: core.ServiceMemoryBudget{Known: true, RemainingGB: 2.0, EstimatedGB: 9.5, Enough: false},
		}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, l10n.TRf("services.ext_check.memory_insufficient", "remaining", "2.0", "est", "9.5"))
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("services.ext_check.action.dedicated_instance"))
		click(t, tt, l10n.TR("services.ext_check.action.benchmark_anyway"))
		settleFrames(tt)
		if s.extCheckDialog.open || !s.benchFlowOpen || s.pendingExclusivityMode != "reuse" || s.pendingExclusivity != core.ExclusivityExternal {
			t.Fatalf("benchmark_anyway mismatch: open=%v bench=%v mode=%q excl=%q", s.extCheckDialog.open, s.benchFlowOpen, s.pendingExclusivityMode, s.pendingExclusivity)
		}

		// 4. Re-probing after external client clears proceeds straight to benchmarks without conflict dialog.
		s.selected, s.benchFlowOpen = "services", false
		probeResult = core.ExternalConnProbe{Status: core.ExclusivityExclusive, Port: 8080, SelfPID: 5100}
		s.notify()
		settleFrames(tt)
		triggerBenchmarkFromCard()
		if s.extCheckDialog.open || !s.benchFlowOpen || s.pendingExclusivityMode != "reuse" || s.pendingExclusivity != "" {
			t.Fatalf("clean recheck should bypass conflict dialog: open=%v bench=%v mode=%q excl=%q", s.extCheckDialog.open, s.benchFlowOpen, s.pendingExclusivityMode, s.pendingExclusivity)
		}
	})

	t.Run("remote_service_card_port_tunnel_open_and_close", func(t *testing.T) {
		const nodeID, svcID, model, eng = "node-win", "svc-remote-1", "Qwen3-32B-Q4_K_M.gguf", "llama.cpp · CUDA"
		s := readyState("services")
		s.ctx = t.Context()
		s.nodes.activeID = nodeID
		s.nodes.snapshots = []core.NodeSnapshot{{
			Record: core.NodeRecord{NodeID: nodeID, DisplayName: "Win-RTX4090", Platform: "windows/amd64"},
			Online: true,
			Services: []core.EngineState{{
				ServiceID: svcID, State: "running", Origin: core.EngineOriginStandalone,
				Family: "llama-cpp", EngineName: eng, ModelName: model, Model: model,
				Port: 48857, ContextSize: 16384, Pid: 9100, Endpoint: "http://127.0.0.1:48857",
			}},
		}}
		var openedPort int
		var closedTunnelID string
		s.nodes.openTunnelFn = func(_ context.Context, req remote.OpenTunnelRequest) (remote.TunnelInfo, *core.ApiError) {
			openedPort = req.RemotePort
			tun := remote.TunnelInfo{
				TunnelID: "tun-1", NodeID: req.NodeID, NodeName: req.NodeName, ServiceID: req.ServiceID,
				ModelName: req.ModelName, RemotePort: req.RemotePort, LocalPort: 18080, LocalURL: "http://127.0.0.1:18080/v1",
			}
			s.nodes.tunnels = append(s.nodes.tunnels, tun)
			return tun, nil
		}
		s.nodes.closeTunnelFn = func(id string) *core.ApiError {
			closedTunnelID = id
			s.nodes.tunnels = slices.DeleteFunc(s.nodes.tunnels, func(tun remote.TunnelInfo) bool { return tun.TunnelID == id })
			return nil
		}

		tt := renderThemed(s.view, 1240, 1800)
		defer tt.Close()
		settleFrames(tt)

		requireTexts(t, tt, model, l10n.TR("nodes.tunnels.map_action"))
		requireNoTexts(t, tt, "http://127.0.0.1:18080/v1")

		// Toggle Port Tunnel ON via switch click.
		click(t, tt, l10n.TR("nodes.tunnels.map_action"))
		settleFrames(tt)
		if openedPort != 48857 || len(s.nodes.tunnels) != 1 {
			t.Fatalf("expected tunnel opened for port 48857: port=%d tunnels=%+v", openedPort, s.nodes.tunnels)
		}
		requireTexts(t, tt, "http://127.0.0.1:18080/v1")

		// Toggle Port Tunnel OFF via switch click.
		click(t, tt, l10n.TR("nodes.tunnels.map_action"))
		settleFrames(tt)
		if closedTunnelID != "tun-1" || len(s.nodes.tunnels) != 0 {
			t.Fatalf("expected tunnel tun-1 closed: closed=%q tunnels=%+v", closedTunnelID, s.nodes.tunnels)
		}
		requireNoTexts(t, tt, "http://127.0.0.1:18080/v1")
	})
}
