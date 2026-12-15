package pages

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func categoryLabelFor(c *ui.Context, idOrLabel string) string {
	trimmed := strings.TrimSpace(idOrLabel)
	if trimmed == "" {
		return ""
	}
	for _, pair := range canonicalCategoryKeys {
		if strings.EqualFold(trimmed, pair[0]) || trimmed == l10n.T(l10n.LanguageZhHans, pair[1]) || strings.EqualFold(trimmed, l10n.T(l10n.LanguageEn, pair[1])) {
			return tr(c, pair[1])
		}
	}
	return trimmed
}

func (r *reportViewState) categoryView(c *ui.Context, run core.ReportRun) {
	t, categories := tokens(c), run.Dashboard.Categories
	var trailing func()
	if len(categories) > 0 {
		trailing = func() {
			smBadge(c, trf(c, "reports.tables.categories.count", "count", len(categories)), stateNeutral, badgeSoft)
		}
	}
	reportSectionCard(c, remixicon.Layers, tr(c, "reports.tables.categories.title"), trailing, func() {
		if len(categories) == 0 {
			secondaryCaption(c, tr(c, "reports.tables.categories.empty"))
			return
		}
		columns := []ui.TableColumn{
			{Title: tr(c, "common.col.category"), MinWidth: c.Theme().Rem(12)},
			{Title: tr(c, "reports.metrics.answer_pass_detail"), MinWidth: c.Theme().Rem(14)},
		}
		if slices.ContainsFunc(categories, func(cat core.ReportCategory) bool { return cat.Rate.Excluded == nil || *cat.Rate.Excluded > 0 }) {
			columns = append(columns, ui.TableColumn{Title: tr(c, "reports.tables.col_excluded"), MinWidth: c.Theme().Rem(5)})
		}
		selectableTable(&r.categories, func(i int) any { return categories[i].ID }, func(i int) string {
			return cmp.Or(categoryLabelFor(c, categories[i].ID), categoryLabelFor(c, categories[i].Label))
		})
		applyMaterial(c, ui.Box(c).FillWidth().MinWidth(0).Clip(), materialInset).Children(func() {
			pageTable(c.Key("report-categories"), &r.categories, tr(c, "reports.tables.categories.aria_label"), columns, len(categories), func(row, col int) {
				category := categories[row]
				label := categoryLabelFor(c, category.ID)
				if label == "" || label == category.ID {
					label = cmp.Or(categoryLabelFor(c, category.Label), label)
				}
				switch col {
				case 0:
					catLabel := reportText(label)
					catEl := ui.Text(c, catLabel).Bold().MinWidth(0).SingleLine()
					hoverTooltipIfTruncated(c, catEl, catLabel, catLabel, t.Type.Body, 700)
				case 1:
					hCenter(c, t.Density.Row, func() {
						ui.Text(c, reportRate(category.Rate)).Bold().FontFeatures("tnum").Shrink(0).SingleLine()
						if run.Dashboard.Quality.Complete && category.Rate.Numerator != nil && category.Rate.Denominator != nil && *category.Rate.Denominator > 0 {
							ratio := float64(*category.Rate.Numerator) / float64(*category.Rate.Denominator)
							captionNum(c, fmt.Sprintf("%.0f%%", ratio*100)).Shrink(0).SingleLine()
							reportRatioBar(c, ratio, 64, 6, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid))
						}
					})
				case 2:
					hasExcl := category.Rate.Excluded != nil && *category.Rate.Excluded > 0
					ui.Text(c, reportNumber(category.Rate.Excluded)).FontFeatures("tnum").TextColor(pick(hasExcl, stateScale(c, stateWarning).Fg, t.Color.FgTertiary)).SingleLine()
				}
			}).MaxHeight(c.Theme().Space(10)*8 + c.Theme().Space(9))
		})
	})
}

const reportRequestPageSize = 50

type indexedReportRequest struct {
	origIndex int
	request   core.ReportRequest
}

func filterReportRequests(c *ui.Context, requests []core.ReportRequest, query, qualityFilter string) []indexedReportRequest {
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]indexedReportRequest, 0, len(requests))
	for i, req := range requests {
		qRaw := emptyText(req.Quality)
		if (qualityFilter == "pass" || qualityFilter == "fail" || qualityFilter == "unscorable") && qRaw != qualityFilter {
			continue
		}
		if q != "" {
			haystack := strings.ToLower(req.CaseID + " " + req.CategoryLabel + " " + categoryLabelFor(c, req.CategoryLabel) + " " + req.State + " " + qRaw)
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		out = append(out, indexedReportRequest{origIndex: i, request: req})
	}
	return out
}

func reportQualityBadgeKind(value *string) (stateKind, bool) {
	if value == nil {
		return stateNeutral, false
	}
	switch *value {
	case "pass":
		return stateSuccess, true
	case "fail":
		return stateDanger, true
	case "unscorable":
		return stateWarning, true
	default:
		return stateNeutral, false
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

func (r *reportViewState) requestView(c *ui.Context, run core.ReportRun) {
	requests := run.Requests
	totalCount := len(requests)
	filtered := filterReportRequests(c, requests, r.requestsQuery, r.requestsFilter)
	filteredCount := len(filtered)
	pages := max(1, (filteredCount+reportRequestPageSize-1)/reportRequestPageSize)
	r.requestsPage = min(max(0, r.requestsPage), pages-1)

	var trailing func()
	if totalCount > 0 {
		trailing = func() { r.requestViewTrailing(c, totalCount, filteredCount, pages) }
	}

	reportSectionCard(c, remixicon.FileText, tr(c, "reports.tables.requests.title"), trailing, func() {
		if totalCount == 0 {
			secondaryCaption(c, tr(c, "reports.tables.requests.empty"))
			return
		}
		if r.requestFilterToolbar(c, requests) {
			r.requestsPage = 0
			filtered = filterReportRequests(c, requests, r.requestsQuery, r.requestsFilter)
		}
		r.requestTableBody(c, filtered)
	})
}

func (r *reportViewState) requestViewTrailing(c *ui.Context, totalCount, filteredCount, pages int) {
	t := tokens(c)
	studioTooltipGroup(c, ui.Row(c).Wrap().AlignItems(ui.Center).Gap(t.Density.Row), func() {
		totalLabel := trf(c, "reports.tables.requests.total", "count", totalCount)
		badgeText := pick(filteredCount != totalCount, fmt.Sprintf("%d / %s", filteredCount, totalLabel), totalLabel)
		badgeMinW := tabularSampleWidth(c, fmt.Sprintf("%d / %s", totalCount, totalLabel), c.Theme().Rem(.86), 400) + t.Density.Row*2
		smBadge(c, badgeText, stateNeutral, badgeSoft).MinWidth(badgeMinW)
		maxPages := max(1, (totalCount+reportRequestPageSize-1)/reportRequestPageSize)
		pageSample := trf(c, "chart.table.page_status", "page", maxPages, "totalPages", maxPages, "count", totalCount)
		ui.Box(c).MinWidth(tabularSampleWidth(c, pageSample, t.Type.Caption, 400)).Shrink(0).AlignItems(ui.End).Children(func() {
			captionNum(c, trf(c, "chart.table.page_status", "page", r.requestsPage+1, "totalPages", pages, "count", filteredCount)).SingleLine()
		})
		renderPagerArrows(c, &r.requestsPage, pages, tr(c, "common.pagination.prev_cases"), tr(c, "common.pagination.next_cases"))
	})
}

func (r *reportViewState) requestFilterToolbar(c *ui.Context, requests []core.ReportRequest) bool {
	t := tokens(c)
	hasScored, hasUnscorable := reportRequestQualityFlags(requests)
	activeFilter := strings.TrimSpace(r.requestsQuery) != "" || r.requestsFilter != ""
	if len(requests) < 5 && !hasScored && !activeFilter {
		return false
	}
	prevQuery, prevFilter := r.requestsQuery, r.requestsFilter
	hWrapCenter(c, t.Density.Row, func() {
		searchQueryBox(c, &r.requestsQuery, tr(c, "reports.tables.requests.search_placeholder"), 220)
		if hasScored || r.requestsFilter != "" {
			filterOpts := []components.NativeSelectOption[string]{
				{Value: "", Label: tr(c, "dashboard.history.filter.all")},
				{Value: "pass", Label: tr(c, "reports.quality.pass")},
				{Value: "fail", Label: tr(c, "reports.quality.fail")},
			}
			if hasUnscorable || r.requestsFilter == "unscorable" {
				filterOpts = append(filterOpts, components.NativeSelectOption[string]{Value: "unscorable", Label: tr(c, "reports.quality.unscorable")})
			}
			segmentedControl(c, tr(c, "common.col.quality"), &r.requestsFilter, filterOpts)
		}
		ui.Box(c).Grow(1)
		outlineIconButton(c, remixicon.X, tr(c, "common.table.clear_filters")).Disabled(!activeFilter).OnClick(func() {
			r.requestsQuery, r.requestsFilter = "", ""
		})
	}).FillWidth()
	return r.requestsQuery != prevQuery || r.requestsFilter != prevFilter
}

func (r *reportViewState) requestTableBody(c *ui.Context, filtered []indexedReportRequest) {
	ui.Column(c.Key("report-requests-body")).FillWidth().MinWidth(0).MinHeight(240).Transition(sizeHeightTransition(c)).Children(func() {
		if len(filtered) == 0 {
			tableNoMatchEmptyState(c, func() { r.requestsQuery, r.requestsFilter, r.requestsPage = "", "", 0 })
			return
		}
		visible, _, _ := paginateSlice(filtered, &r.requestsPage, reportRequestPageSize)
		selectableTable(&r.requests, func(i int) any { return visible[i].origIndex }, func(i int) string { return visible[i].request.CaseID })
		columns := []ui.TableColumn{
			{Title: tr(c, "common.col.case"), MinWidth: c.Theme().Rem(14)}, {Title: tr(c, "common.col.category"), MinWidth: c.Theme().Rem(11.5)},
			{Title: tr(c, "reports.tables.col_execution"), MinWidth: c.Theme().Rem(9.5)}, {Title: tr(c, "common.col.quality"), MinWidth: c.Theme().Rem(9.5)},
			{Title: tr(c, "reports.tables.col_latency"), MinWidth: c.Theme().Rem(7.5)},
		}
		insetTableBox(c, "", false, func() {
			pageTable(c.Key("report-requests"), &r.requests, tr(c, "reports.tables.requests.aria_label"), columns, len(visible), func(row, col int) {
				renderReportRequestCell(c, visible[row].request, col)
			}).MaxHeight(c.Theme().Space(10)*10 + c.Theme().Space(9))
		})
		if r.requests.clicked || r.requests.submitted {
			if idx := selectedRow(&r.requests, len(visible)); idx >= 0 {
				r.detailCaseIndex, r.detailCaseOpen = visible[idx].origIndex, true
			}
		}
	})
}

func renderReportRequestCell(c *ui.Context, request core.ReportRequest, col int) {
	t := tokens(c)
	switch col {
	case 0:
		caseText := reportText(request.CaseID)
		caseEl := ui.Text(c, caseText).FontFeatures("tnum").MinWidth(0).SingleLine().TruncateMiddle().Selectable()
		if request.CaseID != "" {
			studioTooltipIfTruncated(c, caseEl, caseText, caseText, t.Type.Body, false)
		}
	case 1:
		catLabel := categoryLabelFor(c, request.CategoryLabel)
		catText := reportText(catLabel)
		catEl := ui.Text(c, catText).TextColor(pick(catLabel == "", t.Color.FgTertiary, t.Color.FgSecondary)).MinWidth(0).SingleLine()
		if catLabel != "" {
			studioTooltipIfTruncated(c, catEl, catText, catText, t.Type.Body, false)
		}
	case 2:
		smBadge(c, reportText(stateLabelFor(contextLocale(c), request.State)), caseStateKind(request.State), badgeDot)
	case 3:
		qText := reportQualityFor(c, request.Quality)
		if kind, ok := reportQualityBadgeKind(request.Quality); ok {
			smBadge(c, qText, kind, badgeSoft)
		} else {
			tertiaryCaption(c, qText).SingleLine()
		}
	case 4:
		hCenter(c, t.Density.Tight, func() {
			ui.Text(c, reportScaled(request.LatencyMS, 1000, "s")).FontFeatures("tnum").TextColor(pick(request.LatencyMS == nil, t.Color.FgTertiary, t.Color.FgPrimary)).Grow(1).MinWidth(0).SingleLine()
			components.Icon(c, remixicon.ChevronRight).Size(14, 14).Shrink(0).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
		}).FillWidth()
	}
}

func reportQualityFor(c *ui.Context, value *string) string {
	if value == nil {
		return "—"
	}
	switch *value {
	case "pass", "fail", "unscorable", "not_scored", "not_applicable":
		return tr(c, "reports.quality."+*value)
	default:
		return reportText(*value)
	}
}
