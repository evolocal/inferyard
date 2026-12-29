package pages

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	st "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	leaderboardTabOfficial, leaderboardTabAggregates, leaderboardTabSubmissions, leaderboardTabPelican, leaderboardPageSize, pelicanPageSize       = 0, 1, 2, 3, 20, 24
	leaderboardSortPassRate, leaderboardSortOSWindows, leaderboardSortOSLinux, leaderboardSortOSMacOS, leaderboardSortSpeed, leaderboardSortMemory = "pass_rate", "os_windows", "os_linux", "os_macos", "speed", "memory"
	leaderboardSortLatency, leaderboardSortDate, leaderboardGroupAuto, leaderboardGroupModel, leaderboardGroupHardware, leaderboardGroupEngine     = "latency", "date", "auto", "model", "hardware", "engine"
	leaderboardGroupQuant, leaderboardGroupNone, leaderboardReasonAll, leaderboardReasonOn, leaderboardReasonOff                                   = "quant", "none", "all", "on", "off"
)

type (
	leaderboardArtifactMeta struct{ Title, Quantization, Publisher, ArtifactPublisher, BaseModel, SourceURL string }
	leaderboardRow          struct {
		Key, ArtifactID, ModelTitle, Quantization, Publisher, ArtifactPublisher, BaseModel, SourceURL, HardwareKey, HardwareLabel, Engine, Backend, Suite, BundleVersion, ReasoningMode, SpeedMetric, SpeedRange, Date, Submitter string
		PassRate, SpeedTPS, LatencyP50Ms                                                                                                                                                                                          *float64
		Passed, Total                                                                                                                                                                                                             *int
		PeakMemBytes, PeakGPUMemBytes, ContextSize                                                                                                                                                                                *int64
		CategoryScores                                                                                                                                                                                                            map[string]catalog.CategoryScore
		MedianCategoryPassRates                                                                                                                                                                                                   map[string]float64
		LaunchConfig                                                                                                                                                                                                              *community.LaunchConfig
		SampleCount, ContributorCount                                                                                                                                                                                             int
	}
	leaderboardGroup struct {
		Key, Label string
		Lead       leaderboardRow
		Rest       []leaderboardRow
	}
	leaderboardFilters struct {
		Query, Hardware, Reasoning, Engine, Quant, Suite, GroupBy, SortKey string
		SortAsc                                                            bool
	}
	hardwareIndex          struct{ aliasToCanonical, labels map[string]string }
	leaderboardTableLayout struct {
		compact, osOpsCols, hasToggle                         bool
		padX, colGap, passW, osW, speedW, memW, latW, toggleW float32
	}
	leaderboardUIState struct {
		tab, page, aggregateTotal, submissionTotal, pelicanTotal                                                                                      int
		filters                                                                                                                                       leaderboardFilters
		filtersInited, officialLoaded, publicLoaded, publicFetching, pelicanLoaded, pelicanFetching, pelicanHasTotal, lightboxOpen, lightboxStageFail bool
		publicError, pelicanError, pelicanQuery, lightboxStageKey                                                                                     string
		expandedGroups                                                                                                                                map[string]bool
		officialRows                                                                                                                                  []leaderboardRow
		metaIdx                                                                                                                                       map[string]leaderboardArtifactMeta
		aggregates                                                                                                                                    []community.AggregateEntry
		submissions                                                                                                                                   []community.PublicSubmission
		pelicanRows                                                                                                                                   []community.PublicSVGEntry
		pelicanSVGCache                                                                                                                               map[string]*ui.SVG
		lightboxItem                                                                                                                                  *community.PublicSVGEntry
		lightboxStage                                                                                                                                 svgStageView
	}
	publicUserUIState struct {
		reqGen                                         uint64
		login, returnPage, loadedLogin, loadErr, query string
		loading                                        bool
		page                                           int
		profile                                        *community.PublicUserProfile
		submissions                                    []community.PublicSubmission
		avatar                                         avatarSlot
	}
)

var (
	lb1Line, lbTnum, lbFill, lbNoShr, lbMin0          = st.SingleLine(true), st.FontFeatures("tnum"), st.Width(st.Fill), st.NoShrink(true), st.MinWidth(0)
	lbTrim, lbFmt, lbTok                              = strings.TrimSpace, fmt.Sprintf, design.TokensOf
	lbBPrim, lbBSec, lbBGhost, lbBDng                 = design.ButtonPrimary, design.ButtonSecondary, design.ButtonGhost, design.ButtonVariant(-1)
	lbSNeut, lbSInfo, lbSAct, lbSSuc, lbSWarn, lbSDng = design.StateNeutral, design.StateInfo, design.StateActive, design.StateSuccess, design.StateWarning, design.StateDanger
)

func (s *viewState) lbN(f func()) func()            { return s.withNotify(f) }
func lbDo(c bool, a, b func())                      { pick(c, a, b)() }
func lbRunes(s string) int                          { return utf8.RuneCountInString(lbTrim(s)) }
func lbLow(s string) string                         { return strings.ToLower(lbTrim(s)) }
func lbIdx[S ~[]E, E any](s S, f func(E) bool) int  { return slices.IndexFunc(s, f) }
func lbAny[S ~[]E, E any](s S, f func(E) bool) bool { return slices.ContainsFunc(s, f) }
func lbPtr[T any](p *T) (z T)                       { emitIf(p != nil, func() { z = *p }); return }
func lbPush[T any](a []T, c bool, v ...T) []T       { emitIf(c, func() { a = append(a, v...) }); return a }
func lbMuted1(s string) ui.Element                  { return tertiaryCaption(s).Style(lb1Line) }
func lbCap1(s string) ui.Element                    { return secondaryCaption(s).Style(lb1Line) }
func lbSoft(s string, k design.StateKind)           { smBadge(s, k, badgeSoft) }
func lbNeut(s string)                               { smBadge(s, lbSNeut, badgeSoft) }
func lbOpt(s string)                                { emitIf(s != "", func() { lbNeut(s) }) }
func lbDiv(i int)                                   { emitIf(i > 0, func() { cardDivider() }) }
func lbPre(s string, z float32, c st.Color)         { prettyText(s).Style(st.FontSize(z), st.TextColor(c)) }
func lbRow(f func(), a ...st.Attr) ui.Element       { return ui.Row().Style(a...).Children(f) }
func lbCol(f func(), a ...st.Attr) ui.Element       { return ui.Column().Style(a...).Children(f) }
func lbBox(f func(), a ...st.Attr) ui.Element       { return ui.Box().Style(a...).Children(f) }
func lbT(s string, a ...st.Attr) ui.Element         { return ui.Text(s).Style(a...) }
func lbSpin(z float32, s string)                    { design.DotLoader(dots.PatternOrbit, z, lbTok().Color.Accent, s) }
func lbEndRow(f func())                             { lbRow(f, lbFill, st.Justify(st.End), st.Gap(lbTok().Space.Rel.Atomic)) }
func lbNotice(k string, kind design.StateKind, msg string, act func()) {
	noticeBanner(noticeBannerOptions{Key: k, Kind: kind, Size: bannerCompact, Message: msg, Actions: act, NoTransition: true})
}
func lbMap[T, U any](in []T, fn func(T) U) []U {
	out := make([]U, len(in))
	for i, v := range in {
		out[i] = fn(v)
	}
	return out
}
func lbFilterMap[T, U any](in []T, fn func(T) (U, bool)) (out []U) {
	for _, v := range in {
		if u, ok := fn(v); ok {
			out = append(out, u)
		}
	}
	return
}
func lbMetricTxt(v string) {
	capTxt(v, pick(v == "—", lbTok().Color.FgTertiary, lbTok().Color.FgPrimary), st.FontWeight(600), lbTnum, lb1Line)
}
func lbEndCell(w float32, f func()) {
	lbRow(f, st.Width(w), lbNoShr, st.Justify(st.End), st.Align(st.Center), st.Overflow(st.Clip))
}
func goAsync[T any](s *viewState, f func(context.Context) (T, error), a func(T, error)) {
	go func(c context.Context) { v, e := f(c); s.updateViewIfActive(func() { a(v, e) }) }(s.bgCtx())
}
func lbParallel(fns ...func()) {
	var wg sync.WaitGroup
	wg.Add(len(fns))
	for _, fn := range fns {
		go func(f func()) { defer wg.Done(); f() }(fn)
	}
	wg.Wait()
}
func defaultLeaderboardFilters() leaderboardFilters {
	return leaderboardFilters{Reasoning: leaderboardReasonAll, GroupBy: leaderboardGroupAuto, SortKey: leaderboardSortPassRate}
}
func (f leaderboardFilters) hasActiveFilters() bool {
	return lbTrim(f.Query) != "" || f.Hardware != "" || f.Engine != "" || f.Quant != "" || f.Suite != "" || (f.Reasoning != "" && f.Reasoning != leaderboardReasonAll)
}
func resolveHardwareLabel(r, h string) string { return cmp.Or(lbTrim(r), formatHardwareFallback(h)) }
func resolveModelMeta(idx map[string]leaderboardArtifactMeta, id, ft, fq, fp string) (string, string, string) {
	m := idx[id]
	return cmp.Or(lbTrim(m.Title), lbTrim(ft), id), cmp.Or(lbTrim(m.Quantization), lbTrim(fq)), cmp.Or(lbTrim(m.Publisher), lbTrim(fp))
}
func resolveLeaderboardModelMeta(idx map[string]leaderboardArtifactMeta, id, ft, fq, fp string) leaderboardArtifactMeta {
	m := idx[id]
	return leaderboardArtifactMeta{
		Title:             cmp.Or(lbTrim(m.Title), lbTrim(ft), id),
		Quantization:      cmp.Or(lbTrim(m.Quantization), lbTrim(fq)),
		Publisher:         cmp.Or(lbTrim(m.Publisher), lbTrim(fp)),
		ArtifactPublisher: lbTrim(m.ArtifactPublisher),
		BaseModel:         lbTrim(m.BaseModel),
		SourceURL:         lbTrim(m.SourceURL),
	}
}
func trSelectOpts(pairs ...string) (out []richSelectOption[string]) {
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, richSelectOption[string]{Value: pairs[i], Label: tr(pairs[i+1])})
	}
	return
}
func trNativeOpts(dis bool, pairs ...string) (out []design.NativeSelectOption[string]) {
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, design.NativeSelectOption[string]{Value: pairs[i], Label: tr(pairs[i+1]), Disabled: dis})
	}
	return
}
func lightboxModalBounds(maxH, yPad float32) (float32, float32) {
	ws := currentWindowSize()
	return min(920, max(360, ws.Width-64)), min(maxH, max(240, ws.Height-yPad))
}
func (s *viewState) enterCommunityPage(page string, setup func()) {
	enter := func() {
		setup()
		s.clearPublicUserState()
		s.navigateToNow(page, "")
		s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	}
	emitIf(!s.guardLeaveSettings(page, enter), enter)
}
func loadOfficialLeaderboardData() ([]leaderboardRow, map[string]leaderboardArtifactMeta) {
	doc, evMap := core.BundledCatalogData()
	metaIdx, rows := map[string]leaderboardArtifactMeta{}, []leaderboardRow(nil)
	for _, m := range lbPtr(doc).Models {
		mt, mp, mb := lbTrim(m.Title), lbTrim(m.Publisher), lbTrim(m.BaseModel)
		for _, a := range m.Artifacts {
			if id := lbTrim(a.ID); id != "" {
				urlStr, _, mirrorURL, homepage := catalog.ArtifactURLs(a)
				metaIdx[id] = leaderboardArtifactMeta{
					Title:             mt,
					Quantization:      lbTrim(a.Quantization),
					Publisher:         cmp.Or(mp, lbTrim(a.Publisher)),
					ArtifactPublisher: lbTrim(a.Publisher),
					BaseModel:         mb,
					SourceURL:         cmp.Or(urlStr, mirrorURL, homepage),
				}
			}
		}
	}
	for id, list := range evMap {
		mm := resolveLeaderboardModelMeta(metaIdx, id, "", "", "")
		for idx, it := range list {
			if suite := cmp.Or(lbTrim(it.Suite), "zh-core"); catalog.IsValidEvidenceEntry(it) && suite != community.SVGSuite {
				be, eng, rsn, pr, hw := cmp.Or(lbTrim(strings.Join(it.Backends, ", ")), "unknown"), cmp.Or(lbTrim(it.Engine), "unknown"), pick(strings.EqualFold(lbTrim(it.ReasoningMode), "on"), leaderboardReasonOn, leaderboardReasonOff), it.PassRate, cmp.Or(lbTrim(it.HardwareLabel), "Unknown Hardware")
				emitIf(pr == nil && lbPtr(it.Total) > 0 && it.Passed != nil, func() { v := float64(*it.Passed) / float64(*it.Total); pr = &v })
				rows = append(rows, leaderboardRow{Key: lbFmt("official:%s|%d|%s|%s|%s", id, idx, eng, be, rsn), ArtifactID: id, ModelTitle: mm.Title, Quantization: mm.Quantization, Publisher: mm.Publisher, ArtifactPublisher: mm.ArtifactPublisher, BaseModel: mm.BaseModel, SourceURL: mm.SourceURL, HardwareKey: community.NormalizeHardwareClass(hw), HardwareLabel: hw, Engine: eng, Backend: be, Suite: suite, BundleVersion: lbTrim(it.BundleVersion), ReasoningMode: rsn, PassRate: pr, Passed: it.Passed, Total: it.Total, CategoryScores: it.CategoryScores, SpeedTPS: it.SpeedTPS, SpeedMetric: pick(lbPtr(it.SpeedMetric) == "output_tps", "output_tps", "decode_tps"), PeakMemBytes: it.PeakMemBytes, PeakGPUMemBytes: it.PeakGPUMemBytes, LatencyP50Ms: it.LatencyP50Ms, ContextSize: it.ContextSize, Date: lbTrim(it.MeasuredAt)})
			}
		}
	}
	return rows, metaIdx
}
func formatHardwareFallback(hw string) string {
	out := lbMap(strings.FieldsFunc(lbTrim(hw), func(r rune) bool { return r == '-' }), func(p string) string {
		u, r := strings.ToUpper(p), []rune(p)
		r[0] = unicode.ToUpper(r[0])
		return pick(slices.Contains([]string{"RTX", "GTX", "RX", "CPU", "GPU", "GB", "G"}, u) || strings.HasSuffix(u, "GB") || (len(p) == 2 && u[0] == 'M' && unicode.IsDigit(rune(p[1]))), u, string(r))
	})
	return cmp.Or(strings.Join(out, " "), hw)
}
func buildHardwareIndex(official []leaderboardRow, subs []community.PublicSubmission, aggs []community.AggregateEntry) hardwareIndex {
	idx := hardwareIndex{map[string]string{}, map[string]string{}}
	set := func(k, l string) { emitIf(k != "" && idx.labels[k] == "", func() { idx.labels[k] = l }) }
	for _, r := range official {
		set(r.HardwareKey, r.HardwareLabel)
	}
	for _, sub := range subs {
		if src := cmp.Or(lbTrim(sub.HardwareLabel), lbTrim(sub.HardwareClass)); src != "" {
			c, hc := community.NormalizeHardwareClass(src), sub.HardwareClass
			emitIf(hc != "", func() { idx.aliasToCanonical[hc], idx.aliasToCanonical[community.NormalizeHardwareClass(hc)] = c, c })
			set(c, resolveHardwareLabel(sub.HardwareLabel, hc))
		}
	}
	for _, a := range aggs {
		emitIf(lbTrim(a.HardwareClass) != "", func() { set(idx.resolve(a.HardwareClass), formatHardwareFallback(a.HardwareClass)) })
	}
	return idx
}
func (h hardwareIndex) resolve(raw string) string {
	n := community.NormalizeHardwareClass(raw)
	return cmp.Or(h.aliasToCanonical[raw], h.aliasToCanonical[n], n)
}
func (h hardwareIndex) label(k string) string { return cmp.Or(h.labels[k], formatHardwareFallback(k)) }
func submissionToLeaderboardRow(sub community.PublicSubmission, m map[string]leaderboardArtifactMeta, hw hardwareIndex, hideSub bool) leaderboardRow {
	mm := resolveLeaderboardModelMeta(m, sub.ArtifactID, sub.ModelTitle, sub.ModelQuantization, sub.ModelPublisher)
	hk := hw.resolve(cmp.Or(lbTrim(sub.HardwareLabel), sub.HardwareClass))
	return leaderboardRow{Key: lbFmt("sub:%d", sub.ID), ArtifactID: sub.ArtifactID, ModelTitle: mm.Title, Quantization: mm.Quantization, Publisher: mm.Publisher, ArtifactPublisher: mm.ArtifactPublisher, BaseModel: mm.BaseModel, SourceURL: mm.SourceURL, HardwareKey: hk, HardwareLabel: cmp.Or(lbTrim(sub.HardwareLabel), hw.label(hk)), Engine: sub.Engine, Backend: sub.Backend, Suite: sub.Suite, BundleVersion: sub.BundleVersion, ReasoningMode: pick(strings.EqualFold(sub.ReasoningMode, "on"), leaderboardReasonOn, leaderboardReasonOff), PassRate: sub.PassRate, Passed: sub.Passed, Total: sub.Total, CategoryScores: sub.CategoryScores, LaunchConfig: sub.LaunchConfig, SpeedTPS: sub.SpeedTPS, SpeedMetric: sub.SpeedMetric, PeakMemBytes: sub.PeakMemBytes, PeakGPUMemBytes: sub.PeakGPUMemBytes, LatencyP50Ms: sub.LatencyP50Ms, ContextSize: sub.ContextSize, Date: cmp.Or(lbTrim(sub.VerifiedAt), lbTrim(sub.CreatedAt)), Submitter: pick(hideSub, "", lbTrim(sub.SubmitterLogin))}
}
func matchesHandleOrFields(login, q string, fields ...string) bool {
	s := lbLow(login)
	return (s != "" && (strings.Contains(s, q) || strings.Contains("@"+s, q))) || lbAny(fields, func(f string) bool { return strings.Contains(strings.ToLower(f), q) })
}
func filterLeaderboardRows(rows []leaderboardRow, f leaderboardFilters) []leaderboardRow {
	q := lbLow(f.Query)
	return retainSlice(rows, func(r leaderboardRow) bool {
		return (f.Reasoning == "" || f.Reasoning == leaderboardReasonAll || r.ReasoningMode == f.Reasoning) && (f.Hardware == "" || r.HardwareKey == f.Hardware) &&
			(f.Engine == "" || r.Engine == f.Engine) && (f.Quant == "" || r.Quantization == f.Quant) && (f.Suite == "" || r.Suite == f.Suite) &&
			(q == "" || matchesHandleOrFields(r.Submitter, q, r.ModelTitle, r.ArtifactID, r.Quantization, r.Publisher, r.ArtifactPublisher, r.BaseModel, r.HardwareLabel, r.HardwareKey, r.Engine, r.Backend, r.Suite))
	})
}
func lbMemB(r leaderboardRow) int64 {
	return cmp.Or(max(int64(0), lbPtr(r.PeakGPUMemBytes)), max(int64(0), lbPtr(r.PeakMemBytes)))
}
func sortLeaderboardRows(rows []leaderboardRow, sortKey string, asc bool) []leaderboardRow {
	cmpF := func(a, b *float64, asc bool) int {
		return pick(a == nil || b == nil, pick(a == nil && b == nil, 0, pick(a == nil, 1, -1)), pick(math.Abs(lbPtr(a)-lbPtr(b)) < 1e-9, 0, pick(asc == (lbPtr(a) < lbPtr(b)), -1, 1)))
	}
	osOf, memOf := func(r leaderboardRow) *float64 { return osOpsPassRateFor(r, sortKey) }, func(r leaderboardRow) *float64 { v := float64(lbMemB(r)); return pick(v > 0, &v, (*float64)(nil)) }
	numOf := map[string]func(leaderboardRow) *float64{
		leaderboardSortOSWindows: osOf, leaderboardSortOSLinux: osOf, leaderboardSortOSMacOS: osOf, leaderboardSortMemory: memOf,
		leaderboardSortSpeed: func(r leaderboardRow) *float64 { return r.SpeedTPS }, leaderboardSortLatency: func(r leaderboardRow) *float64 { return r.LatencyP50Ms },
	}[sortKey]
	emitIf(numOf == nil, func() { numOf = func(r leaderboardRow) *float64 { return r.PassRate } })
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b leaderboardRow) int {
		d := pick(asc, strings.Compare(a.Date, b.Date), strings.Compare(b.Date, a.Date))
		return cmp.Or(pick(sortKey == leaderboardSortDate, d, cmpF(numOf(a), numOf(b), asc)), cmpF(a.SpeedTPS, b.SpeedTPS, false), strings.Compare(a.Key, b.Key))
	})
	return out
}
func groupLeaderboardRows(rows []leaderboardRow, groupBy string) (groups []leaderboardGroup) {
	idx := map[string]int{}
	for _, r := range rows {
		k, lbl := r.Key, ""
		if groupBy != leaderboardGroupNone {
			p := map[string][2]string{leaderboardGroupHardware: {r.HardwareKey, r.HardwareLabel}, leaderboardGroupEngine: {r.Engine, r.Engine}, leaderboardGroupQuant: {cmp.Or(r.Quantization, "unknown"), cmp.Or(r.Quantization, "—")}}[groupBy]
			k, lbl = cmp.Or(p[0], r.ModelTitle), cmp.Or(p[1], r.ModelTitle)
		}
		pos, ok := idx[k]
		lbDo(groupBy != leaderboardGroupNone && ok, func() { groups[pos].Rest = append(groups[pos].Rest, r) }, func() { idx[k], groups = len(groups), append(groups, leaderboardGroup{k, lbl, r, nil}) })
	}
	return
}
func lbFmtMetrics(r leaderboardRow) [4]string {
	g, l := float64(lbMemB(r))/(1<<30), lbPtr(r.LatencyP50Ms)
	return [4]string{
		pick(r.PassRate != nil, lbFmt("%.1f%%", lbPtr(r.PassRate)*100)+pick(lbPtr(r.Total) > 0 && r.Passed != nil, lbFmt(" (%d/%d)", lbPtr(r.Passed), lbPtr(r.Total)), ""), "—"),
		pick(r.SpeedTPS != nil, lbFmt("%.1f tok/s", lbPtr(r.SpeedTPS))+pick(r.SpeedRange != "", " ("+r.SpeedRange+")", ""), "—"),
		pick(g > 0, lbFmt(pick(g >= 10, "%.1f GiB", "%.2f GiB"), g), "—"),
		pick(l > 0, pick(l >= 1000, lbFmt("%.2f s", l/1000), lbFmt("%.0f ms", l)), "—"),
	}
}
func formatShortISODate(raw string) string {
	s := lbTrim(raw)
	return pick(len(s) >= 10, s[:min(len(s), 10)], cmp.Or(s, "—"))
}
func (s *viewState) communityNetworkDisabled() bool {
	u := lbTrim(os.Getenv("INFERYARD_SUPABASE_URL"))
	return u == "off" || u == "disabled" || (s.win == nil && u == "")
}
func (s *viewState) ensureLeaderboardInited() *leaderboardUIState {
	lb := &s.community.leaderboard
	emitIf(!lb.filtersInited, func() { lb.filters, lb.filtersInited = defaultLeaderboardFilters(), true })
	emitIf(lb.expandedGroups == nil, func() { lb.expandedGroups, lb.pelicanSVGCache = map[string]bool{}, map[string]*ui.SVG{} })
	emitIf(!lb.officialLoaded, func() { lb.officialRows, lb.metaIdx = loadOfficialLeaderboardData(); lb.officialLoaded = true })
	return lb
}
func lbFetch[T any](s *viewState, busy, done *bool, errDst *string, skip bool, fetch func(context.Context) (T, error), onOK func(T)) {
	if *busy || skip || s.communityNetworkDisabled() {
		emitIf(!*busy && !skip, func() { *done = true })
		return
	}
	*busy, *errDst = true, ""
	goAsync(s, fetch, func(res T, err error) {
		*busy, *done = false, true
		lbDo(err != nil, func() { *errDst = communityErrorKey(err) }, func() { *errDst = ""; onOK(res) })
	})
}
func (s *viewState) ensureLeaderboardPublicLoaded(force bool) {
	lb := s.ensureLeaderboardInited()
	emitIf(!lb.publicFetching && !lb.publicLoaded && len(lb.aggregates) == 0, func() { lb.aggregates = community.LoadCachedPublicBenchmarksAggregates() })
	lbFetch(s, &lb.publicFetching, &lb.publicLoaded, &lb.publicError, lb.publicLoaded && !force, func(c context.Context) (community.PublicBenchmarksResult, error) {
		return community.FetchPublicBenchmarks(c, nil)
	}, func(res community.PublicBenchmarksResult) {
		lb.aggregates, lb.submissions, lb.aggregateTotal, lb.submissionTotal = res.Aggregates, res.Submissions, res.AggregateTotal, res.SubmissionTotal
		s.community.aggregates, s.community.aggregatesLoaded, s.community.aggregatesFetched = res.Aggregates, true, true
	})
}
func (s *viewState) loadPelicanSVGs(reset, force bool) {
	lb := s.ensureLeaderboardInited()
	from := pick(reset, 0, len(lb.pelicanRows))
	lbFetch(s, &lb.pelicanFetching, &lb.pelicanLoaded, &lb.pelicanError, reset && lb.pelicanLoaded && !force, func(c context.Context) (community.PublicSVGPageResult, error) {
		return community.FetchPublicBenchmarkSVGs(c, from, from+pelicanPageSize-1, nil)
	}, func(res community.PublicSVGPageResult) {
		lbDo(reset, func() { lb.pelicanRows, lb.pelicanSVGCache = res.Rows, map[string]*ui.SVG{} }, func() { lb.pelicanRows = append(lb.pelicanRows, res.Rows...) })
		emitIf(res.HasTotal, func() { lb.pelicanTotal, lb.pelicanHasTotal = res.Total, true })
	})
}
func (s *viewState) releasePelicanSVGStage() {
	lb := &s.community.leaderboard
	emitIf(lb.lightboxStage != nil, func() { lb.lightboxStage.destroy(); lb.lightboxStage = nil })
	lb.lightboxStageKey, lb.lightboxStageFail = "", false
}
func (lb *leaderboardUIState) cachedPelicanSVG(e community.PublicSVGEntry) *ui.SVG {
	k := lbFmt("%d:%s", e.SubmissionID, e.CaseID)
	if p, ok := lb.pelicanSVGCache[k]; ok {
		return p
	}
	var p *ui.SVG
	if norm, ok := ensureSVGNamespace(e.SVG); ok {
		func() { defer func() { _ = recover() }(); p, _ = ui.ParseSVG([]byte(norm)) }()
	}
	setMap(&lb.pelicanSVGCache, k, p)
	return p
}
func (s *viewState) leaderboardScrollKey() string {
	return pick(s.isViewingPublicUserFrom("leaderboard"), "leaderboard/user", lbFmt("leaderboard/%d", s.community.leaderboard.tab))
}
func (s *viewState) isViewingPublicUserFrom(p string) bool {
	return lbTrim(s.community.publicUser.login) != "" && s.community.publicUser.returnPage == p
}
func renderDividedCardList[T any](k string, items []T, fn func(int, T)) {
	design.ApplyMaterial(lbCol(func() {
		for i, it := range items {
			lbDiv(i)
			fn(i, it)
		}
	}, fillMin0, st.Gap(0), st.Overflow(st.Clip)).Key(k), design.MaterialCard)
}
func (s *viewState) lbRetryBanner(k, tmpl, errMsg string, retry func()) {
	if errMsg != "" {
		rLbl, onR := tr("common.retry"), s.lbN(retry)
		noticeBanner(noticeBannerOptions{Key: k, Kind: lbSDng, Size: bannerCompact, Message: trf(tmpl, "error", localizeCommunityError(errMsg)), Actions: func() { inlineButton(lbBSec, rLbl).OnClick(onR) }})
	}
}
func communityEmptyCard(ic func() *ui.SVG, t, d string, a func()) {
	emptyState(emptyStateOptions{Icon: ic, Title: t, Description: d, Surface: emptyCard, Action: a})
}
func (s *viewState) renderCommunitySignInButton(sec bool, lblKey string, notify bool) {
	b := s.community.signingIn
	pick(sec, secondaryActionButton, primaryActionButton)(tr(pick(b, "settings.community.signing_in", lblKey)), b).Disabled(b).OnClick(guardClick(b, func() { s.startCommunityGitHubSignIn(); emitIf(notify, s.notify) }))
}
func renderCommunityLoadingCard(k, lblKey string, lines int) {
	t, lbl := lbTok(), tr(lblKey)
	h, sk := func() { lbSpin(16, lbl); secondaryCaption(lbl) }, design.SkeletonOptions{Lines: lines, Label: lbl}
	sunkenColumn(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() { hCenter(t.Space.Rel.Tight, h); design.Skeleton(sk) }).Key(k)
}
func communityPageHeader(title string, refresh, busy bool, onRefresh func(), webURL string) pageHeaderSpec {
	c, rLbl, oLbl := ui.Current(), tr("community.action.refresh"), tr("community.action.open_in_browser")
	return pageHeaderSpec{title: title, actions: func() {
		emitIf(refresh, func() { headerRefreshIconButton(rLbl, busy).OnClick(guardClick(busy, onRefresh)) })
		headerPlainIconButton(remixicon.ExternalLink, oLbl).OnClick(func() { c.OpenURLThen(webURL, nil) })
	}}
}
func (s *viewState) renderLightboxDialog(k, title string, open *bool, modalW float32, onClose func(), onPanel func(ui.Element), hdr func(func()), body, rFoot func()) {
	sig, cLbl := bindSignal(open, true, func(o bool) { emitIf(!o, onClose) }), tr("common.close")
	closeFn := s.lbN(func() { sig.Set(false); onClose() })
	studioDialogSig(sig, design.DialogOptions{Label: title}, modalW, func(panel ui.Element) {
		panel.Key(k + "-dialog")
		emitIf(onPanel != nil, func() { onPanel(panel) })
		design.DialogScrollScaffold(k+"-scroll", func() { hdr(closeFn) }, body, func() {
			outlineButton(cLbl).Key(k + "-close").OnClick(closeFn)
			emitIf(rFoot != nil, rFoot)
		})
	})
}
func (s *viewState) renderCommunityProfileCard(cardK, avK, avURL, login, name, bio, emptyBio string, extra, trail, below func()) {
	t := lbTok()
	rel, col := t.Space.Rel, t.Color
	slot := pick(avURL == s.community.avatar.url || avURL == s.community.authStatus.AvatarURL, &s.community.avatar, &s.community.publicUser.avatar)
	cardColumn(rel.Tight, func() {
		hWrap(rel.Section, func() {
			renderAvatarCircle(avK, s.ensureAvatar(slot, avURL), login, 44, t.Type.CardTitle)
			lbCol(func() {
				lbRow(func() {
					lbT(name, st.FontSize(t.Type.CardTitle), st.FontWeight(600), st.TextColor(col.FgPrimary), lb1Line)
					lbCap1("@" + login)
					emitIf(extra != nil, extra)
				}, lbFill, st.Wrap(true), st.Align(st.Baseline), st.Gap(rel.Atomic))
				lbDo(bio != "", func() { lbPre(bio, t.Type.Caption, col.FgSecondary) }, func() { emitIf(emptyBio != "", func() { tertiaryCaption(emptyBio) }) })
			}, st.Grow(1), st.MinWidth(180), st.Gap(rel.Atomic))
			emitIf(trail != nil, trail)
		})
		emitIf(below != nil, below)
	}).Key(cardK)
}
func lbMetricCols(lay leaderboardTableLayout) []flexTableCol {
	col := func(k string, w float32) flexTableCol { return flexTableCol{Title: tr(k), Width: w, Right: true} }
	cols := []flexTableCol{col("community.leaderboard.col.pass_rate", lay.passW)}
	for _, p := range pick(lay.osOpsCols, canonicalOSOpsPlatforms[:], nil) {
		cols = append(cols, col(p.LabelKey, lay.osW))
	}
	return append(cols, col("community.leaderboard.col.speed", lay.speedW), col("community.leaderboard.col.memory", lay.memW), col("community.leaderboard.col.latency", lay.latW))
}
func (s *viewState) renderLeaderboardResultsCard(listK, head string, groups []leaderboardGroup, page *int, osCols, grouped, withAnchors bool) {
	t, lb := lbTok(), &s.community.leaderboard
	pgs, cur, total := paginateSlice(groups, page, leaderboardPageSize)
	hasTog := grouped && lbAny(pgs, func(g leaderboardGroup) bool { return len(g.Rest) > 0 })
	vStack(t.Space.Rel.Tight, func() {
		tipTrunc(lbT(head, st.FontWeight(600), st.FontSize(t.Type.Section), st.TextColor(t.Color.FgSecondary), lbTnum, lbMin0, lb1Line), head, t.Type.Section, true)
		responsiveHost(func(w float32) {
			lay, anchors := computeLeaderboardTableLayout(w, osCols, hasTog), []scrollGroupAnchor(nil)
			design.ApplyMaterial(lbCol(func() {
				if !lay.compact {
					flexTableHeader(lay.padX, lay.colGap, true, lbPush(append([]flexTableCol{{Title: tr("common.model")}}, lbMetricCols(lay)...), lay.hasToggle, flexTableCol{Width: lay.toggleW, Right: true}))
					cardDivider()
				}
				for _, grp := range pgs {
					if !grouped {
						s.renderLeaderboardRow(grp.Lead, lay, 0, false, nil, nil)
					} else {
						exp, k := lb.expandedGroups[grp.Key], grp.Key
						col := lbCol(func() {
							s.renderLeaderboardRow(grp.Lead, lay, len(grp.Rest), true, &exp, s.lbN(func() { lb.expandedGroups[k] = !lb.expandedGroups[k] }))
							if exp && len(grp.Rest) > 0 {
								lbCol(func() {
									for _, sub := range grp.Rest {
										s.renderLeaderboardRow(sub, lay, 0, false, nil, nil)
									}
								}, fillMin0, st.Gap(0), st.PaddingStart(t.Space.Rel.Section)).Key("lb-grp-rest-" + k)
							}
						}, fillMin0, st.Gap(0)).Key("lb-grp-" + k)
						anchors = lbPush(anchors, withAnchors, scrollGroupAnchor{cmp.Or(lbTrim(grp.Label), grp.Lead.ModelTitle), col})
					}
				}
			}, fillMin0, st.Gap(0), st.Overflow(st.Clip)).Key(listK), design.MaterialCard)
			lk := buildGroupLabelLookupFromParent(anchors)
			emitIf(withAnchors && lk != nil, func() { registerPageGroupLabel(lk) })
		})
	}).Style(lbMin0)
	if total > 1 {
		renderPagerBar(page, total, trf("community.pagination.status", "page", cur+1, "total", total), tr("community.pagination.prev"), tr("community.pagination.next"), t.Control.MD)
	}
}
func (s *viewState) leaderboardPageHeader() pageHeaderSpec {
	if s.isViewingPublicUserFrom("leaderboard") {
		return s.publicUserPageHeader()
	}
	lb := s.ensureLeaderboardInited()
	pel := lb.tab == leaderboardTabPelican
	busy := (pel && lb.pelicanFetching) || ((lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions) && lb.publicFetching)
	onRef := pick(pel, func() { s.loadPelicanSVGs(true, true) }, func() { lb.officialLoaded = false; s.ensureLeaderboardPublicLoaded(true) })
	base := communityPageHeader(tr("community.leaderboard.title"), true, busy, s.lbN(onRef), pick(pel, community.PelicanWebURL(), community.BenchmarksTrackWebURL(lb.filters.Suite, lb.filters.Hardware)))
	origActions := base.actions
	base.actions = func() {
		emitIf(origActions != nil, origActions)
		headerActionDivider()
		headerPrimaryCTAButton(remixicon.SlidersHorizontal, tr("sweep.entry.leaderboard_cta"), "").Key("leaderboard-header-optimize").OnClick(s.lbN(func() { s.openOptimizePage("", "", false) }))
	}
	return base
}
func (s *viewState) leaderboardView() {
	if s.isViewingPublicUserFrom("leaderboard") {
		s.publicUserView()
		return
	}
	lb, prevPel, rel := s.ensureLeaderboardInited(), s.community.leaderboard.tab == leaderboardTabPelican, s.releasePelicanSVGStage
	layoutDataCanvas(func() {
		vStack(lbTok().Space.Rel.Section, func() {
			s.pageUnderlineTabs(bindSettingDraft(lb.tab, func(n int) { emitIf(n != lb.tab, func() { lb.tab, lb.page = n, 0; emitIf(prevPel, rel) }) }), tr("community.leaderboard.tab.official"), tr("community.leaderboard.tab.aggregates"), tr("community.leaderboard.tab.submissions"), tr("community.leaderboard.tab.pelican"))
			pel := lb.tab == leaderboardTabPelican
			emitIf(lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions, func() { s.ensureLeaderboardPublicLoaded(false) })
			emitIf(pel, func() { s.loadPelicanSVGs(true, false) })
			design.TabPanel("leaderboard", lb.tab, lbTok().Space.Rel.Section, pick(pel, s.renderPelicanGallery, func() { s.renderLeaderboardTableTab(lb) }))
		})
	})
}
func computeLeaderboardTableLayout(containerW float32, osOpsCols, hasToggle bool) leaderboardTableLayout {
	t, rem := lbTok(), currentTheme().Rem(1)
	padX, colGap := t.Card.Padding, t.Space.Rel.Tight
	colW := func(m, mult float32) float32 { return max(m, float32(math.Round(float64(rem*mult)))) }
	hdrW, cellW := func(k string) float32 { return tabularSampleWidth(tr(k), t.Type.ShellLabel, 600) }, func(s string) float32 { return tabularSampleWidth(s, t.Type.Caption, 600) + 4 }
	osW, togW := max(colW(88, 7.0), cellW("10/10 · 100%")), float32(0)
	for _, p := range canonicalOSOpsPlatforms {
		osW = max(osW, hdrW(p.LabelKey))
	}
	if hasToggle {
		sm := design.TactileButtonMetricsFor(design.SizeSM)
		tw := func(s string) float32 {
			return float32(math.Ceil(float64(cachedMeasureTextWidth(s, sm.LabelSize, 600, false)))) + tactileButtonHorizontalChrome(lbBGhost, sm) + 2
		}
		togW = max(colW(80, 6.4), tw(trf("community.leaderboard.group.expand", "count", 99)), tw(tr("community.leaderboard.group.collapse")))
	}
	lay := leaderboardTableLayout{osOpsCols: osOpsCols, hasToggle: hasToggle, padX: padX, colGap: colGap, osW: osW, toggleW: togW, passW: max(colW(112, 9.0), max(hdrW("community.leaderboard.col.pass_rate"), cellW("100.0% (120/120)"))), speedW: max(colW(126, 10.0), max(hdrW("community.leaderboard.col.speed"), cellW("152.4 tok/s (148-156)"))), memW: max(colW(78, 6.2), max(hdrW("community.leaderboard.col.memory"), cellW("128.4 GiB"))), latW: max(colW(72, 5.8), max(hdrW("community.leaderboard.col.latency"), cellW("123.45 s")))}
	fixedW, availW := lay.passW+lay.speedW+lay.memW+lay.latW+4*colGap+pick(osOpsCols, 3*(lay.osW+colGap), float32(0))+pick(hasToggle, lay.toggleW+colGap, float32(0)), max(0, pick(containerW > 0, containerW, estimatedContentWidth())-2*padX)
	lay.compact = availW > 0 && availW-fixedW < 230
	return lay
}
func (s *viewState) renderLeaderboardRowIdentity(row leaderboardRow, osOps osOpsBreakdown, osOpsCols bool) {
	t := lbTok()
	ident := resolveModelIdentityFromMeta(row.ModelTitle, row.Publisher, row.ArtifactPublisher, row.BaseModel, row.SourceURL)
	lbRow(func() {
		modelIconBox(resolveRichModelBrandIconHint(ident.Org, row.ModelTitle), 26, t.Radius.SM)
		vGrow(t.Space.Rel.Atomic, func() {
			hWrap(t.Space.Rel.Atomic, func() {
				truncTextMiddle(row.ModelTitle, t.Type.Body, 600, t.Color.FgPrimary, false).Style(st.MaxWidth(st.Percent(100)))
				emitIf(row.Quantization != "", func() { lbMuted1("· " + row.Quantization).Style(lbTnum) })
				lbMuted1("· " + row.Engine + "/" + row.Backend).Style(lbTnum)
				on := row.ReasoningMode == leaderboardReasonOn
				lbMuted1("·")
				lbT(tr(pick(on, "community.leaderboard.reasoning.badge_on", "community.leaderboard.reasoning.badge_off")), st.FontSize(t.Type.Caption), st.FontWeight(500), st.TextColor(pick(on, t.Color.Info.Fg, t.Color.FgTertiary)), lb1Line, lbNoShr)
			})
			emitIf(ident.Org != "" || ident.Derived != nil, func() {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					emitIf(ident.Org != "", func() { secondaryCaption(ident.Org).Style(lb1Line) })
					emitIf(ident.Org != "" && ident.Derived != nil, func() { lbMuted1("·") })
					renderDerivedFromInline(ident.Derived, t.Color.FgSecondary)
				})
			})
			hWrap(t.Space.Rel.Atomic, func() {
				truncTextMiddle(row.HardwareLabel, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(st.MaxWidth(st.Percent(100)))
				lbMuted1("· " + row.Suite + pick(row.BundleVersion != "", "@"+row.BundleVersion, "")).Style(lbTnum)
				if row.SampleCount > 0 {
					lbMuted1("· " + trf("models.catalog.community.samples", "samples", row.SampleCount, "contributors", row.ContributorCount)).Style(lbTnum)
				}
				if row.Submitter != "" {
					lbMuted1("·")
					sizedButton(design.ButtonLink, design.SizeSM, "@"+row.Submitter).Key("lb-submitter-" + row.Key).Style(st.AlignSelf(st.Center)).OnClick(func() { s.openPublicUserProfile(row.Submitter, "leaderboard") })
				} else if row.Date != "" {
					lbMuted1("· " + formatShortISODate(row.Date)).Style(lbTnum)
				}
			})
			emitIf(!osOpsCols && osOps.Any, func() { renderOSOpsInlineStrip(osOps, false) })
			cmdText := formatLaunchConfigCommand(row.LaunchConfig, row.Engine, row.ContextSize)
			chips := launchConfigSummaryChips(row.LaunchConfig, row.ContextSize)
			emitIf(cmdText != "" || row.ArtifactID != "", func() {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					for i, chip := range chips {
						emitIf(i > 0, func() { lbMuted1("·") })
						lbMuted1(chip).Style(lbTnum)
					}
					emitIf(cmdText != "", func() {
						copyBtn := cardGhostIconButton(remixicon.Copy, tr("community.leaderboard.action.copy_cmd")).Key("lb-copy-"+row.Key).Style(st.Width(t.Control.XS), st.Height(t.Control.XS)).OnClick(s.lbN(func() { s.copyUsageText(cmdText) }))
						design.Tooltip(copyBtn, cmdText)
					})
					emitIf(row.ArtifactID != "", func() {
						inlineButton(design.ButtonGhost, tr("community.leaderboard.action.launch")).Key("lb-launch-" + row.Key).OnClick(s.lbN(func() { s.launchFromLeaderboardRow(row) }))
					})
				})
			})
		})
	}, st.Grow(1), lbMin0, st.Align(st.Start), st.Gap(t.Space.Rel.Tight))
}
func (s *viewState) renderLeaderboardRow(row leaderboardRow, lay leaderboardTableLayout, extra int, grouped bool, exp *bool, onToggle func()) {
	t, osOps, m, cols := lbTok(), osOpsBreakdownFromLeaderboardRow(row), lbFmtMetrics(row), lbMetricCols(lay)
	vals, hasT, tLbl := append(append([]string{m[0]}, lbMap(pick(lay.osOpsCols, osOps.Items[:], nil), formatOSOpsMetricCell)...), m[1], m[2], m[3]), grouped && extra > 0 && exp != nil && onToggle != nil, pick(lbPtr(exp), tr("community.leaderboard.group.collapse"), trf("community.leaderboard.group.expand", "count", extra))
	togBtn := func() { inlineButton(lbBGhost, tLbl).Key("lb-toggle-" + row.Key).OnClick(onToggle) }
	tog := func() { emitIf(hasT, togBtn) }
	if lay.compact {
		vStack(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() { s.renderLeaderboardRowIdentity(row, osOps, lay.osOpsCols); tog() }).Style(lbMin0)
			items := make([]factGridItem, len(vals))
			for i, v := range vals {
				items[i] = factGridItem{Label: cols[i].Title, Value: v, Monospace: true, SingleLine: true}
			}
			factGrid(items, factGridOptions{MaxCols: 3, MinColWidth: 110, Gap: t.Space.Rel.Tight})
		}).Key("lb-row-"+row.Key).Style(lbMin0, st.Padding(t.Space.Inset.NestedX, lay.padX), st.Hover(st.Background(t.Color.SurfaceHover)))
	} else {
		fillRow(lay.colGap, func() {
			s.renderLeaderboardRowIdentity(row, osOps, lay.osOpsCols)
			for i, c := range cols {
				lbEndCell(c.Width, func() { lbMetricTxt(vals[i]) })
			}
			emitIf(lay.hasToggle, func() { lbEndCell(lay.toggleW, tog) })
		}).Key("lb-row-"+row.Key).Style(st.Padding(t.Space.Inset.NestedX, lay.padX), st.Hover(st.Background(t.Color.SurfaceHover)))
	}
}
func (s *viewState) renderPelicanGallery() {
	lb, t := s.ensureLeaderboardInited(), lbTok()
	rel, col := t.Space.Rel, t.Color
	s.lbRetryBanner("pelican-fetch-error", "community.pelican.load_failed", lb.pelicanError, func() { s.loadPelicanSVGs(true, true) })
	if lb.pelicanFetching && len(lb.pelicanRows) == 0 {
		renderCommunityLoadingCard("pelican-loading", "community.pelican.loading", 4)
		return
	}
	qSig := bindSignal(&lb.pelicanQuery, false)
	toolbarRow(func() {
		lbSearch("pelican-search", "community.pelican.search_placeholder", &lb.pelicanQuery, 260, nil)
		lbMuted1(pick(lb.pelicanHasTotal && lb.pelicanTotal > 0, trf("community.pelican.count_total", "loaded", len(lb.pelicanRows), "total", lb.pelicanTotal), trf("community.pelican.count", "loaded", len(lb.pelicanRows)))).Style(lbTnum)
	}).Key("pelican-toolbar")
	ui.Dynamic(func() {
		q, filtered := lbLow(qSig.Get()), lb.pelicanRows
		if q != "" {
			filtered = retainSlice(lb.pelicanRows, func(r community.PublicSVGEntry) bool {
				return matchesHandleOrFields(r.SubmitterLogin, q, r.ModelTitle, r.ArtifactID, r.ModelQuantization, r.Engine, r.Backend, r.HardwareLabel, r.HardwareClass, r.CaseID)
			})
		}
		if len(filtered) == 0 {
			communityEmptyCard(remixicon.Layers, tr("community.pelican.empty_title"), tr("community.pelican.empty_desc"), nil)
		} else {
			cTxt, sFg, w6 := tr("community.pelican.click_to_inspect"), st.TextColor(col.FgSecondary), st.FontWeight(600)
			responsiveHost(func(w float32) {
				gridCols(gridColumnsForWidth(pick(w > 0, w, float32(680)), 240, rel.Group, 3), rel.Group).Children(func() {
					for _, item := range filtered {
						mm := resolveLeaderboardModelMeta(lb.metaIdx, item.ArtifactID, item.ModelTitle, item.ModelQuantization, item.ModelPublisher)
						title, quant := mm.Title, mm.Quantization
						ident := resolveModelIdentityFromMeta(mm.Title, mm.Publisher, mm.ArtifactPublisher, mm.BaseModel, mm.SourceURL)
						k, svg := lbFmt("pelican-%d-%s", item.SubmissionID, item.CaseID), lb.cachedPelicanSVG(item)
						design.ApplyMaterial(lbCol(func() {
							ui.Box().Key(k+"-preview").Style(lbFill, st.Height(164), st.Radius(design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.NestedX)), st.Background(design.PaletteFor(false).Background), centerXY, st.Overflow(st.Clip), st.Cursor(st.CursorZoomIn)).Role(ui.RoleButton).Focusable().Label(trf("community.pelican.preview_aria", "model", title)).
								OnClick(s.lbN(func() { cp := item; lb.lightboxItem, lb.lightboxOpen = &cp, true })).Children(func() {
								if svg != nil {
									ui.Box().Style(lbFill, st.Height(st.Fill), st.Padding(t.Space.Inset.ControlY)).Draw(func(p *ui.Painter, r ui.Rect) { p.Image(svg, r, ui.Contain) })
								} else {
									lbCol(func() { svgGlyph(remixicon.Layers, 20, col.FgTertiary); lbMuted1(cTxt) }, st.Align(st.Center), st.Gap(rel.Atomic))
								}
							})
							tFn := func() {
								tipTrunc(capTxt(title, col.FgPrimary, w6, st.Grow(1), lbMin0, lb1Line).TruncateMiddle(), title, t.Type.Caption, false)
							}
							hCenter(rel.Atomic, func() {
								modelIconBox(resolveRichModelBrandIconHint(ident.Org, title), 20, t.Radius.XS)
								tFn()
								lbOpt(quant)
							}).Style(lbFill)
							emitIf(ident.Org != "" || ident.Derived != nil, func() {
								hWrapCenter(rel.Atomic, func() {
									emitIf(ident.Org != "", func() { lbMuted1(ident.Org) })
									emitIf(ident.Org != "" && ident.Derived != nil, func() { lbMuted1("·") })
									renderDerivedFromInline(ident.Derived, col.FgTertiary)
								})
							})
							lbMuted1(lbFmt("%s/%s · %s", item.Engine, item.Backend, resolveHardwareLabel(item.HardwareLabel, item.HardwareClass))).Style(lbMin0).TruncateMiddle()
							hRow(rel.Atomic, func() {
								emitIf(item.SpeedTPS != nil, func() { captionNum(lbFmt("%.1f tok/s", *item.SpeedTPS)).Style(sFg, lb1Line) })
								ui.Spacer()
								sl, onSub := lbTrim(item.SubmitterLogin), func() { s.openPublicUserProfile(item.SubmitterLogin, "leaderboard") }
								lbDo(sl != "", func() { textButton("@" + item.SubmitterLogin).Key(k + "-submitter").OnClick(onSub) }, func() { lbMuted1(formatShortISODate(item.VerifiedAt)).Style(lbTnum) })
							})
						}, fillMin0, st.Gap(rel.Atomic), st.Padding(t.Space.Inset.NestedX)).Key(k), design.MaterialCard)
					}
				})
			}).Key("pelican-grid-host")
		}
	})
	if (lb.pelicanHasTotal && len(lb.pelicanRows) < lb.pelicanTotal) || (!lb.pelicanHasTotal && len(lb.pelicanRows) > 0 && len(lb.pelicanRows)%pelicanPageSize == 0) {
		f, mLbl, onM := lb.pelicanFetching, tr(pick(lb.pelicanFetching, "community.pelican.loading", "community.pelican.load_more")), guardClick(lb.pelicanFetching, s.lbN(func() { s.loadPelicanSVGs(false, false) }))
		lbRow(func() { secondaryActionButton(mLbl, f).Disabled(f).OnClick(onM) }, lbFill, st.Justify(st.Center), st.Padding(t.Space.Inset.ControlY, 0)).Key("pelican-load-more")
	}
}
func (s *viewState) renderPelicanLightboxDialog() {
	lb := &s.community.leaderboard
	if !lb.lightboxOpen || lb.lightboxItem == nil {
		s.releasePelicanSVGStage()
		return
	}
	it, t := *lb.lightboxItem, lbTok()
	rel, ct, fp := t.Space.Rel, t.Type.CardTitle, t.Color.FgPrimary
	title, quant, _ := resolveModelMeta(lb.metaIdx, it.ArtifactID, it.ModelTitle, it.ModelQuantization, "")
	modalW, stageH := lightboxModalBounds(460, 260)
	onClose, copyLbl, onCopy := func() { lb.lightboxOpen, lb.lightboxItem = false, nil; s.releasePelicanSVGStage() }, tr("community.pelican.copy_svg"), func() { s.copyToClipboardKeys(it.SVG, "community.pelican.copied", "community.pelican.copy_failed") }
	dark, stageKey := currentTheme().Dark, it.SVG+pick(currentTheme().Dark, "\x00dark", "\x00light")
	stageReady := func() bool {
		if doc, ok := buildSVGPreviewHTMLWithTheme(it.SVG, svgStageBgCheckerboard, dark); lbTrim(it.SVG) != "" && ok {
			if lb.lightboxStage == nil && !lb.lightboxStageFail {
				var err error
				lb.lightboxStage, err = s.createSVGStage(svgStageBgCheckerboard, dark)
				lb.lightboxStageFail, lb.lightboxStageKey = err != nil, ""
			}
			emitIf(lb.lightboxStage != nil && lb.lightboxStageKey != stageKey, func() { lb.lightboxStage.loadHTML(doc); lb.lightboxStageKey = stageKey })
			return lb.lightboxStage != nil && lb.lightboxStage.native() != nil
		}
		s.releasePelicanSVGStage()
		return false
	}
	hdrBody := func() { truncText(title, ct, 600, fp, false); lbOpt(quant); lbNeut(it.CaseID) }
	s.renderLightboxDialog("pelican-lightbox", title, &lb.lightboxOpen, modalW, onClose, nil, func(func()) { hCenter(rel.Atomic, hdrBody) }, func() {
		ui.Box().Key("pelican-lightbox-stage").Style(lbFill, st.Height(stageH), st.Radius(t.Radius.Control), st.Background(svgStageBackdropColor(svgStageBgCheckerboard, dark)), border1(pick(currentPreferences().HighContrast, t.Color.BorderStrong, t.Color.BorderSubtle)), centerXY, st.Overflow(st.Clip)).Children(func() {
			if stageReady() {
				ui.WebView(lb.lightboxStage.native()).Key("pelican-lightbox-webview").Style(lbFill, st.Height(st.Fill))
			} else if svg := lb.cachedPelicanSVG(it); svg != nil {
				ui.Box().Style(lbFill, st.Height(st.Fill), st.Padding(t.Space.Inset.Surface)).Draw(func(p *ui.Painter, r ui.Rect) { p.Image(svg, r, ui.Contain) })
			} else {
				tertiaryCaption(tr("community.pelican.preview_unavailable"))
			}
		})
		sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, rel.Atomic, func() {
			toolbarRow(func() {
				lbNeut(it.Engine + "/" + it.Backend)
				lbCap1(resolveHardwareLabel(it.HardwareLabel, it.HardwareClass))
				emitIf(it.SpeedTPS != nil, func() { captionNum(lbFmt("%.1f tok/s", *it.SpeedTPS)).Style(lb1Line) })
				emitIf(it.VerifiedAt != "", func() { lbMuted1(formatShortISODate(it.VerifiedAt)).Style(lbTnum) })
				ui.Spacer()
				sl, onS := it.SubmitterLogin, func() { onClose(); s.openPublicUserProfile(it.SubmitterLogin, "leaderboard") }
				emitIf(lbTrim(sl) != "", func() { textButton("@" + sl).Key("pelican-lightbox-submitter").OnClick(onS) })
			})
		}).Key("pelican-lightbox-meta")
	}, func() { leadingIconButton(lbBSec, remixicon.Copy, copyLbl).OnClick(onCopy) })
}
func (s *viewState) openPublicUserProfile(login, ret string) {
	if trimmed := lbTrim(login); trimmed != "" {
		ret, pu := cmp.Or(ret, canonicalPageID(s.selected)), &s.community.publicUser
		emitIf(!strings.EqualFold(pu.login, trimmed), func() { *pu = publicUserUIState{reqGen: pu.reqGen + 1} })
		pu.login, pu.returnPage = trimmed, ret
		emitIf(canonicalPageID(s.selected) != ret, func() { s.navigateTo(ret, "") })
		s.pageScroll().ScrollTo(0, 0, ui.Animation{})
		s.ensurePublicUserLoaded(false)
		s.notify()
	}
}
func (s *viewState) clearPublicUserState() {
	pu := &s.community.publicUser
	pu.reqGen, pu.login, pu.returnPage, pu.loading, pu.loadErr = pu.reqGen+1, "", "", false, ""
}
func (s *viewState) ensurePublicUserLoaded(force bool) {
	pu, login := &s.community.publicUser, lbTrim(s.community.publicUser.login)
	if login == "" || pu.loading || (strings.EqualFold(pu.loadedLogin, login) && !force) || s.communityNetworkDisabled() {
		emitIf(login != "" && !pu.loading && s.communityNetworkDisabled(), func() { pu.loadedLogin = login })
		return
	}
	pu.reqGen, pu.loading, pu.loadErr = pu.reqGen+1, true, ""
	gen, ctx := pu.reqGen, s.bgCtx()
	go func() {
		p, subs, pe, se := (*community.PublicUserProfile)(nil), []community.PublicSubmission(nil), error(nil), error(nil)
		lbParallel(func() { p, pe = community.FetchPublicUserProfile(ctx, login, nil) }, func() { subs, se = community.FetchPublicUserSubmissions(ctx, login, nil) })
		s.updateViewIfActive(func() {
			if cur := &s.community.publicUser; cur.reqGen == gen && strings.EqualFold(cur.login, login) {
				cur.loading, cur.loadedLogin = false, login
				err := cmp.Or(pe, se)
				lbDo(err != nil, func() { cur.loadErr = communityErrorKey(err) }, func() { cur.loadErr, cur.profile, cur.submissions = "", p, subs })
			}
		})
	}()
}
func (s *viewState) publicUserBackAction(page string) (string, func()) {
	if !s.isViewingPublicUserFrom(page) {
		return "", nil
	}
	return tr(pick(page == "space", "community.public_user.back_space", "community.public_user.back_leaderboard")), s.lbN(func() { s.clearPublicUserState(); s.pageScroll().ScrollTo(0, 0, ui.Animation{}) })
}
func (s *viewState) publicUserPageHeader() pageHeaderSpec {
	pu := &s.community.publicUser
	return communityPageHeader("@"+lbTrim(pu.login), true, pu.loading, s.lbN(func() { s.ensurePublicUserLoaded(true) }), community.PublicUserWebURL(pu.login))
}
func (s *viewState) publicUserView() {
	pu := &s.community.publicUser
	s.ensurePublicUserLoaded(false)
	layoutDataCanvas(func() {
		vStack(lbTok().Space.Rel.Section, func() {
			s.lbRetryBanner("public-user-error", "community.public_user.load_failed", pu.loadErr, func() { s.ensurePublicUserLoaded(true) })
			if pu.profile == nil && len(pu.submissions) == 0 && (pu.loading || pu.loadErr == "") {
				nfT, nfD := tr("community.public_user.not_found_title"), trf("community.public_user.not_found_desc", "login", pu.login)
				lbDo(pu.loading, func() { renderCommunityLoadingCard("public-user-loading", "community.public_user.loading", 3) }, func() { communityEmptyCard(remixicon.Globe, nfT, nfD, nil) })
				return
			}
			p, lb := lbPtr(pu.profile), s.ensureLeaderboardInited()
			name, bio, avURL, joined := cmp.Or(lbTrim(p.DisplayName), pu.login), lbTrim(p.Bio), lbTrim(p.AvatarURL), formatShortISODate(p.CreatedAt)
			jLbl, sbLbl := trf("community.public_user.joined", "date", joined), trf("community.public_user.submissions_badge", "count", len(pu.submissions))
			s.renderCommunityProfileCard("public-user-profile-card", "public-user-avatar", avURL, pu.login, name, bio, "", func() { emitIf(joined != "—", func() { lbMuted1("· " + jLbl).Style(lbTnum) }) }, func() { lbNeut(sbLbl) }, nil)
			hw, ph := buildHardwareIndex(lb.officialRows, pu.submissions, lb.aggregates), "community.public_user.search_placeholder"
			rows := lbMap(pu.submissions, func(sub community.PublicSubmission) leaderboardRow {
				return submissionToLeaderboardRow(sub, lb.metaIdx, hw, true)
			})
			qSig := bindSignal(&pu.query, false, func(string) { pu.page = 0 })
			hRow(lbTok().Space.Rel.Tight, func() { lbSearch("public-user-search", ph, &pu.query, 260, &pu.page) }).Key("public-user-search-bar")
			ui.Dynamic(func() {
				if flt := filterLeaderboardRows(rows, leaderboardFilters{Query: qSig.Get(), Reasoning: leaderboardReasonAll}); len(flt) == 0 {
					communityEmptyCard(remixicon.FileText, tr("community.public_user.empty_subs_title"), tr("community.public_user.empty_subs_desc"), nil)
				} else {
					s.renderLeaderboardResultsCard("public-user-sub-list", trf("community.public_user.submissions_heading", "count", len(flt)), groupLeaderboardRows(flt, leaderboardGroupNone), &pu.page, false, false, false)
				}
			})
		})
	})
}
