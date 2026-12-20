package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) loadReportComparison() {
	left, right := s.nodes.compareLeftRef, s.nodes.compareRightRef
	if left == "" || right == "" || left == right {
		s.nodes.compareErr = &core.ApiError{Code: "invalid_request", Message: l10n.TR("nodes.compare.select_two")}
		return
	}
	compare := s.nodes.compareReportsFn
	if compare == nil && s.service != nil {
		compare = s.service.CompareReports
	}
	if compare == nil {
		return
	}
	s.nodes.comparePickerOpen, s.nodes.compareOpen, s.nodes.compareLoading, s.nodes.compareErr = false, true, true, nil
	s.workAs("compare-reports", func() (string, *core.ApiError) {
		comparison, err := compare(left, right)
		s.updateView(func() { s.nodes.comparison, s.nodes.compareErr, s.nodes.compareLoading = comparison, err, false })
		return "", err
	})
}

func (s *viewState) reportCompareView() {
	defer s.reportComparePicker()
	host := ui.Column().Key("report-compare-host").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(360), style.Gap(design.TokensOf().Space.Rel.Section), sizeHeightTransition())
	showLoading := delayedVisible(host, "report-compare-load", s.nodes.compareLoading)
	host.Children(func() {
		if s.nodes.compareLoading {
			if showLoading {
				pageLoadingSkeleton()
			}
			return
		}
		if s.nodes.compareErr != nil {
			errorView(s.nodes.compareErr)
			return
		}
		comparison := s.nodes.comparison
		if comparison == nil {
			return
		}
		leftHeader, rightHeader := s.comparisonReportNameFor(comparison.LeftRef), s.comparisonReportNameFor(comparison.RightRef)
		s.compareQualitySummary(comparison, leftHeader, rightHeader)
		for i, run := range comparison.Runs {
			s.compareRunCard(run, leftHeader, rightHeader)
			s.compareRunCategoriesCard(i, run, leftHeader, rightHeader)
		}
		s.compareCasesCard(comparison.Cases, leftHeader, rightHeader)
	})
}

func compareColumnWidth() float32 {
	c := ui.Current()
	return c.Theme().Space(pick(isCompactContent(0), float32(36), float32(48)))
}

func compareThreeColRow(leading, left, right func()) {
	t, colW := design.TokensOf(), compareColumnWidth()
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
		ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(leading)
		ui.Box().Style(style.Width(colW), style.NoShrink(true), style.Align(style.End)).Children(left)
		ui.Box().Style(style.Width(colW), style.NoShrink(true), style.Align(style.End)).Children(right)
	})
}

func compareHeaderStrip(titleEl func(), leftHeader, rightHeader string) {
	compareHeaderStripWithBackends(titleEl, leftHeader, rightHeader, nil, nil)
}

func compareHeaderStripWithBackends(titleEl func(), leftHeader, rightHeader string, leftBackends, rightBackends []string) {
	t, colW := design.TokensOf(), compareColumnWidth()
	renderSide := func(header string, backends []string) {
		ui.Column().Style(style.Width(colW), style.NoShrink(true), style.Align(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			el := ui.Text(header).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MaxWidth(colW), style.SingleLine(true)).TruncateMiddle()
			design.TooltipIfTruncated(el, header, header, t.Type.Caption, true)
			if len(backends) > 0 {
				ui.Row().Style(style.Wrap(true), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					for _, b := range backends {
						computeBackendBadge(b)
					}
				})
			}
		})
	}
	hCenter(t.Space.Rel.Group, func() {
		ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(titleEl)
		renderSide(leftHeader, leftBackends)
		renderSide(rightHeader, rightBackends)
	}).Style(style.Width(style.Fill))
}

func singleBackendSlice(b string) []string {
	if b == "" {
		return nil
	}
	return []string{b}
}

func (s *viewState) compareQualitySummary(comparison *core.ReportComparison, leftHeader, rightHeader string) {
	t := design.TokensOf()
	leftBackends := comparison.LeftBackends
	if len(leftBackends) == 0 {
		leftBackends = singleBackendSlice(comparison.LeftBackend)
	}
	rightBackends := comparison.RightBackends
	if len(rightBackends) == 0 {
		rightBackends = singleBackendSlice(comparison.RightBackend)
	}
	cardColumn(t.Space.Rel.Tight, func() {
		compareHeaderStripWithBackends(func() { heading(tr("nodes.compare.quality"), 2) }, leftHeader, rightHeader, leftBackends, rightBackends)
		reportKVDivider()
		colW := compareColumnWidth()
		splitSubLine := colW < 170
		leftRate, leftCounts := formatCompareQualityParts(comparison.LeftQuality)
		rightRate, rightCounts := formatCompareQualityParts(comparison.RightQuality)
		leftFull, rightFull := formatCompareQuality(comparison.LeftQuality), formatCompareQuality(comparison.RightQuality)
		samples := []string{leftFull, rightFull}
		if splitSubLine {
			samples = []string{leftRate, rightRate}
		}
		metricSize := fitMetricScale(samples, t.Type.Metric, 700, colW)
		renderQuality := func(rateStr, countsStr, full string) func() {
			return func() {
				if splitSubLine && countsStr != "" {
					ui.Column().Style(style.Align(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
						ui.Text(rateStr).Style(style.FontWeight(style.Bold), style.FontSize(metricSize), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
						captionNum(countsStr).Style(style.SingleLine(true))
					})
					return
				}
				ui.Text(full).Style(style.FontWeight(style.Bold), style.FontSize(metricSize), style.FontFeatures("tnum"), style.TextColor(pick(full == compareMissing, t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true))
			}
		}
		qLabel := tr("nodes.compare.quality")
		compareThreeColRow(func() {
			lblEl := secondaryCaption(qLabel).Style(style.MinWidth(0), style.MaxLines(2))
			design.TooltipIfTruncated(lblEl, qLabel, qLabel, t.Type.Caption, false)
		}, renderQuality(leftRate, leftCounts, leftFull), renderQuality(rightRate, rightCounts, rightFull))
	})
}

func (s *viewState) compareRunCard(run core.ReportCompareRun, leftHeader, rightHeader string) {
	t := design.TokensOf()
	cardColumn(t.Space.Rel.Atomic, func() {
		compareHeaderStripWithBackends(func() {
			hCenter(t.Space.Rel.Tight, func() {
				modelIconBox(s.modelIconHint(run.Model), 28, t.Radius.Inset)
				modelEl := ui.Text(run.Model).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.CardTitle), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				design.TooltipIfTruncated(modelEl, run.Model, run.Model, t.Type.CardTitle, true)
			}).Style(style.MinWidth(0))
		}, leftHeader, rightHeader, singleBackendSlice(run.LeftBackend), singleBackendSlice(run.RightBackend))
		speedMetric := cmp.Or(run.SpeedMetric, core.CompareSpeedOutput)
		speedKey, ratioKey := compareSpeedKeys(speedMetric)
		rightRatio := compareMissing
		if run.SpeedupRatio != nil {
			rightRatio = trf("nodes.compare.ratio", "ratio", fmt.Sprintf("%.2f", *run.SpeedupRatio))
		}
		for _, row := range [][3]string{
			{tr("nodes.compare.models"), compareSideModel(run.Left != nil, run.LeftModel, run.Model), compareSideModel(run.Right != nil, run.RightModel, run.Model)},
			{tr("nodes.compare.quality"), formatCompareQuality(ptrMetrics(run.Left)), formatCompareQuality(ptrMetrics(run.Right))},
			{tr("nodes.compare.latency_p50"), formatCompareNumber(metricValue(run.Left, "latency_p50"), "ms"), formatCompareNumber(metricValue(run.Right, "latency_p50"), "ms")},
			{tr("nodes.compare.latency_p95"), formatCompareNumber(metricValue(run.Left, "latency_p95"), "ms"), formatCompareNumber(metricValue(run.Right, "latency_p95"), "ms")},
			{tr(speedKey), formatCompareNumber(core.CompareSpeed(run.Left, speedMetric), "tok/s"), formatCompareNumber(core.CompareSpeed(run.Right, speedMetric), "tok/s")},
			{tr(ratioKey), compareMissing, rightRatio},
			{tr("nodes.compare.memory"), formatCompareBytes(metricValue(run.Left, "memory")), formatCompareBytes(metricValue(run.Right, "memory"))},
		} {
			reportKVDivider()
			compareMetricRow(row[0], row[1], row[2])
		}
	})
}

func renderCompareValueCell(val string, fontSize float32, selectable bool) {
	t, colW := design.TokensOf(), compareColumnWidth()
	el := ui.Text(val).Style(style.FontSize(fontSize), style.FontFeatures("tnum"), style.TextColor(pick(val == compareMissing, t.Color.FgTertiary, t.Color.FgPrimary)), style.MaxWidth(colW), style.SingleLine(true)).TruncateMiddle()
	if selectable {
		el.Selectable()
	}
	if val != compareMissing {
		design.TooltipIfTruncated(el, val, val, fontSize, false)
	}
}

func compareMetricRow(label, left, right string) {
	t := design.TokensOf()
	compareThreeColRow(
		func() {
			lblEl := secondaryCaption(label).Style(style.MinWidth(0), style.MaxLines(2))
			design.TooltipIfTruncated(lblEl, label, label, t.Type.Caption, false)
		},
		func() { renderCompareValueCell(left, t.Type.Body, true) },
		func() { renderCompareValueCell(right, t.Type.Body, true) },
	)
}

func compareDeltaColumnWidth() float32 {
	c := ui.Current()
	return c.Theme().Space(pick(isCompactContent(0), float32(16), float32(20)))
}

func compareMetricsQualityComplete(m *core.ReportCompareMetrics) bool {
	if m == nil {
		return false
	}
	if m.QualityComplete != nil {
		return *m.QualityComplete
	}
	return m.Rate != nil
}

func (s *viewState) compareRunCategoriesCard(idx int, run core.ReportCompareRun, leftHeader, rightHeader string) {
	var leftCats, rightCats []core.ReportCategory
	leftComplete := compareMetricsQualityComplete(run.Left)
	rightComplete := compareMetricsQualityComplete(run.Right)
	if run.Left != nil {
		leftCats = run.Left.Categories
	}
	if run.Right != nil {
		rightCats = run.Right.Categories
	}
	catRows, allOSOps := buildCompareCategoryRows(leftCats, rightCats)
	if len(catRows) == 0 {
		return
	}
	t, colW, deltaW := design.TokensOf(), compareColumnWidth(), compareDeltaColumnWidth()
	titleKey := pick(allOSOps, "nodes.compare.os_breakdown", "nodes.compare.categories")
	cardColumn(t.Space.Rel.Atomic, func() {
		hCenter(t.Space.Rel.Group, func() {
			ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
				hCenter(t.Space.Rel.Tight, func() {
					design.Icon(remixicon.Layers).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(t.Color.FgSecondary))
					heading(tr(titleKey), 2)
				})
			})
			for _, hdr := range []struct {
				text string
				w    float32
			}{
				{leftHeader, colW},
				{rightHeader, colW},
				{tr("nodes.compare.delta"), deltaW},
			} {
				ui.Box().Style(style.Width(hdr.w), style.NoShrink(true), style.Align(style.End)).Children(func() {
					el := ui.Text(hdr.text).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MaxWidth(hdr.w), style.SingleLine(true)).TruncateMiddle()
					design.TooltipIfTruncated(el, hdr.text, hdr.text, t.Type.Caption, true)
				})
			}
		}).Style(style.Width(style.Fill))

		for _, row := range catRows {
			reportKVDivider()
			leftVal := formatCompareCategoryCell(row.Left, leftComplete)
			rightVal := formatCompareCategoryCell(row.Right, rightComplete)
			deltaVal, deltaSign := formatCompareCategoryDelta(row.Left, row.Right, leftComplete, rightComplete)
			deltaColor := t.Color.FgSecondary
			if deltaVal == compareMissing {
				deltaColor = t.Color.FgTertiary
			} else if deltaSign > 0 {
				deltaColor = semanticAccentColor(t.Color.Success)
			} else if deltaSign < 0 {
				deltaColor = semanticAccentColor(t.Color.Danger)
			}
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
				ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					lblEl := secondaryCaption(row.Label).Style(style.MinWidth(0), style.MaxLines(2))
					design.TooltipIfTruncated(lblEl, row.Label, row.Label, t.Type.Caption, false)
				})
				ui.Box().Style(style.Width(colW), style.NoShrink(true), style.Align(style.End)).Children(func() {
					renderCompareValueCell(leftVal, t.Type.Body, true)
				})
				ui.Box().Style(style.Width(colW), style.NoShrink(true), style.Align(style.End)).Children(func() {
					renderCompareValueCell(rightVal, t.Type.Body, true)
				})
				ui.Box().Style(style.Width(deltaW), style.NoShrink(true), style.Align(style.End)).Children(func() {
					attrs := []style.Attr{
						style.FontSize(t.Type.Body),
						style.FontFeatures("tnum"),
						style.TextColor(deltaColor),
						style.MaxWidth(deltaW),
						style.SingleLine(true),
					}
					if deltaSign != 0 {
						attrs = append(attrs, style.FontWeight(600))
					}
					ui.Text(deltaVal).Style(attrs...).Selectable()
				})
			})
		}
	}).Key(fmt.Sprintf("report-compare-categories-%d-%s", idx, run.Model))
}

func (s *viewState) compareCasesCard(cases []core.ReportCompareCase, leftHeader, rightHeader string) {
	if len(cases) == 0 {
		return
	}
	t := design.TokensOf()
	cardColumn(t.Space.Rel.Atomic, func() {
		compareHeaderStrip(func() {
			hCenter(t.Space.Rel.Tight, func() {
				design.Icon(remixicon.FileText).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(t.Color.FgSecondary))
				heading(tr("nodes.compare.cases"), 2)
			})
		}, leftHeader, rightHeader)
		for _, item := range cases {
			reportKVDivider()
			compareThreeColRow(
				func() {
					caseEl := ui.Text(item.CaseID).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.SingleLine(true)).TruncateMiddle()
					design.TooltipIfTruncated(caseEl, item.CaseID, item.CaseID, t.Type.Caption, false)
				},
				func() { renderCompareValueCell(compareRequestSummaryFor(item.Left), t.Type.Caption, false) },
				func() { renderCompareValueCell(compareRequestSummaryFor(item.Right), t.Type.Caption, false) },
			)
		}
	})
}

func compareSpeedKeys(metric string) (speed, ratio string) {
	if metric == core.CompareSpeedDecode {
		return "nodes.compare.decode", "nodes.compare.speedup_decode"
	}
	return "nodes.compare.output", "nodes.compare.speedup"
}

const compareMissing = "—"

func ptrMetrics(metrics *core.ReportCompareMetrics) core.ReportCompareMetrics {
	if metrics == nil {
		return core.ReportCompareMetrics{}
	}
	return *metrics
}

func metricValue(metrics *core.ReportCompareMetrics, name string) *float64 {
	if metrics == nil {
		return nil
	}
	switch name {
	case "latency_p50":
		return metrics.LatencyP50Ms
	case "latency_p95":
		return metrics.LatencyP95Ms
	case "memory":
		return metrics.PeakMemoryBytes
	default:
		return nil
	}
}

func compareSideModel(present bool, model, fallback string) string {
	return pick(present, compareModelName(model, fallback), compareMissing)
}

func compareModelName(model, fallback string) string {
	if strings.TrimSpace(model) != "" {
		return model
	}
	if strings.TrimSpace(fallback) != "" {
		return fallback
	}
	return compareMissing
}

func formatCompareQualityParts(metrics core.ReportCompareMetrics) (rateStr, countsStr string) {
	if metrics.Rate == nil {
		return compareMissing, ""
	}
	rateStr = fmt.Sprintf("%.1f%%", *metrics.Rate*100)
	if metrics.Passed != nil && metrics.Valid != nil {
		countsStr = fmt.Sprintf("(%d/%d)", *metrics.Passed, *metrics.Valid)
	}
	return rateStr, countsStr
}

func formatCompareQuality(metrics core.ReportCompareMetrics) string {
	rateStr, countsStr := formatCompareQualityParts(metrics)
	if countsStr == "" {
		return rateStr
	}
	return rateStr + " " + countsStr
}

func formatCompareNumber(value *float64, unit string) string {
	if value == nil {
		return compareMissing
	}
	if unit != "" {
		return fmt.Sprintf("%.1f %s", *value, unit)
	}
	return fmt.Sprintf("%.1f", *value)
}

func formatCompareBytes(value *float64) string {
	if value == nil {
		return compareMissing
	}
	return fmt.Sprintf("%.1f GiB", *value/(1<<30))
}

func compareRequestSummaryFor(request *core.ReportRequest) string {
	if request == nil {
		return compareMissing
	}
	var parts []string
	if request.Quality != nil && strings.TrimSpace(*request.Quality) != "" {
		parts = append(parts, reportQualityFor(request.Quality))
	} else if request.State != "" {
		parts = append(parts, stateLabelFor(design.ContextLocale(), request.State))
	}
	if request.LatencyMS != nil {
		parts = append(parts, fmt.Sprintf("%.0f ms", *request.LatencyMS))
	}
	return cmp.Or(strings.Join(parts, " · "), compareMissing)
}
