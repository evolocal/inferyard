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

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	leaderboardTabOfficial, leaderboardTabAggregates, leaderboardTabSubmissions, leaderboardTabPelican = 0, 1, 2, 3
	leaderboardSortPassRate, leaderboardSortOSWindows, leaderboardSortOSLinux, leaderboardSortOSMacOS  = "pass_rate", "os_windows", "os_linux", "os_macos"
	leaderboardSortSpeed, leaderboardSortMemory, leaderboardSortLatency, leaderboardSortDate           = "speed", "memory", "latency", "date"
	leaderboardGroupAuto, leaderboardGroupModel, leaderboardGroupHardware, leaderboardGroupEngine      = "auto", "model", "hardware", "engine"
	leaderboardGroupQuant, leaderboardGroupNone                                                        = "quant", "none"
	leaderboardReasonAll, leaderboardReasonOn, leaderboardReasonOff                                    = "all", "on", "off"
	leaderboardPageSize, pelicanPageSize                                                               = 20, 24
)

type (
	leaderboardArtifactMeta struct{ Title, Quantization, Publisher string }
	leaderboardRow          struct {
		Key, ArtifactID, ModelTitle, Quantization, Publisher string
		HardwareKey, HardwareLabel, Engine, Backend          string
		Suite, BundleVersion, ReasoningMode, SpeedMetric     string
		SpeedRange, Date, Submitter                          string
		PassRate, SpeedTPS, LatencyP50Ms                     *float64
		Passed, Total                                        *int
		PeakMemBytes, PeakGPUMemBytes, ContextSize           *int64
		CategoryScores                                       map[string]catalog.CategoryScore
		MedianCategoryPassRates                              map[string]float64
		SampleCount, ContributorCount                        int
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
	leaderboardFilterOptions struct {
		Hardwares, Engines, Quants, Suites []string
		HWLabels                           map[string]string
	}
	hardwareIndex          struct{ aliasToCanonical, labels map[string]string }
	leaderboardTableLayout struct {
		compact, osOpsCols, hasToggle                         bool
		padX, colGap, passW, osW, speedW, memW, latW, toggleW float32
	}
	leaderboardUIState struct {
		tab, page, aggregateTotal, submissionTotal, pelicanTotal                                                                   int
		filters                                                                                                                    leaderboardFilters
		filtersInited, officialLoaded, publicLoaded, publicFetching, pelicanLoaded, pelicanFetching, pelicanHasTotal, lightboxOpen bool
		lightboxStageFail                                                                                                          bool
		publicError, pelicanError, pelicanQuery, lightboxStageKey                                                                  string
		expandedGroups                                                                                                             map[string]bool
		officialRows                                                                                                               []leaderboardRow
		metaIdx                                                                                                                    map[string]leaderboardArtifactMeta
		aggregates                                                                                                                 []community.AggregateEntry
		submissions                                                                                                                []community.PublicSubmission
		pelicanRows                                                                                                                []community.PublicSVGEntry
		pelicanSVGCache                                                                                                            map[string]*ui.SVG
		lightboxItem                                                                                                               *community.PublicSVGEntry
		lightboxStage                                                                                                              svgStageView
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

func goAsync[T any](s *viewState, fetch func(context.Context) (T, error), apply func(T, error)) {
	ctx := s.bgCtx()
	go func() { v, err := fetch(ctx); s.updateViewIfActive(func() { apply(v, err) }) }()
}
func (s *viewState) dispatchUI(work func() func()) {
	if s.win == nil && s.updateWindow == nil {
		if apply := work(); apply != nil {
			apply()
			s.notify()
		}
		return
	}
	go func() {
		if apply := work(); apply != nil {
			s.updateViewIfActive(apply)
		}
	}()
}
func runParallel(fns ...func()) {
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
	return strings.TrimSpace(f.Query) != "" || f.Hardware != "" || f.Engine != "" || f.Quant != "" || f.Suite != "" || (f.Reasoning != "" && f.Reasoning != leaderboardReasonAll)
}
func resolveHardwareLabel(rawLabel, hwClass string) string {
	return cmp.Or(strings.TrimSpace(rawLabel), formatHardwareFallback(hwClass))
}
func resolveModelMeta(metaIdx map[string]leaderboardArtifactMeta, artifactID, fbTitle, fbQuant, fbPub string) (string, string, string) {
	m := metaIdx[artifactID]
	return cmp.Or(strings.TrimSpace(m.Title), strings.TrimSpace(fbTitle), artifactID), cmp.Or(strings.TrimSpace(m.Quantization), strings.TrimSpace(fbQuant)), cmp.Or(strings.TrimSpace(m.Publisher), strings.TrimSpace(fbPub))
}
func trSelectOpts(pairs ...string) []richSelectOption[string] {
	out := make([]richSelectOption[string], 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, richSelectOption[string]{Value: pairs[i], Label: tr(pairs[i+1])})
	}
	return out
}
func trNativeOpts(disabled bool, pairs ...string) []design.NativeSelectOption[string] {
	out := make([]design.NativeSelectOption[string], 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, design.NativeSelectOption[string]{Value: pairs[i], Label: tr(pairs[i+1]), Disabled: disabled})
	}
	return out
}
func lightboxModalBounds(maxStageH, yPad float32) (float32, float32) {
	ws := currentWindowSize()
	return min(float32(920), max(float32(360), ws.Width-64)), min(maxStageH, max(float32(240), ws.Height-yPad))
}
func (s *viewState) enterCommunityPage(page string, setup func()) {
	enter := func() {
		setup()
		s.clearPublicUserState()
		s.navigateToNow(page, "")
		s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	}
	if !s.guardLeaveSettings(page, enter) {
		enter()
	}
}

func loadOfficialLeaderboardData() ([]leaderboardRow, map[string]leaderboardArtifactMeta) {
	doc, evMap := core.BundledCatalogData()
	metaIdx, trim := map[string]leaderboardArtifactMeta{}, strings.TrimSpace
	if doc != nil {
		for _, m := range doc.Models {
			for _, a := range m.Artifacts {
				if trim(a.ID) != "" {
					metaIdx[a.ID] = leaderboardArtifactMeta{trim(m.Title), trim(a.Quantization), cmp.Or(trim(m.Publisher), trim(a.Publisher))}
				}
			}
		}
	}
	var rows []leaderboardRow
	for artifactID, list := range evMap {
		title, quant, pub := resolveModelMeta(metaIdx, artifactID, "", "", "")
		for idx, item := range list {
			suite := cmp.Or(trim(item.Suite), "zh-core")
			if !catalog.IsValidEvidenceEntry(item) || suite == community.SVGSuite {
				continue
			}
			backend, engine, reason, passRate := cmp.Or(trim(strings.Join(item.Backends, ", ")), "unknown"), cmp.Or(trim(item.Engine), "unknown"), pick(strings.EqualFold(trim(item.ReasoningMode), "on"), leaderboardReasonOn, leaderboardReasonOff), item.PassRate
			if passRate == nil && item.Passed != nil && item.Total != nil && *item.Total > 0 {
				v := float64(*item.Passed) / float64(*item.Total)
				passRate = &v
			}
			hwLabel := cmp.Or(trim(item.HardwareLabel), "Unknown Hardware")
			rows = append(rows, leaderboardRow{
				Key: fmt.Sprintf("official:%s|%d|%s|%s|%s", artifactID, idx, engine, backend, reason), ArtifactID: artifactID, ModelTitle: title, Quantization: quant, Publisher: pub,
				HardwareKey: community.NormalizeHardwareClass(hwLabel), HardwareLabel: hwLabel, Engine: engine, Backend: backend, Suite: suite, BundleVersion: trim(item.BundleVersion),
				ReasoningMode: reason, PassRate: passRate, Passed: item.Passed, Total: item.Total, CategoryScores: item.CategoryScores, SpeedTPS: item.SpeedTPS,
				SpeedMetric: pick(item.SpeedMetric != nil && *item.SpeedMetric == "output_tps", "output_tps", "decode_tps"), PeakMemBytes: item.PeakMemBytes, PeakGPUMemBytes: item.PeakGPUMemBytes,
				LatencyP50Ms: item.LatencyP50Ms, ContextSize: item.ContextSize, Date: trim(item.MeasuredAt),
			})
		}
	}
	return rows, metaIdx
}

func formatHardwareFallback(hwClass string) string {
	var out []string
	for _, p := range strings.Split(strings.TrimSpace(hwClass), "-") {
		if p == "" {
			continue
		}
		if u := strings.ToUpper(p); slices.Contains([]string{"RTX", "GTX", "RX", "CPU", "GPU", "GB", "G"}, u) || strings.HasSuffix(u, "GB") || (len(p) == 2 && (p[0] == 'm' || p[0] == 'M') && unicode.IsDigit(rune(p[1]))) {
			out = append(out, u)
		} else {
			r := []rune(p)
			r[0] = unicode.ToUpper(r[0])
			out = append(out, string(r))
		}
	}
	return cmp.Or(strings.Join(out, " "), hwClass)
}

func buildHardwareIndex(official []leaderboardRow, subs []community.PublicSubmission, aggs []community.AggregateEntry) hardwareIndex {
	idx := hardwareIndex{aliasToCanonical: map[string]string{}, labels: map[string]string{}}
	setLbl := func(k, l string) {
		if k != "" && idx.labels[k] == "" {
			idx.labels[k] = l
		}
	}
	for _, r := range official {
		setLbl(r.HardwareKey, r.HardwareLabel)
	}
	for _, sub := range subs {
		if src := cmp.Or(strings.TrimSpace(sub.HardwareLabel), strings.TrimSpace(sub.HardwareClass)); src != "" {
			c := community.NormalizeHardwareClass(src)
			if sub.HardwareClass != "" {
				idx.aliasToCanonical[sub.HardwareClass], idx.aliasToCanonical[community.NormalizeHardwareClass(sub.HardwareClass)] = c, c
			}
			setLbl(c, resolveHardwareLabel(sub.HardwareLabel, sub.HardwareClass))
		}
	}
	for _, agg := range aggs {
		if strings.TrimSpace(agg.HardwareClass) != "" {
			setLbl(idx.resolve(agg.HardwareClass), formatHardwareFallback(agg.HardwareClass))
		}
	}
	return idx
}

func (h hardwareIndex) resolve(raw string) string {
	return cmp.Or(h.aliasToCanonical[raw], h.aliasToCanonical[community.NormalizeHardwareClass(raw)], community.NormalizeHardwareClass(raw))
}
func (h hardwareIndex) label(key string) string {
	return cmp.Or(h.labels[key], formatHardwareFallback(key))
}

func aggregateToLeaderboardRow(agg community.AggregateEntry, metaIdx map[string]leaderboardArtifactMeta, hw hardwareIndex) leaderboardRow {
	title, quant, pub := resolveModelMeta(metaIdx, agg.ArtifactID, "", "", "")
	hwKey, reason, speedRange := hw.resolve(agg.HardwareClass), pick(strings.EqualFold(agg.ReasoningMode, "on"), leaderboardReasonOn, leaderboardReasonOff), ""
	if agg.SampleCount > 1 && agg.P25TPS != nil && agg.P75TPS != nil {
		speedRange = fmt.Sprintf("%.0f-%.0f", *agg.P25TPS, *agg.P75TPS)
	}
	return leaderboardRow{
		Key: fmt.Sprintf("agg|%s|%s|%s|%s|%s|%s|%s", agg.ArtifactID, agg.HardwareClass, agg.Engine, agg.Backend, agg.Suite, agg.BundleVersion, reason), ArtifactID: agg.ArtifactID,
		ModelTitle: title, Quantization: quant, Publisher: pub, HardwareKey: hwKey, HardwareLabel: hw.label(hwKey), Engine: agg.Engine, Backend: agg.Backend, Suite: agg.Suite,
		BundleVersion: agg.BundleVersion, ReasoningMode: reason, PassRate: agg.MedianPassRate, MedianCategoryPassRates: agg.MedianCategoryPassRates, SpeedTPS: agg.MedianTPS,
		SpeedMetric: agg.SpeedMetric, SpeedRange: speedRange, PeakMemBytes: agg.MedianPeakMemBytes, PeakGPUMemBytes: agg.MedianPeakGPUMemBytes, LatencyP50Ms: agg.MedianLatencyP50Ms,
		Date: agg.UpdatedAt, SampleCount: agg.SampleCount, ContributorCount: agg.ContributorCount,
	}
}
func submissionToLeaderboardRow(sub community.PublicSubmission, metaIdx map[string]leaderboardArtifactMeta, hw hardwareIndex) leaderboardRow {
	title, quant, pub := resolveModelMeta(metaIdx, sub.ArtifactID, sub.ModelTitle, sub.ModelQuantization, sub.ModelPublisher)
	hwKey := hw.resolve(cmp.Or(strings.TrimSpace(sub.HardwareLabel), sub.HardwareClass))
	return leaderboardRow{
		Key: fmt.Sprintf("sub:%d", sub.ID), ArtifactID: sub.ArtifactID, ModelTitle: title, Quantization: quant, Publisher: pub, HardwareKey: hwKey,
		HardwareLabel: cmp.Or(strings.TrimSpace(sub.HardwareLabel), hw.label(hwKey)), Engine: sub.Engine, Backend: sub.Backend, Suite: sub.Suite, BundleVersion: sub.BundleVersion,
		ReasoningMode: pick(strings.EqualFold(sub.ReasoningMode, "on"), leaderboardReasonOn, leaderboardReasonOff), PassRate: sub.PassRate, Passed: sub.Passed, Total: sub.Total,
		CategoryScores: sub.CategoryScores, SpeedTPS: sub.SpeedTPS, SpeedMetric: sub.SpeedMetric, PeakMemBytes: sub.PeakMemBytes, PeakGPUMemBytes: sub.PeakGPUMemBytes,
		LatencyP50Ms: sub.LatencyP50Ms, ContextSize: sub.ContextSize, Date: cmp.Or(strings.TrimSpace(sub.VerifiedAt), strings.TrimSpace(sub.CreatedAt)), Submitter: strings.TrimSpace(sub.SubmitterLogin),
	}
}
func matchesHandleOrFields(login, q string, fields ...string) bool {
	if s := strings.ToLower(strings.TrimSpace(login)); s != "" && (strings.Contains(s, q) || strings.Contains("@"+s, q)) {
		return true
	}
	return slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(strings.ToLower(f), q) })
}
func filterLeaderboardRows(rows []leaderboardRow, f leaderboardFilters) []leaderboardRow {
	q, out := strings.ToLower(strings.TrimSpace(f.Query)), make([]leaderboardRow, 0, len(rows))
	for _, r := range rows {
		if (f.Reasoning != "" && f.Reasoning != leaderboardReasonAll && r.ReasoningMode != f.Reasoning) || (f.Hardware != "" && r.HardwareKey != f.Hardware) ||
			(f.Engine != "" && r.Engine != f.Engine) || (f.Quant != "" && r.Quantization != f.Quant) || (f.Suite != "" && r.Suite != f.Suite) ||
			(q != "" && !matchesHandleOrFields(r.Submitter, q, r.ModelTitle, r.ArtifactID, r.Quantization, r.Publisher, r.HardwareLabel, r.HardwareKey, r.Engine, r.Backend, r.Suite)) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func effectiveMemBytes(r leaderboardRow) int64 {
	if r.PeakGPUMemBytes != nil && *r.PeakGPUMemBytes > 0 {
		return *r.PeakGPUMemBytes
	}
	if r.PeakMemBytes != nil && *r.PeakMemBytes > 0 {
		return *r.PeakMemBytes
	}
	return 0
}
func sortLeaderboardRows(rows []leaderboardRow, sortKey string, asc bool) []leaderboardRow {
	cmpF := func(a, b *float64, asc bool) int {
		if a == nil || b == nil {
			return pick(a == nil && b == nil, 0, pick(a == nil, 1, -1))
		}
		if d := *a - *b; math.Abs(d) >= 1e-9 {
			return pick(asc == (d < 0), -1, 1)
		}
		return 0
	}
	numOf := func(r leaderboardRow) *float64 {
		switch sortKey {
		case leaderboardSortOSWindows, leaderboardSortOSLinux, leaderboardSortOSMacOS:
			return osOpsPassRateFor(r, sortKey)
		case leaderboardSortSpeed:
			return r.SpeedTPS
		case leaderboardSortMemory:
			if m := effectiveMemBytes(r); m > 0 {
				v := float64(m)
				return &v
			}
			return nil
		case leaderboardSortLatency:
			return r.LatencyP50Ms
		default:
			return r.PassRate
		}
	}
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b leaderboardRow) int {
		return cmp.Or(pick(sortKey == leaderboardSortDate, pick(asc, strings.Compare(a.Date, b.Date), strings.Compare(b.Date, a.Date)), cmpF(numOf(a), numOf(b), asc)), cmpF(a.SpeedTPS, b.SpeedTPS, false), strings.Compare(a.Key, b.Key))
	})
	return out
}

func groupLeaderboardRows(rows []leaderboardRow, groupBy string) []leaderboardGroup {
	if groupBy == leaderboardGroupNone {
		groups := make([]leaderboardGroup, len(rows))
		for i, r := range rows {
			groups[i] = leaderboardGroup{Key: r.Key, Lead: r}
		}
		return groups
	}
	idx, groups := map[string]int{}, []leaderboardGroup(nil)
	for _, r := range rows {
		key, lbl := r.ModelTitle, r.ModelTitle
		switch groupBy {
		case leaderboardGroupHardware:
			key, lbl = r.HardwareKey, r.HardwareLabel
		case leaderboardGroupEngine:
			key, lbl = r.Engine, r.Engine
		case leaderboardGroupQuant:
			key, lbl = cmp.Or(r.Quantization, "unknown"), cmp.Or(r.Quantization, "—")
		}
		if pos, ok := idx[key]; ok {
			groups[pos].Rest = append(groups[pos].Rest, r)
		} else {
			idx[key], groups = len(groups), append(groups, leaderboardGroup{Key: key, Label: lbl, Lead: r})
		}
	}
	return groups
}

func formatLeaderboardPassRate(r leaderboardRow) string {
	if r.PassRate == nil {
		return "—"
	}
	if r.Passed != nil && r.Total != nil && *r.Total > 0 {
		return fmt.Sprintf("%.1f%% (%d/%d)", *r.PassRate*100, *r.Passed, *r.Total)
	}
	return fmt.Sprintf("%.1f%%", *r.PassRate*100)
}
func formatLeaderboardSpeed(r leaderboardRow) string {
	if r.SpeedTPS == nil {
		return "—"
	}
	return fmt.Sprintf("%.1f tok/s", *r.SpeedTPS) + pick(r.SpeedRange != "", " ("+r.SpeedRange+")", "")
}
func formatLeaderboardMem(r leaderboardRow) string {
	if mem := effectiveMemBytes(r); mem > 0 {
		gib := float64(mem) / (1024 * 1024 * 1024)
		return fmt.Sprintf(pick(gib >= 10, "%.1f GiB", "%.2f GiB"), gib)
	}
	return "—"
}
func formatLeaderboardLatency(r leaderboardRow) string {
	if r.LatencyP50Ms == nil || *r.LatencyP50Ms <= 0 {
		return "—"
	}
	return pick(*r.LatencyP50Ms >= 1000, fmt.Sprintf("%.2f s", *r.LatencyP50Ms/1000), fmt.Sprintf("%.0f ms", *r.LatencyP50Ms))
}
func formatShortISODate(raw string) string {
	s := strings.TrimSpace(raw)
	return pick(len(s) >= 10, s[:min(len(s), 10)], cmp.Or(s, "—"))
}

// --- Leaderboard & Pelican State ---

func (s *viewState) communityNetworkDisabled() bool {
	envURL := strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_URL"))
	return envURL == "off" || envURL == "disabled" || (s.win == nil && envURL == "")
}
func (s *viewState) ensureLeaderboardInited() *leaderboardUIState {
	lb := &s.community.leaderboard
	if !lb.filtersInited {
		lb.filters, lb.filtersInited = defaultLeaderboardFilters(), true
	}
	if lb.expandedGroups == nil {
		lb.expandedGroups, lb.pelicanSVGCache = map[string]bool{}, map[string]*ui.SVG{}
	}
	if !lb.officialLoaded {
		lb.officialRows, lb.metaIdx = loadOfficialLeaderboardData()
		lb.officialLoaded = true
	}
	return lb
}
func (s *viewState) openLeaderboardForArtifact(artifactID string) {
	s.enterCommunityPage("leaderboard", func() {
		lb := s.ensureLeaderboardInited()
		lb.tab, lb.filters, lb.page = leaderboardTabAggregates, defaultLeaderboardFilters(), 0
		lb.filters.Query = strings.TrimSpace(artifactID)
		s.ensureLeaderboardPublicLoaded(false)
	})
}
func (s *viewState) ensureLeaderboardPublicLoaded(force bool) {
	lb := s.ensureLeaderboardInited()
	if lb.publicFetching || (lb.publicLoaded && !force) {
		return
	}
	if !lb.publicLoaded && len(lb.aggregates) == 0 {
		lb.aggregates = community.LoadCachedPublicBenchmarksAggregates()
	}
	if s.communityNetworkDisabled() {
		lb.publicLoaded = true
		return
	}
	lb.publicFetching, lb.publicError = true, ""
	goAsync(s, func(ctx context.Context) (community.PublicBenchmarksResult, error) {
		return community.FetchPublicBenchmarks(ctx, nil)
	}, func(res community.PublicBenchmarksResult, err error) {
		cur := s.ensureLeaderboardInited()
		cur.publicFetching, cur.publicLoaded = false, true
		if err != nil {
			cur.publicError = err.Error()
			return
		}
		cur.publicError, cur.aggregates, cur.submissions, cur.aggregateTotal, cur.submissionTotal = "", res.Aggregates, res.Submissions, res.AggregateTotal, res.SubmissionTotal
		s.community.aggregates, s.community.aggregatesLoaded, s.community.aggregatesFetched = res.Aggregates, true, true
	})
}
func (s *viewState) loadPelicanSVGs(reset, force bool) {
	lb := s.ensureLeaderboardInited()
	if lb.pelicanFetching || (reset && lb.pelicanLoaded && !force) {
		return
	}
	if s.communityNetworkDisabled() {
		lb.pelicanLoaded = true
		return
	}
	from := pick(reset, 0, len(lb.pelicanRows))
	lb.pelicanFetching, lb.pelicanError = true, ""
	goAsync(s, func(ctx context.Context) (community.PublicSVGPageResult, error) {
		return community.FetchPublicBenchmarkSVGs(ctx, from, from+pelicanPageSize-1, nil)
	}, func(res community.PublicSVGPageResult, err error) {
		cur := s.ensureLeaderboardInited()
		cur.pelicanFetching, cur.pelicanLoaded = false, true
		if err != nil {
			cur.pelicanError = err.Error()
			return
		}
		cur.pelicanError = ""
		if reset {
			cur.pelicanRows, cur.pelicanSVGCache = res.Rows, map[string]*ui.SVG{}
		} else {
			cur.pelicanRows = append(cur.pelicanRows, res.Rows...)
		}
		if res.HasTotal {
			cur.pelicanTotal, cur.pelicanHasTotal = res.Total, true
		}
	})
}
func (s *viewState) releasePelicanSVGStage() {
	if lb := &s.community.leaderboard; lb.lightboxStage != nil {
		lb.lightboxStage.destroy()
		lb.lightboxStage = nil
	}
	s.community.leaderboard.lightboxStageKey, s.community.leaderboard.lightboxStageFail = "", false
}
func (s *viewState) ensurePelicanLightboxStage(svg string) bool {
	lb := s.ensureLeaderboardInited()
	doc, ok := buildSVGPreviewHTML(svg)
	if strings.TrimSpace(svg) == "" || !ok {
		s.releasePelicanSVGStage()
		return false
	}
	if lb.lightboxStage == nil {
		if lb.lightboxStageFail {
			return false
		}
		stage, err := s.createSVGStage()
		if err != nil {
			lb.lightboxStageFail = true
			return false
		}
		lb.lightboxStage, lb.lightboxStageKey = stage, ""
	}
	if lb.lightboxStageKey != svg {
		lb.lightboxStage.loadHTML(doc)
		lb.lightboxStageKey = svg
	}
	return true
}
func (lb *leaderboardUIState) cachedPelicanSVG(entry community.PublicSVGEntry) *ui.SVG {
	key := fmt.Sprintf("%d:%s", entry.SubmissionID, entry.CaseID)
	if parsed, exists := lb.pelicanSVGCache[key]; exists {
		return parsed
	}
	var parsed *ui.SVG
	if normalized, ok := ensureSVGNamespace(entry.SVG); ok {
		func() {
			defer func() { _ = recover() }()
			if svg, err := ui.ParseSVG([]byte(normalized)); err == nil {
				parsed = svg
			}
		}()
	}
	setMap(&lb.pelicanSVGCache, key, parsed)
	return parsed
}
func (s *viewState) leaderboardScrollKey() string {
	return pick(s.isViewingPublicUserFrom("leaderboard"), "leaderboard/user", fmt.Sprintf("leaderboard/%d", s.community.leaderboard.tab))
}
func (s *viewState) isViewingPublicUserFrom(page string) bool {
	return strings.TrimSpace(s.community.publicUser.login) != "" && s.community.publicUser.returnPage == page
}

// --- Shared Community UI Primitives ---

func optBadge(text string, kind design.StateKind) {
	if text != "" {
		smBadge(text, kind, badgeSoft)
	}
}
func endActionsRow(fn func()) {
	ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Gap(design.TokensOf().Space.Rel.Atomic)).Children(fn)
}
func renderCommunityCardList(key string, fn func()) ui.Element {
	return design.ApplyMaterial(ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), design.MaterialCard).Children(fn)
}
func renderDividedCardList[T any](key string, items []T, fn func(int, T)) {
	renderCommunityCardList(key, func() {
		for i, item := range items {
			if i > 0 {
				cardDivider()
			}
			fn(i, item)
		}
	})
}
func renderCommunityRetryBanner(key, msg string, onRetry func()) {
	noticeBanner(noticeBannerOptions{Key: key, Kind: design.StateDanger, Size: bannerCompact, Message: msg, Actions: func() { inlineButton(design.ButtonSecondary, tr("common.retry")).OnClick(onRetry) }})
}
func communityEmptyCard(icon func() *ui.SVG, title, desc string, action func()) {
	emptyState(emptyStateOptions{Icon: icon, Title: title, Description: desc, Surface: emptyCard, Action: action})
}
func (s *viewState) renderCommunitySignInButton(secondary bool, labelKey string, withNotify bool) {
	lbl := tr(pick(s.community.signingIn, "settings.community.signing_in", labelKey))
	btn := pick(secondary, secondaryActionButton, primaryActionButton)(lbl, s.community.signingIn)
	btn.Disabled(s.community.signingIn).OnClick(guardClick(s.community.signingIn, func() {
		s.startCommunityGitHubSignIn()
		if withNotify {
			s.notify()
		}
	}))
}
func renderCommunityLoadingCard(key, labelKey string, lines int) {
	t, lbl := design.TokensOf(), tr(labelKey)
	sunkenColumn(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() {
		hCenter(t.Space.Rel.Tight, func() { design.DotLoader(dots.PatternOrbit, 16, t.Color.Accent, lbl); secondaryCaption(lbl) })
		design.Skeleton(design.SkeletonOptions{Lines: lines, Label: lbl})
	}).Key(key)
}
func communityPageHeader(title string, showRefresh, busy bool, onRefresh func(), webURL string) pageHeaderSpec {
	c := ui.Current()
	return pageHeaderSpec{title: title, actions: func() {
		if showRefresh {
			headerRefreshIconButton(tr("community.action.refresh"), busy).OnClick(guardClick(busy, onRefresh))
		}
		headerPlainIconButton(remixicon.ExternalLink, tr("community.action.open_in_browser")).OnClick(func() { c.OpenURLThen(webURL, nil) })
	}}
}
func (s *viewState) renderLightboxDialog(key, title string, open *bool, modalW float32, onClose func(), onPanel func(ui.Element), header func(func()), body, rightFooter func()) {
	openSig := bindSignal(open, true, func(isOpen bool) {
		if !isOpen {
			onClose()
		}
	})
	closeFn := func() { openSig.Set(false); onClose(); s.notify() }
	studioDialogSig(openSig, design.DialogOptions{Label: title}, modalW, func(panel ui.Element) {
		panel.Key(key + "-dialog")
		if onPanel != nil {
			onPanel(panel)
		}
		design.DialogScrollScaffold(key+"-scroll", func() { header(closeFn) }, body, func() {
			outlineButton(tr("common.close")).Key(key + "-close").OnClick(closeFn)
			ui.Spacer()
			if rightFooter != nil {
				rightFooter()
			}
		})
	})
}

func (s *viewState) renderCommunityProfileCard(cardKey, avatarKey, avatarURL, login, displayName, bio, emptyBioText string, titleExtra, trailing, below func()) {
	t := design.TokensOf()
	cardColumn(t.Space.Rel.Tight, func() {
		hWrap(t.Space.Rel.Section, func() {
			s.renderLargeAvatar(avatarKey, avatarURL, login, 44)
			ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					ui.Text(displayName).Style(style.FontSize(t.Type.CardTitle), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
					secondaryCaption("@" + login).Style(style.SingleLine(true))
					if titleExtra != nil {
						titleExtra()
					}
				})
				if bio != "" {
					prettyText(bio).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				} else if emptyBioText != "" {
					tertiaryCaption(emptyBioText)
				}
			})
			if trailing != nil {
				trailing()
			}
		})
		if below != nil {
			below()
		}
	}).Key(cardKey)
}

func (s *viewState) renderLeaderboardResultsCard(listKey, headingText string, groups []leaderboardGroup, page *int, osOpsCols, grouped, withAnchors bool) {
	t, lb := design.TokensOf(), &s.community.leaderboard
	pageGroups, curPage, totalPages := paginateSlice(groups, page, leaderboardPageSize)
	hasToggle := grouped && slices.ContainsFunc(pageGroups, func(g leaderboardGroup) bool { return len(g.Rest) > 0 })
	vStack(t.Space.Rel.Tight, func() {
		design.TooltipIfTruncated(ui.Text(headingText).Style(style.FontWeight(600), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true)), headingText, headingText, t.Type.Section, true)
		responsiveHost(func(w float32) {
			lay, anchors := computeLeaderboardTableLayout(w, osOpsCols, hasToggle), []scrollGroupAnchor(nil)
			renderCommunityCardList(listKey, func() {
				if !lay.compact {
					cols := []flexTableCol{{Title: tr("common.model")}, {Title: tr("community.leaderboard.col.pass_rate"), Width: lay.passW, Right: true}}
					if lay.osOpsCols {
						for _, p := range canonicalOSOpsPlatforms {
							cols = append(cols, flexTableCol{Title: tr(p.LabelKey), Width: lay.osW, Right: true})
						}
					}
					cols = append(cols, flexTableCol{Title: tr("community.leaderboard.col.speed"), Width: lay.speedW, Right: true}, flexTableCol{Title: tr("community.leaderboard.col.memory"), Width: lay.memW, Right: true}, flexTableCol{Title: tr("community.leaderboard.col.latency"), Width: lay.latW, Right: true})
					if lay.hasToggle {
						cols = append(cols, flexTableCol{Width: lay.toggleW, Right: true})
					}
					flexTableHeader(lay.padX, lay.colGap, true, cols)
					cardDivider()
				}
				for i, grp := range pageGroups {
					if i > 0 {
						cardDivider()
					}
					if !grouped {
						s.renderLeaderboardRow(grp.Lead, lay, 0, false, nil, nil)
						continue
					}
					expanded := lb.expandedGroups[grp.Key]
					col := ui.Column().Key("lb-grp-"+grp.Key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
						s.renderLeaderboardRow(grp.Lead, lay, len(grp.Rest), true, &expanded, func() { lb.expandedGroups[grp.Key] = !lb.expandedGroups[grp.Key]; s.notify() })
						if expanded && len(grp.Rest) > 0 {
							ui.Column().Key("lb-grp-rest-"+grp.Key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Background(t.Color.Sunken)).Children(func() {
								for _, subRow := range grp.Rest {
									cardDivider()
									s.renderLeaderboardRow(subRow, lay, 0, false, nil, nil)
								}
							})
						}
					})
					if withAnchors {
						anchors = append(anchors, scrollGroupAnchor{label: cmp.Or(strings.TrimSpace(grp.Label), grp.Lead.ModelTitle), target: col})
					}
				}
			})
			if lookup := buildGroupLabelLookupFromParent(anchors); withAnchors && lookup != nil {
				registerPageGroupLabel(lookup)
			}
		})
	}).Style(style.MinWidth(0))
	if totalPages > 1 {
		renderPagerBar(page, totalPages, trf("community.pagination.status", "page", curPage+1, "total", totalPages), tr("community.pagination.prev"), tr("community.pagination.next"), t.Control.MD)
	}
}

// --- Leaderboard Page, Filters & Table ---

func (s *viewState) leaderboardPageHeader() pageHeaderSpec {
	if s.isViewingPublicUserFrom("leaderboard") {
		return s.publicUserPageHeader()
	}
	lb := s.ensureLeaderboardInited()
	busy := (lb.tab == leaderboardTabPelican && lb.pelicanFetching) || ((lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions) && lb.publicFetching)
	return communityPageHeader(tr("community.leaderboard.title"), true, busy, func() {
		if lb.tab == leaderboardTabPelican {
			s.loadPelicanSVGs(true, true)
		} else {
			lb.officialRows, lb.metaIdx = loadOfficialLeaderboardData()
			lb.officialLoaded = true
			s.ensureLeaderboardPublicLoaded(true)
		}
		s.notify()
	}, pick(lb.tab == leaderboardTabPelican, community.PelicanWebURL(), community.BenchmarksWebURL()))
}

func (s *viewState) leaderboardView() {
	if s.isViewingPublicUserFrom("leaderboard") {
		s.publicUserView()
		return
	}
	lb, t := s.ensureLeaderboardInited(), design.TokensOf()
	prevTab := lb.tab
	s.pageUnderlineTabs(bindSettingDraft(lb.tab, func(next int) {
		if next != lb.tab {
			lb.tab, lb.page = next, 0
			if prevTab == leaderboardTabPelican {
				s.releasePelicanSVGStage()
			}
		}
	}), tr("community.leaderboard.tab.official"), tr("community.leaderboard.tab.aggregates"), tr("community.leaderboard.tab.submissions"), tr("community.leaderboard.tab.pelican"))
	if lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions {
		s.ensureLeaderboardPublicLoaded(false)
	} else if lb.tab == leaderboardTabPelican {
		s.loadPelicanSVGs(true, false)
	}
	design.TabPanel("leaderboard", lb.tab, t.Space.Rel.Section, func() {
		if lb.tab == leaderboardTabPelican {
			s.renderPelicanGallery()
		} else {
			s.renderLeaderboardTableTab(lb)
		}
	})
}

func normalizeLeaderboardOSOpsSort(f *leaderboardFilters) {
	if !isOSOpsSuite(f.Suite) && (f.SortKey == leaderboardSortOSWindows || f.SortKey == leaderboardSortOSLinux || f.SortKey == leaderboardSortOSMacOS) {
		f.SortKey, f.SortAsc = leaderboardSortPassRate, false
	}
}
func (s *viewState) renderLeaderboardTableTab(lb *leaderboardUIState) {
	if lb.tab != leaderboardTabOfficial && lb.publicError != "" {
		renderCommunityRetryBanner("leaderboard-fetch-error", trf("community.leaderboard.load_failed", "error", lb.publicError), func() { s.ensureLeaderboardPublicLoaded(true); s.notify() })
	}
	rawRows := lb.officialRows
	if lb.tab != leaderboardTabOfficial {
		hw := buildHardwareIndex(lb.officialRows, lb.submissions, lb.aggregates)
		rawRows = nil
		if lb.tab == leaderboardTabAggregates {
			for _, agg := range lb.aggregates {
				if agg.Suite != community.SVGSuite {
					rawRows = append(rawRows, aggregateToLeaderboardRow(agg, lb.metaIdx, hw))
				}
			}
		} else {
			for _, sub := range lb.submissions {
				if sub.Suite != community.SVGSuite {
					rawRows = append(rawRows, submissionToLeaderboardRow(sub, lb.metaIdx, hw))
				}
			}
		}
	}
	opts, addUnique := leaderboardFilterOptions{HWLabels: map[string]string{}}, func(dst *[]string, v string) {
		if v != "" && !slices.Contains(*dst, v) {
			*dst = append(*dst, v)
		}
	}
	for _, r := range rawRows {
		if r.HardwareKey != "" && opts.HWLabels[r.HardwareKey] == "" {
			opts.HWLabels[r.HardwareKey], opts.Hardwares = r.HardwareLabel, append(opts.Hardwares, r.HardwareKey)
		}
		addUnique(&opts.Engines, r.Engine)
		addUnique(&opts.Quants, r.Quantization)
		addUnique(&opts.Suites, r.Suite)
	}
	slices.SortFunc(opts.Hardwares, func(a, b string) int {
		return cmp.Compare(strings.ToLower(opts.HWLabels[a]), strings.ToLower(opts.HWLabels[b]))
	})
	slices.Sort(opts.Engines)
	slices.Sort(opts.Quants)
	slices.Sort(opts.Suites)
	if lb.tab == leaderboardTabOfficial || lb.publicLoaded {
		f, lists := &lb.filters, [4][]string{opts.Hardwares, opts.Engines, opts.Quants, opts.Suites}
		for i, p := range [4]*string{&f.Hardware, &f.Engine, &f.Quant, &f.Suite} {
			if *p != "" && !slices.Contains(lists[i], *p) {
				*p = ""
			}
		}
		normalizeLeaderboardOSOpsSort(f)
	}
	sorted := sortLeaderboardRows(filterLeaderboardRows(rawRows, lb.filters), lb.filters.SortKey, lb.filters.SortAsc)
	models, hws, bestRate, bestSpeed := map[string]struct{}{}, map[string]struct{}{}, -1.0, -1.0
	for _, r := range sorted {
		if r.ModelTitle != "" {
			models[r.ModelTitle] = struct{}{}
		}
		if r.HardwareKey != "" {
			hws[r.HardwareKey] = struct{}{}
		}
		if r.PassRate != nil {
			bestRate = max(bestRate, *r.PassRate)
		}
		if r.SpeedTPS != nil {
			bestSpeed = max(bestSpeed, *r.SpeedTPS)
		}
	}
	kpiStrip([]kpiStripItem{
		{Icon: remixicon.Box, Label: tr("community.leaderboard.kpi.models"), Value: fmt.Sprintf("%d", len(models)), Sub: trf("community.leaderboard.kpi.records_sub", "count", len(sorted))},
		{Icon: remixicon.CircleCheck, Label: tr("community.leaderboard.kpi.best_pass"), Value: pick(bestRate >= 0, fmt.Sprintf("%.1f%%", bestRate*100), "—")},
		{Icon: remixicon.Gauge, Label: tr("community.leaderboard.kpi.best_speed"), Value: pick(bestSpeed >= 0, fmt.Sprintf("%.1f", bestSpeed), "—"), Unit: pick(bestSpeed >= 0, "tok/s", "")},
		{Icon: remixicon.Cpu, Label: tr("community.leaderboard.kpi.hardware"), Value: fmt.Sprintf("%d", len(hws))},
	})
	s.renderLeaderboardFilterBar(lb, opts)
	if lb.tab != leaderboardTabOfficial && lb.publicFetching && len(rawRows) == 0 {
		renderCommunityLoadingCard("leaderboard-loading", "community.leaderboard.loading", 4)
		return
	}
	if len(sorted) == 0 {
		fe := len(rawRows) > 0 && lb.filters.hasActiveFilters()
		communityEmptyCard(pick(fe, remixicon.Search, remixicon.Globe), tr(pick(fe, "community.leaderboard.empty.filtered_title", "community.leaderboard.empty.title")), tr(pick(fe, "community.leaderboard.empty.filtered_desc", "community.leaderboard.empty.desc")), pick(fe, func() {
			outlineButton(tr("community.leaderboard.filter.reset")).OnClick(func() { lb.filters, lb.page = defaultLeaderboardFilters(), 0; s.notify() })
		}, (func())(nil)))
		return
	}
	effGroup := pick(lb.filters.GroupBy == "" || lb.filters.GroupBy == leaderboardGroupAuto, pick(lb.tab == leaderboardTabSubmissions, leaderboardGroupNone, leaderboardGroupModel), lb.filters.GroupBy)
	groups := groupLeaderboardRows(sorted, effGroup)
	s.renderLeaderboardResultsCard("leaderboard-list", trf("community.leaderboard.results_heading", "rows", len(sorted), "groups", len(groups)), groups, &lb.page, isOSOpsSuite(lb.filters.Suite), effGroup != leaderboardGroupNone, true)
}

func leaderboardSecondaryFilterCount(f leaderboardFilters) int {
	n := 0
	for _, on := range []bool{f.Hardware != "", f.Engine != "", f.Quant != "", f.Reasoning != "" && f.Reasoning != leaderboardReasonAll, f.GroupBy != "" && f.GroupBy != leaderboardGroupAuto} {
		if on {
			n++
		}
	}
	return n
}

func (s *viewState) renderLeaderboardFilterBar(lb *leaderboardUIState, opts leaderboardFilterOptions) {
	t, openSig := design.TokensOf(), *pageWindowState("lb-filters-popover", func() *ui.Signal[bool] { return ui.NewSignal(false) })
	renderSelect := func(key, name string, sel *string, options []richSelectOption[string], autoW bool, minPopupW float32) {
		attrs := []style.Attr{style.MinWidth(0), style.Width(style.Fill)}
		if autoW {
			chrome, w := t.Space.Inset.ControlX+t.Space.Scale.S7+6, float32(132)
			for _, o := range options {
				w = max(w, float32(math.Ceil(float64(cachedMeasureTextWidth(o.Label, t.Type.Body, 400, false))))+chrome)
			}
			w = min(float32(220), w)
			attrs, minPopupW = []style.Attr{style.MinWidth(0), style.Width(w), style.NoShrink(true)}, max(w, minPopupW)
		}
		ui.Box().Key(key + "-wrap").Style(attrs...).Children(func() {
			renderStudioSelect(studioSelectSpec[string]{Key: key, Name: name, Selected: sel, Options: options, MinPopupW: minPopupW})
		})
	}
	buildOpts := func(allKey string, values []string, labels map[string]string) []richSelectOption[string] {
		out := append(make([]richSelectOption[string], 0, len(values)+1), richSelectOption[string]{Label: tr(allKey), Display: tr(allKey)})
		for _, v := range values {
			lbl := cmp.Or(labels[v], v)
			out = append(out, richSelectOption[string]{Value: v, Label: lbl, Display: lbl})
		}
		return out
	}
	vStack(t.Space.Rel.Tight, func() {
		toolbarRow(func() {
			bindSignal(&lb.filters.Query, true, func(string) { lb.page = 0 })
			searchQueryBox(&lb.filters.Query, tr("community.leaderboard.search_placeholder"), 240).Key("lb-search").Style(style.Grow(1), style.MinWidth(180))
			bindSignal(&lb.filters.Suite, false, func(string) { normalizeLeaderboardOSOpsSort(&lb.filters); lb.page = 0 })
			renderSelect("lb-suite", tr("community.leaderboard.filter.suite"), &lb.filters.Suite, buildOpts("community.leaderboard.filter.all_suites", opts.Suites, nil), true, 190)
			sortPairs := []string{leaderboardSortPassRate, "community.leaderboard.sort.pass_rate"}
			if isOSOpsSuite(lb.filters.Suite) {
				sortPairs = append(sortPairs, leaderboardSortOSWindows, "community.leaderboard.sort.os_windows", leaderboardSortOSLinux, "community.leaderboard.sort.os_linux", leaderboardSortOSMacOS, "community.leaderboard.sort.os_macos")
			}
			sortOpts := trSelectOpts(append(sortPairs, leaderboardSortSpeed, "community.leaderboard.sort.speed", leaderboardSortMemory, "community.leaderboard.sort.memory", leaderboardSortLatency, "community.leaderboard.sort.latency", leaderboardSortDate, "community.leaderboard.sort.date")...)
			bindSignal(&lb.filters.SortKey, false, func(next string) {
				lb.filters.SortAsc, lb.page = next == leaderboardSortMemory || next == leaderboardSortLatency, 0
			})
			renderSelect("lb-sort", tr("community.leaderboard.filter.sort"), &lb.filters.SortKey, sortOpts, true, 168)

			m, dirLabel := design.TactileButtonMetricsFor(design.SizeLG), tr(pick(lb.filters.SortAsc, "community.leaderboard.sort.asc", "community.leaderboard.sort.desc"))
			dirBtn := ui.ButtonBase().Key("lb-sort-dir").Label(dirLabel).Style(style.Width(m.Height), style.Height(m.Height), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center))
			design.Tooltip(dirBtn, dirLabel)
			dirFg, _, _, _ := applyTactileButtonMaterial(dirBtn, neutralTactileIconFace(), m)
			dirBtn.Children(func() {
				design.Icon(pick(lb.filters.SortAsc, remixicon.ArrowUp, remixicon.ArrowDown)).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(dirFg)).Role(ui.RoleNone)
			}).
				OnClick(func() { lb.filters.SortAsc, lb.page = !lb.filters.SortAsc, 0; notifyActiveView() })

			trigger := styleButtonSize(design.Button("", design.ButtonSecondary), design.SizeLG).Key("lb-filters-btn").Label(tr("common.filters")).Expanded(openSig).Style(style.AlignSelf(style.Center))
			fg, _, _, _ := applyTactileButtonMaterial(trigger, design.TactileSecondaryTokens(ui.Current().Theme().Dark), m)
			applyButtonOpticalPaddingWithMetrics(trigger, m, buttonIconLeading)
			cnt := leaderboardSecondaryFilterCount(lb.filters)
			trigger.Children(func() {
				hCenter(m.IconGap, func() {
					design.Icon(remixicon.SlidersHorizontal).Style(style.Width(m.IconSize), style.Height(m.IconSize), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
					ui.Text(tr("common.filters")).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
					if cnt > 0 {
						smBadge(fmt.Sprintf("%d", cnt), design.StateActive, badgeSoft)
					}
				})
			}).OnClick(func() { openSig.Set(!openSig.Peek()) })

			const popW = float32(312)
			studioPopoverSig(trigger, openSig, popoverMotion{kind: design.MotionMenu, width: popW}, func(panel ui.Element) {
				panel.Key("lb-filters-popover").Label(tr("common.filters")).Style(style.Width(popW), style.MaxWidth(style.Percent(100)))
				popoverBody(panel, func() {
					vStack(t.Space.Rel.Group, func() {
						selField := func(key, lbl string, val *string, options []richSelectOption[string], minW float32) {
							vStack(t.Space.Rel.Atomic, func() {
								secondaryCaption(tr(lbl))
								bindSignal(val, false, func(string) { lb.page = 0 })
								renderSelect(key, tr(lbl), val, options, false, minW)
							})
						}
						selField("lb-hw", "community.leaderboard.filter.hardware", &lb.filters.Hardware, buildOpts("community.leaderboard.filter.all_hardware", opts.Hardwares, opts.HWLabels), 190)
						selField("lb-engine", "community.leaderboard.filter.engine", &lb.filters.Engine, buildOpts("community.leaderboard.filter.all_engines", opts.Engines, nil), 190)
						selField("lb-quant", "community.leaderboard.filter.quant", &lb.filters.Quant, buildOpts("community.leaderboard.filter.all_quants", opts.Quants, nil), 190)
						vStack(t.Space.Rel.Atomic, func() {
							secondaryCaption(tr("community.leaderboard.filter.reasoning"))
							bindSignal(&lb.filters.Reasoning, false, func(string) { lb.page = 0 })
							segmentedControl(tr("community.leaderboard.filter.reasoning"), &lb.filters.Reasoning, trNativeOpts(false, leaderboardReasonAll, "community.leaderboard.reasoning.all", leaderboardReasonOn, "community.leaderboard.reasoning.on", leaderboardReasonOff, "community.leaderboard.reasoning.off")).Key("lb-reasoning")
						})
						selField("lb-group", "community.leaderboard.filter.group", &lb.filters.GroupBy, trSelectOpts(leaderboardGroupAuto, "community.leaderboard.group.auto", leaderboardGroupModel, "community.leaderboard.group.model", leaderboardGroupHardware, "community.leaderboard.group.hardware", leaderboardGroupEngine, "community.leaderboard.group.engine", leaderboardGroupQuant, "community.leaderboard.group.quant", leaderboardGroupNone, "community.leaderboard.group.none"), 168)
						cardDivider()
						endActionsRow(func() {
							inlineButton(design.ButtonGhost, tr("community.leaderboard.filter.reset")).Disabled(!lb.filters.hasActiveFilters() && lb.filters.GroupBy == leaderboardGroupAuto).OnClick(func() { lb.filters, lb.page = defaultLeaderboardFilters(), 0; openSig.Set(false); s.notify() })
						})
					})
				})
			}, ui.Placement{Side: ui.SideBottom, Align: style.End, EdgeMargin: t.Space.Rel.Group})
		})
		cardDivider()
	}).Key("leaderboard-filter-bar").Style(style.MinWidth(0))
}

func computeLeaderboardTableLayout(containerW float32, osOpsCols, hasToggle bool) leaderboardTableLayout {
	t, rem := design.TokensOf(), currentTheme().Rem(1)
	padX, colGap := t.Card.Padding, t.Space.Rel.Tight
	colW := func(minW, mult float32) float32 { return max(minW, float32(math.Round(float64(rem*mult)))) }
	hdrW := func(key string) float32 { return tabularSampleWidth(tr(key), t.Type.ShellLabel, 600) }
	cellW := func(sample string) float32 { return tabularSampleWidth(sample, t.Type.Caption, 600) + 4 }
	osW := max(colW(88, 7.0), cellW("10/10 · 100%"))
	for _, p := range canonicalOSOpsPlatforms {
		osW = max(osW, hdrW(p.LabelKey))
	}
	var toggleW float32
	if hasToggle {
		sm := design.TactileButtonMetricsFor(design.SizeSM)
		chrome := tactileButtonHorizontalChrome(design.ButtonGhost, sm) + 2
		toggleW = max(colW(80, 6.4), max(float32(math.Ceil(float64(cachedMeasureTextWidth(trf("community.leaderboard.group.expand", "count", 99), sm.LabelSize, 600, false))))+chrome, float32(math.Ceil(float64(cachedMeasureTextWidth(tr("community.leaderboard.group.collapse"), sm.LabelSize, 600, false))))+chrome))
	}
	lay := leaderboardTableLayout{
		osOpsCols: osOpsCols, hasToggle: hasToggle, padX: padX, colGap: colGap, osW: osW, toggleW: toggleW,
		passW:  max(colW(112, 9.0), max(hdrW("community.leaderboard.col.pass_rate"), cellW("100.0% (120/120)"))),
		speedW: max(colW(126, 10.0), max(hdrW("community.leaderboard.col.speed"), cellW("152.4 tok/s (148-156)"))),
		memW:   max(colW(78, 6.2), max(hdrW("community.leaderboard.col.memory"), cellW("128.4 GiB"))),
		latW:   max(colW(72, 5.8), max(hdrW("community.leaderboard.col.latency"), cellW("123.45 s"))),
	}
	fixedW := lay.passW + lay.speedW + lay.memW + lay.latW + 4*colGap + pick(osOpsCols, 3*(lay.osW+colGap), float32(0)) + pick(hasToggle, lay.toggleW+colGap, float32(0))
	availW := max(float32(0), pick(containerW > 0, containerW, estimatedContentWidth())-2*padX)
	lay.compact = availW > 0 && availW-fixedW < 230
	return lay
}

func (s *viewState) renderLeaderboardRowIdentity(row leaderboardRow, osOps osOpsBreakdown, osOpsColumns bool) {
	t := design.TokensOf()
	vGrow(t.Space.Rel.Atomic, func() {
		hWrap(t.Space.Rel.Atomic, func() {
			truncTextMiddle(row.ModelTitle, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			optBadge(row.Quantization, design.StateNeutral)
			smBadge(row.Engine+"/"+row.Backend, design.StateNeutral, badgeSoft)
			isOn := row.ReasoningMode == leaderboardReasonOn
			smBadge(tr(pick(isOn, "community.leaderboard.reasoning.badge_on", "community.leaderboard.reasoning.badge_off")), pick(isOn, design.StateInfo, design.StateNeutral), badgeSoft)
		})
		hWrap(t.Space.Rel.Atomic, func() {
			truncTextMiddle(row.HardwareLabel, t.Type.Caption, 400, t.Color.FgSecondary, false).Style(style.MaxWidth(style.Percent(100)))
			tertiaryCaption("· " + row.Suite + pick(row.BundleVersion != "", "@"+row.BundleVersion, "")).Style(style.SingleLine(true))
			if row.SampleCount > 0 {
				tertiaryCaption("· " + trf("models.catalog.community.samples", "samples", row.SampleCount, "contributors", row.ContributorCount)).Style(style.SingleLine(true))
			}
			if row.Submitter != "" {
				tertiaryCaption("·").Style(style.SingleLine(true))
				sizedButton(design.ButtonLink, design.SizeSM, "@"+row.Submitter).Key("lb-submitter-"+row.Key).Style(style.MinHeight(0), style.AlignSelf(style.Center)).OnClick(func() { s.openPublicUserProfile(row.Submitter, "leaderboard") })
			} else if row.Date != "" {
				tertiaryCaption("· " + formatShortISODate(row.Date)).Style(style.SingleLine(true))
			}
		})
		if !osOpsColumns && osOps.Any {
			renderOSOpsInlineStrip(osOps, false)
		}
	})
}

func (s *viewState) renderLeaderboardRow(row leaderboardRow, lay leaderboardTableLayout, extraCount int, grouped bool, expanded *bool, onToggle func()) {
	t, osOps := design.TokensOf(), osOpsBreakdownFromLeaderboardRow(row)
	keys, vals, widths := []string{"community.leaderboard.col.pass_rate"}, []string{formatLeaderboardPassRate(row)}, []float32{lay.passW}
	if lay.osOpsCols {
		for _, item := range osOps.Items {
			keys, vals, widths = append(keys, item.LabelKey), append(vals, formatOSOpsMetricCell(item)), append(widths, lay.osW)
		}
	}
	keys = append(keys, "community.leaderboard.col.speed", "community.leaderboard.col.memory", "community.leaderboard.col.latency")
	vals = append(vals, formatLeaderboardSpeed(row), formatLeaderboardMem(row), formatLeaderboardLatency(row))
	widths = append(widths, lay.speedW, lay.memW, lay.latW)
	renderToggle := func() {
		if grouped && extraCount > 0 && expanded != nil && onToggle != nil {
			inlineButton(design.ButtonGhost, pick(*expanded, tr("community.leaderboard.group.collapse"), trf("community.leaderboard.group.expand", "count", extraCount))).Key("lb-toggle-" + row.Key).OnClick(onToggle)
		}
	}
	if lay.compact {
		vStack(t.Space.Rel.Tight, func() {
			hRow(t.Space.Rel.Tight, func() { s.renderLeaderboardRowIdentity(row, osOps, lay.osOpsCols); renderToggle() }).Style(style.MinWidth(0))
			items := make([]factGridItem, len(vals))
			for i := range vals {
				items[i] = factGridItem{Label: tr(keys[i]), Value: vals[i], Monospace: true, SingleLine: true}
			}
			factGrid(items, factGridOptions{MaxCols: 3, MinColWidth: 110, Gap: t.Space.Rel.Tight})
		}).Key("lb-row-"+row.Key).Style(style.MinWidth(0), style.Padding(t.Space.Inset.NestedX, lay.padX))
		return
	}
	fillRow(lay.colGap, func() {
		s.renderLeaderboardRowIdentity(row, osOps, lay.osOpsCols)
		for i, val := range vals {
			ui.Row().Style(style.Width(widths[i]), style.NoShrink(true), style.Justify(style.End), style.Align(style.Center), style.Overflow(style.Clip)).Children(func() {
				ui.Text(val).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(pick(val == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true))
			})
		}
		if lay.hasToggle {
			ui.Row().Style(style.Width(lay.toggleW), style.NoShrink(true), style.Justify(style.End), style.Align(style.Center)).Children(renderToggle)
		}
	}).Key("lb-row-" + row.Key).Style(style.Padding(t.Space.Inset.NestedX, lay.padX))
}

// --- Pelican Gallery & Lightbox ---

func pelicanSVGFrame(key string, h float32) ui.Element {
	t := design.TokensOf()
	return ui.Box().Key(key).Style(style.Width(style.Fill), style.Height(h), style.Radius(t.Radius.Control), style.Background(style.Hex("#ffffff")), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Align(style.Center), style.Justify(style.Center), style.Overflow(style.Clip))
}
func drawSVGContain(svg *ui.SVG, pad float32) {
	ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(pad)).Draw(func(p *ui.Painter, r ui.Rect) { p.Image(svg, r, ui.Contain) })
}

func (s *viewState) renderPelicanGallery() {
	lb, t := s.ensureLeaderboardInited(), design.TokensOf()
	if lb.pelicanError != "" {
		renderCommunityRetryBanner("pelican-fetch-error", trf("community.pelican.load_failed", "error", lb.pelicanError), func() { s.loadPelicanSVGs(true, true); s.notify() })
	}
	if lb.pelicanFetching && len(lb.pelicanRows) == 0 {
		renderCommunityLoadingCard("pelican-loading", "community.pelican.loading", 4)
		return
	}
	toolbarRow(func() {
		bindSignal(&lb.pelicanQuery, true)
		searchQueryBox(&lb.pelicanQuery, tr("community.pelican.search_placeholder"), 260).Key("pelican-search").Style(style.Grow(1), style.MinWidth(180))
		tertiaryCaption(pick(lb.pelicanHasTotal && lb.pelicanTotal > 0, trf("community.pelican.count_total", "loaded", len(lb.pelicanRows), "total", lb.pelicanTotal), trf("community.pelican.count", "loaded", len(lb.pelicanRows)))).Style(style.SingleLine(true))
	}).Key("pelican-toolbar")
	q, filtered := strings.ToLower(strings.TrimSpace(lb.pelicanQuery)), lb.pelicanRows
	if q != "" {
		filtered = slices.DeleteFunc(slices.Clone(lb.pelicanRows), func(r community.PublicSVGEntry) bool {
			return !matchesHandleOrFields(r.SubmitterLogin, q, r.ModelTitle, r.ArtifactID, r.ModelQuantization, r.Engine, r.Backend, r.HardwareLabel, r.HardwareClass, r.CaseID)
		})
	}
	if len(filtered) == 0 {
		communityEmptyCard(remixicon.Layers, tr("community.pelican.empty_title"), tr("community.pelican.empty_desc"), nil)
	} else {
		host := ui.Box().Key("pelican-grid-host").Style(style.Width(style.Fill), style.MinWidth(0))
		cols := gridColumnsForWidth(containerWidth(host, 680), 240, t.Space.Rel.Group, 3)
		host.Children(func() {
			ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
				for _, item := range filtered {
					s.renderPelicanCard(lb, item)
				}
			})
		})
	}
	if (lb.pelicanHasTotal && len(lb.pelicanRows) < lb.pelicanTotal) || (!lb.pelicanHasTotal && len(lb.pelicanRows) > 0 && len(lb.pelicanRows)%pelicanPageSize == 0) {
		ui.Row().Key("pelican-load-more").Style(style.Width(style.Fill), style.Justify(style.Center), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
			secondaryActionButton(tr(pick(lb.pelicanFetching, "community.pelican.loading", "community.pelican.load_more")), lb.pelicanFetching).Disabled(lb.pelicanFetching).OnClick(guardClick(lb.pelicanFetching, func() { s.loadPelicanSVGs(false, false); s.notify() }))
		})
	}
}

func (s *viewState) renderPelicanCard(lb *leaderboardUIState, item community.PublicSVGEntry) {
	t := design.TokensOf()
	title, quant, _ := resolveModelMeta(lb.metaIdx, item.ArtifactID, item.ModelTitle, item.ModelQuantization, "")
	cardKey, parsedSVG := fmt.Sprintf("pelican-%d-%s", item.SubmissionID, item.CaseID), lb.cachedPelicanSVG(item)
	design.ApplyMaterial(ui.Column().Key(cardKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY)), design.MaterialCard).Children(func() {
		pelicanSVGFrame(cardKey+"-preview", 164).Style(style.Cursor(style.CursorZoomIn)).Role(ui.RoleButton).Focusable().Label(trf("community.pelican.preview_aria", "model", title)).
			OnClick(func() { cp := item; lb.lightboxItem, lb.lightboxOpen = &cp, true; s.notify() }).Children(func() {
			if parsedSVG != nil {
				drawSVGContain(parsedSVG, t.Space.Inset.ControlY)
				return
			}
			ui.Column().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				design.Icon(remixicon.Layers).Style(style.Width(20), style.Height(20), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				tertiaryCaption(tr("community.pelican.click_to_inspect")).Style(style.SingleLine(true))
			})
		})
		hRow(t.Space.Rel.Atomic, func() {
			design.TooltipIfTruncated(ui.Text(title).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), title, title, t.Type.Caption, false)
			optBadge(quant, design.StateNeutral)
		})
		tertiaryCaption(fmt.Sprintf("%s/%s · %s", item.Engine, item.Backend, resolveHardwareLabel(item.HardwareLabel, item.HardwareClass))).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
		hRow(t.Space.Rel.Atomic, func() {
			if item.SpeedTPS != nil {
				captionNum(fmt.Sprintf("%.1f tok/s", *item.SpeedTPS)).Style(style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
			}
			ui.Spacer()
			if strings.TrimSpace(item.SubmitterLogin) != "" {
				textButton("@" + item.SubmitterLogin).Key(cardKey + "-submitter").OnClick(func() { s.openPublicUserProfile(item.SubmitterLogin, "leaderboard") })
			} else {
				tertiaryCaption(formatShortISODate(item.VerifiedAt)).Style(style.SingleLine(true))
			}
		})
	})
}

func (s *viewState) renderPelicanLightboxDialog() {
	lb := &s.community.leaderboard
	if !lb.lightboxOpen || lb.lightboxItem == nil {
		s.releasePelicanSVGStage()
		return
	}
	item, t := *lb.lightboxItem, design.TokensOf()
	title, quant, _ := resolveModelMeta(lb.metaIdx, item.ArtifactID, item.ModelTitle, item.ModelQuantization, "")
	modalW, stageH := lightboxModalBounds(460, 260)
	onClose := func() { lb.lightboxOpen, lb.lightboxItem = false, nil; s.releasePelicanSVGStage() }
	s.renderLightboxDialog("pelican-lightbox", title, &lb.lightboxOpen, modalW, onClose, nil, func(func()) {
		hCenter(t.Space.Rel.Atomic, func() {
			truncText(title, t.Type.CardTitle, 600, t.Color.FgPrimary, false)
			optBadge(quant, design.StateNeutral)
			smBadge(item.CaseID, design.StateNeutral, badgeSoft)
		})
	}, func() {
		pelicanSVGFrame("pelican-lightbox-stage", stageH).Children(func() {
			if s.ensurePelicanLightboxStage(item.SVG) && lb.lightboxStage != nil && lb.lightboxStage.native() != nil {
				ui.WebView(lb.lightboxStage.native()).Key("pelican-lightbox-webview").Style(style.Width(style.Fill), style.Height(style.Fill))
			} else if parsed := lb.cachedPelicanSVG(item); parsed != nil {
				drawSVGContain(parsed, t.Space.Inset.Surface)
			} else {
				tertiaryCaption(tr("community.pelican.preview_unavailable"))
			}
		})
		sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
			toolbarRow(func() {
				smBadge(item.Engine+"/"+item.Backend, design.StateNeutral, badgeSoft)
				secondaryCaption(resolveHardwareLabel(item.HardwareLabel, item.HardwareClass)).Style(style.SingleLine(true))
				if item.SpeedTPS != nil {
					captionNum(fmt.Sprintf("%.1f tok/s", *item.SpeedTPS)).Style(style.SingleLine(true))
				}
				if item.VerifiedAt != "" {
					tertiaryCaption(formatShortISODate(item.VerifiedAt)).Style(style.SingleLine(true))
				}
				ui.Spacer()
				if strings.TrimSpace(item.SubmitterLogin) != "" {
					textButton("@" + item.SubmitterLogin).Key("pelican-lightbox-submitter").OnClick(func() { onClose(); s.openPublicUserProfile(item.SubmitterLogin, "leaderboard") })
				}
			})
		}).Key("pelican-lightbox-meta")
	}, func() {
		leadingIconButton(design.ButtonSecondary, remixicon.Copy, tr("community.pelican.copy_svg")).OnClick(func() { s.copyToClipboardKeys(item.SVG, "community.pelican.copied", "community.pelican.copy_failed") })
	})
}

// --- Public User Profile ---

func (s *viewState) openPublicUserProfile(login, returnPage string) {
	trimmed := strings.TrimSpace(login)
	if trimmed == "" {
		return
	}
	returnPage, pu := cmp.Or(returnPage, canonicalPageID(s.selected)), &s.community.publicUser
	if !strings.EqualFold(pu.login, trimmed) {
		*pu = publicUserUIState{reqGen: pu.reqGen + 1}
	}
	pu.login, pu.returnPage = trimmed, returnPage
	if canonicalPageID(s.selected) != returnPage {
		s.navigateTo(returnPage, "")
	}
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	s.ensurePublicUserLoaded(false)
	s.notify()
}
func (s *viewState) clearPublicUserState() {
	pu := &s.community.publicUser
	pu.reqGen, pu.login, pu.returnPage, pu.loading, pu.loadErr = pu.reqGen+1, "", "", false, ""
}
func (s *viewState) closePublicUserProfile() {
	s.clearPublicUserState()
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	s.notify()
}
func (s *viewState) ensurePublicUserLoaded(force bool) {
	pu, login := &s.community.publicUser, strings.TrimSpace(s.community.publicUser.login)
	if login == "" || pu.loading || (strings.EqualFold(pu.loadedLogin, login) && !force) {
		return
	}
	if s.communityNetworkDisabled() {
		pu.loadedLogin = login
		return
	}
	pu.reqGen, pu.loading, pu.loadErr = pu.reqGen+1, true, ""
	gen, ctx := pu.reqGen, s.bgCtx()
	go func() {
		var prof *community.PublicUserProfile
		var subs []community.PublicSubmission
		var profErr, subErr error
		runParallel(func() { prof, profErr = community.FetchPublicUserProfile(ctx, login, nil) }, func() { subs, subErr = community.FetchPublicUserSubmissions(ctx, login, nil) })
		s.updateViewIfActive(func() {
			if cur := &s.community.publicUser; cur.reqGen == gen && strings.EqualFold(cur.login, login) {
				cur.loading, cur.loadedLogin = false, login
				if firstErr := cmp.Or(profErr, subErr); firstErr != nil {
					cur.loadErr = firstErr.Error()
				} else {
					cur.loadErr, cur.profile, cur.submissions = "", prof, subs
				}
			}
		})
	}()
}
func (s *viewState) publicUserBackAction(page string) (string, func()) {
	if !s.isViewingPublicUserFrom(page) {
		return "", nil
	}
	return tr(pick(page == "space", "community.public_user.back_space", "community.public_user.back_leaderboard")), s.closePublicUserProfile
}
func (s *viewState) publicUserPageHeader() pageHeaderSpec {
	pu := &s.community.publicUser
	return communityPageHeader("@"+strings.TrimSpace(pu.login), true, pu.loading, func() { s.ensurePublicUserLoaded(true); s.notify() }, community.PublicUserWebURL(pu.login))
}
func (s *viewState) publicUserView() {
	pu, t := &s.community.publicUser, design.TokensOf()
	s.ensurePublicUserLoaded(false)
	if pu.loadErr != "" {
		renderCommunityRetryBanner("public-user-error", trf("community.public_user.load_failed", "error", pu.loadErr), func() { s.ensurePublicUserLoaded(true); s.notify() })
	}
	if pu.loading && pu.profile == nil && len(pu.submissions) == 0 {
		renderCommunityLoadingCard("public-user-loading", "community.public_user.loading", 3)
		return
	}
	if !pu.loading && pu.loadErr == "" && pu.profile == nil && len(pu.submissions) == 0 {
		communityEmptyCard(remixicon.Globe, tr("community.public_user.not_found_title"), trf("community.public_user.not_found_desc", "login", pu.login), nil)
		return
	}
	displayName, bio, avatarURL, joined := pu.login, "", "", ""
	if pu.profile != nil {
		displayName, bio, avatarURL, joined = cmp.Or(strings.TrimSpace(pu.profile.DisplayName), pu.login), strings.TrimSpace(pu.profile.Bio), strings.TrimSpace(pu.profile.AvatarURL), formatShortISODate(pu.profile.CreatedAt)
	}
	s.renderCommunityProfileCard("public-user-profile-card", "public-user-avatar", avatarURL, pu.login, displayName, bio, "", func() {
		if joined != "" && joined != "—" {
			tertiaryCaption("· " + trf("community.public_user.joined", "date", joined)).Style(style.SingleLine(true))
		}
	}, func() {
		smBadge(trf("community.public_user.submissions_badge", "count", len(pu.submissions)), design.StateNeutral, badgeSoft)
	}, nil)
	lb := s.ensureLeaderboardInited()
	hw, rows := buildHardwareIndex(lb.officialRows, pu.submissions, lb.aggregates), make([]leaderboardRow, len(pu.submissions))
	for i, sub := range pu.submissions {
		rows[i] = submissionToLeaderboardRow(sub, lb.metaIdx, hw)
		rows[i].Submitter = ""
	}
	hRow(t.Space.Rel.Tight, func() {
		bindSignal(&pu.query, true, func(string) { pu.page = 0 })
		searchQueryBox(&pu.query, tr("community.public_user.search_placeholder"), 260).Key("public-user-search").Style(style.Grow(1), style.MinWidth(180))
	}).Key("public-user-search-bar")
	if filtered := filterLeaderboardRows(rows, leaderboardFilters{Query: pu.query, Reasoning: leaderboardReasonAll}); len(filtered) == 0 {
		communityEmptyCard(remixicon.FileText, tr("community.public_user.empty_subs_title"), tr("community.public_user.empty_subs_desc"), nil)
	} else {
		s.renderLeaderboardResultsCard("public-user-sub-list", trf("community.public_user.submissions_heading", "count", len(filtered)), groupLeaderboardRows(filtered, leaderboardGroupNone), &pu.page, false, false, false)
	}
}
