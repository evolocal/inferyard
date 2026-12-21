package pages

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	shareTemplateQwenGrid shareCardTemplate = iota
	shareTemplatePareto
	shareTemplateSingle
	shareTemplateLeaderboard
	shareRatioLandscape shareCardRatio = iota
	shareRatioPortrait
	shareCardRenderScale float32 = 2
)

type (
	shareCardTemplate uint8
	shareCardRatio    uint8
	shareCardCategory struct {
		ID, Label     string
		Passed, Total int64
	}
	shareCardSpeedSample struct {
		Label           string
		Prefill, Decode *float64
	}
	shareCardEntry struct {
		Name, Subtitle, BrandHint, Engine, Backend, BundleLabel, SpeedMetric                              string
		ContextSize, Passed, Total, CompletionNum, CompletionDen                                          *int64
		Hero, QualityComplete                                                                             bool
		ScorePct, DecodeTPS, OutputTPS, PrefillTPS, PeakMemGiB, MinAvailGiB, LatencyP50Sec, LatencyP95Sec *float64
		Categories                                                                                        []shareCardCategory
		SpeedSamples                                                                                      []shareCardSpeedSample
	}
	shareCardSpec struct {
		Kicker, Title, Subtitle, BundleLabel, Hardware, DateLabel, SuggestedFilename string
		DefaultTemplate                                                              shareCardTemplate
		AllowedTemplates                                                             []shareCardTemplate
		IsSpeedCard                                                                  bool
		SelectedRun                                                                  *shareCardEntry
		Entries                                                                      []shareCardEntry
	}
	shareCardOptions struct {
		Template                              shareCardTemplate
		Ratio                                 shareCardRatio
		ThemeMode, Accent, Locale             string
		StudioDark, HideHardware, RankByScore bool
	}
	shareCardPalette struct {
		bg, ink, muted, faint, rule, grid, soft, logoBg, accent s.Color
		bars                                                    [4]s.Color
	}
	shareCardDialogState struct {
		open, rendering, exporting, zoomed bool
		spec                               shareCardSpec
		opts                               shareCardOptions
		renderSeq                          uint64
		renderErr                          string
		pngBytes                           []byte
		preview                            *ui.Bitmap
		imgW, imgH                         int
	}
	shareCardSink interface {
		CopyPNG(pngBytes []byte) error
		SavePNG(win *mygo.Window, title, defaultName string, pngBytes []byte) (string, bool, error)
	}
	shareCardLeaderboardRow struct {
		entry                       shareCardEntry
		ratio                       float32
		isLead                      bool
		color                       s.Color
		mainText, unitText, subText string
	}
	scVBarChart struct {
		ptrs                                    []*float64
		ticks                                   []float64
		maxVal                                  float64
		fmtFn                                   func(int, float64) string
		xLabels                                 []string
		entries                                 []shareCardEntry
		showAxis, checkCrowd, portrait, compact bool
	}
	osShareCardSink struct{}
)

var shareCardTemplateKeys = [...]string{"share_card.template.qwen_grid", "share_card.template.pareto", "share_card.template.single", "share_card.template.leaderboard"}

// --- Model Helpers & Source Builders ---
func (e shareCardEntry) metricVal(m string) *float64 {
	return pick(m == "score", e.ScorePct, pick(m == "decode", e.DecodeTPS, pick(m == "output", e.OutputTPS, pick(m == "mem", e.PeakMemGiB, pick(m == "lat", e.LatencyP50Sec, nil)))))
}
func shareCardCanvasWidth(r shareCardRatio) int { return pick(r == shareRatioPortrait, 580, 1120) }
func shareCardHardwareText(sp shareCardSpec, o shareCardOptions) string {
	return pick(o.HideHardware, "", strings.TrimSpace(sp.Hardware))
}
func shareCardMetricKey(m string) string {
	return pick(m == "decode", "common.metric.decode_speed", pick(m == "output", "common.metric.output_throughput", "common.metric.score"))
}
func formatAxisTick(v float64) string {
	return pick(math.Abs(v-math.Round(v)) < 0.05, fmt.Sprintf("%.0f", math.Round(v)), fmt.Sprintf("%.1f", v))
}
func scFmtPtr(v *float64, verb, empty string) string {
	return pick(v == nil, func() string { return empty }, func() string { return fmt.Sprintf(verb, *v) })()
}
func cmpDescFloatPtr(a, b *float64) int {
	return pick(a != nil && b != nil, func() int { return cmp.Compare(*b, *a) }, func() int { return pick(a != nil, -1, pick(b != nil, 1, 0)) })()
}
func scNum(v *float64, div float64) *float64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || (div == 1<<30 && *v <= 0) || (div == 1000 && *v < 0) {
		return nil
	}
	r := *v / div
	return &r
}
func scScorePct(ok bool, rate *float64, p, tot *int64) *float64 {
	if !ok {
		return nil
	}
	return cmp.Or(scNum(rate, 0.01), pick(p != nil && tot != nil && *tot > 0, func() *float64 { v := float64(*p) * 100 / float64(*tot); return &v }, func() *float64 { return nil })())
}
func shareCardCleanModelLabel(raw string) string {
	txt := strings.TrimRight(strings.TrimSpace(raw), `/\`)
	i := strings.LastIndexAny(txt, `/\`)
	return pick(i >= 0 && i+1 < len(txt), func() string { return txt[i+1:] }, func() string { return txt })()
}
func shareCardDisambiguateNames(entries []shareCardEntry) {
	counts, seen := map[string]int{}, map[string]int{}
	for _, e := range entries {
		counts[e.Name+"\x00"+e.BundleLabel]++
	}
	for i := range entries {
		if k := entries[i].Name + "\x00" + entries[i].BundleLabel; counts[k] > 1 {
			extra := strings.TrimSpace(entries[i].Subtitle)
			name := pick(extra != "" && extra != entries[i].Name, entries[i].Name+" ("+extra+")", entries[i].Name)
			seen[name+"\x00"+entries[i].BundleLabel]++
			entries[i].Name = pick(seen[name+"\x00"+entries[i].BundleLabel] > 1 || name == entries[i].Name, fmt.Sprintf("%s #%d", name, seen[name+"\x00"+entries[i].BundleLabel]), name)
		}
	}
}
func shareCardContextLabel(ctx *int64) string {
	return pick(ctx == nil || *ctx <= 0, func() string { return "" }, func() string {
		return pick(*ctx >= 1024 && *ctx%1024 == 0, fmt.Sprintf("%dK", *ctx/1024), pick(*ctx >= 1000 && *ctx%1000 == 0, fmt.Sprintf("%dK", *ctx/1000), fmt.Sprintf("%d", *ctx)))
	})()
}
func shareCardCategoryLabel(loc, id, fb string) string {
	k := "share_card.category." + strings.ToLower(strings.TrimSpace(id))
	return pick(l10n.T(loc, k) != "" && l10n.T(loc, k) != k, l10n.T(loc, k), cmp.Or(strings.TrimSpace(fb), strings.TrimSpace(id)))
}
func scGB(b int64) string { return fmt.Sprintf("%.0f GB", max(1.0, math.Round(float64(b)/(1<<30)))) }
func scHardwareFromMachine(m core.ReportMachine, fb string) string {
	mem := pick(m.MemoryTotalBytes != nil && *m.MemoryTotalBytes > 0, func() string { return scGB(*m.MemoryTotalBytes) }, func() string { return "" })()
	return cmp.Or(strings.Join(appendNonEmpty(nil, strings.TrimSpace(emptyText(m.CPU)), mem), " · "), strings.TrimSpace(fb))
}
func scDate(isRunID bool, raws ...string) string {
	for _, raw := range raws {
		raw = strings.TrimSpace(raw)
		p, _, cut := strings.Cut(raw, "-")
		if ts, err := time.Parse(pick(isRunID, "20060102T150405Z", time.RFC3339Nano), pick(isRunID && cut, p, raw)); err == nil && (!isRunID || cut) {
			return ts.Local().Format("2006-01-02")
		}
		if !isRunID && len(raw) >= 10 {
			return raw[:10]
		}
	}
	return time.Now().Format("2006-01-02")
}
func scFilename(prefix, raw string) string {
	slug := strings.Join(strings.FieldsFunc(strings.ToLower(raw), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), "-")
	for len(slug) > 48 {
		_, sz := utf8.DecodeLastRuneInString(slug)
		slug = strings.TrimRight(slug[:len(slug)-sz], "-")
	}
	return pick(slug != "", prefix+"-"+slug+".png", prefix+".png")
}
func scEntryFromRun(loc string, run core.ReportRun) shareCardEntry {
	name, eng, bk := shareCardCleanModelLabel(reportModel(run)), reportRunEngine(run), strings.TrimSpace(run.Profile.Engine.Backend)
	e := shareCardEntry{
		Name: name, Subtitle: strings.Join(appendNonEmpty(nil, eng, strings.ToUpper(bk), shareCardContextLabel(run.ContextSize)), " · "), BrandHint: name, Engine: eng, Backend: bk, BundleLabel: strings.TrimSpace(run.Facets.BundleLabel),
		ContextSize: cloneBytesPtr(run.ContextSize), Passed: cloneBytesPtr(run.Dashboard.Quality.Numerator), Total: cloneBytesPtr(run.Dashboard.Quality.Denominator), QualityComplete: run.Dashboard.Quality.Complete,
		PeakMemGiB: scNum(run.Dashboard.SampledPeakRSSBytes, 1<<30), MinAvailGiB: scNum(run.Dashboard.SampledMinimumAvailableBytes, 1<<30), LatencyP50Sec: scNum(run.Dashboard.Latency.P50, 1000), LatencyP95Sec: scNum(run.Dashboard.Latency.P95, 1000),
		CompletionNum: cloneBytesPtr(run.Summary.CompletionRate.Numerator), CompletionDen: cloneBytesPtr(run.Summary.CompletionRate.Denominator), ScorePct: scScorePct(run.Dashboard.Quality.Complete, nil, run.Dashboard.Quality.Numerator, run.Dashboard.Quality.Denominator),
	}
	if tp := run.Dashboard.Throughput; tp != nil {
		e.DecodeTPS, e.OutputTPS = scNum(tp.DecodeTokensPerSecond, 1), scNum(tp.OutputTokensPerSecond, 1)
	}
	for _, c := range run.Dashboard.Categories {
		if c.Rate.Numerator != nil && c.Rate.Denominator != nil && *c.Rate.Denominator > 0 {
			e.Categories = append(e.Categories, shareCardCategory{c.ID, shareCardCategoryLabel(loc, c.ID, c.Label), *c.Rate.Numerator, *c.Rate.Denominator})
		}
	}
	return e
}
func scEntryFromCompare(name string, m core.ReportCompareMetrics, backend string, hero bool) shareCardEntry {
	n, bk, ok := strings.TrimSpace(name), strings.TrimSpace(backend), m.QualityComplete == nil || *m.QualityComplete
	return shareCardEntry{Name: n, BrandHint: n, Backend: bk, Subtitle: strings.ToUpper(bk), Hero: hero, Passed: cloneBytesPtr(m.Passed), Total: cloneBytesPtr(m.Valid), QualityComplete: ok, ScorePct: scScorePct(ok, m.Rate, m.Passed, m.Valid), DecodeTPS: scNum(m.DecodeTokensPerSecond, 1), OutputTPS: scNum(m.OutputTokensPerSecond, 1), PeakMemGiB: scNum(m.PeakMemoryBytes, 1<<30), LatencyP50Sec: scNum(m.LatencyP50Ms, 1000), LatencyP95Sec: scNum(m.LatencyP95Ms, 1000)}
}
func scAllowedTemplates(entries []shareCardEntry, preferRank, addPareto, addSingle bool) []shareCardTemplate {
	if len(entries) == 1 {
		return []shareCardTemplate{shareTemplateSingle}
	}
	hasRank, pts := len(shareCardRankMetrics(entries)) > 0, ([]shareCardEntry)(nil)
	pts, _ = shareCardParetoEntries(entries)
	out := pick(preferRank && hasRank, []shareCardTemplate{shareTemplateLeaderboard, shareTemplateQwenGrid}, []shareCardTemplate{shareTemplateQwenGrid})
	out = pick(addPareto && len(pts) >= 2, append(out, shareTemplatePareto), out)
	out = pick(!preferRank && hasRank, append(out, shareTemplateLeaderboard), out)
	return pick(addSingle, append(out, shareTemplateSingle), out)
}
func buildSingleRunShareCard(loc string, run core.ReportRun, fallbackHW string) shareCardSpec {
	e := scEntryFromRun(loc, run)
	e.Hero = true
	return shareCardSpec{Kicker: l10n.T(loc, "share_card.kicker.single"), Title: e.Name, Subtitle: e.Subtitle, BundleLabel: e.BundleLabel, Hardware: scHardwareFromMachine(run.Profile.Machine, fallbackHW), DateLabel: scDate(true, run.Source.RunID), DefaultTemplate: shareTemplateSingle, AllowedTemplates: []shareCardTemplate{shareTemplateSingle}, Entries: []shareCardEntry{e}, SuggestedFilename: scFilename("inferyard", e.Name)}
}
func buildBatchReportShareCard(loc string, runs []core.ReportRun, selectedIndex int, fallbackHW string) shareCardSpec {
	if len(runs) <= 1 {
		return pick(len(runs) == 1, func() shareCardSpec { return buildSingleRunShareCard(loc, runs[0], fallbackHW) }, func() shareCardSpec { return shareCardSpec{} })()
	}
	selIdx, facets, entries := pick(selectedIndex >= 0 && selectedIndex < len(runs), selectedIndex, 0), analyzeReportBatch(runs), make([]shareCardEntry, len(runs))
	facets.multiBundle = false
	for i, run := range runs {
		entries[i] = scEntryFromRun(loc, run)
		entries[i].Hero = i == selIdx
		if d := strings.Join(reportRunSubtitleParts(run, facets), " · "); !facets.multiModel && d != "" {
			entries[i].Name, entries[i].Subtitle = d, entries[i].Name
		}
	}
	selected := entries[selIdx]
	shareCardDisambiguateNames(entries)
	sel := entries[selIdx]
	copy(entries[1:selIdx+1], entries[:selIdx])
	entries[0] = sel
	return shareCardSpec{SelectedRun: &selected, Kicker: l10n.T(loc, "share_card.footer.brand"), Title: l10n.T(loc, "share_card.title.batch"), Subtitle: l10n.Tf(loc, "share_card.subtitle.batch", "count", len(runs)), Hardware: scHardwareFromMachine(runs[selIdx].Profile.Machine, fallbackHW), DateLabel: scDate(true, runs[selIdx].Source.RunID), DefaultTemplate: shareTemplateQwenGrid, AllowedTemplates: scAllowedTemplates(entries, false, true, true), Entries: entries, SuggestedFilename: scFilename("inferyard-batch", selected.Name)}
}
func buildCompareShareCard(loc string, cmpData *core.ReportComparison) shareCardSpec {
	if cmpData == nil {
		return shareCardSpec{}
	}
	sides := [2]string{l10n.T(loc, "share_card.compare.side_a"), l10n.T(loc, "share_card.compare.side_b")}
	entries := []shareCardEntry{scEntryFromCompare(sides[0], cmpData.LeftQuality, cmpData.LeftBackend, true), scEntryFromCompare(sides[1], cmpData.RightQuality, cmpData.RightBackend, false)}
	if len(cmpData.Runs) == 1 {
		r, catIdx := cmpData.Runs[0], [2]map[string]int{{}, {}}
		mdls, bks := [2]string{r.LeftModel, r.RightModel}, [2]string{cmp.Or(strings.TrimSpace(r.LeftBackend), strings.TrimSpace(cmpData.LeftBackend)), cmp.Or(strings.TrimSpace(r.RightBackend), strings.TrimSpace(cmpData.RightBackend))}
		for i, m := range [2]*core.ReportCompareMetrics{r.Left, r.Right} {
			if m != nil {
				entries[i] = scEntryFromCompare(shareCardCleanModelLabel(cmp.Or(strings.TrimSpace(mdls[i]), strings.TrimSpace(r.Model), sides[i])), *m, bks[i], i == 0)
				entries[i].Subtitle, entries[i].SpeedMetric = sides[i], r.SpeedMetric
			}
		}
		for _, cs := range cmpData.Cases {
			for i, req := range [2]*core.ReportRequest{cs.Left, cs.Right} {
				if req != nil {
					cat, pass := strings.TrimSpace(req.CategoryLabel), req.Quality != nil && *req.Quality == "pass"
					if cat != "" && (pass || (req.Quality != nil && *req.Quality == "fail") || (req.Quality == nil && req.State == "failed")) {
						k, ok := catIdx[i][cat]
						if !ok {
							k, catIdx[i][cat] = len(entries[i].Categories), len(entries[i].Categories)
							entries[i].Categories = append(entries[i].Categories, shareCardCategory{ID: cat, Label: shareCardCategoryLabel(loc, cat, cat)})
						}
						entries[i].Categories[k].Total, entries[i].Categories[k].Passed = entries[i].Categories[k].Total+1, entries[i].Categories[k].Passed+pick(pass, int64(1), 0)
					}
				}
			}
		}
	}
	shareCardDisambiguateNames(entries)
	return shareCardSpec{Kicker: l10n.T(loc, "share_card.kicker.compare"), Title: fmt.Sprintf("%s vs %s", entries[0].Name, entries[1].Name), Subtitle: l10n.T(loc, "share_card.subtitle.compare"), DateLabel: time.Now().Format("2006-01-02"), DefaultTemplate: shareTemplateQwenGrid, AllowedTemplates: scAllowedTemplates(entries, false, false, false), Entries: entries, SuggestedFilename: scFilename("inferyard-compare", entries[0].Name+"-vs-"+entries[1].Name)}
}
func buildSweepShareCard(loc string, rec core.SweepRecord) shareCardSpec {
	metric, entries := core.SweepDisplayMetric(rec), []shareCardEntry(nil)
	for _, it := range rec.Items {
		if it.Status == core.SweepItemDone && it.Metrics != nil {
			mdl, pSum, eng := shareCardCleanModelLabel(cmp.Or(strings.TrimSpace(it.Request.Model), strings.TrimSpace(rec.Base.Model))), strings.TrimSpace(sweepItemParamSummary(rec, it)), cmp.Or(strings.TrimSpace(it.Request.Engine), strings.TrimSpace(it.Family), strings.TrimSpace(rec.Family))
			lbl, sub := pick(!rec.IsCombo() && pSum != "", pSum, mdl), pick(!rec.IsCombo() && pSum != "", mdl, cmp.Or(pSum, eng))
			e := scEntryFromCompare(lbl, *it.Metrics, "", sweepIsRecommendedItem(rec, it.Index))
			e.BrandHint, e.Subtitle, e.Engine, e.SpeedMetric = mdl, pick(rec.IsCombo() && pSum != "" && eng != "" && !strings.Contains(strings.ToLower(pSum), strings.ToLower(eng)), eng+" · "+pSum, sub), eng, metric
			entries = append(entries, e)
		}
	}
	shareCardDisambiguateNames(entries)
	slices.SortStableFunc(entries, func(a, b shareCardEntry) int {
		return cmp.Or(pick(a.Hero != b.Hero, pick(a.Hero, -1, 1), 0), cmpDescFloatPtr(a.ScorePct, b.ScorePct), cmpDescFloatPtr(a.metricVal(metric), b.metricVal(metric)))
	})
	if len(entries) > 0 {
		entries[0].Hero = true
	}
	allowed, title := scAllowedTemplates(entries, true, true, false), pick(rec.IsCombo(), l10n.T(loc, "share_card.title.sweep_combo"), cmp.Or(shareCardCleanModelLabel(rec.Base.Model), l10n.T(loc, "sweep.tab")))
	return shareCardSpec{Kicker: l10n.T(loc, "share_card.kicker.sweep"), Title: title, Subtitle: l10n.Tf(loc, "share_card.subtitle.sweep", "count", len(entries)), BundleLabel: strings.TrimSpace(rec.Bundle), Hardware: strings.Join(sweepMachineHardwareParts(loc, rec.Hardware), " · "), DateLabel: scDate(false, rec.UpdatedAt, rec.CreatedAt), DefaultTemplate: allowed[0], AllowedTemplates: allowed, Entries: entries, SuggestedFilename: scFilename("inferyard-best-config", title)}
}
func buildSpeedShareCard(loc string, task *speedTask, hw string) shareCardSpec {
	if task == nil {
		return shareCardSpec{}
	}
	ctx, mdl := int64(task.context), shareCardCleanModelLabel(task.model)
	e := shareCardEntry{Name: mdl, Subtitle: fmt.Sprintf("%s · %s", strings.TrimSpace(task.engine), speedContext(task.context)), BrandHint: mdl, Engine: task.engine, Backend: task.backend, ContextSize: &ctx, Hero: true, SpeedMetric: "decode"}
	if task.summary != nil {
		e.PrefillTPS, e.DecodeTPS, e.LatencyP50Sec = scNum(task.summary.prefill, 1), scNum(task.summary.decode, 1), scNum(task.summary.seconds, 1)
	}
	for i, smp := range task.samples {
		if smp.decode != nil || smp.prefill != nil {
			e.SpeedSamples = append(e.SpeedSamples, shareCardSpeedSample{fmt.Sprintf("#%d", i+1), scNum(smp.prefill, 1), scNum(smp.decode, 1)})
		}
	}
	return shareCardSpec{Kicker: l10n.T(loc, "common.context_speed"), Title: mdl, Subtitle: e.Subtitle, BundleLabel: "zh-context-speed", Hardware: strings.TrimSpace(hw), DateLabel: scDate(false, task.startedAt), DefaultTemplate: shareTemplateSingle, AllowedTemplates: []shareCardTemplate{shareTemplateSingle}, IsSpeedCard: true, Entries: []shareCardEntry{e}, SuggestedFilename: scFilename("inferyard-speed", mdl)}
}

// --- Ranking, Axis & Offscreen Render Pipeline ---
func shareCardRankMetrics(entries []shareCardEntry) []string {
	dec, out, sc := 0, 0, 0
	for _, e := range entries {
		dec, out, sc = dec+pick(e.DecodeTPS != nil, 1, 0), out+pick(e.OutputTPS != nil, 1, 0), sc+pick(e.ScorePct != nil, 1, 0)
	}
	return appendNonEmpty(nil, pick(out > dec && out >= 2, core.CompareSpeedOutput, pick(dec >= 2, core.CompareSpeedDecode, "")), pick(sc >= 2, "score", ""))
}
func shareCardParetoEntries(entries []shareCardEntry) ([]shareCardEntry, string) {
	m := ""
	if ms := shareCardRankMetrics(entries); len(ms) > 0 && ms[0] != "score" {
		m = ms[0]
	}
	return slices.DeleteFunc(slices.Clone(entries), func(e shareCardEntry) bool { return e.ScorePct == nil || e.metricVal(m) == nil || *e.metricVal(m) <= 0 }), m
}
func prepareShareCard(spec shareCardSpec, opts shareCardOptions, loc string) (shareCardSpec, string) {
	total, metric := len(spec.Entries), ""
	switch opts.Template {
	case shareTemplateSingle:
		if spec.SelectedRun != nil {
			spec.Kicker, spec.Entries = l10n.T(loc, "share_card.kicker.single"), []shareCardEntry{*spec.SelectedRun}
		}
	case shareTemplatePareto:
		spec.Entries, metric = shareCardParetoEntries(spec.Entries)
	case shareTemplateQwenGrid:
		spec.Entries = spec.Entries[:min(4, total)]
	case shareTemplateLeaderboard:
		if metrics := shareCardRankMetrics(spec.Entries); len(metrics) > 0 {
			metric = pick(opts.RankByScore && len(metrics) > 1, "score", metrics[0])
			ranked := slices.DeleteFunc(slices.Clone(spec.Entries), func(e shareCardEntry) bool { return e.metricVal(metric) == nil })
			slices.SortStableFunc(ranked, func(a, b shareCardEntry) int { return cmpDescFloatPtr(a.metricVal(metric), b.metricVal(metric)) })
			spec.Entries, spec.Subtitle = ranked[:min(8, len(ranked))], l10n.Tf(loc, "share_card.subtitle.ranking", "metric", l10n.T(loc, shareCardMetricKey(metric)))
		}
	}
	if spec.SelectedRun != nil && len(spec.Entries) > 0 {
		if bnd := spec.Entries[0].BundleLabel; !slices.ContainsFunc(spec.Entries, func(e shareCardEntry) bool { return e.BundleLabel != bnd }) {
			spec.BundleLabel = bnd
		} else {
			spec.Entries = slices.Clone(spec.Entries)
			for i := range spec.Entries {
				if b := spec.Entries[i].BundleLabel; b != "" {
					dst := pick(opts.Template == shareTemplatePareto, &spec.Entries[i].Name, &spec.Entries[i].Subtitle)
					*dst = pick(opts.Template == shareTemplatePareto, *dst+"\n"+b, b+"\n"+*dst)
				}
			}
		}
	}
	if shown := len(spec.Entries); opts.Template != shareTemplateSingle && shown > 0 && shown < total {
		spec.Subtitle = joinNonEmptyParts(spec.Subtitle, l10n.Tf(loc, "share_card.subtitle.showing", "shown", shown, "total", total))
	}
	return spec, metric
}
func niceAxisScale(maxVal, minCeil float64) (float64, []float64) {
	if minCeil == 0 {
		return 100, []float64{100, 75, 50, 25}
	}
	target := max(pick(maxVal > 0, maxVal, minCeil)*1.12, minCeil)
	raw, exp, cands := target/3, math.Pow(10, math.Floor(math.Log10(target/3))), [6]float64{1, 1.5, 2, 2.5, 5, 10}
	mult := cands[max(0, slices.IndexFunc(cands[:], func(c float64) bool { return raw/exp <= c || c == 10 }))]
	step := pick(mult*exp >= 1, math.Ceil(mult*exp), mult*exp)
	steps := max(3, int(math.Ceil(target/step)))
	step, steps = pick(steps > 4, step*2, step), pick(steps > 4, max(3, int(math.Ceil(target/(step*2)))), steps)
	ticks := make([]float64, steps)
	for i := range steps {
		ticks[i] = step * float64(steps-i)
	}
	return step * float64(steps), ticks
}
func renderShareCardRGBA(spec shareCardSpec, opts shareCardOptions) (*image.RGBA, error) {
	if len(spec.Entries) == 0 {
		return nil, errors.New("share card has no entries")
	}
	w, h := shareCardCanvasWidth(opts.Ratio), float32(0)
	ui.Render(func() { renderShareCardView(spec, opts, func(m float32) { h = max(h, m) }) }, w, 2400, 1)
	img := ui.Render(func() { renderShareCardView(spec, opts, nil) }, w, min(3600, max(240, int(math.Ceil(float64(h))))), shareCardRenderScale)
	return img, pick(img == nil || img.Bounds().Empty(), errors.New("offscreen render produced empty image"), nil)
}
func renderShareCardPNG(spec shareCardSpec, opts shareCardOptions) ([]byte, *image.RGBA, error) {
	img, err := renderShareCardRGBA(spec, opts)
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	err = png.Encode(&buf, img)
	return buf.Bytes(), img, err
}

// --- Shared Canvas Chrome, Primitives & Unified Bar Pipeline ---
func scFont(sz float32, w s.Weight, fg s.Color, tnum bool) s.Attr {
	return pick(tnum, s.Of(s.FontSize(sz), s.FontWeight(w), s.TextColor(fg), s.FontFeatures("tnum")), s.Of(s.FontSize(sz), s.FontWeight(w), s.TextColor(fg)))
}
func scOptText(txt string, attrs ...s.Attr) {
	if txt != "" {
		ui.Text(txt).Style(attrs...).TruncateMiddle()
	}
}
func scColGrid(cols int, gap float32, n int, cell func(int), extra ...s.Attr) {
	if n > 0 {
		ui.Box().Style(append([]s.Attr{s.Width(s.Fill), s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(gap)}, extra...)...).Children(func() {
			for i := range n {
				cell(i)
			}
		})
	}
}
func scMeasure(p *ui.Painter, txt string, st s.Attr, maxW float32) (w, h float32) {
	if l := p.ShapeText(txt, st, maxW); l != nil {
		w, h = l.Width, l.Height
	}
	return
}
func scPaintText(p *ui.Painter, x, y, ax, ay float32, txt string, st s.Attr) {
	lw, lh := scMeasure(p, txt, st, 0)
	p.RichText(x-lw*ax, y-lh*ay, 0, ui.Span{Text: txt, Style: st})
}
func scDrawBrandIcon(p *ui.Painter, rect ui.Rect, hint string, mono s.Color) {
	if svg, isMono := resolveBrandModelIcon(hint); svg != nil {
		pick(isMono, func() { p.Icon(svg, rect, mono) }, func() { p.Image(svg, rect, ui.Contain) })()
	}
}
func (pal shareCardPalette) brandBox(sz, rad, iconSz float32, hint string) {
	ui.Box().Style(s.Width(sz), s.Height(sz), s.Radius(rad), s.Background(pal.soft), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Draw(func(p *ui.Painter, r ui.Rect) {
		scDrawBrandIcon(p, ui.Rect{X: r.X + (r.W-iconSz)/2, Y: r.Y + (r.H-iconSz)/2, W: iconSz, H: iconSz}, hint, pal.ink)
	})
}
func (pal shareCardPalette) barBox(h float32, cfg scVBarChart) {
	ui.Box().Style(s.Width(s.Fill), s.Height(h)).Draw(func(p *ui.Painter, r ui.Rect) { pal.paintBars(p, r, cfg) })
}
func (pal shareCardPalette) paintBars(p *ui.Painter, r ui.Rect, cfg scVBarChart) {
	n, t, hasX := len(cfg.ptrs), design.TokensOf(), len(cfg.xLabels) > 0
	if n == 0 || cfg.maxVal <= 0 || r.W <= 36 || r.H <= 40 {
		return
	}
	inset, barGap, colRad := t.Space.Rel.Atomic, pick(cfg.compact, t.Space.Rel.Tight, t.Space.Rel.Group), pick(hasX, float32(6), pick(cfg.compact, float32(3), float32(5)))
	plotX, plotW, barAreaH, baseY := r.X, r.W, r.H-28, r.Y+r.H-inset
	if cfg.showAxis {
		axisW, tickSt := pick(hasX, float32(32), float32(24)), scFont(11, 500, pal.faint, true)
		for _, tk := range cfg.ticks {
			lw, _ := scMeasure(p, formatAxisTick(tk), tickSt, 0)
			axisW = min(pick(hasX, float32(60), float32(56)), max(axisW, lw))
		}
		gap, botP := pick(hasX, float32(8), t.Space.Rel.Tight), pick(hasX, float32(28), inset)
		plotX, plotW, barAreaH, baseY = r.X+axisW+gap, r.W-axisW-gap, r.H-pick(hasX, float32(28), float32(24))-botP, r.Y+r.H-botP
		if plotW <= 36 || barAreaH <= 36 {
			return
		}
		for _, tk := range cfg.ticks {
			y := baseY - float32(max(0, min(1, tk/cfg.maxVal)))*barAreaH
			p.Line(plotX, y, plotX+plotW, y, 1, pal.grid)
			scPaintText(p, r.X+axisW, y, 1, 0.5, formatAxisTick(tk), tickSt)
		}
		if hasX {
			p.Line(plotX, baseY, plotX+plotW, baseY, 1, pal.rule)
		}
	}
	slotW, barW, startX, maxValW, step := plotW/float32(n), float32(0), plotX, float32(0), 1
	if hasX {
		dynW := min(min(float32(76), max(pick(n <= 12 && slotW > 18, float32(12), float32(6)), slotW*pick(n <= 12 && slotW > 18, float32(0.58), float32(0.68)))), max(float32(4), slotW-2))
		barW, maxValW = pick(!cfg.checkCrowd, min(float32(72), max(float32(12), slotW-8)), dynW), max(float32(14), slotW-2)
		for n > 12 && float32(step)*slotW < pick(cfg.portrait, float32(36), float32(44)) && step < n {
			step++
		}
	} else {
		barW = min(pick(cfg.compact, float32(42), float32(78)), (plotW-barGap*float32(n-1))/float32(n))
		startX, slotW, maxValW = plotX+max(float32(0), (plotW-(barW*float32(n)+barGap*float32(max(0, n-1))))/2), barW+barGap, max(float32(16), barW+barGap-4)
	}
	lastRight := plotX - 100
	for i, vp := range cfg.ptrs {
		cx := pick(hasX, plotX+(float32(i)+0.5)*slotW, startX+float32(i)*slotW+barW/2)
		bx := cx - barW/2
		if i < len(cfg.xLabels) && (step == 1 || i%step == 0 || (i == n-1 && (n-1)%step >= max(1, step/2))) {
			fitSpan, lw := fitCanvasMiddleLine(p, ui.Span{Text: cfg.xLabels[i], Style: scFont(pick(cfg.portrait, float32(10.5), float32(12)), 600, pal.muted, hasDigit(cfg.xLabels[i]))}, max(16, slotW*float32(step)-4))
			p.RichText(max(plotX, min(plotX+plotW-lw, cx-lw/2)), baseY+8, 0, fitSpan)
		}
		if vp == nil {
			if !cfg.checkCrowd || step == 1 || i%step == 0 {
				scPaintText(p, cx, baseY-4, 0.5, 1, "—", scFont(pick(cfg.checkCrowd, float32(12), float32(11.5)), 500, pal.faint, false))
			}
			continue
		}
		val, isHero := *vp, i < len(cfg.entries) && cfg.entries[i].Hero
		sz, wt, fg := pick(cfg.checkCrowd, pick(cfg.portrait, float32(11.5), float32(13)), pick(cfg.compact, float32(12), float32(13))), s.Weight(pick(cfg.checkCrowd, 750, pick(isHero, 700, 600))), pick(cfg.checkCrowd || isHero, pal.ink, pal.muted)
		txt, st := cfg.fmtFn(i, val), scFont(sz, wt, fg, true)
		vw, vh := scMeasure(p, txt, st, 0)
		if vw*0.85 > maxValW && math.Abs(val) >= 1000 {
			txt = design.CompactNumber(val)
			vw, vh = scMeasure(p, txt, st, 0)
		}
		if vw > maxValW {
			st = scFont(max(sz*0.85, sz*(maxValW/vw)), wt, fg, true)
			vw, vh = scMeasure(p, txt, st, 0)
		}
		vx, topY := max(plotX, min(plotX+plotW-vw, cx-vw/2)), baseY
		if val <= 0 && !(hasX && cfg.showAxis) {
			p.Line(bx, baseY, bx+barW, baseY, 2, pal.rule)
		} else if val > 0 {
			hPx := max(float32(1), float32(math.Round(max(0, min(1, val/cfg.maxVal))*float64(barAreaH))))
			topY = baseY - hPx
			col, rad := pick(len(cfg.entries) > 0 && i < len(pal.bars), pal.bars[min(i, len(pal.bars)-1)], pal.accent), max(float32(0), min(colRad, barW/2, hPx))
			p.FillPathGradient((&ui.Path{}).MoveTo(bx, baseY).LineTo(bx, topY+rad).QuadTo(bx, topY, bx+rad, topY).LineTo(bx+barW-rad, topY).QuadTo(bx+barW, topY, bx+barW, topY+rad).LineTo(bx+barW, baseY).Close(), ui.LinearGradient{From: col, To: col.Mix(pal.bg, .4), Angle: 180, Oklab: true})
			if !hasX && !cfg.compact && i < len(cfg.entries) && barW >= 24 && hPx >= 28 {
				p.Fill(ui.Rect{X: bx + (barW-20)/2, Y: topY + 4, W: 20, H: 20}, pal.logoBg, 5)
				scDrawBrandIcon(p, ui.Rect{X: bx + (barW-20)/2 + 3, Y: topY + 7, W: 14, H: 14}, cfg.entries[i].BrandHint, s.Hex("#18181b"))
			}
		}
		if !cfg.checkCrowd || vx >= lastRight+4 {
			p.RichText(vx, topY-vh-4, 0, ui.Span{Text: txt, Style: st})
			lastRight = vx + vw
		}
	}
}
func renderShareCardView(spec shareCardSpec, opts shareCardOptions, onMeasured func(float32)) {
	mode, norm := core.NormalizeTheme(opts.ThemeMode), core.NormalizeAccent(opts.Accent)
	dark := pick(mode == core.ThemeLight, false, pick(mode == core.ThemeDark, true, opts.StudioDark))
	ensureGeistFont()
	th, p := design.BasePalette(dark), design.PaletteForAccent(norm, dark)
	th.Dark, th.Radius, th.Spacing, th.Font, th.FontSize = dark, 8, 4, geistFontFamily, 13
	design.ApplyPalette(th, p)
	bg, hero := pick(dark, p.Background, p.Surface), pick(dark && norm != core.AccentMono, p.Chart[0], p.Accent)
	bars := pick(norm == core.AccentMono, [4]s.Color{hero, hero.Mix(bg, .25), hero.Mix(bg, .46), hero.Mix(bg, .66)}, [4]s.Color{hero, hero.Mix(bg, pick[float32](dark, .24, .34)), hero.Mix(bg, pick[float32](dark, .46, .61)), p.Muted.Mix(bg, .12)})
	pal, portrait, loc := shareCardPalette{bg, p.Text, p.Muted, p.Tertiary.Mix(p.Muted, .45), p.Border, p.BorderSubtle, p.Sunken, s.Hex("#f8fafc"), hero, bars}, opts.Ratio == shareRatioPortrait, cmp.Or(opts.Locale, l10n.CurrentLocale())
	spec, metric := prepareShareCard(spec, opts, loc)
	ui.Themed(th).Style(s.Width(s.Fill), s.Background(pal.bg), pick(onMeasured == nil, s.Height(s.Fill), s.Of())).Children(func() {
		t, padH := design.TokensOf(), pick(portrait, design.TokensOf().Space.Inset.Page, design.TokensOf().Space.Scale.S9)
		ui.Column().Lang(loc).Style(s.Width(s.Fill), s.Background(pal.bg), s.TextColor(pal.ink), s.Padding(pick(portrait, t.Space.Scale.S7, t.Space.Scale.S8), padH, pick(portrait, t.Space.Inset.Page, t.Space.Scale.S7), padH), s.Gap(t.Space.Rel.Chapter), pick(portrait, s.Of(s.MinHeight(636), s.Justify(s.SpaceBetween)), s.Of())).Draw(func(_ *ui.Painter, r ui.Rect) {
			if onMeasured != nil && r.H > 0 {
				onMeasured(r.Y + r.H)
			}
		}).Children(func() {
			showBrand, titleTxt, subTxt := opts.Template == shareTemplateSingle && len(spec.Entries) > 0, spec.Title, spec.Subtitle
			if showBrand {
				titleTxt, subTxt = spec.Entries[0].Name, cmp.Or(spec.Entries[0].Subtitle, spec.Subtitle)
			}
			pick(portrait, func() ui.Element { return ui.Column().Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Tight)) }, func() ui.Element {
				return ui.Row().Style(s.Width(s.Fill), s.Align(s.End), s.Justify(s.SpaceBetween), s.Gap(t.Space.Rel.Section))
			})().Children(func() {
				hCenter(t.Space.Rel.Group, func() {
					if showBrand {
						pal.brandBox(44, 11, 26, spec.Entries[0].BrandHint)
					}
					vStack(t.Space.Rel.Atomic, func() {
						scOptText(spec.Kicker, scFont(12, 700, pal.accent, false), s.SingleLine(true), s.LetterSpacing(0.3))
						balancedText(titleTxt).Style(scFont(pick(portrait, float32(22), float32(26)), 750, pal.ink, false), s.MaxLines(2)).TruncateMiddle()
						scOptText(subTxt, scFont(13, 400, pal.muted, true), s.SingleLine(true))
					}).Style(s.MinWidth(0))
				}).Style(s.MinWidth(0), pick(!portrait, s.Grow(1), s.Of()))
				scOptText(shareCardHardwareText(spec, opts), scFont(pick(portrait, float32(12), float32(12.5)), 500, pal.muted, true), s.MaxWidth(pick(portrait, float32(9999), float32(360))), s.MinWidth(0), s.SingleLine(true))
			})
			if len(spec.Entries) > 0 {
				switch opts.Template {
				case shareTemplatePareto:
					drawParetoScatterChart(pal, spec.Entries, loc, metric, portrait)
				case shareTemplateSingle:
					renderShareCardSingle(pal, spec, loc, portrait)
				case shareTemplateLeaderboard:
					renderShareCardLeaderboard(pal, spec, metric, portrait)
				default:
					renderShareCardQwenGrid(pal, spec, loc, portrait)
				}
			}
			vStack(t.Space.Rel.Group, func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(pal.rule))
				ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(t.Space.Rel.Group)).Children(func() {
					hCenter(t.Space.Rel.Tight, func() {
						ui.Box().Style(s.Width(18), s.Height(18), s.NoShrink(true), s.Radius(5), s.Background(pal.ink), s.Align(s.Center), s.Justify(s.Center)).Children(func() { ui.Text("IY").Style(scFont(9, 800, pal.bg, false), s.SingleLine(true)) })
						scOptText(joinNonEmptyParts(l10n.T(loc, "share_card.footer.brand"), spec.BundleLabel), scFont(12.5, 600, pal.muted, false), s.MinWidth(0), s.Shrink(1), s.SingleLine(true))
					}).Style(s.MinWidth(0), s.Shrink(1))
					scOptText(spec.DateLabel, scFont(12.5, 400, pal.faint, true), s.MinWidth(0), s.Shrink(1), s.SingleLine(true))
				})
			})
		})
	})
}

// --- Templates: Qwen Grid, Single, Leaderboard, Pareto ---
func renderShareCardQwenGrid(pal shareCardPalette, spec shareCardSpec, loc string, portrait bool) {
	t, entries := design.TokensOf(), spec.Entries
	pal.bars[1] = pick(len(entries) == 2, pal.bars[3], pal.bars[1])
	legend := func() {
		scColGrid(min(len(entries), pick(portrait, 2, 4)), t.Space.Rel.Section, len(entries), func(i int) {
			hRow(t.Space.Rel.Tight, func() {
				ui.Box().Style(s.Width(18), s.Height(9), s.Margin(t.Space.Rel.Atomic, 0, 0, 0), s.Radius(3), s.NoShrink(true), s.Background(pal.bars[i]))
				vStack(t.Space.Rel.Atomic, func() {
					balancedText(entries[i].Name).Style(scFont(13.5, s.Weight(pick(entries[i].Hero, 700, 600)), pal.ink, false), s.MaxLines(3)).TruncateMiddle()
					scOptText(entries[i].Subtitle, scFont(11.5, 400, pal.muted, false), s.MaxLines(2))
				}).Style(s.MinWidth(0))
			}).Style(s.MinWidth(0))
		})
	}
	pick(portrait, legend, func() {})()
	type panel struct {
		title, sub string
		total      float64
		cfg        scVBarChart
	}
	catIdx, cats, ceils := map[string]int{}, []panel(nil), [5]float64{0, 10, 10, 8, 1}
	for i, e := range entries {
		for _, c := range e.Categories {
			if c.Total > 0 {
				k, ok := catIdx[c.ID]
				if !ok {
					k, catIdx[c.ID] = len(cats), len(cats)
					cats = append(cats, panel{title: c.Label, total: float64(c.Total), cfg: scVBarChart{ptrs: make([]*float64, len(entries)), maxVal: 1, entries: entries, compact: true}})
				}
				v := float64(c.Passed) / float64(c.Total)
				cats[k].cfg.ptrs[i], cats[k].total = &v, pick(cats[k].total == float64(c.Total), cats[k].total, -1)
			}
		}
	}
	var metrics []panel
	for idx, md := range [5][3]string{{"score", "common.metric.score", "share_card.unit.score_pct"}, {"decode", "common.metric.decode_speed", "share_card.unit.tps_higher"}, {"output", "common.metric.output_throughput", "share_card.unit.tps_higher"}, {"mem", "common.metric.process_memory", "share_card.unit.gib_lower"}, {"lat", "common.metric.median_latency", "share_card.unit.sec_lower"}} {
		if idx == 4 && len(metrics) >= 4 && len(cats) > 0 {
			break
		}
		ptrs, maxV, has := make([]*float64, len(entries)), 0.0, false
		for i, e := range entries {
			if v := e.metricVal(md[0]); v != nil {
				ptrs[i], maxV, has = v, max(maxV, *v), true
			}
		}
		if has {
			fMax, ticks := niceAxisScale(maxV, ceils[idx])
			metrics = append(metrics, panel{title: l10n.T(loc, md[1]), sub: l10n.T(loc, md[2]), cfg: scVBarChart{ptrs: ptrs, maxVal: fMax, ticks: ticks, fmtFn: func(_ int, v float64) string { return fmt.Sprintf("%.1f", v) }, entries: entries, showAxis: true}})
		}
	}
	scColGrid(pick(portrait, min(2, len(metrics)), len(metrics)), t.Space.Rel.Chapter, len(metrics), func(i int) {
		vStack(t.Space.Rel.Atomic, func() {
			scOptText(metrics[i].title, scFont(15, 700, pal.ink, false), s.SingleLine(true))
			scOptText(metrics[i].sub, scFont(12, 400, pal.muted, false), s.SingleLine(true))
			pal.barBox(168, metrics[i].cfg)
		}).Style(s.MinWidth(0))
	})
	if len(cats) > 0 {
		commonMax := cats[0].total > 0 && !slices.ContainsFunc(cats[1:], func(p panel) bool { return p.total != cats[0].total })
		vStack(t.Space.Rel.Section, func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(pal.rule))
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween)).Children(func() {
				ui.Text(l10n.T(loc, "share_card.section.categories")).Style(scFont(16, 700, pal.ink, false))
				scOptText(pick(commonMax, l10n.Tf(loc, "share_card.section.categories_max", "max", int64(cats[0].total)), ""), scFont(12, 400, pal.muted, false), s.SingleLine(true))
			})
			scColGrid(min(len(cats), pick(portrait, 3, 6)), t.Space.Scale.S5, len(cats), func(i int) {
				pn, tot := cats[i], cats[i].total
				pn.cfg.fmtFn = func(_ int, v float64) string {
					return pick(tot < 0, fmt.Sprintf("%.1f", v*100), fmt.Sprintf("%.0f", math.Round(v*tot)))
				}
				vStack(t.Space.Rel.Atomic, func() {
					pal.barBox(116, pn.cfg)
					hCenter(t.Space.Rel.Atomic, func() {
						scOptText(pn.title, scFont(12, 600, pal.ink, false), s.MinWidth(0), s.SingleLine(true))
						scOptText(pick(commonMax, "", pick(tot < 0, "%", fmt.Sprintf("/ %.0f", tot))), scFont(11.5, 400, pal.muted, false), s.SingleLine(true), s.NoShrink(true))
					}).Style(s.Width(s.Fill), s.Justify(s.Center))
				}).Style(s.MinWidth(0))
			})
		})
	}
	pick(!portrait, legend, func() {})()
}
func renderShareCardSingle(pal shareCardPalette, spec shareCardSpec, loc string, portrait bool) {
	t, e := design.TokensOf(), spec.Entries[0]
	var kpis [][4]string
	if spec.IsSpeedCard {
		med := l10n.T(loc, "share_card.unit.median")
		kpis = [][4]string{{l10n.T(loc, "share_card.metric.prefill_speed"), scFmtPtr(e.PrefillTPS, "%.1f", "—"), "tok/s", med}, {l10n.T(loc, "common.metric.decode_speed"), scFmtPtr(e.DecodeTPS, "%.1f", "—"), "tok/s", med}, {l10n.T(loc, "common.metric.input_time"), scFmtPtr(e.LatencyP50Sec, "%.2f", "—"), "s", shareCardContextLabel(e.ContextSize)}}
	} else {
		useOut, hasCnt := (e.SpeedMetric == "output" && e.OutputTPS != nil) || e.DecodeTPS == nil, e.Passed != nil && e.Total != nil && *e.Total > 0
		sub1 := func(ok bool, v *float64, k string) string {
			return pick(ok && v != nil, func() string { return l10n.Tf(loc, k, "value", scFmtPtr(v, "%.1f", "")) }, func() string { return "" })()
		}
		kpis = [][4]string{
			{l10n.T(loc, "common.metric.score"), pick(e.ScorePct == nil && hasCnt, func() string { return fmt.Sprintf("%d/%d", *e.Passed, *e.Total) }, func() string { return scFmtPtr(e.ScorePct, "%.1f", "—") })(), pick(e.ScorePct != nil, "%", ""), pick(e.ScorePct != nil && hasCnt, func() string { return l10n.Tf(loc, "share_card.kpi.passed_of", "passed", *e.Passed, "total", *e.Total) }, func() string { return "" })()},
			{l10n.T(loc, pick(!useOut, "common.metric.decode_speed", "common.metric.output_throughput")), scFmtPtr(pick(useOut, e.OutputTPS, e.DecodeTPS), "%.1f", "—"), "tok/s", sub1(!useOut, e.OutputTPS, "share_card.kpi.output_sub")},
			{l10n.T(loc, "common.metric.process_memory"), scFmtPtr(e.PeakMemGiB, "%.2f", "—"), "GiB", sub1(true, e.MinAvailGiB, "share_card.kpi.min_avail_sub")},
			{l10n.T(loc, "common.metric.median_latency"), scFmtPtr(e.LatencyP50Sec, "%.2f", "—"), "s", cmp.Or(scFmtPtr(e.LatencyP95Sec, "P95 %.2f s", ""), pick(e.CompletionNum != nil && e.CompletionDen != nil, func() string {
				return l10n.Tf(loc, "share_card.kpi.completed_sub", "done", *e.CompletionNum, "total", *e.CompletionDen)
			}, func() string { return "" })())},
		}
	}
	valSz := pick(portrait, pick(len(kpis) == 3, float32(23), float32(27)), float32(34))
	vStack(0, func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(pal.rule))
		scColGrid(pick(portrait && len(kpis) == 4, 2, len(kpis)), t.Space.Rel.Section, len(kpis), func(i int) {
			vStack(t.Space.Rel.Atomic, func() {
				ui.Text(kpis[i][0]).Style(scFont(13, 500, pal.muted, false), s.SingleLine(true))
				ui.Row().Style(s.Align(s.End), s.Gap(t.Space.Rel.Atomic)).Children(func() {
					ui.Text(kpis[i][1]).Style(scFont(valSz, 800, pick(kpis[i][1] == "—", pal.faint, pick(i == 0, pal.accent, pal.ink)), true), s.SingleLine(true))
					scOptText(pick(kpis[i][1] != "—", kpis[i][2], ""), scFont(13, 600, pal.muted, false), s.SingleLine(true), s.Padding(0, 0, t.Space.Inset.ControlY, 0), s.NoShrink(true))
				})
				scOptText(kpis[i][3], scFont(12, 400, pal.muted, true), s.SingleLine(true))
			}).Style(s.MinWidth(0))
		}, s.Padding(t.Space.Inset.Surface, 0))
		ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(pal.rule))
	})
	if spec.IsSpeedCard && len(e.SpeedSamples) > 0 {
		useDec, maxV, ptrs, xLbl := slices.ContainsFunc(e.SpeedSamples, func(smp shareCardSpeedSample) bool { return smp.Decode != nil }), 0.0, make([]*float64, len(e.SpeedSamples)), make([]string, len(e.SpeedSamples))
		for i, smp := range e.SpeedSamples {
			xLbl[i] = smp.Label
			if v := pick(useDec, smp.Decode, smp.Prefill); v != nil {
				ptrs[i], maxV = v, max(maxV, *v)
			}
		}
		ceil, ticks := niceAxisScale(maxV, 10)
		vStack(t.Space.Rel.Tight, func() {
			balancedText(l10n.Tf(loc, "share_card.section.speed_samples", "metric", l10n.T(loc, pick(useDec, "common.metric.decode_speed", "share_card.metric.prefill_speed")))).Style(scFont(14, 700, pal.ink, false))
			pal.barBox(pick(portrait, float32(232), float32(274)), scVBarChart{ptrs: ptrs, maxVal: ceil, ticks: append(ticks, 0), fmtFn: func(_ int, v float64) string { return fmt.Sprintf("%.1f", v) }, xLabels: xLbl, showAxis: true, checkCrowd: true, portrait: portrait})
		})
	} else if len(e.Categories) > 0 {
		cats, total := e.Categories, e.Categories[0].Total
		mixed := slices.ContainsFunc(cats, func(c shareCardCategory) bool { return c.Total != total })
		scale, note := pick(mixed, 100.0, float64(total)), pick(mixed, l10n.T(loc, "share_card.unit.score_pct"), l10n.Tf(loc, "share_card.section.categories_max", "max", total))
		ticks, rowH := []float64{scale, scale * .75, scale * .5, scale * .25, 0}, pick(slices.ContainsFunc(cats, func(c shareCardCategory) bool { return c.Passed > 0 }), pick(portrait, float32(174), float32(236)), float32(64))
		vStack(t.Space.Rel.Section, func() {
			hRow(t.Space.Rel.Group, func() {
				ui.Text(l10n.T(loc, "share_card.section.categories")).Style(scFont(16, 700, pal.ink, false))
				ui.Text(note).Style(scFont(12, 400, pal.muted, true))
			}).Style(s.Justify(s.SpaceBetween))
			for rc := range slices.Chunk(cats, min(len(cats), pick(portrait, 3, 6))) {
				ptrs, xLbl := make([]*float64, len(rc)), make([]string, len(rc))
				for i, cat := range rc {
					v := pick(mixed, float64(cat.Passed)*100/float64(max(1, cat.Total)), float64(cat.Passed))
					ptrs[i], xLbl[i] = pick(cat.Total > 0, &v, nil), cat.Label
				}
				pal.barBox(rowH, scVBarChart{ptrs: ptrs, maxVal: scale, ticks: ticks, xLabels: xLbl, showAxis: rowH > 80, portrait: portrait, fmtFn: func(i int, _ float64) string { return fmt.Sprintf("%d / %d", rc[i].Passed, rc[i].Total) }})
			}
		})
	}
}
func renderLeaderboardRowIdentity(pal shareCardPalette, r shareCardLeaderboardRow) {
	t := design.TokensOf()
	hCenter(t.Space.Rel.Group, func() {
		pal.brandBox(36, 8, 22, r.entry.BrandHint)
		vStack(t.Space.Rel.Atomic, func() {
			balancedText(r.entry.Name).Style(scFont(15, s.Weight(pick(r.isLead, 750, 650)), pal.ink, false), s.MaxLines(2)).TruncateMiddle()
			scOptText(r.entry.Subtitle, scFont(12, 400, pal.muted, true), s.MaxLines(2))
		}).Style(s.MinWidth(0))
	}).Style(s.MinWidth(0))
}
func renderShareCardLeaderboard(pal shareCardPalette, spec shareCardSpec, metric string, portrait bool) {
	c, t, useSp, maxV := ui.Current(), design.TokensOf(), metric != "" && metric != "score", 0.0
	rows, mainS, subS, maxMW, maxSW := make([]shareCardLeaderboardRow, len(spec.Entries)), make([]string, len(spec.Entries)), make([]string, 0, len(spec.Entries)), float32(0), float32(0)
	unitPad := pick(useSp, c.ShapeText("tok/s", scFont(11.5, 550, pal.muted, false), 0).Width+4, float32(0))
	for i, e := range spec.Entries {
		v, val, mTxt, uTxt := e.metricVal(metric), float32(0), "—", ""
		if v != nil {
			maxV, val, mTxt, uTxt = max(maxV, *v), float32(max(0, *v)), pick(useSp, fmt.Sprintf("%.1f", *v), fmt.Sprintf("%.1f%%", *v)), pick(useSp, "tok/s", "")
		}
		scPart := pick(!useSp, "", pick(e.Passed != nil && e.Total != nil && *e.Total > 0, func() string { return fmt.Sprintf("%d/%d", *e.Passed, *e.Total) }, func() string { return scFmtPtr(e.ScorePct, "%.1f%%", "") })())
		sTxt := strings.Join(appendNonEmpty(nil, scPart, scFmtPtr(e.PeakMemGiB, "%.1f GiB", "")), " · ")
		rows[i], mainS[i] = shareCardLeaderboardRow{e, val, i == 0, pick(i == 0, pal.accent, pal.muted.Mix(pal.bg, .22)), mTxt, uTxt, sTxt}, mTxt
		maxMW, maxSW, subS = max(maxMW, c.ShapeText(mTxt, scFont(16, 750, pal.ink, true), 0).Width+pick(uTxt != "", unitPad, 0)), max(maxSW, c.ShapeText(sTxt, scFont(11, 400, pal.muted, true), 0).Width), appendNonEmpty(subS, sTxt)
	}
	scaleV, numW := float32(pick(!useSp, 100.0, pick(maxV <= 0, 1.0, maxV))), max(float32(132), min(float32(216), max(maxMW, maxSW)+6))
	mainSz, subSz := fitMetricScale(mainS, 16, 750, max(60, numW-unitPad)), fitMetricScale(subS, 11, 400, numW)
	for _, row := range rows {
		bar := func(extra ...s.Attr) {
			ui.Box().Style(append([]s.Attr{s.Height(20), s.Radius(5), s.Background(pal.soft)}, extra...)...).Draw(func(p *ui.Painter, rect ui.Rect) {
				if ratio := min(float32(1), row.ratio/scaleV); ratio > 0 && rect.W > 0 {
					rect.W *= ratio
					p.FillGradient(rect, ui.LinearGradient{From: row.color.Mix(pal.bg, .46), To: row.color, Angle: 90, Oklab: true}, min(5, rect.W/2))
				}
			})
		}
		num := func(extra ...s.Attr) {
			ui.Column().Style(append([]s.Attr{s.Align(s.End), s.Gap(t.Space.Rel.Atomic), s.NoShrink(true)}, extra...)...).Children(func() {
				ui.Row().Style(s.Align(s.End), s.Gap(t.Space.Rel.Atomic)).Children(func() {
					ui.Text(row.mainText).Style(scFont(mainSz, 750, pick(row.isLead, pal.accent, pal.ink), true), s.SingleLine(true))
					scOptText(row.unitText, scFont(11.5, 550, pal.muted, false), s.SingleLine(true), s.NoShrink(true))
				})
				scOptText(row.subText, scFont(subSz, 400, pal.muted, true), s.SingleLine(true))
			})
		}
		if portrait {
			vStack(t.Space.Rel.Tight, func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(t.Space.Rel.Group)).Children(func() {
					ui.Box().Style(s.Grow(1), s.MinWidth(0)).Children(func() { renderLeaderboardRowIdentity(pal, row) })
					num()
				})
				bar(s.Width(s.Fill))
			})
		} else {
			hCenter(t.Space.Rel.Section, func() {
				ui.Box().Style(s.Width(296), s.NoShrink(true), s.MinWidth(0)).Children(func() { renderLeaderboardRowIdentity(pal, row) })
				bar(s.Grow(1), s.MinWidth(0))
				num(s.Width(numW))
			}).Style(s.Width(s.Fill))
		}
	}
}
func drawParetoScatterChart(pal shareCardPalette, entries []shareCardEntry, loc, metric string, portrait bool) {
	if len(entries) < 2 {
		return
	}
	ui.Box().Style(s.Width(s.Fill), s.Height(pick(portrait, float32(380), float32(430)))).Draw(func(p *ui.Painter, r ui.Rect) {
		plotX, plotY, plotW, plotH := r.X+52, r.Y+32, r.W-84, r.H-80
		if plotW <= 80 || plotH <= 80 {
			return
		}
		type pt struct {
			entry        shareCardEntry
			speed, score float64
			x, y, rad    float32
			pareto       bool
		}
		pts, minS, maxS, maxSp := make([]pt, len(entries)), math.MaxFloat64, -math.MaxFloat64, 0.0
		for i, e := range entries {
			sp, sc := *e.metricVal(metric), *e.ScorePct
			pts[i], minS, maxS, maxSp = pt{entry: e, speed: sp, score: sc}, min(minS, sc), max(maxS, sc), max(maxSp, sp)
		}
		yMax := math.Min(100, math.Ceil((maxS+3)/2)*2)
		yMin := max(0.0, min(math.Floor((minS-3)/2)*2, yMax-10))
		xMax, _ := niceAxisScale(maxSp, 10)
		sx := func(v float64) float32 { return plotX + float32(max(0, min(1, v/xMax)))*plotW }
		sy := func(v float64) float32 { return plotY + float32(max(0, min(1, (yMax-v)/(yMax-yMin))))*plotH }
		tickSt, capSt := scFont(11, 500, pal.faint, true), scFont(11.5, 600, pal.muted, false)
		for i := range 6 {
			v, xv := yMin+(yMax-yMin)*float64(i)/5, xMax*float64(i)/5
			y, x := sy(v), sx(xv)
			p.Line(plotX, y, plotX+plotW, y, 1, pal.grid)
			scPaintText(p, plotX-8, y, 1, 0.5, fmt.Sprintf("%.0f%%", v), tickSt)
			p.StrokePath((&ui.Path{}).MoveTo(x, plotY).LineTo(x, plotY+plotH).Dash(0, 3, 4), 1, pal.grid)
			scPaintText(p, x, plotY+plotH+8, 0.5, 0, formatAxisTick(xv), tickSt)
		}
		scPaintText(p, plotX+4, r.Y+4, 0, 0, l10n.T(loc, "share_card.axis.score"), capSt)
		scPaintText(p, plotX+plotW/2, r.Y+r.H-16, 0.5, 0, l10n.Tf(loc, "share_card.axis.speed", "metric", l10n.T(loc, shareCardMetricKey(metric))), capSt)
		pad4 := func(c ui.Rect) ui.Rect { return ui.Rect{X: c.X - 4, Y: c.Y - 4, W: c.W + 8, H: c.H + 8} }
		placed, frontier := []ui.Rect(nil), []pt(nil)
		overlap := func(c ui.Rect) (area float32) {
			for _, o := range placed {
				area += max(float32(0), min(c.X+c.W, o.X+o.W)-max(c.X, o.X)) * max(float32(0), min(c.Y+c.H, o.Y+o.H)-max(c.Y, o.Y))
			}
			return area
		}
		for i := range pts {
			pts[i].pareto = !slices.ContainsFunc(pts, func(o pt) bool {
				return o.speed >= pts[i].speed && o.score >= pts[i].score && (o.speed > pts[i].speed || o.score > pts[i].score)
			})
			pts[i].rad, pts[i].x, pts[i].y = pick(pts[i].entry.Hero, float32(17), pick(pts[i].pareto, float32(15.5), float32(14))), sx(pts[i].speed), sy(pts[i].score)
			placed = append(placed, pad4(ui.Rect{X: pts[i].x - pts[i].rad, Y: pts[i].y - pts[i].rad, W: pts[i].rad * 2, H: pts[i].rad * 2}))
			if pts[i].pareto {
				frontier = append(frontier, pts[i])
			}
		}
		slices.SortFunc(frontier, func(a, b pt) int { return cmp.Compare(a.speed, b.speed) })
		if len(frontier) >= 2 {
			lp, ap := (&ui.Path{}).MoveTo(frontier[0].x, frontier[0].y), (&ui.Path{}).MoveTo(frontier[0].x, frontier[0].y)
			for _, q := range frontier[1:] {
				lp, ap = lp.LineTo(q.x, q.y), ap.LineTo(q.x, q.y)
			}
			p.FillPathGradient(ap.LineTo(frontier[len(frontier)-1].x, sy(yMin)).LineTo(frontier[0].x, sy(yMin)).Close(), ui.LinearGradient{From: pal.accent.Alpha(0.14), To: pal.accent.Alpha(0), Angle: 180})
			p.StrokePath(lp.Dash(0, 6, 5), 2, pal.accent.Alpha(0.85))
			midA, midB, tagSt, tagTxt := frontier[len(frontier)/2-1], frontier[len(frontier)/2], scFont(11, 700, pal.accent, false), l10n.T(loc, "share_card.frontier")
			tw, th := scMeasure(p, tagTxt, tagSt, 0)
			bx, by, dys := max(plotX+4, min(plotX+plotW-tw-4, (midA.x+midB.x)/2-tw/2)), max(plotY+4, min(midA.y, midB.y)-24), [5]float32{0, -16, 16, -32, 32}
			tagAt := func(d float32) ui.Rect {
				return ui.Rect{X: bx, Y: max(plotY+4, min(plotY+plotH-th-4, by+d)), W: tw, H: th}
			}
			tagRect := tagAt(dys[max(0, slices.IndexFunc(dys[:], func(d float32) bool { return overlap(pad4(tagAt(d))) == 0 }))])
			placed = append(placed, pad4(tagRect))
			p.RichText(tagRect.X, tagRect.Y, 0, ui.Span{Text: tagTxt, Style: tagSt})
		}
		for _, q := range pts {
			circ := ui.Rect{X: q.x - q.rad, Y: q.y - q.rad, W: q.rad * 2, H: q.rad * 2}
			p.Fill(circ, pal.logoBg, q.rad)
			p.Border(circ, pick(q.entry.Hero || q.pareto, pal.accent, pal.faint), pick(q.entry.Hero, float32(2.5), pick(q.pareto, float32(1.8), float32(1.3))), q.rad)
			scDrawBrandIcon(p, ui.Rect{X: q.x - q.rad*0.55, Y: q.y - q.rad*0.55, W: q.rad * 1.1, H: q.rad * 1.1}, q.entry.BrandHint, s.Hex("#18181b"))
		}
		maxLblW, dirs := min(float32(180), max(float32(120), plotW*0.46)), [8][2]float32{{1, 0}, {-1, 0}, {0, -1}, {0, 1}, {1, -1}, {-1, -1}, {1, 1}, {-1, 1}}
		for _, q := range pts {
			lRad, subTxt := pick(q.entry.Hero, float32(18), float32(15)), fmt.Sprintf("%.1f%% · %.1f\u00a0tok/s%s", q.score, q.speed, scFmtPtr(q.entry.PeakMemGiB, " · %.1f\u00a0GiB", ""))
			nSt, sSt := scFont(11.5, s.Weight(pick(q.entry.Hero, 750, pick(q.pareto, 700, 550))), pick(q.entry.Hero || q.pareto, pal.ink, pal.muted), false), scFont(10, 500, pal.faint, true)
			nw, nh := scMeasure(p, q.entry.Name, nSt, maxLblW)
			sw, sh := scMeasure(p, subTxt, sSt, maxLblW)
			lw, lh := max(nw, sw), nh+sh+4
			chosen, best := ui.Rect{X: max(plotX+4, min(r.X+r.W-lw-4, q.x+lRad+8)), Y: max(plotY, min(plotY+plotH-lh, q.y-lh/2)), W: lw, H: lh}, float32(math.MaxFloat32)
			for k := 0; k < 24 && best > 0; k++ {
				g, d := lRad+8+float32(k/8)*16, dirs[k%8]
				c := ui.Rect{X: q.x + pick(d[0] > 0, g, pick(d[0] < 0, -g-lw, -lw/2)), Y: q.y + pick(d[1] > 0, g, pick(d[1] < 0, -g-lh, -lh/2)), W: lw, H: lh}
				if a := overlap(pad4(c)); c.X >= plotX+4 && c.X+lw <= r.X+r.W-4 && c.Y >= plotY && c.Y+lh <= plotY+plotH && a < best {
					chosen, best = c, a
				}
			}
			bg := pad4(chosen)
			nx, ny := max(bg.X, min(q.x, bg.X+bg.W)), max(bg.Y, min(q.y, bg.Y+bg.H))
			if d := float32(math.Hypot(float64(nx-q.x), float64(ny-q.y))); d > lRad+12 {
				p.Line(q.x+(nx-q.x)/d*(lRad+4), q.y+(ny-q.y)/d*(lRad+4), nx, ny, 1, pal.faint.Alpha(0.65))
			}
			placed = append(placed, bg)
			p.Fill(bg, pal.bg.Alpha(0.86), 4)
			p.RichText(chosen.X, chosen.Y, maxLblW, ui.Span{Text: q.entry.Name, Style: nSt})
			p.RichText(chosen.X, chosen.Y+nh+4, maxLblW, ui.Span{Text: subTxt, Style: sSt})
		}
	})
}

// --- Dialog UI & Export ---
func (st *shareCardDialogState) canExport() bool {
	return st != nil && st.open && !st.rendering && !st.exporting && len(st.pngBytes) > 0
}
func (vs *viewState) shareCardHardwareForNode(nodeID string) string {
	raw := vs.device.Snapshot
	if id := strings.TrimSpace(nodeID); id != "" && id != core.LocalNodeID {
		node, _ := vs.findNode(id)
		raw = node.DeviceSnapshot.Snapshot
	}
	obj := parseHardwareSnapshot(raw)
	if len(obj) == 0 {
		return ""
	}
	parts := appendNonEmpty(nil, obj.valueWithMissing("cpu_model", ""))
	for _, it := range obj.object("gpu").list("devices") {
		if nm := deviceItem(it).valueWithMissing("name", ""); nm != "" && (len(parts) == 0 || !strings.Contains(strings.ToLower(parts[0]), strings.ToLower(nm))) {
			parts = append(parts, nm)
			break
		}
	}
	if mem, ok := sweepDeviceBytes(obj["memory_total_bytes"]); ok && mem > 0 {
		parts = append(parts, scGB(mem))
	}
	return strings.Join(parts, " · ")
}
func currentUIContext() (c *ui.Context) { defer func() { _ = recover() }(); return ui.Current() }
func (vs *viewState) openShareCard(spec shareCardSpec) {
	if len(spec.Entries) == 0 {
		return
	}
	c := currentUIContext()
	vs.shareCard = &shareCardDialogState{open: true, spec: spec, opts: shareCardOptions{Template: spec.DefaultTemplate, Ratio: shareRatioLandscape, ThemeMode: core.ThemeSystem, Accent: pick(c != nil, design.AccentFor, design.DefaultAccent)(), StudioDark: c != nil && c.Theme().Dark, Locale: pick(c != nil, design.ContextLocale, l10n.CurrentLocale)()}}
	vs.triggerShareCardRender()
}
func (vs *viewState) runShareCardAsync(work func() func()) {
	if vs.win != nil || vs.updateWindow != nil {
		go func() { vs.updateView(work()) }()
	} else if work()(); currentUIContext() != nil {
		notifyActiveView()
	}
}
func (vs *viewState) triggerShareCardRender() {
	st := vs.shareCard
	if st == nil || !st.open {
		return
	}
	st.renderSeq++
	seq := st.renderSeq
	st.rendering, st.renderErr, st.pngBytes = true, "", nil
	img, err := renderShareCardRGBA(st.spec, st.opts)
	bmp := pick(err == nil, func() *ui.Bitmap { return ui.NewBitmap(img) }, func() *ui.Bitmap { return nil })()
	vs.runShareCardAsync(func() func() {
		var buf bytes.Buffer
		if err == nil {
			err = png.Encode(&buf, img)
		}
		return func() {
			if vs.shareCard != st || !st.open || st.renderSeq != seq {
				return
			}
			st.rendering = false
			if err != nil {
				st.renderErr, st.preview, st.zoomed = err.Error(), nil, false
			} else {
				st.pngBytes, st.preview, st.imgW, st.imgH = buf.Bytes(), bmp, img.Bounds().Dx(), img.Bounds().Dy()
			}
		}
	})
}
func (vs *viewState) shareCardDialog() {
	c, st, t := ui.Current(), vs.shareCard, design.TokensOf()
	if st == nil || !st.open {
		return
	}
	closeDialog := func() {
		st.open, st.rendering, st.exporting, st.zoomed, st.pngBytes, st.preview = false, false, false, false, nil, nil
		notifyActiveView()
	}
	title, sz := tr("share_card.action.export"), currentWindowSize()
	if a, d, l := design.AccentFor(), currentTheme().Dark, design.ContextLocale(); st.opts.Accent != a || st.opts.StudioDark != d || st.opts.Locale != l {
		st.opts.Accent, st.opts.StudioDark, st.opts.Locale = a, d, l
		c.Post(func() { vs.triggerShareCardRender(); notifyActiveView() })
	}
	modalW, previewH, openSig := min(float32(1040), max(float32(320), sz.Width-64)), min(float32(504), max(float32(240), sz.Height-244)), ui.NewSignal(true)
	ui.Watch(openSig.Get, func(cur, prev bool) {
		if prev && !cur {
			pick(st.zoomed, func() { st.zoomed = false; openSig.Set(true); notifyActiveView() }, closeDialog)()
		}
	})
	renderPreview := func() {
		ui.ButtonBase().Key("share-card-preview").Style(s.Width(s.Fill), s.Cursor(pick(st.zoomed, s.CursorZoomOut, s.CursorZoomIn)), pick(st.zoomed, s.Of(s.AspectRatio(float32(st.imgW)/float32(max(1, st.imgH))), s.NoShrink(true)), s.Height(s.Fill))).FocusRingOffset(-2).Label(tr(pick(st.zoomed, "share_card.dialog.collapse", "share_card.dialog.expand"))).OnClick(func() { st.zoomed = !st.zoomed; notifyActiveView() }).Draw(func(p *ui.Painter, r ui.Rect) {
			if bw, bh := ui.ImageSize(st.preview); bw > 0 && bh > 0 && r.W > 0 && r.H > 0 {
				sc := min(r.W/bw, r.H/bh)
				dst := ui.Rect{X: r.X + (r.W-bw*sc)/2, Y: r.Y + (r.H-bh*sc)/2, W: bw * sc, H: bh * sc}
				if !st.zoomed {
					p.Shadow(dst, 5, 0, 3, 10, 0, s.RGBA(0, 0, 0, 0.12))
				}
				p.Image(st.preview, dst, ui.Contain)
			}
		})
	}
	renderStage := func(h float32, extra ...s.Attr) {
		if st.zoomed && st.preview != nil {
			renderPreview()
			return
		}
		design.ApplyMaterial(ui.Box().Style(append([]s.Attr{s.Width(s.Fill), s.Height(h), s.Radius(t.Radius.Control), s.Align(s.Center), s.Justify(s.Center), s.Padding(t.Space.Inset.NestedX), s.Gap(t.Space.Rel.Tight)}, extra...)...), design.MaterialSunken).Children(func() {
			if st.preview != nil {
				renderPreview()
			} else if st.rendering {
				design.DotLoader(dots.PatternOrbit, 20, t.Color.Accent, "")
			} else if st.renderErr != "" {
				prettyText(tr("share_card.dialog.render_failed")).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.Danger.Fg))
				button(tr("common.retry")).OnClick(func() { vs.triggerShareCardRender(); notifyActiveView() })
			}
		})
	}
	studioDialogSig(openSig, design.DialogOptions{Key: "share-card-dialog", Label: title}, modalW, func(panel ui.Element) {
		panel.Key("share-card-dialog").Children(func() {
			design.DialogScrollScaffold(pick(st.zoomed, "share-card-zoom-scroll", "share-card-dialog-scroll"),
				func() {
					hCenter(t.Space.Rel.Tight, func() {
						truncText(title, t.Type.CardTitle, 650, t.Color.FgPrimary, false)
						if st.rendering || st.exporting {
							design.DotLoader(dots.PatternOrbit, 14, t.Color.Accent, "")
							ui.Text(tr(pick(st.rendering, "share_card.dialog.rendering", "share_card.dialog.exporting"))).Style(scFont(t.Type.Caption, 400, t.Color.FgSecondary, false), s.SingleLine(true))
						} else if st.preview != nil && modalW >= 570 {
							ui.Text(trf("share_card.dialog.size_badge", "width", st.imgW, "height", st.imgH)).Style(scFont(t.Type.Caption, 400, t.Color.FgSecondary, true), s.SingleLine(true))
						}
						ui.Spacer()
						leadingIconButton(design.ButtonGhost, pick(st.zoomed, remixicon.ArrowLeft, remixicon.Search), tr(pick(st.zoomed, "share_card.dialog.edit", "share_card.dialog.zoom"))).Style(s.MinWidth(leadingIconButtonMinWidth(tr("share_card.dialog.zoom"), tr("share_card.dialog.edit")))).Disabled(st.preview == nil).OnClick(func() { st.zoomed = st.preview != nil && !st.zoomed; notifyActiveView() })
						outlineIconButton(remixicon.X, tr("common.close")).OnClick(closeDialog)
					}).Style(s.Width(s.Fill), s.MinWidth(0))
				},
				func() {
					if st.zoomed || modalW < 600 {
						renderStage(pick(st.zoomed, previewH, min(previewH, 300)))
						if !st.zoomed {
							vs.renderShareCardControls(st)
						}
					} else {
						ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Start), s.Gap(t.Space.Rel.Section)).Children(func() {
							renderStage(previewH, s.Grow(1), s.MinWidth(0))
							vs.renderShareCardControls(st, s.Width(224), s.NoShrink(true))
						})
					}
				},
				func() {
					if strings.TrimSpace(st.spec.Hardware) != "" {
						design.Checkbox(bindLocalSignal(&st.opts.HideHardware, true, func(hide bool) { st.preview = pick(hide, nil, st.preview); vs.triggerShareCardRender() }), tr("share_card.field.hide_hardware"))
					}
					ui.Spacer()
					button(tr("common.cancel")).OnClick(closeDialog)
					leadingIconButton(design.ButtonSecondary, remixicon.Download, tr("share_card.dialog.save")).Disabled(!st.canExport()).OnClick(vs.saveShareCardImage)
					leadingIconButton(design.ButtonPrimary, remixicon.Copy, tr("share_card.dialog.copy")).Disabled(!st.canExport()).OnClick(vs.copyShareCardImage)
				})
		})
	})
}
func (vs *viewState) renderShareCardControls(st *shareCardDialogState, extra ...s.Attr) {
	t, rankMetrics, rerender := design.TokensOf(), shareCardRankMetrics(st.spec.Entries), vs.triggerShareCardRender
	vStack(t.Space.Rel.Group, func() {
		if len(st.spec.AllowedTemplates) > 1 {
			tplSig, hc, icons := bindLocalSignal(&st.opts.Template, true, func(shareCardTemplate) { rerender() }), currentPreferences().HighContrast, [...]func() *ui.SVG{remixicon.Layers, remixicon.Activity, remixicon.FileText, remixicon.List}
			vStack(t.Space.Rel.Tight, func() {
				balancedText(tr("share_card.field.template")).Style(scFont(t.Type.Caption, 600, t.Color.FgSecondary, false))
				ui.RadioGroup(func() {
					for _, tpl := range st.spec.AllowedTemplates {
						active, label := st.opts.Template == tpl, tr(shareCardTemplateKeys[pick(int(tpl) < len(shareCardTemplateKeys), tpl, shareTemplateQwenGrid)])
						item := ui.RadioBase(tplSig, tpl).Style(s.Width(s.Fill), s.MinWidth(0), s.Height(t.Control.SM), s.Radius(t.Radius.Control), s.Padding(0, t.Space.Inset.ControlX), s.Gap(t.Space.Rel.Tight), s.Align(s.Center), s.Justify(s.Start), s.BorderWidth(1), pick(active, s.Of(s.Background(t.Color.AccentSelection), s.BorderColor(pick(hc, t.Color.Accent, t.Color.Accent.Alpha(0.45)))), s.Of(s.Background(t.Color.Surface), s.BorderColor(t.Color.BorderDefault), s.Hover(s.Background(t.Color.SurfaceHover), s.BorderColor(t.Color.BorderDefault)), s.Pressed(s.Background(t.Color.SurfacePressed), s.BorderColor(t.Color.BorderStrong))))).Label(label)
						var txt ui.Element
						item.Children(func() {
							fg := pick(active, t.Color.Chart[0], t.Color.FgSecondary)
							design.Icon(icons[tpl]).Style(s.Width(14), s.Height(14), s.NoShrink(true), s.TextColor(fg)).Role(ui.RoleNone)
							txt = ui.Text(label).Style(scFont(t.Type.Caption, s.Weight(pick(active, 650, 400)), pick(active, fg, t.Color.FgPrimary), false), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
							design.Icon(remixicon.Check).Style(s.Width(14), s.Height(14), s.NoShrink(true), s.TextColor(fg), s.Opacity(pick(active, float32(1), float32(0)))).Role(ui.RoleNone)
						})
						tooltipOnParentIfTruncated(item, txt, label, t.Type.Caption, pick(active, 650, 400))
					}
				}).Key("share-card-template").Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic)).Label(tr("share_card.field.template"))
			})
		}
		ui.Column().Key("share-card-rank-and-ratio").Style(s.Width(s.Fill), s.Gap(0)).Children(func() {
			collapseRevealPadded("share-card-rank-by", st.opts.Template == shareTemplateLeaderboard && len(rankMetrics) > 1, collapseSpacing{Bottom: t.Space.Inset.NestedX}, func() {
				shareCardSegmented("", tr("share_card.field.rank_by"), &st.opts.RankByScore, rerender, []design.NativeSelectOption[bool]{{Label: tr(shareCardMetricKey(rankMetrics[0])), Value: false}, {Label: tr("common.metric.score"), Value: true}})
			})
			shareCardSegmented("share-card-ratio-wrap", tr("share_card.field.ratio"), &st.opts.Ratio, rerender, []design.NativeSelectOption[shareCardRatio]{{Label: tr("share_card.ratio.landscape"), Value: shareRatioLandscape}, {Label: tr("share_card.ratio.portrait"), Value: shareRatioPortrait}})
		})
		shareCardSegmented("share-card-appearance-wrap", tr("common.appearance"), &st.opts.ThemeMode, rerender, []design.NativeSelectOption[string]{{Label: tr("share_card.theme.follow"), Value: core.ThemeSystem}, {Label: tr("common.theme.light"), Value: core.ThemeLight}, {Label: tr("common.theme.dark"), Value: core.ThemeDark}})
	}).Style(append([]s.Attr{sizeHeightTransition()}, extra...)...)
}
func shareCardSegmented[T comparable](wrapKey, title string, selected *T, onChange func(), options []design.NativeSelectOption[T]) {
	t, idx := design.TokensOf(), max(0, slices.IndexFunc(options, func(o design.NativeSelectOption[T]) bool { return o.Value == *selected }))
	idxSig := ui.NewSignal(idx)
	watchChanges(idxSig.Get, func(cur, _ int) {
		if cur >= 0 && cur < len(options) && *selected != options[cur].Value {
			*selected = options[cur].Value
			onChange()
			notifyActiveView()
		}
	})
	col := vStack(t.Space.Rel.Tight, func() {
		balancedText(title).Style(scFont(t.Type.Caption, 600, t.Color.FgSecondary, false))
		seg, itemR := ui.SegmentedBase(idxSig), design.ConcentricRadius(t.Radius.Control, t.Space.Inset.ControlY)
		seg.Group.Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.ControlY), s.Radius(t.Radius.Control), s.Background(t.Color.Sunken), s.BorderWidth(1), s.BorderColor(t.Color.BorderSubtle)).Label(title).Children(func() {
			for i, opt := range options {
				active := i == idx
				item := seg.Segment().Style(s.Grow(1), s.Basis(0), s.MinWidth(boldStableWidth(opt.Label, t.Type.Caption)+t.Space.Inset.ControlCompact*2), s.Align(s.Center), s.Justify(s.Center), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact), s.Radius(itemR)).Label(opt.Label)
				applySegmentedItemBg(item, active, false)
				item.Children(func() {
					ui.Text(opt.Label).Style(scFont(t.Type.Caption, s.Weight(pick(active, 600, 400)), pick(active, t.Color.FgPrimary, t.Color.FgSecondary), false), s.SingleLine(true))
				})
			}
		})
	})
	if wrapKey != "" {
		col.Key(wrapKey).Style(siblingPositionTransition())
	}
}
func (osShareCardSink) CopyPNG(data []byte) error {
	return pick(len(data) == 0, func() error { return errors.New("empty image") }, func() error { return mygo.Clipboard.WriteImage(data) })()
}
func (osShareCardSink) SavePNG(win *mygo.Window, title, defaultName string, data []byte) (string, bool, error) {
	if len(data) == 0 {
		return "", false, errors.New("empty image")
	}
	dest, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: win, Title: title, DefaultPath: defaultName, Filters: []mygo.FileFilter{{Name: "PNG", Extensions: []string{"png"}}}})
	if err != nil || dest == "" {
		return "", err == nil, err
	}
	dest += pick(filepath.Ext(dest) == "", ".png", "")
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".inferyard-card-*.tmp")
	if err == nil {
		_, wErr := tmp.Write(data)
		if err = cmp.Or(wErr, tmp.Chmod(0o644), tmp.Close()); err == nil {
			err = os.Rename(tmp.Name(), dest)
		}
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}
	return pick(err == nil, dest, ""), false, err
}
func (vs *viewState) exportShareCard(save bool) {
	st := vs.shareCard
	if !st.canExport() {
		return
	}
	loc, sink, data, win := pick(currentUIContext() != nil, design.ContextLocale, l10n.CurrentLocale)(), cmp.Or(vs.shareCardSink, shareCardSink(osShareCardSink{})), st.pngBytes, vs.win
	name := pick(st.opts.Template == shareTemplateSingle && st.spec.SelectedRun != nil, func() string { return scFilename("inferyard", st.spec.SelectedRun.Name) }, func() string { return cmp.Or(st.spec.SuggestedFilename, "inferyard-benchmark.png") })()
	st.exporting = true
	vs.runShareCardAsync(func() func() {
		okMsg, err := "", error(nil)
		if save {
			saved, cancelled, sErr := sink.SavePNG(win, l10n.T(loc, "share_card.dialog.save_title"), name, data)
			okMsg, err = pick(cancelled, "", l10n.Tf(loc, "share_card.toast.saved", "name", filepath.Base(saved))), sErr
		} else {
			okMsg, err = l10n.T(loc, "share_card.toast.copied"), sink.CopyPNG(data)
		}
		return func() {
			if vs.shareCard == st {
				st.exporting = false
			}
			if err != nil {
				vs.enqueueErrorToast(l10n.T(loc, pick(save, "share_card.toast.save_failed", "share_card.toast.copy_failed")))
			} else if okMsg != "" {
				vs.enqueueStatusToast(okMsg)
			}
		}
	})
}
func (vs *viewState) copyShareCardImage() { vs.exportShareCard(false) }
func (vs *viewState) saveShareCardImage() { vs.exportShareCard(true) }
