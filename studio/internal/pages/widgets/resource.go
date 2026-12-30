package widgets

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type ResourceSeries struct {
	Source core.ResourceSource
	ID     string
	Points []core.ResourceSample
}

var resourceMetricAllowed = map[string]bool{
	"system_mem_available": true,
	"service_rss":          true,
	"service_cpu_percent":  true,
	"service_gpu_memory":   true,
	"temperature":          true,
}

func ResourceMetricAllowed(metric string) bool { return resourceMetricAllowed[metric] }
func Finite(v *float64) bool                   { return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) }
func FormatSampleValUnit(pt core.ResourceSample) string {
	v, u := FormatResourceSample(pt)
	return Pick(u == "%" || u == "", v+u, v+" "+u)
}
func FormatResourceSample(sample core.ResourceSample) (value, unit string) {
	unit = Pick(sample.Source.Unit == "bytes", "GiB", Pick(sample.Source.Unit == "celsius", "°C", sample.Source.Unit))
	if !Finite(sample.Value) || sample.MissingReason != nil {
		return tr("common.missing"), unit
	}
	v := math.Round(Pick(sample.Source.Unit == "bytes", *sample.Value/1073741824, *sample.Value)*100) / 100
	return Pick(v != 0, fmt.Sprintf("%.2f", v), "0.00"), unit
}
func FormatResourceMissingReason(reason *string) string {
	if reason == nil {
		return ""
	}
	raw := strings.TrimSpace(*reason)
	switch {
	case raw == "":
		return ""
	case raw == "invalid_counter" || raw == "invalid_memory_value" || raw == "invalid_sensor_value":
		return tr("chart.reason.invalid_reading")
	case strings.HasPrefix(raw, "smc_"):
		return tr("chart.reason.sensor_unavailable")
	}
	if !strings.ContainsAny(raw, ". ") && l10n.HasMessage(l10n.LanguageEn, "chart.reason."+raw) {
		return l10n.T(design.ContextLocale(), "chart.reason."+raw)
	}
	return raw
}
func CollectResourceSeries(samples []core.ResourceSample) (valid []ResourceSeries, selected []core.ResourceSample) {
	groups := map[core.ResourceSource][]core.ResourceSample{}
	for _, sample := range samples {
		if _, err := time.Parse(time.RFC3339Nano, sample.Utc); err == nil {
			groups[sample.Source] = append(groups[sample.Source], sample)
		}
	}
	all := make([]ResourceSeries, 0, len(groups))
	for src, pts := range groups {
		sort.SliceStable(pts, func(i, j int) bool {
			return Pick(pts[i].ReadStartedNs != pts[j].ReadStartedNs, pts[i].ReadStartedNs < pts[j].ReadStartedNs, pts[i].Seq < pts[j].Seq)
		})
		raw, _ := json.Marshal(src)
		all = append(all, ResourceSeries{Source: src, ID: string(raw), Points: pts})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	for _, sr := range all {
		hasZero, hasWDDM, ok := false, false, false
		for _, pt := range sr.Points {
			if Finite(pt.Value) && pt.MissingReason == nil {
				if sr.Source.Metric != "service_gpu_memory" || *pt.Value > 0 {
					ok = true
					break
				}
				hasZero = true
			} else if pt.MissingReason != nil && *pt.MissingReason == "per_process_memory_unavailable" {
				hasWDDM = true
			}
		}
		EmitIf(ok || (hasZero && !hasWDDM), func() {
			valid = append(valid, sr)
			EmitIf(resourceMetricAllowed[sr.Source.Metric], func() { selected = append(selected, sr.Points...) })
		})
	}
	sort.SliceStable(selected, func(i, j int) bool { return selected[i].Seq < selected[j].Seq })
	return valid, selected
}
func ResourceLineData(series ResourceSeries, color style.Color) design.ChartData {
	data, values, origin := design.ChartData{Labels: make([]string, len(series.Points))}, make([]float64, len(series.Points)), int64(0)
	for i, pt := range series.Points {
		mid := pt.ReadStartedNs + (pt.ReadFinishedNs-pt.ReadStartedNs)/2
		EmitIf(i == 0, func() { origin = mid })
		el := max(int64(0), (mid-origin+50_000_000)/100_000_000)
		data.Labels[i], values[i] = fmt.Sprintf("%02d:%02d", el/600, el/10%60)+Pick(el%10 != 0, fmt.Sprintf(".%d", el%10), ""), math.NaN()
		EmitIf(Finite(pt.Value) && pt.MissingReason == nil, func() { values[i] = Pick(series.Source.Unit == "bytes", *pt.Value/1073741824, *pt.Value) })
	}
	data.Series = []design.ChartSeries{{ID: series.ID, Label: series.Source.Name, Color: color, Values: values}}
	return data
}
func ResourceEmptyState(active, hasSamples bool, taskKey string) {
	t := design.TokensOf()
	CardInsetWell(ui.Row().Style(WFill, style.MinHeight(184), CenterXY, style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Children(func() {
		if active && !hasSamples {
			design.DotMatrix(design.DotMatrixOptions{Key: "resource-waiting-dots-" + taskKey, Pattern: dots.PatternHeartbeat, Lattice: dots.LatticeBar, Size: 18, Grid: 5, Color: t.Color.Active.Solid, Decorative: true})
		} else {
			SVGGlyph(remixicon.Activity, 14, t.Color.FgTertiary)
		}
		CapTxt(tr(Pick(hasSamples, "chart.resource.no_valid_samples", "chart.resource.waiting")), t.Color.FgSecondary, style.Pretty(true))
	})
}
func ResourceMetricCardHeader(label string, points []core.ResourceSample, valueMinW float32, subLabel string, subLineH float32) {
	t := design.TokensOf()
	HCenter(t.Space.Rel.Atomic, func() {
		TruncText(label, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
		RowOf(0, func() {
			for i := len(points) - 1; i >= 0; i-- {
				if pt := points[i]; Finite(pt.Value) && pt.MissingReason == nil {
					CapTxt(FormatSampleValUnit(pt), t.Color.FgPrimary, style.FontWeight(style.Bold), TNumSingle, NoShrink)
					break
				}
			}
		}, style.MinWidth(valueMinW), style.Justify(style.End), NoShrink)
	}).Style(WFill)
	BoxOf(func() {
		EmitIf(subLabel != "", func() { TruncText(subLabel, t.Type.ShellLabel, 400, t.Color.FgTertiary, false) })
	}, WFill, style.MinHeight(subLineH))
}
