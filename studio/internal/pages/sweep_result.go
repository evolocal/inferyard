package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func sweepStateKind(state string) design.StateKind {
	switch state {
	case core.SweepStateRunning:
		return design.StateActive
	case core.SweepStateCompleted:
		return design.StateSuccess
	case core.SweepStateInterrupted:
		return design.StateWarning
	default:
		return design.StateNeutral
	}
}

func sweepItemStateKind(status string) design.StateKind {
	switch status {
	case core.SweepItemRunning:
		return design.StateActive
	case core.SweepItemDone:
		return design.StateSuccess
	case core.SweepItemFailed:
		return design.StateDanger
	case core.SweepItemExcluded, core.SweepItemSkipped, core.SweepItemSmokeBlocked:
		return design.StateWarning
	default:
		return design.StateNeutral
	}
}

func sweepStateLabelFor(state string) string {
	return l10n.T(design.ContextLocale(), "sweep.state."+state)
}

func sweepItemStatusLabelFor(status string) string {
	if status == core.SweepItemSmokeBlocked {
		return l10n.T(design.ContextLocale(), "sweep.item.status.smoke_blocked")
	}
	return l10n.T(design.ContextLocale(), "sweep.item.status."+status)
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
	dot                style.Color
}

func summarizeSweepPassRate(m *core.ReportCompareMetrics) sweepPassRateDisplay {
	t := design.TokensOf()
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

func sweepParamPairsFor(rec core.SweepRecord, it core.SweepItem) []sweepParamPair {
	if len(it.Values) == 0 {
		return nil
	}
	var pairs []sweepParamPair
	for _, field := range core.SweepAxesForFamily(cmp.Or(it.Family, rec.Family)) {
		if v, ok := it.Values[field]; ok {
			pairs = append(pairs, sweepParamPair{sweepAxisLabelFor(field), sweepValueSummaryFor(field, v)})
		}
	}
	return pairs
}

func renderSweepParamChips(rec core.SweepRecord, it core.SweepItem, muted bool) {
	renderSweepParamChipsOn(rec, it, muted, false)
}

func renderSweepParamChipsOn(rec core.SweepRecord, it core.SweepItem, muted, onTinted bool) {
	t := design.TokensOf()
	pairs := sweepParamPairsFor(rec, it)
	if len(pairs) == 0 {
		if rec.IsCombo() {
			smBadge(tr("sweep.combo.default_params"), design.StateNeutral, badgeOutline)
		}
		return
	}
	valFg := pick(muted, t.Color.FgTertiary, t.Color.FgPrimary)
	chipBg := pick(onTinted, t.Color.Surface, t.Color.Sunken)
	chipSz := currentTheme().Rem(.84)
	for _, pair := range pairs {
		fullText := pair.label + " " + pair.value
		chip := ui.Row().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.AlignSelf(style.Center), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.SM), style.Background(chipBg), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Label(fullText)
		var lblEl, valEl ui.Element
		chip.Children(func() {
			lblEl = ui.Text(pair.label).Style(style.FontSize(chipSz), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
			valEl = ui.Text(pair.value).Style(style.FontWeight(600), style.FontSize(chipSz), style.FontFeatures("tnum"), style.TextColor(valFg), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
		})
		if isElementTextTruncated(lblEl, pair.label, pair.label, chipSz, 400) ||
			isElementTextTruncated(valEl, pair.value, pair.value, chipSz, 600) {
			chip.Description(fullText)
			design.Tooltip(chip, fullText)
		}
	}
}

func (s *viewState) sweepResultView() {
	t, r := design.TokensOf(), s.sweepResultUI()
	if r.loadError != nil {
		errorView(r.loadError)
		return
	}
	rec, ok := s.findSweepRecord(r.openedID)
	if !ok {
		if s.sweepsError != nil {
			errorView(s.sweepsError)
			return
		}
		ui.Text(tr("sweep.result.not_found")).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgSecondary))
		return
	}

	showContinueConfirm := r.continueConfirmID == rec.ID && r.continuingID != rec.ID && len(r.continueConfirmServices) > 0
	rec.Recommendation = rec.EffectiveRecommendation()
	hasRecommend := rec.Recommendation != nil
	if hasRecommend && rec.Recommendation.Index != nil {
		_, hasRecommend = rec.ItemByIndex(*rec.Recommendation.Index)
	}
	vStack(t.Space.Rel.Section, func() {
		collapseReveal("sweep-continue-confirm-"+rec.ID, showContinueConfirm, 0, func() {
			noticeBanner(noticeBannerOptions{
				Key: "sweep-continue-confirm-notice-" + rec.ID, Kind: design.StateWarning, Size: bannerCompact, NoTransition: true,
				Message: trf("sweep.confirm.services", "services", strings.Join(r.continueConfirmServices, ", ")),
				Actions: func() {
					outlineButton(tr("common.cancel")).OnClick(func() { r.continueConfirmID, r.continueConfirmServices = "", nil })
					primaryButton(tr("sweep.confirm.stop_and_continue")).
						Disabled(s.busy || s.activeSweepID() != "" || s.sweepContinueBlocked(rec)).
						OnClick(func() { s.continueSweep(rec.ID, true) })
				},
			})
		})
		s.renderSweepSummaryCard(rec)
		collapseReveal("sweep-recommend-"+rec.ID, hasRecommend, 0, func() { s.renderSweepRecommendation(rec) })
		if rec.IsCombo() {
			s.renderSweepComboTables(rec)
			return
		}
		s.renderSweepItemsTable(rec)
	}).Style(style.MinWidth(0))
}

func (s *viewState) renderSweepSummaryCard(rec core.SweepRecord) {
	t, loc := design.TokensOf(), design.ContextLocale()
	done, failed, blocked, excluded, skipped, active := sweepDetailedCounts(rec)
	total, finished := len(rec.Items), done+failed+blocked+excluded+skipped
	var breakdown string
	switch {
	case blocked > 0 && skipped > 0:
		breakdown = trf("sweep.kpi.breakdown_blocked_skipped", "failed", failed, "blocked", blocked, "excluded", excluded, "skipped", skipped)
	case blocked > 0:
		breakdown = trf("sweep.kpi.breakdown_blocked", "failed", failed, "blocked", blocked, "excluded", excluded)
	case skipped > 0:
		breakdown = trf("sweep.kpi.breakdown_skipped", "failed", failed, "excluded", excluded, "skipped", skipped)
	default:
		breakdown = trf("sweep.kpi.breakdown", "failed", failed, "excluded", excluded)
	}
	machineHW := sweepMachineHardwareSummaryForRecord(loc, rec)
	fullHW := sweepHardwareSummaryFor(loc, rec.Hardware)
	if !rec.IsCombo() && strings.TrimSpace(rec.Hardware.EngineVersion) != "" &&
		strings.Contains(strings.ToLower(rec.Base.Engine), strings.ToLower(strings.TrimSpace(rec.Hardware.EngineVersion))) {
		fullHW = machineHW
	}
	vStack(t.Space.Rel.Group, func() {
		vStack(t.Space.Rel.Atomic, func() {
			hWrap(t.Space.Rel.Tight, func() {
				ui.Text(trf("sweep.result.summary_title", "id", sweepShortID(rec.ID))).
					Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
				if !rec.IsCombo() && strings.TrimSpace(rec.Base.Engine) != "" {
					s.enginePill(rec.Base.Engine)
				}
				if strings.TrimSpace(rec.Bundle) != "" {
					smBadge(trf("sweep.bundle.summary", "bundle", rec.Bundle), design.StateNeutral, badgeOutline)
				}
				if rec.SmokeEnabled {
					smBadge(trf("sweep.smoke.summary_badge", "threshold", formatSweepSmokeThresholdPct(rec)), design.StateInfo, badgeOutline)
				}
				if rec.ReasoningMode != "" {
					thinkKind := pick(core.NormalizeReasoningMode(rec.ReasoningMode) == core.ReasoningModeOn, design.StateInfo, design.StateNeutral)
					smBadge(trf("dashboard.exec.thinking_badge", "state", reasoningModeSummaryLabelFor(rec.ReasoningMode)), thinkKind, badgeSoft)
				}
				if s.sweepResultUI().staleIDs[rec.ID] {
					smBadge(tr("sweep.result.stale"), design.StateWarning, badgeSoft)
				}
			})
			hRow(t.Space.Rel.Atomic, func() {
				renderBrandHardwareIcon(fullHW+" "+machineHW, 14, remixicon.Cpu, t.Color.FgTertiary)
				hwEl := captionNum(machineHW).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).Selectable()
				reportTruncatedTooltip(hwEl, machineHW, fullHW, t.Type.Caption, 400)
			}).Style(style.MinWidth(0))
		}).Style(style.MinWidth(0))

		kpiStrip([]kpiStripItem{
			{Icon: remixicon.CircleCheck, Label: tr("sweep.kpi.progress"), Value: fmt.Sprintf("%d / %d", done, total), Sub: breakdown},
			{Icon: remixicon.Gauge, Label: tr("sweep.kpi.speed_floor"), Value: "≥ " + reportDecimal(rec.SpeedFloorTPS), Unit: "tok/s", Sub: sweepSpeedTitleFor(core.SweepDisplayMetric(rec))},
			{Icon: remixicon.Clock, Label: tr("sweep.kpi.elapsed"), Value: sweepElapsedTextFor(loc, rec, time.Now), Sub: sweepStateLabelFor(rec.State)},
		})

		collapseReveal("sweep-summary-progress-"+rec.ID, rec.State == core.SweepStateRunning && total > 0, 0, func() {
			pct := finished * 100 / total
			progLabel := trf("sweep.result.progress", "finished", finished, "total", total, "remaining", active)
			design.ApplyMaterial(ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX)), design.MaterialCard).Children(func() {
				hRow(t.Space.Rel.Tight, func() {
					design.DotMatrix(design.DotMatrixOptions{
						Key: "sweep-progress-helix-" + rec.ID, Pattern: dots.PatternHelix, Lattice: dots.LatticeRounded,
						Size: 16, Grid: 5, Color: design.TokensOf().State.ForKind(design.StateActive), Decorative: true,
					})
					prettyText(progLabel).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0))
					ui.Row().Style(style.MinWidth(tabularSampleWidth("100%", t.Type.Caption, 700)), style.NoShrink(true), style.Justify(style.End)).Children(func() {
						ui.Textf("%d%%", pct).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(design.TokensOf().State.ForKind(design.StateActive)), style.SingleLine(true))
					})
				})
				progressBar(float64(finished)/float64(total), progLabel)
			})
		})
	}).Style(style.MinWidth(0))
}

func (s *viewState) renderSweepItemsTable(rec core.SweepRecord) {
	s.renderSweepTableSection(sweepTableSectionSpec{
		rec: rec, kind: sweepTableParams, icon: remixicon.SlidersHorizontal,
		title: tr("sweep.result.items_title"), items: rec.Items, table: &s.sweepResultUI().table,
	})
}
