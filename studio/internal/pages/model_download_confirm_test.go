package pages

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func drainWindowBusy(t *testing.T, s *viewState, updates <-chan func()) {
	t.Helper()
	deadline := time.After(4 * time.Second)
	for s.busy {
		select {
		case upd := <-updates:
			upd()
		case <-deadline:
			t.Fatal("timed out waiting for busy action to finish")
		}
	}
}

func makeUpdatesChan(s *viewState) chan func() {
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }
	return updates
}

func TestModelDownloadConfirmLocalMissingCancelModelOnlyAndBoth(t *testing.T) {
	svc, _, mu, calls := newLibraryDownloadService(t)
	const testSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	t.Cleanup(core.SetTestPrepareEngine(func(_ context.Context, opts provisioning.EnginePrepareOptions) (map[string]any, error) {
		mu.Lock()
		*calls = append(*calls, []string{"engine", "prepare", "--source", opts.Source, "--out", opts.OutDir})
		mu.Unlock()
		exe := filepath.Join(opts.OutDir, "llama-server")
		writeTestFile(t, exe, []byte("#!/bin/sh\n"))
		return map[string]any{"engine": exe, "bytes": int64(8), "sha256": testSHA}, nil
	}))

	s := readyState("models")
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	s.modelsTab = modelsTabDownloadable
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	s.ensureDownloadsUI().modelSource = core.DownloadSourceHuggingFace
	s.modelLibrary.catalogQuery = "Qwen3-0.6B"
	updates := makeUpdatesChan(s)

	qwen06, ok := core.CatalogEntryByID("model-qwen3-0.6b-q8")
	if !ok {
		t.Fatal("missing catalog entry model-qwen3-0.6b-q8")
	}
	tt := renderThemed(s.view, 1280, 2200)

	// 1. Missing engine opens confirm dialog; Cancel does nothing.
	click(t, tt, l10n.TRf("models.catalog.variants_aria", "model", "Qwen3-0.6B", "count", 2))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, "Q8_0 llama-cpp")
	tt.Frame()
	click(t, tt, l10n.TRf("downloads.model_drawer.download_this_label", "id", qwen06.ID))
	tt.Frame()
	settleMotion(tt)
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadInstallEngine {
		t.Fatalf("expected install-engine confirm dialog, got %+v", s.pendingModelDownload)
	}
	requireTexts(t, tt, l10n.TR("downloads.confirm.title.install_engine"), l10n.TR("downloads.confirm.action.model_only"), l10n.TR("downloads.confirm.action.install_and_download"))
	click(t, tt, l10n.TR("common.cancel"))
	tt.Frame()
	if s.pendingModelDownload != nil || len(svc.Downloads()) != 0 {
		t.Fatalf("cancel must clear pending state and queue no downloads: pending=%+v dls=%d", s.pendingModelDownload, len(svc.Downloads()))
	}

	// 2. Download Model Only starts only model download.
	click(t, tt, l10n.TRf("models.catalog.variants_aria", "model", "Qwen3-0.6B", "count", 2))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, "Q8_0 llama-cpp")
	tt.Frame()
	click(t, tt, l10n.TRf("downloads.model_drawer.download_this_label", "id", qwen06.ID))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("downloads.confirm.action.model_only"))
	drainWindowBusy(t, s, updates)
	waitRecordedCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[0] == "model" && a[1] == "acquire" }, "model-only acquire")
	waitCoreDownloadDone(t, svc, "model")
	mu.Lock()
	for _, c := range *calls {
		if len(c) >= 1 && c[0] == "engine" {
			mu.Unlock()
			t.Fatalf("model-only action must not start engine install, got calls=%v", *calls)
		}
	}
	*calls = nil
	mu.Unlock()

	// 3. Custom URL Fold: Install Engine & Download starts BOTH engine and model concurrently in one work cycle.
	customURL := "https://huggingface.co/unsloth/Qwen3-4B-GGUF/resolve/main/Qwen3-4B-Q4_K_M.gguf"
	s.ensureDownloadsUI().customModelURL = customURL
	tt.Frame()
	click(t, tt, l10n.TR("downloads.models.custom_url_fold"))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("downloads.models.download_custom_label"))
	tt.Frame()
	settleMotion(tt)
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadInstallEngine {
		t.Fatalf("custom GGUF URL without engine must open install-engine confirm, got %+v", s.pendingModelDownload)
	}
	click(t, tt, l10n.TR("downloads.confirm.action.install_and_download"))
	drainWindowBusy(t, s, updates)
	waitRecordedCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[0] == "engine" && a[1] == "prepare" }, "concurrent engine prepare")
	waitRecordedCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[0] == "model" && a[1] == "acquire" }, "concurrent model acquire")
	waitCoreDownloadDone(t, svc, "engine")
	waitCoreDownloadDone(t, svc, "model")
}

func TestModelDownloadConfirmSatisfiedPendingInFlightAndPolystrata(t *testing.T) {
	s := readyState("models")
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	updates := makeUpdatesChan(s)
	var modelCalls, polyCalls int
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		createModelDownload: func(_ context.Context, _ core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
			modelCalls++
			return core.DownloadTask{TaskId: "m-1", Kind: "model", State: "downloading"}, nil
		},
		createPolystrataModel: func(_ core.PolystrataModelRequest) (core.DownloadTask, *core.ApiError) {
			polyCalls++
			return core.DownloadTask{TaskId: "ps-1", Kind: "polystrata_model", State: "downloading"}, nil
		},
	}

	ggufIntent := localCustomModelDownloadIntent("https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/main/Qwen3-0.6B-Q8_0.gguf", "", nil)

	// 1. Ready compatible engine -> proceeds directly without dialog.
	s.registry.Engines = []core.EngineAsset{{Name: "llama-cpp · b12973", Family: "llama-cpp", Version: "b12973"}}
	s.checks = eligibleChecks(s.registry.Engines...)
	s.requestModelDownload(ggufIntent)
	if s.pendingModelDownload != nil {
		t.Fatalf("ready engine must skip dialog, got %+v", s.pendingModelDownload)
	}
	drainWindowBusy(t, s, updates)
	if modelCalls != 1 {
		t.Fatalf("expected immediate model download, modelCalls=%d", modelCalls)
	}

	// 2. Pending (unverified) compatible engine -> skips dialog.
	s.checks = core.EngineCheckOverview{Supported: true, Engines: map[string]core.EngineEligibility{
		"llama-cpp · b12973": {State: core.EngineCheckChecking, Family: "llama-cpp"},
	}}
	s.requestModelDownload(ggufIntent)
	if s.pendingModelDownload != nil {
		t.Fatalf("pending engine must skip dialog, got %+v", s.pendingModelDownload)
	}
	drainWindowBusy(t, s, updates)
	if modelCalls != 2 {
		t.Fatalf("expected pending engine to proceed immediately, modelCalls=%d", modelCalls)
	}

	// 3. In-flight compatible engine download -> skips duplicate dialog.
	s.registry.Engines = nil
	s.checks = core.EngineCheckOverview{Supported: true}
	s.downloads = []core.DownloadTask{{
		TaskId: "dl-eng-1", Kind: "engine", DisplayName: "llama.cpp · b12973",
		SourceUrl: "https://github.com/ggml-org/llama.cpp/releases/download/b12973/llama-b12973-bin-macos-arm64.tar.gz",
		State:     "downloading",
	}}
	s.requestModelDownload(ggufIntent)
	if s.pendingModelDownload != nil {
		t.Fatalf("in-flight compatible engine must skip dialog, got %+v", s.pendingModelDownload)
	}
	drainWindowBusy(t, s, updates)
	if modelCalls != 3 {
		t.Fatalf("expected in-flight engine to proceed immediately, modelCalls=%d", modelCalls)
	}

	// 4. Local strata_pack without PolyStrata -> opens 2-button confirm (no "Download Model Only" button!).
	s.downloads = nil
	strataEntry, ok := core.CatalogEntryByID("polystrata-qwen38-q2-0")
	if !ok {
		t.Fatal("missing catalog entry polystrata-qwen38-q2-0")
	}
	s.requestModelDownload(localCatalogEntryDownloadIntent(strataEntry, core.DownloadSourceHuggingFace, ""))
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadInstallEngine || s.pendingModelDownload.plan.AllowModelOnly {
		t.Fatalf("expected local strata_pack confirm with AllowModelOnly=false, got %+v", s.pendingModelDownload)
	}
	tt := renderThemed(s.view, 1280, 1200)
	requireTexts(t, tt, l10n.TR("downloads.confirm.title.install_engine"), l10n.TR("downloads.confirm.action.install_and_download"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.confirm.action.model_only"))
	click(t, tt, l10n.TR("downloads.confirm.action.install_and_download"))
	drainWindowBusy(t, s, updates)
	if polyCalls != 1 {
		t.Fatalf("expected CreatePolystrataModelAcquire called once, got %d", polyCalls)
	}
}

func setupLocalMLXLMVenv(t *testing.T, root, vlmVer string) (instPath, pyPath string) {
	t.Helper()
	venvDir := filepath.Join(root, "venv")
	pyPath = filepath.Join(venvDir, "bin", "python")
	writeTestFile(t, pyPath, []byte("#!/bin/sh\n"))
	siteDir := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
	writeTestFile(t, filepath.Join(siteDir, "mlx_lm-0.32.2.dist-info", "METADATA"), []byte("Name: mlx-lm\nVersion: 0.32.2\n"))
	if vlmVer != "" {
		writeTestFile(t, filepath.Join(siteDir, "mlx_vlm-"+vlmVer+".dist-info", "METADATA"), []byte("Name: mlx-vlm\nVersion: "+vlmVer+"\n"))
	}
	instPath = filepath.Join(root, "installation.json")
	writeTestFile(t, instPath, []byte(`{"schema_version":3,"definition":"local-engine-installation.v1","family":"mlx-lm","executable":"`+filepath.ToSlash(pyPath)+`","working_directory":"`+filepath.ToSlash(root)+`"}`))
	return instPath, pyPath
}

func TestModelDownloadConfirmLocalMLXVLMRepairAndSatisfied(t *testing.T) {
	dir := t.TempDir()
	mlxInst, _ := setupLocalMLXLMVenv(t, filepath.Join(dir, "engines", "mlx-lm-0.32.2"), "")
	rawSettings, _ := json.Marshal(core.UserSettings{WorkspaceRoot: &dir})
	writeTestFile(t, filepath.Join(dir, "settings.json"), rawSettings)

	var mu sync.Mutex
	var repairArgs []string
	var modelSources []string
	repairDone := make(chan struct{})
	const testSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	t.Cleanup(core.SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		mu.Lock()
		modelSources = append(modelSources, opts.Source)
		mu.Unlock()
		return map[string]any{"path": opts.OutDir, "bytes": int64(8), "sha256": testSHA}, nil
	}))
	svc, err := core.New(t.Context(), core.Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
		EngineUpdate: core.EngineUpdateOptions{
			Platform: "darwin/arm64",
			ExecUpgrade: func(_ context.Context, _ string, args ...string) (core.CommandOutput, error) {
				mu.Lock()
				repairArgs = append([]string(nil), args...)
				mu.Unlock()
				close(repairDone)
				return core.CommandOutput{ExitCode: 0}, nil
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })

	reg := svc.Registry()
	if len(reg.Engines) != 1 || reg.Engines[0].Family != "mlx-lm" {
		t.Fatalf("expected 1 local mlx-lm engine from venv fixture, got %+v", reg.Engines)
	}
	mlxEng := reg.Engines[0]
	if !core.EngineNeedsMLXVLMRepair(mlxEng) {
		t.Fatalf("expected mlx-lm without mlx-vlm to need repair: %+v", mlxEng)
	}

	s := readyState("models")
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	s.registry = reg
	s.checks = eligibleChecks(mlxEng)
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	updates := makeUpdatesChan(s)

	qwen4MLX, ok := core.CatalogEntryByID("model-qwen4-35b-a3b-mlx-4bit")
	if !ok {
		t.Fatal("missing catalog entry model-qwen4-35b-a3b-mlx-4bit")
	}

	// 1. Existing mlx-lm missing mlx-vlm -> opens mlx-vlm repair confirm dialog.
	s.requestModelDownload(localCatalogEntryDownloadIntent(qwen4MLX, core.DownloadSourceHuggingFace, qwen4MLX.URL))
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadRepairMLXVLM || s.pendingModelDownload.plan.RepairEngine.Name != mlxEng.Name {
		t.Fatalf("expected mlx-vlm repair confirm dialog, got %+v", s.pendingModelDownload)
	}
	tt := renderThemed(s.view, 1280, 1200)
	requireTexts(t, tt, l10n.TR("downloads.confirm.title.repair_mlx_vlm"), engines.MinMLXVLMVersion, l10n.TR("downloads.confirm.action.repair_and_download"))

	// 2. Confirming triggers BOTH real RepairMLXVLM and model download concurrently.
	click(t, tt, l10n.TR("downloads.confirm.action.repair_and_download"))
	drainWindowBusy(t, s, updates)
	select {
	case <-repairDone:
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for RepairMLXVLM ExecUpgrade")
	}
	waitCoreDownloadDone(t, svc, "model")
	mu.Lock()
	gotRepairArgs := slices.Clone(repairArgs)
	gotModels := slices.Clone(modelSources)
	mu.Unlock()
	if !slices.Contains(gotRepairArgs, provisioning.MLXVLMWheelURL) || !slices.Contains(gotRepairArgs, "tiktoken") {
		t.Fatalf("expected mlx-vlm wheel URL and tiktoken in repair args, got %v", gotRepairArgs)
	}
	if len(gotModels) != 1 || !strings.Contains(gotModels[0], "Qwen4-35B-A3B-MLX-4bit") {
		t.Fatalf("expected Qwen4 MLX model download alongside repair, got %v", gotModels)
	}

	// 3. When mlx-lm already has mlx-vlm 0.8.4 -> NO dialog (direct download).
	_ = mlxInst
	s.registry.Engines[0].MLXVLMVersion = "0.8.4"
	plan := s.resolveModelDownloadPlan(localCatalogEntryDownloadIntent(qwen4MLX, core.DownloadSourceHuggingFace, qwen4MLX.URL))
	if plan.Kind != modelDownloadProceedDirect {
		t.Fatalf("expected direct download when mlx-vlm 0.8.4 is installed, got %+v", plan)
	}

	// 4. Non-repairable local mlx-lm (e.g. Homebrew path) falls back to managed mlx-lm install (Case B), not RepairMLXVLM.
	s.registry.Engines = []core.EngineAsset{{
		Name: "mlx-lm-brew", Family: "mlx-lm", Path: "/opt/homebrew/bin/mlx_lm.server", InstallMode: "binary",
	}}
	s.checks = eligibleChecks(s.registry.Engines...)
	s.downloads = nil
	planBrew := s.resolveModelDownloadPlan(localCatalogEntryDownloadIntent(qwen4MLX, core.DownloadSourceHuggingFace, qwen4MLX.URL))
	if planBrew.Kind != modelDownloadInstallEngine || planBrew.Family.ID != "mlx-lm" {
		t.Fatalf("expected non-repairable brew mlx-lm to fall back to managed mlx-lm install, got %+v", planBrew)
	}
}

func TestModelDownloadConfirmManualOnlyPlatforms(t *testing.T) {
	s := readyState("models")
	s.ensureDownloadsUI().hostPlatform = "windows/amd64"
	updates := makeUpdatesChan(s)
	var modelCalls, engCalls int
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		createModelDownload: func(_ context.Context, _ core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
			modelCalls++
			return core.DownloadTask{TaskId: "m-win", Kind: "model", State: "downloading"}, nil
		},
		createEngineDownload: func(_, _ string) (core.DownloadTask, *core.ApiError) {
			engCalls++
			return core.DownloadTask{TaskId: "e-win", Kind: "engine", State: "downloading"}, nil
		},
	}

	// 1. Windows Qwen4 GGUF (upstream b12973 is ManualArchive/ExternalPage on Windows) -> Case D.
	qwen4GGUF, ok := core.CatalogEntryByID("model-qwen4-35b-a3b-q4km")
	if !ok {
		t.Fatal("missing catalog entry model-qwen4-35b-a3b-q4km")
	}
	s.requestModelDownload(localCatalogEntryDownloadIntent(qwen4GGUF, core.DownloadSourceHuggingFace, qwen4GGUF.URL))
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadManualEngine {
		t.Fatalf("Windows Qwen4 GGUF must open manual-only confirm dialog, got %+v", s.pendingModelDownload)
	}
	tt := renderThemed(s.view, 1280, 1200)
	requireTexts(t, tt, l10n.TR("downloads.confirm.title.manual_engine"), l10n.TR("downloads.confirm.action.download_anyway"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.confirm.action.install_and_download"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.confirm.action.model_only"))
	click(t, tt, l10n.TR("downloads.confirm.action.download_anyway"))
	drainWindowBusy(t, s, updates)
	if modelCalls != 1 || engCalls != 0 {
		t.Fatalf("manual-only confirm must download model only: modelCalls=%d engCalls=%d", modelCalls, engCalls)
	}

	// 2. Windows custom directory model -> Case D (no directory engine auto-installable on Windows).
	dirIntent := localCustomModelDownloadIntent("https://huggingface.co/mlx-community/Qwen4-35B-A3B-4bit/tree/main", "", nil)
	plan := s.resolveModelDownloadPlan(dirIntent)
	if plan.Kind != modelDownloadManualEngine {
		t.Fatalf("Windows custom directory model must resolve to manual-only, got %+v", plan)
	}
}

func TestStarterManagedVenvQueuesBothWithoutBusyDrop(t *testing.T) {
	s := readyState("overview")
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	s.ensureDownloadsUI().modelSource = core.DownloadSourceHuggingFace
	updates := makeUpdatesChan(s)

	var managedReqs []core.ManagedEngineInstallRequest
	var repairNames []string
	var modelURLs []string
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		createManagedEngine: func(_ context.Context, req core.ManagedEngineInstallRequest) (core.DownloadTask, *core.ApiError) {
			managedReqs = append(managedReqs, req)
			return core.DownloadTask{TaskId: "eng-venv", Kind: "engine", State: "downloading"}, nil
		},
		repairMLXVLM: func(name string) (core.DownloadTask, *core.ApiError) {
			repairNames = append(repairNames, name)
			return core.DownloadTask{TaskId: "eng-vlm", Kind: "engine_update", State: "downloading"}, nil
		},
		createModelDownload: func(_ context.Context, req core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
			modelURLs = append(modelURLs, req.SourceUrl)
			return core.DownloadTask{TaskId: "mod-1", Kind: "model", State: "downloading"}, nil
		},
	}

	// 1. Missing mlx-lm + missing model: BOTH must be queued in one workDownload closure (no s.busy drop!).
	opt := starterOption{
		Engine: "mlx-lm", Backend: "metal", ModelID: "model-qwen4-35b-a3b-mlx-4bit",
		ModelTitle: "Qwen4-35B-A3B-MLX-4bit", ModelFormat: "directory",
	}
	s.startStarterManagedVenvOption(opt, false)
	drainWindowBusy(t, s, updates)
	if len(managedReqs) != 1 || managedReqs[0].Family != "mlx-lm" || len(modelURLs) != 1 {
		t.Fatalf("expected BOTH mlx-lm managed install and model download queued: managed=%+v models=%v", managedReqs, modelURLs)
	}

	// 2. Existing repairable mlx-lm missing mlx-vlm for Qwen4 starter: BOTH RepairMLXVLM and model download queued!
	s.registry.Engines = []core.EngineAsset{{
		Name: "mlx-lm · 0.32.2", Family: "mlx-lm", InstallMode: "managed_venv", Managed: true, Deletable: true,
	}}
	s.checks = eligibleChecks(s.registry.Engines...)
	s.startStarterManagedVenvOption(opt, false)
	drainWindowBusy(t, s, updates)
	if len(repairNames) != 1 || repairNames[0] != "mlx-lm · 0.32.2" || len(modelURLs) != 2 {
		t.Fatalf("expected BOTH mlx-vlm repair and model download queued: repairs=%v models=%v", repairNames, modelURLs)
	}
}

func TestModelsPageActiveEngineInstallBannerAndNavigation(t *testing.T) {
	// 1. Local Models page shows active engine install banner with percent and navigates to Engines.
	s := readyState("models")
	s.modelsTab = modelsTabDownloadable
	s.downloads = []core.DownloadTask{{
		TaskId: "dl-eng-banner", Kind: "engine", DisplayName: "llama.cpp · b12973",
		State: "downloading", DownloadedBytes: 50, TotalBytes: ptr(int64(100)),
	}}
	tt := renderThemed(s.view, 1280, 1200)
	wantBanner := l10n.TRf("downloads.banner.installing_engine_pct", "names", "llama.cpp · b12973", "percent", "50")
	requireTexts(t, tt, wantBanner, l10n.TR("downloads.banner.view_engines"))
	click(t, tt, l10n.TR("downloads.banner.view_engines"))
	tt.Frame()
	if s.selected != "engines" {
		t.Fatalf("clicking banner action must navigate to engines, got %q", s.selected)
	}

	// 2. Banner disappears when only model downloads are active.
	s.selected = "models"
	s.downloads = []core.DownloadTask{{
		TaskId: "dl-mod-only", Kind: "model", DisplayName: "Qwen3-0.6B",
		State: "downloading", DownloadedBytes: 25, TotalBytes: ptr(int64(100)),
	}}
	tt.Frame()
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.banner.view_engines"))

	// 3. Remote Models page shows active remote engine install banner and jumps to Engines.
	rs := remoteFormTestState("models", true)
	rs.nodes.snapshots[0].Downloads = []core.RemoteDownloadTask{{
		TaskID: "rem-eng-1", Kind: "engine", Title: "mlx-lm · mlx-vlm 0.8.4", State: "downloading",
	}}
	rtt := renderThemed(rs.view, 1280, 1200)
	requireTexts(t, rtt, l10n.TRf("downloads.banner.installing_engine", "names", "mlx-lm · mlx-vlm 0.8.4"), l10n.TR("downloads.banner.view_engines"))
	click(t, rtt, l10n.TR("downloads.banner.view_engines"))
	rtt.Frame()
	if rs.selected != "engines" {
		t.Fatalf("remote banner action must navigate to engines, got %q", rs.selected)
	}
}
