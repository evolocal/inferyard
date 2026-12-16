package pages

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) reportCompareView(c *ui.Context) {
	defer s.reportComparePicker(c)
	host := ui.Column(c.Key("report-compare-host")).FillWidth().MinWidth(0).MinHeight(360).Gap(tokens(c).Space.Rel.Section).Transition(sizeHeightTransition(c))
	showLoading := delayedVisible(c, host, "report-compare-load", s.nodes.compareLoading)
	host.Children(func() {
		if s.nodes.compareLoading {
			if showLoading {
				pageLoadingSkeleton(c)
			}
			return
		}
		if s.nodes.compareErr != nil {
			errorView(c, s.nodes.compareErr)
			return
		}
		comparison := s.nodes.comparison
		if comparison == nil {
			return
		}
		leftHeader, rightHeader := s.comparisonReportNameFor(c, comparison.LeftRef), s.comparisonReportNameFor(c, comparison.RightRef)
		s.compareQualitySummary(c, comparison, leftHeader, rightHeader)
		for _, run := range comparison.Runs {
			s.compareRunCard(c, run, leftHeader, rightHeader)
		}
		s.compareCasesCard(c, comparison.Cases, leftHeader, rightHeader)
	})
}

func compareColumnWidth(c *ui.Context) float32 {
	return c.Theme().Space(pick(compactLayout(c), float32(36), float32(48)))
}

func compareThreeColRow(c *ui.Context, leading, left, right func()) {
	t, colW := tokens(c), compareColumnWidth(c)
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Group).Padding(t.Space.Inset.ControlY, 0).Children(func() {
		ui.Box(c).Grow(1).MinWidth(0).Children(leading)
		ui.Box(c).Width(colW).Shrink(0).AlignItems(ui.End).Children(left)
		ui.Box(c).Width(colW).Shrink(0).AlignItems(ui.End).Children(right)
	})
}

func compareHeaderStrip(c *ui.Context, titleEl func(), leftHeader, rightHeader string) {
	compareHeaderStripWithBackends(c, titleEl, leftHeader, rightHeader, nil, nil)
}

func compareHeaderStripWithBackends(c *ui.Context, titleEl func(), leftHeader, rightHeader string, leftBackends, rightBackends []string) {
	t, colW := tokens(c), compareColumnWidth(c)
	renderSide := func(header string, backends []string) {
		ui.Column(c).Width(colW).Shrink(0).AlignItems(ui.End).Gap(t.Space.Rel.Atomic).Children(func() {
			el := ui.Text(c, header).Bold().FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).MaxWidth(colW).SingleLine().TruncateMiddle()
			studioTooltipIfTruncated(c, el, header, header, t.Type.Caption, true)
			if len(backends) > 0 {
				ui.Row(c).Wrap().Justify(ui.End).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
					for _, b := range backends {
						computeBackendBadge(c, b)
					}
				})
			}
		})
	}
	hCenter(c, t.Space.Rel.Group, func() {
		ui.Box(c).Grow(1).MinWidth(0).Children(titleEl)
		renderSide(leftHeader, leftBackends)
		renderSide(rightHeader, rightBackends)
	}).FillWidth()
}

func singleBackendSlice(b string) []string {
	if b == "" {
		return nil
	}
	return []string{b}
}

func (s *viewState) compareQualitySummary(c *ui.Context, comparison *core.ReportComparison, leftHeader, rightHeader string) {
	t := tokens(c)
	leftBackends := comparison.LeftBackends
	if len(leftBackends) == 0 {
		leftBackends = singleBackendSlice(comparison.LeftBackend)
	}
	rightBackends := comparison.RightBackends
	if len(rightBackends) == 0 {
		rightBackends = singleBackendSlice(comparison.RightBackend)
	}
	cardColumn(c, t.Space.Rel.Tight, func() {
		compareHeaderStripWithBackends(c, func() { heading(c, tr(c, "nodes.compare.quality"), 2) }, leftHeader, rightHeader, leftBackends, rightBackends)
		reportKVDivider(c)
		colW := compareColumnWidth(c)
		splitSubLine := colW < 170
		leftRate, leftCounts := formatCompareQualityParts(comparison.LeftQuality)
		rightRate, rightCounts := formatCompareQualityParts(comparison.RightQuality)
		leftFull, rightFull := formatCompareQuality(comparison.LeftQuality), formatCompareQuality(comparison.RightQuality)
		samples := []string{leftFull, rightFull}
		if splitSubLine {
			samples = []string{leftRate, rightRate}
		}
		metricSize := fitMetricScale(c, samples, t.Type.Metric, 700, colW)
		renderQuality := func(rateStr, countsStr, full string) func() {
			return func() {
				if splitSubLine && countsStr != "" {
					ui.Column(c).AlignItems(ui.End).Gap(t.Space.Rel.Atomic).Children(func() {
						ui.Text(c, rateStr).Bold().FontSize(metricSize).FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
						captionNum(c, countsStr).SingleLine()
					})
					return
				}
				ui.Text(c, full).Bold().FontSize(metricSize).FontFeatures("tnum").TextColor(pick(full == compareMissing, t.Color.FgTertiary, t.Color.FgPrimary)).SingleLine()
			}
		}
		qLabel := tr(c, "nodes.compare.quality")
		compareThreeColRow(c, func() {
			lblEl := secondaryCaption(c, qLabel).MinWidth(0).MaxLines(2)
			studioTooltipIfTruncated(c, lblEl, qLabel, qLabel, t.Type.Caption, false)
		}, renderQuality(leftRate, leftCounts, leftFull), renderQuality(rightRate, rightCounts, rightFull))
	})
}

func (s *viewState) compareRunCard(c *ui.Context, run core.ReportCompareRun, leftHeader, rightHeader string) {
	t := tokens(c)
	cardColumn(c, t.Space.Rel.Atomic, func() {
		compareHeaderStripWithBackends(c, func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				modelIconBox(c, s.modelIconHint(run.Model), 28, t.Radius.Inset)
				modelEl := ui.Text(c, run.Model).Bold().FontSize(t.Type.CardTitle).MinWidth(0).SingleLine().TruncateMiddle()
				studioTooltipIfTruncated(c, modelEl, run.Model, run.Model, t.Type.CardTitle, true)
			}).MinWidth(0)
		}, leftHeader, rightHeader, singleBackendSlice(run.LeftBackend), singleBackendSlice(run.RightBackend))
		speedMetric := cmp.Or(run.SpeedMetric, core.CompareSpeedOutput)
		speedKey, ratioKey := compareSpeedKeys(speedMetric)
		rightRatio := compareMissing
		if run.SpeedupRatio != nil {
			rightRatio = trf(c, "nodes.compare.ratio", "ratio", fmt.Sprintf("%.2f", *run.SpeedupRatio))
		}
		for _, row := range [][3]string{
			{tr(c, "nodes.compare.models"), compareSideModel(run.Left != nil, run.LeftModel, run.Model), compareSideModel(run.Right != nil, run.RightModel, run.Model)},
			{tr(c, "nodes.compare.quality"), formatCompareQuality(ptrMetrics(run.Left)), formatCompareQuality(ptrMetrics(run.Right))},
			{tr(c, "nodes.compare.latency_p50"), formatCompareNumber(metricValue(run.Left, "latency_p50"), "ms"), formatCompareNumber(metricValue(run.Right, "latency_p50"), "ms")},
			{tr(c, "nodes.compare.latency_p95"), formatCompareNumber(metricValue(run.Left, "latency_p95"), "ms"), formatCompareNumber(metricValue(run.Right, "latency_p95"), "ms")},
			{tr(c, speedKey), formatCompareNumber(core.CompareSpeed(run.Left, speedMetric), "tok/s"), formatCompareNumber(core.CompareSpeed(run.Right, speedMetric), "tok/s")},
			{tr(c, ratioKey), compareMissing, rightRatio},
			{tr(c, "nodes.compare.memory"), formatCompareBytes(metricValue(run.Left, "memory")), formatCompareBytes(metricValue(run.Right, "memory"))},
		} {
			reportKVDivider(c)
			compareMetricRow(c, row[0], row[1], row[2])
		}
	})
}

func renderCompareValueCell(c *ui.Context, val string, fontSize float32, selectable bool) {
	t, colW := tokens(c), compareColumnWidth(c)
	el := ui.Text(c, val).FontSize(fontSize).FontFeatures("tnum").TextColor(pick(val == compareMissing, t.Color.FgTertiary, t.Color.FgPrimary)).MaxWidth(colW).SingleLine().TruncateMiddle()
	if selectable {
		el.Selectable()
	}
	if val != compareMissing {
		studioTooltipIfTruncated(c, el, val, val, fontSize, false)
	}
}

func compareMetricRow(c *ui.Context, label, left, right string) {
	t := tokens(c)
	compareThreeColRow(c,
		func() {
			lblEl := secondaryCaption(c, label).MinWidth(0).MaxLines(2)
			studioTooltipIfTruncated(c, lblEl, label, label, t.Type.Caption, false)
		},
		func() { renderCompareValueCell(c, left, t.Type.Body, true) },
		func() { renderCompareValueCell(c, right, t.Type.Body, true) },
	)
}

func (s *viewState) compareCasesCard(c *ui.Context, cases []core.ReportCompareCase, leftHeader, rightHeader string) {
	if len(cases) == 0 {
		return
	}
	t := tokens(c)
	cardColumn(c, t.Space.Rel.Atomic, func() {
		compareHeaderStrip(c, func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				components.Icon(c, remixicon.FileText).Size(15, 15).Shrink(0).TextColor(t.Color.FgSecondary)
				heading(c, tr(c, "nodes.compare.cases"), 2)
			})
		}, leftHeader, rightHeader)
		for _, item := range cases {
			reportKVDivider(c)
			compareThreeColRow(c,
				func() {
					caseEl := ui.Text(c, item.CaseID).FontSize(t.Type.Caption).FontFeatures("tnum").SingleLine().TruncateMiddle()
					studioTooltipIfTruncated(c, caseEl, item.CaseID, item.CaseID, t.Type.Caption, false)
				},
				func() { renderCompareValueCell(c, compareRequestSummaryFor(c, item.Left), t.Type.Caption, false) },
				func() { renderCompareValueCell(c, compareRequestSummaryFor(c, item.Right), t.Type.Caption, false) },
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

func compareRequestSummaryFor(c *ui.Context, request *core.ReportRequest) string {
	if request == nil {
		return compareMissing
	}
	var parts []string
	if request.Quality != nil && strings.TrimSpace(*request.Quality) != "" {
		parts = append(parts, reportQualityFor(c, request.Quality))
	} else if request.State != "" {
		parts = append(parts, stateLabelFor(contextLocale(c), request.State))
	}
	if request.LatencyMS != nil {
		parts = append(parts, fmt.Sprintf("%.0f ms", *request.LatencyMS))
	}
	return cmp.Or(strings.Join(parts, " · "), compareMissing)
}
