package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	benchmarksTabTasks = iota
	benchmarksTabHistory
)

func historyStatusKind(status string) design.StateKind {
	switch status {
	case "complete", "completed":
		return design.StateSuccess
	case "partial", "dirty", "run_incomplete":
		return design.StateWarning
	case "failed", "invalid":
		return design.StateDanger
	default:
		return design.StateNeutral
	}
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

func historyStarted(r core.RunSummary) string {
	if raw := strings.TrimSpace(emptyText(r.StartedAt)); raw != "" {
		return formatTimestamp(raw)
	}
	return "—"
}

func (s *viewState) filterHistoryRuns(runs []core.RunSummary) []core.RunSummary {
	q, filter := strings.ToLower(strings.TrimSpace(s.historyQuery)), s.historyStatusFilter
	if q == "" && filter == "" {
		return runs
	}
	lookup := s.buildSweepRunLookup()
	out := make([]core.RunSummary, 0, len(runs))
	for _, r := range runs {
		switch filter {
		case "complete":
			if r.Status != "complete" && r.Status != "completed" {
				continue
			}
		case "incomplete":
			if r.Status == "complete" || r.Status == "completed" {
				continue
			}
		case "resumable":
			if !s.canResumeHistoryRun(r) {
				continue
			}
		}
		if q != "" {
			sweepTag := ""
			if sid := lookup.sweepIDForRun(r); sid != "" {
				sweepTag = "sweep " + l10n.TR("sweep.history.badge") + " " + sid
			}
			haystack := strings.ToLower(strings.Join([]string{
				r.RunId, emptyText(r.ModelName), emptyText(r.Bundle), emptyText(r.Engine),
				emptyText(r.Backend), core.ComputeBackendLabel(emptyText(r.Backend)), emptyText(r.BatchId), sweepTag,
			}, " "))
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

func (s *viewState) openHistoryRunDetail(path string) { s.historyDetailPath = path }

func (s *viewState) findHistoryRunByPath(path string) (core.RunSummary, bool) {
	if path != "" {
		for _, r := range s.historyRuns() {
			if r.Path == path {
				return r, true
			}
		}
	}
	return core.RunSummary{}, false
}

func (s *viewState) findBatchForHistoryRun(path string) *core.BatchSummary {
	for i := range s.history.Batches {
		if slices.ContainsFunc(s.history.Batches[i].Runs, func(r core.RunSummary) bool { return r.Path == path }) {
			return &s.history.Batches[i]
		}
	}
	return nil
}

func (s *viewState) findReportForRun(r core.RunSummary) string {
	targetPath := cleanMatchPath(r.Path)
	for _, rep := range s.reports {
		if rep.Unreadable {
			continue
		}
		if r.RunId != "" && slices.Contains(rep.RunIds, r.RunId) {
			return rep.ReportId
		}
		if targetPath != "" && slices.ContainsFunc(rep.RunPaths, func(rp *string) bool { return cleanMatchPath(emptyText(rp)) == targetPath }) {
			return rep.ReportId
		}
	}
	return ""
}

func (s *viewState) findTaskForHistoryRun(r core.RunSummary) *core.RunTask {
	targetPath := cleanMatchPath(r.Path)
	if targetPath == "" {
		return nil
	}
	for i := range s.tasks {
		if cleanMatchPath(emptyText(s.tasks[i].RunPath)) == targetPath {
			return &s.tasks[i]
		}
	}
	return nil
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
		reportID := report.ReportId
		s.updateView(func() {
			s.lastManualReportID = reportID
			s.resolveProgressToast(toastID, l10n.T(loc, "common.report_ready"), l10n.T(loc, "common.action.view_report"), func() {
				s.openReport(reportID)
			})
		})
		return "", nil
	})
}

func (s *viewState) rerunFromHistoryRun(r core.RunSummary) {
	s.historyDetailPath = ""
	eng, mod := s.resolveHistoryRerunSelection(r)
	wantBundle := strings.TrimSpace(emptyText(r.Bundle))
	s.newBenchmarkWithSelection(eng, mod)
	if wantBundle != "" && s.progress != nil && slices.ContainsFunc(s.progress.Bundles, func(b inferyard.BundleProgress) bool { return b.Bundle == wantBundle }) {
		s.selectedBundles = map[string]bool{wantBundle: true}
	}
}

func (s *viewState) historyOverlays() {
	s.historyRunDrawer()
	s.reportSourcesDialog()
}

func (s *viewState) historyView() {
	runs := s.historyRuns()
	filtered := s.filterHistoryRuns(runs)
	filterOptions := []design.NativeSelectOption[string]{
		{Value: "", Label: tr("dashboard.history.filter.all")},
		{Value: "complete", Label: tr("common.state.complete")},
		{Value: "incomplete", Label: tr("common.state.incomplete")},
		{Value: "resumable", Label: tr("dashboard.history.badge_resumable")},
	}
	var emptyAction func()
	if !s.environmentMissing() && !s.roundWorkActive() {
		emptyAction = func() {
			primaryButton(tr("benchmarks.action.new")).OnClick(func() { s.newBenchmark(); s.notify() })
		}
	}
	filterableTable(filterableTableOptions{
		SearchPlaceholder: tr("dashboard.history.search_placeholder"),
		Query:             &s.historyQuery,
		Filters: func() {
			segmentedControl(tr("dashboard.history.filter_label"), &s.historyStatusFilter, filterOptions)
		},
		Actions: func() {
			ui.Box().Style(style.Grow(1))
			refreshIconButton(tr("dashboard.history.refresh"), s.refreshing).Disabled(s.busy).OnClick(func() { s.refreshAction(); s.notify() })
			outlineIconButton(remixicon.Plus, tr("reports.action.create_from_history")).Disabled(len(runs) == 0).OnClick(func() {
				s.reportDialogOpen, s.reportDiscardConfirm = true, false
				s.notify()
			})
		},
		HasActiveFilters: s.historyStatusFilter != "",
		OnClearFilters:   func() { s.historyQuery, s.historyStatusFilter = "", ""; s.notify() },
		TotalCount:       len(runs), FilteredCount: len(filtered),
		EmptyTitle: tr("dashboard.history.empty_title"), EmptyDescription: tr("dashboard.history.empty_desc"), EmptyAction: emptyAction,
		Table: func() { s.renderHistoryTable(filtered) },
	})
	s.renderHistoryMetadataFooter()
}

type historyRunDrawerOpenKey struct{}

func (s *viewState) historyRunDrawer() {
	if s.historyDetailPath == "" {
		return
	}
	run, ok := s.findHistoryRunByPath(s.historyDetailPath)
	if !ok {
		s.historyDetailPath = ""
		return
	}
	open := pageWindowState(historyRunDrawerOpenKey{}, func() bool { return true })
	if open == nil {
		v := true
		open = &v
	}
	*open = true
	sweepID, sweepAmbiguous := s.sweepAttributionForRun(run)
	drawer(open, drawerOptions{
		Label:          tr("shell.page.run_detail"),
		Title:          historyModel(run),
		ID:             run.RunId,
		CopyableID:     true,
		ScrollKey:      "history-drawer-scroll-" + run.Path,
		Width:          currentTheme().Space(138),
		GuardClose:     true,
		OnCloseAttempt: func() { s.historyDetailPath = ""; s.notify() },
		HeaderTools:    func() { s.renderHistoryDrawerHeaderTools(run, sweepID) },
		Footer:         func() { s.renderHistoryDrawerFooter(run) },
	}, func(panel ui.Element) {
		panel.Key("history-run-drawer")
		s.renderHistoryDrawerBody(run, sweepID, sweepAmbiguous)
	})
}
