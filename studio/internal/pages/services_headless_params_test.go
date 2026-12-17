package pages

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestServicesHeadlessParamsDrawerPresetsMemoryPortConflictAndOMLX(t *testing.T) {
	setTestCoreVersion(t, "0.0.46")
	t.Cleanup(core.SetTestInspectDevice(func(_ context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		return &platforms.DeviceCheckExecution{
			ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
				"hardware": map[string]any{
					"os": "darwin", "arch": "arm64", "cpu_model": "Apple M4", "logical_cpus": 10, "apple_silicon": true,
					"memory_total_bytes": int64(16 << 30), "memory_available_bytes": int64(14 << 30),
				},
			},
		}, nil
	}))
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "preparation.json"), []byte(`{"kind":"community_init.v1","schema_version":3}`))
	model14 := filepath.Join(dir, "models", "Qwen3-14B-Q4_K_M.gguf")
	model32 := filepath.Join(dir, "models", "DeepSeek-R1-Distill-32B-Q4_K_M.gguf")
	engBin := filepath.Join(dir, "engines", "llama-server")
	writeTestFile(t, model14, []byte("gguf14"))
	writeTestFile(t, model32, []byte("gguf32"))
	writeTestFile(t, engBin, []byte("#!/bin/sh\nexit 0\n"))
	if err := os.Chmod(engBin, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(core.SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{
			ExitCode: 0, Status: "scanned", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"definition": inferyard.AssetScanDefinition,
				"models": []map[string]any{
					{"name": "Qwen3-14B-Q4_K_M.gguf", "format": "gguf", "available": true, "reason": nil, "size_bytes": int64(9126805504), "context_length": int64(131072), "path": model14},
					{"name": "DeepSeek-R1-Distill-32B-Q4_K_M.gguf", "format": "gguf", "available": true, "reason": nil, "size_bytes": int64(20615843020), "context_length": int64(131072), "path": model32},
				},
				"engines": []map[string]any{
					{"path": engBin, "family": "llama-cpp", "version": "b12232", "install_mode": "binary", "managed": true, "deletable": true, "modified_ns": int64(0)},
				},
				"model_requests_sent": 0,
			},
		}, nil
	}))
	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir})
	var reg core.Registry
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		reg = svc.Registry()
		if !reg.Refreshing && len(reg.Models) >= 2 && len(reg.Engines) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(reg.Engines) == 0 || len(reg.Models) < 2 {
		t.Fatalf("expected scanned test registry, got %+v", reg)
	}
	engName := reg.Engines[0].Name

	s := newRegistryState("services", reg.Engines, reg.Models)
	s.ctx, s.service = t.Context(), svc
	// 16 GiB RAM host so 32B GGUF (~20 GB) hits real memory budget block while 14B (~9 GB) fits.
	s.device.Snapshot = json.RawMessage(`{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4","logical_cpus":10,"memory_total_bytes":17179869184,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4","memory_total_bytes":17179869184}]}}}`)
	s.engine, s.model = engName, "Qwen3-14B-Q4_K_M.gguf"
	s.openServiceParamsDrawerForNew()
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }

	tt := renderThemed(s.view, 1240, 2200)
	settleMotion(tt)
	if !s.serviceParams.open || s.serviceParams.mode != serviceParamsModeNew {
		t.Fatal("expected service params drawer open in new mode")
	}
	click(t, tt, l10n.TR("services.params.tier.throughput"))
	tt.Frame()
	click(t, tt, l10n.TR("services.params.preset.save_as"))
	tt.Frame()
	settleMotion(tt)
	s.serviceParams.namedPresetDraft = "Fast-Throughput-Preset"
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("common.save"))
	tt.Frame()
	if s.serviceParams.presetChoice != "Fast-Throughput-Preset" {
		t.Fatalf("expected saved preset selected, got %q", s.serviceParams.presetChoice)
	}
	if !slices.ContainsFunc(svc.RecentServices(), func(p core.ServicePreset) bool { return p.PresetName == "Fast-Throughput-Preset" }) {
		t.Fatalf("expected named preset persisted in real core.Service: %+v", svc.RecentServices())
	}

	// LAN access toggle reveals LAN warning.
	s.serviceParams.lanAccess = true
	s.notify()
	tt.Frame()
	requireTexts(t, tt, l10n.TR("services.params.lan_warning"))
	s.serviceParams.lanAccess = false

	// 32B model exceeds 16 GiB RAM budget -> start button is disabled and drawer does not launch.
	s.serviceParams.model = "DeepSeek-R1-Distill-32B-Q4_K_M.gguf"
	s.notify()
	tt.Frame()
	settleMotion(tt)
	if info := requireRole(t, tt, ui.RoleButton, l10n.TR("common.action.start_service")); !info.Disabled {
		t.Fatal("expected start_service button disabled for memory-blocked 32B model")
	}
	click(t, tt, l10n.TR("common.action.start_service"))
	tt.Frame()
	if !s.serviceParams.open || s.standalone.isPreparing("DeepSeek-R1-Distill-32B-Q4_K_M.gguf") || len(s.activeManagedServices()) != 0 {
		t.Fatal("memory-blocked 32B model should not start")
	}

	// Real occupied loopback TCP port -> StartStandalone returns engine_port_in_use.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busyPort := ln.Addr().(*net.TCPAddr).Port
	s.failure = nil
	s.serviceParams.model = "Qwen3-14B-Q4_K_M.gguf"
	s.notify()
	tt.Frame()
	s.serviceParams.portText = strconv.Itoa(busyPort)
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("common.action.start_service"))
	drainNodeUpdates(t, updates, "port conflict failure", func() bool { return s.failure != nil })
	if s.failure.Code != "engine_port_in_use" {
		t.Fatalf("expected engine_port_in_use for port %d, got %+v", busyPort, s.failure)
	}

	// oMLX tuning drawer, command preview (bare --no-cache), and local candidate request validation.
	const omlxEng = "oMLX · 0.8.5"
	const mlxModel = "Qwen3-4B-MLX"
	s.registry.Engines = append(s.registry.Engines, core.EngineAsset{Name: omlxEng, Family: "omlx", Kind: "local_installation", Backend: "metal", Path: "/engines/omlx/installation.json"})
	s.checks.Engines[omlxEng] = core.EngineEligibility{State: core.EngineCheckEligible, Family: "omlx"}
	s.registry.Models = append(s.registry.Models, core.ModelAsset{Name: mlxModel, Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(3 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-4B-MLX"})
	s.serviceParams.engine, s.serviceParams.model, s.serviceParams.open = omlxEng, mlxModel, true
	s.notify()
	tt.Frame()
	settleMotion(tt)
	s.serviceParams.portText = "8000"
	s.serviceParams.omlxMaxConc, s.serviceParams.omlxMemGuard, s.serviceParams.omlxHotCache, s.serviceParams.omlxSSDCache, s.serviceParams.omlxNoCache = "4", "balanced", "8GB", "20GB", true
	s.notify()
	tt.Frame()
	requireTexts(t, tt, l10n.TR("services.params.tuning.omlx_title"))
	cmdPreview := s.buildServiceParamsCommandPreview(s.registry.Models[len(s.registry.Models)-1], true, core.StandaloneStartRequest{ContextSize: 8192, Port: 8000})
	if cmdPreview != "omlx serve --model-dir /models/Qwen3-4B-MLX --host 127.0.0.1 --port 8000 --max-concurrent-requests 4 --memory-guard balanced --hot-cache-max-size 8GB --paged-ssd-cache-max-size 20GB --no-cache" {
		t.Fatalf("unexpected oMLX command preview: %q", cmdPreview)
	}
	s.serviceParams.open, s.selected, s.benchFlowOpen = false, "benchmarks", true
	s.progress = &inferyard.WorkspaceProgress{
		NextAction: "prepare_candidate",
		Bundles:    []inferyard.BundleProgress{{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing", NextAction: "prepare_candidate"}},
	}
	s.engine, s.model = omlxEng, mlxModel
	s.notify()
	tt.Frame()
	if msg := s.localSelectionError(); msg != "" {
		t.Fatalf("unexpected oMLX selection error: %q", msg)
	}
	req := s.localCandidateRequest([]string{inferyard.DefaultBundleCore}, &core.EngineState{Pid: 4001, Endpoint: "http://127.0.0.1:8000"})
	if req == nil || req.EngineName != omlxEng || req.ServicePID != 4001 || req.Endpoint != "http://127.0.0.1:8000" {
		t.Fatalf("unexpected oMLX candidate request: %+v", req)
	}
}

func TestServicesHeadlessRecentServicesPruneRemoveAndDeleteModal(t *testing.T) {
	svc, _ := newTestService(t, core.UserSettings{})
	const eng, model = "llama.cpp · PrismML Metal", "Qwen3-14B-Q4_K_M.gguf"
	presets := []core.ServicePreset{
		{NodeID: core.LocalNodeID, Model: model, Engine: eng, ContextSize: 16384, GPULayers: ptr(-1), LastStartedAt: "2026-11-28T10:00:00Z"},
		{NodeID: core.LocalNodeID, PresetName: "LongCtx-Q8", Model: model, Engine: eng, ContextSize: 65536, GPULayers: ptr(-1), ExtraArgs: []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}, LastStartedAt: "2026-11-28T09:30:00Z"},
		{NodeID: core.LocalNodeID, PresetName: "Parallel-4x", Model: model, Engine: eng, ContextSize: 32768, GPULayers: ptr(-1), ExtraArgs: []string{"-fa", "on", "-np", "4"}, LastStartedAt: "2026-11-28T09:00:00Z"},
		{NodeID: core.LocalNodeID, Model: "Deleted-Model.gguf", Engine: eng, ContextSize: 8192, LastStartedAt: "2026-11-20T08:00:00Z"},
	}
	for _, p := range presets {
		if err := svc.SaveNodeServicePreset(core.LocalNodeID, p); err != nil {
			t.Fatal(err)
		}
	}

	s := newRegistryState("overview",
		[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
		[]core.ModelAsset{{Name: model, Format: "gguf", Available: true, SizeBytes: ptr(int64(9 << 30)), ContextLength: ptr(int64(131072)), Path: "/models/qwen.gguf"}},
	)
	s.service = svc
	s.recentServices = svc.RecentServices()

	tt := renderThemed(s.view, 1240, 2200)
	settleMotion(tt)
	click(t, tt, l10n.TRf("services.recent.action.prune_unavailable", "count", 1))
	tt.Frame()
	if len(s.recentServices) != 3 || len(svc.RecentServices()) != 3 {
		t.Fatalf("expected 3 presets after prune, got ui=%d svc=%d", len(s.recentServices), len(svc.RecentServices()))
	}

	click(t, tt, l10n.TR("services.recent.action.remove")+" · "+model)
	tt.Frame()
	if len(s.recentServices) != 2 || len(svc.RecentServices()) != 2 || s.pendingDeletePreset != nil {
		t.Fatalf("expected default recent entry removed immediately: ui=%d svc=%d modal=%v", len(s.recentServices), len(svc.RecentServices()), s.pendingDeletePreset)
	}

	click(t, tt, l10n.TR("services.recent.action.delete_preset")+" · "+model+" · LongCtx-Q8")
	tt.Frame()
	settleMotion(tt)
	if s.pendingDeletePreset == nil || !tt.HasText(l10n.TR("services.recent.delete_preset.title")) {
		t.Fatal("expected confirmation modal for named preset deletion")
	}
	click(t, tt, l10n.TR("services.recent.delete_preset.confirm"))
	tt.Frame()
	if len(s.recentServices) != 1 || len(svc.RecentServices()) != 1 || s.pendingDeletePreset != nil {
		t.Fatalf("expected named preset deleted: ui=%d svc=%d", len(s.recentServices), len(svc.RecentServices()))
	}
}
