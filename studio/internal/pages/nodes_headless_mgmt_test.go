package pages

import (
	"context"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func TestNodesHeadlessSwitcherPopoverManagementAndRemoteLibrary(t *testing.T) {
	s := seedHeadlessNodesState("overview", true)
	s.nodes.snapshots[1].Downloads = []core.RemoteDownloadTask{{
		TaskID: "remote-dl-seed", Title: "Qwen3-14B-Q4_K_M.gguf", Kind: "model", Format: "gguf",
		Source: core.DownloadSourceModelScope, State: "downloading",
		DownloadedBytes: 3428843520, TotalBytes: 9019431321, BytesPerSecond: 68.4 * 1048576,
	}}
	s.nodes.tunnels = []remote.TunnelInfo{{
		TunnelID: "tunnel-win", NodeID: testWinNodeID, NodeName: "Win-RTX4090",
		ServiceID: "qwen-win", ModelName: "Qwen3-32B-Q4_K_M", LocalPort: 18001, LocalURL: "http://127.0.0.1:18001/v1", RemotePort: 48857,
	}}
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }
	s.nodes.scheduleNodeProbeFn = func(fn func()) { fn() }
	s.nodes.addModelRootFn = func(_ context.Context, nodeID, dir string) (core.NodeModelRoots, *core.ApiError) {
		return core.NodeModelRoots{PrimaryRoot: `D:\InferYard\workspace\models`, ExtraRoots: []string{dir}}, nil
	}
	s.nodes.probeNodeFn = func(_ context.Context, nodeID string) (core.NodeProbeResult, *core.ApiError) {
		s.updateViewIfActive(func() {
			for i := range s.nodes.snapshots {
				if s.nodes.snapshots[i].Record.NodeID == nodeID {
					s.nodes.snapshots[i].Online = true
				}
			}
		})
		return core.NodeProbeResult{NodeID: nodeID, Online: true}, nil
	}
	s.nodes.removeNodeFn = func(nodeID string, _ core.NodeRemoveOptions) *core.ApiError {
		s.updateViewIfActive(func() {
			s.nodes.snapshots = slices.DeleteFunc(s.nodes.snapshots, func(n core.NodeSnapshot) bool { return n.Record.NodeID == nodeID })
			s.nodes.tunnels = slices.DeleteFunc(s.nodes.tunnels, func(t remote.TunnelInfo) bool { return t.NodeID == nodeID })
		})
		return nil
	}

	tt := renderThemed(s.view, 1280, 1500)
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("reports.detail.profile.machine"))
	requireTexts(t, tt, l10n.TR("models.catalog.spot.primary_badge"), "Qwen3-14B-Q4_K_M.gguf")

	// Remote Models page: highlight one model that fits the remaining budget.
	click(t, tt, l10n.TR("nav.models"))
	tt.Frame()
	requireTexts(t, tt, l10n.TR("models.catalog.spot.primary_badge"))
	requireNoTexts(t, tt, l10n.TR("services.params.memory.over_budget"))
	click(t, tt, l10n.TR("models.tab.installed"))
	tt.Frame()
	click(t, tt, l10n.TR("nodes.lib.add_model_dir"))
	tt.Frame()
	s.nodes.addDirDraft = `E:\LLM-Models`
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("nodes.lib.add_dir_confirm"))
	drainNodeUpdates(t, updates, "remote model dir added", func() bool {
		win, _ := s.findNode(testWinNodeID)
		return !s.busy && len(win.Record.ExtraModelsRoots) == 1
	})
	tt.Frame()
	requireTexts(t, tt, `E:\LLM-Models`)

	// Switcher popover: 4 machines, no local delete button, config/rename H100.
	click(t, tt, l10n.TR("nodes.switcher.list_aria"))
	tt.Frame()
	if !s.nodes.switcherOpen || !tt.HasText(l10n.TRf("nodes.popover.summary", "online", 3, "total", 4)) {
		t.Fatal("expected switcher popover open with 3/4 online machines")
	}
	requireRole(t, tt, ui.RoleButton, l10n.TR("nodes.switcher.add"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("nodes.action.remove")+" · Mac M3 Max")

	click(t, tt, l10n.TR("nodes.action.config")+" · Lab-H100")
	tt.Frame()
	requireTexts(t, tt, "2× NVIDIA H100 PCIe", "inferyardd node connect")
	s.nodes.configNameDraft = "Cluster-H100"
	s.notify()
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("nodes.config.rename_save"))
	drainNodeUpdates(t, updates, "h100 renamed", func() bool {
		n, _ := s.findNode(testCloudNodeID)
		return !s.busy && n.Record.DisplayName == "Cluster-H100"
	})
	tt.Frame()
	requireTexts(t, tt, l10n.TRf("nodes.config.title", "node", "Cluster-H100"))
	s.nodes.configOpen = false
	s.notify()
	tt.Frame()

	// Probe Cluster-H100 online -> 4/4 online; remove active Win-RTX4090 -> fallback to local.
	click(t, tt, l10n.TR("nodes.switcher.list_aria"))
	tt.Frame()
	click(t, tt, l10n.TR("nodes.action.check")+" · Cluster-H100")
	drainNodeUpdates(t, updates, "h100 probed online", func() bool {
		n, _ := s.findNode(testCloudNodeID)
		return !s.nodeChecking(testCloudNodeID) && n.Online
	})
	tt.Frame()
	requireTexts(t, tt, l10n.TRf("nodes.popover.summary", "online", 4, "total", 4))

	click(t, tt, l10n.TR("nodes.action.remove")+" · Win-RTX4090")
	tt.Frame()
	requireTexts(t, tt, l10n.TRf("nodes.remove.impact_tunnels", "count", 1))
	click(t, tt, l10n.TR("nodes.remove.confirm"))
	drainNodeUpdates(t, updates, "win node removed", func() bool {
		return !s.busy && s.nodes.activeID == core.LocalNodeID && len(s.nodes.snapshots) == 3
	})
	if len(s.nodes.tunnels) != 0 {
		t.Fatalf("expected active node tunnels cleared, got %+v", s.nodes.tunnels)
	}
	tt.Frame()

	// Local machine rename via current node config button.
	click(t, tt, l10n.TR("nodes.action.config_current"))
	tt.Frame()
	s.nodes.configNameDraft = "Office-Mac"
	s.notify()
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("nodes.config.rename_save"))
	drainNodeUpdates(t, updates, "local renamed", func() bool {
		n, _ := s.findNode(core.LocalNodeID)
		return !s.busy && n.Record.DisplayName == "Office-Mac"
	})
	tt.Frame()
	requireTexts(t, tt, l10n.TRf("nodes.config.title", "node", "Office-Mac"))
}

func TestNodesHeadlessRemoteDownloadRetryCancelAndUnifiedActions(t *testing.T) {
	s := seedHeadlessNodesState("engines", false)
	s.nodes.engineUpdates = map[string]core.EngineUpdatesStatus{
		testWinNodeID: {
			State: core.EngineUpdateCheckReady, UpdatableCount: 1,
			Updates: map[string]core.EngineUpdateInfo{
				"llama-cpp · b8500-cuda": {
					Engine: "llama-cpp · b8500-cuda", Family: "llama-cpp", InstalledVersion: "b8500", LatestVersion: "b9000",
					ReleaseID: "b9000", ReleaseVersion: "b9000", Distribution: "b9000-cuda", Variant: "CUDA 12", Source: "github",
					DownloadURL: "https://github.com/ggml-org/llama.cpp/releases/download/b9000/llama-b9000-bin-win-cuda-12.4-x64.zip",
					Action:      core.EngineUpdateActionDownload, HasUpdate: true,
				},
			},
		},
	}
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }

	// Remote download fail -> retry with Resume=true -> cancel.
	req, ok := remoteCustomModelRequest("https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/main/Qwen3-0.6B-Q8_0.gguf", core.DownloadSourceModelScope)
	if !ok || req.Source != core.DownloadSourceHuggingFace {
		t.Fatalf("remote source did not follow URL: %+v", req)
	}
	req.TotalBytes = 3 << 30
	attempt := 0
	var cancelledID string
	var lastTask core.RemoteDownloadTask
	s.nodes.startDownloadFn = func(_ context.Context, _ string, r core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
		attempt++
		task := core.RemoteDownloadTask{TaskID: "dl-" + string(rune('0'+attempt)), Title: r.Title, Kind: r.Kind, Source: r.Source, SourceURL: r.SourceURL, TotalBytes: r.TotalBytes}
		if attempt == 1 {
			task.State = "failed"
		} else {
			task.State, task.DownloadedBytes = "downloading", 128<<20
		}
		lastTask = task
		s.updateViewIfActive(func() {
			s.nodes.snapshots[1].Downloads = append(s.nodes.snapshots[1].Downloads, task)
		})
		return task, nil
	}
	s.nodes.cancelDownloadFn = func(_ context.Context, _ string, taskID string) (core.RemoteDownloadTask, *core.ApiError) {
		cancelled := lastTask
		cancelled.TaskID = taskID
		cancelled.State = "cancelled"
		s.updateViewIfActive(func() {
			cancelledID = taskID
			dls := s.nodes.snapshots[1].Downloads
			if len(dls) > 0 {
				dls[len(dls)-1].State = "cancelled"
			}
		})
		return cancelled, nil
	}
	s.requestNodeDownload(s.activeNode(), req, nil)
	drainNodeUpdates(t, updates, "failed remote download", func() bool { return !s.busy && len(s.activeNode().Downloads) == 1 })
	failed := s.activeNode().Downloads[0]
	retryReq, retryOK := s.nodeDownloadRetryRequest(s.activeNode(), failed)
	if failed.State != "failed" || !retryOK || !retryReq.Resume {
		t.Fatalf("failed remote transfer cannot retry with resume: failed=%+v retryOK=%v retry=%+v", failed, retryOK, retryReq)
	}
	s.requestNodeDownload(s.activeNode(), retryReq, nil)
	drainNodeUpdates(t, updates, "retried remote download", func() bool { return !s.busy && len(s.activeNode().Downloads) == 2 })
	activeDL := s.activeNode().Downloads[1]
	if activeDL.State != "downloading" || activeDL.DownloadedBytes == 0 {
		t.Fatalf("retry did not advance: %+v", activeDL)
	}
	s.cancelRemoteDownload(s.activeNode(), activeDL.TaskID)
	drainNodeUpdates(t, updates, "cancelled remote download", func() bool { return !s.busy && cancelledID == activeDL.TaskID })
	if got := s.activeNode().Downloads[1]; got.State != "cancelled" || remoteModelInstalled(nodeAssetScan(s.activeNode()), req.Title) {
		t.Fatalf("cancelled transfer did not stop cleanly: %+v", got)
	}

	// Remote engine update via Engines page.
	var upgradedEngine string
	s.nodes.updateEngineFn = func(_ context.Context, nodeID, engName string) (core.RemoteDownloadTask, *core.ApiError) {
		snap := testNodeAssetsJSON(`D:\InferYard\workspace\models`,
			[]inferyard.ScannedModel{{Name: "Qwen3-14B-Q4_K_M", Format: "gguf", Available: true, SizeBytes: ptr(int64(9 << 30)), ContextLength: ptr(int64(131072)), Path: `D:\InferYard\workspace\models\Qwen3-14B-Q4_K_M.gguf`}},
			[]inferyard.ScannedEngine{{Path: `D:\InferYard\workspace\engines\llama-cpp-b9000\llama-server.exe`, Family: "llama-cpp", Version: "b9000", Distribution: "b9000-cuda", InstallMode: "binary", Managed: ptr(true), Deletable: ptr(true)}},
		)
		s.updateViewIfActive(func() {
			upgradedEngine = engName
			s.nodes.snapshots[1].AssetsSnapshot.Snapshot = snap
			delete(s.nodes.engineUpdates, nodeID)
		})
		return core.RemoteDownloadTask{TaskID: "eng-upd-1", Kind: "engine_update", State: "done"}, nil
	}
	tt := renderThemed(s.view, 1280, 1600)
	requireTexts(t, tt, "llama-cpp · b8500-cuda", l10n.TRf("models.engine.update_available", "version", "b9000"))
	click(t, tt, l10n.TRf("models.engine.action.update_label", "name", "llama-cpp · b8500-cuda"))
	drainNodeUpdates(t, updates, "remote engine upgraded", func() bool { return !s.busy && upgradedEngine == "llama-cpp · b8500-cuda" })
	tt.Frame()
	requireTexts(t, tt, "llama-cpp · b9000-cuda")
	requireNoRole(t, tt, ui.RoleButton, l10n.TRf("models.engine.action.update_label", "name", "llama-cpp · b8500-cuda"))
	if countText(tt, "llama-cpp · b8500-cuda") != 0 {
		t.Fatalf("expected b8500 engine row replaced by b9000: %v", tt.Texts())
	}

	// Remote service start via params drawer.
	s.nodes.startTargetServiceFn = func(_ context.Context, _ string, req core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
		st := core.EngineState{ServiceID: "svc-rem-2", State: "running", ModelName: req.Model, EngineName: req.Engine, Port: 48858}
		s.updateViewIfActive(func() {
			s.nodes.snapshots[1].Services = append(s.nodes.snapshots[1].Services, st)
		})
		return st, nil
	}
	s.selected = "services"
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("common.action.start_model"))
	tt.Frame()
	s.serviceParams.model, s.serviceParams.engine, s.serviceParams.gpuLayersText = "Qwen3-14B-Q4_K_M", "llama-cpp · b9000-cuda", "0"
	s.notify()
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("common.action.start_service"))
	drainNodeUpdates(t, updates, "remote service started", func() bool { return !s.busy && len(s.activeNode().Services) >= 2 })

	// Remote benchmark start -> enters detailView; then remote Context Speed start -> completes 5 trials.
	s.nodes.startCandidateBenchmarkFn = func(_ context.Context, _ string, req core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError) {
		task := core.RunTask{TaskId: "rem-bench-1", Kind: "run", State: "running", Bundle: ptr(inferyard.DefaultBundleCore)}
		s.updateViewIfActive(func() {
			s.nodes.snapshots[1].Jobs = []core.RemoteNodeJob{{Task: task, Progress: &core.RunProgress{Done: 1, Total: ptr(int64(10))}}}
		})
		return task, nil
	}
	s.nodes.startContextSpeedFn = func(_ context.Context, _ string, req core.StartContextSpeedRequest) (core.RunTask, *core.ApiError) {
		return core.RunTask{
			TaskId: "rem-spd-1", Kind: "context_speed", State: "done",
			ContextSpeed: &core.ContextSpeedTask{DisplayModel: req.Model, DisplayEngine: req.Engine, Model: req.Model, Engine: req.Engine, Context: req.Context, Stage: "done", Completed: 5},
		}, nil
	}
	s.selected = "benchmarks"
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("benchmarks.action.new"))
	tt.Frame()
	click(t, tt, l10n.TR("dashboard.candidate.start"))
	drainNodeUpdates(t, updates, "remote benchmark started", func() bool { return !s.busy && s.detailID == "rem-bench-1" })
	tt.Frame()
	requireTexts(t, tt, "rem-bench-1")

	s.nodes.snapshots[1].Jobs = nil
	s.openRemoteNewBenchmark()
	s.speed.selected, s.speed.typeTab, s.speed.typeTabSeen, s.engine = true, 1, 1, "llama-cpp · b9000-cuda"
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("speed.action.start"))
	drainNodeUpdates(t, updates, "remote speed started", func() bool { return !s.busy && s.speed.current != nil })
	if s.speed.current.active() || s.speed.current.completed != 5 {
		t.Fatalf("expected remote Context Speed completed=5, got %+v", s.speed.current)
	}
}

func TestNodesConfigDrawerBlurDoesNotSaveAndCopyShowsFeedback(t *testing.T) {
	s := seedHeadlessNodesState("overview", true)
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }
	var workspaceCalls, renameCalls int
	s.nodes.setWorkspaceFn = func(_ context.Context, nodeID, dir string) (core.NodeModelRoots, *core.ApiError) {
		workspaceCalls++
		return core.NodeModelRoots{WorkspaceRoot: dir, PrimaryRoot: dir + `\models`}, nil
	}
	s.nodes.renameNodeFn = func(nodeID, name string) (core.NodeRecord, *core.ApiError) {
		renameCalls++
		return core.NodeRecord{NodeID: nodeID, DisplayName: name}, nil
	}

	tt := renderThemed(s.view, 1280, 1000)
	s.openNodeConfig(testWinNodeID)
	s.notify()
	tt.Frame()
	settleMotion(tt)

	// Editing workspace and blurring via Tab or Close must NOT commit.
	click(t, tt, l10n.TR("nodes.config.workspace_label"))
	s.nodes.configWorkspaceDraft = `E:\InferYardDraft`
	s.notify()
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if workspaceCalls != 0 {
		t.Fatalf("expected Tab blur not to commit workspace, got %d calls", workspaceCalls)
	}
	click(t, tt, l10n.TR("common.close"))
	tt.Frame()
	if workspaceCalls != 0 {
		t.Fatalf("expected Close not to commit workspace, got %d calls", workspaceCalls)
	}

	// Editing display name and blurring via Tab must NOT commit.
	s.openNodeConfig(testWinNodeID)
	s.notify()
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("nodes.config.rename_label"))
	s.nodes.configNameDraft = "Win-RTX4090-Draft"
	s.notify()
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if renameCalls != 0 {
		t.Fatalf("expected Tab blur not to commit display name, got %d calls", renameCalls)
	}

	// Explicit Save button commits rename; Enter commits workspace.
	click(t, tt, l10n.TR("nodes.config.rename_save"))
	drainNodeUpdates(t, updates, "explicit rename save", func() bool { return !s.busy && renameCalls == 1 })
	tt.Frame()

	click(t, tt, l10n.TR("nodes.config.workspace_label"))
	s.nodes.configWorkspaceDraft = `E:\InferYardSaved`
	s.notify()
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	drainNodeUpdates(t, updates, "enter workspace save", func() bool { return !s.busy && workspaceCalls == 1 })
	tt.Frame()

	// Copyable drawer ID copies text AND surfaces copy feedback toast.
	click(t, tt, l10n.TR("common.copy")+" "+testWinNodeID)
	tt.Frame()
	if tt.Clipboard() != testWinNodeID {
		t.Fatalf("expected clipboard %q, got %q", testWinNodeID, tt.Clipboard())
	}
	requireTexts(t, tt, l10n.TR("common.copied"))
}
