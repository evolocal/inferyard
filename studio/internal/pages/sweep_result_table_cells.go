package pages

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/icons/kubai"
)

func isElementTextTruncated(el ui.Element, displayedText, fullText string, fontSize float32, weight int) bool {
	return design.ElementTextTruncated(el, displayedText, fullText, fontSize, weight)
}

func appendTruncatedTip(tips *[]string, el ui.Element, text string, fontSize float32, weight int) {
	if tips != nil && isElementTextTruncated(el, text, text, fontSize, weight) && !slices.Contains(*tips, text) {
		*tips = append(*tips, text)
	}
}

func sweepRowIndexCell(rec core.SweepRecord, it core.SweepItem, width float32, asCell bool) {
	t, label := design.TokensOf(), fmt.Sprintf("#%d", it.Index+1)
	winner := sweepIsRecommendedItem(rec, it.Index)
	attrs := []s.Attr{s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.NoShrink(true)}
	if width > 0 {
		attrs = append(attrs, s.Width(width))
	}
	box := ui.Row().Style(attrs...)
	if asCell {
		box.Role(ui.RoleCell)
	}
	box.Children(func() {
		scale := design.StateScale(design.StateSuccess)
		ui.Box().Style(s.Width(11), s.Height(11), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			if winner {
				design.Icon(kubai.Star).Style(s.Width(11), s.Height(11), s.TextColor(scale.Fg)).Role(ui.RoleNone)
			}
		})
		ui.Box().Style(s.MinWidth(boldStableWidth(label, t.Type.Caption)), s.NoShrink(true)).Children(func() {
			if winner {
				ui.Text(label).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(scale.Fg), s.SingleLine(true))
				return
			}
			ui.Text(label).Style(s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(pick(it.Status == core.SweepItemExcluded, t.Color.FgTertiary, t.Color.FgSecondary)), s.SingleLine(true))
		})
	})
}

func renderSweepExcludeReason(it core.SweepItem, rowTips *[]string) {
	if reason := sweepExcludeSummary(it); reason != "" {
		t := design.TokensOf()
		rEl := tertiaryCaption(reason).Style(s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
		appendTruncatedTip(rowTips, rEl, reason, t.Type.Caption, 400)
	}
}

func formatSweepSmokeThresholdPct(rec core.SweepRecord) string {
	rate := rec.SmokeMinPassRate
	if rate <= 0 {
		rate = core.SweepDefaultSmokeMinPassRate
	}
	pct := math.Round(rate*1000) / 10
	return strconv.FormatFloat(pct, 'f', -1, 64)
}

func sweepSmokeSummaryText(rec core.SweepRecord, it core.SweepItem) string {
	threshold := formatSweepSmokeThresholdPct(rec)
	if it.Status == core.SweepItemSmokeBlocked {
		if it.SmokeReason == core.SweepSmokeReasonBelowThreshold &&
			it.SmokeMetrics != nil && it.SmokeMetrics.Passed != nil && it.SmokeMetrics.Valid != nil && *it.SmokeMetrics.Valid > 0 {
			rate := fmt.Sprintf("%.1f", float64(*it.SmokeMetrics.Passed)*100/float64(*it.SmokeMetrics.Valid))
			return trf("sweep.smoke.reason.below_threshold", "passed", *it.SmokeMetrics.Passed, "valid", *it.SmokeMetrics.Valid, "rate", rate, "threshold", threshold)
		}
		if it.SmokeReason == core.SweepSmokeReasonRunFailed {
			return tr("sweep.smoke.reason.run_failed")
		}
		return tr("sweep.smoke.reason.quality_missing")
	}
	if it.SmokePassed && it.SmokeMetrics != nil && it.SmokeMetrics.Passed != nil && it.SmokeMetrics.Valid != nil && *it.SmokeMetrics.Valid > 0 {
		rate := fmt.Sprintf("%.1f", float64(*it.SmokeMetrics.Passed)*100/float64(*it.SmokeMetrics.Valid))
		return trf("sweep.smoke.reason.passed", "passed", *it.SmokeMetrics.Passed, "valid", *it.SmokeMetrics.Valid, "rate", rate, "threshold", threshold)
	}
	return ""
}

func renderSweepSmokeRowReason(rec core.SweepRecord, it core.SweepItem, rowTips *[]string) {
	if it.Status != core.SweepItemSmokeBlocked {
		return
	}
	if reason := sweepSmokeSummaryText(rec, it); reason != "" {
		t := design.TokensOf()
		rEl := tertiaryCaption(reason).Style(s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
		appendTruncatedTip(rowTips, rEl, reason, t.Type.Caption, 400)
	}
}

func formatSweepPairedFlips(pf *tuning.PairedFlips) string {
	if pf == nil || (pf.NewPass == 0 && pf.NewFail == 0) {
		return ""
	}
	return fmt.Sprintf("+%d / -%d", pf.NewPass, pf.NewFail)
}

func sweepPairedFlipsColor(pf *tuning.PairedFlips) s.Color {
	if pf == nil {
		return design.TokensOf().Color.FgTertiary
	}
	if pf.NewFail > 0 {
		if pf.NetDelta < 0 {
			return design.StateScale(design.StateDanger).Fg
		}
		return design.StateScale(design.StateWarning).Fg
	}
	return design.StateScale(design.StateSuccess).Fg
}

func renderSweepTuningBadges(it core.SweepItem) {
	if it.Lossy {
		badge(tr("sweep.result.lossy"), design.StateWarning, badgeOptions{Size: design.SizeSM, Style: badgeOutline})
	}
	if it.ParamMismatchCount > 0 {
		badge(tr("sweep.result.param_mismatch"), design.StateDanger, badgeOptions{Size: design.SizeSM})
	}
	switch it.NoiseStatus {
	case tuning.NoisePaused:
		badge(tr("sweep.result.noise_paused"), design.StateDanger, badgeOptions{Size: design.SizeSM})
	case tuning.NoiseNoisy:
		badge(tr("sweep.result.noise_noisy"), design.StateWarning, badgeOptions{Size: design.SizeSM})
	}
}

func sweepStatusWarningFlags(rec core.SweepRecord, it core.SweepItem) []string {
	var flags []string
	if it.Exclusivity == core.ExclusivityExternal {
		flags = append(flags, tr("sweep.result.interfered"))
	}
	if it.Lossy {
		flags = append(flags, tr("sweep.result.lossy"))
	}
	if it.ParamMismatchCount > 0 {
		flags = append(flags, tr("sweep.result.param_mismatch"))
	}
	switch it.NoiseStatus {
	case tuning.NoisePaused:
		flags = append(flags, tr("sweep.result.noise_paused"))
	case tuning.NoiseNoisy:
		flags = append(flags, tr("sweep.result.noise_noisy"))
	}
	if core.SweepUnranked(it, core.SweepDisplayMetric(rec)) {
		flags = append(flags, tr("sweep.result.unranked"))
	} else if sweepBelowFloor(rec, it) {
		flags = append(flags, tr("sweep.result.below_floor"))
	}
	return flags
}

func renderSweepRowStatusCell(rec core.SweepRecord, it core.SweepItem, width float32, asCell bool) {
	t := design.TokensOf()
	attrs := []s.Attr{s.NoShrink(true), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic), s.Align(s.Center), s.Wrap(true)}
	if width > 0 {
		attrs = append(attrs, s.Width(width))
	}
	row := ui.Row().Style(attrs...)
	if asCell {
		row.Role(ui.RoleCell)
	}
	row.Children(func() {
		live := rec.State == core.SweepStateRunning && it.Status == core.SweepItemRunning
		badge(sweepItemStatusLabelFor(it.Status), sweepItemStateKind(it.Status), badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: live})
		if flags := sweepStatusWarningFlags(rec, it); len(flags) > 0 {
			tip := strings.Join(flags, tr("common.list_separator"))
			if chip := overflowBadgeChip(len(flags), tip); chip.Valid() {
				chip.Label(fmt.Sprintf("+%d · %s", len(flags), tip))
			}
		}
	})
}

func renderSweepPassRateValue(pass sweepPassRateDisplay) {
	t := design.TokensOf()
	ui.Row().Style(s.Align(s.Baseline), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Children(func() {
		ui.Box().Style(s.Width(6), s.Height(6), s.Radius(t.Radius.Full), s.NoShrink(true), s.AlignSelf(s.Center), s.Background(pass.dot))
		pEl := ui.Text(pass.primary).Style(s.FontSize(t.Type.Caption), s.FontWeight(600), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.MinWidth(0), s.SingleLine(true))
		hoverTooltipIfTruncated(pEl, pass.primary, pass.primary, t.Type.Caption, 600)
		if pass.counts != "" {
			cEl := ui.Text(pass.counts).Style(s.FontSize(t.Type.ShellLabel), s.FontFeatures("tnum"), s.TextColor(t.Color.FgTertiary), s.MinWidth(0), s.SingleLine(true))
			hoverTooltipIfTruncated(cEl, pass.counts, pass.counts, t.Type.ShellLabel, 400)
		}
	})
}

func renderSweepSpeedText(rec core.SweepRecord, it core.SweepItem, speedStr string, winner bool, normalWeight int) {
	t := design.TokensOf()
	attrs := []s.Attr{s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.MinWidth(0), s.SingleLine(true)}
	weight := normalWeight
	switch {
	case speedStr == "—":
		attrs = append(attrs, s.TextColor(t.Color.FgTertiary))
	case winner:
		weight = 700
		attrs = append(attrs, s.FontWeight(s.Bold), s.TextColor(design.StateScale(design.StateSuccess).Fg))
	case sweepBelowFloor(rec, it):
		weight = 600
		attrs = append(attrs, s.FontWeight(600), s.TextColor(design.StateScale(design.StateWarning).Fg))
	default:
		attrs = append(attrs, s.FontWeight(s.Weight(normalWeight)), s.TextColor(t.Color.FgPrimary))
	}
	txt := ui.Text(speedStr).Style(attrs...)
	if speedStr != "—" {
		hoverTooltipIfTruncated(txt, speedStr, speedStr, t.Type.Caption, weight)
	}
}

func renderSweepRowPassCell(it core.SweepItem, width float32) {
	t := design.TokensOf()
	pass := summarizeSweepPassRate(it.Metrics)
	flips := formatSweepPairedFlips(it.PairedFlips)
	lineH := captionLineHeight()
	ui.Column().Role(ui.RoleCell).Style(s.Width(width), s.MinHeight(lineH+8), s.NoShrink(true), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic), s.Justify(s.Center)).Children(func() {
		ui.Row().Style(s.MinHeight(lineH), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			if !pass.hasValue {
				tertiaryCaption("—").Style(s.SingleLine(true))
				return
			}
			renderSweepPassRateValue(pass)
		})
		if flips != "" {
			fEl := ui.Text(flips).Style(s.FontSize(t.Type.ShellLabel), s.FontFeatures("tnum"), s.TextColor(sweepPairedFlipsColor(it.PairedFlips)), s.MinWidth(0), s.SingleLine(true))
			hoverTooltipIfTruncated(fEl, flips, flips, t.Type.ShellLabel, 400)
		}
		ui.Box().Style(s.Width(s.Fill), s.Height(4)).Children(func() {
			if pass.hasValue && pass.complete {
				miniProgressBar(pass.ratio, pass.dot, 92)
			}
		})
	})
}

func renderSweepRowSpeedCell(rec core.SweepRecord, it core.SweepItem, winner bool, width float32) {
	ui.Row().Role(ui.RoleCell).Style(s.Width(width), s.NoShrink(true), s.MinWidth(0), s.Justify(s.End), s.Align(s.Center)).Children(func() {
		renderSweepSpeedText(rec, it, formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec)), winner, 500)
	})
}

func renderSweepRowMemoryCell(it core.SweepItem, width float32) {
	t, memStr := design.TokensOf(), formatSweepPeakMemory(it.Metrics)
	ui.Row().Role(ui.RoleCell).Style(s.Width(width), s.NoShrink(true), s.MinWidth(0), s.Justify(s.End), s.Align(s.Center)).Children(func() {
		memEl := ui.Text(memStr).Style(s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(pick(memStr == "—", t.Color.FgTertiary, t.Color.FgSecondary)), s.MinWidth(0), s.SingleLine(true))
		if memStr != "—" {
			hoverTooltipIfTruncated(memEl, memStr, memStr, t.Type.Caption, 400)
		}
	})
}
