package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
		returnToHistory, returnToReports, recommendCmdExpanded, saveConfirmOverwrite                       bool
		returnReportsTab, returnReportRun, revealItemIndex, saveItemIndex                                  int
		loadError                                                                                          *core.ApiError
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
	sweepStateKinds     = map[string]design.StateKind{core.SweepStateRunning: design.StateActive, core.SweepStateCompleted: design.StateSuccess, core.SweepStateInterrupted: design.StateWarning}
	sweepItemStateKinds = map[string]design.StateKind{core.SweepItemRunning: design.StateActive, core.SweepItemDone: design.StateSuccess, core.SweepItemFailed: design.StateDanger, core.SweepItemExcluded: design.StateWarning, core.SweepItemSkipped: design.StateWarning, core.SweepItemSmokeBlocked: design.StateWarning}
)

// --- State, Lifecycle, Preset & Actions ---
func (r *sweepResultState) resetReturnAndSave() {
	r.returnToHistory, r.returnToReports, r.returnReportsTab, r.returnReportRef, r.returnReportRun = false, false, 0, "", 0
	r.saveItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = -1, "", false, ""
}
func (vs *viewState) sweepResultUI() *sweepResultState {
	if vs.sweepResult == nil {
		vs.sweepResult = &sweepResultState{revealItemIndex: -1, saveItemIndex: -1, expandedCmd: map[int]bool{}, expandedLog: map[int]bool{}}
	}
	sweepDoIf(vs.sweepResult.expandedCmd == nil, func() { vs.sweepResult.expandedCmd = map[int]bool{} })
	sweepDoIf(vs.sweepResult.expandedLog == nil, func() { vs.sweepResult.expandedLog = map[int]bool{} })
	return vs.sweepResult
}
func (vs *viewState) openedSweepID() string {
	return pick(vs.sweepResult != nil, func() string { return vs.sweepResult.openedID }, func() string { return "" })()
}
func (vs *viewState) setRequestedSweepID(id string) {
	vs.detailMu.Lock()
	vs.requestedSweepID = id
	vs.detailMu.Unlock()
}
func (vs *viewState) openSweep(id string) {
	if id = strings.TrimSpace(id); id == "" {
		return
	}
	r := vs.sweepResultUI()
	if r.openedID != id {
		r.openedID, r.loadError, r.table, r.table2, r.expandedCmd, r.expandedLog, r.dismissedAutoExpand, r.recommendCmdExpanded, r.revealItemIndex = id, nil, pageTableState{}, pageTableState{}, map[int]bool{}, map[int]bool{}, nil, false, -1
		vs.setRequestedSweepID(id)
		r.resetReturnAndSave()
		sweepDoIf(r.continueConfirmID != id, func() { r.continueConfirmID, r.continueConfirmServices = "", nil })
	}
	vs.selected, vs.benchFlowOpen, vs.benchmarksTab = "benchmarks", false, benchmarksTabTasks
	if vs.service == nil {
		return
	}
	_, wasCached := vs.findSweepRecord(id)
	if rec, apiErr := vs.service.LoadSweep(id); apiErr == nil {
		r.loadError = nil
		setMap(&r.staleIDs, id, rec.State != core.SweepStateRunning && vs.service.SweepHardwareStale(rec))
		vs.upsertSweepRecord(rec)
	} else {
		r.loadError = apiErr
		vs.sweeps = slices.DeleteFunc(vs.sweeps, func(rec core.SweepRecord) bool { return rec.ID == id })
		vs.sweepsPartial = vs.sweepsPartial || wasCached || apiErr.Code != "not_found"
	}
}
func (vs *viewState) openSweepReport(sweepID, path string) {
	sweepDoIf(path != "", func() { vs.openReport(path); vs.reportReturnSweepID = sweepID })
}
func (vs *viewState) openSweepFromReports(sweepID, returnReportRef string) {
	id, ref := strings.TrimSpace(sweepID), strings.TrimSpace(returnReportRef)
	if id == "" {
		return
	}
	if vs.openedReport != nil && ref != "" && vs.reportReturnSweepID == id {
		vs.reportReturnSweepID = ""
		vs.closeOpenedReport()
		vs.openSweep(id)
		return
	}
	prevTab, prevRun := vs.reportsTab, pick(vs.openedReport != nil && vs.openedReport.reference == ref, func() int { return vs.openedReport.run }, func() int { return 0 })()
	vs.reportDialogOpen, vs.nodes.compareOpen, vs.nodes.comparePickerOpen, vs.historyDetailPath, vs.reportReturnSweepID = false, false, false, "", ""
	vs.closeOpenedReport()
	vs.openSweep(id)
	r := vs.sweepResultUI()
	r.returnToHistory, r.returnToReports, r.returnReportsTab, r.returnReportRef, r.returnReportRun = false, true, prevTab, ref, prevRun
}
func (vs *viewState) closeSweep() {
	r := vs.sweepResult
	if r == nil {
		return
	}
	retReports, retTab, retRef, retRun := r.returnToReports, r.returnReportsTab, r.returnReportRef, r.returnReportRun
	vs.benchmarksTab = pick(r.returnToHistory, benchmarksTabHistory, vs.benchmarksTab)
	r.resetReturnAndSave()
	r.openedID, r.loadError, vs.historyDetailPath = "", nil, ""
	vs.setRequestedSweepID("")
	if retReports {
		vs.reportsTab = retTab
		pick(retRef != "", func() { vs.openReportAtRun(retRef, retRun) }, func() { vs.selected = "reports" })()
	}
}
func (vs *viewState) upsertSweepRecord(rec core.SweepRecord) {
	if rec.ID == "" {
		return
	}
	if i := slices.IndexFunc(vs.sweeps, func(r core.SweepRecord) bool { return r.ID == rec.ID }); i >= 0 {
		vs.sweeps[i] = rec
		return
	}
	vs.sweeps = append(vs.sweeps, rec)
	slices.SortStableFunc(vs.sweeps, func(a, b core.SweepRecord) int {
		ta, _ := time.Parse(time.RFC3339Nano, a.CreatedAt)
		tb, _ := time.Parse(time.RFC3339Nano, b.CreatedAt)
		return pick(ta.After(tb), -1, pick(tb.After(ta), 1, 0))
	})
}
func (vs *viewState) findSweepRecord(id string) (core.SweepRecord, bool) {
	i := slices.IndexFunc(vs.sweeps, func(r core.SweepRecord) bool { return r.ID == id })
	return pick(i >= 0, func() core.SweepRecord { return vs.sweeps[i] }, func() core.SweepRecord { return core.SweepRecord{} })(), i >= 0
}
func sweepShortID(id string) string { id = strings.TrimSpace(id); return id[:min(8, len(id))] }
func sweepDefaultPresetName(id string) string {
	return pick(sweepShortID(id) == "", "best-config", "best-"+sweepShortID(id))
}
func (vs *viewState) sweepPresetExists(nodeID, model, engine, name string) bool {
	if name = strings.TrimSpace(name); name == "" {
		return false
	}
	presets := pick(vs.service != nil, func() []core.ServicePreset { return vs.service.RecentNodeServices(sweepNodeID(nodeID)) }, func() []core.ServicePreset { return vs.lookupServicePresets(model, engine) })()
	return slices.ContainsFunc(presets, func(p core.ServicePreset) bool {
		return p.Model == model && p.Engine == engine && strings.TrimSpace(p.PresetName) == name && sweepNodeID(p.NodeID) == sweepNodeID(nodeID)
	})
}
func buildSweepServicePreset(rec core.SweepRecord, it core.SweepItem, name string) (core.ServicePreset, string) {
	trimmed, nodeID := strings.TrimSpace(name), sweepNodeID(rec.NodeID)
	if it.Status != core.SweepItemDone || trimmed == "" {
		return core.ServicePreset{}, l10n.TR(pick(it.Status != core.SweepItemDone, "sweep.preset.err_not_done", "sweep.preset.err_empty"))
	}
	cleaned, cleanOK := core.SanitizeExtraArgs(it.Request.ExtraArgs)
	if !cleanOK || pick(nodeID == core.LocalNodeID, core.HasForbiddenStandaloneExtraArgs(cleaned), core.HasForbiddenRemoteExtraArgs(cleaned)) {
		return core.ServicePreset{}, l10n.TR("sweep.preset.err_forbidden_args")
	}
	family := cmp.Or(strings.TrimSpace(it.Family), strings.TrimSpace(rec.Family))
	formal := it.Request.Formal && (family == "" || family == "mlx-lm")
	cleaned = pick(formal, preparation.StripFormalMLXStandaloneArgs(cleaned), cleaned)
	return core.ServicePreset{NodeID: nodeID, PresetName: trimmed, Model: it.Request.Model, Engine: it.Request.Engine, ContextSize: it.Request.ContextSize, GPULayers: cloneIntPtrUI(it.Request.GPULayers), Threads: cloneIntPtrUI(it.Request.Threads), ExtraArgs: slices.Clone(cleaned), Formal: formal}, ""
}
func (vs *viewState) saveSweepItemAsPreset(rec core.SweepRecord, it core.SweepItem, name string, overwrite bool) (bool, bool, string) {
	preset, valErr := buildSweepServicePreset(rec, it, name)
	if valErr != "" {
		return false, false, valErr
	}
	if vs.service == nil {
		if vs.sweepPresetExists(preset.NodeID, preset.Model, preset.Engine, preset.PresetName) && !overwrite {
			return false, true, ""
		}
		vs.upsertRecentServiceLocal(preset)
	} else if err := vs.service.SaveNodeServicePresetChecked(preset.NodeID, preset, overwrite); err != nil {
		var apiErr *core.ApiError
		if errors.As(err, &apiErr) && apiErr != nil {
			if apiErr.Code == "conflict" && apiErr.Details["reason"] == "preset_exists" {
				return false, true, ""
			}
			return false, false, cmp.Or(apiErr.Message, human(apiErr.Code))
		}
		return false, false, l10n.TR("services.params.toast.save_failed")
	} else {
		pick(sweepNodeID(preset.NodeID) == core.LocalNodeID, func() { vs.recentServices = vs.service.RecentServices() }, func() { setMap(&vs.nodes.recentServices, preset.NodeID, vs.service.RecentNodeServices(preset.NodeID)) })()
		vs.bumpServiceSnapshotSeq()
	}
	vs.enqueueStatusToast(l10n.TR("services.params.toast.saved"))
	return true, false, ""
}
func (vs *viewState) cancelSweep(id string) {
	if id == "" || vs.service == nil {
		return
	}
	r := vs.sweepResultUI()
	r.cancellingID = id
	wasCont := r.continuingID == id && r.continueCancel != nil
	sweepDoIf(wasCont, r.continueCancel)
	run := func() {
		e := vs.service.CancelSweep(id)
		latest, loadErr := vs.service.LoadSweep(id)
		vs.updateView(func() {
			r.cancellingID = pick(r.cancellingID == id, "", r.cancellingID)
			sweepDoIf(loadErr == nil, func() { vs.upsertSweepRecord(latest) })
			sweepDoIf(e != nil && !(e.Code == "not_found" && wasCont), func() { vs.failure = e })
		})
	}
	pick(vs.win == nil && vs.updateWindow == nil, run, func() { go func() { run(); vs.refresh(true) }() })()
}
func (vs *viewState) continueSweep(id string, stopRunning bool) {
	if id == "" || vs.busy || vs.service == nil {
		return
	}
	r, confirmed := vs.sweepResultUI(), ([]string)(nil)
	sweepDoIf(stopRunning && r.continueConfirmID == id, func() {
		confirmed, r.continueConfirmID, r.continueConfirmServices = slices.Clone(r.continueConfirmServices), "", nil
	})
	continueCtx, cancel := context.WithCancel(cmp.Or(vs.ctx, context.Background()))
	r.continuingID, r.continueCancel = id, cancel
	vs.work(func() (string, *core.ApiError) {
		defer func() {
			cancel()
			vs.updateView(func() { sweepDoIf(r.continuingID == id, func() { r.continuingID, r.continueCancel = "", nil }) })
		}()
		rec, e := vs.service.ContinueSweep(continueCtx, id, stopRunning, confirmed...)
		if continueCtx.Err() != nil {
			return "", nil
		}
		if svcs, ok := sweepConflictServices(e); ok {
			vs.updateView(func() { r.continueConfirmID, r.continueConfirmServices = id, svcs; vs.openSweep(id) })
			return "", nil
		}
		if e != nil {
			return "", e
		}
		vs.updateView(func() {
			r.continueConfirmID, r.continueConfirmServices = "", nil
			vs.upsertSweepRecord(rec)
			vs.openSweep(rec.ID)
		})
		return l10n.TR("sweep.toast.continued"), nil
	})
}

// --- Status, Hardware & Param Formatting ---
func sweepStateKind(state string) design.StateKind      { return sweepStateKinds[state] }
func sweepItemStateKind(status string) design.StateKind { return sweepItemStateKinds[status] }
func sweepStateLabelFor(state string) string {
	return l10n.T(design.ContextLocale(), "sweep.state."+state)
}
func sweepItemStatusLabelFor(status string) string {
	return l10n.T(design.ContextLocale(), "sweep.item.status."+status)
}
func sweepRecordTitle(rec core.SweepRecord) string { return sweepRecordTitleFor(rec) }
func sweepItemCombo(it core.SweepItem) string      { return it.Request.Engine + " · " + it.Request.Model }
func sweepIsRecommendedItem(rec core.SweepRecord, idx int) bool {
	return rec.CanRecommend() && rec.Recommendation != nil && rec.Recommendation.Index != nil && *rec.Recommendation.Index == idx
}
func sweepBelowFloor(rec core.SweepRecord, it core.SweepItem) bool {
	sp := core.SweepSpeedTPS(it.Metrics, core.SweepDisplayMetric(rec))
	return it.Status == core.SweepItemDone && sp != nil && *sp < rec.SpeedFloorTPS
}
func sweepRecordTitleFor(rec core.SweepRecord) string {
	return pick(rec.IsCombo(), func() string {
		return l10n.Tf(design.ContextLocale(), "sweep.combo.title", "engines", len(rec.Combo.Engines), "models", len(rec.Combo.Models))
	}, func() string { return rec.Base.Model + " · " + rec.Base.Engine })()
}
func sweepItemParamSummary(rec core.SweepRecord, it core.SweepItem) string {
	if len(it.Values) == 0 {
		return pick(rec.IsCombo(), l10n.T(design.ContextLocale(), "sweep.combo.default_params"), "")
	}
	var parts []string
	for _, field := range core.SweepAxesForFamily(cmp.Or(it.Family, rec.Family)) {
		if v, ok := it.Values[field]; ok {
			parts = append(parts, sweepAxisLabelFor(field)+": "+sweepValueSummaryFor(field, v))
		}
	}
	return strings.Join(parts, " · ")
}
func parseHardwareSnapshot(raw json.RawMessage) deviceObject {
	if obj, err := parseDeviceSnapshot(raw); err == nil && len(obj) > 0 {
		return pick(len(obj.object("hardware")) > 0, obj.object("hardware"), obj)
	}
	return nil
}
func sweepDeviceBytes(raw any) (int64, bool) {
	switch v := raw.(type) {
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case fmt.Stringer:
		var n int64
		_, err := fmt.Sscan(v.String(), &n)
		return n, err == nil
	}
	return 0, false
}
func sweepMachineHardwareParts(loc string, hw core.SweepHardware) []string {
	var parts []string
	if obj := parseHardwareSnapshot(hw.Hardware); len(obj) > 0 {
		parts = appendNonEmpty(parts, obj.valueWithMissing("cpu_model", ""))
		for _, item := range obj.object("gpu").list("devices") {
			g := deviceItem(item)
			name := g.valueWithMissing("name", "")
			b, ok := sweepDeviceBytes(g["memory_total_bytes"])
			vram := pick(ok && b > 0, formatGiB(b)+" GiB", "")
			parts = appendNonEmpty(parts, pick(name != "" && vram != "", name+" ("+vram+")", cmp.Or(name, pick(vram != "", l10n.Tf(loc, "sweep.hw.vram", "gib", vram), ""))))
		}
		if mem, ok := sweepDeviceBytes(obj["memory_total_bytes"]); ok && mem > 0 {
			parts = append(parts, l10n.Tf(loc, "sweep.hw.ram", "gib", formatGiB(mem)))
		}
		parts = appendNonEmpty(parts, pick(obj.flag("apple_silicon"), l10n.T(loc, "sweep.hw.apple_silicon"), ""))
	}
	return appendNonEmpty(parts, strings.Trim(hw.OS+"/"+hw.Arch, "/"), pick(strings.TrimSpace(hw.EngineVersion) != "", l10n.Tf(loc, "sweep.hw.engine_version", "version", strings.TrimSpace(hw.EngineVersion)), ""))
}
func summarizeSweepPassRate(m *core.ReportCompareMetrics) sweepPassRateDisplay {
	t := design.TokensOf()
	if m == nil || (m.Passed == nil && m.Valid == nil) {
		return sweepPassRateDisplay{primary: "—", dot: t.Color.BorderStrong}
	}
	if m.QualityComplete != nil && *m.QualityComplete && m.Passed != nil && m.Valid != nil && *m.Valid > 0 {
		ratio := float64(*m.Passed) / float64(*m.Valid)
		return sweepPassRateDisplay{true, true, fmt.Sprintf("%.1f%%", ratio*100), fmt.Sprintf("%d/%d", *m.Passed, *m.Valid), max(0, min(1, ratio)), pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid)}
	}
	return sweepPassRateDisplay{hasValue: true, primary: reportNumber(m.Passed) + " / " + reportNumber(m.Valid), dot: t.Color.Active.Solid}
}
func renderSweepParamChipsOn(rec core.SweepRecord, it core.SweepItem, muted, onTinted bool) {
	t := design.TokensOf()
	if len(it.Values) == 0 {
		sweepBadgeIf(rec.IsCombo(), tr("sweep.combo.default_params"), design.StateNeutral, badgeOutline)
		return
	}
	valFg, chipBg, chipSz := pick(muted, t.Color.FgTertiary, t.Color.FgPrimary), pick(onTinted, t.Color.Surface, t.Color.Sunken), currentTheme().Rem(.84)
	for _, field := range core.SweepAxesForFamily(cmp.Or(it.Family, rec.Family)) {
		if v, ok := it.Values[field]; ok {
			lbl, val := sweepAxisLabelFor(field), sweepValueSummaryFor(field, v)
			full := lbl + " " + val
			chip := ui.Row().Style(s.NoShrink(true), s.MaxWidth(s.Percent(100)), s.MinWidth(0), s.AlignSelf(s.Center), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.SM), s.Background(chipBg), s.BorderWidth(1), s.BorderColor(t.Color.BorderSubtle)).Label(full)
			var lEl, vEl ui.Element
			chip.Children(func() {
				lEl = ui.Text(lbl).Style(scFont(chipSz, 400, t.Color.FgTertiary, false), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
				vEl = ui.Text(val).Style(scFont(chipSz, 600, valFg, true), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
			})
			if isElementTextTruncated(lEl, lbl, lbl, chipSz, 400) || isElementTextTruncated(vEl, val, val, chipSz, 600) {
				chip.Description(full)
				design.Tooltip(chip, full)
			}
		}
	}
}

// --- Unified Result View, Recommendation & Tables ---
func (vs *viewState) sweepResultView() {
	t, r := design.TokensOf(), vs.sweepResultUI()
	if r.loadError != nil {
		errorView(r.loadError)
		return
	}
	rec, ok := vs.findSweepRecord(r.openedID)
	if !ok {
		pick(vs.sweepsError != nil, func() { errorView(vs.sweepsError) }, func() {
			ui.Text(tr("sweep.result.not_found")).Style(s.FontSize(t.Type.Body), s.TextColor(t.Color.FgSecondary))
		})()
		return
	}
	rec.Recommendation = rec.EffectiveRecommendation()
	hasRecommend := rec.Recommendation != nil && (rec.Recommendation.Index == nil || func() bool { _, ok := rec.ItemByIndex(*rec.Recommendation.Index); return ok }())
	vStack(t.Space.Rel.Section, func() {
		sweepConfirmServicesBanner("sweep-continue-confirm-"+rec.ID, r.continueConfirmID == rec.ID && r.continuingID != rec.ID && len(r.continueConfirmServices) > 0, r.continueConfirmServices, "sweep.confirm.stop_and_continue", vs.busy || vs.activeSweepID() != "" || vs.sweepContinueBlocked(rec),
			func() { r.continueConfirmID, r.continueConfirmServices = "", nil }, func() { vs.continueSweep(rec.ID, true) })
		vs.renderSweepSummaryCard(rec)
		collapseReveal("sweep-recommend-"+rec.ID, hasRecommend, 0, func() { vs.renderSweepRecommendation(rec) })
		pick(!rec.IsCombo(), func() {
			vs.renderSweepTableSection(sweepTableSectionSpec{rec: rec, kind: sweepTableParams, icon: remixicon.SlidersHorizontal, title: tr("sweep.result.items_title"), items: rec.Items, table: &r.table})
		}, func() { vs.renderSweepComboTables(rec) })()
	}).Style(s.MinWidth(0))
}
func (vs *viewState) renderSweepSummaryCard(rec core.SweepRecord) {
	t, loc, hw := design.TokensOf(), design.ContextLocale(), rec.Hardware
	done, failed, blocked, excluded, skipped, active := sweepDetailedCounts(rec)
	total, finished := len(rec.Items), done+failed+blocked+excluded+skipped
	breakdown := trf(pick(blocked > 0 && skipped > 0, "sweep.kpi.breakdown_blocked_skipped", pick(blocked > 0, "sweep.kpi.breakdown_blocked", pick(skipped > 0, "sweep.kpi.breakdown_skipped", "sweep.kpi.breakdown"))), "failed", failed, "blocked", blocked, "excluded", excluded, "skipped", skipped)
	dupVer := !rec.IsCombo() && strings.TrimSpace(hw.EngineVersion) != "" && strings.Contains(strings.ToLower(rec.Base.Engine), strings.ToLower(strings.TrimSpace(hw.EngineVersion)))
	hw.EngineVersion = pick(dupVer, "", hw.EngineVersion)
	hwParts := sweepMachineHardwareParts(loc, hw)
	machineHW, fullParts := cmp.Or(strings.Join(hwParts, " · "), "—"), slices.Clone(hwParts)
	for _, name := range pick(dupVer, nil, slices.Sorted(maps.Keys(rec.Hardware.EngineVersions))) {
		if v, n := strings.TrimSpace(rec.Hardware.EngineVersions[name]), strings.TrimSpace(name); v != "" {
			fullParts = append(fullParts, pick(n == "", v, pick(strings.Contains(strings.ToLower(n), strings.ToLower(v)), n, n+" "+v)))
		}
	}
	fullHW := cmp.Or(strings.Join(fullParts, " · "), "—")
	vStack(t.Space.Rel.Group, func() {
		vStack(t.Space.Rel.Atomic, func() {
			hWrap(t.Space.Rel.Tight, func() {
				ui.Text(trf("sweep.result.summary_title", "id", sweepShortID(rec.ID))).Style(scFont(t.Type.Body, 600, t.Color.FgPrimary, true), s.SingleLine(true))
				sweepDoIf(!rec.IsCombo() && strings.TrimSpace(rec.Base.Engine) != "", func() { vs.enginePill(rec.Base.Engine) })
				sweepBadgeIf(strings.TrimSpace(rec.Bundle) != "", trf("sweep.bundle.summary", "bundle", rec.Bundle), design.StateNeutral, badgeOutline)
				sweepBadgeIf(rec.SmokeEnabled, trf("sweep.smoke.summary_badge", "threshold", formatSweepSmokeThresholdPct(rec)), design.StateInfo, badgeOutline)
				sweepBadgeIf(rec.ReasoningMode != "", trf("dashboard.exec.thinking_badge", "state", reasoningModeSummaryLabelFor(rec.ReasoningMode)), pick(core.NormalizeReasoningMode(rec.ReasoningMode) == core.ReasoningModeOn, design.StateInfo, design.StateNeutral), badgeSoft)
				sweepBadgeIf(vs.sweepResultUI().staleIDs[rec.ID], tr("sweep.result.stale"), design.StateWarning, badgeSoft)
			})
			hRow(t.Space.Rel.Atomic, func() {
				renderBrandHardwareIcon(fullHW+" "+machineHW, 14, remixicon.Cpu, t.Color.FgTertiary)
				reportTruncatedTooltip(captionNum(machineHW).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true)).Selectable(), machineHW, fullHW, t.Type.Caption, 400)
			}).Style(s.MinWidth(0))
		}).Style(s.MinWidth(0))
		kpiStrip([]kpiStripItem{
			{Icon: remixicon.CircleCheck, Label: tr("sweep.kpi.progress"), Value: fmt.Sprintf("%d / %d", done, total), Sub: breakdown},
			{Icon: remixicon.Gauge, Label: tr("sweep.kpi.speed_floor"), Value: "≥ " + reportDecimal(rec.SpeedFloorTPS), Unit: "tok/s", Sub: sweepSpeedTitleFor(core.SweepDisplayMetric(rec))},
			{Icon: remixicon.Clock, Label: tr("sweep.kpi.elapsed"), Value: sweepElapsedTextFor(loc, rec, time.Now), Sub: sweepStateLabelFor(rec.State)},
		})
		collapseReveal("sweep-summary-progress-"+rec.ID, rec.State == core.SweepStateRunning && total > 0, 0, func() {
			progLabel := trf("sweep.result.progress", "finished", finished, "total", total, "remaining", active)
			design.ApplyMaterial(ui.Column().Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.NestedX, t.Card.PaddingX)), design.MaterialCard).Children(func() {
				hRow(t.Space.Rel.Tight, func() {
					design.DotMatrix(design.DotMatrixOptions{Key: "sweep-progress-helix-" + rec.ID, Pattern: dots.PatternHelix, Lattice: dots.LatticeRounded, Size: 16, Grid: 5, Color: t.State.ForKind(design.StateActive), Decorative: true})
					prettyText(progLabel).Style(scFont(t.Type.Caption, 400, t.Color.FgSecondary, true), s.Grow(1), s.MinWidth(0))
					ui.Row().Style(s.MinWidth(tabularSampleWidth("100%", t.Type.Caption, 700)), s.NoShrink(true), s.Justify(s.End)).Children(func() {
						ui.Textf("%d%%", finished*100/total).Style(scFont(t.Type.Caption, s.Bold, t.State.ForKind(design.StateActive), true), s.SingleLine(true))
					})
				})
				progressBar(float64(finished)/float64(total), progLabel)
			})
		})
	}).Style(s.MinWidth(0))
}
func (vs *viewState) focusSweepItem(rec core.SweepRecord, it core.SweepItem, save bool) {
	r := vs.sweepResultUI()
	pick(rec.IsCombo() && it.Round != 1, &r.table2, &r.table).selectedKey, r.revealItemIndex = it.Index, it.Index
	sweepDoIf(save, func() {
		r.saveItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = it.Index, sweepDefaultPresetName(rec.ID), false, ""
	})
}
func (vs *viewState) renderSweepRecommendation(rec core.SweepRecord) {
	rc := rec.Recommendation
	if rc == nil {
		return
	}
	if rc.Index == nil {
		vs.renderSweepNoQualifiedBanner(rec, rc)
		return
	}
	it, ok := rec.ItemByIndex(*rc.Index)
	if !ok {
		return
	}
	t, r, okScale, hc := design.TokensOf(), vs.sweepResultUI(), design.StateScale(design.StateSuccess), currentPreferences().HighContrast
	cardEl := ui.Column().Key("sweep-recommend-card").Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(0), s.Radius(t.Radius.Surface), s.Background(t.Color.Surface), s.BorderWidth(pick(hc, float32(1.5), t.Card.Edge)), s.BorderColor(pick(hc, okScale.Solid, okScale.Border)), s.Overflow(s.Clip))
	design.ApplyShadow(cardEl, t.Elevation.XS)
	cardEl.Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				sweepIcon(remixicon.CircleCheck, 15, semanticAccentColor(okScale)).Role(ui.RoleNone)
				ui.Text(tr("sweep.recommend.title")).Style(scFont(t.Type.Section, 600, okScale.Fg, false), s.SingleLine(true))
				smBadge(fmt.Sprintf("#%d", it.Index+1), design.StateSuccess, badgeOutline)
				sweepBadgeIf(rc.Lossy || it.Lossy, tr("sweep.result.lossy"), design.StateWarning, badgeSoft)
				sweepBadgeIf(it.NoiseStatus == tuning.NoiseNoisy, tr("sweep.result.noise_noisy"), design.StateWarning, badgeSoft)
				secondaryCaption(tr("sweep.recommend.reason." + rc.Reason))
			}).Style(s.Grow(1), s.MinWidth(200))
			design.TooltipGroup(ui.Row().Style(s.MaxWidth(s.Percent(100)), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)), func() {
				sweepDoIf(it.ReportPath != "", func() {
					tactileLabeledButton(labeledActionSecondary, remixicon.Eye, tr("common.action.view_report")).OnClick(func() { vs.openSweepReport(rec.ID, it.ReportPath); vs.notify() })
				})
				tactileLabeledButton(labeledActionSecondary, remixicon.FolderPlus, tr("sweep.action.save_preset")).OnClick(func() { vs.focusSweepItem(rec, it, true); vs.notify() })
				tactileLabeledButton(labeledActionPrimary, remixicon.Play, tr("common.action.run_with_config")).OnClick(func() { vs.openServiceParamsFromSweepItem(rec, it); vs.notify() })
			})
		}).Style(s.Padding(t.Space.Inset.NestedX, t.Card.PaddingX), s.Background(okScale.SubtleBg))
		ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(okScale.Border.Alpha(.55)))
		vStack(t.Space.Rel.Group, func() {
			hRow(t.Space.Rel.Group, func() {
				modelIconBox(vs.modelIconHint(it.Request.Model), 36, t.Radius.Control)
				vGrow(t.Space.Rel.Atomic, func() {
					reportTruncatedTooltip(ui.Text(it.Request.Model).Style(scFont(t.Type.CardTitle, 600, t.Color.FgPrimary, false), s.SingleLine(true)).TruncateMiddle(), it.Request.Model, it.Request.Model, t.Type.CardTitle, 600)
					hWrap(t.Space.Rel.Tight, func() { vs.enginePill(it.Request.Engine); renderSweepParamChipsOn(rec, it, false, false) })
				})
			}).Style(s.MinWidth(0))
			vs.renderSweepRecommendMetrics(rec, it, okScale)
			sweepDoIf(len(it.Command) > 0, func() {
				vs.renderSweepCommandBar("sweep-recommend-cmd", formatShellCommand(it.Command, strings.EqualFold(rec.Hardware.OS, "windows")), &r.recommendCmdExpanded)
			})
		}).Style(s.MinWidth(0), s.Padding(t.Card.PaddingY, t.Card.PaddingX))
	})
}
func (vs *viewState) renderSweepRecommendMetrics(rec core.SweepRecord, it core.SweepItem, okScale design.StateColorScale) {
	t, pass, metric := design.TokensOf(), summarizeSweepPassRate(it.Metrics), core.SweepDisplayMetric(rec)
	speedVal, memVal, host := formatSweepSpeed(it.Metrics, metric), formatSweepPeakMemory(it.Metrics), ui.Box().Style(s.Width(s.Fill), s.MinWidth(0))
	hostW := containerWidth(host, 0)
	stacked := compactForWidth(hostW, 540)
	metricSize := fitMetricScale([]string{pass.primary, speedVal, memVal}, t.Type.Metric, 700, max(float32(110), pick(stacked, hostW-32, (hostW-2)/3-32)))
	tipTxt := func(txt string, sz float32, w s.Weight, fg s.Color, sel bool) {
		if txt == "" {
			return
		}
		el := ui.Text(txt).Style(scFont(sz, w, fg, true), s.MinWidth(0), s.SingleLine(true))
		sweepDoIf(sel, func() { el = el.Selectable() })
		design.TooltipIfTruncated(el, txt, txt, sz, w >= 600)
	}
	cell := func(first bool, label string, body func()) {
		sweepDoIf(!first, func() { pick(stacked, cardDivider, cardVerticalDivider)() })
		ui.Column().Style(s.MinWidth(0), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), pick(stacked, s.Width(s.Fill), s.Of(s.Grow(1), s.Basis(0)))).Children(func() { tipTxt(label, t.Type.ShellLabel, 400, t.Color.FgTertiary, false); body() })
	}
	host.Children(func() {
		well := pick(stacked, func() ui.Element { return ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(0)) }, func() ui.Element { return ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Stretch), s.Gap(0)) })()
		cardInsetWell(well).Children(func() {
			cell(true, tr("common.metric.pass_rate"), func() {
				ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Wrap(true), s.Align(s.Baseline), s.Gap(t.Space.Rel.Tight)).Children(func() {
					sweepDoIf(pass.hasValue, func() {
						ui.Box().Style(s.Width(7), s.Height(7), s.Radius(t.Radius.Full), s.NoShrink(true), s.AlignSelf(s.Center), s.Background(pass.dot))
					})
					tipTxt(pass.primary, metricSize, 600, pick(pass.hasValue, t.Color.FgPrimary, t.Color.FgTertiary), true)
					tipTxt(pick(pass.counts != "", "("+pass.counts+")", ""), t.Type.Caption, 400, t.Color.FgSecondary, true)
					tipTxt(formatSweepPairedFlips(it.PairedFlips), t.Type.Caption, 400, sweepPairedFlipsColor(it.PairedFlips), true)
				})
				sweepDoIf(pass.complete, func() { miniProgressBar(pass.ratio, pass.dot, 132) })
			})
			cell(false, sweepSpeedTitleFor(metric), func() {
				tipTxt(speedVal, metricSize, s.Bold, pick(speedVal == "—", t.Color.FgTertiary, okScale.Fg), true)
				tipTxt(trf("sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS)), t.Type.ShellLabel, 400, t.Color.FgTertiary, false)
			})
			cell(false, tr("sweep.table.col.peak_memory"), func() {
				tipTxt(memVal, metricSize, 600, pick(memVal == "—", t.Color.FgTertiary, t.Color.FgPrimary), true)
			})
		})
	})
}
func (vs *viewState) renderSweepNoQualifiedBanner(rec core.SweepRecord, rc *core.SweepRecommendation) {
	t, r, warnScale := design.TokensOf(), vs.sweepResultUI(), design.StateScale(design.StateWarning)
	noticeBanner(noticeBannerOptions{
		Kind: design.StateWarning, Size: bannerCompact, Title: tr("sweep.recommend.none_title"), Message: trf("sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)),
		Details: func() {
			if len(rc.Nearest) == 0 {
				return
			}
			secondaryCaption(tr("sweep.recommend.nearest"))
			vStack(t.Space.Rel.Atomic, func() {
				for _, idx := range rc.Nearest {
					if it, ok := rec.ItemByIndex(idx); ok {
						tbl := pick(rec.IsCombo() && it.Round != 1, &r.table2, &r.table)
						sel, meta, speedTxt, pass := tbl.selectedKey != nil && tbl.selectedKey == it.Index, strings.Join(appendNonEmpty([]string{it.Request.Engine}, pick(len(it.Values) > 0, sweepItemParamSummary(rec, it), "")), " · "), formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec)), summarizeSweepPassRate(it.Metrics)
						row := ui.ButtonBase().Key(fmt.Sprintf("sweep-nearest-%d", it.Index)).Label(fmt.Sprintf("#%d · %s · %s · %s", it.Index+1, it.Request.Model, meta, speedTxt)).AccessSelected(sel).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), s.Radius(t.Radius.Control)).OnClick(func() { vs.focusSweepItem(rec, it, false); vs.notify() })
						applySweepSelectableStyle(row, sel, t.Color.BorderStrong, t.Color.BorderSubtle)
						var mdlEl, metaEl ui.Element
						row.Children(func() {
							smBadge(fmt.Sprintf("#%d", it.Index+1), pick(sel, design.StateActive, design.StateNeutral), badgeOutline)
							modelIconBox(vs.modelIconHint(it.Request.Model), 20, t.Radius.SM)
							hCenter(t.Space.Rel.Tight, func() {
								mdlEl = ui.Text(it.Request.Model).Style(scFont(t.Type.Caption, 600, pick(sel, design.StateScale(design.StateActive).Fg, t.Color.FgPrimary), false), s.MinWidth(0), s.Shrink(1), s.SingleLine(true)).TruncateMiddle()
								metaEl = captionNum("· "+meta).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
							}).Style(s.Grow(1), s.MinWidth(0))
							sweepDoIf(pass.hasValue, func() { captionNum(pass.primary).Style(s.NoShrink(true), s.SingleLine(true)) })
							ui.Text(speedTxt).Style(scFont(t.Type.Caption, s.Bold, warnScale.Fg, true), s.NoShrink(true), s.SingleLine(true))
						})
						sweepDoIf(isElementTextTruncated(mdlEl, it.Request.Model, it.Request.Model, t.Type.Caption, 600) || isElementTextTruncated(metaEl, "· "+meta, "· "+meta, t.Type.Caption, 400), func() { tip := it.Request.Model + " · " + meta; row.Description(tip); design.Tooltip(row, tip) })
					}
				}
			})
		},
	})
}
func (vs *viewState) renderSweepComboTables(rec core.SweepRecord) {
	t, r := design.TokensOf(), vs.sweepResultUI()
	var round1, round2 []core.SweepItem
	for _, it := range rec.Items {
		dst := pick(it.Round == 1, &round1, &round2)
		*dst = append(*dst, it)
	}
	if rec.CanRecommend() && rec.Combo.PromotedAt != "" {
		ranked, pos := core.RankSweepItemsBy(rec.Items, rec.SpeedFloorTPS, cmp.Or(rec.Combo.PromotedSpeedMetric, core.SweepSpeedOutput), func(it core.SweepItem) bool { return it.Round == 1 }), map[int]int{}
		for i, idx := range append(ranked.Qualified, ranked.BelowFloor...) {
			pos[idx] = i + 1
		}
		slices.SortStableFunc(round1, func(a, b core.SweepItem) int {
			pa, pb := pos[a.Index], pos[b.Index]
			return pick(pa == 0 || pb == 0, pick(pa == pb, 0, pick(pa == 0, 1, -1)), pa-pb)
		})
	}
	promoted := pick(rec.CanRecommend(), rec.Combo.Promoted, nil)
	rank := func(it core.SweepItem) int {
		return pick(it.Parent != nil && slices.Index(promoted, *it.Parent) >= 0, func() int { return slices.Index(promoted, *it.Parent) }, func() int { return len(promoted) })()
	}
	slices.SortStableFunc(round2, func(a, b core.SweepItem) int { return rank(a) - rank(b) })
	vs.renderSweepTableSection(sweepTableSectionSpec{rec: rec, kind: sweepTableRound1, icon: remixicon.Layers, title: tr("sweep.combo.round1_title"), items: round1, promoted: promoted, table: &r.table})
	collapseReveal("sweep-combo-r2-pending-"+rec.ID, rec.CanRecommend() && len(round2) == 0 && rec.Combo.PromotedAt == "" && rec.State == core.SweepStateRunning, 0, func() {
		design.ApplyMaterial(ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(func() {
			sweepIcon(remixicon.Clock, 14, t.Color.FgSecondary)
			secondaryCaption(tr("sweep.combo.round2_pending"))
		})
	})
	collapseReveal("sweep-combo-r2-table-"+rec.ID, len(round2) > 0, 0, func() {
		vs.renderSweepTableSection(sweepTableSectionSpec{rec: rec, kind: sweepTableRound2, icon: remixicon.SlidersHorizontal, title: tr("sweep.combo.round2_title"), items: round2, table: &r.table2})
	})
}

// --- Sweep Item Detail & Panels ---
func sweepDetailSurface() s.Attr {
	t := design.TokensOf()
	return s.Of(s.Radius(t.Radius.Control), s.Background(t.Color.Surface), pick(currentPreferences().HighContrast, s.Of(s.BorderWidth(1), s.BorderColor(t.Color.BorderStrong)), s.Of()))
}
func (vs *viewState) renderSweepCommandBar(key, cmdLine string, collapsible *bool) {
	t, copyBtn := design.TokensOf(), func() ui.Element {
		return cardGhostIconButton(remixicon.Copy, tr("services.params.cmd_copy")).OnClick(func() { vs.copyUsageText(cmdLine); vs.notify() })
	}
	if collapsible != nil {
		open := *collapsible
		cardInsetWell(ui.Column().Key(key).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(0), s.Overflow(s.Clip))).Style(s.Radius(t.Radius.Control)).Children(func() {
			hRow(t.Space.Rel.Tight, func() {
				sweepIcon(remixicon.Code, 13, t.Color.FgTertiary).Role(ui.RoleNone)
				design.TooltipIfTruncated(captionNum(cmdLine).Style(s.SingleLine(true), s.Grow(1), s.MinWidth(0)), cmdLine, cmdLine, t.Type.Caption, false)
				design.TooltipGroup(ui.Row().Style(s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)), func() {
					cardGhostIconButton(pick(open, remixicon.ChevronUp, remixicon.ChevronDown), tr(pick(open, "sweep.action.hide_command", "sweep.action.show_command"))).Expanded(open).OnClick(func() { *collapsible = !open; vs.notify() })
					copyBtn()
				})
			}).Style(s.MinWidth(0), s.PaddingY(t.Space.Inset.ControlY), s.PaddingStart(t.Space.Inset.NestedX), s.PaddingEnd(t.Space.Inset.ControlY))
			collapseReveal(key+"-full", open, 0, func() {
				cardDivider()
				ui.Box().Style(s.Width(s.Fill), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), s.Background(t.Color.Surface)).Children(func() { ui.Text(cmdLine).Style(scFont(t.Type.Caption, 400, t.Color.FgPrimary, true)).Selectable() })
			})
		})
		return
	}
	ui.Row().Key(key).Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Start), s.Gap(t.Space.Rel.Tight), s.PaddingY(t.Space.Inset.NestedY), s.PaddingStart(t.Space.Inset.NestedX), s.PaddingEnd(t.Space.Inset.NestedY), sweepDetailSurface()).Children(func() {
		sweepIcon(remixicon.Code, 14, t.Color.FgSecondary).Role(ui.RoleNone)
		ui.Text(cmdLine).Style(scFont(t.Type.Caption, 400, t.Color.FgPrimary, true), s.Grow(1), s.MinWidth(0)).Selectable()
		copyBtn().Style(s.NoShrink(true))
	})
}
func renderSweepDetailLogPanel(key, title, body string) {
	if body = strings.TrimSpace(body); body == "" {
		return
	}
	t := design.TokensOf()
	ui.Column().Key(key).Style(s.Width(s.Fill), s.MinWidth(0), s.Overflow(s.Clip), sweepDetailSurface()).Children(func() {
		sweepDoIf(title != "", func() {
			hCenter(t.Space.Rel.Tight, func() {
				sweepIcon(remixicon.Code, 12, t.Color.FgTertiary).Role(ui.RoleNone)
				ui.Text(title).Style(scFont(t.Type.ShellLabel, 500, t.Color.FgSecondary, false), s.SingleLine(true))
			}).Style(s.Width(s.Fill), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))
			cardDivider()
		})
		host := ui.Column().Key("sweep-log-scroll-host-"+key).Style(s.Width(s.Fill), s.MaxHeight(180))
		attachSweepScroll(host, "log-"+key, t.Color.Surface, false, []s.Attr{s.Width(s.Fill), s.MaxHeight(180)}, func() {
			ui.Box().Style(s.Width(s.Fill), s.PaddingY(t.Space.Inset.NestedY), s.PaddingStart(t.Space.Inset.NestedX), s.PaddingEnd(max(t.Space.Inset.NestedX, scrollbarGutter))).Children(func() {
				ui.Text(body).Style(s.Font("monospace"), s.FontSize(currentTheme().Rem(0.86)), s.LineHeight(1.5), s.TextColor(t.Color.FgPrimary)).Selectable()
			})
		})
	})
}
func (vs *viewState) renderSweepItemDetail(rec core.SweepRecord, item core.SweepItem, r *sweepResultState, table *pageTableState, layout sweepTableLayout) {
	t, leftPad := design.TokensOf(), pick(layout.compact, layout.padX, layout.padX+layout.idxW+layout.colGap)
	detailEl := ui.Column().Key(fmt.Sprintf("sweep-detail-%s-%d", rec.ID, item.Index)).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(0), s.Background(t.Color.Sunken), sizeHeightTransition())
	detailEl.Children(func() {
		ui.Box().Style(s.Width(s.Fill), s.PaddingStart(leftPad), s.PaddingEnd(layout.padX)).Children(func() { cardDivider() })
		ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Tight), s.PaddingTop(t.Space.Inset.NestedY), s.PaddingBottom(t.Space.Inset.NestedX), s.PaddingStart(leftPad), s.PaddingEnd(layout.padX)).Children(func() {
			vs.renderSweepDetailHeader(rec, item, r)
			errorLogTail := ""
			if (item.Status == core.SweepItemFailed || item.Status == core.SweepItemSmokeBlocked) && item.Error != nil {
				head, extra, detail, tail := resolveErrorBannerParts(item.Error)
				danger := t.State.ForKind(design.StateDanger)
				sweepDoIf(head != "", func() { prettyText(head).Style(scFont(t.Type.Caption, 500, danger, false)) })
				for _, line := range extra {
					prettyText(line).Style(s.FontSize(t.Type.Caption), s.TextColor(danger))
				}
				if strings.Contains(detail, "\n") {
					renderSweepDetailLogPanel(fmt.Sprintf("sweep-detail-err-%d", item.Index), "", detail)
				} else if trimmed := strings.TrimSpace(detail); trimmed != "" {
					ui.Text(trimmed).Style(s.FontSize(t.Type.Caption), s.LineHeight(1.45), s.TextColor(t.Color.FgPrimary)).Selectable()
				}
				errorLogTail = tail
			}
			hasCmd, hasLog, cmdOpen, logOpen := len(item.Command) > 0, len(item.LogTail) > 0, r.expandedCmd[item.Index], r.expandedLog[item.Index]
			collapseReveal(fmt.Sprintf("sweep-cmd-wrap-%d", item.Index), hasCmd && cmdOpen, 0, func() {
				vs.renderSweepCommandBar(fmt.Sprintf("sweep-cmd-%d", item.Index), formatShellCommand(item.Command, strings.EqualFold(rec.Hardware.OS, "windows")), nil)
			})
			collapseReveal(fmt.Sprintf("sweep-log-wrap-%d", item.Index), (hasLog && logOpen) || errorLogTail != "", 0, func() {
				renderSweepDetailLogPanel(fmt.Sprintf("sweep-log-%d", item.Index), pick(hasLog && logOpen, "", tr("services.exited.log_tail")), pick(hasLog && logOpen, strings.Join(item.LogTail, "\n"), errorLogTail))
			})
			collapseReveal(fmt.Sprintf("sweep-save-wrap-%d", item.Index), r.saveItemIndex == item.Index, 0, func() { vs.renderSweepSavePresetForm(rec, item, r) })
		})
	})
	sweepDoIf(r.revealItemIndex == item.Index, func() {
		detailEl.ScrollIntoView(ui.ScrollIntoViewOptions{Animation: &ui.Smooth})
		sweepDoIf(r.saveItemIndex == item.Index && r.saveInputFocus.Valid(), func() { r.saveInputFocus.Focus() })
		sweepDoIf(r.saveItemIndex != item.Index && table != nil, func() { table.Focus() })
		r.revealItemIndex = -1
	})
}
func (vs *viewState) renderSweepDetailHeader(rec core.SweepRecord, item core.SweepItem, r *sweepResultState) {
	t, facts := design.TokensOf(), []factGridItem(nil)
	addFact := func(ok bool, f factGridItem) { sweepDoIf(ok, func() { facts = append(facts, f) }) }
	d, hasDur := sweepTimeRangeDuration(item.StartedAt, item.FinishedAt)
	flips, smoke, reason := formatSweepPairedFlips(item.PairedFlips), sweepSmokeSummaryText(rec, item), pick(item.Status == core.SweepItemExcluded, sweepExcludeSummary(item), "")
	addFact(item.Request.ContextSize > 0, factGridItem{Label: tr("sweep.axis.context_size"), Value: formatContextTokens(item.Request.ContextSize), Monospace: true})
	addFact(hasDur, factGridItem{Label: tr("common.duration"), Value: formatDurationFor(design.ContextLocale(), d), Monospace: true})
	addFact(flips != "", factGridItem{Label: tr("sweep.result.paired_flips"), ValueNode: func() {
		ui.Text(flips).Style(scFont(t.Type.Body, 500, sweepPairedFlipsColor(item.PairedFlips), true)).Selectable()
	}})
	addFact(smoke != "", factGridItem{Label: tr("sweep.smoke.label"), Value: smoke, FullWidth: len(facts) == 0})
	addFact(reason != "", factGridItem{Label: sweepItemStatusLabelFor(item.Status), Value: reason, FullWidth: true})
	addFact(len(facts) == 0, factGridItem{Label: tr("common.status"), Value: sweepItemStatusLabelFor(item.Status)})
	hasCmd, hasLog, hasRep, hasSmoke, canSave := len(item.Command) > 0, len(item.LogTail) > 0, item.ReportPath != "", item.SmokeReportPath != "", item.Status == core.SweepItemDone
	cmdOpen, logOpen, saveOpen := r.expandedCmd[item.Index], r.expandedLog[item.Index], r.saveItemIndex == item.Index
	ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Wrap(true), s.Align(s.Start), s.Gap(t.Space.Rel.Group)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(220), s.Gap(t.Space.Rel.Tight)).Children(func() {
			factGrid(facts, factGridOptions{MaxCols: 3, MinColWidth: 140})
			if blocked := item.Status == core.SweepItemSmokeBlocked; len(sweepStatusWarningFlags(rec, item)) > 0 || blocked {
				hWrapCenter(t.Space.Rel.Atomic, func() {
					sweepBadgeIf(blocked, sweepItemStatusLabelFor(item.Status), design.StateWarning, badgeDot)
					sweepBadgeIf(item.Exclusivity == core.ExclusivityExternal, tr("sweep.result.interfered"), design.StateWarning, badgeSoft)
					renderSweepTuningBadges(item)
					unranked := core.SweepUnranked(item, core.SweepDisplayMetric(rec))
					sweepBadgeIf(unranked, tr("sweep.result.unranked"), design.StateNeutral, badgeOutline)
					sweepBadgeIf(!unranked && sweepBelowFloor(rec, item), tr("sweep.result.below_floor"), design.StateWarning, badgeOutline)
				})
			}
		})
		if !(hasCmd || hasLog || hasRep || hasSmoke || canSave) {
			return
		}
		actLbl, sc := func(base string) string { return fmt.Sprintf("%s · #%d", base, item.Index+1) }, design.StateScale(design.StateActive)
		toggleBtn := func(show bool, icon func() *ui.SVG, open bool, hk, sk string, m map[int]bool) {
			sweepDoIf(show, func() {
				tip := tr(pick(open, hk, sk))
				btn := pick(open, func() ui.Element {
					return cardSquareIconButtonR(icon, tip, cardSquareButtonStyle{size: squareIconButtonSize(), rad: t.Radius.SM, iconSize: 14, bg: sc.SubtleBg, hoverBg: sc.SubtleBg.Mix(t.Color.SurfaceHover, .35), pressedBg: sc.SubtleBg.Mix(t.Color.SurfacePressed, .5), border: sc.Border, hoverBorder: sc.Solid, pressedBorder: sc.Solid, fg: sc.Fg, hoverFg: sc.Fg})
				}, func() ui.Element { return outlineIconButton(icon, tip) })()
				btn.Label(actLbl(tip)).Expanded(open).OnClick(func() { m[item.Index] = !open; vs.notify() })
			})
		}
		design.TooltipGroup(ui.Row().Style(s.NoShrink(true), s.MaxWidth(s.Percent(100)), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)), func() {
			toggleBtn(hasCmd, remixicon.Code, cmdOpen, "sweep.action.hide_command", "sweep.action.show_command", r.expandedCmd)
			toggleBtn(hasLog, remixicon.FileText, logOpen, "sweep.action.hide_log", "sweep.action.show_log", r.expandedLog)
			var overflow []moreMenuItem
			sweepDoIf(hasRep && hasSmoke, func() {
				overflow = append(overflow, moreMenuItem{Label: tr("sweep.action.view_smoke_report"), Icon: remixicon.Eye, OnClick: func() { vs.openSweepReport(rec.ID, item.SmokeReportPath) }})
			})
			sweepDoIf(canSave, func() {
				overflow = append(overflow, moreMenuItem{Label: tr("sweep.action.save_preset"), Icon: remixicon.FolderPlus, OnClick: func() {
					pick(saveOpen, func() { r.saveItemIndex = -1 }, func() { vs.focusSweepItem(rec, item, true) })()
				}})
			})
			sweepDoIf(len(overflow) > 0, func() {
				moreMenuButton(moreMenuOptions{ID: fmt.Sprintf("sweep-detail-more-%s-%d", rec.ID, item.Index), Items: overflow})
			})
			sweepDoIf(hasRep || hasSmoke, func() {
				lbl, path := tr(pick(hasRep, "common.action.view_report", "sweep.action.view_smoke_report")), pick(hasRep, item.ReportPath, item.SmokeReportPath)
				sizedIconLabelButton(design.ButtonPrimary, design.SizeSM, buttonIconLeading, remixicon.Eye, lbl).Label(actLbl(lbl)).OnClick(func() { vs.openSweepReport(rec.ID, path); vs.notify() })
			})
		})
	})
}
func (vs *viewState) renderSweepSavePresetForm(rec core.SweepRecord, item core.SweepItem, r *sweepResultState) {
	t := design.TokensOf()
	ui.Column().Key(fmt.Sprintf("sweep-save-preset-%d", item.Index)).Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), sweepDetailSurface()).Children(func() {
		draftSig := bindSignal(&r.saveNameDraft, false, func(string) {
			sweepDoIf(r.saveConfirmOverwrite || r.saveError != "", func() { r.saveConfirmOverwrite, r.saveError = false, ""; vs.notify() })
		})
		validatedField(validatedFieldOptions{Label: tr("common.preset_name"), Error: r.saveError, Input: func() {
			studioTextBox(&r.saveNameDraft, design.TextBoxOptions{Placeholder: sweepDefaultPresetName(rec.ID)}).Style(s.Width(s.Fill)).Ref(&r.saveInputFocus)
		}})
		needsOverwrite := func() bool {
			trm := strings.TrimSpace(draftSig.Get())
			return trm != "" && r.saveConfirmOverwrite && vs.sweepPresetExists(rec.NodeID, item.Request.Model, item.Request.Engine, trm)
		}
		ui.DynamicOn(needsOverwrite, func(show bool) {
			collapseReveal(fmt.Sprintf("sweep-save-overwrite-%d", item.Index), show, 0, func() {
				ui.Dynamic(func() {
					noticeBanner(noticeBannerOptions{Key: fmt.Sprintf("sweep-save-overwrite-%d-notice", item.Index), Kind: design.StateWarning, Size: bannerCompact, Message: trf("sweep.preset.overwrite_prompt", "name", strings.TrimSpace(draftSig.Get())), NoTransition: true})
				})
			})
		})
		ui.Dynamic(func() {
			trm, confirm := strings.TrimSpace(draftSig.Get()), needsOverwrite()
			dialogActionsRow(func() {
				outlineButton(tr("common.cancel")).OnClick(func() { r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = -1, false, ""; vs.notify() })
				morphingLabelButton(fmt.Sprintf("sweep-save-btn-%d", item.Index), design.ButtonPrimary, design.SizeMD, tr(pick(confirm, "sweep.preset.confirm_overwrite", "sweep.preset.save_button"))).Disabled(trm == "").OnClick(func() {
					saved, needConfirm, errMsg := vs.saveSweepItemAsPreset(rec, item, r.saveNameDraft, r.saveConfirmOverwrite)
					r.saveItemIndex, r.saveConfirmOverwrite, r.saveError = pick(saved, -1, r.saveItemIndex), pick(saved, false, needConfirm), pick(saved || needConfirm, "", errMsg)
					vs.notify()
				})
			})
		})
	})
}
