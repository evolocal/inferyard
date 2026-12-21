package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

// Node state & snapshot management.
type nodeViewState struct {
	switcherOpen, checkAllBusy, configOpen, configCleanConfirm, removeOpen, removeCleanCache bool
	addDirOpen, hwExpanded, remoteEngineUpgradeExplicit, tunnelsOpen, addOpen                bool
	pairingLoading, reportsLoaded, comparePickerOpen, compareOpen, compareLoading            bool
	cleanNodeConfirm, cleanCacheConfirm, logOpen, reportSyncOpen                             bool
	pairMode, pairOS, pairCandidateIdx                                                       int
	pairingSeq, logReqSeq                                                                    uint64
	configNodeID, configNameDraft, configWorkspaceDraft, removeTargetID                      string
	addDirNodeID, addDirDraft, remoteModelSource, remoteCustomURL                            string
	remoteModelDetails, remoteEngineDetails, remoteEngineUpgradePath, activeID               string
	copiedCommand, approveRequestID, approveDisplayName, catalogNodeID                       string
	compareLeftRef, compareRightRef, logTitle, logText                                       string
	copiedUntil                                                                              time.Time
	remoteEngineSelection                                                                    downloadsUIState
	checking, engineUpdatesChecking, remoteReportExclLoading                                 map[string]bool
	remoteReportExclusivities                                                                map[string]string
	downloadRequests                                                                         map[string]map[string]core.NodeDownloadStartRequest
	engineUpdateTargets                                                                      map[string]map[string]string
	engineUpdates                                                                            map[string]core.EngineUpdatesStatus
	recentServices                                                                           map[string][]core.ServicePreset
	snapshots                                                                                []core.NodeSnapshot
	tunnels                                                                                  []remote.TunnelInfo
	pairing                                                                                  *remote.PairingSession
	pairingRequests                                                                          []remote.PairingRequest
	pairingErr, compareErr                                                                   *core.ApiError
	catalog                                                                                  []core.EngineFamilyCatalog
	unifiedReports                                                                           []core.UnifiedReportSummary
	comparison                                                                               *core.ReportComparison
	checkEngineUpdatesFn                                                                     func(context.Context, string) (core.EngineUpdatesStatus, *core.ApiError)
	updateEngineFn, cancelDownloadFn                                                         func(context.Context, string, string) (core.RemoteDownloadTask, *core.ApiError)
	renameNodeFn                                                                             func(string, string) (core.NodeRecord, *core.ApiError)
	probeNodeFn                                                                              func(context.Context, string) (core.NodeProbeResult, *core.ApiError)
	probeAllNodesFn                                                                          func(context.Context) ([]core.NodeProbeResult, *core.ApiError)
	removeNodeFn                                                                             func(string, core.NodeRemoveOptions) *core.ApiError
	addModelRootFn, removeModelRootFn, setWorkspaceFn                                        func(context.Context, string, string) (core.NodeModelRoots, *core.ApiError)
	startDownloadFn                                                                          func(context.Context, string, core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError)
	deleteAssetFn                                                                            func(context.Context, string, string, string) *core.ApiError
	refreshNodeAssetsFn                                                                      func(context.Context, string) (core.AssetsState, *core.ApiError)
	scheduleNodeProbeFn                                                                      func(func())
	setActiveNodeFn, closeTunnelFn                                                           func(string) *core.ApiError
	decidePairingFn                                                                          func(remote.PairingDecision) (core.NodeRecord, *core.ApiError)
	startPairingFn                                                                           func(context.Context, remote.PairingSessionOptions) (remote.PairingSession, *core.ApiError)
	upgradeNodeFn                                                                            func(context.Context, string) (core.NodeRecord, *core.ApiError)
	startTargetServiceFn                                                                     func(context.Context, string, core.StandaloneStartRequest) (core.EngineState, *core.ApiError)
	stopTargetServiceFn                                                                      func(context.Context, string, string) (core.EngineState, *core.ApiError)
	startCandidateBenchmarkFn                                                                func(context.Context, string, core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError)
	startContextSpeedFn                                                                      func(context.Context, string, core.StartContextSpeedRequest) (core.RunTask, *core.ApiError)
	cancelBenchmarkFn                                                                        func(context.Context, string, string) (core.RunTask, *core.ApiError)
	nodeRunDetailFn                                                                          func(string, string) (core.RunTaskDetail, *core.ApiError)
	readContextSpeedFn                                                                       func(context.Context, string, string) (inferyard.ContextSpeedResult, *core.ApiError)
	fetchRemoteServiceLogs                                                                   func(string, string) (string, *core.ApiError)
	openTunnelFn                                                                             func(context.Context, remote.OpenTunnelRequest) (remote.TunnelInfo, *core.ApiError)
	compareReportsFn                                                                         func(string, string) (*core.ReportComparison, *core.ApiError)
	resumeRemoteFn, rerunRemoteFn                                                            func(context.Context, string, string) ([]core.RunTask, *core.ApiError)
	cleanNodeFn                                                                              func(context.Context, string) (core.WorkspaceCleanupResult, *core.ApiError)
	cleanReportCacheFn                                                                       func(...string) (core.WorkspaceCleanupResult, *core.ApiError)
}
type nodeStateSnapshot struct {
	valid, hasNodeState, hasCatalog, hasReports bool
	selectionNode, activeID, catalogNodeID      string
	selectionGen                                uint64
	snapshots                                   []core.NodeSnapshot
	recentServices                              map[string][]core.ServicePreset
	tunnels                                     []remote.TunnelInfo
	gateway                                     core.GatewayStatus
	pairingRequests                             []remote.PairingRequest
	pairing                                     *remote.PairingSession
	catalog                                     []core.EngineFamilyCatalog
	unifiedReports                              []core.UnifiedReportSummary
}

func remoteReportReferenceParts(ref string) (string, string, bool) {
	if rest, ok := strings.CutPrefix(ref, "remote://"); ok {
		if a, b, sep := strings.Cut(rest, "/"); sep && a != "" && b != "" && !strings.Contains(b, "/") {
			return a, b, true
		}
	}
	return "", "", false
}
func localReportSummaries(reports []core.UnifiedReportSummary) []core.ReportSummary {
	return mapTo(keepWhere(reports, func(r core.UnifiedReportSummary) bool { return !r.IsRemote }), func(r core.UnifiedReportSummary) core.ReportSummary { return r.ReportSummary })
}
func (s *viewState) reportSummaries() []core.UnifiedReportSummary {
	if s.nodes.reportsLoaded {
		return s.nodes.unifiedReports
	}
	return mapTo(s.reports, func(r core.ReportSummary) core.UnifiedReportSummary {
		return core.UnifiedReportSummary{ReportSummary: r, ReportRef: r.ReportId, NodeID: core.LocalNodeID, NodeName: core.LocalNodeID, SourceOnline: true}
	})
}
func (s *viewState) findNode(nodeID string) (core.NodeSnapshot, bool) {
	if n, ok := findOne(s.nodes.snapshots, func(n core.NodeSnapshot) bool { return n.Record.NodeID == nodeID }); ok {
		return n, true
	}
	if nodeID == core.LocalNodeID {
		return core.NodeSnapshot{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID, Transport: core.NodeTransportLocal}, Online: true, DeviceSnapshot: s.device, Services: s.managedServices}, true
	}
	return core.NodeSnapshot{}, false
}
func (s *viewState) activeNode() core.NodeSnapshot {
	if n, ok := s.findNode(s.nodes.activeID); s.nodes.activeID != "" && ok {
		return n
	}
	n, _ := s.findNode(core.LocalNodeID)
	return n
}
func (s *viewState) remoteView() bool { return s.activeNode().Record.NodeID != core.LocalNodeID }
func nodeTargetPlatform(node core.NodeSnapshot) string {
	return cmp.Or(trim(node.Record.Platform), pick(node.Record.OS != "" && node.Record.Arch != "", node.Record.OS+"/"+node.Record.Arch, ""))
}
func nodeAssetScan(node core.NodeSnapshot) inferyard.AssetScan {
	if parsed, err := node.AssetsSnapshot.AssetScan(); err == nil && parsed != nil {
		return *parsed
	}
	return inferyard.AssetScan{}
}
func (s *viewState) tunnelForService(nodeID, serviceID string) *remote.TunnelInfo {
	if i := slices.IndexFunc(s.nodes.tunnels, func(t remote.TunnelInfo) bool { return t.NodeID == nodeID && t.ServiceID == serviceID }); i >= 0 {
		return &s.nodes.tunnels[i]
	}
	return nil
}
func (s *viewState) hasCachedRemoteReports() bool {
	return slices.ContainsFunc(s.nodes.unifiedReports, func(r core.UnifiedReportSummary) bool { return r.IsRemote })
}
func (s *viewState) resetReportCompare() {
	s.nodes.compareOpen, s.nodes.comparePickerOpen, s.nodes.compareLoading, s.nodes.comparison, s.nodes.compareErr, s.nodes.compareLeftRef, s.nodes.compareRightRef = false, false, false, nil, nil, "", ""
}
func (s *viewState) dropLocalUnifiedReports() {
	s.nodes.unifiedReports = slices.DeleteFunc(s.nodes.unifiedReports, func(r core.UnifiedReportSummary) bool { return !r.IsRemote })
}
func (s *viewState) syncCachedRemoteReportStates() {
	online := make(map[string]bool, len(s.nodes.snapshots))
	for _, n := range s.nodes.snapshots {
		online[n.Record.NodeID] = n.Online
	}
	for i := range s.nodes.unifiedReports {
		if r := &s.nodes.unifiedReports[i]; r.IsRemote {
			r.SourceOnline = online[r.NodeID]
			callIf(!r.SourceOnline, func() { r.CanResume, r.CanRerun = false, false })
		}
	}
}
func nodeJobEventTerminal(raw json.RawMessage) bool {
	var p struct {
		Job struct {
			State string `json:"state"`
		} `json:"job"`
		State string `json:"state"`
	}
	return json.Unmarshal(raw, &p) == nil && terminal(cmp.Or(trim(p.Job.State), trim(p.State)))
}
func nodeJobEventProgressOnly(raw json.RawMessage) bool {
	var f map[string]json.RawMessage
	if json.Unmarshal(raw, &f) != nil {
		return false
	}
	_, hasP := f["progress"]
	_, hasJ := f["job"]
	return hasP && !hasJ
}
func nodeEventsPlan(events []core.Event) (syncNodes, syncReports, openAdd, clearRemoteExcl bool) {
	for _, ev := range events {
		switch ev.Type {
		case "node.pairing_requested":
			openAdd, syncNodes = true, true
		case "remote_report.imported":
			syncNodes, syncReports, clearRemoteExcl = true, true, true
		case "node.job.updated":
			syncNodes, syncReports = true, syncReports || nodeJobEventTerminal(ev.Data)
		default:
			syncNodes = syncNodes || strings.HasPrefix(ev.Type, "node.")
		}
	}
	return
}
func (s *viewState) captureNodeStateSnapshot(includeReports bool) nodeStateSnapshot {
	if s.service == nil {
		return nodeStateSnapshot{}
	}
	selNode, selGen := s.selectionForRead()
	return s.captureNodeStateSnapshotFor(includeReports, selNode, selGen)
}
func (s *viewState) captureNodeStateSnapshotFor(includeReports bool, selNode string, selGen uint64) nodeStateSnapshot {
	if s.service == nil {
		return nodeStateSnapshot{}
	}
	target, snapshots := core.CanonicalNodeID(selNode), s.service.Nodes()
	recent := make(map[string][]core.ServicePreset, len(snapshots))
	for _, sn := range snapshots {
		callIf(sn.Record.NodeID != "" && sn.Record.NodeID != core.LocalNodeID, func() { recent[sn.Record.NodeID] = s.service.RecentNodeServices(sn.Record.NodeID) })
	}
	out := nodeStateSnapshot{valid: true, hasNodeState: true, selectionNode: target, selectionGen: selGen, snapshots: snapshots, recentServices: recent, activeID: target, tunnels: s.service.Tunnels(), gateway: s.service.GatewayStatus(), pairingRequests: s.service.PendingPairingRequests()}
	if session, ok := s.service.ActiveNodePairing(); ok {
		out.pairing = &session
	}
	if cat, err := s.service.EngineCatalogForNode(target); target != core.LocalNodeID && err == nil {
		out.catalogNodeID, out.catalog, out.hasCatalog = target, cat, true
	}
	if includeReports {
		if reps, err := s.service.AllReports(); err == nil {
			out.unifiedReports, out.hasReports = reps, true
		}
	}
	return out
}
func (s *viewState) captureUnifiedReportsSnapshot() nodeStateSnapshot {
	if s.service != nil {
		if reps, err := s.service.AllReports(); err == nil {
			return nodeStateSnapshot{valid: true, hasReports: true, unifiedReports: reps}
		}
	}
	return nodeStateSnapshot{}
}
func (s *viewState) applyNodeStateSnapshot(snap nodeStateSnapshot) {
	if !snap.valid {
		return
	}
	if snap.hasNodeState {
		prevSnap, hadPrev := s.findNode(s.requestedNodeID())
		s.nodes.snapshots, s.nodes.recentServices, s.nodes.tunnels, s.gatewayStatus, s.nodes.pairingRequests, s.nodes.pairing = snap.snapshots, snap.recentServices, snap.tunnels, snap.gateway, snap.pairingRequests, snap.pairing
		guardActive, guardGen := s.runtimeRead.guard.CurrentSelection()
		if guardGen == 0 {
			s.nodes.activeID = snap.activeID
			callIf(snap.hasCatalog, func() { s.nodes.catalog, s.nodes.catalogNodeID = snap.catalog, snap.catalogNodeID })
		} else {
			callIf(snap.selectionGen > 0 && s.runtimeRead.guard.Matches(snap.selectionNode, snap.selectionGen), func() {
				s.nodes.activeID = guardActive
				callIf(snap.hasCatalog && snap.catalogNodeID == guardActive, func() { s.nodes.catalog, s.nodes.catalogNodeID = snap.catalog, snap.catalogNodeID })
			})
			if curActive := s.requestedNodeID(); curActive != core.LocalNodeID && !slices.ContainsFunc(snap.snapshots, func(n core.NodeSnapshot) bool { return n.Record.NodeID == curActive }) {
				removed := s.service == nil
				callIf(s.service != nil, func() { _, err := s.service.Node(curActive); removed = err != nil })
				if removed {
					callIf(s.service != nil, func() { _ = s.service.SetActiveViewNodeID(core.LocalNodeID) })
					gen := s.runtimeRead.guard.Switch(core.LocalNodeID)
					s.nodes.activeID = core.LocalNodeID
					s.resetTargetTransientSelections()
					if api := s.nodeReadAPI(); api != nil {
						if !s.isHeadlessView() {
							go s.refreshRuntimeForNodeSerialized(core.LocalNodeID, gen)
						} else if rt, cur, err := api.ReadNodeRuntime(core.LocalNodeID); err == nil {
							s.runtimeRead.guard.CommitSnapshot(core.LocalNodeID, gen, rt, cur)
						}
					}
				} else if hadPrev && prevSnap.Record.NodeID == curActive {
					s.nodes.snapshots = append(slices.Clone(snap.snapshots), prevSnap)
				}
			}
		}
		w := s.ensureSpeedWorkspace()
		out := keepWhere(w.history, func(item *speedTask) bool { return item != nil && item.nodeID == "" })
		for _, sn := range s.nodes.snapshots {
			for _, job := range sn.Jobs {
				if sn.Record.NodeID != "" && sn.Record.NodeID != core.LocalNodeID && job.Task.Kind == "context_speed" && job.Task.ContextSpeed != nil {
					r := speedFromTask(job.Task)
					r.nodeID = sn.Record.NodeID
					callIf(w.current != nil && w.current.nodeID == r.nodeID && w.current.id == r.id, func() { preserveSpeedResult(w.current, r); w.current = r })
					out = append(out, r)
				}
			}
		}
		w.history = out
	}
	callIf(snap.hasReports, func() { s.nodes.unifiedReports, s.nodes.reportsLoaded = snap.unifiedReports, true })
	callIf(snap.hasNodeState || snap.hasReports, s.syncCachedRemoteReportStates)
}
func (s *viewState) syncNodeStateFromBG(includeReports bool) {
	snap := s.captureNodeStateSnapshot(includeReports)
	callIf(s.ctx == nil || s.ctx.Err() == nil, func() { s.updateView(func() { s.applyNodeStateSnapshot(snap) }) })
}

// Node runtime operations, pairing, tunnels & remote actions.
func (s *viewState) syncNodeState() { s.applyNodeStateSnapshot(s.captureNodeStateSnapshot(false)) }
func (s *viewState) nodeContext() context.Context {
	return pick(s.ctx != nil, s.ctx, context.Background())
}
func (s *viewState) currentTime() time.Time   { return time.Now() }
func (s *viewState) isHeadlessNodeView() bool { return s.win == nil && s.updateWindow == nil }
func (s *viewState) performRemoteAction(action string, fn func() (string, *core.ApiError)) {
	s.workAsForNode(action, "", fn)
}
func setNestedMap[K1, K2 comparable, V any](m *map[K1]map[K2]V, k1 K1, k2 K2, v V) {
	callIf(*m == nil, func() { *m = map[K1]map[K2]V{} })
	callIf((*m)[k1] == nil, func() { (*m)[k1] = map[K2]V{} })
	(*m)[k1][k2] = v
}
func (s *viewState) updateNodeSnap(id string, fn func(*core.NodeSnapshot)) {
	for i := range s.nodes.snapshots {
		callIf(s.nodes.snapshots[i].Record.NodeID == id, func() { fn(&s.nodes.snapshots[i]) })
	}
}
func (s *viewState) runSyncOrAsyncNodeOp(action string, call func() *core.ApiError) {
	if s.isHeadlessNodeView() {
		if err := call(); err != nil {
			s.failure, s.failurePage = err, s.selected
		} else {
			s.syncNodeState()
		}
		return
	}
	s.workAs(action, func() (string, *core.ApiError) {
		err := call()
		callIf(err == nil, func() { s.applyNodeSnapUI(false, nil) })
		return "", err
	})
}
func (s *viewState) selectViewNode(nodeID string) {
	fn := s.nodes.setActiveNodeFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.SetActiveViewNodeID })
	if nodeID == "" || nodeID == s.nodes.activeID || fn == nil {
		return
	}
	if err := fn(nodeID); err != nil {
		s.failure, s.failurePage = err, s.selected
		return
	}
	s.nodes.activeID = nodeID
	s.recordFeedbackEventForNode(nodeID, "node.switched", pick(core.CanonicalNodeID(nodeID) == core.LocalNodeID, "local", "remote"))
	s.resetTargetTransientSelections()
	if s.service == nil {
		return
	}
	if s.isHeadlessNodeView() {
		s.syncNodeState()
		return
	}
	go s.applyNodeSnapUI(false, nil)
}
func (s *viewState) openAddNodeDialog() {
	s.nodes.addOpen, s.nodes.pairingErr = true, nil
	if s.service != nil {
		if session, ok := s.service.ActiveNodePairing(); ok {
			s.nodes.pairing = &session
			return
		}
	}
	callIf(s.service != nil || s.nodes.startPairingFn != nil, s.refreshNodePairing)
}
func (s *viewState) refreshNodePairing() {
	s.nodes.pairingErr = nil
	start := s.nodes.startPairingFn
	callIf(start == nil && s.service != nil, func() { start = s.service.StartNodePairing })
	if start == nil {
		return
	}
	hasCached, source, proxy := s.settingsLoaded || s.settings.Effective.DownloadSource != "", s.settings.Effective.DownloadSource, emptyText(s.settings.Effective.DownloadProxy)
	load := func(ctx context.Context, svc *core.Service) (remote.PairingSession, *core.ApiError) {
		callIf(!hasCached && svc != nil, func() {
			eff := svc.Settings().Effective
			source, proxy = eff.DownloadSource, emptyText(eff.DownloadProxy)
		})
		return start(ctx, remote.PairingSessionOptions{DownloadSource: source, DownloadProxy: proxy})
	}
	apply := func(session remote.PairingSession, err *core.ApiError) {
		setIf(&s.nodes.pairingErr, err != nil, err)
		callIf(err == nil, func() { s.nodes.pairing, s.nodes.pairCandidateIdx = &session, 0 })
	}
	if s.isHeadlessNodeView() {
		apply(load(s.nodeContext(), s.service))
		return
	}
	ctx, svc := s.nodeContext(), s.service
	s.nodes.pairingSeq++
	seq := s.nodes.pairingSeq
	s.nodes.pairingLoading = true
	go func() {
		session, err := load(ctx, svc)
		s.updateViewIfActive(func() {
			callIf(s.nodes.pairingSeq == seq, func() { s.nodes.pairingLoading = false; apply(session, err) })
		})
	}()
}
func (s *viewState) submitPairingDecision(request remote.PairingRequest, option remote.PairingOption) {
	decide := s.nodes.decidePairingFn
	callIf(decide == nil && s.service != nil, func() { decide = s.service.DecideNodePairing })
	if decide == nil {
		return
	}
	decision := remote.PairingDecision{RequestID: request.RequestID, Option: option, DisplayName: pick(s.nodes.approveRequestID == request.RequestID && trim(s.nodes.approveDisplayName) != "", trim(s.nodes.approveDisplayName), request.Hostname)}
	clear := func() {
		s.nodes.pairingRequests, s.nodes.approveRequestID, s.nodes.approveDisplayName, s.nodes.addOpen = nil, "", "", false
	}
	if s.isHeadlessNodeView() {
		if record, err := decide(decision); option != remote.PairingReject && err != nil {
			s.nodes.pairingErr = err
		} else {
			clear()
			callIf(option != remote.PairingReject, func() { s.selectViewNode(record.NodeID) })
		}
		return
	}
	setActive := s.nodes.setActiveNodeFn
	callIf(setActive == nil && s.service != nil, func() { setActive = s.service.SetActiveViewNodeID })
	s.workAs("decide-node-pairing", func() (string, *core.ApiError) {
		record, err := decide(decision)
		if option != remote.PairingReject && err != nil {
			s.updateViewIfActive(func() { s.nodes.pairingErr = err })
			return "", nil
		}
		var switchErr *core.ApiError
		callIf(option != remote.PairingReject && record.NodeID != "" && setActive != nil, func() { switchErr = setActive(record.NodeID) })
		s.applyNodeSnapUI(false, func() {
			clear()
			callIf(option != remote.PairingReject && record.NodeID != "" && switchErr == nil, func() { s.nodes.activeID = record.NodeID; s.resetTargetTransientSelections() })
		})
		return "", switchErr
	})
}
func (s *viewState) openServiceTunnel(node core.NodeSnapshot, service core.EngineState) {
	open := s.nodes.openTunnelFn
	callIf(open == nil && s.service != nil, func() { open = s.service.OpenNodeTunnel })
	callIf(service.Port >= 1 && open != nil, func() {
		req := remote.OpenTunnelRequest{NodeID: node.Record.NodeID, NodeName: node.Record.DisplayName, ServiceID: service.ServiceID, ModelName: s.serviceModelTitle(service), EngineName: serviceEngineTitle(service), RemotePort: service.Port}
		ctx := pick(s.isHeadlessNodeView(), s.ctx, s.nodeContext())
		s.runSyncOrAsyncNodeOp("open-node-tunnel", func() *core.ApiError { _, err := open(ctx, req); return err })
	})
}
func (s *viewState) closeTunnel(tunnelID string) {
	fn := s.nodes.closeTunnelFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.CloseNodeTunnel })
	callIf(fn != nil, func() { s.runSyncOrAsyncNodeOp("close-node-tunnel", func() *core.ApiError { return fn(tunnelID) }) })
}
func (s *viewState) checkNode(nodeID string) { s.probeNodes(nodeID, false) }
func (s *viewState) probeNodes(nodeID string, rescan bool) {
	if s.busy || s.nodes.checkAllBusy || (nodeID == "" && len(s.nodes.checking) != 0) || s.nodeChecking(nodeID) {
		return
	}
	probe, probeAll, refreshAssets := s.nodes.probeNodeFn, s.nodes.probeAllNodesFn, s.nodes.refreshNodeAssetsFn
	callIf(s.service != nil && probe == nil, func() { probe = s.service.ProbeNode })
	callIf(s.service != nil && probeAll == nil, func() { probeAll = s.service.ProbeAllNodes })
	if (nodeID == "" && probeAll == nil) || (nodeID != "" && probe == nil) {
		return
	}
	setIf(&s.nodes.checkAllBusy, nodeID == "", true)
	callIf(nodeID != "", func() { setMap(&s.nodes.checking, nodeID, true) })
	node, _ := s.findNode(nodeID)
	run := func() (string, *core.ApiError) {
		defer s.applyNodeSnapUI(false, func() {
			s.nodes.checkAllBusy = false
			delete(s.nodes.checking, nodeID)
			s.syncCachedRemoteReportStates()
		})
		if nodeID == "" {
			results, err := probeAll(s.nodeContext())
			if err != nil {
				return "", err
			}
			online, total := countWhere(results, func(r core.NodeProbeResult) bool { return r.Online }), len(results)
			callIf(!slices.ContainsFunc(results, func(r core.NodeProbeResult) bool { return r.NodeID == core.LocalNodeID }), func() {
				total, online = total+1, online+1
				callIf(probe != nil, func() { _, _ = probe(s.nodeContext(), core.LocalNodeID) })
			})
			return l10n.TRf("nodes.popover.checked_all", "online", online, "total", total), nil
		}
		res, err := probe(s.nodeContext(), nodeID)
		if err != nil {
			return "", err
		}
		name := nodeDisplayName(node)
		if !res.Online {
			return l10n.TRf("nodes.toast.offline", "node", name), nil
		}
		if rescan {
			if refreshAssets != nil {
				if _, err := refreshAssets(s.nodeContext(), nodeID); err != nil {
					return "", err
				}
			} else if s.service != nil {
				if refreshed, nErr := s.service.Node(nodeID); nErr == nil && refreshed.AssetsSnapshot.AssetsError != nil {
					return "", refreshed.AssetsSnapshot.AssetsError
				}
			}
			return l10n.TRf("nodes.lib.toast.rescanned", "node", name), nil
		}
		return pick(res.LatencyMS != nil, l10n.TRf("nodes.toast.online_ms", "node", name, "ms", derefOr(res.LatencyMS)), l10n.TRf("nodes.toast.online", "node", name)), nil
	}
	if s.nodes.scheduleNodeProbeFn != nil {
		originPage := s.selected
		s.nodes.scheduleNodeProbeFn(func() {
			msg, err := run()
			callIf(err != nil, func() { s.failure, s.failurePage = err, originPage })
			callIf(err == nil, func() { s.enqueueStatusToast(msg) })
		})
		return
	}
	s.performRemoteAction("probe-nodes", run)
}
func (s *viewState) changeNodeModelRoot(node core.NodeSnapshot, dir string, remove bool) {
	dir, change := trim(dir), pick(remove, s.nodes.removeModelRootFn, s.nodes.addModelRootFn)
	callIf(change == nil && s.service != nil, func() { change = pick(remove, s.service.RemoveNodeModelRoot, s.service.AddNodeModelRoot) })
	if !node.Online || s.busy || !nodeModelDirAbsolute(node, dir) || change == nil {
		return
	}
	id := node.Record.NodeID
	s.runRemoteSnap("change-remote-model-root", "", false, func() (string, *core.ApiError, func()) {
		roots, err := change(s.nodeContext(), id, dir)
		return l10n.TRf(pick(remove, "nodes.lib.toast.dir_removed", "nodes.lib.toast.dir_added"), "node", nodeDisplayName(node), "path", dir), err, func() {
			s.updateNodeSnap(id, func(sn *core.NodeSnapshot) {
				sn.Record.ModelsRoot, sn.Record.ExtraModelsRoots = roots.PrimaryRoot, roots.ExtraRoots
			})
			callIf(!remove && s.nodes.addDirNodeID == id, func() { s.nodes.addDirOpen, s.nodes.addDirDraft = false, "" })
		}
	})
}
func (s *viewState) requestNodeDownload(node core.NodeSnapshot, req core.NodeDownloadStartRequest, done func()) {
	s.requestNodeDownloadWithTarget(node, req, "", done)
}
func (s *viewState) requestNodeDownloadWithTarget(node core.NodeSnapshot, req core.NodeDownloadStartRequest, updateEngineName string, done func()) {
	start := s.nodes.startDownloadFn
	callIf(start == nil && s.service != nil, func() { start = s.service.StartNodeDownload })
	if !node.Online || s.busy || start == nil {
		return
	}
	id := node.Record.NodeID
	s.runRemoteSnap("start-remote-download", "", false, func() (string, *core.ApiError, func()) {
		task, err := start(s.nodeContext(), id, req)
		if err != nil {
			return "", err, nil
		}
		toast := pick(task.State == "failed", "", pick(trim(updateEngineName) != "", l10n.TRf("models.engine.toast.update_started", "name", updateEngineName), l10n.TRf("nodes.lib.toast.dl_started", "node", nodeDisplayName(node), "name", req.Title)))
		return toast, nil, func() {
			callIf(task.TaskID != "", func() {
				setNestedMap(&s.nodes.downloadRequests, id, task.TaskID, req)
				callIf(trim(updateEngineName) != "", func() { setNestedMap(&s.nodes.engineUpdateTargets, id, task.TaskID, updateEngineName) })
			})
			callIf(task.State != "failed", done)
		}
	})
}
func (s *viewState) nodeDownloadRetryRequest(node core.NodeSnapshot, task core.RemoteDownloadTask) (core.NodeDownloadStartRequest, bool) {
	if req, ok := s.nodes.downloadRequests[node.Record.NodeID][task.TaskID]; ok {
		req.Resume = req.InstallMode != "managed_venv"
		return req, true
	}
	if task.Kind == "model" && task.SourceURL != "" {
		if entry, ok := core.CatalogEntryByURL(task.SourceURL); ok {
			req := remoteCatalogModelRequest(entry, remoteModelSourceFromURL(task.SourceURL, task.Source))
			req.Resume = true
			return req, true
		}
		return core.NodeDownloadStartRequest{Kind: task.Kind, Title: task.Title, Format: task.Format, Source: task.Source, SourceURL: task.SourceURL, TotalBytes: task.TotalBytes, Resume: true}, true
	}
	platform := nodeTargetPlatform(node)
	for _, fam := range s.remoteEngineFamilies(node) {
		for _, rel := range fam.ReleasesForPlatform(platform, false) {
			for _, b := range rel.Builds {
				if req := remoteEngineRequest(node, fam, rel, b); task.SourceURL != "" && task.Title == req.Title && (task.SourceURL == req.SourceURL || (req.SourceURL == "" && task.SourceURL == rel.ReleaseURL)) {
					req.Resume = true
					return req, true
				}
			}
		}
	}
	return core.NodeDownloadStartRequest{}, false
}
func (s *viewState) cancelRemoteDownload(node core.NodeSnapshot, taskID string) {
	fn := s.nodes.cancelDownloadFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.CancelNodeDownload })
	callIf(node.Online && !s.busy && fn != nil, func() {
		s.runNodeSimple("cancel-remote-download", l10n.TRf("nodes.lib.toast.dl_cancelled", "node", nodeDisplayName(node)), func() *core.ApiError { _, err := fn(s.nodeContext(), node.Record.NodeID, taskID); return err })
	})
}
func (s *viewState) deleteRemoteAsset(node core.NodeSnapshot, target, kind, name string) {
	fn := s.nodes.deleteAssetFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.DeleteNodeAsset })
	callIf(node.Online && !s.busy && fn != nil, func() {
		s.runNodeSimple("delete-remote-asset", l10n.TRf("nodes.lib.toast.asset_deleted", "node", nodeDisplayName(node), "name", name), func() *core.ApiError { return fn(s.nodeContext(), node.Record.NodeID, target, kind) })
	})
}

var remoteStarterGGUFRepos = map[string][2]string{"qwen36": {"Qwen3.6-35B-A3B-MTP-GGUF", "Qwen3.6-35B-A3B"}, "lfm25": {"LFM2.5-24B-A2B-GGUF", "LFM2.5-24B-A2B"}, "gemma4": {"gemma-4-26B-A4B-it-GGUF", "gemma-4-26B-A4B-it"}, "flint": {"flint-GGUF", "flint"}}

func remoteModelURLTitle(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return path.Base(u.Path)
	}
	return ""
}
func remoteModelSourceFromURL(raw, fallback string) string {
	if u, err := url.Parse(raw); err == nil {
		h := strings.ToLower(u.Hostname())
		return pick(h == "huggingface.co", core.DownloadSourceHuggingFace, pick(h == "modelscope.cn", core.DownloadSourceModelScope, fallback))
	}
	return fallback
}
func remoteCatalogModelRequest(entry core.CatalogEntry, source string) core.NodeDownloadStartRequest {
	srcURL := catalogPreferredURL(entry, source)
	sha := pick(srcURL != "" && (srcURL == entry.URL || srcURL == entry.MirrorURL), entry.SHA256, "")
	if spec, ok := remoteStarterGGUFRepos[entry.PolystrataFamily]; ok && srcURL == "" && entry.Format == "gguf" && entry.PolystrataModel != "" {
		isMS := source == core.DownloadSourceModelScope
		srcURL, sha = "https://"+pick(isMS, "modelscope.cn", "huggingface.co")+"/unsloth/"+spec[0]+"/resolve/"+pick(isMS, "master", "main")+"/"+spec[1]+"-"+url.PathEscape(entry.PolystrataModel)+".gguf", entry.SHA256
	}
	return core.NodeDownloadStartRequest{Kind: "model", Title: modelCatalogTitle(entry), Format: modelCatalogFormat(entry), Source: remoteModelSourceFromURL(srcURL, source), SourceURL: srcURL, TotalBytes: entry.Bytes, ExpectedSHA256: sha}
}
func remoteCustomModelRequest(raw, source string) (core.NodeDownloadStartRequest, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return core.NodeDownloadStartRequest{}, false
	}
	kind, title := "gguf", path.Base(u.Path)
	if lower := strings.ToLower(title); strings.HasSuffix(lower, ".ninfer") {
		kind = "ninfer"
	} else if !strings.HasSuffix(lower, ".gguf") {
		parts, host := strings.Split(strings.Trim(u.Path, "/"), "/"), strings.ToLower(u.Hostname())
		if host != "modelscope.cn" && host != "huggingface.co" {
			return core.NodeDownloadStartRequest{}, false
		}
		callIf(host == "modelscope.cn" && len(parts) > 0 && parts[0] == "models", func() { parts = parts[1:] })
		callIf(len(parts) == 2, func() {
			u.Path, u.RawPath = "/"+strings.Join(parts, "/")+"/tree/"+pick(host == "modelscope.cn", "master", "main"), ""
			raw = u.String()
		})
		if !core.IsSupportedModelURL(raw) || len(parts) < 2 {
			return core.NodeDownloadStartRequest{}, false
		}
		kind, title = "directory", parts[1]
	}
	return core.NodeDownloadStartRequest{Kind: "model", Title: title, Format: kind, Source: remoteModelSourceFromURL(raw, source), SourceURL: raw}, true
}
func sanitizeRemoteOutName(raw string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		return pick(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-', r, '-')
	}, trim(raw)), "-")
}
func remoteEngineRequest(node core.NodeSnapshot, family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild) core.NodeDownloadStartRequest {
	platform := nodeTargetPlatform(node)
	req := core.NodeDownloadStartRequest{Kind: "engine", Title: family.Name + " · " + release.Version, Format: family.ModelFormat, Source: "github", SourceURL: build.PrimaryURL(), TotalBytes: build.TotalBytes(), Family: family.ID, ReleaseID: release.ID, BuildID: build.ID, TargetPlatform: platform, InstallMode: string(build.AcquireMode)}
	callIf(family.ID == "llama-cpp" && release.ID != "" && (isCUDAEngineBuild(build) || platform == "windows/amd64" || platform == "linux/amd64"), func() {
		req.OutName = sanitizeRemoteOutName(family.ID + "-" + release.ID + pick(isCUDAEngineBuild(build), "-cuda", "-cpu"))
	})
	return req
}
func remoteEngineMatchesBuild(eng core.EngineAsset, familyID string, release core.EngineRelease, build core.EnginePlatformBuild) bool {
	return strings.EqualFold(trim(eng.Family), familyID) && (familyID != "llama-cpp" || (isCUDAEngineBuild(build) == strings.Contains(strings.ToLower(eng.Distribution), "cuda") && strings.Contains(strings.ToLower(eng.Version+eng.Distribution), "prism") == strings.Contains(strings.ToLower(release.Version+release.Distribution), "prism")))
}
func remoteEngineRequestForTarget(node core.NodeSnapshot, family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild, explicitMode bool, explicitReplacePath string) (core.NodeDownloadStartRequest, string, bool) {
	req, explicit := remoteEngineRequest(node, family, release, build), trim(explicitReplacePath)
	older := keepWhere(core.ProjectNodeRegistry(node).Engines, func(eng core.EngineAsset) bool {
		c, ok := core.CompareEngineVersions(eng.Version, release.Version)
		return eng.Deletable && ok && c < 0
	})
	if explicitMode {
		if eng, ok := findOne(older, func(e core.EngineAsset) bool { return explicit != "" && e.Path == explicit }); ok {
			req.Upgrade, req.ReplacePath = true, eng.Path
			return req, eng.Name, true
		}
		return req, "", false
	}
	if matches := keepWhere(older, func(e core.EngineAsset) bool { return remoteEngineMatchesBuild(e, family.ID, release, build) }); len(matches) == 1 {
		req.Upgrade, req.ReplacePath = true, matches[0].Path
		return req, matches[0].Name, true
	}
	return req, "", false
}
func remoteEngineExactBuildInstalled(node core.NodeSnapshot, family core.EngineFamilyCatalog, release core.EngineRelease, build core.EnginePlatformBuild) bool {
	return slices.ContainsFunc(core.ProjectNodeRegistry(node).Engines, func(eng core.EngineAsset) bool {
		c, ok := core.CompareEngineVersions(eng.Version, release.Version)
		return ok && c == 0 && remoteEngineMatchesBuild(eng, family.ID, release, build)
	})
}
func remoteNodeHasActiveJob(node core.NodeSnapshot) bool {
	return slices.ContainsFunc(node.Jobs, func(j core.RemoteNodeJob) bool { return !terminal(j.Task.State) })
}
func (s *viewState) openRemoteServiceLog(nodeID string, service core.EngineState) {
	s.nodes.logReqSeq++
	seq := s.nodes.logReqSeq
	s.nodes.logTitle, s.nodes.logText, s.nodes.logOpen = s.serviceModelTitle(service), tr("reports.list.loading"), true
	fetch := s.nodes.fetchRemoteServiceLogs
	callIf(fetch == nil && s.service != nil, func() {
		fetch = func(nid, sid string) (string, *core.ApiError) {
			return s.service.TargetServiceLogs(s.nodeContext(), nid, sid, 200)
		}
	})
	if fetch == nil {
		s.nodes.logText = core.Err("not_found").Message
		return
	}
	go func() {
		logs, err := fetch(nodeID, service.ServiceID)
		s.updateView(func() {
			callIf(s.nodes.logOpen && s.nodes.logReqSeq == seq && s.activeNodeID() == nodeID, func() { s.nodes.logText = pick(err != nil, derefOr(err).Message, logs) })
		})
	}()
}

// Sidebar queue, remote service & tunnel widgets.
func sidebarQueueLeading(running bool) {
	if running {
		design.DotMatrix(design.DotMatrixOptions{Key: "sidebar-queue-equalizer", Pattern: dots.PatternEqualizer, Lattice: dots.LatticeRounded, Size: 15, Grid: 5, Color: stateCol(design.StateActive), Decorative: true})
		return
	}
	decorIcon(remixicon.Activity, 15, stateCol(design.StateActive))
}
func queueTaskIndicator(running bool) {
	centerBox(12, 12, func() {
		if running {
			design.DotLoader(dots.PatternOrbit, 12, stateCol(design.StateActive), "")
		} else {
			design.StaticStatusDot(stateCol(design.StateNeutral))
		}
	})
}
func (s *viewState) sidebarRemoteServiceRow() {
	running := countWhere(s.activeNode().Services, func(svc core.EngineState) bool { return svc.State == "running" || svc.State == "starting" })
	label, kind := pick(running > 0, trf("sidebar.status.services_running_count", "count", running), tr("sidebar.status.service_idle")), pick(running > 0, design.StateSuccess, design.StateNeutral)
	s.sidebarStatusRow(sidebarStatusSpec{key: "sidebar-remote-engine-status", label: label, ariaLabel: label, badgeText: pick(running > 1, fmt.Sprintf("%d", running), ""), dot: running == 1, kind: kind, progress: -1, onClick: s.act(func() { s.navigateTo("services", "") }), leading: func() { decorIcon(remixicon.Server, 15, stateCol(kind)) }})
}
func (s *viewState) sidebarTunnelRow() {
	tunnels := s.nodes.tunnels
	if len(tunnels) == 0 {
		return
	}
	t, label := design.TokensOf(), trf("nodes.tunnels.status", "count", len(tunnels))
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-tunnel-status", label: label, ariaLabel: label, badgeText: fmt.Sprintf("%d", len(tunnels)), kind: design.StateActive, highlight: true, progress: -1, leading: func() { decorIcon(remixicon.Link, 15, stateCol(design.StateActive)) }, open: &s.nodes.tunnelsOpen,
		pop: func(close func()) {
			title := tr("nodes.tunnels.title")
			vStack(t.Space.Rel.Tight, func() {
				heading(title, 3)
				verticalFadeScrollBleed("sidebar-tunnels", 320, title, t.Card.Padding, func() {
					vStack(t.Space.Rel.Tight, func() {
						for _, tn := range tunnels {
							tunnel := tn
							design.ApplyMaterial(fillRow(t.Space.Rel.Tight, func() {
								vGrow(t.Space.Rel.Atomic, func() {
									truncTextMiddle(tunnel.NodeName+" · "+tunnel.ModelName, t.Type.Caption, 700, t.Color.FgPrimary, false)
									truncText(fmt.Sprintf(":%d → %s", tunnel.RemotePort, tunnel.LocalURL), t.Type.Caption, 400, t.Color.FgSecondary, true).TruncateMiddle().Selectable()
								})
								tooltipRow(t.Space.Rel.Atomic, func() {
									outlineIconButton(remixicon.Copy, tr("nodes.tunnels.copy")).Label(tr("nodes.tunnels.copy") + " · " + tunnel.ModelName).OnClick(func() { s.copyToClipboardKeys(tunnel.LocalURL, "nodes.tunnels.copied", "nodes.tunnels.copy_failed") })
									outlineIconButton(remixicon.Unlink, tr("nodes.tunnels.close")).Label(tr("nodes.tunnels.close") + " · " + tunnel.ModelName).OnClick(s.act(func() { s.closeTunnel(tunnel.TunnelID) }))
								})
							}).Key("tunnel-"+tunnel.TunnelID).Style(style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control)), design.MaterialSunken)
						}
					})
				})
			})
		},
	})
}
func (s *viewState) remoteTunnelBar(nodeID, serviceID string, _ int) {
	t, tunnel := design.TokensOf(), s.tunnelForService(nodeID, serviceID)
	node, hasNode := s.findNode(nodeID)
	online := !hasNode || node.Online
	enabled := bindSettingDraft(tunnel != nil, func(next bool) {
		if next && hasNode {
			if sv, ok := findOne(node.Services, func(sv core.EngineState) bool { return sv.ServiceID == serviceID }); ok {
				s.openServiceTunnel(node, sv)
			}
		} else if !next {
			if cur := s.tunnelForService(nodeID, serviceID); cur != nil {
				s.closeTunnel(cur.TunnelID)
			}
		}
	})
	design.ApplyMaterial(ui.Column().Key("remote-tunnel-bar-"+nodeID+"-"+serviceID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Inset), sizeHeightTransition()), design.MaterialSunken).Children(func() {
		labeledSwitchRowDisabledKeyed("remote-tunnel-"+nodeID+"-"+serviceID, tr("nodes.tunnels.map_action"), tr("nodes.tunnels.disabled_desc"), tr("nodes.tunnels.map_action"), pick(!online, tr("nodes.remote.offline"), ""), enabled, !online || s.busy)
		collapseReveal("remote-tunnel-url-"+nodeID+"-"+serviceID, tunnel != nil, 0, func() {
			design.ApplyMaterial(hRow(t.Space.Rel.Tight, func() {
				truncText(tunnel.LocalURL, t.Type.Caption, 400, t.Color.FgPrimary, true).Style(style.Grow(1)).TruncateMiddle().Selectable()
				outlineIconButton(remixicon.Copy, tr("nodes.tunnels.copy")).OnClick(func() { s.copyToClipboardKeys(tunnel.LocalURL, "nodes.tunnels.copied", "nodes.tunnels.copy_failed") })
			}).Style(style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)), design.MaterialControl)
		})
	})
}

// Remote library & downloads UI + helpers.
func visibleRemoteDownloads(tasks []core.RemoteDownloadTask, targets map[string]string) []core.RemoteDownloadTask {
	keyOf := func(t core.RemoteDownloadTask) string {
		return t.Kind + "\x00" + t.Title + "\x00" + t.SourceURL + "\x00" + targets[t.TaskID]
	}
	latest := map[string]core.RemoteDownloadTask{}
	for _, task := range tasks {
		k := keyOf(task)
		callIf(latest[k].TaskID == "" || compareFeedbackTimestamps(latest[k].StartedAt, task.StartedAt) <= 0, func() { latest[k] = task })
	}
	return keepWhere(tasks, func(task core.RemoteDownloadTask) bool {
		return !terminal(task.State) || (task.State == "failed" && latest[keyOf(task)].TaskID == task.TaskID)
	})
}
func remoteDownloadSourceLabel(source string) string {
	for _, opt := range downloadSourceOptions {
		if source == opt.value {
			return opt.label
		}
	}
	return pick(source == "github", "GitHub", source)
}
func remoteDownloadErrorText(e *core.ApiError, directMirror bool) string {
	if e == nil {
		return ""
	}
	headline, extraLines, detailText, _ := resolveErrorBannerParts(e)
	if directMirror {
		connErr, _ := humanKnown("connection_error")
		directErr := l10n.TR("downloads.error.connection_error_direct")
		setIf(&headline, e.Code == "connection_error" && headline == connErr, directErr)
		for i, l := range extraLines {
			setIf(&extraLines[i], slices.Contains(e.Limitations, "connection_error") && l == connErr, directErr)
		}
	}
	callIf(e.Code == "cli_blocked" && len(extraLines) > 0, func() { headline, extraLines = extraLines[0], extraLines[1:] })
	if cause := trim(stringDetail(e.Details, "failure_cause")); cause != "" {
		if msg, ok := downloadErrorCauseCopy(cause, directMirror); ok && msg != headline && !slices.Contains(extraLines, msg) {
			extraLines = append(extraLines, msg)
		}
	}
	reason := strings.Join(append(appendNonEmpty(nil, headline), extraLines...), " · ")
	return pick(detailText != "" && detailText != reason, l10n.TRf("nodes.lib.dl_error_detail", "reason", reason, "detail", detailText), reason)
}
func remotePathBase(value string) string { return path.Base(strings.ReplaceAll(value, `\`, "/")) }
func remoteModelInstalled(assets inferyard.AssetScan, title string) bool {
	norm := func(v string) string {
		return strings.TrimSuffix(strings.TrimSuffix(lowerTrim(v), " (gguf)"), ".gguf")
	}
	want := norm(title)
	return slices.ContainsFunc(assets.Models, func(m inferyard.ScannedModel) bool {
		return m.Available && (norm(m.Name) == want || norm(remotePathBase(m.Path)) == want)
	})
}
func remoteDownloadInFlight(node core.NodeSnapshot, title, sourceURL string) bool {
	wantURL := trim(sourceURL)
	return slices.ContainsFunc(node.Downloads, func(t core.RemoteDownloadTask) bool {
		return !terminal(t.State) && pick(wantURL != "" && trim(t.SourceURL) != "", strings.EqualFold(trim(t.SourceURL), wantURL), strings.EqualFold(t.Title, title))
	})
}
func (s *viewState) remoteEngineFamilies(node core.NodeSnapshot) (out []core.EngineFamilyCatalog) {
	platform := nodeTargetPlatform(node)
	if platform == "" {
		return nil
	}
	for _, fam := range pick(s.nodes.catalog != nil, s.nodes.catalog, s.engineCatalogRegistry().Families()) {
		if !fam.ExternalApp {
			if fam.Releases = fam.ReleasesForPlatform(platform, false); len(fam.Releases) > 0 {
				out = append(out, fam)
			}
		}
	}
	return out
}
func remoteEngineBuildInstallable(build core.EnginePlatformBuild, platform string) bool {
	return build.CanDirectDownloadOn(platform) || build.CanManagedVenvInstallOn(platform)
}
func remoteEngineActionLabel(installed bool) string {
	return tr(pick(installed, "nodes.lib.upgrade_engine", "nodes.remote.install_engine"))
}
func (s *viewState) renderRemoteDownloadRow(node core.NodeSnapshot, dl core.RemoteDownloadTask) {
	t, ratio, dlProgress := design.TokensOf(), 0.0, -1.0
	if dl.TotalBytes > 0 {
		ratio, dlProgress = clampUnit(float64(dl.DownloadedBytes)/float64(dl.TotalBytes)), clampUnit(float64(dl.DownloadedBytes)/float64(dl.TotalBytes))
	} else if dl.Percent != nil {
		ratio, dlProgress = clampUnit(*dl.Percent/100), clampUnit(*dl.Percent/100)
	}
	progressText := formatDownloadBytes(dl.DownloadedBytes) + pick(dl.TotalBytes > 0, " / "+formatDownloadBytes(dl.TotalBytes), "") + pick(dl.State == "downloading" && dl.BytesPerSecond > 0, "  "+formatRate(dl.BytesPerSecond), "")
	setIf(&progressText, dl.TotalBytes <= 0 && dl.DownloadedBytes <= 0 && !terminal(dl.State), cmp.Or(downloadStageLabel(dl.Stage), progressText))
	srcLabel, failLabel := remoteDownloadSourceLabel(dl.Source), tr("common.state.failed")
	failW, progMinW, slotW := dotBadgeMinWidth(currentTheme().Rem(.86), 2*t.Space.Rel.Tight+2, failLabel), tabularSampleWidth("999.99 MiB / 9.99 GiB  999.9 MiB/s", t.Type.Caption, 400), max(measuredMDButtonWidth(tr("common.action.cancel_download")), squareIconButtonSize())
	ui.Column().Key("remote-dl-row-"+dl.TaskID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			renderDownloadIconAndDot("remote-dl-dots-"+dl.TaskID, dl.Kind, dl.Title, dl.Stage, dl.State, node.Online && dl.State == "downloading", dlProgress)
			truncTextMiddle(dl.Title, t.Type.Body, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			callIf(srcLabel != "", func() { smBadge(srcLabel, design.StateNeutral, badgeSoft) })
			smBadge(tr("nodes.lib.dl_direct_badge"), design.StateInfo, badgeSoft)
			ui.Box().Key("remote-dl-failed-slot-"+dl.TaskID).Style(style.MinWidth(failW), style.MinHeight(badgeRowMinHeight()), style.NoShrink(true), style.Align(style.Start), style.Justify(style.Center)).Children(func() {
				callIf(dl.State == "failed", func() { smBadge(failLabel, design.StateDanger, badgeSoft).Style(style.MinWidth(failW)) })
			})
			ui.Box().Style(style.Grow(1))
			ui.Box().Style(style.MaxWidth(style.Percent(100)), style.MinWidth(progMinW), style.MinHeight(captionLineHeight()), style.Align(style.End), style.Justify(style.Center)).Children(func() {
				design.TooltipIfTruncated(captionNum(progressText).Style(style.MinWidth(0), style.SingleLine(true)), progressText, progressText, t.Type.Caption, false)
			})
			design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.MinWidth(slotW), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				if dl.State == "failed" {
					updEng := s.nodes.engineUpdateTargets[node.Record.NodeID][dl.TaskID]
					req, canRetry := s.nodeDownloadRetryRequest(node, dl)
					outlineIconButton(remixicon.RefreshCw, tr("nodes.lib.dl_retry")).Disabled((updEng == "" && !canRetry) || !node.Online || s.busy).OnClick(s.act(func() {
						callIf(canRetry, func() { s.requestNodeDownloadWithTarget(node, req, updEng, nil) })
						callIf(!canRetry && updEng != "", func() { s.startRemoteEngineUpdateByName(node, updEng) })
					}))
					return
				}
				s.destructiveAction(destructiveOption{kind: destructiveCancelDownload, id: node.Record.NodeID + ":" + dl.TaskID, label: tr("common.action.cancel_download"), confirmLabel: tr("downloads.action.cancel_confirm"), prompt: tr("downloads.action.cancel_prompt"), disabled: !node.Online || s.busy}, func() { s.cancelRemoteDownload(node, dl.TaskID) })
			})
		}).Style(style.MinWidth(0))
		directMirror := dl.Kind == "model" && (dl.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(dl.SourceURL)) && effectiveHFMirrorMode(s.settings) == hfMirrorBySetting
		collapseReveal("remote-dl-err-"+dl.TaskID, dl.State == "failed" && dl.Error != nil, 0, func() {
			errText := remoteDownloadErrorText(dl.Error, directMirror)
			verticalFadeScroll("remote-dl-err-scroll-"+dl.TaskID, 160, tr("common.error.details"), func() {
				ui.Text(errText).Style(style.FontSize(t.Type.Caption), style.TextColor(stateCol(design.StateDanger)), style.MinWidth(0)).Selectable()
			})
			if dl.Kind == "model" && isModelNetworkFailure(dl.Error) && (dl.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(dl.SourceURL)) {
				if entry, ok := lookupCatalogModelEntry(dl.SourceURL); ok && entry.Kind == core.CatalogModel && entry.Format != "strata_pack" && trim(entry.MirrorURL) == "" && isHuggingFaceURL(entry.URL) {
					secondaryCaption(l10n.TR(pick(directMirror, "downloads.model.hf_only_remote_mirror_hint", "downloads.model.hf_only_remote_hint")))
				}
			}
			hWrapCenter(t.Space.Rel.Tight, func() { renderErrorFeedbackActions(s, node.Record.NodeID, dl.Error, errText) })
		})
		progressBar(ratio, dl.Title).Key("remote-dl-progress-" + dl.TaskID).Style(siblingPositionTransition())
	})
}
func (s *viewState) renderRemoteDownloadsCard(node core.NodeSnapshot, downloads []core.RemoteDownloadTask) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Column().Key("remote-downloads-card-"+node.Record.NodeID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
		hRow(t.Space.Rel.Atomic, func() {
			truncTextMiddle(trf("nodes.lib.dl_section", "node", s.nodeName(node)), t.Type.Section, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
		}).Style(style.MinWidth(0), style.Padding(0, 0, t.Space.Inset.ControlY, 0))
		cardDivider()
		staggerColumn("remote-dl-list-"+node.Record.NodeID, 0, func(items *design.StaggerList) {
			for i, dlCopy := range downloads {
				idx, item := i, dlCopy
				items.Item("remote-dl-item-"+cmp.Or(item.TaskID, strconv.Itoa(idx)+"-"+item.Title), func() { callIf(idx > 0, func() { cardDivider() }); s.renderRemoteDownloadRow(node, item) })
			}
		})
	})
}
func (s *viewState) renderRemoteStorageSummary(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t, missing := design.TokensOf(), tr("common.unknown")
	hwSnap, _ := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
	mr, _ := findOne(assets.Roots, func(r inferyard.ScannedRoot) bool { return r.Kind == "models" })
	rp := cmp.Or(node.Record.ModelsRoot, mr.Path)
	root, used, free := cmp.Or(rp, missing), missing, missing
	if assets.TotalModelBytes != nil {
		used = formatDownloadBytes(*assets.TotalModelBytes)
	} else if assets.Definition != "" && !slices.ContainsFunc(assets.Models, func(m inferyard.ScannedModel) bool { return m.SizeBytes == nil }) {
		var total int64
		for _, m := range assets.Models {
			total += *m.SizeBytes
		}
		used = formatDownloadBytes(total)
	}
	if r, ok := findOne(assets.Roots, func(r inferyard.ScannedRoot) bool {
		return rp != "" && r.Kind == "models" && r.Path == rp && r.DiskFreeBytes != nil
	}); ok {
		free = formatDownloadBytes(*r.DiskFreeBytes)
	} else if n, ok := nodeHardware(hwSnap)["disk_free_bytes"].(json.Number); ok {
		if b, err := n.Int64(); err == nil && b >= 0 {
			free = formatDownloadBytes(b)
		}
	}
	design.ApplyMaterial(ui.Column().Key("remote-storage-summary-"+node.Record.NodeID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), sizeHeightTransition()), design.MaterialSunken).Style(style.Radius(t.Radius.Control)).Children(func() {
		captionNum(trf("nodes.lib.storage_line", "root", root, "used", used, "free", free)).Style(style.MinWidth(0))
		collapseReveal("remote-extra-roots-"+node.Record.NodeID, len(node.Record.ExtraModelsRoots) > 0, t.Space.Rel.Atomic, func() {
			tertiaryCaption(tr("nodes.lib.extra_roots_label"))
			lbl := tr("nodes.lib.remove_dir")
			for _, extra := range node.Record.ExtraModelsRoots {
				ex := extra
				design.TooltipGroup(ui.Row().Key("extra-root-"+ex).Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
					truncTextMiddle(ex, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.Grow(1))
					outlineIconButton(remixicon.X, lbl).Label(lbl + " · " + ex).Disabled(!node.Online || s.busy).OnClick(s.act(func() { s.changeNodeModelRoot(node, ex, true) }))
				})
			}
		})
	})
}
func (s *viewState) renderRemoteModelsCatalog(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t, name := design.TokensOf(), s.nodeName(node)
	s.renderRemoteUnifiedModelCatalog(node, assets)
	design.FoldKeyed("remote-custom-model-url-"+node.Record.NodeID, trf("nodes.lib.custom_url_fold", "node", name), func() {
		bindSignal(&s.nodes.remoteCustomURL, true)
		trimmed := trim(s.nodes.remoteCustomURL)
		req, valid := remoteCustomModelRequest(trimmed, s.nodes.remoteModelSource)
		canSubmit := node.Online && !s.busy && valid && !remoteDownloadInFlight(node, req.Title, req.SourceURL)
		submit := s.act(func() {
			callIf(canSubmit, func() {
				s.requestModelDownload(remoteCustomModelDownloadIntent(node, req, func() { callIf(s.nodes.remoteCustomURL == trimmed, func() { s.nodes.remoteCustomURL = "" }) }))
			})
		})
		vStack(t.Space.Rel.Tight, func() {
			monoFieldWithSubmit(tr("nodes.lib.custom_url_label"), "", "", pick(trimmed != "" && !valid, tr("nodes.lib.model_url_invalid"), ""), &s.nodes.remoteCustomURL, submit)
			dialogActionsRow(func() {
				primaryButton(trf("nodes.lib.custom_url_submit", "node", name)).Disabled(!canSubmit).OnClick(submit)
			})
		})
	})
}
func (s *viewState) renderRemoteEnginesCatalog(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t, platform, families, recommended, st := design.TokensOf(), nodeTargetPlatform(node), s.remoteEngineFamilies(node), s.recommendedEngineFamilies(), s.remoteEngineUI()
	prefersCUDA := nodePrefersCUDA(node)
	design.ApplyMaterial(ui.Column().Key("remote-catalog-engines").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), design.MaterialCard).Children(func() {
		heading(trf("nodes.lib.catalog_engines_title", "platform", core.PlatformLabel(platform)), 2)
		ui.Column().Key("remote-catalog-engines-body-"+node.Record.NodeID).Style(style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()).Children(func() {
			if len(families) == 0 {
				secondaryCaption(tr("nodes.remote.library_empty"))
				return
			}
			vStack(0, func() {
				for _, fam := range families {
					cardDivider()
					s.renderManagedCatalogEngineRow(true, node, assets, st, fam, platform, prefersCUDA, recommended[fam.ID])
				}
			})
		})
	})
}

// Node config drawer, dialogs, upgrade & copy strip.
func (s *viewState) openNodeConfig(nodeID string) {
	if node, ok := s.findNode(nodeID); ok {
		name := trim(node.Record.DisplayName)
		setIf(&name, nodeID == core.LocalNodeID && (name == "" || name == core.LocalNodeID), l10n.TR("nodes.role.local"))
		s.nodes.configNodeID, s.nodes.configNameDraft, s.nodes.configWorkspaceDraft, s.nodes.configOpen = nodeID, name, node.Record.WorkspaceRoot, true
	}
}
func (s *viewState) requestRemoveNode(nodeID string) {
	if _, ok := s.findNode(nodeID); ok && nodeID != "" && nodeID != core.LocalNodeID {
		s.nodes.removeTargetID, s.nodes.removeCleanCache, s.nodes.removeOpen = nodeID, false, true
	}
}
func (s *viewState) openAddRemoteModelDir(nodeID string) {
	if node, ok := s.findNode(nodeID); ok && node.Online && nodeID != core.LocalNodeID {
		s.nodes.addDirNodeID, s.nodes.addDirDraft, s.nodes.addDirOpen = nodeID, "", true
	}
}
func nodeUsesWindowsPaths(node core.NodeSnapshot) bool {
	return strings.EqualFold(node.Record.OS, "windows") || strings.HasPrefix(nodeTargetPlatform(node), "windows/")
}
func nodeModelDirAbsolute(node core.NodeSnapshot, dir string) bool {
	if strings.ContainsRune(dir, 0) {
		return false
	}
	if !nodeUsesWindowsPaths(node) {
		return path.IsAbs(dir)
	}
	dir = strings.ReplaceAll(dir, `\`, "/")
	if rest, unc := strings.CutPrefix(dir, "//"); unc {
		server, share, _ := strings.Cut(rest, "/")
		return server != "" && share != "" && share[0] != '/'
	}
	return len(dir) >= 3 && strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", rune(dir[0])) && dir[1:3] == ":/"
}
func nodeStatusBadgeMinWidth() float32 {
	return dotBadgeMinWidth(ui.Current().Theme().Rem(.86), 12+design.TokensOf().Space.Rel.Atomic, tr("nodes.status.checking"), tr("nodes.remote.offline"), tr("nodes.remote.online"), trf("nodes.status.online_ms", "ms", 999))
}
func (s *viewState) nodesDialogs() {
	s.addNodeDialog()
	s.renderNodeConfigDrawer()
	s.renderRemoveNodeDialog()
	s.renderAddRemoteDirDialog()
	cfgNode, cfgOK := s.findNode(s.nodes.configNodeID)
	setIf(&s.nodes.configCleanConfirm, !cfgOK || cfgNode.Record.NodeID == core.LocalNodeID, false)
	confirmAlertDialog(&s.nodes.configCleanConfirm, tr("nodes.settings.cleanup_title"), trf("nodes.settings.clean_node_title", "node", s.nodeName(cfgNode)), tr("nodes.settings.clean_node_message"), tr("nodes.settings.clean_current"), "", true, func() {
		clean := s.nodes.cleanNodeFn
		callIf(clean == nil && s.service != nil, func() { clean = s.service.CleanNodeWorkspace })
		callIf(cfgNode.Online && clean != nil, func() {
			s.runNodeSimple("clean-remote-node", l10n.TR("nodes.settings.clean_done"), func() *core.ApiError { _, err := clean(s.nodeContext(), cfgNode.Record.NodeID); return err })
		})
	})
	s.remoteLogDialog()
	s.nodeCleanupDialogs()
}
func (s *viewState) nodeModalDialog(open *bool, key, scrollKey, title string, width float32, showBody bool, headerRight, body, footer func()) {
	t := design.TokensOf()
	studioDialogWidth(open, design.DialogOptions{Label: title}, width, func(panel ui.Element) {
		panel.Key(key).Style(style.MaxWidth(style.Percent(92)))
		callIf(showBody, func() {
			design.DialogScrollScaffold(scrollKey, func() {
				if headerRight != nil {
					hRow(t.Space.Rel.Tight, func() {
						design.TooltipIfTruncated(heading(title, 2).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), title, title, t.Type.CardTitle, true)
						headerRight()
					}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
					return
				}
				design.TooltipIfTruncated(heading(title, 2).Style(style.Width(style.Fill), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), title, title, t.Type.CardTitle, true)
			}, body, footer)
		})
	})
}

const nodeReconnectCommand = "inferyardd node connect"

func (s *viewState) copyNodeText(value string) {
	callIf(value != "", func() {
		now := pick(value == nodeReconnectCommand, s.currentTime(), time.Now())
		s.nodes.copiedCommand, s.nodes.copiedUntil = value, now.Add(1500*time.Millisecond)
		s.copyToClipboardKeys(value, "nodes.copied", "nodes.copy_failed")
	})
}
func (s *viewState) nodeCopyCommandStrip(command, copyTipKey string, padY float32, truncateMiddle bool) {
	c, t, remCopy := safeCurrentContext(), design.TokensOf(), s.nodes.copiedUntil.Sub(s.currentTime())
	copied := command != "" && s.nodes.copiedCommand == command && remCopy > 0
	copiedSig := ui.NewSignal(copied)
	var cancelReset func()
	var wp weak.Pointer[ui.Context]
	callIf(c != nil, func() { wp = weak.Make(c) })
	scheduleReset := func(d time.Duration) {
		callIf(cancelReset != nil, func() { cancelReset(); cancelReset = nil })
		if ctx := wp.Value(); ctx != nil {
			cancelReset = ctx.After(d+10*time.Millisecond, func() { cancelReset = nil; copiedSig.Set(false) })
		}
	}
	callIf(copied, func() { scheduleReset(remCopy) })
	ui.OnCleanup(func() { callIf(cancelReset != nil, func() { cancelReset(); cancelReset = nil }) })
	cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(padY, t.Space.Inset.NestedX))).Style(style.Radius(t.Radius.Control)).Children(func() {
		cmdDisplay := pick(command != "", command, "—")
		val := ui.Text(cmdDisplay).Style(style.Font("monospace"), style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(pick(command != "", t.Color.FgPrimary, t.Color.FgTertiary)), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).Selectable()
		callIf(truncateMiddle, func() { val.TruncateMiddle() })
		callIf(command != "", func() { design.TooltipIfTruncated(val, cmdDisplay, command, t.Type.Body, false) })
		cardGhostIconButton(nil, tr(copyTipKey)).Disabled(command == "").Children(func() {
			ui.Show(copiedSig.Get, func() { decorIcon(remixicon.Check, 14, t.Color.FgSecondary) }, func() { decorIcon(remixicon.Copy, 14, t.Color.FgSecondary) })
		}).OnClick(func() { s.copyNodeText(command); copiedSig.Set(true); scheduleReset(1500 * time.Millisecond) })
	})
}
func warnNoticeStrip(gap float32, body func(accent style.Color)) {
	scale := design.StateScale(design.StateWarning)
	applyNeutralNoticeStrip(ui.Column().Style(style.Width(style.Fill), style.Gap(gap)), scale, false).Children(func() { body(semanticAccentColor(scale)) })
}
func (s *viewState) renderNodeConfigDrawer() {
	node, ok := s.findNode(s.nodes.configNodeID)
	setIf(&s.nodes.configOpen, !ok, false)
	title, nodeID, isLocal, isActiveView := tr("nodes.action.config"), "", false, false
	callIf(ok, func() {
		title, nodeID, isLocal, isActiveView = trf("nodes.config.title", "node", s.nodeName(node)), node.Record.NodeID, node.Record.NodeID == core.LocalNodeID, s.activeNode().Record.NodeID == node.Record.NodeID
	})
	opts := drawerOptions{Label: title, Title: title, ID: nodeID, CopyableID: true, ScrollKey: "node-config-drawer-scroll-" + nodeID, Width: currentTheme().Space(144)}
	if ok {
		opts.HeaderTools = func() {
			checking := s.nodeChecking(nodeID)
			if visible, running := s.nodeUpgradeVisible(node); visible {
				keyedWrap("node-config-upgrade-"+nodeID, collapseTransition(), func() {
					label := tr(pick(running, "nodes.upgrade.running", "nodes.upgrade.action"))
					a11y := label + " · " + nodeDisplayName(node)
					if running {
						m := design.TactileButtonMetricsFor(design.SizeMD)
						b := ui.ButtonBase().Style(style.Width(m.Height), style.Height(m.Height), style.NoShrink(true), style.AlignSelf(style.Start), style.Align(style.Center), style.Justify(style.Center)).Label(a11y).Disabled(true)
						applyTactileButtonMaterial(b, neutralTactileIconFace(), m)
						b.Children(func() { design.DotLoader(dots.PatternOrbit, 14, design.TokensOf().Color.Accent, "") })
						design.Tooltip(b, label)
					} else {
						outlineIconButton(remixicon.CircleArrowUp, label).Label(a11y).Disabled(s.busy).OnClick(s.act(func() { s.upgradeRemoteNode(node) }))
					}
				})
			}
			keyedWrap("node-config-refresh-"+nodeID, siblingPositionTransition(), func() {
				refreshIconButton(tr("nodes.config.refresh"), checking).Disabled(checking).OnClick(s.act(func() { s.checkNode(nodeID) }))
			})
			moreMenuButton(moreMenuOptions{ID: "node-config-" + nodeID, Items: pick(isLocal, []moreMenuItem{{Label: tr("settings.workspace.cleanup.action"), Icon: remixicon.Trash, Danger: true, Disabled: !s.canCleanWorkspaceArtifacts(), OnClick: func() { s.cleanArtifactsConfirm = true }}}, []moreMenuItem{{Label: tr("nodes.settings.clean_current"), Icon: remixicon.Trash, Danger: true, Disabled: !node.Online || s.busy, OnClick: func() { s.nodes.configCleanConfirm = true }}, {Label: tr("nodes.action.remove"), Icon: remixicon.Unlink, Danger: true, Disabled: s.busy, DividerBefore: true, OnClick: func() { s.requestRemoveNode(nodeID) }}})})
		}
		opts.Footer = func() {
			button(tr("common.close")).OnClick(s.act(func() { s.nodes.configOpen = false }))
			callIf(!isActiveView, func() {
				primaryButton(tr("nodes.action.switch")).OnClick(s.act(func() { s.selectViewNode(nodeID); setIf(&s.nodes.configOpen, s.nodes.activeID == nodeID, false) }))
			})
		}
	}
	drawer(&s.nodes.configOpen, opts, func(panel ui.Element) {
		panel.Key("node-config-drawer")
		if !ok {
			return
		}
		t, missing := design.TokensOf(), tr("common.unknown")
		snapshot, parseErr := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
		hw := nodeHardware(snapshot)
		vStack(t.Space.Rel.Section, func() {
			checking := s.nodeChecking(nodeID)
			statusText, statusKind := s.nodeStatusBadge(node)
			transportBadge := pick(isLocal || node.Record.Transport == core.NodeTransportLocal, tr("nodes.role.local"),
				pick(node.Record.Transport == core.NodeTransportSSH, tr("nodes.transport.ssh"),
					tr(cmp.Or(map[string]string{"lan": "nodes.transport.lan", "tailscale": "nodes.transport.tailscale"}[strings.ToLower(node.Record.NetworkHint)], "nodes.transport.mtls"))))
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(func() {
				smBadge(transportBadge, design.StateNeutral, badgeSoft)
				inlineBadge(statusText, statusKind, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: checking, LivePattern: dots.PatternRadar}).Style(style.MinWidth(nodeStatusBadgeMinWidth()))
				if ver := s.nodeCLIVersion(node); ver != "" {
					outdated := s.nodeCLIOutdated(node)
					smBadge(trf(pick(outdated, "nodes.cli_outdated", pick(isLocal || node.Record.Transport == core.NodeTransportLocal, "common.builtin_core_version", "common.cli_version")), "version", ver), pick(outdated, design.StateWarning, design.StateNeutral), badgeSoft)
				}
			})
			draftRow := func(val *string, label, placeholder, saveLbl string, showSave, disabled bool, commit func()) {
				hRow(t.Space.Rel.Tight, func() {
					studioTextBox(val, design.TextBoxOptions{Placeholder: placeholder, OnSubmit: commit}).Style(style.Grow(1), style.MinWidth(0)).Label(label)
					callIf(showSave, func() { outlineButton(saveLbl).Disabled(disabled).OnClick(commit) })
				})
			}
			bindSignal(&s.nodes.configNameDraft, true)
			trimmedName := trim(s.nodes.configNameDraft)
			commitName := s.act(func() {
				name, rename := trim(s.nodes.configNameDraft), s.nodes.renameNodeFn
				callIf(rename == nil && s.service != nil, func() { rename = s.service.RenameNode })
				callIf(name != "" && name != s.nodeName(node) && !s.busy && rename != nil, func() {
					s.runRemoteSnap("rename-node", "", true, func() (string, *core.ApiError, func()) {
						rec, err := rename(nodeID, name)
						return l10n.TRf("nodes.toast.renamed", "name", rec.DisplayName), err, func() {
							s.updateNodeSnap(nodeID, func(sn *core.NodeSnapshot) { sn.Record.DisplayName = rec.DisplayName })
							for i := range s.nodes.tunnels {
								setIf(&s.nodes.tunnels[i].NodeName, s.nodes.tunnels[i].NodeID == nodeID, rec.DisplayName)
							}
							for i := range s.nodes.unifiedReports {
								setIf(&s.nodes.unifiedReports[i].NodeName, s.nodes.unifiedReports[i].NodeID == nodeID, rec.DisplayName)
							}
							setIf(&s.nodes.configNameDraft, s.nodes.configNodeID == nodeID, rec.DisplayName)
						}
					})
				})
			})
			vStack(t.Space.Rel.Atomic, func() {
				secondaryCaption(tr("nodes.config.rename_label"))
				draftRow(&s.nodes.configNameDraft, tr("nodes.config.rename_label"), tr("nodes.pairing.display_name_placeholder"), tr("nodes.config.rename_save"), trimmedName != "" && trimmedName != s.nodeName(node), s.busy, commitName)
			})
			if !isLocal {
				bindSignal(&s.nodes.configWorkspaceDraft, true)
				trimmedWS := trim(s.nodes.configWorkspaceDraft)
				validWS, changedWS := nodeModelDirAbsolute(node, trimmedWS), trimmedWS != trim(node.Record.WorkspaceRoot)
				commitWS := s.act(func() {
					live, set := trim(s.nodes.configWorkspaceDraft), s.nodes.setWorkspaceFn
					callIf(set == nil && s.service != nil, func() { set = s.service.SetNodeWorkspace })
					callIf(node.Online && !s.busy && live != trim(node.Record.WorkspaceRoot) && nodeModelDirAbsolute(node, live) && set != nil, func() {
						s.runRemoteSnap("set-remote-workspace", "", false, func() (string, *core.ApiError, func()) {
							roots, err := set(s.nodeContext(), nodeID, live)
							return l10n.TRf("nodes.config.workspace_saved", "node", nodeDisplayName(node), "path", roots.WorkspaceRoot), err, func() {
								s.updateNodeSnap(nodeID, func(sn *core.NodeSnapshot) {
									sn.Record.ModelsRoot, sn.Record.ExtraModelsRoots, sn.Record.WorkspaceRoot = roots.PrimaryRoot, roots.ExtraRoots, roots.WorkspaceRoot
								})
								setIf(&s.nodes.configWorkspaceDraft, s.nodes.configNodeID == nodeID, roots.WorkspaceRoot)
							}
						})
					})
				})
				ui.Column().Key("node-workspace-field").Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
					validatedField(validatedFieldOptions{
						Label: tr("nodes.config.workspace_label"), Description: tr("nodes.config.workspace_desc"), Error: pick(trimmedWS != "" && !validWS, tr("nodes.lib.path_absolute"), ""),
						Input: func() {
							draftRow(&s.nodes.configWorkspaceDraft, tr("nodes.config.workspace_label"), pick(nodeUsesWindowsPaths(node), `D:\InferYard`, "/data/inferyard"), tr("nodes.config.workspace_save"), changedWS, !node.Online || s.busy || !validWS, commitWS)
						},
					})
				})
			}
			nodeErr := node.LastProbeErr
			setIf(&nodeErr, nodeErr == nil && node.CLIUpgrade.State == core.CLIUpgradeFailed, node.CLIUpgrade.Error)
			setIf(&nodeErr, nodeErr == nil && node.DeviceSnapshot.LastError != nil && (!isLocal || !s.suppressOutdatedCLIError(node.DeviceSnapshot.LastError)), node.DeviceSnapshot.LastError)
			collapseReveal("node-config-err-"+nodeID, nodeErr != nil, 0, func() { errorRecoveryBannerForNode(nodeID, nodeErr, nil) })
			collapseReveal("node-config-offline-"+nodeID, !isLocal && !node.Online && !s.actionBusy("upgrade-node-"+nodeID), 0, func() {
				warnNoticeStrip(t.Space.Rel.Tight, func(accent style.Color) {
					ui.Row().Style(style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
						ui.Box().Style(style.NoShrink(true)).Children(func() { decorIcon(remixicon.Clock, 15, accent) })
						prettyText(tr("nodes.config.offline_banner")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
					})
					s.nodeCopyCommandStrip(nodeReconnectCommand, "nodes.config.reconnect_copy", t.Space.Rel.Atomic, false)
				})
			})
			collapseReveal("node-config-hw-"+nodeID, len(hw) > 0 && parseErr == nil, t.Space.Rel.Group, func() {
				cardDivider()
				cpuModel, cores, gpuObj := deviceMeasurementFor(hw, "cpu_model", false), hw.valueWithMissing("logical_cpus", ""), hw.object("gpu")
				devices, gpuTitle, gpuSub := gpuObj.list("devices"), "—", emptyGPUReasonLabel(gpuObj)
				if len(devices) > 0 {
					first := deviceItem(devices[0])
					vram := deviceBytesFor(first["memory_total_bytes"])
					gpuTitle, gpuSub = pick(len(devices) > 1, fmt.Sprintf("%d× %s", len(devices), first.valueFor("name")), first.valueFor("name")), pick(vram != missing, pick(len(devices) > 1, fmt.Sprintf("%d × %s", len(devices), vram), vram), pick(first.flag("metal_supported") || hw.flag("apple_silicon"), tr("nodes.config.tile.unified_metal"), ""))
				}
				brandIcon := func(hint string) func() {
					svg, _ := resolveBrandHardwareIcon(hint)
					return pick(svg != nil, func() { renderBrandHardwareIcon(hint, 15, remixicon.Cpu, t.Color.FgPrimary) }, (func())(nil))
				}
				cpuHint, gpuHint := pick(hw.flag("apple_silicon"), "apple "+cpuModel, cpuModel), pick(len(devices) > 0 && (deviceItem(devices[0]).flag("metal_supported") || hw.flag("apple_silicon")), "apple "+gpuTitle, gpuTitle)
				host := ui.Box().Key("node-config-metric-tiles").Style(style.Width(style.Fill), style.MinWidth(0))
				cols := gridColumnsForWidth(containerWidth(host, 512), 200, t.Space.Rel.Tight, 2)
				host.Children(func() {
					ui.Box().Style(style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Tight)).Children(func() {
						serviceMetricTileWithIcon(serviceMetricTileSpec{Radius: t.Radius.Inset, Label: tr("nodes.config.tile.cpu"), Value: cpuModel, Sub: pick(cores != "", trf("common.gpu_cores", "cores", cores), ""), Icon: brandIcon(cpuHint)})
						serviceMetricTileWithIcon(serviceMetricTileSpec{Radius: t.Radius.Inset, Label: tr("nodes.config.tile.gpu"), Value: gpuTitle, Sub: gpuSub, Tabular: true, Icon: brandIcon(gpuHint)})
						avail := deviceBytesFor(hw["memory_available_bytes"])
						serviceMetricTile(t.Radius.Inset, tr("nodes.config.tile.memory"), deviceMeasurementFor(hw, "memory_total_bytes", true), pick(avail != missing, avail, ""), true)
						serviceMetricTile(t.Radius.Inset, tr("nodes.config.tile.disk"), deviceMeasurementFor(hw, "disk_free_bytes", true), "", true)
					})
				})
				design.FoldKeyed("node-config-hw-details-"+nodeID, tr("device.hardware.title"), func() {
					factGrid(mapTo(collectDeviceHardwareSpecs(hw, true), func(sp hardwareSpecItem) factGridItem {
						return factGridItem{Label: sp.label, Value: sp.value, Leading: sp.icon}
					}), factGridOptions{MaxCols: 2, MinColWidth: 180})
				})
			})
			cardDivider()
			ui.Column().Key("node-config-conn-"+nodeID).Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
				osHint, ep, capAt := nodeOSHint(node), cmp.Or(node.Record.LastRemoteAddr, node.Record.SSHCommandSafe), emptyTrim(node.DeviceSnapshot.CapturedAt)
				items := []factGridItem{{Label: tr("nodes.config.field.hostname"), Value: cmp.Or(trim(node.Record.Hostname), missing), Monospace: true, SingleLine: true}, {Label: tr("nodes.config.field.platform"), Value: cmp.Or(trim(nodeTargetPlatform(node)), missing), Leading: pick(osHint != "", func() { renderBrandOSIcon(osHint, 14, t.Color.FgPrimary) }, (func())(nil))}}
				pushIf(&items, ep != "", factGridItem{Label: tr("nodes.config.field.endpoint"), Value: ep, Monospace: true, SingleLine: true, Copyable: true, FullWidth: true})
				pushIf(&items, !isLocal && node.Record.AutostartInstalled != nil, factGridItem{Label: tr("nodes.config.field.autostart"), Value: tr(pick(derefOr(node.Record.AutostartInstalled), "nodes.config.autostart_on", "common.not_installed"))})
				pushIf(&items, !isLocal && !node.Record.PairedAt.IsZero(), factGridItem{Label: tr("nodes.config.field.paired_at"), Value: node.Record.PairedAt.UTC().Format("2006-01-02 15:04 UTC")})
				seen := pick(node.Record.LastSeenAt != nil && !derefOr(node.Record.LastSeenAt).IsZero(), s.formatNodeAgo(derefOr(node.Record.LastSeenAt))+" ("+derefOr(node.Record.LastSeenAt).UTC().Format("2006-01-02 15:04 UTC")+")", missing)
				pushIf(&items, !isLocal, factGridItem{Label: tr("nodes.config.field.last_seen"), Value: seen})
				pushIf(&items, capAt != "", factGridItem{Label: tr("nodes.config.field.captured_at"), Value: capAt, SingleLine: true})
				vStack(t.Space.Rel.Group, func() {
					heading(tr("nodes.config.section.conn"), 3)
					factGrid(items, factGridOptions{MaxCols: 2, MinColWidth: 180})
				})
			})
		}).Style(style.Padding(0, 0, t.Space.Inset.NestedY, 0))
	})
}

var pairingNetworkKeys = map[string]string{"LAN": "common.lan", "Tailscale": "nodes.pairing.net.tailscale", "mDNS": "nodes.pairing.net.mdns", "Public": "nodes.pairing.net.public", "DNS": "nodes.pairing.net.dns"}

func (s *viewState) pairingNetworkPicker(candidates []remote.PairingCandidate) {
	c, t := ui.Current(), design.TokensOf()
	s.nodes.pairCandidateIdx = max(0, min(s.nodes.pairCandidateIdx, len(candidates)-1))
	idx, pickerLabel := s.nodes.pairCandidateIdx, tr("nodes.pairing.network_label")
	candLabel := func(cand remote.PairingCandidate) string {
		lbl := pick(pairingNetworkKeys[cand.Network] != "", tr(pairingNetworkKeys[cand.Network]), cand.Network)
		return pick(lbl != "", lbl+" · "+cand.Host, cand.Host)
	}
	ui.Row().Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		secondaryCaption(pickerLabel).Style(style.SingleLine(true), style.NoShrink(true)).Role(ui.RoleNone)
		sel, current := studioSelect(&s.nodes.pairCandidateIdx), candLabel(candidates[idx])
		var curTxt ui.Element
		sel.Trigger.Key("pairing-network-picker").Style(style.Width(220), style.Shrink(1), style.MinWidth(0), style.MaxWidth(style.Percent(100))).Label(pickerLabel).Value(current).Children(func() {
			hRow(t.Space.Rel.Atomic, func() {
				decorIcon(remixicon.Globe, 13, t.Color.FgSecondary)
				curTxt = ui.Text(current).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			}).Style(style.MinWidth(0))
		})
		tooltipOnParentIfTruncated(sel.Trigger, curTxt, current, t.Type.Caption, 400)
		sel.Popup(func(panel ui.Element) {
			panel.Style(style.MinWidth(180), style.MaxWidth(max(float32(220), min(float32(420), c.Size().Get().Width-32))))
			verticalFadeScroll("pairing-network", 220, pickerLabel, func() {
				for i, cand := range candidates {
					lbl, item, over := candLabel(cand), sel.Item(i), false
					item.Label(lbl).Children(func() { _, over = studioSelectItemRowFaded(lbl, i == idx, false) })
					callIf(over, func() { design.Tooltip(item, lbl) })
				}
			})
		})
	})
}
func (s *viewState) addNodeDialog() {
	t, title, hasReq, session := design.TokensOf(), tr("nodes.dialog.title"), len(s.nodes.pairingRequests) > 0, s.nodes.pairing
	active := session != nil && (session.ExpiresAt.IsZero() || time.Now().Before(session.ExpiresAt))
	s.nodeModalDialog(&s.nodes.addOpen, "add-node-dialog", "add-node-dialog-scroll", title, currentTheme().Space(146), true, func() {
		callIf(!hasReq && active && session.FormattedCode != "", func() { smBadge(session.FormattedCode, design.StateActive, badgeSoft) })
	}, func() {
		if hasReq {
			req := s.nodes.pairingRequests[0]
			callIf(s.nodes.approveRequestID != req.RequestID, func() { s.nodes.approveRequestID, s.nodes.approveDisplayName = req.RequestID, req.Hostname })
			hw := core.FormatNodeHardwareSummary(req.HardwareSummary, req.DeviceSnapshot)
			meta, src := joinParts(appendNonEmpty(nil, trim(req.OS+" "+req.Arch), hw)), pick(trim(req.SourceHint) != "", trf("nodes.pairing.source", "ip", req.SourceIP, "network", req.SourceHint), trf("nodes.pairing.source_ip_only", "ip", req.SourceIP))
			cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX))).Style(style.Radius(t.Radius.Control)).Children(func() {
				hRow(t.Space.Rel.Tight, func() {
					design.DotMatrix(design.DotMatrixOptions{Key: "pairing-confirm-dots-" + req.RequestID, Pattern: dots.PatternCheck, Lattice: dots.LatticeCircle, Size: 18, Grid: design.DotStatusGrid(18), Color: stateCol(design.StateSuccess), Enter: true, Morph: dots.MorphFly, Decorative: true})
					renderBrandOSIcon(req.OS, 16, t.Color.FgPrimary)
					truncText(req.Hostname, t.Type.CardTitle, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
					smBadge(req.FormattedCode, design.StateInfo, badgeSoft)
				})
				if meta != "" {
					svg, _ := resolveBrandHardwareIcon(hw)
					hRow(t.Space.Rel.Atomic, func() {
						callIf(svg != nil, func() { renderBrandHardwareIcon(hw, 13, remixicon.Cpu, t.Color.FgSecondary) })
						ui.Text(meta).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.Grow(1), style.MinWidth(0))
					}).Style(style.MinWidth(0))
				}
				captionNum(src)
			})
			monoFieldWithSubmit(tr("nodes.pairing.display_name"), "", tr("nodes.pairing.display_name_placeholder"), "", &s.nodes.approveDisplayName, s.act(func() { callIf(!s.busy, func() { s.submitPairingDecision(req, remote.PairingApprove) }) }))
			collapseReveal("pairing-confirm-error", s.nodes.pairingErr != nil, 0, func() { errorView(s.nodes.pairingErr) })
			return
		}
		segmentedField(tr("nodes.pairing.mode_label"), "", &s.nodes.pairMode, []design.NativeSelectOption[int]{{Value: 0, Label: tr("nodes.pairing.mode_cli")}, {Value: 1, Label: tr("nodes.pairing.mode_install")}})
		hWrap(t.Space.Rel.Tight, func() {
			mutedCaption(tr(pick(s.nodes.pairMode == 0, "nodes.pairing.cli_instructions", "nodes.pairing.install_instructions"))).Style(style.Grow(1), style.MinWidth(180))
			callIf(s.nodes.pairMode == 0 && session != nil && len(session.Candidates) > 1 && strings.Contains(session.Candidates[0].CLICommand, "--hub "), func() { s.pairingNetworkPicker(session.Candidates) })
		}).Style(style.MinHeight(t.Control.MD))
		collapseReveal("pairing-os-controls", s.nodes.pairMode != 0, 0, func() {
			hWrap(t.Space.Rel.Tight, func() {
				secondaryCaption(tr("nodes.pairing.os_label")).Style(style.SingleLine(true)).Role(ui.RoleNone)
				segmentedControl(tr("nodes.pairing.os_label"), &s.nodes.pairOS, []design.NativeSelectOption[int]{{Value: 0, Label: "macOS / Linux"}, {Value: 1, Label: "Windows"}})
				callIf(session != nil && len(session.Candidates) > 1, func() { ui.Box().Style(style.Grow(1)); s.pairingNetworkPicker(session.Candidates) })
			})
		})
		cmd := ""
		if active {
			var cand remote.PairingCandidate
			hasCand := len(session.Candidates) > 0
			callIf(hasCand, func() { cand = session.Candidates[max(0, min(s.nodes.pairCandidateIdx, len(session.Candidates)-1))] })
			if s.nodes.pairMode == 0 {
				cmd = cmp.Or(trim(cand.CLICommand), trim(session.CLICommand))
				setIf(&cmd, cmd == "" && cmp.Or(session.FormattedCode, session.Code) != "", "inferyardd node join "+cmp.Or(session.FormattedCode, session.Code))
			} else {
				cmd = pick(hasCand, pick(s.nodes.pairOS == 1, cand.WindowsCommand, cand.UnixCommand), pick(s.nodes.pairOS == 1, session.WindowsCommand, session.UnixCommand))
			}
		}
		ui.Box().Key("pairing-command-bar").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() { s.nodeCopyCommandStrip(cmd, "nodes.pairing.copy", t.Space.Inset.NestedY, true) })
		collapseReveal("pairing-error", s.nodes.pairingErr != nil, 0, func() { errorView(s.nodes.pairingErr) })
		stripMinH := max(t.Control.MD, max(t.Control.SM, captionLineHeight()*2)) + t.Space.Rel.Atomic*2
		design.ApplyMaterial(ui.Row().Key("pairing-status-strip").Style(style.Width(style.Fill), style.MinHeight(stripMinH), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control), siblingPositionTransition()), design.MaterialSunken).Children(func() {
			if active || s.nodes.pairingLoading {
				centerBox(16, 16, func() { design.DotLoader(dots.PatternRadar, 16, stateCol(design.StateActive), "") })
				if active && session != nil {
					truncText(trf("nodes.pairing.waiting", "code", session.FormattedCode), t.Type.Caption, 400, t.Color.FgPrimary, true).Style(style.Grow(1))
					callIf(!session.ExpiresAt.IsZero(), func() {
						c, exp := ui.Current(), session.ExpiresAt
						fmtCD := func() string {
							rem := max(0, int(time.Until(exp).Round(time.Second).Seconds()))
							return fmt.Sprintf("%02d:%02d", rem/60, rem%60)
						}
						cdSig := ui.NewSignal(fmtCD())
						if c != nil {
							var cancel, tick func()
							stopped := false
							tick = func() {
								if stopped {
									return
								}
								if rem := time.Until(exp); rem <= 0 {
									cdSig.Set("")
									s.notifyAsync()
								} else {
									cancel = c.After(min(rem+10*time.Millisecond, pick(rem%time.Second <= 0, time.Second, rem%time.Second)), func() { cancel = nil; callIf(!stopped, func() { cdSig.Set(fmtCD()); tick() }) })
								}
							}
							tick()
							ui.OnCleanup(func() { stopped = true; callIf(cancel != nil, func() { cancel(); cancel = nil }) })
						}
						ui.Textf("%s", cdSig).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true))
					})
				} else {
					truncText(tr("common.dots.loading"), t.Type.Caption, 400, t.Color.FgSecondary, false).Style(style.Grow(1))
				}
			} else {
				centerBox(16, 16, func() { decorIcon(remixicon.Clock, 15, stateCol(design.StateWarning)) })
				mutedCaption(tr("nodes.pairing.expired")).Style(style.Grow(1), style.MinWidth(0))
			}
			outlineIconButton(remixicon.RefreshCw, tr("nodes.pairing.refresh")).Disabled(s.nodes.pairingLoading).OnClick(s.act(s.refreshNodePairing))
		})
	},
		func() {
			if hasReq {
				req := s.nodes.pairingRequests[0]
				dangerButton(tr("nodes.pairing.reject")).OnClick(s.act(func() { s.submitPairingDecision(req, remote.PairingReject) }))
				primaryButton(tr("nodes.pairing.approve")).OnClick(s.act(func() { s.submitPairingDecision(req, remote.PairingApprove) }))
				return
			}
			button(tr("common.close")).OnClick(s.act(func() { s.nodes.addOpen = false }))
		},
	)
}
func (s *viewState) remoteLogDialog() {
	c, t := ui.Current(), design.TokensOf()
	studioDialogWidth(&s.nodes.logOpen, design.DialogOptions{Label: s.nodes.logTitle}, currentTheme().Space(150), func(panel ui.Element) {
		panel.Key("remote-log-dialog").Style(style.MaxWidth(style.Percent(92)))
		winH := c.Size().Get().Height
		logH := min(float32(420), max(float32(220), winH*0.52))
		setIf(&logH, winH > 0, min(logH, max(float32(140), winH-160)))
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.NoShrink(true)).Children(func() {
			design.TooltipIfTruncated(heading(s.nodes.logTitle, 2).Style(style.Width(style.Fill), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), s.nodes.logTitle, s.nodes.logTitle, t.Type.CardTitle, true)
		})
		frame := design.ApplyMaterial(ui.Column().Key("remote-log-scroll-frame").Style(style.Width(style.Fill), style.Grow(1), style.Height(logH), style.MinHeight(logH), style.Overflow(style.Clip)), design.MaterialSunken)
		logScroll := derefOr(pageWindowState("remote-log-scroll-st", ui.NewScrollState))
		callIf(logScroll == nil, func() { logScroll = ui.NewScrollState() })
		frame.Children(func() {
			sc := ui.ScrollView().Style(style.Overflow(style.ScrollBoth), style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Dynamic(func() style.Attr {
				return style.BorderWidth(style.Pad(0, pick(logScroll.MaxY() > 0.5, scrollbarGutter, float32(0)), pick(logScroll.MaxX() > 0.5, scrollbarGutter, float32(0)), 0))
			}), style.BorderColor(style.Transparent)).Key("remote-log-scroll").TrackScroll(logScroll).Scrollbars(false)
			sc.Children(func() {
				ui.Column().Style(style.Padding(t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedX)).Children(func() {
					ui.Text(s.nodes.logText).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoWrap(true)).Selectable()
				})
			})
			design.RenderOverlayScrollbars(frame, sc, design.OverlayScrollbarOptions{Key: "remote-log", Scroll: logScroll, Vertical: true, Horizontal: true, HitZoneWidth: scrollbarGutter, SurfaceColor: t.Color.Sunken})
		})
		cardDivider()
		dialogActionsRow(func() {
			outlineButton(tr("common.copy")).Disabled(s.nodes.logText == "").OnClick(s.act(func() { s.copyNodeText(s.nodes.logText) }))
			button(tr("common.close")).OnClick(s.act(func() { s.nodes.logOpen = false }))
		}).Style(style.NoShrink(true))
	})
}
func (s *viewState) renderRemoveNodeDialog() {
	node, ok := s.findNode(s.nodes.removeTargetID)
	setIf(&s.nodes.removeOpen, !ok && s.nodes.removeOpen, false)
	t, nodeID := design.TokensOf(), node.Record.NodeID
	s.nodeModalDialog(&s.nodes.removeOpen, "remove-node-dialog", "remove-node-dialog-scroll", tr("nodes.remove.title"), currentTheme().Space(136), ok, nil, func() {
		statusText, statusKind := s.nodeStatusBadge(node)
		cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX))).Style(style.Radius(t.Radius.Control)).Children(func() {
			renderBrandOSIcon(nodeOSHint(node), 18, t.Color.FgSecondary)
			vGrow(t.Space.Rel.Atomic, func() {
				truncTextMiddle(s.nodeName(node), t.Type.CardTitle, 700, t.Color.FgPrimary, false)
				if hw := s.nodeHardwareLabel(node); hw != "" {
					renderHardwareCaptionLine(nodeGPUHint(node, hw), hw+" · "+nodeTargetPlatform(node), true)
				}
			})
			smBadge(statusText, statusKind, badgeDot).Style(style.MinWidth(nodeStatusBadgeMinWidth()))
		})
		prettyText(tr("nodes.remove.desc")).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
		tunnels, cached := countWhere(s.nodes.tunnels, func(tn remote.TunnelInfo) bool { return tn.NodeID == nodeID }), countWhere(s.reportSummaries(), func(rep core.UnifiedReportSummary) bool { return rep.IsRemote && rep.NodeID == nodeID })
		if isActive := s.activeNode().Record.NodeID == nodeID; tunnels > 0 || isActive {
			warnNoticeStrip(t.Space.Rel.Atomic, func(accent style.Color) {
				impact := func(icon func() *ui.SVG, text string) {
					hCenter(t.Space.Rel.Atomic, func() {
						decorIcon(icon, 14, accent)
						prettyText(text).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0))
					}).Style(style.Width(style.Fill), style.MinWidth(0))
				}
				callIf(tunnels > 0, func() { impact(remixicon.Link, trf("nodes.remove.impact_tunnels", "count", tunnels)) })
				callIf(isActive, func() { impact(remixicon.Info, tr("nodes.remove.impact_active")) })
			})
		}
		callIf(cached > 0, func() {
			studioCheckbox(&s.nodes.removeCleanCache, trf("nodes.remove.clean_reports", "count", cached)).Disabled(s.busy)
		})
	},
		func() {
			button(tr("common.cancel")).Disabled(s.busy).OnClick(s.act(func() { s.nodes.removeOpen, s.nodes.removeTargetID = false, "" }))
			dangerButton(tr("nodes.remove.confirm")).Disabled(s.busy).OnClick(s.act(func() {
				remove, setActive := s.nodes.removeNodeFn, s.nodes.setActiveNodeFn
				callIf(s.service != nil && remove == nil, func() { remove = s.service.RemoveNodeWithOptions })
				callIf(s.service != nil && setActive == nil, func() { setActive = s.service.SetActiveViewNodeID })
				if !ok || nodeID == core.LocalNodeID || s.busy || remove == nil {
					return
				}
				wasActive, cleanCache := s.nodes.activeID == nodeID, s.nodes.removeCleanCache
				s.runRemoteSnap("remove-node", "", true, func() (string, *core.ApiError, func()) {
					if err := remove(nodeID, core.NodeRemoveOptions{CleanCachedReports: cleanCache}); err != nil {
						return "", err, nil
					}
					callIf(wasActive && setActive != nil, func() { _ = setActive(core.LocalNodeID) })
					return l10n.TRf("nodes.toast.removed", "node", nodeDisplayName(node)), nil, func() {
						s.nodes.removeOpen, s.nodes.removeTargetID, s.nodes.remoteReportExclusivities = false, "", nil
						callIf(s.nodes.configNodeID == nodeID, func() { s.nodes.configOpen, s.nodes.configNodeID = false, "" })
						delete(s.nodes.downloadRequests, nodeID)
						callIf(s.nodes.activeID == nodeID, func() { s.nodes.activeID = core.LocalNodeID; s.resetTargetTransientSelections() })
					}
				})
			}))
		},
	)
}
func (s *viewState) renderAddRemoteDirDialog() {
	node, ok := s.findNode(s.nodes.addDirNodeID)
	setIf(&s.nodes.addDirOpen, !ok && s.nodes.addDirOpen, false)
	bindSignal(&s.nodes.addDirDraft, true)
	title, trimmed := pick(ok, trf("nodes.lib.add_dir_title", "node", s.nodeName(node)), tr("nodes.lib.add_model_dir")), trim(s.nodes.addDirDraft)
	valid := ok && nodeModelDirAbsolute(node, trimmed)
	submit := s.act(func() {
		callIf(!s.busy && node.Online && valid, func() { s.changeNodeModelRoot(node, trimmed, false) })
	})
	s.nodeModalDialog(&s.nodes.addDirOpen, "add-remote-dir-dialog", "add-remote-dir-dialog-scroll", title, currentTheme().Space(128), ok, nil, func() {
		mutedCaption(tr("nodes.lib.add_dir_desc"))
		monoFieldWithSubmit(tr("nodes.lib.add_dir_label"), "", pick(nodeUsesWindowsPaths(node), `E:\LLM-Models`, "/data/llm-models"), pick(trimmed != "" && !valid, tr("nodes.lib.path_absolute"), ""), &s.nodes.addDirDraft, submit)
	}, func() {
		button(tr("common.cancel")).Disabled(s.busy).OnClick(s.act(func() { s.nodes.addDirOpen = false }))
		primaryButton(tr("nodes.lib.add_dir_confirm")).Disabled(s.busy || !node.Online || !valid).OnClick(submit)
	})
}

// Node CLI upgrade controls & error normalization.
var nodeUpgradeErrorKeys = map[string]string{"method_not_found": "nodes.upgrade.err.manual", "run_active": "nodes.upgrade.err.busy", "upgrade_in_progress": "nodes.upgrade.err.in_progress", "cli_upgrade_failed": "nodes.upgrade.err.failed", "node_upgrade_timeout": "nodes.upgrade.err.timeout", "node_upgrade_version_mismatch": "nodes.upgrade.err.mismatch", "runtime_checksum_mismatch": "nodes.upgrade.err.checksum_mismatch", "untrusted_download_host": "nodes.upgrade.err.untrusted_host"}

func (s *viewState) nodeUpgradeVisible(node core.NodeSnapshot) (bool, bool) {
	running := s.actionBusy("upgrade-node-" + node.Record.NodeID)
	vis := node.Record.NodeID != core.LocalNodeID && (running || (node.Online && s.nodeCLIOutdated(node)))
	return vis, vis && running
}
func (s *viewState) upgradeRemoteNode(node core.NodeSnapshot) {
	fn := s.nodes.upgradeNodeFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.UpgradeNode })
	if node.Record.NodeID == core.LocalNodeID || !node.Online || s.busy || !s.nodeCLIOutdated(node) || fn == nil {
		return
	}
	id := node.Record.NodeID
	s.performRemoteAction("upgrade-node-"+id, func() (string, *core.ApiError) {
		rec, err := fn(s.nodeContext(), id)
		if err != nil {
			return "", nodeUpgradeError(err)
		}
		s.syncNodeStateFromBG(false)
		return l10n.TRf("nodes.upgrade.done", "node", nodeDisplayName(node), "version", strings.TrimPrefix(rec.CLIVersion, "v")), nil
	})
}
func cloneErrorDetails(src map[string]any) map[string]any {
	return pick(len(src) == 0, map[string]any{}, maps.Clone(src))
}
func nodeUpgradeError(e *core.ApiError) *core.ApiError {
	if e == nil {
		return nil
	}
	out, code, ver := *e, e.Code, strings.TrimPrefix(core.Version, "v")
	if code == "cli_upgrade_unsupported" {
		reason, manualCmd := trim(stringDetail(e.Details, "reason")), trim(stringDetail(e.Details, "manual_command"))
		unknownDir, _ := e.Details["state_dir_unknown"].(bool)
		out.Details = cloneErrorDetails(e.Details)
		if reason == "legacy_agent" || unknownDir || manualCmd == "" {
			cmd := cmp.Or(manualCmd, core.NodeManualInstallOnlyCommand(core.Version))
			out.Message, out.Details["manual_command"], out.Details["state_dir_unknown"] = l10n.TRf(pick(reason == "legacy_agent", "nodes.upgrade.err.unsupported_legacy_agent", "nodes.upgrade.err.unsupported_legacy"), "command", cmd), cmd, true
		} else {
			out.Message = l10n.TRf("nodes.upgrade.err.unsupported", "command", manualCmd)
		}
		return &out
	}
	if reason := trim(stringDetail(e.Details, "reason")); code == "conflict" && reason != "" {
		if _, ok := nodeUpgradeErrorKeys[reason]; ok {
			code, out.Code = reason, reason
		} else if label := conflictReasonLabel(reason); label != "" {
			out.Message = label
			return &out
		}
	}
	if key, ok := nodeUpgradeErrorKeys[code]; ok {
		reason, detail := l10n.TRf(key, "version", ver), trim(e.Message)
		out.Message, out.Details = reason, cloneErrorDetails(e.Details)
		out.Details[internalErrorScopeKey] = "node_upgrade"
		callIf(e.Code == "cli_upgrade_failed" && detail != "" && !isBoilerplateErrorMessage(e.Code, detail, e.Details), func() {
			out.Message = l10n.TRf("nodes.lib.dl_error_detail", "reason", reason, "detail", detail)
			callIf(trim(stringDetail(out.Details, "detail")) == "", func() { out.Details["detail"] = detail })
		})
		return &out
	}
	if msg, known := humanKnown(e.Code); known && e.Message != "" && e.Message != msg {
		callIf(trim(stringDetail(e.Details, "detail")) == "" && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details), func() {
			out.Details = cloneErrorDetails(e.Details)
			out.Details["detail"] = trim(e.Message)
		})
		out.Message = msg
		return &out
	}
	return e
}

// Node metadata helpers & sidebar node switcher.
func nodeDisplayName(node core.NodeSnapshot) string {
	return cmp.Or(trim(node.Record.DisplayName), trim(node.Record.Hostname), node.Record.NodeID)
}
func nodeHardware(snapshot deviceObject) deviceObject {
	if snapshot == nil {
		return nil
	}
	return pick(len(snapshot.object("hardware")) > 0, snapshot.object("hardware"), snapshot)
}
func (s *viewState) nodeName(node core.NodeSnapshot) string {
	name := trim(node.Record.DisplayName)
	return pick(node.Record.NodeID == core.LocalNodeID && (name == "" || name == core.LocalNodeID), tr("nodes.role.local"), nodeDisplayName(node))
}
func (s *viewState) nodeHardwareLabel(node core.NodeSnapshot) string {
	if summary := core.FormatNodeHardwareSummary(node.Record.HardwareSummary, node.DeviceSnapshot.Snapshot); summary != "" {
		return summary
	}
	if snap, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot); snap != nil && err == nil {
		if summary := s.hardwareCompactSummary(snap, nil); summary != "" {
			return summary
		}
	}
	return nodeTargetPlatform(node)
}
func (s *viewState) nodeChecking(nodeID string) bool {
	return s.nodes.checkAllBusy || s.nodes.checking[nodeID] || (nodeID == core.LocalNodeID && (s.device.Refreshing || s.actionBusy("refresh-device")))
}
func (s *viewState) nodeStatusBadge(node core.NodeSnapshot) (string, design.StateKind) {
	if s.nodeChecking(node.Record.NodeID) {
		return tr("nodes.status.checking"), design.StateActive
	}
	if !node.Online {
		return tr("nodes.remote.offline"), design.StateNeutral
	}
	return pick(node.LatencyMS != nil, trf("nodes.status.online_ms", "ms", derefOr(node.LatencyMS)), tr("nodes.remote.online")), design.StateSuccess
}
func (s *viewState) nodeCLIVersion(node core.NodeSnapshot) string {
	if node.Record.NodeID == core.LocalNodeID {
		if ver := strings.TrimPrefix(emptyTrim(s.ready.CLI.Version), "v"); ver != "" {
			return ver
		}
		if s.ready.CLI.Status != "" {
			return ""
		}
	}
	return strings.TrimPrefix(trim(node.Record.CLIVersion), "v")
}
func (s *viewState) nodeCLIOutdated(node core.NodeSnapshot) bool {
	return pick(node.Record.NodeID == core.LocalNodeID, s.ready.CLI.Status == "outdated", core.NodeCLIOutdated(strings.TrimPrefix(node.Record.CLIVersion, "v"), strings.TrimPrefix(core.Version, "v")))
}
func (s *viewState) formatNodeAgo(ts time.Time) string {
	if ts.IsZero() {
		return tr("nodes.last_seen_unknown")
	}
	switch diff := s.currentTime().Sub(ts); {
	case diff < time.Minute:
		return tr("nodes.time.just_now")
	case diff < time.Hour:
		return trf("common.time.minutes_ago", "count", max(1, int(diff.Minutes())))
	case diff < 24*time.Hour:
		return trf("common.time.hours_ago", "count", max(1, int(diff.Hours())))
	default:
		return trf("nodes.time.days_ago", "count", max(1, int(diff.Hours()/24)))
	}
}
func renderHardwareCaptionLine(gpuHint, text string, withTooltip bool) ui.Element {
	t := design.TokensOf()
	var el ui.Element
	renderText := func(grow bool) {
		el = ui.Text(text).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
		callIf(grow, func() { el.Style(style.Grow(1)) })
		callIf(withTooltip, func() { design.TooltipIfTruncated(el, text, text, t.Type.Caption, false) })
	}
	if svg, _ := resolveBrandHardwareIcon(gpuHint); gpuHint != "" && svg != nil {
		hRow(t.Space.Rel.Atomic, func() { renderBrandHardwareIcon(gpuHint, 12, remixicon.Cpu, t.Color.FgSecondary); renderText(true) }).Style(style.MinWidth(0))
		return el
	}
	renderText(false)
	return el
}
func tooltipIfAnyTruncated(parent, el1 ui.Element, t1 string, s1 float32, w1 int, el2 ui.Element, t2 string, s2 float32, w2 int) {
	if !parent.Valid() {
		return
	}
	if parts := nonEmptyStrings(pick(t1 != "" && design.ElementTextTruncated(el1, t1, t1, s1, w1), t1, ""), pick(t2 != "" && design.ElementTextTruncated(el2, t2, t2, s2, w2), t2, "")); len(parts) > 0 {
		tip := strings.Join(parts, "\n")
		parent.Description(tip)
		design.TooltipVisualStyled(parent, tip, design.TooltipStyleOptions{FontSize: design.TokensOf().Type.Caption, AlignStart: true, ShowArrow: true})
	}
}
func nodeLiveGhostBtn(busy bool, pat dots.PatternName, busyCol style.Color, icon func() *ui.SVG, col style.Color, tip, name string, disabled bool, onClick func()) {
	b := design.Button("", design.ButtonGhost).Style(style.Width(28), style.Height(28), style.Padding(0), style.Radius(design.TokensOf().Radius.Control)).Label(tip + " · " + name).Disabled(disabled)
	b.Children(func() {
		if busy {
			design.DotLoader(pat, 14, busyCol, "")
		} else {
			decorIcon(icon, 14, col)
		}
	}).OnClick(onClick)
	design.Tooltip(b, tip)
}
func nodeGhostBtn(icon func() *ui.SVG, col style.Color, tip, name string, onClick func()) {
	nodeLiveGhostBtn(false, dots.PatternOrbit, style.Color{}, icon, col, tip, name, false, onClick)
}
func statusDot(sz float32, kind design.StateKind) {
	ui.Box().Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.Radius(design.TokensOf().Radius.Full), style.Background(stateCol(kind)))
}
func (s *viewState) nodeSwitcher() {
	t, active, nodes := design.TokensOf(), s.activeNode(), s.nodes.snapshots
	callIf(len(nodes) == 0, func() { nodes = []core.NodeSnapshot{active} })
	dotKindFor := func(checking, online bool) design.StateKind {
		return pick(checking, design.StateActive, pick(online, design.StateSuccess, design.StateNeutral))
	}
	closeSw := func(fn func()) func() { return s.act(func() { s.nodes.switcherOpen = false; fn() }) }
	vStack(t.Space.Rel.Atomic, func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(0, t.Space.Inset.ControlY), style.Gap(t.Space.Rel.Atomic)), func() {
			ui.Text(tr("nodes.switcher.label")).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			iconButton(remixicon.Eye, tr("nodes.action.config_current"), design.IconButtonCompact).Style(style.Width(24), style.Height(24), style.Padding(0)).OnClick(closeSw(func() { s.openNodeConfig(active.Record.NodeID) }))
			iconButton(remixicon.Plus, tr("nodes.dialog.title"), design.IconButtonCompact).Style(style.Width(24), style.Height(24), style.Padding(0)).OnClick(closeSw(s.openAddNodeDialog))
		})
		activeChecking, activeName, activeHW := s.nodeChecking(active.Record.NodeID), s.nodeName(active), s.nodeHardwareLabel(active)
		trigger := ui.Row().Key("node-switcher-trigger").Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control), style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(pick(s.nodes.switcherOpen, t.Color.BorderStrong, t.Color.BorderDefault)), style.Hover(style.BorderColor(t.Color.BorderStrong)), style.Pressed(style.Background(t.Color.SurfacePressed), style.BorderColor(t.Color.BorderStrong))).Role(ui.RolePopUpButton).Focusable().Expanded(s.nodes.switcherOpen).Label(tr("nodes.switcher.list_aria")).Value(activeName)
		trigger.OnClick(s.act(func() { next := !s.nodes.switcherOpen; s.closeSidebarPopoversExcept(nil); s.nodes.switcherOpen = next }))
		var nameEl, hwEl ui.Element
		trigger.Children(func() {
			vGrow(t.Space.Rel.Atomic, func() {
				hRow(t.Space.Rel.Atomic, func() {
					centerBox(12, 12, func() {
						if activeChecking {
							design.DotLoader(dots.PatternRadar, 12, stateCol(design.StateActive), "")
						} else {
							statusDot(7, dotKindFor(false, active.Online))
						}
					})
					centerBox(14, 14, func() { renderBrandOSIcon(nodeOSHint(active), 13, t.Color.FgSecondary) })
					nameEl = ui.Text(activeName).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				}).Style(style.MinWidth(0))
				ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(captionLineHeight())).Children(func() {
					callIf(activeHW != "", func() { hwEl = renderHardwareCaptionLine(distinctNodeGPUHint(active, activeHW), activeHW, false) })
				})
			})
			decorIcon(pick(s.nodes.switcherOpen, remixicon.ChevronUp, remixicon.ChevronDown), 14, t.Color.FgSecondary)
		})
		tooltipIfAnyTruncated(trigger, nameEl, activeName, t.Type.Body, 700, hwEl, activeHW, t.Type.Caption, 400)
		popW := currentTheme().Space(112)
		studioPopover(trigger, &s.nodes.switcherOpen, popoverMotion{kind: design.MotionMenu, width: popW}, func(panel ui.Element) {
			panel.Style(style.Margin(t.Space.Rel.Atomic, 0, 0, 0), style.Width(popW), style.MaxWidth(style.Percent(96))).Label(tr("nodes.switcher.list_aria"))
			popoverBody(panel, func() {
				online := countWhere(nodes, func(n core.NodeSnapshot) bool { return n.Online })
				hasRemove, hasUpgrade := slices.ContainsFunc(nodes, func(n core.NodeSnapshot) bool { return n.Record.NodeID != core.LocalNodeID }), slices.ContainsFunc(nodes, func(n core.NodeSnapshot) bool { v, _ := s.nodeUpgradeVisible(n); return v })
				searchSt := cmp.Or(pageWindowState("node-switcher-search", func() selectSearchState { return selectSearchState{} }), &selectSearchState{})
				var statusSlotW float32
				for _, smp := range []string{tr("nodes.status.checking"), tr("nodes.remote.offline"), tr("nodes.role.local"), trf("nodes.status.latency_short", "ms", 999)} {
					statusSlotW = max(statusSlotW, tabularSampleWidth(smp, t.Type.ShellLabel, 400))
				}
				ui.Column().Key("node-switcher-popover-body").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), sizeHeightTransition()).Children(func() {
					design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
						ui.Text(tr("nodes.popover.title")).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
						truncText(trf("nodes.popover.summary", "online", online, "total", len(nodes)), t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.Grow(1))
						refreshIconButton(tr("nodes.popover.check_all"), s.nodes.checkAllBusy).Style(style.Width(28), style.Height(28)).Disabled(s.busy || s.nodes.checkAllBusy || len(s.nodes.checking) > 0).OnClick(s.act(func() { s.probeNodes("", false) }))
					})
					if len(nodes) >= selectSearchThreshold {
						bindSignal(&searchSt.query, true)
						ph := tr("common.select.search_placeholder")
						studioTextBox(&searchSt.query, design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: ph}).Key("node-switcher-search-box").Style(style.Width(style.Fill)).Label(tr("nodes.popover.title") + " · " + ph)
					} else {
						searchSt.query = ""
					}
					matched := 0
					verticalFadeScrollBleed("node-switcher-list", 310, tr("nodes.switcher.list_aria"), t.Card.Padding, func() {
						vStack(t.Space.Rel.Atomic, func() {
							for _, nCopy := range nodes {
								node := nCopy
								if !selectQueryMatches(searchSt.query, s.nodeName(node), s.nodeHardwareLabel(node)) {
									continue
								}
								matched++
								nid, name, selected := node.Record.NodeID, s.nodeName(node), node.Record.NodeID == active.Record.NodeID
								isLocal, checking := nid == core.LocalNodeID, s.nodeChecking(nid)
								dotKind, statusColor := dotKindFor(checking, node.Online), pick(checking, stateCol(design.StateActive), t.Color.FgTertiary)
								statusText := pick(checking, tr("nodes.status.checking"), pick(isLocal && name != tr("nodes.role.local"), tr("nodes.role.local"), pick(!node.Online, tr("nodes.remote.offline"), pick(node.LatencyMS != nil, trf("nodes.status.latency_short", "ms", derefOr(node.LatencyMS)), ""))))
								svcs, dls := countWhere(node.Services, func(sv core.EngineState) bool { return engineLocked(sv.State) }), countWhere(node.Downloads, func(dl core.RemoteDownloadTask) bool { return !terminal(dl.State) })
								hwText := joinParts(nonEmptyStrings(s.nodeHardwareLabel(node), pick(!node.Online, pick(node.Record.LastSeenAt != nil && !derefOr(node.Record.LastSeenAt).IsZero(), trf("nodes.last_seen", "time", s.formatNodeAgo(derefOr(node.Record.LastSeenAt))), tr("nodes.last_seen_unknown")), pick(svcs > 0, trf("nodes.activity.services", "count", svcs), "")), pick(dls > 0, trf("nodes.activity.downloads", "count", dls), "")))
								row := ui.Row().Key("switcher-row-" + nid).Style(append([]style.Attr{style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(0, t.Space.Inset.NestedY, 0, 0), style.Radius(t.Radius.Control), siblingPositionTransition()},
									pick(selected, []style.Attr{style.Background(t.Color.AccentSelection)}, []style.Attr{style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed))})...)...)
								row.Children(func() {
									selBtn := ui.Row().Key("switcher-sel-"+nid).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).FocusRingOffset(-2).Role(ui.RoleButton).Focusable().AccessSelected(selected).Label(tr("nodes.action.switch") + " · " + name).OnClick(closeSw(func() { s.selectViewNode(nid) }))
									var rNameEl, rHWEl ui.Element
									selBtn.Children(func() {
										centerBox(34, 34, func() {
											centerBox(32, 32, func() {
												renderBrandOSIcon(nodeOSHint(node), 16, pick(selected, t.Color.FgPrimary, t.Color.FgSecondary))
											}).Style(style.Radius(t.Radius.Control), style.Background(pick(selected, t.Color.Elevated, t.Color.Sunken)), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
											centerBox(10, 10, func() { statusDot(7, dotKind) }).Style(style.Position(style.Absolute), style.Bottom(0), style.Right(0), style.Radius(t.Radius.Full), style.Background(t.Color.Elevated))
										})
										vGrow(t.Space.Rel.Atomic, func() {
											hRow(t.Space.Rel.Tight, func() {
												ui.Box().Style(style.Basis(boldStableWidth(name, t.Type.Body)), style.Shrink(1), style.MinWidth(0), style.Align(style.Start)).Children(func() {
													rNameEl = ui.Text(name).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
													callIf(selected, func() { rNameEl.Style(style.FontWeight(style.Bold)) })
												})
												if ver := s.nodeCLIVersion(node); s.nodeCLIOutdated(node) && ver != "" {
													keyedWrap("switcher-outdated-"+nid, collapseTransition(), func() { smBadge("v"+ver, design.StateWarning, badgeSoft) })
												}
												ui.Box().Style(style.MinWidth(statusSlotW), style.NoShrink(true), style.Align(style.Start), style.Justify(style.Center)).Children(func() {
													callIf(statusText != "", func() {
														ui.Text(statusText).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(statusColor), style.SingleLine(true))
													})
												})
												ui.Spacer()
												centerBox(14, 14, func() { callIf(selected, func() { decorIcon(remixicon.Check, 14, t.Color.Accent) }) })
											}).Style(style.MinWidth(0), style.MinHeight(badgeRowMinHeight()))
											hRow(t.Space.Rel.Atomic, func() {
												callIf(hwText != "", func() { rHWEl = renderHardwareCaptionLine(distinctNodeGPUHint(node, hwText), hwText, false) })
											}).Style(style.MinWidth(0), style.MinHeight(captionLineHeight()))
										})
									})
									tooltipIfAnyTruncated(selBtn, rNameEl, name, t.Type.Body, pick(selected, 700, 400), rHWEl, hwText, t.Type.Caption, 400)
									tooltipRow(t.Space.Rel.Atomic, func() {
										callIf(hasUpgrade, func() {
											centerBox(28, 28, func() {
												if vis, running := s.nodeUpgradeVisible(node); vis {
													nodeLiveGhostBtn(running, dots.PatternOrbit, t.Color.Accent, remixicon.CircleArrowUp, t.Color.Accent, tr(pick(running, "nodes.upgrade.running", "nodes.upgrade.action")), nodeDisplayName(node), running || s.busy, s.act(func() { s.upgradeRemoteNode(node) }))
												}
											}).Key("node-upgrade-slot-" + nid).Style(collapseTransition())
										})
										hShrink(t.Space.Rel.Atomic, func() {
											nodeLiveGhostBtn(checking, dots.PatternRadar, stateCol(design.StateActive), remixicon.RefreshCw, t.Color.FgSecondary, tr("nodes.action.check"), name, checking || s.busy, s.act(func() { s.checkNode(nid) }))
											nodeGhostBtn(remixicon.Eye, t.Color.FgSecondary, tr("nodes.action.config"), name, closeSw(func() { s.openNodeConfig(nid) }))
											if hasRemove && !isLocal {
												nodeGhostBtn(remixicon.Trash, stateCol(design.StateDanger), tr("nodes.action.remove"), name, closeSw(func() { s.requestRemoveNode(nid) }))
											} else if hasRemove {
												ui.Box().Style(style.Width(28), style.Height(28), style.NoShrink(true))
											}
										}).Key("node-actions-trailing-" + nid).Style(siblingPositionTransition())
									})
								})
							}
						})
					})
					callIf(matched == 0, func() { studioSelectNoMatch(searchSt.query, len(nodes)) })
					cardDivider()
					addLabel := tr("nodes.switcher.add")
					addRow := ui.Row().Key("popover-add-node").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().Label(addLabel)
					applyHoverPressBg(addRow, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false).OnClick(closeSw(s.openAddNodeDialog)).Children(func() {
						centerBox(34, 20, func() { decorIcon(remixicon.Plus, 14, t.Color.Accent) })
						addTxt := ui.Text(addLabel).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
						tooltipOnParentIfTruncated(addRow, addTxt, addLabel, t.Type.Body, 400)
					})
				})
			})
		}, ui.Placement{Side: ui.SideBottom, Align: style.Start, EdgeMargin: t.Space.Rel.Group})
	}).Style(style.MinWidth(0))
}
