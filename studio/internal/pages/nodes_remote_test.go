package pages

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestRemoteLibraryReadsSnapshotsAcrossThreePages(t *testing.T) {
	s := remoteFormTestState("overview", true)
	node := &s.nodes.snapshots[0]
	node.DeviceSnapshot.Snapshot = json.RawMessage(`{"hardware":{"platform":"Linux","memory_total_bytes":68719476736,"gpu":{"devices":[{"vendor":"NVIDIA","name":"NVIDIA GeForce RTX 4090","compute_capability":"8.9","memory_total_bytes":25769803776}]}},"starter_recommendation":{"definition":"starter-recommendation.v1","status":"recommended","engine":"llama-cpp","model_id":"model-qwen3-4b-q4km","model_title":"Remote recommendation","model_format":"gguf"}}`)
	node.AssetsSnapshot.Snapshot = json.RawMessage(`{"definition":"asset-scan.v1","models":[{"path":"/srv/models/custom.gguf","name":"Remote installed model","format":"gguf","available":true}],"engines":[{"path":"/srv/engines/llama-server","family":"llama-cpp","version":"b8000","distribution":"b8000-cuda","install_mode":"binary","managed":true,"deletable":true,"modified_ns":0}],"roots":[{"path":"/srv/models","kind":"models","disk_usage_bytes":4000,"disk_free_bytes":999999999}],"model_requests_sent":0}`)
	node.Downloads = []core.RemoteDownloadTask{{TaskID: "remote-1", Title: "Remote transfer", State: "downloading", DownloadedBytes: 1000, TotalBytes: 2000}}
	drain := withWindowUpdates(s, 2)
	var requested core.NodeDownloadStartRequest
	var target string
	s.nodes.startDownloadFn = func(_ context.Context, id string, req core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
		target, requested = id, req
		return core.RemoteDownloadTask{TaskID: "new-transfer", State: "queued"}, nil
	}
	s.nodes.engineUpdates = map[string]core.EngineUpdatesStatus{
		node.Record.NodeID: {
			State: core.EngineUpdateCheckReady, UpdatableCount: 1,
			Updates: map[string]core.EngineUpdateInfo{
				"llama-cpp · b8000": {
					Engine: "llama-cpp · b8000", Family: "llama-cpp", InstalledVersion: "b8000",
					LatestVersion: "b9999", DownloadURL: "https://example.invalid/llama.tar.gz",
					Action: core.EngineUpdateActionDownload, HasUpdate: true,
				},
			},
		},
	}

	tt := testUI(s.view, 1280, 1800)
	tt.Frame()
	snap := s.modelCatalogSnapshotFor(node.Record.NodeID, node.DeviceSnapshot.Snapshot)
	if snap.Spotlight.Primary == nil {
		t.Fatal("expected remote spotlight primary pick")
	}
	primaryArtID := snap.Spotlight.Primary.ArtifactID
	requireTexts(t, tt, l10n.TR("models.catalog.spot.primary_badge"), "Remote transfer")
	click(t, tt, l10n.TRf("downloads.model_drawer.download_this_label", "id", primaryArtID))
	drain(t, 2)
	if target != node.Record.NodeID || requested.Kind != "model" || requested.SourceURL == "" {
		t.Fatalf("recommended download routed incorrectly: node=%q request=%+v", target, requested)
	}
	click(t, tt, l10n.TR("nav.models"))
	tt.Frame()
	if s.selected != "models" {
		t.Fatalf("selected=%q, want models", s.selected)
	}
	requireTexts(t, tt, l10n.TR("models.tab.recommended"), l10n.TR("models.catalog.spot.memory"), l10n.TR("models.catalog.unmeasured"))
	click(t, tt, l10n.TR("models.tab.installed"))
	tt.Frame()
	requireTexts(t, tt, "Remote installed model", "/srv/models")
	click(t, tt, l10n.TR("models.tab.downloadable"))
	tt.Frame()
	requireTexts(t, tt, l10n.TR("library.section.catalog_models"), l10n.TR("models.catalog.fit.optimal"))
	click(t, tt, l10n.TR("nav.engines"))
	tt.Frame()
	if s.selected != "engines" {
		t.Fatalf("selected=%q, want engines", s.selected)
	}
	requireTexts(t, tt, "/srv/engines/llama-server", "b8000", core.PlatformLabel("linux/amd64"))
	requireRole(t, tt, ui.RoleButton, l10n.TR("models.engine.action.check_updates"))
}

func TestRemoteBenchmarksWizardDetailContextSpeedAndOfflineReports(t *testing.T) {
	s := remoteFormTestState("benchmarks", true)
	s.nodes.snapshots[0].AssetsSnapshot.Snapshot = json.RawMessage(`{"definition":"asset-scan.v1","models":[{"path":"/srv/models/Qwen3-8B.gguf","name":"Qwen3-8B","format":"gguf","size_bytes":5368709120,"context_length":131072,"available":true},{"path":"/srv/models/Qwen3-8B-HF","name":"Qwen3-8B-HF","format":"directory","context_length":131072,"available":true}],"engines":[{"path":"/srv/engines/llama-cpp-b8500/llama-server","family":"llama-cpp","version":"b8500","install_mode":"binary","managed":true,"deletable":true,"modified_ns":2},{"path":"/srv/engines/vllm-env/installation.json","family":"vllm","version":"0.8.0","install_mode":"managed_venv","managed":true,"deletable":true,"modified_ns":1}],"roots":[{"path":"/srv/models","kind":"models","disk_usage_bytes":5368709120,"disk_free_bytes":999999999}],"model_requests_sent":0}`)
	drain := withWindowUpdates(s, 4)

	var gotCandNode string
	var gotCandReq core.RemoteCandidateBenchmarkRequest
	s.nodes.startCandidateBenchmarkFn = func(_ context.Context, nodeID string, req core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError) {
		gotCandNode, gotCandReq = nodeID, req
		task := core.RunTask{TaskId: "job-rem-1", Kind: "run", State: "running", Bundle: ptr(inferyard.DefaultBundleCore)}
		s.updateView(func() {
			s.nodes.snapshots[0].Jobs = []core.RemoteNodeJob{{
				Task:     task,
				Progress: &core.RunProgress{Done: 2, Total: ptr(int64(4))},
				Resources: []core.ResourceSample{{
					Source: core.ResourceSource{Metric: "service_rss", Unit: "bytes"},
					Seq:    1, ReadStartedNs: 10, ReadFinishedNs: 11, Value: ptr(4294967296.0),
				}},
			}}
		})
		return task, nil
	}
	var gotSpeedReq core.StartContextSpeedRequest
	s.nodes.startContextSpeedFn = func(_ context.Context, _ string, req core.StartContextSpeedRequest) (core.RunTask, *core.ApiError) {
		gotSpeedReq = req
		return core.RunTask{
			TaskId: "job-spd-1", Kind: "context_speed", State: "running",
			ContextSpeed: &core.ContextSpeedTask{
				DisplayModel: req.Model, DisplayEngine: req.Engine,
				Model: req.Model, Engine: req.Engine, Context: req.Context,
				Stage: "measuring", Completed: 3,
			},
		}, nil
	}

	tt := testUI(s.view, 1280, 1500)
	tt.Frame()
	click(t, tt, l10n.TR("benchmarks.action.new"))
	tt.Frame()
	if !s.benchFlowOpen || !tt.HasText(inferyard.DefaultBundleCore) || !tt.HasText(inferyard.DefaultBundlePelican) {
		t.Fatalf("unified remote benchmark wizard did not open: %v", tt.Texts())
	}
	click(t, tt, l10n.TR("dashboard.candidate.start"))
	drain(t, 3)
	tt.Frame()
	if gotCandNode != "node-a" || gotCandReq.ModelName != "Qwen3-8B" || len(gotCandReq.Bundles) != 1 || gotCandReq.Bundles[0] != inferyard.DefaultBundleCore || s.detailID != "job-rem-1" || !tt.HasText("job-rem-1") {
		t.Fatalf("remote candidate_run did not enter unified detailView with default zh-core only: node=%q req=%+v detailID=%q", gotCandNode, gotCandReq, s.detailID)
	}

	s.nodes.snapshots[0].Jobs = nil
	s.openRemoteNewBenchmark()
	s.speed.selected = true
	s.speed.typeTab, s.speed.typeTabSeen = 1, 1
	s.model, s.engine = "Qwen3-8B-HF", "vllm · 0.8.0"
	tt.Frame()
	requireTexts(t, tt, l10n.TR("speed.block.local_engine"))

	s.model, s.engine = "Qwen3-8B", "llama-cpp · b8500"
	tt.Frame()
	click(t, tt, l10n.TR("speed.action.start"))
	drain(t, 2)
	tt.Frame()
	if gotSpeedReq.Context != inferyard.ContextSpeed64K || s.speed.current == nil || s.speed.current.completed != 3 {
		t.Fatalf("remote Context Speed did not enter speedTaskView with completed=3: req=%+v cur=%+v", gotSpeedReq, s.speed.current)
	}

	s.selected = "reports"
	s.nodes.unifiedReports = []core.UnifiedReportSummary{{
		ReportSummary: core.ReportSummary{ReportId: "rep-off"},
		ReportRef:     "remote://node-a/rep-off",
		NodeID:        "node-a", NodeName: "Linux GPU",
		IsRemote: true, SourceOnline: false, CanResume: true, CanRerun: true,
	}}
	tt.Frame()
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("nodes.reports.resume"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("nodes.reports.rerun"))
}

func TestRemoteLibraryUpgradeRetryDeleteAndDedup(t *testing.T) {
	var pending pendingAssetDelete
	var dummy viewState
	dummy.openRemoteDeleteConfirm(&pending, "node-1", "model", "qwen-4b", "/srv/models/qwen-4b/qwen-4b.gguf", "/srv/models/qwen-4b", nil)
	if pending.path != "/srv/models/qwen-4b/qwen-4b.gguf" || pending.displayPath != "/srv/models/qwen-4b" {
		t.Fatalf("managed model confirm paths = (%q, %q)", pending.path, pending.displayPath)
	}
	dummy.openRemoteDeleteConfirm(&pending, "node-1", "model", "manual", "/srv/models/manual/a.gguf", "", nil)
	if pending.path != "/srv/models/manual/a.gguf" || pending.displayPath != "/srv/models/manual/a.gguf" {
		t.Fatalf("unreceipted model confirm paths = (%q, %q)", pending.path, pending.displayPath)
	}

	tasks := []core.RemoteDownloadTask{
		{TaskID: "t-cpu", Kind: "engine", Title: "llama-cpp b9000", SourceURL: "https://example.invalid/cpu.tar.gz", State: "failed", StartedAt: "2026-01-01T00:00:01Z"},
		{TaskID: "t-cuda-fail", Kind: "engine", Title: "llama-cpp b9000", SourceURL: "https://example.invalid/cuda.tar.gz", State: "failed", StartedAt: "2026-01-01T00:00:02Z"},
		{TaskID: "t-cuda-ok", Kind: "engine", Title: "llama-cpp b9000", SourceURL: "https://example.invalid/cuda.tar.gz", OutPath: "/srv/engines/llama-cuda", State: "done", StartedAt: "2026-01-01T00:00:05Z"},
	}
	if visible := visibleRemoteDownloads(tasks, nil); len(visible) != 1 || visible[0].TaskID != "t-cpu" {
		t.Fatalf("visibleRemoteDownloads = %+v, want only unresolved t-cpu", visible)
	}

	node := core.NodeSnapshot{
		Record: core.NodeRecord{NodeID: "node-v", DisplayName: "Linux", OS: "linux", Arch: "amd64"},
		Online: true,
		AssetsSnapshot: core.AssetsState{
			Parsed: &inferyard.AssetScan{
				Engines: []inferyard.ScannedEngine{
					{Family: "vllm", Path: "/srv/engines/vllm-a/installation.json", Version: "0.7.0", Managed: ptr(true), Deletable: ptr(true)},
					{Family: "vllm", Path: "/srv/engines/vllm-b/installation.json", Version: "0.7.0", Managed: ptr(true), Deletable: ptr(true)},
				},
			},
		},
		Downloads: []core.RemoteDownloadTask{{TaskID: "dl-vllm-a", Kind: "engine", Title: "vllm 0.8.0", State: "downloading"}},
	}
	s := &viewState{
		nodes: nodeViewState{
			activeID:            "node-v",
			snapshots:           []core.NodeSnapshot{node},
			engineUpdateTargets: map[string]map[string]string{"node-v": {"dl-vllm-a": "vllm-a"}},
			downloadRequests: map[string]map[string]core.NodeDownloadStartRequest{
				"node-v": {"dl-vllm-a": {Kind: "engine", Family: "vllm", InstallMode: "managed_venv", Upgrade: true, ReplacePath: "/srv/engines/vllm-a/installation.json"}},
			},
		},
	}
	upd := core.EngineUpdateInfo{Family: "vllm", LatestVersion: "0.8.0", Action: core.EngineUpdateActionVenv, HasUpdate: true}
	if !s.activeEngineUpdateTaskActive(core.EngineAsset{Name: "vllm-a", Family: "vllm"}, upd) || s.activeEngineUpdateTaskActive(core.EngineAsset{Name: "vllm-b", Family: "vllm"}, upd) {
		t.Fatal("vllm-a/vllm-b active update isolation failed")
	}
	if retryReq, ok := s.nodeDownloadRetryRequest(node, node.Downloads[0]); !ok || !retryReq.Upgrade || retryReq.ReplacePath != "/srv/engines/vllm-a/installation.json" || retryReq.Resume {
		t.Fatalf("unexpected managed_venv retry request: ok=%v req=%+v", ok, retryReq)
	}

	nodeLlama := core.NodeSnapshot{
		Record: core.NodeRecord{NodeID: "node-l", DisplayName: "Win", OS: "windows", Arch: "amd64"},
		AssetsSnapshot: core.AssetsState{
			Parsed: &inferyard.AssetScan{
				Engines: []inferyard.ScannedEngine{
					{Family: "llama-cpp", Distribution: "cpu", Version: "b8000", Path: `C:\engines\llama-cpu\llama-server.exe`, Managed: ptr(true), Deletable: ptr(true)},
					{Family: "llama-cpp", Distribution: "cuda", Version: "b8500", Path: `C:\engines\llama-cuda\llama-server.exe`, Managed: ptr(true), Deletable: ptr(true)},
				},
			},
		},
	}
	fam := core.EngineFamilyCatalog{ID: "llama-cpp", Name: "llama.cpp", ModelFormat: "gguf"}
	relNew, relOld, relSameCUDA := core.EngineRelease{ID: "b9000", Version: "b9000"}, core.EngineRelease{ID: "b8200", Version: "b8200"}, core.EngineRelease{ID: "b8500", Version: "b8500"}
	cudaBuild := core.EnginePlatformBuild{ID: "win-cuda", Platform: "windows/amd64", Variant: "CUDA 12", AcquireMode: "direct_download"}
	cpuBuild := core.EnginePlatformBuild{ID: "win-cpu", Platform: "windows/amd64", Variant: "CPU", AcquireMode: "direct_download"}
	if req, targetName, isUpgrade := remoteEngineRequestForTarget(nodeLlama, fam, relNew, cudaBuild, false, ""); !isUpgrade || !req.Upgrade || req.ReplacePath != `C:\engines\llama-cuda\llama-server.exe` || targetName == "" || req.OutName != "llama-cpp-b9000-cuda" {
		t.Fatalf("unexpected CUDA upgrade request: isUpgrade=%v target=%q req=%+v", isUpgrade, targetName, req)
	}
	if reqDown, _, upDown := remoteEngineRequestForTarget(nodeLlama, fam, relOld, cudaBuild, false, ""); upDown || reqDown.Upgrade || reqDown.ReplacePath != "" {
		t.Fatalf("downgrade should not trigger upgrade: up=%v req=%+v", upDown, reqDown)
	}
	if reqExp, _, upExp := remoteEngineRequestForTarget(nodeLlama, fam, relNew, cudaBuild, true, ""); upExp || reqExp.Upgrade || reqExp.ReplacePath != "" {
		t.Fatalf("explicit non-deletable target must not auto-replace sibling engine: up=%v req=%+v", upExp, reqExp)
	}
	if !remoteEngineExactBuildInstalled(nodeLlama, fam, relSameCUDA, cudaBuild) || remoteEngineExactBuildInstalled(nodeLlama, fam, relSameCUDA, cpuBuild) {
		t.Fatal("exact build detection failed for CUDA vs CPU b8500")
	}
}

func TestRemoteServicesUsesUnifiedParamsDrawerAndTunnelBar(t *testing.T) {
	s := remoteFormTestState("services", true)
	node := &s.nodes.snapshots[0]
	node.DeviceSnapshot.Snapshot = json.RawMessage(`{"hardware":{"memory_total_bytes":68719476736,"memory_available_bytes":51539607552,"gpu":{"devices":[{"memory_kind":"discrete","memory_total_bytes":25769803776,"memory_free_bytes":21474836480}]}}}`)
	node.AssetsSnapshot.Snapshot = json.RawMessage(`{"definition":"asset-scan.v1","models":[{"path":"/srv/models/Qwen3-8B.gguf","name":"Qwen3-8B","format":"gguf","size_bytes":5368709120,"context_length":32768,"available":true}],"engines":[{"path":"/srv/engines/llama-cpp-b8000/llama-server","family":"llama-cpp","version":"b8000","install_mode":"binary","managed":true,"deletable":true,"modified_ns":1}],"roots":[{"path":"/srv/models","kind":"models","disk_usage_bytes":5368709120,"disk_free_bytes":999999999}],"model_requests_sent":0}`)
	svc := runningStandaloneSvc("svc-remote-1", "Qwen3-8B", "llama-cpp · b8000", "llama-cpp", 16384, 18090)
	svc.Endpoint, svc.RuntimeMemoryGB = "http://127.0.0.1:18090", ptr(5.2)
	node.Services = []core.EngineState{svc}
	drain := withWindowUpdates(s, 4)
	var launchedNode string
	var launchedReq core.StandaloneStartRequest
	s.nodes.startTargetServiceFn = func(_ context.Context, nodeID string, req core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
		launchedNode, launchedReq = nodeID, req
		return core.EngineState{ServiceID: "svc-remote-2", State: "starting", ModelName: req.Model, EngineName: req.Engine}, nil
	}

	tt := testUI(s.view, 1280, 1400)
	tt.Frame()
	requireTexts(t, tt, "Qwen3-8B", "5.2 GiB · 实测", l10n.TR("nodes.tunnels.map_action"))
	requireNoTexts(t, tt, l10n.TR("services.section.discovered"))

	click(t, tt, l10n.TR("common.action.start_model"))
	tt.Frame()
	if !s.serviceParams.open || s.serviceParams.model != "Qwen3-8B" || s.serviceParams.engine != "llama-cpp · b8000" {
		t.Fatalf("unified params drawer did not populate remote assets: %+v", s.serviceParams)
	}
	s.serviceParams.lanAccess = true
	s.serviceParams.gpuLayersText = "24"
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("common.action.start_service"))
	drain(t, 1)
	if launchedNode != "node-a" || launchedReq.Model != "Qwen3-8B" || launchedReq.Engine != "llama-cpp · b8000" || !launchedReq.LANAccess || launchedReq.GPULayers == nil || *launchedReq.GPULayers != 24 {
		t.Fatalf("unexpected remote launch request: node=%q req=%+v", launchedNode, launchedReq)
	}
}
