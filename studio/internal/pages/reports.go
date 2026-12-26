package pages

import (
	"cmp"
	"context"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const reportsTabList, reportsTabAgentBench, reportsTabSweeps, compareMissing, shareIconWidth = 0, 1, 2, "—", 36

type (
	reportsListUIState struct{ query, sourceFilter string }
	cmpCol             struct {
		w  float32
		fn func()
	}
	osOpsPlatform  struct{ ID, LabelKey string }
	osOpsScoreItem struct {
		ID, LabelKey  string
		HasValue      bool
		Passed, Total *int
		PassRate      *float64
	}
	osOpsBreakdown struct {
		Items [3]osOpsScoreItem
		Any   bool
	}
	compareCategoryRow struct {
		ID, Label   string
		Left, Right *core.ReportCategory
	}
)

var canonicalOSOpsPlatforms = [3]osOpsPlatform{{"os_windows", "common.os.windows"}, {"os_linux", "common.os.linux"}, {"os_macos", "common.os.macos"}}

func rptDot(c s.Color) { ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), rptNS, s.Background(c)) }
func rptHeadingRow(ic func() *ui.SVG, sz float32, c s.Color, ttl string, l int) ui.Element {
	return hCenter(design.TokensOf().Space.Rel.Tight, func() { rptIcon(ic, sz, c); heading(ttl, l) })
}
func rptDotJoin(parts ...func()) {
	g, dot := design.TokensOf().Space.Rel.Atomic, func() { tertiaryCaption("·").Style(rptNS) }
	hWrapCenter(g, func() {
		for i, fn := range parts {
			pick(i == 0, fn, func() { hCenter(g, rptDo(dot, fn)).Style(rptM0, rptMaxW) })()
		}
	}).Style(rptFill)
}
func rptTip(lbl string, lines int, ex ...s.Attr) ui.Element {
	el := secondaryCaption(lbl).Style(append([]s.Attr{rptM0, s.MaxLines(lines)}, ex...)...)
	design.TooltipIfTruncated(el, lbl, lbl, design.TokensOf().Type.Caption, false)
	return el
}
func rptSplit(key string, compact bool, count int, render func(int)) {
	el, div := pick(compact, ui.Column, ui.Row)().Style(rptPushIf([]s.Attr{rptFill, s.Gap(0)}, !compact, s.Align(s.Stretch))...), pick(compact, cardDivider, cardVerticalDivider)
	rptWhen(key != "", func() { el.Key(key) })
	el.Children(func() { rptN(count, func(i int) { rptWhen(i > 0, func() { div() }); render(i) }) })
}
func (v *viewState) reportsListTabView() {
	if v.reportsError == nil && v.loaded && !v.hydrating && len(v.reportSummaries()) == 0 {
		if snap, ok := v.globalActiveTaskSnapshot(false); ok {
			v.renderReportsLiveEmptyState(snap)
			return
		}
	}
	v.reportsTableView()
}
func (v *viewState) renderReportsLiveEmptyState(snap activeTaskSnapshot) {
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	_, _, dotPattern := globalTaskKindMeta(snap.kind)
	badgeTitle := tr(pick(snap.kind == "sweep", "reports.empty.running_sweep_title", "reports.empty.running_benchmark_title"))
	centeredCanvas(layoutMaxFocusedDualEmpty, func() {
		card := design.ApplyMaterial(rptCol("reports-live-empty-state", s.Gap(g.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
		card.Children(func() {
			hWrapCenter(g.Tight, func() {
				centeredSlot(16, 16, func() { design.DotLoader(dotPattern, 14, c.AccentFg, "") })
				inlineBadge(badgeTitle, design.StateActive, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
				ui.Spacer()
				rptWhen(snap.etaLeft != "", func() { capTxt(snap.etaLeft, c.AccentFg, s.FontWeight(600), s.FontFeatures("tnum")) })
			}).Style(rptFill)
			heading(snap.title, 2).Style(rptM0)
			secondaryCaption(tr("reports.empty.running_desc")).Style(s.Pretty(true))
			cardInsetWell(ui.Column().Style(rptFill, s.Gap(g.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
				hWrapCenter(g.Tight, func() {
					bodyTxt(cmp.Or(snap.richProgress, snap.pillDetail), c.FgPrimary, s.FontWeight(600), s.FontFeatures("tnum"))
					ui.Spacer()
					rptWhen(snap.etaLeft != "", func() { secondaryCaption(snap.etaLeft).Style(s.FontFeatures("tnum")) })
				}).Style(rptFill)
				progressBar(float64(snap.fraction), snap.title).Style(s.Height(6))
			})
			hWrapCenter(g.Tight, func() {
				trailingIconButton(design.ButtonPrimary, tr("reports.empty.view_live_progress"), remixicon.ArrowRight).Key("reports-empty-view-progress").OnClick(v.withNotify(snap.onClick))
				rptWhen(len(v.sweeps) > 0, func() {
					outlineButton(tr("reports.action.view_batches")).OnClick(v.withNotify(func() { v.reportsTab = reportsTabSweeps }))
				})
			})
		})
	})
}
func (v *viewState) reportsView() {
	switch {
	case v.nodes.compareOpen:
		layoutDataCanvas(v.reportCompareView)
	case v.agentBench != nil && v.agentBench.opened != nil:
		layoutDataCanvas(v.agentBenchResultView)
	case v.openedReport != nil:
		v.reportView()
	default:
		v.reportsTab = pick(v.reportsTab < reportsTabList || v.reportsTab > reportsTabSweeps, reportsTabList, v.reportsTab)
		gap := design.TokensOf().Space.Rel.Group
		canNewAgent := (!v.remoteView() && v.newTaskEntryHint() == "") || (v.remoteView() && v.activeNode().Online && !v.busy)
		opt := emptyGuideOptions{
			Icon:        remixicon.Code,
			Title:       tr("reports.agent_bench.empty_title"),
			Description: tr("reports.agent_bench.empty_description"),
			Surface:     emptyCard,
			Action:      rptFn(canNewAgent, func() { rptClick(primaryButton(tr("agent_bench.action.new")), v.openNewAgentBench) }),
		}
		tabs := [3]func(){v.reportsListTabView, pick(v.agentBench == nil || len(v.agentBench.history) == 0, func() { emptyGuideCard(opt) }, v.agentBenchHistoryView), v.sweepsReportsTabView}
		t0, t1, t2 := tr("reports.tab.reports"), tr("common.agent_interaction"), tr("sweep.tab")
		layoutDataCanvas(func() {
			vStack(gap, rptDo(func() { v.pageUnderlineTabs(&v.reportsTab, t0, t1, t2) }, func() { design.TabPanel("reports", v.reportsTab, gap, tabs[v.reportsTab]) })).Key("reports-tabs")
		})
		v.reportSourcesDialog()
		v.reportComparePicker()
	}
}
func (v *viewState) matchReportRunAssets(ref string, run core.ReportRun) (nodeID, modelName, engineName string, ok bool) {
	nodeID, reg, fold := core.LocalNodeID, v.registry, strings.EqualFold
	if nID, _, rem := remoteReportReferenceParts(ref); rem {
		node, found := v.findNode(nID)
		if !found || !node.Online {
			return "", "", "", false
		}
		nodeID, reg = nID, core.ProjectNodeRegistry(node)
	}
	wM, wN := rptTrim(run.Model), normalizeMatchToken(rptTrim(run.Model))
	mi := pick(wM == "", -1, slices.IndexFunc(reg.Models, func(m core.ModelAsset) bool {
		return m.Available && (fold(m.Name, wM) || fold(modelLabel(m), wM) || (wN != "" && normalizeMatchToken(m.Name) == wN))
	}))
	if mi < 0 || len(reg.Engines) == 0 {
		return "", "", "", false
	}
	wE, wF, wB := rptTrim(core.ReportEngineDisplay(run.Profile.Engine)), rptTrim(emptyText(run.Profile.Engine.Family)), rptTrim(emptyText(run.Profile.Engine.BinaryPath))
	ei := slices.IndexFunc(reg.Engines, func(e core.EngineAsset) bool {
		return (wB != "" && cleanMatchPath(e.Path) == cleanMatchPath(wB)) || (wE != "" && fold(e.Name, wE))
	})
	ei = pick(ei < 0 && wF != "", slices.IndexFunc(reg.Engines, func(e core.EngineAsset) bool { return fold(e.Family, wF) }), ei)
	eng := reg.Engines[max(0, ei)].Name
	return nodeID, reg.Models[mi].Name, eng, eng != ""
}
func (v *viewState) canRunReportRun(ref string, run core.ReportRun) bool {
	_, _, _, ok := v.matchReportRunAssets(ref, run)
	return ok
}
func (v *viewState) openServiceParamsFromReportRun(ref string, run core.ReportRun) {
	if nodeID, modelName, engineName, ok := v.matchReportRunAssets(ref, run); ok {
		rptWhen(nodeID != "" && nodeID != v.activeNodeID(), func() { v.selectViewNode(nodeID) })
		v.navigateTo("services", "")
		v.openServiceParamsDrawerForPreset(core.ServicePreset{Model: modelName, Engine: engineName, ContextSize: pick(rptPtr(run.ContextSize) > 0, rptPtr(run.ContextSize), int64(8192))})
	}
}
func (v *viewState) runRemoteReport(report core.UnifiedReportSummary, action string) {
	if nodeID, reportID, ok := remoteReportReferenceParts(report.ReportRef); ok && !v.busy {
		res := action == "resume"
		v.workAs("remote-report-"+action, func() (string, *core.ApiError) {
			fn := pick(res, v.nodes.resumeRemoteFn, v.nodes.rerunRemoteFn)
			rptWhen(fn == nil && v.service != nil, func() { fn = pick(res, v.service.ResumeRemoteReport, v.service.RerunRemoteReport) })
			if fn == nil {
				return "", core.Err("not_found")
			}
			_, err := fn(v.nodeContext(), nodeID, reportID)
			return pick(err == nil, l10n.TR(pick(res, "nodes.reports.resumed", "nodes.reports.rerunning")), ""), err
		})
	}
}
func unifiedReportNodeName(r core.UnifiedReportSummary) string {
	n := rptTrim(r.NodeName)
	return pick(!r.IsRemote && (n == "" || n == core.LocalNodeID), tr("nodes.role.local"), n)
}
func (v *viewState) comparisonReportNameFor(ref string) string {
	rs := v.reportSummaries()
	i := slices.IndexFunc(rs, func(r core.UnifiedReportSummary) bool { return r.ReportRef == ref })
	return pick(i >= 0, func() string { return unifiedReportNodeName(rs[i]) + " · " + reportHeadingFor(rs[i].ReportSummary) }, func() string { return ref })()
}
func (v *viewState) openReportComparePicker() {
	if rs, n := v.reportSummaries(), &v.nodes; len(rs) >= 2 {
		has := func(q string) bool {
			return slices.ContainsFunc(rs, func(r core.UnifiedReportSummary) bool { return r.ReportRef == q })
		}
		rptWhen(!has(n.compareLeftRef), func() { n.compareLeftRef = rs[0].ReportRef })
		rptWhen(!has(n.compareRightRef) || n.compareRightRef == n.compareLeftRef, func() {
			i := slices.IndexFunc(rs, func(r core.UnifiedReportSummary) bool { return r.ReportRef != n.compareLeftRef })
			n.compareRightRef = pick(i >= 0, rs[max(0, i)].ReportRef, "")
		})
		n.comparePickerOpen = true
	}
}
func (v *viewState) reportComparePicker() {
	studioDialog(&v.nodes.comparePickerOpen, design.DialogOptions{Label: tr("nodes.compare.title")}, func(panel ui.Element) {
		panel.Key("report-compare-picker").Style(s.Width(ui.Current().Theme().Space(140)), s.MaxWidth(s.Percent(92)))
		n, rs := &v.nodes, v.reportSummaries()
		blk, tip, rLbl, ttl := n.compareLeftRef == "" || n.compareRightRef == "" || n.compareLeftRef == n.compareRightRef, tr("nodes.compare.same_report_disabled"), tr("nodes.compare.run"), tr("nodes.compare.title")
		refSel := func(k, lk string, sel *string, ex string) {
			opts := make([]design.NativeSelectOption[string], len(rs))
			for i, r := range rs {
				opts[i] = design.NativeSelectOption[string]{Value: r.ReportRef, Label: v.comparisonReportNameFor(r.ReportRef), Disabled: ex != "" && r.ReportRef == ex && r.ReportRef != *sel}
			}
			studioSelectField(studioSelectFieldSpec[string]{Key: k, Name: tr(lk), Selected: sel, Options: opts})
		}
		runBtn := func() ui.Element { return rptClick(primaryButton(rLbl).Disabled(blk), v.loadReportComparison) }
		body := rptDo(func() { refSel("compare-left-select", "nodes.compare.left", &n.compareLeftRef, n.compareRightRef) }, func() { refSel("compare-right-select", "nodes.compare.right", &n.compareRightRef, n.compareLeftRef) })
		foot := rptDo(func() { rptClick(button(tr("common.cancel")), func() { n.comparePickerOpen = false }) }, func() { design.WithDisabledTooltip(pick(blk, tip, ""), runBtn) })
		design.DialogScrollScaffold("report-compare-picker-scroll", func() { heading(ttl, 2) }, body, foot)
	})
}
func (v *viewState) findSweepIDForOpenedReport() string {
	rep := v.openedReport
	if rep == nil {
		return ""
	}
	ref := rptTrim(rep.reference)
	nid, _, rem := remoteReportReferenceParts(ref)
	nodeID, rs := pick(rem, nid, core.LocalNodeID), v.reportSummaries()
	lu, i := v.buildSweepRunLookupForNode(nodeID), slices.IndexFunc(rs, func(u core.UnifiedReportSummary) bool {
		return u.ReportRef == ref || (!u.IsRemote && nodeID == core.LocalNodeID && (u.ReportId == ref || cleanMatchPath(u.Path) == cleanMatchPath(ref)))
	})
	runID := ""
	if rep.index != nil && rep.run >= 0 && rep.run < len(rep.index.Runs) {
		src := rep.index.Runs[rep.run].Source
		runID = cmp.Or(lu.byPath.get(cleanMatchPath(src.Path)), pick(!lu.partial, lu.byRunID.get(rptTrim(src.RunID)), ""))
	}
	return cmp.Or(pick(i >= 0, func() string { return lu.sweepIDForUnifiedReport(rs[i]) }, func() string { return "" })(), lu.byReportPath.get(normalizeReportLookupKey(ref)), pick(!lu.partial && nodeID == core.LocalNodeID, lu.byReportID.get(displayName(ref)), ""), runID)
}
func (v *viewState) openNewSweepBenchmark() {
	if v.remoteView() && (!v.activeNode().Online || v.busy) {
		return
	}
	v.closeOpenedReport()
	v.openOptimizePage("", "", false)
}
func (v *viewState) sweepsReportsTabView() {
	t, loadTxt := design.TokensOf(), tr("reports.list.loading")
	g, retryLbl := t.Space.Rel, tr("reports.list.retry_load")
	if v.sweepsError != nil {
		errorRecoveryBanner(v.sweepsError, func() { rptClick(refreshIconButton(retryLbl, false), v.refreshAction) })
		if len(v.sweeps) == 0 {
			return
		}
	}
	lCard := func() {
		el := ui.Row().Key("reports-sweeps-loading").Style(rptWFill, s.MinHeight(220), rptCenter, s.Gap(g.Tight), s.Padding(t.Card.Padding))
		design.ApplyMaterial(el, design.MaterialCard).Children(func() { activitySpinner(loadTxt); secondaryCaption(loadTxt) })
	}
	rptLoadHost("reports-sweeps-host", "reports-sweeps-load", 220, g.Group, !v.loaded || v.hydrating, lCard, func() {
		if len(v.sweeps) == 0 {
			tip, onClick := v.benchmarkCreateAction(design.ContextLocale(), v.openNewSweepBenchmark, v.openNewSweepBenchmark)
			emptyGuideCard(emptyGuideOptions{
				Icon:        remixicon.SlidersHorizontal,
				Title:       tr("reports.sweeps.empty_title"),
				Description: tr("reports.sweeps.empty_description"),
				Surface:     emptyCard,
				Action: func() {
					btn := design.WithDisabledTooltip(tip, func() ui.Element { return primaryButton(tr("sweep.action.start")).Disabled(tip != "") })
					rptWhen(tip == "" && onClick != nil, func() { rptClick(btn, onClick) })
				},
			})
			return
		}
		multi := len(v.nodes.snapshots) > 1 || slices.ContainsFunc(v.sweeps, func(r core.SweepRecord) bool { return cmp.Or(rptTrim(r.NodeID), core.LocalNodeID) != core.LocalNodeID })
		staggerColumn("reports-sweeps-list", g.Group, func(it *design.StaggerList) {
			for _, r := range v.sweeps {
				it.Item("report-sweep-"+r.ID, func() { v.renderReportSweepCard(r, multi) })
			}
		})
	})
}
func (v *viewState) renderReportSweepCard(rec core.SweepRecord, multiNode bool) {
	t, title := design.TokensOf(), sweepRecordTitle(rec)
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	done, failed, excluded, skipped, active := sweepProgressCounts(rec)
	total, finished := len(rec.Items), done+failed+excluded+skipped
	attrs := rptPushIf([]s.Attr{s.Gap(g.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX)}, !ui.Current().Preferences().HighContrast, s.Hover(s.BorderWidth(t.Card.Edge), s.BorderColor(c.BorderStrong)))
	design.ApplyMaterial(rptCol("reports-sweep-card-"+rec.ID, attrs...), design.MaterialCard).Children(func() {
		hWrap(g.Group, func() {
			hdr := rptClick(ui.Row().Key("open-report-sweep-"+rec.ID).Style(rptG1, s.MinWidth(200), s.Align(s.Center), s.Gap(g.Group), s.Padding(in.ControlY), s.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().Label(title), func() { v.openSweepFromReports(rec.ID, "") })
			applyHoverPressBg(hdr, s.Color{}, c.SurfaceHover, c.SurfacePressed, false).Children(func() {
				v.renderSweepRecordIcon(rec, 40, 18, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding))
				vGrow(g.Atomic, func() {
					singleEng, multiEng := v.sweepRecordEngineInfo(rec)
					nodeID := cmp.Or(rptTrim(rec.NodeID), core.LocalNodeID)
					n, nOk := v.findNode(nodeID)
					nLbl, nKind, mLbl := pick(nodeID == core.LocalNodeID, tr("nodes.role.local"), pick(nOk, v.nodeName(n), nodeID)), pick(nodeID == core.LocalNodeID, rptSN, rptSI), tr(pick(rec.IsCombo(), "sweep.mode.combo", "sweep.mode.params"))
					sLbl, sOpt, tFn := tr("sweep.result.stale"), badgeOptions{Size: design.SizeSM}, func() {
						tooltipOnParentIfTruncated(hdr, scLine(title, ty.CardTitle, s.Bold, c.FgPrimary, false, rptM0).TruncateMiddle(), title, ty.CardTitle, 700)
					}
					hWrapCenter(g.Tight, rptDo(tFn, func() { smBadge(mLbl, rptSN, badgeOutline) }, rptFn(!multiEng && singleEng != "" && nodeID == core.LocalNodeID, func() { computeBackendBadge(v.engineComputeBackendByName(singleEng)) }), rptFn(multiNode || nodeID != core.LocalNodeID, func() { inlineBadge(nLbl, nKind, sOpt) }), rptFn(v.sweepResultUI().staleIDs[rec.ID], func() { inlineBadge(sLbl, rptSW, sOpt) }))).Style(rptFill)
					sampleN := max(99, len(rec.Items))
					countsW, capI := tabularSampleWidth(trf("sweep.result.counts", "done", sampleN, "total", sampleN, "failed", 99, "excluded", 99), ty.Caption, 400), func(txt string, w float32) func() { return func() { captionNum(txt).Style(s.MinWidth(w)) } }
					rptDotJoin(capI(trf("sweep.result.counts", "done", done, "total", len(rec.Items), "failed", failed, "excluded", excluded), countsW), capI(trf("sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS)), 0), capI(trf("sweep.result.elapsed", "duration", sweepElapsedText(rec, time.Now)), 0))
				})
			})
			contDis, stW, cLbl, aCtr, running := v.busy || v.activeSweepID() != "", sweepStateBadgeMinWidth(), tr("sweep.action.continue"), s.AlignSelf(s.Center), rec.State == core.SweepStateRunning
			cont, stFn := func() { v.continueSweep(rec.ID, false) }, func() {
				inlineBadge(sweepStateLabelFor(rec.State), sweepStateKind(rec.State), badgeOptions{Size: design.SizeSM, Style: pick(running, badgeDot, badgeSoft), Live: running}).Style(s.MinWidth(stW))
			}
			cFn := func() { rptClick(outlineIconButton(remixicon.Play, cLbl).Style(aCtr).Disabled(contDis), cont) }
			design.TooltipGroup(ui.Row().Style(rptNS, s.Align(s.Center), s.Gap(g.Tight)), rptDo(stFn, rptFn(rec.State == core.SweepStateInterrupted && !v.sweepContinueBlocked(rec), cFn)))
		})
		rc, showProg := rec.EffectiveRecommendation(), rec.State == core.SweepStateRunning && total > 0
		collapseReveal("reports-sweep-footer-"+rec.ID, showProg || rc != nil, 0, func() {
			pLbl := trf("sweep.result.progress", "finished", finished, "total", total, "remaining", active)
			recWell := func() {
				hWrap(g.Tight, func() {
					w, hasW := rec.ItemByIndex(rptPtr(rc.Index))
					if rc.Index == nil || !hasW {
						rptIcon(remixicon.TriangleAlert, 14, t.State.ForKind(rptSW))
						truncText(tr("sweep.recommend.none_title")+" · "+trf("sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)), ty.Caption, 400, c.FgSecondary, true).Style(rptG1)
						return
					}
					combo, pSub, met := pick(rec.IsCombo(), sweepItemCombo(w), cmp.Or(sweepItemParamSummary(rec, w), rptFmt("#%d", w.Index+1))), pick(rec.IsCombo() && len(w.Values) > 0, sweepItemParamSummary(rec, w), ""), core.SweepDisplayMetric(rec)
					mLbl, spd, pass, mem := tr(pick(met == core.SweepSpeedDecode, "common.metric.decode_speed", "common.metric.output_throughput")), formatSweepSpeed(w.Metrics, met), formatSweepPassRate(w.Metrics), formatSweepPeakMemory(w.Metrics)
					rptIcon(remixicon.Star, 14, semanticAccentColor(design.StateScale(rptSS)))
					rptSoft(tr("sweep.recommend.title"), rptSS)
					truncTextMiddle(combo, ty.Caption, 700, c.FgPrimary, true)
					rptWhen(pSub != "", func() { rptCell("· "+pSub, ty.Caption, c.FgSecondary, false, true, false, false, pSub) })
					ui.Spacer()
					hWrapCenter(g.Tight, rptDo(rptFn(pass != "—", func() { rptNum(pass, ty.Caption, true, false) }), rptFn(spd != "—", func() { design.Tooltip(smBadge(spd, rptSN, badgeOutline), mLbl+" · "+spd) }), rptFn(mem != "—", func() { rptCap(mem) }))).Style(rptNS)
				}).Style(s.Padding(in.NestedY, 0))
			}
			rptCol("", s.MinHeight(40), s.Justify(s.Center), sizeHeightTransition()).Children(pick(showProg, func() { progressBar(float64(finished)/float64(total), pLbl).Style(s.Height(4)) }, recWell))
		})
	})
}
func (v *viewState) reportSourceView(report *reportViewState, run core.ReportRun, sweepID string) {
	ref, bLbl, bAria := pick(report != nil, rptTrim(rptPtr(report).reference), ""), tr("sweep.history.open_batch"), trf("reports.list.open_batch_aria", "id", sweepShortID(sweepID))
	onO := func() { v.openSweepFromReports(sweepID, ref) }
	openB := func() { rptClick(outlineIconButton(remixicon.SlidersHorizontal, bLbl).Label(bAria), onO) }
	reportSectionCard(remixicon.Server, tr("reports.detail.source.title"), rptFn(sweepID != "", openB), func() {
		rs, stop, srcPath := v.reportSummaries(), run.Summary.StopReason, rptTrim(run.Source.Path)
		i := slices.IndexFunc(rs, func(u core.UnifiedReportSummary) bool { return ref != "" && u.ReportRef == ref && u.IsRemote })
		items := rptPushIf([]factGridItem(nil), i >= 0, factGridItem{Label: tr("reports.detail.source.machine"), Value: pick(i >= 0, func() string {
			u := rs[i]
			return strings.Join(rptPushIf([]string{unifiedReportNodeName(u), tr(pick(u.VerifiedFromRaw, "nodes.reports.verified", "nodes.reports.unverified"))}, !u.SourceOnline, tr("nodes.remote.offline")), " · ")
		}, func() string { return "" })()})
		items = rptPushIf(append(items, factGridItem{Label: tr("common.stage.run"), Value: rptTrim(run.Source.RunID), Monospace: true, SingleLine: true}), sweepID != "", factGridItem{Label: tr("reports.detail.source.batch"), Value: trf("sweep.history.mode", "id", sweepShortID(sweepID)), Monospace: true})
		factGrid(rptPushIf(append(items, factGridItem{Label: tr("common.stop_reason"), ValueNode: rptFn(stop != "", func() {
			isLive := stop == "run_in_progress"
			inlineBadge(stopReasonLabelFor(stop), stopReasonStateKind(stop), badgeOptions{Size: design.SizeSM, Style: pick(isLive, badgeDot, badgeSoft), Live: isLive})
		})}), srcPath != "", factGridItem{Label: tr("dashboard.history.run_path_label"), Value: srcPath, FullWidth: true, Monospace: true, SingleLine: true, Copyable: true}))
	})
}
func reportSweepHistoryBadge(key string, onClick func()) {
	t, scale, lbl := design.TokensOf(), design.StateScale(rptSI), tr("sweep.history.badge")
	bdr := pick(currentPreferences().HighContrast, t.Color.BorderStrong, t.Color.BorderSubtle)
	ui.ButtonBase().Key(key).Label(lbl).Style(rptNS, s.AlignSelf(s.Center), rptCenter, s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.Radius(t.Radius.Full), s.Background(t.Color.Surface), s.BorderWidth(1), s.BorderColor(bdr), s.Hover(s.Background(t.Color.SurfaceHover))).OnClick(onClick).OnShortcut(0, ui.KeyEnter, onClick).Children(func() { scLine(lbl, t.Type.ShellLabel, 400, scale.Fg, true) })
}

func (v *viewState) reportSourcesDialog() {
	t, ch, trd, title := design.TokensOf(), &v.reportChoices, func(k string) string { return tr("reports.dialog." + k) }, tr("reports.action.create_from_history")
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	srcTM := func(r core.RunSummary) (string, string) {
		st := historyStarted(r)
		return joinNonEmptyParts(displayValue(historyModel(r)), core.ReportEngineDisplay(core.ReportEngine{BinaryPath: r.Engine, Family: r.EngineFamily})), joinNonEmptyParts(historyBundleDisplay(r), runScore(r), pick(st != "" && st != "—", st, shortRunIDTime(r.RunId)))
	}
	drawer(&v.reportDialogOpen, drawerOptions{Label: title, Title: title, Width: currentTheme().Space(140), GuardClose: v.reportDialogOpen && ch.Len() > 0, SuspendDismiss: v.reportDiscardConfirm, OnCloseAttempt: func() { v.reportDiscardConfirm = true; notifyActiveView() }}, func(panel ui.Element) {
		panel.Key("report-sources-drawer")
		body, hyd, lTxt := ui.Column().Key("report-sources-body").Style(rptGrowBox, s.Gap(g.Group)), !v.loaded || v.hydrating, trd("loading")
		showHyd, spin := delayedVisible(body, "report-sources-load", hyd), func() { activitySpinner(lTxt); secondaryCaption(lTxt) }
		body.Children(func() {
			secondaryCaption(trd("select_runs"))
			runs, bA, rLbl := v.historyRuns(), []s.Attr{rptWFill, rptG1, s.MinHeight(220)}, trd("retry_load")
			box := func(ex ...s.Attr) ui.Element { return ui.Column().Style(append(bA, ex...)...) }
			switch {
			case v.historyError != nil:
				rBtn := func() { rptClick(refreshIconButton(rLbl, false), v.refreshAction) }
				errFn := func() { errorRecoveryBanner(v.historyError, rBtn) }
				pick(len(runs) == 0, func() { box().Children(errFn) }, errFn)()
			case len(runs) > 0:
				collapseReveal("report-sources-hydrating", showHyd, 0, func() { hRow(g.Tight, spin) })
			case hyd:
				ui.Row().Key("report-sources-empty-loading").Style(rptWFill, rptG1, s.MinHeight(220), rptCenter, s.Gap(g.Tight)).Children(func() { rptWhen(showHyd, spin) })
			default:
				newL := tr("shell.nav.new_task")
				eg := emptyGuideOptions{Icon: remixicon.FileText, Title: trd("empty"), Surface: emptySunken, Action: func() { rptClick(primaryButton(newL), func() { v.reportDialogOpen = false; v.newBenchmark() }) }}
				box(s.Justify(s.Center)).Children(func() { emptyGuideCard(eg) })
			}
			for p := range ch.All() {
				rptWhen(!slices.ContainsFunc(runs, func(r core.RunSummary) bool { return r.Path == p }), func() { ch.Remove(p) })
			}
			rptWhen(len(runs) > 0, func() {
				itemRad, srch, lAria := design.ConcentricRadius(t.Radius.Inset, g.Atomic), cmp.Or(pageWindowState("report-sources-search", func() selectSearchState { return selectSearchState{} }), &selectSearchState{}), trd("sources_list_aria")
				querySig := bindSignal(&srch.query, false)
				selAll, clrAll, allDis := func() {
					curQ := querySig.Peek()
					srch.query = curQ
					for _, r := range runs {
						p, m := srcTM(r)
						rptWhen(ch.Len() < 100 && selectQueryMatches(curQ, p, m), func() { ch.Add(r.Path) })
					}
					notifyActiveView()
				}, func() { ch.Clear(); notifyActiveView() }, ch.Len() >= min(len(runs), 100)
				listBody := func() {
					ui.Dynamic(func() {
						curQ := querySig.Get()
						srch.query = curQ
						matched := 0
						for _, r := range runs {
							primary, meta := srcTM(r)
							if !selectQueryMatches(curQ, primary, meta) {
								continue
							}
							matched++
							path, checked, cbH := r.Path, ch.Has(r.Path), false
							setC, sig := func(on bool) { pick(on, ch.Add, ch.Remove)(path) }, ui.NewSignal(checked)
							watchChanges(sig.Get, func(on, _ bool) { rptWhen(on != ch.Has(path), func() { cbH = true; setC(on); notifyActiveView() }) })
							row := rptCol(path, s.Gap(g.Atomic), s.Padding(in.NestedY, in.NestedX), s.Radius(itemRad), pick(checked, s.Background(c.AccentSelection), s.Hover(s.Background(c.SurfaceHover)))).Children(func() { design.Checkbox(sig, primary).Disabled(v.busy); captionNum(meta).Style(rptM0) })
							onR := func() { rptWhen(!cbH, func() { setC(!ch.Has(path)); notifyActiveView() }); cbH = false }
							rptWhen(!v.busy, func() { row.OnClick(onR) })
						}
						rptWhen(matched == 0, func() { studioSelectNoMatch(curQ, len(runs)) })
					})
				}
				padS, qPtr, nR, em := s.Padding(in.NestedY, max(in.NestedX, scrollbarGutter)), &srch.query, len(runs), ch.Len() == 0
				tb := func() { multiSelectFilterToolbar("report-sources-bar", lAria, qPtr, nR, allDis, em, selAll, clrAll) }
				box(s.Gap(g.Atomic), siblingPositionTransition()).Key("report-sources-wrap").Children(rptDo(tb, func() { rptSunkenScroll("report-sources-host", "report-sources", lAria, 0, 200, false, padS, listBody) }))
			})
			count, create := ch.Len(), func() {
				var paths []string
				rptEach(runs, func(_ int, r core.RunSummary) { paths = rptPushIf(paths, ch.Has(r.Path), r.Path) })
				v.reportDialogOpen = false
				v.createReportFromPaths(paths)
			}
			cardDivider()
			cDis, cLbl, cBusy, clsLbl := v.busy || count < 1 || count > 100, trd("create"), v.actionBusy("create-report"), tr("common.close")
			cBtn, closeD := func() ui.Element { return rptClick(primaryActionButton(cLbl, cBusy).Disabled(cDis), create) }, func() { v.reportDiscardConfirm, v.reportDialogOpen = ch.Len() > 0, ch.Len() > 0 }
			cntTxt, cntFg, tip := trf("reports.dialog.selected_count", "count", count), pick(count > 100, c.Danger.Fg, c.FgSecondary), pick(count < 1 || count > 100, trd("selection_range_hint"), "")
			hWrap(g.Tight, rptDo(func() { scTxt(cntTxt, ty.Caption, 400, cntFg, true, rptG1) }, func() { rptClick(button(clsLbl), closeD) }, func() { design.WithDisabledTooltip(tip, cBtn) }))
		})
	})
	confirmAlertDialog(&v.reportDiscardConfirm, trd("discard_aria"), trd("discard_title"), trd("discard_message"), trd("discard_confirm"), trd("discard_cancel"), false, func() { ch.Clear(); v.reportDialogOpen = false; notifyActiveView() })
}

func rptCmpColW() float32 {
	return ui.Current().Theme().Space(pick(isCompactContent(0), float32(36), float32(48)))
}
func rptCompareRow(div bool, leading func(), cols ...cmpCol) {
	t := design.TokensOf()
	rptDiv(div)
	putCol := func(_ int, c cmpCol) { ui.Box().Style(s.Width(c.w), rptNS, s.Align(s.End)).Children(c.fn) }
	ui.Row().Style(rptPushIf([]s.Attr{rptWFill, s.Align(s.Center), s.Gap(t.Space.Rel.Group)}, div, s.Padding(t.Space.Inset.ControlY, 0))...).Children(rptDo(rptWrap(leading, rptG1, rptM0), func() { rptEach(cols, putCol) }))
}
func cmpHdrCol(w float32, hdr string, backends []string) cmpCol {
	t := design.TokensOf()
	g, fg, sz, bList := t.Space.Rel.Atomic, t.Color.FgSecondary, t.Type.Caption, func() { rptEach(backends, func(_ int, b string) { computeBackendBadge(b) }) }
	body := rptDo(func() { rptCell(hdr, sz, fg, true, false, true, false, hdr).Style(s.MaxWidth(w)) }, rptFn(len(backends) > 0, func() { hWrapCenter(g, bList).Style(s.Justify(s.End)) }))
	return cmpCol{w, func() { ui.Column().Style(s.Width(w), rptNS, s.Align(s.End), s.Gap(g)).Children(body) }}
}
func cmpValCol(w float32, val string, size float32, sel bool) cmpCol {
	c := design.TokensOf().Color
	fg, tip := pick(val == compareMissing, c.FgTertiary, c.FgPrimary), pick(val != compareMissing, val, "")
	return cmpCol{w, func() { rptCell(val, size, fg, false, true, true, sel, tip).Style(s.MaxWidth(w)) }}
}
func formatCompareQualityParts(m core.ReportCompareMetrics) (string, string) {
	return pick(m.Rate == nil, compareMissing, rptFmt("%.1f%%", rptPtr(m.Rate)*100)), pick(m.Rate != nil && m.Passed != nil && m.Valid != nil, rptFmt("(%d/%d)", rptPtr(m.Passed), rptPtr(m.Valid)), "")
}
func formatCompareQuality(m core.ReportCompareMetrics) string {
	r, c := formatCompareQualityParts(m)
	return pick(c == "", r, r+" "+c)
}
func (v *viewState) loadReportComparison() {
	left, right := v.nodes.compareLeftRef, v.nodes.compareRightRef
	if left == "" || right == "" || left == right {
		v.nodes.compareErr = &core.ApiError{Code: "invalid_request", Message: l10n.TR("nodes.compare.select_two")}
		return
	}
	compare := v.nodes.compareReportsFn
	rptWhen(compare == nil && v.service != nil, func() { compare = v.service.CompareReports })
	if compare == nil {
		return
	}
	v.nodes.comparePickerOpen, v.nodes.compareOpen, v.nodes.compareLoading, v.nodes.compareErr = false, true, true, nil
	v.workAs("compare-reports", func() (string, *core.ApiError) {
		c, err := compare(left, right)
		v.updateView(func() { v.nodes.comparison, v.nodes.compareErr, v.nodes.compareLoading = c, err, false })
		return "", err
	})
}
func (v *viewState) reportCompareView() {
	defer v.reportComparePicker()
	t, trc, miss := design.TokensOf(), func(k string) string { return tr("nodes.compare." + k) }, compareMissing
	g, c, ty := t.Space.Rel, t.Color, t.Type
	rptLoadHost("report-compare-host", "report-compare-load", 360, g.Section, v.nodes.compareLoading, pageLoadingSkeleton, func() {
		d := v.nodes.comparison
		if v.nodes.compareErr != nil || d == nil {
			rptWhen(v.nodes.compareErr != nil, func() { errorView(v.nodes.compareErr) })
			return
		}
		lHdr, rHdr, colW := v.comparisonReportNameFor(d.LeftRef), v.comparisonReportNameFor(d.RightRef), rptCmpColW()
		oneB := func(b string) []string { return pick(b == "", []string(nil), []string{b}) }
		splitSub, lFull, rFull := colW < 170, formatCompareQuality(d.LeftQuality), formatCompareQuality(d.RightQuality)
		lRate, lCnt := formatCompareQualityParts(d.LeftQuality)
		rRate, rCnt := formatCompareQualityParts(d.RightQuality)
		mSz, qLbl := fitMetricScale(pick(splitSub, []string{lRate, rRate}, []string{lFull, rFull}), ty.Metric, 700, colW), trc("quality")
		qCol := func(rate, cnt, full string) cmpCol {
			spB := func() { rptNum(rate, mSz, true, false); rptCap(cnt) }
			sp := func() { ui.Column().Style(s.Align(s.End), s.Gap(g.Atomic)).Children(spB) }
			return cmpCol{colW, pick(splitSub && cnt != "", sp, func() { rptNum(full, mSz, true, full == miss) })}
		}
		lB, rB := pick(len(d.LeftBackends) > 0, d.LeftBackends, oneB(d.LeftBackend)), pick(len(d.RightBackends) > 0, d.RightBackends, oneB(d.RightBackend))
		hL, hR, qL, qR := cmpHdrCol(colW, lHdr, lB), cmpHdrCol(colW, rHdr, rB), qCol(lRate, lCnt, lFull), qCol(rRate, rCnt, rFull)
		cardColumn(g.Tight, rptDo(func() { rptCompareRow(false, func() { heading(qLbl, 2) }, hL, hR) }, func() { rptCompareRow(true, func() { rptTip(qLbl, 2) }, qL, qR) }))
		fn := func(p *float64, dv float64, u string) string {
			return pick(p == nil, miss, rptFmt("%.1f %s", rptPtr(p)/dv, u))
		}
		sideM := func(ok bool, m, fb string) string { return pick(ok, cmp.Or(rptTrim(m), rptTrim(fb), miss), miss) }
		for i, run := range d.Runs {
			cardColumn(g.Atomic, func() {
				lead := rptDo(func() { modelIconBox(v.modelIconHint(run.Model), 28, t.Radius.Inset) }, func() { rptCell(run.Model, ty.CardTitle, s.Color{}, true, false, true, false, run.Model) })
				rptCompareRow(false, func() { hCenter(g.Tight, lead).Style(rptM0) }, cmpHdrCol(colW, lHdr, oneB(run.LeftBackend)), cmpHdrCol(colW, rHdr, oneB(run.RightBackend)))
				spM, lm, rm := cmp.Or(run.SpeedMetric, core.CompareSpeedOutput), rptPtr(run.Left), rptPtr(run.Right)
				ratio := pick(run.SpeedupRatio != nil, trf("nodes.compare.ratio", "ratio", rptFmt("%.2f", rptPtr(run.SpeedupRatio))), miss)
				for _, r := range [7][3]string{{"models", sideM(run.Left != nil, run.LeftModel, run.Model), sideM(run.Right != nil, run.RightModel, run.Model)}, {"quality", formatCompareQuality(lm), formatCompareQuality(rm)}, {"latency_p50", fn(lm.LatencyP50Ms, 1, "ms"), fn(rm.LatencyP50Ms, 1, "ms")}, {"latency_p95", fn(lm.LatencyP95Ms, 1, "ms"), fn(rm.LatencyP95Ms, 1, "ms")}, {pick(spM == core.CompareSpeedDecode, "decode", "output"), fn(core.CompareSpeed(run.Left, spM), 1, "tok/s"), fn(core.CompareSpeed(run.Right, spM), 1, "tok/s")}, {pick(spM == core.CompareSpeedDecode, "speedup_decode", "speedup"), miss, ratio}, {"memory", fn(lm.PeakMemoryBytes, 1<<30, "GiB"), fn(rm.PeakMemoryBytes, 1<<30, "GiB")}} {
					rptCompareRow(true, func() { rptTip(trc(r[0]), 2) }, cmpValCol(colW, r[1], ty.Body, true), cmpValCol(colW, r[2], ty.Body, true))
				}
			})
			v.compareRunCategoriesCard(i, run, lHdr, rHdr)
		}
		rptWhen(len(d.Cases) > 0, func() {
			reqSum := func(q *core.ReportRequest) string {
				r := rptPtr(q)
				hd := pick(rptTrim(emptyText(r.Quality)) != "", reportQualityFor(r.Quality), pick(r.State != "", stateLabelFor(design.ContextLocale(), r.State), ""))
				return pick(q == nil, miss, cmp.Or(joinNonEmptyParts(hd, pick(r.LatencyMS != nil, rptFmt("%.0f ms", rptPtr(r.LatencyMS)), "")), miss))
			}
			lC, rC, cTtl := cmpHdrCol(colW, lHdr, nil), cmpHdrCol(colW, rHdr, nil), trc("cases")
			cardColumn(g.Atomic, func() {
				rptCompareRow(false, func() { rptHeadingRow(remixicon.FileText, 15, c.FgSecondary, cTtl, 2) }, lC, rC)
				for _, it := range d.Cases {
					rptCompareRow(true, func() { rptCell(it.CaseID, ty.Caption, s.Color{}, false, true, true, false, it.CaseID) }, cmpValCol(colW, reqSum(it.Left), ty.Caption, false), cmpValCol(colW, reqSum(it.Right), ty.Caption, false))
				}
			})
		})
	})
}
func (v *viewState) compareRunCategoriesCard(idx int, run core.ReportCompareRun, leftHeader, rightHeader string) {
	catRows, allOSOps := buildCompareCategoryRows(rptPtr(run.Left).Categories, rptPtr(run.Right).Categories)
	if len(catRows) == 0 {
		return
	}
	qDone := func(m *core.ReportCompareMetrics) bool {
		return m != nil && pick(m.QualityComplete != nil, rptPtr(m.QualityComplete), m.Rate != nil)
	}
	t, colW, dW, lComp, rComp := design.TokensOf(), rptCmpColW(), ui.Current().Theme().Space(pick(isCompactContent(0), float32(16), float32(20))), qDone(run.Left), qDone(run.Right)
	c, ty, title := t.Color, t.Type, tr(pick(allOSOps, "nodes.compare.os_breakdown", "nodes.compare.categories"))
	cardColumn(t.Space.Rel.Atomic, func() {
		rptCompareRow(false, func() { rptHeadingRow(remixicon.Layers, 15, c.FgSecondary, title, 2) }, cmpHdrCol(colW, leftHeader, nil), cmpHdrCol(colW, rightHeader, nil), cmpHdrCol(dW, tr("nodes.compare.delta"), nil))
		for _, r := range catRows {
			dVal, dSign := formatCompareCategoryDelta(r.Left, r.Right, lComp, rComp)
			dCol, wt := pick(dVal == compareMissing, c.FgTertiary, pick(dSign > 0, semanticAccentColor(c.Success), pick(dSign < 0, semanticAccentColor(c.Danger), c.FgSecondary))), s.Weight(pick(dSign != 0, 600, 400))
			rptCompareRow(true, func() { rptTip(r.Label, 2) }, cmpValCol(colW, formatCompareCategoryCell(r.Left, lComp), ty.Body, true), cmpValCol(colW, formatCompareCategoryCell(r.Right, rComp), ty.Body, true), cmpCol{dW, func() { scLine(dVal, ty.Body, wt, dCol, true, s.MaxWidth(dW)).Selectable() }})
		}
	}).Key(rptFmt("report-compare-categories-%d-%s", idx, run.Model))
}

func (v *viewState) resolveLocalRunDirForReport(ref string, run core.ReportRun) string {
	_, _, rem := remoteReportReferenceParts(ref)
	dir := rptTrim(run.Source.Path)
	if rem || run.Diagnostic || dir == "" || filepath.IsAbs(dir) {
		return pick(rem || run.Diagnostic, "", cleanMatchPath(dir))
	}
	if !filepath.IsLocal(dir) || (!filepath.IsAbs(ref) && v.service == nil) {
		return ""
	}
	if !filepath.IsAbs(ref) {
		p, err := v.service.ReportFile(ref + "/studio.json")
		if err != nil {
			return ""
		}
		ref = filepath.Dir(p)
	}
	res, err := core.Resolve(ref, dir)
	return pick(err == nil, res, "")
}
func resolveCatalogBindingForRun(candidates []string) (string, string) {
	a, b, _ := community.ResolveCatalogBinding(candidates, "", "")
	return a, b
}
func buildSubmissionFromReportRun(runDir string, run core.ReportRun, visibility, note string) (community.SubmissionPayload, error) {
	return buildSubmissionFromReportRunWithService(nil, runDir, run, visibility, note)
}
func buildSubmissionFromReportRunWithService(svc *core.Service, runDir string, run core.ReportRun, visibility, note string) (community.SubmissionPayload, error) {
	opts := community.ProjectOptions{Visibility: pick(visibility == "anonymous", "anonymous", "public"), Note: note, TruncateNote: true, RunID: run.Source.RunID}
	if svc != nil {
		return svc.ProjectReportRunForCommunity(context.Background(), runDir, run, opts)
	}
	return community.ProjectStudioRun(runDir, community.StudioRunInputFromReportRun(run), opts)
}
func maxLabelButtonWidth(size design.ControlSize, chrome float32, labels []string) (maxW float32) {
	sz := design.TactileButtonMetricsFor(size).LabelSize
	for _, l := range labels {
		maxW = max(maxW, float32(math.Ceil(float64(cachedMeasureTextWidth(l, sz, 600, false))))+chrome)
	}
	return maxW
}
func leadingIconButtonMinWidth(labels ...string) float32 {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	return maxLabelButtonWidth(design.SizeMD, m.IconPaddingX+m.PaddingX+m.Border*2+m.IconSize+m.IconGap+2, labels)
}
func buttonMinWidthForLabels(sz design.ControlSize, labels ...string) float32 {
	return maxLabelButtonWidth(sz, tactileButtonHorizontalChrome(design.ButtonPrimary, design.TactileButtonMetricsFor(sz))+2, labels)
}
func (v *viewState) shareWorkspaceButton() {
	rptClick(inlineButton(design.ButtonSecondary, tr("reports.community.open_me")), func() { v.openMySpace(spaceTabSubmissions, 0) })
}
func (v *viewState) renderCommunityShare(src *shareSource) {
	if src.manifest == "" {
		return
	}
	cardDivider()
	t, auth, trc := design.TokensOf(), v.ensureCommunityAuthLoaded(), func(k string) string { return tr("reports.community." + k) }
	g, c, ty := t.Space.Rel, t.Color, t.Type
	key := shareKey{project: community.SupabaseURL(), userID: auth.UserID, manifest: src.manifest}
	share := v.community.shares[key]
	rptWhen(share == nil, func() { share = &shareState{visibility: "public"}; setMap(&v.community.shares, key, share) })
	rptWhen(share.problem == "reports.community.error_auth" && share.authStamp != v.community.authStamp, func() { share.problem = "" })
	signedIn, prob := auth.Authenticated && key.userID != "" && rptTrim(auth.GitHubLogin) != "", strings.TrimPrefix(share.problem, "reports.community.error_")
	sIcon := func(ic func() *ui.SVG, fg s.Color) { rptBox(shareIconWidth, 32, func() { rptIcon(ic, 16, fg) }) }
	rptCol("community-share-"+key.manifest+"-"+key.userID, s.Gap(g.Tight), sizeHeightTransition()).Children(func() {
		if res := share.result; res.Outcome != "" {
			rej := res.Status == "rejected"
			kind, status, vis := pick(rej, rptSW, rptSS), pick(res.Status == "pending" || res.Status == "approved" || rej, trc(res.Status), ""), pick(res.Visibility == "anonymous", trc("visibility_anonymous"), pick(res.Visibility == "public" && auth.GitHubLogin != "", "@"+auth.GitHubLogin, ""))
			ic, fg, txt := pick(rej, remixicon.CircleAlert, remixicon.CircleCheck), design.StateScale(kind).Fg, trc(pick(res.Outcome == "duplicate", "status_duplicate", "status_created"))
			lead := rptDo(func() { sIcon(ic, fg) }, func() { ui.Text(txt).Style(s.FontWeight(600), s.TextColor(c.FgPrimary)) })
			hWrap(g.Tight, rptDo(func() { hCenter(g.Group, lead) }, rptFn(status != "", func() { rptSoft(status, pick(res.Status == "pending", rptSN, kind)) }), rptFn(vis != "", func() { secondaryCaption(vis) }), func() { ui.Spacer(); v.shareWorkspaceButton() }))
			return
		}
		row := ui.Row().Style(rptFill, s.Wrap(true), s.Align(s.Center), s.Justify(s.End), s.Gap(g.Group))
		compact := compactForWidth(containerWidth(row, 0), 548)
		row.Children(func() {
			anon, attr, hTxt := share.visibility == "anonymous", trf("reports.community.public_attribution", "login", auth.GitHubLogin), trc("heading")
			basisW := max(currentTheme().Rem(18), cachedMeasureTextWidth(attr, ty.Caption, 0, false)+shareIconWidth+g.Group)
			subCap := pick(src.svgCount > 0, trf("reports.community.includes_svg", "count", src.svgCount), pick(src.svg, trc("svg_gallery"), pick(anon, trc("summary_anonymous"), trc(pick(signedIn, "summary", "signed_out")))))
			hdrRow := rptDo(func() { heading(hTxt, 3).Style(rptNS) }, rptFn(signedIn && !anon, func() { secondaryCaption(attr).Style(rptMaxW) }))
			infoCol := rptDo(func() { hWrapCenter(g.Tight, hdrRow).Style(rptFill) }, func() { captionNum(subCap) })
			ui.Row().Style(s.Align(s.Center), s.Gap(g.Group), rptG1, s.Basis(basisW), rptM0, rptMaxW).Children(rptDo(func() { sIcon(remixicon.Globe, c.FgSecondary) }, func() { vGrow(g.Atomic, infoCol) }))
			ui.Row().Style(rptNS, rptMaxW, s.Wrap(true), s.Align(s.Center), s.Justify(s.End), s.Gap(g.Tight)).Children(func() {
				switch {
				case !signedIn || prob == "auth":
					secondaryActionButton(tr("settings.community.sign_in"), v.community.signingIn).Disabled(v.community.signingIn).OnClick(func() { rptWhen(!v.community.signingIn, func() { v.startCommunityGitHubSignIn(); notifyActiveView() }) })
				case prob == "withdrawn" || prob == "account":
					v.shareWorkspaceButton()
				case prob == "changed" || prob == "suite" || prob == "size":
					return
				default:
					segmentedControl(trc("visibility_label"), &share.visibility, []design.NativeSelectOption[string]{{Value: "public", Label: trc("visibility_public"), Disabled: share.busy}, {Value: "anonymous", Label: trc("visibility_anonymous"), Disabled: share.busy}})
					tooLong, noteLbl, msgIc := community.NoteUnits(share.note) > community.MaxNoteUnits, trc(pick(share.noteOpen, "hide_note", pick(rptTrim(share.note) != "", "edit_note", "add_note"))), remixicon.MessageSquare
					noteDis, noteW := tooLong || share.busy, leadingIconButtonMinWidth(trc("add_note"), trc("hide_note"), trc("edit_note"))
					fullN := func() ui.Element {
						return leadingIconButton(design.ButtonGhost, msgIc, noteLbl).Style(s.MinWidth(noteW))
					}
					nBtn := pick(compact, func() ui.Element { return cardGhostIconButton(msgIc, noteLbl) }, fullN)()
					nBtn.Expanded(share.noteOpen).Disabled(noteDis).OnClick(func() { rptWhen(!noteDis, func() { share.noteOpen = !share.noteOpen; notifyActiveView() }) })
					m, idleLbl, busyLbl := design.TactileButtonMetricsFor(design.SizeMD), trc(pick(share.problem != "", "retry", "share_button")), trc("submitting")
					minW := leadingIconButtonMinWidth(trc("share_button"), trc("retry"))
					showSpin := delayedVisible(row, "share-submit-spinner-"+key.manifest, share.busy)
					busyHold := share.busy || showSpin
					var b ui.Element
					if showSpin {
						vt := design.TactileButtonTokensFor(design.ButtonSecondary, currentTheme().Dark)
						if currentPreferences().HighContrast {
							vt = design.HighContrastVariantTokens(vt)
						}
						b = sizedButton(design.ButtonSecondary, design.SizeMD, "").Key("community-share-submit-"+key.manifest).Label(busyLbl).Style(s.MinWidth(minW), rptCenter)
						b.Children(func() { design.DotLoader(dots.PatternSpinner, m.IconSize, vt.Rest.Label, busyLbl) })
					} else {
						b = sizedIconLabelButton(design.ButtonSecondary, design.SizeMD, buttonIconLeading, remixicon.CircleArrowUp, idleLbl).Key("community-share-submit-"+key.manifest).Style(s.MinWidth(minW), rptCenter)
						b.Label(pick(busyHold, busyLbl, idleLbl))
					}
					b.Disabled(tooLong || busyHold)
					rptWhen(!showSpin && !tooLong && !busyHold, func() { rptClick(b, func() { v.submitCommunityShare(src, key, share) }) })
				}
			})
		})
		collapseReveal("community-share-note-"+key.manifest, signedIn && share.noteOpen && !share.busy, 0, func() {
			_ = bindSignal(&share.note, true)
			cntW, units := tabularSampleWidth(rptFmt("%d / %d", community.MaxNoteUnits, community.MaxNoteUnits), ty.Caption, 400), community.NoteUnits(share.note)
			cntA, cntS := rptPushIf([]s.Attr{rpt1L}, units > community.MaxNoteUnits, s.TextColor(design.StateScale(rptSD).Fg)), rptFmt("%d / %d", units, community.MaxNoteUnits)
			fillRow(g.Group, func() {
				field := studioTextBox(&share.note, design.TextBoxOptions{Placeholder: trc("note_placeholder")}).Label(trc("note_label")).Style(rptG1, rptM0).AutoFocus()
				var counter ui.Element
				ui.Row().Style(s.MinWidth(cntW), rptNS, s.Justify(s.End)).Children(func() { counter = captionNum(cntS).Style(cntA...) })
				field.DescribedBy(counter)
			})
		})
		isResp := prob == "response"
		nb := noticeBannerOptions{Key: "community-share-err-" + key.manifest, Kind: pick(isResp, rptSW, rptSD), Size: bannerCompact, Message: tr(share.problem), NoTransition: true, Actions: rptFn(isResp, v.shareWorkspaceButton)}
		collapseReveal("community-share-err-reveal-"+key.manifest, share.problem != "", 0, func() { noticeBanner(nb) })
	})
}

func isOSOpsSuite(raw string) bool {
	l := strings.ToLower(rptTrim(raw))
	return l == "zh-os-ops" || strings.HasPrefix(l, "zh-os-ops-") || strings.HasPrefix(l, "zh-os-ops ") || strings.HasPrefix(l, "zh-os-ops·") || strings.HasPrefix(l, "zh-os-ops@")
}
func buildOSOpsBreakdown(resolve func(string) (int, int, float64, bool, bool)) (bd osOpsBreakdown) {
	for i, p := range canonicalOSOpsPlatforms {
		passed, total, rate, hasCnt, ok := resolve(p.ID)
		bd.Items[i], bd.Any = osOpsScoreItem{p.ID, p.LabelKey, ok, pick(ok && hasCnt, &passed, nil), pick(ok && hasCnt, &total, nil), pick(ok, &rate, nil)}, bd.Any || ok
	}
	return bd
}
func osOpsBreakdownFromCategories(cats []core.ReportCategory) osOpsBreakdown {
	return buildOSOpsBreakdown(func(id string) (int, int, float64, bool, bool) {
		i := slices.IndexFunc(cats, func(c core.ReportCategory) bool { return rptTrim(c.ID) == id })
		r, p, t, ok := categoryRateValue(pick(i >= 0, func() *core.ReportCategory { return &cats[i] }, func() *core.ReportCategory { return nil })())
		return int(p), int(t), r, true, ok
	})
}
func osOpsBreakdownFromCategoryScores(scores map[string]catalog.CategoryScore) osOpsBreakdown {
	return buildOSOpsBreakdown(func(id string) (int, int, float64, bool, bool) {
		sc, ok := scores[id]
		ok, r := ok && sc.Total > 0 && sc.Passed >= 0 && sc.Passed <= sc.Total, sc.PassRate
		return sc.Passed, sc.Total, pick(ok && (math.IsNaN(r) || math.IsInf(r, 0) || r < 0 || r > 1 || (r == 0 && sc.Passed > 0)), float64(sc.Passed)/float64(max(1, sc.Total)), r), true, ok
	})
}
func osOpsBreakdownFromMedianRates(rates map[string]float64) osOpsBreakdown {
	return buildOSOpsBreakdown(func(id string) (int, int, float64, bool, bool) {
		r, ok := rates[id]
		return 0, 0, r, false, ok && !math.IsNaN(r) && !math.IsInf(r, 0) && r >= 0 && r <= 1
	})
}
func osOpsBreakdownFromLeaderboardRow(row leaderboardRow) osOpsBreakdown {
	bd := osOpsBreakdownFromCategoryScores(row.CategoryScores)
	return pick(bd.Any, bd, osOpsBreakdownFromMedianRates(row.MedianCategoryPassRates))
}
func osOpsPassRateFor(row leaderboardRow, osID string) *float64 {
	its := osOpsBreakdownFromLeaderboardRow(row).Items
	i := slices.IndexFunc(its[:], func(it osOpsScoreItem) bool { return it.ID == osID })
	return pick(i >= 0, func() *float64 { return its[i].PassRate }, func() *float64 { return nil })()
}
func formatOSOps(it osOpsScoreItem, withPct bool) string {
	return pick(!it.HasValue || it.PassRate == nil, "—", pick(it.Passed != nil && rptPtr(it.Total) > 0, pick(withPct, rptFmt("%d/%d · %.0f%%", rptPtr(it.Passed), rptPtr(it.Total), rptPtr(it.PassRate)*100), rptFmt("%d/%d", rptPtr(it.Passed), rptPtr(it.Total))), rptFmt("%.1f%%", rptPtr(it.PassRate)*100)))
}
func formatOSOpsMetricCell(it osOpsScoreItem) string { return formatOSOps(it, true) }
func formatOSOpsInlineText(bd osOpsBreakdown) string {
	return pick(!bd.Any, "", tr(bd.Items[0].LabelKey)+" "+formatOSOps(bd.Items[0], false)+" · "+tr(bd.Items[1].LabelKey)+" "+formatOSOps(bd.Items[1], false)+" · "+tr(bd.Items[2].LabelKey)+" "+formatOSOps(bd.Items[2], false))
}
func osOpsRateDotColor(it osOpsScoreItem) s.Color {
	c := design.TokensOf().Color
	return pick(!it.HasValue || it.PassRate == nil, c.BorderStrong, pick(rptPtr(it.PassRate) >= 0.8, c.Success.Solid, pick(rptPtr(it.PassRate) >= 0.5, c.Info.Solid, c.Warning.Solid)))
}
func renderOSOpsInlineStrip(bd osOpsBreakdown, compact bool) {
	rptWhen(bd.Any, func() {
		t := design.TokensOf()
		g, in, c, sz := t.Space.Rel.Atomic, t.Space.Inset, t.Color, t.Type.ShellLabel
		hWrapCenter(g, func() {
			for _, it := range bd.Items {
				val, lbl := formatOSOps(it, !compact), tr(it.LabelKey)
				fg := pick(!it.HasValue || val == "—", c.FgTertiary, c.FgPrimary)
				hShrink(g, rptDo(func() { scLine(lbl, sz, 400, c.FgSecondary, false) }, func() { scLine(val, sz, 600, fg, true) })).Style(s.Padding(in.MicroY, in.MicroX), s.Radius(t.Radius.SM), s.Background(c.Sunken))
			}
		}).Style(rptFill)
	})
}
func renderReportOSOpsSummaryBand(bd osOpsBreakdown, complete bool) {
	rptWhen(bd.Any, func() {
		t := design.TokensOf()
		g, in, c, ty := t.Space.Rel.Atomic, t.Space.Inset, t.Color, t.Type
		responsiveHost(func(w float32) {
			rptSplit("report-os-ops-band", compactForWidth(w, defaultCompactContainerWidth), 3, func(i int) {
				it := bd.Items[i]
				miss, dc, lbl := !it.HasValue || it.PassRate == nil, osOpsRateDotColor(it), tr(it.LabelKey)
				val, pct := pick(!miss && it.Passed != nil && rptPtr(it.Total) > 0, rptFmt("%d / %d", rptPtr(it.Passed), rptPtr(it.Total)), "—"), pick(!miss && complete, rptFmt("%.0f%%", rptPtr(it.PassRate)*100), "")
				top, fg := rptDo(func() { secondaryCaption(lbl).Style(rptG1, rptM0, rpt1L) }, rptFn(pct != "", func() { rptCap(pct).Style(rptNS) })), pick(miss, c.FgTertiary, c.FgPrimary)
				vGrow(g, rptDo(func() { hRow(g, top) }, func() { scLine(val, ty.Metric, 600, fg, true).Selectable() }, rptFn(!miss && complete, func() { renderHorizontalRatioBar(*it.PassRate, dc) }))).Style(s.Padding(in.NestedX, in.Surface))
			})
		})
	})
}
func buildCompareCategoryRows(left, right []core.ReportCategory) (rows []compareCategoryRow, allOSOps bool) {
	byID, hasOS, seen, ids := [2]map[string]core.ReportCategory{{}, {}}, false, map[string]bool{}, []string(nil)
	for side, cats := range [2][]core.ReportCategory{left, right} {
		for _, c := range cats {
			if id := rptTrim(c.ID); id != "" {
				byID[side][id], hasOS, ids = c, hasOS || id == "os_windows" || id == "os_linux" || id == "os_macos", append(ids, id)
			}
		}
	}
	rptWhen(hasOS, func() { ids = append([]string{"os_windows", "os_linux", "os_macos"}, ids...) })
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			lc, lok := byID[0][id]
			rc, rok := byID[1][id]
			lbl, i := categoryLabelFor(id), slices.IndexFunc(canonicalOSOpsPlatforms[:], func(p osOpsPlatform) bool { return p.ID == id })
			fb := pick(lbl == "" || lbl == id, cmp.Or(categoryLabelFor(rptTrim(lc.Label)), categoryLabelFor(rptTrim(rc.Label)), lbl), lbl)
			rows = append(rows, compareCategoryRow{id, pick(i >= 0, tr(canonicalOSOpsPlatforms[max(0, i)].LabelKey), fb), pick(lok, &lc, nil), pick(rok, &rc, nil)})
		}
	}
	return rows, hasOS && len(rows) == len(canonicalOSOpsPlatforms)
}
func categoryRateValue(c *core.ReportCategory) (float64, int64, int64, bool) {
	ok := c != nil && c.Rate.Numerator != nil && rptPtr(c.Rate.Denominator) > 0 && *c.Rate.Numerator >= 0 && *c.Rate.Numerator <= *c.Rate.Denominator
	return pick(ok, float64(rptPtr(rptPtr(c).Rate.Numerator))/float64(max(1, rptPtr(rptPtr(c).Rate.Denominator))), 0), rptPtr(rptPtr(c).Rate.Numerator), rptPtr(rptPtr(c).Rate.Denominator), ok
}
func formatCompareCategoryCell(c *core.ReportCategory, comp bool) string {
	r, p, tot, ok := categoryRateValue(c)
	return pick(!ok, compareMissing, pick(comp, rptFmt("%.1f%% (%d/%d)", r*100, p, tot), rptFmt("%d/%d", p, tot)))
}
func formatCompareCategoryDelta(left, right *core.ReportCategory, lComp, rComp bool) (string, int) {
	lr, _, _, lok := categoryRateValue(left)
	rr, _, _, rok := categoryRateValue(right)
	d := (rr - lr) * 100
	return pick(!lComp || !rComp || !lok || !rok, compareMissing, pick(math.Abs(d) < 0.05, "0.0%", pick(d > 0, rptFmt("+%.1f%%", d), rptFmt("%.1f%%", d)))), pick(!lComp || !rComp || !lok || !rok || math.Abs(d) < 0.05, 0, pick(d > 0, 1, -1))
}
