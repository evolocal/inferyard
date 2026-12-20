package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) openBenchmarksFlow() {
	s.benchFlowOpen = true
	s.navigateTo("benchmarks", "")
}

func (s *viewState) benchmarksView() {
	if s.remoteView() {
		switch {
		case s.benchFlowOpen:
			s.remoteBenchmarkFlowView()
		case s.openedSweepID() != "":
			s.sweepResultView()
		default:
			s.benchmarksListView()
		}
		return
	}
	if s.newTaskPending {
		s.dashboardView()
		return
	}
	if !s.benchFlowOpen && s.openedSweepID() != "" {
		s.sweepResultView()
		return
	}
	defer s.historyOverlays()
	if s.benchFlowOpen && !s.environmentMissing() {
		s.dashboardView()
		return
	}
	s.benchmarksListView()
}

func (s *viewState) benchmarksListView() {
	t := design.TokensOf()
	isRemote, node := s.remoteView(), s.activeNode()
	if isRemote || s.benchmarksTab < benchmarksTabTasks || s.benchmarksTab > benchmarksTabHistory {
		s.benchmarksTab = benchmarksTabTasks
	}

	collapseReveal("benchmarks-remote-offline-"+node.Record.NodeID, isRemote && !node.Online, 0, func() {
		s.libraryRemoteOfflineStrip(node)
	})
	if isRemote {
		s.benchmarksTasksTabView()
		return
	}

	ui.Column().Key("benchmarks-tabs").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Section)).Children(func() {
		s.pageUnderlineTabs(&s.benchmarksTab, tr("benchmarks.tab.tasks"), tr("reports.tab.history"))
		if s.benchmarksTab != benchmarksTabHistory {
			s.historyFromFlow = false
		}
		design.TabPanel("benchmarks", s.benchmarksTab, t.Space.Rel.Section, func() {
			if s.benchmarksTab == benchmarksTabHistory {
				vStack(t.Space.Rel.Tight, func() {
					errorView(s.historyError)
					errorView(s.sweepsError)
					s.historyView()
				})
				return
			}
			s.benchmarksTasksTabView()
		})
	})
}

func (s *viewState) benchmarksTasksTabView() {
	t := design.TokensOf()
	isRemote, tasks := s.remoteView(), s.activeBenchmarkTasks()
	var extraSpeed core.RunTask
	var hasExtraSpeed bool
	if !isRemote {
		extraSpeed, hasExtraSpeed = s.unlistedCurrentSpeedTask()
	}
	if !isRemote && s.sweepsError != nil {
		errorView(s.sweepsError)
	}
	lookup := s.buildSweepRunLookup()
	section(tr("benchmarks.group.running"), func() {
		s.taskRows("benchmarks-running-list", lookup, func(items *design.StaggerList, row func(core.RunTask)) {
			found, absorbedTasks := s.renderRunningSweeps(items, tasks, lookup)
			for _, task := range tasks {
				if terminal(task.State) || task.Queued || task.State == "queued" || absorbedTasks[task.TaskId] {
					continue
				}
				found = true
				row(task)
			}
			if hasExtraSpeed && !terminal(extraSpeed.State) && !extraSpeed.Queued {
				found = true
				row(extraSpeed)
			}
			if !found && !isRemote && s.shouldRenderActiveFlowRow() {
				found = true
				items.Item("active-flow", func() { s.renderActiveFlowRow() })
			}
			if !found {
				items.Item("running-empty", func() {
					design.ApplyMaterial(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(func() {
						design.Icon(remixicon.Play).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgTertiary))
						secondaryCaption(tr("benchmarks.group.running_empty"))
					})
				})
			}
		})
	})

	s.renderInterruptedSweepsSection()

	var queuedTasks []core.RunTask
	for _, task := range tasks {
		if !terminal(task.State) && (task.Queued || task.State == "queued") {
			queuedTasks = append(queuedTasks, task)
		}
	}
	if hasExtraSpeed && extraSpeed.Queued {
		queuedTasks = append(queuedTasks, extraSpeed)
	}
	collapseReveal("benchmarks-queued-section", len(queuedTasks) > 0, 0, func() {
		section(tr("common.task.queued"), func() {
			s.taskRows("benchmarks-queued-list", lookup, func(_ *design.StaggerList, row func(core.RunTask)) {
				for _, task := range queuedTasks {
					row(task)
				}
			})
		})
	})

	s.renderBenchmarkRecentSection(isRemote, tasks, lookup)
}

func (s *viewState) localSpeedCurrent() *speedTask {
	if s == nil || s.speed == nil || s.speed.current == nil || s.speed.current.nodeID != "" {
		return nil
	}
	return s.speed.current
}

func (s *viewState) activeSpeedCurrent() *speedTask {
	if s == nil || s.speed == nil || s.speed.current == nil {
		return nil
	}
	if s.remoteView() {
		if s.speed.current.nodeID != s.activeNodeID() {
			return nil
		}
		return s.speed.current
	}
	return s.localSpeedCurrent()
}

func (s *viewState) unlistedCurrentSpeedTask() (core.RunTask, bool) {
	cur := s.localSpeedCurrent()
	if cur == nil || !cur.active() || slices.ContainsFunc(s.tasks, func(t core.RunTask) bool { return t.TaskId == cur.id }) {
		return core.RunTask{}, false
	}
	return cur.toRunTask(), true
}

func (s *viewState) shouldRenderActiveFlowRow() bool {
	if s.localSpeedCurrent() != nil {
		return false
	}
	if s.binding {
		return true
	}
	return s.task.stage != "" && s.task.stage != "done" &&
		!slices.ContainsFunc(s.tasks, func(t core.RunTask) bool { return !terminal(t.State) })
}

func (s *viewState) hasActiveBenchmarkFlow() bool {
	if s.remoteView() {
		return s.activeSpeedCurrent() != nil
	}
	return s.localSpeedCurrent() != nil || s.binding || s.running() != nil || (s.task.stage != "" && s.task.stage != "done")
}

func (s *viewState) renderActiveFlowRow() {
	title := cmp.Or(s.model, tr("dashboard.title"))
	sub := joinParts(appendNonEmpty(nil, s.engine, tr("benchmarks.badge.active_flow")))
	compactListRowCard("bench-active-flow", func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading:        func() { engineIconBox(s.engineIconHint(s.engine), 32, iconR) },
			Title:          title,
			Subtitle:       sub,
			MiddleTruncate: true,
			Trailing: func() {
				computeBackendBadge(s.engineComputeBackendByName(s.engine))
				smBadge(tr("benchmarks.badge.active_flow"), design.StateActive, badgeDot)
			},
			OnClick: func() {
				s.benchFlowOpen = true
				s.notify()
			},
		}
	}, nil)
}

func (s *viewState) effectiveLiveTask(task core.RunTask) core.RunTask {
	if !terminal(task.State) && !task.Queued && task.State == "starting" && task.PreparationStage == "" {
		if prog := s.activeTaskProgress(task); prog != nil && (prog.Done > 0 || prog.CurrentCaseId != nil) {
			task.State = "running"
		}
	}
	return task
}

func (s *viewState) renderBenchmarkTaskRowWithLookup(task core.RunTask, lookup sweepRunLookup) {
	t := design.TokensOf()
	task = s.effectiveLiveTask(lookup.enrichTaskForDisplay(task))
	title := benchmarkTaskTitle(task)
	subSig, sub := s.benchmarkTaskSubtitleLive(task)
	engName := benchmarkTaskEngineName(task)
	isLive := !terminal(task.State) && !task.Queued && task.State != "queued"
	iconEngName := s.benchmarkTaskIconEngine(task, engName, isLive)
	liveProgress := s.benchmarkTaskLiveProgress(task, isLive)
	sweepID, openedSweep := lookup.sweepIDForTask(task), false
	compactListRowCard("bench-task-"+task.TaskId, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading:        func() { engineIconBox(s.engineIconHint(iconEngName), 32, iconR) },
			Title:          title,
			Subtitle:       sub,
			SubtitleSignal: subSig,
			MiddleTruncate: true,
			Trailing:       func() { s.renderBenchmarkTaskTrailing(task, engName, sweepID, &openedSweep) },
			OnClick: func() {
				s.handleBenchmarkTaskClick(task, openedSweep)
				s.notify()
			},
		}
	}, func(_ float32) {
		collapseReveal("bench-task-progress-"+task.TaskId, isLive, 0, func() {
			ui.Box().Style(style.Width(style.Fill), style.Padding(0, t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.NestedX)).Children(func() {
				progressBar(liveProgress, title).Style(style.Height(4))
			})
		})
	})
}

func benchmarkTaskEngineName(task core.RunTask) string {
	if task.ContextSpeed != nil && task.ContextSpeed.Engine != "" {
		return task.ContextSpeed.Engine
	}
	return strings.TrimSpace(task.EngineName)
}

func (s *viewState) benchmarkTaskIconEngine(task core.RunTask, engName string, isLive bool) string {
	iconEngName := cmp.Or(engName, strings.TrimSpace(task.EngineFamily))
	if iconEngName == "" && isLive && !s.remoteView() {
		return s.engine
	}
	return iconEngName
}

func (s *viewState) benchmarkTaskLiveProgress(task core.RunTask, isLive bool) float64 {
	if !isLive {
		return -1.0
	}
	if task.ContextSpeed != nil && task.ContextSpeed.Stage == "measuring" {
		return float64(task.ContextSpeed.Completed) / 5
	}
	if prog := s.activeTaskProgress(task); prog != nil && prog.Total != nil && *prog.Total > 0 && (prog.Done > 0 || prog.CurrentCaseId != nil) {
		return progressValue(prog.Done, prog.Total)
	}
	return -1.0
}

func (s *viewState) renderBenchmarkTaskTrailing(task core.RunTask, engName, sweepID string, openedSweep *bool) {
	taskBackend := task.Backend
	if taskBackend == "" && engName != "" && (!s.remoteView() || task.Kind == "context_speed") {
		taskBackend = s.engineComputeBackendByName(engName)
	}
	if core.ComputeBackendLabel(taskBackend) != "" {
		ui.Box().Key("bench-task-backend-"+task.TaskId).Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
			computeBackendBadge(taskBackend)
		})
	}
	if sweepID != "" {
		ui.Box().Key("bench-task-sweep-wrap-"+task.TaskId).Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
			sweepHistoryBadge("bench-task-sweep-"+task.TaskId, func() {
				*openedSweep = true
				s.openSweepFromHistory(sweepID, false)
				s.notify()
			})
		})
	}
	collapseExclusivityBadge("bench-task-excl-"+task.TaskId, task.Exclusivity)
	ui.Box().Key("bench-task-status-"+task.TaskId).Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
		smBadge(taskLabelFor(design.ContextLocale(), task), runTaskStateKind(task), badgeDot).Style(style.MinWidth(taskStatusBadgeMinWidth()))
	})
}

func (s *viewState) handleBenchmarkTaskClick(task core.RunTask, openedSweep bool) {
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
			return
		}
		s.openSpeed(task.TaskId)
		return
	}
	w := s.ensureSpeedWorkspace()
	if w.current == nil || w.current.id != task.TaskId {
		cur := speedFromTask(task)
		if s.remoteView() {
			cur.nodeID = s.activeNodeID()
		}
		w.current = cur
	}
	s.benchFlowOpen = true
}

func (s *viewState) benchmarkLiveProgressPrefix(task core.RunTask) []string {
	var parts []string
	if task.ContextSpeed != nil && task.ContextSpeed.Stage == "measuring" {
		parts = append(parts, trf("speed.task.completed_count", "completed", task.ContextSpeed.Completed))
	} else if prog := s.activeTaskProgress(task); prog != nil && prog.Total != nil && *prog.Total > 0 {
		parts = append(parts, trf("dashboard.run.cases_progress", "done", prog.Done, "total", *prog.Total))
	}
	return parts
}

func (s *viewState) benchmarkLiveProgressSignal(task core.RunTask) (*ui.Signal[string], string) {
	prefix := s.benchmarkLiveProgressPrefix(task)
	if task.State != "cancelling" {
		loc := design.ContextLocale()
		if sig, initial := liveElapsedSignal(safeCurrentContext(), emptyText(task.StartedAt), func(elapsed time.Duration) string {
			elapsedText := l10n.Tf(loc, "common.elapsed.running", "duration", formatElapsedDurationFor(loc, elapsed))
			return strings.Join(append(slices.Clone(prefix), elapsedText), " · ")
		}, nil); sig != nil || initial != "" {
			return sig, initial
		}
	}
	if ts := emptyText(task.StartedAt); ts != "" {
		prefix = append(prefix, formatTimestamp(ts))
	}
	return nil, strings.Join(prefix, " · ")
}

func (s *viewState) benchmarkLiveProgressText(task core.RunTask) string {
	parts := s.benchmarkLiveProgressPrefix(task)
	if task.State != "cancelling" {
		if elapsed := s.formatTaskElapsed(emptyText(task.StartedAt)); elapsed != "" {
			parts = append(parts, elapsed)
		} else if ts := emptyText(task.StartedAt); ts != "" {
			parts = append(parts, formatTimestamp(ts))
		}
	} else if ts := emptyText(task.StartedAt); ts != "" {
		parts = append(parts, formatTimestamp(ts))
	}
	return strings.Join(parts, " · ")
}

func (s *viewState) benchmarkTaskSubtitleLive(task core.RunTask) (*ui.Signal[string], string) {
	if terminal(task.State) || task.Queued || task.State == "queued" {
		return nil, s.benchmarkTaskSubtitle(task)
	}
	var eng string
	if speed := task.ContextSpeed; task.Kind == "context_speed" && speed != nil {
		eng = cmp.Or(strings.TrimSpace(speed.DisplayEngine), strings.TrimSpace(speed.Engine))
	} else {
		eng = strings.TrimSpace(task.EngineName)
	}
	prefix := append(appendNonEmpty(nil, eng), s.benchmarkLiveProgressPrefix(task)...)
	if task.State != "cancelling" {
		loc := design.ContextLocale()
		if sig, initial := liveElapsedSignal(safeCurrentContext(), emptyText(task.StartedAt), func(elapsed time.Duration) string {
			elapsedText := l10n.Tf(loc, "common.elapsed.running", "duration", formatElapsedDurationFor(loc, elapsed))
			return strings.Join(append(slices.Clone(prefix), elapsedText), " · ")
		}, nil); sig != nil || initial != "" {
			return sig, initial
		}
	}
	if ts := emptyText(task.StartedAt); ts != "" {
		prefix = append(prefix, formatTimestamp(ts))
	}
	if len(prefix) == 0 {
		return nil, taskLabelFor(design.ContextLocale(), task)
	}
	return nil, strings.Join(prefix, " · ")
}

func (s *viewState) benchmarkTaskSubtitle(task core.RunTask) string {
	var eng string
	if speed := task.ContextSpeed; task.Kind == "context_speed" && speed != nil {
		eng = cmp.Or(strings.TrimSpace(speed.DisplayEngine), strings.TrimSpace(speed.Engine))
	} else {
		eng = strings.TrimSpace(task.EngineName)
	}
	parts := appendNonEmpty(nil, eng)
	switch {
	case terminal(task.State):
		if ts := cmp.Or(emptyText(task.FinishedAt), emptyText(task.StartedAt), task.CreatedAt); ts != "" {
			parts = append(parts, formatTimestamp(ts))
		}
	case task.Queued || task.State == "queued":
		if ts := cmp.Or(emptyText(task.StartedAt), task.CreatedAt); ts != "" {
			parts = append(parts, formatTimestamp(ts))
		}
	default:
		parts = appendNonEmpty(parts, s.benchmarkLiveProgressText(task))
	}
	if len(parts) == 0 {
		return taskLabelFor(design.ContextLocale(), task)
	}
	return strings.Join(parts, " · ")
}

func reportAlreadyListed(rep core.ReportSummary, seen map[string]bool) bool {
	if rep.ReportId != "" && seen[rep.ReportId] {
		return true
	}
	for _, run := range rep.RunSummaries {
		if run.RunID != "" && seen[run.RunID] {
			return true
		}
		if strings.TrimSpace(run.RunID) != "" {
			for k := range seen {
				if strings.Contains(k, run.RunID) {
					return true
				}
			}
		}
	}
	return false
}

func taskStatusBadgeMinWidth() float32 {
	return cachedTaskStatusBadgeMinWidth()
}

func sweepStateBadgeMinWidth() float32 {
	return cachedSweepStateBadgeMinWidth()
}

func (s *viewState) renderInterruptedSweepsSection() {
	var interrupted []core.SweepRecord
	for _, rec := range s.sweeps {
		if rec.State == core.SweepStateInterrupted && s.sweepOnActiveNode(rec) {
			interrupted = append(interrupted, rec)
		}
	}
	collapseReveal("benchmarks-interrupted-section", len(interrupted) > 0, 0, func() {
		section(tr("sweep.list.interrupted_group"), func() {
			staggerColumn("benchmarks-interrupted-list", design.TokensOf().Space.Rel.Group, func(items *design.StaggerList) {
				for _, rec := range interrupted {
					recCopy := rec
					items.Item("sweep-int-"+recCopy.ID, func() { s.renderSweepListRow(recCopy) })
				}
			})
		})
	})
}

func (s *viewState) taskRows(key string, lookup sweepRunLookup, build func(items *design.StaggerList, row func(core.RunTask))) {
	staggerColumn(key, design.TokensOf().Space.Rel.Group, func(items *design.StaggerList) {
		build(items, func(task core.RunTask) {
			items.Item("task-"+task.TaskId, func() { s.renderBenchmarkTaskRowWithLookup(task, lookup) })
		})
	})
}
