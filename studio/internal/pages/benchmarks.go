package pages

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	benchmarksTabTasks = iota
	benchmarksTabHistory
)

func staggerReveal(revealKey, listKey, title string, show bool, fn func(*design.StaggerList)) {
	collapseReveal(revealKey, show, 0, func() { section(title, func() { staggerColumn(listKey, design.TokensOf().Space.Rel.Group, fn) }) })
}
func (s *viewState) openBenchmarksFlow() { s.benchFlowOpen = true; s.navigateTo("benchmarks", "") }
func (s *viewState) benchmarksView() {
	if !s.remoteView() && s.newTaskPending {
		s.dashboardView()
		return
	}
	if !s.benchFlowOpen && s.openedSweepID() != "" {
		s.sweepResultView()
		return
	}
	if !s.remoteView() {
		defer func() { s.historyRunDrawer(); s.reportSourcesDialog() }()
	}
	if s.benchFlowOpen && (s.remoteView() || !s.environmentMissing()) {
		if s.remoteView() {
			s.remoteBenchmarkFlowView()
		} else {
			s.dashboardView()
		}
		return
	}
	s.benchmarksListView()
}
func (s *viewState) benchmarksListView() {
	t, isRemote, node := design.TokensOf(), s.remoteView(), s.activeNode()
	emitIf(isRemote || s.benchmarksTab < benchmarksTabTasks || s.benchmarksTab > benchmarksTabHistory, func() { s.benchmarksTab = benchmarksTabTasks })
	collapseReveal("benchmarks-remote-offline-"+node.Record.NodeID, isRemote && !node.Online, 0, func() { s.libraryRemoteOfflineStrip(node) })
	if isRemote {
		s.benchmarksTasksTabView()
		return
	}
	vStack(t.Space.Rel.Section, func() {
		s.pageUnderlineTabs(&s.benchmarksTab, tr("benchmarks.tab.tasks"), tr("reports.tab.history"))
		emitIf(s.benchmarksTab != benchmarksTabHistory, func() { s.historyFromFlow = false })
		design.TabPanel("benchmarks", s.benchmarksTab, t.Space.Rel.Section, func() {
			if s.benchmarksTab == benchmarksTabHistory {
				vStack(t.Space.Rel.Tight, func() { errorView(s.historyError); errorView(s.sweepsError); s.historyView() })
			} else {
				s.benchmarksTasksTabView()
			}
		})
	}).Key("benchmarks-tabs")
}
func (s *viewState) benchmarksTasksTabView() {
	t, isRemote, tasks := design.TokensOf(), s.remoteView(), s.activeBenchmarkTasks()
	if !isRemote {
		if cur := s.localSpeedCurrent(); cur != nil && cur.active() && !slices.ContainsFunc(s.tasks, func(rt core.RunTask) bool { return rt.TaskId == cur.id }) {
			tasks = append(slices.Clone(tasks), cur.toRunTask())
		}
		errorView(s.sweepsError)
	}
	lookup := s.buildSweepRunLookup()
	addTask := func(items *design.StaggerList, task core.RunTask) {
		items.Item("task-"+task.TaskId, func() { s.renderBenchmarkTaskRowWithLookup(task, lookup) })
	}
	section(tr("benchmarks.group.running"), func() {
		staggerColumn("benchmarks-running-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			found, absorbed := s.renderRunningSweeps(items, tasks, lookup)
			for _, task := range tasks {
				emitIf(!terminal(task.State) && !task.Queued && task.State != "queued" && !absorbed[task.TaskId], func() { found = true; addTask(items, task) })
			}
			if !found && !isRemote && s.localSpeedCurrent() == nil && (s.binding || (s.task.stage != "" && s.task.stage != "done" && !slices.ContainsFunc(s.tasks, func(rt core.RunTask) bool { return !terminal(rt.State) }))) {
				found = true
				items.Item("active-flow", func() {
					compactListRowCard("bench-active-flow", func(iconR float32) listRowOptions {
						return listRowOptions{
							Leading: func() { engineIconBox(s.engineIconHint(s.engine), 32, iconR) },
							Title:   cmp.Or(s.model, tr("dashboard.title")), Subtitle: joinParts(appendNonEmpty(nil, s.engine, tr("benchmarks.badge.active_flow"))),
							MiddleTruncate: true, OnClick: s.flagClick(&s.benchFlowOpen, true),
							Trailing: func() {
								computeBackendBadge(s.engineComputeBackendByName(s.engine))
								smBadge(tr("benchmarks.badge.active_flow"), design.StateActive, badgeDot)
							},
						}
					}, nil)
				})
			}
			emitIf(!found, func() {
				items.Item("running-empty", func() {
					sunkenBar(t.Space.Rel.Tight, func() {
						svgGlyph(remixicon.Play, 14, t.Color.FgTertiary)
						secondaryCaption(tr("benchmarks.group.running_empty"))
					})
				})
			})
		})
	})
	interrupted := retainSlice(s.sweeps, func(rec core.SweepRecord) bool {
		return rec.State == core.SweepStateInterrupted && s.sweepOnActiveNode(rec)
	})
	staggerReveal("benchmarks-interrupted-section", "benchmarks-interrupted-list", tr("sweep.list.interrupted_group"), len(interrupted) > 0, func(items *design.StaggerList) {
		for _, rec := range interrupted {
			items.Item("sweep-int-"+rec.ID, func() { s.renderSweepListRow(rec) })
		}
	})
	queued := retainSlice(tasks, func(task core.RunTask) bool { return !terminal(task.State) && (task.Queued || task.State == "queued") })
	staggerReveal("benchmarks-queued-section", "benchmarks-queued-list", tr("common.task.queued"), len(queued) > 0, func(items *design.StaggerList) {
		for _, task := range queued {
			addTask(items, task)
		}
	})
	s.renderBenchmarkRecentSection(isRemote, tasks, lookup)
}
func (s *viewState) speedCurrentFor(nodeID string) *speedTask {
	if s != nil && s.speed != nil && s.speed.current != nil && s.speed.current.nodeID == nodeID {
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
func (s *viewState) effectiveLiveTask(task core.RunTask) core.RunTask {
	if !terminal(task.State) && !task.Queued && task.State == "starting" && task.PreparationStage == "" {
		prog := s.activeTaskProgress(task)
		emitIf(prog != nil && (prog.Done > 0 || prog.CurrentCaseId != nil), func() { task.State = "running" })
	}
	return task
}
func (s *viewState) renderBenchmarkTaskRowWithLookup(task core.RunTask, lookup sweepRunLookup) {
	t := design.TokensOf()
	task = s.effectiveLiveTask(lookup.enrichTaskForDisplay(task))
	title, engName := benchmarkTaskTitle(task), strings.TrimSpace(task.EngineName)
	emitIf(task.ContextSpeed != nil && task.ContextSpeed.Engine != "", func() { engName = task.ContextSpeed.Engine })
	subSig, sub := s.benchmarkTaskSubtitleLive(task)
	isLive := !terminal(task.State) && !task.Queued && task.State != "queued"
	iconEng, liveProgress := cmp.Or(engName, strings.TrimSpace(task.EngineFamily), pick(isLive && !s.remoteView(), s.engine, "")), -1.0
	if isLive {
		if task.ContextSpeed != nil && task.ContextSpeed.Stage == "measuring" {
			liveProgress = float64(task.ContextSpeed.Completed) / 5
		} else if prog := s.activeTaskProgress(task); prog != nil && prog.Total != nil && *prog.Total > 0 && (prog.Done > 0 || prog.CurrentCaseId != nil) {
			liveProgress = progressValue(prog.Done, prog.Total)
		}
	}
	sweepID, openedSweep := lookup.sweepIDForTask(task), false
	compactListRowCard("bench-task-"+task.TaskId, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() { engineIconBox(s.engineIconHint(iconEng), 32, iconR) },
			Title:   title, Subtitle: sub, SubtitleSignal: subSig, MiddleTruncate: true,
			Trailing: func() {
				be := pick(task.Backend == "" && engName != "" && (!s.remoteView() || task.Kind == "context_speed"), s.engineComputeBackendByName(engName), task.Backend)
				emitIf(core.ComputeBackendLabel(be) != "", func() { siblingSlot("bench-task-backend-"+task.TaskId, func() { computeBackendBadge(be) }) })
				emitIf(sweepID != "", func() {
					siblingSlot("bench-task-sweep-wrap-"+task.TaskId, func() {
						sweepHistoryBadge("bench-task-sweep-"+task.TaskId, s.withNotify(func() { openedSweep = true; s.openSweepFromHistory(sweepID, false) }))
					})
				})
				collapseExclusivityBadge("bench-task-excl-"+task.TaskId, task.Exclusivity)
				siblingSlot("bench-task-status-"+task.TaskId, func() {
					smBadge(taskLabelFor(design.ContextLocale(), task), runTaskStateKind(task), badgeDot).Style(style.MinWidth(taskStatusBadgeMinWidth()))
				})
			},
			OnClick: s.withNotify(func() {
				if openedSweep || (!s.remoteView() && s.openedSweepID() != "") {
					return
				}
				if task.Kind != "context_speed" {
					s.selectTask(task.TaskId)
					return
				}
				if terminal(task.State) {
					if s.remoteView() {
						s.openRemoteSpeed(s.activeNodeID(), task)
					} else {
						s.openSpeed(task.TaskId)
					}
					return
				}
				w := s.ensureSpeedWorkspace()
				emitIf(w.current == nil || w.current.id != task.TaskId, func() {
					cur := speedFromTask(task)
					cur.nodeID = pick(s.remoteView(), s.activeNodeID(), "")
					w.current = cur
				})
				s.benchFlowOpen = true
			}),
		}
	}, func(_ float32) {
		collapseReveal("bench-task-progress-"+task.TaskId, isLive, 0, func() {
			ui.Box().Style(style.Width(style.Fill), style.Padding(0, t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.NestedX)).Children(func() { progressBar(liveProgress, title).Style(style.Height(4)) })
		})
	})
}
func (s *viewState) benchmarkLivePrefix(task core.RunTask) []string {
	if task.ContextSpeed != nil && task.ContextSpeed.Stage == "measuring" {
		return []string{trf("speed.task.completed_count", "completed", task.ContextSpeed.Completed)}
	}
	if prog := s.activeTaskProgress(task); prog != nil && prog.Total != nil && *prog.Total > 0 {
		return []string{trf("dashboard.run.cases_progress", "done", prog.Done, "total", *prog.Total)}
	}
	return nil
}
func benchmarkElapsedSignal(prefix []string, task core.RunTask) (*ui.Signal[string], string) {
	if task.State != "cancelling" {
		loc := design.ContextLocale()
		if sig, initial := liveElapsedSignal(safeCurrentContext(), emptyText(task.StartedAt), func(elapsed time.Duration) string {
			return strings.Join(append(slices.Clone(prefix), l10n.Tf(loc, "common.elapsed.running", "duration", formatElapsedDurationFor(loc, elapsed))), " · ")
		}, nil); sig != nil || initial != "" {
			return sig, initial
		}
	}
	if ts := emptyText(task.StartedAt); ts != "" {
		prefix = append(prefix, formatTimestamp(ts))
	}
	return nil, strings.Join(prefix, " · ")
}
func (s *viewState) benchmarkLiveProgressSignal(task core.RunTask) (*ui.Signal[string], string) {
	return benchmarkElapsedSignal(s.benchmarkLivePrefix(task), task)
}
func (s *viewState) benchmarkTaskSubtitleLive(task core.RunTask) (*ui.Signal[string], string) {
	eng := strings.TrimSpace(task.EngineName)
	if sp := task.ContextSpeed; task.Kind == "context_speed" && sp != nil {
		eng = cmp.Or(strings.TrimSpace(sp.DisplayEngine), strings.TrimSpace(sp.Engine))
	}
	parts := appendNonEmpty(nil, eng)
	if terminal(task.State) || task.Queued || task.State == "queued" {
		ts := pick(terminal(task.State), cmp.Or(emptyText(task.FinishedAt), emptyText(task.StartedAt), task.CreatedAt), cmp.Or(emptyText(task.StartedAt), task.CreatedAt))
		emitIf(ts != "", func() { parts = append(parts, formatTimestamp(ts)) })
		return nil, cmp.Or(strings.Join(parts, " · "), taskLabelFor(design.ContextLocale(), task))
	}
	sig, text := benchmarkElapsedSignal(append(parts, s.benchmarkLivePrefix(task)...), task)
	return sig, pick(sig == nil && text == "", taskLabelFor(design.ContextLocale(), task), text)
}
func reportAlreadyListed(rep core.ReportSummary, seen map[string]bool) bool {
	return (rep.ReportId != "" && seen[rep.ReportId]) || slices.ContainsFunc(rep.RunSummaries, func(run core.ReportListRun) bool {
		if strings.TrimSpace(run.RunID) == "" {
			return false
		}
		if seen[run.RunID] {
			return true
		}
		for k := range seen {
			if strings.Contains(k, run.RunID) {
				return true
			}
		}
		return false
	})
}
func taskStatusBadgeMinWidth() float32 {
	loc, labels := design.ContextLocale(), make([]string, 0, 15)
	for _, st := range []string{"starting", "running", "cancelling", "done", "failed", "cancelled", "queued"} {
		labels = append(labels, stateLabelFor(loc, st))
	}
	for _, k := range []string{"queued", "exit.complete", "exit.blocked", "exit.incomplete", "exit.tool_error", "prep.switching_service", "prep.starting_engine", "prep.binding"} {
		labels = append(labels, l10n.T(loc, "common.task."+k))
	}
	return min(dotBadgeMinWidth(currentTheme().Rem(.86), 12+design.TokensOf().Space.Rel.Atomic, labels...), float32(168)*fontScaleFactor())
}
func sweepStateBadgeMinWidth() float32 {
	return dotBadgeMinWidth(currentTheme().Rem(.86), 12+design.TokensOf().Space.Rel.Atomic, sweepStateLabelFor(core.SweepStateRunning), sweepStateLabelFor(core.SweepStateCompleted), sweepStateLabelFor(core.SweepStateInterrupted), sweepStateLabelFor(core.SweepStateCancelled), sweepStateLabelFor("preparing"))
}

// --- Context Speed ---

type speedStage uint8

const (
	speedPreparing speedStage = iota
	speedBinding
	speedPlanning
	speedMeasuring
	speedReading
	speedDone
	speedCancelling
	speedCancelled
	speedFailed
	speedPartial
	speedQueued
)

type speedSample struct {
	context, prompt          *int
	seconds, prefill, decode *float64
	reason, missing          string
}
type speedTask struct {
	nodeID, selectionModel, selectionEngine, id, model, engine, backend, startedAt, reason string
	result                                                                                 *inferyard.ContextSpeedResult
	completed, context, stoppedPhase                                                       int
	budget                                                                                 float64
	stage                                                                                  speedStage
	samples                                                                                []speedSample
	summary                                                                                *speedSample
	apiErr                                                                                 *core.ApiError
}

var (
	speedStageKeys      = [...]string{"speed.stage.preparing", "common.stage.bind", "speed.stage.planning", "speed.stage.measuring", "speed.stage.reading", "speed.stage.done", "speed.stage.cancelling", "common.state.cancelled", "common.state.incomplete", "speed.stage.partial", "speed.stage.queued"}
	speedStageWireNames = [...]string{"preparing", "binding", "planning", "measuring", "reading", "done", "cancelling", "cancelled", "failed", "partial", "queued"}
	speedRunStates      = [...]string{"starting", "starting", "starting", "running", "running", "done", "cancelling", "cancelled", "failed", "done", "starting"}
	speedPhaseIdx       = [...]int{0, 1, 2, 3, 4, 5, 3, 3, 3, 5, 0}
	speedStageKinds     = [...]design.StateKind{design.StateActive, design.StateActive, design.StateActive, design.StateActive, design.StateActive, design.StateSuccess, design.StateWarning, design.StateWarning, design.StateDanger, design.StateWarning, design.StateNeutral}
)

func (r *speedTask) active() bool {
	return r.stage <= speedReading || r.stage == speedCancelling || r.stage == speedQueued
}
func (r *speedTask) label() string { return l10n.TR(speedStageKeys[r.stage]) }
func speedBadgeKind(st speedStage) design.StateKind {
	return pick(st == speedCancelling, design.StateActive, speedStageKinds[st])
}
func (r *speedTask) toRunTask() core.RunTask {
	var startedAt *string
	emitIf(r.startedAt != "", func() { s := r.startedAt; startedAt = &s })
	state, wire := "running", ""
	emitIf(int(r.stage) < len(speedStageWireNames), func() { state, wire = speedRunStates[r.stage], speedStageWireNames[r.stage] })
	return core.RunTask{
		TaskId: r.id, Kind: "context_speed", State: state, Queued: r.stage == speedQueued, Backend: r.backend, StartedAt: startedAt,
		ContextSpeed: &core.ContextSpeedTask{Model: r.model, Engine: r.engine, Context: r.context, Stage: wire, Completed: r.completed},
	}
}
func (r *speedTask) validCount() int {
	if r.result != nil {
		return r.result.Measurement.ValidCount
	}
	return len(retainSlice(r.samples, func(v speedSample) bool {
		return v.prompt != nil && v.seconds != nil && v.prefill != nil && v.decode != nil && v.reason == ""
	}))
}

type speedWorkspace struct {
	selected, sweep, reading      bool
	typeTab, typeTabSeen, context int
	readSeq                       uint64
	current, opened               *speedTask
	history                       []*speedTask
	readError                     string
	readErr                       *core.ApiError
	table, samples, historyTable  pageTableState
}

func (s *viewState) speedTypeSwitch() bool {
	if s.speed == nil {
		return false
	}
	w, want := s.speed, pick(s.speed.sweep, 2, pick(s.speed.selected, 1, 0))
	if w.typeTabSeen != want {
		w.typeTab, w.typeTabSeen = want, want
		emitIf(ui.Current() != nil, func() { ui.Current().Post(notifyActiveView) })
	} else if w.typeTab != w.typeTabSeen {
		w.selected, w.sweep, w.typeTabSeen = w.typeTab == 1, w.typeTab == 2, w.typeTab
	}
	studioUnderlineTabs(&w.typeTab, tr("speed.tab.standard"), tr("common.context_speed"), tr("sweep.tab"))
	return w.selected
}

type speedConfigPanelSpec struct {
	noticeKey, reason   string
	maxCtx              *int64
	stopAction, onStart func()
	busy                bool
}

func (s *viewState) renderSpeedConfigPanel(spec speedConfigPanelSpec) {
	t, w := design.TokensOf(), s.ensureSpeedWorkspace()
	contextSpeedTierField(&w.context, spec.maxCtx)
	sunkenBar(t.Space.Rel.Tight, func() {
		svgGlyph(remixicon.Gauge, 14, t.Color.FgSecondary)
		prettyText(trf("speed.select.spec_summary", "bundle", inferyard.ContextSpeedBundleID, "samples", inferyard.ContextSpeedSamples)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
	})
	collapseReveal(spec.noticeKey, spec.reason != "" || spec.stopAction != nil, 0, func() {
		noticeBanner(noticeBannerOptions{Key: spec.noticeKey + "-notice", Kind: design.StateWarning, Size: bannerCompact, Message: spec.reason, Actions: spec.stopAction, NoTransition: true})
	})
	s.renderBenchmarkProcessInterference(spec.noticeKey+"-process-interference", true)
	cardDivider()
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Align(style.Center)).Children(func() {
		primaryActionButton(tr("speed.action.start"), spec.busy).Disabled(spec.reason != "").OnClick(spec.onStart)
	})
}
func (s *viewState) speedSelection() bool {
	if s.speed == nil || !s.speed.selected {
		return false
	}
	var maxCtx *int64
	if model, ok := s.findModelAsset(s.model); ok {
		maxCtx = model.ContextLength
	}
	reason := s.speedStartBlockReason()
	s.renderSpeedConfigPanel(speedConfigPanelSpec{noticeKey: "speed-select-notice", maxCtx: maxCtx, reason: reason, stopAction: s.speedConfigNoticeAction(reason), onStart: s.withNotify(s.startSpeed)})
	return true
}
func (s *viewState) speedStartBlockReason() string {
	for _, c := range []struct {
		bad bool
		key string
	}{
		{s.localEngine() != nil, "speed.block.local_engine"}, {s.environmentMissing(), "speed.block.env_missing"},
		{!s.preflightReady(), "speed.block.preflight"}, {s.newTaskPending, "speed.block.prev_task"},
		{s.busy, "speed.block.busy"}, {s.running() != nil, "speed.block.running"},
		{s.engine == "", "speed.block.no_engine"}, {s.engineState.State == "orphaned", "speed.block.orphaned"},
		{engineLocked(s.engineState.State) && !s.standaloneRunningForBenchmarkConflict(), "speed.block.engine_locked"},
	} {
		if c.bad {
			return l10n.TR(c.key)
		}
	}
	switch e := s.eligibility(s.engine); e.State {
	case core.EngineCheckEligible:
		if len(s.compatibleModelsForSelectedEngine()) == 0 {
			return l10n.TR("dashboard.candidate.no_compatible_models_hint")
		}
		if s.model == "" {
			return l10n.TR("speed.block.no_model")
		}
		if model, ok := s.findModelAsset(s.model); !ok || !model.Available || !s.compatibleModel(model) {
			return l10n.TR("engine.local.error.format_mismatch")
		} else if model.ContextLength != nil && s.speed != nil && *model.ContextLength < int64(s.speed.context) {
			return l10n.TRf("speed.block.model_context_short", "max", fmt.Sprintf("%g", float64(*model.ContextLength)/1024), "target", s.speed.context/1024)
		}
		return ""
	case core.EngineCheckChecking:
		return l10n.TR("speed.block.checking")
	case core.EngineCheckIneligible:
		return l10n.TRf("speed.block.ineligible", "reason", human(e.Reason))
	default:
		return l10n.TR(pick(e.Reason == "cli_outdated", "speed.block.cli_outdated", "speed.block.unverified"))
	}
}

func (s *viewState) speedTaskView() {
	t, r := design.TokensOf(), s.speed.current
	current := pick((r.stage == speedFailed || r.stage == speedCancelled) && r.stoppedPhase > 0, r.stoppedPhase-1, speedPhaseIdx[r.stage])
	steps, stepCount, stepKind := speedWorkflowSteps(current, r.stage == speedFailed, r)
	stepKind = pick(r.stage == speedCancelled || r.stage == speedPartial, design.StateWarning, stepKind)
	pct := min(100, max(0, r.completed*20))
	barValue := pick(r.stage == speedMeasuring || r.stage == speedDone || r.stage == speedPartial || r.stage == speedFailed || r.stage == speedCancelled, float64(r.completed)/5, -1.0)
	var elapsedSig *ui.Signal[string]
	elapsedStatic := ""
	emitIf(r.stage == speedMeasuring, func() { elapsedSig, elapsedStatic = s.taskElapsedSignal(r.startedAt, "· ") })
	stageKind, labels := speedStageKinds[r.stage], make([]string, len(speedStageKeys))
	for i, k := range speedStageKeys {
		labels[i] = tr(k)
	}
	stageMinW := dotBadgeMinWidth(currentTheme().Rem(.86), 12+t.Space.Rel.Atomic, labels...)
	pipelineCard(design.PipelineCardOptions{
		Key: "speed-task-card", Steps: steps, Current: current, Failed: r.stage == speedFailed,
		RowLabel: tr("speed.task.progress_card"), StepCount: stepCount, StepKind: stepKind,
		Progress: design.WorkflowProgressInfo{
			Active: true, Static: !r.active() || r.stage == speedCancelling, Value: pick(r.stage == speedDone, 1.0, barValue),
			PercentLabel: pick(r.stage == speedMeasuring || r.stage == speedDone || r.stage == speedPartial, fmt.Sprintf("%d%%", pct), ""), AriaLabel: tr("speed.task.progress_bar_label"),
		},
		Header: func() {
			hWrapCenter(t.Space.Rel.Group, func() {
				modelIconBox(s.modelIconHint(r.model), 36, t.Radius.Control)
				vGrow(t.Space.Rel.Atomic, func() {
					hWrapCenter(t.Space.Rel.Tight, func() {
						balancedText(fmt.Sprintf("%s · %s · %s", r.model, r.engine, speedContext(r.context))).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.MinWidth(0))
						computeBackendBadge(s.speedTaskBackend(r))
						smBadge(tr(speedStageKeys[r.stage]), stageKind, badgeDot).Style(style.MinWidth(stageMinW))
					})
					hWrapCenter(t.Space.Rel.Tight, func() {
						captionNum(inferyard.ContextSpeedBundleID + " · " + r.id)
						emitIf(r.budget > 0, func() {
							ui.Row().Key("speed-time-budget-"+r.id).Style(style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.NoShrink(true), collapseTransition()).Children(func() {
								tertiaryCaption("·").Style(style.NoShrink(true), style.SingleLine(true))
								captionNum(trf("speed.task.time_budget", "seconds", fmt.Sprintf("%.0f", r.budget))).Style(style.NoShrink(true), style.SingleLine(true))
							})
						})
					})
				})
				hShrink(t.Space.Rel.Tight, func() {
					inlineBadge(stepCount, stepKind, badgeOptions{Size: design.SizeSM})
					s.dangerIconDestructiveAction(remixicon.Square, destructiveOption{kind: destructiveCancelRun, id: r.id, label: tr("speed.cancel.label"), confirmLabel: tr("speed.cancel.confirm"), prompt: tr("speed.cancel.prompt"), disabled: !r.active() || r.stage == speedCancelling}, s.withNotify(s.cancelSpeed))
				})
			}).Key("speed-target-card")
		},
		Body: func(embedBar bool) {
			hWrapCenter(t.Space.Rel.Tight, func() {
				centeredSlot(14, 14, func() {
					if r.active() && r.stage != speedQueued && r.stage != speedCancelling {
						design.DotLoader(pick(r.stage == speedMeasuring, dots.PatternEqualizer, dots.PatternOrbit), 14, t.Color.Active.Solid, "")
					} else {
						design.StaticStatusDot(t.State.ForKind(stageKind))
					}
				})
				ui.Text(trf("speed.task.completed_count", "completed", r.completed)).Style(style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true))
				ui.Box().Style(style.MinWidth(elapsedPillMinWidth() + tabularSampleWidth("· ", t.Type.Caption, 400))).Children(func() {
					if elapsedSig != nil {
						captionNumSignal(elapsedSig).Style(style.SingleLine(true))
					} else if elapsedStatic != "" {
						captionNum(elapsedStatic).Style(style.SingleLine(true))
					}
				})
				emitIf(embedBar, func() {
					ui.Spacer()
					ui.Row().Style(style.MinWidth(tabularSampleWidth("100%", t.Type.Section, 700)), style.NoShrink(true), style.Justify(style.End)).Children(func() {
						ui.Textf("%d%%", pct).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.FontFeatures("tnum"), style.TextColor(t.State.ForKind(stageKind)), style.SingleLine(true))
					})
				})
			}).Key("speed-elapsed-" + r.id)
			emitIf(embedBar, func() { progressBar(barValue, tr("speed.task.progress_bar_label")) })
			hc, pal := currentPreferences().HighContrast, [3][3]style.Color{{t.Color.Sunken, t.Color.BorderSubtle, t.Color.FgTertiary}, {t.Color.Active.SubtleBg, t.Color.Active.Border, t.Color.Active.Fg}, {t.Color.Success.SubtleBg, t.Color.Success.Border, t.Color.Success.Fg}}
			gridCols(5, t.Space.Rel.Tight).Children(func() {
				for idx := range 5 {
					slotLabel, done, active := fmt.Sprintf("#%d", idx+1), idx < r.completed, idx == r.completed && r.stage == speedMeasuring
					c := pal[pick(done, 2, pick(active, 1, 0))]
					ui.Row().Style(style.Width(style.Fill), centerXY, style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY), style.Radius(t.Radius.Control), style.Background(c[0]), styleIf(hc, border1(c[1]))).Children(func() {
						centeredSlot(14, 14, func() {
							emitIf(done || active, func() {
								design.DotStatusMorph(fmt.Sprintf("speed-slot-%s-%d", r.id, idx), pick(done, dots.PatternCheck, dots.PatternEqualizer), 14, pick(done, c[2], t.Color.Active.Solid), "")
							})
						})
						ui.Box().Style(style.MinWidth(boldStableWidth(slotLabel, t.Type.Caption)), centerXY).Children(func() {
							capTxt(slotLabel, c[2], style.FontFeatures("tnum"), style.SingleLine(true), styleIf(done || active, style.FontWeight(style.Bold)))
						})
					})
				}
			})
			collapseReveal("speed-reason-"+r.id, r.apiErr != nil || r.reason != "", 0, func() {
				if r.apiErr != nil {
					renderErrorRecoveryBanner(errorRecoveryBannerSpec{customHeadline: r.reason, targetNodeID: r.nodeID, err: r.apiErr, animate: false})
				} else {
					noticeBanner(noticeBannerOptions{Key: "speed-reason-notice-" + r.id, Kind: design.StateWarning, Size: bannerCompact, Message: r.reason, NoTransition: true})
				}
			})
			collapseReveal("speed-actions-"+r.id, !r.active(), t.Space.Rel.Group, func() {
				cardDivider()
				design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
					outlineIconButton(remixicon.RotateCw, tr("speed.action.new_with_combo")).Disabled(s.busy).OnClick(s.withNotify(func() { s.newSpeedTask(r) }))
					primaryIconButton(remixicon.Eye, tr("speed.action.view_result")).OnClick(s.withNotify(func() { s.openSpeed(r.id) }))
				})
			})
		},
	})
}
func (s *viewState) newSpeedTask(r *speedTask) {
	eng, engOK := s.findEngineAsset(r.selectionEngine)
	model, modelOK := s.findModelAsset(r.selectionModel)
	if r.selectionModel == "" || r.selectionEngine == "" || !engOK || !s.isBenchmarkEngineUsable(eng.Name) || !modelOK || !model.Available || !s.compatibleBenchmarkEngineForView(model, eng) {
		s.failure = &core.ApiError{Code: "context_speed_assets_unavailable", Message: l10n.TR("speed.error.assets_unavailable")}
		return
	}
	s.newBenchmarkWithSelection(eng.Name, model.Name)
	s.speed.selected, s.speed.sweep, s.speed.context, s.speed.typeTab, s.speed.typeTabSeen = true, false, r.context, 1, 1
}
func (s *viewState) openSpeed(id string) {
	emitIf(s.speed != nil, func() {
		var selected *speedTask
		if i := slices.IndexFunc(s.speed.history, func(r *speedTask) bool { return r != nil && r.id == id }); i >= 0 {
			selected = s.speed.history[i]
		} else if s.speed.current != nil && s.speed.current.id == id && s.speed.current.nodeID != "" {
			selected = s.speed.current
		}
		if selected == nil {
			return
		}
		if selected.nodeID != "" {
			s.openRemoteSpeedTask(selected)
		} else if s.service != nil {
			s.closeOpenedReport()
			s.selected, s.reportsTab = "reports", reportsTabSpeed
			ctx, svc, taskID := s.ctx, s.service, selected.id
			s.loadSpeedTaskAsync(selected, func() (inferyard.ContextSpeedResult, *core.ApiError) { return svc.ReadContextSpeed(ctx, taskID) })
		}
	})
}
func preserveSpeedResult(prev, next *speedTask) {
	if prev == nil || next == nil {
		return
	}
	emitIf(prev.result != nil && next.result == nil, func() { next.result, next.samples, next.summary = prev.result, prev.samples, prev.summary })
	emitIf(prev.id == next.id && prev.stage == speedPartial && next.stage == speedDone, func() { next.stage = speedPartial })
}
func (s *viewState) loadSpeedTaskAsync(selected *speedTask, fetch func() (inferyard.ContextSpeedResult, *core.ApiError)) {
	w, cp := s.ensureSpeedWorkspace(), *selected
	cp.samples, cp.summary, cp.result = nil, nil, nil
	apply := func(res inferyard.ContextSpeedResult, e *core.ApiError) {
		w.reading = false
		if e != nil {
			ec := *e
			w.readErr, w.readError = &ec, formatSpeedErrorText(e)
			return
		}
		w.readErr = nil
		applySpeedResult(&cp, res)
		w.opened = &cp
	}
	w.opened, w.readError, w.readErr = &cp, "", nil
	if s.win == nil && s.updateWindow == nil {
		apply(fetch())
		return
	}
	w.readSeq++
	w.reading = true
	seq := w.readSeq
	go func() {
		res, e := fetch()
		s.updateView(func() { emitIf(w.opened != nil && w.opened.id == cp.id && w.readSeq == seq, func() { apply(res, e) }) })
	}()
}
func (s *viewState) startSpeed() {
	if w := s.speed; !s.remoteView() && w != nil && s.speedStartBlockReason() == "" && inferyard.ValidContextSpeedContext(w.context) && s.guardStandaloneForBenchmark(s.startSpeed) {
		req := core.StartContextSpeedRequest{Model: s.model, Engine: s.engine, Context: w.context}
		s.work(func() (string, *core.ApiError) {
			task, e := s.service.StartContextSpeed(req)
			emitIf(e == nil, func() {
				st := speedFromTask(task)
				s.updateViewIfActive(func() { s.speed.current, s.speed.opened, s.benchFlowOpen = st, nil, true })
			})
			return "", e
		})
	}
}
func (s *viewState) cancelSpeed() {
	if s.speed == nil || s.speed.current == nil {
		return
	}
	if s.speed.current.nodeID != "" {
		s.cancelRemoteSpeed(s.speed.current.nodeID, s.speed.current.id)
		return
	}
	id := s.speed.current.id
	s.work(func() (string, *core.ApiError) {
		_, e := s.service.CancelRun(id)
		return l10n.TR("speed.toast.cancel_requested"), e
	})
}
func speedFromTask(t core.RunTask) *speedTask {
	v, r := t.ContextSpeed, &speedTask{id: t.TaskId, stage: speedFailed}
	if v == nil {
		r.reason = l10n.TR("speed.error.record_corrupted")
		return r
	}
	r.selectionModel, r.selectionEngine, r.context, r.backend, r.startedAt = v.Model, v.Engine, v.Context, core.NormalizeComputeBackend(t.Backend), emptyText(t.StartedAt)
	r.model, r.engine = cmp.Or(v.DisplayModel, v.Model, l10n.TR("speed.error.model_missing")), cmp.Or(v.DisplayEngine, v.Engine, l10n.TR("speed.error.engine_missing"))
	if idx := slices.Index(speedStageWireNames[:], v.Stage); idx >= 0 && speedStage(idx) != speedCancelling && speedStage(idx) != speedPartial {
		r.stage = speedStage(idx)
	}
	if t.State == "cancelling" {
		r.stage = speedCancelling
	} else if t.State == "failed" || t.State == "cancelled" {
		emitIf(r.stage <= speedReading || r.stage == speedQueued, func() { r.stoppedPhase = speedPhaseIdx[r.stage] + 1 })
		r.stage = pick(t.State == "failed", speedFailed, speedCancelled)
	}
	emitIf(v.Plan != nil, func() { r.budget = v.Plan.MaxWallSeconds })
	emitIf(v.Completed > 0 || v.Batch != nil, func() { r.completed = v.Completed })
	emitIf(t.Error != nil, func() { ec := *t.Error; r.apiErr, r.reason = &ec, formatSpeedErrorText(t.Error) })
	return r
}
func updateLocalSpeedCurrent(w *speedWorkspace, next *speedTask) {
	emitIf(w.current != nil && w.current.nodeID == "" && w.current.id == next.id, func() { preserveSpeedResult(w.current, next); w.current = next })
}
func (s *viewState) syncSpeedTasks(tasks []core.RunTask) {
	w := s.ensureSpeedWorkspace()
	remote := retainSlice(w.history, func(ex *speedTask) bool { return ex != nil && ex.nodeID != "" })
	w.history = nil
	for _, task := range tasks {
		emitIf(task.ContextSpeed != nil, func() { r := speedFromTask(task); updateLocalSpeedCurrent(w, r); w.history = append(w.history, r) })
	}
	w.history = append(w.history, remote...)
}
func (s *viewState) syncLiveSpeedCurrent(tasks []core.RunTask) {
	if cur := s.localSpeedCurrent(); cur != nil {
		if i := slices.IndexFunc(tasks, func(t core.RunTask) bool { return t.ContextSpeed != nil && t.TaskId == cur.id }); i >= 0 {
			updateLocalSpeedCurrent(s.speed, speedFromTask(tasks[i]))
		}
	}
}
func speedReasonText(loc, code string) string {
	key := "speed.reason." + code
	return pick(l10n.T(loc, key) != key, l10n.T(loc, key), code)
}
func speedReasonsLabel(loc string, codes []string) string {
	out := make([]string, len(codes))
	for i, c := range codes {
		out[i] = speedReasonText(loc, c)
	}
	return strings.Join(out, l10n.T(loc, "common.list_separator"))
}
func speedMissingLabels(loc string, c inferyard.SpeedColumns) string {
	var missing []string
	for _, it := range [5]struct {
		m string
		r *string
	}{{"common.context", c.Context.MissingReason}, {"speed.metric.prompt_length", c.PromptLength.MissingReason}, {"common.metric.input_time", c.Time.MissingReason}, {"speed.metric.prefill", c.Prefill.MissingReason}, {"speed.metric.decode", c.Decode.MissingReason}} {
		emitIf(it.r != nil, func() {
			missing = append(missing, l10n.Tf(loc, "speed.result.missing_item", "metric", l10n.T(loc, it.m), "reason", speedReasonText(loc, *it.r)))
		})
	}
	return strings.Join(missing, l10n.T(loc, "common.semicolon_separator"))
}
func applySpeedResult(task *speedTask, result inferyard.ContextSpeedResult) {
	task.result, task.model, task.engine, task.context = &result, result.Metadata.Model.DisplayName, result.Metadata.Engine.Release, result.Metadata.SelectedContextTokens
	task.samples, task.summary, task.completed = nil, nil, result.Execution.Counts.Completed
	emitIf(task.stage != speedCancelled && result.Execution.Counts.NotExecuted+result.Execution.Counts.Cancelled+result.Execution.Counts.Invalid > 0, func() { task.stage = speedPartial })
	loc := l10n.CurrentLocale()
	task.reason = speedReasonsLabel(loc, result.Measurement.Reasons)
	intPtr := func(v *int64) *int {
		if v == nil {
			return nil
		}
		n := int(*v)
		return &n
	}
	for _, sm := range result.Samples {
		c := sm.Columns
		task.samples = append(task.samples, speedSample{intPtr(c.Context.Value), intPtr(c.PromptLength.Value), c.Time.Value, c.Prefill.Value, c.Decode.Value, speedReasonsLabel(loc, sm.Measurement.Reasons), speedMissingLabels(loc, c)})
	}
	emitIf(result.Summary != nil, func() {
		c := result.Summary.Columns
		task.summary = &speedSample{context: intPtr(c.Context.Value), prompt: intPtr(c.PromptLength.Value), seconds: &c.Time.Median, prefill: &c.Prefill.Median, decode: &c.Decode.Median}
	})
}
func speedContext(tokens int) string {
	return pick(tokens > 0, fmt.Sprintf("%gK", float64(tokens)/1024), "—")
}
func speedNumber(v *float64) string {
	if v != nil {
		return fmt.Sprintf("%.2f", *v)
	}
	return "—"
}
func speedIdentity(task *speedTask) {
	t := design.TokensOf()
	vStack(t.Space.Rel.Atomic, func() {
		truncTextMiddle(task.model, t.Type.Body, 700, t.Color.FgPrimary, false)
		truncTextMiddle(task.engine, t.Type.Caption, 400, t.Color.FgSecondary, false)
	}).Style(style.MinWidth(0))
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
			v := rows[row]
			if col == 0 {
				if summaryTask != nil {
					speedIdentity(summaryTask)
				} else {
					ui.Textf("#%d", row+1).Style(style.FontFeatures("tnum"), style.SingleLine(true))
				}
				return
			}
			prompt, ctxStr := "—", "—"
			emitIf(v.prompt != nil, func() { prompt = fmt.Sprint(*v.prompt) })
			emitIf(v.context != nil, func() { ctxStr = speedContext(*v.context) })
			val := [6]string{"", ctxStr, prompt, speedNumber(v.seconds), speedNumber(v.prefill), speedNumber(v.decode)}[col]
			ui.Text(val).Style(style.FontFeatures("tnum"), style.SingleLine(true), styleIf(val == "—", style.TextColor(design.TokensOf().Color.FgTertiary)))
		}).Style(style.NoShrink(true))
	})
}
func (s *viewState) speedHistoryView() {
	if s.speed == nil || len(s.speed.history) == 0 {
		return
	}
	w, t, rem := s.speed, design.TokensOf(), ui.Current().Theme().Rem
	sel, selectedID := selectedRow(&w.historyTable, len(w.history)), ""
	emitIf(sel >= 0, func() { selectedID = w.history[sel].id })
	reportSectionCard(remixicon.Gauge, tr("speed.history.card_title"), func() {
		primaryIconButton(remixicon.Eye, tr("speed.history.open_result")).Disabled(sel < 0).OnClick(s.withNotify(func() { emitIf(selectedID != "", func() { s.openSpeed(selectedID) }) }))
	}, func() {
		selectableTable(&w.historyTable, func(i int) any { return w.history[i].id }, func(i int) string { return w.history[i].id })
		insetClipBox(func() {
			pageTable(&w.historyTable, tr("speed.history.table_label"), []ui.TableColumn{
				{Title: tr("speed.history.col_task"), MinWidth: rem(15)}, {Title: tr("common.col.model_engine"), MinWidth: rem(20)},
				numericColumnOf(ui.TableColumn{Title: tr("common.context"), MinWidth: rem(6.5)}), {Title: tr("common.status"), MinWidth: rem(15)},
			}, len(w.history), func(row, col int) {
				r := w.history[row]
				switch col {
				case 0:
					truncTextMiddle(r.id, t.Type.Body, 400, t.Color.FgPrimary, true)
				case 1:
					speedIdentity(r)
				case 2:
					ui.Text(speedContext(r.context)).Style(style.FontFeatures("tnum"), style.SingleLine(true))
				case 3:
					smBadge(tr(speedStageKeys[r.stage]), speedBadgeKind(r.stage), badgeDot)
				}
			}).Style(style.MaxHeight(rem(4) * 6))
		})
		if i := selectedRow(&w.historyTable, len(w.history)); i >= 0 && w.historyTable.submitted {
			s.openSpeed(w.history[i].id)
		}
	})
}

func (s *viewState) speedResultView() {
	t, w, r := design.TokensOf(), s.speed, s.speed.opened
	stageLabel := tr(speedStageKeys[r.stage])
	sunkenBar(t.Space.Rel.Group, func() {
		modelIconBox(s.modelIconHint(r.model), 32, t.Radius.SM)
		vGrow(t.Space.Rel.Atomic, func() {
			truncTextMiddle(r.model+" · "+r.engine+" · "+inferyard.ContextSpeedBundleID, t.Type.Body, 700, t.Color.FgPrimary, false).Selectable()
			truncText(r.id+" · "+stageLabel, t.Type.Caption, 400, t.Color.FgSecondary, true)
		})
		computeBackendBadge(s.speedTaskBackend(r))
		smBadge(stageLabel, speedBadgeKind(r.stage), badgeSoft)
	})
	ui.Column().Key("speed-result-body-"+r.id).Style(fillMin0, style.MinHeight(260), style.Gap(t.Space.Rel.Section), sizeHeightTransition()).Children(func() {
		if w.reading {
			host := ui.Column().Key("speed-result-loading-"+r.id).Style(style.Width(style.Fill), style.MinHeight(260))
			emitIf(delayedVisible(host, "speed-read", true), func() {
				host.Children(func() { skeletonCard(tr("speed.result.card_title"), 3, tr("speed.result.loading_label")) })
			})
			return
		}
		if w.readError != "" || w.readErr != nil {
			actions := func() {
				emitIf(r != nil && r.id != "", func() {
					refreshIconButton(tr("speed.action.retry_read"), false).OnClick(s.withNotify(func() { s.openSpeed(r.id) }))
				})
				outlineIconButton(remixicon.X, tr("dashboard.feedback.close")).OnClick(s.withNotify(func() { w.readError, w.readErr = "", nil }))
			}
			if w.readErr != nil {
				errorRecoveryBanner(w.readErr, actions)
			} else {
				noticeBanner(noticeBannerOptions{Kind: design.StateDanger, Message: w.readError, Actions: actions})
			}
			return
		}
		if r.stage == speedCancelled {
			infoBanner(tr("speed.result.cancelled_notice"))
		} else if r.summary == nil {
			compactNotice(design.StateWarning, tr("speed.result.incomplete_notice"))
		}
		reportSectionCard(remixicon.Gauge, tr("speed.result.card_title"), nil, func() {
			if r.summary != nil {
				prettyText(tr("speed.result.valid_median")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				emitIf(r.result != nil && r.result.Summary != nil, func() {
					v := r.result.Summary.Columns
					sunkenBar(t.Space.Rel.Tight, func() {
						prettyText(trf("speed.result.range", "time_min", fmt.Sprintf("%.2f", v.Time.Min), "time_max", fmt.Sprintf("%.2f", v.Time.Max),
							"prefill_min", fmt.Sprintf("%.2f", v.Prefill.Min), "prefill_max", fmt.Sprintf("%.2f", v.Prefill.Max),
							"decode_min", fmt.Sprintf("%.2f", v.Decode.Min), "decode_max", fmt.Sprintf("%.2f", v.Decode.Max))).
							Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0)).Selectable()
					})
				})
				speedTable(&w.table, tr("speed.table.summary_label"), r, []speedSample{*r.summary})
			} else {
				prettyText(trf("speed.result.valid_partial", "valid", r.validCount())).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				emitIf(len(r.samples) > 0, func() { speedTable(&w.table, tr("speed.table.partial_label"), nil, r.samples) })
			}
		})
		emitIf(r.summary == nil || r.reason != "", func() {
			design.FoldKeyed("diagnostics", tr("speed.result.diagnostics_fold"), func() {
				loc, reason, warnFg := design.ContextLocale(), r.reason, t.State.ForKind(design.StateWarning)
				emitIf(r.result != nil, func() { reason = speedReasonsLabel(loc, r.result.Measurement.Reasons) })
				emitIf(reason != "", func() { prettyText(reason).Style(style.TextColor(warnFg)) })
				warnLine := func(s string) { prettyText(s).Style(style.FontFeatures("tnum"), style.TextColor(warnFg)) }
				for i, sm := range r.samples {
					emitIf(r.result != nil, func() {
						raw := r.result.Samples[i]
						sm.reason, sm.missing = speedReasonsLabel(loc, raw.Measurement.Reasons), speedMissingLabels(loc, raw.Columns)
					})
					emitIf(sm.missing != "", func() { warnLine(trf("speed.result.sample_missing", "index", i+1, "detail", sm.missing)) })
					emitIf(sm.reason != "", func() { warnLine(trf("speed.result.sample_reason", "index", i+1, "reason", sm.reason)) })
				}
			})
		})
		emitIf(r.summary != nil, func() {
			design.Fold(tr("speed.result.samples_fold"), func() { speedTable(&w.samples, tr("speed.table.samples_label"), nil, r.samples) })
		})
	})
}

// --- Run History ---

var historyStatusKinds = map[string]design.StateKind{
	"complete": design.StateSuccess, "completed": design.StateSuccess,
	"partial": design.StateWarning, "dirty": design.StateWarning, "run_incomplete": design.StateWarning,
	"failed": design.StateDanger, "invalid": design.StateDanger,
}

func historyStatusKind(status string) design.StateKind {
	return cmp.Or(historyStatusKinds[status], design.StateNeutral)
}
func (s *viewState) canResumeHistoryRun(r core.RunSummary) bool {
	return r.BatchId != nil && r.Resumable && !s.denied[r.Path]
}
func historyModel(r core.RunSummary) string {
	return cmp.Or(strings.TrimSpace(emptyText(r.ModelName)), l10n.TR("dashboard.history.model_unrecorded"))
}
func historyBundleDisplay(r core.RunSummary) string {
	return cmp.Or(strings.TrimSpace(emptyText(r.Bundle)), "—")
}
func (s *viewState) openHistoryRunDetail(path string) { s.historyDetailPath = path }
func historyStarted(r core.RunSummary) string {
	return pick(strings.TrimSpace(emptyText(r.StartedAt)) != "", formatTimestamp(strings.TrimSpace(emptyText(r.StartedAt))), "—")
}
func (s *viewState) createReportFromPaths(paths []string) {
	if len(paths) == 0 {
		return
	}
	const toastID = "create-report-toast"
	loc := design.ContextLocale()
	s.enqueueProgressToast(toastID, tr("reports.toast.creating"))
	s.workAs("create-report", func() (string, *core.ApiError) {
		report, e := s.service.CreateManualReport(core.CreateReportRequest{RunPaths: paths})
		if e != nil {
			s.updateView(func() { s.failProgressToast(toastID, l10n.T(loc, "reports.toast.create_failed")) })
			return "", e
		}
		id := report.ReportId
		s.updateView(func() {
			s.lastManualReportID = id
			s.resolveProgressToast(toastID, l10n.T(loc, "common.report_ready"), l10n.T(loc, "common.action.view_report"), func() { s.openReport(id) })
		})
		return "", nil
	})
}

func (s *viewState) historyView() {
	runs, q, filter, lookup := s.historyRuns(), strings.ToLower(strings.TrimSpace(s.historyQuery)), s.historyStatusFilter, s.buildSweepRunLookup()
	filtered := runs
	if q != "" || filter != "" {
		filtered = retainSlice(runs, func(r core.RunSummary) bool {
			done := r.Status == "complete" || r.Status == "completed"
			if (filter == "complete" && !done) || (filter == "incomplete" && done) || (filter == "resumable" && !s.canResumeHistoryRun(r)) {
				return false
			}
			if q == "" {
				return true
			}
			sid := lookup.sweepIDForRun(r)
			return strings.Contains(strings.ToLower(strings.Join([]string{r.RunId, emptyText(r.ModelName), emptyText(r.Bundle), emptyText(r.Engine), emptyText(r.Backend), core.ComputeBackendLabel(emptyText(r.Backend)), emptyText(r.BatchId), pick(sid != "", "sweep "+l10n.TR("sweep.history.badge")+" "+sid, "")}, " ")), q)
		})
	}
	var emptyAction func()
	emitIf(!s.environmentMissing() && !s.roundWorkActive(), func() {
		emptyAction = func() { primaryButton(tr("benchmarks.action.new")).OnClick(s.withNotify(s.newBenchmark)) }
	})
	filterableTable(filterableTableOptions{
		SearchPlaceholder: tr("dashboard.history.search_placeholder"), Query: &s.historyQuery,
		Filters: func() {
			segmentedControl(tr("dashboard.history.filter_label"), &s.historyStatusFilter, []design.NativeSelectOption[string]{
				{Value: "", Label: tr("dashboard.history.filter.all")}, {Value: "complete", Label: tr("common.state.complete")},
				{Value: "incomplete", Label: tr("common.state.incomplete")}, {Value: "resumable", Label: tr("dashboard.history.badge_resumable")},
			})
		},
		Actions: func() {
			ui.Spacer()
			refreshIconButton(tr("dashboard.history.refresh"), s.refreshing).Disabled(s.busy).OnClick(s.withNotify(s.refreshAction))
			outlineIconButton(remixicon.Plus, tr("reports.action.create_from_history")).Disabled(len(runs) == 0).OnClick(s.withNotify(func() { s.reportDialogOpen, s.reportDiscardConfirm = true, false }))
		},
		HasActiveFilters: s.historyStatusFilter != "", OnClearFilters: s.withNotify(func() { s.historyQuery, s.historyStatusFilter = "", "" }),
		TotalCount: len(runs), FilteredCount: len(filtered),
		EmptyTitle: tr("dashboard.history.empty_title"), EmptyDescription: tr("dashboard.history.empty_desc"), EmptyAction: emptyAction,
		Table: func() { s.renderHistoryTable(filtered, lookup) },
	})
	s.renderHistoryMetadataFooter()
}
func (s *viewState) renderHistoryTable(filtered []core.RunSummary, lookup sweepRunLookup) {
	c, t, loc := ui.Current(), design.TokensOf(), design.ContextLocale()
	rem, openedSweep, tableLabel := c.Theme().Rem, false, tr("dashboard.history.table_label")
	cols := []ui.TableColumn{
		{Title: tr("common.model"), MinWidth: rem(22)}, {Title: tr("common.task_set"), Width: rem(9.5), MinWidth: rem(8.5)},
		{Title: tr("common.status"), Width: rem(11), MinWidth: rem(9.5)},
		numericColumnOf(ui.TableColumn{Title: tr("common.metric.score"), Width: rem(11.5), MinWidth: rem(10)}),
		numericColumnOf(ui.TableColumn{Title: tr("dashboard.history.col_started"), Width: rem(14.5), MinWidth: rem(13)}),
	}
	selectableTable(&s.historyTable, func(i int) any { return filtered[i].Path }, func(i int) string { return filtered[i].RunId })
	pageTable(&s.historyTable, tableLabel, cols, len(filtered), func(row, col int) {
		r := filtered[row]
		switch col {
		case 0:
			mdl := historyModel(r)
			hCenter(t.Space.Rel.Tight, func() {
				modelIconBox(s.modelIconHint(mdl), 22, t.Radius.XS)
				tipTrunc(ui.Text(mdl).Style(style.FontWeight(style.Bold), style.SingleLine(true), style.Grow(1), style.MinWidth(0)).TruncateMiddle(), mdl, t.Type.Body, true)
				computeBackendBadge(emptyText(r.Backend))
			}).Style(fillMin0)
		case 1:
			disp := historyBundleDisplay(r)
			el := ui.Text(disp).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			emitIf(disp != "—", func() { tipTrunc(el, disp, t.Type.Body, false) })
		case 2:
			ui.Row().Style(fillMin0, style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Overflow(style.ClipX)).Children(func() {
				smBadge(stateLabelFor(loc, r.Status), historyStatusKind(r.Status), badgeDot)
				if sid := lookup.sweepIDForRun(r); sid != "" {
					sweepHistoryBadge("history-sweep-"+r.Path, s.withNotify(func() { openedSweep = true; s.openSweepFromHistory(sid, true) }))
				}
				emitIf(s.canResumeHistoryRun(r), func() { smBadge(tr("dashboard.history.badge_resumable"), design.StateWarning, badgeSoft) })
			})
		case 3:
			sc := runScore(r)
			tipTrunc(ui.Text(sc).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true)), sc, t.Type.Body, false)
		case 4:
			fullTS := historyStarted(r)
			tsRow := ui.Row().Style(fillMin0, style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic))
			shownTS := compactTimestamp(fullTS, t.Type.Caption, max(float32(60), containerWidth(tsRow, rem(12.5))-14-t.Space.Rel.Atomic))
			tsRow.Children(func() {
				el := capTxt(shownTS, t.Color.FgSecondary, style.FontFeatures("tnum"), style.Shrink(1), style.MinWidth(0), style.SingleLine(true))
				emitIf(fullTS != "—", func() { design.TooltipIfTruncated(el, shownTS, fullTS, t.Type.Caption, false) })
				svgGlyph(remixicon.ChevronRight, 14, t.Color.FgTertiary)
			})
		}
	}).Key("history-table").Style(style.MaxHeight(c.Theme().Space(10)*10 + c.Theme().Space(9))).Label(tableLabel)
	if !openedSweep && s.openedSweepID() == "" && (s.historyTable.clicked || s.historyTable.submitted) {
		if idx := selectedRow(&s.historyTable, len(filtered)); idx >= 0 {
			s.openHistoryRunDetail(filtered[idx].Path)
		}
	}
}

type historyRunDrawerOpenKey struct{}

func (s *viewState) historyRunDrawer() {
	idx := -1
	if s.historyDetailPath != "" {
		idx = slices.IndexFunc(s.historyRuns(), func(r core.RunSummary) bool { return r.Path == s.historyDetailPath })
	}
	if idx < 0 {
		s.historyDetailPath = ""
		return
	}
	run, open := s.historyRuns()[idx], pageWindowState(historyRunDrawerOpenKey{}, func() bool { return true })
	emitIf(open == nil, func() { v := true; open = &v })
	*open = true
	sweepID, sweepAmbiguous := s.sweepAttributionForRun(run)
	drawer(open, drawerOptions{
		Label: tr("shell.page.run_detail"), Title: historyModel(run), ID: run.RunId, CopyableID: true,
		ScrollKey: "history-drawer-scroll-" + run.Path, Width: currentTheme().Space(138), GuardClose: true,
		OnCloseAttempt: s.withNotify(func() { s.historyDetailPath = "" }),
		HeaderTools:    func() { s.renderHistoryDrawerHeaderTools(run, sweepID) },
		Footer: func() {
			tp := cleanMatchPath(run.Path)
			if ri := slices.IndexFunc(s.reports, func(rep core.ReportSummary) bool {
				return !rep.Unreadable && ((run.RunId != "" && slices.Contains(rep.RunIds, run.RunId)) || (tp != "" && slices.ContainsFunc(rep.RunPaths, func(rp *string) bool { return cleanMatchPath(emptyText(rp)) == tp })))
			}); ri >= 0 {
				repID := s.reports[ri].ReportId
				leadingIconButton(design.ButtonPrimary, remixicon.Eye, tr("common.action.view_report")).OnClick(s.withNotify(func() { s.historyDetailPath = ""; s.openReport(repID) }))
				return
			}
			leadingIconButton(design.ButtonPrimary, remixicon.FileText, tr("reports.dialog.create")).
				Disabled(s.busy || s.actionBusy("create-report")).OnClick(s.withNotify(func() { s.historyDetailPath = ""; s.createReportFromPaths([]string{run.Path}) }))
		},
	}, func(panel ui.Element) {
		panel.Key("history-run-drawer")
		t, loc := design.TokensOf(), design.ContextLocale()
		sealedLabel := tr(pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed"))
		hWrapCenter(t.Space.Rel.Atomic, func() {
			smBadge(stateLabelFor(loc, run.Status), historyStatusKind(run.Status), badgeDot)
			smBadge(sealedLabel, pick(run.Sealed, design.StateInfo, design.StateWarning), badgeSoft)
			emitIf(sweepID != "", func() {
				sweepHistoryBadge("history-drawer-sweep-"+run.Path, s.withNotify(func() { s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory) }))
			})
		})
		stacked := contentColumns(180, 2) == 1
		div := pick(stacked, cardDivider, cardVerticalDivider)
		var cont ui.Element
		if stacked {
			cont = ui.Column().Style(fillMin0, style.Gap(0))
		} else {
			cont = ui.Row().Style(fillMin0, style.Align(style.Stretch), style.Gap(0))
		}
		well := cardInsetWell(cont)
		well.Children(func() {
			for i, m := range [2][2]string{{tr("common.metric.score"), runScore(run)}, {tr("common.duration"), runDuration(run)}} {
				emitIf(i > 0, func() { div() })
				ui.Column().Style(style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), pick(stacked, style.Width(style.Fill), style.Of(style.Grow(1), style.Basis(0)))).Children(func() {
					tipTrunc(capTxt(m[0], t.Color.FgTertiary, style.MinWidth(0), style.SingleLine(true)), m[0], t.Type.Caption, false)
					tipTrunc(ui.Text(m[1]).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Metric), style.FontFeatures("tnum"), style.TextColor(pick(m[1] == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.MinWidth(0), style.SingleLine(true)).Selectable(), m[1], t.Type.Metric, true)
				})
			}
		})
		s.renderRunCommunityShare(well, run)
		cardDivider()
		comp, engLabel := strings.TrimSpace(emptyText(run.Completeness)), strings.TrimSpace(emptyText(run.Engine))
		evidenceVal := sealedLabel + pick(comp != "" && comp != run.Status, " · "+stateLabelFor(loc, comp), "")
		engItem := factGridItem{Label: tr("common.engine"), Value: cmp.Or(engLabel, "—"), Subtext: core.ComputeBackendLabel(emptyText(run.Backend))}
		emitIf(engLabel != "", func() {
			engItem.Leading = func() { renderBrandEngineIcon(s.engineIconHint(engLabel), 14, t.Color.FgSecondary) }
		})
		modeVal, modeTip := tr("dashboard.history.mode_standalone"), ""
		if sweepID != "" {
			modeVal, modeTip = trf("sweep.history.mode", "id", truncateCodeGroups(sweepID, 1, 1)), sweepID
		} else if bi := slices.IndexFunc(s.history.Batches, func(b core.BatchSummary) bool {
			return slices.ContainsFunc(b.Runs, func(r core.RunSummary) bool { return r.Path == run.Path })
		}); bi >= 0 {
			modeVal = trf("dashboard.history.batch_header", "id", s.history.Batches[bi].BatchId, "status", aggregateStatus(s.history.Batches[bi].Runs))
		} else if run.BatchId != nil && *run.BatchId != "" {
			modeVal = *run.BatchId
		} else if sweepAmbiguous || s.sweepsError != nil || s.sweepsPartial {
			modeVal = tr(pick(sweepAmbiguous, "sweep.history.mode_ambiguous", "sweep.history.mode_unknown"))
		}
		modeItem := factGridItem{Label: tr("dashboard.history.mode_label"), Value: modeVal}
		emitIf(modeTip != "", func() {
			modeItem.ValueNode = func() {
				design.TooltipIfTruncated(bodyTxt(modeVal, t.Color.FgPrimary, style.FontWeight(500), style.MinWidth(0)).Selectable(), modeVal, modeTip, t.Type.Body, false)
			}
		})
		items := []factGridItem{{Label: tr("common.task_set"), Value: historyBundleDisplay(run)}, engItem, modeItem, {Label: tr("dashboard.history.evidence_label"), Value: evidenceVal}, {Label: tr("dashboard.history.col_started"), Value: historyStarted(run), Monospace: true}}
		emitIf(strings.TrimSpace(emptyText(run.FinishedAt)) != "", func() {
			items = append(items, factGridItem{Label: tr("dashboard.history.col_finished"), Value: formatTimestamp(strings.TrimSpace(emptyText(run.FinishedAt))), Monospace: true})
		})
		emitIf(run.StopReason != nil && strings.TrimSpace(*run.StopReason) != "", func() {
			items = append(items, factGridItem{Label: tr("common.stop_reason"), Value: stopReasonLabelFor(*run.StopReason)})
		})
		factGrid(append(items, factGridItem{Label: tr("dashboard.history.run_path_label"), Value: run.Path, FullWidth: true, SingleLine: true, Copyable: true}), factGridOptions{MaxCols: 3, MinColWidth: 140})
	})
}
func (s *viewState) renderHistoryDrawerHeaderTools(run core.RunSummary, sweepID string) {
	loc, tools, tips := design.ContextLocale(), []moreMenuItem(nil), []string(nil)
	add := func(icon func() *ui.SVG, label, tip string, disabled bool, click func()) {
		tools, tips = append(tools, moreMenuItem{Label: label, Icon: icon, Disabled: disabled, OnClick: click}), append(tips, cmp.Or(tip, label))
	}
	emitIf(!s.remoteView() && strings.TrimSpace(run.Path) != "", func() {
		add(remixicon.FolderOpen, tr("models.card.open_dir_action"), "", false, func() {
			if err := openLogPathFunc(run.Path); err != nil {
				s.failure, s.failurePage = &core.ApiError{Code: "io_error", Message: err.Error()}, s.selected
			}
		})
	})
	if s.canResumeHistoryRun(run) {
		add(remixicon.Play, tr("dashboard.history.resume_button"), "", s.busy, func() {
			src := run
			s.historyDetailPath, s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = "", &src, false, "", ""
		})
	} else if run.BatchId != nil && run.Status != "complete" && run.Status != "completed" {
		add(remixicon.Play, tr("dashboard.history.resume_button"), tr("dashboard.history.not_resumable"), true, nil)
	}
	rerunBlocked := pick(s.environmentMissing(), l10n.T(loc, "shell.nav.new_task_hint.env_missing"), pick(s.roundWorkActive(), l10n.T(loc, "shell.nav.new_task_hint.round_active"), ""))
	add(remixicon.RotateCw, tr("dashboard.history.rerun_same"), rerunBlocked, rerunBlocked != "", func() {
		s.historyDetailPath = ""
		eng, mod := s.resolveHistoryRerunSelection(run)
		wantBundle := strings.TrimSpace(emptyText(run.Bundle))
		s.newBenchmarkWithSelection(eng, mod)
		emitIf(wantBundle != "" && s.progress != nil && slices.ContainsFunc(s.progress.Bundles, func(b inferyard.BundleProgress) bool { return b.Bundle == wantBundle }), func() { s.selectedBundles = map[string]bool{wantBundle: true} })
	})
	if tp := cleanMatchPath(run.Path); tp != "" {
		if ti := slices.IndexFunc(s.tasks, func(tk core.RunTask) bool { return cleanMatchPath(emptyText(tk.RunPath)) == tp }); ti >= 0 {
			tid := s.tasks[ti].TaskId
			add(remixicon.Info, tr("dashboard.history.live_detail"), "", false, func() { s.historyDetailPath = ""; s.selectTask(tid); s.selected = "benchmarks" })
		}
	}
	emitIf(sweepID != "", func() {
		add(remixicon.SlidersHorizontal, tr("sweep.history.open_batch"), "", false, func() { s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory) })
	})
	inlineN := pick(len(tools) <= 3, len(tools), 2)
	for i, tool := range tools[:inlineN] {
		if tool.Disabled {
			iconButtonWithTooltip(tips[i], func() ui.Element { return outlineIconButton(tool.Icon, "").Label(tool.Label).Disabled(true) })
		} else {
			outlineIconButton(tool.Icon, tips[i]).Label(tool.Label).OnClick(s.withNotify(func() { emitIf(tool.OnClick != nil, tool.OnClick) }))
		}
	}
	emitIf(inlineN < len(tools), func() { moreMenuButton(moreMenuOptions{ID: "history-drawer-more-" + run.Path, Items: tools[inlineN:]}) })
}
