package pages

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func sweepStateKind(state string) stateKind {
	switch state {
	case core.SweepStateRunning:
		return stateActive
	case core.SweepStateCompleted:
		return stateSuccess
	case core.SweepStateInterrupted:
		return stateWarning
	default:
		return stateNeutral
	}
}

func sweepItemStateKind(status string) stateKind {
	switch status {
	case core.SweepItemRunning:
		return stateActive
	case core.SweepItemDone:
		return stateSuccess
	case core.SweepItemFailed:
		return stateDanger
	case core.SweepItemExcluded, core.SweepItemSkipped:
		return stateWarning
	default:
		return stateNeutral
	}
}

func sweepStateLabelFor(c *ui.Context, state string) string {
	return l10n.T(contextLocale(c), "sweep.state."+state)
}

func sweepItemStatusLabelFor(c *ui.Context, status string) string {
	return l10n.T(contextLocale(c), "sweep.item.status."+status)
}

func sweepIsRecommendedItem(rec core.SweepRecord, index int) bool {
	return rec.CanRecommend() && rec.Recommendation != nil && rec.Recommendation.Index != nil && *rec.Recommendation.Index == index
}

func sweepBelowFloor(rec core.SweepRecord, it core.SweepItem) bool {
	speed := core.SweepSpeedTPS(it.Metrics, core.SweepDisplayMetric(rec))
	return it.Status == core.SweepItemDone && speed != nil && *speed < rec.SpeedFloorTPS
}

func formatSweepEngineVersion(name, version string) string {
	name, version = strings.TrimSpace(name), strings.TrimSpace(version)
	if version == "" || (name != "" && strings.Contains(strings.ToLower(name), strings.ToLower(version))) {
		return name
	}
	if name == "" {
		return version
	}
	return name + " " + version
}

func sweepMachineHardwareParts(loc string, hw core.SweepHardware) []string {
	var parts []string
	if obj, err := parseDeviceSnapshot(hw.Hardware); err == nil && len(obj) > 0 {
		if nested := obj.object("hardware"); len(nested) > 0 {
			obj = nested
		}
		if obj["cpu_model"] != nil {
			parts = appendNonEmpty(parts, strings.TrimSpace(fmt.Sprint(obj["cpu_model"])))
		}
		for _, item := range obj.object("gpu").list("devices") {
			g := deviceItem(item)
			name := pick(g["name"] != nil, strings.TrimSpace(fmt.Sprint(g["name"])), "")
			vram := ""
			if b, ok := sweepDeviceBytes(g["memory_total_bytes"]); ok && b > 0 {
				vram = formatGiB(b) + " GiB"
			}
			switch {
			case name != "" && vram != "":
				parts = append(parts, fmt.Sprintf("%s (%s)", name, vram))
			case name != "":
				parts = append(parts, name)
			case vram != "":
				parts = append(parts, l10n.Tf(loc, "sweep.hw.vram", "gib", vram))
			}
		}
		if mem, ok := sweepDeviceBytes(obj["memory_total_bytes"]); ok && mem > 0 {
			parts = append(parts, l10n.Tf(loc, "sweep.hw.ram", "gib", formatGiB(mem)))
		}
		if obj.flag("apple_silicon") {
			parts = append(parts, l10n.T(loc, "sweep.hw.apple_silicon"))
		}
	}
	if hw.OS != "" || hw.Arch != "" {
		parts = append(parts, strings.Trim(hw.OS+"/"+hw.Arch, "/"))
	}
	if v := strings.TrimSpace(hw.EngineVersion); v != "" {
		parts = append(parts, l10n.Tf(loc, "sweep.hw.engine_version", "version", v))
	}
	return parts
}

func sweepMachineHardwareSummaryFor(loc string, hw core.SweepHardware) string {
	return cmp.Or(strings.Join(sweepMachineHardwareParts(loc, hw), " · "), "—")
}

func sweepMachineHardwareSummaryForRecord(loc string, rec core.SweepRecord) string {
	hw := rec.Hardware
	if !rec.IsCombo() && strings.TrimSpace(hw.EngineVersion) != "" &&
		strings.Contains(strings.ToLower(rec.Base.Engine), strings.ToLower(strings.TrimSpace(hw.EngineVersion))) {
		hw.EngineVersion = ""
	}
	return sweepMachineHardwareSummaryFor(loc, hw)
}

func sweepHardwareSummary(hw core.SweepHardware) string {
	return sweepHardwareSummaryFor(l10n.CurrentLocale(), hw)
}

func sweepHardwareSummaryFor(loc string, hw core.SweepHardware) string {
	parts := sweepMachineHardwareParts(loc, hw)
	for _, name := range slices.Sorted(maps.Keys(hw.EngineVersions)) {
		if v := strings.TrimSpace(hw.EngineVersions[name]); v != "" {
			parts = append(parts, formatSweepEngineVersion(name, v))
		}
	}
	return cmp.Or(strings.Join(parts, " · "), "—")
}

func sweepDeviceBytes(raw any) (int64, bool) {
	switch v := raw.(type) {
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case fmt.Stringer:
		var n int64
		if _, err := fmt.Sscan(v.String(), &n); err == nil {
			return n, true
		}
	}
	return 0, false
}

type sweepPassRateDisplay struct {
	hasValue, complete bool
	primary, counts    string
	ratio              float64
	dot                ui.Color
}

func summarizeSweepPassRate(c *ui.Context, m *core.ReportCompareMetrics) sweepPassRateDisplay {
	t := tokens(c)
	out := sweepPassRateDisplay{primary: "—", dot: t.Color.BorderStrong}
	if m == nil || (m.Passed == nil && m.Valid == nil) {
		return out
	}
	out.hasValue = true
	if m.QualityComplete != nil && *m.QualityComplete && m.Passed != nil && m.Valid != nil && *m.Valid > 0 {
		ratio := float64(*m.Passed) / float64(*m.Valid)
		out.complete, out.ratio = true, max(0, min(1, ratio))
		out.primary, out.counts = fmt.Sprintf("%.1f%%", ratio*100), fmt.Sprintf("%d/%d", *m.Passed, *m.Valid)
		out.dot = pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid)
		return out
	}
	out.primary, out.dot = reportNumber(m.Passed)+" / "+reportNumber(m.Valid), t.Color.Active.Solid
	return out
}

type sweepParamPair struct {
	label, value string
}

func sweepParamPairsFor(c *ui.Context, rec core.SweepRecord, it core.SweepItem) []sweepParamPair {
	if len(it.Values) == 0 {
		return nil
	}
	var pairs []sweepParamPair
	for _, field := range core.SweepAxesForFamily(cmp.Or(it.Family, rec.Family)) {
		if v, ok := it.Values[field]; ok {
			pairs = append(pairs, sweepParamPair{sweepAxisLabelFor(c, field), sweepValueSummaryFor(c, field, v)})
		}
	}
	return pairs
}

func renderSweepParamChips(c *ui.Context, rec core.SweepRecord, it core.SweepItem, muted bool) {
	renderSweepParamChipsOn(c, rec, it, muted, false)
}

func renderSweepParamChipsOn(c *ui.Context, rec core.SweepRecord, it core.SweepItem, muted, onTinted bool) {
	t := tokens(c)
	pairs := sweepParamPairsFor(c, rec, it)
	if len(pairs) == 0 {
		if rec.IsCombo() {
			smBadge(c, tr(c, "sweep.combo.default_params"), stateNeutral, badgeOutline)
		}
		return
	}
	valFg := pick(muted, t.Color.FgTertiary, t.Color.FgPrimary)
	chipBg := pick(onTinted, t.Color.Surface, t.Color.Sunken)
	chipSz := c.Theme().Rem(.84)
	for _, pair := range pairs {
		fullText := pair.label + " " + pair.value
		chip := ui.Row(c).Shrink(0).MaxWidthPercent(100).MinWidth(0).AlignSelf(ui.Center).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
			Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).Radius(t.Radius.SM).Background(chipBg).Border(1, t.Color.BorderSubtle).Label(fullText)
		var lblEl, valEl ui.Element
		chip.Children(func() {
			lblEl = ui.Text(c, pair.label).FontSize(chipSz).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine().TruncateMiddle()
			valEl = ui.Text(c, pair.value).FontWeight(600).FontSize(chipSz).FontFeatures("tnum").TextColor(valFg).MinWidth(0).SingleLine().TruncateMiddle()
		})
		if isElementTextTruncated(c, lblEl, pair.label, pair.label, chipSz, 400) ||
			isElementTextTruncated(c, valEl, pair.value, pair.value, chipSz, 600) {
			chip.Description(fullText)
			studioTooltip(c, chip, fullText)
		}
	}
}

func (s *viewState) sweepResultView(c *ui.Context) {
	t, r := tokens(c), s.sweepResultUI()
	if r.loadError != nil {
		errorView(c, r.loadError)
		return
	}
	rec, ok := s.findSweepRecord(r.openedID)
	if !ok {
		if s.sweepsError != nil {
			errorView(c, s.sweepsError)
			return
		}
		ui.Text(c, tr(c, "sweep.result.not_found")).FontSize(t.Type.Body).TextColor(t.Color.FgSecondary)
		return
	}

	showContinueConfirm := r.continueConfirmID == rec.ID && r.continuingID != rec.ID && len(r.continueConfirmServices) > 0
	rec.Recommendation = rec.EffectiveRecommendation()
	hasRecommend := rec.Recommendation != nil
	if hasRecommend && rec.Recommendation.Index != nil {
		_, hasRecommend = rec.ItemByIndex(*rec.Recommendation.Index)
	}
	vStack(c.Key("sweep-result-"+rec.ID), t.Space.Rel.Section, func() {
		collapseReveal(c, "sweep-continue-confirm-"+rec.ID, showContinueConfirm, 0, func() {
			noticeBanner(c, noticeBannerOptions{
				Key: "sweep-continue-confirm-notice-" + rec.ID, Kind: stateWarning, Size: bannerCompact, NoTransition: true,
				Message: trf(c, "sweep.confirm.services", "services", strings.Join(r.continueConfirmServices, ", ")),
				Actions: func() {
					outlineButton(c, tr(c, "common.cancel")).OnClick(func() { r.continueConfirmID, r.continueConfirmServices = "", nil })
					primaryButton(c, tr(c, "sweep.confirm.stop_and_continue")).
						Disabled(s.busy || s.activeSweepID() != "" || s.sweepContinueBlocked(rec)).
						OnClick(func() { s.continueSweep(rec.ID, true) })
				},
			})
		})
		s.renderSweepSummaryCard(c, rec)
		collapseReveal(c, "sweep-recommend-"+rec.ID, hasRecommend, 0, func() { s.renderSweepRecommendation(c, rec) })
		if rec.IsCombo() {
			s.renderSweepComboTables(c, rec)
			return
		}
		s.renderSweepItemsTable(c, rec)
	}).MinWidth(0)
}

func (s *viewState) renderSweepSummaryCard(c *ui.Context, rec core.SweepRecord) {
	t, loc := tokens(c), contextLocale(c)
	done, failed, excluded, skipped, active := sweepProgressCounts(rec)
	total, finished := len(rec.Items), done+failed+excluded+skipped
	breakdown := trf(c, "sweep.kpi.breakdown", "failed", failed, "excluded", excluded)
	if skipped > 0 {
		breakdown = trf(c, "sweep.kpi.breakdown_skipped", "failed", failed, "excluded", excluded, "skipped", skipped)
	}
	machineHW := sweepMachineHardwareSummaryForRecord(loc, rec)
	fullHW := sweepHardwareSummaryFor(loc, rec.Hardware)
	if !rec.IsCombo() && strings.TrimSpace(rec.Hardware.EngineVersion) != "" &&
		strings.Contains(strings.ToLower(rec.Base.Engine), strings.ToLower(strings.TrimSpace(rec.Hardware.EngineVersion))) {
		fullHW = machineHW
	}

	vStack(c.Key("sweep-summary-"+rec.ID), t.Space.Rel.Group, func() {
		vStack(c, t.Space.Rel.Atomic, func() {
			hWrap(c, t.Space.Rel.Tight, func() {
				ui.Text(c, trf(c, "sweep.result.summary_title", "id", sweepShortID(rec.ID))).
					FontWeight(600).FontSize(t.Type.Body).FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
				if !rec.IsCombo() && strings.TrimSpace(rec.Base.Engine) != "" {
					s.enginePill(c, rec.Base.Engine)
				}
				if strings.TrimSpace(rec.Bundle) != "" {
					smBadge(c, trf(c, "sweep.bundle.summary", "bundle", rec.Bundle), stateNeutral, badgeOutline)
				}
				if rec.ReasoningMode != "" {
					thinkKind := pick(core.NormalizeReasoningMode(rec.ReasoningMode) == core.ReasoningModeOn, stateInfo, stateNeutral)
					smBadge(c, trf(c, "dashboard.exec.thinking_badge", "state", reasoningModeSummaryLabelFor(c, rec.ReasoningMode)), thinkKind, badgeSoft)
				}
				if s.sweepResultUI().staleIDs[rec.ID] {
					smBadge(c, tr(c, "sweep.result.stale"), stateWarning, badgeSoft)
				}
			})
			hRow(c, t.Space.Rel.Atomic, func() {
				renderBrandHardwareIcon(c, fullHW+" "+machineHW, 14, remixicon.Cpu, t.Color.FgTertiary)
				hwEl := captionNum(c, machineHW).Grow(1).MinWidth(0).SingleLine().Selectable()
				reportTruncatedTooltip(c, hwEl, machineHW, fullHW, t.Type.Caption, 400)
			}).MinWidth(0)
		}).MinWidth(0)

		kpiStrip(c, []kpiStripItem{
			{Icon: remixicon.CircleCheck, Label: tr(c, "sweep.kpi.progress"), Value: fmt.Sprintf("%d / %d", done, total), Sub: breakdown},
			{Icon: remixicon.Gauge, Label: tr(c, "sweep.kpi.speed_floor"), Value: "≥ " + reportDecimal(rec.SpeedFloorTPS), Unit: "tok/s", Sub: sweepSpeedTitleFor(c, core.SweepDisplayMetric(rec))},
			{Icon: remixicon.Clock, Label: tr(c, "sweep.kpi.elapsed"), Value: sweepElapsedTextFor(loc, rec, time.Now), Sub: sweepStateLabelFor(c, rec.State)},
		})

		collapseReveal(c, "sweep-summary-progress-"+rec.ID, rec.State == core.SweepStateRunning && total > 0, 0, func() {
			pct := finished * 100 / total
			progLabel := trf(c, "sweep.result.progress", "finished", finished, "total", total, "remaining", active)
			applyMaterial(c, ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedX, t.Card.PaddingX), materialCard).Children(func() {
				hRow(c, t.Space.Rel.Tight, func() {
					dotMatrix(c, dotMatrixOptions{
						Key: "sweep-progress-helix-" + rec.ID, Pattern: dots.PatternHelix, Lattice: dots.LatticeRounded,
						Size: 16, Grid: 5, Color: stateColor(c, stateActive), Decorative: true,
					})
					prettyText(c, progLabel).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).Grow(1).MinWidth(0)
					ui.Row(c).MinWidth(tabularSampleWidth(c, "100%", t.Type.Caption, 700)).Shrink(0).Justify(ui.End).Children(func() {
						ui.Text(c, fmt.Sprintf("%d%%", pct)).Bold().FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(stateColor(c, stateActive)).SingleLine()
					})
				})
				progressBar(c, float64(finished)/float64(total), progLabel)
			})
		})
	}).MinWidth(0)
}

func (s *viewState) renderSweepItemsTable(c *ui.Context, rec core.SweepRecord) {
	s.renderSweepTableSection(c, sweepTableSectionSpec{
		rec: rec, kind: sweepTableParams, icon: remixicon.SlidersHorizontal,
		title: tr(c, "sweep.result.items_title"), items: rec.Items, table: &s.sweepResultUI().table,
	})
}
