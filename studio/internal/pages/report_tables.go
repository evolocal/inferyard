package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

var canonicalCategoryKeys = [][2]string{
	{"instruction", "common.category.instruction"}, {"extraction", "common.category.extraction"},
	{"qa", "common.category.qa"}, {"math", "common.category.math"},
	{"classification", "common.category.classification"}, {"structured", "common.category.structured"},
	{"os_windows", "common.category.os_windows"}, {"os_linux", "common.category.os_linux"},
	{"os_macos", "common.category.os_macos"},
	{"svg", "common.category.svg"},
}

func categoryLabelFor(idOrLabel string) string {
	trimmed := strings.TrimSpace(idOrLabel)
	if trimmed == "" {
		return ""
	}
	for _, pair := range canonicalCategoryKeys {
		if strings.EqualFold(trimmed, pair[0]) || trimmed == l10n.T(l10n.LanguageZhHans, pair[1]) || strings.EqualFold(trimmed, l10n.T(l10n.LanguageEn, pair[1])) {
			return tr(pair[1])
		}
	}
	return trimmed
}

func (r *reportViewState) categoryView(run core.ReportRun) {
	c := ui.Current()
	t, categories := design.TokensOf(), run.Dashboard.Categories
	var trailing func()
	if len(categories) > 0 {
		trailing = func() {
			smBadge(trf("reports.tables.categories.count", "count", len(categories)), design.StateNeutral, badgeSoft)
		}
	}
	reportSectionCard(remixicon.Layers, tr("reports.tables.categories.title"), trailing, func() {
		if len(categories) == 0 {
			secondaryCaption(tr("reports.tables.categories.empty"))
			return
		}
		columns := []ui.TableColumn{
			{Title: tr("common.col.category"), MinWidth: c.Theme().Rem(12)},
			numericColumnOf(ui.TableColumn{Title: tr("reports.metrics.answer_pass_detail"), MinWidth: c.Theme().Rem(14)}),
		}
		if slices.ContainsFunc(categories, func(cat core.ReportCategory) bool { return cat.Rate.Excluded == nil || *cat.Rate.Excluded > 0 }) {
			columns = append(columns, numericColumnOf(ui.TableColumn{Title: tr("reports.tables.col_excluded"), MinWidth: c.Theme().Rem(5)}))
		}
		selectableTable(&r.categories, func(i int) any { return categories[i].ID }, func(i int) string {
			return cmp.Or(categoryLabelFor(categories[i].ID), categoryLabelFor(categories[i].Label))
		})
		design.ApplyMaterial(ui.Box().Style(s.Width(s.Fill), s.MinWidth(0), s.Overflow(s.Clip)), design.MaterialInset).Children(func() {
			pageTable(&r.categories, tr("reports.tables.categories.aria_label"), columns, len(categories), func(row, col int) {
				category := categories[row]
				label := categoryLabelFor(category.ID)
				if label == "" || label == category.ID {
					label = cmp.Or(categoryLabelFor(category.Label), label)
				}
				switch col {
				case 0:
					catLabel := reportText(label)
					catEl := ui.Text(catLabel).Style(s.FontWeight(s.Bold), s.MinWidth(0), s.SingleLine(true))
					hoverTooltipIfTruncated(catEl, catLabel, catLabel, t.Type.Body, 700)
				case 1:
					hCenter(t.Space.Rel.Tight, func() {
						ui.Text(reportRate(category.Rate)).Style(s.FontWeight(s.Bold), s.FontFeatures("tnum"), s.NoShrink(true), s.SingleLine(true))
						if run.Dashboard.Quality.Complete && category.Rate.Numerator != nil && category.Rate.Denominator != nil && *category.Rate.Denominator > 0 {
							ratio := float64(*category.Rate.Numerator) / float64(*category.Rate.Denominator)
							captionNum(fmt.Sprintf("%.0f%%", ratio*100)).Style(s.NoShrink(true), s.SingleLine(true))
							reportRatioBar(ratio, 64, 6, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid))
						}
					})
				case 2:
					hasExcl := category.Rate.Excluded != nil && *category.Rate.Excluded > 0
					ui.Text(reportNumber(category.Rate.Excluded)).Style(s.FontFeatures("tnum"), s.TextColor(pick(hasExcl, design.StateScale(design.StateWarning).Fg, t.Color.FgTertiary)), s.SingleLine(true))
				}
			}).Key("report-categories").Style(s.MaxHeight(currentTheme().Space(10)*8 + currentTheme().Space(9)))
		})
	})
}

const reportRequestPageSize = 50

type indexedReportRequest struct {
	origIndex int
	request   core.ReportRequest
}

func filterReportRequests(requests []core.ReportRequest, query, qualityFilter string) []indexedReportRequest {
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]indexedReportRequest, 0, len(requests))
	for i, req := range requests {
		qRaw := emptyText(req.Quality)
		if (qualityFilter == "pass" || qualityFilter == "fail" || qualityFilter == "unscorable") && qRaw != qualityFilter {
			continue
		}
		if q != "" {
			haystack := strings.ToLower(req.CaseID + " " + req.CategoryLabel + " " + categoryLabelFor(req.CategoryLabel) + " " + req.State + " " + qRaw)
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		out = append(out, indexedReportRequest{origIndex: i, request: req})
	}
	return out
}

func reportQualityBadgeKind(value *string) (design.StateKind, bool) {
	if value == nil {
		return design.StateNeutral, false
	}
	switch *value {
	case "pass":
		return design.StateSuccess, true
	case "fail":
		return design.StateDanger, true
	case "unscorable":
		return design.StateWarning, true
	default:
		return design.StateNeutral, false
	}
}

func reportRequestQualityFlags(requests []core.ReportRequest) (hasScored, hasUnscorable bool) {
	for _, req := range requests {
		if q := emptyText(req.Quality); q == "pass" || q == "fail" || q == "unscorable" {
			hasScored = true
			if q == "unscorable" {
				hasUnscorable = true
			}
		}
	}
	return hasScored, hasUnscorable
}

func (r *reportViewState) requestView(run core.ReportRun) {
	requests := run.Requests
	totalCount := len(requests)
	filtered := r.filteredRequests(requests)
	filteredCount := len(filtered)
	pages := max(1, (filteredCount+reportRequestPageSize-1)/reportRequestPageSize)
	r.requestsPage = min(max(0, r.requestsPage), pages-1)

	var trailing func()
	if totalCount > 0 {
		trailing = func() { r.requestViewTrailing(totalCount, filteredCount, pages) }
	}

	reportSectionCard(remixicon.FileText, tr("reports.tables.requests.title"), trailing, func() {
		if totalCount == 0 {
			secondaryCaption(tr("reports.tables.requests.empty"))
			return
		}
		if r.requestFilterToolbar(requests) {
			r.requestsPage = 0
			filtered = r.filteredRequests(requests)
		}
		r.requestTableBody(filtered)
	})
}

func (r *reportViewState) requestViewTrailing(totalCount, filteredCount, pages int) {
	c := ui.Current()
	t := design.TokensOf()
	design.TooltipGroup(ui.Row().Style(s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)), func() {
		totalLabel := trf("reports.tables.requests.total", "count", totalCount)
		badgeText := pick(filteredCount != totalCount, fmt.Sprintf("%d / %s", filteredCount, totalLabel), totalLabel)
		badgeMinW := tabularSampleWidth(fmt.Sprintf("%d / %s", totalCount, totalLabel), c.Theme().Rem(.86), 400) + t.Space.Rel.Tight*2
		smBadge(badgeText, design.StateNeutral, badgeSoft).Style(s.MinWidth(badgeMinW))
		maxPages := max(1, (totalCount+reportRequestPageSize-1)/reportRequestPageSize)
		pageSample := trf("chart.table.page_status", "page", maxPages, "totalPages", maxPages, "count", totalCount)
		ui.Box().Style(s.MinWidth(tabularSampleWidth(pageSample, t.Type.Caption, 400)), s.NoShrink(true), s.Align(s.End)).Children(func() {
			captionNum(trf("chart.table.page_status", "page", r.requestsPage+1, "totalPages", pages, "count", filteredCount)).Style(s.SingleLine(true))
		})
		renderPagerArrows(&r.requestsPage, pages, tr("common.pagination.prev_cases"), tr("common.pagination.next_cases"))
	})
}

func (r *reportViewState) requestFilterToolbar(requests []core.ReportRequest) bool {
	t := design.TokensOf()
	hasScored, hasUnscorable := r.requestQualityFlags(requests)
	activeFilter := strings.TrimSpace(r.requestsQuery) != "" || r.requestsFilter != ""
	if len(requests) < 5 && !hasScored && !activeFilter {
		return false
	}
	prevQuery, prevFilter := r.requestsQuery, r.requestsFilter
	_ = bindSignal(&r.requestsQuery, true, func(string) { r.requestsPage = 0 })
	_ = bindSignal(&r.requestsFilter, true, func(string) { r.requestsPage = 0 })
	hWrapCenter(t.Space.Rel.Tight, func() {
		searchQueryBox(&r.requestsQuery, tr("reports.tables.requests.search_placeholder"), 220)
		if hasScored || r.requestsFilter != "" {
			filterOpts := []design.NativeSelectOption[string]{
				{Value: "", Label: tr("dashboard.history.filter.all")},
				{Value: "pass", Label: tr("reports.quality.pass")},
				{Value: "fail", Label: tr("reports.quality.fail")},
			}
			if hasUnscorable || r.requestsFilter == "unscorable" {
				filterOpts = append(filterOpts, design.NativeSelectOption[string]{Value: "unscorable", Label: tr("reports.quality.unscorable")})
			}
			segmentedControl(tr("common.col.quality"), &r.requestsFilter, filterOpts)
		}
		ui.Box().Style(s.Grow(1))
		outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Disabled(!activeFilter).OnClick(func() {
			r.requestsQuery, r.requestsFilter, r.requestsPage = "", "", 0
			notifyActiveView()
		})
	}).Style(s.Width(s.Fill))
	return r.requestsQuery != prevQuery || r.requestsFilter != prevFilter
}

func (r *reportViewState) requestTableBody(filtered []indexedReportRequest) {
	c := ui.Current()
	ui.Column().Key("report-requests-body").Style(s.Width(s.Fill), s.MinWidth(0), s.MinHeight(240), sizeHeightTransition()).Children(func() {
		if len(filtered) == 0 {
			tableNoMatchEmptyState(func() {
				r.requestsQuery, r.requestsFilter, r.requestsPage = "", "", 0
				notifyActiveView()
			})
			return
		}
		visible, _, _ := paginateSlice(filtered, &r.requestsPage, reportRequestPageSize)
		selectableTable(&r.requests, func(i int) any { return visible[i].origIndex }, func(i int) string { return visible[i].request.CaseID })
		columns := []ui.TableColumn{
			{Title: tr("common.col.case"), MinWidth: currentTheme().Rem(14)}, {Title: tr("common.col.category"), MinWidth: currentTheme().Rem(11.5)},
			{Title: tr("reports.tables.col_execution"), MinWidth: currentTheme().Rem(9.5)}, {Title: tr("common.col.quality"), MinWidth: currentTheme().Rem(9.5)},
			numericColumnOf(ui.TableColumn{Title: tr("reports.tables.col_latency"), MinWidth: currentTheme().Rem(7.5)}),
		}
		insetTableBox("", false, func() {
			pageTable(&r.requests, tr("reports.tables.requests.aria_label"), columns, len(visible), func(row, col int) {
				renderReportRequestCell(visible[row].request, col)
			}).Key("report-requests").Style(s.MaxHeight(c.Theme().Space(10)*10 + c.Theme().Space(9)))
		})
		if r.requests.clicked || r.requests.submitted {
			if idx := selectedRow(&r.requests, len(visible)); idx >= 0 {
				r.detailCaseIndex, r.detailCaseOpen = visible[idx].origIndex, true
				c.Post(notifyActiveView)
			}
		}
	})
}

func renderReportRequestCell(request core.ReportRequest, col int) {
	t := design.TokensOf()
	switch col {
	case 0:
		caseText := reportText(request.CaseID)
		caseEl := ui.Text(caseText).Style(s.FontFeatures("tnum"), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle().Selectable()
		if request.CaseID != "" {
			design.TooltipIfTruncated(caseEl, caseText, caseText, t.Type.Body, false)
		}
	case 1:
		catLabel := categoryLabelFor(request.CategoryLabel)
		catText := reportText(catLabel)
		catEl := ui.Text(catText).Style(s.TextColor(pick(catLabel == "", t.Color.FgTertiary, t.Color.FgSecondary)), s.MinWidth(0), s.SingleLine(true))
		if catLabel != "" {
			design.TooltipIfTruncated(catEl, catText, catText, t.Type.Body, false)
		}
	case 2:
		smBadge(reportText(stateLabelFor(design.ContextLocale(), request.State)), caseStateKind(request.State), badgeDot)
	case 3:
		qText := reportQualityFor(request.Quality)
		if kind, ok := reportQualityBadgeKind(request.Quality); ok {
			smBadge(qText, kind, badgeSoft)
		} else {
			tertiaryCaption(qText).Style(s.SingleLine(true))
		}
	case 4:
		hCenter(t.Space.Rel.Atomic, func() {
			ui.Text(reportScaled(request.LatencyMS, 1000, "s")).Style(s.FontFeatures("tnum"), s.TextColor(pick(request.LatencyMS == nil, t.Color.FgTertiary, t.Color.FgPrimary)), s.MinWidth(0), s.SingleLine(true))
			design.Icon(remixicon.ChevronRight).Style(s.Width(14), s.Height(14), s.NoShrink(true), s.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
		}).Style(s.Width(s.Fill), s.Justify(s.End))
	}
}

func reportQualityFor(value *string) string {
	if value == nil {
		return "—"
	}
	switch *value {
	case "pass", "fail", "unscorable", "not_scored", "not_applicable":
		return tr("reports.quality." + *value)
	default:
		return reportText(*value)
	}
}
