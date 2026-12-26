package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/preparation"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type (
	sweepResultState struct {
		openedID, returnReportRef, saveNameDraft, saveError, continueConfirmID, continuingID, cancellingID string
		pref                                                                                               core.SweepRankPreference
		returnToHistory, returnToReports, returnToOptimize, recommendCmdExpanded, saveConfirmOverwrite     bool
		returnReportsTab, returnReportRun, revealItemIndex, saveItemIndex                                  int
		loadError                                                                                          *swpAE
		table, table2                                                                                      pageTableState
		staleIDs                                                                                           map[string]bool
		expandedCmd, expandedLog                                                                           map[int]bool
		dismissedAutoExpand                                                                                map[sweepTableKind]bool
		saveInputFocus                                                                                     ui.Element
		continueConfirmServices                                                                            []string
		continueCancel                                                                                     context.CancelFunc
	}
	sweepPassRateDisplay struct {
		hasValue, complete bool
		primary, counts    string
		ratio              float64
		dot                s.Color
	}
)

var (
	swpStateKinds     = map[string]design.StateKind{core.SweepStateRunning: swpSA, core.SweepStateCompleted: swpSS, core.SweepStateInterrupted: swpSW}
	swpItemStateKinds = map[string]design.StateKind{core.SweepItemRunning: swpSA, core.SweepItemDone: swpSS, core.SweepItemFailed: swpSD, core.SweepItemExcluded: swpSW, core.SweepItemSkipped: swpSW, core.SweepItemSmokeBlocked: swpSW}
	swpSetRet         = func(r *sweepResultState, h, p bool, t int, f string, n int) {
		r.returnToHistory, r.returnToReports, r.returnReportsTab, r.returnReportRef, r.returnReportRun = h, p, t, f, n
	}
	swpOpenRep = func(v *viewState, id, p string) {
		emitIf(p != "", func() { v.openReport(p); v.reportReturnSweepID = id })
	}
	swpSetReq = func(v *viewState, id string) { v.detailMu.Lock(); v.requestedSweepID = id; v.detailMu.Unlock() }
)

func swpEach[T any](xs []T, fn func(T)) {
	for _, x := range xs {
		fn(x)
	}
}
func swpSlice[A, B any](xs []A, fn func(A) B) []B {
	out := make([]B, len(xs))
	for i, x := range xs {
		out[i] = fn(x)
	}
	return out
}
func (v *viewState) sweepResultUI() *sweepResultState {
	emitIf(v.sweepResult == nil, func() { v.sweepResult = &sweepResultState{revealItemIndex: -1, saveItemIndex: -1} })
	r := v.sweepResult
	r.expandedCmd, r.expandedLog = pick(r.expandedCmd == nil, map[int]bool{}, r.expandedCmd), pick(r.expandedLog == nil, map[int]bool{}, r.expandedLog)
	return r
}
func (v *viewState) openedSweepID() string {
	return swpMap(v.sweepResult, func(r *sweepResultState) string { return r.openedID })
}
func (v *viewState) openSweep(id string) {
	if id = swpTrim(id); id != "" {
		r := v.sweepResultUI()
		fromOptimize := canonicalPageID(v.selected) == "optimize" || (r.openedID == id && r.returnToOptimize)
		if r.openedID != id {
			r.openedID, r.pref, r.loadError, r.table, r.table2, r.expandedCmd, r.expandedLog, r.dismissedAutoExpand, r.recommendCmdExpanded, r.revealItemIndex, r.saveItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = id, core.SweepPrefRecommended, nil, pageTableState{}, pageTableState{}, map[int]bool{}, map[int]bool{}, nil, false, -1, -1, "", false, ""
			swpSetRet(r, false, false, 0, "", 0)
			r.returnToOptimize = fromOptimize
			swpSetReq(v, id)
			r.continueConfirmID, r.continueConfirmServices = pick(r.continueConfirmID == id, r.continueConfirmID, ""), pick(r.continueConfirmID == id, r.continueConfirmServices, nil)
		} else if fromOptimize {
			r.returnToOptimize = true
		}
		v.selected, v.benchFlowOpen, v.benchmarksTab = pick(r.returnToOptimize, "optimize", "benchmarks"), false, benchmarksTabTasks
		if v.service != nil {
			if rec, err := v.service.LoadSweep(id); err == nil {
				r.loadError = nil
				setMap(&r.staleIDs, id, rec.State != core.SweepStateRunning && v.service.SweepHardwareStale(rec))
				v.upsertSweepRecord(rec)
			} else {
				has := func(x swpRec) bool { return x.ID == id }
				v.sweepsPartial, r.loadError, v.sweeps = v.sweepsPartial || err.Code != "not_found" || swpAny(v.sweeps, has), err, slices.DeleteFunc(v.sweeps, has)
			}
		}
	}
}
func (v *viewState) openSweepFromReports(sweepID, returnReportRef string) {
	if id, ref := swpTrim(sweepID), swpTrim(returnReportRef); id != "" {
		back, prevTab, prevRun := v.openedReport != nil && ref != "" && v.reportReturnSweepID == id, v.reportsTab, swpIf(v.openedReport != nil && v.openedReport.reference == ref, func() int { return v.openedReport.run })
		v.reportDialogOpen, v.nodes.compareOpen, v.nodes.comparePickerOpen, v.historyDetailPath, v.reportReturnSweepID = back && v.reportDialogOpen, back && v.nodes.compareOpen, back && v.nodes.comparePickerOpen, pick(back, v.historyDetailPath, ""), ""
		v.closeOpenedReport()
		emitIf(!back && v.sweepResult != nil, func() { v.sweepResult.returnToOptimize = false })
		v.openSweep(id)
		emitIf(!back, func() { swpSetRet(v.sweepResultUI(), false, true, prevTab, ref, prevRun) })
	}
}
func (v *viewState) closeSweep() {
	if r := v.sweepResult; r != nil {
		retRep, retTab, retRef, retRun := r.returnToReports, r.returnReportsTab, r.returnReportRef, r.returnReportRun
		v.benchmarksTab, r.openedID, r.loadError, v.historyDetailPath, r.saveItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = pick(r.returnToHistory, benchmarksTabHistory, v.benchmarksTab), "", nil, "", -1, "", false, ""
		r.returnToOptimize = false
		swpSetRet(r, false, false, 0, "", 0)
		swpSetReq(v, "")
		emitIf(retRep && retRef != "", func() { v.reportsTab = retTab; v.openReportAtRun(retRef, retRun) })
		emitIf(retRep && retRef == "", func() { v.reportsTab, v.selected = retTab, "reports" })
	}
}
func (v *viewState) upsertSweepRecord(rec core.SweepRecord) {
	if i := swpIdx(v.sweeps, func(r swpRec) bool { return r.ID == rec.ID }); rec.ID != "" {
		cmpT := func(a, b swpRec) int { return swpTime(b.CreatedAt).Compare(swpTime(a.CreatedAt)) }
		swpElse(i >= 0, func() { v.sweeps[i] = rec }, func() { v.sweeps = append(v.sweeps, rec); slices.SortStableFunc(v.sweeps, cmpT) })
	}
}
func (v *viewState) findSweepRecord(id string) (core.SweepRecord, bool) {
	i := swpIdx(v.sweeps, func(r swpRec) bool { return r.ID == id })
	return swpIf(i >= 0, func() swpRec { return v.sweeps[i] }), i >= 0
}
func sweepShortID(id string) string { id = swpTrim(id); return id[:min(8, len(id))] }
func (v *viewState) swpPresetExists(nodeID, m, e, name string) bool {
	n, nid := swpTrim(name), swpNodeID(nodeID)
	ps := swpIf(n != "", pick(v.service != nil, func() []swpSP { return v.service.RecentNodeServices(nid) }, func() []swpSP { return v.lookupServicePresets(m, e) }))
	return n != "" && swpAny(ps, func(p swpSP) bool {
		return p.Model == m && p.Engine == e && swpTrim(p.PresetName) == n && swpNodeID(p.NodeID) == nid
	})
}
func buildSweepServicePreset(rec core.SweepRecord, it core.SweepItem, name string) (core.ServicePreset, string) {
	trm, nid := swpTrim(name), swpNodeID(rec.NodeID)
	cleaned, ok := core.SanitizeExtraArgs(it.Request.ExtraArgs)
	if it.Status != core.SweepItemDone || trm == "" || !ok || pick(nid == core.LocalNodeID, core.HasForbiddenStandaloneExtraArgs(cleaned), core.HasForbiddenRemoteExtraArgs(cleaned)) {
		return swpSP{}, l10n.TR(pick(it.Status != core.SweepItemDone, "sweep.preset.err_not_done", pick(trm == "", "sweep.preset.err_empty", "sweep.preset.err_forbidden_args")))
	}
	fam := cmp.Or(swpTrim(it.Family), swpTrim(rec.Family))
	formal := it.Request.Formal && (fam == "" || engineSupportsFormalMode(fam))
	return swpSP{NodeID: nid, PresetName: trm, Model: it.Request.Model, Engine: it.Request.Engine, ContextSize: it.Request.ContextSize, GPULayers: cloneIntPtrUI(it.Request.GPULayers), Threads: cloneIntPtrUI(it.Request.Threads), ExtraArgs: slices.Clone(pick(formal, preparation.StripFormalMLXStandaloneArgs(cleaned), cleaned)), Formal: formal}, ""
}
func (v *viewState) swpSavePreset(rec swpRec, it swpIt, name string, overwrite bool) (bool, bool, string) {
	p, errMsg := buildSweepServicePreset(rec, it, name)
	if errMsg != "" || (v.service == nil && !overwrite && v.swpPresetExists(p.NodeID, p.Model, p.Engine, p.PresetName)) {
		return false, errMsg == "", errMsg
	}
	if v.service == nil {
		v.upsertRecentServiceLocal(p)
	} else if err := v.service.SaveNodeServicePresetChecked(p.NodeID, p, overwrite); err != nil {
		var ae *swpAE
		cf := errors.As(err, &ae) && ae != nil && ae.Code == "conflict" && ae.Details["reason"] == "preset_exists"
		return false, cf, pick(cf, "", pick(ae != nil, swpMap(ae, func(x *swpAE) string { return cmp.Or(x.Message, human(x.Code)) }), l10n.TR("services.params.toast.save_failed")))
	} else {
		swpElse(swpNodeID(p.NodeID) == core.LocalNodeID, func() { v.recentServices = v.service.RecentServices() }, func() { setMap(&v.nodes.recentServices, p.NodeID, v.service.RecentNodeServices(p.NodeID)) })
		v.bumpServiceSnapshotSeq()
	}
	v.enqueueStatusToast(l10n.TR("services.params.toast.saved"))
	return true, false, ""
}
func (v *viewState) cancelSweep(id string) {
	if id != "" && v.service != nil {
		r := v.sweepResultUI()
		wasCont := r.continuingID == id && r.continueCancel != nil
		r.cancellingID = id
		emitIf(wasCont, r.continueCancel)
		run := func() {
			e := v.service.CancelSweep(id)
			latest, lErr := v.service.LoadSweep(id)
			v.updateView(swpDo(func() { swpSet(&r.cancellingID, r.cancellingID == id, "") }, swpFn(lErr == nil, func() { v.upsertSweepRecord(latest) }), func() { swpSet(&v.failure, e != nil && !(e.Code == "not_found" && wasCont), e) }))
		}
		swpElse(v.win == nil && v.updateWindow == nil, run, func() { go func() { run(); v.refresh(true) }() })
	}
}
func (v *viewState) continueSweep(id string, stopRunning bool) {
	if id != "" && !v.busy && v.service != nil {
		r, confirmed := v.sweepResultUI(), ([]string)(nil)
		clrC := func() { r.continueConfirmID, r.continueConfirmServices = "", nil }
		emitIf(stopRunning && r.continueConfirmID == id, swpDo(func() { confirmed = slices.Clone(r.continueConfirmServices) }, clrC))
		cctx, cancel := context.WithCancel(cmp.Or(v.ctx, context.Background()))
		r.continuingID, r.continueCancel = id, cancel
		run := func() (swpRec, *swpAE, bool) {
			rec, e := v.service.ContinueSweep(cctx, id, stopRunning, confirmed...)
			return rec, e, cctx.Err() != nil
		}
		clrS := func() {
			ok := r.continuingID == id
			swpSet(&r.continuingID, ok, "")
			swpSet(&r.continueCancel, ok, nil)
		}
		onCf := func(svcs []string) { r.continueConfirmID, r.continueConfirmServices = id, svcs; v.openSweep(id) }
		v.swpWorkOp("sweep.toast.continued", run, onCf, clrC, swpDo(cancel, func() { v.updateView(clrS) }))
	}
}
func sweepStateKind(x string) design.StateKind     { return swpStateKinds[x] }
func sweepItemStateKind(x string) design.StateKind { return swpItemStateKinds[x] }
func sweepStateLabelFor(x string) string           { return tr("sweep.state." + x) }
func sweepItemStatusLabelFor(x string) string      { return tr("sweep.item.status." + x) }
func sweepRecordTitle(r core.SweepRecord) string   { return sweepRecordTitleFor(r) }
func sweepItemCombo(it core.SweepItem) string      { return it.Request.Engine + " · " + it.Request.Model }
func sweepIsRecommendedItem(r core.SweepRecord, i int) bool {
	return r.CanRecommend() && r.Recommendation != nil && r.Recommendation.Index != nil && *r.Recommendation.Index == i
}
func sweepBelowFloor(r core.SweepRecord, it core.SweepItem) bool {
	sp := core.SweepSpeedTPS(it.Metrics, core.SweepDisplayMetric(r))
	return it.Status == core.SweepItemDone && sp != nil && *sp < r.SpeedFloorTPS
}
func sweepRecordTitleFor(r core.SweepRecord) string {
	c := r.Combo
	return cmp.Or(swpIf(r.IsCombo(), func() string { return trf("sweep.combo.title", "engines", len(c.Engines), "models", len(c.Models)) }), r.Base.Model+" · "+r.Base.Engine)
}
func sweepItemParamSummary(rec core.SweepRecord, it core.SweepItem) string {
	if len(it.Values) == 0 {
		return pick(rec.IsCombo(), tr("sweep.combo.default_params"), "")
	}
	fs := swpKeep(core.SweepAxesForFamily(cmp.Or(it.Family, rec.Family)), func(f swpF) bool { return it.Values[f] != "" })
	return strings.Join(swpSlice(fs, func(f swpF) string { return sweepAxisLabelFor(f) + ": " + sweepValueSummaryFor(f, it.Values[f]) }), " · ")
}
func parseHardwareSnapshot(raw json.RawMessage) deviceObject {
	obj, err := parseDeviceSnapshot(raw)
	return pick(err == nil && len(obj) > 0, pick(len(obj.object("hardware")) > 0, obj.object("hardware"), obj), nil)
}
func sweepDeviceBytes(raw any) (n int64, ok bool) {
	i, okI := raw.(int64)
	f, okF := raw.(float64)
	st, okS := raw.(fmt.Stringer)
	okS = okS && swpIf(okS, func() bool { _, err := fmt.Sscan(st.String(), &n); return err == nil })
	return pick(okI, i, pick(okF, int64(f), n)), okI || okF || okS
}
func sweepMachineHardwareParts(loc string, hw core.SweepHardware) (parts []string) {
	if obj := parseHardwareSnapshot(hw.Hardware); len(obj) > 0 {
		parts = appendNonEmpty(parts, obj.valueWithMissing("cpu_model", ""))
		swpEach(obj.object("gpu").list("devices"), func(item any) {
			g := deviceItem(item)
			name := g.valueWithMissing("name", "")
			b, ok := sweepDeviceBytes(g["memory_total_bytes"])
			vram := pick(ok && b > 0, formatGiB(b)+" GiB", "")
			parts = appendNonEmpty(parts, pick(name != "" && vram != "", name+" ("+vram+")", cmp.Or(name, pick(vram != "", l10n.Tf(loc, "sweep.hw.vram", "gib", vram), ""))))
		})
		mem, ok := sweepDeviceBytes(obj["memory_total_bytes"])
		parts = appendNonEmpty(parts, pick(ok && mem > 0, l10n.Tf(loc, "sweep.hw.ram", "gib", formatGiB(mem)), ""), pick(obj.flag("apple_silicon"), l10n.T(loc, "sweep.hw.apple_silicon"), ""))
	}
	ev := swpTrim(hw.EngineVersion)
	return appendNonEmpty(parts, strings.Trim(hw.OS+"/"+hw.Arch, "/"), pick(ev != "", l10n.Tf(loc, "sweep.hw.engine_version", "version", ev), ""))
}
func swpPassParts(m *core.ReportCompareMetrics) (has, comp bool, prim, cnt string, r float64) {
	if m == nil || (m.Passed == nil && m.Valid == nil) {
		return false, false, "—", "", 0
	}
	if m.QualityComplete != nil && *m.QualityComplete && m.Passed != nil && m.Valid != nil && *m.Valid > 0 {
		r = float64(*m.Passed) / float64(*m.Valid)
		return true, true, swpFmt("%.1f%%", r*100), swpFmt("%d/%d", *m.Passed, *m.Valid), max(0, min(1, r))
	}
	return true, false, reportNumber(m.Passed) + " / " + reportNumber(m.Valid), "", 0
}
func summarizeSweepPassRate(m *core.ReportCompareMetrics) sweepPassRateDisplay {
	c := design.TokensOf().Color
	has, comp, prim, cnt, r := swpPassParts(m)
	return sweepPassRateDisplay{has, comp, prim, cnt, r, pick(!has, c.BorderStrong, pick(!comp, c.Active.Solid, pick(r < 0.5, c.Warning.Solid, c.Success.Solid)))}
}
func renderSweepParamChipsOn(rec core.SweepRecord, it core.SweepItem, muted, onTinted bool) {
	t, clr, in, rel := swpTok()
	if len(it.Values) == 0 {
		swpBadges(swpBadgeSpec{rec.IsCombo(), tr("sweep.combo.default_params"), swpSN, badgeOutline})
	} else {
		valFg, bg, sz := pick(muted, clr.FgTertiary, clr.FgPrimary), pick(onTinted, clr.Surface, clr.Sunken), t.Type.ShellLabel
		st := s.Of(swpNoShr, swpMax100, swpMin0, s.AlignSelf(s.Center), s.Align(s.Center), s.Gap(rel.Atomic), s.Padding(in.MicroY, in.MicroX), s.Radius(t.Radius.SM), s.Background(bg), border1(clr.BorderSubtle))
		for _, f := range core.SweepAxesForFamily(cmp.Or(it.Family, rec.Family)) {
			if x, ok := it.Values[f]; ok {
				lbl, val := sweepAxisLabelFor(f), sweepValueSummaryFor(f, x)
				full, lEl, vEl := lbl+" "+val, ui.Element{}, ui.Element{}
				c1, c2 := func() { lEl = swpTxt(lbl, sz, 400, clr.FgTertiary, false, swp1LMin0).TruncateMiddle() }, func() { vEl = swpTxt(val, sz, 600, valFg, true, swp1LMin0).TruncateMiddle() }
				chip := swpRow("", swpDo(c1, c2), st).Label(full)
				swpTip(chip, pick(isElementTextTruncated(lEl, lbl, lbl, sz, 400) || isElementTextTruncated(vEl, val, val, sz, 600), full, ""))
			}
		}
	}
}
func (v *viewState) swpTbl(rec swpRec, k sweepTableKind, ic func() *ui.SVG, tk string, items []swpIt, prom []int, tbl *pageTableState, revealKey string) {
	sp := sweepTableSectionSpec{rec: rec, kind: k, icon: ic, title: tr(tk), items: items, promoted: prom, table: tbl}
	emit := func() { v.renderSweepTableSection(sp) }
	swpElse(revealKey != "", func() { swpRev(revealKey, len(items) > 0, emit) }, emit)
}
func (v *viewState) swpFocusItem(rec swpRec, it swpIt, save bool) {
	r, sid := v.sweepResultUI(), sweepShortID(rec.ID)
	pick(rec.IsCombo() && it.Round != 1, &r.table2, &r.table).selectedKey, r.revealItemIndex = it.Index, it.Index
	def := pick(sid == "", "best-config", "best-"+sid)
	r.saveItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = pick(save, it.Index, r.saveItemIndex), pick(save, def, r.saveNameDraft), !save && r.saveConfirmOverwrite, pick(save, "", r.saveError)
}
func (v *viewState) sweepResultView() {
	t, r := design.TokensOf(), v.sweepResultUI()
	rec, ok := v.findSweepRecord(r.openedID)
	layoutDataCanvas(func() {
		if r.loadError != nil || !ok {
			nf := func() { bodyTxt(tr("sweep.result.not_found"), t.Color.FgSecondary) }
			swpElse(r.loadError != nil, func() { errorView(r.loadError) }, pick(v.sweepsError != nil, func() { errorView(v.sweepsError) }, nf))
		} else {
			rec.Recommendation = rec.EffectiveRecommendation()
			hasRec := rec.CanRecommend() && rec.Recommendation != nil && (rec.Recommendation.Index == nil || func() bool { _, ok := rec.ItemByIndex(*rec.Recommendation.Index); return ok }())
			showThinkingOff := !rec.CanRecommend() && rec.State != core.SweepStateRunning
			cK, cShow, cDis, cSvcs := "sweep-continue-confirm-"+rec.ID, r.continueConfirmID == rec.ID && r.continuingID != rec.ID && len(r.continueConfirmServices) > 0, v.busy || v.activeSweepID() != "" || v.sweepContinueBlocked(rec), r.continueConfirmServices
			cCan, cGo := func() { r.continueConfirmID, r.continueConfirmServices = "", nil }, func() { v.continueSweep(rec.ID, true) }
			b1 := func() { swpConfirmBanner(cK, cShow, cSvcs, "sweep.confirm.stop_and_continue", cDis, cCan, cGo) }
			bThinkOff := func() {
				swpRev("sweep-no-recommend-thinking-off-"+rec.ID, showThinkingOff, func() {
					noticeBanner(noticeBannerOptions{
						Key: "sweep-thinking-off-banner-" + rec.ID, Kind: swpSN, Size: bannerCompact, NoTransition: true,
						Message: tr("sweep.recommend.thinking_off_notice"),
					})
				})
			}
			b3 := func() { swpRev("sweep-recommend-"+rec.ID, hasRec, func() { v.swpRecommendation(rec) }) }
			itIc, itK := remixicon.SlidersHorizontal, "sweep.result.items_title"
			b4 := pick(!rec.IsCombo(), func() { v.swpTbl(rec, sweepTableParams, itIc, itK, rec.Items, nil, &r.table, "") }, func() { v.swpComboTables(rec) })
			vStack(t.Space.Rel.Section, swpDo(b1, func() { v.swpSummaryCard(rec) }, bThinkOff, b3, b4)).Style(swpMin0)
		}
	})
}

func renderSweepItemLiveProgressRow(key string, rec swpRec, it swpIt, itemLP *core.SweepItemLiveProgress) {
	if itemLP == nil {
		return
	}
	_, clr, in, rel := swpTok()
	stageLbl := cmp.Or(sweepStageLabel(itemLP.Stage), tr("sweep.item.status.running"))
	stageText := stageLbl
	frac := -1.0
	if itemLP.TotalCases != nil && *itemLP.TotalCases > 0 {
		frac = max(0.0, min(1.0, float64(itemLP.CompletedCases)/float64(*itemLP.TotalCases)))
		stageText = trf("sweep.live.stage_cases", "stage", stageLbl, "done", itemLP.CompletedCases, "total", *itemLP.TotalCases)
	}
	target := joinNonEmptyParts(it.Request.Model, it.Request.Engine, pick(len(it.Values) > 0, sweepItemParamSummary(rec, it), ""))
	title := trf("sweep.live.active_trial_title", "index", it.Index+1, "target", cmp.Or(target, rec.Bundle))
	sunkenColumn(in.NestedY, in.NestedX, rel.Atomic, func() {
		hWrapCenter(rel.Tight, func() {
			capTxt(title, clr.FgPrimary, s.FontWeight(600), swpGrow1L).TruncateMiddle()
			inlineBadge(stageText, swpSA, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
			emitIf(itemLP.ElapsedMS > 0, func() {
				smBadge(trf("sweep.live.elapsed", "duration", formatCompactDurationMS(itemLP.ElapsedMS)), swpSN, badgeOutline)
			})
			emitIf(itemLP.EstimatedRemainingMS != nil, func() {
				smBadge(trf("sweep.live.eta", "duration", formatCompactDurationMS(*itemLP.EstimatedRemainingMS)), swpSI, badgeSoft)
			})
		}).Style(fillMin0)
		progressBar(frac, title).Style(s.Height(4))
		emitIf(itemLP.CurrentCaseID != "", func() {
			caseLine := trf("detail.current_case", "case_id", itemLP.CurrentCaseID)
			if itemLP.CurrentCaseElapsedMS != nil {
				caseLine += " · " + trf("detail.timing.current_elapsed", "duration", formatCompactDurationMS(*itemLP.CurrentCaseElapsedMS))
			}
			capTxt(caseLine, clr.FgSecondary, s.FontFeatures("tnum"), swp1LMin0).TruncateMiddle()
		})
	}).Key(key)
}
func (v *viewState) swpSummaryCard(rec swpRec) {
	t, clr, _, rel := swpTok()
	loc, hw := uiLang(), rec.Hardware
	done, failed, blocked, excluded, skipped, active := sweepDetailedCounts(rec)
	total, finished := len(rec.Items), done+failed+blocked+excluded+skipped
	breakdown := trf(pick(blocked > 0 && skipped > 0, "sweep.kpi.breakdown_blocked_skipped", pick(blocked > 0, "sweep.kpi.breakdown_blocked", pick(skipped > 0, "sweep.kpi.breakdown_skipped", "sweep.kpi.breakdown"))), "failed", failed, "blocked", blocked, "excluded", excluded, "skipped", skipped)
	dupVer := !rec.IsCombo() && swpTrim(hw.EngineVersion) != "" && strings.Contains(strings.ToLower(rec.Base.Engine), strings.ToLower(swpTrim(hw.EngineVersion)))
	hw.EngineVersion = pick(dupVer, "", hw.EngineVersion)
	hwParts := sweepMachineHardwareParts(loc, hw)
	mh, fullParts := cmp.Or(strings.Join(hwParts, " · "), "—"), slices.Clone(hwParts)
	swpEach(pick(dupVer, nil, slices.Sorted(maps.Keys(rec.Hardware.EngineVersions))), func(name string) {
		ver, n := swpTrim(rec.Hardware.EngineVersions[name]), swpTrim(name)
		swpPush(&fullParts, ver != "", pick(n == "", ver, pick(strings.Contains(strings.ToLower(n), strings.ToLower(ver)), n, n+" "+ver)))
	})
	fh, sumT, capSz := cmp.Or(strings.Join(fullParts, " · "), "—"), trf("sweep.result.summary_title", "id", sweepShortID(rec.ID)), t.Type.Caption
	bs := []swpBadgeSpec{{swpTrim(rec.Bundle) != "", trf("sweep.bundle.summary", "bundle", rec.Bundle), swpSN, badgeOutline}, {rec.SmokeEnabled, trf("sweep.smoke.summary_badge", "threshold", formatSweepSmokeThresholdPct(rec)), swpSI, badgeOutline}, {rec.ReasoningMode != "", trf("dashboard.exec.thinking_badge", "state", reasoningModeSummaryLabelFor(rec.ReasoningMode)), pick(core.NormalizeReasoningMode(rec.ReasoningMode) == core.ReasoningModeOn, swpSI, swpSN), badgeSoft}, {v.sweepResultUI().staleIDs[rec.ID], tr("sweep.result.stale"), swpSW, badgeSoft}}
	kpis := []kpiStripItem{{Icon: remixicon.CircleCheck, Label: tr("sweep.kpi.progress"), Value: swpFmt("%d / %d", done, total), Sub: breakdown}, {Icon: remixicon.Gauge, Label: tr("sweep.kpi.speed_floor"), Value: "≥ " + reportDecimal(rec.SpeedFloorTPS), Unit: "tok/s", Sub: sweepSpeedTitleFor(core.SweepDisplayMetric(rec))}, {Icon: remixicon.Clock, Label: tr("sweep.kpi.elapsed"), Value: swpElapsedTextFor(loc, rec, time.Now), Sub: sweepStateLabelFor(rec.State)}}
	e1, e2, e3 := func() { swpTxt(sumT, t.Type.Body, 600, clr.FgPrimary, true, swp1L) }, swpFn(!rec.IsCombo() && swpTrim(rec.Base.Engine) != "", func() { v.enginePill(rec.Base.Engine) }), func() { swpBadges(bs...) }
	h1, h2 := func() { renderBrandHardwareIcon(fh+" "+mh, 14, remixicon.Cpu, clr.FgTertiary) }, func() { reportTruncatedTooltip(captionNum(mh).Style(swpGrow1L).Selectable(), mh, fh, capSz, 400) }
	rIn := swpDo(func() { hWrap(rel.Tight, swpDo(e1, e2, e3)) }, func() { fillRow(rel.Atomic, swpDo(h1, h2)) })
	liveProg := v.sweepLiveProgressFor(rec, nil)
	prog := func() {
		swpRev("sweep-summary-progress-"+rec.ID, rec.State == core.SweepStateRunning && total > 0, func() {
			frac := pick(liveProg.OverallFraction > 0, liveProg.OverallFraction, float64(finished)/float64(total))
			lbl, actFg, pct := trf("sweep.result.progress", "finished", finished, "total", total, "remaining", active), t.State.ForKind(swpSA), swpFmt("%d%%", int(math.Round(frac*100)))
			pctSt, dm := s.Of(s.MinWidth(tabularSampleWidth("100%", capSz, 700)), swpNoShr, s.Justify(s.End)), design.DotMatrixOptions{Key: "sweep-progress-helix-" + rec.ID, Pattern: dots.PatternHelix, Lattice: dots.LatticeRounded, Size: 16, Grid: 5, Color: actFg, Decorative: true}
			p1, p2, p3 := func() { design.DotMatrix(dm) }, func() { prettyText(lbl).Style(scFont(capSz, 400, clr.FgSecondary, true), swpGrow0) }, func() {
				hCenter(rel.Tight, func() {
					emitIf(liveProg.EstimatedRemainingMS != nil, func() {
						smBadge(trf("sweep.live.eta", "duration", formatCompactDurationMS(*liveProg.EstimatedRemainingMS)), swpSI, badgeSoft)
					})
					swpRow("", func() { swpTxt(pct, capSz, s.Bold, actFg, true, swp1L) }, pctSt)
				})
			}
			design.ApplyMaterial(ui.Column().Style(swpWFill, s.Gap(rel.Tight), s.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard).Children(func() {
				hRow(rel.Tight, swpDo(p1, p2, p3))
				progressBar(frac, lbl)
				for _, it := range rec.Items {
					if it.Status == core.SweepItemRunning {
						if itemLP := sweepItemLiveProgressFor(it, liveProg); itemLP != nil {
							renderSweepItemLiveProgressRow(swpFmt("sweep-intra-live-%s-%d", rec.ID, it.Index), rec, it, itemLP)
						}
					}
				}
			})
		})
	}
	vStack(rel.Group, swpDo(func() { vStack(rel.Atomic, rIn).Style(swpMin0) }, func() { kpiStrip(kpis) }, prog)).Style(swpMin0)
}
func formatSweepDeltaMemoryBytes(delta float64) (string, design.StateKind) {
	abs := math.Abs(delta)
	sign := pick(delta > 0, "+", "-")
	kind := pick(delta < -10*(1<<20), swpSS, pick(delta > 10*(1<<20), swpSW, swpSN))
	if abs >= float64(1<<30) {
		return swpFmt("%s%.2f GiB", sign, abs/float64(1<<30)), kind
	}
	return swpFmt("%s%.0f MiB", sign, abs/float64(1<<20)), kind
}

func renderSweepWhiteBoxDeltas(exp core.SweepRecommendationExplanation) {
	_, clr, in, rel := swpTok()
	hasRunner := exp.RunnerUpIndex != nil
	hasNoise := exp.ReasonCode == core.SweepReasonTieWithinNoise
	if !hasRunner && !hasNoise {
		return
	}
	sunkenColumn(in.NestedY, in.NestedX, rel.Atomic, func() {
		emitIf(hasRunner, func() {
			hWrapCenter(rel.Tight, func() {
				capTxt(trf("sweep.recommend.vs_runner_up", "index", *exp.RunnerUpIndex+1), clr.FgSecondary, s.FontWeight(600), swp1L)
				if exp.QualityDelta != nil {
					qd := *exp.QualityDelta
					if qd == 0 {
						smBadge(tr("sweep.recommend.delta.quality_tied"), swpSN, badgeOutline)
					} else {
						sign := pick(qd > 0, "+", "")
						qCases := trf("sweep.recommend.delta.quality_cases", "delta", swpFmt("%s%d", sign, qd))
						smBadge(trf("sweep.recommend.delta.quality", "delta", qCases), pick(qd > 0, swpSS, swpSW), badgeSoft)
					}
				}
				if exp.SpeedDeltaPct != nil {
					sp := *exp.SpeedDeltaPct
					sign := pick(sp > 0, "+", "")
					spKind := pick(sp > 1.0, swpSS, pick(sp < -1.0, swpSW, swpSN))
					smBadge(trf("sweep.recommend.delta.speed", "delta", swpFmt("%s%.1f", sign, sp)), spKind, badgeSoft)
				}
				if exp.MemoryDeltaBytes != nil && math.Abs(*exp.MemoryDeltaBytes) >= float64(1<<20) {
					memTxt, memKind := formatSweepDeltaMemoryBytes(*exp.MemoryDeltaBytes)
					smBadge(trf("sweep.recommend.delta.memory", "delta", memTxt), memKind, badgeSoft)
				}
				if exp.ContextDelta != nil && *exp.ContextDelta != 0 {
					cd := *exp.ContextDelta
					sign := pick(cd > 0, "+", "-")
					absCtx := pick(cd > 0, cd, -cd)
					smBadge(trf("sweep.recommend.delta.context", "delta", sign+formatContextTokens(absCtx)), pick(cd > 0, swpSI, swpSN), badgeOutline)
				}
			}).Style(fillMin0)
		})
		emitIf(hasNoise, func() {
			capTxt(tr("sweep.recommend.noise_note"), clr.FgSecondary, s.Pretty(true))
		})
	}).Key("sweep-whitebox-deltas")
}

func (v *viewState) swpRecommendation(rec swpRec) {
	if !rec.CanRecommend() {
		return
	}
	if rc := rec.Recommendation; rc != nil {
		t, clr, in, rel := swpTok()
		r, capSz, shSz := v.sweepResultUI(), t.Type.Caption, t.Type.ShellLabel
		if r.pref == "" {
			r.pref = core.SweepPrefRecommended
		}
		pref := core.ParseSweepRankPreference(string(r.pref))
		prefRank := rec.RankWithPreference(pref)
		if rc.Index == nil || prefRank.Explanation.WinnerIndex == nil {
			warnFg, actFg, nearT, rowSt := design.StateScale(swpSW).Fg, design.StateScale(swpSA).Fg, tr("sweep.recommend.nearest"), s.Of(swpWFill, s.Align(s.Center), s.Gap(rel.Tight), s.Padding(in.NestedY, in.NestedX), s.Radius(t.Radius.Control))
			near := swpFn(len(rc.Nearest) > 0, swpDo(func() { secondaryCaption(nearT) }, func() {
				vStack(rel.Atomic, func() {
					for _, idx := range rc.Nearest {
						if it, ok := rec.ItemByIndex(idx); ok {
							tbl := pick(rec.IsCombo() && it.Round != 1, &r.table2, &r.table)
							sel, meta, spTxt, pass, mdl := tbl.selectedKey != nil && tbl.selectedKey == it.Index, joinNonEmptyParts(it.Request.Engine, pick(len(it.Values) > 0, sweepItemParamSummary(rec, it), "")), formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec)), summarizeSweepPassRate(it.Metrics), it.Request.Model
							row, mEl, xEl := ui.ButtonBase().Key(swpFmt("sweep-nearest-%d", it.Index)).Label(swpFmt("#%d · %s · %s · %s", it.Index+1, mdl, meta, spTxt)).AccessSelected(sel).Style(rowSt).OnClick(v.withNotify(func() { v.swpFocusItem(rec, it, false) })), ui.Element{}, ui.Element{}
							applySweepSelectableStyle(row, sel, clr.BorderStrong, clr.BorderSubtle)
							mFg, nIdx := pick(sel, actFg, clr.FgPrimary), swpFmt("#%d", it.Index+1)
							c1, c2 := func() { smBadge(nIdx, pick(sel, swpSA, swpSN), badgeOutline) }, func() { modelIconBox(v.modelIconHint(mdl), 20, t.Radius.SM) }
							m1, m2 := func() { mEl = swpTxt(mdl, capSz, 600, mFg, false, swp1LMin0, s.Shrink(1)).TruncateMiddle() }, func() { xEl = captionNum("· " + meta).Style(swpGrow1L).TruncateMiddle() }
							c3, c4, c5 := func() { hCenter(rel.Tight, swpDo(m1, m2)).Style(swpGrow0) }, swpFn(pass.hasValue, func() { captionNum(pass.primary).Style(swpFix1L) }), func() { swpTxt(spTxt, capSz, s.Bold, warnFg, true, swpFix1L) }
							row.Children(swpDo(c1, c2, c3, c4, c5))
							swpTip(row, pick(isElementTextTruncated(mEl, mdl, mdl, capSz, 600) || isElementTextTruncated(xEl, "· "+meta, "· "+meta, capSz, 400), mdl+" · "+meta, ""))
						}
					}
				})
			}))
			noticeBanner(noticeBannerOptions{Kind: swpSW, Size: bannerCompact, Title: tr("sweep.recommend.none_title"), Message: trf("sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)), Details: near})
		} else if it, ok := rec.ItemByIndex(*prefRank.Explanation.WinnerIndex); ok {
			okSc := design.StateScale(swpSS)
			cardEl := design.ApplyMaterial(ui.Column().Key("sweep-recommend-card").Style(fillMin0, s.Gap(rel.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
			reasonCode := cmp.Or(prefRank.Explanation.ReasonCode, rc.Reason)
			if pref == core.SweepPrefRecommended && rc.Reason != "" {
				reasonCode = rc.Reason
			}
			rT := tr(pick(pref == core.SweepPrefRecommended, "sweep.recommend.title", "sweep.pref."+string(pref)))
			rR, mdl, ctSz, tt := tr("sweep.recommend.reason."+reasonCode), it.Request.Model, t.Type.CardTitle, tipTrunc
			rBs := []swpBadgeSpec{{true, swpFmt("#%d", it.Index+1), swpSS, badgeOutline}, {it.Lossy || (pref == core.SweepPrefRecommended && rc.Lossy), tr("sweep.result.lossy"), swpSW, badgeSoft}, {it.NoiseStatus == tuning.NoiseNoisy, tr("sweep.result.noise_noisy"), swpSW, badgeSoft}}
			cRep, cSav, cRun := v.withNotify(func() { swpOpenRep(v, rec.ID, it.ReportPath) }), v.withNotify(func() { v.swpFocusItem(rec, it, true) }), v.withNotify(func() { v.openServiceParamsFromSweepItem(rec, it) })
			pT, l1, l2, l3 := labeledActionPrimary, tr("common.action.view_report"), tr("sweep.action.save_preset"), tr("common.action.run_with_config")
			a1, a2, a3 := swpFn(it.ReportPath != "", func() { leadingIconButton(design.ButtonGhost, remixicon.Eye, l1).OnClick(cRep) }), func() { leadingIconButton(design.ButtonOutline, remixicon.FolderPlus, l2).OnClick(cSav) }, func() { tactileLabeledButton(pT, remixicon.Play, l3).OnClick(cRun) }
			prefOpts := []design.NativeSelectOption[core.SweepRankPreference]{
				{Value: core.SweepPrefRecommended, Label: tr("sweep.pref.recommended")},
				{Value: core.SweepPrefFastest, Label: tr("sweep.pref.fastest")},
				{Value: core.SweepPrefLowestMemory, Label: tr("sweep.pref.lowest_memory")},
				{Value: core.SweepPrefLargestContext, Label: tr("sweep.pref.largest_context")},
			}
			prefBar := func() {
				hWrapCenter(rel.Tight, func() {
					capTxt(tr("sweep.pref.label"), clr.FgSecondary, s.FontWeight(600), swp1L)
					segmentedControl(tr("sweep.pref.label"), &r.pref, prefOpts).Key("sweep-pref-switcher")
				}).Style(fillMin0)
			}
			hLIn, hRIn := swpDo(func() { smBadge(rT, swpSS, badgeSoft) }, func() { swpBadges(rBs...) }, func() { secondaryCaption(rR) }), swpDo(a1, a2, a3)
			hLR := swpDo(func() { hWrapCenter(rel.Tight, hLIn).Style(s.Grow(1), s.MinWidth(200)) }, func() {
				design.TooltipGroup(ui.Row().Style(swpMax100, s.Wrap(true), s.Align(s.Center), s.Gap(rel.Tight)), hRIn)
			})
			hdrRow := func() { hWrap(rel.Tight, hLR) }
			pass, metric := summarizeSweepPassRate(it.Metrics), core.SweepDisplayMetric(rec)
			spVal, memVal, flips, flClr, flrT, cntS := formatSweepSpeed(it.Metrics, metric), formatSweepPeakMemory(it.Metrics), formatSweepPairedFlips(it.PairedFlips), sweepPairedFlipsColor(it.PairedFlips), trf("sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS)), pick(pass.counts != "", "("+pass.counts+")", "")
			body := func() {
				vStack(rel.Group, func() {
					renderSweepWhiteBoxDeltas(prefRank.Explanation)
					m1 := func() { tt(swpTxt(mdl, ctSz, 600, clr.FgPrimary, false, swp1L).TruncateMiddle(), mdl, ctSz, true) }
					pIn := swpDo(func() { v.enginePill(it.Request.Engine) }, func() { renderSweepParamChipsOn(rec, it, false, false) })
					fillRow(rel.Group, swpDo(func() { modelIconBox(v.modelIconHint(mdl), 36, t.Radius.Control) }, func() { vGrow(rel.Atomic, swpDo(m1, func() { hWrap(rel.Tight, pIn) })) }))
					host := ui.Box().Style(fillMin0)
					hostW := containerWidth(host, 0)
					stacked := compactForWidth(hostW, 540)
					mSz, cSt := fitMetricScale([]string{pass.primary, spVal, memVal}, t.Type.Metric, 700, max(float32(110), pick(stacked, hostW-32, (hostW-2)/3-32))), s.Of(swpMin0, s.Gap(rel.Atomic), s.Padding(in.NestedY, 0), pick(stacked, swpWFill, s.Of(s.Grow(1), s.Basis(0))))
					tip := func(x string, sz float32, w int, fg s.Color, sel bool) {
						emitIf(x != "", func() { el := truncText(x, sz, w, fg, true); emitIf(sel, func() { el.Selectable() }) })
					}
					cell := func(lbl string, fn func()) {
						swpCol("", swpDo(func() { tip(lbl, shSz, 400, clr.FgTertiary, false) }, fn), cSt)
					}
					c2, c3, c4 := func() { tip(pass.primary, mSz, 600, pick(pass.hasValue, clr.FgPrimary, clr.FgTertiary), true) }, func() { tip(cntS, capSz, 400, clr.FgSecondary, true) }, func() { tip(flips, capSz, 400, flClr, true) }
					pRow, pSt := swpDo(c2, c3, c4), s.Of(fillMin0, s.Wrap(true), s.Align(s.Baseline), s.Gap(rel.Tight))
					passB := swpDo(func() { swpRow("", pRow, pSt) }, swpFn(pass.complete, func() { miniProgressBar(pass.ratio, pass.dot, 132) }))
					spB, memB := swpDo(func() { tip(spVal, mSz, 700, pick(spVal == "—", clr.FgTertiary, okSc.Fg), true) }, func() { tip(flrT, shSz, 400, clr.FgTertiary, false) }), func() { tip(memVal, mSz, 600, pick(memVal == "—", clr.FgTertiary, clr.FgPrimary), true) }
					prL, spL, pmL := tr("common.metric.pass_rate"), sweepSpeedTitleFor(metric), tr("sweep.table.col.peak_memory")
					wellEl := pick(stacked, func() ui.Element { return ui.Column().Style(fillMin0, s.Gap(rel.Group)) }, func() ui.Element { return ui.Row().Style(fillMin0, s.Align(s.Stretch), s.Gap(rel.Group)) })()
					cAll := swpDo(func() { cell(prL, passB) }, func() { cell(spL, spB) }, func() { cell(pmL, memB) })
					host.Children(func() { wellEl.Children(cAll) })
					v.swpCmdBar("sweep-recommend-cmd", rec.Hardware.OS, it.Command, &r.recommendCmdExpanded)
					v.renderSweepItemCommunityShare(rec, it)
				}).Style(swpMin0)
			}
			cardEl.Children(swpDo(prefBar, swpDiv, hdrRow, body))
		}
	}
}
func (v *viewState) swpComboTables(rec swpRec) {
	_, clr, in, rel := swpTok()
	r, r1, r2 := v.sweepResultUI(), []swpIt(nil), []swpIt(nil)
	swpEach(rec.Items, func(it swpIt) { dst := pick(it.Round == 1, &r1, &r2); *dst = append(*dst, it) })
	if rec.CanRecommend() && rec.Combo.PromotedAt != "" {
		ranked, pos := core.RankSweepItemsBy(rec.Items, rec.SpeedFloorTPS, cmp.Or(rec.Combo.PromotedSpeedMetric, core.SweepSpeedOutput), func(it swpIt) bool { return it.Round == 1 }), map[int]int{}
		for i, idx := range append(ranked.Qualified, ranked.BelowFloor...) {
			pos[idx] = i + 1
		}
		k := func(x swpIt) int { return cmp.Or(pos[x.Index], len(rec.Items)+1) }
		slices.SortStableFunc(r1, func(a, b swpIt) int { return k(a) - k(b) })
	}
	prom := pick(rec.CanRecommend(), rec.Combo.Promoted, nil)
	pIdx := func(p *int) int { return slices.Index(prom, *p) + 1 }
	rk := func(x swpIt) int { return cmp.Or(swpMap(x.Parent, pIdx), len(prom)+1) }
	slices.SortStableFunc(r2, func(a, b swpIt) int { return rk(a) - rk(b) })
	v.swpTbl(rec, sweepTableRound1, remixicon.Layers, "sweep.combo.round1_title", r1, prom, &r.table, "")
	pT, pSt := tr("sweep.combo.round2_pending"), s.Of(swpWFill, s.Align(s.Center), s.Gap(rel.Tight), s.Padding(in.NestedY, in.NestedX))
	pIn := swpDo(func() { svgGlyph(remixicon.Clock, 14, clr.FgSecondary) }, func() { secondaryCaption(pT) })
	swpRev("sweep-combo-r2-pending-"+rec.ID, rec.CanRecommend() && len(r2) == 0 && rec.Combo.PromotedAt == "" && rec.State == core.SweepStateRunning, func() { design.ApplyMaterial(ui.Row().Style(pSt), design.MaterialSunken).Children(pIn) })
	v.swpTbl(rec, sweepTableRound2, remixicon.SlidersHorizontal, "sweep.combo.round2_title", r2, nil, &r.table2, "sweep-combo-r2-table-"+rec.ID)
}
func (v *viewState) swpCmdBar(key, osName string, cmd []string, collapsible *bool) {
	if len(cmd) > 0 {
		t, clr, in, rel := swpTok()
		isWin := strings.EqualFold(osName, "windows")
		line, multi, cpL := formatShellCommand(cmd, isWin), formatShellCommandMultiline(cmd, isWin, false), tr("services.params.cmd_copy")
		lang := pick(isWin, "cmd", "sh")
		if collapsible == nil {
			v.studioCodeBlock(studioCodeBlockOptions{
				Key:       key,
				Title:     tr("services.params.cmd_preview_label"),
				Lang:      lang,
				Code:      multi,
				CopyText:  line,
				CopyLabel: cpL,
				OnCopy:    v.copyUsageText,
				Compact:   true,
			}).Key(key)
		} else {
			open := *collapsible
			tIc, tLbl, tSt := pick(open, remixicon.ChevronUp, remixicon.ChevronDown), tr(pick(open, "sweep.action.hide_command", "sweep.action.show_command")), s.Of(swpNoShr, s.Align(s.Center), s.Gap(rel.Atomic))
			tb1, tb2 := func() { cardGhostIconButton(tIc, tLbl).Expanded(open).OnClick(v.flagClick(collapsible, !open)) }, func() { v.studioCodeCopyButton(key, cpL, line, v.copyUsageText) }
			f1, f2, f3 := func() { svgGlyph(remixicon.Code, 13, clr.FgTertiary) }, func() { tipTrunc(captionNum(line).Style(swpGrow1L, s.Font("monospace")), line, t.Type.Caption, false) }, func() { design.TooltipGroup(ui.Row().Style(tSt), swpDo(tb1, tb2)) }
			headBg, bodyBg, bdrCol := studioCodeSurfaceColors(false)
			hPad := s.Of(s.PaddingY(in.ControlY), s.PaddingStart(in.NestedX), s.PaddingEnd(in.NestedY), s.Background(headBg))
			spans := highlightStudioCode(multi, lang, currentTheme().Dark, clr.FgPrimary)
			bodyFn := func() {
				studioHorizontalOverlayScroll("swp-cmd-"+key, horizontalOverlayOptions{SurfaceColor: bodyBg, StickyHorizontal: true, ReserveBottomPad: true}, func() {
					boxOf(func() {
						ui.Spans(spans).Style(s.Font("monospace"), s.FontSize(t.Type.Caption), s.LineHeight(1.58), s.FontFeatures("tnum"), s.TextColor(clr.FgPrimary), s.NoWrap(true)).Selectable()
					}, noShrink, s.Padding(in.NestedY, in.NestedX))
				})
			}
			col := ui.Column().Key(key).Style(fillMin0, s.Gap(t.Space.Scale.Zero), s.Radius(t.Radius.Inset), s.Overflow(s.Clip), s.Background(bodyBg), border1(bdrCol))
			col.Children(swpDo(func() { fillRow(rel.Tight, swpDo(f1, f2, f3)).Style(hPad) }, func() { swpRev(key+"-full", open, swpDo(swpDiv, bodyFn)) }))
		}
	}
}
func swpLogPanel(key, title, body string) {
	if body = swpTrim(body); body != "" {
		renderStudioCodeBlock(studioCodeBlockOptions{
			Key:       "sweep-log-" + key,
			Title:     title,
			Lang:      "log",
			Code:      body,
			CopyLabel: tr("common.copy"),
			MaxHeight: 180,
			Compact:   true,
		}).Key(key)
	}
}
func (v *viewState) renderSweepItemDetail(rec core.SweepRecord, item core.SweepItem, r *sweepResultState, table *pageTableState, layout sweepTableLayout) {
	t, clr, in, rel := swpTok()
	leftPad, idx, sid := pick(layout.compact, layout.padX, layout.padX+layout.idxW+layout.colGap), item.Index, sweepShortID(rec.ID)
	inSt := s.Of(fillMin0, s.Gap(rel.Tight), s.PaddingTop(in.NestedY), s.PaddingBottom(in.NestedX), s.PaddingStart(leftPad), s.PaddingEnd(layout.padX))
	detailEl := swpCol(swpFmt("sweep-detail-%s-%d", rec.ID, idx), func() {
		swpBox(swpDiv, swpWFill, s.PaddingStart(leftPad), s.PaddingEnd(layout.padX))
		swpCol("", func() {
			if item.Status == core.SweepItemRunning {
				lp := v.sweepLiveProgressFor(rec, nil)
				if itemLP := sweepItemLiveProgressFor(item, lp); itemLP != nil {
					renderSweepItemLiveProgressRow(swpFmt("sweep-detail-live-%s-%d", rec.ID, idx), rec, item, itemLP)
				}
			}
			v.swpDetailHeader(rec, item, r)
			errTail := ""
			if (item.Status == core.SweepItemFailed || item.Status == core.SweepItemSmokeBlocked) && item.Error != nil {
				head, extra, detail, tail := resolveErrorBannerParts(item.Error)
				danger, d := t.State.ForKind(swpSD), swpTrim(detail)
				emitIf(head != "", func() { prettyText(head).Style(scFont(t.Type.Caption, 500, danger, false)) })
				swpEach(extra, func(line string) { prettyText(line).Style(s.FontSize(t.Type.Caption), s.TextColor(danger)) })
				swpElse(strings.Contains(detail, "\n"), func() { swpLogPanel(swpFmt("sweep-detail-err-%d", idx), "", detail) }, swpFn(d != "", func() { capTxt(d, clr.FgPrimary, s.LineHeight(1.45)).Selectable() }))
				errTail = tail
			}
			hasCmd, hasLog, cmdOpen, logOpen := len(item.Command) > 0, len(item.LogTail) > 0, r.expandedCmd[idx], r.expandedLog[idx]
			swpRev(swpFmt("sweep-cmd-wrap-%d", idx), hasCmd && cmdOpen, func() { v.swpCmdBar(swpFmt("sweep-cmd-%d", idx), rec.Hardware.OS, item.Command, nil) })
			logTitle, logBody := pick(hasLog && logOpen, "", tr("services.exited.log_tail")), pick(hasLog && logOpen, strings.Join(item.LogTail, "\n"), errTail)
			swpRev(swpFmt("sweep-log-wrap-%d", idx), (hasLog && logOpen) || errTail != "", func() { swpLogPanel(swpFmt("sweep-log-%d", idx), logTitle, logBody) })
			swpRev(swpFmt("sweep-save-wrap-%d", idx), r.saveItemIndex == idx, func() {
				swpCol(swpFmt("sweep-save-preset-%d", idx), func() {
					clrErr := v.withNotify(func() { r.saveConfirmOverwrite, r.saveError = false, "" })
					draftSig := bindSignal(&r.saveNameDraft, false, func(string) { emitIf(r.saveConfirmOverwrite || r.saveError != "", clrErr) })
					tbO := design.TextBoxOptions{Placeholder: pick(sid == "", "best-config", "best-"+sid)}
					validatedField(validatedFieldOptions{Label: tr("common.preset_name"), Error: r.saveError, Input: func() { studioTextBox(&r.saveNameDraft, tbO).Style(swpWFill).Ref(&r.saveInputFocus) }})
					needsOW := func() bool {
						trm := swpTrim(draftSig.Get())
						return trm != "" && r.saveConfirmOverwrite && v.swpPresetExists(rec.NodeID, item.Request.Model, item.Request.Engine, trm)
					}
					owKey, canL, bKey, bP, bM := swpFmt("sweep-save-overwrite-%d", idx), tr("common.cancel"), swpFmt("sweep-save-btn-%d", idx), design.ButtonPrimary, design.SizeMD
					owMsg := func() {
						noticeBanner(noticeBannerOptions{Key: owKey + "-notice", Kind: swpSW, Size: bannerCompact, Message: trf("sweep.preset.overwrite_prompt", "name", swpTrim(draftSig.Get())), NoTransition: true})
					}
					ui.DynamicOn(needsOW, func(show bool) { swpRev(owKey, show, func() { ui.Dynamic(owMsg) }) })
					onCan := v.withNotify(func() { r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = -1, false, "" })
					onSav := v.withNotify(func() {
						sv, nc, em := v.swpSavePreset(rec, item, r.saveNameDraft, r.saveConfirmOverwrite)
						r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = pick(sv, -1, r.saveItemIndex), !sv && nc, pick(sv || nc, "", em)
					})
					b1 := func() { outlineButton(canL).OnClick(onCan) }
					ui.Dynamic(func() {
						dis, lbl := swpTrim(draftSig.Get()) == "", tr(pick(needsOW(), "sweep.preset.confirm_overwrite", "sweep.preset.save_button"))
						dialogActionsRow(swpDo(b1, func() { morphingLabelButton(bKey, bP, bM, lbl).Disabled(dis).OnClick(onSav) }))
					})
				}, swpWFill, s.Gap(rel.Tight), s.Padding(in.NestedY, 0))
			})
		}, inSt)
	}, fillMin0, s.Gap(0), s.Background(clr.Sunken), sizeHeightTransition())
	emitIf(r.revealItemIndex == idx, swpDo(func() { detailEl.ScrollIntoView(ui.ScrollIntoViewOptions{Animation: &ui.Smooth}) }, swpFn(r.saveItemIndex == idx && r.saveInputFocus.Valid(), func() { r.saveInputFocus.Focus() }), swpFn(r.saveItemIndex != idx && table != nil, func() { table.Focus() }), func() { r.revealItemIndex = -1 }))
}
func (v *viewState) swpDetailHeader(rec swpRec, item swpIt, r *sweepResultState) {
	t, clr, _, rel := swpTok()
	var facts []factGridItem
	d, hasDur := swpTimeRangeDur(item.StartedAt, item.FinishedAt)
	flips, smoke, reason := formatSweepPairedFlips(item.PairedFlips), sweepSmokeSummaryText(rec, item), pick(item.Status == core.SweepItemExcluded, sweepExcludeSummary(item), "")
	swpPush(&facts, item.Request.ContextSize > 0, factGridItem{Label: tr("sweep.axis.context_size"), Value: formatContextTokens(item.Request.ContextSize), Monospace: true})
	swpPush(&facts, hasDur, factGridItem{Label: tr("common.duration"), Value: formatDurationFor(uiLang(), d), Monospace: true})
	swpPush(&facts, flips != "", factGridItem{Label: tr("sweep.result.paired_flips"), ValueNode: func() { swpTxt(flips, t.Type.Body, 500, sweepPairedFlipsColor(item.PairedFlips), true).Selectable() }})
	swpPush(&facts, smoke != "", factGridItem{Label: tr("sweep.smoke.label"), Value: smoke, FullWidth: len(facts) == 0})
	swpPush(&facts, reason != "", factGridItem{Label: sweepItemStatusLabelFor(item.Status), Value: reason, FullWidth: true})
	swpPush(&facts, len(facts) == 0, factGridItem{Label: tr("common.status"), Value: sweepItemStatusLabelFor(item.Status)})
	hasCmd, hasLog, hasRep, hasSmoke, canSave := len(item.Command) > 0, len(item.LogTail) > 0, item.ReportPath != "", item.SmokeReportPath != "", item.Status == core.SweepItemDone
	cmdOpen, logOpen, saveOpen := r.expandedCmd[item.Index], r.expandedLog[item.Index], r.saveItemIndex == item.Index
	blocked, unranked := item.Status == core.SweepItemSmokeBlocked, core.SweepUnranked(item, core.SweepDisplayMetric(rec))
	swpRow("", func() {
		b1, b2 := []swpBadgeSpec{{blocked, sweepItemStatusLabelFor(item.Status), swpSW, badgeSoft}, {item.Exclusivity == core.ExclusivityExternal, tr("sweep.result.interfered"), swpSW, badgeSoft}}, []swpBadgeSpec{{unranked, tr("sweep.result.unranked"), swpSN, badgeOutline}, {!unranked && sweepBelowFloor(rec, item), tr("sweep.result.below_floor"), swpSW, badgeOutline}}
		wIn := swpDo(func() { swpBadges(b1...) }, func() { renderSweepTuningBadges(item) }, func() { swpBadges(b2...) })
		swpCol("", swpDo(func() { factGrid(facts, factGridOptions{MaxCols: 3, MinColWidth: 140}) }, swpFn(len(sweepStatusWarningFlags(rec, item)) > 0 || blocked, func() { hWrapCenter(rel.Atomic, wIn) })), s.Grow(1), s.MinWidth(220), s.Gap(rel.Tight))
		if hasCmd || hasLog || hasRep || hasSmoke || canSave {
			actLbl, sc := func(base string) string { return swpFmt("%s · #%d", base, item.Index+1) }, design.StateScale(swpSA)
			openSt := cardSquareButtonStyle{size: squareIconButtonSize(), rad: t.Radius.SM, iconSize: 14, bg: sc.SubtleBg, hoverBg: sc.SubtleBg.Mix(clr.SurfaceHover, .35), pressedBg: sc.SubtleBg.Mix(clr.SurfacePressed, .5), border: sc.Border, hoverBorder: sc.Solid, pressedBorder: sc.Solid, fg: sc.Fg, hoverFg: sc.Fg}
			toggleBtn := func(show bool, ic func() *ui.SVG, open bool, hk, sk string, m map[int]bool) {
				if show {
					tip := tr(pick(open, hk, sk))
					pick(open, func() ui.Element { return cardSquareIconButtonR(ic, tip, openSt) }, func() ui.Element { return outlineIconButton(ic, tip) })().Label(actLbl(tip)).Expanded(open).OnClick(v.withNotify(func() { m[item.Index] = !open }))
				}
			}
			design.TooltipGroup(ui.Row().Style(swpNoShr, swpMax100, s.Wrap(true), s.Align(s.Center), s.Gap(rel.Atomic)), func() {
				toggleBtn(hasCmd, remixicon.Code, cmdOpen, "sweep.action.hide_command", "sweep.action.show_command", r.expandedCmd)
				toggleBtn(hasLog, remixicon.FileText, logOpen, "sweep.action.hide_log", "sweep.action.show_log", r.expandedLog)
				var overflow []moreMenuItem
				swpPush(&overflow, hasRep && hasSmoke, moreMenuItem{Label: tr("sweep.action.view_smoke_report"), Icon: remixicon.Eye, OnClick: func() { swpOpenRep(v, rec.ID, item.SmokeReportPath) }})
				swpPush(&overflow, canSave, moreMenuItem{Label: tr("sweep.action.save_preset"), Icon: remixicon.FolderPlus, OnClick: func() { swpElse(saveOpen, func() { r.saveItemIndex = -1 }, func() { v.swpFocusItem(rec, item, true) }) }})
				mO := moreMenuOptions{ID: swpFmt("sweep-detail-more-%s-%d", rec.ID, item.Index), Items: overflow}
				emitIf(len(overflow) > 0, func() { moreMenuButton(mO) })
				runLbl := tr("common.action.run_with_config")
				emitIf(canSave, func() {
					sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Play, runLbl).Label(actLbl(runLbl)).OnClick(v.withNotify(func() { v.openServiceParamsFromSweepItem(rec, item) }))
				})
				lbl, path, bS, bL := tr(pick(hasRep, "common.action.view_report", "sweep.action.view_smoke_report")), pick(hasRep, item.ReportPath, item.SmokeReportPath), design.SizeSM, buttonIconLeading
				onRep := v.withNotify(func() { swpOpenRep(v, rec.ID, path) })
				emitIf(hasRep || hasSmoke, func() { sizedIconLabelButton(design.ButtonSecondary, bS, bL, remixicon.Eye, lbl).Label(actLbl(lbl)).OnClick(onRep) })
			})
		}
	}, fillMin0, s.Wrap(true), s.Align(s.Start), s.Gap(rel.Group))
}
