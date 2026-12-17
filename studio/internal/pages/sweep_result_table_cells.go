package pages

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/icons/kubai"
)

func isElementTextTruncated(c *ui.Context, el ui.Element, displayedText, fullText string, fontSize float32, weight int) bool {
	return design.ElementTextTruncated(c, el, displayedText, fullText, fontSize, weight)
}

func appendTruncatedTip(c *ui.Context, tips *[]string, el ui.Element, text string, fontSize float32, weight int) {
	if tips != nil && isElementTextTruncated(c, el, text, text, fontSize, weight) && !slices.Contains(*tips, text) {
		*tips = append(*tips, text)
	}
}

func sweepRowIndexCell(c *ui.Context, rec core.SweepRecord, it core.SweepItem, width float32, asCell bool) {
	t, label := tokens(c), fmt.Sprintf("#%d", it.Index+1)
	winner := sweepIsRecommendedItem(rec, it.Index)
	box := ui.Row(c).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Shrink(0)
	if asCell {
		box.Role(ui.RoleCell)
	}
	if width > 0 {
		box.Width(width)
	}
	box.Children(func() {
		scale := stateScale(c, stateSuccess)
		ui.Box(c).Size(11, 11).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if winner {
				components.Icon(c, kubai.Star).Size(11, 11).TextColor(scale.Fg).Role(ui.RoleNone)
			}
		})
		ui.Box(c).MinWidth(boldStableWidth(c, label, t.Type.Caption)).Shrink(0).Children(func() {
			if winner {
				ui.Text(c, label).Bold().FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(scale.Fg).SingleLine()
				return
			}
			ui.Text(c, label).FontSize(t.Type.Caption).FontFeatures("tnum").
				TextColor(pick(it.Status == core.SweepItemExcluded, t.Color.FgTertiary, t.Color.FgSecondary)).SingleLine()
		})
	})
}

func renderSweepExcludeReason(c *ui.Context, it core.SweepItem, rowTips *[]string) {
	if reason := sweepExcludeSummary(c, it); reason != "" {
		t := tokens(c)
		rEl := tertiaryCaption(c, reason).MinWidth(0).SingleLine().TruncateMiddle()
		appendTruncatedTip(c, rowTips, rEl, reason, t.Type.Caption, 400)
	}
}

func formatSweepPairedFlips(pf *tuning.PairedFlips) string {
	if pf == nil || (pf.NewPass == 0 && pf.NewFail == 0) {
		return ""
	}
	return fmt.Sprintf("+%d / -%d", pf.NewPass, pf.NewFail)
}

func sweepPairedFlipsColor(c *ui.Context, pf *tuning.PairedFlips) ui.Color {
	if pf == nil {
		return tokens(c).Color.FgTertiary
	}
	if pf.NewFail > 0 {
		if pf.NetDelta < 0 {
			return stateScale(c, stateDanger).Fg
		}
		return stateScale(c, stateWarning).Fg
	}
	return stateScale(c, stateSuccess).Fg
}

func renderSweepTuningBadges(c *ui.Context, it core.SweepItem) {
	if it.Lossy {
		badge(c, tr(c, "sweep.result.lossy"), stateWarning, badgeOptions{Size: sizeSM, Style: badgeOutline})
	}
	if it.ParamMismatchCount > 0 {
		badge(c, tr(c, "sweep.result.param_mismatch"), stateDanger, badgeOptions{Size: sizeSM})
	}
	switch it.NoiseStatus {
	case tuning.NoisePaused:
		badge(c, tr(c, "sweep.result.noise_paused"), stateDanger, badgeOptions{Size: sizeSM})
	case tuning.NoiseNoisy:
		badge(c, tr(c, "sweep.result.noise_noisy"), stateWarning, badgeOptions{Size: sizeSM})
	}
}

func renderSweepRowStatusCell(c *ui.Context, rec core.SweepRecord, it core.SweepItem, width float32, asCell bool) {
	col := ui.Column(c).Shrink(0).MinWidth(0).Gap(tokens(c).Space.Rel.Atomic).AlignItems(ui.Start)
	if asCell {
		col.Role(ui.RoleCell)
	}
	if width > 0 {
		col.Width(width)
	}
	col.Children(func() {
		live := rec.State == core.SweepStateRunning && it.Status == core.SweepItemRunning
		badge(c, sweepItemStatusLabelFor(c, it.Status), sweepItemStateKind(it.Status), badgeOptions{Size: sizeSM, Style: badgeDot, Live: live})
		if it.Exclusivity == core.ExclusivityExternal {
			badge(c, tr(c, "sweep.result.interfered"), stateWarning, badgeOptions{Size: sizeSM})
		}
		renderSweepTuningBadges(c, it)
		if core.SweepUnranked(it, core.SweepDisplayMetric(rec)) {
			badge(c, tr(c, "sweep.result.unranked"), stateNeutral, badgeOptions{Size: sizeSM, Style: badgeOutline})
		} else if sweepBelowFloor(rec, it) {
			badge(c, tr(c, "sweep.result.below_floor"), stateWarning, badgeOptions{Size: sizeSM, Style: badgeOutline})
		}
	})
}

func renderSweepPassRateValue(c *ui.Context, pass sweepPassRateDisplay) {
	t := tokens(c)
	ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Shrink(0).Background(pass.dot)
	pEl := ui.Text(c, pass.primary).FontSize(t.Type.Caption).FontWeight(600).FontFeatures("tnum").TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine()
	hoverTooltipIfTruncated(c, pEl, pass.primary, pass.primary, t.Type.Caption, 600)
	if pass.counts != "" {
		cEl := ui.Text(c, pass.counts).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
		hoverTooltipIfTruncated(c, cEl, pass.counts, pass.counts, t.Type.ShellLabel, 400)
	}
}

func renderSweepSpeedText(c *ui.Context, rec core.SweepRecord, it core.SweepItem, speedStr string, winner bool, normalWeight int) {
	t := tokens(c)
	txt := ui.Text(c, speedStr).FontSize(t.Type.Caption).FontFeatures("tnum").MinWidth(0).SingleLine()
	weight := normalWeight
	switch {
	case speedStr == "—":
		txt.TextColor(t.Color.FgTertiary)
	case winner:
		weight = 700
		txt.Bold().TextColor(stateScale(c, stateSuccess).Fg)
	case sweepBelowFloor(rec, it):
		weight = 600
		txt.FontWeight(600).TextColor(stateScale(c, stateWarning).Fg)
	default:
		txt.FontWeight(normalWeight).TextColor(t.Color.FgPrimary)
	}
	if speedStr != "—" {
		hoverTooltipIfTruncated(c, txt, speedStr, speedStr, t.Type.Caption, weight)
	}
}

func renderSweepRowPassCell(c *ui.Context, it core.SweepItem, width float32) {
	t := tokens(c)
	pass := summarizeSweepPassRate(c, it.Metrics)
	flips := formatSweepPairedFlips(it.PairedFlips)
	lineH := captionLineHeight(c)
	ui.Column(c).Role(ui.RoleCell).Width(width).MinHeight(lineH + 8).Shrink(0).MinWidth(0).Gap(t.Space.Rel.Atomic).Justify(ui.Center).Children(func() {
		ui.Row(c).MinHeight(lineH).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			if !pass.hasValue {
				tertiaryCaption(c, "—").SingleLine()
				return
			}
			renderSweepPassRateValue(c, pass)
		})
		if flips != "" {
			fEl := ui.Text(c, flips).FontSize(t.Type.ShellLabel).FontFeatures("tnum").
				TextColor(sweepPairedFlipsColor(c, it.PairedFlips)).MinWidth(0).SingleLine()
			hoverTooltipIfTruncated(c, fEl, flips, flips, t.Type.ShellLabel, 400)
		}
		ui.Box(c).FillWidth().Height(4).Children(func() {
			if pass.hasValue && pass.complete {
				miniProgressBar(c, pass.ratio, pass.dot, 92)
			}
		})
	})
}

func renderSweepRowSpeedCell(c *ui.Context, rec core.SweepRecord, it core.SweepItem, winner bool, width float32) {
	ui.Row(c).Role(ui.RoleCell).Width(width).Shrink(0).MinWidth(0).Justify(ui.End).AlignItems(ui.Center).Children(func() {
		renderSweepSpeedText(c, rec, it, formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec)), winner, 500)
	})
}

func renderSweepRowMemoryCell(c *ui.Context, it core.SweepItem, width float32) {
	t, memStr := tokens(c), formatSweepPeakMemory(it.Metrics)
	ui.Row(c).Role(ui.RoleCell).Width(width).Shrink(0).MinWidth(0).Justify(ui.End).AlignItems(ui.Center).Children(func() {
		memEl := ui.Text(c, memStr).FontSize(t.Type.Caption).FontFeatures("tnum").
			TextColor(pick(memStr == "—", t.Color.FgTertiary, t.Color.FgSecondary)).MinWidth(0).SingleLine()
		if memStr != "—" {
			hoverTooltipIfTruncated(c, memEl, memStr, memStr, t.Type.Caption, 400)
		}
	})
}
