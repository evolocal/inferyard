package pages

import (
	"cmp"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderBenchmarkRecentSection(c *ui.Context, isRemote bool, tasks []core.RunTask, lookup sweepRunLookup) {
	t := tokens(c)
	var historyRuns []core.RunSummary
	if !isRemote {
		historyRuns = s.historyRuns()
	}
	vStack(c, t.Space.Rel.Group, func() {
		studioTooltipGroup(c, ui.Row(c).FillWidth().MinHeight(t.Control.MD).AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
			heading(c, tr(c, "benchmarks.group.recent"), 3).Grow(1)
			if !isRemote && len(historyRuns) > 0 {
				outlineIconButton(c, remixicon.History, tr(c, "benchmarks.recent.view_all_history")).OnClick(func() {
					s.historyFromFlow, s.benchmarksTab = false, benchmarksTabHistory
				})
			}
		})
		staggerColumn(c, "benchmarks-recent-list", t.Space.Rel.Group, func(items *staggerList) {
			s.renderBenchmarkRecentItems(c, items, isRemote, tasks, historyRuns, lookup)
		})
	})
}

type recentBenchmarkListCtx struct {
	items              *staggerList
	isRemote           bool
	nodeID             string
	seenRuns           map[string]bool
	remoteReportByTask map[string]string
	lookup             sweepRunLookup
}

func (s *viewState) buildRemoteReportByTask(isRemote bool) map[string]string {
	out := map[string]string{}
	if !isRemote {
		return out
	}
	for _, job := range s.activeNode().Jobs {
		if job.Task.TaskId != "" && job.RemoteReportID != "" {
			out[job.Task.TaskId] = job.RemoteReportID
		}
	}
	return out
}

func markRecentTaskSeen(rc *recentBenchmarkListCtx, task core.RunTask) {
	if p := cleanMatchPath(emptyText(task.RunPath)); p != "" {
		rc.seenRuns[p] = true
	}
	if task.TaskId != "" {
		rc.seenRuns[task.TaskId] = true
		if repID := rc.remoteReportByTask[task.TaskId]; repID != "" {
			rc.seenRuns[repID], rc.seenRuns[core.RemoteReportReference(rc.nodeID, repID)] = true, true
		}
	}
	if rid := emptyText(task.RunId); rid != "" {
		rc.seenRuns[rid] = true
	}
}

func markRecentReportSeen(seenRuns map[string]bool, rep core.ReportSummary) {
	for _, rid := range rep.RunIds {
		if rid != "" {
			seenRuns[rid] = true
		}
	}
	for _, rp := range rep.RunPaths {
		if p := cleanMatchPath(emptyText(rp)); p != "" {
			seenRuns[p] = true
		}
	}
}

func (s *viewState) appendRecentBenchmarkTasks(c *ui.Context, rc *recentBenchmarkListCtx, tasks []core.RunTask) bool {
	found := false
	for i, count := 0, 0; i < len(tasks) && count < 5; i++ {
		task := tasks[i]
		if !terminal(task.State) || rc.lookup.sweepIDForTask(task) != "" {
			continue
		}
		found, count = true, count+1
		markRecentTaskSeen(rc, task)
		taskCopy := task
		rc.items.item("recent-task-"+taskCopy.TaskId, func() { s.renderBenchmarkTaskRowWithLookup(c, taskCopy, rc.lookup) })
	}
	return found
}

func (s *viewState) appendRecentBenchmarkSweeps(c *ui.Context, rc *recentBenchmarkListCtx) bool {
	found := false
	for i, count := 0, 0; i < len(s.sweeps) && count < 5; i++ {
		rec := s.sweeps[i]
		if (rec.State != core.SweepStateCompleted && rec.State != core.SweepStateCancelled) || !s.sweepOnActiveNode(rec) {
			continue
		}
		found, count = true, count+1
		recCopy := rec
		rc.items.item("recent-sweep-"+recCopy.ID, func() { s.renderSweepListRow(c, recCopy) })
	}
	return found
}

func (s *viewState) appendRecentBenchmarkSpeeds(c *ui.Context, rc *recentBenchmarkListCtx) bool {
	if rc.isRemote || s.speed == nil {
		return false
	}
	found := false
	for i, count := 0, 0; i < len(s.speed.history) && count < 5; i++ {
		r := s.speed.history[i]
		if r == nil || r.nodeID != "" || r.active() || rc.seenRuns[r.id] {
			continue
		}
		found, count, rc.seenRuns[r.id] = true, count+1, true
		speedTask := r.toRunTask()
		rc.items.item("recent-speed-"+r.id, func() { s.renderBenchmarkTaskRowWithLookup(c, speedTask, rc.lookup) })
	}
	return found
}

func remoteUnifiedReportHidden(urep core.UnifiedReportSummary, rc *recentBenchmarkListCtx) bool {
	if urep.NodeID != rc.nodeID || rc.seenRuns[urep.ReportRef] {
		return true
	}
	if urep.RemoteReportID != "" && rc.seenRuns[urep.RemoteReportID] {
		return true
	}
	return reportAlreadyListed(urep.ReportSummary, rc.seenRuns) || rc.lookup.sweepIDForUnifiedReport(urep) != ""
}

func (s *viewState) appendRecentRemoteReports(c *ui.Context, rc *recentBenchmarkListCtx) bool {
	found := false
	ureps := s.reportSummaries()
	for i, count := 0, 0; i < len(ureps) && count < 5; i++ {
		urep := ureps[i]
		if remoteUnifiedReportHidden(urep, rc) {
			continue
		}
		found, count = true, count+1
		urepCopy := urep
		rc.items.item("recent-urep-"+urepCopy.ReportRef, func() { s.renderRecentUnifiedReportRow(c, urepCopy) })
	}
	return found
}

func (s *viewState) appendRecentLocalReports(c *ui.Context, rc *recentBenchmarkListCtx) bool {
	found := false
	for i, count := 0, 0; i < len(s.reports) && count < 5; i++ {
		rep := s.reports[i]
		if reportAlreadyListed(rep, rc.seenRuns) || rc.lookup.sweepIDForReport(rep) != "" {
			continue
		}
		found, count = true, count+1
		markRecentReportSeen(rc.seenRuns, rep)
		repCopy := rep
		rc.items.item("recent-rep-"+cmp.Or(repCopy.ReportId, repCopy.Path), func() { s.renderRecentReportRowWithLookup(c, repCopy, rc.lookup) })
	}
	return found
}

func (s *viewState) appendRecentHistoryRuns(c *ui.Context, rc *recentBenchmarkListCtx, historyRuns []core.RunSummary) bool {
	found := false
	for i, count := 0, 0; i < len(historyRuns) && count < 5; i++ {
		r := historyRuns[i]
		p := cleanMatchPath(r.Path)
		if (p != "" && rc.seenRuns[p]) || (r.RunId != "" && rc.seenRuns[r.RunId]) || rc.lookup.sweepIDForRun(r) != "" {
			continue
		}
		found, count = true, count+1
		if p != "" {
			rc.seenRuns[p] = true
		}
		if r.RunId != "" {
			rc.seenRuns[r.RunId] = true
		}
		runCopy := r
		rc.items.item("recent-hist-"+cmp.Or(runCopy.RunId, p), func() { s.renderRecentHistoryRunRowWithLookup(c, runCopy, rc.lookup) })
	}
	return found
}

func (s *viewState) renderBenchmarkRecentItems(c *ui.Context, items *staggerList, isRemote bool, tasks []core.RunTask, historyRuns []core.RunSummary, lookup sweepRunLookup) {
	rc := &recentBenchmarkListCtx{
		items:              items,
		isRemote:           isRemote,
		nodeID:             s.activeNodeID(),
		seenRuns:           map[string]bool{},
		remoteReportByTask: s.buildRemoteReportByTask(isRemote),
		lookup:             lookup,
	}
	found := false
	mark := func(ok bool) {
		if ok {
			found = true
		}
	}
	mark(s.appendRecentBenchmarkTasks(c, rc, tasks))
	mark(s.appendRecentBenchmarkSweeps(c, rc))
	mark(s.appendRecentBenchmarkSpeeds(c, rc))
	if isRemote {
		mark(s.appendRecentRemoteReports(c, rc))
	} else {
		mark(s.appendRecentLocalReports(c, rc))
		mark(s.appendRecentHistoryRuns(c, rc, historyRuns))
	}
	if !found {
		items.item("recent-empty", func() { secondaryCaption(c, tr(c, "benchmarks.group.recent_empty")) })
	}
}

func (s *viewState) renderRecentUnifiedReportRow(c *ui.Context, rep core.UnifiedReportSummary) {
	t := tokens(c)
	compactListRowCard(c, "bench-recent-urep-"+rep.ReportRef, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() {
				ui.Box(c).Size(32, 32).Radius(iconR).Shrink(0).AlignSelf(ui.Center).
					Background(t.Color.Sunken).Border(1, t.Color.BorderSubtle).
					AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					components.Icon(c, remixicon.FileText).Size(16, 16).TextColor(t.Color.FgSecondary)
				})
			},
			Title:    reportHeadingFor(c, rep.ReportSummary),
			Subtitle: reportSubheadingFor(c, rep.ReportSummary),
			Trailing: func() { smBadge(c, tr(c, "common.report"), stateSuccess, badgeSoft) },
			OnClick:  func() { s.openReport(rep.ReportRef) },
		}
	}, nil)
}
