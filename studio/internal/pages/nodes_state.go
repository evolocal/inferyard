package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

type nodeViewState struct {
	switcherOpen                bool
	checking                    map[string]bool
	checkAllBusy                bool
	configOpen                  bool
	configNodeID                string
	configNameDraft             string
	configWorkspaceDraft        string
	configCleanConfirm          bool
	removeOpen                  bool
	removeTargetID              string
	removeCleanCache            bool
	addDirOpen                  bool
	addDirNodeID                string
	addDirDraft                 string
	hwExpanded                  bool
	remoteModelSource           string
	remoteCustomURL             string
	remoteModelDetails          string
	remoteEngineDetails         string
	remoteEngineUpgradeExplicit bool
	remoteEngineUpgradePath     string
	remoteEngineSelection       downloadsUIState
	remoteStarterSelected       map[string]int
	downloadRequests            map[string]map[string]core.NodeDownloadStartRequest
	engineUpdateTargets         map[string]map[string]string
	engineUpdates               map[string]core.EngineUpdatesStatus
	engineUpdatesChecking       map[string]bool
	checkEngineUpdatesFn        func(context.Context, string) (core.EngineUpdatesStatus, *core.ApiError)
	updateEngineFn              func(context.Context, string, string) (core.RemoteDownloadTask, *core.ApiError)
	renameNodeFn                func(string, string) (core.NodeRecord, *core.ApiError)
	probeNodeFn                 func(context.Context, string) (core.NodeProbeResult, *core.ApiError)
	probeAllNodesFn             func(context.Context) ([]core.NodeProbeResult, *core.ApiError)
	removeNodeFn                func(string, core.NodeRemoveOptions) *core.ApiError
	addModelRootFn              func(context.Context, string, string) (core.NodeModelRoots, *core.ApiError)
	removeModelRootFn           func(context.Context, string, string) (core.NodeModelRoots, *core.ApiError)
	setWorkspaceFn              func(context.Context, string, string) (core.NodeModelRoots, *core.ApiError)
	startDownloadFn             func(context.Context, string, core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError)
	cancelDownloadFn            func(context.Context, string, string) (core.RemoteDownloadTask, *core.ApiError)
	deleteAssetFn               func(context.Context, string, string, string) *core.ApiError
	refreshNodeAssetsFn         func(context.Context, string) (core.AssetsState, *core.ApiError)
	scheduleNodeProbeFn         func(func())

	snapshots                 []core.NodeSnapshot
	activeID                  string
	tunnels                   []remote.TunnelInfo
	tunnelsOpen               bool
	addOpen                   bool
	pairMode                  int
	pairOS                    int
	pairCandidateIdx          int
	pairing                   *remote.PairingSession
	pairingRequests           []remote.PairingRequest
	pairingErr                *core.ApiError
	pairingSeq                uint64
	pairingLoading            bool
	remoteReportExclusivities map[string]string
	remoteReportExclLoading   map[string]bool
	copiedCommand             string
	copiedUntil               time.Time
	approveRequestID          string
	approveDisplayName        string
	catalog                   []core.EngineFamilyCatalog
	catalogNodeID             string
	unifiedReports            []core.UnifiedReportSummary
	reportsLoaded             bool
	comparePickerOpen         bool
	compareOpen               bool
	compareLoading            bool
	compareLeftRef            string
	compareRightRef           string
	comparison                *core.ReportComparison
	compareErr                *core.ApiError
	cleanNodeConfirm          bool
	cleanCacheConfirm         bool
	logOpen                   bool
	logReqSeq                 uint64
	logTitle                  string
	logText                   string
	serviceFormOpen           bool
	serviceModel              string
	serviceEngine             string
	serviceContext            string
	servicePort               string
	benchmarkFormOpen         bool
	benchmarkConfigs          string
	reportSyncOpen            bool
	reportSyncNodeID          string
	reportSyncID              string
	recentServices            map[string][]core.ServicePreset
	setActiveNodeFn           func(string) *core.ApiError
	decidePairingFn           func(remote.PairingDecision) (core.NodeRecord, *core.ApiError)
	startPairingFn            func(context.Context, remote.PairingSessionOptions) (remote.PairingSession, *core.ApiError)
	startServiceFn            func(context.Context, string, core.NodeServiceStartRequest) (core.EngineState, *core.ApiError)
	upgradeNodeFn             func(context.Context, string) (core.NodeRecord, *core.ApiError)
	startTargetServiceFn      func(context.Context, string, core.StandaloneStartRequest) (core.EngineState, *core.ApiError)
	stopTargetServiceFn       func(context.Context, string, string) (core.EngineState, *core.ApiError)
	startCandidateBenchmarkFn func(context.Context, string, core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError)
	startContextSpeedFn       func(context.Context, string, core.StartContextSpeedRequest) (core.RunTask, *core.ApiError)
	cancelBenchmarkFn         func(context.Context, string, string) (core.RunTask, *core.ApiError)
	nodeRunDetailFn           func(string, string) (core.RunTaskDetail, *core.ApiError)
	readContextSpeedFn        func(context.Context, string, string) (inferyard.ContextSpeedResult, *core.ApiError)
	startBenchmarkFn          func(context.Context, string, core.NodeBenchmarkStartRequest) ([]core.RunTask, *core.ApiError)
	syncReportFn              func(context.Context, string, string) (core.UnifiedReportSummary, *core.ApiError)
	fetchRemoteServiceLogs    func(string, string) (string, *core.ApiError)
	openTunnelFn              func(context.Context, remote.OpenTunnelRequest) (remote.TunnelInfo, *core.ApiError)
	closeTunnelFn             func(string) *core.ApiError
	compareReportsFn          func(string, string) (*core.ReportComparison, *core.ApiError)
	resumeRemoteFn            func(context.Context, string, string) ([]core.RunTask, *core.ApiError)
	rerunRemoteFn             func(context.Context, string, string) ([]core.RunTask, *core.ApiError)
	cleanNodeFn               func(context.Context, string) (core.WorkspaceCleanupResult, *core.ApiError)
	cleanReportCacheFn        func(...string) (core.WorkspaceCleanupResult, *core.ApiError)
}

func remoteReportReferenceParts(reference string) (string, string, bool) {
	rest, ok := strings.CutPrefix(reference, "remote://")
	if !ok {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func localReportSummaries(reports []core.UnifiedReportSummary) []core.ReportSummary {
	out := make([]core.ReportSummary, 0, len(reports))
	for _, report := range reports {
		if !report.IsRemote {
			out = append(out, report.ReportSummary)
		}
	}
	return out
}

func (s *viewState) reportSummaries() []core.UnifiedReportSummary {
	if s.nodes.reportsLoaded {
		return s.nodes.unifiedReports
	}
	out := make([]core.UnifiedReportSummary, 0, len(s.reports))
	for _, report := range s.reports {
		out = append(out, core.UnifiedReportSummary{
			ReportSummary: report, ReportRef: report.ReportId,
			NodeID: core.LocalNodeID, NodeName: core.LocalNodeID, SourceOnline: true,
		})
	}
	return out
}

func (s *viewState) activeNode() core.NodeSnapshot {
	if s.nodes.activeID != "" {
		if node, ok := s.findNode(s.nodes.activeID); ok {
			return node
		}
	}
	node, _ := s.findNode(core.LocalNodeID)
	return node
}

func (s *viewState) findNode(nodeID string) (core.NodeSnapshot, bool) {
	for _, node := range s.nodes.snapshots {
		if node.Record.NodeID == nodeID {
			return node, true
		}
	}
	if nodeID == core.LocalNodeID {
		return core.NodeSnapshot{
			Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID, Transport: core.NodeTransportLocal},
			Online: true, DeviceSnapshot: s.device, Services: s.managedServices,
		}, true
	}
	return core.NodeSnapshot{}, false
}

func (s *viewState) remoteView() bool { return s.activeNode().Record.NodeID != core.LocalNodeID }

func nodeTargetPlatform(node core.NodeSnapshot) string {
	if platform := strings.TrimSpace(node.Record.Platform); platform != "" {
		return platform
	}
	if node.Record.OS != "" && node.Record.Arch != "" {
		return node.Record.OS + "/" + node.Record.Arch
	}
	return ""
}

func nodeAssetScan(node core.NodeSnapshot) inferyard.AssetScan {
	if parsed := node.AssetsSnapshot.Parsed; parsed != nil {
		return *parsed
	}
	scan, _ := inferyard.ParseAssetScan(node.AssetsSnapshot.Snapshot)
	return scan
}

func nodeModelRoot(node core.NodeSnapshot, scan inferyard.AssetScan) string {
	if node.Record.ModelsRoot != "" {
		return node.Record.ModelsRoot
	}
	for _, root := range scan.Roots {
		if root.Kind == "models" {
			return root.Path
		}
	}
	return ""
}

func activeNodeServiceCount(node core.NodeSnapshot) int {
	count := 0
	for _, service := range node.Services {
		if engineLocked(service.State) {
			count++
		}
	}
	return count
}

func activeNodeDownloadCount(node core.NodeSnapshot) int {
	count := 0
	for _, task := range node.Downloads {
		if !terminal(task.State) {
			count++
		}
	}
	return count
}

func (s *viewState) tunnelForService(nodeID, serviceID string) *remote.TunnelInfo {
	for i := range s.nodes.tunnels {
		if t := &s.nodes.tunnels[i]; t.NodeID == nodeID && t.ServiceID == serviceID {
			return t
		}
	}
	return nil
}

func (s *viewState) hasCachedRemoteReports() bool {
	return slices.ContainsFunc(s.nodes.unifiedReports, func(r core.UnifiedReportSummary) bool { return r.IsRemote })
}

func (s *viewState) resetReportCompare() {
	s.nodes.compareOpen, s.nodes.comparePickerOpen, s.nodes.compareLoading = false, false, false
	s.nodes.comparison, s.nodes.compareErr = nil, nil
	s.nodes.compareLeftRef, s.nodes.compareRightRef = "", ""
}

func (s *viewState) dropLocalUnifiedReports() {
	kept := s.nodes.unifiedReports[:0]
	for _, report := range s.nodes.unifiedReports {
		if report.IsRemote {
			kept = append(kept, report)
		}
	}
	s.nodes.unifiedReports = kept
}

func (s *viewState) syncCachedRemoteReportStates() {
	online := make(map[string]bool, len(s.nodes.snapshots))
	for _, node := range s.nodes.snapshots {
		online[node.Record.NodeID] = node.Online
	}
	for i := range s.nodes.unifiedReports {
		report := &s.nodes.unifiedReports[i]
		if !report.IsRemote {
			continue
		}
		report.SourceOnline = online[report.NodeID]
		if !report.SourceOnline {
			report.CanResume, report.CanRerun = false, false
		}
	}
}

func nodeWorkspacePlaceholder(node core.NodeSnapshot) string {
	return pick(nodeUsesWindowsPaths(node), `D:\InferYard`, "/data/inferyard")
}

func (s *viewState) renderNodeWorkspaceField(c *ui.Context, node core.NodeSnapshot) {
	t := tokens(c)
	current := strings.TrimSpace(node.Record.WorkspaceRoot)
	trimmed := strings.TrimSpace(s.nodes.configWorkspaceDraft)
	valid := nodeModelDirAbsolute(node, trimmed)
	validation := pick(trimmed != "" && !valid, tr(c, "nodes.lib.path_absolute"), "")
	canSave := node.Online && !s.busy && valid && trimmed != current
	save := func() {
		if canSave {
			s.saveNodeWorkspace(node, trimmed)
		}
	}
	ui.Column(c.Key("node-workspace-field")).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
		monoFieldWithSubmit(c, tr(c, "nodes.config.workspace_label"), tr(c, "nodes.config.workspace_desc"),
			nodeWorkspacePlaceholder(node), validation, &s.nodes.configWorkspaceDraft, save)
		dialogActionsRow(c, func() {
			outlineButton(c, tr(c, "nodes.config.workspace_save")).Disabled(!canSave).OnClick(save)
		})
	})
}

func (s *viewState) saveNodeWorkspace(node core.NodeSnapshot, dir string) {
	set := s.nodes.setWorkspaceFn
	if set == nil && s.service != nil {
		set = s.service.SetNodeWorkspace
	}
	if set == nil {
		return
	}
	nodeID := node.Record.NodeID
	s.performRemoteAction("set-remote-workspace", func() (string, *core.ApiError) {
		roots, err := set(s.nodeContext(), nodeID, dir)
		if err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			s.applyNodeStateSnapshot(nodeSnap)
			for i := range s.nodes.snapshots {
				if rec := &s.nodes.snapshots[i].Record; rec.NodeID == nodeID {
					rec.ModelsRoot, rec.ExtraModelsRoots, rec.WorkspaceRoot = roots.PrimaryRoot, roots.ExtraRoots, roots.WorkspaceRoot
				}
			}
			if s.nodes.configNodeID == nodeID {
				s.nodes.configWorkspaceDraft = roots.WorkspaceRoot
			}
		})
		return l10n.TRf("nodes.config.workspace_saved", "node", nodeDisplayName(node), "path", roots.WorkspaceRoot), nil
	})
}

func (s *viewState) sidebarTunnelRow(c *ui.Context) {
	tunnels := s.nodes.tunnels
	if len(tunnels) == 0 {
		return
	}
	label := trf(c, "nodes.tunnels.status", "count", len(tunnels))
	s.sidebarStatusRow(c, sidebarStatusSpec{
		key: "sidebar-tunnel-status", label: label, ariaLabel: label,
		badgeText: fmt.Sprintf("%d", len(tunnels)), kind: stateActive, highlight: true, progress: -1,
		leading: func() {
			components.Icon(c, remixicon.Link).Size(15, 15).TextColor(stateColor(c, stateActive)).Role(ui.RoleNone)
		},
		open: &s.nodes.tunnelsOpen,
		pop: func(close func()) {
			title := tr(c, "nodes.tunnels.title")
			vStack(c, tokens(c).Space.Rel.Tight, func() {
				heading(c, title, 3)
				verticalFadeScrollBleed(c, "sidebar-tunnels", 320, title, tokens(c).Card.Padding, func() {
					vStack(c, tokens(c).Space.Rel.Tight, func() {
						for _, tunnel := range tunnels {
							s.tunnelRow(c, tunnel)
						}
					})
				})
			})
		},
	})
}

func (s *viewState) tunnelRow(c *ui.Context, tunnel remote.TunnelInfo) {
	t := tokens(c)
	applyMaterial(c, ui.Row(c.Key("tunnel-"+tunnel.TunnelID)).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Control), materialSunken).Children(func() {
		vGrow(c, t.Space.Rel.Atomic, func() {
			truncTextMiddle(c, tunnel.NodeName+" · "+tunnel.ModelName, t.Type.Caption, 700, t.Color.FgPrimary, false)
			line := fmt.Sprintf(":%d → %s", tunnel.RemotePort, tunnel.LocalURL)
			truncText(c, line, t.Type.Caption, 400, t.Color.FgSecondary, true).TruncateMiddle().Selectable()
		})
		studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic), func() {
			outlineIconButton(c, remixicon.Copy, tr(c, "nodes.tunnels.copy")).Label(tr(c, "nodes.tunnels.copy") + " · " + tunnel.ModelName).
				OnClick(func() { s.copyTunnelEndpoint(c, tunnel.LocalURL) })
			outlineIconButton(c, remixicon.Unlink, tr(c, "nodes.tunnels.close")).Label(tr(c, "nodes.tunnels.close") + " · " + tunnel.ModelName).
				OnClick(func() { s.closeTunnel(tunnel.TunnelID) })
		})
	})
}

func (s *viewState) copyTunnelEndpoint(c *ui.Context, endpoint string) {
	s.copyToClipboardKeys(c, endpoint, "nodes.tunnels.copied", "nodes.tunnels.copy_failed")
}

func (s *viewState) remoteTunnelBar(c *ui.Context, nodeID, serviceID string, port int) {
	t := tokens(c)
	tunnel := s.tunnelForService(nodeID, serviceID)
	enabled := tunnel != nil
	before := enabled
	nodeOnline := true
	if node, ok := s.findNode(nodeID); ok {
		nodeOnline = node.Online
	}
	disabledReason := pick(!nodeOnline, tr(c, "nodes.remote.offline"), "")
	applyMaterial(c, ui.Column(c.Key("remote-tunnel-bar-"+nodeID+"-"+serviceID)).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).
		Radius(t.Radius.Inset).Transition(sizeHeightTransition(c)), materialSunken).Children(func() {
		labeledSwitchRowDisabled(c, tr(c, "nodes.tunnels.map_action"), tr(c, "nodes.tunnels.disabled_desc"), tr(c, "nodes.tunnels.map_action"), disabledReason, &enabled, !nodeOnline || s.busy)
		collapseReveal(c, "remote-tunnel-url-"+nodeID+"-"+serviceID, tunnel != nil, 0, func() {
			applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
				Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Radius(t.Radius.Control), materialControl).Children(func() {
				truncText(c, tunnel.LocalURL, t.Type.Caption, 400, t.Color.FgPrimary, true).Grow(1).TruncateMiddle().Selectable()
				outlineIconButton(c, remixicon.Copy, tr(c, "nodes.tunnels.copy")).OnClick(func() { s.copyTunnelEndpoint(c, tunnel.LocalURL) })
			})
		})
	})
	if enabled == before {
		return
	}
	if enabled {
		for _, node := range s.nodes.snapshots {
			if node.Record.NodeID != nodeID {
				continue
			}
			for _, service := range node.Services {
				if service.ServiceID == serviceID {
					s.openServiceTunnel(node, service)
					return
				}
			}
		}
		return
	}
	if tunnel != nil {
		s.closeTunnel(tunnel.TunnelID)
	}
	_ = port
}
