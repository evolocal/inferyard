package pages

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

func TestNodesHeadlessPairingTunnelsLogsCompareAndConfig(t *testing.T) {
	s := seedHeadlessNodesState("overview", false)
	s.nodes.activeID, s.nodes.addOpen, s.nodes.pairMode = core.LocalNodeID, true, 0
	now := time.Now()
	cands := []remote.PairingCandidate{
		{Host: "192.168.1.25", Network: "LAN", UnixCommand: "curl -fsSL http://192.168.1.25:48860/839204 | sh", WindowsCommand: "irm http://192.168.1.25:48860/839204 | iex"},
		{Host: "100.84.1.2", Network: "Tailscale", UnixCommand: "curl -fsSL http://100.84.1.2:48860/839204 | sh", WindowsCommand: "irm http://100.84.1.2:48860/839204 | iex"},
	}
	s.nodes.pairing = &remote.PairingSession{Code: "839204", FormattedCode: "839-204", CLICommand: "inferyardd node join 839-204", Candidates: cands, UnixCommand: cands[0].UnixCommand, WindowsCommand: cands[0].WindowsCommand, CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute)}
	tt := renderThemed(s.view, 1200, 2200)
	requireTexts(t, tt, "inferyardd node join 839-204")
	overlayClickSettle(t, tt, tr("nodes.pairing.copy"))
	t2Assert(t, s.nodes.copiedCommand == "inferyardd node join 839-204" && tt.Clipboard() == "inferyardd node join 839-204", "CLI copy mismatch")

	// Install script mode & OS toggle: real segment click (not direct field mutation).
	overlayClickSettle(t, tt, tr("nodes.pairing.mode_install"))
	t2Assert(t, s.nodes.pairMode == 1, "expected mode_install click to set pairMode=1, got %d", s.nodes.pairMode)
	requireTexts(t, tt, cands[0].UnixCommand, tr("common.lan")+" · 192.168.1.25")
	overlayClickSettle(t, tt, "Windows")
	t2Assert(t, s.nodes.pairOS == 1 && tt.HasText(cands[0].WindowsCommand), "Windows script toggle failed")

	// Pairing approve with custom display name.
	var gotDec remote.PairingDecision
	s.nodes.decidePairingFn = func(d remote.PairingDecision) (core.NodeRecord, *core.ApiError) {
		gotDec = d
		return core.NodeRecord{NodeID: testWinNodeID, DisplayName: d.DisplayName}, nil
	}
	s.nodes.pairingRequests = []remote.PairingRequest{{RequestID: "pair-1", Code: "839204", FormattedCode: "839-204", Hostname: "Win-RTX4090", OS: "windows", Arch: "amd64", Platform: "windows/amd64", HardwareSummary: "RTX 4090 24GB", SourceIP: "192.168.1.42", SourceHint: "LAN", Options: []remote.PairingOption{remote.PairingApprove, remote.PairingReject}}}
	s.nodes.approveRequestID, s.nodes.approveDisplayName = "pair-1", "Custom-4090"
	settleFrames(tt)
	overlayClickSettle(t, tt, tr("nodes.pairing.approve"))
	t2Assert(t, gotDec.Option == remote.PairingApprove && gotDec.DisplayName == "Custom-4090" && s.nodes.activeID == testWinNodeID && !s.nodes.addOpen, "pairing approve mismatch: %+v", gotDec)

	// Remote services, tunnels, remote logs drawer, and close tunnel.
	s.selected = "services"
	s.nodes.tunnels = []remote.TunnelInfo{
		{TunnelID: "tunnel-win", NodeID: testWinNodeID, NodeName: "Win-RTX4090", ServiceID: "qwen-win", ModelName: "Qwen3-32B-Q4_K_M", LocalPort: 18001, LocalURL: "http://127.0.0.1:18001/v1", RemotePort: 48857},
		{TunnelID: "tunnel-cloud", NodeID: testCloudNodeID, NodeName: "Lab-H100", ServiceID: "qwen-cloud", ModelName: "Qwen3-32B-Q4_K_M", LocalPort: 18002, LocalURL: "http://127.0.0.1:18002/v1", RemotePort: 48858},
	}
	s.nodes.fetchRemoteServiceLogs = func(nodeID, svcID string) (string, *core.ApiError) {
		return "remote logs for " + nodeID + "/" + svcID, nil
	}
	s.nodes.closeTunnelFn = func(id string) *core.ApiError {
		s.nodes.tunnels = slices.DeleteFunc(s.nodes.tunnels, func(t remote.TunnelInfo) bool { return t.TunnelID == id })
		return nil
	}
	updates := t2BindRefresh(s, nil)
	settleFrames(tt)
	requireTexts(t, tt, "http://127.0.0.1:18001/v1")
	overlayClickSettle(t, tt, tr("common.more"))
	click(t, tt, tr("services.card.action.log"))
	drainNodeUpdates(t, updates, "remote logs", func() bool { return strings.Contains(s.nodes.logText, "remote logs for") })
	tt.Frame()
	requireTexts(t, tt, "remote logs for "+testWinNodeID+"/qwen-win")
	s.nodes.logOpen = false
	s.selectViewNode(core.LocalNodeID)
	s.selectViewNode(testWinNodeID)
	s.closeTunnel("tunnel-cloud")
	drainNodeUpdates(t, updates, "close tunnel", func() bool { return !s.busy && len(s.nodes.tunnels) == 1 })

	// Cross-machine report comparison & back navigation.
	s.selected, s.nodes.compareOpen = "reports", true
	qual := core.ReportCompareMetrics{Passed: ptr(int64(104)), Valid: ptr(int64(120)), Rate: ptr(104.0 / 120.0)}
	s.nodes.comparison = &core.ReportComparison{
		LeftRef: "local-rep", RightRef: "remote://" + testWinNodeID + "/win-rep", LeftQuality: qual, RightQuality: qual,
		Runs: []core.ReportCompareRun{{
			LeftRunID: "r1", RightRunID: "r2", Model: "Qwen3-32B-Q4_K_M", LeftModel: "Qwen3-32B-Q4_K_M", RightModel: "Qwen3-32B-Q8_0",
			Left:         &core.ReportCompareMetrics{LatencyP50Ms: ptr(980.0), OutputTokensPerSecond: ptr(31.2), PeakMemoryBytes: ptr(20.1 * float64(1<<30))},
			Right:        &core.ReportCompareMetrics{LatencyP50Ms: ptr(420.0), OutputTokensPerSecond: ptr(68.4), PeakMemoryBytes: ptr(19.4 * float64(1<<30))},
			SpeedupRatio: ptr(68.4 / 31.2),
		}},
		Cases: []core.ReportCompareCase{{CaseID: "zh-core-001", Left: &core.ReportRequest{CaseID: "zh-core-001", Quality: ptr("pass")}}},
	}
	settleFrames(tt)
	requireTexts(t, tt, compareMissing, "980.0 ms", "31.2 tok/s", "Qwen3-32B-Q8_0", tr("nodes.compare.models"), tr("nodes.compare.memory"))
	requireNoTexts(t, tt, "TTFT")
	overlayClickSettle(t, tt, tr("reports.detail.back"))
	t2Assert(t, !s.nodes.compareOpen, "back should close compare")

	// Node config drawer rename offline node.
	s.selected = "overview"
	s.openNodeConfig(testCloudNodeID)
	s.nodes.configNameDraft = "Cloud-A100-Renamed"
	settleFrames(tt)
	click(t, tt, tr("nodes.config.rename_save"))
	drainNodeUpdates(t, updates, "offline rename", func() bool {
		cloud, ok := s.findNode(testCloudNodeID)
		return !s.busy && ok && cloud.Record.DisplayName == "Cloud-A100-Renamed"
	})
}

func TestNodesHeadlessSwitcherMgmtAndConfigBlur(t *testing.T) {
	t.Run("switcher_popover_remote_library_probe_remove_and_local_rename", func(t *testing.T) {
		s := seedHeadlessNodesState("overview", true)
		s.nodes.snapshots[1].Downloads = []core.RemoteDownloadTask{{TaskID: "remote-dl-seed", Title: "Qwen3-14B-Q4_K_M.gguf", Kind: "model", Format: "gguf", Source: core.DownloadSourceModelScope, State: "downloading", DownloadedBytes: 3428843520, TotalBytes: 9019431321, BytesPerSecond: 68.4 * 1048576}}
		s.nodes.tunnels = []remote.TunnelInfo{{TunnelID: "tunnel-win", NodeID: testWinNodeID, NodeName: "Win-RTX4090", ServiceID: "qwen-win", ModelName: "Qwen3-32B-Q4_K_M", LocalPort: 18001, LocalURL: "http://127.0.0.1:18001/v1", RemotePort: 48857}}
		updates := t2BindRefresh(s, nil)
		s.nodes.scheduleNodeProbeFn = func(fn func()) { fn() }
		s.nodes.addModelRootFn = func(_ context.Context, _, dir string) (core.NodeModelRoots, *core.ApiError) {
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
		requireNoRole(t, tt, ui.RoleButton, tr("reports.detail.profile.machine"))
		requireTexts(t, tt, tr("models.catalog.spot.primary_badge"), "Qwen3-14B-Q4_K_M.gguf")

		// Remote Models page: lands on Installed when models exist, spotlight fits budget on Recommended, plus add extra remote model dir.
		overlayClickSettle(t, tt, tr("nav.models"))
		t2Assert(t, s.modelsTab == modelsTabInstalled, "remote models defaults to Installed when models exist")
		requireTexts(t, tt, "Qwen3-14B-Q4_K_M")
		overlayClickSettle(t, tt, tr("models.tab.recommended"))
		requireTexts(t, tt, tr("models.catalog.spot.primary_badge"))
		requireNoTexts(t, tt, tr("services.params.memory.over_budget"))
		overlayClickSettle(t, tt, tr("models.tab.installed"))
		overlayClickSettle(t, tt, tr("nodes.lib.add_model_dir"))
		s.nodes.addDirDraft = `E:\LLM-Models`
		settleFrames(tt)
		click(t, tt, tr("nodes.lib.add_dir_confirm"))
		drainNodeUpdates(t, updates, "add remote dir", func() bool {
			win, _ := s.findNode(testWinNodeID)
			return !s.busy && len(win.Record.ExtraModelsRoots) == 1
		})
		tt.Frame()
		requireTexts(t, tt, `E:\LLM-Models`)

		// Switcher popover: 3/4 online, no local remove button, rename H100, probe online -> 4/4.
		overlayClickSettle(t, tt, tr("nodes.switcher.list_aria"))
		t2Assert(t, s.nodes.switcherOpen && tt.HasText(trf("nodes.popover.summary", "online", 3, "total", 4)), "expected 3/4 online popover")
		requireRole(t, tt, ui.RoleButton, tr("nodes.switcher.add"))
		requireNoRole(t, tt, ui.RoleButton, tr("nodes.action.remove")+" · Mac M3 Max")

		overlayClickSettle(t, tt, tr("nodes.action.config")+" · Lab-H100")
		requireTexts(t, tt, "2× NVIDIA H100 PCIe", "inferyardd node connect")
		s.nodes.configNameDraft = "Cluster-H100"
		settleFrames(tt)
		click(t, tt, tr("nodes.config.rename_save"))
		drainNodeUpdates(t, updates, "rename h100", func() bool {
			n, _ := s.findNode(testCloudNodeID)
			return !s.busy && n.Record.DisplayName == "Cluster-H100"
		})
		tt.Frame()
		requireTexts(t, tt, trf("nodes.config.title", "node", "Cluster-H100"))
		s.nodes.configOpen = false
		settleFrames(tt)

		overlayClickSettle(t, tt, tr("nodes.switcher.list_aria"))
		click(t, tt, tr("nodes.action.check")+" · Cluster-H100")
		drainNodeUpdates(t, updates, "probe h100", func() bool { n, _ := s.findNode(testCloudNodeID); return !s.nodeChecking(testCloudNodeID) && n.Online })
		tt.Frame()
		requireTexts(t, tt, trf("nodes.popover.summary", "online", 4, "total", 4))

		// Remove active Win-RTX4090 -> clears tunnels & falls back to local; rename local machine.
		overlayClickSettle(t, tt, tr("nodes.action.remove")+" · Win-RTX4090")
		requireTexts(t, tt, trf("nodes.remove.impact_tunnels", "count", 1))
		click(t, tt, tr("nodes.remove.confirm"))
		drainNodeUpdates(t, updates, "remove win", func() bool { return !s.busy && s.nodes.activeID == core.LocalNodeID && len(s.nodes.snapshots) == 3 })
		t2Assert(t, len(s.nodes.tunnels) == 0, "expected active tunnels cleared")
		tt.Frame()

		overlayClickSettle(t, tt, tr("nodes.action.config_current"))
		s.nodes.configNameDraft = "Office-Mac"
		settleFrames(tt)
		click(t, tt, tr("nodes.config.rename_save"))
		drainNodeUpdates(t, updates, "rename local", func() bool {
			n, _ := s.findNode(core.LocalNodeID)
			return !s.busy && n.Record.DisplayName == "Office-Mac"
		})
		tt.Frame()
		requireTexts(t, tt, trf("nodes.config.title", "node", "Office-Mac"))
	})

	t.Run("config_drawer_blur_does_not_save_and_copy_shows_feedback", func(t *testing.T) {
		s := seedHeadlessNodesState("overview", true)
		updates := t2BindRefresh(s, nil)
		var wsCalls, rnCalls int
		s.nodes.setWorkspaceFn = func(_ context.Context, _, dir string) (core.NodeModelRoots, *core.ApiError) {
			wsCalls++
			return core.NodeModelRoots{WorkspaceRoot: dir, PrimaryRoot: dir + `\models`}, nil
		}
		s.nodes.renameNodeFn = func(id, name string) (core.NodeRecord, *core.ApiError) {
			rnCalls++
			return core.NodeRecord{NodeID: id, DisplayName: name}, nil
		}
		tt := renderThemed(s.view, 1280, 1000)

		s.openNodeConfig(testWinNodeID)
		settleFrames(tt)
		click(t, tt, tr("nodes.config.workspace_label"))
		s.nodes.configWorkspaceDraft = `E:\InferYardDraft`
		settleFrames(tt)
		tt.Key(0, ui.KeyTab)
		tt.Frame()
		t2Assert(t, wsCalls == 0, "Tab blur must not commit workspace")
		overlayClickSettle(t, tt, tr("common.close"))
		t2Assert(t, wsCalls == 0, "Close must not commit workspace")

		s.openNodeConfig(testWinNodeID)
		settleFrames(tt)
		click(t, tt, tr("nodes.config.rename_label"))
		s.nodes.configNameDraft = "Win-RTX4090-Draft"
		settleFrames(tt)
		tt.Key(0, ui.KeyTab)
		tt.Frame()
		t2Assert(t, rnCalls == 0, "Tab blur must not commit rename")

		click(t, tt, tr("nodes.config.rename_save"))
		drainNodeUpdates(t, updates, "explicit rename", func() bool { return !s.busy && rnCalls == 1 })
		click(t, tt, tr("nodes.config.workspace_label"))
		s.nodes.configWorkspaceDraft = `E:\InferYardSaved`
		settleFrames(tt)
		tt.Key(0, ui.KeyEnter)
		drainNodeUpdates(t, updates, "enter workspace", func() bool { return !s.busy && wsCalls == 1 })
		overlayClickSettle(t, tt, tr("common.copy")+" "+testWinNodeID)
		t2Assert(t, tt.Clipboard() == testWinNodeID, "clipboard mismatch: %q", tt.Clipboard())
		requireTexts(t, tt, tr("common.copied"))
	})
}

func TestNodesHeadlessRemoteDownloadRetryAndUnifiedActions(t *testing.T) {
	s := seedHeadlessNodesState("engines", false)
	s.nodes.engineUpdates = map[string]core.EngineUpdatesStatus{testWinNodeID: {State: core.EngineUpdateCheckReady, UpdatableCount: 1, Updates: map[string]core.EngineUpdateInfo{
		"llama-cpp · b8500-cuda": {Engine: "llama-cpp · b8500-cuda", Family: "llama-cpp", InstalledVersion: "b8500", LatestVersion: "b9000", ReleaseID: "b9000", ReleaseVersion: "b9000", Distribution: "b9000-cuda", Variant: "CUDA 12", Source: "github", DownloadURL: "https://github.com/ggml-org/llama.cpp/releases/download/b9000/llama-b9000-bin-win-cuda-12.4-x64.zip", Action: core.EngineUpdateActionDownload, HasUpdate: true},
	}}}
	updates := t2BindRefresh(s, nil)

	// 1. Remote download fail -> retry with Resume=true -> cancel.
	req, ok := remoteCustomModelRequest("https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/main/Qwen3-0.6B-Q8_0.gguf", core.DownloadSourceModelScope)
	t2Assert(t, ok && req.Source == core.DownloadSourceHuggingFace, "source did not follow URL: %+v", req)
	req.TotalBytes = 3 << 30
	attempt, cancelledID := 0, ""
	var lastTask core.RemoteDownloadTask
	s.nodes.startDownloadFn = func(_ context.Context, _ string, r core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
		attempt++
		task := core.RemoteDownloadTask{TaskID: "dl-" + string(rune('0'+attempt)), Title: r.Title, Kind: r.Kind, Source: r.Source, SourceURL: r.SourceURL, TotalBytes: r.TotalBytes, State: pick(attempt == 1, "failed", "downloading"), DownloadedBytes: pick(attempt == 1, int64(0), int64(128<<20))}
		lastTask = task
		s.updateViewIfActive(func() { s.nodes.snapshots[1].Downloads = append(s.nodes.snapshots[1].Downloads, task) })
		return task, nil
	}
	s.nodes.cancelDownloadFn = func(_ context.Context, _, taskID string) (core.RemoteDownloadTask, *core.ApiError) {
		c := lastTask
		c.TaskID, c.State = taskID, "cancelled"
		s.updateViewIfActive(func() {
			cancelledID = taskID
			if dls := s.nodes.snapshots[1].Downloads; len(dls) > 0 {
				dls[len(dls)-1].State = "cancelled"
			}
		})
		return c, nil
	}
	s.requestNodeDownload(s.activeNode(), req, nil)
	drainNodeUpdates(t, updates, "failed dl", func() bool { return !s.busy && len(s.activeNode().Downloads) == 1 })
	retryReq, retryOK := s.nodeDownloadRetryRequest(s.activeNode(), s.activeNode().Downloads[0])
	t2Assert(t, s.activeNode().Downloads[0].State == "failed" && retryOK && retryReq.Resume, "retry request mismatch")
	s.requestNodeDownload(s.activeNode(), retryReq, nil)
	drainNodeUpdates(t, updates, "retried dl", func() bool { return !s.busy && len(s.activeNode().Downloads) == 2 })
	activeDL := s.activeNode().Downloads[1]
	t2Assert(t, activeDL.State == "downloading" && activeDL.DownloadedBytes > 0, "retry did not advance")
	s.cancelRemoteDownload(s.activeNode(), activeDL.TaskID)
	drainNodeUpdates(t, updates, "cancelled dl", func() bool { return !s.busy && cancelledID == activeDL.TaskID })
	t2Assert(t, s.activeNode().Downloads[1].State == "cancelled" && !remoteModelInstalled(nodeAssetScan(s.activeNode()), req.Title), "cancel mismatch")

	// 2. Remote engine update replaces b8500 with b9000.
	var upgraded string
	s.nodes.updateEngineFn = func(_ context.Context, nodeID, engName string) (core.RemoteDownloadTask, *core.ApiError) {
		snap := testNodeAssetsJSON(`D:\InferYard\workspace\models`,
			[]inferyard.ScannedModel{{Name: "Qwen3-14B-Q4_K_M", Format: "gguf", Available: true, SizeBytes: ptr(int64(9 << 30)), ContextLength: ptr(int64(131072)), Path: `D:\InferYard\workspace\models\Qwen3-14B-Q4_K_M.gguf`}},
			[]inferyard.ScannedEngine{{Path: `D:\InferYard\workspace\engines\llama-cpp-b9000\llama-server.exe`, Family: "llama-cpp", Version: "b9000", Distribution: "b9000-cuda", InstallMode: "binary", Managed: ptr(true), Deletable: ptr(true)}},
		)
		s.updateViewIfActive(func() {
			upgraded = engName
			s.nodes.snapshots[1].AssetsSnapshot.Snapshot = snap
			delete(s.nodes.engineUpdates, nodeID)
		})
		return core.RemoteDownloadTask{TaskID: "eng-upd-1", Kind: "engine_update", State: "done"}, nil
	}
	tt := renderThemed(s.view, 1280, 1600)
	requireTexts(t, tt, "llama-cpp · b8500-cuda", trf("models.engine.update_available", "version", "b9000"))
	click(t, tt, trf("models.engine.action.update_label", "name", "llama-cpp · b8500-cuda"))
	drainNodeUpdates(t, updates, "remote upgrade", func() bool { return !s.busy && upgraded == "llama-cpp · b8500-cuda" })
	tt.Frame()
	requireTexts(t, tt, "llama-cpp · b9000-cuda")
	requireNoRole(t, tt, ui.RoleButton, trf("models.engine.action.update_label", "name", "llama-cpp · b8500-cuda"))
	t2Assert(t, countText(tt, "llama-cpp · b8500-cuda") == 0, "b8500 row still present")

	// 3. Remote service start, remote benchmark start -> detailView, remote Agent Interaction -> 6 primary turns.
	s.nodes.startTargetServiceFn = func(_ context.Context, _ string, r core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
		st := core.EngineState{ServiceID: "svc-rem-2", State: "running", ModelName: r.Model, EngineName: r.Engine, Port: 48858}
		s.updateViewIfActive(func() { s.nodes.snapshots[1].Services = append(s.nodes.snapshots[1].Services, st) })
		return st, nil
	}
	s.selected = "services"
	settleFrames(tt)
	overlayClickSettle(t, tt, tr("common.action.start_model"))
	s.serviceParams.model, s.serviceParams.engine, s.serviceParams.gpuLayersText = "Qwen3-14B-Q4_K_M", "llama-cpp · b9000-cuda", "0"
	settleFrames(tt)
	click(t, tt, tr("common.action.start_service"))
	drainNodeUpdates(t, updates, "remote service", func() bool { return !s.busy && len(s.activeNode().Services) >= 2 })

	s.nodes.startCandidateBenchmarkFn = func(_ context.Context, _ string, _ core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError) {
		task := core.RunTask{TaskId: "rem-bench-1", Kind: "run", State: "running", Bundle: ptr(inferyard.DefaultBundleCore)}
		s.updateViewIfActive(func() {
			s.nodes.snapshots[1].Jobs = []core.RemoteNodeJob{{Task: task, Progress: &core.RunProgress{Done: 1, Total: ptr(int64(10))}}}
		})
		return task, nil
	}
	s.nodes.detectAgentDriversFn = func(_ context.Context, _ string) ([]inferyard.AgentDriverInfo, *core.ApiError) {
		return []inferyard.AgentDriverInfo{
			{ID: "dima", DisplayName: "dima", Available: true, Version: "0.4.2"},
			{ID: "codex", DisplayName: "codex", Available: true, Version: "0.9.1"},
		}, nil
	}
	var capturedAgentReq core.StartAgentBenchRequest
	s.nodes.startAgentBenchFn = func(_ context.Context, _ string, r core.StartAgentBenchRequest) (core.RunTask, *core.ApiError) {
		capturedAgentReq = r
		return core.RunTask{TaskId: "rem-ab-1", Kind: "agent_bench", State: "done", AgentBench: &core.AgentBenchTask{DisplayModel: r.Model, DisplayEngine: r.Engine, Model: r.Model, Engine: r.Engine, AgentID: r.AgentID, Context: r.Context, Stage: "done", PrimaryTurns: 6}}, nil
	}
	s.selected = "benchmarks"
	settleFrames(tt)
	overlayClickSettle(t, tt, tr("benchmarks.action.new"))
	click(t, tt, tr("dashboard.candidate.start"))
	drainNodeUpdates(t, updates, "remote bench", func() bool { return !s.busy && s.detailID == "rem-bench-1" })
	tt.Frame()
	requireTexts(t, tt, "rem-bench-1")

	s.nodes.snapshots[1].Jobs = nil
	s.reasoningMode = core.ReasoningModeOn
	s.openRemoteNewBenchmark()
	w := s.ensureAgentBenchWorkspace()
	w.selected, w.typeTab, w.typeTabSeen, w.context, w.agentID, s.engine = true, 1, 1, inferyard.AgentInteractionTier128K, "dima", "llama-cpp · b9000-cuda"
	settleFrames(tt)
	drainNodeUpdates(t, updates, "remote drivers", func() bool { return w.driversLoaded })
	settleFrames(tt)
	click(t, tt, tr("agent_bench.action.start"))
	drainNodeUpdates(t, updates, "remote agent bench", func() bool { return !s.busy && s.agentBench.current != nil })
	t2Assert(t, !s.agentBench.current.active() && s.agentBench.current.primaryTurns == 6, "remote agent bench mismatch: %+v", s.agentBench.current)
	t2Assert(t, capturedAgentReq.ReasoningMode == "off" && capturedAgentReq.Repeats == 1, "remote agent bench must send reasoning_mode=off repeats=1, got %+v", capturedAgentReq)
}

func TestTargetAdapterNodeSwitchAndServiceIsolation(t *testing.T) {
	newTwoNodes := func() (*viewState, chan func()) {
		s := readyState("models")
		s.ctx = context.Background()
		s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Node A"}, Online: true}, {Record: core.NodeRecord{NodeID: "node-b", DisplayName: "Node B"}, Online: true}}
		return s, t2BindRefresh(s, nil)
	}

	t.Run("node_switch_clears_pending_task_and_protects_remote_refresh", func(t *testing.T) {
		localEng := core.EngineAsset{Name: "llama-cpp · local", Family: "llama-cpp", Path: "/local/engines/llama/installation.json"}
		localModel := core.ModelAsset{Name: "Local-Model.gguf", Format: "gguf", Path: "/local/models/local.gguf", Available: true}
		localTask := core.DownloadTask{TaskId: "dl-local", Kind: "model", State: "done", DisplayName: "Local Model", OutName: localModel.Name, OutDir: "/local/models", FileName: ptr(localModel.Name)}
		s := newRegistryState("chat", []core.EngineAsset{localEng}, nil)
		s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Node A", Platform: "darwin/arm64"}, Online: true}}
		s.openLocalBenchmarkForTask(localTask, taskSelectionKindModel)
		t2Assert(t, s.pendingTaskSelection != nil && s.skipAutoModelAdopt, "expected pending task selection")

		s.nodes.activeID = "node-a"
		s.resetTargetTransientSelections()
		t2Assert(t, s.pendingTaskSelection == nil && !s.skipAutoModelAdopt, "node switch must clear pending task")

		s.engine, s.model = "mlx-lm · remote", "Remote-Model-MLX"
		batch := refreshBatch{registry: core.Registry{Engines: []core.EngineAsset{localEng}, Models: []core.ModelAsset{localModel}}}
		s.applyRefreshRegistry(batch)
		t2Assert(t, s.engine == "mlx-lm · remote" && s.model == "Remote-Model-MLX" && len(s.registry.Models) == 1, "local refresh mutated remote selection")

		s.pendingTaskSelection = &pendingTaskBenchmarkSelection{task: localTask, kind: taskSelectionKindModel, initialEngine: s.engine, initialModel: s.model}
		t2Assert(t, !s.applyPendingTaskBenchmarkSelection(s.engine, s.model, "", ""), "must return false in remoteView")
		s.applyRefreshRegistry(batch)
		t2Assert(t, s.engine == "mlx-lm · remote" && s.model == "Remote-Model-MLX", "pending selection mutated remote")
	})

	t.Run("remote_standalone_preparing_isolated_across_nodes", func(t *testing.T) {
		s, updates := newTwoNodes()
		const model = "qwen-7b"
		relA, relB := make(chan struct{}), make(chan struct{})
		s.nodes.startTargetServiceFn = func(_ context.Context, nodeID string, r core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
			if nodeID == "node-a" {
				<-relA
				return core.EngineState{}, &core.ApiError{Code: "start_failed_a"}
			}
			<-relB
			return core.EngineState{ServiceID: "svc-b", State: "running", Model: r.Model, EngineName: r.Engine}, nil
		}
		s.nodes.activeID = "node-a"
		s.resetTargetTransientSelections()
		s.launchRemoteStandaloneRequestOnPage("models", "node-a", core.StandaloneStartRequest{Model: model, Engine: "llama"})
		t2Assert(t, s.standalone.isPreparing(model) && s.standalone.isPreparingForNode("node-a", model), "preparing node-a")

		s.nodes.activeID = "node-b"
		s.resetTargetTransientSelections()
		t2Assert(t, !s.standalone.isPreparing(model) && s.standalone.isPreparingForNode("node-a", model), "isolated across nodes")
		s.launchRemoteStandaloneRequestOnPage("models", "node-b", core.StandaloneStartRequest{Model: model, Engine: "llama"})
		t2Assert(t, s.standalone.isPreparing(model) && s.standalone.isPreparingForNode("node-b", model), "preparing node-b")

		close(relA)
		drainUpdates(t, updates, 1)
		t2Assert(t, s.standalone.isPreparing(model) && s.standalone.isPreparingForNode("node-b", model) && !s.standalone.isPreparingForNode("node-a", model) && s.failure == nil && s.standalone.lastErrors[model] == nil, "stale node-a leaked")
		close(relB)
		drainUpdates(t, updates, 1)
		t2Assert(t, !s.standalone.isPreparing(model) && !s.standalone.isPreparingForNode("node-b", model), "node-b not cleared")
	})

	t.Run("stop_remote_service_isolates_error_and_node_pinned_continuation", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			stopErr *core.ApiError
		}{{"stale_error", &core.ApiError{Code: "stop_failed_a"}}, {"stale_success_pinned_restart", nil}} {
			t.Run(tc.name, func(t *testing.T) {
				s, updates := newTwoNodes()
				const model = "qwen-7b"
				relStop, startedNode, afterCalled := make(chan struct{}), "", false
				s.nodes.stopTargetServiceFn = func(context.Context, string, string) (core.EngineState, *core.ApiError) {
					<-relStop
					if tc.stopErr != nil {
						return core.EngineState{}, tc.stopErr
					}
					return core.EngineState{State: "stopped"}, nil
				}
				s.nodes.startTargetServiceFn = func(_ context.Context, nodeID string, _ core.StandaloneStartRequest) (core.EngineState, *core.ApiError) {
					startedNode = nodeID
					return core.EngineState{}, &core.ApiError{Code: "start_failed_a"}
				}
				s.nodes.activeID = "node-a"
				s.resetTargetTransientSelections()
				s.standalone.setPreparingForNode("node-a", model, true, "node-a")
				s.stopRemoteServiceOnPageThen("models", "node-a", "svc-a", func() {
					afterCalled = true
					if tc.stopErr == nil {
						s.launchRemoteStandaloneRequestOnPage("models", "node-a", core.StandaloneStartRequest{Model: model, Engine: "llama"})
					}
				})
				s.nodes.activeID = "node-b"
				s.resetTargetTransientSelections()
				s.standalone.setPreparingForNode("node-b", model, true, "node-b")
				existingErr := &core.ApiError{Code: "node_b_error"}
				s.failure, s.failurePage = existingErr, "services"

				close(relStop)
				drainUpdates(t, updates, pick(tc.stopErr != nil, 1, 2))
				t2Assert(t, s.standalone.isPreparing(model) && s.standalone.isPreparingForNode("node-b", model) && !s.standalone.isPreparingForNode("node-a", model), "node-b preparing wiped")
				t2Assert(t, s.failure == existingErr && s.failurePage == "services", "node-b failure overwritten")
				if tc.stopErr != nil {
					t2Assert(t, !afterCalled, "failed stop must not invoke after()")
				} else {
					t2Assert(t, startedNode == "node-a", "expected pinned restart on node-a, got %q", startedNode)
				}
			})
		}
	})
}

func TestAddNodeDialogSegmentClickPressGuardAndLocalUpdate(t *testing.T) {
	s := seedHeadlessNodesState("overview", false)
	s.nodes.activeID, s.nodes.addOpen, s.nodes.pairMode = core.LocalNodeID, true, 0
	now := time.Now()
	cands := []remote.PairingCandidate{
		{Host: "192.168.1.105", Network: "LAN", CLICommand: "inferyardd node join 891-895", UnixCommand: "curl -fsSL http://192.168.1.105:48860/join/891895.sh | sh", WindowsCommand: "irm http://192.168.1.105:48860/join/891895.ps1 | iex"},
		{Host: "engineering-macbook-pro-2026.local", Network: "mDNS", CLICommand: "inferyardd node join 891-895 --hub engineering-macbook-pro-2026.local:48860", UnixCommand: "curl -fsSL http://engineering-macbook-pro-2026.local:48860/join/891895.sh | sh", WindowsCommand: "irm http://engineering-macbook-pro-2026.local:48860/join/891895.ps1 | iex"},
	}
	s.nodes.pairing = &remote.PairingSession{
		Code: "891895", FormattedCode: "891-895", CLICommand: cands[0].CLICommand,
		UnixCommand: cands[0].UnixCommand, WindowsCommand: cands[0].WindowsCommand,
		Candidates: cands, CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}

	var themeCalls int
	var firstTheme, secondTheme *ui.Theme
	opts := s.shellOptions("PairingLatencyGuard")
	origTheme := opts.Theme
	opts.Theme = func() *ui.Theme {
		th := origTheme()
		themeCalls++
		if themeCalls == 1 {
			firstTheme = th
		} else {
			secondTheme = th
		}
		return th
	}
	sh, viewFn := sidebar.NewHeadless(opts)
	s.shell = sh
	tt := ui.NewTester(viewFn, 1120, 800)
	defer tt.Close()

	advanceFrames := func(n int) {
		for range n {
			tt.Advance(16 * time.Millisecond)
		}
	}
	advanceFrames(40)
	t2Assert(t, !design.MotionInstant() && tt.HasText(cands[0].CLICommand), "expected live modal settled on CLI mode")

	// Theme pointer caching: an unrelated full-window bump must reuse the exact same *ui.Theme pointer.
	s.notify()
	advanceFrames(4)
	t2Assert(t, firstTheme != nil && secondTheme == firstTheme, "expected unchanged themeFor() to reuse *ui.Theme pointer")

	hubs := s.snapshotBoundHubs()
	t2Assert(t, len(hubs) == 1 && hubs[0] != nil, "expected single bound window hub")
	hub := hubs[0]

	pressClick := func(label string, midPress func()) {
		t.Helper()
		r, ok := tt.Find(label)
		t2Assert(t, ok, "missing label %q", label)
		pt := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
		tt.MoveTo(pt)
		tt.PressButton(pt, 0, 1)
		if midPress != nil {
			midPress()
		}
		tt.Advance(50 * time.Millisecond)
		tt.ReleaseButton(pt, 0)
		advanceFrames(6)
	}

	// 1. Local segment switch must NOT trigger full-window hub.bump(), uiRev bump, Theme recomputation, or full-page rebuild.
	revBefore, uiRevBefore, themeCallsBefore := hub.rev.Peek(), s.revSig().Peek(), themeCalls
	statsBefore := tt.Stats()
	pressClick(tr("nodes.pairing.mode_install"), nil)
	statsAfter := tt.Stats()
	t2Assert(t, s.nodes.pairMode == 1 && tt.HasText(cands[0].UnixCommand), "expected first click on install mode to show curl command")
	t2Assert(t, hub.rev.Peek() == revBefore && s.revSig().Peek() == uiRevBefore && themeCalls == themeCallsBefore,
		"pairMode switch must stay local (hubRev %d->%d, uiRev %d->%d, themeCalls %d->%d)",
		revBefore, hub.rev.Peek(), uiRevBefore, s.revSig().Peek(), themeCallsBefore, themeCalls)
	t2Assert(t, statsAfter.Made-statsBefore.Made < 90, "pairMode switch rebuilt too many elements (%d -> %d)", statsBefore.Made, statsAfter.Made)

	// 2. OS toggle & TSNet tab also stay local without bumping hub.rev.
	pressClick("Windows", nil)
	t2Assert(t, s.nodes.pairOS == 1 && tt.HasText(cands[0].WindowsCommand), "expected Windows command")
	t2Assert(t, hub.rev.Peek() == revBefore, "pairOS switch must not bump window hub rev")
	pressClick("macOS / Linux", nil)
	t2Assert(t, s.nodes.pairOS == 0 && tt.HasText(cands[0].UnixCommand), "expected Unix command")
	pressClick(tr("nodes.pairing.mode_tsnet"), nil)
	t2Assert(t, s.nodes.pairMode == 2, "expected tsnet mode")
	t2Assert(t, hub.rev.Peek() == revBefore, "tsnet mode switch must not bump window hub rev")

	// 3. Swallowed-click race regression: concurrent background notifyAsync while holding mouse inside modal.
	pressClick(tr("nodes.pairing.mode_cli"), nil)
	t2Assert(t, s.nodes.pairMode == 0, "expected return to CLI mode")
	pressClick(tr("nodes.pairing.mode_install"), func() {
		s.notifyAsync()
		tt.Advance(20 * time.Millisecond)
	})
	t2Assert(t, s.nodes.pairMode == 1 && tt.HasText(cands[0].UnixCommand), "concurrent notifyAsync during modal segment press must not swallow click")

	// 3b. Switching network candidate updates truncated trigger tooltip dynamically (not stale initial LAN snapshot).
	netLbl := tr("nodes.pairing.network_label")
	oldCand := tr("common.lan") + " · " + cands[0].Host
	nextCand := tr("nodes.pairing.net.mdns") + " · " + cands[1].Host
	rlSelectOption(t, tt, netLbl, nextCand)
	advanceFrames(20)
	t2Assert(t, s.nodes.pairCandidateIdx == 1 && tt.HasText(cands[1].UnixCommand), "expected mDNS candidate command")
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	advanceFrames(10)
	tt.MoveTo(requireRole(t, tt, ui.RolePopUpButton, netLbl).Bounds.Center())
	advanceFrames(45)
	t2Assert(t, !tt.HasText(oldCand), "truncated picker tooltip must not display stale candidate %q", oldCand)

	// 3c. Dragging press outside the window and releasing must not leak hub.pressHeld.
	winR, ok := tt.Find("Windows")
	t2Assert(t, ok, "missing Windows segment")
	winPt := winR.Center()
	tt.MoveTo(winPt)
	tt.PressButton(winPt, 0, 1)
	tt.Advance(20 * time.Millisecond)
	outsidePt := ui.Point{X: -5, Y: winPt.Y}
	tt.MoveTo(outsidePt)
	tt.ReleaseButton(outsidePt, 0)
	tt.MoveTo(winPt)
	advanceFrames(10)
	t2Assert(t, !hub.isPressHeld(), "releasing press outside window must clear pressHeld")

	// 4. Tactile modal buttons (e.g. Close) also guard against concurrent notifyAsync via OnPress.
	pressClick(tr("common.close"), func() {
		s.notifyAsync()
		tt.Advance(20 * time.Millisecond)
	})
	t2Assert(t, !s.nodes.addOpen, "concurrent notifyAsync during modal Close press must not swallow click")

	// 5. Real theme change must produce a fresh *ui.Theme pointer so mygo Themed repaints.
	prev := secondTheme
	s.themeMode = core.ThemeDark
	if prev.Dark {
		s.themeMode = core.ThemeLight
	}
	s.notify()
	advanceFrames(4)
	t2Assert(t, secondTheme != prev, "expected theme change to allocate a new *ui.Theme pointer")
}
