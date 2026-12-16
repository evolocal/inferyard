package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"github.com/oneo-me/onevra/source/components/chart"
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
	chart  chart.State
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

func resourceLineData(series resourceSeries, color ui.Color) chart.Data {
	data := chart.Data{Labels: make([]string, len(series.points))}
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
	data.Series = []chart.Series{{ID: series.id, Label: series.source.Name, Color: color, Values: values}}
	return data
}

func sourceLabelFor(c *ui.Context, source core.ResourceSource) string {
	return cmp.Or(source.Name, tr(c, "chart.source.unrecorded"))
}

func formatValWithUnit(val, unit string) string {
	return pick(unit == "%" || unit == "", val+unit, val+" "+unit)
}

func latestResourceReading(c *ui.Context, series resourceSeries) string {
	for i := len(series.points) - 1; i >= 0; i-- {
		if pt := series.points[i]; finite(pt.Value) && pt.MissingReason == nil {
			return formatValWithUnit(formatResourceSample(c, pt))
		}
	}
	return ""
}

func (s *viewState) resourceViewForTask(c *ui.Context, task core.RunTask, samples []core.ResourceSample) {
	active, t := !terminal(task.State) && task.State != "cancelling" && !task.Queued, tokens(c)
	cardBox := applyMaterial(c, ui.Column(c.Key("detail-resource-card")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Padding(t.Card.Padding), materialCard)
	cardInnerW := max(float32(200), containerWidth(c, cardBox, 0)-t.Card.Padding*2-2)
	cardBox.Children(func() {
		withContainerWidthHint(c, cardInnerW, func() {
			series, selected := s.cachedResourceSeries(task.TaskId, samples)
			sampleCount := pick(len(series) == 0, len(samples), len(selected))
			sampleBadgeMinW := tabularSampleWidth(c, trf(c, "chart.resource.sample_count", "count", 9999), c.Theme().Rem(.86), 400) + t.Space.Rel.Tight*2 + 2
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				heading(c, tr(c, "common.loading.resource_chart_title"), 2)
				ui.Box(c).Grow(1)
				smBadge(c, trf(c, "chart.resource.sample_count", "count", sampleCount), stateNeutral, badgeSoft).MinWidth(sampleBadgeMinW)
			}).FillWidth()
			visibleMetrics := visibleResourceMetrics(c, series)
			chartHost := ui.Column(c).FillWidth().MinWidth(0).MinHeight(200).Gap(t.Space.Rel.Group).Transition(sizeHeightTransition(c))
			chartCols := gridColumnsForWidth(c, containerWidth(c, chartHost, 0), 300, t.Space.Rel.Group, 2)
			chartHost.Children(func() {
				if len(visibleMetrics) == 0 {
					renderResourceEmptyState(c, task.TaskId, active, len(samples) > 0)
					return
				}
				renderResourceMetricGrid(c, visibleMetrics, series, chartCols)
				collapseReveal(c, "resource-sample-fold", len(selected) > 0, 0, func() { s.resourceSampleFold(c, selected) })
			})
		})
	})
}

func visibleResourceMetrics(c *ui.Context, series []resourceSeries) []resourceMetric {
	var out []resourceMetric
	for _, metric := range resourceMetrics(c, c.Theme()) {
		if hasResourceMetric(series, metric.id) {
			out = append(out, metric)
		}
	}
	return out
}

func renderResourceEmptyState(c *ui.Context, taskID string, active, hasSamples bool) {
	t := tokens(c)
	emptyMsg := tr(c, pick(hasSamples, "chart.resource.no_valid_samples", "chart.resource.waiting"))
	applyMaterial(c, ui.Row(c).FillWidth().MinHeight(184).AlignItems(ui.Center).Justify(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), materialSunken).Children(func() {
		if active && !hasSamples {
			dotMatrix(c, dotMatrixOptions{
				Key: "resource-waiting-dots-" + taskID, Pattern: dots.PatternHeartbeat,
				Lattice: dots.LatticeBar, Size: 18, Grid: 5, Color: t.Color.Active.Solid, Decorative: true,
			})
		} else {
			components.Icon(c, remixicon.Activity).Size(14, 14).TextColor(t.Color.FgTertiary)
		}
		prettyText(c, emptyMsg).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
	})
}

func renderResourceMetricGrid(c *ui.Context, visibleMetrics []resourceMetric, series []resourceSeries, chartCols int) {
	t := tokens(c)
	subLineH := shellLabelLineHeight(c)
	grid := ui.Grid(c).FillWidth().Columns(chartCols).Gap(t.Space.Rel.Group)
	grp := ui.Local(grid, "resource-hover-group", func() resourceHoverGroupState { return resourceHoverGroupState{} })
	grp.AnyOverInPass = false
	grid.Children(func() {
		for _, metric := range visibleMetrics {
			renderResourceMetricCard(c, grp, metric, series, subLineH)
		}
	})
	if !grp.AnyOverInPass {
		grp.HoverChartID, grp.PointerActive = 0, false
	}
}

func renderResourceMetricCard(c *ui.Context, grp *resourceHoverGroupState, metric resourceMetric, series []resourceSeries, subLineH float32) {
	c.Key(metric.id)
	var options []resourceSeries
	for _, source := range series {
		if source.source.Metric == metric.id {
			options = append(options, source)
		}
	}
	if len(options) == 0 {
		return
	}
	t := tokens(c)
	container := applyMaterial(c, ui.Column(c).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedX), materialSunken)
	state := ui.Local(container, "resource-chart", func() resourceChartState { return resourceChartState{chart: chart.State{Index: -1}} })
	container.Children(func() {
		chosen, data := defaultResourceSeries(options, metric.color)
		if state.source != chosen.id {
			state.source, state.chart.Index = chosen.id, -1
		}
		hCenter(c, t.Space.Rel.Atomic, func() {
			ui.Box(c).Size(7, 7).Radius(t.Radius.Full).Shrink(0).Background(metric.color)
			truncText(c, metric.label, t.Type.Caption, 700, t.Color.FgPrimary, false).Grow(1)
			latestMinW := tabularSampleWidth(c, "999.99 GiB", t.Type.Caption, 700)
			ui.Row(c).MinWidth(latestMinW).Justify(ui.End).Shrink(0).Children(func() {
				if latest := latestResourceReading(c, chosen); latest != "" {
					ui.Text(c, latest).Bold().FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary).Shrink(0).SingleLine()
				}
			})
		}).FillWidth()
		ui.Box(c).FillWidth().MinHeight(subLineH).Children(func() {
			if label := secondarySourceLabel(c, metric.id, chosen.source); label != "" {
				truncText(c, label, t.Type.ShellLabel, 400, t.Color.FgTertiary, false)
			}
		})
		resourceLinePlot(c, grp, &state.chart, data, resourcePlotOptions{
			ID: metric.id, Label: trf(c, "chart.resource.curve_label", "metric", metric.label),
			Description: tr(c, "chart.resource.curve_description"), Height: 140,
			Detail: func(c *ui.Context, index int) {
				ui.Column(c).Children(func() {
					if index >= 0 && index < len(chosen.points) {
						ui.Text(c, formatResourceDetail(c, chosen.points[index])).FontSize(t.Type.Caption).FontFeatures("tnum").Selectable()
					}
				})
			},
		})
	})
}

func defaultResourceSeries(options []resourceSeries, color ui.Color) (resourceSeries, chart.Data) {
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

func secondarySourceLabel(c *ui.Context, metricID string, source core.ResourceSource) string {
	if metricID == "service_cpu_percent" {
		return tr(c, "chart.resource.service_cpu_note")
	}
	if name := sourceLabelFor(c, source); metricID == "temperature" || !strings.Contains(name, ":") {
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
	color     ui.Color
}

func resourceMetrics(c *ui.Context, theme *ui.Theme) []resourceMetric {
	colors := colorTokensFor(c, theme, false).Chart
	return []resourceMetric{
		{"system_mem_available", tr(c, "chart.metric.system_mem_available"), colors[0]},
		{"service_rss", tr(c, "chart.metric.service_rss"), colors[1]},
		{"service_cpu_percent", tr(c, "chart.metric.service_cpu_percent"), colors[2]},
		{"service_gpu_memory", tr(c, "chart.metric.service_gpu_memory"), colors[3]},
		{"temperature", tr(c, "chart.metric.temperature"), colors[4]},
	}
}

func (s *viewState) resourceSampleFold(c *ui.Context, selected []core.ResourceSample) {
	componentFold(c, tr(c, "chart.table.fold_title"), func() { s.resourceTable(c, selected) })
}

func (s *viewState) resourceTable(c *ui.Context, samples []core.ResourceSample) {
	t := tokens(c)
	pageSamples, page, pages := paginateSlice(samples, &s.resourceTablePage, 50)
	vStack(c, t.Space.Rel.Tight, func() {
		renderPagerBar(c, &s.resourceTablePage, pages,
			trf(c, "chart.table.page_status", "page", page+1, "totalPages", pages, "count", len(samples)),
			tr(c, "chart.table.prev_page"), tr(c, "chart.table.next_page"), 0)
		cols := []ui.TableColumn{
			{Title: tr(c, "chart.table.col_time"), Width: 220}, {Title: tr(c, "common.source"), Width: 250},
			{Title: tr(c, "chart.table.col_value"), Width: 140}, {Title: tr(c, "chart.table.col_unit"), Width: 80},
			{Title: tr(c, "chart.table.col_missing_reason"), Width: 240, MinWidth: 220},
		}
		tableLabel := tr(c, "chart.table.aria_label")
		s.samplesTable.Key = func(i int) any { return pageSamples[i].Seq }
		insetTableBox(c, "", false, func() {
			pageTable(c, &s.samplesTable, tableLabel, cols, len(pageSamples), func(row, col int) {
				p := pageSamples[row]
				value, unit := formatResourceSample(c, p)
				missing := formatResourceMissingReason(c, p.MissingReason)
				cellText := []string{formatTimestamp(p.Utc), sourceLabelFor(c, p.Source), value, unit, missing}[col]
				cell := ui.Text(c, cellText).MinWidth(0).SingleLine().Selectable()
				switch col {
				case 0:
					cell.FontFeatures("tnum").TextColor(t.Color.FgSecondary)
				case 1:
					studioTooltipIfTruncated(c, cell, cellText, cellText, t.Type.Body, false)
				case 2:
					cell.FontFeatures("tnum")
					if !finite(p.Value) || p.MissingReason != nil {
						cell.TextColor(t.Color.FgTertiary)
					}
				case 3:
					cell.TextColor(t.Color.FgSecondary)
				case 4:
					cell.TextColor(pick(missing == "", t.Color.FgTertiary, stateScale(c, stateWarning).Fg))
					if missing != "" {
						studioTooltipIfTruncated(c, cell, cellText, cellText, t.Type.Body, false)
					}
				}
			}).MaxHeight(220).Label(tableLabel)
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

func formatResourceSample(c *ui.Context, sample core.ResourceSample) (value, unit string) {
	unit = resourceDisplayUnit(sample.Source.Unit)
	if !finite(sample.Value) || sample.MissingReason != nil {
		return tr(c, "common.missing"), unit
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

func formatResourceMissingReason(c *ui.Context, reason *string) string {
	raw := strings.TrimSpace(emptyText(reason))
	if raw == "" {
		return ""
	}
	switch {
	case raw == "invalid_counter" || raw == "invalid_memory_value" || raw == "invalid_sensor_value":
		return tr(c, "chart.reason.invalid_reading")
	case strings.HasPrefix(raw, "smc_"):
		return tr(c, "chart.reason.sensor_unavailable")
	}
	if msg, ok := l10nLookupPrefix(contextLocale(c), "chart.reason.", raw); ok {
		return msg
	}
	return raw
}

func formatResourceDetail(c *ui.Context, sample core.ResourceSample) string {
	stamp := formatTimestamp(sample.Utc)
	if sample.MissingReason != nil {
		return stamp + " · " + trf(c, "chart.resource.missing_reason", "reason", formatResourceMissingReason(c, sample.MissingReason))
	}
	value, unit := formatResourceSample(c, sample)
	if !finite(sample.Value) {
		return stamp + " · " + value
	}
	return stamp + " · " + formatValWithUnit(value, unit)
}

func chartHasValues(data chart.Data) bool {
	for _, series := range data.Series {
		for _, v := range series.Values {
			if !math.IsNaN(v) && !math.IsInf(v, 0) {
				return true
			}
		}
	}
	return false
}
