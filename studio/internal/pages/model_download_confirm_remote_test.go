package pages

import (
	"context"
	"encoding/json"
	"path/filepath"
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
	s.notify()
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
		!slices.Equal(started[0].WheelURLs, provisioning.MLXVLMRepairWheelURLs()) ||
		!slices.Equal(started[0].Packages, provisioning.MLXVLMRepairPackages()) {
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

func TestModelDownloadConfirmRemoteNormalInstallDoesNotReplaceOlderEngine(t *testing.T) {
	s := remoteFormTestState("models", true)
	node := &s.nodes.snapshots[0]
	node.Record.Platform = "darwin/arm64"
	node.Record.DisplayName = "Mac Studio"
	node.AssetsSnapshot.Parsed = &inferyard.AssetScan{
		Engines: []inferyard.ScannedEngine{{
			Path:        "/Users/mac/.inferyard/node/workspace/engines/llama-cpp-b8000/llama-server",
			Family:      "llama-cpp",
			Version:     "b8000",
			InstallMode: "binary",
			Managed:     ptr(true),
			Deletable:   ptr(true),
		}},
	}
	updates := makeUpdatesChan(s)

	var started []core.NodeDownloadStartRequest
	s.nodes.startDownloadFn = func(_ context.Context, _ string, req core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
		started = append(started, req)
		return core.RemoteDownloadTask{TaskID: "mac-dl-" + req.Kind, Kind: req.Kind, Title: req.Title, State: "queued"}, nil
	}

	s.modelsTab = modelsTabDownloadable
	s.nodes.remoteCustomURL = "https://huggingface.co/unsloth/Qwen4-35B-A3B-GGUF/resolve/main/Qwen4-35B-A3B-Q4_K_M.gguf"
	tt := renderThemed(s.view, 1280, 1400)
	click(t, tt, l10n.TRf("nodes.lib.custom_url_fold", "node", "Mac Studio"))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TRf("nodes.lib.custom_url_submit", "node", "Mac Studio"))
	tt.Frame()
	settleMotion(tt)
	if s.pendingModelDownload == nil || s.pendingModelDownload.plan.Kind != modelDownloadInstallEngine {
		t.Fatalf("expected install-engine confirm for remote Qwen4 GGUF, got %+v", s.pendingModelDownload)
	}
	click(t, tt, l10n.TR("downloads.confirm.action.install_and_download"))
	drainWindowBusy(t, s, updates)
	if len(started) != 2 || started[0].Kind != "engine" || started[0].Family != "llama-cpp" || started[1].Kind != "model" {
		t.Fatalf("expected llama-cpp engine + model downloads, got %+v", started)
	}
	if started[0].Upgrade || started[0].ReplacePath != "" {
		t.Fatalf("normal remote engine install must not set Upgrade or ReplacePath: %+v", started[0])
	}
	if len(s.nodes.engineUpdateTargets[node.Record.NodeID]) != 0 {
		t.Fatalf("normal remote engine install must not record engineUpdateTargets: %+v", s.nodes.engineUpdateTargets)
	}
}

func TestModelDownloadConfirmRemoteMLXVLMNeverReadsLocalHostFS(t *testing.T) {
	localInst, _ := setupLocalMLXLMVenv(t, filepath.Join(t.TempDir(), "mlx-lm-managed"), "0.8.4")
	s := remoteFormTestState("models", true)
	node := &s.nodes.snapshots[0]
	node.Record.Platform = "darwin/arm64"
	node.Record.DisplayName = "Remote Mac"
	node.AssetsSnapshot.Parsed = &inferyard.AssetScan{
		Engines: []inferyard.ScannedEngine{{
			Path:        localInst,
			Family:      "mlx-lm",
			Version:     "0.32.2",
			InstallMode: "managed_venv",
			Managed:     ptr(true),
			Deletable:   ptr(true),
			Packages:    map[string]string{"mlx-lm": "0.32.2"},
		}},
	}
	if proj := core.ProjectNodeRegistry(*node); len(proj.Engines) != 1 || core.EngineMLXVLMVersion(proj.Engines[0]) != "" {
		t.Fatalf("remote mlx-lm engine must not inherit local host mlx-vlm: %+v", proj.Engines)
	}

	qwen4MLX, ok := core.CatalogEntryByID("model-qwen4-35b-a3b-mlx-4bit")
	if !ok {
		t.Fatal("missing catalog entry model-qwen4-35b-a3b-mlx-4bit")
	}
	plan := s.resolveModelDownloadPlan(remoteCatalogEntryDownloadIntent(*node, qwen4MLX, core.DownloadSourceHuggingFace))
	if plan.Kind != modelDownloadRepairMLXVLM || plan.RepairEngine.Path != localInst {
		t.Fatalf("remote mlx-lm missing mlx-vlm must still require repair despite matching local path, got %+v", plan)
	}
}
