package pages

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestModelDownloadConfirmRemoteCatalogAndCustomURL(t *testing.T) {
	s := remoteFormTestState("models", true)
	node := &s.nodes.snapshots[0]
	node.Record.Platform = "linux/amd64"
	node.Record.DisplayName = "Linux GPU"
	node.DeviceSnapshot.Snapshot = json.RawMessage(`{"hardware":{"platform":"Linux","architecture":"amd64","memory_total_bytes":68719476736,"gpu":{"devices":[{"vendor":"NVIDIA","name":"NVIDIA GeForce RTX 4090","compute_capability":"8.9","memory_total_bytes":25769803776}]}}}`)
	node.AssetsSnapshot.Parsed = &inferyard.AssetScan{}
	updates := makeUpdatesChan(s)

	var started []core.NodeDownloadStartRequest
	s.nodes.startDownloadFn = func(_ context.Context, nodeID string, req core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
		if nodeID != node.Record.NodeID {
			t.Errorf("unexpected nodeID=%q", nodeID)
		}
		started = append(started, req)
		return core.RemoteDownloadTask{TaskID: "rem-dl-" + req.Kind, Kind: req.Kind, Title: req.Title, State: "queued"}, nil
	}

	// 1. Remote catalog GGUF with missing engine -> confirm dialog -> calls StartNodeDownload twice (engine + model) in one action.
	qwen06, ok := core.CatalogEntryByID("model-qwen3-0.6b-q8")
	if !ok {
		t.Fatal("missing catalog entry model-qwen3-0.6b-q8")
	}
	s.requestModelDownload(remoteCatalogEntryDownloadIntent(*node, qwen06, core.DownloadSourceHuggingFace))
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadInstallEngine {
		t.Fatalf("expected remote install-engine confirm dialog, got %+v", s.pendingModelDownload)
	}
	tt := renderThemed(s.view, 1280, 1400)
	requireTexts(t, tt, l10n.TR("downloads.confirm.title.install_engine"), "Linux GPU", l10n.TR("downloads.confirm.action.install_and_download"))
	click(t, tt, l10n.TR("downloads.confirm.action.install_and_download"))
	drainWindowBusy(t, s, updates)
	if len(started) != 2 || started[0].Kind != "engine" || started[0].Family != "llama-cpp" || started[1].Kind != "model" {
		t.Fatalf("expected engine + model StartNodeDownload calls, got %+v", started)
	}

	// 2. Remote custom URL fold: confirm -> starts both engine and model and clears remoteCustomURL.
	started = nil
	s.modelsTab = modelsTabDownloadable
	s.nodes.remoteCustomURL = "https://huggingface.co/unsloth/Qwen3-4B-GGUF/resolve/main/Qwen3-4B-Q4_K_M.gguf"
	tt.Frame()
	click(t, tt, l10n.TRf("nodes.lib.custom_url_fold", "node", "Linux GPU"))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TRf("nodes.lib.custom_url_submit", "node", "Linux GPU"))
	tt.Frame()
	settleMotion(tt)
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadInstallEngine {
		t.Fatalf("expected confirm dialog from remote custom URL fold, got %+v", s.pendingModelDownload)
	}
	click(t, tt, l10n.TR("downloads.confirm.action.install_and_download"))
	drainWindowBusy(t, s, updates)
	if len(started) != 2 || started[0].Kind != "engine" || started[1].Kind != "model" || s.nodes.remoteCustomURL != "" {
		t.Fatalf("remote custom URL confirm failed: started=%+v draft=%q", started, s.nodes.remoteCustomURL)
	}
}

func TestModelDownloadConfirmRemoteMLXVLMRepairAndManualPolystrata(t *testing.T) {
	s := remoteFormTestState("models", true)
	node := &s.nodes.snapshots[0]
	node.Record.Platform = "darwin/arm64"
	node.Record.DisplayName = "Mac Studio"
	node.AssetsSnapshot.Parsed = &inferyard.AssetScan{
		Engines: []inferyard.ScannedEngine{{
			Path:        "/Users/mac/engines/mlx-lm-0.32.2/installation.json",
			Family:      "mlx-lm",
			Version:     "0.32.2",
			InstallMode: "managed_venv",
			Managed:     ptr(true),
			Deletable:   ptr(true),
			Packages:    map[string]string{"mlx-lm": "0.32.2"},
		}},
	}
	updates := makeUpdatesChan(s)

	var started []core.NodeDownloadStartRequest
	s.nodes.startDownloadFn = func(_ context.Context, _ string, req core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
		started = append(started, req)
		return core.RemoteDownloadTask{TaskID: "mac-dl-" + req.Kind, Kind: req.Kind, Title: req.Title, State: "queued"}, nil
	}

	// 1. Remote mlx-lm missing mlx-vlm -> opens repair confirm -> calls repair + model StartNodeDownload.
	qwen4MLX, ok := core.CatalogEntryByID("model-qwen4-35b-a3b-mlx-4bit")
	if !ok {
		t.Fatal("missing catalog entry model-qwen4-35b-a3b-mlx-4bit")
	}
	s.requestModelDownload(remoteCatalogEntryDownloadIntent(*node, qwen4MLX, core.DownloadSourceHuggingFace))
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadRepairMLXVLM {
		t.Fatalf("expected remote mlx-vlm repair confirm, got %+v", s.pendingModelDownload)
	}
	tt := renderThemed(s.view, 1280, 1200)
	requireTexts(t, tt, l10n.TR("downloads.confirm.title.repair_mlx_vlm"), "Mac Studio")
	click(t, tt, l10n.TR("downloads.confirm.action.repair_and_download"))
	drainWindowBusy(t, s, updates)
	if len(started) != 2 {
		t.Fatalf("expected 2 remote downloads (repair + model), got %+v", started)
	}
	if started[0].Kind != "engine" || !started[0].Upgrade || started[0].InstallMode != "managed_venv" ||
		started[0].ReplacePath != "/Users/mac/engines/mlx-lm-0.32.2/installation.json" ||
		!slices.Equal(started[0].WheelURLs, provisioning.MLXVLMRepairWheelURLs()) {
		t.Fatalf("unexpected remote mlx-vlm repair request: %+v", started[0])
	}
	if started[1].Kind != "model" || !strings.Contains(started[1].SourceURL, "Qwen4-35B-A3B-MLX-4bit") {
		t.Fatalf("unexpected remote model request: %+v", started[1])
	}

	// 2. Remote polystrata entry (EngineAcquireManagedSetup is not remotely auto-installable) -> Case D manual-only!
	started = nil
	polyGGUF := core.CatalogEntry{
		ID: "polystrata-lfm25-ud-q4-k-xl", Kind: core.CatalogModel, Format: "gguf",
		Title: "LFM2.5-24B (PolyStrata)", Family: "polystrata",
		PolystrataFamily: "lfm25", PolystrataModel: "UD-Q4_K_XL",
	}
	s.requestModelDownload(remoteCatalogEntryDownloadIntent(*node, polyGGUF, core.DownloadSourceHuggingFace))
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadManualEngine {
		t.Fatalf("expected remote polystrata to open manual-only confirm dialog, got %+v", s.pendingModelDownload)
	}
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("downloads.confirm.title.manual_engine"), l10n.TR("downloads.confirm.action.download_anyway"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.confirm.action.install_and_download"))

	// 3. Switching target machine safely clears pendingModelDownload.
	s.nodes.setActiveNodeFn = func(string) *core.ApiError { return nil }
	s.selectViewNode(core.LocalNodeID)
	if s.pendingModelDownload != nil {
		t.Fatal("switching target machine must clear pendingModelDownload")
	}
}

func TestModelDownloadConfirmRemoteStarterActionBar(t *testing.T) {
	s := remoteFormTestState("models", true)
	node := &s.nodes.snapshots[0]
	node.Record.Platform = "linux/amd64"
	node.Record.DisplayName = "Linux Box"
	node.AssetsSnapshot.Parsed = &inferyard.AssetScan{}
	updates := makeUpdatesChan(s)

	var started []core.NodeDownloadStartRequest
	s.nodes.startDownloadFn = func(_ context.Context, _ string, req core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
		started = append(started, req)
		return core.RemoteDownloadTask{TaskID: "st-" + req.Kind, Kind: req.Kind, Title: req.Title, State: "queued"}, nil
	}

	opt := starterOption{
		Engine: "llama-cpp", Backend: "cpu", ModelID: "model-qwen3-0.6b-q8",
		ModelTitle: "Qwen3-0.6B-Q8_0", ModelFormat: "gguf",
	}
	req := remoteStarterRequest(opt, core.DownloadSourceHuggingFace, "linux/amd64")
	s.requestModelDownload(remoteStarterModelDownloadIntent(*node, opt, req))
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadInstallEngine {
		t.Fatalf("remote starter without engine must open confirm dialog, got %+v", s.pendingModelDownload)
	}
	tt := renderThemed(s.view, 1280, 1200)
	click(t, tt, l10n.TR("downloads.confirm.action.install_and_download"))
	drainWindowBusy(t, s, updates)
	if len(started) != 2 || started[0].Kind != "engine" || started[1].Kind != "model" {
		t.Fatalf("remote starter confirm must queue engine + model, got %+v", started)
	}
}

func TestModelDownloadConfirmQwen4OldLlamaInFlightRepairAndPartialFailure(t *testing.T) {
	// 1. Old llama-cpp b8000 does NOT satisfy Qwen4 GGUF; b12973 DOES satisfy it.
	s := readyState("models")
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	s.registry.Engines = []core.EngineAsset{{Name: "llama-cpp · b8000", Family: "llama-cpp", Version: "b8000"}}
	s.checks = eligibleChecks(s.registry.Engines...)

	qwen4GGUF, ok := core.CatalogEntryByID("model-qwen4-35b-a3b-q4km")
	if !ok {
		t.Fatal("missing catalog entry model-qwen4-35b-a3b-q4km")
	}
	planOld := s.resolveModelDownloadPlan(localCatalogEntryDownloadIntent(qwen4GGUF, core.DownloadSourceHuggingFace, qwen4GGUF.URL))
	if planOld.Kind != modelDownloadInstallEngine || planOld.Release.ID != "llama-cpp-upstream-b12973" {
		t.Fatalf("old llama-cpp b8000 must prompt for b12973 on Qwen4 GGUF, got %+v", planOld)
	}

	s.registry.Engines = []core.EngineAsset{{Name: "llama-cpp · b12973", Family: "llama-cpp", Version: "b12973"}}
	s.checks = eligibleChecks(s.registry.Engines...)
	planNew := s.resolveModelDownloadPlan(localCatalogEntryDownloadIntent(qwen4GGUF, core.DownloadSourceHuggingFace, qwen4GGUF.URL))
	if planNew.Kind != modelDownloadProceedDirect {
		t.Fatalf("llama-cpp b12973 must satisfy Qwen4 GGUF directly, got %+v", planNew)
	}

	// 2. Active in-flight mlx-vlm repair suppresses duplicate confirm dialog for Qwen4 MLX.
	s.registry.Engines = []core.EngineAsset{{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", InstallMode: "managed_venv", Managed: true, Deletable: true}}
	s.checks = eligibleChecks(s.registry.Engines...)
	s.downloads = []core.DownloadTask{{
		TaskId: "upd-vlm-1", Kind: "engine_update", OutName: "mlx-lm · 0.32.2",
		DisplayName: "mlx-lm · mlx-vlm 0.8.4", State: "downloading",
	}}
	qwen4MLX, ok := core.CatalogEntryByID("model-qwen4-35b-a3b-mlx-4bit")
	if !ok {
		t.Fatal("missing catalog entry model-qwen4-35b-a3b-mlx-4bit")
	}
	planRepairing := s.resolveModelDownloadPlan(localCatalogEntryDownloadIntent(qwen4MLX, core.DownloadSourceHuggingFace, qwen4MLX.URL))
	if planRepairing.Kind != modelDownloadProceedDirect {
		t.Fatalf("in-flight mlx-vlm repair must skip duplicate confirm dialog, got %+v", planRepairing)
	}

	// 3. Partial error: engine install fails while model download still runs; error is surfaced cleanly.
	s.registry.Engines, s.downloads = nil, nil
	s.checks = core.EngineCheckOverview{Supported: true}
	updates := makeUpdatesChan(s)
	modelQueued := false
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		createEngineDownload: func(_, _ string) (core.DownloadTask, *core.ApiError) {
			return core.DownloadTask{}, &core.ApiError{Code: "engine_in_use", Message: "engine busy"}
		},
		createModelDownload: func(_ context.Context, _ core.CreateDownloadRequest, _ string) (core.DownloadTask, *core.ApiError) {
			modelQueued = true
			return core.DownloadTask{TaskId: "m-ok", Kind: "model", State: "downloading"}, nil
		},
	}
	intent := localCatalogEntryDownloadIntent(qwen4GGUF, core.DownloadSourceHuggingFace, qwen4GGUF.URL)
	plan := s.resolveModelDownloadPlan(intent)
	s.executeModelDownloadPlan(intent, plan, true)
	drainWindowBusy(t, s, updates)
	if !modelQueued || s.failure == nil || s.failure.Code != "engine_in_use" {
		t.Fatalf("expected model still queued and engine error surfaced: modelQueued=%v failure=%+v", modelQueued, s.failure)
	}

	// 4. Multi-engine banner shows count and overall percentage.
	s.selected, s.modelsTab = "models", modelsTabDownloadable
	s.downloads = []core.DownloadTask{
		{TaskId: "e-1", Kind: "engine", DisplayName: "llama.cpp", State: "downloading", DownloadedBytes: 30, TotalBytes: ptr(int64(100))},
		{TaskId: "e-2", Kind: "engine_update", DisplayName: "mlx-lm", State: "downloading", DownloadedBytes: 70, TotalBytes: ptr(int64(100))},
	}
	tt := renderThemed(s.view, 1280, 1200)
	want := l10n.TRf("downloads.banner.installing_engines_pct",
		"count", 2, "names", "llama.cpp"+l10n.TR("common.list_separator")+"mlx-lm", "percent", "50")
	requireTexts(t, tt, want)
}

