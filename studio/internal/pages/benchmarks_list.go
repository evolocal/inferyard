package pages

import (
	"cmp"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) openBenchmarksFlow() {
	s.benchFlowOpen = true
	s.navigateTo("benchmarks", "")
}

func (s *viewState) benchmarksView(c *ui.Context) {
	if s.remoteView() {
		switch {
		case s.benchFlowOpen:
			s.remoteBenchmarkFlowView(c)
		case s.openedSweepID() != "":
			s.sweepResultView(c)
		default:
			s.benchmarksListView(c)
		}
		return
	}
	if s.newTaskPending {
		s.dashboardView(c)
		return
	}
	if !s.benchFlowOpen && s.openedSweepID() != "" {
		s.sweepResultView(c)
		return
	}
	defer s.historyOverlays(c)
	if s.benchFlowOpen && !s.environmentMissing() {
		s.dashboardView(c)
		return
	}
	s.benchmarksListView(c)
}

func (s *viewState) benchmarksListView(c *ui.Context) {
	t := tokens(c)
	isRemote, node := s.remoteView(), s.activeNode()
	if isRemote || s.benchmarksTab < benchmarksTabTasks || s.benchmarksTab > benchmarksTabHistory {
		s.benchmarksTab = benchmarksTabTasks
	}

	collapseReveal(c, "benchmarks-remote-offline-"+node.Record.NodeID, isRemote && !node.Online, 0, func() {
		s.libraryRemoteOfflineStrip(c, node)
	})
	if isRemote {
		s.benchmarksTasksTabView(c)
		return
	}

	ui.Column(c.Key("benchmarks-tabs")).FillWidth().Gap(t.Space.Rel.Section).Children(func() {
		s.pageUnderlineTabs(c, &s.benchmarksTab, tr(c, "benchmarks.tab.tasks"), tr(c, "reports.tab.history"))
		if s.benchmarksTab != benchmarksTabHistory {
			s.historyFromFlow = false
		}
		tabPanel(c, "benchmarks", s.benchmarksTab, t.Space.Rel.Section, func() {
			if s.benchmarksTab == benchmarksTabHistory {
				vStack(c, t.Space.Rel.Tight, func() {
					errorView(c, s.historyError)
					errorView(c, s.sweepsError)
					s.historyView(c)
				})
				return
			}
			s.benchmarksTasksTabView(c)
		})
	})
}

func (s *viewState) benchmarksTasksTabView(c *ui.Context) {
	t := tokens(c)
	isRemote, tasks := s.remoteView(), s.activeBenchmarkTasks()
	var extraSpeed core.RunTask
	var hasExtraSpeed bool
	if !isRemote {
		extraSpeed, hasExtraSpeed = s.unlistedCurrentSpeedTask()
	}
	if !isRemote && s.sweepsError != nil {
		errorView(c, s.sweepsError)
	}
	lookup := s.buildSweepRunLookup()
	section(c, tr(c, "benchmarks.group.running"), func() {
		s.taskRows(c, "benchmarks-running-list", lookup, func(items *staggerList, row func(core.RunTask)) {
			found, absorbedTasks := s.renderRunningSweeps(c, items, tasks, lookup)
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
				items.item("active-flow", func() { s.renderActiveFlowRow(c) })
			}
			if !found {
				items.item("running-empty", func() {
					applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
						Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).Children(func() {
						components.Icon(c, remixicon.Play).Size(14, 14).TextColor(t.Color.FgTertiary)
						secondaryCaption(c, tr(c, "benchmarks.group.running_empty"))
					})
				})
			}
		})
	})

	s.renderInterruptedSweepsSection(c)

	var queuedTasks []core.RunTask
	for _, task := range tasks {
		if !terminal(task.State) && (task.Queued || task.State == "queued") {
			queuedTasks = append(queuedTasks, task)
		}
	}
	if hasExtraSpeed && extraSpeed.Queued {
		queuedTasks = append(queuedTasks, extraSpeed)
	}
	collapseReveal(c, "benchmarks-queued-section", len(queuedTasks) > 0, 0, func() {
		section(c, tr(c, "common.task.queued"), func() {
			s.taskRows(c, "benchmarks-queued-list", lookup, func(_ *staggerList, row func(core.RunTask)) {
				for _, task := range queuedTasks {
					row(task)
				}
			})
		})
	})

	s.renderBenchmarkRecentSection(c, isRemote, tasks, lookup)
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

func (s *viewState) renderActiveFlowRow(c *ui.Context) {
	title := cmp.Or(s.model, tr(c, "dashboard.title"))
	sub := joinParts(appendNonEmpty(nil, s.engine, tr(c, "benchmarks.badge.active_flow")))
	compactListRowCard(c, "bench-active-flow", func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading:        func() { engineIconBox(c, s.engineIconHint(s.engine), 32, iconR) },
			Title:          title,
			Subtitle:       sub,
			MiddleTruncate: true,
			Trailing: func() {
				computeBackendBadge(c, s.engineComputeBackendByName(s.engine))
				smBadge(c, tr(c, "benchmarks.badge.active_flow"), stateActive, badgeDot)
			},
			OnClick: func() { s.benchFlowOpen = true },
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

func (s *viewState) renderBenchmarkTaskRowWithLookup(c *ui.Context, task core.RunTask, lookup sweepRunLookup) {
	t := tokens(c)
	task = s.effectiveLiveTask(lookup.enrichTaskForDisplay(task))
	title, sub := benchmarkTaskTitle(c, task), s.benchmarkTaskSubtitle(c, task)
	engName := benchmarkTaskEngineName(task)
	isLive := !terminal(task.State) && !task.Queued && task.State != "queued"
	iconEngName := s.benchmarkTaskIconEngine(task, engName, isLive)
	liveProgress := s.benchmarkTaskLiveProgress(task, isLive)
	sweepID, openedSweep := lookup.sweepIDForTask(task), false
	compactListRowCard(c, "bench-task-"+task.TaskId, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading:        func() { engineIconBox(c, s.engineIconHint(iconEngName), 32, iconR) },
			Title:          title,
			Subtitle:       sub,
			MiddleTruncate: true,
			Trailing:       func() { s.renderBenchmarkTaskTrailing(c, task, engName, sweepID, &openedSweep) },
			OnClick:        func() { s.handleBenchmarkTaskClick(task, openedSweep) },
		}
	}, func(_ float32) {
		collapseReveal(c, "bench-task-progress-"+task.TaskId, isLive, 0, func() {
			ui.Box(c).FillWidth().Padding(0, t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.NestedX).Children(func() {
				progressBar(c, liveProgress, title).Height(4)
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

func (s *viewState) renderBenchmarkTaskTrailing(c *ui.Context, task core.RunTask, engName, sweepID string, openedSweep *bool) {
	taskBackend := task.Backend
	if taskBackend == "" && engName != "" && (!s.remoteView() || task.Kind == "context_speed") {
		taskBackend = s.engineComputeBackendByName(engName)
	}
	if core.ComputeBackendLabel(taskBackend) != "" {
		ui.Box(c.Key("bench-task-backend-" + task.TaskId)).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
			computeBackendBadge(c, taskBackend)
		})
	}
	if sweepID != "" {
		clicked := false
		ui.Box(c.Key("bench-task-sweep-wrap-" + task.TaskId)).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
			clicked = sweepHistoryBadgeClicked(c, "bench-task-sweep-"+task.TaskId)
		})
		if clicked {
			*openedSweep = true
			s.openSweepFromHistory(sweepID, false)
		}
	}
	collapseExclusivityBadge(c, "bench-task-excl-"+task.TaskId, task.Exclusivity)
	ui.Box(c.Key("bench-task-status-" + task.TaskId)).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
		smBadge(c, taskLabelFor(contextLocale(c), task), runTaskStateKind(task), badgeDot).MinWidth(taskStatusBadgeMinWidth(c))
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

func (s *viewState) benchmarkLiveProgressText(c *ui.Context, task core.RunTask) string {
	var parts []string
	if task.ContextSpeed != nil && task.ContextSpeed.Stage == "measuring" {
		parts = append(parts, trf(c, "speed.task.completed_count", "completed", task.ContextSpeed.Completed))
	} else if prog := s.activeTaskProgress(task); prog != nil && prog.Total != nil && *prog.Total > 0 {
		parts = append(parts, trf(c, "dashboard.run.cases_progress", "done", prog.Done, "total", *prog.Total))
	}
	if task.State != "cancelling" {
		if elapsed := s.formatTaskElapsed(c, emptyText(task.StartedAt)); elapsed != "" {
			parts = append(parts, elapsed)
		} else if ts := emptyText(task.StartedAt); ts != "" {
			parts = append(parts, formatTimestamp(ts))
		}
	} else if ts := emptyText(task.StartedAt); ts != "" {
		parts = append(parts, formatTimestamp(ts))
	}
	return strings.Join(parts, " · ")
}

func (s *viewState) benchmarkTaskSubtitle(c *ui.Context, task core.RunTask) string {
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
		parts = appendNonEmpty(parts, s.benchmarkLiveProgressText(c, task))
	}
	if len(parts) == 0 {
		return taskLabelFor(contextLocale(c), task)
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

func taskStatusBadgeMinWidth(c *ui.Context) float32 {
	return cachedTaskStatusBadgeMinWidth(c)
}

func sweepStateBadgeMinWidth(c *ui.Context) float32 {
	return cachedSweepStateBadgeMinWidth(c)
}

func (s *viewState) renderInterruptedSweepsSection(c *ui.Context) {
	var interrupted []core.SweepRecord
	for _, rec := range s.sweeps {
		if rec.State == core.SweepStateInterrupted && s.sweepOnActiveNode(rec) {
			interrupted = append(interrupted, rec)
		}
	}
	collapseReveal(c, "benchmarks-interrupted-section", len(interrupted) > 0, 0, func() {
		section(c, tr(c, "sweep.list.interrupted_group"), func() {
			staggerColumn(c, "benchmarks-interrupted-list", tokens(c).Space.Rel.Group, func(items *staggerList) {
				for _, rec := range interrupted {
					recCopy := rec
					items.item("sweep-int-"+recCopy.ID, func() { s.renderSweepListRow(c, recCopy) })
				}
			})
		})
	})
}

func (s *viewState) taskRows(c *ui.Context, key string, lookup sweepRunLookup, build func(items *staggerList, row func(core.RunTask))) {
	staggerColumn(c, key, tokens(c).Space.Rel.Group, func(items *staggerList) {
		build(items, func(task core.RunTask) {
			items.item("task-"+task.TaskId, func() { s.renderBenchmarkTaskRowWithLookup(c, task, lookup) })
		})
	})
}
