package pages

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	st "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	benchmarksTabTasks, benchmarksTabHistory                                                        = 0, 1
	speedPreparing, speedBinding, speedPlanning, speedMeasuring, speedReading, speedDone speedStage = 0, 1, 2, 3, 4, 5
	speedCancelling, speedCancelled, speedFailed, speedPartial, speedQueued              speedStage = 6, 7, 8, 9, 10
)

type (
	bmTask      = core.RunTask
	bmRun       = core.RunSummary
	bmErr       = core.ApiError
	bmSw        = core.SweepRecord
	bmRes       = inferyard.ContextSpeedResult
	bmList      = design.StaggerList
	bmKind      = design.StateKind
	speedStage  uint8
	speedSample struct {
		context, prompt          *int
		seconds, prefill, decode *float64
		reason, missing          string
	}
	speedTask struct {
		nodeID, selectionModel, selectionEngine, id, model, engine, backend, startedAt, reason string
		result                                                                                 *bmRes
		completed, context, stoppedPhase                                                       int
		budget                                                                                 float64
		stage                                                                                  speedStage
		samples                                                                                []speedSample
		summary                                                                                *speedSample
		apiErr                                                                                 *bmErr
	}
	speedWorkspace struct {
		selected, sweep, reading      bool
		typeTab, typeTabSeen, context int
		readSeq                       uint64
		current, opened               *speedTask
		history                       []*speedTask
		readError                     string
		readErr                       *bmErr
		table, samples, historyTable  pageTableState
	}
	speedConfigPanelSpec struct {
		noticeKey, reason   string
		maxCtx              *int64
		stopAction, onStart func()
		busy                bool
	}
	historyRunDrawerOpenKey struct{}
)

var (
	speedStageKeys      = [...]string{"speed.stage.preparing", "common.stage.bind", "speed.stage.planning", "speed.stage.measuring", "speed.stage.reading", "speed.stage.done", "speed.stage.cancelling", "common.state.cancelled", "common.state.incomplete", "speed.stage.partial", "speed.stage.queued"}
	speedStageWireNames = [...]string{"preparing", "binding", "planning", "measuring", "reading", "done", "cancelling", "cancelled", "failed", "partial", "queued"}
	speedRunStates      = [...]string{"starting", "starting", "starting", "running", "running", "done", "cancelling", "cancelled", "failed", "done", "starting"}
	speedPhaseIdx       = [...]int{0, 1, 2, 3, 4, 5, 3, 3, 3, 5, 0}
	bmStageK            = [...]bmKind{lbSAct, lbSAct, lbSAct, lbSAct, lbSAct, lbSSuc, lbSWarn, lbSWarn, lbSDng, lbSWarn, lbSNeut}
	historyStatusKinds  = map[string]bmKind{"complete": lbSSuc, "completed": lbSSuc, "partial": lbSWarn, "dirty": lbSWarn, "run_incomplete": lbSWarn, "failed": lbSDng, "invalid": lbSDng}
)

func bmBadgeMinW(l ...string) float32 {
	return dotBadgeMinWidth(currentTheme().Rem(.86), 12+lbTok().Space.Rel.Atomic, l...)
}
func bmRunDone(s string) bool               { return s == "complete" || s == "completed" }
func bmTextPtr(p *string, fb string) string { return cmp.Or(lbTrim(emptyText(p)), fb) }
func bmSib(k string, on bool, fn func())    { emitIf(on, func() { siblingSlot(k, fn) }) }
func bmIntPtr(v *int64) *int                { n := int(lbPtr(v)); return pick(v != nil, &n, (*int)(nil)) }
func bmStagger[T any](rK, lK, tK string, xs []T, fn func(*bmList, T)) {
	body := func(it *bmList) {
		for _, x := range xs {
			fn(it, x)
		}
	}
	collapseReveal(rK, len(xs) > 0, 0, func() { section(tr(tK), func() { staggerColumn(lK, lbTok().Space.Rel.Group, body) }) })
}
func (s *viewState) openBenchmarksFlow() { s.benchFlowOpen = true; s.navigateTo("benchmarks", "") }
func (s *viewState) benchmarksView() {
	if !s.remoteView() && s.newTaskPending {
		s.dashboardView()
	} else if !s.benchFlowOpen && s.openedSweepID() != "" {
		s.sweepResultView()
	} else {
		if !s.remoteView() {
			defer func() { s.historyRunDrawer(); s.reportSourcesDialog() }()
		}
		if s.benchFlowOpen && (s.remoteView() || !s.environmentMissing()) {
			lbDo(s.remoteView(), s.remoteBenchmarkFlowView, s.dashboardView)
		} else {
			t, isRemote, node := lbTok(), s.remoteView(), s.activeNode()
			emitIf(isRemote || s.benchmarksTab < benchmarksTabTasks || s.benchmarksTab > benchmarksTabHistory, func() { s.benchmarksTab = benchmarksTabTasks })
			collapseReveal("benchmarks-remote-offline-"+node.Record.NodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
			if isRemote {
				s.benchmarksTasksTabView()
			} else {
				hTab := func() { errorView(s.historyError); errorView(s.sweepsError); s.historyView() }
				vStack(t.Space.Rel.Section, func() {
					s.pageUnderlineTabs(&s.benchmarksTab, tr("benchmarks.tab.tasks"), tr("reports.tab.history"))
					emitIf(s.benchmarksTab != benchmarksTabHistory, func() { s.historyFromFlow = false })
					design.TabPanel("benchmarks", s.benchmarksTab, t.Space.Rel.Section, pick(s.benchmarksTab == benchmarksTabHistory, func() { vStack(t.Space.Rel.Tight, hTab) }, s.benchmarksTasksTabView))
				}).Key("benchmarks-tabs")
			}
		}
	}
}
func (s *viewState) benchmarksTasksTabView() {
	t, isRemote, tasks := lbTok(), s.remoteView(), s.activeBenchmarkTasks()
	rel, col, lookup, ren := t.Space.Rel, t.Color, s.buildSweepRunLookup(), s.renderBenchmarkTaskRowWithLookup
	if !isRemote {
		cur := s.localSpeedCurrent()
		emitIf(cur != nil && cur.active() && !lbAny(s.tasks, func(rt bmTask) bool { return rt.TaskId == cur.id }), func() { tasks = append(slices.Clone(tasks), cur.toRunTask()) })
		errorView(s.sweepsError)
	}
	addTk := func(it *bmList, tk bmTask) { it.Item("task-"+tk.TaskId, func() { ren(tk, lookup) }) }
	section(tr("benchmarks.group.running"), func() {
		staggerColumn("benchmarks-running-list", rel.Group, func(items *bmList) {
			found, absorbed := s.renderRunningSweeps(items, tasks, lookup)
			for _, tk := range tasks {
				emitIf(!terminal(tk.State) && !tk.Queued && tk.State != "queued" && !absorbed[tk.TaskId], func() { found = true; addTk(items, tk) })
			}
			if !found && !isRemote && s.localSpeedCurrent() == nil && (s.binding || (s.task.stage != "" && s.task.stage != "done" && !lbAny(s.tasks, func(rt bmTask) bool { return !terminal(rt.State) }))) {
				afLbl, be := tr("benchmarks.badge.active_flow"), s.engineComputeBackendByName(s.engine)
				items.Item("active-flow", func() {
					compactListRowCard("bench-active-flow", func(r float32) listRowOptions {
						return listRowOptions{Leading: func() { engineIconBox(s.engineIconHint(s.engine), 32, r) }, Title: cmp.Or(s.model, tr("dashboard.title")), Subtitle: joinNonEmptyParts(s.engine, afLbl), MiddleTruncate: true, OnClick: s.flagClick(&s.benchFlowOpen, true), Trailing: func() { computeBackendBadge(be); smBadge(afLbl, lbSAct, badgeDot) }}
					}, nil)
				})
			} else if !found {
				em := func() {
					svgGlyph(remixicon.Play, 14, col.FgTertiary)
					secondaryCaption(tr("benchmarks.group.running_empty")).Style(st.Grow(1), lbMin0)
					trailingIconButton(lbBGhost, tr("sweep.entry.benchmarks_empty_cta"), remixicon.ArrowRight).Key("benchmarks-empty-optimize").Style(lbNoShr).OnClick(s.lbN(func() { s.openOptimizePage("", "", false) }))
				}
				items.Item("running-empty", func() { sunkenBar(rel.Tight, em) })
			}
		})
	})
	bmStagger("benchmarks-interrupted-section", "benchmarks-interrupted-list", "sweep.list.interrupted_group", retainSlice(s.sweeps, func(r bmSw) bool { return r.State == core.SweepStateInterrupted && s.sweepOnActiveNode(r) }), func(it *bmList, r bmSw) { it.Item("sweep-int-"+r.ID, func() { s.renderSweepListRow(r) }) })
	bmStagger("benchmarks-queued-section", "benchmarks-queued-list", "common.task.queued", retainSlice(tasks, func(tk bmTask) bool { return !terminal(tk.State) && (tk.Queued || tk.State == "queued") }), addTk)
	s.renderBenchmarkRecentSection(isRemote, tasks, lookup)
}
func (s *viewState) speedCurrentFor(nid string) *speedTask {
	if s != nil && s.speed != nil && s.speed.current != nil && s.speed.current.nodeID == nid {
		return s.speed.current
	}
	return nil
}
func (s *viewState) localSpeedCurrent() *speedTask { return s.speedCurrentFor("") }
func (s *viewState) activeSpeedCurrent() *speedTask {
	return s.speedCurrentFor(pick(s.remoteView(), s.activeNodeID(), ""))
}
func (s *viewState) hasActiveBenchmarkFlow() bool {
	return (s.remoteView() && s.activeSpeedCurrent() != nil) || (!s.remoteView() && (s.localSpeedCurrent() != nil || s.binding || s.running() != nil || (s.task.stage != "" && s.task.stage != "done")))
}
func (s *viewState) effectiveLiveTask(tk bmTask) bmTask {
	if !terminal(tk.State) && !tk.Queued && tk.State == "starting" && tk.PreparationStage == "" {
		prog := s.activeTaskProgress(tk)
		emitIf(prog != nil && (prog.Done > 0 || prog.CurrentCaseId != nil), func() { tk.State = "running" })
	}
	return tk
}
func (s *viewState) renderBenchmarkTaskRowWithLookup(tk bmTask, lookup sweepRunLookup) {
	t := lbTok()
	tk = s.effectiveLiveTask(lookup.enrichTaskForDisplay(tk))
	title, engName, isLive := benchmarkTaskTitle(tk), cmp.Or(lbPtr(tk.ContextSpeed).Engine, lbTrim(tk.EngineName)), !terminal(tk.State) && !tk.Queued && tk.State != "queued"
	subSig, sub := s.benchmarkTaskSubtitleLive(tk)
	iconEng, liveProg, sweepID, openedSweep, be := cmp.Or(engName, lbTrim(tk.EngineFamily), pick(isLive && !s.remoteView(), s.engine, "")), -1.0, lookup.sweepIDForTask(tk), false, pick(tk.Backend == "" && engName != "" && (!s.remoteView() || tk.Kind == "context_speed"), s.engineComputeBackendByName(engName), tk.Backend)
	if isLive {
		if tk.ContextSpeed != nil && tk.ContextSpeed.Stage == "measuring" {
			liveProg = float64(tk.ContextSpeed.Completed) / 5
		} else if prog := s.activeTaskProgress(tk); prog != nil && lbPtr(prog.Total) > 0 && (prog.Done > 0 || prog.CurrentCaseId != nil) {
			liveProg = progressValue(prog.Done, prog.Total)
		}
	}
	swClick, stLbl, stKind, stW, pPad := s.lbN(func() { openedSweep = true; s.openSweepFromHistory(sweepID, false) }), taskLabelFor(design.ContextLocale(), tk), runTaskStateKind(tk), taskStatusBadgeMinWidth(), st.Padding(0, t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.NestedX)
	onClick := s.lbN(func() {
		if !openedSweep && (s.remoteView() || s.openedSweepID() == "") {
			if tk.Kind != "context_speed" {
				s.selectTask(tk.TaskId)
			} else if terminal(tk.State) {
				lbDo(s.remoteView(), func() { s.openRemoteSpeed(s.activeNodeID(), tk) }, func() { s.openSpeed(tk.TaskId) })
			} else {
				w, nid := s.ensureSpeedWorkspace(), pick(s.remoteView(), s.activeNodeID(), "")
				emitIf(w.current == nil || w.current.id != tk.TaskId, func() { c := speedFromTask(tk); c.nodeID = nid; w.current = c })
				s.benchFlowOpen = true
			}
		}
	})
	pFn := func() { lbBox(func() { progressBar(liveProg, title).Style(st.Height(4)) }, lbFill, pPad) }
	smB := func(k bmKind, lbl string, dot bool) {
		if !dot && k == lbSSuc {
			capTxt(lbl, t.Color.Success.Fg, lbTnum, lb1Line, st.MinWidth(stW)).Label(lbl)
			return
		}
		smBadge(lbl, k, pick(dot, badgeDot, badgeSoft)).Style(st.MinWidth(stW))
	}
	compactListRowCard("bench-task-"+tk.TaskId, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() { engineIconBox(s.engineIconHint(iconEng), 32, iconR) }, Title: title, Subtitle: sub, SubtitleSignal: subSig, MiddleTruncate: true, OnClick: onClick,
			Trailing: func() {
				bmSib("bench-task-backend-"+tk.TaskId, core.ComputeBackendLabel(be) != "", func() { computeBackendBadge(be) })
				bmSib("bench-task-sweep-wrap-"+tk.TaskId, sweepID != "", func() { sweepHistoryBadge("bench-task-sweep-"+tk.TaskId, swClick) })
				collapseExclusivityBadge("bench-task-excl-"+tk.TaskId, tk.Exclusivity)
				bmSib("bench-task-status-"+tk.TaskId, true, func() { smB(stKind, stLbl, isLive) })
			},
		}
	}, func(float32) { collapseReveal("bench-task-progress-"+tk.TaskId, isLive, 0, pFn) })
}
func (s *viewState) benchmarkLivePrefix(tk bmTask) []string {
	if tk.ContextSpeed != nil && tk.ContextSpeed.Stage == "measuring" {
		return []string{trf("speed.task.completed_count", "completed", tk.ContextSpeed.Completed)}
	} else if prog := s.activeTaskProgress(tk); prog != nil && lbPtr(prog.Total) > 0 {
		return []string{trf("dashboard.run.cases_progress", "done", prog.Done, "total", *prog.Total)}
	}
	return nil
}
func benchmarkElapsedSignal(prefix []string, tk bmTask) (*ui.Signal[string], string) {
	if tk.State != "cancelling" {
		loc := design.ContextLocale()
		if sig, init := liveElapsedSignal(safeCurrentContext(), emptyText(tk.StartedAt), func(d time.Duration) string {
			return strings.Join(append(slices.Clone(prefix), l10n.Tf(loc, "common.elapsed.running", "duration", formatElapsedDurationFor(loc, d))), " · ")
		}, nil); sig != nil || init != "" {
			return sig, init
		}
	}
	return nil, strings.Join(lbPush(prefix, emptyText(tk.StartedAt) != "", formatTimestamp(emptyText(tk.StartedAt))), " · ")
}
func (s *viewState) benchmarkLiveProgressSignal(tk bmTask) (*ui.Signal[string], string) {
	return benchmarkElapsedSignal(s.benchmarkLivePrefix(tk), tk)
}
func (s *viewState) benchmarkTaskSubtitleLive(tk bmTask) (*ui.Signal[string], string) {
	eng := lbTrim(tk.EngineName)
	emitIf(tk.Kind == "context_speed" && tk.ContextSpeed != nil, func() { eng = cmp.Or(lbTrim(tk.ContextSpeed.DisplayEngine), lbTrim(tk.ContextSpeed.Engine)) })
	parts := appendNonEmpty(nil, eng)
	if terminal(tk.State) || tk.Queued || tk.State == "queued" {
		ts := pick(terminal(tk.State), cmp.Or(emptyText(tk.FinishedAt), emptyText(tk.StartedAt), tk.CreatedAt), cmp.Or(emptyText(tk.StartedAt), tk.CreatedAt))
		return nil, cmp.Or(strings.Join(lbPush(parts, ts != "", formatTimestamp(ts)), " · "), taskLabelFor(design.ContextLocale(), tk))
	}
	sig, text := benchmarkElapsedSignal(append(parts, s.benchmarkLivePrefix(tk)...), tk)
	return sig, pick(sig == nil && text == "", taskLabelFor(design.ContextLocale(), tk), text)
}
func reportAlreadyListed(rep core.ReportSummary, seen map[string]bool) bool {
	ks := slices.Collect(maps.Keys(seen))
	return (rep.ReportId != "" && seen[rep.ReportId]) || lbAny(rep.RunSummaries, func(r core.ReportListRun) bool {
		id := lbTrim(r.RunID)
		return id != "" && lbAny(ks, func(k string) bool { return strings.Contains(k, id) })
	})
}
func taskStatusBadgeMinWidth() float32 {
	loc := design.ContextLocale()
	labels := append(lbMap([]string{"starting", "running", "cancelling", "done", "failed", "cancelled", "queued"}, func(x string) string { return stateLabelFor(loc, x) }), lbMap([]string{"queued", "exit.complete", "exit.blocked", "exit.incomplete", "exit.tool_error", "prep.switching_service", "prep.starting_engine", "prep.binding"}, func(k string) string { return l10n.T(loc, "common.task."+k) })...)
	return min(bmBadgeMinW(labels...), 168*fontScaleFactor())
}
func sweepStateBadgeMinWidth() float32 {
	return bmBadgeMinW(lbMap([]string{core.SweepStateRunning, core.SweepStateCompleted, core.SweepStateInterrupted, core.SweepStateCancelled, "preparing"}, sweepStateLabelFor)...)
}
func (r *speedTask) active() bool {
	return r.stage <= speedReading || r.stage == speedCancelling || r.stage == speedQueued
}
func (r *speedTask) label() string       { return l10n.TR(speedStageKeys[r.stage]) }
func speedBadgeKind(s speedStage) bmKind { return pick(s == speedCancelling, lbSAct, bmStageK[s]) }
func (r *speedTask) toRunTask() bmTask {
	st, state, wire := r.startedAt, "running", ""
	emitIf(int(r.stage) < len(speedStageWireNames), func() { state, wire = speedRunStates[r.stage], speedStageWireNames[r.stage] })
	return bmTask{TaskId: r.id, Kind: "context_speed", State: state, Queued: r.stage == speedQueued, Backend: r.backend, StartedAt: pick(st != "", &st, (*string)(nil)), ContextSpeed: &core.ContextSpeedTask{Model: r.model, Engine: r.engine, Context: r.context, Stage: wire, Completed: r.completed}}
}
func (s *viewState) speedTypeSwitch() bool {
	if s.speed == nil {
		return false
	}
	w, want := s.speed, pick(s.speed.sweep, 2, pick(s.speed.selected, 1, 0))
	upd := func() { w.selected, w.sweep, w.typeTabSeen = w.typeTab == 1, w.typeTab == 2, w.typeTab }
	lbDo(w.typeTabSeen != want, func() {
		w.typeTab, w.typeTabSeen = want, want
		emitIf(ui.Current() != nil, func() { ui.Current().Post(notifyActiveView) })
	}, func() { emitIf(w.typeTab != w.typeTabSeen, upd) })
	studioUnderlineTabs(&w.typeTab, tr("speed.tab.standard"), tr("common.context_speed"), tr("sweep.tab"))
	return w.selected
}
func (s *viewState) renderSpeedConfigPanel(spec speedConfigPanelSpec) {
	t, w, spTxt, stLbl := lbTok(), s.ensureSpeedWorkspace(), trf("speed.select.spec_summary", "bundle", inferyard.ContextSpeedBundleID, "samples", inferyard.ContextSpeedSamples), tr("speed.action.start")
	col, cs := t.Color, t.Type.Caption
	contextSpeedTierField(&w.context, spec.maxCtx)
	hWrap(t.Space.Rel.Tight, func() { svgGlyph(remixicon.Gauge, 14, col.FgSecondary); lbPre(spTxt, cs, col.FgSecondary) })
	collapseReveal(spec.noticeKey, spec.reason != "" || spec.stopAction != nil, 0, func() { lbNotice(spec.noticeKey+"-notice", lbSWarn, spec.reason, spec.stopAction) })
	s.renderBenchmarkProcessInterference(spec.noticeKey+"-process-interference", true)
	lbRow(func() { primaryActionButton(stLbl, spec.busy).Disabled(spec.reason != "").OnClick(spec.onStart) }, lbFill, st.Justify(st.End), st.Align(st.Center))
}
func (s *viewState) speedSelection() bool {
	if s.speed != nil && s.speed.selected {
		m, _ := s.findModelAsset(s.model)
		reason := s.speedStartBlockReason()
		s.renderSpeedConfigPanel(speedConfigPanelSpec{noticeKey: "speed-select-notice", maxCtx: m.ContextLength, reason: reason, stopAction: s.speedConfigNoticeAction(reason), onStart: s.lbN(s.startSpeed)})
		return true
	}
	return false
}
func (s *viewState) speedStartBlockReason() string {
	checks := [9]bool{s.localEngine() != nil, s.environmentMissing(), !s.preflightReady(), s.newTaskPending, s.busy, s.running() != nil, s.engine == "", s.engineState.State == "orphaned", engineLocked(s.engineState.State) && !s.standaloneRunningForBenchmarkConflict()}
	keys := [9]string{"speed.block.local_engine", "speed.block.env_missing", "speed.block.preflight", "speed.block.prev_task", "speed.block.busy", "speed.block.running", "speed.block.no_engine", "speed.block.orphaned", "speed.block.engine_locked"}
	if i := slices.Index(checks[:], true); i >= 0 {
		return l10n.TR(keys[i])
	} else if e := s.eligibility(s.engine); e.State != core.EngineCheckEligible {
		return pick(e.State == core.EngineCheckChecking, l10n.TR("speed.block.checking"), pick(e.State == core.EngineCheckIneligible, l10n.TRf("speed.block.ineligible", "reason", human(e.Reason)), l10n.TR(pick(e.Reason == "cli_outdated", "speed.block.cli_outdated", "speed.block.unverified"))))
	} else if len(s.compatibleModelsForSelectedEngine()) == 0 || s.model == "" {
		return l10n.TR(pick(s.model == "" && len(s.compatibleModelsForSelectedEngine()) > 0, "speed.block.no_model", "dashboard.candidate.no_compatible_models_hint"))
	} else if m, ok := s.findModelAsset(s.model); !ok || !m.Available || !s.compatibleModel(m) {
		return l10n.TR("engine.local.error.format_mismatch")
	} else if m.ContextLength != nil && s.speed != nil && *m.ContextLength < int64(s.speed.context) {
		return l10n.TRf("speed.block.model_context_short", "max", lbFmt("%g", float64(*m.ContextLength)/1024), "target", s.speed.context/1024)
	}
	return ""
}
func (s *viewState) speedTaskView() {
	t, r := lbTok(), s.speed.current
	rel, col, cur := t.Space.Rel, t.Color, pick((r.stage == speedFailed || r.stage == speedCancelled) && r.stoppedPhase > 0, r.stoppedPhase-1, speedPhaseIdx[r.stage])
	steps, stepCnt, stepKind := speedWorkflowSteps(cur, r.stage == speedFailed, r)
	stepKind, pct, barVal, stKind, stMinW := pick(r.stage == speedCancelled || r.stage == speedPartial, lbSWarn, stepKind), min(100, max(0, r.completed*20)), pick(r.stage == speedMeasuring || r.stage == speedDone || r.stage == speedPartial || r.stage == speedFailed || r.stage == speedCancelled, float64(r.completed)/5, -1.0), bmStageK[r.stage], bmBadgeMinW(lbMap(speedStageKeys[:], tr)...)
	elapsedSig, elapsedStatic, cancelOpt := (*ui.Signal[string])(nil), "", destructiveOption{kind: destructiveCancelRun, id: r.id, label: tr("speed.cancel.label"), confirmLabel: tr("speed.cancel.confirm"), prompt: tr("speed.cancel.prompt"), disabled: !r.active() || r.stage == speedCancelling}
	emitIf(r.stage == speedMeasuring, func() { elapsedSig, elapsedStatic = s.taskElapsedSignal(r.startedAt, "· ") })
	onCancel := s.lbN(func() {
		if w := s.speed; w != nil && w.current != nil {
			id, nid, msg := w.current.id, w.current.nodeID, l10n.TR("speed.toast.cancel_requested")
			lbDo(nid != "", func() { s.cancelRemoteSpeed(nid, id) }, func() { s.work(func() (string, *bmErr) { _, e := s.service.CancelRun(id); return msg, e }) })
		}
	})
	hdr := func() {
		hWrapCenter(rel.Group, func() {
			modelIconBox(s.modelIconHint(r.model), 36, t.Radius.Control)
			vGrow(rel.Atomic, func() {
				hWrapCenter(rel.Tight, func() {
					balancedText(lbFmt("%s · %s · %s", r.model, r.engine, speedContext(r.context))).Style(st.FontWeight(st.Bold), st.FontSize(t.Type.Body), lbTnum, st.TextColor(col.FgPrimary), lbMin0)
					computeBackendBadge(s.speedTaskBackend(r))
					smBadge(tr(speedStageKeys[r.stage]), stKind, pick(r.active(), badgeDot, badgeSoft)).Style(st.MinWidth(stMinW))
				})
				hWrapCenter(rel.Tight, func() {
					captionNum(inferyard.ContextSpeedBundleID + " · " + r.id)
					if r.budget > 0 {
						bTxt := trf("speed.task.time_budget", "seconds", lbFmt("%.0f", r.budget))
						bFn := func() { tertiaryCaption("·").Style(lbNoShr, lb1Line); captionNum(bTxt).Style(lbNoShr, lb1Line) }
						lbRow(bFn, st.Align(st.Center), st.Gap(rel.Tight), lbNoShr, collapseTransition()).Key("speed-time-budget-" + r.id)
					}
				})
			})
			smB, act := badgeOptions{Size: design.SizeSM}, s.dangerIconDestructiveAction
			hShrink(rel.Tight, func() { inlineBadge(stepCnt, stepKind, smB); act(remixicon.Square, cancelOpt, onCancel) })
		}).Key("speed-target-card")
	}
	body := func(embedBar bool) {
		stFg, dotPat, pSt, pW := t.State.ForKind(stKind), pick(r.stage == speedMeasuring, dots.PatternEqualizer, dots.PatternOrbit), st.Of(st.FontWeight(st.Bold), st.FontSize(t.Type.Section), lbTnum, st.TextColor(t.State.ForKind(stKind)), lb1Line), tabularSampleWidth("100%", t.Type.Section, 700)
		hWrapCenter(rel.Tight, func() {
			centeredSlot(14, 14, pick(r.active() && r.stage != speedQueued && r.stage != speedCancelling, func() { design.DotLoader(dotPat, 14, col.Active.Solid, "") }, func() { design.StaticStatusDot(stFg) }))
			lbT(trf("speed.task.completed_count", "completed", r.completed), st.FontWeight(st.Bold), lbTnum, lbNoShr, lb1Line)
			elBox := pick(elapsedSig != nil, func() { captionNumSignal(elapsedSig).Style(lb1Line) }, func() { emitIf(elapsedStatic != "", func() { captionNum(elapsedStatic).Style(lb1Line) }) })
			lbBox(elBox, st.MinWidth(elapsedPillMinWidth()+tabularSampleWidth("· ", t.Type.Caption, 400)))
			emitIf(embedBar, func() { ui.Spacer(); lbEndCell(pW, func() { ui.Textf("%d%%", pct).Style(pSt) }) })
		}).Key("speed-elapsed-" + r.id)
		emitIf(embedBar, func() { progressBar(barVal, tr("speed.task.progress_bar_label")) })
		hc, pal := currentPreferences().HighContrast, [3][3]st.Color{{st.Transparent, col.BorderSubtle, col.FgTertiary}, {st.Transparent, col.Active.Border, col.Active.Fg}, {st.Transparent, col.Success.Border, col.Success.Fg}}
		gridCols(5, rel.Tight).Children(func() {
			for idx := range 5 {
				lbl, done, act := lbFmt("#%d", idx+1), idx < r.completed, idx == r.completed && r.stage == speedMeasuring
				c, sk, pat, fg := pal[pick(done, 2, pick(act, 1, 0))], lbFmt("speed-slot-%s-%d", r.id, idx), pick(done, dots.PatternCheck, dots.PatternEqualizer), pick(done, pal[2][2], col.Active.Solid)
				lbRow(func() {
					centeredSlot(14, 14, func() { emitIf(done || act, func() { design.DotStatusMorph(sk, pat, 14, fg, "") }) })
					lbBox(func() { capTxt(lbl, c[2], lbTnum, lb1Line, styleIf(done || act, st.FontWeight(st.Bold))) }, st.MinWidth(boldStableWidth(lbl, t.Type.Caption)), centerXY)
				}, lbFill, centerXY, st.Gap(rel.Atomic), st.Padding(t.Space.Inset.MicroY, t.Space.Inset.NestedY), styleIf(hc, border1(c[1])))
			}
		})
		rsnSpec := errorRecoveryBannerSpec{customHeadline: r.reason, targetNodeID: r.nodeID, err: r.apiErr}
		collapseReveal("speed-reason-"+r.id, r.apiErr != nil || r.reason != "", 0, pick(r.apiErr != nil, func() { renderErrorRecoveryBanner(rsnSpec) }, func() { lbNotice("speed-reason-notice-"+r.id, lbSWarn, r.reason, nil) }))
		collapseReveal("speed-actions-"+r.id, !r.active(), rel.Group, func() {
			design.TooltipGroup(ui.Row().Style(lbFill, st.Justify(st.End), st.Wrap(true), st.Align(st.Center), st.Gap(rel.Tight)), func() {
				outlineIconButton(remixicon.RotateCw, tr("speed.action.new_with_combo")).Disabled(s.busy).OnClick(s.lbN(func() { s.newSpeedTask(r) }))
				primaryIconButton(remixicon.Eye, tr("speed.action.view_result")).OnClick(s.lbN(func() { s.openSpeed(r.id) }))
			})
		})
	}
	pipelineCard(design.PipelineCardOptions{Key: "speed-task-card", Steps: steps, Current: cur, Failed: r.stage == speedFailed, RowLabel: tr("speed.task.progress_card"), StepCount: stepCnt, StepKind: stepKind, Progress: design.WorkflowProgressInfo{Active: true, Static: !r.active() || r.stage == speedCancelling, Value: pick(r.stage == speedDone, 1.0, barVal), PercentLabel: pick(r.stage == speedMeasuring || r.stage == speedDone || r.stage == speedPartial, lbFmt("%d%%", pct), ""), AriaLabel: tr("speed.task.progress_bar_label")}, Header: hdr, Body: body})
}
func (s *viewState) newSpeedTask(r *speedTask) {
	eng, engOK := s.findEngineAsset(r.selectionEngine)
	mod, modOK := s.findModelAsset(r.selectionModel)
	if r.selectionModel == "" || r.selectionEngine == "" || !engOK || !s.isBenchmarkEngineUsable(eng.Name) || !modOK || !mod.Available || !s.compatibleBenchmarkEngineForView(mod, eng) {
		s.failure = &bmErr{Code: "context_speed_assets_unavailable", Message: l10n.TR("speed.error.assets_unavailable")}
	} else {
		s.newBenchmarkWithSelection(eng.Name, mod.Name)
		s.speed.selected, s.speed.sweep, s.speed.context, s.speed.typeTab, s.speed.typeTabSeen = true, false, r.context, 1, 1
	}
}
func (s *viewState) openSpeed(id string) {
	if w := s.speed; w != nil {
		i := lbIdx(w.history, func(r *speedTask) bool { return r != nil && r.id == id })
		sel := pick(i >= 0, func() *speedTask { return w.history[i] }, func() *speedTask {
			return pick(w.current != nil && w.current.id == id && w.current.nodeID != "", w.current, (*speedTask)(nil))
		})()
		if sel != nil && sel.nodeID != "" {
			s.openRemoteSpeedTask(sel)
		} else if sel != nil && s.service != nil {
			s.closeOpenedReport()
			s.selected, s.reportsTab = "reports", reportsTabSpeed
			ctx, svc, tid := s.ctx, s.service, sel.id
			s.loadSpeedTaskAsync(sel, func() (bmRes, *bmErr) { return svc.ReadContextSpeed(ctx, tid) })
		}
	}
}
func preserveSpeedResult(prev, next *speedTask) {
	if prev != nil && next != nil {
		emitIf(prev.result != nil && next.result == nil, func() { next.result, next.samples, next.summary = prev.result, prev.samples, prev.summary })
		emitIf(prev.id == next.id && prev.stage == speedPartial && next.stage == speedDone, func() { next.stage = speedPartial })
	}
}
func (s *viewState) loadSpeedTaskAsync(sel *speedTask, fetch func() (bmRes, *bmErr)) {
	w, cp := s.ensureSpeedWorkspace(), *sel
	cp.samples, cp.summary, cp.result, w.opened, w.readError, w.readErr = nil, nil, nil, &cp, "", nil
	apply := func(res bmRes, e *bmErr) {
		w.reading = false
		if e != nil {
			ec := *e
			w.readErr, w.readError = &ec, formatSpeedErrorText(e)
			return
		}
		loc := l10n.CurrentLocale()
		cp.result, cp.model, cp.engine, cp.context, cp.summary, cp.completed, cp.reason, w.readErr = &res, res.Metadata.Model.DisplayName, res.Metadata.Engine.Release, res.Metadata.SelectedContextTokens, nil, res.Execution.Counts.Completed, speedReasonsLabel(loc, res.Measurement.Reasons), nil
		emitIf(cp.stage != speedCancelled && res.Execution.Counts.NotExecuted+res.Execution.Counts.Cancelled+res.Execution.Counts.Invalid > 0, func() { cp.stage = speedPartial })
		cp.samples = make([]speedSample, len(res.Samples))
		for i, sm := range res.Samples {
			c := sm.Columns
			cp.samples[i] = speedSample{bmIntPtr(c.Context.Value), bmIntPtr(c.PromptLength.Value), c.Time.Value, c.Prefill.Value, c.Decode.Value, speedReasonsLabel(loc, sm.Measurement.Reasons), speedMissingLabels(loc, c)}
		}
		emitIf(res.Summary != nil, func() {
			c := res.Summary.Columns
			cp.summary = &speedSample{context: bmIntPtr(c.Context.Value), prompt: bmIntPtr(c.PromptLength.Value), seconds: &c.Time.Median, prefill: &c.Prefill.Median, decode: &c.Decode.Median}
		})
		w.opened = &cp
	}
	if s.win == nil && s.updateWindow == nil {
		apply(fetch())
	} else {
		w.readSeq, w.reading = w.readSeq+1, true
		seq := w.readSeq
		go func() {
			res, e := fetch()
			s.updateView(func() { emitIf(w.opened != nil && w.opened.id == cp.id && w.readSeq == seq, func() { apply(res, e) }) })
		}()
	}
}
func (s *viewState) startSpeed() {
	if w := s.speed; !s.remoteView() && w != nil && s.speedStartBlockReason() == "" && inferyard.ValidContextSpeedContext(w.context) && s.guardStandaloneForBenchmark(s.startSpeed) {
		req, set := core.StartContextSpeedRequest{Model: s.model, Engine: s.engine, Context: w.context}, func(st *speedTask) { s.speed.current, s.speed.opened, s.benchFlowOpen = st, nil, true }
		s.work(func() (string, *bmErr) {
			tk, e := s.service.StartContextSpeed(req)
			emitIf(e == nil, func() { st := speedFromTask(tk); s.updateViewIfActive(func() { set(st) }) })
			return "", e
		})
	}
}
func speedFromTask(t bmTask) *speedTask {
	r := &speedTask{id: t.TaskId, stage: speedFailed}
	if v := t.ContextSpeed; v == nil {
		r.reason = l10n.TR("speed.error.record_corrupted")
	} else {
		r.selectionModel, r.selectionEngine, r.context, r.backend, r.startedAt = v.Model, v.Engine, v.Context, core.NormalizeComputeBackend(t.Backend), emptyText(t.StartedAt)
		r.model, r.engine = cmp.Or(v.DisplayModel, v.Model, l10n.TR("speed.error.model_missing")), cmp.Or(v.DisplayEngine, v.Engine, l10n.TR("speed.error.engine_missing"))
		idx := slices.Index(speedStageWireNames[:], v.Stage)
		emitIf(idx >= 0 && speedStage(idx) != speedCancelling && speedStage(idx) != speedPartial, func() { r.stage = speedStage(idx) })
		if t.State == "cancelling" {
			r.stage = speedCancelling
		} else if t.State == "failed" || t.State == "cancelled" {
			emitIf(r.stage <= speedReading || r.stage == speedQueued, func() { r.stoppedPhase = speedPhaseIdx[r.stage] + 1 })
			r.stage = pick(t.State == "failed", speedFailed, speedCancelled)
		}
		emitIf(v.Plan != nil, func() { r.budget = v.Plan.MaxWallSeconds })
		emitIf(v.Completed > 0 || v.Batch != nil, func() { r.completed = v.Completed })
		emitIf(t.Error != nil, func() { ec := *t.Error; r.apiErr, r.reason = &ec, formatSpeedErrorText(t.Error) })
	}
	return r
}
func updateLocalSpeedCurrent(w *speedWorkspace, next *speedTask) {
	emitIf(w.current != nil && w.current.nodeID == "" && w.current.id == next.id, func() { preserveSpeedResult(w.current, next); w.current = next })
}
func (s *viewState) syncSpeedTasks(tasks []bmTask) {
	w, local := s.ensureSpeedWorkspace(), []*speedTask(nil)
	for _, tk := range tasks {
		emitIf(tk.ContextSpeed != nil, func() { r := speedFromTask(tk); updateLocalSpeedCurrent(w, r); local = append(local, r) })
	}
	w.history = append(local, retainSlice(w.history, func(ex *speedTask) bool { return ex != nil && ex.nodeID != "" })...)
}
func (s *viewState) syncLiveSpeedCurrent(tasks []bmTask) {
	if cur := s.localSpeedCurrent(); cur != nil {
		i := lbIdx(tasks, func(t bmTask) bool { return t.ContextSpeed != nil && t.TaskId == cur.id })
		emitIf(i >= 0, func() { updateLocalSpeedCurrent(s.speed, speedFromTask(tasks[i])) })
	}
}
func speedReasonText(loc, code string) string {
	k := "speed.reason." + code
	return pick(l10n.T(loc, k) != k, l10n.T(loc, k), code)
}
func speedReasonsLabel(loc string, codes []string) string {
	return strings.Join(lbMap(codes, func(c string) string { return speedReasonText(loc, c) }), l10n.T(loc, "common.list_separator"))
}
func speedMissingLabels(loc string, c inferyard.SpeedColumns) string {
	ks, rs := [5]string{"common.context", "speed.metric.prompt_length", "common.metric.input_time", "speed.metric.prefill", "speed.metric.decode"}, [5]*string{c.Context.MissingReason, c.PromptLength.MissingReason, c.Time.MissingReason, c.Prefill.MissingReason, c.Decode.MissingReason}
	var out []string
	for i, r := range rs {
		emitIf(r != nil, func() {
			out = append(out, l10n.Tf(loc, "speed.result.missing_item", "metric", l10n.T(loc, ks[i]), "reason", speedReasonText(loc, *r)))
		})
	}
	return strings.Join(out, l10n.T(loc, "common.semicolon_separator"))
}
func speedContext(n int) string     { return pick(n > 0, lbFmt("%gK", float64(n)/1024), "—") }
func speedNumber(v *float64) string { return pick(v != nil, lbFmt("%.2f", lbPtr(v)), "—") }
func speedIdentity(tk *speedTask) {
	t := lbTok()
	vStack(t.Space.Rel.Atomic, func() {
		truncTextMiddle(tk.model, t.Type.Body, 700, t.Color.FgPrimary, false)
		truncTextMiddle(tk.engine, t.Type.Caption, 400, t.Color.FgSecondary, false)
	}).Style(lbMin0)
}
func speedTable(state *pageTableState, label string, summaryTask *speedTask, rows []speedSample) {
	rem, loc := ui.Current().Theme().Rem, design.ContextLocale()
	cols := []ui.TableColumn{
		pick(summaryTask != nil, ui.TableColumn{Title: tr("common.col.model_engine"), MinWidth: rem(18)}, numericColumnOf(ui.TableColumn{Title: tr("speed.col.sample"), Width: rem(6.5)})),
		numericColumnOf(ui.TableColumn{Title: tr("speed.col.context_tokens"), MinWidth: rem(11)}), numericColumnOf(ui.TableColumn{Title: tr("speed.col.prompt_tokens"), MinWidth: rem(13.5)}),
		numericColumnOf(ui.TableColumn{Title: tr("speed.col.input_time"), MinWidth: rem(10.5)}), numericColumnOf(ui.TableColumn{Title: tr("speed.col.prefill"), MinWidth: rem(11)}), numericColumnOf(ui.TableColumn{Title: tr("common.col.decode_tps"), MinWidth: rem(11)}),
	}
	state.unboundedVertical = true
	selectableTable(state, func(i int) any { return i }, func(i int) string { return l10n.Tf(loc, "speed.table.row_label", "index", i+1) })
	insetClipBox(func() {
		pageTable(state, label, cols, len(rows), func(row, col int) {
			if col == 0 {
				lbDo(summaryTask != nil, func() { speedIdentity(summaryTask) }, func() { ui.Textf("#%d", row+1).Style(lbTnum, lb1Line) })
			} else {
				v := rows[row]
				val := [6]string{"", pick(v.context != nil, speedContext(lbPtr(v.context)), "—"), pick(v.prompt != nil, fmt.Sprint(lbPtr(v.prompt)), "—"), speedNumber(v.seconds), speedNumber(v.prefill), speedNumber(v.decode)}[col]
				lbT(val, lbTnum, lb1Line, styleIf(val == "—", st.TextColor(lbTok().Color.FgTertiary)))
			}
		}).Style(lbNoShr)
	})
}
func (s *viewState) speedHistoryView() {
	if s.speed != nil && len(s.speed.history) > 0 {
		w, t, rem := s.speed, lbTok(), ui.Current().Theme().Rem
		sel, selID, cols := selectedRow(&w.historyTable, len(w.history)), "", []ui.TableColumn{{Title: tr("speed.history.col_task"), MinWidth: rem(15)}, {Title: tr("common.col.model_engine"), MinWidth: rem(20)}, numericColumnOf(ui.TableColumn{Title: tr("common.context"), MinWidth: rem(6.5)}), {Title: tr("common.status"), MinWidth: rem(15)}}
		emitIf(sel >= 0, func() { selID = w.history[sel].id })
		openLbl, onOpen := tr("speed.history.open_result"), s.lbN(func() { emitIf(selID != "", func() { s.openSpeed(selID) }) })
		reportSectionCard(remixicon.Gauge, tr("speed.history.card_title"), func() { primaryIconButton(remixicon.Eye, openLbl).Disabled(sel < 0).OnClick(onOpen) }, func() {
			selectableTable(&w.historyTable, func(i int) any { return w.history[i].id }, func(i int) string { return w.history[i].id })
			insetClipBox(func() {
				pageTable(&w.historyTable, tr("speed.history.table_label"), cols, len(w.history), func(row, col int) {
					r := w.history[row]
					[4]func(){func() { truncTextMiddle(r.id, t.Type.Body, 400, t.Color.FgPrimary, true) }, func() { speedIdentity(r) }, func() { lbT(speedContext(r.context), lbTnum, lb1Line) }, func() {
						lbl, k := tr(speedStageKeys[r.stage]), speedBadgeKind(r.stage)
						if r.stage == speedDone {
							capTxt(lbl, t.Color.Success.Fg, lb1Line).Label(lbl)
						} else {
							smBadge(lbl, k, pick(r.active(), badgeDot, badgeSoft))
						}
					}}[col]()
				}).Style(st.MaxHeight(rem(4) * 6))
			})
			i := selectedRow(&w.historyTable, len(w.history))
			emitIf(i >= 0 && w.historyTable.submitted, func() { s.openSpeed(w.history[i].id) })
		})
	}
}
func (s *viewState) speedResultView() {
	t, w, r := lbTok(), s.speed, s.speed.opened
	rel, col, stageLbl := t.Space.Rel, t.Color, tr(speedStageKeys[r.stage])
	hWrap(rel.Group, func() {
		modelIconBox(s.modelIconHint(r.model), 32, t.Radius.SM)
		vGrow(rel.Atomic, func() {
			truncTextMiddle(r.model+" · "+r.engine+" · "+inferyard.ContextSpeedBundleID, t.Type.Body, 700, col.FgPrimary, false).Selectable()
			truncText(r.id+" · "+stageLbl, t.Type.Caption, 400, col.FgSecondary, true)
		})
		computeBackendBadge(s.speedTaskBackend(r))
		lbSoft(stageLbl, speedBadgeKind(r.stage))
	}).Style(lbFill, st.Align(st.Center), st.Padding(t.Space.Inset.NestedY, 0))
	lbCol(func() {
		if w.reading {
			host, ct, lt := ui.Column().Key("speed-result-loading-"+r.id).Style(lbFill, st.MinHeight(260)), tr("speed.result.card_title"), tr("speed.result.loading_label")
			emitIf(delayedVisible(host, "speed-read", true), func() { host.Children(func() { skeletonCard(ct, 3, lt) }) })
		} else if w.readError != "" || w.readErr != nil {
			rLbl, cLbl := tr("speed.action.retry_read"), tr("dashboard.feedback.close")
			acts := func() {
				emitIf(r != nil && r.id != "", func() { refreshIconButton(rLbl, false).OnClick(s.lbN(func() { s.openSpeed(r.id) })) })
				outlineIconButton(remixicon.X, cLbl).OnClick(s.lbN(func() { w.readError, w.readErr = "", nil }))
			}
			lbDo(w.readErr != nil, func() { errorRecoveryBanner(w.readErr, acts) }, func() { noticeBanner(noticeBannerOptions{Kind: lbSDng, Message: w.readError, Actions: acts}) })
		} else {
			emitIf(r.stage == speedCancelled, func() { infoBanner(tr("speed.result.cancelled_notice")) })
			emitIf(r.stage != speedCancelled && r.summary == nil, func() { compactNotice(lbSWarn, tr("speed.result.incomplete_notice")) })
			reportSectionCard(remixicon.Gauge, tr("speed.result.card_title"), nil, func() {
				if r.summary != nil {
					lbPre(tr("speed.result.valid_median"), t.Type.Caption, col.FgSecondary)
					if r.result != nil && r.result.Summary != nil {
						v := r.result.Summary.Columns
						rng, rSt := trf("speed.result.range", "time_min", lbFmt("%.2f", v.Time.Min), "time_max", lbFmt("%.2f", v.Time.Max), "prefill_min", lbFmt("%.2f", v.Prefill.Min), "prefill_max", lbFmt("%.2f", v.Prefill.Max), "decode_min", lbFmt("%.2f", v.Decode.Min), "decode_max", lbFmt("%.2f", v.Decode.Max)), st.Of(st.FontSize(t.Type.Caption), lbTnum, st.TextColor(col.FgSecondary), st.Grow(1), lbMin0)
						hRow(rel.Tight, func() { prettyText(rng).Style(rSt).Selectable() })
					}
					speedTable(&w.table, tr("speed.table.summary_label"), r, []speedSample{*r.summary})
				} else {
					valid := pick(r.result != nil, lbPtr(r.result).Measurement.ValidCount, len(retainSlice(r.samples, func(v speedSample) bool {
						return v.prompt != nil && v.seconds != nil && v.prefill != nil && v.decode != nil && v.reason == ""
					})))
					lbPre(trf("speed.result.valid_partial", "valid", valid), t.Type.Caption, col.FgSecondary)
					pLbl := tr("speed.table.partial_label")
					emitIf(len(r.samples) > 0, func() { speedTable(&w.table, pLbl, nil, r.samples) })
				}
			})
			if r.summary == nil || r.reason != "" {
				design.FoldKeyed("diagnostics", tr("speed.result.diagnostics_fold"), func() {
					loc, reason, warnFg := design.ContextLocale(), r.reason, t.State.ForKind(lbSWarn)
					emitIf(r.result != nil, func() { reason = speedReasonsLabel(loc, r.result.Measurement.Reasons) })
					warnLine := func(s string, tn bool) {
						emitIf(s != "", func() { prettyText(s).Style(styleIf(tn, lbTnum), st.TextColor(warnFg)) })
					}
					warnLine(reason, false)
					for i, sm := range r.samples {
						emitIf(r.result != nil, func() {
							raw := r.result.Samples[i]
							sm.reason, sm.missing = speedReasonsLabel(loc, raw.Measurement.Reasons), speedMissingLabels(loc, raw.Columns)
						})
						emitIf(sm.missing != "", func() { warnLine(trf("speed.result.sample_missing", "index", i+1, "detail", sm.missing), true) })
						emitIf(sm.reason != "", func() { warnLine(trf("speed.result.sample_reason", "index", i+1, "reason", sm.reason), true) })
					}
				})
			}
			sLbl, fLbl := tr("speed.table.samples_label"), tr("speed.result.samples_fold")
			emitIf(r.summary != nil, func() { design.Fold(fLbl, func() { speedTable(&w.samples, sLbl, nil, r.samples) }) })
		}
	}, fillMin0, st.MinHeight(260), st.Gap(rel.Section), sizeHeightTransition()).Key("speed-result-body-" + r.id)
}
func historyStatusKind(s string) bmKind { return cmp.Or(historyStatusKinds[s], lbSNeut) }
func (s *viewState) canResumeHistoryRun(r bmRun) bool {
	return r.BatchId != nil && r.Resumable && !s.denied[r.Path]
}
func historyModel(r bmRun) string {
	return bmTextPtr(r.ModelName, l10n.TR("dashboard.history.model_unrecorded"))
}
func historyBundleDisplay(r bmRun) string             { return bmTextPtr(r.Bundle, "—") }
func (s *viewState) openHistoryRunDetail(path string) { s.historyDetailPath = path }
func historyStarted(r bmRun) string {
	ts := bmTextPtr(r.StartedAt, "")
	return pick(ts != "", formatTimestamp(ts), "—")
}
func (s *viewState) createReportFromPaths(paths []string) {
	if len(paths) > 0 {
		const tid = "create-report-toast"
		loc := design.ContextLocale()
		s.enqueueProgressToast(tid, tr("reports.toast.creating"))
		s.workAs("create-report", func() (string, *bmErr) {
			if rep, e := s.service.CreateManualReport(core.CreateReportRequest{RunPaths: paths}); e != nil {
				fail := l10n.T(loc, "reports.toast.create_failed")
				s.updateView(func() { s.failProgressToast(tid, fail) })
				return "", e
			} else {
				id, ok, vw := rep.ReportId, l10n.T(loc, "common.report_ready"), l10n.T(loc, "common.action.view_report")
				s.updateView(func() { s.lastManualReportID = id; s.resolveProgressToast(tid, ok, vw, func() { s.openReport(id) }) })
				return "", nil
			}
		})
	}
}
func (s *viewState) historyView() {
	runs, q, flt, lookup := s.historyRuns(), lbLow(s.historyQuery), s.historyStatusFilter, s.buildSweepRunLookup()
	filtered := runs
	if q != "" || flt != "" {
		filtered = retainSlice(runs, func(r bmRun) bool {
			done, sid := bmRunDone(r.Status), lookup.sweepIDForRun(r)
			return !((flt == "complete" && !done) || (flt == "incomplete" && done) || (flt == "resumable" && !s.canResumeHistoryRun(r))) &&
				(q == "" || strings.Contains(strings.ToLower(strings.Join([]string{r.RunId, emptyText(r.ModelName), emptyText(r.Bundle), emptyText(r.Engine), emptyText(r.Backend), core.ComputeBackendLabel(emptyText(r.Backend)), emptyText(r.BatchId), pick(sid != "", "sweep "+l10n.TR("sweep.history.badge")+" "+sid, "")}, " ")), q))
		})
	}
	newLbl, fltLbl, opts := tr("benchmarks.action.new"), tr("dashboard.history.filter_label"), trNativeOpts(false, "", "dashboard.history.filter.all", "complete", "common.state.complete", "incomplete", "common.state.incomplete", "resumable", "dashboard.history.badge_resumable")
	filterableTable(filterableTableOptions{
		SearchPlaceholder: tr("dashboard.history.search_placeholder"), Query: &s.historyQuery,
		Filters: func() { segmentedControl(fltLbl, &s.historyStatusFilter, opts) },
		Actions: func() {
			ui.Spacer()
			refreshIconButton(tr("dashboard.history.refresh"), s.refreshing).Disabled(s.busy).OnClick(s.lbN(s.refreshAction))
			outlineIconButton(remixicon.Plus, tr("reports.action.create_from_history")).Disabled(len(runs) == 0).OnClick(s.lbN(func() { s.reportDialogOpen, s.reportDiscardConfirm = true, false }))
		},
		HasActiveFilters: flt != "", OnClearFilters: s.lbN(func() { s.historyQuery, s.historyStatusFilter = "", "" }),
		TotalCount: len(runs), FilteredCount: len(filtered), EmptyTitle: tr("dashboard.history.empty_title"), EmptyDescription: tr("dashboard.history.empty_desc"),
		EmptyAction: pick(!s.environmentMissing() && !s.roundWorkActive(), func() { primaryButton(newLbl).OnClick(s.lbN(s.newBenchmark)) }, (func())(nil)),
		Table: func() {
			c, t, loc := ui.Current(), lbTok(), design.ContextLocale()
			rem, openedSweep, tblLbl, resLbl := c.Theme().Rem, false, tr("dashboard.history.table_label"), tr("dashboard.history.badge_resumable")
			availW := estimatedContentWidth()
			// Progressively omit least-important columns as the page narrows so nothing is cut in half.
			type histCol struct {
				id  int
				col ui.TableColumn
			}
			var activeCols []histCol
			switch {
			case availW >= 920:
				activeCols = []histCol{
					{0, ui.TableColumn{Title: tr("common.model"), MinWidth: rem(20)}},
					{1, ui.TableColumn{Title: tr("common.task_set"), Width: rem(9.5), MinWidth: rem(8.5)}},
					{2, ui.TableColumn{Title: tr("common.status"), Width: rem(10.5), MinWidth: rem(9)}},
					{3, numericColumnOf(ui.TableColumn{Title: tr("common.metric.score"), Width: rem(10.5), MinWidth: rem(9.5)})},
					{4, numericColumnOf(ui.TableColumn{Title: tr("dashboard.history.col_started"), Width: rem(13.5), MinWidth: rem(12)})},
				}
			case availW >= 720:
				activeCols = []histCol{
					{0, ui.TableColumn{Title: tr("common.model"), MinWidth: rem(19)}},
					{1, ui.TableColumn{Title: tr("common.task_set"), Width: rem(9), MinWidth: rem(8)}},
					{2, ui.TableColumn{Title: tr("common.status"), Width: rem(10.5), MinWidth: rem(9)}},
					{3, numericColumnOf(ui.TableColumn{Title: tr("common.metric.score"), Width: rem(11.5), MinWidth: rem(10)})},
				}
			case availW >= 550:
				activeCols = []histCol{
					{0, ui.TableColumn{Title: tr("common.model"), MinWidth: rem(16)}},
					{2, ui.TableColumn{Title: tr("common.status"), Width: rem(10.5), MinWidth: rem(9)}},
					{3, numericColumnOf(ui.TableColumn{Title: tr("common.metric.score"), Width: rem(11.5), MinWidth: rem(10)})},
				}
			default:
				activeCols = []histCol{
					{0, ui.TableColumn{Title: tr("common.model"), MinWidth: rem(11)}},
					{2, ui.TableColumn{Title: tr("common.status"), Width: rem(9.5), MinWidth: rem(8.5)}},
				}
			}
			cols := make([]ui.TableColumn, len(activeCols))
			for i, ac := range activeCols {
				cols[i] = ac.col
			}
			if s.historyDetailPath != "" {
				s.historyTable.selectedKey = s.historyDetailPath
			}
			selectableTable(&s.historyTable, func(i int) any { return filtered[i].Path }, func(i int) string { return filtered[i].RunId })
			lastIdx := len(activeCols) - 1
			pageTable(&s.historyTable, tblLbl, cols, len(filtered), func(row, col int) {
				r, colID, isLast := filtered[row], activeCols[col].id, col == lastIdx
				switch colID {
				case 0:
					mdl := historyModel(r)
					hCenter(t.Space.Rel.Tight, func() {
						modelIconBox(s.modelIconHint(mdl), 22, t.Radius.XS)
						tipTrunc(lbT(mdl, st.FontWeight(st.Bold), lb1Line, st.Grow(1), lbMin0).TruncateMiddle(), mdl, t.Type.Body, true)
						computeBackendBadge(emptyText(r.Backend))
					}).Style(fillMin0)
				case 1:
					disp := historyBundleDisplay(r)
					el := lbT(disp, lbMin0, lb1Line).TruncateMiddle()
					emitIf(disp != "—", func() { tipTrunc(el, disp, t.Type.Body, false) })
				case 2:
					lbRow(func() {
						stLbl := stateLabelFor(loc, r.Status)
						if bmRunDone(r.Status) {
							capTxt(stLbl, t.Color.Success.Fg, lb1Line).Label(stLbl)
						} else {
							smBadge(stLbl, historyStatusKind(r.Status), badgeSoft)
						}
						sid := lookup.sweepIDForRun(r)
						swClick := s.lbN(func() { openedSweep = true; s.openSweepFromHistory(sid, true) })
						emitIf(sid != "", func() { sweepHistoryBadge("history-sweep-"+r.Path, swClick) })
						emitIf(s.canResumeHistoryRun(r), func() { lbSoft(resLbl, lbSWarn) })
						emitIf(isLast, func() { ui.Spacer(); svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary) })
					}, fillMin0, st.Align(st.Center), st.Gap(t.Space.Rel.Atomic), st.Overflow(st.ClipX))
				case 3:
					sc := runScore(r)
					if isLast {
						lbRow(func() {
							tipTrunc(lbT(sc, lbTnum, st.Shrink(1), lbMin0, lb1Line), sc, t.Type.Body, false)
							svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary)
						}, fillMin0, st.Align(st.Center), st.Justify(st.End), st.Gap(t.Space.Rel.Atomic))
					} else {
						tipTrunc(lbT(sc, lbTnum, lbMin0, lb1Line), sc, t.Type.Body, false)
					}
				case 4:
					fullTS, tsRow := historyStarted(r), ui.Row().Style(fillMin0, st.Align(st.Center), st.Justify(st.End), st.Gap(t.Space.Rel.Atomic))
					shown := compactTimestamp(fullTS, t.Type.Caption, max(60, containerWidth(tsRow, rem(12.5))-14-t.Space.Rel.Atomic))
					tsRow.Children(func() {
						el := capTxt(shown, t.Color.FgSecondary, lbTnum, st.Shrink(1), lbMin0, lb1Line)
						emitIf(fullTS != "—", func() { design.TooltipIfTruncated(el, shown, fullTS, t.Type.Caption, false) })
						svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary)
					})
				}
			}).Key("history-table").Style(st.MaxHeight(c.Theme().Space(10)*10 + c.Theme().Space(9))).Label(tblLbl)
			if idx := selectedRow(&s.historyTable, len(filtered)); !openedSweep && s.openedSweepID() == "" && (s.historyTable.clicked || s.historyTable.submitted) && idx >= 0 {
				s.openHistoryRunDetail(filtered[idx].Path)
			}
		},
	})
	s.renderHistoryMetadataFooter()
}
func (s *viewState) historyRunDrawer() {
	if idx := pick(s.historyDetailPath == "", -1, lbIdx(s.historyRuns(), func(r bmRun) bool { return r.Path == s.historyDetailPath })); idx < 0 {
		s.historyDetailPath = ""
	} else {
		run, open := s.historyRuns()[idx], pageWindowState(historyRunDrawerOpenKey{}, func() bool { return true })
		emitIf(open == nil, func() { open = new(bool) })
		*open = true
		tp, sweepID, sweepAmbig := cleanMatchPath(run.Path), "", false
		sweepID, sweepAmbig = s.sweepAttributionForRun(run)
		footer := func() {
			ri := lbIdx(s.reports, func(rep core.ReportSummary) bool {
				return !rep.Unreadable && ((run.RunId != "" && slices.Contains(rep.RunIds, run.RunId)) || (tp != "" && lbAny(rep.RunPaths, func(rp *string) bool { return cleanMatchPath(emptyText(rp)) == tp })))
			})
			hasR, repID := ri >= 0, ""
			emitIf(hasR, func() { repID = s.reports[ri].ReportId })
			act := pick(hasR, func() { s.openReport(repID) }, func() { s.createReportFromPaths([]string{run.Path}) })
			leadingIconButton(lbBPrim, pick(hasR, remixicon.Eye, remixicon.FileText), tr(pick(hasR, "common.action.view_report", "reports.dialog.create"))).Disabled(!hasR && (s.busy || s.actionBusy("create-report"))).OnClick(s.lbN(func() { s.historyDetailPath = ""; act() }))
		}
		headerTools := func() {
			loc, tools, tips := design.ContextLocale(), []moreMenuItem(nil), []string(nil)
			add := func(ic func() *ui.SVG, lbl, tip string, dis bool, click func()) {
				tools, tips = append(tools, moreMenuItem{Label: lbl, Icon: ic, Disabled: dis, OnClick: click}), append(tips, cmp.Or(tip, lbl))
			}
			if !s.remoteView() && lbTrim(run.Path) != "" {
				add(remixicon.FolderOpen, tr("models.card.open_dir_action"), "", false, func() {
					err := openLogPathFunc(run.Path)
					emitIf(err != nil, func() { s.failure, s.failurePage = &bmErr{Code: "io_error", Message: err.Error()}, s.selected })
				})
			}
			if canRes := s.canResumeHistoryRun(run); canRes || (run.BatchId != nil && !bmRunDone(run.Status)) {
				add(remixicon.Play, tr("dashboard.history.resume_button"), pick(canRes, "", tr("dashboard.history.not_resumable")), !canRes || s.busy, pick(canRes, func() {
					s.historyDetailPath, s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = "", &run, false, "", ""
				}, (func())(nil)))
			}
			blk := pick(s.environmentMissing(), l10n.T(loc, "shell.nav.new_task_hint.env_missing"), pick(s.roundWorkActive(), l10n.T(loc, "shell.nav.new_task_hint.round_active"), ""))
			add(remixicon.RotateCw, tr("dashboard.history.rerun_same"), blk, blk != "", func() {
				s.historyDetailPath = ""
				eng, mod := s.resolveHistoryRerunSelection(run)
				wantB := bmTextPtr(run.Bundle, "")
				s.newBenchmarkWithSelection(eng, mod)
				emitIf(wantB != "" && s.progress != nil && lbAny(s.progress.Bundles, func(b inferyard.BundleProgress) bool { return b.Bundle == wantB }), func() { s.selectedBundles = map[string]bool{wantB: true} })
			})
			if ti := lbIdx(s.tasks, func(tk bmTask) bool { return tp != "" && cleanMatchPath(emptyText(tk.RunPath)) == tp }); ti >= 0 {
				tid := s.tasks[ti].TaskId
				add(remixicon.Info, tr("dashboard.history.live_detail"), "", false, func() { s.historyDetailPath, s.selected = "", "benchmarks"; s.selectTask(tid) })
			}
			if sweepID != "" {
				add(remixicon.SlidersHorizontal, tr("sweep.history.open_batch"), "", false, func() { s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory) })
			}
			inlineN := pick(len(tools) <= 3, len(tools), 2)
			for i, t := range tools[:inlineN] {
				tip, disFn, clk := tips[i], func() ui.Element { return outlineIconButton(t.Icon, "").Label(t.Label).Disabled(true) }, s.lbN(func() { emitIf(t.OnClick != nil, t.OnClick) })
				lbDo(t.Disabled, func() { iconButtonWithTooltip(tip, disFn) }, func() { outlineIconButton(t.Icon, tip).Label(t.Label).OnClick(clk) })
			}
			emitIf(inlineN < len(tools), func() { moreMenuButton(moreMenuOptions{ID: "history-drawer-more-" + run.Path, Items: tools[inlineN:]}) })
		}
		drawer(open, drawerOptions{Label: tr("shell.page.run_detail"), Title: historyModel(run), ID: run.RunId, CopyableID: true, ScrollKey: "history-drawer-scroll-" + run.Path, Width: currentTheme().Space(138), GuardClose: true, OnCloseAttempt: s.lbN(func() { s.historyDetailPath = "" }), HeaderTools: headerTools, Footer: footer}, func(panel ui.Element) {
			panel.Key("history-run-drawer")
			t, loc, stacked := lbTok(), design.ContextLocale(), contentColumns(180, 2) == 1
			sealedLbl, openSw := tr(pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed")), s.lbN(func() { s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory) })
			hWrapCenter(t.Space.Rel.Atomic, func() {
				stLbl := stateLabelFor(loc, run.Status)
				if bmRunDone(run.Status) {
					capTxt(stLbl, t.Color.Success.Fg, lb1Line).Label(stLbl)
				} else {
					smBadge(stLbl, historyStatusKind(run.Status), badgeSoft)
				}
				lbSoft(sealedLbl, pick(run.Sealed, lbSInfo, lbSWarn))
				emitIf(sweepID != "", func() { sweepHistoryBadge("history-drawer-sweep-"+run.Path, openSw) })
			})
			well := pick(stacked, func() ui.Element { return ui.Column().Style(fillMin0, st.Gap(t.Space.Rel.Group)) }, func() ui.Element { return ui.Row().Style(fillMin0, st.Align(st.Stretch), st.Gap(t.Space.Rel.Group)) })()
			well.Children(func() {
				for _, m := range [2][2]string{{tr("common.metric.score"), runScore(run)}, {tr("common.duration"), runDuration(run)}} {
					lbCol(func() {
						tipTrunc(capTxt(m[0], t.Color.FgTertiary, lbMin0, lb1Line), m[0], t.Type.Caption, false)
						tipTrunc(lbT(m[1], st.FontWeight(st.Bold), st.FontSize(t.Type.Metric), lbTnum, st.TextColor(pick(m[1] == "—", t.Color.FgTertiary, t.Color.FgPrimary)), lbMin0, lb1Line).Selectable(), m[1], t.Type.Metric, true)
					}, lbMin0, st.Gap(t.Space.Rel.Atomic), st.Padding(t.Space.Inset.NestedY, 0), pick(stacked, lbFill, st.Of(st.Grow(1), st.Basis(0))))
				}
			})
			s.renderRunCommunityShare(well, run)
			comp, engLbl, fin, sr, modeVal, modeTip := bmTextPtr(run.Completeness, ""), bmTextPtr(run.Engine, ""), bmTextPtr(run.FinishedAt, ""), bmTextPtr(run.StopReason, ""), tr("dashboard.history.mode_standalone"), ""
			if sweepID != "" {
				modeVal, modeTip = trf("sweep.history.mode", "id", truncateCodeGroups(sweepID, 1, 1)), sweepID
			} else if bi := lbIdx(s.history.Batches, func(b core.BatchSummary) bool { return lbAny(b.Runs, func(r bmRun) bool { return r.Path == run.Path }) }); bi >= 0 {
				modeVal = trf("dashboard.history.batch_header", "id", s.history.Batches[bi].BatchId, "status", aggregateStatus(s.history.Batches[bi].Runs))
			} else if lbPtr(run.BatchId) != "" {
				modeVal = *run.BatchId
			} else if sweepAmbig || s.sweepsError != nil || s.sweepsPartial {
				modeVal = tr(pick(sweepAmbig, "sweep.history.mode_ambiguous", "sweep.history.mode_unknown"))
			}
			modeNode := func() {
				design.TooltipIfTruncated(bodyTxt(modeVal, t.Color.FgPrimary, st.FontWeight(500), lbMin0).Selectable(), modeVal, modeTip, t.Type.Body, false)
			}
			items := []factGridItem{{Label: tr("common.task_set"), Value: historyBundleDisplay(run)}, {Label: tr("common.engine"), Value: cmp.Or(engLbl, "—"), Subtext: core.ComputeBackendLabel(emptyText(run.Backend)), Leading: pick(engLbl != "", func() { renderBrandEngineIcon(s.engineIconHint(engLbl), 14, t.Color.FgSecondary) }, (func())(nil))}, {Label: tr("dashboard.history.mode_label"), Value: modeVal, ValueNode: pick(modeTip != "", modeNode, (func())(nil))}, {Label: tr("dashboard.history.evidence_label"), Value: sealedLbl + pick(comp != "" && comp != run.Status, " · "+stateLabelFor(loc, comp), "")}, {Label: tr("dashboard.history.col_started"), Value: historyStarted(run), Monospace: true}}
			items = lbPush(lbPush(items, fin != "", factGridItem{Label: tr("dashboard.history.col_finished"), Value: formatTimestamp(fin), Monospace: true}), sr != "", factGridItem{Label: tr("common.stop_reason"), Value: stopReasonLabelFor(sr)})
			factGrid(append(items, factGridItem{Label: tr("dashboard.history.run_path_label"), Value: run.Path, FullWidth: true, SingleLine: true, Copyable: true}), factGridOptions{MaxCols: 3, MinColWidth: 140})
		})
	}
}
