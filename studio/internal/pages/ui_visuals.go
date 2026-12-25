package pages

import (
	"cmp"
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

// --- Brand SVGs & Icon Boxes ---

//go:embed brand_icons/*.svg brand_icons/org_avatars/*.png brand_icons/org_avatars/manifest.json
var brandIconsFS embed.FS

type lazyBrandBitmap struct {
	file   string
	once   sync.Once
	loaded atomic.Bool
	bmp    *ui.Bitmap
}

func (l *lazyBrandBitmap) get() *ui.Bitmap {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		b, err := brandIconsFS.ReadFile("brand_icons/org_avatars/" + l.file)
		if err != nil {
			return
		}
		if bmp, err := ui.DecodeBitmap(b); err == nil {
			l.bmp = bmp
		}
		l.loaded.Store(true)
	})
	return l.bmp
}

var brandBitmapIndex = map[string]*lazyBrandBitmap{}

func brandBitmap(file string) *lazyBrandBitmap {
	if e, ok := brandBitmapIndex[file]; ok {
		return e
	}
	e := &lazyBrandBitmap{file: file}
	brandBitmapIndex[file] = e
	return e
}

type lazyBrandSVG struct {
	file   string
	once   sync.Once
	loaded atomic.Bool
	svg    *ui.SVG
}

func newLazyBrandSVG(file string) *lazyBrandSVG { return &lazyBrandSVG{file: file} }
func (l *lazyBrandSVG) get() *ui.SVG {
	if l == nil {
		return nil
	}
	l.once.Do(func() {
		b, err := brandIconsFS.ReadFile("brand_icons/" + l.file)
		if err != nil {
			panic(err)
		}
		l.svg = ui.MustParseSVG(b)
		l.loaded.Store(true)
	})
	return l.svg
}

var (
	brandSVGIndex    = map[string]*lazyBrandSVG{}
	allLazyBrandSVGs []*lazyBrandSVG
)

func brandSVG(file string) *lazyBrandSVG {
	if e, ok := brandSVGIndex[file]; ok {
		return e
	}
	e := &lazyBrandSVG{file: file}
	brandSVGIndex[file], allLazyBrandSVGs = e, append(allLazyBrandSVGs, e)
	return e
}
func loadedBrandSVGCount() (n int) {
	for _, e := range allLazyBrandSVGs {
		emitIf(e.loaded.Load(), func() { n++ })
	}
	return
}

var (
	svgBrandStrataLight = brandSVG("strata-light.svg")
	svgBrandStrataDark  = brandSVG("strata-dark.svg")
	svgBrandMagpie      = brandSVG("magpie.svg")
	svgBrandMeta        = brandSVG("meta-color.svg")
	svgBrandHuggingFace = brandSVG("huggingface-color.svg")
	svgBrandModelScope  = brandSVG("modelscope-color.svg")
	svgBrandDima        = brandSVG("dima-color.svg")
	svgBrandCodex       = brandSVG("codex-color.svg")
	svgBrandPi          = brandSVG("pi-color.svg")
	svgBrandDSH         = brandSVG("dsh-color.svg")
)

func magpieBrandIcon() *ui.SVG { return svgBrandMagpie.get() }

type brandIconRule struct {
	icon         *lazyBrandSVG
	monochrome   bool
	subs, tokens []string
}

func bRule(file string, mono bool, subs, toks string) brandIconRule {
	split := func(s string) []string { return pick[[]string](s != "", strings.Split(s, "|"), nil) }
	return brandIconRule{brandSVG(file), mono, split(subs), split(toks)}
}
func hasAnySubstring(lower string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(lower, sub) })
}
func matchBrandRules(lower string, rules []brandIconRule) (*ui.SVG, bool, bool) {
	isWord := func(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') }
	hasTok := func(tok string) bool {
		for off := 0; tok != ""; {
			idx := strings.Index(lower[off:], tok)
			if idx < 0 {
				return false
			}
			s, e := off+idx, off+idx+len(tok)
			if (s == 0 || !isWord(lower[s-1])) && (e == len(lower) || !isWord(lower[e])) {
				return true
			}
			off = s + 1
		}
		return false
	}
	for _, r := range rules {
		if hasAnySubstring(lower, r.subs...) || slices.ContainsFunc(r.tokens, hasTok) {
			return r.icon.get(), r.monochrome, true
		}
	}
	return nil, false, false
}

var (
	brandEngineIconRules = []brandIconRule{
		bRule("polystrata-color.svg", false, "polystrata", ""), bRule("vllm-color.svg", false, "vllm", ""),
		bRule("splash.svg", false, "splash", ""),
		bRule("ollama.svg", true, "ollama", ""), bRule("omlx.svg", true, "omlx", ""),
		bRule("mlx.svg", true, "mlx", ""), bRule("llamacpp.svg", true, "llama", ""),
	}
	brandOSIconRules = []brandIconRule{
		bRule("apple.svg", true, "darwin|macos|mac os|osx|apple", ""),
		bRule("windows-color.svg", false, "windows|win32|win64", "win"),
		bRule("linux.svg", true, "linux|ubuntu|debian|arch|fedora|centos|rhel|alpine|nixos|omarchy|manjaro|suse", ""),
	}
	brandHardwareIconRules = []brandIconRule{
		bRule("nvidia-color.svg", false, "nvidia|geforce|rtx|gtx|quadro|tesla|cuda|hopper|ada lovelace|blackwell|ampere|turing|gb10|h100|h200|a100|l40", ""),
		bRule("apple.svg", true, "apple|metal|darwin|macos|m1 |m2 |m3 |m4 |m5 ", "m1|m2|m3|m4|m5"),
		bRule("amd.svg", true, "amd|radeon|ryzen|epyc|threadripper|instinct|rocm|rdna|cdna", "hip"),
		bRule("intel-color.svg", false, "intel|xeon|pentium|celeron|sycl|oneapi|iris|uhd graphics|core(tm)|core ultra", "arc|core"),
		bRule("vulkan-color.svg", false, "vulkan", ""),
	}
	brandBackendIcons = map[string]struct {
		icon       *lazyBrandSVG
		monochrome bool
	}{
		"cuda": {brandSVG("nvidia-color.svg"), false}, "metal": {brandSVG("apple.svg"), true},
		"hip": {brandSVG("amd.svg"), true}, "sycl": {brandSVG("intel-color.svg"), false}, "vulkan": {brandSVG("vulkan-color.svg"), false},
	}
)

func renderBrandEngineIcon(engineName string, size float32, tint style.Color) {
	c, lower := ui.Current(), strings.ToLower(strings.TrimSpace(engineName))
	if !strings.Contains(lower, "polystrata") && strings.Contains(lower, "strata") {
		ui.Image(func() ui.ImageSource {
			if c != nil && c.Theme().Dark {
				return svgBrandStrataDark.get()
			}
			return svgBrandStrataLight.get()
		}).Style(style.Width(size), style.Height(size), noShrink, style.TextColor(tint))
		return
	}
	svg, mono, _ := matchBrandRules(lower, brandEngineIconRules)
	renderBrandIconWithFallback(svg, mono, size, remixicon.Server, tint)
}
func renderBrandIconWithFallback(svg *ui.SVG, mono bool, size float32, fallback func() *ui.SVG, tint style.Color) {
	sz := style.Of(style.Width(size), style.Height(size), noShrink)
	switch {
	case svg == nil:
		design.Icon(fallback).Style(sz, style.TextColor(tint))
	case mono:
		ui.Icon(svg).Style(sz, style.TextColor(tint))
	default:
		ui.Image(svg).Style(sz, styleIf(tint.IsSet(), style.TextColor(tint)))
	}
}
func resolveBrandOSIcon(osHint string) (*ui.SVG, bool) {
	svg, mono, _ := matchBrandRules(strings.ToLower(strings.TrimSpace(osHint)), brandOSIconRules)
	return svg, mono
}
func renderBrandOSIcon(osHint string, size float32, tint style.Color) {
	svg, mono := resolveBrandOSIcon(osHint)
	renderBrandIconWithFallback(svg, mono, size, remixicon.Monitor, tint)
}
func resolveBrandHardwareIcon(hwHint string) (*ui.SVG, bool) {
	svg, mono, _ := matchBrandRules(strings.ToLower(strings.TrimSpace(hwHint)), brandHardwareIconRules)
	return svg, mono
}
func renderBrandHardwareIcon(hwHint string, size float32, fallback func() *ui.SVG, tint style.Color) {
	svg, mono := resolveBrandHardwareIcon(hwHint)
	renderBrandIconWithFallback(svg, mono, size, fallback, tint)
}
func resolveBrandBackendIcon(backend string) (*ui.SVG, bool) {
	e := brandBackendIcons[core.NormalizeComputeBackend(backend)]
	return e.icon.get(), e.monochrome
}
func renderBrandBackendIcon(backend string, size float32, tint style.Color) bool {
	svg, mono := resolveBrandBackendIcon(backend)
	emitIf(svg != nil, func() { renderBrandIconWithFallback(svg, mono, size, remixicon.Cpu, tint) })
	return svg != nil
}
func hardwarePrimaryBrandHint(hw deviceObject) string {
	if hw == nil {
		return ""
	}
	if hw.flag("apple_silicon") {
		return "apple"
	}
	for _, item := range hw.object("gpu").list("devices") {
		if name := strings.TrimSpace(deviceItem(item).valueWithMissing("name", "")); name != "" {
			if svg, _ := resolveBrandHardwareIcon(name); svg != nil {
				return name
			}
		}
	}
	return cmp.Or(strings.TrimSpace(hw.valueWithMissing("cpu_model", "")), strings.TrimSpace(hw.valueWithMissing("architecture", "")))
}
func nodeOSHint(node core.NodeSnapshot) string {
	return cmp.Or(strings.TrimSpace(node.Record.OS+" "+node.Record.Platform), pick(node.Record.NodeID == "" || node.Record.NodeID == core.LocalNodeID, runtime.GOOS, ""))
}
func nodeGPUHint(node core.NodeSnapshot, hwLabel string) string {
	if snap, err := parseDeviceSnapshot(node.DeviceSnapshot.Snapshot); len(node.DeviceSnapshot.Snapshot) > 0 && err == nil {
		if hint := hardwarePrimaryBrandHint(snap.object("hardware")); hint != "" {
			return hint
		}
	}
	if s := strings.TrimSpace(node.Record.HardwareSummary); s != "" {
		if svg, _ := resolveBrandHardwareIcon(s); svg != nil {
			return s
		}
	}
	return strings.TrimSpace(hwLabel)
}
func distinctNodeGPUHint(node core.NodeSnapshot, hwLabel string) string {
	gpuHint := nodeGPUHint(node, hwLabel)
	gpuSVG, _ := resolveBrandHardwareIcon(gpuHint)
	osSVG, _ := resolveBrandOSIcon(nodeOSHint(node))
	return pick(gpuSVG == nil || (osSVG != nil && gpuSVG == osSVG), "", gpuHint)
}
func renderModelSourceLogo(rawURL, sourceLabel string, size float32, fallbackTint style.Color) {
	hint, svg := strings.ToLower(strings.TrimSpace(rawURL+" "+sourceLabel)), (*ui.SVG)(nil)
	emitIf(strings.Contains(hint, "huggingface"), func() { svg = svgBrandHuggingFace.get() })
	emitIf(svg == nil && strings.Contains(hint, "modelscope"), func() { svg = svgBrandModelScope.get() })
	renderBrandIconWithFallback(svg, false, size, remixicon.Globe, fallbackTint)
}
func brandIconTileBg() style.Color {
	c, t := ui.Current(), design.TokensOf()
	return pick(c != nil && c.Theme().Dark, t.Color.Elevated, t.Color.Sunken)
}
func brandIconBox(size, _ float32, render func()) {
	centeredSlot(size, size, render)
}
func engineIconBox(name string, size, radius float32) {
	brandIconBox(size, radius, func() { renderBrandEngineIcon(name, size*0.72, design.TokensOf().Color.FgPrimary) })
}
func resolveClientBrandIcon(clientID string) (*ui.SVG, bool) {
	switch strings.ToLower(strings.TrimSpace(clientID)) {
	case "magpie":
		return svgBrandMagpie.get(), true
	case "dima":
		return svgBrandDima.get(), false
	case "codex":
		return svgBrandCodex.get(), false
	case "pi":
		return svgBrandPi.get(), false
	case "dsh":
		return svgBrandDSH.get(), false
	default:
		return nil, false
	}
}
func renderClientBrandIcon(clientID string, size float32, tint style.Color) {
	svg, mono := resolveClientBrandIcon(clientID)
	renderBrandIconWithFallback(svg, mono, size, remixicon.Code, tint)
}
func resolveAgentBrandIcon(agentID string) (*ui.SVG, bool) {
	switch strings.ToLower(strings.TrimSpace(agentID)) {
	case "dima":
		return svgBrandDima.get(), false
	case "codex":
		return svgBrandCodex.get(), false
	case "pi":
		return svgBrandPi.get(), false
	case "dsh":
		return svgBrandDSH.get(), false
	default:
		return nil, false
	}
}
func renderAgentBrandIcon(agentID string, size float32, tint style.Color) {
	svg, mono := resolveAgentBrandIcon(agentID)
	renderBrandIconWithFallback(svg, mono, size, remixicon.Code, tint)
}
func agentBrandIconBox(agentID string, size, radius float32) {
	brandIconBox(size, radius, func() { renderAgentBrandIcon(agentID, size*0.72, design.TokensOf().Color.FgPrimary) })
}
func agentDriverBadge(agentID, label string, kind design.StateKind) ui.Element {
	c, t, scale, txtEl := ui.Current(), design.TokensOf(), design.StateScale(kind), ui.Element{}
	pill := rowOf(t.Space.Rel.Atomic, func() {
		renderAgentBrandIcon(agentID, 12, scale.Fg)
		txtEl = ui.Text(label).Style(style.FontSize(func() float32 { return c.Theme().Rem(.86) }), style.FontWeight(style.Weight(500)),
			tnumSingle, style.MinWidth(0), style.TextColor(func() style.Color { return design.StateScale(kind).Fg })).TruncateMiddle()
	}, noShrink, maxFill, style.MinWidth(0), style.AlignSelf(style.Center), style.MinHeight(22), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Full),
		style.Background(func() style.Color { return design.StateScale(kind).SubtleBg }), style.BorderWidth(1),
		style.BorderColor(func() style.Color {
			return pick(c != nil && c.Preferences().HighContrast, design.StateScale(kind).Border, style.Transparent)
		})).Label(label)
	tooltipOnParentIfTruncated(pill, txtEl, label, ui.Untrack(c.Theme).Rem(.86), 500)
	return pill
}
func engineBadge(label, hint string, kind design.StateKind, weight int) ui.Element {
	c, t, scale, txtEl := ui.Current(), design.TokensOf(), design.StateScale(kind), ui.Element{}
	pill := rowOf(t.Space.Rel.Atomic, func() {
		renderBrandEngineIcon(hint, 12, scale.Fg)
		txtEl = ui.Text(label).Style(style.FontSize(func() float32 { return c.Theme().Rem(.86) }), style.FontWeight(style.Weight(weight)),
			tnumSingle, style.MinWidth(0), style.TextColor(func() style.Color { return design.StateScale(kind).Fg })).TruncateMiddle()
	}, noShrink, maxFill, style.MinWidth(0), style.AlignSelf(style.Center), style.MinHeight(22), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Full),
		style.Background(func() style.Color { return design.StateScale(kind).SubtleBg }), style.BorderWidth(1),
		style.BorderColor(func() style.Color {
			return pick(c != nil && c.Preferences().HighContrast, design.StateScale(kind).Border, style.Transparent)
		})).Label(label)
	tooltipOnParentIfTruncated(pill, txtEl, label, ui.Untrack(c.Theme).Rem(.86), weight)
	return pill
}
func (s *viewState) engineIconHint(name string) string {
	trimmed := strings.TrimSpace(name)
	for _, e := range s.activeRegistry().Engines {
		if e.Name == trimmed {
			return engineFamilyTitle(e.Family, e.Name) + " " + e.Family + " " + trimmed
		}
	}
	return trimmed
}
func (s *viewState) enginePill(name string) {
	hint := cmp.Or(strings.TrimSpace(s.engineIconHint(name)), name)
	lower, kind := strings.ToLower(hint), design.StateNeutral
	emitIf(hasAnySubstring(lower, "polystrata", "strata"), func() { kind = design.StateSuccess })
	emitIf(kind == design.StateNeutral && strings.Contains(lower, "mlx"), func() { kind = design.StateActive })
	emitIf(kind == design.StateNeutral && hasAnySubstring(lower, "llama", "splash"), func() { kind = design.StateInfo })
	engineBadge(name, hint, kind, 400)
}
func chevronBox(expanded bool) {
	centeredSlot(20, 20, func() {
		design.Icon(pick(expanded, remixicon.ChevronDown, remixicon.ChevronRight)).Style(style.Width(14), style.Height(14), style.TextColor(func() style.Color { return design.TokensOf().Color.FgSecondary }))
	}).Style(style.AlignSelf(style.Center))
}
func sidebarIconSlot(fn func()) { centeredSlot(18, 18, fn).Style(style.AlignSelf(style.Center)) }

// --- Resource Chart & Sample Table ---

type resourceSeries struct {
	source core.ResourceSource
	id     string
	points []core.ResourceSample
}
type resourceChartState struct {
	source string
	chart  design.ChartState
}

var resourceMetricAllowed = map[string]bool{
	"system_mem_available": true, "service_rss": true, "service_cpu_percent": true, "service_gpu_memory": true, "temperature": true,
}

func finite(v *float64) bool { return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) }
func formatSampleValUnit(pt core.ResourceSample) string {
	v, u := formatResourceSample(pt)
	return pick(u == "%" || u == "", v+u, v+" "+u)
}
func collectResourceSeries(samples []core.ResourceSample) (valid []resourceSeries, selected []core.ResourceSample) {
	groups := map[core.ResourceSource][]core.ResourceSample{}
	for _, sample := range samples {
		if _, err := time.Parse(time.RFC3339Nano, sample.Utc); err == nil {
			groups[sample.Source] = append(groups[sample.Source], sample)
		}
	}
	all := make([]resourceSeries, 0, len(groups))
	for src, pts := range groups {
		sort.SliceStable(pts, func(i, j int) bool {
			return pick(pts[i].ReadStartedNs != pts[j].ReadStartedNs, pts[i].ReadStartedNs < pts[j].ReadStartedNs, pts[i].Seq < pts[j].Seq)
		})
		raw, _ := json.Marshal(src)
		all = append(all, resourceSeries{src, string(raw), pts})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].id < all[j].id })
	for _, sr := range all {
		hasZero, hasWDDM, ok := false, false, false
		for _, pt := range sr.points {
			if finite(pt.Value) && pt.MissingReason == nil {
				if sr.source.Metric != "service_gpu_memory" || *pt.Value > 0 {
					ok = true
					break
				}
				hasZero = true
			} else if emptyText(pt.MissingReason) == "per_process_memory_unavailable" {
				hasWDDM = true
			}
		}
		emitIf(ok || (hasZero && !hasWDDM), func() {
			valid = append(valid, sr)
			emitIf(resourceMetricAllowed[sr.source.Metric], func() { selected = append(selected, sr.points...) })
		})
	}
	sort.SliceStable(selected, func(i, j int) bool { return selected[i].Seq < selected[j].Seq })
	return valid, selected
}
func resourceLineData(series resourceSeries, color style.Color) design.ChartData {
	data, values, origin := design.ChartData{Labels: make([]string, len(series.points))}, make([]float64, len(series.points)), int64(0)
	for i, pt := range series.points {
		mid := pt.ReadStartedNs + (pt.ReadFinishedNs-pt.ReadStartedNs)/2
		emitIf(i == 0, func() { origin = mid })
		el := max(int64(0), (mid-origin+50_000_000)/100_000_000)
		data.Labels[i], values[i] = fmt.Sprintf("%02d:%02d", el/600, el/10%60)+pick(el%10 != 0, fmt.Sprintf(".%d", el%10), ""), math.NaN()
		emitIf(finite(pt.Value) && pt.MissingReason == nil, func() { values[i] = pick(series.source.Unit == "bytes", *pt.Value/1073741824, *pt.Value) })
	}
	data.Series = []design.ChartSeries{{ID: series.id, Label: series.source.Name, Color: color, Values: values}}
	return data
}
func (s *viewState) resourceViewForTask(task core.RunTask, samples []core.ResourceSample) {
	type hoverGrpKey struct{}
	type chartKey struct{ metricID string }
	c, t := ui.Current(), design.TokensOf()
	active := !terminal(task.State) && task.State != "cancelling" && !task.Queued
	cardColumn(t.Space.Rel.Group, func() {
		series, selected := collectResourceSeries(samples)
		byMetric := map[string][]resourceSeries{}
		for _, sr := range series {
			byMetric[sr.source.Metric] = append(byMetric[sr.source.Metric], sr)
		}
		hWrapCenter(t.Space.Rel.Tight, func() {
			heading(tr("common.loading.resource_chart_title"), 2)
			ui.Box().Style(style.Grow(1))
			captionNum(trf("chart.resource.sample_count", "count", pick(len(series) == 0, len(samples), len(selected))))
		}).Style(wFill)
		colors := design.ColorTokensFor(c.Theme(), design.AccentFor(), false).Chart
		type metricDef struct {
			id, key string
			color   style.Color
		}
		allMetrics := [5]metricDef{
			{"system_mem_available", "chart.metric.system_mem_available", colors[0]}, {"service_rss", "chart.metric.service_rss", colors[1]},
			{"service_cpu_percent", "chart.metric.service_cpu_percent", colors[2]}, {"service_gpu_memory", "chart.metric.service_gpu_memory", colors[3]},
			{"temperature", "chart.metric.temperature", colors[4]},
		}
		visible := retainSlice(allMetrics[:], func(m metricDef) bool { return len(byMetric[m.id]) > 0 })
		chartHost := ui.Column().Style(fillMin0, style.MinHeight(200), style.Gap(t.Space.Rel.Group), sizeHeightTransition())
		chartCols := gridColumnsForWidth(containerWidth(chartHost, 0), 300, t.Space.Rel.Group, 2)
		chartHost.Children(func() {
			if len(visible) == 0 {
				cardInsetWell(ui.Row().Style(wFill, style.MinHeight(184), centerXY, style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))).Children(func() {
					if active && len(samples) == 0 {
						design.DotMatrix(design.DotMatrixOptions{Key: "resource-waiting-dots-" + task.TaskId, Pattern: dots.PatternHeartbeat, Lattice: dots.LatticeBar, Size: 18, Grid: 5, Color: t.Color.Active.Solid, Decorative: true})
					} else {
						svgGlyph(remixicon.Activity, 14, t.Color.FgTertiary)
					}
					capTxt(tr(pick(len(samples) > 0, "chart.resource.no_valid_samples", "chart.resource.waiting")), t.Color.FgSecondary, style.Pretty(true))
				})
				return
			}
			grp, subLineH := pageStateOr(hoverGrpKey{}, func() design.ResourceHoverGroupState { return design.ResourceHoverGroupState{} }), shellLabelLineHeight()
			gridCols(chartCols, t.Space.Rel.Group).Children(func() {
				for _, metric := range visible {
					opts, metricLabel := byMetric[metric.id], tr(metric.key)
					chosen, data := opts[0], resourceLineData(opts[0], metric.color)
					for _, opt := range opts {
						d := resourceLineData(opt, metric.color)
						if slices.ContainsFunc(d.Series, func(sr design.ChartSeries) bool {
							return slices.ContainsFunc(sr.Values, func(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) })
						}) {
							chosen, data = opt, d
							break
						}
					}
					state := pageStateOr(chartKey{metric.id}, func() resourceChartState { return resourceChartState{chart: design.ChartState{Index: -1}} })
					emitIf(state.source != chosen.id, func() { state.source, state.chart.Index = chosen.id, -1 })
					ui.Column().Key("resource-metric-"+metric.id).Style(wFill, style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
						hCenter(t.Space.Rel.Atomic, func() {
							truncText(metricLabel, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.Grow(1))
							rowOf(0, func() {
								for i := len(chosen.points) - 1; i >= 0; i-- {
									if pt := chosen.points[i]; finite(pt.Value) && pt.MissingReason == nil {
										capTxt(formatSampleValUnit(pt), t.Color.FgPrimary, style.FontWeight(style.Bold), tnumSingle, noShrink)
										break
									}
								}
							}, style.MinWidth(tabularSampleWidth("999.99 GiB", t.Type.Caption, 700)), style.Justify(style.End), noShrink)
						}).Style(wFill)
						boxOf(func() {
							name := cmp.Or(chosen.source.Name, tr("chart.source.unrecorded"))
							lbl := pick(metric.id == "service_cpu_percent", tr("chart.resource.service_cpu_note"), pick(metric.id == "temperature" || !strings.Contains(name, ":"), name, ""))
							emitIf(lbl != "", func() { truncText(lbl, t.Type.ShellLabel, 400, t.Color.FgTertiary, false) })
						}, wFill, style.MinHeight(subLineH))
						design.ResourceLinePlot(grp, &state.chart, data, design.ResourcePlotOptions{
							ID: metric.id, Label: trf("chart.resource.curve_label", "metric", metricLabel), Description: tr("chart.resource.curve_description"), Height: 140,
							Detail: func(idx int) {
								ui.Column().Children(func() {
									emitIf(idx >= 0 && idx < len(chosen.points), func() {
										pt := chosen.points[idx]
										ui.Text(formatTimestamp(pt.Utc)+" · "+pick(pt.MissingReason != nil, trf("chart.resource.missing_reason", "reason", formatResourceMissingReason(pt.MissingReason)), formatSampleValUnit(pt))).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum")).Selectable()
									})
								})
							},
						})
					})
				}
			})
			collapseReveal("resource-sample-fold", len(selected) > 0, 0, func() { design.Fold(tr("chart.table.fold_title"), func() { s.resourceTable(selected) }) })
		})
	}).Key("detail-resource-card")
}
func (s *viewState) resourceTable(samples []core.ResourceSample) {
	t, tableLabel := design.TokensOf(), tr("chart.table.aria_label")
	pageSamples, page, pages := paginateSlice(samples, &s.resourceTablePage, 50)
	vStack(t.Space.Rel.Tight, func() {
		renderPagerBar(&s.resourceTablePage, pages, trf("chart.table.page_status", "page", page+1, "totalPages", pages, "count", len(samples)), tr("chart.table.prev_page"), tr("chart.table.next_page"), 0)
		cols := []ui.TableColumn{
			{Title: tr("chart.table.col_time"), Width: 220}, {Title: tr("common.source"), Width: 250},
			numericColumnOf(ui.TableColumn{Title: tr("chart.table.col_value"), Width: 140}), {Title: tr("chart.table.col_unit"), Width: 80},
			{Title: tr("chart.table.col_missing_reason"), Width: 240, MinWidth: 220},
		}
		s.samplesTable.Key = func(i int) any { return pageSamples[i].Seq }
		insetTableBox("", false, func() {
			pageTable(&s.samplesTable, tableLabel, cols, len(pageSamples), func(row, col int) {
				p := pageSamples[row]
				v, u := formatResourceSample(p)
				missing := formatResourceMissingReason(p.MissingReason)
				txt := [5]string{formatTimestamp(p.Utc), cmp.Or(p.Source.Name, tr("chart.source.unrecorded")), v, u, missing}[col]
				extra := [5]style.Attr{
					style.Of(style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary)), style.Of(),
					style.Of(style.FontFeatures("tnum"), styleIf(!finite(p.Value) || p.MissingReason != nil, style.TextColor(t.Color.FgTertiary))),
					style.TextColor(t.Color.FgSecondary), style.TextColor(pick(missing == "", t.Color.FgTertiary, design.StateScale(design.StateWarning).Fg)),
				}[col]
				cell := ui.Text(txt).Style(singleMin0, extra).Selectable()
				emitIf(col == 1 || (col == 4 && missing != ""), func() { tipTrunc(cell, txt, t.Type.Body, false) })
			}).Style(style.MaxHeight(220)).Label(tableLabel)
		})
	})
}
func formatResourceSample(sample core.ResourceSample) (value, unit string) {
	unit = pick(sample.Source.Unit == "bytes", "GiB", pick(sample.Source.Unit == "celsius", "°C", sample.Source.Unit))
	if !finite(sample.Value) || sample.MissingReason != nil {
		return tr("common.missing"), unit
	}
	v := math.Round(pick(sample.Source.Unit == "bytes", *sample.Value/1073741824, *sample.Value)*100) / 100
	return pick(v != 0, fmt.Sprintf("%.2f", v), "0.00"), unit
}
func formatResourceMissingReason(reason *string) string {
	raw := strings.TrimSpace(emptyText(reason))
	switch {
	case raw == "":
		return ""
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
