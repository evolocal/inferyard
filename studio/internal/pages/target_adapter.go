package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/bundles"
	"inferyard/internal/engine"
	"inferyard/internal/proxy"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type ndActCtx string

func (a ndActCtx) aria(b string) string                { return b + string(a) }
func callIf(c bool, f func())                          { pick(c && f != nil, f, ndNoop)() }
func (v *viewState) onActiveNode(id string, fn func()) { callIf(v.activeNodeID() == id, fn) }
func (v *viewState) activeNodeID() string              { return ndPick(v, v.nodes.activeID, core.LocalNodeID) }
func (v *viewState) activeNodeOnline() bool            { return !v.remoteView() || v.activeNode().Online }
func (v *viewState) activeCanLaunchService() bool {
	return !v.busy && ndPick(v, v.activeNodeOnline(), v.serveSupported)
}
func (v *viewState) activeDevice() core.DeviceResponse {
	return ndPick(v, v.activeNode().DeviceSnapshot, v.device)
}
func (v *viewState) activeRegistry() core.Registry {
	return ndPick(v, core.ProjectNodeRegistry(v.activeNode()), v.registry)
}
func (v *viewState) activeQueueActivity() queueActivity {
	q, _ := v.runtimeQueueState(v.activeRuntimeSlice())
	return q
}
func (v *viewState) applyNodeSnapUI(rep bool, after func()) {
	sn := v.captureNodeStateSnapshot(rep)
	v.updateView(func() { v.applyNodeStateSnapshot(sn); callIf(true, after) })
}
func (v *viewState) runNodeSimple(act, toast string, fn func() *core.ApiError) {
	v.runRemoteSnap(act, "", false, func() (string, *core.ApiError, func()) { return toast, fn(), nil })
}
func (v *viewState) runRemoteSnap(act, nid string, rep bool, call func() (string, *core.ApiError, func())) {
	v.workAsForNode(act, nid, func() (string, *core.ApiError) {
		t, e, onUI := call()
		callIf(e == nil, func() { v.applyNodeSnapUI(rep, onUI) })
		return pick(e != nil, "", t), e
	})
}
func ndAgent(n string, t core.RunTask) *agentTask { r := agentBenchFromTask(t); r.nodeID = n; return r }
func (v *viewState) activeStarterRecommendation() core.StarterRecommendation {
	rec, ok := core.ParseStarterRecommendation(v.activeDevice().Snapshot)
	return pick(ok, func() core.StarterRecommendation { return rec }, pick(v.remoteView(), func() core.StarterRecommendation { return core.StarterRecommendation{} }, pick(v.service != nil, func() core.StarterRecommendation { return v.service.RecommendedStarter() }, core.StaticFallbackStarterRecommendation)))()
}
func (v *viewState) resetTargetTransientSelections() {
	v.clearModelsReturn()
	v.installedFocusModel, v.installedFocusScroll = "", false
	v.servicesTab, v.clients.detailOpen = servicesTabServices, false
	v.restoreOrDefaultModelsTab()
	mc, ml, nd := &v.modelCatalog, &v.modelLibrary, &v.nodes
	mc.engineFilter, mc.engineName, mc.drawerOpen, ml.installedEngineFilter, ml.installedEngineName, ml.installedSourceFilter, nd.catalog, nd.catalogNodeID, nd.remoteCustomURL, nd.remoteModelDetails, nd.remoteEngineDetails, nd.remoteEngineUpgradePath = "all", "", false, "all", "", installedSourceAll, nil, "", "", "", "", ""
	nd.remoteEngineUpgradeExplicit, nd.remoteEngineSelection, nd.cleanNodeConfirm, nd.logOpen, nd.compareOpen, nd.logReqSeq = false, downloadsUIState{}, false, false, false, nd.logReqSeq+1
	v.cleanArtifactsConfirm, v.serviceParams.open, v.serviceUsage.open, v.standalone.drawerOpen, v.overviewHwExpanded, v.failure, v.failurePage, v.benchFlowOpen, v.detailID, v.extCheckDialog, v.pendingDeletePreset, v.pendingDestructive, v.pendingModelDownload, v.pendingProcessClose, v.resumeSource, v.pendingTaskSelection, v.skipAutoModelAdopt, v.probingReuse, v.probeReuseSeq = false, false, false, false, false, nil, "", false, "", extConnCheckDialogState{}, nil, destructiveRequest{}, nil, pendingProcessCloseState{}, nil, nil, false, false, v.probeReuseSeq+1
	v.standalone.resetNodeScopedState()
	v.standalone.syncPreparingView(v.activeNodeID())
	callIf(v.sweep != nil, func() { v.sweep.confirmServices = nil })
	callIf(v.agentBench != nil && v.agentBench.current != nil && !v.agentBench.current.active(), func() { v.agentBench.current = nil })
	v.closeOpenedReport()
	v.refreshVisibleClientsStatus()
}
func (v *viewState) ndCB(a, n, j, k string, f func()) {
	fn, t, ctx := ndFn3E(v, v.nodes.cancelBenchmarkFn, (*core.Service).CancelNodeBenchmark), dlTR(k), v.nodeContext()
	run := func() (string, *core.ApiError, func()) { _, e := fn(ctx, n, j); return t, e, f }
	callIf(n != "" && j != "" && fn != nil, func() { v.runRemoteSnap(a, "", false, run) })
}
func (v *viewState) cancelRemoteAgentBench(id, j string) {
	v.ndCB("cancel-remote-agent-bench", id, j, "agent_bench.toast.cancel_requested", nil)
}
func (v *viewState) cancelRemoteTaskByID(j string) {
	v.ndCB("cancel-remote-job", v.activeNodeID(), j, "dashboard.toast.cancel_requested", v.refreshRemoteViewedDetail)
}
func (v *viewState) openRemoteAgentBench(n string, t core.RunTask) {
	v.openRemoteAgentBenchTask(ndAgent(n, t))
}
func (v *viewState) openRemoteAgentBenchTask(sel *agentTask) {
	callIf(sel != nil && sel.nodeID != "", func() {
		w := v.ensureAgentBenchWorkspace()
		fn := ndFn3E(v, v.nodes.readAgentBenchFn, (*core.Service).ReadNodeAgentBench)
		turnsFn := ndFn3E(v, v.nodes.readAgentBenchTurnsFn, (*core.Service).ReadNodeAgentBenchTurns)
		ctx := v.nodeContext()
		v.closeOpenedReport()
		v.selected, v.reportsTab = "reports", reportsTabAgentBench
		ld := func() (inferyard.AgentInteractionResult, []proxy.TurnRecord, *core.ApiError) {
			res, err := fn(ctx, sel.nodeID, sel.id)
			if err != nil {
				return inferyard.AgentInteractionResult{}, nil, err
			}
			var turns []proxy.TurnRecord
			if turnsFn != nil {
				turns, _ = turnsFn(ctx, sel.nodeID, sel.id)
			}
			return res, turns, nil
		}
		ndIf(fn == nil, func() { c := *sel; c.result, c.turns, w.opened = nil, nil, &c }, func() { v.loadAgentBenchTaskAsync(sel, ld) })
	})
}
func (v *viewState) selectRemoteTask(id string) {
	v.syncViewedDetailTask(id)
	v.selected, v.benchFlowOpen, v.detailID = "benchmarks", false, id
	v.refreshRemoteViewedDetail()
}
func (v *viewState) refreshRemoteViewedDetail() {
	callIf(v.remoteView() && v.detailID != "", func() {
		fn, d, err := ndFn2E(v, v.nodes.nodeRunDetailFn, (*core.Service).NodeRunDetail), core.RunTaskDetail{}, (*core.ApiError)(nil)
		callIf(fn != nil, func() { d, err = fn(v.activeNodeID(), v.detailID) })
		j, ok := findOne(v.activeNode().Jobs, func(j core.RemoteNodeJob) bool { return j.Task.TaskId == v.detailID })
		rd := pick(fn != nil && err == nil, &d, &core.RunTaskDetail{Task: j.Task, Progress: j.Progress, Resources: j.Resources})
		callIf((fn != nil && err == nil) || ok, func() { v.detail, v.detailError = rd, nil })
	})
}
func (v *viewState) activeBenchmarkTasks() []core.RunTask {
	jobs := pick(v.remoteView(), v.activeNode().Jobs, ([]core.RemoteNodeJob)(nil))
	return pick(!v.remoteView(), v.tasks, pick(len(jobs) > 0, mapTo(jobs, func(j core.RemoteNodeJob) core.RunTask { return j.Task }), ([]core.RunTask)(nil)))
}
func (v *viewState) activeTaskProgress(t core.RunTask) *core.RunProgress {
	j, _ := findOne(pick(v.remoteView(), v.activeNode().Jobs, ([]core.RemoteNodeJob)(nil)), func(j core.RemoteNodeJob) bool { return j.Task.TaskId == t.TaskId })
	return pick(v.remoteView(), j.Progress, pick(v.running() != nil && v.running().TaskId == t.TaskId, v.runProgress, (*core.RunProgress)(nil)))
}
func (v *viewState) ensureAgentBenchWorkspace() *agentBenchWorkspace {
	callIf(v.agentBench == nil, func() {
		v.agentBench = &agentBenchWorkspace{context: inferyard.DefaultAgentInteractionTier, agentID: defaultAgentDriverID(nil)}
	})
	v.agentBench.context = cmp.Or(v.agentBench.context, inferyard.DefaultAgentInteractionTier)
	v.agentBench.agentID = cmp.Or(v.agentBench.agentID, defaultAgentDriverID(v.agentBench.drivers))
	return v.agentBench
}
func remoteWorkspaceBundles() []inferyard.BundleProgress {
	ns, err := bundles.WorkspaceBundles()
	setIf(&ns, err != nil || len(ns) == 0, []string{inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps})
	return mapTo(ns, func(n string) inferyard.BundleProgress {
		raw, e := json.Marshal(bundles.CatalogEntry(n)["description"])
		return inferyard.BundleProgress{Bundle: n, Description: pick(e == nil && string(raw) != "null", json.RawMessage(raw), nil)}
	})
}
func (v *viewState) remoteSelectedBundleIDs() []string {
	avail := remoteWorkspaceBundles()
	callIf(v.selectedBundles == nil, func() { v.selectedBundles = defaultSelectedBundles(avail) })
	return mapTo(keepWhere(avail, func(b inferyard.BundleProgress) bool { return v.selectedBundles[b.Bundle] }), func(b inferyard.BundleProgress) string { return b.Bundle })
}
func (v *viewState) openRemoteNewBenchmark() {
	w, reg := v.ensureAgentBenchWorkspace(), v.activeRegistry()
	w.current, w.opened, w.selected, w.sweep, w.typeTab, w.typeTabSeen, v.task.failure, v.detailID, v.benchFlowOpen, v.benchmarksTab = nil, nil, false, false, 0, 0, nil, "", true, benchmarksTabTasks
	v.remoteSelectedBundleIDs()
	m, ok := v.findModelAsset(v.model)
	setIf(&v.model, !ok || !m.Available, orDefault(keepWhere(reg.Models, func(c core.ModelAsset) bool { return c.Available }), nil).Name)
	_, hasE := v.findEngineAsset(v.engine)
	v.engine = cmp.Or(v.resolveCompatibleEngineForModel(v.model), pick(hasE, v.engine, ""), orDefault(reg.Engines, nil).Name)
}
func remoteBenchmarkModelOptions(reg core.Registry) []design.NativeSelectOption[string] {
	return mapTo(keepWhere(reg.Models, func(m core.ModelAsset) bool { return m.Available }), func(m core.ModelAsset) ndOpt { return ndOpt{Value: m.Name, Label: modelLabel(m)} })
}
func formatGiB(bytes int64) string {
	n := int64(float64(bytes) / (1 << 30) * 10)
	return strings.TrimRight(strings.TrimRight(dlFmt("%d.%d", n/10, max(n%10, -(n%10))), "0"), ".")
}
func (v *viewState) remoteBenchmarkFlowView() {
	node, w := v.activeNode(), v.ensureAgentBenchWorkspace()
	id, reg := node.Record.NodeID, v.activeRegistry()
	v.remoteSelectedBundleIDs()
	body := func() {
		dlRev("remote-bench-offline-"+id, !node.Online, func() { v.libraryRemoteOfflineStrip(node) })
		if w.current != nil && w.current.nodeID == id {
			j, ok := findOne(node.Jobs, func(j core.RemoteNodeJob) bool { return j.Task.TaskId == w.current.id && j.Task.AgentBench != nil })
			callIf(ok, func() { u := ndAgent(id, j.Task); preserveAgentBenchResult(w.current, u); w.current = u })
			v.agentBenchTaskView()
			return
		}
		mOpts := remoteBenchmarkModelOptions(reg)
		if len(mOpts) == 0 || len(reg.Engines) == 0 {
			v.renderRemoteBenchmarkMissingAssetsCard(reg)
			return
		}
		setIf(&v.model, !hasSelectOption(mOpts, v.model), mOpts[0].Value)
		selM, hasM := v.findModelAsset(v.model)
		eOpts := mapTo(keepWhere(reg.Engines, func(e core.EngineAsset) bool { return !hasM || v.compatibleBenchmarkEngineForView(selM, e) }), func(e core.EngineAsset) ndOpt {
			u := w.selected && !v.engineSupportsAgentBench(e.Name)
			return ndOpt{Value: e.Name, Label: computeBackendChoiceLabel(e.Name, v.engineComputeBackend(e)) + pick(u, " · "+tr("common.unavailable"), ""), Disabled: u}
		})
		firstEn, _ := findOne(eOpts, func(o ndOpt) bool { return !o.Disabled })
		v.engine = pick(len(eOpts) == 0, "", pick(hasSelectOption(eOpts, v.engine), v.engine, pick(w.selected && firstEn.Value != "", firstEn.Value, orDefault(eOpts, nil).Value)))
		steps, stepCount, stepKind, eL := ([]design.WorkflowStepItem)(nil), "", design.StateKind(0), tr("common.engine")
		callIf(!w.sweep && w.selected, func() { steps, stepCount, stepKind = agentWorkflowSteps(0, false, nil) })
		callIf(!w.sweep && !w.selected, func() { steps, _, _, stepCount, stepKind = v.benchmarkWorkflowSteps() })
		eFld := func() { v.engineSelectField("remote-benchmark-engine-select", eL, "", &v.engine, eOpts) }
		renderSel := func() {
			sizeMeta := ""
			if hasM && selM.SizeBytes != nil && *selM.SizeBytes > 0 {
				sizeMeta = pick(*selM.SizeBytes < 50*1024*1024, compactAssetBytes(*selM.SizeBytes), dlTRf("dashboard.model_meta.size_gib", "gib", formatGiB(*selM.SizeBytes)))
			}
			meta := joinNonEmptyParts(pick(hasM && selM.Architecture != "", dlTRf("dashboard.model_meta.arch", "arch", selM.Architecture), ""), sizeMeta)
			v.modelSelectField("remote-benchmark-model-select", tr("common.model"), meta, &v.model, mOpts)
			ndCol("remote-benchmark-engine-slot", 0, dlDo(func() { dlWarn(len(eOpts) == 0, tr("models.serve.drawer.no_engine")) }, func() { callIf(len(eOpts) > 0, eFld) }), s.MinHeight(60), sizeHeightTransition())
		}
		abSpec := agentConfigPanelSpec{noticeKey: "remote-agent-block-reason", maxCtx: pick(hasM, selM.ContextLength, (*int64)(nil)), reason: v.remoteAgentBenchBlockReason(node, selM, hasM), busy: v.actionBusy("start-remote-agent-bench"), onStart: v.act(func() { v.startRemoteBenchmark(true) })}
		candBody := func() {
			avail, selB := remoteWorkspaceBundles(), v.remoteSelectedBundleIDs()
			v.renderBundlePicker("remote-bundle-", "remote-bundle-required-slot", avail, false, len(selB))
			dlDo(v.benchmarkReasoningView, func() { v.renderBenchmarkProcessInterference("remote-candidate-process-interference", true) }, func() { cardDivider() })()
			can, lbl, busy, onGo := node.Online && !v.busy && !remoteNodeHasActiveJob(node) && hasM && v.engine != "" && len(selB) > 0, tr("dashboard.candidate.start"), v.actionBusy("start-remote-candidate"), v.act(func() { v.startRemoteBenchmark(false) })
			dialogActionsRow(func() { primaryActionButton(lbl, busy).Disabled(!can).OnClick(onGo) })
		}
		bd := func(_ bool) {
			callIf(v.task.failure != nil && !w.sweep, func() { errorView(v.task.failure) })
			callIf(!v.sweepModeSwitchWithParams(dlDo(renderSel, func() { v.sweepSelection() })), dlDo(renderSel, func() { ndIf(w.selected, func() { v.renderAgentBenchConfigPanel(abSpec) }, candBody) }))
		}
		pipelineCard(design.PipelineCardOptions{Key: "remote-benchmark-wizard-" + id, ModeSwitch: func() { v.agentBenchTypeSwitch() }, Steps: steps, Current: 2, Failed: v.task.failure != nil, StepCount: stepCount, StepKind: stepKind, RowLabel: tr(pick(w.sweep, "sweep.tab", pick(w.selected, "agent_bench.task.progress_card", "dashboard.progress.row_label"))), Body: bd})
	}
	layoutFocusedFlow(func() { vStack(design.TokensOf().Space.Rel.Group, body) })
}
func (v *viewState) remoteAgentBenchBlockReason(node core.NodeSnapshot, model core.ModelAsset, hasModel bool) string {
	_, hasEng := v.findEngineAsset(v.engine)
	w := v.ensureAgentBenchWorkspace()
	k := cmp.Or(
		pick(!node.Online, "nodes.remote.offline", ""),
		pick(v.busy, "agent_bench.block.busy", ""),
		pick(remoteNodeHasActiveJob(node), "agent_bench.block.running", ""),
		pick(v.engine == "" || !hasEng, "agent_bench.block.no_engine", ""),
		pick(!v.engineSupportsAgentBench(v.engine), "agent_bench.block.engine_unsupported", ""),
		pick(!hasModel || !model.Available, "agent_bench.error.model_missing", ""),
		pick(derefOr(model.ContextLength) > 0 && int64(w.context) > derefOr(model.ContextLength), "core.agent_bench.err.context_unsupported", ""),
		pick(!v.agentDriverAvailable(w.agentID), "agent_bench.block.agent_missing", ""),
	)
	return pick(k != "", dlTR(k), "")
}
func (v *viewState) startRemoteBenchmark(isAgent bool) {
	node, ctx := v.activeNode(), v.nodeContext()
	id := node.Record.NodeID
	callIf(node.Online && !v.busy && id != "" && v.model != "" && v.engine != "", func() {
		if isAgent {
			w := v.ensureAgentBenchWorkspace()
			fn := ndFn3E(v, v.nodes.startAgentBenchFn, (*core.Service).StartNodeAgentBench)
			req := core.StartAgentBenchRequest{
				Model:         v.model,
				Engine:        v.engine,
				AgentID:       cmp.Or(w.agentID, defaultAgentDriverID(w.drivers)),
				Context:       w.context,
				Scenario:      inferyard.AgentInteractionDefaultScenario,
				ReasoningMode: "off",
				Repeats:       1,
			}
			callIf(fn != nil, func() {
				v.runRemoteSnap("start-remote-agent-bench", id, false, func() (string, *core.ApiError, func()) {
					t, err := fn(ctx, id, req)
					ok := func() { w.current, w.opened, v.benchFlowOpen = ndAgent(id, t), nil, true }
					return "", err, func() { v.onActiveNode(id, ok) }
				})
			})
			return
		}
		bnds, fn := v.remoteSelectedBundleIDs(), ndFn3E(v, v.nodes.startCandidateBenchmarkFn, (*core.Service).StartNodeCandidateBenchmark)
		callIf(len(bnds) > 0 && fn != nil, func() {
			reuseID := ""
			if ex, ok := v.findRunningServiceByModelEngine(v.model, v.engine); ok && ex.State == "running" {
				eng, hasE := v.findEngineAsset(v.engine)
				m, hasM := v.findModelAsset(v.model)
				fam := cmp.Or(ex.Family, eng.Family, pick(hasE && eng.Kind != "local_installation", "llama-cpp", ""))
				caps, _ := engine.CapabilitiesOf(fam)
				minCtx := engineMinReusableContext(fam)
				cSz := pick(caps.RequiresRuntimeConfig && ex.ContextSize <= 0, minCtx, ex.ContextSize)
				setIf(&reuseID, cSz <= 0 || cSz >= v.benchmarkDefaultContextForBundles(bnds, m, hasM, minCtx), ex.ServiceID)
			}
			req := core.RemoteCandidateBenchmarkRequest{ModelName: v.model, EngineName: v.engine, Bundles: bnds, ReasoningMode: v.effectiveReasoningMode(), ReuseServiceID: reuseID, InitialExclusivity: v.pendingExclusivity}
			v.clearPendingExclusivity()
			v.runRemoteSnap("start-remote-candidate", id, false, func() (string, *core.ApiError, func()) {
				t, err := fn(ctx, id, req)
				callIf(err != nil, func() { v.updateView(func() { v.onActiveNode(id, func() { v.task.failure = err }) }) })
				onOK := dlDo(func() { v.task.failure, v.benchFlowOpen = nil, false }, func() { callIf(t.TaskId != "", func() { v.selectRemoteTask(t.TaskId) }) })
				return dlTR("dashboard.toast.run_started"), err, func() { v.onActiveNode(id, onOK) }
			})
		})
	})
}
func appendCapped[T any](xs []T, lim int, fn func(T) bool) {
	for i, n := 0, 0; i < len(xs) && n < lim; i++ {
		callIf(fn(xs[i]), func() { n++ })
	}
}
func (v *viewState) renderBenchmarkRecentSection(isRem bool, tasks []core.RunTask, lk sweepRunLookup) {
	t, hist := design.TokensOf(), ([]core.RunSummary)(nil)
	callIf(!isRem, func() { hist = v.historyRuns() })
	tip, open, hA := tr("benchmarks.recent.view_all_history"), v.act(func() { v.historyFromFlow, v.benchmarksTab = false, benchmarksTabHistory }), s.Of(dlFill, s.MinHeight(t.Control.MD), s.Align(s.Center), s.Gap(t.Space.Rel.Tight))
	hB := dlDo(func() { heading(tr("benchmarks.group.recent"), 3).Style(dlGrow) }, func() { dlIconBtn(!isRem && len(hist) > 0, outlineIconButton, remixicon.History, tip, "", false, open) })
	vStack(t.Space.Rel.Group, dlDo(func() { ndTipGrp(hB, hA) }, func() {
		staggerColumn("benchmarks-recent-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			nid, seen, repByTask, found := v.activeNodeID(), map[string]bool{}, map[string]string{}, false
			setR := func(k, val string) { callIf(k != "" && val != "", func() { repByTask[k] = val }) }
			dlEach(pick(isRem, v.activeNode().Jobs, nil), func(j core.RemoteNodeJob) { setR(j.Task.TaskId, j.RemoteReportID) })
			add := func(ok bool, k string, fn func(), ks ...string) bool {
				dlEach(pick(ok, ks, nil), func(x string) { callIf(x != "", func() { seen[x] = true }) })
				callIf(ok, func() { found = true; items.Item(k, fn) })
				return ok
			}
			appendCapped(tasks, 5, func(tk core.RunTask) bool {
				rid := repByTask[tk.TaskId]
				return add(terminal(tk.State) && lk.sweepIDForTask(tk) == "", "recent-task-"+tk.TaskId, func() { v.renderBenchmarkTaskRowWithLookup(tk, lk) }, dlCleanPtr(tk.RunPath), tk.TaskId, emptyText(tk.RunId), rid, pick(rid != "", core.RemoteReportReference(nid, rid), ""))
			})
			appendCapped(v.sweeps, 5, func(rc core.SweepRecord) bool {
				return add((rc.State == core.SweepStateCompleted || rc.State == core.SweepStateCancelled) && v.sweepOnActiveNode(rc), "recent-sweep-"+rc.ID, func() { v.renderSweepListRow(rc) })
			})
			var abH []*agentTask
			callIf(!isRem && v.agentBench != nil, func() { abH = v.agentBench.history })
			appendCapped(abH, 5, func(r *agentTask) bool {
				return add(r != nil && r.nodeID == "" && !r.active() && !seen[r.id], "recent-agent-"+r.id, func() { v.renderBenchmarkTaskRowWithLookup(r.toRunTask(), lk) }, r.id)
			})
			ic, repB, uSt := func() { decorIcon(remixicon.FileText, 16, t.Color.FgSecondary) }, func() { dlSoft(tr("common.report"), dlSS) }, s.Of(s.AlignSelf(s.Center), s.Background(t.Color.Sunken), s.BorderWidth(1), s.BorderColor(t.Color.BorderSubtle))
			callIf(isRem, func() {
				appendCapped(v.reportSummaries(), 5, func(u core.UnifiedReportSummary) bool {
					ok := u.NodeID == nid && !seen[u.ReportRef] && (u.RemoteReportID == "" || !seen[u.RemoteReportID]) && !reportAlreadyListed(u.ReportSummary, seen) && lk.sweepIDForUnifiedReport(u) == ""
					mk := func(r float32) listRowOptions {
						return listRowOptions{Leading: func() { centerBox(32, 32, ic).Style(s.Radius(r), uSt) }, Title: reportHeadingFor(u.ReportSummary), Subtitle: reportSubheadingFor(u.ReportSummary), Trailing: repB, OnClick: v.act(func() { v.openReport(u.ReportRef) })}
					}
					return add(ok, "recent-urep-"+u.ReportRef, func() { compactListRowCard("bench-recent-urep-"+u.ReportRef, mk, nil) })
				})
			})
			appendCapped(pick(!isRem, v.reports, nil), 5, func(rp core.ReportSummary) bool {
				return add(!reportAlreadyListed(rp, seen) && lk.sweepIDForReport(rp) == "", "recent-rep-"+cmp.Or(rp.ReportId, rp.Path), func() { v.renderRecentReportRowWithLookup(rp, lk) }, append(slices.Clone(rp.RunIds), mapTo(rp.RunPaths, dlCleanPtr)...)...)
			})
			appendCapped(hist, 5, func(r core.RunSummary) bool {
				p := cleanMatchPath(r.Path)
				return add((p == "" || !seen[p]) && (r.RunId == "" || !seen[r.RunId]) && lk.sweepIDForRun(r) == "", "recent-hist-"+cmp.Or(r.RunId, p), func() { v.renderRecentHistoryRunRowWithLookup(r, lk) }, p, r.RunId)
			})
			callIf(!found, func() { items.Item("recent-empty", func() { secondaryCaption(tr("benchmarks.group.recent_empty")) }) })
		})
	}))
}
func (v *viewState) localExitedNotices() []core.ServiceExitNotice {
	return pick(len(v.exitedNotices) > 0, v.exitedNotices, pick(v.exitedNotice != nil, []core.ServiceExitNotice{derefOr(v.exitedNotice)}, ([]core.ServiceExitNotice)(nil)))
}
func (v *viewState) activeRuntimeSlice() core.NodeRuntimeSlice {
	id := v.requestedNodeID()
	if v.nodeReadAPI() != nil {
		sn, ok := v.runtimeRead.guard.CurrentFor(id)
		return pick(ok, sn, core.NodeRuntimeSlice{NodeID: id, DisplayName: id, IsRemote: id != core.LocalNodeID, Online: id == core.LocalNodeID})
	}
	if a := v.activeNode(); a.Record.NodeID != core.LocalNodeID {
		return core.ProjectRemoteRuntimeSlice(a)
	}
	return core.ProjectLocalRuntimeSlice(v.activeNode().Record.DisplayName, v.managedServices, v.engineState, v.localExitedNotices(), v.tasks)
}
func (v *viewState) runtimeNodeSnapshot(rt core.NodeRuntimeSlice) core.NodeSnapshot {
	n, ok := v.findNode(rt.NodeID)
	setIf(&n, !ok, ndSnap{Record: core.NodeRecord{NodeID: rt.NodeID}})
	n.Online, n.Record.DisplayName = rt.Online, cmp.Or(n.Record.DisplayName, rt.DisplayName, pick(ok, "", rt.NodeID))
	return n
}
func (v *viewState) activeLauncherStatus() (bool, string) {
	return ndPick(v, v.activeNodeOnline(), v.serveSupported), pick(!v.remoteView() && !v.serveSupported && !v.serveProbing, "models.serve.blocked.cli_outdated", "")
}
func (v *viewState) activeRecentServices() []core.ServicePreset {
	id := v.activeNodeID()
	_, ok := v.nodes.recentServices[id]
	callIf(v.remoteView() && !ok && v.service != nil, func() { setMap(&v.nodes.recentServices, id, v.service.RecentNodeServices(id)) })
	return ndPick(v, v.nodes.recentServices[id], v.recentServices)
}
func (v *viewState) refreshActiveRecentServicesCache() {
	svc, id := v.service, v.activeNodeID()
	callIf(svc != nil && !v.remoteView(), func() { v.recentServices = svc.RecentServices() })
	callIf(svc != nil && v.remoteView(), func() { setMap(&v.nodes.recentServices, id, svc.RecentNodeServices(id)) })
}
func (v *viewState) removeActiveRecentPresetsLocal(keys []core.ServicePresetKey) int {
	id := v.activeNodeID()
	isLoc, tgts := id == "" || id == core.LocalNodeID, make(map[core.ServicePresetKey]bool, len(keys))
	list := pick(isLoc, v.recentServices, v.nodes.recentServices[id])
	dlEach(keys, func(k core.ServicePresetKey) {
		tgts[core.ServicePresetKey{Model: trim(k.Model), Engine: trim(k.Engine), PresetName: trim(k.PresetName)}] = true
	})
	kept, ok := slices.DeleteFunc(slices.Clone(list), func(it core.ServicePreset) bool { return tgts[recentPresetKey(it)] }), len(list) > 0 && len(keys) > 0
	ndIf(isLoc, func() { callIf(ok, func() { v.recentServices = kept }) }, func() { callIf(ok && v.nodes.recentServices != nil, func() { v.nodes.recentServices[id] = kept }) })
	return len(list) - len(kept)
}
func upsertServicePresetSlice(existing []core.ServicePreset, p core.ServicePreset) []core.ServicePreset {
	p.PresetName = trim(p.PresetName)
	return append([]core.ServicePreset{p}, slices.DeleteFunc(slices.Clone(existing), func(x core.ServicePreset) bool {
		return x.Model == p.Model && x.Engine == p.Engine && trim(x.PresetName) == p.PresetName
	})...)
}
func (v *viewState) upsertActiveRecentServiceLocal(p core.ServicePreset) {
	rem := func() {
		p.NodeID = v.activeNodeID()
		setMap(&v.nodes.recentServices, p.NodeID, upsertServicePresetSlice(v.nodes.recentServices[p.NodeID], p))
	}
	ndIf(!v.remoteView(), func() { v.upsertRecentServiceLocal(p) }, rem)
}
func (v *viewState) openServiceParamsDrawerForModel(m core.ModelAsset) {
	callIf(!v.remoteView(), v.verifyTaskEngines)
	v.refreshDrawerMemorySnapshot()
	nm := cmp.Or(m.Name, remotePathBase(m.Path))
	eng := v.defaultServiceEngineForModel(nm)
	v.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: eng, model: nm}
	v.applyPresetForSelection(nm, eng)
}
func (v *viewState) launchRemoteStandaloneRequestOnPage(origin, nid string, req core.StandaloneStartRequest) {
	callIf(nid != "", func() {
		sa, fn := &v.standalone, ndFn3E(v, v.nodes.startTargetServiceFn, (*core.Service).StartTargetService)
		sa.drawerOpen, v.serviceParams.open = false, false
		sa.setPreparingForNode(nid, req.Model, fn != nil, v.activeNodeID())
		v.onActiveNode(nid, func() {
			sa.lastModel = req.Model
			setMap(&sa.lastParams, req.Model, standaloneAttempt{engine: req.Engine, context: req.ContextSize})
			sa.setLastErrorForTarget(req.Model, nid, req.Engine, nil)
		})
		callIf(fn != nil, func() {
			go func() {
				st, err := fn(v.nodeContext(), nid, req)
				v.applyNodeSnapUI(false, func() {
					sa.setPreparingForNode(nid, req.Model, false, v.activeNodeID())
					v.onActiveNode(nid, func() {
						callIf(err != nil, func() { v.recordStandaloneStartError(origin, nid, req, err) })
						callIf(err == nil, dlDo(func() { v.clearStandaloneStartError(nid, req); v.markServiceExpanded(serviceKey(st)) }, func() { v.enqueueStatusToast(dlTR("models.serve.toast.started")) }))
					})
				})
			}()
		})
	})
}
func (v *viewState) stopRemoteManagedServiceByID(sid string) {
	id, fn := v.activeNodeID(), ndFn3E(v, v.nodes.stopTargetServiceFn, (*core.Service).StopTargetService)
	run := func() *core.ApiError { _, err := fn(v.nodeContext(), id, sid); return err }
	callIf(id != "" && trim(sid) != "" && fn != nil, func() { v.runNodeSimple("stop-remote-service", dlTR("models.serve.toast.stopping"), run) })
}
func (v *viewState) stopRemoteServiceOnPageThen(origin, nid, sid string, after func()) {
	fn := ndFn3E(v, v.nodes.stopTargetServiceFn, (*core.Service).StopTargetService)
	ndIf(fn == nil, after, func() {
		go func() {
			stopCtx, cancel := context.WithTimeout(v.nodeContext(), 15*time.Second)
			defer cancel()
			_, err := fn(stopCtx, nid, sid)
			v.applyNodeSnapUI(false, func() {
				callIf(err == nil, after)
				callIf(err != nil && nid != "", func() { v.standalone.clearPreparingForNode(nid, v.activeNodeID()) })
				callIf(err != nil, func() { v.onActiveNode(nid, func() { v.failure, v.failurePage = err, origin }) })
			})
		}()
	})
}
func (v *viewState) dismissRemoteExitNotice(nid, noticeID string) {
	if v.service != nil {
		go func() { _ = v.service.DismissTargetExitedServiceNotice(nid, noticeID); v.syncNodeStateFromBG(false) }()
		return
	}
	rm := func(n core.ServiceExitNotice) bool { return noticeID == "" || n.ID == noticeID }
	v.updateNodeSnap(nid, func(sn *ndSnap) { sn.ExitNotices = slices.DeleteFunc(sn.ExitNotices, rm) })
}
func ndTipCardBtn(danger bool, icon func() *ui.SVG, tip, lbl string, dis bool, fn func()) {
	mk := pick(danger, cardDangerIconButton, cardGhostIconButton)
	iconButtonWithTooltip(tip, func() ui.Element { return mk(icon, "").Label(lbl).Disabled(dis) }).OnClick(fn)
}
func (v *viewState) renderServiceCardActionsAndTunnel(st core.EngineState, modelName, engineTitle string, innerR float32, multi bool) {
	t, rt, act := design.TokensOf(), v.activeRuntimeSlice(), ndActCtx(pick(multi, " · "+modelName, ""))
	gw, tgtKey := v.gatewayStatusSnapshot(), v.serviceGatewayTargetKey(rt, st)
	uiURL, webReason, locURL, canWeb, hasLoc := "", pick(rt.IsRemote, tr("nodes.remote.usage_requires_tunnel"), ""), "", false, false
	if !rt.IsRemote {
		uiURL, canWeb, webReason = serviceWebUIInfo(st)
		locURL, hasLoc = serviceLocalURL(st)
	} else if tn := v.tunnelForService(rt.NodeID, st.ServiceID); tn != nil {
		locURL, hasLoc, webReason = tn.LocalURL, true, ""
		callIf(st.State == "running", func() { uiURL, canWeb, webReason = webUIInfoForURL(st, dlTrimSfx(tn.LocalURL, "/v1"), true) })
	}
	svcKey, served := serviceKey(st), cmp.Or(trim(st.ServedModel), modelName)
	canChat, canLogs := st.State == "running" && (!rt.IsRemote || rt.Online) && !v.busy && !v.chatTargetSwitchBlocked(v.chatServiceTargetID(st)), (!rt.IsRemote && st.LogPath != "") || (rt.IsRemote && rt.Online && st.ServiceID != "")
	overflow := []moreMenuItem{{Label: tr("workspace.benchmark"), Icon: remixicon.Gauge, Disabled: (rt.IsRemote && !rt.Online) || v.probingReuse || v.busy, OnClick: func() { v.startBenchmarkForManagedService(st) }}, {Label: tr("common.usage_examples"), Icon: remixicon.Code, Disabled: !hasLoc, OnClick: func() { callIf(hasLoc, func() { v.openServiceUsageDrawer(locURL, served, engineTitle) }) }}}
	pushIf(&overflow, tgtKey != "" && len(gw.Routes) > 1 && gatewayHasRoute(gw, tgtKey) && !isCurrentGatewayTarget(gw, tgtKey), moreMenuItem{Label: tr("services.gateway.action.set_current"), Icon: remixicon.Star, OnClick: func() { v.setCurrentGatewayTarget(tgtKey) }})
	overflow = append(overflow, moreMenuItem{Label: tr("services.card.action.log"), Icon: remixicon.FileText, Disabled: !canLogs, OnClick: func() { callIf(canLogs, func() { v.openServiceLog(st) }) }})
	best, _ := v.bestSpeedForService(st)
	pushIf(&overflow, best != nil && best.ReportRef != "", moreMenuItem{Label: tr("common.action.view_report"), Icon: remixicon.FileSearch, DividerBefore: true, OnClick: func() { v.openReport(best.ReportRef) }})
	hWrap(t.Space.Rel.Tight, func() {
		v.renderServiceEndpointCopyChip(st, innerR)
		ui.Box().Style(dlGrow)
		tooltipRow(t.Space.Rel.Atomic, func() {
			tactileLabeledButton(labeledActionSecondary, remixicon.MessageSquare, tr("chat.nav.label")).Label(act.aria(tr("services.card.action.chat"))).Disabled(!canChat).OnClick(v.act(func() { v.openChatForService(st) }))
			ndTipCardBtn(false, remixicon.ExternalLink, cmp.Or(webReason, tr("common.action.open_web_ui")), act.aria(tr("common.action.open_web_ui")), !canWeb, v.act(func() { callIf(canWeb, func() { v.openEngineWebUI(uiURL) }) }))
			pT, pA, pD, pC := tr("common.params"), act.aria(tr("services.card.action.params")), rt.IsRemote && !rt.Online, v.act(func() { v.openServiceParamsDrawerForService(st) })
			dlKeyed(rt.IsRemote || st.Origin == core.EngineOriginStandalone || v.serveSupported, "svc-act-params-"+svcKey, collapseTransition(), func() { cardGhostIconButton(remixicon.SlidersHorizontal, pT).Label(pA).Disabled(pD).OnClick(pC) })
			q, stopLbl := v.activeQueueActivity(), tr("common.stop")
			stopDis, stopOpt := !v.serviceStopEnabled(st, q.active()), destructiveOption{kind: pick(st.ServiceID != "", destructiveStopService, destructiveStopEngine), id: cmp.Or(st.ServiceID, "header")}
			stopTip, onStop := cmp.Or(pick(stopDis && q.active(), tr("engine.tooltip.stop_busy_run"), ""), stopLbl), v.act(func() { v.pendingDestructive = v.destructiveRequestFor(stopOpt) })
			keyedWrap("svc-act-stop-"+svcKey, siblingPositionTransition(), func() { ndTipCardBtn(true, remixicon.Square, stopTip, act.aria(stopLbl), stopDis, onStop) })
			moreMenuButton(moreMenuOptions{ID: "svc-" + svcKey, Tooltip: act.aria(tr("common.more")), Items: overflow})
		})
	}).Style(dlMin0)
	collapseReveal("remote-tunnel-bar-"+st.ServiceID, rt.IsRemote && st.Port > 0, t.Space.Rel.Atomic, func() { v.remoteTunnelBar(rt.NodeID, st.ServiceID, st.Port) })
}
