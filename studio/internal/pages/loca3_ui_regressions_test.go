package pages

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestMLXVLMErrorBannerAndInstalledCardExposeRepairAndDedupeCodes(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("models")
	s.ctx = t.Context()
	s.modelsTab = modelsTabInstalled
	dir := t.TempDir()
	mlxRoot := filepath.Join(dir, "engines", "mlx-lm-0.32.2")
	pyPath := filepath.Join(mlxRoot, "venv", "bin", "python")
	writeTestFile(t, pyPath, []byte("#!/bin/sh\n"))
	instPath := filepath.Join(mlxRoot, "installation.json")
	writeTestFile(t, instPath, []byte(`{"schema_version":3,"definition":"local-engine-installation.v1","family":"mlx-lm","executable":"`+filepath.ToSlash(pyPath)+`","working_directory":"`+filepath.ToSlash(mlxRoot)+`"}`))
	mlxEng := core.EngineAsset{
		Name:        "mlx-lm · 0.32.2",
		Family:      "mlx-lm",
		Version:     provisioning.MLXLMVersion,
		Path:        instPath,
		Kind:        "local_installation",
		InstallMode: "managed_venv",
		Managed:     true,
		Deletable:   true,
	}
	gib := float64(1 << 30)
	modelBytes := int64(18.98 * gib)
	model := core.ModelAsset{
		Name:      "Qwen4-35B-A3B-Uncensored-MLX-AD-2bit",
		Format:    "directory",
		Path:      filepath.Join(dir, "models", "qwen4"),
		SizeBytes: &modelBytes,
		Available: true,
	}
	s.registry = core.Registry{Engines: []core.EngineAsset{mlxEng}, Models: []core.ModelAsset{model}}
	s.checks = core.EngineCheckOverview{Engines: map[string]core.EngineEligibility{
		mlxEng.Name: {State: core.EngineCheckEligible, Family: "mlx-lm", Version: provisioning.MLXLMVersion},
	}}
	s.standalone.lastModel = model.Name
	setMap(&s.standalone.lastParams, model.Name, standaloneAttempt{engine: mlxEng.Name, context: 8192})

	detailMsg := `model architecture "qwen4_moe" requires mlx-vlm>=0.8.4 in the mlx-lm virtual environment`
	apiErr := &core.ApiError{
		Code:        "mlx_vlm_required",
		Limitations: []string{"mlx_vlm_required"},
		Details: map[string]any{
			"detail":           detailMsg,
			"model_type":       "qwen4_moe",
			"required_package": "mlx-vlm",
			"min_version":      "0.8.4",
		},
	}
	s.failure, s.failurePage = apiErr, "models"
	s.standalone.bannerRepairTarget = standaloneRepairTarget{nodeID: core.LocalNodeID, model: model.Name, engine: mlxEng.Name}
	s.standalone.setLastErrorForTarget(model.Name, core.LocalNodeID, mlxEng.Name, apiErr)

	headline, matched := resolveErrorHeadline(apiErr)
	if !matched || headline != l10n.TR("err.mlx_vlm_required") {
		t.Fatalf("expected matched err.mlx_vlm_required headline, got matched=%v headline=%q", matched, headline)
	}
	if lims := distinctErrorLimitations(apiErr); len(lims) != 0 {
		t.Fatalf("expected duplicate limitation equal to code to be filtered, got %v", lims)
	}
	if diag := formatErrorDiagnostics(apiErr, ""); strings.Contains(diag, "limitations: mlx_vlm_required") {
		t.Fatalf("expected diagnostics not to repeat code as limitation, got:\n%s", diag)
	}

	var repairedEngines []string
	updates := makeUpdatesChan(s)
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		repairMLXVLM: func(engineName string) (core.DownloadTask, *core.ApiError) {
			repairedEngines = append(repairedEngines, engineName)
			return core.DownloadTask{TaskId: "repair-1", Kind: "engine_update", State: "downloading", OutName: engineName}, nil
		},
	}

	// 1. Verify top error banner repair action independently.
	tt := renderThemed(s.view, 1280, 1400)
	requireTexts(t, tt, l10n.TR("err.mlx_vlm_required"), detailMsg, l10n.TR("models.engine.action.repair_mlx"))
	requireNoTexts(t, tt, l10n.TR("common.error.limitations_label"))

	click(t, tt, l10n.TR("models.engine.action.repair_mlx"))
	drainWindowBusy(t, s, updates)
	tt.Frame()
	if len(repairedEngines) != 1 || repairedEngines[0] != mlxEng.Name {
		t.Fatalf("expected banner repair button to call RepairMLXVLM(%q), got %v", mlxEng.Name, repairedEngines)
	}
	if s.failure != nil {
		t.Fatalf("expected failure banner cleared after triggering repair, got %+v", s.failure)
	}

	// 2. Verify installed model card repair action independently when top banner is absent.
	s.standalone.setLastErrorForTarget(model.Name, core.LocalNodeID, mlxEng.Name, apiErr)
	s.notify()
	tt.Frame()
	settleMotion(tt)
	cardRepairLabel := l10n.TR("models.engine.action.repair_mlx") + " · " + mlxEng.Name
	click(t, tt, cardRepairLabel)
	drainWindowBusy(t, s, updates)
	tt.Frame()
	if len(repairedEngines) != 2 || repairedEngines[1] != mlxEng.Name {
		t.Fatalf("expected model card repair button to call RepairMLXVLM(%q), got %v", mlxEng.Name, repairedEngines)
	}
}

func TestMLXRepairDoesNotLeakOrTargetAnotherNodeAcrossNodeSwitch(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("models")
	s.ctx = t.Context()
	s.modelsTab = modelsTabInstalled
	dir := t.TempDir()
	mlxRoot := filepath.Join(dir, "engines", "mlx-lm-0.32.2")
	pyPath := filepath.Join(mlxRoot, "venv", "bin", "python")
	writeTestFile(t, pyPath, []byte("#!/bin/sh\n"))
	instPath := filepath.Join(mlxRoot, "installation.json")
	writeTestFile(t, instPath, []byte(`{"schema_version":3,"definition":"local-engine-installation.v1","family":"mlx-lm","executable":"`+filepath.ToSlash(pyPath)+`","working_directory":"`+filepath.ToSlash(mlxRoot)+`"}`))
	localEng := core.EngineAsset{
		Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Version: provisioning.MLXLMVersion,
		Path: instPath, Kind: "local_installation", InstallMode: "managed_venv", Managed: true, Deletable: true,
	}
	otherLocalEng := core.EngineAsset{
		Name: "mlx-lm · other", Family: "mlx-lm", Version: provisioning.MLXLMVersion,
		Path: instPath, Kind: "local_installation", InstallMode: "managed_venv", Managed: true, Deletable: true,
	}
	s.registry = core.Registry{Engines: []core.EngineAsset{localEng}}
	deletable := true
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Node A", Platform: "darwin/arm64"},
		Online: true,
		AssetsSnapshot: core.AssetsState{
			Parsed: &inferyard.AssetScan{
				Engines: []inferyard.ScannedEngine{{
					Family:      "mlx-lm",
					Version:     provisioning.MLXLMVersion,
					Path:        "/opt/remote/engines/mlx-lm-0.32.2/installation.json",
					InstallMode: "managed_venv",
					Deletable:   &deletable,
				}},
			},
		},
	}}
	remoteProj := core.ProjectNodeRegistry(s.nodes.snapshots[0])
	if len(remoteProj.Engines) != 1 {
		t.Fatalf("expected 1 projected remote mlx-lm engine, got %+v", remoteProj.Engines)
	}
	remoteEngName := remoteProj.Engines[0].Name
	localEng.Name = remoteEngName
	s.registry = core.Registry{Engines: []core.EngineAsset{localEng}}

	apiErr := &core.ApiError{Code: "mlx_vlm_required", Limitations: []string{"mlx_vlm_required"}}
	s.failure, s.failurePage = apiErr, "models"
	s.standalone.bannerRepairTarget = standaloneRepairTarget{nodeID: core.LocalNodeID, model: "Qwen4-MLX", engine: localEng.Name}
	s.standalone.setLastErrorForTarget("Qwen4-MLX", core.LocalNodeID, localEng.Name, apiErr)

	// 1. Even if active node switches directly without reset to a remote node having a same-named repairable engine,
	// local failure must not resolve or dispatch to remote node-a.
	s.nodes.activeID = "node-a"
	if _, _, ok := s.resolveMLXRepairTarget("", apiErr); ok {
		t.Fatal("expected local failure repair target rejected when remote node-a is active")
	}
	if _, _, ok := s.resolveMLXRepairTarget("Qwen4-MLX", apiErr); ok {
		t.Fatal("expected local card repair target rejected when remote node-a is active")
	}
	// A genuine remote failure originating on node-a still resolves the remote repairable engine.
	s.standalone.bannerRepairTarget = standaloneRepairTarget{nodeID: "node-a", model: "Qwen4-MLX", engine: remoteEngName}
	if tgt, eng, ok := s.resolveMLXRepairTarget("", apiErr); !ok || tgt.nodeID != "node-a" || eng.Name != remoteEngName {
		t.Fatalf("expected remote-origin failure to resolve node-a engine %q, got ok=%v tgt=%+v eng=%+v", remoteEngName, ok, tgt, eng)
	}

	// 2. Switching nodes via resetTargetTransientSelections clears stale failure & standalone error state.
	s.nodes.activeID = ""
	s.resetTargetTransientSelections()
	if s.failure != nil || len(s.standalone.lastErrors) != 0 || s.standalone.bannerRepairTarget.engine != "" {
		t.Fatalf("expected node switch reset to clear stale failure and repair target, got failure=%+v errs=%v target=%+v",
			s.failure, s.standalone.lastErrors, s.standalone.bannerRepairTarget)
	}

	// 3. When the originally failed local engine is absent, do not fall back to an unrelated mlx-lm installation.
	s.registry = core.Registry{Engines: []core.EngineAsset{otherLocalEng}}
	s.failure, s.failurePage = apiErr, "models"
	s.standalone.bannerRepairTarget = standaloneRepairTarget{nodeID: core.LocalNodeID, model: "Qwen4-MLX", engine: localEng.Name}
	if _, _, ok := s.resolveMLXRepairTarget("", apiErr); ok {
		t.Fatal("expected no fallback repair target when originally failed engine is absent")
	}
}

func TestEnginePageShowsComponentRepairActionWhenMLXLMMainPackageAtLatest(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("engines")
	s.ctx = t.Context()
	mlxEng := core.EngineAsset{
		Name:    "mlx-lm · 0.32.2",
		Family:  "mlx-lm",
		Version: provisioning.MLXLMVersion,
		Path:    filepath.Join(t.TempDir(), "engines", "mlx-lm-0.32.2", "installation.json"),
	}
	s.registry = core.Registry{Engines: []core.EngineAsset{mlxEng}}
	s.engineUpdates = map[string]core.EngineUpdateInfo{
		mlxEng.Name: {
			Engine:            mlxEng.Name,
			Family:            "mlx-lm",
			InstalledVersion:  provisioning.MLXLMVersion,
			LatestVersion:     provisioning.MLXLMVersion,
			MissingComponents: []string{"mlx-vlm", "tiktoken"},
			Action:            core.EngineUpdateActionVenv,
			HasUpdate:         true,
		},
	}

	var updatedName string
	updates := makeUpdatesChan(s)
	s.engineUpdateRunFn = func(engineName string) (core.DownloadTask, *core.ApiError) {
		updatedName = engineName
		return core.DownloadTask{TaskId: "upd-1", Kind: "engine_update", State: "downloading", OutName: engineName}, nil
	}

	tt := renderThemed(s.view, 1280, 1200)
	requireTexts(t, tt, l10n.TR("models.engine.repair_needed"))
	click(t, tt, l10n.TRf("models.engine.action.repair_label", "name", mlxEng.Name, "components", "mlx-vlm, tiktoken"))
	drainWindowBusy(t, s, updates)
	tt.Frame()
	if updatedName != mlxEng.Name {
		t.Fatalf("expected clicking repair action on engines page to invoke UpdateEngine(%q), got %q", mlxEng.Name, updatedName)
	}
}

func TestStandaloneDrawerRefreshesStaleMemoryAndUsesActionableNotice(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	gib := float64(1 << 30)
	staleAvail := int64(20.1 * gib)
	freshAvail := int64(24.51 * gib)
	liveAvail := staleAvail

	t.Cleanup(core.SetTestInspectDevice(func(_ context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		return &platforms.DeviceCheckExecution{
			ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
				"hardware": map[string]any{
					"os":                     "darwin",
					"arch":                   "arm64",
					"cpu_model":              "Apple M5 Pro",
					"logical_cpus":           14,
					"apple_silicon":          true,
					"memory_total_bytes":     int64(64) << 30,
					"memory_available_bytes": staleAvail,
				},
			},
		}, nil
	}))
	t.Cleanup(core.SetTestHostAvailableMemoryBytes(func() (int64, bool) { return liveAvail, true }))

	ws := filepath.Join(t.TempDir(), "ws")
	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &ws})
	s := readyState("models")
	s.ctx, s.service = t.Context(), svc
	deadline := time.Now().Add(4 * time.Second)
	for len(svc.Device().Snapshot) == 0 || svc.Device().Refreshing {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for initial device snapshot")
		}
		time.Sleep(5 * time.Millisecond)
	}
	s.device = svc.Device()

	mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Version: provisioning.MLXLMVersion}
	modelBytes := int64(18.98 * gib)
	model := core.ModelAsset{
		Name:      "Qwen4-35B-A3B-Uncensored-MLX-AD-2bit",
		Format:    "directory",
		SizeBytes: &modelBytes,
		Available: true,
	}
	s.registry = core.Registry{Engines: []core.EngineAsset{mlxEng}, Models: []core.ModelAsset{model}}
	s.checks = core.EngineCheckOverview{Engines: map[string]core.EngineEligibility{
		mlxEng.Name: {State: core.EngineCheckEligible, Family: "mlx-lm", Version: provisioning.MLXLMVersion},
	}}

	s.openStandaloneDrawer(model, false)
	tt := renderThemed(s.view, 1280, 1200)
	requireTexts(t, tt, l10n.TR("services.params.memory.over_budget"))
	// Standalone MLX drawer has no Low Memory profile control and must not mislead the user to switch to it.
	requireNoTexts(t, tt, "省内存")
	if info := requireRole(t, tt, ui.RoleButton, l10n.TR("common.action.start_model")); !info.Disabled {
		t.Fatalf("expected start button disabled at 20.1 GiB available, got %+v", info)
	}

	// Once host memory recovers to 24.51 GiB, clicking the inline refresh action unlocks the start button.
	liveAvail = freshAvail
	click(t, tt, l10n.TR("services.params.memory.refresh"))
	tt.Frame()
	settleMotion(tt)
	requireNoTexts(t, tt, l10n.TR("services.params.memory.over_budget"))
	if info := requireRole(t, tt, ui.RoleButton, l10n.TR("common.action.start_model")); info.Disabled {
		t.Fatalf("expected start button enabled after refreshing memory to 24.51 GiB, got %+v", info)
	}

	// Re-opening the drawer with a stale UI snapshot also refreshes automatically.
	s.standalone.drawerOpen = false
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":21582210662}}`)
	s.openStandaloneDrawer(model, false)
	tt.Frame()
	settleMotion(tt)
	if info := requireRole(t, tt, ui.RoleButton, l10n.TR("common.action.start_model")); info.Disabled {
		t.Fatalf("expected start button enabled via automatic refresh on drawer open, got %+v", info)
	}
}
