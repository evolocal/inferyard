package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type resourceSeries struct {
	source core.ResourceSource
	id     string
	points []core.ResourceSample
}

type resourceChartState struct {
	source string
	chart  design.ChartState
}

type resourceViewCache struct {
	taskID  string
	count   int
	lastSeq int64
	series  []resourceSeries
	sorted  []core.ResourceSample
}

var resourceMetricAllowed = map[string]bool{
	"system_mem_available": true, "service_rss": true, "service_cpu_percent": true,
	"service_gpu_memory": true, "temperature": true,
}

func (s *viewState) cachedResourceSeries(taskID string, samples []core.ResourceSample) ([]resourceSeries, []core.ResourceSample) {
	if len(samples) == 0 {
		return nil, nil
	}
	lastSeq := samples[len(samples)-1].Seq
	if s.resourceCache.taskID == taskID && s.resourceCache.count == len(samples) && s.resourceCache.lastSeq == lastSeq && s.resourceCache.series != nil {
		return s.resourceCache.series, s.resourceCache.sorted
	}
	var validSeries []resourceSeries
	var selected []core.ResourceSample
	for _, sr := range resourceSeriesData(samples) {
		if !seriesHasValidSample(sr) {
			continue
		}
		validSeries = append(validSeries, sr)
		if resourceMetricAllowed[sr.source.Metric] {
			selected = append(selected, sr.points...)
		}
	}
	sort.SliceStable(selected, func(i, j int) bool { return selected[i].Seq < selected[j].Seq })
	s.resourceCache = resourceViewCache{taskID: taskID, count: len(samples), lastSeq: lastSeq, series: validSeries, sorted: selected}
	return validSeries, selected
}

func resourceSeriesData(samples []core.ResourceSample) []resourceSeries {
	groups := map[core.ResourceSource][]core.ResourceSample{}
	for _, sample := range samples {
		if _, err := time.Parse(time.RFC3339Nano, sample.Utc); err == nil {
			groups[sample.Source] = append(groups[sample.Source], sample)
		}
	}
	series := make([]resourceSeries, 0, len(groups))
	for source, points := range groups {
		sort.SliceStable(points, func(i, j int) bool {
			if points[i].ReadStartedNs != points[j].ReadStartedNs {
				return points[i].ReadStartedNs < points[j].ReadStartedNs
			}
			return points[i].Seq < points[j].Seq
		})
		raw, _ := json.Marshal(source)
		series = append(series, resourceSeries{source: source, id: string(raw), points: points})
	}
	sort.Slice(series, func(i, j int) bool { return series[i].id < series[j].id })
	return series
}

func finite(v *float64) bool { return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) }

func resourceLineData(series resourceSeries, color style.Color) design.ChartData {
	data := design.ChartData{Labels: make([]string, len(series.points))}
	values := make([]float64, len(series.points))
	var origin int64
	for i, point := range series.points {
		midpoint := point.ReadStartedNs + (point.ReadFinishedNs-point.ReadStartedNs)/2
		if i == 0 {
			origin = midpoint
		}
		elapsed := max(int64(0), (midpoint-origin+50_000_000)/100_000_000)
		data.Labels[i] = fmt.Sprintf("%02d:%02d", elapsed/600, elapsed/10%60)
		if elapsed%10 != 0 {
			data.Labels[i] += fmt.Sprintf(".%d", elapsed%10)
		}
		values[i] = math.NaN()
		if finite(point.Value) && point.MissingReason == nil {
			values[i] = *point.Value
			if series.source.Unit == "bytes" {
				values[i] /= 1073741824
			}
		}
	}
	data.Series = []design.ChartSeries{{ID: series.id, Label: series.source.Name, Color: color, Values: values}}
	return data
}

func sourceLabelFor(source core.ResourceSource) string {
	return cmp.Or(source.Name, tr("chart.source.unrecorded"))
}

func formatValWithUnit(val, unit string) string {
	return pick(unit == "%" || unit == "", val+unit, val+" "+unit)
}

func latestResourceReading(series resourceSeries) string {
	for i := len(series.points) - 1; i >= 0; i-- {
		if pt := series.points[i]; finite(pt.Value) && pt.MissingReason == nil {
			return formatValWithUnit(formatResourceSample(pt))
		}
	}
	return ""
}

func (s *viewState) resourceViewForTask(task core.RunTask, samples []core.ResourceSample) {
	c := ui.Current()
	active, t := !terminal(task.State) && task.State != "cancelling" && !task.Queued, design.TokensOf()
	cardBox := design.ApplyMaterial(ui.Column().Key("detail-resource-card").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), design.MaterialCard)
	cardInnerW := max(float32(200), containerWidth(cardBox, 0)-t.Card.Padding*2-2)
	cardBox.Children(func() {
		withContainerWidthHint(cardInnerW, func() {
			series, selected := s.cachedResourceSeries(task.TaskId, samples)
			sampleCount := pick(len(series) == 0, len(samples), len(selected))
			sampleBadgeMinW := tabularSampleWidth(trf("chart.resource.sample_count", "count", 9999), c.Theme().Rem(.86), 400) + t.Space.Rel.Tight*2 + 2
			hWrapCenter(t.Space.Rel.Tight, func() {
				heading(tr("common.loading.resource_chart_title"), 2)
				ui.Box().Style(style.Grow(1))
				smBadge(trf("chart.resource.sample_count", "count", sampleCount), design.StateNeutral, badgeSoft).Style(style.MinWidth(sampleBadgeMinW))
			}).Style(style.Width(style.Fill))
			visibleMetrics := visibleResourceMetrics(series)
			chartHost := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(200), style.Gap(t.Space.Rel.Group), sizeHeightTransition())
			chartCols := gridColumnsForWidth(containerWidth(chartHost, 0), 300, t.Space.Rel.Group, 2)
			chartHost.Children(func() {
				if len(visibleMetrics) == 0 {
					renderResourceEmptyState(task.TaskId, active, len(samples) > 0)
					return
				}
				renderResourceMetricGrid(visibleMetrics, series, chartCols)
				collapseReveal("resource-sample-fold", len(selected) > 0, 0, func() { s.resourceSampleFold(selected) })
			})
		})
	})
}

func visibleResourceMetrics(series []resourceSeries) []resourceMetric {
	c := ui.Current()
	var out []resourceMetric
	for _, metric := range resourceMetrics(c.Theme()) {
		if hasResourceMetric(series, metric.id) {
			out = append(out, metric)
		}
	}
	return out
}

func renderResourceEmptyState(taskID string, active, hasSamples bool) {
	t := design.TokensOf()
	emptyMsg := tr(pick(hasSamples, "chart.resource.no_valid_samples", "chart.resource.waiting"))
	cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.MinHeight(184), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Children(func() {
		if active && !hasSamples {
			design.DotMatrix(design.DotMatrixOptions{
				Key: "resource-waiting-dots-" + taskID, Pattern: dots.PatternHeartbeat,
				Lattice: dots.LatticeBar, Size: 18, Grid: 5, Color: t.Color.Active.Solid, Decorative: true,
			})
		} else {
			design.Icon(remixicon.Activity).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgTertiary))
		}
		prettyText(emptyMsg).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
	})
}

type (
	resourceHoverGroupKey struct{}
	resourceChartStateKey struct{ metricID string }
)

func renderResourceMetricGrid(visibleMetrics []resourceMetric, series []resourceSeries, chartCols int) {
	t := design.TokensOf()
	subLineH := shellLabelLineHeight()
	grid := ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(chartCols, style.Fr(1))), style.Gap(t.Space.Rel.Group))
	grp := pageWindowState(resourceHoverGroupKey{}, func() design.ResourceHoverGroupState { return design.ResourceHoverGroupState{} })
	if grp == nil {
		grp = &design.ResourceHoverGroupState{}
	}
	grid.Children(func() {
		for _, metric := range visibleMetrics {
			renderResourceMetricCard(grp, metric, series, subLineH)
		}
	})
}

func renderResourceMetricCard(grp *design.ResourceHoverGroupState, metric resourceMetric, series []resourceSeries, subLineH float32) {
	var options []resourceSeries
	for _, source := range series {
		if source.source.Metric == metric.id {
			options = append(options, source)
		}
	}
	if len(options) == 0 {
		return
	}
	t := design.TokensOf()
	container := cardInsetWell(ui.Column().Key("resource-metric-"+metric.id).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX)))
	state := pageWindowState(resourceChartStateKey{metricID: metric.id}, func() resourceChartState { return resourceChartState{chart: design.ChartState{Index: -1}} })
	if state == nil {
		state = &resourceChartState{chart: design.ChartState{Index: -1}}
	}
	container.Children(func() {
		chosen, data := defaultResourceSeries(options, metric.color)
		if state.source != chosen.id {
			state.source, state.chart.Index = chosen.id, -1
		}
		hCenter(t.Space.Rel.Atomic, func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(t.Radius.Full), style.NoShrink(true), style.Background(metric.color))
			truncText(metric.label, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
			latestMinW := tabularSampleWidth("999.99 GiB", t.Type.Caption, 700)
			ui.Row().Style(style.MinWidth(latestMinW), style.Justify(style.End), style.NoShrink(true)).Children(func() {
				if latest := latestResourceReading(chosen); latest != "" {
					ui.Text(latest).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
				}
			})
		}).Style(style.Width(style.Fill))
		ui.Box().Style(style.Width(style.Fill), style.MinHeight(subLineH)).Children(func() {
			if label := secondarySourceLabel(metric.id, chosen.source); label != "" {
				truncText(label, t.Type.ShellLabel, 400, t.Color.FgTertiary, false)
			}
		})
		design.ResourceLinePlot(grp, &state.chart, data, design.ResourcePlotOptions{
			ID: metric.id, Label: trf("chart.resource.curve_label", "metric", metric.label),
			Description: tr("chart.resource.curve_description"), Height: 140,
			Detail: func(index int) {
				ui.Column().Children(func() {
					if index >= 0 && index < len(chosen.points) {
						ui.Text(formatResourceDetail(chosen.points[index])).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum")).Selectable()
					}
				})
			},
		})
	})
}

func defaultResourceSeries(options []resourceSeries, color style.Color) (resourceSeries, design.ChartData) {
	chosen := options[0]
	chosenData := resourceLineData(chosen, color)
	if chartHasValues(chosenData) {
		return chosen, chosenData
	}
	for _, option := range options[1:] {
		if data := resourceLineData(option, color); chartHasValues(data) {
			return option, data
		}
	}
	return chosen, chosenData
}

func secondarySourceLabel(metricID string, source core.ResourceSource) string {
	if metricID == "service_cpu_percent" {
		return tr("chart.resource.service_cpu_note")
	}
	if name := sourceLabelFor(source); metricID == "temperature" || !strings.Contains(name, ":") {
		return name
	}
	return ""
}

const gpuMemoryMetric = "service_gpu_memory"

func seriesHasValidSample(sr resourceSeries) bool {
	hasZero, hasWDDMMissing := false, false
	for _, pt := range sr.points {
		if finite(pt.Value) && pt.MissingReason == nil {
			if sr.source.Metric != gpuMemoryMetric || *pt.Value > 0 {
				return true
			}
			hasZero = true
		} else if pt.MissingReason != nil && *pt.MissingReason == "per_process_memory_unavailable" {
			hasWDDMMissing = true
		}
	}
	return hasZero && !hasWDDMMissing
}

func hasResourceMetric(series []resourceSeries, metric string) bool {
	return slices.ContainsFunc(series, func(s resourceSeries) bool { return s.source.Metric == metric })
}

type resourceMetric struct {
	id, label string
	color     style.Color
}

func resourceMetrics(theme *ui.Theme) []resourceMetric {
	colors := design.ColorTokensFor(theme, design.AccentFor(), false).Chart
	return []resourceMetric{
		{"system_mem_available", tr("chart.metric.system_mem_available"), colors[0]},
		{"service_rss", tr("chart.metric.service_rss"), colors[1]},
		{"service_cpu_percent", tr("chart.metric.service_cpu_percent"), colors[2]},
		{"service_gpu_memory", tr("chart.metric.service_gpu_memory"), colors[3]},
		{"temperature", tr("chart.metric.temperature"), colors[4]},
	}
}

func (s *viewState) resourceSampleFold(selected []core.ResourceSample) {
	design.Fold(tr("chart.table.fold_title"), func() { s.resourceTable(selected) })
}

func (s *viewState) resourceTable(samples []core.ResourceSample) {
	t := design.TokensOf()
	pageSamples, page, pages := paginateSlice(samples, &s.resourceTablePage, 50)
	vStack(t.Space.Rel.Tight, func() {
		renderPagerBar(&s.resourceTablePage, pages,
			trf("chart.table.page_status", "page", page+1, "totalPages", pages, "count", len(samples)),
			tr("chart.table.prev_page"), tr("chart.table.next_page"), 0)
		cols := []ui.TableColumn{
			{Title: tr("chart.table.col_time"), Width: 220}, {Title: tr("common.source"), Width: 250},
			numericColumnOf(ui.TableColumn{Title: tr("chart.table.col_value"), Width: 140}), {Title: tr("chart.table.col_unit"), Width: 80},
			{Title: tr("chart.table.col_missing_reason"), Width: 240, MinWidth: 220},
		}
		tableLabel := tr("chart.table.aria_label")
		s.samplesTable.Key = func(i int) any { return pageSamples[i].Seq }
		insetTableBox("", false, func() {
			pageTable(&s.samplesTable, tableLabel, cols, len(pageSamples), func(row, col int) {
				p := pageSamples[row]
				value, unit := formatResourceSample(p)
				missing := formatResourceMissingReason(p.MissingReason)
				cellText := []string{formatTimestamp(p.Utc), sourceLabelFor(p.Source), value, unit, missing}[col]
				attrs := []style.Attr{style.MinWidth(0), style.SingleLine(true)}
				switch col {
				case 0:
					attrs = append(attrs, style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary))
				case 2:
					attrs = append(attrs, style.FontFeatures("tnum"))
					if !finite(p.Value) || p.MissingReason != nil {
						attrs = append(attrs, style.TextColor(t.Color.FgTertiary))
					}
				case 3:
					attrs = append(attrs, style.TextColor(t.Color.FgSecondary))
				case 4:
					attrs = append(attrs, style.TextColor(pick(missing == "", t.Color.FgTertiary, design.StateScale(design.StateWarning).Fg)))
				}
				cell := ui.Text(cellText).Style(attrs...).Selectable()
				if col == 1 || (col == 4 && missing != "") {
					design.TooltipIfTruncated(cell, cellText, cellText, t.Type.Body, false)
				}
			}).Style(style.MaxHeight(220)).Label(tableLabel)
		})
	})
}

func resourceDisplayUnit(unit string) string {
	switch unit {
	case "bytes":
		return "GiB"
	case "celsius":
		return "°C"
	default:
		return unit
	}
}

func formatResourceSample(sample core.ResourceSample) (value, unit string) {
	unit = resourceDisplayUnit(sample.Source.Unit)
	if !finite(sample.Value) || sample.MissingReason != nil {
		return tr("common.missing"), unit
	}
	v := *sample.Value
	if sample.Source.Unit == "bytes" {
		v /= 1073741824
	}
	if rounded := math.Round(v*100) / 100; rounded != 0 {
		return fmt.Sprintf("%.2f", rounded), unit
	}
	return "0.00", unit
}

func formatResourceMissingReason(reason *string) string {
	raw := strings.TrimSpace(emptyText(reason))
	if raw == "" {
		return ""
	}
	switch {
	case raw == "invalid_counter" || raw == "invalid_memory_value" || raw == "invalid_sensor_value":
		return tr("chart.reason.invalid_reading")
	case strings.HasPrefix(raw, "smc_"):
		return tr("chart.reason.sensor_unavailable")
	}
	if msg, ok := l10nLookupPrefix(design.ContextLocale(), "chart.reason.", raw); ok {
		return msg
	}
	return raw
}

func formatResourceDetail(sample core.ResourceSample) string {
	stamp := formatTimestamp(sample.Utc)
	if sample.MissingReason != nil {
		return stamp + " · " + trf("chart.resource.missing_reason", "reason", formatResourceMissingReason(sample.MissingReason))
	}
	value, unit := formatResourceSample(sample)
	if !finite(sample.Value) {
		return stamp + " · " + value
	}
	return stamp + " · " + formatValWithUnit(value, unit)
}

func chartHasValues(data design.ChartData) bool {
	for _, series := range data.Series {
		for _, v := range series.Values {
			if !math.IsNaN(v) && !math.IsInf(v, 0) {
				return true
			}
		}
	}
	return false
}
