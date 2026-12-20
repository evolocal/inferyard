package pages

import (
	"cmp"
	"inferyard/studio/internal/design"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderBenchmarkRecentSection(isRemote bool, tasks []core.RunTask, lookup sweepRunLookup) {
	t := design.TokensOf()
	var historyRuns []core.RunSummary
	if !isRemote {
		historyRuns = s.historyRuns()
	}
	vStack(t.Space.Rel.Group, func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.MinHeight(t.Control.MD), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			heading(tr("benchmarks.group.recent"), 3).Style(style.Grow(1))
			if !isRemote && len(historyRuns) > 0 {
				outlineIconButton(remixicon.History, tr("benchmarks.recent.view_all_history")).OnClick(func() {
					s.historyFromFlow, s.benchmarksTab = false, benchmarksTabHistory
					s.notify()
				})
			}
		})
		staggerColumn("benchmarks-recent-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			s.renderBenchmarkRecentItems(items, isRemote, tasks, historyRuns, lookup)
		})
	})
}

type recentBenchmarkListCtx struct {
	items              *design.StaggerList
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

func (s *viewState) appendRecentBenchmarkTasks(rc *recentBenchmarkListCtx, tasks []core.RunTask) bool {
	found := false
	for i, count := 0, 0; i < len(tasks) && count < 5; i++ {
		task := tasks[i]
		if !terminal(task.State) || rc.lookup.sweepIDForTask(task) != "" {
			continue
		}
		found, count = true, count+1
		markRecentTaskSeen(rc, task)
		taskCopy := task
		rc.items.Item("recent-task-"+taskCopy.TaskId, func() { s.renderBenchmarkTaskRowWithLookup(taskCopy, rc.lookup) })
	}
	return found
}

func (s *viewState) appendRecentBenchmarkSweeps(rc *recentBenchmarkListCtx) bool {
	found := false
	for i, count := 0, 0; i < len(s.sweeps) && count < 5; i++ {
		rec := s.sweeps[i]
		if (rec.State != core.SweepStateCompleted && rec.State != core.SweepStateCancelled) || !s.sweepOnActiveNode(rec) {
			continue
		}
		found, count = true, count+1
		recCopy := rec
		rc.items.Item("recent-sweep-"+recCopy.ID, func() { s.renderSweepListRow(recCopy) })
	}
	return found
}

func (s *viewState) appendRecentBenchmarkSpeeds(rc *recentBenchmarkListCtx) bool {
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
		rc.items.Item("recent-speed-"+r.id, func() { s.renderBenchmarkTaskRowWithLookup(speedTask, rc.lookup) })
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

func (s *viewState) appendRecentRemoteReports(rc *recentBenchmarkListCtx) bool {
	found := false
	ureps := s.reportSummaries()
	for i, count := 0, 0; i < len(ureps) && count < 5; i++ {
		urep := ureps[i]
		if remoteUnifiedReportHidden(urep, rc) {
			continue
		}
		found, count = true, count+1
		urepCopy := urep
		rc.items.Item("recent-urep-"+urepCopy.ReportRef, func() { s.renderRecentUnifiedReportRow(urepCopy) })
	}
	return found
}

func (s *viewState) appendRecentLocalReports(rc *recentBenchmarkListCtx) bool {
	found := false
	for i, count := 0, 0; i < len(s.reports) && count < 5; i++ {
		rep := s.reports[i]
		if reportAlreadyListed(rep, rc.seenRuns) || rc.lookup.sweepIDForReport(rep) != "" {
			continue
		}
		found, count = true, count+1
		markRecentReportSeen(rc.seenRuns, rep)
		repCopy := rep
		rc.items.Item("recent-rep-"+cmp.Or(repCopy.ReportId, repCopy.Path), func() { s.renderRecentReportRowWithLookup(repCopy, rc.lookup) })
	}
	return found
}

func (s *viewState) appendRecentHistoryRuns(rc *recentBenchmarkListCtx, historyRuns []core.RunSummary) bool {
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
		rc.items.Item("recent-hist-"+cmp.Or(runCopy.RunId, p), func() { s.renderRecentHistoryRunRowWithLookup(runCopy, rc.lookup) })
	}
	return found
}

func (s *viewState) renderBenchmarkRecentItems(items *design.StaggerList, isRemote bool, tasks []core.RunTask, historyRuns []core.RunSummary, lookup sweepRunLookup) {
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
	mark(s.appendRecentBenchmarkTasks(rc, tasks))
	mark(s.appendRecentBenchmarkSweeps(rc))
	mark(s.appendRecentBenchmarkSpeeds(rc))
	if isRemote {
		mark(s.appendRecentRemoteReports(rc))
	} else {
		mark(s.appendRecentLocalReports(rc))
		mark(s.appendRecentHistoryRuns(rc, historyRuns))
	}
	if !found {
		items.Item("recent-empty", func() { secondaryCaption(tr("benchmarks.group.recent_empty")) })
	}
}

func (s *viewState) renderRecentUnifiedReportRow(rep core.UnifiedReportSummary) {
	t := design.TokensOf()
	compactListRowCard("bench-recent-urep-"+rep.ReportRef, func(iconR float32) listRowOptions {
		return listRowOptions{
			Leading: func() {
				ui.Box().Style(style.Width(32), style.Height(32), style.Radius(iconR), style.NoShrink(true), style.AlignSelf(style.Center), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					design.Icon(remixicon.FileText).Style(style.Width(16), style.Height(16), style.TextColor(t.Color.FgSecondary))
				})
			},
			Title:    reportHeadingFor(rep.ReportSummary),
			Subtitle: reportSubheadingFor(rep.ReportSummary),
			Trailing: func() { smBadge(tr("common.report"), design.StateSuccess, badgeSoft) },
			OnClick: func() {
				s.openReport(rep.ReportRef)
				s.notify()
			},
		}
	}, nil)
}
