package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/bundles"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func callIf(cond bool, fn func()) {
	if cond && fn != nil {
		fn()
	}
}
func (s *viewState) onActiveNode(id string, fn func()) { callIf(s.activeNodeID() == id, fn) }
func (s *viewState) applyNodeSnapUI(includeReports bool, after func()) {
	snap := s.captureNodeStateSnapshot(includeReports)
	s.updateView(func() { s.applyNodeStateSnapshot(snap); callIf(true, after) })
}
func (s *viewState) runNodeSimple(action, toast string, fn func() *core.ApiError) {
	s.performRemoteAction(action, func() (string, *core.ApiError) {
		if err := fn(); err != nil {
			return "", err
		}
		s.syncNodeStateFromBG(false)
		return toast, nil
	})
}
func (s *viewState) runRemoteSnap(action, nodeID string, includeReports bool, call func() (string, *core.ApiError, func())) {
	s.workAsForNode(action, nodeID, func() (string, *core.ApiError) {
		toast, err, onUI := call()
		if err != nil {
			return "", err
		}
		s.applyNodeSnapUI(includeReports, onUI)
		return toast, nil
	})
}
func (s *viewState) activeNodeID() string {
	return pick(s.remoteView(), s.nodes.activeID, core.LocalNodeID)
}
func (s *viewState) activeNodeOnline() bool { return !s.remoteView() || s.activeNode().Online }
func (s *viewState) activeDevice() core.DeviceResponse {
	return pick(s.remoteView(), s.activeNode().DeviceSnapshot, s.device)
}
func (s *viewState) activeCanLaunchService() bool {
	return !s.busy && pick(s.remoteView(), s.activeNodeOnline(), s.serveSupported)
}
func (s *viewState) activeQueueActivity() queueActivity {
	q, _ := s.runtimeQueueState(s.activeRuntimeSlice())
	return q
}
func (s *viewState) activeRegistry() core.Registry {
	return pick(s.remoteView(), core.ProjectNodeRegistry(s.activeNode()), s.registry)
}
func (s *viewState) activeStarterRecommendation() core.StarterRecommendation {
	if rec, ok := core.ParseStarterRecommendation(s.activeDevice().Snapshot); ok {
		return rec
	}
	if s.remoteView() {
		return core.StarterRecommendation{}
	}
	if s.service != nil {
		return s.service.RecommendedStarter()
	}
	return core.StaticFallbackStarterRecommendation()
}
func (s *viewState) resetTargetTransientSelections() {
	s.clearModelsReturn()
	s.modelCatalog.engineFilter, s.modelCatalog.engineName, s.modelCatalog.drawerOpen = "all", "", false
	s.modelLibrary.catalogPage, s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = 0, "all", "", 0
	s.nodes.catalog, s.nodes.catalogNodeID, s.nodes.remoteCustomURL, s.nodes.remoteModelDetails, s.nodes.remoteEngineDetails, s.nodes.remoteEngineUpgradePath = nil, "", "", "", "", ""
	s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineSelection, s.nodes.cleanNodeConfirm, s.nodes.logOpen, s.nodes.compareOpen = false, downloadsUIState{}, false, false, false
	s.nodes.logReqSeq++
	s.cleanArtifactsConfirm, s.serviceParams.open, s.serviceUsage.open, s.standalone.drawerOpen, s.overviewHwExpanded = false, false, false, false, false
	s.failure, s.failurePage, s.benchFlowOpen, s.detailID = nil, "", false, ""
	s.standalone.resetNodeScopedState()
	s.standalone.syncPreparingView(s.activeNodeID())
	s.extCheckDialog, s.pendingDeletePreset, s.pendingDestructive, s.pendingModelDownload, s.pendingProcessClose, s.resumeSource = extConnCheckDialogState{}, nil, destructiveRequest{}, nil, pendingProcessCloseState{}, nil
	s.pendingTaskSelection, s.skipAutoModelAdopt, s.probingReuse = nil, false, false
	s.probeReuseSeq++
	callIf(s.sweep != nil, func() { s.sweep.confirmServices = nil })
	callIf(s.speed != nil && s.speed.current != nil && !s.speed.current.active(), func() { s.speed.current = nil })
	s.closeOpenedReport()
}
func (s *viewState) cancelRemoteBenchmarkJob(actionKey, nodeID, jobID, toastKey string, afterSync func()) {
	fn := s.nodes.cancelBenchmarkFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.CancelNodeBenchmark })
	callIf(nodeID != "" && jobID != "" && fn != nil, func() {
		s.runRemoteSnap(actionKey, "", false, func() (string, *core.ApiError, func()) {
			_, err := fn(s.nodeContext(), nodeID, jobID)
			return l10n.TR(toastKey), err, afterSync
		})
	})
}
func (s *viewState) cancelRemoteSpeed(nodeID, id string) {
	s.cancelRemoteBenchmarkJob("cancel-remote-speed", nodeID, id, "speed.toast.cancel_requested", nil)
}
func (s *viewState) cancelRemoteTaskByID(jobID string) {
	s.cancelRemoteBenchmarkJob("cancel-remote-job", s.activeNodeID(), jobID, "dashboard.toast.cancel_requested", s.refreshRemoteViewedDetail)
}
func (s *viewState) openRemoteSpeed(nodeID string, task core.RunTask) {
	r := speedFromTask(task)
	r.nodeID = nodeID
	s.openRemoteSpeedTask(r)
}
func (s *viewState) openRemoteSpeedTask(selected *speedTask) {
	if selected == nil || selected.nodeID == "" {
		return
	}
	w, fn := s.ensureSpeedWorkspace(), s.nodes.readContextSpeedFn
	s.closeOpenedReport()
	s.selected, s.reportsTab = "reports", reportsTabSpeed
	callIf(fn == nil && s.service != nil, func() { fn = s.service.ReadNodeContextSpeed })
	if fn == nil {
		cp := *selected
		cp.samples, cp.summary, cp.result = nil, nil, nil
		w.opened = &cp
		return
	}
	s.loadSpeedTaskAsync(selected, func() (inferyard.ContextSpeedResult, *core.ApiError) {
		return fn(s.nodeContext(), selected.nodeID, selected.id)
	})
}
func (s *viewState) selectRemoteTask(id string) {
	s.syncViewedDetailTask(id)
	s.selected, s.benchFlowOpen, s.detailID = "benchmarks", false, id
	s.refreshRemoteViewedDetail()
}
func (s *viewState) refreshRemoteViewedDetail() {
	if !s.remoteView() || s.detailID == "" {
		return
	}
	fn := s.nodes.nodeRunDetailFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.NodeRunDetail })
	if fn != nil {
		if d, err := fn(s.activeNodeID(), s.detailID); err == nil {
			s.detail, s.detailError = &d, nil
			return
		}
	}
	if j, ok := findOne(s.activeNode().Jobs, func(j core.RemoteNodeJob) bool { return j.Task.TaskId == s.detailID }); ok {
		s.detail, s.detailError = &core.RunTaskDetail{Task: j.Task, Progress: j.Progress, Resources: j.Resources}, nil
	}
}
func (s *viewState) activeBenchmarkTasks() []core.RunTask {
	if !s.remoteView() {
		return s.tasks
	}
	jobs := s.activeNode().Jobs
	return pick(len(jobs) > 0, mapTo(jobs, func(j core.RemoteNodeJob) core.RunTask { return j.Task }), ([]core.RunTask)(nil))
}
func (s *viewState) activeTaskProgress(task core.RunTask) *core.RunProgress {
	if !s.remoteView() {
		return pick(s.running() != nil && s.running().TaskId == task.TaskId, s.runProgress, (*core.RunProgress)(nil))
	}
	j, _ := findOne(s.activeNode().Jobs, func(j core.RemoteNodeJob) bool { return j.Task.TaskId == task.TaskId })
	return j.Progress
}
func (s *viewState) ensureSpeedWorkspace() *speedWorkspace {
	callIf(s.speed == nil, func() { s.speed = &speedWorkspace{context: inferyard.ContextSpeed64K} })
	s.speed.context = cmp.Or(s.speed.context, inferyard.ContextSpeed64K)
	return s.speed
}
func remoteWorkspaceBundles() []inferyard.BundleProgress {
	names, err := bundles.WorkspaceBundles()
	setIf(&names, err != nil || len(names) == 0, []string{inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps})
	return mapTo(names, func(name string) inferyard.BundleProgress {
		bp := inferyard.BundleProgress{Bundle: name}
		if entry := bundles.CatalogEntry(name); entry != nil {
			if raw, mErr := json.Marshal(entry["description"]); mErr == nil && string(raw) != "null" {
				bp.Description = raw
			}
		}
		return bp
	})
}
func (s *viewState) remoteSelectedBundleIDs() []string {
	available := remoteWorkspaceBundles()
	callIf(s.selectedBundles == nil, func() { s.selectedBundles = defaultSelectedBundles(available) })
	return mapTo(keepWhere(available, func(b inferyard.BundleProgress) bool { return s.selectedBundles[b.Bundle] }), func(b inferyard.BundleProgress) string { return b.Bundle })
}
func (s *viewState) openRemoteNewBenchmark() {
	w, reg := s.ensureSpeedWorkspace(), s.activeRegistry()
	w.current, w.opened, w.selected, w.sweep, w.typeTab, w.typeTabSeen = nil, nil, false, false, 0, 0
	s.remoteSelectedBundleIDs()
	if m, ok := s.findModelAsset(s.model); !ok || !m.Available {
		first, _ := findOne(reg.Models, func(c core.ModelAsset) bool { return c.Available })
		s.model = first.Name
	}
	if _, ok := s.findEngineAsset(s.engine); !ok {
		s.engine = ""
	}
	s.engine = cmp.Or(s.resolveCompatibleEngineForModel(s.model), s.engine, orDefault(reg.Engines, nil).Name)
	s.task.failure, s.detailID, s.benchFlowOpen, s.benchmarksTab = nil, "", true, benchmarksTabTasks
}
func remoteBenchmarkModelOptions(reg core.Registry) []design.NativeSelectOption[string] {
	return mapTo(keepWhere(reg.Models, func(m core.ModelAsset) bool { return m.Available }), func(m core.ModelAsset) design.NativeSelectOption[string] {
		return design.NativeSelectOption[string]{Value: m.Name, Label: modelLabel(m)}
	})
}
func formatGiB(bytes int64) string {
	n := int64(float64(bytes) / (1 << 30) * 10)
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%d", n/10, max(n%10, -(n%10))), "0"), ".")
}
func (s *viewState) remoteBenchmarkFlowView() {
	node, w := s.activeNode(), s.ensureSpeedWorkspace()
	nodeID := node.Record.NodeID
	s.remoteSelectedBundleIDs()
	collapseReveal("remote-bench-offline-"+nodeID, !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
	if w.current != nil && w.current.nodeID == nodeID {
		if j, ok := findOne(node.Jobs, func(j core.RemoteNodeJob) bool { return j.Task.TaskId == w.current.id && j.Task.ContextSpeed != nil }); ok {
			u := speedFromTask(j.Task)
			u.nodeID = nodeID
			preserveSpeedResult(w.current, u)
			w.current = u
		}
		s.speedTaskView()
		return
	}
	reg := s.activeRegistry()
	modelOpts := remoteBenchmarkModelOptions(reg)
	if len(modelOpts) == 0 || len(reg.Engines) == 0 {
		s.renderRemoteBenchmarkMissingAssetsCard(reg)
		return
	}
	setIf(&s.model, !hasSelectOption(modelOpts, s.model), modelOpts[0].Value)
	selectedModel, hasModel := s.findModelAsset(s.model)
	firstSpeedEng := ""
	engineOpts := mapTo(keepWhere(reg.Engines, func(eng core.EngineAsset) bool {
		return !hasModel || s.compatibleBenchmarkEngineForView(selectedModel, eng)
	}), func(eng core.EngineAsset) design.NativeSelectOption[string] {
		unsup := w.selected && eng.Kind == "local_installation"
		setIf(&firstSpeedEng, !unsup, cmp.Or(firstSpeedEng, eng.Name))
		return design.NativeSelectOption[string]{Value: eng.Name, Label: computeBackendChoiceLabel(eng.Name, s.engineComputeBackend(eng)) + pick(unsup, " · "+tr("common.unavailable"), ""), Disabled: unsup}
	})
	setIf(&s.engine, len(engineOpts) == 0, "")
	setIf(&s.engine, len(engineOpts) > 0 && !hasSelectOption(engineOpts, s.engine), pick(w.selected && firstSpeedEng != "", firstSpeedEng, orDefault(engineOpts, nil).Value))
	var steps []design.WorkflowStepItem
	var stepCount string
	var stepKind design.StateKind
	if !w.sweep && w.selected {
		steps, stepCount, stepKind = speedWorkflowSteps(0, false, nil)
	} else if !w.sweep {
		steps, _, _, stepCount, stepKind = s.benchmarkWorkflowSteps()
	}
	renderSelectors := func() {
		meta := nonEmptyStrings(pick(hasModel && selectedModel.Architecture != "", l10n.TRf("dashboard.model_meta.arch", "arch", selectedModel.Architecture), ""), pick(hasModel && selectedModel.SizeBytes != nil, l10n.TRf("dashboard.model_meta.size_gib", "gib", formatGiB(derefOr(selectedModel.SizeBytes))), ""))
		s.modelSelectField("remote-benchmark-model-select", tr("common.model"), strings.Join(meta, " · "), &s.model, modelOpts)
		ui.Column().Key("remote-benchmark-engine-slot").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(60), sizeHeightTransition()).Children(func() {
			if len(engineOpts) == 0 {
				noticeBanner(noticeBannerOptions{Kind: design.StateWarning, Size: bannerCompact, Message: tr("models.serve.drawer.no_engine")})
			} else {
				s.engineSelectField("remote-benchmark-engine-select", tr("common.engine"), "", &s.engine, engineOpts)
			}
		})
	}
	pipelineCard(design.PipelineCardOptions{
		Key: "remote-benchmark-wizard-" + nodeID, ModeSwitch: func() { s.speedTypeSwitch() }, Steps: steps, Current: 2, Failed: s.task.failure != nil, StepCount: stepCount, StepKind: stepKind, RowLabel: tr(pick(w.sweep, "sweep.tab", pick(w.selected, "speed.task.progress_card", "dashboard.progress.row_label"))),
		Body: func(_ bool) {
			callIf(s.task.failure != nil && !w.sweep, func() { errorView(s.task.failure) })
			if s.sweepModeSwitchWithParams(func() { renderSelectors(); s.sweepSelection() }) {
				return
			}
			renderSelectors()
			if w.selected {
				s.renderSpeedConfigPanel(speedConfigPanelSpec{noticeKey: "remote-speed-block-reason", maxCtx: pick(hasModel, selectedModel.ContextLength, (*int64)(nil)), reason: s.remoteSpeedBlockReason(node, selectedModel, hasModel), busy: s.actionBusy("start-remote-speed"), onStart: s.act(func() { s.startRemoteBenchmark(true) })})
				return
			}
			available, selectedBundles := remoteWorkspaceBundles(), s.remoteSelectedBundleIDs()
			s.renderBundlePicker("remote-bundle-", "remote-bundle-required-slot", available, false, len(selectedBundles))
			s.benchmarkReasoningView()
			s.renderBenchmarkProcessInterference("remote-candidate-process-interference", true)
			cardDivider()
			canStart := node.Online && !s.busy && !remoteNodeHasActiveJob(node) && hasModel && s.engine != "" && len(selectedBundles) > 0
			dialogActionsRow(func() {
				primaryActionButton(tr("dashboard.candidate.start"), s.actionBusy("start-remote-candidate")).Disabled(!canStart).OnClick(s.act(func() { s.startRemoteBenchmark(false) }))
			})
		},
	})
}
func (s *viewState) remoteSpeedBlockReason(node core.NodeSnapshot, model core.ModelAsset, hasModel bool) string {
	eng, hasEng := s.findEngineAsset(s.engine)
	for _, c := range []struct {
		bad bool
		key string
	}{{!node.Online, "nodes.remote.offline"}, {s.busy, "speed.block.busy"}, {remoteNodeHasActiveJob(node), "speed.block.running"}, {s.engine == "" || !hasEng, "speed.block.no_engine"}, {eng.Kind == "local_installation", "speed.block.local_engine"}, {!hasModel || !model.Available, "speed.error.model_missing"}, {derefOr(model.ContextLength) > 0 && int64(s.speed.context) > derefOr(model.ContextLength), "core.context_speed.err.context_unsupported"}} {
		if c.bad {
			return l10n.TR(c.key)
		}
	}
	return ""
}
func (s *viewState) startRemoteBenchmark(isSpeed bool) {
	node := s.activeNode()
	id := node.Record.NodeID
	if !node.Online || s.busy || id == "" || s.model == "" || s.engine == "" {
		return
	}
	if isSpeed {
		w, fn := s.ensureSpeedWorkspace(), s.nodes.startContextSpeedFn
		callIf(fn == nil && s.service != nil, func() { fn = s.service.StartNodeContextSpeed })
		callIf(fn != nil, func() {
			ctx, req := s.nodeContext(), core.StartContextSpeedRequest{Model: s.model, Engine: s.engine, Context: w.context}
			s.runRemoteSnap("start-remote-speed", id, false, func() (string, *core.ApiError, func()) {
				task, err := fn(ctx, id, req)
				return "", err, func() {
					s.onActiveNode(id, func() {
						cur := speedFromTask(task)
						cur.nodeID = id
						w.current, w.opened, s.benchFlowOpen = cur, nil, true
					})
				}
			})
		})
		return
	}
	bundles, fn := s.remoteSelectedBundleIDs(), s.nodes.startCandidateBenchmarkFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.StartNodeCandidateBenchmark })
	if len(bundles) == 0 || fn == nil {
		return
	}
	reuseID := ""
	if existing, ok := s.findRunningServiceByModelEngine(s.model, s.engine); ok && existing.State == "running" {
		eng, hasEng := s.findEngineAsset(s.engine)
		rtCfg := inferyard.SupportsRuntimeConfig(cmp.Or(existing.Family, eng.Family, pick(hasEng && eng.Kind != "local_installation", "llama-cpp", "")))
		ctx := pick(rtCfg && existing.ContextSize <= 0, polystrataMinReusableContextSize, existing.ContextSize)
		m, hasM := s.findModelAsset(s.model)
		setIf(&reuseID, ctx <= 0 || ctx >= s.benchmarkDefaultContextForBundles(bundles, m, hasM, pick(rtCfg, polystrataMinReusableContextSize, defaultBenchmarkContextSize)), existing.ServiceID)
	}
	ctx, req := s.nodeContext(), core.RemoteCandidateBenchmarkRequest{ModelName: s.model, EngineName: s.engine, Bundles: bundles, ReasoningMode: s.effectiveReasoningMode(), ReuseServiceID: reuseID, InitialExclusivity: s.pendingExclusivity}
	s.clearPendingExclusivity()
	s.runRemoteSnap("start-remote-candidate", id, false, func() (string, *core.ApiError, func()) {
		task, err := fn(ctx, id, req)
		if err != nil {
			s.updateView(func() { s.onActiveNode(id, func() { s.task.failure = err }) })
			return "", err, nil
		}
		return l10n.TR("dashboard.toast.run_started"), nil, func() {
			s.onActiveNode(id, func() {
				s.task.failure, s.benchFlowOpen = nil, false
				callIf(task.TaskId != "", func() { s.selectRemoteTask(task.TaskId) })
			})
		}
	})
}
func appendCapped[T any](items []T, limit int, fn func(T) bool) {
	for i, n := 0, 0; i < len(items) && n < limit; i++ {
		callIf(fn(items[i]), func() { n++ })
	}
}
func (s *viewState) renderBenchmarkRecentSection(isRemote bool, tasks []core.RunTask, lookup sweepRunLookup) {
	t := design.TokensOf()
	var historyRuns []core.RunSummary
	callIf(!isRemote, func() { historyRuns = s.historyRuns() })
	vStack(t.Space.Rel.Group, func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.MinHeight(t.Control.MD), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			heading(tr("benchmarks.group.recent"), 3).Style(style.Grow(1))
			callIf(!isRemote && len(historyRuns) > 0, func() {
				outlineIconButton(remixicon.History, tr("benchmarks.recent.view_all_history")).OnClick(s.act(func() { s.historyFromFlow, s.benchmarksTab = false, benchmarksTabHistory }))
			})
		})
		staggerColumn("benchmarks-recent-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			nodeID, seen, repByTask, found := s.activeNodeID(), map[string]bool{}, map[string]string{}, false
			callIf(isRemote, func() {
				for _, j := range s.activeNode().Jobs {
					callIf(j.Task.TaskId != "" && j.RemoteReportID != "", func() { repByTask[j.Task.TaskId] = j.RemoteReportID })
				}
			})
			mark := func(ks ...string) bool {
				for _, k := range ks {
					callIf(k != "", func() { seen[k] = true })
				}
				return true
			}
			emit := func(key string, fn func()) bool { found = true; items.Item(key, fn); return true }
			appendCapped(tasks, 5, func(task core.RunTask) bool {
				return terminal(task.State) && lookup.sweepIDForTask(task) == "" && mark(cleanMatchPath(emptyText(task.RunPath)), task.TaskId, emptyText(task.RunId), repByTask[task.TaskId], pick(repByTask[task.TaskId] != "", core.RemoteReportReference(nodeID, repByTask[task.TaskId]), "")) && emit("recent-task-"+task.TaskId, func() { s.renderBenchmarkTaskRowWithLookup(task, lookup) })
			})
			appendCapped(s.sweeps, 5, func(rec core.SweepRecord) bool {
				return (rec.State == core.SweepStateCompleted || rec.State == core.SweepStateCancelled) && s.sweepOnActiveNode(rec) && emit("recent-sweep-"+rec.ID, func() { s.renderSweepListRow(rec) })
			})
			callIf(!isRemote && s.speed != nil, func() {
				appendCapped(s.speed.history, 5, func(r *speedTask) bool {
					return r != nil && r.nodeID == "" && !r.active() && !seen[r.id] && mark(r.id) && emit("recent-speed-"+r.id, func() { s.renderBenchmarkTaskRowWithLookup(r.toRunTask(), lookup) })
				})
			})
			if isRemote {
				appendCapped(s.reportSummaries(), 5, func(u core.UnifiedReportSummary) bool {
					return u.NodeID == nodeID && !seen[u.ReportRef] && (u.RemoteReportID == "" || !seen[u.RemoteReportID]) && !reportAlreadyListed(u.ReportSummary, seen) && lookup.sweepIDForUnifiedReport(u) == "" && emit("recent-urep-"+u.ReportRef, func() {
						compactListRowCard("bench-recent-urep-"+u.ReportRef, func(iconR float32) listRowOptions {
							return listRowOptions{Leading: func() {
								centerBox(32, 32, func() { decorIcon(remixicon.FileText, 16, t.Color.FgSecondary) }).Style(style.Radius(iconR), style.AlignSelf(style.Center), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
							}, Title: reportHeadingFor(u.ReportSummary), Subtitle: reportSubheadingFor(u.ReportSummary), Trailing: func() { smBadge(tr("common.report"), design.StateSuccess, badgeSoft) }, OnClick: s.act(func() { s.openReport(u.ReportRef) })}
						}, nil)
					})
				})
			} else {
				appendCapped(s.reports, 5, func(rep core.ReportSummary) bool {
					return !reportAlreadyListed(rep, seen) && lookup.sweepIDForReport(rep) == "" && mark(append(slices.Clone(rep.RunIds), mapTo(rep.RunPaths, func(rp *string) string { return cleanMatchPath(emptyText(rp)) })...)...) && emit("recent-rep-"+cmp.Or(rep.ReportId, rep.Path), func() { s.renderRecentReportRowWithLookup(rep, lookup) })
				})
				appendCapped(historyRuns, 5, func(r core.RunSummary) bool {
					p := cleanMatchPath(r.Path)
					return (p == "" || !seen[p]) && (r.RunId == "" || !seen[r.RunId]) && lookup.sweepIDForRun(r) == "" && mark(p, r.RunId) && emit("recent-hist-"+cmp.Or(r.RunId, p), func() { s.renderRecentHistoryRunRowWithLookup(r, lookup) })
				})
			}
			callIf(!found, func() { items.Item("recent-empty", func() { secondaryCaption(tr("benchmarks.group.recent_empty")) }) })
		})
	})
}
func (s *viewState) localExitedNotices() []core.ServiceExitNotice {
	return pick(len(s.exitedNotices) > 0, s.exitedNotices, pick(s.exitedNotice != nil, []core.ServiceExitNotice{derefOr(s.exitedNotice)}, ([]core.ServiceExitNotice)(nil)))
}
func (s *viewState) activeRuntimeSlice() core.NodeRuntimeSlice {
	id := s.requestedNodeID()
	if s.nodeReadAPI() != nil {
		if snap, ok := s.runtimeRead.guard.CurrentFor(id); ok {
			return snap
		}
		return core.NodeRuntimeSlice{NodeID: id, DisplayName: id, IsRemote: id != core.LocalNodeID, Online: id == core.LocalNodeID}
	}
	if active := s.activeNode(); active.Record.NodeID != core.LocalNodeID {
		return core.ProjectRemoteRuntimeSlice(active)
	}
	return core.ProjectLocalRuntimeSlice(s.activeNode().Record.DisplayName, s.managedServices, s.engineState, s.localExitedNotices(), s.tasks)
}
func (s *viewState) runtimeNodeSnapshot(rt core.NodeRuntimeSlice) core.NodeSnapshot {
	if node, ok := s.findNode(rt.NodeID); ok {
		node.Online, node.Record.DisplayName = rt.Online, cmp.Or(node.Record.DisplayName, rt.DisplayName)
		return node
	}
	return core.NodeSnapshot{Record: core.NodeRecord{NodeID: rt.NodeID, DisplayName: cmp.Or(rt.DisplayName, rt.NodeID)}, Online: rt.Online}
}
func (s *viewState) activeLauncherStatus() (bool, string) {
	return pick(s.remoteView(), s.activeNodeOnline(), s.serveSupported), pick(!s.remoteView() && !s.serveSupported && !s.serveProbing, "models.serve.blocked.cli_outdated", "")
}
func (s *viewState) activeRecentServices() []core.ServicePreset {
	if !s.remoteView() {
		return s.recentServices
	}
	id := s.activeNodeID()
	if cached, ok := s.nodes.recentServices[id]; ok {
		return cached
	}
	callIf(s.service != nil, func() { setMap(&s.nodes.recentServices, id, s.service.RecentNodeServices(id)) })
	return s.nodes.recentServices[id]
}
func (s *viewState) refreshActiveRecentServicesCache() {
	callIf(s.service != nil, func() {
		if !s.remoteView() {
			s.recentServices = s.service.RecentServices()
		} else {
			setMap(&s.nodes.recentServices, s.activeNodeID(), s.service.RecentNodeServices(s.activeNodeID()))
		}
	})
}
func (s *viewState) removeActiveRecentPresetsLocal(keys []core.ServicePresetKey) int {
	id := s.activeNodeID()
	isLocal := id == "" || id == core.LocalNodeID
	list := pick(isLocal, s.recentServices, s.nodes.recentServices[id])
	if len(list) == 0 || len(keys) == 0 {
		return 0
	}
	targets := make(map[core.ServicePresetKey]bool, len(keys))
	for _, k := range keys {
		targets[core.ServicePresetKey{Model: trim(k.Model), Engine: trim(k.Engine), PresetName: trim(k.PresetName)}] = true
	}
	kept := slices.DeleteFunc(slices.Clone(list), func(item core.ServicePreset) bool { return targets[recentPresetKey(item)] })
	if isLocal {
		s.recentServices = kept
	} else if s.nodes.recentServices != nil {
		s.nodes.recentServices[id] = kept
	}
	return len(list) - len(kept)
}
func upsertServicePresetSlice(existing []core.ServicePreset, preset core.ServicePreset) []core.ServicePreset {
	preset.PresetName = trim(preset.PresetName)
	return append([]core.ServicePreset{preset}, slices.DeleteFunc(slices.Clone(existing), func(item core.ServicePreset) bool {
		return item.Model == preset.Model && item.Engine == preset.Engine && trim(item.PresetName) == preset.PresetName
	})...)
}
func (s *viewState) upsertActiveRecentServiceLocal(preset core.ServicePreset) {
	if !s.remoteView() {
		s.upsertRecentServiceLocal(preset)
		return
	}
	preset.NodeID = s.activeNodeID()
	setMap(&s.nodes.recentServices, preset.NodeID, upsertServicePresetSlice(s.nodes.recentServices[preset.NodeID], preset))
}
func (s *viewState) openServiceParamsDrawerForModel(model core.ModelAsset) {
	callIf(!s.remoteView(), s.verifyTaskEngines)
	s.refreshDrawerMemorySnapshot()
	name := cmp.Or(model.Name, remotePathBase(model.Path))
	eng := s.defaultServiceEngineForModel(name)
	s.serviceParams = serviceParamsDrawerState{open: true, mode: serviceParamsModeNew, engine: eng, model: name}
	s.applyPresetForSelection(name, eng)
}
func (s *viewState) launchRemoteStandaloneRequestOnPage(originPage, nodeID string, req core.StandaloneStartRequest) {
	if nodeID == "" {
		return
	}
	s.standalone.drawerOpen, s.serviceParams.open = false, false
	s.standalone.setPreparingForNode(nodeID, req.Model, true, s.activeNodeID())
	s.onActiveNode(nodeID, func() {
		s.standalone.lastModel = req.Model
		setMap(&s.standalone.lastParams, req.Model, standaloneAttempt{engine: req.Engine, context: req.ContextSize})
		s.standalone.setLastErrorForTarget(req.Model, nodeID, req.Engine, nil)
	})
	fn := s.nodes.startTargetServiceFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.StartTargetService })
	if fn == nil {
		s.standalone.setPreparingForNode(nodeID, req.Model, false, s.activeNodeID())
		return
	}
	go func() {
		state, apiErr := fn(s.nodeContext(), nodeID, req)
		s.applyNodeSnapUI(false, func() {
			s.standalone.setPreparingForNode(nodeID, req.Model, false, s.activeNodeID())
			s.onActiveNode(nodeID, func() {
				if apiErr != nil {
					s.standalone.setLastErrorForTarget(req.Model, nodeID, req.Engine, apiErr)
					s.standalone.bannerRepairTarget, s.failure, s.failurePage = standaloneRepairTarget{nodeID: nodeID, model: req.Model, engine: req.Engine}, apiErr, originPage
					return
				}
				s.standalone.setLastError(req.Model, nil)
				s.standalone.bannerRepairTarget = standaloneRepairTarget{}
				s.markServiceExpanded(serviceKey(state))
				s.enqueueStatusToast(l10n.TR("models.serve.toast.started"))
			})
		})
	}()
}
func (s *viewState) stopRemoteManagedServiceByID(serviceID string) {
	id, fn := s.activeNodeID(), s.nodes.stopTargetServiceFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.StopTargetService })
	callIf(id != "" && trim(serviceID) != "" && fn != nil, func() {
		s.runNodeSimple("stop-remote-service", l10n.TR("models.serve.toast.stopping"), func() *core.ApiError { _, err := fn(s.nodeContext(), id, serviceID); return err })
	})
}
func (s *viewState) stopRemoteServiceOnPageThen(originPage, nodeID, serviceID string, after func()) {
	fn := s.nodes.stopTargetServiceFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.StopTargetService })
	if fn == nil {
		callIf(true, after)
		return
	}
	go func() {
		stopCtx, cancel := context.WithTimeout(s.nodeContext(), 15*time.Second)
		defer cancel()
		_, apiErr := fn(stopCtx, nodeID, serviceID)
		s.applyNodeSnapUI(false, func() {
			if apiErr != nil {
				callIf(nodeID != "", func() { s.standalone.clearPreparingForNode(nodeID, s.activeNodeID()) })
				s.onActiveNode(nodeID, func() { s.failure, s.failurePage = apiErr, originPage })
			} else {
				callIf(true, after)
			}
		})
	}()
}
func (s *viewState) dismissRemoteExitNotice(nodeID, noticeID string) {
	if s.service != nil {
		go func() { _ = s.service.DismissTargetExitedServiceNotice(nodeID, noticeID); s.syncNodeStateFromBG(false) }()
		return
	}
	s.updateNodeSnap(nodeID, func(sn *core.NodeSnapshot) {
		sn.ExitNotices = slices.DeleteFunc(sn.ExitNotices, func(n core.ServiceExitNotice) bool { return noticeID == "" || n.ID == noticeID })
	})
}

type serviceCardActionContext struct {
	modelName string
	multi     bool
}

func (a serviceCardActionContext) aria(base string) string {
	return pick(a.multi, base+" · "+a.modelName, base)
}
func (s *viewState) renderServiceCardActionsAndTunnel(state core.EngineState, modelName, engineTitle string, innerR float32, multi bool) {
	t, rt, act := design.TokensOf(), s.activeRuntimeSlice(), serviceCardActionContext{modelName: modelName, multi: multi}
	gw, targetKey := s.gatewayStatusSnapshot(), s.serviceGatewayTargetKey(rt, state)
	var uiURL, webReason, localURL string
	var canWeb, hasLocal bool
	if !rt.IsRemote {
		uiURL, canWeb, webReason = serviceWebUIInfo(state)
		localURL, hasLocal = serviceLocalURL(state)
	} else if tunnel := s.tunnelForService(rt.NodeID, state.ServiceID); tunnel != nil {
		callIf(state.State == "running", func() {
			uiURL, canWeb, webReason = webUIInfoForURL(state, strings.TrimSuffix(tunnel.LocalURL, "/v1"), true)
		})
		localURL, hasLocal = tunnel.LocalURL, true
	} else {
		webReason = tr("nodes.remote.usage_requires_tunnel")
	}
	svcKey, served := serviceKey(state), cmp.Or(trim(state.ServedModel), modelName)
	canChat, canLogs := state.State == "running" && (!rt.IsRemote || rt.Online) && !s.busy && !s.chatTargetSwitchBlocked(s.chatServiceTargetID(state)), (!rt.IsRemote && state.LogPath != "") || (rt.IsRemote && rt.Online && state.ServiceID != "")
	overflow := []moreMenuItem{{Label: tr("workspace.benchmark"), Icon: remixicon.Gauge, Disabled: (rt.IsRemote && !rt.Online) || s.probingReuse || s.busy, OnClick: func() { s.startBenchmarkForManagedService(state) }}, {Label: tr("common.usage_examples"), Icon: remixicon.Code, Disabled: !hasLocal, OnClick: func() { callIf(hasLocal, func() { s.openServiceUsageDrawer(localURL, served, engineTitle) }) }}}
	pushIf(&overflow, targetKey != "" && len(gw.Routes) > 1 && gatewayHasRoute(gw, targetKey) && !isCurrentGatewayTarget(gw, targetKey), moreMenuItem{Label: tr("services.magpie.action.set_current"), Icon: remixicon.Star, OnClick: func() { s.setCurrentGatewayTarget(targetKey) }})
	overflow = append(overflow, moreMenuItem{Label: tr("services.card.action.log"), Icon: remixicon.FileText, Disabled: !canLogs, OnClick: func() { callIf(canLogs, func() { s.openServiceLog(state) }) }})
	if best, _ := s.bestSpeedForService(state); best != nil && best.ReportRef != "" {
		ref := best.ReportRef
		overflow = append(overflow, moreMenuItem{Label: tr("common.action.view_report"), Icon: remixicon.FileSearch, DividerBefore: true, OnClick: func() { s.openReport(ref) }})
	}
	hWrap(t.Space.Rel.Tight, func() {
		s.renderServiceEndpointCopyChip(state, innerR)
		ui.Box().Style(style.Grow(1))
		tooltipRow(t.Space.Rel.Atomic, func() {
			tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, tr("chat.nav.label")).Label(act.aria(tr("services.card.action.chat"))).Disabled(!canChat).OnClick(s.act(func() { s.openChatForService(state) }))
			iconButtonWithTooltip(cmp.Or(webReason, tr("common.action.open_web_ui")), func() ui.Element {
				return cardGhostIconButton(remixicon.ExternalLink, "").Label(act.aria(tr("common.action.open_web_ui"))).Disabled(!canWeb)
			}).OnClick(s.act(func() { callIf(canWeb, func() { s.openEngineWebUI(uiURL) }) }))
			callIf(rt.IsRemote || state.Origin == core.EngineOriginStandalone || s.serveSupported, func() {
				keyedWrap("svc-act-params-"+svcKey, collapseTransition(), func() {
					cardGhostIconButton(remixicon.SlidersHorizontal, tr("common.params")).Label(act.aria(tr("services.card.action.params"))).Disabled(rt.IsRemote && !rt.Online).OnClick(s.act(func() { s.openServiceParamsDrawerForService(state) }))
				})
			})
			q := s.activeQueueActivity()
			stopDisabled, stopLabel := !s.serviceStopEnabled(state, q.active()), tr("common.stop")
			keyedWrap("svc-act-stop-"+svcKey, siblingPositionTransition(), func() {
				iconButtonWithTooltip(cmp.Or(pick(stopDisabled && q.active(), tr("engine.tooltip.stop_busy_run"), ""), stopLabel), func() ui.Element {
					return cardDangerIconButton(remixicon.Square, "").Label(act.aria(stopLabel)).Disabled(stopDisabled)
				}).OnClick(s.act(func() {
					s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: pick(state.ServiceID != "", destructiveStopService, destructiveStopEngine), id: cmp.Or(state.ServiceID, "header")})
				}))
			})
			moreMenuButton(moreMenuOptions{ID: "svc-" + svcKey, Tooltip: act.aria(tr("common.more")), Items: overflow})
		})
	}).Style(style.MinWidth(0))
	collapseReveal("remote-tunnel-bar-"+state.ServiceID, rt.IsRemote && state.Port > 0, t.Space.Rel.Atomic, func() { s.remoteTunnelBar(rt.NodeID, state.ServiceID, state.Port) })
}
