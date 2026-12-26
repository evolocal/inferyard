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
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	batchOverviewSortDefault, batchOverviewSortQuality, batchOverviewSortSpeed, reportRequestPageSize, svgStageHeight, svgStageMaxHTML = 0, 1, 2, 50, 420, 1024 * 1024
	svgNamespaceURI                                                                                                                    = "http://www.w3.org/2000/svg"
	svgStageFramePrefix                                                                                                                = `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; img-src data:; style-src 'unsafe-inline';"><style>html,body{margin:0;padding:0;width:100%;height:100%;overflow:hidden;background:#ffffff;display:flex;align-items:center;justify-content:center;}img{display:block;max-width:100%;max-height:100%;width:auto;height:auto;object-fit:contain;}</style></head><body><img src="data:image/svg+xml;base64,`
	svgStageFrameSuffix                                                                                                                = `" alt=""></body></html>`
)

var (
	stopReasonKinds       = map[string]design.StateKind{"plan_finished": rptSS, "completed": rptSS, "run_in_progress": rptSA, "user_cancelled": rptSW, "cancelled": rptSW, "interrupted_checkpoint": rptSW, "diagnostic_run_not_formal": rptSW, "unscorable_case": rptSW, "service_stop_unconfirmed": rptSW}
	canonicalCategoryKeys = [][2]string{{"instruction", "common.category.instruction"}, {"extraction", "common.category.extraction"}, {"qa", "common.category.qa"}, {"math", "common.category.math"}, {"classification", "common.category.classification"}, {"structured", "common.category.structured"}, {"os_windows", "common.category.os_windows"}, {"os_linux", "common.category.os_linux"}, {"os_macos", "common.category.os_macos"}, {"svg", "common.category.svg"}}
	qualityBadgeKinds     = map[string]design.StateKind{"pass": rptSS, "passed": rptSS, "fail": rptSD, "failed": rptSD, "unscorable": rptSW}
	svgLeadingProlog      = regexp.MustCompile(`^(?:\s+|<\?[\s\S]*?\?>|<!--[\s\S]*?-->)*`)
	svgRootAttrRe         = regexp.MustCompile(`([A-Za-z_:][\w:.-]*)\s*=\s*("[^"]*"|'[^']*')`)
)

type (
	reportViewState struct {
		reference, runQuery, requestsQuery, requestsFilter, svgLoadedKey string
		index                                                            *core.ReportIndex
		failure                                                          *core.ApiError
		loading, overviewCollapsed, svgStageErr, detailCaseOpen          bool
		ruleChecksLoaded                                                 bool
		ruleChecks                                                       map[string]map[string][]core.RuleCheck
		loadSeq                                                          uint64
		run, overviewSort, requestsPage, svgIndex, detailCaseIndex       int
		overview, categories, requests                                   pageTableState
		svgStage                                                         svgStageView
	}
	reportBatchFacets struct {
		multiModel, multiEngine, multiContext, multiBundle, allDecodeSpeed, hasOSOps, allOSOps bool
		comboCounts                                                                            map[string]int
	}
	rptMetricItem struct {
		ic                                    func() *ui.SVG
		ak, nk, rk                            design.StateKind
		label, value, detail, subDetail, note string
		hasRatio                              bool
		ratio                                 float64
	}
	svgStageView interface {
		loadHTML(html string)
		native() ui.NativeWebView
		destroy()
	}
	mygoSVGStage struct{ view *mygo.WebView }
)

func rptN(n int, fn func(int)) {
	for i := range n {
		fn(i)
	}
}
func rptWrap(fn func(), a ...s.Attr) func() { return func() { ui.Box().Style(a...).Children(fn) } }
func rptKBox(k string, fn func(), a ...s.Attr) func() {
	return func() { ui.Box().Key(k).Style(a...).Children(fn) }
}
func rptMsg(pfx, raw, fb string) string {
	m, ok := l10nLookupPrefix(design.ContextLocale(), pfx, raw)
	return pick(ok, m, fb)
}
func rptNum(txt string, sz float32, bold, muted bool) ui.Element {
	c := design.TokensOf().Color
	return ui.Text(txt).Style(rptPushIf(rptPushIf([]s.Attr{rptTNum, s.TextColor(pick(muted || txt == "—", c.FgTertiary, c.FgPrimary))}, sz > 0, s.FontSize(sz)), bold, s.FontWeight(s.Bold))...)
}
func rptInset(fn func()) {
	design.ApplyMaterial(ui.Box().Style(rptFill, s.Overflow(s.Clip)), design.MaterialInset).Children(fn)
}
func rptSunkenScroll(hostKey, sKey, lbl string, maxH, minH float32, both bool, pad s.Attr, body func()) {
	t, slot, gut := design.TokensOf(), pageWindowState(sKey, ui.NewScrollState), scrollbarGutter
	st := pick(slot != nil && rptPtr(slot) != nil, rptPtr(slot), ui.NewScrollState())
	host := design.ApplyMaterial(rptCol(hostKey, s.Overflow(s.Clip), pick(maxH > 0, s.MaxHeight(maxH), s.Of(rptG1, s.MinHeight(minH)))), design.MaterialSunken)
	host.Children(func() {
		dyn := s.Dynamic(func() s.Attr {
			_ = host.Size().Get()
			return s.BorderWidth(s.Pad(0, pick(st.MaxY() > .5, gut, 0), pick(st.MaxX() > .5, gut, 0), 0))
		})
		bSt, cSt := s.Of(rptFill, s.MaxHeight(maxH), s.BorderColor(s.Transparent), dyn), rptPushIf([]s.Attr{pad}, !both, rptWFill, s.Gap(t.Space.Rel.Atomic))
		sc := pick(both, func() ui.Element {
			return design.ScrollView(design.ScrollViewOptions{Axes: design.ScrollBoth}).Style(bSt)
		}, func() ui.Element { return ui.ScrollView().Style(rptGrowBox).Label(lbl) })().Key(sKey).TrackScroll(st).Scrollbars(false)
		if !both {
			ui.Effect(func() {
				g, ok := verticalFadeMask(st.Y() > 1, st.MaxY() > 1 && st.Y() < st.MaxY()-1, min(float32(0.14), max(float32(0.04), 18/cmp.Or(host.Size().Get().Height, float32(240)))))
				pick(ok, func() { sc.Mask(ui.Mask{Image: g}) }, func() { sc.Mask() })()
			})
		}
		sc.Children(func() { ui.Column().Style(cSt...).Children(body) })
		design.RenderOverlayScrollbars(host, sc, design.OverlayScrollbarOptions{Key: sKey, Scroll: st, Vertical: true, Horizontal: both, HitZoneWidth: gut, SurfaceColor: t.Color.Sunken})
	})
}
func (r *reportViewState) batchFacets() reportBatchFacets {
	return pick(r != nil && r.index != nil && len(r.index.Runs) > 1, func() reportBatchFacets { return analyzeReportBatch(r.index.Runs) }, func() reportBatchFacets { return reportBatchFacets{} })()
}
func (r *reportViewState) releaseSVGStage() {
	rptWhen(r != nil, func() {
		rptWhen(r.svgStage != nil, func() { r.svgStage.destroy(); r.svgStage = nil })
		r.svgLoadedKey, r.svgStageErr = "", false
	})
}
func (v *viewState) closeOpenedReport() {
	v.reportReturnSweepID = ""
	rptWhen(v.openedReport != nil, func() { v.openedReport.releaseSVGStage(); v.openedReport = nil })
}
func (v *viewState) readReport(ref string) (*core.ReportIndex, *core.ApiError) {
	if v.service == nil {
		return nil, core.Err("not_found")
	}
	nid, rid, ok := remoteReportReferenceParts(ref)
	return pick(ok, func() (*core.ReportIndex, *core.ApiError) { return v.service.RemoteReportIndex(nid, rid) }, func() (*core.ReportIndex, *core.ApiError) { return v.service.ReportIndex(ref) })()
}
func (v *viewState) localExcl(ref, set string) bool {
	if _, _, rem := remoteReportReferenceParts(ref); rem || ref == "" {
		return false
	}
	b, m := filepath.Base(ref), &v.reportExclusivities
	hasB := b != "" && b != "." && b != "/"
	if set != "" {
		setMap(m, ref, set)
		rptWhen(hasB, func() { (*m)[b] = set })
		return true
	}
	_, ok := (*m)[ref]
	_, ok2 := (*m)[b]
	return ok || (hasB && ok2)
}
func clampReportRunIndex(idx *core.ReportIndex, run int) int {
	return pick(idx == nil || len(idx.Runs) == 0 || run <= 0, 0, min(run, max(0, len(rptPtr(idx).Runs)-1)))
}
func (v *viewState) openReport(ref string) { v.openReportAtRun(ref, 0) }
func (v *viewState) openReportAtRun(ref string, runIndex int) {
	rptWhen(v.agentBench != nil, func() { v.agentBench.opened = nil })
	v.nodes.compareOpen, v.nodes.comparePickerOpen, v.reportReturnSweepID, v.historyDetailPath, v.selected = false, false, "", "", "reports"
	v.closeOpenedReport()
	nid, rid, remRef := remoteReportReferenceParts(ref)
	svc, cached, hasCache := v.service, (*core.ReportIndex)(nil), false
	_, hasRem := v.nodes.remoteReportExclusivities[ref]
	needL, needR := svc != nil && !remRef && ref != "" && !v.localExcl(ref, ""), svc != nil && remRef && !hasRem
	loadE := func(doL, doR bool, after func()) {
		le, re := "", ""
		rptWhen(doL, func() { le = svc.ReportExclusivity(ref) })
		rptWhen(doR, func() { re = fetchRemoteReportExclusivity(svc, nid, rid) })
		v.updateViewIfActive(func() {
			rptWhen(le != "", func() { v.localExcl(ref, le) })
			rptWhen(doR, func() {
				delete(v.nodes.remoteReportExclLoading, ref)
				setMap(&v.nodes.remoteReportExclusivities, ref, re)
			})
			rptWhen(after != nil, after)
		})
	}
	if v.win == nil && v.updateWindow == nil {
		idx, e := v.readReport(ref)
		rptWhen(needL, func() { v.localExcl(ref, svc.ReportExclusivity(ref)) })
		v.openedReport = &reportViewState{reference: ref, index: idx, failure: e, run: clampReportRunIndex(idx, runIndex)}
		return
	}
	rptWhen(svc != nil, func() { cached, hasCache = svc.CachedReportIndex(ref) })
	if hasCache {
		v.openedReport = &reportViewState{reference: ref, index: cached, run: clampReportRunIndex(cached, runIndex)}
		hasSum := slices.ContainsFunc(v.reportSummaries(), func(r core.UnifiedReportSummary) bool { return r.ReportRef == ref && rptTrim(r.Exclusivity) != "" })
		doR := needR && !hasSum && !v.nodes.remoteReportExclLoading[ref]
		rptWhen(doR, func() { setMap(&v.nodes.remoteReportExclLoading, ref, true) })
		rptWhen(doR || needL, func() { go loadE(needL, doR, nil) })
		return
	}
	v.reportLoadSeq++
	seq := v.reportLoadSeq
	v.openedReport = &reportViewState{reference: ref, loading: true, loadSeq: seq, run: max(0, runIndex)}
	go func() {
		idx, e := v.readReport(ref)
		loadE(needL, needR, func() {
			if r := v.openedReport; r != nil && r.loadSeq == seq {
				r.loading, r.index, r.failure, r.run = false, idx, e, clampReportRunIndex(idx, r.run)
			}
		})
	}()
}
func (v *viewState) ruleChecksForRequest(rep *reportViewState, run core.ReportRun, req core.ReportRequest) []core.RuleCheck {
	if len(req.RuleChecks) > 0 {
		return req.RuleChecks
	}
	if rep == nil {
		return nil
	}
	if !rep.ruleChecksLoaded && v != nil && v.service != nil && rptTrim(rep.reference) != "" {
		rep.ruleChecksLoaded = true
		if m, err := v.service.ReportRuleChecks(rep.reference); err == nil {
			rep.ruleChecks = m
		}
	}
	return rep.ruleChecks[rptTrim(run.Source.RunID)][rptTrim(req.CaseID)]
}

func (v *viewState) reportView() {
	rep := v.openedReport
	if rep == nil {
		return
	}
	g, lm := design.TokensOf().Space.Rel, renderPageLandmarkSection
	rptLoadHost("report-view-"+rep.reference, "report-load", 360, g.Section, rep.loading, pageLoadingSkeleton, func() {
		if rep.failure != nil || len(rep.index.Runs) == 0 {
			rLbl, em := tr("reports.detail.retry_read"), emptyGuideOptions{Icon: remixicon.FileText, Title: tr("reports.detail.empty_runs"), Surface: emptyCard}
			retry := func() {
				if r := v.openedReport; r != nil {
					ret := v.reportReturnSweepID
					v.openReportAtRun(r.reference, r.run)
					v.reportReturnSweepID = ret
				}
			}
			layoutFocusedFlow(func() {
				pick(rep.failure != nil, func() { errorRecoveryBanner(rep.failure, func() { rptClick(refreshIconButton(rLbl, false), retry) }) }, func() { emptyGuideCard(em) })()
			})
			return
		}
		rep.run = clampReportRunIndex(rep.index, rep.run)
		facets, sweepID, run := rep.batchFacets(), v.findSweepIDForOpenedReport(), rep.index.Runs[rep.run]
		centeredCanvas(layoutMaxWorkbench, func() {
			lm("report-lm-header", reportModel(run), func() { v.reportHeaderCard(rep, facets, sweepID) })
		})
		if v.openedReport == nil {
			return
		}
		rptWhen(len(rep.index.Runs) > 1, func() {
			prev := rep.run
			layoutDataCanvas(func() {
				lm("report-lm-batch", tr("reports.batch.title"), func() { rep.batchOverviewView(facets) })
			})
			rptWhen(rep.run != prev || v.openedReport != rep, func() { sweepID = v.findSweepIDForOpenedReport() })
		})
		run = rep.index.Runs[rep.run]
		svgFn, profFn, srcFn := func() { v.reportSVGSection(rep, run) }, func() { reportProfileView(run) }, func() { v.reportSourceView(rep, run, sweepID) }
		layoutWorkbench(
			func() {
				reportMetrics(run)
				pick(len(run.SVGOutputs) > 0, func() { lm("report-lm-svg", tr("reports.svg.title"), svgFn) }, svgFn)()
				lm("report-lm-categories", tr("reports.tables.categories.title"), func() { rep.categoryView(run) })
			},
			func() {
				reportTelemetryBand(run)
				lm("report-lm-profile", tr("reports.detail.profile.title"), func() {
					vStack(g.Group, rptDo(profFn, srcFn))
				})
			},
		)
		reqT := tr("reports.tables.requests.title")
		rptWhen(v.openedReport != nil, rptDo(func() {
			layoutDataCanvas(func() {
				lm("report-lm-requests", reqT, func() { v.reportRequestView(rep, run) })
			})
		}, func() { v.reportCaseDrawer(rep, run) }))
	})
}
func (v *viewState) reportHeaderCard(rep *reportViewState, facets reportBatchFacets, sweepID string) {
	t, run, ref := design.TokensOf(), rep.index.Runs[rep.run], rep.reference
	g, c, ty := t.Space.Rel, t.Color, t.Type
	cardColumn(g.Group, func() {
		header := ui.Row().Style(rptWFill, s.Wrap(true), s.Align(s.Center), s.Gap(g.Group))
		ident := v.modelIdentityForName(reportModel(run))
		header.Children(func() {
			modelIconBox(ident.Org, 36, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding))
			ui.Column().Style(rptG1, s.MinWidth(220), s.Gap(g.Atomic)).Children(func() {
				bs, ls, sib := []func(){}, []string(nil), siblingPositionTransition()
				addB := func(ok bool, l, k string, fn func()) {
					rptWhen(ok, func() { ls, bs = append(ls, l), append(bs, rptKBox(k, fn, rptNS, sib)) })
				}
				stop, dLbl, swLbl, swOn := rptTrim(run.Summary.StopReason), tr("reports.detail.diagnostic_badge"), tr("sweep.history.badge"), func() { v.openSweepFromReports(sweepID, ref); notifyActiveView() }
				showStop := stop != "" && stop != "plan_finished" && stop != "completed"
				addB(showStop, stopReasonLabelFor(stop), "report-hdr-stop", func() {
					isLive := stop == "run_in_progress"
					inlineBadge(stopReasonLabelFor(stop), stopReasonStateKind(stop), badgeOptions{Size: design.SizeSM, Style: pick(isLive, badgeDot, badgeSoft), Live: isLive})
				})
				addB(run.Diagnostic, dLbl, "report-hdr-diag", func() { rptSoft(dLbl, rptSW) })
				addB(sweepID != "", swLbl, "report-hdr-sweep", func() { reportSweepHistoryBadge("report-detail-sweep-"+ref, swOn) })
				if excl := rptTrim(v.reportExclusivity(ref)); excl == core.ExclusivityExclusive || excl == core.ExclusivityExternal {
					ls, bs = append(ls, tr(pick(excl == core.ExclusivityExclusive, "reports.exclusivity.exclusive", "reports.exclusivity.external"))), append(bs, func() { collapseExclusivityBadge("report-hdr-excl-"+ref, excl) })
				}
				id, eng, backend, cpu, bundle, rawRID := displayName(ref), reportRunEngine(run), core.ComputeBackendLabel(run.Profile.Engine.Backend), rptTrim(emptyText(run.Profile.Machine.CPU)), rptTrim(run.Facets.BundleLabel), rptTrim(run.Source.RunID)
				rid, fg2, capP := pick(len(rep.index.Runs) == 1 && rawRID != "" && rawRID != id, rawRID, ""), c.FgSecondary, func(x string) func() { return func() { captionNum(x).Style(rptM0, rpt1L) } }
				emitID := func(x string) func() {
					return func() { rptCell(x, ty.Caption, fg2, false, true, true, true, x).Style(rptMaxW) }
				}
				engI := func() { renderBrandEngineIcon(eng, 12, fg2) }
				engP := func() { hCenter(g.Atomic, rptDo(engI, capP(eng))).Style(rptM0) }
				parts := rptPushIf(rptPushIf(rptPushIf(rptPushIf(rptPushIf(nil, ident.Org != "", capP(ident.Org)), ident.Derived != nil, func() { renderDerivedFromInline(ident.Derived, fg2) }), bundle != "", capP(reportText(bundle))), eng != "", engP), backend != "", capP(backend))
				metaItems := rptPushIf(rptPushIf(append(parts, emitID(id)), rid != "", emitID(rid)), cpu != "", func() { captionNum(cpu).Style(rptM0).Selectable() })
				hWrapCenter(g.Tight, func() {
					dot := func() { tertiaryCaption("·").Style(rptNS) }
					for i, fn := range metaItems {
						pick(i == 0, fn, func() { hCenter(g.Atomic, rptDo(dot, fn)).Style(rptM0, rptMaxW) })()
					}
					rptWhen(len(bs) > 0, func() {
						ov := strings.Join(pick(len(ls) > 3, ls[min(3, len(ls)):], []string(nil)), tr("common.list_separator"))
						capBadges(bs, 3, ov)
					})
				}).Style(rptFill)
			})
			rptWhen(len(rep.index.Runs) > 1, func() { rep.runPicker(facets) })
		})
		v.renderReportCommunityShare(header, ref, &rep.index.Runs[rep.run])
	})
}
func reportSectionCard(_ func() *ui.SVG, title string, trailing, body func()) {
	t := design.TokensOf()
	g := t.Space.Rel
	hdr := rptDo(func() { heading(title, 2) }, rptFn(trailing != nil, func() { ui.Spacer(); trailing() }))
	cardColumn(g.Group, rptDo(func() { hWrap(g.Tight, hdr) }, body))
}
func reportProfileView(run core.ReportRun) {
	fg := design.TokensOf().Color.FgPrimary
	reportSectionCard(remixicon.Cpu, tr("reports.detail.profile.title"), nil, func() {
		eng, back := cmp.Or(reportRunEngine(run), pick(run.Profile.Engine.Adapter == "local_openai_v1", tr("reports.detail.profile.openai_compatible"), run.Profile.Engine.Adapter)), cmp.Or(core.ComputeBackendLabel(run.Profile.Engine.Backend), strings.ToUpper(run.Profile.Engine.Backend))
		engVal := pick(run.Threads != nil, trf("reports.detail.profile.engine_value", "engine", reportText(eng), "backend", reportText(back), "threads", reportNumber(run.Threads)), reportText(eng)+" · "+reportText(back))
		m, cpu := run.Profile.Machine, emptyText(run.Profile.Machine.CPU)
		svgHW, _ := resolveBrandHardwareIcon(cpu)
		factGrid(append(rptPushIf([]factGridItem{{Label: tr("common.model"), Value: reportModel(run)}, {Label: tr("common.engine"), Value: engVal, Leading: rptFn(rptTrim(eng) != "", func() { renderBrandEngineIcon(eng, 14, fg) }), Monospace: true}}, rptPtr(run.ContextSize) > 0, factGridItem{Label: tr("common.context_length"), Value: formatContextTokens(rptPtr(run.ContextSize)), Monospace: true}),
			factGridItem{Label: tr("reports.detail.profile.machine"), Value: trf("reports.detail.profile.machine_value", "cpu", reportText(cpu), "cores", reportNumber(m.LogicalCPUs), "memory", reportScaled(m.MemoryTotalBytes, 1<<30, "GiB")), Leading: rptFn(cpu != "" && svgHW != nil, func() { renderBrandHardwareIcon(cpu, 14, remixicon.Cpu, fg) }), Monospace: true},
			factGridItem{Label: tr("common.task_set"), Value: pick(rptTrim(run.Facets.BundleLabel) != "", displayValue(run.Facets.BundleLabel), "")}))
	})
}
func analyzeReportBatch(runs []core.ReportRun) reportBatchFacets {
	models, engines, contexts, bundles, combos, allDec, anyOS, allOS := map[string]bool{}, map[string]bool{}, map[int64]bool{}, map[string]bool{}, make(map[string]int, len(runs)), len(runs) > 0, false, len(runs) > 0
	for _, run := range runs {
		m, e, c, b, hasOS := reportModel(run), reportRunEngine(run), rptPtr(run.ContextSize), rptTrim(run.Facets.BundleLabel), osOpsBreakdownFromCategories(run.Dashboard.Categories).Any
		rptWhen(m != "" && m != "—", func() { models[m] = true })
		rptWhen(e != "", func() { engines[e] = true })
		rptWhen(c > 0, func() { contexts[c] = true })
		rptWhen(b != "", func() { bundles[b] = true })
		allDec, anyOS, allOS = allDec && run.Dashboard.Throughput != nil && run.Dashboard.Throughput.DecodeTokensPerSecond != nil, anyOS || hasOS, allOS && (hasOS || isOSOpsSuite(run.Facets.BundleLabel))
		combos[reportRunComboKey(run)]++
	}
	return reportBatchFacets{len(models) > 1, len(engines) > 1, len(contexts) > 1, len(bundles) > 1, allDec, anyOS, anyOS && allOS, combos}
}
func reportRunComboKey(r core.ReportRun) string {
	return rptFmt("%s\x00%s\x00%d\x00%s", reportModel(r), reportRunEngine(r), rptPtr(r.ContextSize), rptTrim(r.Facets.BundleLabel))
}
func reportRunEngine(r core.ReportRun) string { return core.ReportEngineDisplay(r.Profile.Engine) }
func reportModel(r core.ReportRun) string {
	return pick(rptPtr(r.Profile.Title) != "", displayValue(rptPtr(r.Profile.Title)), reportText(r.Model))
}
func shortRunIDTime(runID string) string {
	trm := rptTrim(runID)
	p, _, _ := strings.Cut(trm, "-")
	ts, err := time.Parse("20060102T150405Z", p)
	return pick(p != "" && err == nil, ts.Local().Format("01-02 15:04:05"), pick(len(trm) > 16, trm[:min(12, len(trm))]+"…", trm))
}
func countsRatio(num, den *int64) (float64, bool) {
	return pick(num == nil || rptPtr(den) <= 0, 0.0, float64(rptPtr(num))/float64(max(1, rptPtr(den)))), num != nil && rptPtr(den) > 0
}
func reportRunDotColor(run core.ReportRun) s.Color {
	r, ok := countsRatio(run.Dashboard.Quality.Numerator, run.Dashboard.Quality.Denominator)
	return pick(ok, reportQualityDotColor(run.Dashboard.Quality, r), design.TokensOf().Color.BorderStrong)
}
func reportRunSpeedValue(run core.ReportRun, dec bool) *float64 {
	tp := run.Dashboard.Throughput
	return pick(tp == nil, (*float64)(nil), pick(dec, rptPtr(tp).DecodeTokensPerSecond, rptPtr(tp).OutputTokensPerSecond))
}
func reportRunScoreSummaryFor(run core.ReportRun) string {
	q := run.Dashboard.Quality
	r, ok := countsRatio(q.Numerator, q.Denominator)
	cnt := reportRate(q.StudioCounts)
	return pick(ok, pick(q.Complete, rptFmt("%.1f%% (%s)", r*100, strings.ReplaceAll(cnt, " ", "")), cnt), pick(run.Dashboard.Latency.P50 != nil, reportScaled(run.Dashboard.Latency.P50, 1000, "s"), pick(rptPtr(run.Summary.CompletionRate.Denominator) > 0, reportRate(run.Summary.CompletionRate), "—")))
}
func reportRunCompactMetricFor(run core.ReportRun, dec bool) string {
	r, ok := countsRatio(run.Dashboard.Quality.Numerator, run.Dashboard.Quality.Denominator)
	qP, sp := pick(ok, pick(run.Dashboard.Quality.Complete, rptFmt("%.1f%%", r*100), strings.ReplaceAll(reportRate(run.Dashboard.Quality.StudioCounts), " ", "")), ""), reportRunSpeedValue(run, dec)
	return joinNonEmptyParts(qP, pick(sp != nil, reportDecimal(rptPtr(sp))+" tok/s", pick(qP == "" && run.Dashboard.Latency.P50 != nil, reportScaled(run.Dashboard.Latency.P50, 1000, "s"), "")))
}
func reportRunSubtitleParts(run core.ReportRun, facets reportBatchFacets) []string {
	parts := rptPushIf(rptPushIf(appendNonEmpty(nil, cmp.Or(reportRunEngine(run), core.ComputeBackendLabel(run.Profile.Engine.Backend))), rptPtr(run.ContextSize) > 0, formatContextTokens(rptPtr(run.ContextSize))), facets.multiBundle && rptTrim(run.Facets.BundleLabel) != "", displayValue(run.Facets.BundleLabel))
	return pick(facets.comboCounts[reportRunComboKey(run)] > 1 || len(parts) == 0, appendNonEmpty(parts, shortRunIDTime(run.Source.RunID)), parts)
}
func reportRunLabelFor(idx int, run core.ReportRun, f reportBatchFacets) string {
	return joinNonEmptyParts(append(append(rptPushIf([]string{}, idx >= 0, rptFmt("#%d", idx+1)), reportModel(run)), append(reportRunSubtitleParts(run, f), reportRunCompactMetricFor(run, f.allDecodeSpeed))...)...)
}
func orderedBatchRunIndices(runs []core.ReportRun, sortMode int, dec bool) []int {
	idxs := make([]int, len(runs))
	rptN(len(runs), func(i int) { idxs[i] = i })
	rptWhen(sortMode != batchOverviewSortDefault, func() {
		q := func(a, b int) int {
			qa, qb := runs[a].Dashboard.Quality, runs[b].Dashboard.Quality
			ra, oka := countsRatio(qa.Numerator, qa.Denominator)
			rb, okb := countsRatio(qb.Numerator, qb.Denominator)
			oka, okb = oka && qa.Complete, okb && qb.Complete
			return pick(oka != okb, pick(oka, -1, 1), pick(!oka, 0, cmp.Compare(rb, ra)))
		}
		sv := func(i int) *float64 { return reportRunSpeedValue(runs[i], dec) }
		sp, isS := func(a, b int) int { return cmpDescFloatPtr(sv(a), sv(b)) }, sortMode == batchOverviewSortSpeed
		slices.SortStableFunc(idxs, func(a, b int) int { return pick(isS, cmp.Or(sp(a, b), q(a, b), a-b), cmp.Or(q(a, b), sp(a, b), a-b)) })
	})
	return idxs
}
func stopReasonStateKind(raw string) design.StateKind { return stopReasonKinds[raw] }
func stopReasonLabelFor(raw string) string {
	return pick(raw == "", "—", pick(raw == "plan_finished" || raw == "completed", tr("common.state.completed"), pick(raw == "cancelled", tr("reports.stop_reason.user_cancelled"), rptMsg("reports.stop_reason.", raw, raw))))
}
func (r *reportViewState) selectRun(index int) {
	rptWhen(r.index != nil && index >= 0 && index < len(r.index.Runs) && index != r.run, func() {
		r.run, r.runQuery, r.requestsPage, r.requestsQuery, r.requestsFilter, r.detailCaseOpen, r.detailCaseIndex, r.svgIndex = index, "", 0, "", "", false, -1, 0
		r.categories = pageTableState{lastViewportW: r.categories.lastViewportW, lastWinW: r.categories.lastWinW, lastWinH: r.categories.lastWinH}
		r.requests = pageTableState{lastViewportW: r.requests.lastViewportW, lastWinW: r.requests.lastWinW, lastWinH: r.requests.lastWinH}
		r.releaseSVGStage()
	})
}
func (r *reportViewState) runPicker(facets reportBatchFacets) {
	t, runs := design.TokensOf(), r.index.Runs
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	pickerLabel, cur := tr("reports.detail.select_run"), runs[r.run]
	tParts := rptPushIf(rptPushIf(rptPushIf([]string{reportModel(cur)}, reportRunEngine(cur) != "" && (facets.multiEngine || !facets.multiModel), reportRunEngine(cur)), rptPtr(cur.ContextSize) > 0 && facets.multiContext, formatContextTokens(rptPtr(cur.ContextSize))), facets.multiBundle && rptTrim(cur.Facets.BundleLabel) != "", displayValue(cur.Facets.BundleLabel))
	curTitle, curMetric := strings.Join(pick(facets.comboCounts[reportRunComboKey(cur)] > 1, appendNonEmpty(tParts, shortRunIDTime(cur.Source.RunID)), tParts), " · "), reportRunCompactMetricFor(cur, facets.allDecodeSpeed)
	leadRun := func(run core.ReportRun, idx int, iconSz float32) {
		mutedNum(rptFmt("#%d", idx+1)).Style(s.MinWidth(currentTheme().Rem(2.4)), rpt1L, rptNS)
		rptBox(iconSz+1, iconSz+1, func() { renderBrandModelIcon(resolveModelIdentityByText(reportModel(run), "").Org, iconSz) })
	}
	open, _, reopen := activeWindowHub().bindSelectState(safeCurrentContext(), &r.run)
	qSig, fg1 := bindSignal(&r.runQuery, false), c.FgPrimary
	clrQ := func() { r.runQuery = ""; qSig.Set("") }
	ui.Watch(open.Get, func(isOpen, prev bool) {
		if prev && !isOpen {
			reopen = false
			rptWhen(qSig.Peek() != "" || r.runQuery != "", clrQ)
		}
	})
	minH := max(t.Control.MD, singleLineTextHeight(ty.Caption)+in.ControlY*2+4)
	design.TooltipGroup(ui.Row().Style(s.Wrap(true), rptM0, rptMaxW, s.Align(s.Center), s.Gap(g.Tight)), func() {
		secondaryCaption(pickerLabel).Style(rpt1L, rptNS).Role(ui.RoleNone)
		trigger := ui.ButtonBase().Key("report-run-picker").Role(ui.RolePopUpButton).
			Style(s.Width(280), rptMaxW, s.Align(s.Center)).
			Label(pickerLabel).Value(reportRunLabelFor(r.run, cur, facets)).Expanded(open.Get)
		guardElementPress(trigger)
		styleSelectTriggerButton(trigger, open, minH)
		trigger.OnClick(func() { open.Set(!open.Peek()) }).OnKey(func(k ui.KeyEvent) bool {
			if k.Mods == 0 && (k.Key == ui.KeyDown || k.Key == ui.KeyUp) && !open.Peek() {
				open.Set(true)
				return true
			}
			return false
		})
		var trigEl ui.Element
		tTxt := func() { trigEl = scLine(curTitle, ty.Caption, s.Bold, fg1, true, rptG1, rptM0).TruncateMiddle() }
		trigRow := rptDo(func() { leadRun(cur, r.run, 14) }, tTxt, rptFn(curMetric != "", func() { rptCap(curMetric).Style(rptNS) }))
		trigger.Children(func() { fillRow(g.Tight, trigRow) })
		tooltipOnParentIfTruncated(trigger, trigEl, curTitle, ty.Caption, 700)
		dismissGetterOnParentScroll(open.Get, func() { open.Set(false) })

		var activePanel ui.Element
		ui.PopoverBase(trigger, open, func(panel ui.Element) {
			dark, hc := ui.Current().Theme().Dark, currentPreferences().HighContrast
			panel.Lang(uiLang()).Role(ui.RoleListBox).Label(pickerLabel).Style(
				s.Direction(s.Vertical),
				s.Padding(in.ControlY),
				s.Background(c.Elevated),
				s.Radius(t.Radius.Surface),
				border1(pick(hc, c.BorderStrong, c.BorderDefault)),
				design.FloatingMenuShadow(dark, hc),
				s.TextColor(c.FgPrimary),
				selectPopupWidthAttrs(trigger, 440, 560),
			)
			bindPopupPanelLifecycle(panel, &activePanel, reopen, 440, func() {
				var visEls []ui.Element
				var visIdxs []int
				var searchIn ui.Element
				closeToTrigger := func() { open.Set(false); trigger.Focus() }
				pickIdx := func(idx int) {
					r.selectRun(idx)
					open.Set(false)
					trigger.Focus()
					notifyActiveView()
				}
				focusAt := func(pos int) {
					rptWhen(pos >= 0 && pos < len(visEls) && visEls[pos].Valid(), func() { visEls[pos].Focus() })
				}
				srchP, srchA, emptyM := tr("reports.detail.search_runs_placeholder"), tr("reports.detail.search_runs_aria"), tr("reports.detail.search_runs_empty")
				rptWhen(len(runs) >= 6, func() {
					searchIn = popoverSearchInput(
						"report-run-search", qSig, srchP, srchA,
						func() { focusAt(0) },
						func() { focusAt(len(visEls) - 1) },
						func() { rptWhen(len(visIdxs) > 0, func() { pickIdx(visIdxs[0]) }) },
						closeToTrigger,
					)
					rptWhen(reopen, func() { searchIn.Focus() })
				})
				itemRad := design.ConcentricRadius(t.Radius.Surface, in.ControlY)
				menuVerticalFadeScroll("report-run-picker", 320, pickerLabel, func() {
					ui.Dynamic(func() {
						q, matched := qSig.Get(), 0
						visEls, visIdxs = visEls[:0], visIdxs[:0]
						vStack(g.Atomic, func() {
							for i, run := range runs {
								if selectQueryMatches(q, rptFmt("#%d", i+1), reportModel(run), run.Model, reportRunEngine(run), run.Facets.BundleLabel, run.Source.RunID, run.Profile.Engine.Backend, pick(rptPtr(run.ContextSize) > 0, formatContextTokens(rptPtr(run.ContextSize)), "")) {
									matched++
									idx, optPos := i, len(visEls)
									act, sub, score, mdl, sp := i == r.run, strings.Join(reportRunSubtitleParts(run, facets), " · "), reportRunScoreSummaryFor(run), reportModel(run), reportRunSpeedValue(run, facets.allDecodeSpeed)
									perf, wt := joinNonEmptyParts(pick(sp != nil, reportDecimal(rptPtr(sp))+" tok/s", ""), pick(run.Dashboard.SampledPeakRSSBytes != nil, reportScaled(run.Dashboard.SampledPeakRSSBytes, 1<<30, "GiB"), "")), pick(act, 700, 400)
									item := ui.ButtonBase().Role(ui.RoleOption).Label(reportRunLabelFor(i, run, facets)).Checked(act).Style(
										fillMin0, s.Padding(in.NestedY, in.NestedY), s.Radius(itemRad),
										s.Align(s.Center), s.Justify(s.Start), s.TextColor(c.FgPrimary),
										s.Background(pick(act, c.AccentSelection, s.Transparent)),
										s.Hover(s.Background(pick(act, c.AccentSelection, c.SurfaceHover))),
										s.Focused(s.Background(pick(act, c.AccentSelection, c.SurfaceHover))),
										s.Pressed(s.Background(c.SurfacePressed)),
									)
									guardElementPress(item)
									item.OnClick(func() { pickIdx(idx) }).OnKey(func(k ui.KeyEvent) bool {
										if k.Mods != 0 {
											return false
										}
										switch k.Key {
										case ui.KeyDown:
											focusAt(min(len(visEls)-1, optPos+1))
											return true
										case ui.KeyUp:
											if optPos == 0 && searchIn.Valid() {
												searchIn.Focus()
											} else {
												focusAt(optPos - 1)
											}
											return true
										case ui.KeyEscape:
											closeToTrigger()
											return true
										case ui.KeyTab:
											open.Set(false)
										}
										return false
									})
									var tEl, sEl ui.Element
									mid := rptDo(func() { tEl = scLine(mdl, ty.Body, s.Weight(wt), fg1, true, rptM0).TruncateMiddle() }, rptFn(sub != "", func() { sEl = captionNum(sub).Style(rptM0, rpt1L) }))
									rhs, chk := rptDo(func() { rptNum(score, ty.Caption, true, false) }, rptFn(perf != "", func() { rptCap(perf) })), func() { rptWhen(act, func() { rptIcon(remixicon.Check, 13, c.Accent).Role(ui.RoleNone) }) }
									rCol := func() { ui.Column().Style(rptNS, s.Align(s.End), s.Gap(g.Atomic)).Children(rhs) }
									rowF := rptDo(func() { leadRun(run, i, 15) }, func() { vGrow(g.Atomic, mid) }, rCol, func() { rptBox(14, 0, chk) })
									item.Children(func() { fillRow(g.Tight, rowF) })
									tips := []string(nil)
									appendTruncatedTip(&tips, tEl, mdl, ty.Body, wt)
									rptWhen(sub != "", func() { appendTruncatedTip(&tips, sEl, sub, ty.Caption, 400) })
									rptWhen(len(tips) > 0, func() { design.Tooltip(item, strings.Join(tips, "\n")) })
									visEls, visIdxs = append(visEls, item), append(visIdxs, idx)
								}
							}
						})
						emFn := func() { prettyText(emptyM).Style(s.FontSize(ty.Caption), s.TextColor(c.FgSecondary)) }
						rptWhen(matched == 0, rptWrap(emFn, rptWFill, s.Padding(in.NestedY, in.NestedX)))
					})
				})
			})
		}, ui.Placement{Offset: g.Atomic, EdgeMargin: g.Group, SwallowOutside: true})
		ui.Effect(func() {
			ui.OnCleanup(func() { rptWhen(open.Peek() && activePanel.Valid(), func() { activePanel.Style(ui.Animate(nil)) }) })
		})
		rptClick(outlineIconButton(remixicon.ArrowLeft, tr("reports.detail.prev_run")).Disabled(r.run <= 0), func() { r.selectRun(r.run - 1) })
		rptClick(outlineIconButton(remixicon.ArrowRight, tr("reports.detail.next_run")).Disabled(r.run >= len(runs)-1), func() { r.selectRun(r.run + 1) })
	})
}
func (r *reportViewState) batchOverviewView(facets reportBatchFacets) {
	ctx, t, runs := ui.Current(), design.TokensOf(), r.index.Runs
	if len(runs) <= 1 {
		return
	}
	g, c, ty, sib := t.Space.Rel, t.Color, t.Type, siblingPositionTransition()
	sortOpts := []design.NativeSelectOption[int]{{Value: batchOverviewSortDefault, Label: tr("reports.batch.sort_default")}, {Value: batchOverviewSortQuality, Label: tr("reports.batch.sort_quality")}, {Value: batchOverviewSortSpeed, Label: tr("reports.batch.sort_speed")}}
	cntLbl, sortAria := trf("reports.list.run_count", "count", len(runs)), tr("reports.batch.sort_aria")
	tog := outlineIconButton(pick(r.overviewCollapsed, remixicon.ChevronDown, remixicon.ChevronUp), tr(pick(r.overviewCollapsed, "reports.batch.expand", "reports.batch.collapse"))).Expanded(!r.overviewCollapsed)
	tRow := rptDo(rptKBox("batch-overview-count", func() { rptSoft(cntLbl, rptSN) }, rptNS, sib), rptFn(!r.overviewCollapsed, rptKBox("batch-overview-sort", func() { segmentedControl(sortAria, &r.overviewSort, sortOpts) }, rptNS, collapseTransition())), rptKBox("batch-overview-toggle", func() { rptClick(tog, func() { r.overviewCollapsed = !r.overviewCollapsed }) }, rptNS, sib))
	trailing := func() { design.TooltipGroup(ui.Row().Style(s.Align(s.Center), s.Gap(g.Tight), rptNS), tRow) }
	reportSectionCard(remixicon.List, tr("reports.batch.title"), trailing, func() {
		collapseReveal("report-batch-overview-body", !r.overviewCollapsed, 0, func() {
			rem, ordered := ctx.Theme().Rem, orderedBatchRunIndices(runs, r.overviewSort, facets.allDecodeSpeed)
			nC := func(k string, w, mw float32) ui.TableColumn {
				return numericColumnOf(ui.TableColumn{Title: tr(k), Width: rem(w), MinWidth: rem(mw)})
			}
			cols := []ui.TableColumn{numericColumnOf(ui.TableColumn{Title: "#", Width: rem(4.2)}), {Title: tr("common.model"), MinWidth: rem(18)}, {Title: tr("common.engine"), Width: rem(10.5), MinWidth: rem(9.5)}}
			colBundle := pick(facets.multiBundle, len(cols), -1)
			cols = rptPushIf(cols, facets.multiBundle, ui.TableColumn{Title: tr("common.task_set"), Width: rem(9.5), MinWidth: rem(8.5)})
			colQuality, qW := len(cols), pick(facets.multiBundle && facets.hasOSOps && !facets.allOSOps, float32(22), float32(11.5))
			cols = append(cols, nC("reports.metrics.answer_pass", qW, qW))
			colOS := pick(facets.allOSOps, len(cols), -1)
			rptEach(pick(facets.allOSOps, canonicalOSOpsPlatforms[:], nil), func(_ int, p osOpsPlatform) { cols = append(cols, nC(p.LabelKey, 8, 7.5)) })
			colSpeed := len(cols)
			cols = append(cols, nC(pick(facets.allDecodeSpeed, "common.col.decode_tps", "reports.throughput.output_tokens_per_sec"), 12, 10.5), nC("common.metric.median_latency", 9.5, 8.5), nC("common.metric.process_memory", 8.5, 7.5))
			r.overview.selectedKey = r.run
			selectableTable(&r.overview, func(row int) any { return ordered[row] }, func(row int) string { return reportRunLabelFor(ordered[row], runs[ordered[row]], facets) })
			rptInset(func() {
				pageTable(&r.overview, tr("reports.batch.aria_label"), cols, len(ordered), func(row, col int) {
					idx, run := ordered[row], runs[ordered[row]]
					switch {
					case col == 0:
						rptCap(rptFmt("#%d", idx+1))
					case col == 1:
						base := reportModel(run)
						name := base + pick(facets.comboCounts[reportRunComboKey(run)] > 1 && shortRunIDTime(run.Source.RunID) != "", " · "+shortRunIDTime(run.Source.RunID), "")
						fillRow(g.Tight, rptDo(func() { rptBox(15, 15, func() { renderBrandModelIcon(resolveModelIdentityByText(base, "").Org, 14) }) }, func() { rptCell(name, 0, s.Color{}, idx == r.run, true, true, false, name).Style(rptG1) }))
					case col == 2:
						rawE := reportRunEngine(run)
						eng := joinNonEmptyParts(cmp.Or(rawE, core.ComputeBackendLabel(run.Profile.Engine.Backend)), pick(rptPtr(run.ContextSize) > 0 && facets.multiContext, formatContextTokens(rptPtr(run.ContextSize)), ""))
						fg := pick(eng == "", c.FgTertiary, c.FgSecondary)
						txt := func() { rptCell(cmp.Or(eng, "—"), ty.Caption, fg, false, true, true, false, eng) }
						pick(rawE != "", func() { fillRow(g.Atomic, func() { renderBrandEngineIcon(rawE, 13, fg); txt() }) }, txt)()
					case col == colBundle:
						b := reportText(run.Facets.BundleLabel)
						rptCell(b, ty.Caption, pick(b == "—", c.FgTertiary, c.FgSecondary), false, false, true, false, pick(b != "—", b, ""))
					case col == colQuality:
						q := run.Dashboard.Quality
						ratio, ok := countsRatio(q.Numerator, q.Denominator)
						inl := pick(ok && facets.multiBundle && facets.hasOSOps && !facets.allOSOps, formatOSOpsInlineText(osOpsBreakdownFromCategories(run.Dashboard.Categories)), "")
						tail := pick(inl != "", func() { rptCell(inl, ty.Caption, c.FgSecondary, false, true, true, false, inl).Style(s.Shrink(1)) }, func() { reportRatioBar(ratio, 34, 4, reportQualityDotColor(q, ratio)) })
						qTxt := func() { ui.Text(reportRunScoreSummaryFor(run)).Style(rptTNum, rptNS) }
						pick(!ok, func() { rptNum("—", 0, false, true) }, func() { fillRow(g.Tight, rptDo(qTxt, tail)).Style(s.Justify(s.End)) })()
					case colOS >= 0 && col >= colOS && col < colOS+3:
						it := osOpsBreakdownFromCategories(run.Dashboard.Categories).Items[col-colOS]
						rptNum(formatOSOps(it, run.Dashboard.Quality.Complete), 0, false, !it.HasValue)
					case col >= colSpeed:
						sp := reportRunSpeedValue(run, facets.allDecodeSpeed)
						rptNum([3]string{pick(sp != nil, reportDecimal(rptPtr(sp)), "—"), reportScaled(run.Dashboard.Latency.P50, 1000, "s"), reportScaled(run.Dashboard.SampledPeakRSSBytes, 1<<30, "GiB")}[col-colSpeed], 0, false, false)
					}
				}).Key("report-batch-overview").Style(s.MaxHeight(currentTheme().Space(10)*6 + currentTheme().Space(9)))
			})
			onS := func(i int) { r.selectRun(ordered[i]); ctx.Post(notifyActiveView) }
			rptOnRowSelect(&r.overview, len(ordered), func(i int) { rptWhen(ordered[i] != r.run, func() { onS(i) }) })
		})
	})
}
func reportNumber[T ~float64 | ~int64](v *T) string {
	return pick(v == nil, "—", fmt.Sprint(rptPtr(v)))
}
func reportText(v string) string { return pick(v == "", "—", displayValue(v)) }
func reportRate(r core.ReportCounts) string {
	return reportNumber(r.Numerator) + " / " + reportNumber(r.Denominator)
}
func reportDecimal(v float64) string {
	return pick(v >= 0.01 || v <= -0.01, rptFmt("%.2f", v), strconv.FormatFloat(v, 'f', 4, 64))
}
func reportScaled[T ~float64 | ~int64](v *T, div float64, u string) string {
	return pick(v == nil, "—", rptFmt("%.2f %s", float64(rptPtr(v))/div, u))
}
func renderHorizontalRatioBar(ratio float64, barColor s.Color) {
	bg := design.TokensOf().Color.BorderDefault
	ui.Box().Style(rptWFill, s.Height(4)).Draw(func(p *ui.Painter, r ui.Rect) {
		rptWhen(r.W > 0 && r.H > 0, func() {
			p.Fill(r, bg, r.H/2)
			rptWhen(ratio > 0, func() { p.Fill(scRect(r.X, r.Y, min(r.W, max(r.H, r.W*scF(ratio))), r.H), barColor, r.H/2) })
		})
	})
}
func reportMetrics(run core.ReportRun) {
	ctx, t, d := ui.Current(), design.TokensOf(), run.Dashboard
	g, in, c, ty, q, comp := t.Space.Rel, t.Space.Inset, t.Color, t.Type, d.Quality, run.Summary.CompletionRate
	memR, exK := func(r *string) string { return rptMsg("reports.metrics.memory_reason.", emptyText(r), emptyText(r)) }, "reports.metrics.excluded_count"
	excl := func(v *int64) string { return pick(rptPtr(v) > 0, trf(exK, "count", rptPtr(v)), "") }
	qR, qOk := countsRatio(q.Numerator, q.Denominator)
	qHasR, qVal, qDet, qK := q.Complete && qOk, reportRate(q.StudioCounts), tr("reports.metrics.answer_pass_detail"), rptSS
	rptWhen(qHasR, func() { qVal, qDet, qK = rptFmt("%.1f%%", qR*100), qVal+" · "+qDet, pick(qR < 0.5, rptSW, rptSS) })
	cR, cHasR := countsRatio(comp.Numerator, comp.Denominator)
	cK, latN := pick(!cHasR, rptSI, pick(rptPtr(comp.Numerator) == rptPtr(comp.Denominator), rptSS, pick(cR < 0.5, rptSW, rptSI))), pick[any](d.Latency.SampleCount != nil, rptPtr(d.Latency.SampleCount), reportNumber(d.Latency.SampleCount))
	metrics := [4]rptMetricItem{
		{remixicon.CircleCheck, qK, rptSW, qK, tr("reports.metrics.answer_pass"), qVal, qDet, "", pick(!q.Complete, tr("reports.metrics.partial_scoring"), ""), qHasR, qR},
		{remixicon.Activity, cK, rptSN, cK, tr("reports.metrics.request_completion"), reportRate(comp), tr("reports.metrics.request_completion_detail"), "", excl(comp.Excluded), cHasR, cR},
		{remixicon.Clock, rptSI, rptSN, rptSN, tr("common.metric.median_latency"), reportScaled(d.Latency.P50, 1000, "s"), trf("reports.metrics.valid_samples", "count", latN), pick(d.Latency.P95 != nil, "P95 "+reportScaled(d.Latency.P95, 1000, "s"), ""), excl(d.Latency.Excluded), false, 0},
		{remixicon.HardDrive, rptSA, rptSN, rptSN, tr("reports.metrics.peak_rss"), reportScaled(d.SampledPeakRSSBytes, 1<<30, "GiB"), trf("reports.metrics.min_system_available_detail", "value", strings.ReplaceAll(reportScaled(d.SampledMinimumAvailableBytes, 1<<30, "GiB"), " ", "\u00a0")), "", memR(d.SampledPeakRSSReason), false, 0},
	}
	renderD := func(txt string) { prettyText(txt).Style(scFont(ty.Caption, 400, c.FgSecondary, hasDigit(txt))) }
	renderCell := func(i int) {
		m := metrics[i]
		miss := m.value == "—" || m.value == "— / —"
		nFg, ml2 := pick(m.nk != rptSN, design.StateScale(m.nk).Fg, c.FgSecondary), s.MaxLines(2)
		longN := func() {
			design.TooltipIfTruncated(scTxt(m.note, ty.Caption, 400, nFg, true, rptM0, ml2), m.note, m.note, ty.Caption, false)
		}
		detRow := rptDo(rptFn(m.detail != "", func() { renderD(m.detail) }), rptFn(m.detail != "" && m.subDetail != "", func() { tertiaryCaption("·").Style(rptNS, rpt1L) }), rptFn(m.subDetail != "", func() { renderD(m.subDetail) }), rptFn(m.note != "", pick(ctx.ShapeText(m.note, s.FontSize(ty.Caption), 0).Width > 110, longN, func() { rptSoft(m.note, m.nk) })))
		hdrRow := func() { rptTip(m.label, 2, rptG1) }
		vGrow(g.Tight, rptDo(func() { ui.Row().Style(rptFill, s.Align(s.Start), s.Gap(g.Atomic)).Children(hdrRow) }, func() { rptNum(m.value, ty.MetricLarge, true, miss).Selectable() }, rptFn(m.hasRatio, func() { renderHorizontalRatioBar(m.ratio, t.State.ForKind(m.rk)) }), rptFn(m.detail != "" || m.subDetail != "" || m.note != "", func() { hWrapCenter(g.Atomic, detRow).Style(rptFill) }))).Style(s.Padding(in.Surface))
	}
	osOps, card := osOpsBreakdownFromCategories(d.Categories), design.ApplyMaterial(rptCol("", s.Gap(0)), design.MaterialCard)
	cols := gridColumnsForWidth(containerWidth(card, 0), 185, 1, 4)
	cols = pick(cols == 3, 2, cols)
	card.Children(func() {
		for row := 0; row < len(metrics); row += cols {
			rptDiv(row > 0)
			rptSplit("", false, min(len(metrics), row+cols)-row, func(i int) { renderCell(row + i) })
		}
		rptWhen(osOps.Any, func() { cardDivider(); renderReportOSOpsSummaryBand(osOps, q.Complete) })
	})
	minR, noSum := memR(d.MinimumAvailableReason), q.Numerator == nil && q.Denominator == nil && comp.Numerator == nil && comp.Denominator == nil && d.Latency.P50 == nil && d.SampledPeakRSSBytes == nil
	rptWhen(minR != "", func() { infoBanner(trf("reports.metrics.system_available_memory_note", "reason", minR)) })
	rptWhen(noSum, func() { prettyText(tr("reports.metrics.no_summary")).Style(s.TextColor(c.FgSecondary)) })
}
func reportStatRow(label, value string, muted bool) {
	t, isM := design.TokensOf(), muted || value == "" || value == "—"
	lblW := min(float32(160), float32(math.Ceil(float64(ui.Current().ShapeText(label, s.FontSize(t.Type.Caption), 0).Width)))+2)
	valA, aria := rptPushIf([]s.Attr{s.FontFeatures("tnum"), s.TextColor(pick(isM, t.Color.FgTertiary, t.Color.FgPrimary)), rptM0}, !isM, s.FontWeight(s.Bold)), trf("device.row.aria_label", "label", label, "value", value)
	lFn := func() {
		el := secondaryCaption(label).Style(rptG1, s.MinWidth(lblW), rpt1L)
		design.TooltipIfTruncated(el, label, label, t.Type.Caption, false)
	}
	hWrap(t.Space.Rel.Tight, rptDo(lFn, func() { ui.Text(value).Style(valA...).Selectable().Label(aria) })).Style(rptM0, s.Padding(t.Space.Inset.ControlY, 0))
}
func reportTelemetryBand(run core.ReportRun) {
	t, tp, iv := design.TokensOf(), run.Dashboard.Throughput, run.Dashboard.OutputBlockIntervals
	perSec := func(v *float64, r *string) string {
		return pick(v == nil, cmp.Or(rptMsg("reports.throughput.reason.", emptyText(r), emptyText(r)), "—"), pick(rptPtr(v) == 0, "0", reportDecimal(rptPtr(v))))
	}
	fmtMs, card := func(v *float64) string { return pick(v == nil, "—", rptFmt("%.2f ms", rptPtr(v))) }, design.ApplyMaterial(rptCol("", s.Gap(0)), design.MaterialCard)
	compact, notM, pad := isCompactContainer(card, 0), tr("reports.metrics.not_measured"), s.Padding(t.Card.PaddingY, t.Card.PaddingX)
	pane := func(ic func() *ui.SVG, title string, body func()) {
		h := func() { rptHeadingRow(ic, 14, t.Color.FgTertiary, title, 3).Style(rptWFill) }
		vGrow(t.Space.Rel.Tight, rptDo(h, pick(body == nil, func() { tertiaryCaption(notM) }, body))).Style(pad)
	}
	tpBody := rptFn(tp != nil, func() {
		i := 0
		row := func(k string, v *float64, r *string) {
			rptDiv(i > 0)
			i++
			reportStatRow(tr("reports.throughput."+k), perSec(v, r), v == nil)
		}
		vStack(0, func() {
			rptWhen(tp.DecodeTokensPerSecond != nil, func() { row("decode_tokens_per_sec", tp.DecodeTokensPerSecond, tp.DecodeTokensPerSecondReason) })
			row("requests_per_sec", tp.RequestsPerSecond, tp.RequestsPerSecondReason)
			row("output_tokens_per_sec", tp.OutputTokensPerSecond, tp.OutputTokensPerSecondReason)
			row("goodput_per_sec", tp.GoodputPerSecond, tp.GoodputPerSecondReason)
		})
	})
	ivBody := rptFn(iv != nil, func() {
		p95 := pick(iv.P95 != nil, pick(iv.IntervalCount >= 20 && iv.IntervalCount < 100, trf("reports.intervals.p95_with_n", "value", fmtMs(iv.P95), "count", iv.IntervalCount), fmtMs(iv.P95)), pick(emptyText(iv.P95Reason) == "insufficient_samples", trf("reports.intervals.p95_insufficient_value", "value", "—"), "—"))
		vStack(0, rptDo(func() { reportStatRow(tr("reports.intervals.median"), fmtMs(iv.P50), iv.P50 == nil) }, func() { cardDivider(); reportStatRow("P95", p95, iv.P95 == nil) }))
		ivR := rptMsg("reports.intervals.reason.", emptyText(iv.Reason), rptMsg("reports.throughput.reason.", emptyText(iv.Reason), emptyText(iv.Reason)))
		rptWhen(emptyText(iv.Reason) != "", func() { secondaryCaption(ivR) })
	})
	p0, p1 := func() { pane(remixicon.Gauge, tr("reports.throughput.title"), tpBody) }, func() { pane(remixicon.Clock, tr("reports.intervals.title"), ivBody) }
	card.Children(func() { rptSplit("", compact, 2, func(i int) { pick(i == 0, p0, p1)() }) })
}
func categoryLabelFor(idOrLabel string) string {
	trm := rptTrim(idOrLabel)
	i := pick(trm == "", -1, slices.IndexFunc(canonicalCategoryKeys, func(p [2]string) bool {
		return strings.EqualFold(trm, p[0]) || trm == l10n.T(l10n.LanguageZhHans, p[1]) || strings.EqualFold(trm, l10n.T(l10n.LanguageEn, p[1]))
	}))
	return pick(i >= 0, func() string { return tr(canonicalCategoryKeys[i][1]) }, func() string { return trm })()
}
func (r *reportViewState) categoryView(run core.ReportRun) {
	t, rem, cats := design.TokensOf(), ui.Current().Theme().Rem, run.Dashboard.Categories
	g, c, ty, cntLbl := t.Space.Rel, t.Color, t.Type, trf("reports.tables.categories.count", "count", len(cats))
	reportSectionCard(remixicon.Layers, tr("reports.tables.categories.title"), rptFn(len(cats) > 0, func() { rptSoft(cntLbl, rptSN) }), func() {
		if len(cats) == 0 {
			secondaryCaption(tr("reports.tables.categories.empty"))
			return
		}
		hasEx := slices.ContainsFunc(cats, func(cat core.ReportCategory) bool { return cat.Rate.Excluded == nil || *cat.Rate.Excluded > 0 })
		cols := rptPushIf([]ui.TableColumn{{Title: tr("common.col.category"), MinWidth: rem(12)}, numericColumnOf(ui.TableColumn{Title: tr("reports.metrics.answer_pass_detail"), MinWidth: rem(14)})}, hasEx, numericColumnOf(ui.TableColumn{Title: tr("reports.tables.col_excluded"), MinWidth: rem(5)}))
		selectableTable(&r.categories, func(i int) any { return cats[i].ID }, func(i int) string { return cmp.Or(categoryLabelFor(cats[i].ID), categoryLabelFor(cats[i].Label)) })
		rptInset(func() {
			pageTable(&r.categories, tr("reports.tables.categories.aria_label"), cols, len(cats), func(row, col int) {
				cat := cats[row]
				switch col {
				case 0:
					lbl := categoryLabelFor(cat.ID)
					cl := reportText(pick(lbl == "" || lbl == cat.ID, cmp.Or(categoryLabelFor(cat.Label), lbl), lbl))
					hoverTooltipIfTruncated(ui.Text(cl).Style(s.FontWeight(s.Bold), rptM0, rpt1L), cl, cl, ty.Body, 700)
				case 1:
					ratio, ok := countsRatio(cat.Rate.Numerator, cat.Rate.Denominator)
					bFn := func() {
						rptCap(rptFmt("%.0f%%", ratio*100)).Style(rptNS)
						reportRatioBar(ratio, 64, 4, pick(ratio < 0.5, c.Warning.Solid, c.Success.Solid))
					}
					hCenter(g.Tight, rptDo(func() { ui.Text(reportRate(cat.Rate)).Style(s.FontWeight(s.Bold), rptTNum, rptNS) }, rptFn(run.Dashboard.Quality.Complete && ok, bFn)))
				case 2:
					ui.Text(reportNumber(cat.Rate.Excluded)).Style(rptTNum, s.TextColor(pick(rptPtr(cat.Rate.Excluded) > 0, design.StateScale(rptSW).Fg, c.FgTertiary)))
				}
			}).Key("report-categories").Style(s.MaxHeight(currentTheme().Space(10)*8 + currentTheme().Space(9)))
		})
	})
}
func reportQualityBadgeKind(v *string) (design.StateKind, bool) {
	k, ok := qualityBadgeKinds[rptPtr(v)]
	return pick(v != nil, k, rptSN), v != nil && ok
}
func reportQualityFor(v *string) string {
	return pick(v == nil, "—", rptMsg("reports.quality.", rptPtr(v), reportText(rptPtr(v))))
}
func (v *viewState) reportRequestInspectorPane(r *reportViewState, run core.ReportRun, filtered []int) {
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	reqs := run.Requests
	inspIdx := -1
	if r.detailCaseOpen && r.detailCaseIndex >= 0 && slices.Contains(filtered, r.detailCaseIndex) {
		inspIdx = r.detailCaseIndex
	} else if selKey, ok := r.requests.selectedKey.(int); ok && slices.Contains(filtered, selKey) {
		inspIdx = selKey
	}
	if inspIdx < 0 {
		for _, idx := range filtered {
			q := emptyText(reqs[idx].Quality)
			if (q == "fail" || q == "failed") && len(v.ruleChecksForRequest(r, run, reqs[idx])) > 0 {
				inspIdx = idx
				break
			}
		}
	}
	if inspIdx < 0 {
		for _, idx := range filtered {
			if len(v.ruleChecksForRequest(r, run, reqs[idx])) > 0 {
				inspIdx = idx
				break
			}
		}
	}
	design.ApplyMaterial(ui.Column().Key("report-case-inspector").Style(fillMin0, s.Gap(g.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialSunken).Children(func() {
		hWrapCenter(g.Tight, func() {
			heading(tr("detail.inspector.title"), 3)
			ui.Spacer()
			rptWhen(inspIdx >= 0, func() {
				target := inspIdx
				inlineButton(design.ButtonGhost, tr("detail.inspector.open_full")).OnClick(v.withNotify(func() {
					r.detailCaseIndex, r.detailCaseOpen = target, true
				}))
			})
		})
		if inspIdx < 0 {
			capTxt(tr("detail.inspector.empty_hint"), c.FgSecondary, s.Pretty(true))
			return
		}
		req := reqs[inspIdx]
		checks := v.ruleChecksForRequest(r, run, req)
		qKind, hasQ := reportQualityBadgeKind(req.Quality)
		qRaw := emptyText(req.Quality)
		hWrapCenter(g.Tight, func() {
			capTxt(trf("detail.inspector.case_heading", "case_id", reportText(req.CaseID)), c.FgPrimary, s.FontWeight(600), rptTNum)
			rptWhen(hasQ, func() { rptSoft(reportQualityFor(req.Quality), qKind) })
		})
		renderRuleChecksPanel("report-insp-rules-"+req.CaseID, checks, len(checks) == 0 && hasQ)
		resp, ref := emptyText(req.Response), emptyText(req.ReferenceAnswer)
		showRef := (qRaw == "fail" || qRaw == "failed") && rptTrim(ref) != ""
		if rptTrim(resp) != "" || showRef {
			renderOutputReferenceSideBySide(
				"report-insp-diff-"+req.CaseID,
				resp, ref, showRef,
				pick(hasQ, qKind, rptSA),
				func() { v.copyToClipboardKeys(resp, "detail.case_drawer.copied", "detail.case_drawer.copy_failed"); notifyActiveView() },
				func() { v.copyToClipboardKeys(ref, "detail.case_drawer.copied", "detail.case_drawer.copy_failed"); notifyActiveView() },
			)
		}
	})
}

func (v *viewState) reportRequestView(r *reportViewState, run core.ReportRun) {
	ctx, t, reqs := ui.Current(), design.TokensOf(), run.Requests
	g, c := t.Space.Rel, t.Color
	total := len(reqs)
	qSig := bindSignal(&r.requestsQuery, false, func(string) { r.requestsPage = 0 })
	fSig := bindSignal(&r.requestsFilter, true, func(string) { r.requestsPage = 0 })
	filterFor := func(q, filt string) (out []int) {
		for i, req := range reqs {
			qRaw := emptyText(req.Quality)
			okF := (filt != "pass" && filt != "fail" && filt != "unscorable") || qRaw == filt
			out = rptPushIf(out, okF && selectQueryMatches(q, req.CaseID+" "+req.CategoryLabel+" "+categoryLabelFor(req.CategoryLabel)+" "+req.State+" "+qRaw), i)
		}
		return out
	}
	trailing := rptFn(total > 0, func() {
		ui.Dynamic(func() {
			filtered := filterFor(qSig.Get(), fSig.Get())
			pages := max(1, (len(filtered)+reportRequestPageSize-1)/reportRequestPageSize)
			r.requestsPage = min(max(0, r.requestsPage), pages-1)
			totLbl, maxP := trf("reports.tables.requests.total", "count", total), max(1, (total+reportRequestPageSize-1)/reportRequestPageSize)
			bW, bTxt := tabularSampleWidth(rptFmt("%d / %s", total, totLbl), ctx.Theme().Rem(.86), 400)+g.Tight*2, pick(len(filtered) != total, rptFmt("%d / %s", len(filtered), totLbl), totLbl)
			pgW, pgTxt := tabularSampleWidth(trf("chart.table.page_status", "page", maxP, "totalPages", maxP, "count", total), t.Type.Caption, 400), trf("chart.table.page_status", "page", r.requestsPage+1, "totalPages", pages, "count", len(filtered))
			pL, nL := tr("common.pagination.prev_cases"), tr("common.pagination.next_cases")
			tRow := rptDo(func() { rptSoft(bTxt, rptSN).Style(s.MinWidth(bW)) }, rptWrap(func() { rptCap(pgTxt) }, s.MinWidth(pgW), rptNS, s.Align(s.End)), func() { renderPagerArrows(&r.requestsPage, pages, pL, nL) })
			design.TooltipGroup(ui.Row().Style(s.Wrap(true), s.Align(s.Center), s.Gap(g.Tight)), tRow)
		})
	})
	reportSectionCard(remixicon.FileText, tr("reports.tables.requests.title"), trailing, func() {
		if total == 0 {
			secondaryCaption(tr("reports.tables.requests.empty"))
			return
		}
		hasUnsc := slices.ContainsFunc(reqs, func(req core.ReportRequest) bool { return emptyText(req.Quality) == "unscorable" })
		hasScored := hasUnsc || slices.ContainsFunc(reqs, func(req core.ReportRequest) bool { q := emptyText(req.Quality); return q == "pass" || q == "fail" })
		clearF := func() {
			r.requestsQuery, r.requestsFilter, r.requestsPage = "", "", 0
			qSig.Set("")
			fSig.Set("")
		}
		showFilters := len(reqs) >= 5 || hasScored || rptTrim(r.requestsQuery) != "" || r.requestsFilter != ""
		rptWhen(showFilters, func() {
			qOpts := rptPushIf([]design.NativeSelectOption[string]{{Value: "", Label: tr("dashboard.history.filter.all")}, {Value: "pass", Label: tr("reports.quality.pass")}, {Value: "fail", Label: tr("reports.quality.fail")}}, hasUnsc || r.requestsFilter == "unscorable", design.NativeSelectOption[string]{Value: "unscorable", Label: tr("reports.quality.unscorable")})
			sPh, qCol, clrLbl := tr("reports.tables.requests.search_placeholder"), tr("common.col.quality"), tr("common.table.clear_filters")
			hWrap(g.Tight, rptDo(
				func() { searchQueryBox(&r.requestsQuery, sPh, 220) },
				rptFn(hasScored || r.requestsFilter != "", func() { segmentedControl(qCol, &r.requestsFilter, qOpts) }),
				func() {
					ui.Spacer()
					outlineIconButton(remixicon.X, clrLbl).Disabled(func() bool { return rptTrim(qSig.Get()) == "" && fSig.Get() == "" }).OnClick(func() { clearF(); notifyActiveView() })
				},
			))
		})
		ui.Dynamic(func() {
			filtered := filterFor(qSig.Get(), fSig.Get())
			pages := max(1, (len(filtered)+reportRequestPageSize-1)/reportRequestPageSize)
			r.requestsPage = min(max(0, r.requestsPage), pages-1)
			rptCol("report-requests-body", s.MinHeight(240), sizeHeightTransition()).Children(func() {
				if len(filtered) == 0 {
					tableNoMatchEmptyState(func() { clearF(); notifyActiveView() })
					return
				}
				vis, _, _ := paginateSlice(filtered, &r.requestsPage, reportRequestPageSize)
				selectableTable(&r.requests, func(i int) any { return vis[i] }, func(i int) string { return reqs[vis[i]].CaseID })
				rem := currentTheme().Rem
				cols := []ui.TableColumn{{Title: tr("common.col.case"), MinWidth: rem(14)}, {Title: tr("common.col.category"), MinWidth: rem(11.5)}, {Title: tr("reports.tables.col_execution"), MinWidth: rem(9.5)}, {Title: tr("common.col.quality"), MinWidth: rem(9.5)}, numericColumnOf(ui.TableColumn{Title: tr("reports.tables.col_latency"), MinWidth: rem(7.5)})}
				tablePane := func() {
					insetTableBox("", false, func() {
						pageTable(&r.requests, tr("reports.tables.requests.aria_label"), cols, len(vis), func(row, col int) {
							req := reqs[vis[row]]
							switch col {
							case 0:
								rptCell(reportText(req.CaseID), 0, s.Color{}, false, true, true, true, pick(req.CaseID != "", reportText(req.CaseID), ""))
							case 1:
								cl := categoryLabelFor(req.CategoryLabel)
								rptCell(reportText(cl), 0, pick(cl == "", c.FgTertiary, c.FgSecondary), false, false, false, false, pick(cl != "", reportText(cl), ""))
							case 2:
								stKind := caseStateKind(req.State)
								isLive := stKind == rptSA
								inlineBadge(reportText(stateLabelFor(design.ContextLocale(), req.State)), stKind, badgeOptions{Size: design.SizeSM, Style: pick(isLive, badgeDot, badgeSoft), Live: isLive})
							case 3:
								rptQualityCell(req.Quality, reportQualityFor(req.Quality), false)
							case 4:
								hCenter(g.Atomic, rptDo(func() { rptNum(reportScaled(req.LatencyMS, 1000, "s"), 0, false, req.LatencyMS == nil).Style(rptM0) }, func() { rptIcon(remixicon.ChevronRight, 14, c.FgTertiary).Role(ui.RoleNone) })).Style(rptWFill, s.Justify(s.End))
							}
						}).Key("report-requests").Style(s.MaxHeight(ctx.Theme().Space(10)*10 + ctx.Theme().Space(9)))
					})
					rptOnRowSelect(&r.requests, len(vis), func(idx int) { r.detailCaseIndex, r.detailCaseOpen = vis[idx], true; ctx.Post(notifyActiveView) })
				}
				layoutSplitInspector(tablePane, func() { v.reportRequestInspectorPane(r, run, filtered) }, 420)
			})
		})
	})
}
func (m *mygoSVGStage) ok() bool                 { return m.view != nil && !m.view.IsDestroyed() }
func (m *mygoSVGStage) loadHTML(h string)        { rptWhen(m.ok(), func() { m.view.Page().LoadHTML(h, "") }) }
func (m *mygoSVGStage) native() ui.NativeWebView { return pick(m.ok(), ui.NativeWebView(m.view), nil) }
func (m *mygoSVGStage) destroy()                 { rptWhen(m.ok(), func() { m.view.Destroy() }); m.view = nil }
func ensureSVGNamespace(svg string) (string, bool) {
	off := pick(strings.HasPrefix(svg, "\ufeff"), len("\ufeff"), 0)
	body, dec := svg[off:], xml.NewDecoder(strings.NewReader(svg[off:]))
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	var root xml.StartElement
	for found := false; !found; {
		tok, err := dec.Token()
		if err != nil {
			return pick(err == io.EOF, "", svg), err != io.EOF
		}
		root, found = tok.(xml.StartElement)
	}
	if root.Name.Local != "svg" || (root.Name.Space != "" && root.Name.Space != svgNamespaceURI) {
		return "", false
	}
	pos, end, q := off+svgLeadingProlog.FindStringIndex(body)[1], -1, byte(0)
	if root.Name.Space == svgNamespaceURI || !strings.HasPrefix(svg[pos:], "<svg") || pos+4 >= len(svg) || !strings.ContainsRune(">/ \t\n\r", rune(svg[pos+4])) {
		return svg, true
	}
	for i := pos + 4; i < len(svg) && end < 0; i++ {
		ch := svg[i]
		q, end = pick(q != 0, pick(ch == q, byte(0), q), pick(ch == '\'' || ch == '"', ch, q)), pick(q == 0 && ch == '>', i, end)
	}
	if end < 0 {
		return svg, true
	}
	attrs := svg[pos+4 : end]
	ms := svgRootAttrRe.FindAllStringSubmatchIndex(attrs, -1)
	if k := slices.IndexFunc(ms, func(m []int) bool { return attrs[m[2]:m[3]] == "xmlns" }); k >= 0 {
		return svg[:pos+4+ms[k][4]+1] + svgNamespaceURI + svg[pos+4+ms[k][5]-1:], true
	}
	return svg[:pos+4] + ` xmlns="` + svgNamespaceURI + `"` + svg[pos+4:], true
}
func buildSVGPreviewHTML(svg string) (string, bool) {
	r, ok := pick(len(svg) > 0 && len(svg) <= inferyard.StudioMaxSVGBytes, func() (string, bool) { return ensureSVGNamespace(svg) }, func() (string, bool) { return "", false })()
	doc := pick(ok, svgStageFramePrefix+base64.StdEncoding.EncodeToString([]byte(r))+svgStageFrameSuffix, "")
	return doc, ok && len(doc) <= svgStageMaxHTML
}
func (v *viewState) createSVGStage() (svgStageView, error) {
	if v.newSVGStage != nil || v.win == nil {
		return pick(v.newSVGStage != nil, v.newSVGStage, func() (svgStageView, error) { return nil, errors.New("window unavailable") })()
	}
	w, err := v.win.NewWebView(mygo.WebViewOptions{BackgroundColor: "#ffffff", ScrollToContainer: true, Page: mygo.PageOptions{Untrusted: true}})
	return pick(err == nil, svgStageView(&mygoSVGStage{view: w}), nil), err
}
func (v *viewState) ensureSVGStage(rep *reportViewState, item core.ReportSVGOutput) bool {
	key, valid := rptPtr(item.SVG), item.Status == "ok" && item.SVG != nil
	if valid && rep.svgLoadedKey == key {
		return rep.svgStage != nil
	}
	doc, ok := pick(valid, func() (string, bool) { return buildSVGPreviewHTML(key) }, func() (string, bool) { return "", false })()
	if !ok {
		rep.releaseSVGStage()
		return false
	}
	if rep.svgStage == nil {
		st, err := pick(rep.svgStageErr, func() (svgStageView, error) { return nil, errors.New("") }, v.createSVGStage)()
		if err != nil {
			rep.svgStageErr, rep.svgLoadedKey = true, key
			return false
		}
		rep.svgStage = st
	}
	rep.svgLoadedKey = key
	rep.svgStage.loadHTML(doc)
	return true
}
func svgCaseLatencyMS(run core.ReportRun, outputs []core.ReportSVGOutput, index int) *float64 {
	if index < 0 || index >= len(outputs) {
		return nil
	}
	target, occ := outputs[index].CaseID, 0
	rptN(index, func(i int) { occ += pick(outputs[i].CaseID == target, 1, 0) })
	find := func(reqSVG bool) *float64 {
		seen := 0
		for _, req := range run.Requests {
			if req.CaseID == target && (!reqSVG || req.CategoryLabel == "svg") {
				if seen++; seen-1 == occ {
					return req.LatencyMS
				}
			}
		}
		return nil
	}
	return cmp.Or(find(true), find(false))
}
func (v *viewState) reportSVGSection(rep *reportViewState, run core.ReportRun) {
	t, outputs := design.TokensOf(), run.SVGOutputs
	g, in, c, ty, ttl := t.Space.Rel, t.Space.Inset, t.Color, t.Type, tr("reports.svg.title")
	if len(outputs) == 0 {
		rep.releaseSVGStage()
		hint := func() { infoBanner(tr("reports.svg.regenerate_hint")) }
		rptWhen(slices.ContainsFunc(run.Requests, func(req core.ReportRequest) bool { return strings.EqualFold(rptTrim(req.CategoryLabel), "svg") }), func() { reportSectionCard(remixicon.Layers, ttl, nil, hint) })
		return
	}
	rep.svgIndex = pick(rep.svgIndex < 0 || rep.svgIndex >= len(outputs), 0, rep.svgIndex)
	trailing := rptFn(len(outputs) > 1, func() {
		lbl, opts := tr("reports.svg.select_case"), make([]richSelectOption[int], len(outputs))
		rptEach(outputs, func(i int, it core.ReportSVGOutput) { opts[i] = richSelectOption[int]{Value: i, Label: it.CaseID} })
		spec := studioSelectSpec[int]{Key: "report-svg-picker", Name: lbl, Selected: &rep.svgIndex, Options: opts, MinPopupW: 220}
		hWrapCenter(g.Tight, rptDo(func() { secondaryCaption(lbl).Style(rpt1L, rptNS).Role(ui.RoleNone) }, rptWrap(func() { renderStudioSelect(spec) }, s.Width(220), rptMaxW))).Style(rptM0, rptMaxW)
	})
	reportSectionCard(remixicon.Layers, ttl, trailing, func() {
		item := outputs[rep.svgIndex]
		stLbl, lat := rptMsg("reports.svg.status.", item.Status, reportText(item.Status)), svgCaseLatencyMS(run, outputs, rep.svgIndex)
		metaS := trf("reports.svg.meta_bytes", "bytes", item.Bytes) + pick(lat != nil, " · "+trf("reports.svg.meta_latency", "latency", reportScaled(lat, 1000, "s")), "")
		hdr := rptDo(func() { truncText(item.CaseID, ty.Body, 700, c.FgPrimary, true) }, func() { rptSoft(stLbl, pick(item.Status == "ok", rptSS, rptSW)); ui.Spacer(); rptCap(metaS) })
		prA, prT := s.Of(s.MinHeight(captionLineHeight()), sizeHeightTransition()), func() { prettyText(item.Prompt).Style(s.FontSize(ty.Caption), s.TextColor(c.FgSecondary)).Selectable() }
		rptCol("", s.Gap(g.Atomic), s.Padding(in.NestedY, 0)).Children(rptDo(func() { hWrap(g.Tight, hdr) }, func() { rptCol("report-svg-prompt", prA).Children(func() { rptWhen(item.Prompt != "", prT) }) }))
		validSVG, stageBox, stH, rad := item.Status == "ok" && item.SVG != nil, ui.Box().Key("report-svg-stage"), s.Height(svgStageHeight), s.Radius(t.Radius.Inset)
		if validSVG && v.ensureSVGStage(rep, item) {
			aria, wv := trf("reports.svg.stage_aria", "case_id", item.CaseID), rep.svgStage.native()
			stageBox.Style(rptWFill, stH, s.Background(design.PaletteFor(false).Background), s.BorderWidth(1), s.BorderColor(pick(currentPreferences().HighContrast, c.BorderStrong, c.BorderDefault)), rad, s.Overflow(s.Clip)).Children(func() { ui.WebView(wv).Key("report-svg-webview").Style(rptWFill, stH, rad).Label(aria) })
		} else {
			rptWhen(!validSVG, rep.releaseSVGStage)
			msg, unav := rptMsg("reports.svg.message.", item.Status, tr("reports.svg.message.not_found")), tr("reports.svg.webview_unavailable")
			design.ApplyMaterial(stageBox.Style(rptWFill, stH, rptCenter, s.Padding(in.Surface)), design.MaterialSunken).Children(pick(!validSVG, func() { compactNotice(rptSW, msg) }, func() { infoBanner(unav) }))
		}
		collapseReveal("report-svg-source-wrap", validSVG, 0, func() {
			id := run.Source.RunID + "-" + item.CaseID
			design.FoldKeyed("svg-source-"+id, tr("reports.svg.source_fold"), func() {
				v.studioCodeBlock(studioCodeBlockOptions{
					Key:       "svg-src-" + id,
					Title:     item.CaseID + ".svg",
					Lang:      "xml",
					LangLabel: "svg",
					Code:      rptPtr(item.SVG),
					CopyLabel: tr("common.copy"),
					MaxHeight: 260,
					Compact:   true,
				})
			})
		})
	})
}
