package pages

import (
	"cmp"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	batchOverviewSortDefault = iota
	batchOverviewSortQuality
	batchOverviewSortSpeed
	reportRequestPageSize = 50
	svgStageHeight        = 420
	svgStageMaxHTML       = 1024 * 1024
	svgNamespaceURI       = "http://www.w3.org/2000/svg"
	svgDefaultNamespace   = ` xmlns="http://www.w3.org/2000/svg"`
	svgCategoryLabel      = "svg"
	svgStageFramePrefix   = `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'unsafe-inline';"><style>html,body{margin:0;padding:0;width:100%;height:100%;overflow:hidden;background:#ffffff;display:flex;align-items:center;justify-content:center;}img{display:block;max-width:100%;max-height:100%;width:auto;height:auto;object-fit:contain;}</style></head><body><img src="data:image/svg+xml;base64,`
	svgStageFrameSuffix   = `" alt=""></body></html>`
)

var (
	stopReasonKinds = map[string]design.StateKind{
		"plan_finished": design.StateSuccess, "completed": design.StateSuccess, "run_in_progress": design.StateActive,
		"user_cancelled": design.StateWarning, "cancelled": design.StateWarning, "interrupted_checkpoint": design.StateWarning,
		"diagnostic_run_not_formal": design.StateWarning, "unscorable_case": design.StateWarning, "service_stop_unconfirmed": design.StateWarning,
	}
	canonicalCategoryKeys = [][2]string{
		{"instruction", "common.category.instruction"}, {"extraction", "common.category.extraction"}, {"qa", "common.category.qa"},
		{"math", "common.category.math"}, {"classification", "common.category.classification"}, {"structured", "common.category.structured"},
		{"os_windows", "common.category.os_windows"}, {"os_linux", "common.category.os_linux"}, {"os_macos", "common.category.os_macos"}, {"svg", "common.category.svg"},
	}
	qualityBadgeKinds = map[string]design.StateKind{"pass": design.StateSuccess, "passed": design.StateSuccess, "fail": design.StateDanger, "failed": design.StateDanger, "unscorable": design.StateWarning}
	svgLeadingProlog  = regexp.MustCompile(`^(?:\s+|<\?[\s\S]*?\?>|<!--[\s\S]*?-->)*`)
	svgRootAttrRe     = regexp.MustCompile(`([A-Za-z_:][\w:.-]*)\s*=\s*("[^"]*"|'[^']*')`)
)

type reportViewState struct {
	reference                            string
	index                                *core.ReportIndex
	failure                              *core.ApiError
	loading                              bool
	loadSeq                              uint64
	run                                  int
	runQuery                             string
	overview, categories, requests       pageTableState
	overviewSort, requestsPage, svgIndex int
	overviewCollapsed, svgStageErr       bool
	requestsQuery, requestsFilter        string
	svgStage                             svgStageView
	svgLoadedKey                         string
	detailCaseOpen                       bool
	detailCaseIndex                      int
}

func (r *reportViewState) batchFacets() reportBatchFacets {
	if r == nil || r.index == nil || len(r.index.Runs) <= 1 {
		return reportBatchFacets{}
	}
	return analyzeReportBatch(r.index.Runs)
}
func (r *reportViewState) releaseSVGStage() {
	if r == nil {
		return
	}
	rptWhen(r.svgStage != nil, func() { r.svgStage.destroy(); r.svgStage = nil })
	r.svgLoadedKey, r.svgStageErr = "", false
}
func (s *viewState) closeOpenedReport() {
	s.reportReturnSweepID = ""
	rptWhen(s.openedReport != nil, func() { s.openedReport.releaseSVGStage(); s.openedReport = nil })
}
func (s *viewState) readReport(ref string) (*core.ReportIndex, *core.ApiError) {
	if s.service == nil {
		return nil, core.Err("not_found")
	}
	if nid, rid, ok := remoteReportReferenceParts(ref); ok {
		return s.service.RemoteReportIndex(nid, rid)
	}
	return s.service.ReportIndex(ref)
}
func (s *viewState) localExcl(ref, set string) bool {
	if _, _, remote := remoteReportReferenceParts(ref); remote || ref == "" {
		return false
	}
	base := filepath.Base(ref)
	hasBase := base != "" && base != "." && base != "/"
	if set != "" {
		setMap(&s.reportExclusivities, ref, set)
		rptWhen(hasBase, func() { s.reportExclusivities[base] = set })
		return true
	}
	_, ok := s.reportExclusivities[ref]
	_, ok2 := s.reportExclusivities[base]
	return ok || (hasBase && ok2)
}
func clampReportRunIndex(index *core.ReportIndex, run int) int {
	if index == nil || len(index.Runs) == 0 || run <= 0 {
		return 0
	}
	return min(run, len(index.Runs)-1)
}
func (s *viewState) openReport(reference string) { s.openReportAtRun(reference, 0) }

func (s *viewState) openReportAtRun(ref string, runIndex int) {
	rptWhen(s.speed != nil, func() { s.speed.opened = nil })
	s.nodes.compareOpen, s.nodes.comparePickerOpen, s.reportReturnSweepID, s.historyDetailPath = false, false, "", ""
	s.closeOpenedReport()
	s.selected = "reports"
	nid, rid, remoteRef := remoteReportReferenceParts(ref)
	svc := s.service
	needLocal := svc != nil && !remoteRef && ref != "" && !s.localExcl(ref, "")
	_, hasRemote := s.nodes.remoteReportExclusivities[ref]
	needRemote := svc != nil && remoteRef && !hasRemote
	applyExcl := func(localE, remoteE string, saveRemote bool) {
		rptWhen(localE != "", func() { s.localExcl(ref, localE) })
		rptWhen(saveRemote, func() {
			delete(s.nodes.remoteReportExclLoading, ref)
			setMap(&s.nodes.remoteReportExclusivities, ref, remoteE)
		})
	}
	if s.win == nil && s.updateWindow == nil {
		index, e := s.readReport(ref)
		rptWhen(needLocal, func() { s.localExcl(ref, svc.ReportExclusivity(ref)) })
		s.openedReport = &reportViewState{reference: ref, index: index, failure: e, run: clampReportRunIndex(index, runIndex)}
		return
	}
	if svc != nil {
		if cached, ok := svc.CachedReportIndex(ref); ok {
			s.openedReport = &reportViewState{reference: ref, index: cached, run: clampReportRunIndex(cached, runIndex)}
			hasSum := slices.ContainsFunc(s.reportSummaries(), func(r core.UnifiedReportSummary) bool {
				return r.ReportRef == ref && strings.TrimSpace(r.Exclusivity) != ""
			})
			if needRemote && !hasSum && !s.nodes.remoteReportExclLoading[ref] {
				setMap(&s.nodes.remoteReportExclLoading, ref, true)
				go func() {
					e := fetchRemoteReportExclusivity(svc, nid, rid)
					s.updateViewIfActive(func() { applyExcl("", e, true) })
				}()
			} else if needLocal {
				go func() { e := svc.ReportExclusivity(ref); s.updateViewIfActive(func() { applyExcl(e, "", false) }) }()
			}
			return
		}
	}
	s.reportLoadSeq++
	seq := s.reportLoadSeq
	s.openedReport = &reportViewState{reference: ref, loading: true, loadSeq: seq, run: max(0, runIndex)}
	go func() {
		index, e := s.readReport(ref)
		excl, rExcl := "", ""
		rptWhen(needLocal, func() { excl = svc.ReportExclusivity(ref) })
		rptWhen(!needLocal && needRemote, func() { rExcl = fetchRemoteReportExclusivity(svc, nid, rid) })
		s.updateViewIfActive(func() {
			applyExcl(excl, rExcl, excl == "" && needRemote)
			if r := s.openedReport; r != nil && r.loadSeq == seq {
				r.loading, r.index, r.failure, r.run = false, index, e, clampReportRunIndex(index, r.run)
			}
		})
	}()
}

func (s *viewState) reportView() {
	rep := s.openedReport
	if rep == nil {
		return
	}
	t, lm := design.TokensOf(), renderPageLandmarkSection
	rptLoadHost("report-view-"+rep.reference, "report-load", 360, t.Space.Rel.Section, rep.loading, pageLoadingSkeleton, func() {
		if rep.failure != nil {
			retry := func() {
				if cur := s.openedReport; cur != nil {
					ret := s.reportReturnSweepID
					s.openReportAtRun(cur.reference, cur.run)
					s.reportReturnSweepID = ret
				}
			}
			errorRecoveryBanner(rep.failure, func() { rptClick(refreshIconButton(tr("reports.detail.retry_read"), false), retry) })
			return
		}
		if len(rep.index.Runs) == 0 {
			emptyGuideCard(emptyGuideOptions{Icon: remixicon.FileText, Title: tr("reports.detail.empty_runs"), Surface: emptyCard})
			return
		}
		rep.run = clampReportRunIndex(rep.index, rep.run)
		facets, sweepID, run := rep.batchFacets(), s.findSweepIDForOpenedReport(), rep.index.Runs[rep.run]
		lm("report-lm-header", reportModel(run), func() { s.reportHeaderCard(rep, facets, sweepID) })
		if s.openedReport == nil {
			return
		}
		if len(rep.index.Runs) > 1 {
			prev := rep.run
			lm("report-lm-batch", tr("reports.batch.title"), func() { rep.batchOverviewView(facets) })
			rptWhen(rep.run != prev || s.openedReport != rep, func() { sweepID = s.findSweepIDForOpenedReport() })
		}
		run = rep.index.Runs[rep.run]
		reportMetrics(run)
		if len(run.SVGOutputs) > 0 {
			lm("report-lm-svg", tr("reports.svg.title"), func() { s.reportSVGSection(rep, run) })
		} else {
			s.reportSVGSection(rep, run)
		}
		reportTelemetryBand(run)
		lm("report-lm-categories", tr("reports.tables.categories.title"), func() { rep.categoryView(run) })
		lm("report-lm-profile", tr("reports.detail.profile.title"), func() {
			responsiveHost(func(w float32) {
				if compactForWidth(w, defaultCompactContainerWidth) {
					vStack(t.Space.Rel.Group, func() { reportProfileView(run); s.reportSourceView(rep, run, sweepID) })
					return
				}
				cw := max(float32(200), (w-t.Space.Rel.Group)/2)
				ui.Box().Style(style.Width(style.Fill), style.MinWidth(0), style.Columns(style.Repeat(2, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
					withContainerWidthHint(cw, func() { reportProfileView(run) })
					withContainerWidthHint(cw, func() { s.reportSourceView(rep, run, sweepID) })
				})
			})
		})
		if s.openedReport != nil {
			lm("report-lm-requests", tr("reports.tables.requests.title"), func() { rep.requestView(run) })
			s.reportCaseDrawer(rep, run)
		}
	})
}

func (s *viewState) reportHeaderCard(rep *reportViewState, facets reportBatchFacets, sweepID string) {
	t, run, ref := design.TokensOf(), rep.index.Runs[rep.run], rep.reference
	cardColumn(t.Space.Rel.Group, func() {
		header := ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group))
		header.Children(func() {
			modelIconBox(s.modelIconHint(reportModel(run)), 38, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding))
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				var builders []func()
				var labels []string
				addB := func(lbl, key string, fn func()) {
					labels = append(labels, lbl)
					builders = append(builders, func() { ui.Box().Key(key).Style(style.NoShrink(true), siblingPositionTransition()).Children(fn) })
				}
				if stop := run.Summary.StopReason; stop != "" {
					lbl, kind := stopReasonLabelFor(stop), stopReasonStateKind(stop)
					addB(lbl, "report-hdr-stop", func() { smBadge(lbl, kind, badgeDot) })
				}
				if run.Diagnostic {
					lbl := tr("reports.detail.diagnostic_badge")
					addB(lbl, "report-hdr-diag", func() { smBadge(lbl, design.StateWarning, badgeSoft) })
				}
				if sweepID != "" {
					onOpen := func() { s.openSweepFromReports(sweepID, ref); notifyActiveView() }
					addB(tr("sweep.history.badge"), "report-hdr-sweep", func() { reportSweepHistoryBadge("report-detail-sweep-"+ref, onOpen) })
				}
				if excl := strings.TrimSpace(s.reportExclusivity(ref)); excl == core.ExclusivityExclusive || excl == core.ExclusivityExternal {
					labels = append(labels, tr(pick(excl == core.ExclusivityExclusive, "reports.exclusivity.exclusive", "reports.exclusivity.external")))
					builders = append(builders, func() { collapseExclusivityBadge("report-hdr-excl-"+ref, excl) })
				}
				if len(builders) > 0 {
					hidden := pick(len(labels) > 3, labels[min(3, len(labels)):], []string(nil))
					hWrapCenter(t.Space.Rel.Tight, func() { capBadges(builders, 3, strings.Join(hidden, tr("common.list_separator"))) }).Style(style.MinHeight(badgeRowMinHeight()))
				}
				id, eng, backend, cpu, bundle := displayName(ref), reportRunEngine(run), core.ComputeBackendLabel(run.Profile.Engine.Backend), strings.TrimSpace(emptyText(run.Profile.Machine.CPU)), strings.TrimSpace(run.Facets.BundleLabel)
				rawRID := strings.TrimSpace(run.Source.RunID)
				rid := pick(len(rep.index.Runs) == 1 && rawRID != "" && rawRID != id, rawRID, "")
				emitID := func(v string) func() {
					return func() {
						rptCell(v, t.Type.Caption, t.Color.FgSecondary, false, true, true, true, v).Style(style.MaxWidth(style.Percent(100)))
					}
				}
				capPart := func(txt string) func() {
					return func() { captionNum(txt).Style(style.MinWidth(0), style.SingleLine(true)) }
				}
				parts := rptPushIf(nil, bundle != "", capPart(reportText(bundle)))
				parts = rptPushIf(parts, eng != "", func() {
					hCenter(t.Space.Rel.Atomic, func() { renderBrandEngineIcon(eng, 12, t.Color.FgSecondary); capPart(eng)() }).Style(style.MinWidth(0))
				})
				parts = rptPushIf(parts, backend != "", capPart(backend))
				rptDotJoin(rptPushIf(rptPushIf(append(parts, emitID(id)), rid != "", emitID(rid)), cpu != "", func() { captionNum(cpu).Style(style.MinWidth(0)).Selectable() }))
			})
			rptWhen(len(rep.index.Runs) > 1, func() { rep.runPicker(facets) })
		})
		s.renderReportCommunityShare(header, ref, &rep.index.Runs[rep.run])
	})
}

func reportSectionCard(icon func() *ui.SVG, title string, trailing, body func()) {
	t := design.TokensOf()
	cardColumn(t.Space.Rel.Group, func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			rptWhen(icon != nil, func() { rptIcon(icon, 15, t.Color.FgSecondary) })
			heading(title, 2)
			rptWhen(trailing != nil, func() { rptGrow(); trailing() })
		}).Style(style.Width(style.Fill))
		rptWhen(body != nil, body)
	})
}

func reportProfileView(run core.ReportRun) {
	t := design.TokensOf()
	reportSectionCard(remixicon.Cpu, tr("reports.detail.profile.title"), nil, func() {
		eng := cmp.Or(reportRunEngine(run), pick(run.Profile.Engine.Adapter == "local_openai_v1", tr("reports.detail.profile.openai_compatible"), run.Profile.Engine.Adapter))
		back := cmp.Or(core.ComputeBackendLabel(run.Profile.Engine.Backend), strings.ToUpper(run.Profile.Engine.Backend))
		engVal := pick(run.Threads != nil, trf("reports.detail.profile.engine_value", "engine", reportText(eng), "backend", reportText(back), "threads", reportNumber(run.Threads)), reportText(eng)+" · "+reportText(back))
		m, cpu := run.Profile.Machine, emptyText(run.Profile.Machine.CPU)
		svgHW, _ := resolveBrandHardwareIcon(cpu)
		items := rptPushIf([]factGridItem{{Label: tr("common.model"), Value: reportModel(run)}, {Label: tr("common.engine"), Value: engVal, Leading: rptFn(strings.TrimSpace(eng) != "", func() { renderBrandEngineIcon(eng, 14, t.Color.FgPrimary) }), Monospace: true}}, rptPtr(run.ContextSize) > 0, factGridItem{Label: tr("common.context_length"), Value: formatContextTokens(rptPtr(run.ContextSize)), Monospace: true})
		items = append(items,
			factGridItem{Label: tr("reports.detail.profile.machine"), Value: trf("reports.detail.profile.machine_value", "cpu", reportText(cpu), "cores", reportNumber(m.LogicalCPUs), "memory", reportScaled(m.MemoryTotalBytes, 1<<30, "GiB")), Leading: rptFn(cpu != "" && svgHW != nil, func() { renderBrandHardwareIcon(cpu, 14, remixicon.Cpu, t.Color.FgPrimary) }), Monospace: true},
			factGridItem{Label: tr("common.task_set"), Value: pick(strings.TrimSpace(run.Facets.BundleLabel) != "", displayValue(run.Facets.BundleLabel), "")},
		)
		factGrid(items)
	})
}

type reportBatchFacets struct {
	multiModel, multiEngine, multiContext, multiBundle, allDecodeSpeed, hasOSOps, allOSOps bool
	comboCounts                                                                            map[string]int
}

func analyzeReportBatch(runs []core.ReportRun) reportBatchFacets {
	f := reportBatchFacets{allDecodeSpeed: len(runs) > 0, comboCounts: make(map[string]int, len(runs))}
	models, engines, contexts, bundles := map[string]bool{}, map[string]bool{}, map[int64]bool{}, map[string]bool{}
	anyOS, allOS := false, len(runs) > 0
	for _, run := range runs {
		m, e, c, b := reportModel(run), reportRunEngine(run), rptPtr(run.ContextSize), strings.TrimSpace(run.Facets.BundleLabel)
		rptWhen(m != "" && m != "—", func() { models[m] = true })
		rptWhen(e != "", func() { engines[e] = true })
		rptWhen(c > 0, func() { contexts[c] = true })
		rptWhen(b != "", func() { bundles[b] = true })
		f.allDecodeSpeed = f.allDecodeSpeed && run.Dashboard.Throughput != nil && run.Dashboard.Throughput.DecodeTokensPerSecond != nil
		hasOS := osOpsBreakdownFromCategories(run.Dashboard.Categories).Any
		anyOS, allOS = anyOS || hasOS, allOS && (hasOS || isOSOpsSuite(run.Facets.BundleLabel))
		f.comboCounts[reportRunComboKey(run)]++
	}
	f.multiModel, f.multiEngine, f.multiContext, f.multiBundle, f.hasOSOps, f.allOSOps = len(models) > 1, len(engines) > 1, len(contexts) > 1, len(bundles) > 1, anyOS, anyOS && allOS
	return f
}
func reportRunComboKey(run core.ReportRun) string {
	return fmt.Sprintf("%s\x00%s\x00%d\x00%s", reportModel(run), reportRunEngine(run), rptPtr(run.ContextSize), strings.TrimSpace(run.Facets.BundleLabel))
}
func reportRunEngine(run core.ReportRun) string { return core.ReportEngineDisplay(run.Profile.Engine) }
func reportModel(run core.ReportRun) string {
	return pick(rptPtr(run.Profile.Title) != "", displayValue(rptPtr(run.Profile.Title)), reportText(run.Model))
}
func shortRunIDTime(runID string) string {
	trimmed := strings.TrimSpace(runID)
	if prefix, _, _ := strings.Cut(trimmed, "-"); prefix != "" {
		if ts, err := time.Parse("20060102T150405Z", prefix); err == nil {
			return ts.Local().Format("01-02 15:04:05")
		}
	}
	return pick(len(trimmed) > 16, trimmed[:min(12, len(trimmed))]+"…", trimmed)
}
func countsRatio(num, den *int64) (float64, bool) {
	if num == nil || rptPtr(den) <= 0 {
		return 0, false
	}
	return float64(*num) / float64(*den), true
}
func reportRunDotColor(run core.ReportRun) style.Color {
	if r, ok := countsRatio(run.Dashboard.Quality.Numerator, run.Dashboard.Quality.Denominator); ok {
		return reportQualityDotColor(run.Dashboard.Quality, r)
	}
	return design.TokensOf().Color.BorderStrong
}
func reportRunSpeedValue(run core.ReportRun, preferDecode bool) *float64 {
	if tp := run.Dashboard.Throughput; tp != nil {
		return pick(preferDecode, tp.DecodeTokensPerSecond, tp.OutputTokensPerSecond)
	}
	return nil
}
func reportRunScoreSummaryFor(run core.ReportRun) string {
	if q := run.Dashboard.Quality; q.Numerator != nil && rptPtr(q.Denominator) > 0 {
		r, _ := countsRatio(q.Numerator, q.Denominator)
		counts := reportRate(q.StudioCounts)
		return pick(q.Complete, fmt.Sprintf("%.1f%% (%s)", r*100, strings.ReplaceAll(counts, " ", "")), counts)
	}
	if run.Dashboard.Latency.P50 != nil {
		return reportScaled(run.Dashboard.Latency.P50, 1000, "s")
	}
	return pick(rptPtr(run.Summary.CompletionRate.Denominator) > 0, reportRate(run.Summary.CompletionRate), "—")
}
func reportRunCompactMetricFor(run core.ReportRun, preferDecode bool) string {
	var parts []string
	if r, ok := countsRatio(run.Dashboard.Quality.Numerator, run.Dashboard.Quality.Denominator); ok {
		parts = append(parts, pick(run.Dashboard.Quality.Complete, fmt.Sprintf("%.1f%%", r*100), strings.ReplaceAll(reportRate(run.Dashboard.Quality.StudioCounts), " ", "")))
	}
	if sp := reportRunSpeedValue(run, preferDecode); sp != nil {
		parts = append(parts, reportDecimal(*sp)+" tok/s")
	} else if len(parts) == 0 && run.Dashboard.Latency.P50 != nil {
		parts = append(parts, reportScaled(run.Dashboard.Latency.P50, 1000, "s"))
	}
	return strings.Join(parts, " · ")
}
func reportRunSubtitleParts(run core.ReportRun, facets reportBatchFacets) []string {
	parts := appendNonEmpty(nil, cmp.Or(reportRunEngine(run), core.ComputeBackendLabel(run.Profile.Engine.Backend)))
	parts = rptPushIf(parts, rptPtr(run.ContextSize) > 0, formatContextTokens(rptPtr(run.ContextSize)))
	parts = rptPushIf(parts, facets.multiBundle && strings.TrimSpace(run.Facets.BundleLabel) != "", displayValue(run.Facets.BundleLabel))
	return pick(facets.comboCounts[reportRunComboKey(run)] > 1 || len(parts) == 0, appendNonEmpty(parts, shortRunIDTime(run.Source.RunID)), parts)
}
func reportRunLabelFor(index int, run core.ReportRun, facets reportBatchFacets) string {
	parts := append(rptPushIf([]string{}, index >= 0, fmt.Sprintf("#%d", index+1)), reportModel(run))
	return strings.Join(appendNonEmpty(append(parts, reportRunSubtitleParts(run, facets)...), reportRunCompactMetricFor(run, facets.allDecodeSpeed)), " · ")
}

func orderedBatchRunIndices(runs []core.ReportRun, sortMode int, preferDecode bool) []int {
	indices := make([]int, len(runs))
	for i := range runs {
		indices[i] = i
	}
	if sortMode == batchOverviewSortDefault {
		return indices
	}
	cmpQ := func(a, b int) int {
		qa, qb := runs[a].Dashboard.Quality, runs[b].Dashboard.Quality
		oka, okb := qa.Complete && qa.Numerator != nil && rptPtr(qa.Denominator) > 0, qb.Complete && qb.Numerator != nil && rptPtr(qb.Denominator) > 0
		if oka != okb {
			return pick(oka, -1, 1)
		}
		return pick(!oka, 0, cmp.Compare(float64(rptPtr(qb.Numerator))/float64(max(1, rptPtr(qb.Denominator))), float64(rptPtr(qa.Numerator))/float64(max(1, rptPtr(qa.Denominator)))))
	}
	cmpS := func(a, b int) int {
		return cmpDescFloatPtr(reportRunSpeedValue(runs[a], preferDecode), reportRunSpeedValue(runs[b], preferDecode))
	}
	slices.SortStableFunc(indices, func(a, b int) int {
		return pick(sortMode == batchOverviewSortSpeed, cmp.Or(cmpS(a, b), cmpQ(a, b), cmp.Compare(a, b)), cmp.Or(cmpQ(a, b), cmpS(a, b), cmp.Compare(a, b)))
	})
	return indices
}

func stopReasonStateKind(raw string) design.StateKind {
	return rptMap(stopReasonKinds, raw, design.StateNeutral)
}
func stopReasonLabelFor(raw string) string {
	switch raw {
	case "":
		return "—"
	case "plan_finished", "completed":
		return tr("common.state.completed")
	case "cancelled":
		return tr("reports.stop_reason.user_cancelled")
	default:
		return rptMsg("reports.stop_reason.", raw, raw)
	}
}

func (r *reportViewState) selectRun(index int) {
	if r.index == nil || index < 0 || index >= len(r.index.Runs) || index == r.run {
		return
	}
	r.run, r.runQuery, r.requestsPage, r.requestsQuery, r.requestsFilter = index, "", 0, "", ""
	r.categories = pageTableState{lastViewportW: r.categories.lastViewportW, lastWinW: r.categories.lastWinW, lastWinH: r.categories.lastWinH}
	r.requests = pageTableState{lastViewportW: r.requests.lastViewportW, lastWinW: r.requests.lastWinW, lastWinH: r.requests.lastWinH}
	r.detailCaseOpen, r.detailCaseIndex, r.svgIndex = false, -1, 0
	r.releaseSVGStage()
}

func (r *reportViewState) runPicker(facets reportBatchFacets) {
	c, t, runs := ui.Current(), design.TokensOf(), r.index.Runs
	pickerLabel, cur := tr("reports.detail.select_run"), runs[r.run]
	tParts := rptPushIf(rptPushIf(rptPushIf([]string{reportModel(cur)}, reportRunEngine(cur) != "" && (facets.multiEngine || !facets.multiModel), reportRunEngine(cur)), rptPtr(cur.ContextSize) > 0 && facets.multiContext, formatContextTokens(rptPtr(cur.ContextSize))), facets.multiBundle && strings.TrimSpace(cur.Facets.BundleLabel) != "", displayValue(cur.Facets.BundleLabel))
	tParts = pick(facets.comboCounts[reportRunComboKey(cur)] > 1, appendNonEmpty(tParts, shortRunIDTime(cur.Source.RunID)), tParts)
	curTitle, curMetric := strings.Join(tParts, " · "), reportRunCompactMetricFor(cur, facets.allDecodeSpeed)
	leadRun := func(run core.ReportRun, idx int, iconSz float32) {
		rptDot(reportRunDotColor(run))
		mutedNum(fmt.Sprintf("#%d", idx+1)).Style(style.MinWidth(currentTheme().Rem(2.4)), style.SingleLine(true), style.NoShrink(true))
		rptBox(iconSz+1, iconSz+1, func() { renderBrandModelIcon(reportModel(run), iconSz) })
	}
	design.TooltipGroup(ui.Row().Style(style.Wrap(true), style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
		secondaryCaption(pickerLabel).Style(style.SingleLine(true), style.NoShrink(true)).Role(ui.RoleNone)
		selectRun := studioSelect(&r.run)
		ui.Watch(selectRun.selected.Get, func(idx, prev int) {
			if idx != prev {
				r.selectRun(idx)
			}
		})
		selectRun.Trigger.Key("report-run-picker").Style(style.Width(280), style.MaxWidth(style.Percent(100))).Label(pickerLabel).Value(reportRunLabelFor(r.run, cur, facets))
		querySig := bindSignal(&r.runQuery, false)
		clearQ := func() { r.runQuery = ""; querySig.Set("") }
		ui.Watch(selectRun.Open, func(open, prev bool) { rptWhen(prev && !open && querySig.Peek() != "", clearQ) })
		var triggerEl ui.Element
		selectRun.Trigger.Children(func() {
			hCenter(t.Space.Rel.Tight, func() {
				leadRun(cur, r.run, 14)
				triggerEl = ui.Text(curTitle).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				rptWhen(curMetric != "", func() { rptCap(curMetric).Style(style.NoShrink(true)) })
			}).Style(style.Width(style.Fill), style.MinWidth(0))
		})
		tooltipOnParentIfTruncated(selectRun.Trigger, triggerEl, curTitle, t.Type.Caption, 700)
		selectRun.Popup(func(panel ui.Element) {
			winW := c.Size().Get().Width
			popupMaxW := pick(winW > 0, min(float32(560), max(float32(260), winW-32)), float32(560))
			panel.Style(style.MinWidth(min(float32(440), popupMaxW)), style.MaxWidth(popupMaxW))
			vStack(t.Space.Rel.Atomic, func() {
				if len(runs) >= 6 {
					selectRun.SelectParts.SearchField(querySig).Placeholder(tr("reports.detail.search_runs_placeholder")).Label(tr("reports.detail.search_runs_aria"))
				}
				verticalFadeScroll("report-run-picker", 320, pickerLabel, func() {
					ui.Dynamic(func() {
						q, matched := querySig.Get(), 0
						vStack(t.Space.Rel.Atomic, func() {
							for i, run := range runs {
								ctxTok := pick(rptPtr(run.ContextSize) > 0, formatContextTokens(rptPtr(run.ContextSize)), "")
								if !selectQueryMatches(q, fmt.Sprintf("#%d", i+1), reportModel(run), run.Model, reportRunEngine(run), run.Facets.BundleLabel, run.Source.RunID, run.Profile.Engine.Backend, ctxTok) {
									continue
								}
								matched++
								selFlag, sub, scoreLine, modelText := i == r.run, strings.Join(reportRunSubtitleParts(run, facets), " · "), reportRunScoreSummaryFor(run), reportModel(run)
								sp := reportRunSpeedValue(run, facets.allDecodeSpeed)
								perfLine := strings.Join(appendNonEmpty(nil, pick(sp != nil, reportDecimal(rptPtr(sp))+" tok/s", ""), pick(run.Dashboard.SampledPeakRSSBytes != nil, reportScaled(run.Dashboard.SampledPeakRSSBytes, 1<<30, "GiB"), "")), " · ")
								item := selectRun.Item(i).Label(reportRunLabelFor(i, run, facets))
								var titleEl, subEl ui.Element
								item.Children(func() {
									hCenter(t.Space.Rel.Tight, func() {
										leadRun(run, i, 15)
										vGrow(t.Space.Rel.Atomic, func() {
											titleEl = ui.Text(modelText).Style(rptPushIf([]style.Attr{style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)}, selFlag, style.FontWeight(style.Bold))...).TruncateMiddle()
											rptWhen(sub != "", func() { subEl = captionNum(sub).Style(style.MinWidth(0), style.SingleLine(true)) })
										})
										ui.Column().Style(style.NoShrink(true), style.Align(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
											rptNum(scoreLine, t.Type.Caption, true, false)
											rptWhen(perfLine != "", func() { rptCap(perfLine) })
										})
										rptBox(14, 0, func() { rptWhen(selFlag, func() { rptIcon(remixicon.Check, 13, t.Color.Accent).Role(ui.RoleNone) }) })
									}).Style(style.Width(style.Fill), style.MinWidth(0))
								})
								tips := rptPushIf(rptPushIf([]string(nil), isElementTextTruncated(titleEl, modelText, modelText, t.Type.Body, pick(selFlag, 700, 400)), modelText), sub != "" && isElementTextTruncated(subEl, sub, sub, t.Type.Caption, 400), sub)
								rptWhen(len(tips) > 0, func() { design.Tooltip(item, strings.Join(tips, "\n")) })
							}
						})
						if matched == 0 {
							ui.Box().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
								prettyText(tr("reports.detail.search_runs_empty")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
							})
						}
					})
				})
			})
		})
		rptClick(outlineIconButton(remixicon.ArrowLeft, tr("reports.detail.prev_run")).Disabled(r.run <= 0), func() { r.selectRun(r.run - 1) })
		rptClick(outlineIconButton(remixicon.ArrowRight, tr("reports.detail.next_run")).Disabled(r.run >= len(runs)-1), func() { r.selectRun(r.run + 1) })
	})
}

func (r *reportViewState) batchOverviewView(facets reportBatchFacets) {
	c, t, runs := ui.Current(), design.TokensOf(), r.index.Runs
	if len(runs) <= 1 {
		return
	}
	trailing := func() {
		design.TooltipGroup(ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.NoShrink(true)), func() {
			ui.Box().Key("batch-overview-count").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() { smBadge(trf("reports.list.run_count", "count", len(runs)), design.StateNeutral, badgeSoft) })
			if !r.overviewCollapsed {
				sortOpts := []design.NativeSelectOption[int]{{Value: batchOverviewSortDefault, Label: tr("reports.batch.sort_default")}, {Value: batchOverviewSortQuality, Label: tr("reports.batch.sort_quality")}, {Value: batchOverviewSortSpeed, Label: tr("reports.batch.sort_speed")}}
				ui.Box().Key("batch-overview-sort").Style(style.NoShrink(true), collapseTransition()).Children(func() { segmentedControl(tr("reports.batch.sort_aria"), &r.overviewSort, sortOpts) })
			}
			togBtn := outlineIconButton(pick(r.overviewCollapsed, remixicon.ChevronDown, remixicon.ChevronUp), tr(pick(r.overviewCollapsed, "reports.batch.expand", "reports.batch.collapse"))).Expanded(!r.overviewCollapsed)
			ui.Box().Key("batch-overview-toggle").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() { rptClick(togBtn, func() { r.overviewCollapsed = !r.overviewCollapsed }) })
		})
	}
	reportSectionCard(remixicon.List, tr("reports.batch.title"), trailing, func() {
		collapseReveal("report-batch-overview-body", !r.overviewCollapsed, 0, func() {
			rem, ordered := c.Theme().Rem, orderedBatchRunIndices(runs, r.overviewSort, facets.allDecodeSpeed)
			numC := func(k string, w, mw float32) ui.TableColumn {
				return numericColumnOf(ui.TableColumn{Title: tr(k), Width: rem(w), MinWidth: rem(mw)})
			}
			cols := []ui.TableColumn{numericColumnOf(ui.TableColumn{Title: "#", Width: rem(4.2)}), {Title: tr("common.model"), MinWidth: rem(18)}, {Title: tr("common.engine"), Width: rem(10.5), MinWidth: rem(9.5)}}
			colBundle, colOS := -1, -1
			if facets.multiBundle {
				colBundle = len(cols)
				cols = append(cols, ui.TableColumn{Title: tr("common.task_set"), Width: rem(9.5), MinWidth: rem(8.5)})
			}
			colQuality, qW := len(cols), pick(facets.multiBundle && facets.hasOSOps && !facets.allOSOps, float32(22), float32(11.5))
			cols = append(cols, numC("reports.metrics.answer_pass", qW, qW))
			if facets.allOSOps {
				colOS = len(cols)
				for _, p := range canonicalOSOpsPlatforms {
					cols = append(cols, numC(p.LabelKey, 8, 7.5))
				}
			}
			colSpeed := len(cols)
			cols = append(cols, numC(pick(facets.allDecodeSpeed, "common.col.decode_tps", "reports.throughput.output_tokens_per_sec"), 12, 10.5), numC("common.metric.median_latency", 9.5, 8.5), numC("common.metric.process_memory", 8.5, 7.5))
			r.overview.selectedKey = r.run
			selectableTable(&r.overview, func(row int) any { return ordered[row] }, func(row int) string { return reportRunLabelFor(ordered[row], runs[ordered[row]], facets) })
			rptInset(func() {
				pageTable(&r.overview, tr("reports.batch.aria_label"), cols, len(ordered), func(row, col int) {
					idx := ordered[row]
					run := runs[idx]
					switch {
					case col == 0:
						hCenter(t.Space.Rel.Atomic, func() { rptDot(reportRunDotColor(run)); rptCap(fmt.Sprintf("#%d", idx+1)) })
					case col == 1:
						base := reportModel(run)
						name := base + pick(facets.comboCounts[reportRunComboKey(run)] > 1 && shortRunIDTime(run.Source.RunID) != "", " · "+shortRunIDTime(run.Source.RunID), "")
						hCenter(t.Space.Rel.Tight, func() {
							rptBox(15, 15, func() { renderBrandModelIcon(base, 14) })
							rptCell(name, 0, style.Color{}, idx == r.run, true, true, false, name).Style(style.Grow(1))
						}).Style(style.Width(style.Fill), style.MinWidth(0))
					case col == 2:
						rawEng := reportRunEngine(run)
						eng := cmp.Or(rawEng, core.ComputeBackendLabel(run.Profile.Engine.Backend))
						if rptPtr(run.ContextSize) > 0 && facets.multiContext {
							eng = strings.Join(appendNonEmpty(nil, eng, formatContextTokens(rptPtr(run.ContextSize))), " · ")
						}
						fg, disp := pick(eng == "", t.Color.FgTertiary, t.Color.FgSecondary), cmp.Or(eng, "—")
						txt := func() { rptCell(disp, t.Type.Caption, fg, false, true, true, false, eng) }
						if rawEng != "" {
							hCenter(t.Space.Rel.Atomic, func() { renderBrandEngineIcon(rawEng, 13, fg); txt() }).Style(style.Width(style.Fill), style.MinWidth(0))
						} else {
							txt()
						}
					case col == colBundle:
						b := reportText(run.Facets.BundleLabel)
						rptCell(b, t.Type.Caption, pick(b == "—", t.Color.FgTertiary, t.Color.FgSecondary), false, false, true, false, pick(b != "—", b, ""))
					case col == colQuality:
						q := run.Dashboard.Quality
						ratio, ok := countsRatio(q.Numerator, q.Denominator)
						if !ok {
							rptNum("—", 0, false, true)
							return
						}
						hCenter(t.Space.Rel.Tight, func() {
							ui.Text(reportRunScoreSummaryFor(run)).Style(style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true))
							if facets.multiBundle && facets.hasOSOps && !facets.allOSOps {
								if inline := formatOSOpsInlineText(osOpsBreakdownFromCategories(run.Dashboard.Categories)); inline != "" {
									rptCell(inline, t.Type.Caption, t.Color.FgSecondary, false, true, true, false, inline).Style(style.Shrink(1))
									return
								}
							}
							reportRatioBar(ratio, 34, 4, pick(!q.Complete, t.Color.Active.Solid, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid)))
						}).Style(style.Width(style.Fill), style.MinWidth(0), style.Justify(style.End))
					case colOS >= 0 && col >= colOS && col < colOS+3:
						item := osOpsBreakdownFromCategories(run.Dashboard.Categories).Items[col-colOS]
						rptNum(formatBatchOSOpsCell(item, run.Dashboard.Quality.Complete), 0, false, !item.HasValue)
					case col >= colSpeed:
						vals := [3]string{pick(reportRunSpeedValue(run, facets.allDecodeSpeed) != nil, reportDecimal(rptPtr(reportRunSpeedValue(run, facets.allDecodeSpeed))), "—"), reportScaled(run.Dashboard.Latency.P50, 1000, "s"), reportScaled(run.Dashboard.SampledPeakRSSBytes, 1<<30, "GiB")}
						rptNum(vals[col-colSpeed], 0, false, false)
					}
				}).Key("report-batch-overview").Style(style.MaxHeight(currentTheme().Space(10)*6 + currentTheme().Space(9)))
			})
			rptOnRowSelect(&r.overview, len(ordered), func(idx int) {
				if chosen := ordered[idx]; chosen != r.run {
					r.selectRun(chosen)
					c.Post(notifyActiveView)
				}
			})
		})
	})
}

func reportNumber[T ~float64 | ~int64](v *T) string {
	return pick(v == nil, "—", fmt.Sprint(rptPtr(v)))
}
func reportText(v string) string { return pick(v == "", "—", displayValue(v)) }
func reportRate(rate core.ReportCounts) string {
	return reportNumber(rate.Numerator) + " / " + reportNumber(rate.Denominator)
}
func reportDecimal(v float64) string {
	return pick(v >= 0.01 || v <= -0.01, fmt.Sprintf("%.2f", v), strconv.FormatFloat(v, 'f', 4, 64))
}
func reportScaled[T ~float64 | ~int64](v *T, divisor float64, unit string) string {
	return pick(v == nil, "—", fmt.Sprintf("%.2f %s", float64(rptPtr(v))/divisor, unit))
}

func renderHorizontalRatioBar(ratio float64, barColor style.Color) {
	t := design.TokensOf()
	ui.Box().Style(style.Width(style.Fill), style.Height(4)).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		rad := r.H / 2
		p.Fill(r, t.Color.BorderDefault, rad)
		if fillW := r.W * float32(max(0, min(1, ratio))); fillW > 0 {
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: min(r.W, max(r.H, fillW)), H: r.H}, barColor, rad)
		}
	})
}

func reportMetrics(run core.ReportRun) {
	c, t, d := ui.Current(), design.TokensOf(), run.Dashboard
	q, comp := d.Quality, run.Summary.CompletionRate
	memReason := func(r *string) string { return rptMsg("reports.metrics.memory_reason.", emptyText(r), emptyText(r)) }
	exclNote := func(v *int64) string {
		return pick(rptPtr(v) > 0, trf("reports.metrics.excluded_count", "count", rptPtr(v)), "")
	}
	qR, qOk := countsRatio(q.Numerator, q.Denominator)
	qHasR, qVal, qDet, qK := q.Complete && qOk, reportRate(q.StudioCounts), tr("reports.metrics.answer_pass_detail"), design.StateSuccess
	if qHasR {
		qVal, qDet, qK = fmt.Sprintf("%.1f%%", qR*100), qVal+" · "+qDet, pick(qR < 0.5, design.StateWarning, design.StateSuccess)
	}
	cR, cHasR := countsRatio(comp.Numerator, comp.Denominator)
	cK := pick(!cHasR, design.StateInfo, pick(rptPtr(comp.Numerator) == rptPtr(comp.Denominator), design.StateSuccess, pick(cR < 0.5, design.StateWarning, design.StateInfo)))
	latN := pick[any](d.Latency.SampleCount != nil, rptPtr(d.Latency.SampleCount), reportNumber(d.Latency.SampleCount))
	metrics := []struct {
		ic                                    func() *ui.SVG
		ak, nk, rk                            design.StateKind
		label, value, detail, subDetail, note string
		hasRatio                              bool
		ratio                                 float64
	}{
		{remixicon.CircleCheck, qK, design.StateWarning, qK, tr("reports.metrics.answer_pass"), qVal, qDet, "", pick(!q.Complete, tr("reports.metrics.partial_scoring"), ""), qHasR, qR},
		{remixicon.Activity, cK, design.StateNeutral, cK, tr("reports.metrics.request_completion"), reportRate(comp), tr("reports.metrics.request_completion_detail"), "", exclNote(comp.Excluded), cHasR, cR},
		{remixicon.Clock, design.StateInfo, design.StateNeutral, design.StateNeutral, tr("common.metric.median_latency"), reportScaled(d.Latency.P50, 1000, "s"), trf("reports.metrics.valid_samples", "count", latN), pick(d.Latency.P95 != nil, "P95 "+reportScaled(d.Latency.P95, 1000, "s"), ""), exclNote(d.Latency.Excluded), false, 0},
		{remixicon.HardDrive, design.StateActive, design.StateNeutral, design.StateNeutral, tr("reports.metrics.peak_rss"), reportScaled(d.SampledPeakRSSBytes, 1<<30, "GiB"), trf("reports.metrics.min_system_available_detail", "value", strings.ReplaceAll(reportScaled(d.SampledMinimumAvailableBytes, 1<<30, "GiB"), " ", "\u00a0")), "", memReason(d.SampledPeakRSSReason), false, 0},
	}
	renderCell := func(i int) {
		m := metrics[i]
		missing := m.value == "—" || m.value == "— / —"
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.Surface)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				fg := pick(!missing && m.ak != design.StateNeutral, semanticAccentColor(design.StateScale(m.ak)), t.Color.FgTertiary)
				ui.Box().Style(style.NoShrink(true)).Children(func() { design.Icon(m.ic).Style(style.Width(13), style.Height(13), style.TextColor(fg)) })
				rptTip(m.label, 2, style.Grow(1))
			})
			rptNum(m.value, t.Type.MetricLarge, true, missing).Selectable()
			rptWhen(m.hasRatio, func() { renderHorizontalRatioBar(m.ratio, t.State.ForKind(m.rk)) })
			if m.detail != "" || m.subDetail != "" || m.note != "" {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					renderD := func(txt string) {
						prettyText(txt).Style(rptPushIf([]style.Attr{style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary)}, hasDigit(txt), style.FontFeatures("tnum"))...)
					}
					rptWhen(m.detail != "", func() { renderD(m.detail) })
					rptWhen(m.detail != "" && m.subDetail != "", func() { tertiaryCaption("·").Style(style.NoShrink(true), style.SingleLine(true)) })
					rptWhen(m.subDetail != "", func() { renderD(m.subDetail) })
					if m.note != "" {
						if c.ShapeText(m.note, style.FontSize(t.Type.Caption), 0).Width > 110 {
							el := ui.Text(m.note).Style(style.FontSize(t.Type.Caption), style.TextColor(pick(m.nk != design.StateNeutral, design.StateScale(m.nk).Fg, t.Color.FgSecondary)), style.MinWidth(0), style.MaxLines(2))
							design.TooltipIfTruncated(el, m.note, m.note, t.Type.Caption, false)
						} else {
							smBadge(m.note, m.nk, badgeSoft)
						}
					}
				}).Style(style.Width(style.Fill), style.MinWidth(0))
			}
		})
	}
	osOps, card := osOpsBreakdownFromCategories(d.Categories), design.ApplyMaterial(rptCol("", style.Gap(0)), design.MaterialCard)
	cols := gridColumnsForWidth(containerWidth(card, 0), 185, 1, 4)
	cols = pick(cols == 3, 2, cols)
	card.Children(func() {
		for row := 0; row < len(metrics); row += cols {
			rptWhen(row > 0, func() { cardDivider() })
			rptSplit("", false, min(len(metrics), row+cols)-row, func(i int) { renderCell(row + i) })
		}
		rptWhen(osOps.Any, func() { cardDivider(); renderReportOSOpsSummaryBand(osOps, q.Complete) })
	})
	if reason := memReason(d.MinimumAvailableReason); reason != "" {
		infoBanner(trf("reports.metrics.system_available_memory_note", "reason", reason))
	}
	if q.Numerator == nil && q.Denominator == nil && comp.Numerator == nil && comp.Denominator == nil && d.Latency.P50 == nil && d.SampledPeakRSSBytes == nil {
		prettyText(tr("reports.metrics.no_summary")).Style(style.TextColor(style.Palette.TextMuted))
	}
}

func reportStatRow(label, value string, muted bool) {
	c, t := ui.Current(), design.TokensOf()
	isMuted := muted || value == "" || value == "—"
	lblW := min(float32(160), float32(math.Ceil(float64(c.ShapeText(label, style.FontSize(t.Type.Caption), 0).Width)))+2)
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
		el := secondaryCaption(label).Style(style.Grow(1), style.MinWidth(lblW), style.SingleLine(true))
		design.TooltipIfTruncated(el, label, label, t.Type.Caption, false)
		ui.Text(value).Style(rptPushIf([]style.Attr{style.FontFeatures("tnum"), style.TextColor(pick(isMuted, t.Color.FgTertiary, t.Color.FgPrimary)), style.MinWidth(0)}, !isMuted, style.FontWeight(style.Bold))...).Selectable().Label(trf("device.row.aria_label", "label", label, "value", value))
	})
}

func reportTelemetryBand(run core.ReportRun) {
	t := design.TokensOf()
	perSec := func(v *float64, r *string) string {
		if v == nil {
			return cmp.Or(rptMsg("reports.throughput.reason.", emptyText(r), emptyText(r)), "—")
		}
		return pick(*v == 0, "0", reportDecimal(*v))
	}
	fmtMs := func(v *float64) string { return pick(v == nil, "—", fmt.Sprintf("%.2f ms", rptPtr(v))) }
	card := design.ApplyMaterial(rptCol("", style.Gap(0)), design.MaterialCard)
	compact := isCompactContainer(card, 0)
	pane := func(ic func() *ui.SVG, title string, body func()) {
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.PaddingY, t.Card.PaddingX)).Children(func() {
			rptHeadingRow(ic, 14, t.Color.FgTertiary, title, 3).Style(style.Width(style.Fill))
			if body == nil {
				tertiaryCaption(tr("reports.metrics.not_measured"))
			} else {
				body()
			}
		})
	}
	tp, iv := run.Dashboard.Throughput, run.Dashboard.OutputBlockIntervals
	card.Children(func() {
		rptSplit("", compact, 2, func(i int) {
			if i == 0 {
				pane(remixicon.Gauge, tr("reports.throughput.title"), rptFn(tp != nil, func() {
					type tRow struct {
						k string
						v *float64
						r *string
					}
					rows := append(rptPushIf([]tRow{}, tp.DecodeTokensPerSecond != nil, tRow{"decode_tokens_per_sec", tp.DecodeTokensPerSecond, tp.DecodeTokensPerSecondReason}),
						tRow{"requests_per_sec", tp.RequestsPerSecond, tp.RequestsPerSecondReason}, tRow{"output_tokens_per_sec", tp.OutputTokensPerSecond, tp.OutputTokensPerSecondReason}, tRow{"goodput_per_sec", tp.GoodputPerSecond, tp.GoodputPerSecondReason})
					vStack(0, func() {
						for j, r := range rows {
							rptWhen(j > 0, func() { cardDivider() })
							reportStatRow(tr("reports.throughput."+r.k), perSec(r.v, r.r), r.v == nil)
						}
					})
				}))
				return
			}
			pane(remixicon.Clock, tr("reports.intervals.title"), rptFn(iv != nil, func() {
				p95 := pick(iv.P95 != nil, pick(iv.IntervalCount >= 20 && iv.IntervalCount < 100, trf("reports.intervals.p95_with_n", "value", fmtMs(iv.P95), "count", iv.IntervalCount), fmtMs(iv.P95)), pick(emptyText(iv.P95Reason) == "insufficient_samples", trf("reports.intervals.p95_insufficient_value", "value", "—"), "—"))
				vStack(0, func() {
					reportStatRow(tr("reports.intervals.median"), fmtMs(iv.P50), iv.P50 == nil)
					cardDivider()
					reportStatRow("P95", p95, iv.P95 == nil)
				})
				if raw := emptyText(iv.Reason); raw != "" {
					secondaryCaption(rptMsg("reports.intervals.reason.", raw, rptMsg("reports.throughput.reason.", raw, raw)))
				}
			}))
		})
	})
}

func categoryLabelFor(idOrLabel string) string {
	trimmed := strings.TrimSpace(idOrLabel)
	for _, p := range canonicalCategoryKeys {
		if trimmed != "" && (strings.EqualFold(trimmed, p[0]) || trimmed == l10n.T(l10n.LanguageZhHans, p[1]) || strings.EqualFold(trimmed, l10n.T(l10n.LanguageEn, p[1]))) {
			return tr(p[1])
		}
	}
	return trimmed
}

func (r *reportViewState) categoryView(run core.ReportRun) {
	c, t, cats := ui.Current(), design.TokensOf(), run.Dashboard.Categories
	catBadge := func() {
		smBadge(trf("reports.tables.categories.count", "count", len(cats)), design.StateNeutral, badgeSoft)
	}
	reportSectionCard(remixicon.Layers, tr("reports.tables.categories.title"), rptFn(len(cats) > 0, catBadge), func() {
		if len(cats) == 0 {
			secondaryCaption(tr("reports.tables.categories.empty"))
			return
		}
		cols := rptPushIf([]ui.TableColumn{{Title: tr("common.col.category"), MinWidth: c.Theme().Rem(12)}, numericColumnOf(ui.TableColumn{Title: tr("reports.metrics.answer_pass_detail"), MinWidth: c.Theme().Rem(14)})},
			slices.ContainsFunc(cats, func(cat core.ReportCategory) bool { return cat.Rate.Excluded == nil || *cat.Rate.Excluded > 0 }),
			numericColumnOf(ui.TableColumn{Title: tr("reports.tables.col_excluded"), MinWidth: c.Theme().Rem(5)}))
		selectableTable(&r.categories, func(i int) any { return cats[i].ID }, func(i int) string { return cmp.Or(categoryLabelFor(cats[i].ID), categoryLabelFor(cats[i].Label)) })
		rptInset(func() {
			pageTable(&r.categories, tr("reports.tables.categories.aria_label"), cols, len(cats), func(row, col int) {
				cat := cats[row]
				switch col {
				case 0:
					lbl := categoryLabelFor(cat.ID)
					catLbl := reportText(pick(lbl == "" || lbl == cat.ID, cmp.Or(categoryLabelFor(cat.Label), lbl), lbl))
					hoverTooltipIfTruncated(ui.Text(catLbl).Style(style.FontWeight(style.Bold), style.MinWidth(0), style.SingleLine(true)), catLbl, catLbl, t.Type.Body, 700)
				case 1:
					hCenter(t.Space.Rel.Tight, func() {
						ui.Text(reportRate(cat.Rate)).Style(style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true))
						if ratio, ok := countsRatio(cat.Rate.Numerator, cat.Rate.Denominator); run.Dashboard.Quality.Complete && ok {
							rptCap(fmt.Sprintf("%.0f%%", ratio*100)).Style(style.NoShrink(true))
							reportRatioBar(ratio, 64, 6, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid))
						}
					})
				case 2:
					ui.Text(reportNumber(cat.Rate.Excluded)).Style(style.FontFeatures("tnum"), style.TextColor(pick(rptPtr(cat.Rate.Excluded) > 0, design.StateScale(design.StateWarning).Fg, t.Color.FgTertiary)), style.SingleLine(true))
				}
			}).Key("report-categories").Style(style.MaxHeight(currentTheme().Space(10)*8 + currentTheme().Space(9)))
		})
	})
}

func reportQualityBadgeKind(v *string) (design.StateKind, bool) {
	if v == nil {
		return design.StateNeutral, false
	}
	k, ok := qualityBadgeKinds[*v]
	return k, ok
}
func reportQualityFor(v *string) string {
	if v == nil {
		return "—"
	}
	switch *v {
	case "pass", "fail", "unscorable", "not_scored", "not_applicable":
		return tr("reports.quality." + *v)
	default:
		return reportText(*v)
	}
}

func (r *reportViewState) requestView(run core.ReportRun) {
	c, t, reqs := ui.Current(), design.TokensOf(), run.Requests
	type idxReq struct {
		orig int
		req  core.ReportRequest
	}
	filter := func() (out []idxReq) {
		for i, req := range reqs {
			qRaw := emptyText(req.Quality)
			if (r.requestsFilter == "pass" || r.requestsFilter == "fail" || r.requestsFilter == "unscorable") && qRaw != r.requestsFilter {
				continue
			}
			if selectQueryMatches(r.requestsQuery, req.CaseID+" "+req.CategoryLabel+" "+categoryLabelFor(req.CategoryLabel)+" "+req.State+" "+qRaw) {
				out = append(out, idxReq{i, req})
			}
		}
		return out
	}
	total, filtered := len(reqs), filter()
	pages := max(1, (len(filtered)+reportRequestPageSize-1)/reportRequestPageSize)
	r.requestsPage = min(max(0, r.requestsPage), pages-1)
	trailing := rptFn(total > 0, func() {
		design.TooltipGroup(ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			totLbl, maxP := trf("reports.tables.requests.total", "count", total), max(1, (total+reportRequestPageSize-1)/reportRequestPageSize)
			smBadge(pick(len(filtered) != total, fmt.Sprintf("%d / %s", len(filtered), totLbl), totLbl), design.StateNeutral, badgeSoft).Style(style.MinWidth(tabularSampleWidth(fmt.Sprintf("%d / %s", total, totLbl), c.Theme().Rem(.86), 400) + t.Space.Rel.Tight*2))
			pgW := tabularSampleWidth(trf("chart.table.page_status", "page", maxP, "totalPages", maxP, "count", total), t.Type.Caption, 400)
			pgTxt := trf("chart.table.page_status", "page", r.requestsPage+1, "totalPages", pages, "count", len(filtered))
			ui.Box().Style(style.MinWidth(pgW), style.NoShrink(true), style.Align(style.End)).Children(func() { rptCap(pgTxt) })
			renderPagerArrows(&r.requestsPage, pages, tr("common.pagination.prev_cases"), tr("common.pagination.next_cases"))
		})
	})
	reportSectionCard(remixicon.FileText, tr("reports.tables.requests.title"), trailing, func() {
		if total == 0 {
			secondaryCaption(tr("reports.tables.requests.empty"))
			return
		}
		hasScored, hasUnscorable := false, false
		for _, req := range reqs {
			q := emptyText(req.Quality)
			hasScored, hasUnscorable = hasScored || q == "pass" || q == "fail" || q == "unscorable", hasUnscorable || q == "unscorable"
		}
		clearF, active := func() { r.requestsQuery, r.requestsFilter, r.requestsPage = "", "", 0 }, strings.TrimSpace(r.requestsQuery) != "" || r.requestsFilter != ""
		if len(reqs) >= 5 || hasScored || active {
			prevQ, prevF := r.requestsQuery, r.requestsFilter
			_ = bindSignal(&r.requestsQuery, true, func(string) { r.requestsPage = 0 })
			_ = bindSignal(&r.requestsFilter, true, func(string) { r.requestsPage = 0 })
			hWrapCenter(t.Space.Rel.Tight, func() {
				searchQueryBox(&r.requestsQuery, tr("reports.tables.requests.search_placeholder"), 220)
				if hasScored || r.requestsFilter != "" {
					opts := rptPushIf([]design.NativeSelectOption[string]{{Value: "", Label: tr("dashboard.history.filter.all")}, {Value: "pass", Label: tr("reports.quality.pass")}, {Value: "fail", Label: tr("reports.quality.fail")}}, hasUnscorable || r.requestsFilter == "unscorable", design.NativeSelectOption[string]{Value: "unscorable", Label: tr("reports.quality.unscorable")})
					segmentedControl(tr("common.col.quality"), &r.requestsFilter, opts)
				}
				rptGrow()
				rptClick(outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Disabled(!active), clearF)
			}).Style(style.Width(style.Fill))
			rptWhen(r.requestsQuery != prevQ || r.requestsFilter != prevF, func() { r.requestsPage, filtered = 0, filter() })
		}
		rptCol("report-requests-body", style.MinHeight(240), sizeHeightTransition()).Children(func() {
			if len(filtered) == 0 {
				tableNoMatchEmptyState(func() { clearF(); notifyActiveView() })
				return
			}
			visible, _, _ := paginateSlice(filtered, &r.requestsPage, reportRequestPageSize)
			selectableTable(&r.requests, func(i int) any { return visible[i].orig }, func(i int) string { return visible[i].req.CaseID })
			rem := currentTheme().Rem
			cols := []ui.TableColumn{{Title: tr("common.col.case"), MinWidth: rem(14)}, {Title: tr("common.col.category"), MinWidth: rem(11.5)}, {Title: tr("reports.tables.col_execution"), MinWidth: rem(9.5)}, {Title: tr("common.col.quality"), MinWidth: rem(9.5)}, numericColumnOf(ui.TableColumn{Title: tr("reports.tables.col_latency"), MinWidth: rem(7.5)})}
			insetTableBox("", false, func() {
				pageTable(&r.requests, tr("reports.tables.requests.aria_label"), cols, len(visible), func(row, col int) {
					req := visible[row].req
					switch col {
					case 0:
						txt := reportText(req.CaseID)
						rptCell(txt, 0, style.Color{}, false, true, true, true, pick(req.CaseID != "", txt, ""))
					case 1:
						catLbl := categoryLabelFor(req.CategoryLabel)
						rptCell(reportText(catLbl), 0, pick(catLbl == "", t.Color.FgTertiary, t.Color.FgSecondary), false, false, false, false, pick(catLbl != "", reportText(catLbl), ""))
					case 2:
						smBadge(reportText(stateLabelFor(design.ContextLocale(), req.State)), caseStateKind(req.State), badgeDot)
					case 3:
						if kind, ok := reportQualityBadgeKind(req.Quality); ok {
							smBadge(reportQualityFor(req.Quality), kind, badgeSoft)
						} else {
							tertiaryCaption(reportQualityFor(req.Quality)).Style(style.SingleLine(true))
						}
					case 4:
						hCenter(t.Space.Rel.Atomic, func() {
							rptNum(reportScaled(req.LatencyMS, 1000, "s"), 0, false, req.LatencyMS == nil).Style(style.MinWidth(0))
							rptIcon(remixicon.ChevronRight, 14, t.Color.FgTertiary).Role(ui.RoleNone)
						}).Style(style.Width(style.Fill), style.Justify(style.End))
					}
				}).Key("report-requests").Style(style.MaxHeight(c.Theme().Space(10)*10 + c.Theme().Space(9)))
			})
			rptOnRowSelect(&r.requests, len(visible), func(idx int) { r.detailCaseIndex, r.detailCaseOpen = visible[idx].orig, true; c.Post(notifyActiveView) })
		})
	})
}

type svgStageView interface {
	loadHTML(html string)
	native() ui.NativeWebView
	destroy()
}
type mygoSVGStage struct{ view *mygo.WebView }

func (m *mygoSVGStage) loadHTML(html string) {
	rptWhen(m.view != nil && !m.view.IsDestroyed(), func() { m.view.Page().LoadHTML(html, "") })
}
func (m *mygoSVGStage) native() ui.NativeWebView {
	return pick(m.view != nil && !m.view.IsDestroyed(), ui.NativeWebView(m.view), nil)
}
func (m *mygoSVGStage) destroy() {
	rptWhen(m.view != nil && !m.view.IsDestroyed(), func() { m.view.Destroy() })
	m.view = nil
}

func ensureSVGNamespace(svg string) (string, bool) {
	off := pick(strings.HasPrefix(svg, "\ufeff"), len("\ufeff"), 0)
	body := svg[off:]
	dec := xml.NewDecoder(strings.NewReader(body))
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	var root xml.StartElement
	found := false
	for tok, err := dec.Token(); !found && err != io.EOF; tok, err = dec.Token() {
		if err != nil {
			return svg, true
		}
		root, found = tok.(xml.StartElement)
	}
	if !found || root.Name.Local != "svg" || (root.Name.Space != "" && root.Name.Space != svgNamespaceURI) {
		return "", false
	}
	if root.Name.Space == svgNamespaceURI {
		return svg, true
	}
	pos := off
	if p := svgLeadingProlog.FindStringIndex(body); p != nil {
		pos += p[1]
	}
	if !strings.HasPrefix(svg[pos:], "<svg") || pos+4 >= len(svg) || !strings.ContainsRune(">/ \t\n\r", rune(svg[pos+4])) {
		return svg, true
	}
	end, q := -1, byte(0)
	for i := pos + 4; i < len(svg) && end < 0; i++ {
		if ch := svg[i]; q != 0 {
			rptWhen(ch == q, func() { q = 0 })
		} else if ch == '\'' || ch == '"' {
			q = ch
		} else if ch == '>' {
			end = i
		}
	}
	if end < 0 {
		return svg, true
	}
	attrs := svg[pos+4 : end]
	for _, m := range svgRootAttrRe.FindAllStringSubmatchIndex(attrs, -1) {
		if attrs[m[2]:m[3]] == "xmlns" {
			return svg[:pos+4+m[4]+1] + svgNamespaceURI + svg[pos+4+m[5]-1:], true
		}
	}
	return svg[:pos+4] + svgDefaultNamespace + svg[pos+4:], true
}
func buildSVGPreviewHTML(svg string) (string, bool) {
	if len(svg) == 0 || len(svg) > inferyard.StudioMaxSVGBytes {
		return "", false
	}
	renderSVG, ok := ensureSVGNamespace(svg)
	if !ok {
		return "", false
	}
	doc := svgStageFramePrefix + base64.StdEncoding.EncodeToString([]byte(renderSVG)) + svgStageFrameSuffix
	return doc, len(doc) <= svgStageMaxHTML
}
func (s *viewState) createSVGStage() (svgStageView, error) {
	if s.newSVGStage != nil {
		return s.newSVGStage()
	}
	if s.win == nil {
		return nil, errors.New("window unavailable")
	}
	v, err := s.win.NewWebView(mygo.WebViewOptions{BackgroundColor: "#ffffff", ScrollToContainer: true, Page: mygo.PageOptions{Untrusted: true}})
	if err != nil {
		return nil, err
	}
	return &mygoSVGStage{view: v}, nil
}
func (s *viewState) ensureSVGStage(report *reportViewState, item core.ReportSVGOutput) bool {
	if item.Status != "ok" || item.SVG == nil {
		report.releaseSVGStage()
		return false
	}
	key := *item.SVG
	if report.svgLoadedKey == key {
		return report.svgStage != nil
	}
	doc, ok := buildSVGPreviewHTML(key)
	if !ok {
		report.releaseSVGStage()
		return false
	}
	if report.svgStage == nil {
		if report.svgStageErr {
			report.svgLoadedKey = key
			return false
		}
		stage, err := s.createSVGStage()
		if err != nil {
			report.svgStageErr, report.svgLoadedKey = true, key
			return false
		}
		report.svgStage = stage
	}
	report.svgLoadedKey = key
	report.svgStage.loadHTML(doc)
	return true
}

func svgCaseLatencyMS(run core.ReportRun, outputs []core.ReportSVGOutput, index int) *float64 {
	if index < 0 || index >= len(outputs) {
		return nil
	}
	target, occ := outputs[index].CaseID, 0
	for i := range index {
		occ += pick(outputs[i].CaseID == target, 1, 0)
	}
	for _, reqSVG := range []bool{true, false} {
		for seen, i := 0, 0; i < len(run.Requests); i++ {
			if req := run.Requests[i]; req.CaseID == target && (!reqSVG || req.CategoryLabel == svgCategoryLabel) {
				if seen == occ {
					if req.LatencyMS != nil {
						return req.LatencyMS
					}
					break
				}
				seen++
			}
		}
	}
	return nil
}

type svgSourceScrollKey struct{ key string }

func (s *viewState) reportSVGSection(rep *reportViewState, run core.ReportRun) {
	t, outputs := design.TokensOf(), run.SVGOutputs
	if len(outputs) == 0 {
		rep.releaseSVGStage()
		if slices.ContainsFunc(run.Requests, func(req core.ReportRequest) bool {
			return req.CategoryLabel == svgCategoryLabel || strings.EqualFold(strings.TrimSpace(req.CategoryLabel), "svg")
		}) {
			reportSectionCard(remixicon.Layers, tr("reports.svg.title"), nil, func() { infoBanner(tr("reports.svg.regenerate_hint")) })
		}
		return
	}
	rep.svgIndex = pick(rep.svgIndex < 0 || rep.svgIndex >= len(outputs), 0, rep.svgIndex)
	trailing := rptFn(len(outputs) > 1, func() {
		lbl := tr("reports.svg.select_case")
		hWrapCenter(t.Space.Rel.Tight, func() {
			secondaryCaption(lbl).Style(style.SingleLine(true), style.NoShrink(true)).Role(ui.RoleNone)
			picker, qSig, cur := studioSelect(&rep.svgIndex), ui.NewSignal(""), outputs[rep.svgIndex].CaseID
			picker.Trigger.Key("report-svg-picker")
			ui.Watch(picker.Open, func(open, prev bool) { rptWhen(prev && !open && qSig.Peek() != "", func() { qSig.Set("") }) })
			var curEl ui.Element
			picker.Trigger.Style(style.Width(220), style.MaxWidth(style.Percent(100))).Label(lbl).Value(cur).Children(func() {
				curEl = rptCell(cur, t.Type.Caption, style.Color{}, false, true, true, false, "").Style(style.Grow(1))
			})
			tooltipOnParentIfTruncated(picker.Trigger, curEl, cur, t.Type.Caption, 400)
			picker.Popup(func(ui.Element) {
				if len(outputs) >= selectSearchThreshold {
					ph := tr("common.select.search_placeholder")
					picker.SelectParts.SearchField(qSig).Placeholder(ph).Label(lbl + " · " + ph)
				}
				verticalFadeScroll("report-svg-case-list", 260, lbl, func() {
					ui.Dynamic(func() {
						q, matched := qSig.Get(), 0
						for i, it := range outputs {
							if !selectQueryMatches(q, it.CaseID) {
								continue
							}
							matched++
							itemEl := picker.Item(i).Label(it.CaseID)
							var txtEl ui.Element
							var ov bool
							itemEl.Children(func() { txtEl, ov = studioSelectItemRowFaded(it.CaseID, i == rep.svgIndex, false) })
							if ov {
								design.TooltipVisual(itemEl, it.CaseID)
							} else {
								tooltipOnParentIfTruncated(itemEl, txtEl, it.CaseID, t.Type.Body, pick(i == rep.svgIndex, 500, 400))
							}
						}
						rptWhen(matched == 0, func() { studioSelectNoMatch(q, len(outputs)) })
					})
				})
			})
		}).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
	})
	reportSectionCard(remixicon.Layers, tr("reports.svg.title"), trailing, func() {
		item := outputs[rep.svgIndex]
		sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				truncText(item.CaseID, t.Type.Body, 700, t.Color.FgPrimary, true)
				smBadge(rptMsg("reports.svg.status.", item.Status, reportText(item.Status)), pick(item.Status == "ok", design.StateSuccess, design.StateWarning), badgeSoft)
				rptGrow()
				lat := svgCaseLatencyMS(run, outputs, rep.svgIndex)
				rptCap(trf("reports.svg.meta_bytes", "bytes", item.Bytes) + pick(lat != nil, " · "+trf("reports.svg.meta_latency", "latency", reportScaled(lat, 1000, "s")), ""))
			}).Style(style.Width(style.Fill))
			rptCol("report-svg-prompt", style.MinHeight(captionLineHeight()), sizeHeightTransition()).Children(func() {
				rptWhen(item.Prompt != "", func() {
					prettyText(item.Prompt).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary)).Selectable()
				})
			})
		})
		validSVG := item.Status == "ok" && item.SVG != nil
		stageBox := ui.Box().Key("report-svg-stage")
		if validSVG && s.ensureSVGStage(rep, item) {
			aria := trf("reports.svg.stage_aria", "case_id", item.CaseID)
			stageBox.Style(style.Width(style.Fill), style.Height(svgStageHeight), style.Background(style.Hex("#ffffff")), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault), style.Radius(t.Radius.Inset), style.Overflow(style.Clip)).Children(func() {
				ui.WebView(rep.svgStage.native()).Key("report-svg-webview").Style(style.Width(style.Fill), style.Height(svgStageHeight), style.Radius(t.Radius.Inset)).Label(aria)
			})
		} else {
			rptWhen(!validSVG, rep.releaseSVGStage)
			design.ApplyMaterial(stageBox.Style(style.Width(style.Fill), style.Height(svgStageHeight), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.Surface)), design.MaterialSunken).Children(func() {
				if !validSVG {
					compactNotice(design.StateWarning, rptMsg("reports.svg.message.", item.Status, tr("reports.svg.message.not_found")))
				} else {
					infoBanner(tr("reports.svg.webview_unavailable"))
				}
			})
		}
		collapseReveal("report-svg-source-wrap", validSVG, 0, func() {
			id := run.Source.RunID + "-" + item.CaseID
			design.FoldKeyed("svg-source-"+id, tr("reports.svg.source_fold"), func() {
				sKey := "report-svg-source-scroll-" + id
				frame, st := design.ApplyMaterial(rptCol("svg-src-frame-"+id, style.MaxHeight(260), style.Overflow(style.Clip)), design.MaterialSunken), rptScroll(svgSourceScrollKey{sKey})
				frame.Children(func() {
					sc := design.ScrollView(design.ScrollViewOptions{Axes: design.ScrollBoth}).Key(sKey).Style(
						style.Width(style.Fill), style.MinWidth(0), style.MaxHeight(260), style.BorderColor(style.Transparent),
						style.Dynamic(func() style.Attr {
							_ = frame.Size().Get()
							return style.BorderWidth(style.Pad(0, pick(st.MaxY() > 0.5, scrollbarGutter, float32(0)), pick(st.MaxX() > 0.5, scrollbarGutter, float32(0)), 0))
						}),
					).TrackScroll(st).Scrollbars(false)
					pad, src := style.Padding(t.Space.Inset.NestedX, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedX), rptPtr(item.SVG)
					sc.Children(func() {
						ui.Column().Style(pad).Children(func() {
							ui.Text(src).Style(style.Font("monospace"), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.NoWrap(true)).Selectable()
						})
					})
					design.RenderOverlayScrollbars(frame, sc, design.OverlayScrollbarOptions{Key: sKey, Scroll: st, Vertical: true, Horizontal: true, HitZoneWidth: scrollbarGutter, SurfaceColor: t.Color.Sunken})
				})
			})
		})
	})
}
