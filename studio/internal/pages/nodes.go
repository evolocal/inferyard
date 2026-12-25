package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/proxy"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

const nodeReconnectCommand = "inferyardd node connect"

var (
	ndNoop                 = func() {}
	ndOI                   = outlineIconButton
	remoteStarterGGUFRepos = map[string][2]string{"qwen36": {"Qwen3.6-35B-A3B-MTP-GGUF", "Qwen3.6-35B-A3B"}, "lfm25": {"LFM2.5-24B-A2B-GGUF", "LFM2.5-24B-A2B"}, "gemma4": {"gemma-4-26B-A4B-it-GGUF", "gemma-4-26B-A4B-it"}, "flint": {"flint-GGUF", "flint"}}
	pairingNetworkKeys     = dlSM{"LAN": "common.lan", "Tailscale": "nodes.pairing.net.tailscale", "mDNS": "nodes.pairing.net.mdns", "Public": "nodes.pairing.net.public", "DNS": "nodes.pairing.net.dns"}
	nodeUpgradeErrorKeys   = dlSM{"method_not_found": "nodes.upgrade.err.manual", "run_active": "nodes.upgrade.err.busy", "upgrade_in_progress": "nodes.upgrade.err.in_progress", "cli_upgrade_failed": "nodes.upgrade.err.failed", "node_upgrade_timeout": "nodes.upgrade.err.timeout", "node_upgrade_version_mismatch": "nodes.upgrade.err.mismatch", "runtime_checksum_mismatch": "nodes.upgrade.err.checksum_mismatch", "untrusted_download_host": "nodes.upgrade.err.untrusted_host"}
)

type (
	ndOpt         = design.NativeSelectOption[string]
	ndSnap        = core.NodeSnapshot
	ndUrep        = core.UnifiedReportSummary
	ndSvc         = core.EngineState
	ndTun         = remote.TunnelInfo
	ndReq         = core.NodeDownloadStartRequest
	ndMod         = inferyard.ScannedModel
	ndRoot        = inferyard.ScannedRoot
	ndIc          = func() *ui.SVG
	ndF           = func()
	nodeViewState struct {
		switcherOpen, checkAllBusy, configOpen, configCleanConfirm, removeOpen, removeCleanCache, addDirOpen, hwExpanded, remoteEngineUpgradeExplicit, tunnelsOpen, addOpen bool
		pairingLoading, reportsLoaded, comparePickerOpen, compareOpen, compareLoading, cleanNodeConfirm, cleanCacheConfirm, logOpen, reportSyncOpen, tsnetBusy              bool
		tsnetStatus                                                                                                                                                         remote.TSNetStatus
		pairMode, pairOS, pairCandidateIdx                                                                                                                                  int
		pairingSeq, logReqSeq                                                                                                                                               uint64
		configNodeID, configNameDraft, configWorkspaceDraft, removeTargetID, addDirNodeID, addDirDraft, remoteModelSource, remoteCustomURL                                  string
		remoteModelDetails, remoteEngineDetails, remoteEngineUpgradePath, activeID, copiedCommand, approveRequestID, approveDisplayName, catalogNodeID                      string
		compareLeftRef, compareRightRef, logTitle, logText                                                                                                                  string
		copiedUntil                                                                                                                                                         time.Time
		remoteEngineSelection                                                                                                                                               downloadsUIState
		checking, engineUpdatesChecking, remoteReportExclLoading                                                                                                            map[string]bool
		remoteReportExclusivities                                                                                                                                           dlSM
		downloadRequests                                                                                                                                                    map[string]map[string]ndReq
		engineUpdateTargets                                                                                                                                                 map[string]dlSM
		engineUpdates                                                                                                                                                       map[string]core.EngineUpdatesStatus
		recentServices                                                                                                                                                      map[string][]core.ServicePreset
		snapshots                                                                                                                                                           []ndSnap
		tunnels                                                                                                                                                             []ndTun
		pairing                                                                                                                                                             *remote.PairingSession
		pairingRequests                                                                                                                                                     []remote.PairingRequest
		pairingErr, compareErr                                                                                                                                              *core.ApiError
		catalog                                                                                                                                                             []dlFam
		unifiedReports                                                                                                                                                      []ndUrep
		comparison                                                                                                                                                          *core.ReportComparison
		checkEngineUpdatesFn                                                                                                                                                func(context.Context, string) (core.EngineUpdatesStatus, *core.ApiError)
		updateEngineFn, cancelDownloadFn                                                                                                                                    func(context.Context, string, string) (dlRemTask, *core.ApiError)
		renameNodeFn                                                                                                                                                        func(string, string) (core.NodeRecord, *core.ApiError)
		probeNodeFn                                                                                                                                                         func(context.Context, string) (core.NodeProbeResult, *core.ApiError)
		probeAllNodesFn                                                                                                                                                     func(context.Context) ([]core.NodeProbeResult, *core.ApiError)
		removeNodeFn                                                                                                                                                        func(string, core.NodeRemoveOptions) *core.ApiError
		addModelRootFn, removeModelRootFn, setWorkspaceFn                                                                                                                   func(context.Context, string, string) (core.NodeModelRoots, *core.ApiError)
		startDownloadFn                                                                                                                                                     func(context.Context, string, ndReq) (dlRemTask, *core.ApiError)
		deleteAssetFn                                                                                                                                                       func(context.Context, string, string, string) *core.ApiError
		refreshNodeAssetsFn                                                                                                                                                 func(context.Context, string) (core.AssetsState, *core.ApiError)
		scheduleNodeProbeFn                                                                                                                                                 func(func())
		setActiveNodeFn, closeTunnelFn                                                                                                                                      func(string) *core.ApiError
		decidePairingFn                                                                                                                                                     func(remote.PairingDecision) (core.NodeRecord, *core.ApiError)
		startPairingFn                                                                                                                                                      func(context.Context, remote.PairingSessionOptions) (remote.PairingSession, *core.ApiError)
		upgradeNodeFn                                                                                                                                                       func(context.Context, string) (core.NodeRecord, *core.ApiError)
		startTargetServiceFn                                                                                                                                                func(context.Context, string, core.StandaloneStartRequest) (ndSvc, *core.ApiError)
		stopTargetServiceFn                                                                                                                                                 func(context.Context, string, string) (ndSvc, *core.ApiError)
		startCandidateBenchmarkFn                                                                                                                                           func(context.Context, string, core.RemoteCandidateBenchmarkRequest) (core.RunTask, *core.ApiError)
		detectAgentDriversFn                                                                                                                                                func(context.Context, string) ([]inferyard.AgentDriverInfo, *core.ApiError)
		startAgentBenchFn                                                                                                                                                   func(context.Context, string, core.StartAgentBenchRequest) (core.RunTask, *core.ApiError)
		cancelBenchmarkFn                                                                                                                                                   func(context.Context, string, string) (core.RunTask, *core.ApiError)
		nodeRunDetailFn                                                                                                                                                     func(string, string) (core.RunTaskDetail, *core.ApiError)
		readAgentBenchFn                                                                                                                                                    func(context.Context, string, string) (inferyard.AgentInteractionResult, *core.ApiError)
		readAgentBenchTurnsFn                                                                                                                                               func(context.Context, string, string) ([]proxy.TurnRecord, *core.ApiError)
		fetchRemoteServiceLogs                                                                                                                                              func(string, string) (string, *core.ApiError)
		openTunnelFn                                                                                                                                                        func(context.Context, remote.OpenTunnelRequest) (ndTun, *core.ApiError)
		compareReportsFn                                                                                                                                                    func(string, string) (*core.ReportComparison, *core.ApiError)
		resumeRemoteFn, rerunRemoteFn                                                                                                                                       func(context.Context, string, string) ([]core.RunTask, *core.ApiError)
		cleanNodeFn                                                                                                                                                         func(context.Context, string) (core.WorkspaceCleanupResult, *core.ApiError)
		cleanReportCacheFn                                                                                                                                                  func(...string) (core.WorkspaceCleanupResult, *core.ApiError)
		tsnetConfigureFn                                                                                                                                                    func(remote.TSNetConfig) (remote.TSNetStatus, *core.ApiError)
		tsnetLogoutFn                                                                                                                                                       func(context.Context) (remote.TSNetStatus, *core.ApiError)
	}
	nodeStateSnapshot struct {
		valid, hasNodeState, hasCatalog, hasReports bool
		selectionNode, activeID, catalogNodeID      string
		selectionGen                                uint64
		snapshots                                   []ndSnap
		recentServices                              map[string][]core.ServicePreset
		tunnels                                     []ndTun
		gateway                                     core.GatewayStatus
		tsnetStatus                                 remote.TSNetStatus
		pairingRequests                             []remote.PairingRequest
		pairing                                     *remote.PairingSession
		catalog                                     []dlFam
		unifiedReports                              []ndUrep
	}
)

func ndPick[T any](v *viewState, r, l T) T           { return pick(v.remoteView(), r, l) }
func ndIf(c bool, a, b func())                       { callIf(true, pick(c, a, b)) }
func ndDiv(on bool)                                  { callIf(on, func() { cardDivider() }) }
func ndTipGrp(fn func(), a ...s.Attr)                { design.TooltipGroup(ui.Row().Style(a...), fn) }
func ndSoftIf(on bool, l string, k design.StateKind) { callIf(on, func() { dlSoft(l, k) }) }
func ndFn1[A, R any](v *viewState, ov func(A) R, fb func(*core.Service, A) R) func(A) R {
	svc := v.service
	return pick(ov != nil, ov, pick(svc != nil, func(a A) R { return fb(svc, a) }, (func(A) R)(nil)))
}
func ndFn1E[A, R any](v *viewState, ov func(A) (R, *core.ApiError), fb func(*core.Service, A) (R, *core.ApiError)) func(A) (R, *core.ApiError) {
	svc := v.service
	return pick(ov != nil, ov, pick(svc != nil, func(a A) (R, *core.ApiError) { return fb(svc, a) }, (func(A) (R, *core.ApiError))(nil)))
}
func ndFn2E[A, B, R any](v *viewState, ov func(A, B) (R, *core.ApiError), fb func(*core.Service, A, B) (R, *core.ApiError)) func(A, B) (R, *core.ApiError) {
	svc := v.service
	return pick(ov != nil, ov, pick(svc != nil, func(a A, b B) (R, *core.ApiError) { return fb(svc, a, b) }, (func(A, B) (R, *core.ApiError))(nil)))
}
func ndFn3E[A, B, C, R any](v *viewState, ov func(A, B, C) (R, *core.ApiError), fb func(*core.Service, A, B, C) (R, *core.ApiError)) func(A, B, C) (R, *core.ApiError) {
	svc := v.service
	return pick(ov != nil, ov, pick(svc != nil, func(a A, b B, c C) (R, *core.ApiError) { return fb(svc, a, b, c) }, (func(A, B, C) (R, *core.ApiError))(nil)))
}
func ndKey(el dlEl, k string) dlEl { callIf(k != "", func() { el.Key(k) }); return el }
func ndCol(k string, g float32, fn ndF, a ...s.Attr) dlEl {
	return ndKey(ui.Column().Style(append([]s.Attr{dlFill, dlMin0, s.Gap(g)}, a...)...), k).Children(fn)
}
func ndRow(k string, g float32, fn ndF, a ...s.Attr) dlEl {
	return ndKey(ui.Row().Style(append([]s.Attr{dlFill, dlMin0, s.Align(s.Center), s.Gap(g)}, a...)...), k).Children(fn)
}
func ndTxt(txt string, sz float32, c s.Color, a ...s.Attr) dlEl {
	return ui.Text(txt).Style(append([]s.Attr{s.FontSize(sz), s.TextColor(c), dlMin0, dlSingle}, a...)...)
}
func ndBox(fn ndF, a ...s.Attr) dlEl              { return ui.Box().Style(a...).Children(fn) }
func ndCB(w, h float32, fn ndF, a ...s.Attr) dlEl { return centerBox(w, h, fn).Style(a...) }
func ndHasHW(h string) bool                       { v, _ := resolveBrandHardwareIcon(h); return h != "" && v != nil }
func ndFor[T any](s []T, f func(*T)) {
	for i := range s {
		f(&s[i])
	}
}
func ndOIB(i ndIc, t string, d bool, f ndF) dlEl              { return ndOI(i, t).Disabled(d).OnClick(f) }
func ndBtn(b func(string) dlEl, l string, d bool, f ndF) dlEl { return b(l).Disabled(d).OnClick(f) }
func ndDot(p dots.PatternName, sz float32, c s.Color)         { design.DotLoader(p, sz, c, "") }
func ndTip(e dlEl, t, p string, z float32, b bool)            { design.TooltipIfTruncated(e, t, p, z, b) }
func (v *viewState) ndClose(p *bool) ndF                      { return v.act(func() { *p = false }) }
func ndHdr2(t string, a ...s.Attr) {
	ndTip(heading(t, 2).Style(append([]s.Attr{dlMin0, dlSingle}, a...)...).TruncateMiddle(), t, t, design.TokensOf().Type.CardTitle, true)
}
func ndTipTxt(txt, tip string, sz float32, c s.Color, mid bool, a ...s.Attr) dlEl {
	el := ndTxt(txt, sz, c, a...)
	dlDo(func() { callIf(mid, func() { el.TruncateMiddle() }) }, func() { ndTip(el, txt, tip, sz, false) })()
	return el
}
func ndSunken(k string, g, py, px, r float32, fn ndF, a ...s.Attr) dlEl {
	return design.ApplyMaterial(ndKey(ui.Column().Style(append([]s.Attr{dlFill, dlMin0, s.Gap(g), s.Padding(py, px), pick(r > 0, s.Radius(r), s.Of())}, a...)...), k), design.MaterialSunken).Children(fn)
}
func remoteReportReferenceParts(ref string) (string, string, bool) {
	rest, ok := strings.CutPrefix(ref, "remote://")
	a, b, sep := strings.Cut(rest, "/")
	ok = ok && sep && a != "" && b != "" && !dlHas(b, "/")
	return pick(ok, a, ""), pick(ok, b, ""), ok
}
func localReportSummaries(rs []core.UnifiedReportSummary) []core.ReportSummary {
	return mapTo(keepWhere(rs, func(r ndUrep) bool { return !r.IsRemote }), func(r ndUrep) core.ReportSummary { return r.ReportSummary })
}
func (v *viewState) reportSummaries() []core.UnifiedReportSummary {
	mk := func(r core.ReportSummary) ndUrep {
		return ndUrep{ReportSummary: r, ReportRef: r.ReportId, NodeID: core.LocalNodeID, NodeName: core.LocalNodeID, SourceOnline: true}
	}
	return pick(v.nodes.reportsLoaded, v.nodes.unifiedReports, mapTo(v.reports, mk))
}
func (v *viewState) findNode(id string) (core.NodeSnapshot, bool) {
	n, ok := findOne(v.nodes.snapshots, func(n ndSnap) bool { return n.Record.NodeID == id })
	return pick(ok, n, pick(id == core.LocalNodeID, ndSnap{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID, Transport: core.NodeTransportLocal}, Online: true, DeviceSnapshot: v.device, Services: v.managedServices}, ndSnap{})), ok || id == core.LocalNodeID
}
func (v *viewState) activeNode() core.NodeSnapshot {
	n, ok := v.findNode(v.nodes.activeID)
	loc, _ := v.findNode(core.LocalNodeID)
	return pick(v.nodes.activeID != "" && ok, n, loc)
}
func (v *viewState) remoteView() bool { return v.activeNode().Record.NodeID != core.LocalNodeID }
func nodeTargetPlatform(n core.NodeSnapshot) string {
	return cmp.Or(trim(n.Record.Platform), pick(n.Record.OS != "" && n.Record.Arch != "", n.Record.OS+"/"+n.Record.Arch, ""))
}
func nodeAssetScan(n core.NodeSnapshot) inferyard.AssetScan {
	p, err := n.AssetsSnapshot.AssetScan()
	return pick(err == nil && p != nil, derefOr(p), inferyard.AssetScan{})
}
func (v *viewState) tunnelForService(nid, sid string) *remote.TunnelInfo {
	i := slices.IndexFunc(v.nodes.tunnels, func(t ndTun) bool { return t.NodeID == nid && t.ServiceID == sid })
	return pick(i >= 0, func() *ndTun { return &v.nodes.tunnels[i] }, func() *ndTun { return nil })()
}
func (v *viewState) hasCachedRemoteReports() bool {
	return dlAny(v.nodes.unifiedReports, func(r ndUrep) bool { return r.IsRemote })
}
func (v *viewState) resetReportCompare() {
	nd := &v.nodes
	nd.compareOpen, nd.comparePickerOpen, nd.compareLoading, nd.comparison, nd.compareErr, nd.compareLeftRef, nd.compareRightRef = false, false, false, nil, nil, "", ""
}
func (v *viewState) dropLocalUnifiedReports() {
	v.nodes.unifiedReports = slices.DeleteFunc(v.nodes.unifiedReports, func(r ndUrep) bool { return !r.IsRemote })
}
func (v *viewState) syncCachedRemoteReportStates() {
	nd, on := &v.nodes, make(map[string]bool, len(v.nodes.snapshots))
	dlEach(nd.snapshots, func(n ndSnap) { on[n.Record.NodeID] = n.Online })
	ndFor(nd.unifiedReports, func(r *ndUrep) {
		setIf(&r.SourceOnline, r.IsRemote, on[r.NodeID])
		callIf(r.IsRemote && !r.SourceOnline, func() { r.CanResume, r.CanRerun = false, false })
	})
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
	return json.Unmarshal(raw, &f) == nil && f["progress"] != nil && f["job"] == nil
}
func nodeEventsPlan(events []core.Event) (syncNodes, syncReports, openAdd, clearRemoteExcl bool) {
	for _, ev := range events {
		openAdd, clearRemoteExcl, syncReports, syncNodes = openAdd || ev.Type == "node.pairing_requested", clearRemoteExcl || ev.Type == "remote_report.imported", syncReports || ev.Type == "remote_report.imported" || (ev.Type == "node.job.updated" && nodeJobEventTerminal(ev.Data)), syncNodes || ev.Type == "remote_report.imported" || strings.HasPrefix(ev.Type, "node.")
	}
	return
}
func (v *viewState) captureNodeStateSnapshot(rep bool) (out nodeStateSnapshot) {
	callIf(v.service != nil, func() { n, g := v.selectionForRead(); out = v.captureNodeStateSnapshotFor(rep, n, g) })
	return out
}
func (v *viewState) captureNodeStateSnapshotFor(incRep bool, selNode string, selGen uint64) nodeStateSnapshot {
	if v.service == nil {
		return nodeStateSnapshot{}
	}
	tgt, snaps, svc := core.CanonicalNodeID(selNode), v.service.Nodes(), v.service
	recent := make(map[string][]core.ServicePreset, len(snaps))
	dlEach(snaps, func(sn ndSnap) {
		callIf(sn.Record.NodeID != "" && sn.Record.NodeID != core.LocalNodeID, func() { recent[sn.Record.NodeID] = svc.RecentNodeServices(sn.Record.NodeID) })
	})
	out := nodeStateSnapshot{valid: true, hasNodeState: true, selectionNode: tgt, selectionGen: selGen, snapshots: snaps, recentServices: recent, activeID: tgt, tunnels: svc.Tunnels(), gateway: svc.GatewayStatus(), tsnetStatus: svc.TSNetStatus(), pairingRequests: svc.PendingPairingRequests()}
	callIf(true, func() { sess, ok := svc.ActiveNodePairing(); setIf(&out.pairing, ok, &sess) })
	callIf(tgt != core.LocalNodeID, func() {
		cat, err := svc.EngineCatalogForNode(tgt)
		callIf(err == nil, func() { out.catalogNodeID, out.catalog, out.hasCatalog = tgt, cat, true })
	})
	callIf(incRep, func() {
		reps, err := svc.AllReports()
		callIf(err == nil, func() { out.unifiedReports, out.hasReports = reps, true })
	})
	return out
}
func (v *viewState) captureUnifiedReportsSnapshot() (out nodeStateSnapshot) {
	callIf(v.service != nil, func() {
		reps, err := v.service.AllReports()
		setIf(&out, err == nil, nodeStateSnapshot{valid: true, hasReports: true, unifiedReports: reps})
	})
	return out
}
func (v *viewState) applyNodeStateSnapshot(snap nodeStateSnapshot) {
	nd, loc := &v.nodes, core.LocalNodeID
	callIf(snap.valid && snap.hasNodeState, func() {
		prevSnap, hadPrev := v.findNode(v.requestedNodeID())
		v.setGatewayStatus(snap.gateway)
		nd.snapshots, nd.recentServices, nd.tunnels, nd.tsnetStatus, nd.pairingRequests, nd.pairing = snap.snapshots, snap.recentServices, snap.tunnels, snap.tsnetStatus, snap.pairingRequests, snap.pairing
		guardActive, guardGen := v.runtimeRead.guard.CurrentSelection()
		setCat, okC := func() { nd.catalog, nd.catalogNodeID = snap.catalog, snap.catalogNodeID }, snap.hasCatalog && snap.catalogNodeID == guardActive
		ndIf(guardGen == 0, func() { nd.activeID = snap.activeID; callIf(snap.hasCatalog, setCat) }, func() {
			callIf(snap.selectionGen > 0 && v.runtimeRead.guard.Matches(snap.selectionNode, snap.selectionGen), func() { nd.activeID = guardActive; callIf(okC, setCat) })
			curActive := v.requestedNodeID()
			if curActive != loc && !dlAny(snap.snapshots, func(n ndSnap) bool { return n.Record.NodeID == curActive }) {
				removed := v.service == nil
				callIf(v.service != nil, func() { _, err := v.service.Node(curActive); removed = err != nil })
				if removed {
					callIf(v.service != nil, func() { _ = v.service.SetActiveViewNodeID(loc) })
					gen := v.runtimeRead.guard.Switch(loc)
					nd.activeID = loc
					v.resetTargetTransientSelections()
					if api := v.nodeReadAPI(); api != nil {
						cS, bg := v.runtimeRead.guard.CommitSnapshot, func() { go v.refreshRuntimeForNodeSerialized(loc, gen) }
						ndIf(!v.isHeadlessView(), bg, func() { r, c, e := api.ReadNodeRuntime(loc); callIf(e == nil, func() { cS(loc, gen, r, c) }) })
					}
				} else if hadPrev && prevSnap.Record.NodeID == curActive {
					nd.snapshots = append(slices.Clone(snap.snapshots), prevSnap)
				}
			}
		})
		w := v.ensureAgentBenchWorkspace()
		w.history = keepWhere(w.history, func(it *agentTask) bool { return it != nil && it.nodeID == "" })
		for _, sn := range nd.snapshots {
			for _, j := range pick(sn.Record.NodeID != "" && sn.Record.NodeID != loc, sn.Jobs, nil) {
				if j.Task.Kind == "agent_bench" && j.Task.AgentBench != nil {
					r := ndAgent(sn.Record.NodeID, j.Task)
					callIf(w.current != nil && w.current.nodeID == r.nodeID && w.current.id == r.id, func() { preserveAgentBenchResult(w.current, r); w.current = r })
					w.history = append(w.history, r)
				}
			}
		}
	})
	callIf(snap.valid && snap.hasReports, func() { nd.unifiedReports, nd.reportsLoaded = snap.unifiedReports, true })
	callIf(snap.valid && (snap.hasNodeState || snap.hasReports), v.syncCachedRemoteReportStates)
}
func (v *viewState) syncNodeStateFromBG(rep bool) {
	sn := v.captureNodeStateSnapshot(rep)
	callIf(v.ctx == nil || v.ctx.Err() == nil, func() { v.updateView(func() { v.applyNodeStateSnapshot(sn) }) })
}
func (v *viewState) syncNodeState() { v.applyNodeStateSnapshot(v.captureNodeStateSnapshot(false)) }
func (v *viewState) nodeContext() context.Context {
	return pick(v.ctx != nil, v.ctx, context.Background())
}
func (v *viewState) currentTime() time.Time   { return time.Now() }
func (v *viewState) isHeadlessNodeView() bool { return v.win == nil && v.updateWindow == nil }
func (v *viewState) performRemoteAction(a string, fn func() (string, *core.ApiError)) {
	v.workAsForNode(a, "", fn)
}
func (v *viewState) ndSetActiveFn() func(string) *core.ApiError {
	return ndFn1(v, v.nodes.setActiveNodeFn, (*core.Service).SetActiveViewNodeID)
}
func setNestedMap[K1, K2 comparable, V any](m *map[K1]map[K2]V, k1 K1, k2 K2, v V) {
	callIf(*m == nil, func() { *m = map[K1]map[K2]V{} })
	callIf((*m)[k1] == nil, func() { (*m)[k1] = map[K2]V{} })
	(*m)[k1][k2] = v
}
func (v *viewState) updateNodeSnap(id string, fn func(*ndSnap)) {
	ndFor(v.nodes.snapshots, func(sn *ndSnap) { callIf(sn.Record.NodeID == id, func() { fn(sn) }) })
}
func (v *viewState) runSyncOrAsyncNodeOp(act string, call func() *core.ApiError) {
	if !v.isHeadlessNodeView() {
		v.runNodeSimple(act, "", call)
		return
	}
	err := call()
	ndIf(err != nil, func() { v.failure, v.failurePage = err, v.selected }, v.syncNodeState)
}
func (v *viewState) selectViewNode(nodeID string) {
	if fn := v.ndSetActiveFn(); nodeID != "" && nodeID != v.nodes.activeID && fn != nil {
		err := fn(nodeID)
		ndIf(err != nil, func() { v.failure, v.failurePage = err, v.selected }, func() {
			v.nodes.activeID = nodeID
			v.recordFeedbackEventForNode(nodeID, "node.switched", pick(core.CanonicalNodeID(nodeID) == core.LocalNodeID, "local", "remote"))
			v.resetTargetTransientSelections()
			callIf(v.service != nil, func() { ndIf(v.isHeadlessNodeView(), v.syncNodeState, func() { go v.applyNodeSnapUI(false, nil) }) })
		})
	}
}
func (v *viewState) openAddNodeDialog() {
	v.nodes.addOpen, v.nodes.pairingErr = true, nil
	got := false
	callIf(v.service != nil, func() { sess, ok := v.service.ActiveNodePairing(); got = ok; setIf(&v.nodes.pairing, ok, &sess) })
	callIf(!got && (v.service != nil || v.nodes.startPairingFn != nil), v.refreshNodePairing)
}
func (v *viewState) refreshNodePairing() {
	nd, start := &v.nodes, ndFn2E(v, v.nodes.startPairingFn, (*core.Service).StartNodePairing)
	nd.pairingErr = nil
	callIf(start != nil, func() {
		hasCached, src, proxy := v.settingsLoaded || v.settings.Effective.DownloadSource != "", v.settings.Effective.DownloadSource, emptyText(v.settings.Effective.DownloadProxy)
		load := func(ctx context.Context, svc *core.Service) (remote.PairingSession, *core.ApiError) {
			callIf(!hasCached && svc != nil, func() { eff := svc.Settings().Effective; src, proxy = eff.DownloadSource, emptyText(eff.DownloadProxy) })
			return start(ctx, remote.PairingSessionOptions{DownloadSource: src, DownloadProxy: proxy})
		}
		apply := func(sess remote.PairingSession, err *core.ApiError) {
			setIf(&nd.pairingErr, err != nil, err)
			callIf(err == nil, func() { nd.pairing, nd.pairCandidateIdx = &sess, 0 })
		}
		ndIf(v.isHeadlessNodeView(), func() { apply(load(v.nodeContext(), v.service)) }, func() {
			nd.pairingSeq, nd.pairingLoading = nd.pairingSeq+1, true
			ctx, svc, seq := v.nodeContext(), v.service, nd.pairingSeq
			go func() {
				sess, err := load(ctx, svc)
				v.updateViewIfActive(func() { callIf(nd.pairingSeq == seq, func() { nd.pairingLoading = false; apply(sess, err) }) })
			}()
		})
	})
}
func (v *viewState) submitPairingDecision(req remote.PairingRequest, opt remote.PairingOption) {
	n, decide := &v.nodes, ndFn1E(v, v.nodes.decidePairingFn, (*core.Service).DecideNodePairing)
	callIf(decide != nil, func() {
		dec, appr, clear := remote.PairingDecision{RequestID: req.RequestID, Option: opt, DisplayName: pick(n.approveRequestID == req.RequestID && trim(n.approveDisplayName) != "", trim(n.approveDisplayName), req.Hostname)}, opt != remote.PairingReject, func() { n.pairingRequests, n.approveRequestID, n.approveDisplayName, n.addOpen = nil, "", "", false }
		ndIf(v.isHeadlessNodeView(), func() {
			rec, err := decide(dec)
			ndIf(appr && err != nil, func() { n.pairingErr = err }, dlDo(clear, func() { callIf(appr, func() { v.selectViewNode(rec.NodeID) }) }))
		}, func() {
			setActive, rst := v.ndSetActiveFn(), v.resetTargetTransientSelections
			v.workAs("decide-node-pairing", func() (string, *core.ApiError) {
				rec, err := decide(dec)
				if appr && err != nil {
					v.updateViewIfActive(func() { n.pairingErr = err })
					return "", nil
				}
				canSw := appr && rec.NodeID != ""
				swErr := pick(canSw && setActive != nil, func() *core.ApiError { return setActive(rec.NodeID) }, func() *core.ApiError { return nil })()
				v.applyNodeSnapUI(false, dlDo(clear, func() { callIf(canSw && swErr == nil, func() { n.activeID = rec.NodeID; rst() }) }))
				return "", swErr
			})
		})
	})
}
func (v *viewState) openServiceTunnel(node core.NodeSnapshot, svc core.EngineState) {
	open := ndFn2E(v, v.nodes.openTunnelFn, (*core.Service).OpenNodeTunnel)
	callIf(svc.Port >= 1 && open != nil, func() {
		req, ctx := remote.OpenTunnelRequest{NodeID: node.Record.NodeID, NodeName: node.Record.DisplayName, ServiceID: svc.ServiceID, ModelName: v.serviceModelTitle(svc), EngineName: serviceEngineTitle(svc), RemotePort: svc.Port}, pick(v.isHeadlessNodeView(), v.ctx, v.nodeContext())
		v.runSyncOrAsyncNodeOp("open-node-tunnel", func() *core.ApiError { _, err := open(ctx, req); return err })
	})
}
func (v *viewState) closeTunnel(id string) {
	fn := ndFn1(v, v.nodes.closeTunnelFn, (*core.Service).CloseNodeTunnel)
	callIf(fn != nil, func() { v.runSyncOrAsyncNodeOp("close-node-tunnel", func() *core.ApiError { return fn(id) }) })
}
func (v *viewState) checkNode(nodeID string) { v.probeNodes(nodeID, false) }
func (v *viewState) probeNodes(nodeID string, rescan bool) {
	nd, probe, probeAll, refreshAssets, origin := &v.nodes, ndFn2E(v, v.nodes.probeNodeFn, (*core.Service).ProbeNode), ndFn1E(v, v.nodes.probeAllNodesFn, (*core.Service).ProbeAllNodes), v.nodes.refreshNodeAssetsFn, v.selected
	if v.busy || nd.checkAllBusy || (nodeID == "" && (len(nd.checking) != 0 || probeAll == nil)) || (nodeID != "" && (v.nodeChecking(nodeID) || probe == nil)) {
		return
	}
	ndIf(nodeID == "", func() { nd.checkAllBusy = true }, func() { setMap(&nd.checking, nodeID, true) })
	node, _ := v.findNode(nodeID)
	run := func() (string, *core.ApiError) {
		pCtx, name := v.nodeContext(), nodeDisplayName(node)
		defer v.applyNodeSnapUI(false, func() { nd.checkAllBusy = false; delete(nd.checking, nodeID); v.syncCachedRemoteReportStates() })
		if nodeID == "" {
			res, err := probeAll(pCtx)
			if err != nil {
				return "", err
			}
			on, tot, missL := countWhere(res, func(r core.NodeProbeResult) bool { return r.Online }), len(res), !dlAny(res, func(r core.NodeProbeResult) bool { return r.NodeID == core.LocalNodeID })
			callIf(missL, func() { tot, on = tot+1, on+1; callIf(probe != nil, func() { _, _ = probe(pCtx, core.LocalNodeID) }) })
			return dlTRf("nodes.popover.checked_all", "online", on, "total", tot), nil
		}
		res, err := probe(pCtx, nodeID)
		if err != nil || !res.Online {
			return pick(err != nil, "", dlTRf("nodes.toast.offline", "node", name)), err
		}
		if rescan {
			var rErr *core.ApiError
			svc := v.service
			noRef := func() { ref, e := svc.Node(nodeID); setIf(&rErr, e == nil, ref.AssetsSnapshot.AssetsError) }
			ndIf(refreshAssets != nil, func() { _, rErr = refreshAssets(pCtx, nodeID) }, func() { callIf(svc != nil, noRef) })
			return pick(rErr != nil, "", dlTRf("nodes.lib.toast.rescanned", "node", name)), rErr
		}
		return pick(res.LatencyMS != nil, dlTRf("nodes.toast.online_ms", "node", name, "ms", derefOr(res.LatencyMS)), dlTRf("nodes.toast.online", "node", name)), nil
	}
	fail, toast := func(e *core.ApiError) { v.failure, v.failurePage = e, origin }, v.enqueueStatusToast
	onSch := func() { m, e := run(); ndIf(e != nil, func() { fail(e) }, func() { toast(m) }) }
	ndIf(nd.scheduleNodeProbeFn != nil, func() { nd.scheduleNodeProbeFn(onSch) }, func() { v.performRemoteAction("probe-nodes", run) })
}
func (v *viewState) changeNodeModelRoot(node ndSnap, dir string, remove bool) {
	nd, id, dir := &v.nodes, node.Record.NodeID, trim(dir)
	chg := ndFn3E(v, pick(remove, nd.removeModelRootFn, nd.addModelRootFn), pick(remove, (*core.Service).RemoveNodeModelRoot, (*core.Service).AddNodeModelRoot))
	callIf(node.Online && !v.busy && nodeModelDirAbsolute(node, dir) && chg != nil, func() {
		v.runRemoteSnap("change-remote-model-root", "", false, func() (string, *core.ApiError, func()) {
			r, err := chg(v.nodeContext(), id, dir)
			onUI := dlDo(func() {
				v.updateNodeSnap(id, func(s *ndSnap) { s.Record.ModelsRoot, s.Record.ExtraModelsRoots = r.PrimaryRoot, r.ExtraRoots })
			}, func() { callIf(!remove && nd.addDirNodeID == id, func() { nd.addDirOpen, nd.addDirDraft = false, "" }) })
			return dlTRf(pick(remove, "nodes.lib.toast.dir_removed", "nodes.lib.toast.dir_added"), "node", nodeDisplayName(node), "path", dir), err, onUI
		})
	})
}
func (v *viewState) requestNodeDownload(node core.NodeSnapshot, req core.NodeDownloadStartRequest, done func()) {
	v.requestNodeDownloadWithTarget(node, req, "", done)
}
func (v *viewState) requestNodeDownloadWithTarget(node core.NodeSnapshot, req core.NodeDownloadStartRequest, updEng string, done func()) {
	nd, id, start := &v.nodes, node.Record.NodeID, ndFn3E(v, v.nodes.startDownloadFn, (*core.Service).StartNodeDownload)
	callIf(node.Online && !v.busy && start != nil, func() {
		v.runRemoteSnap("start-remote-download", "", false, func() (string, *core.ApiError, func()) {
			task, err := start(v.nodeContext(), id, req)
			tid, toast := task.TaskID, pick(err != nil || task.State == "failed", "", pick(trim(updEng) != "", dlTRf("models.engine.toast.update_started", "name", updEng), dlTRf("nodes.lib.toast.dl_started", "node", nodeDisplayName(node), "name", req.Title)))
			recT, recU := func() { setNestedMap(&nd.downloadRequests, id, tid, req) }, func() { setNestedMap(&nd.engineUpdateTargets, id, tid, updEng) }
			onUI := dlDo(func() { callIf(tid != "", recT) }, func() { callIf(tid != "" && trim(updEng) != "", recU) }, func() { callIf(task.State != "failed", done) })
			return toast, err, onUI
		})
	})
}
func (v *viewState) nodeDownloadRetryRequest(node core.NodeSnapshot, task core.RemoteDownloadTask) (core.NodeDownloadStartRequest, bool) {
	if req, ok := v.nodes.downloadRequests[node.Record.NodeID][task.TaskID]; ok {
		req.Resume = req.InstallMode != "managed_venv"
		return req, true
	}
	if task.Kind == "model" && task.SourceURL != "" {
		e, ok := core.CatalogEntryByURL(task.SourceURL)
		req := pick(ok, remoteCatalogModelRequest(e, remoteModelSourceFromURL(task.SourceURL, task.Source)), ndReq{Kind: task.Kind, Title: task.Title, Format: task.Format, Source: task.Source, SourceURL: task.SourceURL, TotalBytes: task.TotalBytes})
		req.Resume = true
		return req, true
	}
	for _, fam := range pick(task.SourceURL != "", v.remoteEngineFamilies(node), nil) {
		for _, rel := range fam.ReleasesForPlatform(nodeTargetPlatform(node), false) {
			for _, b := range rel.Builds {
				if r := remoteEngineRequest(node, fam, rel, b); task.Title == r.Title && (task.SourceURL == r.SourceURL || (r.SourceURL == "" && task.SourceURL == rel.ReleaseURL)) {
					r.Resume = true
					return r, true
				}
			}
		}
	}
	return ndReq{}, false
}
func (v *viewState) cancelRemoteDownload(node core.NodeSnapshot, taskID string) {
	fn, msg := ndFn3E(v, v.nodes.cancelDownloadFn, (*core.Service).CancelNodeDownload), dlTRf("nodes.lib.toast.dl_cancelled", "node", nodeDisplayName(node))
	run := func() *core.ApiError { _, err := fn(v.nodeContext(), node.Record.NodeID, taskID); return err }
	callIf(node.Online && !v.busy && fn != nil, func() { v.runNodeSimple("cancel-remote-download", msg, run) })
}
func (v *viewState) deleteRemoteAsset(node core.NodeSnapshot, target, kind, name string) {
	fn, msg := v.nodes.deleteAssetFn, dlTRf("nodes.lib.toast.asset_deleted", "node", nodeDisplayName(node), "name", name)
	callIf(fn == nil && v.service != nil, func() { fn = v.service.DeleteNodeAsset })
	run := func() *core.ApiError { return fn(v.nodeContext(), node.Record.NodeID, target, kind) }
	callIf(node.Online && !v.busy && fn != nil, func() { v.runNodeSimple("delete-remote-asset", msg, run) })
}
func remoteModelURLTitle(raw string) string {
	u, err := url.Parse(raw)
	return pick(err == nil && u != nil, func() string { return path.Base(u.Path) }, func() string { return "" })()
}
func remoteModelSourceFromURL(raw, fb string) string {
	u, err := url.Parse(raw)
	h := pick(err == nil && u != nil, func() string { return dlLow(u.Hostname()) }, func() string { return "" })()
	return pick(h == "huggingface.co", core.DownloadSourceHuggingFace, pick(h == "modelscope.cn", core.DownloadSourceModelScope, fb))
}
func remoteCatalogModelRequest(e core.CatalogEntry, src string) core.NodeDownloadStartRequest {
	su := catalogPreferredURL(e, src)
	sha := pick(su != "" && (su == e.URL || su == e.MirrorURL), e.SHA256, "")
	if sp, ok := remoteStarterGGUFRepos[e.PolystrataFamily]; ok && su == "" && e.Format == "gguf" && e.PolystrataModel != "" {
		ms := src == core.DownloadSourceModelScope
		su, sha = "https://"+pick(ms, "modelscope.cn", "huggingface.co")+"/unsloth/"+sp[0]+"/resolve/"+pick(ms, "master", "main")+"/"+sp[1]+"-"+url.PathEscape(e.PolystrataModel)+".gguf", e.SHA256
	}
	return ndReq{Kind: "model", Title: modelCatalogTitle(e), Format: modelCatalogFormat(e), Source: remoteModelSourceFromURL(su, src), SourceURL: su, TotalBytes: e.Bytes, ExpectedSHA256: sha}
}
func remoteCustomModelRequest(raw, src string) (core.NodeDownloadStartRequest, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return ndReq{}, false
	}
	kind, title := "gguf", path.Base(u.Path)
	if lo := dlLow(title); strings.HasSuffix(lo, ".ninfer") {
		kind = "ninfer"
	} else if !strings.HasSuffix(lo, ".gguf") {
		ps, host := strings.Split(strings.Trim(u.Path, "/"), "/"), dlLow(u.Hostname())
		callIf(host == "modelscope.cn" && len(ps) > 0 && ps[0] == "models", func() { ps = ps[1:] })
		callIf((host == "modelscope.cn" || host == "huggingface.co") && len(ps) == 2, func() {
			u.Path, u.RawPath = "/"+strings.Join(ps, "/")+"/tree/"+pick(host == "modelscope.cn", "master", "main"), ""
			raw = u.String()
		})
		if (host != "modelscope.cn" && host != "huggingface.co") || !core.IsSupportedModelURL(raw) || len(ps) < 2 {
			return ndReq{}, false
		}
		kind, title = "directory", ps[1]
	}
	return ndReq{Kind: "model", Title: title, Format: kind, Source: remoteModelSourceFromURL(raw, src), SourceURL: raw}, true
}
func sanitizeRemoteOutName(raw string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		return pick(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-', r, '-')
	}, trim(raw)), "-")
}
func remoteEngineRequest(node core.NodeSnapshot, fam core.EngineFamilyCatalog, rel core.EngineRelease, b core.EnginePlatformBuild) core.NodeDownloadStartRequest {
	plat := nodeTargetPlatform(node)
	req := ndReq{Kind: "engine", Title: fam.Name + " · " + rel.Version, Format: fam.ModelFormat, Source: "github", SourceURL: b.PrimaryURL(), TotalBytes: b.TotalBytes(), Family: fam.ID, ReleaseID: rel.ID, BuildID: b.ID, TargetPlatform: plat, InstallMode: string(b.AcquireMode)}
	setIf(&req.OutName, fam.ID == "llama-cpp" && rel.ID != "" && (isCUDAEngineBuild(b) || plat == "windows/amd64" || plat == "linux/amd64"), sanitizeRemoteOutName(fam.ID+"-"+rel.ID+pick(isCUDAEngineBuild(b), "-cuda", "-cpu")))
	return req
}
func remoteEngineMatchesBuild(e dlEng, famID string, rel dlRel, b dlBld) bool {
	return dlEq(trim(e.Family), famID) && (famID != "llama-cpp" || (isCUDAEngineBuild(b) == dlHas(dlLow(e.Distribution), "cuda") && dlHas(dlLow(e.Version+e.Distribution), "prism") == dlHas(dlLow(rel.Version+rel.Distribution), "prism")))
}
func remoteEngineRequestForTarget(node ndSnap, fam dlFam, rel dlRel, b dlBld, expMode bool, expPath string) (ndReq, string, bool) {
	req, exp := remoteEngineRequest(node, fam, rel, b), trim(expPath)
	older := keepWhere(core.ProjectNodeRegistry(node).Engines, func(e dlEng) bool {
		c, ok := core.CompareEngineVersions(e.Version, rel.Version)
		return e.Deletable && ok && c < 0
	})
	tgt, ok := findOne(older, func(e dlEng) bool { return expMode && exp != "" && e.Path == exp })
	callIf(!expMode, func() {
		ms := keepWhere(older, func(e dlEng) bool { return remoteEngineMatchesBuild(e, fam.ID, rel, b) })
		callIf(len(ms) == 1, func() { tgt, ok = ms[0], true })
	})
	callIf(ok, func() { req.Upgrade, req.ReplacePath = true, tgt.Path })
	return req, pick(ok, tgt.Name, ""), ok
}
func remoteEngineExactBuildInstalled(node ndSnap, fam dlFam, rel dlRel, b dlBld) bool {
	return dlAny(core.ProjectNodeRegistry(node).Engines, func(e dlEng) bool {
		c, ok := core.CompareEngineVersions(e.Version, rel.Version)
		return ok && c == 0 && remoteEngineMatchesBuild(e, fam.ID, rel, b)
	})
}
func remoteNodeHasActiveJob(node ndSnap) bool {
	return dlAny(node.Jobs, func(j core.RemoteNodeJob) bool { return !terminal(j.Task.State) })
}
func (v *viewState) openRemoteServiceLog(nid string, svc core.EngineState) {
	nd, sv, ctx := &v.nodes, v.service, v.nodeContext()
	nd.logReqSeq++
	seq, fetch := nd.logReqSeq, nd.fetchRemoteServiceLogs
	nd.logTitle, nd.logText, nd.logOpen = v.serviceModelTitle(svc), tr("reports.list.loading"), true
	setIf(&fetch, fetch == nil && sv != nil, func(n, id string) (string, *core.ApiError) { return sv.TargetServiceLogs(ctx, n, id, 200) })
	ndIf(fetch == nil, func() { nd.logText = core.Err("not_found").Message }, func() {
		go func() {
			logs, err := fetch(nid, svc.ServiceID)
			m := pick(err != nil, derefOr(err).Message, logs)
			v.updateView(func() { setIf(&nd.logText, nd.logOpen && nd.logReqSeq == seq && v.activeNodeID() == nid, m) })
		}()
	})
}
func sidebarQueueLeading(running bool) {
	o := design.DotMatrixOptions{Key: "sidebar-queue-equalizer", Pattern: dots.PatternEqualizer, Lattice: dots.LatticeRounded, Size: 15, Grid: 5, Color: stateCol(dlSA), Decorative: true}
	ndIf(running, func() { design.DotMatrix(o) }, func() { decorIcon(remixicon.Activity, 15, stateCol(dlSA)) })
}
func queueTaskIndicator(running bool) {
	a, n := func() { ndDot(dots.PatternOrbit, 12, stateCol(dlSA)) }, func() { design.StaticStatusDot(stateCol(dlSN)) }
	centerBox(12, 12, func() { ndIf(running, a, n) })
}
func (v *viewState) sidebarRemoteServiceRow() {
	run := countWhere(v.activeNode().Services, func(svc ndSvc) bool { return svc.State == "running" || svc.State == "starting" })
	lbl, kind := pick(run > 0, trf("sidebar.status.services_running_count", "count", run), tr("sidebar.status.service_idle")), pick(run > 0, dlSS, dlSN)
	v.sidebarStatusRow(sidebarStatusSpec{key: "sidebar-remote-engine-status", label: lbl, ariaLabel: lbl, badgeText: pick(run > 1, strconv.Itoa(run), ""), dot: run == 1, kind: kind, progress: -1, onClick: v.act(func() { v.navigateTo("services", "") }), leadingFor: func(a dlEl) { remixicon.Icon(remixicon.Server, 15, stateCol(kind), a) }})
}
func (v *viewState) sidebarTunnelRow() {
	tunnels := v.nodes.tunnels
	callIf(len(tunnels) > 0, func() {
		t := design.TokensOf()
		at, ti, cap, fg1, fg2, pad, lbl, title, cpL, clL := t.Space.Rel.Atomic, t.Space.Rel.Tight, t.Type.Caption, t.Color.FgPrimary, t.Color.FgSecondary, t.Card.Padding, trf("nodes.tunnels.status", "count", len(tunnels)), tr("nodes.tunnels.title"), tr("nodes.tunnels.copy"), tr("nodes.tunnels.close")
		rows := func() {
			dlEach(tunnels, func(tun ndTun) {
				nm, addr, cpF, clF := tun.NodeName+" · "+tun.ModelName, dlFmt(":%d → %s", tun.RemotePort, tun.LocalURL), func() { v.copyToClipboardKeys(tun.LocalURL, "nodes.tunnels.copied", "nodes.tunnels.copy_failed") }, v.act(func() { v.closeTunnel(tun.TunnelID) })
				t1, t2, btns := func() { truncTextMiddle(nm, cap, 700, fg1, false) }, func() { truncText(addr, cap, 400, fg2, true).TruncateMiddle().Selectable() }, dlDo(func() { ndOIB(remixicon.Copy, cpL, false, cpF).Label(cpL + " · " + tun.ModelName) }, func() { ndOIB(remixicon.Unlink, clL, false, clF).Label(clL + " · " + tun.ModelName) })
				design.ApplyMaterial(fillRow(ti, dlDo(func() { vGrow(at, dlDo(t1, t2)) }, func() { tooltipRow(at, btns) })).Key("tunnel-"+tun.TunnelID).Style(s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), s.Radius(t.Radius.Control)), design.MaterialSunken)
			})
		}
		scr := func() { verticalFadeScrollBleed("sidebar-tunnels", 320, title, pad, func() { vStack(ti, rows) }) }
		pop := func(func()) { vStack(ti, dlDo(func() { heading(title, 3) }, scr)) }
		v.sidebarStatusRow(sidebarStatusSpec{key: "sidebar-tunnel-status", label: lbl, ariaLabel: lbl, badgeText: strconv.Itoa(len(tunnels)), kind: dlSA, highlight: true, progress: -1, leadingFor: func(a dlEl) { remixicon.Icon(remixicon.Link, 15, stateCol(dlSA), a) }, open: &v.nodes.tunnelsOpen, pop: pop})
	})
}
func (v *viewState) remoteTunnelBar(nid, sid string, _ int) {
	t, tun, kBase := design.TokensOf(), v.tunnelForService(nid, sid), nid+"-"+sid
	node, hasNode := v.findNode(nid)
	on, ti, cap, fg1, mL, dL, offL, isS, cpF := !hasNode || node.Online, t.Space.Rel.Tight, t.Type.Caption, t.Color.FgPrimary, tr("nodes.tunnels.map_action"), tr("nodes.tunnels.disabled_desc"), pick(hasNode && !node.Online, tr("nodes.remote.offline"), ""), func(sv ndSvc) bool { return sv.ServiceID == sid }, func() { v.copyToClipboardKeys(tun.LocalURL, "nodes.tunnels.copied", "nodes.tunnels.copy_failed") }
	oT, cT := func() { x, ok := findOne(node.Services, isS); callIf(ok, func() { v.openServiceTunnel(node, x) }) }, func() { c := v.tunnelForService(nid, sid); callIf(c != nil, func() { v.closeTunnel(c.TunnelID) }) }
	en, uT, cpB, uSt := bindSettingDraft(tun != nil, func(next bool) { ndIf(next && hasNode, oT, func() { callIf(!next, cT) }) }), func() { truncText(tun.LocalURL, cap, 400, fg1, true).Style(dlGrow).TruncateMiddle().Selectable() }, func() { ndOIB(remixicon.Copy, tr("nodes.tunnels.copy"), false, cpF) }, s.Of(s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.Radius(t.Radius.Control))
	urlBar, sw := func() { design.ApplyMaterial(hRow(ti, dlDo(uT, cpB)).Style(uSt), design.MaterialControl) }, func() { labeledSwitchRowDisabledKeyed("remote-tunnel-"+kBase, mL, dL, mL, offL, en, !on || v.busy) }
	ndCol("remote-tunnel-bar-"+kBase, ti, dlDo(sw, func() { dlRev("remote-tunnel-url-"+kBase, tun != nil, urlBar) }), sizeHeightTransition())
}
func visibleRemoteDownloads(tasks []core.RemoteDownloadTask, tg map[string]string) []core.RemoteDownloadTask {
	kOf, lat := func(t dlRemTask) string {
		return t.Kind + "\x00" + t.Title + "\x00" + t.SourceURL + "\x00" + tg[t.TaskID]
	}, map[string]dlRemTask{}
	dlEach(tasks, func(t dlRemTask) {
		k := kOf(t)
		callIf(lat[k].TaskID == "" || compareFeedbackTimestamps(lat[k].StartedAt, t.StartedAt) <= 0, func() { lat[k] = t })
	})
	return keepWhere(tasks, func(t dlRemTask) bool {
		return !terminal(t.State) || (t.State == "failed" && lat[kOf(t)].TaskID == t.TaskID)
	})
}
func remoteDownloadSourceLabel(src string) string {
	o, ok := findOne(downloadSourceOptions, func(o [2]string) bool { return src == o[0] })
	return pick(ok, o[1], pick(src == "github", "GitHub", src))
}
func remoteDownloadErrorText(e *core.ApiError, direct bool) string {
	if e == nil {
		return ""
	}
	hl, ex, det, _ := resolveErrorBannerParts(e)
	if direct {
		ce, _ := humanKnown("connection_error")
		de, hasC := dlTR("downloads.error.connection_error_direct"), slices.Contains(e.Limitations, "connection_error")
		setIf(&hl, e.Code == "connection_error" && hl == ce, de)
		ndFor(ex, func(l *string) { setIf(l, hasC && *l == ce, de) })
	}
	callIf(e.Code == "cli_blocked" && len(ex) > 0, func() { hl, ex = ex[0], ex[1:] })
	if cause := trim(stringDetail(e.Details, "failure_cause")); cause != "" {
		msg, ok := downloadErrorCauseCopy(cause, direct)
		pushIf(&ex, ok && msg != hl && !slices.Contains(ex, msg), msg)
	}
	rsn := strings.Join(append(appendNonEmpty(nil, hl), ex...), " · ")
	return pick(det != "" && det != rsn, dlTRf("nodes.lib.dl_error_detail", "reason", rsn, "detail", det), rsn)
}
func remotePathBase(v string) string { return path.Base(strings.ReplaceAll(v, `\`, "/")) }
func remoteModelInstalled(assets inferyard.AssetScan, title string) bool {
	norm := func(v string) string { return dlTrimSfx(dlTrimSfx(lowerTrim(v), " (gguf)"), ".gguf") }
	w := norm(title)
	return dlAny(assets.Models, func(m ndMod) bool { return m.Available && (norm(m.Name) == w || norm(remotePathBase(m.Path)) == w) })
}
func remoteDownloadInFlight(node core.NodeSnapshot, title, srcURL string) bool {
	wu := trim(srcURL)
	return dlAny(node.Downloads, func(t dlRemTask) bool {
		return !terminal(t.State) && pick(wu != "" && trim(t.SourceURL) != "", dlEq(trim(t.SourceURL), wu), dlEq(t.Title, title))
	})
}
func (v *viewState) remoteEngineFamilies(node core.NodeSnapshot) (out []core.EngineFamilyCatalog) {
	plat := nodeTargetPlatform(node)
	dlEach(pick(plat != "", pick(v.nodes.catalog != nil, v.nodes.catalog, v.engineCatalogRegistry().Families()), nil), func(fam dlFam) {
		callIf(!fam.ExternalApp, func() { fam.Releases = fam.ReleasesForPlatform(plat, false); pushIf(&out, len(fam.Releases) > 0, fam) })
	})
	return out
}
func remoteEngineBuildInstallable(b core.EnginePlatformBuild, p string) bool { return dlCI(b, p) }
func remoteEngineActionLabel(inst bool) string {
	return tr(pick(inst, "nodes.lib.upgrade_engine", "nodes.remote.install_engine"))
}
func (v *viewState) renderRemoteDownloadRow(node core.NodeSnapshot, dl core.RemoteDownloadTask) {
	t, id, nid, hasP, r0 := design.TokensOf(), dl.TaskID, node.Record.NodeID, dl.TotalBytes > 0 || dl.Percent != nil, pick(dl.TotalBytes > 0, clampUnit(float64(dl.DownloadedBytes)/float64(max(dl.TotalBytes, 1))), clampUnit(derefOr(dl.Percent)/100))
	ratio, dlP := pick(hasP, r0, 0.0), pick(hasP, r0, -1.0)
	pTxt := formatDownloadBytes(dl.DownloadedBytes) + pick(dl.TotalBytes > 0, " / "+formatDownloadBytes(dl.TotalBytes), "") + pick(dlAct(dl.State) && dl.BytesPerSecond > 0, "  "+formatRate(dl.BytesPerSecond), "")
	setIf(&pTxt, dl.TotalBytes <= 0 && dl.DownloadedBytes <= 0 && !terminal(dl.State), cmp.Or(downloadStageLabel(dl.Stage), pTxt))
	srcL, failL, ti, cap, dirMir := remoteDownloadSourceLabel(dl.Source), tr("common.state.failed"), t.Space.Rel.Tight, t.Type.Caption, dl.Kind == "model" && (dl.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(dl.SourceURL)) && effectiveHFMirrorMode(v.settings) == hfMirrorBySetting
	failW, cOpt := dotBadgeMinWidth(currentTheme().Rem(.86), 2*ti+2, failL), destructiveOption{kind: destructiveCancelDownload, id: nid + ":" + id, label: tr("common.action.cancel_download"), confirmLabel: tr("downloads.action.cancel_confirm"), prompt: tr("downloads.action.cancel_prompt"), disabled: !node.Online || v.busy}
	ndCol("remote-dl-row-"+id, ti, func() {
		downloadTaskHeaderRow("remote-dl-hdr-"+id, downloadTaskStackWidth, func() {
			downloadTaskLead("remote-dl-dots-"+id, dl.Kind, resolveDownloadTaskOrgHint(dl.Kind, dl.Title, dl.SourceURL, ""), dl.Stage, dl.State, node.Online && dlAct(dl.State), dlP, dl.Title, t.Type.Body)
			ndSoftIf(srcL != "", srcL, dlSN)
			dlSoft(tr("nodes.lib.dl_direct_badge"), dlSI)
			callIf(dl.State == "failed", func() { dlSoft(failL, dlSD).Style(s.MinWidth(failW)) })
		}, func() {
			ndIf(dl.State == "failed", func() {
				updEng := v.nodes.engineUpdateTargets[nid][id]
				req, canR := v.nodeDownloadRetryRequest(node, dl)
				goR, goU := func() { v.requestNodeDownloadWithTarget(node, req, updEng, nil) }, func() { callIf(updEng != "", func() { v.startRemoteEngineUpdateByName(node, updEng) }) }
				ndOIB(remixicon.RefreshCw, tr("nodes.lib.dl_retry"), (updEng == "" && !canR) || !node.Online || v.busy, v.act(func() { ndIf(canR, goR, goU) }))
			}, func() { v.destructiveAction(cOpt, func() { v.cancelRemoteDownload(node, id) }) })
		})
		hRow(0, func() {
			callIf(pTxt != "", func() { ndTip(captionNum(pTxt).Style(dlMin0, dlSingle), pTxt, pTxt, cap, false) })
		}).Style(dlMin0, s.MinHeight(captionLineHeight()))
		dlRev("remote-dl-err-"+id, dl.State == "failed" && dl.Error != nil, func() {
			errText, sc := remoteDownloadErrorText(dl.Error, dirMir), design.StateScale(dlSD)
			e, ok := lookupCatalogModelEntry(dl.SourceURL)
			showHFHint := dl.Kind == "model" && isModelNetworkFailure(dl.Error) && (dl.Source == core.DownloadSourceHuggingFace || isHuggingFaceURL(dl.SourceURL)) && ok && e.Kind == core.CatalogModel && e.Format != "strata_pack" && trim(e.MirrorURL) == "" && isHuggingFaceURL(e.URL)
			hfHint := pick(showHFHint, dlTR(pick(dirMir, "downloads.model.hf_only_remote_mirror_hint", "downloads.model.hf_only_remote_hint")), "")
			multiLine := strings.Contains(errText, "\n")
			var bodyFn func()
			if multiLine || hfHint != "" {
				bodyFn = func() {
					callIf(multiLine, func() {
						verticalFadeScroll("remote-dl-err-scroll-"+id, 160, tr("common.error.details"), func() { ui.Text(errText).Style(s.FontSize(cap), s.TextColor(sc.Fg), dlMin0).Selectable() })
					})
					dlSecIf(hfHint != "", hfHint)
				}
			}
			renderDownloadErrorSurface("remote-dl-err-box-"+id, func() {
				if !multiLine {
					prettyText(errText).Style(s.FontSize(cap), s.FontWeight(600), s.TextColor(sc.Fg), s.LineHeight(1.42))
				} else {
					prettyText(tr("common.error.details")).Style(s.FontSize(cap), s.FontWeight(600), s.TextColor(sc.Fg))
				}
			}, func() { renderErrorFeedbackActions(v, nid, dl.Error, errText) }, bodyFn)
		})
		progressBar(ratio, dl.Title).Key("remote-dl-progress-" + id).Style(siblingPositionTransition())
	}, s.Padding(t.Space.Inset.NestedY, 0))
}
func (v *viewState) renderRemoteDownloadsCard(node ndSnap, dls []dlRemTask) {
	t, ttl, lk := design.TokensOf(), trf("nodes.lib.dl_section", "node", v.nodeName(node)), "remote-dl-list-"+node.Record.NodeID
	at, sec, fg1, cy := t.Space.Rel.Atomic, t.Type.Section, t.Color.FgPrimary, t.Space.Inset.ControlY
	list := func(items *design.StaggerList) {
		for i, it := range dls {
			items.Item("remote-dl-item-"+cmp.Or(it.TaskID, strconv.Itoa(i)+"-"+it.Title), dlDo(func() { ndDiv(i > 0) }, func() { v.renderRemoteDownloadRow(node, it) }))
		}
	}
	hT := func() { truncTextMiddle(ttl, sec, 700, fg1, false).Style(dlGrow) }
	hR := func() { hRow(at, hT).Style(dlMin0, s.Padding(0, 0, cy, 0)) }
	cardColumn(at, dlDo(hR, func() { cardDivider() }, func() { staggerColumn(lk, 0, list) })).Key("remote-downloads-card-" + node.Record.NodeID)
}
func (v *viewState) renderRemoteStorageSummary(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t, miss := design.TokensOf(), tr("common.unknown")
	at, ti, cap, fg2, lbl, exK, hasEx := t.Space.Rel.Atomic, t.Space.Rel.Tight, t.Type.Caption, t.Color.FgSecondary, tr("nodes.lib.remove_dir"), "remote-extra-roots-"+node.Record.NodeID, len(node.Record.ExtraModelsRoots) > 0
	hwSnap, _ := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
	mr, _ := findOne(assets.Roots, func(r ndRoot) bool { return r.Kind == "models" })
	rp, tot, allSz := cmp.Or(node.Record.ModelsRoot, mr.Path), int64(0), assets.Definition != "" && !dlAny(assets.Models, func(m ndMod) bool { return m.SizeBytes == nil })
	dlEach(pick(assets.TotalModelBytes == nil && allSz, assets.Models, nil), func(m ndMod) { tot += *m.SizeBytes })
	r, hasR := findOne(assets.Roots, func(r ndRoot) bool { return rp != "" && r.Kind == "models" && r.Path == rp && r.DiskFreeBytes != nil })
	root, used, free := cmp.Or(rp, miss), pick(assets.TotalModelBytes != nil, formatDownloadBytes(derefOr(assets.TotalModelBytes)), pick(allSz, formatDownloadBytes(tot), miss)), pick(hasR, formatDownloadBytes(derefOr(r.DiskFreeBytes)), miss)
	if n, ok := nodeHardware(hwSnap)["disk_free_bytes"].(json.Number); !hasR && ok {
		b, err := n.Int64()
		setIf(&free, err == nil && b >= 0, formatDownloadBytes(b))
	}
	exRows := func() {
		tertiaryCaption(tr("nodes.lib.extra_roots_label"))
		dlEach(node.Record.ExtraModelsRoots, func(ex string) {
			onRm, tF := v.act(func() { v.changeNodeModelRoot(node, ex, true) }), func() { truncTextMiddle(ex, cap, 400, fg2, true).Style(dlGrow) }
			design.TooltipGroup(ui.Row().Key("extra-root-"+ex).Style(dlFM, s.Align(s.Center), s.Gap(ti)), dlDo(tF, func() { ndOIB(remixicon.X, lbl, !node.Online || v.busy, onRm).Label(lbl + " · " + ex) }))
		})
	}
	stLine := trf("nodes.lib.storage_line", "root", root, "used", used, "free", free)
	ndSunken("remote-storage-summary-"+node.Record.NodeID, at, t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Radius.Control, dlDo(func() { captionNum(stLine).Style(dlMin0) }, func() { collapseReveal(exK, hasEx, at, exRows) }), sizeHeightTransition())
}
func (v *viewState) renderRemoteModelsCatalog(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t, name, nd := design.TokensOf(), v.nodeName(node), &v.nodes
	v.renderRemoteUnifiedModelCatalog(node, assets)
	design.FoldKeyed("remote-custom-model-url-"+node.Record.NodeID, trf("nodes.lib.custom_url_fold", "node", name), func() {
		bindSignal(&nd.remoteCustomURL, true)
		trm := trim(nd.remoteCustomURL)
		req, valid := remoteCustomModelRequest(trm, nd.remoteModelSource)
		can, bL, uL, uErr, clr := node.Online && !v.busy && valid && !remoteDownloadInFlight(node, req.Title, req.SourceURL), trf("nodes.lib.custom_url_submit", "node", name), tr("nodes.lib.custom_url_label"), pick(trm != "" && !valid, tr("nodes.lib.model_url_invalid"), ""), func() { setIf(&nd.remoteCustomURL, nd.remoteCustomURL == trm, "") }
		in := remoteCustomModelDownloadIntent(node, req, clr)
		submit := v.act(func() { callIf(can, func() { v.requestModelDownload(in) }) })
		vStack(t.Space.Rel.Tight, dlDo(func() { monoFieldWithSubmit(uL, "", "", uErr, &nd.remoteCustomURL, submit) }, func() { dialogActionsRow(func() { ndBtn(primaryButton, bL, !can, submit) }) }))
	})
}
func (v *viewState) renderRemoteEnginesCatalog(node core.NodeSnapshot, assets inferyard.AssetScan) {
	t, plat, fams, rec, st, cuda, rend := design.TokensOf(), nodeTargetPlatform(node), v.remoteEngineFamilies(node), v.recommendedEngineFamilies(), v.remoteEngineUI(), nodePrefersCUDA(node), v.renderManagedCatalogEngineRow
	row := func(f dlFam) { cardDivider(); rend(true, node, assets, st, f, plat, cuda, rec[f.ID]) }
	ttl, bk, body := trf("nodes.lib.catalog_engines_title", "platform", core.PlatformLabel(plat)), "remote-catalog-engines-body-"+node.Record.NodeID, dlDo(func() { dlSecIf(len(fams) == 0, tr("nodes.remote.library_empty")) }, func() { callIf(len(fams) > 0, func() { vStack(0, func() { dlEach(fams, row) }) }) })
	cardColumn(t.Space.Rel.Group, dlDo(func() { heading(ttl, 2) }, func() { ndCol(bk, 0, body, sizeHeightTransition()) })).Key("remote-catalog-engines")
}
func (v *viewState) openNodeConfig(id string) {
	if n, ok := v.findNode(id); ok {
		nm := trim(n.Record.DisplayName)
		setIf(&nm, id == core.LocalNodeID && (nm == "" || nm == core.LocalNodeID), dlTR("nodes.role.local"))
		v.nodes.configNodeID, v.nodes.configNameDraft, v.nodes.configWorkspaceDraft, v.nodes.configOpen = id, nm, n.Record.WorkspaceRoot, true
	}
}
func (v *viewState) requestRemoveNode(id string) {
	if _, ok := v.findNode(id); ok && id != "" && id != core.LocalNodeID {
		v.nodes.removeTargetID, v.nodes.removeCleanCache, v.nodes.removeOpen = id, false, true
	}
}
func (v *viewState) openAddRemoteModelDir(id string) {
	if n, ok := v.findNode(id); ok && n.Online && id != core.LocalNodeID {
		v.nodes.addDirNodeID, v.nodes.addDirDraft, v.nodes.addDirOpen = id, "", true
	}
}
func nodeUsesWindowsPaths(n ndSnap) bool {
	return dlEq(n.Record.OS, "windows") || strings.HasPrefix(nodeTargetPlatform(n), "windows/")
}
func nodeModelDirAbsolute(n ndSnap, dir string) bool {
	d := strings.ReplaceAll(dir, `\`, "/")
	rest, unc := strings.CutPrefix(d, "//")
	srv, sh, _ := strings.Cut(rest, "/")
	return !strings.ContainsRune(dir, 0) && pick(!nodeUsesWindowsPaths(n), path.IsAbs(dir), pick(unc, srv != "" && sh != "" && sh[0] != '/', len(d) >= 3 && strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", rune(d[0])) && d[1:3] == ":/"))
}
func nodeStatusBadgeMinWidth() float32 {
	return dotBadgeMinWidth(ui.Current().Theme().Rem(.86), 12+design.TokensOf().Space.Rel.Atomic, tr("nodes.status.checking"), tr("nodes.remote.offline"), tr("nodes.remote.online"), trf("nodes.status.online_ms", "ms", 999))
}
func (v *viewState) nodesDialogs() {
	dlDo(v.addNodeDialog, v.renderNodeConfigDrawer, v.renderRemoveNodeDialog, v.renderAddRemoteDirDialog)()
	cfg, ok := v.findNode(v.nodes.configNodeID)
	setIf(&v.nodes.configCleanConfirm, !ok || cfg.Record.NodeID == core.LocalNodeID, false)
	confirmAlertDialog(&v.nodes.configCleanConfirm, tr("nodes.settings.cleanup_title"), trf("nodes.settings.clean_node_title", "node", v.nodeName(cfg)), tr("nodes.settings.clean_node_message"), tr("nodes.settings.clean_current"), "", true, func() {
		clean := ndFn2E(v, v.nodes.cleanNodeFn, (*core.Service).CleanNodeWorkspace)
		run := func() *core.ApiError { _, err := clean(v.nodeContext(), cfg.Record.NodeID); return err }
		callIf(cfg.Online && clean != nil, func() { v.runNodeSimple("clean-remote-node", dlTR("nodes.settings.clean_done"), run) })
	})
	dlDo(v.remoteLogDialog, v.nodeCleanupDialogs)()
}
func (v *viewState) nodeModalDialog(open *bool, key, scrollKey, title string, width float32, showBody bool, headerRight, body, footer func()) {
	ti, mh := design.TokensOf().Space.Rel.Tight, badgeRowMinHeight()
	rH := func() { hRow(ti, dlDo(func() { ndHdr2(title, dlGrow) }, headerRight)).Style(dlMin0, s.MinHeight(mh)) }
	hdr := func() { ndIf(headerRight != nil, rH, func() { ndHdr2(title, dlFill) }) }
	studioDialogWidth(open, design.DialogOptions{Label: title}, width, func(panel dlEl) {
		panel.Key(key).Style(s.MaxWidth(s.Percent(92)))
		callIf(showBody, func() { design.DialogScrollScaffold(scrollKey, hdr, body, footer) })
	})
}
func (v *viewState) copyNodeText(val string) {
	if val != "" {
		v.nodes.copiedCommand, v.nodes.copiedUntil = val, pick(val == nodeReconnectCommand, v.currentTime(), time.Now()).Add(1500*time.Millisecond)
		v.copyToClipboardKeys(val, "nodes.copied", "nodes.copy_failed")
	}
}
func (v *viewState) nodeCopyCommandStrip(cmd, tipK string, padY float32, _ bool) {
	renderStudioCommandStrip(studioCommandStripOptions{
		Key:       tipK,
		Command:   cmd,
		Lang:      "sh",
		CopyLabel: tr(tipK),
		OnCopy:    v.copyNodeText,
		PadY:      padY,
	})
}
func warnNoticeStrip(gap float32, body func(accent s.Color)) {
	sc := design.StateScale(dlSW)
	applyNeutralNoticeStrip(ui.Column().Style(dlFill, s.Gap(gap)), sc, false).Children(func() { body(semanticAccentColor(sc)) })
}
func (v *viewState) renderNodeConfigDrawer() {
	nd := &v.nodes
	node, ok := v.findNode(nd.configNodeID)
	setIf(&nd.configOpen, !ok, false)
	title, id, isLoc, isAct := pick(ok, trf("nodes.config.title", "node", v.nodeName(node)), tr("nodes.action.config")), pick(ok, node.Record.NodeID, ""), ok && node.Record.NodeID == core.LocalNodeID, ok && v.activeNode().Record.NodeID == node.Record.NodeID
	opts := drawerOptions{Label: title, Title: title, ID: id, CopyableID: true, ScrollKey: "node-config-drawer-scroll-" + id, Width: currentTheme().Space(144)}
	callIf(ok, func() {
		opts.HeaderTools = func() {
			chk, rfL, onRf := v.nodeChecking(id), tr("nodes.config.refresh"), v.act(func() { v.checkNode(id) })
			vis, run := v.nodeUpgradeVisible(node)
			dlKeyed(vis, "node-config-upgrade-"+id, collapseTransition(), func() {
				lbl := tr(pick(run, "nodes.upgrade.running", "nodes.upgrade.action"))
				a11y, onUp := lbl+" · "+nodeDisplayName(node), v.act(func() { v.upgradeRemoteNode(node) })
				ndIf(run, func() {
					m, acc := design.TactileButtonMetricsFor(design.SizeMD), design.TokensOf().Color.Accent
					b := ui.ButtonBase().Style(s.Width(m.Height), s.Height(m.Height), dlNoSh, s.AlignSelf(s.Start), dlCtr).Label(a11y).Disabled(true)
					applyTactileButtonMaterial(b, neutralTactileIconFace(), m)
					b.Children(func() { ndDot(dots.PatternOrbit, 14, acc) })
					design.Tooltip(b, lbl)
				}, func() { ndOIB(remixicon.CircleArrowUp, lbl, v.busy, onUp).Label(a11y) })
			})
			keyedWrap("node-config-refresh-"+id, siblingPositionTransition(), func() { refreshIconButton(rfL, chk).Disabled(chk).OnClick(onRf) })
			moreMenuButton(moreMenuOptions{ID: "node-config-" + id, Items: pick(isLoc, []moreMenuItem{{Label: tr("settings.workspace.cleanup.action"), Icon: remixicon.Trash, Danger: true, Disabled: !v.canCleanWorkspaceArtifacts(), OnClick: func() { v.cleanArtifactsConfirm = true }}}, []moreMenuItem{{Label: tr("nodes.settings.clean_current"), Icon: remixicon.Trash, Danger: true, Disabled: !node.Online || v.busy, OnClick: func() { nd.configCleanConfirm = true }}, {Label: tr("nodes.action.remove"), Icon: remixicon.Unlink, Danger: true, Disabled: v.busy, DividerBefore: true, OnClick: func() { v.requestRemoveNode(id) }}})})
		}
		onSw := v.act(func() { v.selectViewNode(id); setIf(&nd.configOpen, nd.activeID == id, false) })
		opts.Footer = dlDo(func() { button(tr("common.close")).OnClick(v.ndClose(&nd.configOpen)) }, func() { dlActBtn(!isAct, primaryButton, tr("nodes.action.switch"), "", false, onSw) })
	})
	drawer(&nd.configOpen, opts, func(panel dlEl) {
		panel.Key("node-config-drawer")
		callIf(ok, func() {
			snap, parseErr := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
			t, hw, miss := design.TokensOf(), nodeHardware(snap), tr("common.unknown")
			at, ti, g, cap, fg1 := t.Space.Rel.Atomic, t.Space.Rel.Tight, t.Space.Rel.Group, t.Type.Caption, t.Color.FgPrimary
			vStack(t.Space.Rel.Section, func() {
				chk, ver, out, bw := v.nodeChecking(id), v.nodeCLIVersion(node), v.nodeCLIOutdated(node), nodeStatusBadgeMinWidth()
				stTxt, stKind := v.nodeStatusBadge(node)
				trBadge, vTxt, bo := pick(isLoc || node.Record.Transport == core.NodeTransportLocal, tr("nodes.role.local"), pick(node.Record.Transport == core.NodeTransportSSH, tr("nodes.transport.ssh"), tr(cmp.Or(dlSM{"lan": "nodes.transport.lan", "tailscale": "nodes.transport.tailscale"}[dlLow(node.Record.NetworkHint)], "nodes.transport.mtls")))), trf(pick(out, "nodes.cli_outdated", pick(isLoc || node.Record.Transport == core.NodeTransportLocal, "common.builtin_core_version", "common.cli_version")), "version", ver), badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: chk, LivePattern: dots.PatternRadar}
				ndRow("", at, dlDo(func() { dlSoft(trBadge, dlSN) }, func() { inlineBadge(stTxt, stKind, bo).Style(s.MinWidth(bw)) }, func() { ndSoftIf(ver != "", vTxt, pick(out, dlSW, dlSN)) }), s.Wrap(true), sizeHeightTransition())
				draftRow := func(val *string, lbl, ph, saveL string, showS, dis bool, on ndF) {
					to := design.TextBoxOptions{Placeholder: ph, OnSubmit: on}
					hRow(ti, dlDo(func() { studioTextBox(val, to).Style(dlGrow, dlMin0).Label(lbl) }, func() { dlActBtn(showS, outlineButton, saveL, "", dis, on) }))
				}
				bindSignal(&nd.configNameDraft, true)
				rnL, rnPh, rnS, canNm := tr("nodes.config.rename_label"), tr("nodes.pairing.display_name_placeholder"), tr("nodes.config.rename_save"), trim(nd.configNameDraft) != "" && trim(nd.configNameDraft) != v.nodeName(node)
				commitNm := v.act(func() {
					nm, ren := trim(nd.configNameDraft), ndFn2E(v, nd.renameNodeFn, (*core.Service).RenameNode)
					callIf(nm != "" && nm != v.nodeName(node) && !v.busy && ren != nil, func() {
						v.runRemoteSnap("rename-node", "", true, func() (string, *core.ApiError, func()) {
							rec, err := ren(id, nm)
							dn := rec.DisplayName
							return dlTRf("nodes.toast.renamed", "name", dn), err, dlDo(func() { v.updateNodeSnap(id, func(sn *ndSnap) { sn.Record.DisplayName = dn }) }, func() { ndFor(nd.tunnels, func(t *ndTun) { setIf(&t.NodeName, t.NodeID == id, dn) }) }, func() { ndFor(nd.unifiedReports, func(r *ndUrep) { setIf(&r.NodeName, r.NodeID == id, dn) }) }, func() { setIf(&nd.configNameDraft, nd.configNodeID == id, dn) })
						})
					})
				})
				vStack(at, dlDo(func() { secondaryCaption(rnL) }, func() { draftRow(&nd.configNameDraft, rnL, rnPh, rnS, canNm, v.busy, commitNm) }))
				callIf(!isLoc, func() {
					bindSignal(&nd.configWorkspaceDraft, true)
					trmWS, wsL, wsPh, wsS := trim(nd.configWorkspaceDraft), tr("nodes.config.workspace_label"), pick(nodeUsesWindowsPaths(node), `D:\InferYard`, "/data/inferyard"), tr("nodes.config.workspace_save")
					okWS, chgWS, commitWS := nodeModelDirAbsolute(node, trmWS), trmWS != trim(node.Record.WorkspaceRoot), v.act(func() {
						live, set := trim(nd.configWorkspaceDraft), ndFn3E(v, nd.setWorkspaceFn, (*core.Service).SetNodeWorkspace)
						callIf(node.Online && !v.busy && live != trim(node.Record.WorkspaceRoot) && nodeModelDirAbsolute(node, live) && set != nil, func() {
							v.runRemoteSnap("set-remote-workspace", "", false, func() (string, *core.ApiError, func()) {
								r, err := set(v.nodeContext(), id, live)
								return dlTRf("nodes.config.workspace_saved", "node", nodeDisplayName(node), "path", r.WorkspaceRoot), err, dlDo(func() {
									v.updateNodeSnap(id, func(s *ndSnap) {
										s.Record.ModelsRoot, s.Record.ExtraModelsRoots, s.Record.WorkspaceRoot = r.PrimaryRoot, r.ExtraRoots, r.WorkspaceRoot
									})
								}, func() { setIf(&nd.configWorkspaceDraft, nd.configNodeID == id, r.WorkspaceRoot) })
							})
						})
					})
					wsD := !node.Online || v.busy || !okWS
					wsIn := func() { draftRow(&nd.configWorkspaceDraft, wsL, wsPh, wsS, chgWS, wsD, commitWS) }
					vfO := validatedFieldOptions{Label: wsL, Description: tr("nodes.config.workspace_desc"), Error: pick(trmWS != "" && !okWS, tr("nodes.lib.path_absolute"), ""), Input: wsIn}
					ndCol("node-workspace-field", 0, func() { validatedField(vfO) })
				})
				nErr := cmp.Or(node.LastProbeErr, pick(node.CLIUpgrade.State == core.CLIUpgradeFailed, node.CLIUpgrade.Error, (*core.ApiError)(nil)), pick(node.DeviceSnapshot.LastError != nil && (!isLoc || !v.suppressOutdatedCLIError(node.DeviceSnapshot.LastError)), node.DeviceSnapshot.LastError, (*core.ApiError)(nil)))
				dlRev("node-config-err-"+id, nErr != nil, func() { errorRecoveryBannerForNode(id, nErr, nil) })
				dlRev("node-config-offline-"+id, !isLoc && !node.Online && !v.actionBusy("upgrade-node-"+id), func() {
					warnNoticeStrip(ti, func(acc s.Color) {
						ui.Row().Style(s.Align(s.Start), s.Gap(ti)).Children(dlDo(func() { ndBox(func() { decorIcon(remixicon.Clock, 15, acc) }, dlNoSh) }, func() {
							prettyText(tr("nodes.config.offline_banner")).Style(s.FontSize(cap), s.TextColor(fg1), dlGrow, dlMin0)
						}))
						v.nodeCopyCommandStrip(nodeReconnectCommand, "nodes.config.reconnect_copy", at, false)
					})
				})
				collapseReveal("node-config-hw-"+id, len(hw) > 0 && parseErr == nil, g, func() {
					cpuM, cores, gObj, av, host := deviceMeasurementFor(hw, "cpu_model", false), hw.valueWithMissing("logical_cpus", ""), hw.object("gpu"), deviceBytesFor(hw["memory_available_bytes"]), ui.Box().Key("node-config-metric-tiles").Style(dlFM)
					devs, mV, dV, mL, dL := gObj.list("devices"), deviceMeasurementFor(hw, "memory_total_bytes", true), deviceMeasurementFor(hw, "disk_free_bytes", true), tr("nodes.config.tile.memory"), tr("nodes.config.tile.disk")
					d0 := pick(len(devs) > 0, func() deviceObject { return deviceItem(devs[0]) }, func() deviceObject { return deviceObject{} })()
					vr, hIc := deviceBytesFor(d0["memory_total_bytes"]), func(h string) ndF { return func() { renderBrandHardwareIcon(h, 15, remixicon.Cpu, fg1) } }
					gTit, gSub, bIcon := pick(len(devs) == 0, "—", pick(len(devs) > 1, dlFmt("%d× %s", len(devs), d0.valueFor("name")), d0.valueFor("name"))), pick(len(devs) == 0, emptyGPUReasonLabel(gObj), pick(vr != miss, pick(len(devs) > 1, dlFmt("%d × %s", len(devs), vr), vr), pick(d0.flag("metal_supported") || hw.flag("apple_silicon"), tr("nodes.config.tile.unified_metal"), ""))), func(h string) ndF { return pick(ndHasHW(h), hIc(h), ndF(nil)) }
					cpuH, gpuH, cols, mS := pick(hw.flag("apple_silicon"), "apple "+cpuM, cpuM), pick(len(devs) > 0 && (d0.flag("metal_supported") || hw.flag("apple_silicon")), "apple "+gTit, gTit), gridColumnsForWidth(containerWidth(host, 512), 200, ti, 2), pick(av != miss, av, "")
					cT, gT, hwF := serviceMetricTileSpec{Label: tr("nodes.config.tile.cpu"), Value: cpuM, Sub: pick(cores != "", trf("common.gpu_cores", "cores", cores), ""), Icon: bIcon(cpuH)}, serviceMetricTileSpec{Label: tr("nodes.config.tile.gpu"), Value: gTit, Sub: gSub, Tabular: true, Icon: bIcon(gpuH)}, mapTo(collectDeviceHardwareSpecs(hw, true), func(sp hardwareSpecItem) dlFG { return dlFG{Label: sp.label, Value: sp.value, Leading: sp.icon} })
					flatTile := func(sp serviceMetricTileSpec) {
						vRow := dlDo(func() { callIf(sp.Icon != nil, func() { centerBox(16, 16, sp.Icon) }) }, func() { truncTextMiddle(sp.Value, t.Type.Section, 600, fg1, sp.Tabular).Style(dlGrow) })
						sRow := func() {
							callIf(sp.Sub != "", func() { truncTextMiddle(sp.Sub, cap, 400, t.Color.FgSecondary, hasDigit(sp.Sub)) })
						}
						vGrow(at, dlDo(func() { ui.Text(sp.Label).Style(s.FontSize(t.Type.ShellLabel), s.TextColor(t.Color.FgTertiary)) }, func() { hRow(at, vRow).Style(dlMin0) }, func() { hRow(0, sRow).Style(s.MinHeight(t.Control.SM)) })).Style(s.Padding(t.Space.Inset.NestedY, 0))
					}
					tiles := dlDo(func() { flatTile(cT) }, func() { flatTile(gT) }, func() { flatTile(serviceMetricTileSpec{Label: mL, Value: mV, Sub: mS, Tabular: true}) }, func() { flatTile(serviceMetricTileSpec{Label: dL, Value: dV, Tabular: true}) })
					host.Children(func() { ndBox(tiles, s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(ti)) })
					design.FoldKeyed("node-config-hw-details-"+id, tr("device.hardware.title"), func() { factGrid(hwF, factGridOptions{MaxCols: 2, MinColWidth: 180}) })
				})
				ndCol("node-config-conn-"+id, g, func() {
					osH, ep, capAt, seen := nodeOSHint(node), cmp.Or(node.Record.LastRemoteAddr, node.Record.SSHCommandSafe), emptyTrim(node.DeviceSnapshot.CapturedAt), pick(node.Record.LastSeenAt != nil && !derefOr(node.Record.LastSeenAt).IsZero(), v.formatNodeAgo(derefOr(node.Record.LastSeenAt))+" ("+derefOr(node.Record.LastSeenAt).UTC().Format("2006-01-02 15:04 UTC")+")", miss)
					heading(tr("nodes.config.section.conn"), 3)
					factGrid(dlFacts(dlFG{Label: tr("nodes.config.field.hostname"), Value: cmp.Or(trim(node.Record.Hostname), miss), Monospace: true, SingleLine: true}, dlFG{Label: tr("nodes.config.field.platform"), Value: cmp.Or(trim(nodeTargetPlatform(node)), miss), Leading: pick(osH != "", func() { renderBrandOSIcon(osH, 14, fg1) }, ndF(nil))}, dlF(ep != "", dlFG{Label: tr("nodes.config.field.endpoint"), Value: ep, Monospace: true, SingleLine: true, Copyable: true, FullWidth: true}), dlF(!isLoc && node.Record.AutostartInstalled != nil, dlFG{Label: tr("nodes.config.field.autostart"), Value: tr(pick(derefOr(node.Record.AutostartInstalled), "nodes.config.autostart_on", "common.not_installed"))}), dlF(!isLoc && !node.Record.PairedAt.IsZero(), dlFG{Label: tr("nodes.config.field.paired_at"), Value: node.Record.PairedAt.UTC().Format("2006-01-02 15:04 UTC")}), dlF(!isLoc, dlFG{Label: tr("nodes.config.field.last_seen"), Value: seen}), dlF(capAt != "", dlFG{Label: tr("nodes.config.field.captured_at"), Value: capAt, SingleLine: true})), factGridOptions{MaxCols: 2, MinColWidth: 180})
				}, siblingPositionTransition())
			}).Style(s.Padding(0, 0, t.Space.Inset.NestedY, 0))
		})
	})
}
func (v *viewState) pairingNetworkPicker(cands []remote.PairingCandidate, candSig *ui.Signal[int]) {
	if len(cands) == 0 {
		return
	}
	t, nd, lbl := design.TokensOf(), &v.nodes, tr("nodes.pairing.network_label")
	clampIdx := func(i int) int { return max(0, min(i, len(cands)-1)) }
	nd.pairCandidateIdx = clampIdx(nd.pairCandidateIdx)
	if cur := clampIdx(candSig.Peek()); candSig.Peek() != cur {
		candSig.Set(cur)
	}
	at, cap, fg1, fg2 := t.Space.Rel.Atomic, t.Type.Caption, t.Color.FgPrimary, t.Color.FgSecondary
	candL := func(cd remote.PairingCandidate) string {
		k := pick(pairingNetworkKeys[cd.Network] != "", tr(pairingNetworkKeys[cd.Network]), cd.Network)
		return pick(k != "", k+" · "+cd.Host, cd.Host)
	}
	curLabel := func() string { return candL(cands[clampIdx(candSig.Get())]) }
	ui.Row().Style(dlMaxW, dlMin0, s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
		secondaryCaption(lbl).Style(dlSingle, dlNoSh).Role(ui.RoleNone)
		sel, curTxt := studioSelectSig(&nd.pairCandidateIdx, candSig), dlEl{}
		tIc, tTxt := func() { decorIcon(remixicon.Globe, 13, fg2) }, func() {
			curTxt = ui.Text(curLabel).Style(s.FontSize(cap), s.TextColor(fg1), dlMin0, dlSingle, dlTN, dlGrow).TruncateMiddle()
		}
		sel.Trigger.Key("pairing-network-picker").Style(s.Width(220), s.Shrink(1), dlMin0, dlMaxW).Label(lbl).Value(curLabel).Children(func() { hRow(at, dlDo(tIc, tTxt)).Style(dlMin0) })
		design.TooltipOnParentIfTruncatedDynamic(sel.Trigger, curTxt, curLabel, design.TooltipStyleOptions{FontSize: cap, FontWeight: 400})
		sel.Popup(func(panel dlEl) {
			panel.Style(selectPopupWidthAttrs(sel.Trigger, 220, 420))
			menuVerticalFadeScroll("pairing-network", 220, lbl, func() {
				ui.Dynamic(func() {
					curIdx := clampIdx(candSig.Get())
					for i, cd := range cands {
						cl, item, over := candL(cd), sel.Item(i), false
						item.Label(cl).Children(func() { _, over = studioSelectItemRowFaded(cl, i == curIdx, false) })
						callIf(over, func() { design.Tooltip(item, cl) })
					}
				})
			})
		})
	})
}
func (v *viewState) addNodeDialog() {
	t, nd, title := design.TokensOf(), &v.nodes, tr("nodes.dialog.title")
	hasReq, sess, at, ti, nx, cap, fg1, fg2 := len(nd.pairingRequests) > 0, nd.pairing, t.Space.Rel.Atomic, t.Space.Rel.Tight, t.Space.Inset.NestedX, t.Type.Caption, t.Color.FgPrimary, t.Color.FgSecondary
	active := sess != nil && (sess.ExpiresAt.IsZero() || time.Now().Before(sess.ExpiresAt))
	body := func() {
		if hasReq {
			req, hw := nd.pairingRequests[0], core.FormatNodeHardwareSummary(nd.pairingRequests[0].HardwareSummary, nd.pairingRequests[0].DeviceSnapshot)
			callIf(nd.approveRequestID != req.RequestID, func() { nd.approveRequestID, nd.approveDisplayName = req.RequestID, req.Hostname })
			meta, src, dmO, t3, onSub := joinParts(appendNonEmpty(nil, trim(req.OS+" "+req.Arch), hw)), pick(trim(req.SourceHint) != "", trf("nodes.pairing.source", "ip", req.SourceIP, "network", req.SourceHint), trf("nodes.pairing.source_ip_only", "ip", req.SourceIP)), design.DotMatrixOptions{Key: "pairing-confirm-dots-" + req.RequestID, Pattern: dots.PatternCheck, Lattice: dots.LatticeCircle, Size: 18, Grid: design.DotStatusGrid(18), Color: stateCol(dlSS), Enter: true, Morph: dots.MorphFly, Decorative: true}, func() { truncText(req.Hostname, t.Type.CardTitle, 700, fg1, false).Style(dlGrow) }, v.act(func() { callIf(!v.busy, func() { v.submitPairingDecision(req, remote.PairingApprove) }) })
			m1, m2, topR := func() { callIf(ndHasHW(hw), func() { renderBrandHardwareIcon(hw, 13, remixicon.Cpu, fg2) }) }, func() { ui.Text(meta).Style(s.FontSize(cap), dlTN, dlGrow, dlMin0) }, dlDo(func() { design.DotMatrix(dmO) }, func() { renderBrandOSIcon(req.OS, 16, fg1) }, t3, func() { dlSoft(req.FormattedCode, dlSI) })
			sunkenColumn(nx, nx, ti, dlDo(func() { hRow(ti, topR) }, func() { callIf(meta != "", func() { hRow(at, dlDo(m1, m2)).Style(dlMin0) }) }, func() { captionNum(src) })).Style(s.Radius(t.Radius.Control))
			monoFieldWithSubmit(tr("nodes.pairing.display_name"), "", tr("nodes.pairing.display_name_placeholder"), "", &nd.approveDisplayName, onSub)
			dlErrRev("pairing-confirm-error", nd.pairingErr)
			return
		}
		modeSig, osSig, candSig := bindSignal(&nd.pairMode, false), bindSignal(&nd.pairOS, false), bindSignal(&nd.pairCandidateIdx, false)
		segmentedFieldWith(tr("nodes.pairing.mode_label"), "", modeSig, []design.NativeSelectOption[int]{{Value: 0, Label: tr("nodes.pairing.mode_cli")}, {Value: 1, Label: tr("nodes.pairing.mode_install")}, {Value: 2, Label: tr("nodes.pairing.mode_tsnet")}})
		stripH := max(t.Control.MD, max(t.Control.SM, captionLineHeight()*2)) + at*2
		ui.DynamicOn(modeSig.Get, func(mode int) {
			defer v.bindFrameViewState()()
			if mode == 2 {
				v.addNodeTSNetBody(sess, active)
				return
			}
			insL, hasCands, osL, osOpts := tr(pick(mode == 0, "nodes.pairing.cli_instructions", "nodes.pairing.install_instructions")), sess != nil && len(sess.Candidates) > 1, tr("nodes.pairing.os_label"), []design.NativeSelectOption[int]{{Value: 0, Label: "macOS / Linux"}, {Value: 1, Label: "Windows"}}
			showP0, pickN := mode == 0 && hasCands && dlHas(sess.Candidates[0].CLICommand, "--hub "), func() { v.pairingNetworkPicker(sess.Candidates, candSig) }
			hWrap(ti, dlDo(func() { mutedCaption(insL).Style(dlGrow, s.MinWidth(180)) }, func() { callIf(showP0, pickN) })).Style(s.MinHeight(t.Control.MD))
			osR := dlDo(func() { secondaryCaption(osL).Style(dlSingle).Role(ui.RoleNone) }, func() { segmentedControlWith(osL, osSig, osOpts) }, func() { callIf(hasCands, dlDo(func() { ui.Box().Style(dlGrow) }, pickN)) })
			dlRev("pairing-os-controls", mode != 0, func() { hWrap(ti, osR) })
			ui.DynamicOn(func() [2]int { return [2]int{osSig.Get(), candSig.Get()} }, func(pair [2]int) {
				defer v.bindFrameViewState()()
				cmd := ""
				callIf(active, func() {
					cand, hasC := remote.PairingCandidate{}, len(sess.Candidates) > 0
					callIf(hasC, func() { cand = sess.Candidates[max(0, min(pair[1], len(sess.Candidates)-1))] })
					cmd = pick(mode == 0, cmp.Or(trim(cand.CLICommand), trim(sess.CLICommand), pick(cmp.Or(sess.FormattedCode, sess.Code) != "", "inferyardd node join "+cmp.Or(sess.FormattedCode, sess.Code), "")), pick(hasC, pick(pair[0] == 1, cand.WindowsCommand, cand.UnixCommand), pick(pair[0] == 1, sess.WindowsCommand, sess.UnixCommand)))
				})
				ndBox(func() { v.nodeCopyCommandStrip(cmd, "nodes.pairing.copy", t.Space.Inset.NestedY, true) }, dlFM, siblingPositionTransition()).Key("pairing-command-bar")
			})
		})
		dlErrRev("pairing-error", nd.pairingErr)
		design.ApplyMaterial(ui.Row().Key("pairing-status-strip").Style(dlFill, s.MinHeight(stripH), s.Align(s.Center), s.Gap(ti), s.Padding(t.Space.Inset.ControlY, nx), s.Radius(t.Radius.Control), siblingPositionTransition()), design.MaterialSunken).Children(func() {
			ndIf(active || nd.pairingLoading, func() {
				centerBox(16, 16, func() { ndDot(dots.PatternRadar, 16, stateCol(dlSA)) })
				ndIf(active && sess != nil, func() {
					truncText(trf("nodes.pairing.waiting", "code", sess.FormattedCode), cap, 400, fg1, true).Style(dlGrow)
					callIf(!sess.ExpiresAt.IsZero(), func() {
						c, exp, sec, tu := ui.Current(), sess.ExpiresAt, time.Second, time.Until
						fmtCD := func() string { r := max(0, int(tu(exp).Round(sec).Seconds())); return dlFmt("%02d:%02d", r/60, r%60) }
						cd := ui.NewSignal(fmtCD())
						callIf(c != nil, func() {
							cancel, tick, stopped, expD, ms10 := ndF(nil), ndF(nil), false, func() { cd.Set(""); v.notifyAsync() }, 10*time.Millisecond
							onTick := func() { cancel = nil; callIf(!stopped, func() { cd.Set(fmtCD()); tick() }) }
							tick = func() {
								rem := tu(exp)
								sc := func() { cancel = c.After(min(rem+ms10, pick(rem%sec <= 0, sec, rem%sec)), onTick) }
								callIf(!stopped, func() { ndIf(rem <= 0, expD, sc) })
							}
							tick()
							ui.OnCleanup(func() { stopped = true; callIf(cancel != nil, func() { cancel(); cancel = nil }) })
						})
						ui.Textf("%s", cd).Style(s.FontSize(cap), s.TextColor(fg2), dlTN, dlNoSh)
					})
				}, func() { truncText(tr("common.dots.loading"), cap, 400, fg2, false).Style(dlGrow) })
			}, dlDo(func() { centerBox(16, 16, func() { decorIcon(remixicon.Clock, 15, stateCol(dlSW)) }) }, func() { mutedCaption(tr("nodes.pairing.expired")).Style(dlGrow, dlMin0) }))
			ndOIB(remixicon.RefreshCw, tr("nodes.pairing.refresh"), nd.pairingLoading, v.act(v.refreshNodePairing))
		})
	}
	req0, clF := pick(hasReq, func() remote.PairingRequest { return nd.pairingRequests[0] }, func() remote.PairingRequest { return remote.PairingRequest{} })(), v.ndClose(&nd.addOpen)
	rj, ap := v.act(func() { v.submitPairingDecision(req0, remote.PairingReject) }), v.act(func() { v.submitPairingDecision(req0, remote.PairingApprove) })
	reqF := dlDo(func() { dangerButton(tr("nodes.pairing.reject")).OnClick(rj) }, func() { primaryButton(tr("nodes.pairing.approve")).OnClick(ap) })
	ft := func() { ndIf(hasReq, reqF, func() { button(tr("common.close")).OnClick(clF) }) }
	hdrBadge := func() {
		if !hasReq && active && sess != nil && sess.FormattedCode != "" {
			dlSoft(sess.FormattedCode, dlSA)
		}
	}
	v.nodeModalDialog(&nd.addOpen, "add-node-dialog", "add-node-dialog-scroll", title, currentTheme().Space(160), true, hdrBadge, body, ft)
}
func (v *viewState) remoteLogDialog() {
	c, t, nd := ui.Current(), design.TokensOf(), &v.nodes
	studioDialogWidth(&nd.logOpen, design.DialogOptions{Label: nd.logTitle}, currentTheme().Space(150), func(panel dlEl) {
		panel.Key("remote-log-dialog").Style(s.MaxWidth(s.Percent(92)))
		wh, ls, sb, onCp := c.Size().Get().Height, cmp.Or(derefOr(pageWindowState("remote-log-scroll-st", ui.NewScrollState)), ui.NewScrollState()), func(on bool) float32 { return pick(on, scrollbarGutter, float32(0)) }, v.act(func() { v.copyNodeText(nd.logText) })
		lh0 := min(float32(420), max(float32(220), wh*0.52))
		lh := pick(wh > 0, min(lh0, max(float32(140), wh-160)), lh0)
		ndCol("", 0, func() { ndHdr2(nd.logTitle, dlFill) }, dlNoSh)
		_, bodyBg, bdrCol := studioCodeSurfaceColors(false)
		frame := ui.Column().Key("remote-log-scroll-frame").Style(dlFill, dlGrow, s.Height(lh), s.MinHeight(lh), s.Radius(t.Radius.Floating), s.Overflow(s.Clip), s.Background(bodyBg))
		if currentPreferences().HighContrast {
			design.ApplyBorderOverlay(frame, 1.5, bdrCol, t.Radius.Floating)
		} else {
			frame.Style(border1(bdrCol))
		}
		spans := highlightStudioCode(strings.ReplaceAll(nd.logText, "\t", "    "), "log", currentTheme().Dark, t.Color.FgPrimary)
		frame.Children(func() {
			pSt, tSt, dynB := s.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), s.Of(s.Font("monospace"), s.FontSize(t.Type.Caption), s.LineHeight(1.55), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.NoWrap(true)), s.Dynamic(func() s.Attr { return s.BorderWidth(s.Pad(0, sb(ls.MaxY() > 0.5), sb(ls.MaxX() > 0.5), 0)) })
			sc := ui.ScrollView().Style(s.Overflow(s.ScrollBoth), dlFill, dlGrow, s.MinHeight(0), dynB, s.BorderColor(s.Transparent)).Key("remote-log-scroll").TrackScroll(ls).Scrollbars(false)
			ui.Effect(func() {
				x, maxX, hostW := ls.X(), ls.MaxX(), frame.Size().Get().Width
				if g, ok := horizontalFadeMask(x > 1, maxX > 1 && x < maxX-1, pick(hostW > 0, min(0.14, max(0.04, 24/max(1, hostW))), float32(0.08))); ok {
					sc.Mask(ui.Mask{Image: g})
				} else {
					sc.Mask()
				}
			})
			sc.Children(func() { ui.Column().Style(pSt).Children(func() { ui.Spans(spans).Style(tSt).Selectable() }) })
			design.RenderOverlayScrollbars(frame, sc, design.OverlayScrollbarOptions{Key: "remote-log", Scroll: ls, Vertical: true, Horizontal: true, HitZoneWidth: scrollbarGutter, SurfaceColor: bodyBg})
		})
		cardDivider()
		dialogActionsRow(dlDo(func() { ndBtn(outlineButton, tr("common.copy"), nd.logText == "", onCp) }, func() { button(tr("common.close")).OnClick(v.ndClose(&nd.logOpen)) })).Style(dlNoSh)
	})
}
func (v *viewState) renderRemoveNodeDialog() {
	nd := &v.nodes
	node, ok := v.findNode(nd.removeTargetID)
	setIf(&nd.removeOpen, !ok && nd.removeOpen, false)
	t, id, onCan := design.TokensOf(), node.Record.NodeID, v.act(func() { nd.removeOpen, nd.removeTargetID = false, "" })
	at, ti, cap, fg1, fg2 := t.Space.Rel.Atomic, t.Space.Rel.Tight, t.Type.Caption, t.Color.FgPrimary, t.Color.FgSecondary
	body := func() {
		stTxt, stKind := v.nodeStatusBadge(node)
		hw, bw, tuns, cached, isAct := v.nodeHardwareLabel(node), nodeStatusBadgeMinWidth(), countWhere(nd.tunnels, func(tn ndTun) bool { return tn.NodeID == id }), countWhere(v.reportSummaries(), func(r ndUrep) bool { return r.IsRemote && r.NodeID == id }), v.activeNode().Record.NodeID == id
		hwSub, gH, c1, c2a, c3, clL := hw+" · "+nodeTargetPlatform(node), nodeGPUHint(node, hw), func() { renderBrandOSIcon(nodeOSHint(node), 18, fg2) }, func() { truncTextMiddle(v.nodeName(node), t.Type.CardTitle, 700, fg1, false) }, func() { smBadge(stTxt, stKind, badgeDot).Style(s.MinWidth(bw)) }, trf("nodes.remove.clean_reports", "count", cached)
		c2b := func() { callIf(hw != "", func() { renderHardwareCaptionLine(gH, hwSub, true) }) }
		cardInsetWell(fillRow(ti, dlDo(c1, func() { vGrow(at, dlDo(c2a, c2b)) }, c3)).Style(s.Padding(t.Space.Inset.NestedX))).Style(s.Radius(t.Radius.Control))
		prettyText(tr("nodes.remove.desc")).Style(s.FontSize(t.Type.Body), s.TextColor(fg2))
		callIf(tuns > 0 || isAct, func() {
			warnNoticeStrip(at, func(acc s.Color) {
				imp := func(on bool, ic ndIc, txt string) {
					r := dlDo(func() { decorIcon(ic, 14, acc) }, func() { prettyText(txt).Style(s.FontSize(cap), s.TextColor(fg1), dlGrow, dlMin0) })
					callIf(on, func() { hCenter(at, r).Style(dlFM) })
				}
				imp(tuns > 0, remixicon.Link, trf("nodes.remove.impact_tunnels", "count", tuns))
				imp(isAct, remixicon.Info, tr("nodes.remove.impact_active"))
			})
		})
		callIf(cached > 0, func() { studioCheckbox(&nd.removeCleanCache, clL).Disabled(v.busy) })
	}
	onRm := v.act(func() {
		rem, setA, wasAct, cleanC, loc, rst := nd.removeNodeFn, v.ndSetActiveFn(), nd.activeID == id, nd.removeCleanCache, core.LocalNodeID, v.resetTargetTransientSelections
		callIf(v.service != nil && rem == nil, func() { rem = v.service.RemoveNodeWithOptions })
		callIf(ok && id != loc && !v.busy && rem != nil, func() {
			v.runRemoteSnap("remove-node", "", true, func() (string, *core.ApiError, func()) {
				if err := rem(id, core.NodeRemoveOptions{CleanCachedReports: cleanC}); err != nil {
					return "", err, nil
				}
				callIf(wasAct && setA != nil, func() { _ = setA(loc) })
				return dlTRf("nodes.toast.removed", "node", nodeDisplayName(node)), nil, dlDo(func() { nd.removeOpen, nd.removeTargetID, nd.remoteReportExclusivities = false, "", nil }, func() { delete(nd.downloadRequests, id) }, func() { callIf(nd.configNodeID == id, func() { nd.configOpen, nd.configNodeID = false, "" }) }, func() { callIf(nd.activeID == id, func() { nd.activeID = loc; rst() }) })
			})
		})
	})
	ft := dlDo(func() { ndBtn(button, tr("common.cancel"), v.busy, onCan) }, func() { ndBtn(dangerButton, tr("nodes.remove.confirm"), v.busy, onRm) })
	v.nodeModalDialog(&nd.removeOpen, "remove-node-dialog", "remove-node-dialog-scroll", tr("nodes.remove.title"), currentTheme().Space(136), ok, nil, body, ft)
}
func (v *viewState) renderAddRemoteDirDialog() {
	nd := &v.nodes
	node, ok := v.findNode(nd.addDirNodeID)
	setIf(&nd.addDirOpen, !ok && nd.addDirOpen, false)
	bindSignal(&nd.addDirDraft, true)
	title, trm := pick(ok, trf("nodes.lib.add_dir_title", "node", v.nodeName(node)), tr("nodes.lib.add_model_dir")), trim(nd.addDirDraft)
	valid, ph, cL, kL := ok && nodeModelDirAbsolute(node, trm), pick(nodeUsesWindowsPaths(node), `E:\LLM-Models`, "/data/llm-models"), tr("common.cancel"), tr("nodes.lib.add_dir_confirm")
	errS, submit := pick(trm != "" && !valid, tr("nodes.lib.path_absolute"), ""), v.act(func() { callIf(!v.busy && node.Online && valid, func() { v.changeNodeModelRoot(node, trm, false) }) })
	body := dlDo(func() { mutedCaption(tr("nodes.lib.add_dir_desc")) }, func() { monoFieldWithSubmit(tr("nodes.lib.add_dir_label"), "", ph, errS, &nd.addDirDraft, submit) })
	ft := dlDo(func() { ndBtn(button, cL, v.busy, v.ndClose(&nd.addDirOpen)) }, func() { ndBtn(primaryButton, kL, v.busy || !node.Online || !valid, submit) })
	v.nodeModalDialog(&nd.addDirOpen, "add-remote-dir-dialog", "add-remote-dir-dialog-scroll", title, currentTheme().Space(128), ok, nil, body, ft)
}
func (v *viewState) nodeUpgradeVisible(n ndSnap) (bool, bool) {
	run := v.actionBusy("upgrade-node-" + n.Record.NodeID)
	vis := n.Record.NodeID != core.LocalNodeID && (run || (n.Online && v.nodeCLIOutdated(n)))
	return vis, vis && run
}
func (v *viewState) upgradeRemoteNode(node ndSnap) {
	fn := ndFn2E(v, v.nodes.upgradeNodeFn, (*core.Service).UpgradeNode)
	callIf(node.Record.NodeID != core.LocalNodeID && node.Online && !v.busy && v.nodeCLIOutdated(node) && fn != nil, func() {
		id := node.Record.NodeID
		v.performRemoteAction("upgrade-node-"+id, func() (string, *core.ApiError) {
			rec, err := fn(v.nodeContext(), id)
			callIf(err == nil, func() { v.syncNodeStateFromBG(false) })
			return pick(err != nil, "", dlTRf("nodes.upgrade.done", "node", nodeDisplayName(node), "version", strings.TrimPrefix(rec.CLIVersion, "v"))), pick(err != nil, nodeUpgradeError(err), (*core.ApiError)(nil))
		})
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
		rsn, man, unk := trim(stringDetail(e.Details, "reason")), trim(stringDetail(e.Details, "manual_command")), e.Details["state_dir_unknown"] == true
		leg, cmd := rsn == "legacy_agent" || unk || man == "", cmp.Or(man, core.NodeManualInstallOnlyCommand(core.Version))
		out.Details, out.Message = cloneErrorDetails(e.Details), dlTRf(pick(!leg, "nodes.upgrade.err.unsupported", pick(rsn == "legacy_agent", "nodes.upgrade.err.unsupported_legacy_agent", "nodes.upgrade.err.unsupported_legacy")), "command", pick(leg, cmd, man))
		callIf(leg, func() { out.Details["manual_command"], out.Details["state_dir_unknown"] = cmd, true })
		return &out
	}
	if rsn := trim(stringDetail(e.Details, "reason")); code == "conflict" && rsn != "" {
		if _, ok := nodeUpgradeErrorKeys[rsn]; ok {
			code, out.Code = rsn, rsn
		} else if lbl := conflictReasonLabel(rsn); lbl != "" {
			out.Message = lbl
			return &out
		}
	}
	if key, ok := nodeUpgradeErrorKeys[code]; ok {
		rsn, det := dlTRf(key, "version", ver), trim(e.Message)
		out.Message, out.Details = rsn, cloneErrorDetails(e.Details)
		out.Details[internalErrorScopeKey] = "node_upgrade"
		setDet := e.Code == "cli_upgrade_failed" && det != "" && !isBoilerplateErrorMessage(e.Code, det, e.Details)
		setIf(&out.Message, setDet, dlTRf("nodes.lib.dl_error_detail", "reason", rsn, "detail", det))
		callIf(setDet && trim(stringDetail(out.Details, "detail")) == "", func() { out.Details["detail"] = det })
		return &out
	}
	if msg, known := humanKnown(e.Code); known && e.Message != "" && e.Message != msg {
		callIf(trim(stringDetail(e.Details, "detail")) == "" && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details), func() { out.Details = cloneErrorDetails(e.Details); out.Details["detail"] = trim(e.Message) })
		out.Message = msg
		return &out
	}
	return e
}
func nodeDisplayName(n core.NodeSnapshot) string {
	return cmp.Or(trim(n.Record.DisplayName), trim(n.Record.Hostname), n.Record.NodeID)
}
func nodeHardware(sn deviceObject) deviceObject {
	return pick(sn == nil, deviceObject(nil), pick(len(sn.object("hardware")) > 0, sn.object("hardware"), sn))
}
func (v *viewState) nodeName(n core.NodeSnapshot) string {
	nm := trim(n.Record.DisplayName)
	return pick(n.Record.NodeID == core.LocalNodeID && (nm == "" || nm == core.LocalNodeID), tr("nodes.role.local"), nodeDisplayName(n))
}
func (v *viewState) nodeHardwareLabel(node core.NodeSnapshot) string {
	snap, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot)
	return cmp.Or(core.FormatNodeHardwareSummary(node.Record.HardwareSummary, node.DeviceSnapshot.Snapshot), pick(snap != nil && err == nil, v.hardwareCompactSummary(snap, nil), ""), nodeTargetPlatform(node))
}
func (v *viewState) nodeChecking(id string) bool {
	return v.nodes.checkAllBusy || v.nodes.checking[id] || (id == core.LocalNodeID && (v.device.Refreshing || v.actionBusy("refresh-device")))
}
func (v *viewState) nodeStatusBadge(node core.NodeSnapshot) (string, design.StateKind) {
	chk := v.nodeChecking(node.Record.NodeID)
	return pick(chk, tr("nodes.status.checking"), pick(!node.Online, tr("nodes.remote.offline"), pick(node.LatencyMS != nil, trf("nodes.status.online_ms", "ms", derefOr(node.LatencyMS)), tr("nodes.remote.online")))), pick(chk, dlSA, pick(node.Online, dlSS, dlSN))
}
func (v *viewState) nodeCLIVersion(node core.NodeSnapshot) string {
	lVer := strings.TrimPrefix(emptyTrim(v.ready.CLI.Version), "v")
	return pick(node.Record.NodeID == core.LocalNodeID && (lVer != "" || v.ready.CLI.Status != ""), lVer, strings.TrimPrefix(trim(node.Record.CLIVersion), "v"))
}
func (v *viewState) nodeCLIOutdated(node ndSnap) bool {
	return pick(node.Record.NodeID == core.LocalNodeID, v.ready.CLI.Status == "outdated", core.NodeCLIOutdated(strings.TrimPrefix(node.Record.CLIVersion, "v"), strings.TrimPrefix(core.Version, "v")))
}
func (v *viewState) formatNodeAgo(ts time.Time) string {
	d := v.currentTime().Sub(ts)
	return pick(ts.IsZero(), tr("nodes.last_seen_unknown"), pick(d < time.Minute, tr("nodes.time.just_now"), pick(d < time.Hour, trf("common.time.minutes_ago", "count", max(1, int(d.Minutes()))), pick(d < 24*time.Hour, trf("common.time.hours_ago", "count", max(1, int(d.Hours()))), trf("nodes.time.days_ago", "count", max(1, int(d.Hours()/24)))))))
}
func renderHardwareCaptionLine(gpuHint, text string, withTooltip bool) dlEl {
	t, el := design.TokensOf(), dlEl{}
	cap, fg2 := t.Type.Caption, t.Color.FgSecondary
	ic, tp := func() { renderBrandHardwareIcon(gpuHint, 12, remixicon.Cpu, fg2) }, func() { ndTip(el, text, text, cap, false) }
	rT := func(g bool) { el = ndTxt(text, cap, fg2, dlTN, pick(g, dlGrow, s.Of())); callIf(withTooltip, tp) }
	ndIf(ndHasHW(gpuHint), func() { hRow(t.Space.Rel.Atomic, dlDo(ic, func() { rT(true) })).Style(dlMin0) }, func() { rT(false) })
	return el
}
func tooltipIfAnyTruncated(parent, el1 dlEl, t1 string, s1 float32, w1 int, el2 dlEl, t2 string, s2 float32, w2 int) {
	ps := nonEmptyStrings(pick(t1 != "" && design.ElementTextTruncated(el1, t1, t1, s1, w1), t1, ""), pick(t2 != "" && design.ElementTextTruncated(el2, t2, t2, s2, w2), t2, ""))
	tip, opt := strings.Join(ps, "\n"), design.TooltipStyleOptions{FontSize: design.TokensOf().Type.Caption, AlignStart: true, ShowArrow: true}
	callIf(parent.Valid() && len(ps) > 0, func() { parent.Description(tip); design.TooltipVisualStyled(parent, tip, opt) })
}
func ndGhost(pat dots.PatternName, bCol s.Color, ic ndIc, col, hoverCol s.Color, tip, nm string, dis bool, fn ndF) {
	b := design.Button("", design.ButtonGhost).Group().Style(s.Width(28), s.Height(28), s.Padding(0), s.Radius(design.TokensOf().Radius.Control)).Label(tip + " · " + nm).Disabled(dis)
	a := func() { ndDot(pat, 14, bCol) }
	n := func() {
		remixicon.IconWithHover(ic, 14, col, pick(hoverCol.IsSet() && !dis, hoverCol, col), b)
	}
	b.Children(func() { ndIf(pat != "", a, n) }).OnClick(fn)
	design.Tooltip(b, tip)
}
func statusDot(sz float32, kind design.StateKind) {
	ui.Box().Style(s.Width(sz), s.Height(sz), dlNoSh, s.Radius(design.TokensOf().Radius.Full), s.Background(stateCol(kind)))
}
func (v *viewState) nodeSwitcher() {
	t, nd, active, nodes := design.TokensOf(), &v.nodes, v.activeNode(), v.nodes.snapshots
	at, ti, ny, r, cap, bodySz, shSz, fg1, fg2, fg3, acc := t.Space.Rel.Atomic, t.Space.Rel.Tight, t.Space.Inset.NestedY, t.Radius.Control, t.Type.Caption, t.Type.Body, t.Type.ShellLabel, t.Color.FgPrimary, t.Color.FgSecondary, t.Color.FgTertiary, t.Color.Accent
	setIf(&nodes, len(nodes) == 0, []ndSnap{active})
	sq28, mH, dotK, closeSw, icSt, popW := s.Of(s.Width(28), s.Height(28)), captionLineHeight(), func(chk, on bool) design.StateKind { return pick(chk, dlSA, pick(on, dlSS, dlSN)) }, func(fn ndF) ndF { return v.act(func() { nd.switcherOpen = false; fn() }) }, s.Of(s.Width(24), s.Height(24), s.Padding(0)), currentTheme().Space(104)
	vStack(at, func() {
		ndIB, onCfg, onAdd, actChk, actNm, actHW := func(ic ndIc, l string, fn ndF) { iconButton(ic, l, design.IconButtonCompact).Style(icSt).OnClick(fn) }, closeSw(func() { v.openNodeConfig(active.Record.NodeID) }), closeSw(v.openAddNodeDialog), v.nodeChecking(active.Record.NodeID), v.nodeName(active), v.nodeHardwareLabel(active)
		ndTipGrp(dlDo(func() { ndTxt(tr("nodes.switcher.label"), shSz, fg3, s.FontWeight(500), dlGrow) }, func() { ndIB(remixicon.Eye, tr("nodes.action.config_current"), onCfg) }, func() { ndIB(remixicon.Plus, tr("nodes.dialog.title"), onAdd) }), dlFill, s.MinHeight(32), s.Align(s.Center), s.PaddingStart(ti), s.PaddingEnd(0), s.Gap(at))
		hc := currentPreferences().HighContrast
		trigBdr := pick(nd.switcherOpen, t.Color.BorderStrong, pick(hc, t.Color.BorderDefault, t.Color.BorderSubtle))
		trigBg := pick(nd.switcherOpen && !hc, t.Color.SurfaceHover.Mix(t.Color.Surface, .55), t.Color.Surface)
		trigAttrs := []s.Attr{
			dlFM, s.Align(s.Center), s.Gap(at), s.Padding(ny, ti), s.Radius(sidebar.InsetControlRadius),
			s.Background(trigBg), s.BorderWidth(1), s.BorderColor(trigBdr),
			s.Hover(s.Background(t.Color.SurfaceHover), s.BorderColor(t.Color.BorderStrong)),
			s.Pressed(s.Background(t.Color.SurfacePressed), s.BorderColor(t.Color.BorderStrong)),
		}
		if !design.MotionInstant() {
			trigAttrs = append(trigAttrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut}, Colors: true}))
		}
		trigger := ui.Row().Key("node-switcher-trigger").FocusRing(true).FocusRingOffset(-2).Style(trigAttrs...).Role(ui.RolePopUpButton).Focusable().Expanded(nd.switcherOpen).Label(tr("nodes.switcher.list_aria")).Value(actNm).OnClick(v.act(func() { next := !nd.switcherOpen; v.closeSidebarPopoversExcept(nil); nd.switcherOpen = next }))
		nameEl, hwEl, aGH, bSt, chev := dlEl{}, dlEl{}, distinctNodeGPUHint(active, actHW), s.Of(s.FontWeight(s.Bold), s.FontSize(bodySz), dlGrow, dlMin0, dlSingle), pick(nd.switcherOpen, remixicon.ChevronUp, remixicon.ChevronDown)
		d1, d2, oIc, nT, hF := func() { ndDot(dots.PatternRadar, 12, stateCol(dlSA)) }, func() { statusDot(7, dotK(false, active.Online)) }, func() { renderBrandOSIcon(nodeOSHint(active), 13, fg2) }, func() { nameEl = ui.Text(actNm).Style(bSt).TruncateMiddle() }, func() { hwEl = renderHardwareCaptionLine(aGH, actHW, false) }
		c1, c2 := func() { centerBox(12, 12, func() { ndIf(actChk, d1, d2) }) }, func() { centerBox(14, 14, oIc) }
		tTop, tHW := func() { fillRow(at, dlDo(c1, c2, nT)) }, func() { ndBox(func() { callIf(actHW != "", hF) }, dlFM, s.MinHeight(mH)) }
		trigger.Children(dlDo(func() { vGrow(at, dlDo(tTop, tHW)) }, func() { decorIcon(chev, 14, pick(nd.switcherOpen, fg1, fg2)) }))
		tooltipIfAnyTruncated(trigger, nameEl, actNm, bodySz, 700, hwEl, actHW, cap, 400)
		studioPopover(trigger, &nd.switcherOpen, popoverMotion{kind: design.MotionMenu, width: popW}, func(panel dlEl) {
			panel.Style(s.Width(popW), s.MaxWidth(s.Percent(96))).Label(tr("nodes.switcher.list_aria"))
			popoverBody(panel, func() {
				online, hasRem, hasUpg, sSt := countWhere(nodes, func(n ndSnap) bool { return n.Online }), dlAny(nodes, func(n ndSnap) bool { return n.Record.NodeID != core.LocalNodeID }), dlAny(nodes, func(n ndSnap) bool { vis, _ := v.nodeUpgradeVisible(n); return vis }), cmp.Or(pageWindowState("node-switcher-search", func() selectSearchState { return selectSearchState{} }), &selectSearchState{})
				popT, chkL, ckL, cfL, rmL, saC, sdC, sumT, chkDis, onChkAll, zC, ph, q := tr("nodes.popover.title"), tr("nodes.popover.check_all"), tr("nodes.action.check"), tr("nodes.action.config"), tr("nodes.action.remove"), stateCol(dlSA), stateCol(dlSD), trf("nodes.popover.summary", "online", online, "total", len(nodes)), v.busy || nd.checkAllBusy || len(nd.checking) > 0, v.act(func() { v.probeNodes("", false) }), s.Color{}, tr("common.select.search_placeholder"), &sSt.query
				pH1 := func() { ndTxt(popT, bodySz, fg1, s.FontWeight(600), dlNoSh) }
				pH2 := func() { smBadge(sumT, pick(online == len(nodes) && online > 0, dlSS, dlSN), badgeSoft) }
				pH3 := func() {
					b := design.Button("", design.ButtonGhost).Group().Style(sq28, s.Padding(0), s.Radius(r)).Label(chkL).Disabled(chkDis).OnClick(onChkAll)
					b.Children(func() { renderRefreshGlyphWithHover(14, fg2, fg1, nd.checkAllBusy, b) })
					design.Tooltip(b, chkL)
				}
				so, sLbl := design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: ph}, popT+" · "+ph
				sBox := dlDo(func() { bindSignal(q, true) }, func() { studioTextBox(q, so).Key("node-switcher-search-box").Style(dlFill).Label(sLbl) })
				ndCol("node-switcher-popover-body", ti, func() {
					ndTipGrp(dlDo(pH1, pH2, func() { ui.Spacer() }, pH3), dlFill, s.Align(s.Center), s.Gap(ti))
					cardDivider()
					ndIf(len(nodes) >= selectSearchThreshold, sBox, func() { sSt.query = "" })
					filt := keepWhere(nodes, func(n ndSnap) bool { return selectQueryMatches(sSt.query, v.nodeName(n), v.nodeHardwareLabel(n)) })
					renderRow := func(node ndSnap) {
						nid, nm, sel, isL, chk, ver := node.Record.NodeID, v.nodeName(node), node.Record.NodeID == active.Record.NodeID, node.Record.NodeID == core.LocalNodeID, v.nodeChecking(node.Record.NodeID), v.nodeCLIVersion(node)
						dk, stCol, svcs, dls := dotK(chk, node.Online), pick(chk, saC, fg3), countWhere(node.Services, func(sv ndSvc) bool { return engineLocked(sv.State) }), countWhere(node.Downloads, func(dl dlRemTask) bool { return !terminal(dl.State) })
						avBg := pick(sel, t.Color.Surface, t.Color.Sunken)
						ringBg := pick(sel, t.Color.AccentSelection, t.Color.Elevated)
						av1St := s.Of(s.Radius(t.Radius.SM), s.Background(avBg), border1(t.Color.BorderSubtle))
						av2St := s.Of(s.Position(s.Absolute), s.Bottom(0), s.Right(0), s.Radius(t.Radius.Full), s.Background(ringBg))
						stTxt := pick(chk, tr("nodes.status.checking"), pick(isL && nm != tr("nodes.role.local"), tr("nodes.role.local"), pick(!node.Online, tr("nodes.remote.offline"), pick(node.LatencyMS != nil, trf("nodes.status.latency_short", "ms", derefOr(node.LatencyMS)), ""))))
						hwT := joinParts(nonEmptyStrings(v.nodeHardwareLabel(node), pick(!node.Online, pick(node.Record.LastSeenAt != nil && !derefOr(node.Record.LastSeenAt).IsZero(), trf("nodes.last_seen", "time", v.formatNodeAgo(derefOr(node.Record.LastSeenAt))), tr("nodes.last_seen_unknown")), pick(svcs > 0, trf("nodes.activity.services", "count", svcs), "")), pick(dls > 0, trf("nodes.activity.downloads", "count", dls), "")))
						selBdr := pick(hc, acc, t.Color.Active.Border)
						rSt := append([]s.Attr{dlFill, s.Align(s.Center), s.Gap(at), s.Padding(0, ny, 0, 0), s.Radius(r)},
							pick(sel, []s.Attr{s.Background(t.Color.AccentSelection), border1(selBdr)}, []s.Attr{s.Background(s.Transparent), border1(s.Transparent), s.Hover(s.Background(t.Color.SurfaceHover)), s.Pressed(s.Background(t.Color.SurfacePressed))})...)
						rSt = append(rSt, design.ButtonTransition(false), siblingPositionTransition())
						ui.Row().Key("switcher-row-" + nid).Style(rSt...).Children(func() {
							selBtn := ui.Row().Key("switcher-sel-"+nid).Style(dlGrow, dlMin0, s.Align(s.Center), s.Gap(ti), s.Padding(ny, t.Space.Inset.ControlY, ny, ny), s.Radius(r)).FocusRingOffset(-2).Role(ui.RoleButton).Focusable().AccessSelected(sel).Label(tr("nodes.action.switch")+" · "+nm).OnClick(closeSw(func() { v.selectViewNode(nid) }))
							rNE, rHE, gH, outV := dlEl{}, dlEl{}, distinctNodeGPUHint(node, hwT), v.nodeCLIOutdated(node) && ver != ""
							avB := dlDo(func() { ndCB(32, 32, func() { renderBrandOSIcon(nodeOSHint(node), 16, pick(sel, fg1, fg2)) }, av1St) }, func() { ndCB(10, 10, func() { statusDot(7, dk) }, av2St) })
							rN := func() {
								rNE = ndTxt(nm, bodySz, fg1, s.FontWeight(pick(sel, s.Weight(600), s.Weight(500)))).TruncateMiddle()
							}
							r1 := func() { ndBox(rN, s.Shrink(1), dlMin0, s.Align(s.Start)) }
							rChk := func() { callIf(sel, func() { centerBox(14, 14, func() { decorIcon(remixicon.Check, 13, acc) }) }) }
							r2 := func() { dlCatBadge(outV, "switcher-outdated-"+nid, "v"+ver, dlSW, 0) }
							r3 := func() { callIf(stTxt != "", func() { ndTxt(stTxt, shSz, stCol, dlTN, dlNoSh) }) }
							hF2 := func() { rHE = renderHardwareCaptionLine(gH, hwT, false) }
							rowTop := func() { fillRow(at, dlDo(r1, rChk, r2, r3)) }
							rowBot := func() { callIf(hwT != "", func() { fillRow(at, hF2).Style(s.MinHeight(mH)) }) }
							selBtn.Children(dlDo(func() { centerBox(34, 34, avB) }, func() { vGrow(at, dlDo(rowTop, rowBot)) }))
							tooltipIfAnyTruncated(selBtn, rNE, nm, bodySz, pick(sel, 600, 500), rHE, hwT, cap, 400)
							tooltipRow(at, func() {
								callIf(hasUpg, func() {
									vis, run := v.nodeUpgradeVisible(node)
									uTip, uNm, uDis, onUp, uP := tr(pick(run, "nodes.upgrade.running", "nodes.upgrade.action")), nodeDisplayName(node), run || v.busy, v.act(func() { v.upgradeRemoteNode(node) }), pick(run, dots.PatternOrbit, dots.PatternName(""))
									uB := func() { ndGhost(uP, acc, remixicon.CircleArrowUp, acc, acc, uTip, uNm, uDis, onUp) }
									ndCB(28, 28, func() { callIf(vis, uB) }, collapseTransition()).Key("node-upgrade-slot-" + nid)
								})
								cDis, cP, onCk, onCf, onRm := chk || v.busy, pick(chk, dots.PatternRadar, dots.PatternName("")), v.act(func() { v.checkNode(nid) }), closeSw(func() { v.openNodeConfig(nid) }), closeSw(func() { v.requestRemoveNode(nid) })
								a1 := func() { ndGhost(cP, saC, remixicon.RefreshCw, fg3, fg1, ckL, nm, cDis, onCk) }
								a2 := func() { ndGhost("", zC, remixicon.Eye, fg3, fg1, cfL, nm, false, onCf) }
								a3 := func() { callIf(hasRem && !isL, func() { ndGhost("", zC, remixicon.Trash, fg3, sdC, rmL, nm, false, onRm) }) }
								a4 := func() { callIf(hasRem && isL, func() { ui.Box().Style(sq28, dlNoSh) }) }
								hShrink(at, dlDo(a1, a2, a3, a4)).Key("node-actions-trailing-" + nid).Style(siblingPositionTransition())
							})
						})
					}
					verticalFadeScrollBleed("node-switcher-list", 310, tr("nodes.switcher.list_aria"), t.Card.Padding, func() { vStack(at, func() { dlEach(filt, renderRow) }) })
					dlDo(func() { callIf(len(filt) == 0, func() { studioSelectNoMatch(sSt.query, len(nodes)) }) }, func() { cardDivider() })()
					addL, addR := tr("nodes.switcher.add"), ui.Row().Key("popover-add-node").Style(dlFill, s.Align(s.Center), s.Gap(ti), s.Padding(ny, ny), s.Radius(r), border1(s.Transparent)).Role(ui.RoleButton).Focusable()
					applyHoverPressBg(addR.Label(addL), s.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false).OnClick(onAdd).Children(dlDo(func() { centerBox(34, 24, func() { remixicon.Icon(remixicon.Plus, 15, acc, addR) }) }, func() { tooltipOnParentIfTruncated(addR, ndTxt(addL, bodySz, fg1, s.FontWeight(500), dlGrow), addL, bodySz, 500) }))
				}, sizeHeightTransition())
			})
		}, ui.Placement{Side: ui.SideBottom, Align: s.Start, EdgeMargin: t.Space.Rel.Group})
	}).Style(dlMin0)
}
