package pages

import (
	"bytes"
	"cmp"
	"errors"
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

const shareTemplateQwenGrid, shareTemplatePareto, shareTemplateSingle, shareTemplateLeaderboard shareCardTemplate = 0, 1, 2, 3
const shareRatioLandscape, shareRatioPortrait, shareCardRenderScale = shareCardRatio(0), shareCardRatio(1), float32(2)

type (
	shareCardTemplate uint8
	shareCardRatio    uint8
	shareCardCategory struct {
		ID, Label     string
		Passed, Total int64
	}
	shareCardCurvePoint struct {
		Label  string
		Decode *float64
	}
	shareCardEntry struct {
		Name, Subtitle, BrandHint, Engine, Backend, BundleLabel, SpeedMetric                              string
		ContextSize, Passed, Total, CompletionNum, CompletionDen                                          *int64
		Hero, QualityComplete                                                                             bool
		ScorePct, DecodeTPS, OutputTPS, PrefillTPS, PeakMemGiB, MinAvailGiB, LatencyP50Sec, LatencyP95Sec *float64
		WarmTTFTMS, CacheHitPct                                                                           *float64
		Categories                                                                                        []shareCardCategory
		DecodeCurve                                                                                       []shareCardCurvePoint
	}
	shareCardSpec struct {
		Kicker, Title, Subtitle, BundleLabel, Hardware, DateLabel, SuggestedFilename string
		DefaultTemplate                                                              shareCardTemplate
		AllowedTemplates                                                             []shareCardTemplate
		IsAgentCard                                                                  bool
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
		title, sub                              string
		ptrs                                    []*float64
		ticks                                   []float64
		maxVal, total                           float64
		fmtFn                                   func(int, float64) string
		xLabels                                 []string
		entries                                 []shareCardEntry
		showAxis, checkCrowd, portrait, compact bool
	}
	scPt struct {
		e        shareCardEntry
		sp, sc   float64
		x, y, rd float32
		pr       bool
	}
	osShareCardSink struct{}
)

var shareCardTemplateKeys = [...]string{"share_card.template.qwen_grid", "share_card.template.pareto", "share_card.template.single", "share_card.template.leaderboard"}

func (e shareCardEntry) metricVal(m string) *float64 {
	return pick(m == "score", e.ScorePct, pick(m == "decode", e.DecodeTPS, pick(m == "output", e.OutputTPS, pick(m == "mem", e.PeakMemGiB, pick(m == "lat", e.LatencyP50Sec, nil)))))
}
func shareCardCanvasWidth(r shareCardRatio) int { return pick(r == shareRatioPortrait, 580, 1120) }
func shareCardHardwareText(sp shareCardSpec, o shareCardOptions) string {
	return pick(o.HideHardware, "", rptTrim(sp.Hardware))
}
func shareCardMetricKey(m string) string {
	return pick(m == "decode", "common.metric.decode_speed", pick(m == "output", "common.metric.output_throughput", "common.metric.score"))
}
func formatAxisTick(v float64) string {
	return pick(math.Abs(v-math.Round(v)) < 0.05, rptFmt("%.0f", math.Round(v)), rptFmt("%.1f", v))
}
func scFmtPtr(v *float64, f, e string) string { return pick(v == nil, e, rptFmt(f, rptPtr(v))) }
func cmpDescFloatPtr(a, b *float64) int {
	return pick(a != nil && b != nil, cmp.Compare(rptPtr(b), rptPtr(a)), pick(a != nil, -1, pick(b != nil, 1, 0)))
}
func scGB(b int64) string               { return rptFmt("%.0f GB", max(1.0, math.Round(float64(b)/(1<<30)))) }
func scClamp(v, lo, hi float32) float32 { return max(lo, min(hi, v)) }
func scF(v float64) float32             { return float32(max(0, min(1, v))) }
func scRect(x, y, w, h float32) ui.Rect { return ui.Rect{X: x, Y: y, W: w, H: h} }
func scPad4(c ui.Rect) ui.Rect          { return scRect(c.X-4, c.Y-4, c.W+8, c.H+8) }
func scNum(v *float64, d float64) *float64 {
	r := rptPtr(v) / d
	return pick(v == nil || math.IsNaN(r) || math.IsInf(r, 0) || (d == 1<<30 && r <= 0) || (d == 1000 && r < 0), (*float64)(nil), &r)
}
func scCleanLabel(raw string) string {
	t := strings.TrimRight(rptTrim(raw), `/\`)
	return t[strings.LastIndexAny(t, `/\`)+1:]
}
func scSlot[T any](m map[string]int, xs *[]T, k string, val T) int {
	if i, ok := m[k]; ok {
		return i
	}
	m[k], *xs = len(*xs), append(*xs, val)
	return len(*xs) - 1
}
func scDisambiguate(es []shareCardEntry) {
	cnt, seen := map[string]int{}, map[string]int{}
	rptEach(es, func(_ int, e shareCardEntry) { cnt[e.Name+"\x00"+e.BundleLabel]++ })
	for i := range es {
		if e := &es[i]; cnt[e.Name+"\x00"+e.BundleLabel] > 1 {
			n := pick(rptTrim(e.Subtitle) != "" && rptTrim(e.Subtitle) != e.Name, e.Name+" ("+rptTrim(e.Subtitle)+")", e.Name)
			seen[n+"\x00"+e.BundleLabel]++
			e.Name = pick(seen[n+"\x00"+e.BundleLabel] > 1 || n == e.Name, rptFmt("%s #%d", n, seen[n+"\x00"+e.BundleLabel]), n)
		}
	}
}
func scCtxLabel(ctx *int64) string {
	v := rptPtr(ctx)
	return pick(v <= 0, "", pick(v >= 1024 && v%1024 == 0, rptFmt("%dK", v/1024), pick(v >= 1000 && v%1000 == 0, rptFmt("%dK", v/1000), rptFmt("%d", v))))
}
func scCatLabel(loc, id, fb string) string {
	k := "share_card.category." + strings.ToLower(rptTrim(id))
	return cmp.Or(pick(l10n.T(loc, k) != k, l10n.T(loc, k), ""), rptTrim(fb), rptTrim(id))
}
func scDate(isRunID bool, raws ...string) string {
	for _, raw := range raws {
		raw = rptTrim(raw)
		p, _, cut := strings.Cut(raw, "-")
		if ts, err := time.Parse(pick(isRunID, "20060102T150405Z", time.RFC3339Nano), pick(isRunID && cut, p, raw)); (err == nil && (!isRunID || cut)) || (!isRunID && len(raw) >= 10) {
			return pick(err == nil && (!isRunID || cut), ts.Local().Format("2006-01-02"), raw[:min(10, len(raw))])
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
func scResolveBrandOrg(raw string) string {
	return resolveModelIdentityByText(raw, "").Org
}
func scEntryFromRun(loc string, run core.ReportRun, hero bool) shareCardEntry {
	rawModel := reportModel(run)
	name, eng, bk, tp, q := scCleanLabel(rawModel), reportRunEngine(run), rptTrim(run.Profile.Engine.Backend), run.Dashboard.Throughput, run.Dashboard.Quality
	scV := float64(rptPtr(q.Numerator)) * 100 / float64(max(1, rptPtr(q.Denominator)))
	e := shareCardEntry{Name: name, Subtitle: joinNonEmptyParts(eng, strings.ToUpper(bk), scCtxLabel(run.ContextSize)), BrandHint: scResolveBrandOrg(rawModel), Engine: eng, Backend: bk, BundleLabel: rptTrim(run.Facets.BundleLabel), ContextSize: cloneBytesPtr(run.ContextSize), Hero: hero, Passed: cloneBytesPtr(q.Numerator), Total: cloneBytesPtr(q.Denominator), QualityComplete: q.Complete, PeakMemGiB: scNum(run.Dashboard.SampledPeakRSSBytes, 1<<30), MinAvailGiB: scNum(run.Dashboard.SampledMinimumAvailableBytes, 1<<30), LatencyP50Sec: scNum(run.Dashboard.Latency.P50, 1000), LatencyP95Sec: scNum(run.Dashboard.Latency.P95, 1000), CompletionNum: cloneBytesPtr(run.Summary.CompletionRate.Numerator), CompletionDen: cloneBytesPtr(run.Summary.CompletionRate.Denominator), ScorePct: pick(q.Complete && q.Numerator != nil && rptPtr(q.Denominator) > 0, &scV, (*float64)(nil)), DecodeTPS: pick(tp != nil, scNum(rptPtr(tp).DecodeTokensPerSecond, 1), (*float64)(nil)), OutputTPS: pick(tp != nil, scNum(rptPtr(tp).OutputTokensPerSecond, 1), (*float64)(nil))}
	for _, c := range run.Dashboard.Categories {
		e.Categories = rptPushIf(e.Categories, c.Rate.Numerator != nil && rptPtr(c.Rate.Denominator) > 0, shareCardCategory{c.ID, scCatLabel(loc, c.ID, c.Label), rptPtr(c.Rate.Numerator), rptPtr(c.Rate.Denominator)})
	}
	return e
}
func scEntryFromCompare(name, brand, sub, eng, backend, spM string, m core.ReportCompareMetrics, hero bool) shareCardEntry {
	n, bk, ok, scV := rptTrim(name), rptTrim(backend), m.QualityComplete == nil || *m.QualityComplete, float64(rptPtr(m.Passed))*100/float64(max(1, rptPtr(m.Valid)))
	return shareCardEntry{Name: n, BrandHint: rptTrim(brand), Subtitle: cmp.Or(sub, strings.ToUpper(bk)), Engine: eng, Backend: bk, SpeedMetric: spM, Hero: hero, Passed: cloneBytesPtr(m.Passed), Total: cloneBytesPtr(m.Valid), QualityComplete: ok, ScorePct: pick(!ok, (*float64)(nil), cmp.Or(scNum(m.Rate, 0.01), pick(m.Passed != nil && rptPtr(m.Valid) > 0, &scV, (*float64)(nil)))), DecodeTPS: scNum(m.DecodeTokensPerSecond, 1), OutputTPS: scNum(m.OutputTokensPerSecond, 1), PeakMemGiB: scNum(m.PeakMemoryBytes, 1<<30), LatencyP50Sec: scNum(m.LatencyP50Ms, 1000), LatencyP95Sec: scNum(m.LatencyP95Ms, 1000)}
}
func scAllowedTemplates(entries []shareCardEntry, preferRank, addPareto, addSingle bool) []shareCardTemplate {
	hasRank, pts := len(shareCardRankMetrics(entries)) > 0, ([]shareCardEntry)(nil)
	pts, _ = shareCardParetoEntries(entries)
	out := pick(preferRank && hasRank, []shareCardTemplate{shareTemplateLeaderboard, shareTemplateQwenGrid}, []shareCardTemplate{shareTemplateQwenGrid})
	return pick(len(entries) == 1, []shareCardTemplate{shareTemplateSingle}, rptPushIf(rptPushIf(rptPushIf(out, addPareto && len(pts) >= 2, shareTemplatePareto), !preferRank && hasRank, shareTemplateLeaderboard), addSingle, shareTemplateSingle))
}
func buildSingleRunShareCard(loc string, run core.ReportRun, fallbackHW string) shareCardSpec {
	e, m := scEntryFromRun(loc, run, true), run.Profile.Machine
	return shareCardSpec{Kicker: l10n.T(loc, "share_card.kicker.single"), Title: e.Name, Subtitle: e.Subtitle, BundleLabel: e.BundleLabel, Hardware: cmp.Or(joinNonEmptyParts(rptTrim(emptyText(m.CPU)), pick(rptPtr(m.MemoryTotalBytes) > 0, scGB(rptPtr(m.MemoryTotalBytes)), "")), rptTrim(fallbackHW)), DateLabel: scDate(true, run.Source.RunID), DefaultTemplate: shareTemplateSingle, AllowedTemplates: []shareCardTemplate{shareTemplateSingle}, Entries: []shareCardEntry{e}, SuggestedFilename: scFilename("inferyard", e.Name)}
}
func buildBatchReportShareCard(loc string, runs []core.ReportRun, selectedIndex int, fallbackHW string) shareCardSpec {
	if len(runs) <= 1 {
		return pick(len(runs) == 1, func() shareCardSpec { return buildSingleRunShareCard(loc, runs[0], fallbackHW) }, func() shareCardSpec { return shareCardSpec{} })()
	}
	selIdx, facets, es := pick(selectedIndex >= 0 && selectedIndex < len(runs), selectedIndex, 0), analyzeReportBatch(runs), make([]shareCardEntry, len(runs))
	facets.multiBundle = false
	for i, run := range runs {
		es[i] = scEntryFromRun(loc, run, i == selIdx)
		d := strings.Join(reportRunSubtitleParts(run, facets), " · ")
		es[i].Name, es[i].Subtitle = pick(!facets.multiModel && d != "", d, es[i].Name), pick(!facets.multiModel && d != "", es[i].Name, es[i].Subtitle)
	}
	selected, m := es[selIdx], runs[selIdx].Profile.Machine
	scDisambiguate(es)
	es = append([]shareCardEntry{es[selIdx]}, slices.Delete(es, selIdx, selIdx+1)...)
	return shareCardSpec{SelectedRun: &selected, Kicker: l10n.T(loc, "share_card.footer.brand"), Title: l10n.T(loc, "share_card.title.batch"), Subtitle: l10n.Tf(loc, "share_card.subtitle.batch", "count", len(runs)), Hardware: cmp.Or(joinNonEmptyParts(rptTrim(emptyText(m.CPU)), pick(rptPtr(m.MemoryTotalBytes) > 0, scGB(rptPtr(m.MemoryTotalBytes)), "")), rptTrim(fallbackHW)), DateLabel: scDate(true, runs[selIdx].Source.RunID), DefaultTemplate: shareTemplateQwenGrid, AllowedTemplates: scAllowedTemplates(es, false, true, true), Entries: es, SuggestedFilename: scFilename("inferyard-batch", selected.Name)}
}
func buildCompareShareCard(loc string, cmpData *core.ReportComparison) shareCardSpec {
	if cmpData == nil {
		return shareCardSpec{}
	}
	sides := [2]string{l10n.T(loc, "share_card.compare.side_a"), l10n.T(loc, "share_card.compare.side_b")}
	es := []shareCardEntry{scEntryFromCompare(sides[0], "", "", "", cmpData.LeftBackend, "", cmpData.LeftQuality, true), scEntryFromCompare(sides[1], "", "", "", cmpData.RightBackend, "", cmpData.RightQuality, false)}
	if len(cmpData.Runs) == 1 {
		r, catIdx := cmpData.Runs[0], [2]map[string]int{{}, {}}
		mdls, bks := [2]string{r.LeftModel, r.RightModel}, [2]string{cmp.Or(rptTrim(r.LeftBackend), rptTrim(cmpData.LeftBackend)), cmp.Or(rptTrim(r.RightBackend), rptTrim(cmpData.RightBackend))}
		for i, m := range [2]*core.ReportCompareMetrics{r.Left, r.Right} {
			rawMdl := cmp.Or(rptTrim(mdls[i]), rptTrim(r.Model))
			nm := scCleanLabel(cmp.Or(rawMdl, sides[i]))
			rptWhen(m != nil, func() { es[i] = scEntryFromCompare(nm, scResolveBrandOrg(rawMdl), sides[i], "", bks[i], r.SpeedMetric, *m, i == 0) })
		}
		for _, cs := range cmpData.Cases {
			for i, req := range [2]*core.ReportRequest{cs.Left, cs.Right} {
				if cat, q := rptTrim(rptPtr(req).CategoryLabel), emptyText(rptPtr(req).Quality); req != nil && cat != "" && (q == "pass" || q == "fail" || (req.Quality == nil && req.State == "failed")) {
					c := &es[i].Categories[scSlot(catIdx[i], &es[i].Categories, cat, shareCardCategory{ID: cat, Label: scCatLabel(loc, cat, cat)})]
					c.Total, c.Passed = c.Total+1, c.Passed+pick(q == "pass", int64(1), 0)
				}
			}
		}
	}
	scDisambiguate(es)
	return shareCardSpec{Kicker: l10n.T(loc, "share_card.kicker.compare"), Title: rptFmt("%s vs %s", es[0].Name, es[1].Name), Subtitle: l10n.T(loc, "share_card.subtitle.compare"), DateLabel: time.Now().Format("2006-01-02"), DefaultTemplate: shareTemplateQwenGrid, AllowedTemplates: scAllowedTemplates(es, false, false, false), Entries: es, SuggestedFilename: scFilename("inferyard-compare", es[0].Name+"-vs-"+es[1].Name)}
}
func buildSweepShareCard(loc string, rec core.SweepRecord) shareCardSpec {
	m, es := core.SweepDisplayMetric(rec), []shareCardEntry(nil)
	for _, it := range rec.Items {
		if it.Status == core.SweepItemDone && it.Metrics != nil {
			rawMdl := cmp.Or(rptTrim(it.Request.Model), rptTrim(rec.Base.Model))
			mdl, pSum, eng := scCleanLabel(rawMdl), rptTrim(sweepItemParamSummary(rec, it)), cmp.Or(rptTrim(it.Request.Engine), rptTrim(it.Family), rptTrim(rec.Family))
			es = append(es, scEntryFromCompare(pick(!rec.IsCombo() && pSum != "", pSum, mdl), scResolveBrandOrg(rawMdl), pick(rec.IsCombo() && pSum != "" && eng != "" && !strings.Contains(strings.ToLower(pSum), strings.ToLower(eng)), eng+" · "+pSum, pick(!rec.IsCombo() && pSum != "", mdl, cmp.Or(pSum, eng))), eng, "", m, *it.Metrics, sweepIsRecommendedItem(rec, it.Index)))
		}
	}
	scDisambiguate(es)
	slices.SortStableFunc(es, func(a, b shareCardEntry) int {
		return cmp.Or(pick(a.Hero != b.Hero, pick(a.Hero, -1, 1), 0), cmpDescFloatPtr(a.ScorePct, b.ScorePct), cmpDescFloatPtr(a.metricVal(m), b.metricVal(m)))
	})
	rptWhen(len(es) > 0, func() { es[0].Hero = true })
	allowed, title := scAllowedTemplates(es, true, true, false), pick(rec.IsCombo(), l10n.T(loc, "share_card.title.sweep_combo"), cmp.Or(scCleanLabel(rec.Base.Model), l10n.T(loc, "sweep.tab")))
	return shareCardSpec{Kicker: l10n.T(loc, "share_card.kicker.sweep"), Title: title, Subtitle: l10n.Tf(loc, "share_card.subtitle.sweep", "count", len(es)), BundleLabel: rptTrim(rec.Bundle), Hardware: strings.Join(sweepMachineHardwareParts(loc, rec.Hardware), " · "), DateLabel: scDate(false, rec.UpdatedAt, rec.CreatedAt), DefaultTemplate: allowed[0], AllowedTemplates: allowed, Entries: es, SuggestedFilename: scFilename("inferyard-best-config", title)}
}
func buildAgentBenchShareCard(loc string, task *agentTask, hw string) shareCardSpec {
	if task == nil {
		return shareCardSpec{}
	}
	ctx, mdl := int64(task.context), scCleanLabel(task.model)
	eng := core.FormatAgentBenchEngineDisplay(task.selectionEngine, task.engine)
	if task.result != nil && task.result.Engine != nil {
		eng = cmp.Or(eng, core.FormatAgentBenchEngineDisplay(task.result.Engine.Adapter, task.result.Engine.Release))
	}
	e := shareCardEntry{
		Name:        mdl,
		Subtitle:    joinNonEmptyParts(eng, agentDriverLabel(task.agentID), agentContextLabel(task.context)),
		BrandHint:   scResolveBrandOrg(task.model),
		Engine:      eng,
		Backend:     task.backend,
		ContextSize: &ctx,
		Hero:        true,
		SpeedMetric: "decode",
	}
	if res := task.result; res != nil {
		if m := res.Metrics; m != nil {
			e.PrefillTPS = scNum(m.ColdPrefillTPS, 1)
			e.DecodeTPS = scNum(m.DecodeTPSMedian, 1)
			e.LatencyP50Sec = scNum(m.ColdTTFTS, 1)
			e.WarmTTFTMS = scNum(m.WarmTTFTP50MS, 1)
			if m.CacheHitRate != nil {
				pct := *m.CacheHitRate * 100
				e.CacheHitPct = &pct
			}
			for _, pt := range m.DecodeCurve {
				e.DecodeCurve = rptPushIf(e.DecodeCurve, pt.DecodeTPSMedian != nil, shareCardCurvePoint{Label: strings.ToUpper(pt.Bucket), Decode: scNum(pt.DecodeTPSMedian, 1)})
			}
		}
		if res.Verification != nil && res.Verification.TotalCount > 0 {
			p, tot := int64(res.Verification.PassedCount), int64(res.Verification.TotalCount)
			e.Passed, e.Total = &p, &tot
		}
		if res.Resources != nil && res.Resources.PeakRSSBytes != nil && *res.Resources.PeakRSSBytes > 0 {
			gb := float64(*res.Resources.PeakRSSBytes) / (1 << 30)
			e.PeakMemGiB = &gb
		}
	}
	return shareCardSpec{
		Kicker:            l10n.T(loc, "common.agent_interaction"),
		Title:             mdl,
		Subtitle:          e.Subtitle,
		BundleLabel:       l10n.T(loc, "common.agent_interaction"),
		Hardware:          rptTrim(hw),
		DateLabel:         scDate(false, task.startedAt),
		DefaultTemplate:   shareTemplateSingle,
		AllowedTemplates:  []shareCardTemplate{shareTemplateSingle},
		IsAgentCard:       true,
		Entries:           []shareCardEntry{e},
		SuggestedFilename: scFilename("inferyard-agent", mdl),
	}
}
func shareCardRankMetrics(entries []shareCardEntry) []string {
	dec, out, sc := 0, 0, 0
	for _, e := range entries {
		dec, out, sc = dec+pick(e.DecodeTPS != nil, 1, 0), out+pick(e.OutputTPS != nil, 1, 0), sc+pick(e.ScorePct != nil, 1, 0)
	}
	return appendNonEmpty(nil, pick(out > dec && out >= 2, core.CompareSpeedOutput, pick(dec >= 2, core.CompareSpeedDecode, "")), pick(sc >= 2, "score", ""))
}
func shareCardParetoEntries(entries []shareCardEntry) ([]shareCardEntry, string) {
	ms := shareCardRankMetrics(entries)
	m := pick(len(ms) > 0 && ms[0] != "score", func() string { return ms[0] }, func() string { return "" })()
	return slices.DeleteFunc(slices.Clone(entries), func(e shareCardEntry) bool { return e.ScorePct == nil || e.metricVal(m) == nil || *e.metricVal(m) <= 0 }), m
}
func prepareShareCard(spec shareCardSpec, opts shareCardOptions, loc string) (shareCardSpec, string) {
	total, metric, sk := len(spec.Entries), "", l10n.T(loc, "share_card.kicker.single")
	rptWhen(opts.Template == shareTemplateSingle && spec.SelectedRun != nil, func() { spec.Kicker, spec.Entries = sk, []shareCardEntry{*spec.SelectedRun} })
	rptWhen(opts.Template == shareTemplatePareto, func() { spec.Entries, metric = shareCardParetoEntries(spec.Entries) })
	rptWhen(opts.Template == shareTemplateQwenGrid, func() { spec.Entries = spec.Entries[:min(4, total)] })
	if ms := shareCardRankMetrics(spec.Entries); opts.Template == shareTemplateLeaderboard && len(ms) > 0 {
		metric = pick(opts.RankByScore && len(ms) > 1, "score", ms[0])
		ranked := slices.DeleteFunc(slices.Clone(spec.Entries), func(e shareCardEntry) bool { return e.metricVal(metric) == nil })
		slices.SortStableFunc(ranked, func(a, b shareCardEntry) int { return cmpDescFloatPtr(a.metricVal(metric), b.metricVal(metric)) })
		spec.Entries, spec.Subtitle = ranked[:min(8, len(ranked))], l10n.Tf(loc, "share_card.subtitle.ranking", "metric", l10n.T(loc, shareCardMetricKey(metric)))
	}
	if spec.SelectedRun != nil && len(spec.Entries) > 0 {
		bnd, isP := spec.Entries[0].BundleLabel, opts.Template == shareTemplatePareto
		same := !slices.ContainsFunc(spec.Entries, func(e shareCardEntry) bool { return e.BundleLabel != bnd })
		spec.BundleLabel, spec.Entries = pick(same, bnd, spec.BundleLabel), pick(same, spec.Entries, slices.Clone(spec.Entries))
		for i := range pick(same, nil, spec.Entries) {
			b, dst := spec.Entries[i].BundleLabel, pick(isP, &spec.Entries[i].Name, &spec.Entries[i].Subtitle)
			*dst = pick(b == "", *dst, pick(isP, *dst+"\n"+b, b+"\n"+*dst))
		}
	}
	spec.Subtitle = pick(opts.Template != shareTemplateSingle && len(spec.Entries) > 0 && len(spec.Entries) < total, joinNonEmptyParts(spec.Subtitle, l10n.Tf(loc, "share_card.subtitle.showing", "shown", len(spec.Entries), "total", total)), spec.Subtitle)
	return spec, metric
}
func niceAxisScale(maxVal, minCeil float64) (float64, []float64) {
	if minCeil == 0 {
		return 100, []float64{100, 75, 50, 25}
	}
	target, cands := max(pick(maxVal > 0, maxVal, minCeil)*1.12, minCeil), [6]float64{1, 1.5, 2, 2.5, 5, 10}
	exp := math.Pow(10, math.Floor(math.Log10(target/3)))
	step := cands[max(0, slices.IndexFunc(cands[:], func(c float64) bool { return target/3/exp <= c || c == 10 }))] * exp
	step = pick(step >= 1, math.Ceil(step), step)
	steps := max(3, int(math.Ceil(target/step)))
	rptWhen(steps > 4, func() { step *= 2; steps = max(3, int(math.Ceil(target/step))) })
	ticks := make([]float64, steps)
	rptN(steps, func(i int) { ticks[i] = step * float64(steps-i) })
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
	var buf bytes.Buffer
	rptWhen(err == nil, func() { err = png.Encode(&buf, img) })
	return pick(err == nil, buf.Bytes(), nil), pick(err == nil, img, nil), err
}
func scFont(sz float32, w s.Weight, fg s.Color, tn bool) s.Attr {
	return pick(tn, s.Of(s.FontSize(sz), s.FontWeight(w), s.TextColor(fg), s.FontFeatures("tnum")), s.Of(s.FontSize(sz), s.FontWeight(w), s.TextColor(fg)))
}
func scRule(c s.Color) { ui.Box().Style(rptWFill, s.Height(1), s.Background(c)) }
func scTxt(t string, sz float32, w s.Weight, fg s.Color, tn bool, ex ...s.Attr) ui.Element {
	return ui.Text(t).Style(append([]s.Attr{scFont(sz, w, fg, tn)}, ex...)...)
}
func scLine(t string, sz float32, w s.Weight, fg s.Color, tn bool, ex ...s.Attr) ui.Element {
	return ui.Text(t).Style(append([]s.Attr{scFont(sz, w, fg, tn), rpt1L}, ex...)...)
}
func scOpt(t string, sz float32, w s.Weight, fg s.Color, tn bool, ex ...s.Attr) func() {
	return func() { rptWhen(t != "", func() { scTxt(t, sz, w, fg, tn, ex...).TruncateMiddle() }) }
}
func scLay(mk func(float32, func()) ui.Element, g float32, st s.Attr, f ...func()) func() {
	return func() { mk(g, rptDo(f...)).Style(st) }
}
func scBal(t string, sz float32, w s.Weight, fg s.Color, ml int, trunc bool) func() {
	st := rptPushIf([]s.Attr{scFont(sz, w, fg, false)}, ml > 0, s.MaxLines(ml))
	return func() { e := balancedText(t).Style(st...); rptWhen(trunc, func() { e.TruncateMiddle() }) }
}
func scBox(w, h, r float32, bg s.Color, ex ...s.Attr) ui.Element {
	return ui.Box().Style(append([]s.Attr{s.Width(w), s.Height(h), s.Radius(r), s.Background(bg), rptNS, rptCenter}, ex...)...)
}
func scColGrid(cols int, gap float32, n int, cell func(int), ex ...s.Attr) {
	st := append([]s.Attr{rptWFill, s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(gap)}, ex...)
	rptWhen(n > 0, func() { ui.Box().Style(st...).Children(func() { rptN(n, cell) }) })
}
func scMeasure(p *ui.Painter, t string, st s.Attr, mw float32) (float32, float32) {
	l := rptPtr(p.ShapeText(t, st, mw))
	return l.Width, l.Height
}
func scPaintText(p *ui.Painter, x, y, ax, ay float32, txt string, st s.Attr) {
	lw, lh := scMeasure(p, txt, st, 0)
	p.RichText(x-lw*ax, y-lh*ay, 0, ui.Span{Text: txt, Style: st})
}
func scHGrid(p *ui.Painter, x0, x1, y, lx float32, txt string, c s.Color, st s.Attr) {
	p.Line(x0, y, x1, y, 1, c)
	scPaintText(p, lx, y, 1, 0.5, txt, st)
}
func scDrawBrandIcon(p *ui.Painter, r ui.Rect, sz float32, hint string, mono s.Color) {
	if svg, m := resolveBrandModelIcon(hint); svg != nil {
		dst := scRect(r.X+(r.W-sz)/2, r.Y+(r.H-sz)/2, sz, sz)
		pick(m, func() { p.Icon(svg, dst, mono) }, func() { p.Image(svg, dst, ui.Contain) })()
		return
	}
	if bmp, ok := resolveBrandOrgAvatar(hint); ok {
		dst := scRect(r.X+(r.W-sz)/2, r.Y+(r.H-sz)/2, sz, sz)
		p.Clip(dst, max(float32(3), sz*0.22), func() { p.Image(bmp, dst, ui.Cover) })
		return
	}
	if label := orgMonogram(hint); label != "" {
		scPaintText(p, r.X+r.W/2, r.Y+r.H/2, 0.5, 0.5, label, scFont(max(float32(8), float32(math.Round(float64(sz*0.56)))), 700, mono, false))
	}
}
func (pal shareCardPalette) brandBox(sz, rad, iSz float32, hint string) {
	scBox(sz, sz, rad, pal.soft).Draw(func(p *ui.Painter, r ui.Rect) { scDrawBrandIcon(p, r, iSz, hint, pal.ink) })
}
func (pal shareCardPalette) barBox(h float32, cfg scVBarChart) {
	ui.Box().Style(rptWFill, s.Height(h)).Draw(func(p *ui.Painter, r ui.Rect) { pal.paintBars(p, r, cfg) })
}
func (pal shareCardPalette) catHeader(loc, note string, gap float32, tn bool) {
	hRow(gap, rptDo(func() { scTxt(l10n.T(loc, "share_card.section.categories"), 16, 700, pal.ink, false) }, scOpt(note, 12, 400, pal.muted, tn, rpt1L))).Style(s.Justify(s.SpaceBetween))
}
func (pal shareCardPalette) paintBars(p *ui.Painter, r ui.Rect, c scVBarChart) {
	n, g, hasX := len(c.ptrs), design.TokensOf().Space.Rel, len(c.xLabels) > 0
	if n == 0 || c.maxVal <= 0 || r.W <= 36 || r.H <= 40 {
		return
	}
	barGap, colRad, px, pw, bh, baseY := pick(c.compact, g.Tight, g.Group), pick(hasX, float32(6), pick(c.compact, float32(3), float32(5))), r.X, r.W, r.H-28, r.Y+r.H-g.Atomic
	if c.showAxis {
		axW, mxA, tkSt, gp, bp, f := pick(hasX, float32(32), float32(24)), pick(hasX, float32(60), float32(56)), scFont(11, 500, pal.faint, true), pick(hasX, float32(8), g.Tight), pick(hasX, float32(28), g.Atomic), formatAxisTick
		tw := func(v float64) float32 { return rptPtr(p.ShapeText(f(v), tkSt, 0)).Width }
		rptEach(c.ticks, func(_ int, v float64) { axW = min(mxA, max(axW, tw(v))) })
		px, pw, bh, baseY = r.X+axW+gp, r.W-axW-gp, r.H-pick(hasX, float32(28), float32(24))-bp, r.Y+r.H-bp
		if pw <= 36 || bh <= 36 {
			return
		}
		tx, mv := r.X+axW, c.maxVal
		rptEach(c.ticks, func(_ int, v float64) { scHGrid(p, px, px+pw, baseY-scF(v/mv)*bh, tx, f(v), pal.grid, tkSt) })
		rptWhen(hasX, func() { p.Line(px, baseY, px+pw, baseY, 1, pal.rule) })
	}
	sw := pw / float32(n)
	barW := pick(hasX, pick(!c.checkCrowd, min(float32(72), max(float32(12), sw-8)), min(min(float32(76), max(pick(n <= 12 && sw > 18, float32(12), float32(6)), sw*pick(n <= 12 && sw > 18, float32(0.58), float32(0.68)))), max(float32(4), sw-2))), min(pick(c.compact, float32(42), float32(78)), (pw-barGap*float32(n-1))/float32(n)))
	startX, maxValW, slotW := pick(hasX, px, px+max(float32(0), (pw-(barW*float32(n)+barGap*float32(max(0, n-1))))/2)), pick(hasX, max(float32(14), sw-2), max(float32(16), barW+barGap-4)), pick(hasX, sw, barW+barGap)
	step, lastR, dashSt, bk := pick(hasX && n > 12 && slotW > 0, min(n, max(1, int(math.Ceil(float64(pick(c.portrait, float32(36), float32(44)))/float64(slotW))))), 1), px-100, scFont(pick(c.checkCrowd, float32(12), float32(11.5)), 500, pal.faint, false), s.Hex("#18181b")
	for i, vp := range c.ptrs {
		bx := pick(hasX, px+(float32(i)+0.5)*slotW-barW/2, startX+float32(i)*slotW)
		if i < len(c.xLabels) && (step == 1 || i%step == 0 || (i == n-1 && (n-1)%step >= max(1, step/2))) {
			fit, lw := fitCanvasMiddleLine(p, ui.Span{Text: c.xLabels[i], Style: scFont(pick(c.portrait, float32(10.5), float32(12)), 600, pal.muted, hasDigit(c.xLabels[i]))}, max(16, slotW*float32(step)-4))
			p.RichText(scClamp(bx+barW/2-lw/2, px, px+pw-lw), baseY+8, 0, fit)
		}
		if vp == nil {
			rptWhen(!c.checkCrowd || step == 1 || i%step == 0, func() { scPaintText(p, bx+barW/2, baseY-4, 0.5, 1, "—", dashSt) })
			continue
		}
		val, isHero := *vp, i < len(c.entries) && c.entries[i].Hero
		sz, wt, fg := pick(c.checkCrowd, pick(c.portrait, float32(11.5), float32(13)), pick(c.compact, float32(12), float32(13))), s.Weight(pick(c.checkCrowd, 750, pick(isHero, 700, 600))), pick(c.checkCrowd || isHero, pal.ink, pal.muted)
		txt, st := c.fmtFn(i, val), scFont(sz, wt, fg, true)
		vw, vh := scMeasure(p, txt, st, 0)
		meas := func() { vw, vh = scMeasure(p, txt, st, 0) }
		rptWhen(vw*0.85 > maxValW && math.Abs(val) >= 1000, func() { txt = design.CompactNumber(val); meas() })
		rptWhen(vw > maxValW, func() { st = scFont(max(sz*0.85, sz*(maxValW/vw)), wt, fg, true); meas() })
		vx, topY := scClamp(bx+barW/2-vw/2, px, px+pw-vw), baseY
		rptWhen(val <= 0 && !(hasX && c.showAxis), func() { p.Line(bx, baseY, bx+barW, baseY, 2, pal.rule) })
		if val > 0 {
			hPx, col := max(float32(1), float32(math.Round(float64(scF(val/c.maxVal))*float64(bh)))), pick(len(c.entries) > 0 && i < len(pal.bars), pal.bars[min(i, len(pal.bars)-1)], pal.accent)
			topY = baseY - hPx
			rad, lr := max(float32(0), min(colRad, barW/2, hPx)), scRect(bx+(barW-20)/2, topY+4, 20, 20)
			p.FillPath((&ui.Path{}).MoveTo(bx, baseY).LineTo(bx, topY+rad).QuadTo(bx, topY, bx+rad, topY).LineTo(bx+barW-rad, topY).QuadTo(bx+barW, topY, bx+barW, topY+rad).LineTo(bx+barW, baseY).Close(), col)
			rptWhen(!hasX && !c.compact && i < len(c.entries) && c.entries[i].BrandHint != "" && barW >= 24 && hPx >= 28, func() { p.Fill(lr, pal.logoBg, 5); scDrawBrandIcon(p, lr, 14, c.entries[i].BrandHint, bk) })
		}
		rptWhen(!c.checkCrowd || vx >= lastR+4, func() { p.RichText(vx, topY-vh-4, 0, ui.Span{Text: txt, Style: st}); lastR = vx + vw })
	}
}
func renderShareCardView(spec shareCardSpec, opts shareCardOptions, onM func(float32)) {
	norm, dark := core.NormalizeAccent(opts.Accent), pick(core.NormalizeTheme(opts.ThemeMode) == core.ThemeLight, false, pick(core.NormalizeTheme(opts.ThemeMode) == core.ThemeDark, true, opts.StudioDark))
	ensureGeistFont()
	th, p := design.BasePalette(dark), design.PaletteForAccent(norm, dark)
	th.Dark, th.Radius, th.Spacing, th.Font, th.FontSize = dark, 8, 4, geistFontFamily, 13
	design.ApplyPalette(th, p)
	bg, hero := pick(dark, p.Background, p.Surface), pick(dark && norm != core.AccentMono, p.Chart[0], p.Accent)
	bars := pick(norm == core.AccentMono, [4]s.Color{hero, hero.Mix(bg, .25), hero.Mix(bg, .46), hero.Mix(bg, .66)}, [4]s.Color{hero, hero.Mix(bg, pick[float32](dark, .24, .34)), hero.Mix(bg, pick[float32](dark, .46, .61)), p.Muted.Mix(bg, .12)})
	pal, portrait, loc := shareCardPalette{bg, p.Text, p.Muted, p.Tertiary.Mix(p.Muted, .45), p.Border, p.BorderSubtle, p.Sunken, s.Hex("#f8fafc"), hero, bars}, opts.Ratio == shareRatioPortrait, cmp.Or(opts.Locale, l10n.CurrentLocale())
	spec, metric := prepareShareCard(spec, opts, loc)
	ui.Themed(th).Style(rptWFill, s.Background(pal.bg), pick(onM == nil, s.Height(s.Fill), s.Of())).Children(func() {
		sp := design.TokensOf().Space
		g, sc, in := sp.Rel, sp.Scale, sp.Inset
		padH, hdrSt, showB := pick(portrait, in.Page, sc.S9), s.Of(rptWFill, pick(portrait, s.Gap(g.Tight), s.Of(s.Align(s.End), s.Justify(s.SpaceBetween), s.Gap(g.Section)))), opts.Template == shareTemplateSingle && len(spec.Entries) > 0
		titleTxt, subTxt := pick(showB, func() string { return spec.Entries[0].Name }, func() string { return spec.Title })(), pick(showB, func() string { return cmp.Or(spec.Entries[0].Subtitle, spec.Subtitle) }, func() string { return spec.Subtitle })()
		tplFns := [4]func(){func() { renderShareCardQwenGrid(pal, spec, loc, portrait) }, func() { drawParetoScatterChart(pal, spec.Entries, loc, metric, portrait) }, func() { renderShareCardSingle(pal, spec, loc, portrait) }, func() { renderShareCardLeaderboard(pal, spec, metric, portrait) }}
		hdrBody := rptDo(scLay(hCenter, g.Group, s.Of(rptM0, pick(!portrait, rptG1, s.Of())), rptFn(showB && spec.Entries[0].BrandHint != "", func() { pal.brandBox(44, 11, 26, spec.Entries[0].BrandHint) }), scLay(vStack, g.Atomic, rptM0, scBal(titleTxt, pick(portrait, float32(22), float32(26)), 750, pal.ink, 2, true), scOpt(subTxt, 13, 400, pal.muted, true, rpt1L))), scOpt(shareCardHardwareText(spec, opts), pick(portrait, float32(12), float32(12.5)), 500, pal.muted, true, s.MaxWidth(pick(portrait, float32(9999), float32(360))), rptM0, rpt1L))
		foot := scLay(vStack, g.Group, s.Of(), func() { scRule(pal.rule) }, scLay(fillRow, g.Group, s.Justify(s.SpaceBetween), scLay(hCenter, g.Tight, s.Of(rptM0, s.Shrink(1)), func() { scBox(18, 18, 5, pal.ink).Children(func() { scLine("IY", 9, 800, pal.bg, false) }) }, scOpt(joinNonEmptyParts(l10n.T(loc, "share_card.footer.brand"), spec.BundleLabel), 12.5, 600, pal.muted, false, rptM0, s.Shrink(1), rpt1L)), scOpt(spec.DateLabel, 12.5, 400, pal.faint, true, rptM0, s.Shrink(1), rpt1L)))
		ui.Column().Lang(loc).Style(rptWFill, s.Background(pal.bg), s.TextColor(pal.ink), s.Padding(pick(portrait, sc.S7, sc.S8), padH, pick(portrait, in.Page, sc.S7), padH), s.Gap(g.Chapter), pick(portrait, s.Of(s.MinHeight(636), s.Justify(s.SpaceBetween)), s.Of())).Draw(func(_ *ui.Painter, r ui.Rect) { rptWhen(onM != nil && r.H > 0, func() { onM(r.Y + r.H) }) }).Children(rptDo(func() { pick(portrait, ui.Column, ui.Row)().Style(hdrSt).Children(hdrBody) }, rptFn(len(spec.Entries) > 0, tplFns[pick(int(opts.Template) < 4, int(opts.Template), 0)]), foot))
	})
}
func renderShareCardQwenGrid(pal shareCardPalette, spec shareCardSpec, loc string, portrait bool) {
	g, s5, entries, f1 := design.TokensOf().Space.Rel, design.TokensOf().Space.Scale.S5, spec.Entries, func(_ int, v float64) string { return rptFmt("%.1f", v) }
	pal.bars[1] = pick(len(entries) == 2, pal.bars[3], pal.bars[1])
	legend := func() {
		scColGrid(min(len(entries), pick(portrait, 2, 4)), g.Section, len(entries), func(i int) {
			e := entries[i]
			hRow(g.Tight, rptDo(func() { scBox(18, 9, 3, pal.bars[i], s.Margin(g.Atomic, 0, 0, 0)) }, scLay(vStack, g.Atomic, rptM0, scBal(e.Name, 13.5, s.Weight(pick(e.Hero, 700, 600)), pal.ink, 3, true), scOpt(e.Subtitle, 11.5, 400, pal.muted, false, s.MaxLines(2))))).Style(rptM0)
		})
	}
	rptWhen(portrait, legend)
	catIdx, cats, ceils, metrics := map[string]int{}, []scVBarChart(nil), [5]float64{0, 10, 10, 8, 1}, []scVBarChart(nil)
	for i, e := range entries {
		for _, c := range e.Categories {
			if c.Total > 0 {
				k, v := scSlot(catIdx, &cats, c.ID, scVBarChart{title: c.Label, total: float64(c.Total), ptrs: make([]*float64, len(entries)), maxVal: 1, entries: entries, compact: true}), float64(c.Passed)/float64(c.Total)
				cats[k].ptrs[i], cats[k].total = &v, pick(cats[k].total == float64(c.Total), cats[k].total, -1)
			}
		}
	}
	for idx, md := range [5][3]string{{"score", "common.metric.score", "share_card.unit.score_pct"}, {"decode", "common.metric.decode_speed", "share_card.unit.tps_higher"}, {"output", "common.metric.output_throughput", "share_card.unit.tps_higher"}, {"mem", "common.metric.process_memory", "share_card.unit.gib_lower"}, {"lat", "common.metric.median_latency", "share_card.unit.sec_lower"}} {
		ptrs, maxV, has := make([]*float64, len(entries)), 0.0, false
		for i, e := range entries {
			v := e.metricVal(md[0])
			ptrs[i], maxV, has = v, pick(v != nil, max(maxV, rptPtr(v)), maxV), has || v != nil
		}
		if has && !(idx == 4 && len(metrics) >= 4 && len(cats) > 0) {
			fMax, ticks := niceAxisScale(maxV, ceils[idx])
			metrics = append(metrics, scVBarChart{title: l10n.T(loc, md[1]), sub: l10n.T(loc, md[2]), ptrs: ptrs, maxVal: fMax, ticks: ticks, fmtFn: f1, entries: entries, showAxis: true})
		}
	}
	scColGrid(pick(portrait, min(2, len(metrics)), len(metrics)), g.Chapter, len(metrics), func(i int) {
		m := metrics[i]
		scLay(vStack, g.Atomic, rptM0, scOpt(m.title, 15, 700, pal.ink, false, rpt1L), scOpt(m.sub, 12, 400, pal.muted, false, rpt1L), func() { pal.barBox(168, m) })()
	})
	if len(cats) > 0 {
		commonMax := cats[0].total > 0 && !slices.ContainsFunc(cats[1:], func(p scVBarChart) bool { return p.total != cats[0].total })
		maxNote := pick(commonMax, l10n.Tf(loc, "share_card.section.categories_max", "max", int64(cats[0].total)), "")
		vStack(g.Section, func() {
			scRule(pal.rule)
			pal.catHeader(loc, maxNote, 0, false)
			scColGrid(min(len(cats), pick(portrait, 3, 6)), s5, len(cats), func(i int) {
				pn, tot := cats[i], cats[i].total
				pn.fmtFn = pick(tot < 0, func(_ int, v float64) string { return rptFmt("%.1f", v*100) }, func(_ int, v float64) string { return rptFmt("%.0f", math.Round(v*tot)) })
				lbl := scLay(hCenter, g.Atomic, s.Of(rptWFill, s.Justify(s.Center)), scOpt(pn.title, 12, 600, pal.ink, false, rptM0, rpt1L), scOpt(pick(commonMax, "", pick(tot < 0, "%", rptFmt("/ %.0f", tot))), 11.5, 400, pal.muted, false, rpt1L, rptNS))
				vStack(g.Atomic, rptDo(func() { pal.barBox(116, pn) }, lbl)).Style(rptM0)
			})
		})
	}
	rptWhen(!portrait, legend)
}
func renderShareCardSingle(pal shareCardPalette, spec shareCardSpec, loc string, portrait bool) {
	t, e, tl, tlf := design.TokensOf(), spec.Entries[0], func(k string) string { return l10n.T(loc, k) }, func(k string, kv ...any) string { return l10n.Tf(loc, k, kv...) }
	g, in, useOut, hasCnt := t.Space.Rel, t.Space.Inset, (e.SpeedMetric == "output" && e.OutputTPS != nil) || e.DecodeTPS == nil, e.Passed != nil && rptPtr(e.Total) > 0
	kpis := pick(spec.IsAgentCard, [][4]string{
		{tl("agent_bench.kpi.cold_prefill"), scFmtPtr(e.PrefillTPS, "%.1f", "—"), "tok/s", pick(e.LatencyP50Sec != nil, tlf("agent_bench.kpi.cold_ttft_sub", "seconds", scFmtPtr(e.LatencyP50Sec, "%.1f", "")), "")},
		{tl("agent_bench.kpi.warm_feel"), scFmtPtr(e.WarmTTFTMS, "%.0f", "—"), "ms", pick(e.CacheHitPct != nil, tlf("agent_bench.kpi.warm_cache_sub", "pct", scFmtPtr(e.CacheHitPct, "%.1f", "")), "")},
		{tl("agent_bench.kpi.long_decode"), scFmtPtr(e.DecodeTPS, "%.1f", "—"), "tok/s", scCtxLabel(e.ContextSize)},
		{tl("agent_bench.kpi.task_tools"), pick(hasCnt, rptFmt("%d / %d", rptPtr(e.Passed), rptPtr(e.Total)), "—"), "", scFmtPtr(e.PeakMemGiB, "%.1f GiB", "")},
	}, [][4]string{{tl("common.metric.score"), pick(e.ScorePct == nil && hasCnt, rptFmt("%d/%d", rptPtr(e.Passed), rptPtr(e.Total)), scFmtPtr(e.ScorePct, "%.1f", "—")), pick(e.ScorePct != nil, "%", ""), pick(e.ScorePct != nil && hasCnt, tlf("share_card.kpi.passed_of", "passed", rptPtr(e.Passed), "total", rptPtr(e.Total)), "")}, {tl(pick(!useOut, "common.metric.decode_speed", "common.metric.output_throughput")), scFmtPtr(pick(useOut, e.OutputTPS, e.DecodeTPS), "%.1f", "—"), "tok/s", pick(!useOut && e.OutputTPS != nil, tlf("share_card.kpi.output_sub", "value", scFmtPtr(e.OutputTPS, "%.1f", "")), "")}, {tl("common.metric.process_memory"), scFmtPtr(e.PeakMemGiB, "%.2f", "—"), "GiB", pick(e.MinAvailGiB != nil, tlf("share_card.kpi.min_avail_sub", "value", scFmtPtr(e.MinAvailGiB, "%.1f", "")), "")}, {tl("common.metric.median_latency"), scFmtPtr(e.LatencyP50Sec, "%.2f", "—"), "s", cmp.Or(scFmtPtr(e.LatencyP95Sec, "P95 %.2f s", ""), pick(e.CompletionNum != nil && e.CompletionDen != nil, tlf("share_card.kpi.completed_sub", "done", rptPtr(e.CompletionNum), "total", rptPtr(e.CompletionDen)), ""))}})
	valSz, kCols := pick(portrait, pick(len(kpis) == 3, float32(23), float32(27)), float32(34)), pick(portrait && len(kpis) == 4, 2, len(kpis))
	kpiCell := func(i int) {
		k, col, u := kpis[i], pick(kpis[i][1] == "—", pal.faint, pick(i == 0, pal.accent, pal.ink)), pick(kpis[i][1] != "—", kpis[i][2], "")
		scLay(vStack, g.Atomic, rptM0, func() { scLine(k[0], 13, 500, pal.muted, false) }, scLay(hCenter, g.Atomic, s.Align(s.End), func() { scLine(k[1], valSz, 800, col, true) }, scOpt(u, 13, 600, pal.muted, false, rpt1L, s.Padding(0, 0, in.ControlY, 0), rptNS)), scOpt(k[3], 12, 400, pal.muted, true, rpt1L))()
	}
	vStack(0, rptDo(func() { scRule(pal.rule) }, func() { scColGrid(kCols, g.Section, len(kpis), kpiCell, s.Padding(in.Surface, 0)) }, func() { scRule(pal.rule) }))
	if spec.IsAgentCard && len(e.DecodeCurve) > 0 {
		maxV, ptrs, xLbl := 0.0, make([]*float64, len(e.DecodeCurve)), make([]string, len(e.DecodeCurve))
		for i, pt := range e.DecodeCurve {
			xLbl[i], ptrs[i], maxV = pt.Label, pt.Decode, pick(pt.Decode != nil, max(maxV, rptPtr(pt.Decode)), maxV)
		}
		ceil, ticks := niceAxisScale(maxV, 10)
		cfg := scVBarChart{ptrs: ptrs, maxVal: ceil, ticks: append(ticks, 0), fmtFn: func(_ int, v float64) string { return rptFmt("%.1f", v) }, xLabels: xLbl, showAxis: true, checkCrowd: true, portrait: portrait}
		vStack(g.Tight, rptDo(scBal(tlf("share_card.section.decode_curve", "metric", tl("common.metric.decode_speed")), 14, 700, pal.ink, 0, false), func() { pal.barBox(pick(portrait, float32(232), float32(274)), cfg) }))
	} else if len(e.Categories) > 0 {
		cats, total := e.Categories, e.Categories[0].Total
		mixed := slices.ContainsFunc(cats, func(c shareCardCategory) bool { return c.Total != total })
		scale, note := pick(mixed, 100.0, float64(total)), pick(mixed, tl("share_card.unit.score_pct"), tlf("share_card.section.categories_max", "max", total))
		ticks, rowH := []float64{scale, scale * .75, scale * .5, scale * .25, 0}, pick(slices.ContainsFunc(cats, func(c shareCardCategory) bool { return c.Passed > 0 }), pick(portrait, float32(174), float32(236)), float32(64))
		vStack(g.Section, func() {
			pal.catHeader(loc, note, g.Group, true)
			for rc := range slices.Chunk(cats, min(len(cats), pick(portrait, 3, 6))) {
				ptrs, xLbl := make([]*float64, len(rc)), make([]string, len(rc))
				for i, cat := range rc {
					v := pick(mixed, float64(cat.Passed)*100/float64(max(1, cat.Total)), float64(cat.Passed))
					ptrs[i], xLbl[i] = pick(cat.Total > 0, &v, nil), cat.Label
				}
				pal.barBox(rowH, scVBarChart{ptrs: ptrs, maxVal: scale, ticks: ticks, xLabels: xLbl, showAxis: rowH > 80, portrait: portrait, fmtFn: func(i int, _ float64) string { return rptFmt("%d / %d", rc[i].Passed, rc[i].Total) }})
			}
		})
	}
}
func renderLeaderboardRowIdentity(pal shareCardPalette, r shareCardLeaderboardRow) {
	g, e := design.TokensOf().Space.Rel, r.entry
	hCenter(g.Group, rptDo(func() { pal.brandBox(36, 8, 22, e.BrandHint) }, scLay(vStack, g.Atomic, rptM0, scBal(e.Name, 15, s.Weight(pick(r.isLead, 750, 650)), pal.ink, 2, true), scOpt(e.Subtitle, 12, 400, pal.muted, true, s.MaxLines(2))))).Style(rptM0)
}
func renderShareCardLeaderboard(pal shareCardPalette, spec shareCardSpec, metric string, portrait bool) {
	c, g, useSp, maxV := ui.Current(), design.TokensOf().Space.Rel, metric != "" && metric != "score", 0.0
	rows, mainS, subS, maxMW, maxSW := make([]shareCardLeaderboardRow, len(spec.Entries)), make([]string, len(spec.Entries)), make([]string, 0, len(spec.Entries)), float32(0), float32(0)
	unitPad := pick(useSp, c.ShapeText("tok/s", scFont(11.5, 550, pal.muted, false), 0).Width+4, float32(0))
	for i, e := range spec.Entries {
		v := e.metricVal(metric)
		val, mTxt, uTxt := pick(v != nil, float32(max(0, rptPtr(v))), 0), pick(v == nil, "—", pick(useSp, rptFmt("%.1f", rptPtr(v)), rptFmt("%.1f%%", rptPtr(v)))), pick(v != nil && useSp, "tok/s", "")
		maxV = pick(v != nil, max(maxV, rptPtr(v)), maxV)
		sTxt := joinNonEmptyParts(pick(!useSp, "", pick(e.Passed != nil && rptPtr(e.Total) > 0, rptFmt("%d/%d", rptPtr(e.Passed), rptPtr(e.Total)), scFmtPtr(e.ScorePct, "%.1f%%", ""))), scFmtPtr(e.PeakMemGiB, "%.1f GiB", ""))
		rows[i], mainS[i] = shareCardLeaderboardRow{e, val, i == 0, pick(i == 0, pal.accent, pal.muted.Mix(pal.bg, .22)), mTxt, uTxt, sTxt}, mTxt
		maxMW, maxSW, subS = max(maxMW, c.ShapeText(mTxt, scFont(16, 750, pal.ink, true), 0).Width+pick(uTxt != "", unitPad, 0)), max(maxSW, c.ShapeText(sTxt, scFont(11, 400, pal.muted, true), 0).Width), appendNonEmpty(subS, sTxt)
	}
	scaleV, numW := float32(pick(!useSp, 100.0, pick(maxV <= 0, 1.0, maxV))), scClamp(max(maxMW, maxSW)+6, 132, 216)
	mainSz, subSz := fitMetricScale(mainS, 16, 750, max(60, numW-unitPad)), fitMetricScale(subS, 11, 400, numW)
	for _, row := range rows {
		idFn, fg, barSt := func() { renderLeaderboardRowIdentity(pal, row) }, pick(row.isLead, pal.accent, pal.ink), pick(portrait, s.Of(rptWFill), s.Of(rptG1, rptM0))
		drawB := func(p *ui.Painter, rect ui.Rect) {
			if row.ratio > 0 && rect.W > 0 {
				rect.W *= min(float32(1), row.ratio/scaleV)
				p.Fill(rect, row.color, min(5, rect.W/2))
			}
		}
		bar := func() { ui.Box().Style(s.Height(20), s.Radius(5), s.Background(pal.soft), barSt).Draw(drawB) }
		num := scLay(vStack, g.Atomic, s.Of(s.Align(s.End), rptNS, pick(portrait, s.Width(s.Auto), s.Width(numW))), scLay(hCenter, g.Atomic, s.Align(s.End), func() { scLine(row.mainText, mainSz, 750, fg, true) }, scOpt(row.unitText, 11.5, 550, pal.muted, false, rpt1L, rptNS)), scOpt(row.subText, subSz, 400, pal.muted, true, rpt1L))
		pick(portrait, scLay(vStack, g.Tight, s.Of(), scLay(hRow, g.Group, s.Justify(s.SpaceBetween), rptWrap(idFn, rptG1, rptM0), num), bar), scLay(hRow, g.Section, s.Of(), rptWrap(idFn, s.Width(296), rptNS, rptM0), bar, num))()
	}
}
func drawParetoScatterChart(pal shareCardPalette, entries []shareCardEntry, loc, metric string, portrait bool) {
	rptWhen(len(entries) >= 2, func() {
		ui.Box().Style(rptWFill, s.Height(pick(portrait, float32(380), float32(430)))).Draw(func(p *ui.Painter, r ui.Rect) {
			px, py, pw, ph := r.X+52, r.Y+32, r.W-84, r.H-80
			if pw <= 80 || ph <= 80 {
				return
			}
			pts, minS, maxS, maxSp := make([]scPt, len(entries)), math.MaxFloat64, -math.MaxFloat64, 0.0
			for i, e := range entries {
				sp, sc := *e.metricVal(metric), *e.ScorePct
				pts[i], minS, maxS, maxSp = scPt{e: e, sp: sp, sc: sc}, min(minS, sc), max(maxS, sc), max(maxSp, sp)
			}
			yMax, xMax := min(100.0, math.Ceil((maxS+3)/2)*2), func() float64 { x, _ := niceAxisScale(maxSp, 10); return x }()
			yMin := max(0.0, min(math.Floor((minS-3)/2)*2, yMax-10))
			sx, sy := func(v float64) float32 { return px + scF(v/xMax)*pw }, func(v float64) float32 { return py + scF((yMax-v)/(yMax-yMin))*ph }
			tkSt, cpSt, placed, fr := scFont(11, 500, pal.faint, true), scFont(11.5, 600, pal.muted, false), []ui.Rect(nil), []scPt(nil)
			for i := range 6 {
				v, xv := yMin+(yMax-yMin)*float64(i)/5, xMax*float64(i)/5
				scHGrid(p, px, px+pw, sy(v), px-8, rptFmt("%.0f%%", v), pal.grid, tkSt)
				p.StrokePath((&ui.Path{}).MoveTo(sx(xv), py).LineTo(sx(xv), py+ph).Dash(0, 3, 4), 1, pal.grid)
				scPaintText(p, sx(xv), py+ph+8, 0.5, 0, formatAxisTick(xv), tkSt)
			}
			scPaintText(p, px+4, r.Y+4, 0, 0, l10n.T(loc, "share_card.axis.score"), cpSt)
			scPaintText(p, px+pw/2, r.Y+r.H-16, 0.5, 0, l10n.Tf(loc, "share_card.axis.speed", "metric", l10n.T(loc, shareCardMetricKey(metric))), cpSt)
			ov := func(c ui.Rect) (a float32) {
				for _, o := range placed {
					a += max(0, min(c.X+c.W, o.X+o.W)-max(c.X, o.X)) * max(0, min(c.Y+c.H, o.Y+o.H)-max(c.Y, o.Y))
				}
				return a
			}
			for i := range pts {
				q := &pts[i]
				q.pr = !slices.ContainsFunc(pts, func(o scPt) bool { return o.sp >= q.sp && o.sc >= q.sc && (o.sp > q.sp || o.sc > q.sc) })
				q.rd, q.x, q.y = pick(q.e.Hero, float32(17), pick(q.pr, float32(15.5), float32(14))), sx(q.sp), sy(q.sc)
				placed, fr = append(placed, scPad4(scRect(q.x-q.rd, q.y-q.rd, q.rd*2, q.rd*2))), rptPushIf(fr, q.pr, *q)
			}
			slices.SortFunc(fr, func(a, b scPt) int { return cmp.Compare(a.sp, b.sp) })
			if len(fr) >= 2 {
				lp, mA, mB, tSt, tTxt := (&ui.Path{}).MoveTo(fr[0].x, fr[0].y), fr[len(fr)/2-1], fr[len(fr)/2], scFont(11, 700, pal.accent, false), l10n.T(loc, "share_card.frontier")
				rptEach(fr[1:], func(_ int, q scPt) { lp = lp.LineTo(q.x, q.y) })
				p.StrokePath(lp.Dash(0, 6, 5), 2, pal.accent.Alpha(0.85))
				tw, th := scMeasure(p, tTxt, tSt, 0)
				bx, by, dys := scClamp((mA.x+mB.x)/2-tw/2, px+4, px+pw-tw-4), max(py+4, min(mA.y, mB.y)-24), [5]float32{0, -16, 16, -32, 32}
				at := func(d float32) ui.Rect { return scRect(bx, scClamp(by+d, py+4, py+ph-th-4), tw, th) }
				tr := at(dys[max(0, slices.IndexFunc(dys[:], func(d float32) bool { return ov(scPad4(at(d))) == 0 }))])
				placed = append(placed, scPad4(tr))
				p.RichText(tr.X, tr.Y, 0, ui.Span{Text: tTxt, Style: tSt})
			}
			for _, q := range pts {
				circ := scRect(q.x-q.rd, q.y-q.rd, q.rd*2, q.rd*2)
				p.Fill(circ, pal.logoBg, q.rd)
				p.Border(circ, pick(q.e.Hero || q.pr, pal.accent, pal.faint), pick(q.e.Hero, float32(2.5), pick(q.pr, float32(1.8), float32(1.3))), q.rd)
				scDrawBrandIcon(p, circ, q.rd*1.1, q.e.BrandHint, s.Hex("#18181b"))
			}
			maxW, dirs := scClamp(pw*0.46, 120, 180), [8][2]float32{{1, 0}, {-1, 0}, {0, -1}, {0, 1}, {1, -1}, {-1, -1}, {1, 1}, {-1, 1}}
			for _, q := range pts {
				lR, sub := pick(q.e.Hero, float32(18), float32(15)), rptFmt("%.1f%% · %.1f\u00a0tok/s%s", q.sc, q.sp, scFmtPtr(q.e.PeakMemGiB, " · %.1f\u00a0GiB", ""))
				nSt, sSt := scFont(11.5, s.Weight(pick(q.e.Hero, 750, pick(q.pr, 700, 550))), pick(q.e.Hero || q.pr, pal.ink, pal.muted), false), scFont(10, 500, pal.faint, true)
				nl, sl := rptPtr(p.ShapeText(q.e.Name, nSt, maxW)), rptPtr(p.ShapeText(sub, sSt, maxW))
				lw, lh := max(nl.Width, sl.Width), nl.Height+sl.Height+4
				ch, best := scRect(scClamp(q.x+lR+8, px+4, r.X+r.W-lw-4), scClamp(q.y-lh/2, py, py+ph-lh), lw, lh), float32(math.MaxFloat32)
				for k := 0; k < 24 && best > 0; k++ {
					g, d := lR+8+float32(k/8)*16, dirs[k%8]
					c := scRect(q.x+pick(d[0] > 0, g, pick(d[0] < 0, -g-lw, -lw/2)), q.y+pick(d[1] > 0, g, pick(d[1] < 0, -g-lh, -lh/2)), lw, lh)
					a := ov(scPad4(c))
					rptWhen(c.X >= px+4 && c.X+lw <= r.X+r.W-4 && c.Y >= py && c.Y+lh <= py+ph && a < best, func() { ch, best = c, a })
				}
				bg := scPad4(ch)
				nx, ny := scClamp(q.x, bg.X, bg.X+bg.W), scClamp(q.y, bg.Y, bg.Y+bg.H)
				d := float32(math.Hypot(float64(nx-q.x), float64(ny-q.y)))
				rptWhen(d > lR+12, func() { p.Line(q.x+(nx-q.x)/d*(lR+4), q.y+(ny-q.y)/d*(lR+4), nx, ny, 1, pal.faint.Alpha(0.65)) })
				placed = append(placed, bg)
				p.Fill(bg, pal.bg.Alpha(0.86), 4)
				p.RichText(ch.X, ch.Y, maxW, ui.Span{Text: q.e.Name, Style: nSt})
				p.RichText(ch.X, ch.Y+nl.Height+4, maxW, ui.Span{Text: sub, Style: sSt})
			}
		})
	})
}
func (st *shareCardDialogState) canExport() bool {
	return st != nil && st.open && !st.rendering && !st.exporting && len(st.pngBytes) > 0
}
func (vs *viewState) shareCardHardwareForNode(nodeID string) string {
	raw, id := vs.device.Snapshot, rptTrim(nodeID)
	rptWhen(id != "" && id != core.LocalNodeID, func() { n, _ := vs.findNode(id); raw = n.DeviceSnapshot.Snapshot })
	obj := parseHardwareSnapshot(raw)
	parts, gpus, lo := appendNonEmpty(nil, obj.valueWithMissing("cpu_model", "")), obj.object("gpu").list("devices"), strings.ToLower
	p0, nm := pick(len(parts) > 0, func() string { return lo(parts[0]) }, func() string { return "" })(), func(it any) string { return deviceItem(it).valueWithMissing("name", "") }
	k := slices.IndexFunc(gpus, func(it any) bool { n := nm(it); return n != "" && !strings.Contains(p0, lo(n)) })
	mem, ok := sweepDeviceBytes(obj["memory_total_bytes"])
	return pick(len(obj) == 0, "", strings.Join(rptPushIf(rptPushIf(parts, k >= 0, pick(k >= 0, func() string { return nm(gpus[k]) }, func() string { return "" })()), ok && mem > 0, scGB(mem)), " · "))
}
func currentUIContext() (c *ui.Context) { defer func() { _ = recover() }(); return ui.Current() }
func (vs *viewState) openShareCard(spec shareCardSpec) {
	rptWhen(len(spec.Entries) > 0, func() {
		c := currentUIContext()
		vs.shareCard = &shareCardDialogState{open: true, spec: spec, opts: shareCardOptions{Template: spec.DefaultTemplate, Ratio: shareRatioLandscape, ThemeMode: core.ThemeSystem, Accent: pick(c != nil, design.AccentFor, design.DefaultAccent)(), StudioDark: c != nil && c.Theme().Dark, Locale: pick(c != nil, design.ContextLocale, l10n.CurrentLocale)()}}
		vs.triggerShareCardRender()
	})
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
	rptWhen(st != nil && st.open, func() {
		st.renderSeq, st.rendering, st.renderErr, st.pngBytes = st.renderSeq+1, true, "", nil
		seq := st.renderSeq
		img, err := renderShareCardRGBA(st.spec, st.opts)
		bmp := pick(err == nil, func() *ui.Bitmap { return ui.NewBitmap(img) }, func() *ui.Bitmap { return nil })()
		vs.runShareCardAsync(func() func() {
			var buf bytes.Buffer
			rptWhen(err == nil, func() { err = png.Encode(&buf, img) })
			return func() {
				if vs.shareCard == st && st.open && st.renderSeq == seq {
					st.rendering, st.renderErr, st.zoomed, st.pngBytes, st.preview = false, pick(err != nil, func() string { return err.Error() }, func() string { return "" })(), st.zoomed && err == nil, pick(err == nil, buf.Bytes(), nil), pick(err == nil, bmp, nil)
					rptWhen(err == nil && img != nil, func() { st.imgW, st.imgH = img.Bounds().Dx(), img.Bounds().Dy() })
				}
			}
		})
	})
}
func (vs *viewState) shareCardDialog() {
	ctx, st, t := ui.Current(), vs.shareCard, design.TokensOf()
	rptWhen(st != nil && st.open, func() {
		g, in, c, ty, trs := t.Space.Rel, t.Space.Inset, t.Color, t.Type, func(k string) string { return tr("share_card." + k) }
		closeD := rptDo(func() { st.open, st.rendering, st.exporting, st.zoomed = false, false, false, false }, func() { st.pngBytes, st.preview = nil, nil; notifyActiveView() })
		title, sz, a, d, l, rr := trs("action.export"), currentWindowSize(), design.AccentFor(), currentTheme().Dark, design.ContextLocale(), func() { vs.triggerShareCardRender(); notifyActiveView() }
		rptWhen(st.opts.Accent != a || st.opts.StudioDark != d || st.opts.Locale != l, func() { st.opts.Accent, st.opts.StudioDark, st.opts.Locale = a, d, l; ctx.Post(rr) })
		modalW, previewH, openSig, sK := scClamp(sz.Width-64, 320, 1040), scClamp(sz.Height-244, 240, 504), ui.NewSignal(true), pick(st.zoomed, "share-card-zoom-scroll", "share-card-dialog-scroll")
		unzoom := func() { st.zoomed = false; openSig.Set(true); notifyActiveView() }
		ui.Watch(openSig.Get, func(c, p bool) { rptWhen(p && !c, pick(st.zoomed, unzoom, closeD)) })
		renderStage := func(h float32, ex ...s.Attr) {
			renderPreview := func() {
				btn := rptClick(ui.ButtonBase().Key("share-card-preview").Style(rptWFill, s.Cursor(pick(st.zoomed, s.CursorZoomOut, s.CursorZoomIn)), pick(st.zoomed, s.Of(s.AspectRatio(float32(st.imgW)/float32(max(1, st.imgH))), rptNS), s.Height(s.Fill))).FocusRingOffset(-2).Label(trs(pick(st.zoomed, "dialog.collapse", "dialog.expand"))), func() { st.zoomed = !st.zoomed })
				btn.Draw(func(p *ui.Painter, r ui.Rect) {
					if bw, bh := ui.ImageSize(st.preview); bw > 0 && bh > 0 && r.W > 0 && r.H > 0 {
						sc := min(r.W/bw, r.H/bh)
						dst := scRect(r.X+(r.W-bw*sc)/2, r.Y+(r.H-bh*sc)/2, bw*sc, bh*sc)
						p.Image(st.preview, dst, ui.Contain)
					}
				})
			}
			errM, rLbl := trs("dialog.render_failed"), tr("common.retry")
			errFn := rptDo(func() { prettyText(errM).Style(s.FontSize(ty.Caption), s.TextColor(c.Danger.Fg)) }, func() { rptClick(button(rLbl), vs.triggerShareCardRender) })
			bA, bCh := append([]s.Attr{rptWFill, s.Height(h), s.Radius(t.Radius.Control), rptCenter, s.Padding(in.NestedX), s.Gap(g.Tight)}, ex...), pick(st.preview != nil, renderPreview, pick(st.rendering, func() { design.DotLoader(dots.PatternOrbit, 20, c.Accent, "") }, rptDo(rptFn(st.renderErr != "", errFn))))
			pick(st.zoomed && st.preview != nil, renderPreview, func() { design.ApplyMaterial(ui.Box().Style(bA...), design.MaterialSunken).Children(bCh) })()
		}
		zW, zIc, zLbl, busy := leadingIconButtonMinWidth(trs("dialog.zoom"), trs("dialog.edit")), pick(st.zoomed, remixicon.ArrowLeft, remixicon.Search), trs(pick(st.zoomed, "dialog.edit", "dialog.zoom")), st.rendering || st.exporting
		statTxt, clsLbl, canLbl, disEx := pick(busy, trs(pick(st.rendering, "dialog.rendering", "dialog.exporting")), trf("share_card.dialog.size_badge", "width", st.imgW, "height", st.imgH)), tr("common.close"), tr("common.cancel"), !st.canExport()
		mkB := func(v design.ButtonVariant, ic func() *ui.SVG, l string, dis bool, on func(), ex ...s.Attr) func() {
			return func() { leadingIconButton(v, ic, l).Style(ex...).Disabled(dis).OnClick(on) }
		}
		spinB := rptDo(func() { design.DotLoader(dots.PatternOrbit, 14, c.Accent, "") }, func() { scLine(statTxt, ty.Caption, 400, c.FgSecondary, false) })
		hdrRow := rptDo(func() { truncText(title, ty.CardTitle, 650, c.FgPrimary, false) }, rptFn(busy, spinB), rptFn(!busy && st.preview != nil && modalW >= 570, func() { scLine(statTxt, ty.Caption, 400, c.FgSecondary, true) }), func() { ui.Spacer() }, mkB(design.ButtonGhost, zIc, zLbl, st.preview == nil, func() { st.zoomed = st.preview != nil && !st.zoomed; notifyActiveView() }, s.MinWidth(zW)), func() { outlineIconButton(remixicon.X, clsLbl).OnClick(closeD) })
		twoCol := rptDo(func() { renderStage(previewH, rptG1, rptM0) }, func() { vs.renderShareCardControls(st, s.Width(224), rptNS) })
		bodyFn := pick(st.zoomed || modalW < 600, rptDo(func() { renderStage(pick(st.zoomed, previewH, min(previewH, 300))) }, rptFn(!st.zoomed, func() { vs.renderShareCardControls(st) })), func() { ui.Row().Style(rptFill, s.Align(s.Start), s.Gap(g.Section)).Children(twoCol) })
		hideL, onHide := trs("field.hide_hardware"), func(hide bool) { st.preview = pick(hide, nil, st.preview); vs.triggerShareCardRender() }
		hideCB := func() { design.Checkbox(bindLocalSignal(&st.opts.HideHardware, true, onHide), hideL) }
		footFn := rptDo(rptFn(rptTrim(st.spec.Hardware) != "", hideCB), func() { ui.Spacer(); button(canLbl).OnClick(closeD) }, mkB(design.ButtonSecondary, remixicon.Download, trs("dialog.save"), disEx, vs.saveShareCardImage), mkB(design.ButtonPrimary, remixicon.Copy, trs("dialog.copy"), disEx, vs.copyShareCardImage))
		scf := func() { design.DialogScrollScaffold(sK, func() { fillRow(g.Tight, hdrRow) }, bodyFn, footFn) }
		studioDialogSig(openSig, design.DialogOptions{Key: "share-card-dialog", Label: title}, modalW, func(p ui.Element) { p.Key("share-card-dialog").Children(scf) })
	})
}
func (vs *viewState) renderShareCardControls(st *shareCardDialogState, ex ...s.Attr) {
	t, rankM, rr := design.TokensOf(), shareCardRankMetrics(st.spec.Entries), vs.triggerShareCardRender
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	tplFn := rptFn(len(st.spec.AllowedTemplates) > 1, func() {
		tplSig, hc, icons, tLbl := bindLocalSignal(&st.opts.Template, true, func(shareCardTemplate) { rr() }), currentPreferences().HighContrast, [...]func() *ui.SVG{remixicon.Layers, remixicon.Activity, remixicon.FileText, remixicon.List}, tr("share_card.field.template")
		vStack(g.Tight, rptDo(func() { balancedText(tLbl).Style(scFont(ty.Caption, 600, c.FgSecondary, false)) }, func() {
			ui.RadioGroup(func() {
				for _, tpl := range st.spec.AllowedTemplates {
					act, lbl := st.opts.Template == tpl, tr(shareCardTemplateKeys[pick(int(tpl) < len(shareCardTemplateKeys), tpl, shareTemplateQwenGrid)])
					item := ui.RadioBase(tplSig, tpl).Style(rptFill, s.Height(t.Control.SM), s.Radius(t.Radius.Control), s.Padding(0, in.ControlX), s.Gap(g.Tight), s.Align(s.Center), s.Justify(s.Start), s.BorderWidth(1), pick(act, s.Of(s.Background(c.AccentSelection), s.BorderColor(pick(hc, c.Accent, c.Accent.Alpha(0.45)))), s.Of(s.Background(c.Surface), s.BorderColor(c.BorderDefault), s.Hover(s.Background(c.SurfaceHover), s.BorderColor(c.BorderDefault)), s.Pressed(s.Background(c.SurfacePressed), s.BorderColor(c.BorderStrong))))).Label(lbl)
					var txt ui.Element
					fg, w, tfg, op := pick(act, c.Chart[0], c.FgSecondary), pick(act, 650, 400), pick(act, c.Chart[0], c.FgPrimary), pick(act, float32(1), float32(0))
					item.Children(rptDo(func() { rptIcon(icons[tpl], 14, fg).Role(ui.RoleNone) }, func() { txt = scLine(lbl, ty.Caption, s.Weight(w), tfg, false, rptG1, rptM0) }, func() { rptIcon(remixicon.Check, 14, fg).Style(s.Opacity(op)).Role(ui.RoleNone) }))
					tooltipOnParentIfTruncated(item, txt, lbl, ty.Caption, w)
				}
			}).Key("share-card-template").Style(rptWFill, s.Gap(g.Atomic)).Label(tLbl)
		}))
	})
	rkM := pick(len(rankM) > 0, func() string { return rankM[0] }, func() string { return "" })()
	rkFn := scSeg("", tr("share_card.field.rank_by"), &st.opts.RankByScore, rr, design.NativeSelectOption[bool]{Label: tr(shareCardMetricKey(rkM)), Value: false}, design.NativeSelectOption[bool]{Label: tr("common.metric.score"), Value: true})
	ratFn := scSeg("share-card-ratio-wrap", tr("share_card.field.ratio"), &st.opts.Ratio, rr, design.NativeSelectOption[shareCardRatio]{Label: tr("share_card.ratio.landscape"), Value: shareRatioLandscape}, design.NativeSelectOption[shareCardRatio]{Label: tr("share_card.ratio.portrait"), Value: shareRatioPortrait})
	appFn := scSeg("share-card-appearance-wrap", tr("common.appearance"), &st.opts.ThemeMode, rr, design.NativeSelectOption[string]{Label: tr("share_card.theme.follow"), Value: core.ThemeSystem}, design.NativeSelectOption[string]{Label: tr("common.theme.light"), Value: core.ThemeLight}, design.NativeSelectOption[string]{Label: tr("common.theme.dark"), Value: core.ThemeDark})
	showRk, spc := st.opts.Template == shareTemplateLeaderboard && len(rankM) > 1, collapseSpacing{Bottom: in.NestedX}
	rkCol := rptDo(func() { collapseRevealPadded("share-card-rank-by", showRk, spc, rkFn) }, ratFn)
	vStack(g.Group, rptDo(tplFn, func() { vStack(0, rkCol).Key("share-card-rank-and-ratio") }, appFn)).Style(append([]s.Attr{sizeHeightTransition()}, ex...)...)
}
func scSeg[T comparable](wrapKey, title string, sel *T, onChange func(), opts ...design.NativeSelectOption[T]) func() {
	return func() {
		t, idx := design.TokensOf(), max(0, slices.IndexFunc(opts, func(o design.NativeSelectOption[T]) bool { return o.Value == *sel }))
		g, in, c, ty, idxSig := t.Space.Rel, t.Space.Inset, t.Color, t.Type, ui.NewSignal(idx)
		onI := func(i int) { *sel = opts[i].Value; onChange(); notifyActiveView() }
		watchChanges(idxSig.Get, func(i, _ int) { rptWhen(i >= 0 && i < len(opts) && *sel != opts[i].Value, func() { onI(i) }) })
		col := vStack(g.Tight, func() {
			balancedText(title).Style(scFont(ty.Caption, 600, c.FgSecondary, false))
			seg, itemR := ui.SegmentedBase(idxSig), design.ConcentricRadius(t.Radius.Control, in.ControlY)
			seg.Group.Style(rptWFill, s.Align(s.Center), s.Gap(g.Atomic), s.Padding(in.ControlY), s.Radius(t.Radius.Control), s.Background(c.Sunken), s.BorderWidth(1), s.BorderColor(c.BorderSubtle)).Label(title).Children(func() {
				for i, opt := range opts {
					fg, w := pick(i == idx, c.FgPrimary, c.FgSecondary), s.Weight(pick(i == idx, 600, 400))
					item := seg.Segment().Style(rptG1, s.Basis(0), s.MinWidth(boldStableWidth(opt.Label, ty.Caption)+in.ControlCompact*2), rptCenter, s.Padding(in.ControlY, in.ControlCompact), s.Radius(itemR)).Label(opt.Label)
					applySegmentedItemBg(item, i == idx, false)
					item.Children(func() { scLine(opt.Label, ty.Caption, w, fg, false) })
				}
			})
		})
		rptWhen(wrapKey != "", func() { col.Key(wrapKey).Style(siblingPositionTransition()) })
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
	rptWhen(err == nil, func() {
		_, wErr := tmp.Write(data)
		err = cmp.Or(wErr, tmp.Chmod(0o644), tmp.Close())
		rptWhen(err == nil, func() { err = os.Rename(tmp.Name(), dest) })
		rptWhen(err != nil, func() { _ = os.Remove(tmp.Name()) })
	})
	return pick(err == nil, dest, ""), false, err
}
func (vs *viewState) exportShareCard(save bool) {
	st := vs.shareCard
	rptWhen(st.canExport(), func() {
		loc, sink, data, win := pick(currentUIContext() != nil, design.ContextLocale, l10n.CurrentLocale)(), cmp.Or(vs.shareCardSink, shareCardSink(osShareCardSink{})), st.pngBytes, vs.win
		name := pick(st.opts.Template == shareTemplateSingle && st.spec.SelectedRun != nil, func() string { return scFilename("inferyard", st.spec.SelectedRun.Name) }, func() string { return cmp.Or(st.spec.SuggestedFilename, "inferyard-benchmark.png") })()
		failMsg := l10n.T(loc, pick(save, "share_card.toast.save_failed", "share_card.toast.copy_failed"))
		st.exporting = true
		vs.runShareCardAsync(func() func() {
			okMsg, err := l10n.T(loc, "share_card.toast.copied"), error(nil)
			rptWhen(!save, func() { err = sink.CopyPNG(data) })
			if save {
				saved, cancelled, sErr := sink.SavePNG(win, l10n.T(loc, "share_card.dialog.save_title"), name, data)
				okMsg, err = pick(cancelled, "", l10n.Tf(loc, "share_card.toast.saved", "name", filepath.Base(saved))), sErr
			}
			return rptDo(func() { rptWhen(vs.shareCard == st, func() { st.exporting = false }) }, rptFn(err != nil, func() { vs.enqueueErrorToast(failMsg) }), rptFn(err == nil && okMsg != "", func() { vs.enqueueStatusToast(okMsg) }))
		})
	})
}
func (vs *viewState) copyShareCardImage() { vs.exportShareCard(false) }
func (vs *viewState) saveShareCardImage() { vs.exportShareCard(true) }
