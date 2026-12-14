package pages

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func isFailedQuality(quality *string) bool {
	q := emptyText(quality)
	return q == "fail" || q == "failed"
}

func bindCaseItemNavigation(item *caseDetailItem, idx, total int, selectIdx func(int)) {
	item.Index, item.Total = idx, total
	if idx > 0 {
		prev := idx - 1
		item.OnPrev = func() { selectIdx(prev) }
	}
	if idx+1 < total {
		next := idx + 1
		item.OnNext = func() { selectIdx(next) }
	}
}

func detailCaseItem(c *ui.Context, taskID string, item core.CaseProgress, taskRunning bool) caseDetailItem {
	qKind, hasQBadge := reportQualityBadgeKind(item.QualityState)
	cat, dur := "", ""
	if item.Category != nil && *item.Category != "" {
		cat = categoryLabelFor(c, *item.Category)
	}
	if item.DurationMs != nil {
		dur = formatDurationMs(item.DurationMs)
	}
	live := taskRunning && (item.State == "running" || item.State == "starting")
	return caseDetailItem{
		Key: fmt.Sprintf("detail-%s-%s", taskID, item.CaseId), CaseID: item.CaseId, Category: cat,
		StateLabel: stateLabel(item.State), StateKind: caseStateKind(item.State),
		QualityText: caseQuality(item), QualityKind: qKind, HasQualityBadge: hasQBadge,
		DurationText: dur, ErrorCategory: emptyText(item.ErrorCategory),
		Prompt: emptyText(item.Prompt), Response: emptyText(item.Response),
		ExpectedAnswer: emptyText(item.ReferenceAnswer), ShowExpected: isFailedQuality(item.QualityState),
		IsLiveStreaming: live,
	}
}

func reportCaseItem(c *ui.Context, runID string, idx int, req core.ReportRequest) caseDetailItem {
	qKind, hasQBadge := reportQualityBadgeKind(req.Quality)
	dur := ""
	if req.LatencyMS != nil {
		dur = reportScaled(req.LatencyMS, 1000, "s")
	}
	return caseDetailItem{
		Key: fmt.Sprintf("report-%s-%d-%s", runID, idx, req.CaseID), CaseID: reportText(req.CaseID),
		Category:   reportText(categoryLabelFor(c, req.CategoryLabel)),
		StateLabel: reportText(stateLabel(req.State)), StateKind: caseStateKind(req.State),
		QualityText: reportQualityFor(c, req.Quality), QualityKind: qKind, HasQualityBadge: hasQBadge,
		DurationText: dur, Prompt: emptyText(req.Prompt), Response: emptyText(req.Response),
		ExpectedAnswer: emptyText(req.ReferenceAnswer), ShowExpected: isFailedQuality(req.Quality), IsReport: true,
	}
}

func (s *viewState) detailCaseDrawer(c *ui.Context, d *core.RunTaskDetail) {
	open := s.detailCaseID != "" && d != nil && d.Progress != nil
	var item caseDetailItem
	if open {
		cases := d.Progress.Cases
		idx := -1
		for i := range cases {
			if cases[i].CaseId == s.detailCaseID {
				idx = i
				break
			}
		}
		if idx < 0 {
			open, s.detailCaseID = false, ""
		} else {
			s.casesTable.selectedKey = cases[idx].CaseId
			taskRunning := d.Task.State != "" && !terminal(d.Task.State)
			item = detailCaseItem(c, d.Task.TaskId, cases[idx], taskRunning)
			bindCaseItemNavigation(&item, idx, len(cases), func(next int) {
				s.detailCaseID, s.casesTable.selectedKey, s.casesTablePage = cases[next].CaseId, cases[next].CaseId, next/50
			})
		}
	}
	s.caseDetailDrawer(c, "detail-case-drawer", &open, item)
	if !open {
		s.detailCaseID = ""
	}
}

func (s *viewState) reportCaseDrawer(c *ui.Context, report *reportViewState, run core.ReportRun) {
	open := report != nil && report.detailCaseOpen && report.detailCaseIndex >= 0 && report.detailCaseIndex < len(run.Requests)
	var item caseDetailItem
	if open {
		idx := report.detailCaseIndex
		report.requests.selectedKey = idx
		item = reportCaseItem(c, run.Source.RunID, idx, run.Requests[idx])
		bindCaseItemNavigation(&item, idx, len(run.Requests), func(next int) {
			report.detailCaseIndex, report.requests.selectedKey, report.requestsPage = next, next, next/reportRequestPageSize
		})
	}
	s.caseDetailDrawer(c, "report-case-drawer", &open, item)
	if !open && report != nil {
		report.detailCaseOpen, report.detailCaseIndex = false, -1
	}
}
