package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func sweepRecordTitleFor(rec core.SweepRecord) string {
	if rec.IsCombo() {
		return l10n.Tf(design.ContextLocale(), "sweep.combo.title", "engines", len(rec.Combo.Engines), "models", len(rec.Combo.Models))
	}
	return rec.Base.Model + " · " + rec.Base.Engine
}

func sweepRecordTitle(rec core.SweepRecord) string {
	return sweepRecordTitleFor(rec)
}

func sweepItemParamSummaryFor(rec core.SweepRecord, it core.SweepItem) string {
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

func sweepItemParamSummary(rec core.SweepRecord, it core.SweepItem) string {
	return sweepItemParamSummaryFor(rec, it)
}

func sweepRound1Order(rec core.SweepRecord, round1 []core.SweepItem) []core.SweepItem {
	if !rec.CanRecommend() || rec.Combo.PromotedAt == "" {
		return round1
	}
	r := core.RankSweepItemsBy(rec.Items, rec.SpeedFloorTPS, cmp.Or(rec.Combo.PromotedSpeedMetric, core.SweepSpeedOutput), func(it core.SweepItem) bool { return it.Round == 1 })
	pos := map[int]int{}
	for i, idx := range append(r.Qualified, r.BelowFloor...) {
		pos[idx] = i + 1
	}
	out := slices.Clone(round1)
	slices.SortStableFunc(out, func(a, b core.SweepItem) int {
		pa, pb := pos[a.Index], pos[b.Index]
		if pa == 0 || pb == 0 {
			return pick(pa == pb, 0, pick(pa == 0, 1, -1))
		}
		return pa - pb
	})
	return out
}

func sweepItemCombo(it core.SweepItem) string { return it.Request.Engine + " · " + it.Request.Model }

func (s *viewState) focusSweepItem(rec core.SweepRecord, it core.SweepItem, save bool) {
	r := s.sweepResultUI()
	table := pick(rec.IsCombo() && it.Round != 1, &r.table2, &r.table)
	table.selectedKey, r.revealItemIndex = it.Index, it.Index
	if save {
		r.saveItemIndex, r.saveNameDraft, r.saveConfirmOverwrite, r.saveError = it.Index, sweepDefaultPresetName(rec.ID), false, ""
	}
}

func sweepTableHasSelectedItem(table *pageTableState, itemIndex int) bool {
	return table != nil && table.selectedKey != nil && table.selectedKey == itemIndex
}

func sweepRecommendReasonText(reason string) string {
	switch reason {
	case core.SweepReasonOnlyQualified:
		return tr("sweep.recommend.reason.only_qualified")
	case core.SweepReasonBestQuality:
		return tr("sweep.recommend.reason.best_quality")
	case core.SweepReasonTieFaster:
		return tr("sweep.recommend.reason.tie_faster")
	case core.SweepReasonTieLowerMemory:
		return tr("sweep.recommend.reason.tie_lower_memory")
	case core.SweepReasonTieWithinNoise:
		return tr("sweep.recommend.reason.tie_within_noise")
	case core.SweepReasonLosslessPreferred:
		return tr("sweep.recommend.reason.lossless_preferred")
	default:
		return tr("sweep.recommend.reason." + reason)
	}
}

func (s *viewState) renderSweepRecommendation(rec core.SweepRecord) {
	c := ui.Current()
	rc := rec.Recommendation
	if rc == nil {
		return
	}
	if rc.Index == nil {
		s.renderSweepNoQualifiedBanner(rec, rc)
		return
	}
	it, ok := rec.ItemByIndex(*rc.Index)
	if !ok {
		return
	}
	t, r, okScale := design.TokensOf(), s.sweepResultUI(), design.StateScale(design.StateSuccess)
	hc := c.Preferences().HighContrast
	cardEl := ui.Column().Key("sweep-recommend-card").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Radius(t.Radius.Surface), style.Background(t.Color.Surface), style.BorderWidth(pick(hc, float32(1.5), t.Card.Edge)), style.BorderColor(pick(hc, okScale.Solid, okScale.Border)), style.Overflow(style.Clip))
	design.ApplyShadow(cardEl, t.Elevation.XS)

	cardEl.Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			ui.Row().Style(style.Grow(1), style.MinWidth(200), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				design.Icon(remixicon.CircleCheck).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(okScale)), style.NoShrink(true)).Role(ui.RoleNone)
				ui.Text(tr("sweep.recommend.title")).Style(style.FontWeight(600), style.FontSize(t.Type.Section), style.TextColor(okScale.Fg), style.SingleLine(true))
				smBadge(fmt.Sprintf("#%d", it.Index+1), design.StateSuccess, badgeOutline)
				if rc.Lossy || it.Lossy {
					smBadge(tr("sweep.result.lossy"), design.StateWarning, badgeSoft)
				}
				if it.NoiseStatus == tuning.NoiseNoisy {
					smBadge(tr("sweep.result.noise_noisy"), design.StateWarning, badgeSoft)
				}
				secondaryCaption(sweepRecommendReasonText(rc.Reason))
			})
			design.TooltipGroup(ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
				if it.ReportPath != "" {
					tactileLabeledButton(labeledActionSecondary, remixicon.Eye, tr("common.action.view_report")).
						OnClick(func() { s.openSweepReport(rec.ID, it.ReportPath); s.notify() })
				}
				tactileLabeledButton(labeledActionSecondary, remixicon.FolderPlus, tr("sweep.action.save_preset")).
					OnClick(func() { s.focusSweepItem(rec, it, true); s.notify() })
				tactileLabeledButton(labeledActionPrimary, remixicon.Play, tr("common.action.run_with_config")).
					OnClick(func() { s.openServiceParamsFromSweepItem(rec, it); s.notify() })
			})
		}).Style(style.Padding(t.Space.Inset.NestedX, t.Card.PaddingX), style.Background(okScale.SubtleBg))
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(okScale.Border.Alpha(.55)))

		vStack(t.Space.Rel.Group, func() {
			hRow(t.Space.Rel.Group, func() {
				modelIconBox(s.modelIconHint(it.Request.Model), 36, t.Radius.Control)
				vGrow(t.Space.Rel.Atomic, func() {
					modelEl := ui.Text(it.Request.Model).Style(style.FontWeight(600), style.FontSize(t.Type.CardTitle), style.TextColor(t.Color.FgPrimary), style.SingleLine(true)).TruncateMiddle()
					reportTruncatedTooltip(modelEl, it.Request.Model, it.Request.Model, t.Type.CardTitle, 600)
					hWrap(t.Space.Rel.Tight, func() {
						s.enginePill(it.Request.Engine)
						renderSweepParamChips(rec, it, false)
					})
				})
			}).Style(style.MinWidth(0))

			s.renderSweepRecommendMetrics(rec, it, okScale)
			if len(it.Command) > 0 {
				cmdLine := formatShellCommand(it.Command, strings.EqualFold(rec.Hardware.OS, "windows"))
				s.renderSweepCollapsibleCommandBar("sweep-recommend-cmd", cmdLine, &r.recommendCmdExpanded)
			}
		}).Style(style.MinWidth(0), style.Padding(t.Card.PaddingY, t.Card.PaddingX))
	})
}

func (s *viewState) renderSweepRecommendMetrics(rec core.SweepRecord, it core.SweepItem, okScale design.StateColorScale) {
	t := design.TokensOf()
	pass := summarizeSweepPassRate(it.Metrics)
	speedLabel, speedVal := sweepSpeedTitleFor(core.SweepDisplayMetric(rec)), formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec))
	memVal, floorNote := formatSweepPeakMemory(it.Metrics), trf("sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS))
	host := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
	hostW := containerWidth(host, 0)
	stacked := compactForWidth(hostW, 540)
	perCellInnerW := max(float32(110), pick(stacked, hostW-32, (hostW-2)/3-32))
	metricSize := fitMetricScale([]string{pass.primary, speedVal, memVal}, t.Type.Metric, 700, perCellInnerW)
	cells := []func(){
		func() {
			renderSweepRecommendMetricCell(stacked, t.Space.Rel.Atomic, tr("common.metric.pass_rate"), func() {
				renderSweepRecommendPassRateBody(pass, it.PairedFlips, metricSize)
			})
		},
		func() {
			renderSweepRecommendMetricCell(stacked, t.Space.Rel.Atomic, speedLabel, func() {
				renderSweepRecommendSpeedBody(speedVal, floorNote, metricSize, okScale.Fg)
			})
		},
		func() {
			renderSweepRecommendMetricCell(stacked, t.Space.Rel.Atomic, tr("sweep.table.col.peak_memory"), func() {
				mEl := ui.Text(memVal).Style(style.FontWeight(600), style.FontSize(metricSize), style.FontFeatures("tnum"), style.TextColor(pick(memVal == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.MinWidth(0), style.SingleLine(true)).Selectable()
				design.TooltipIfTruncated(mEl, memVal, memVal, metricSize, true)
			})
		},
	}
	host.Children(func() {
		container, div := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Stretch), style.Gap(0)), cardVerticalDivider
		if stacked {
			container, div = ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)), cardDivider
		}
		cardInsetWell(container).Children(func() {
			for i, cell := range cells {
				if i > 0 {
					div()
				}
				cell()
			}
		})
	})
}

func renderSweepRecommendMetricCell(stacked bool, gap float32, label string, body func()) {
	t := design.TokensOf()
	attrs := []style.Attr{style.MinWidth(0), style.Gap(gap), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)}
	if stacked {
		attrs = append(attrs, style.Width(style.Fill))
	} else {
		attrs = append(attrs, style.Grow(1), style.Basis(0))
	}
	ui.Column().Style(attrs...).Children(func() {
		lblEl := ui.Text(label).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
		design.TooltipIfTruncated(lblEl, label, label, t.Type.ShellLabel, false)
		body()
	})
}

func renderSweepRecommendPassRateBody(pass sweepPassRateDisplay, flips *tuning.PairedFlips, metricSize float32) {
	t := design.TokensOf()
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Baseline), style.Gap(t.Space.Rel.Tight)).Children(func() {
		if pass.hasValue {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(t.Radius.Full), style.NoShrink(true), style.AlignSelf(style.Center), style.Background(pass.dot))
		}
		pEl := ui.Text(pass.primary).Style(style.FontWeight(600), style.FontSize(metricSize), style.FontFeatures("tnum"), style.TextColor(pick(pass.hasValue, t.Color.FgPrimary, t.Color.FgTertiary)), style.MinWidth(0), style.SingleLine(true)).Selectable()
		design.TooltipIfTruncated(pEl, pass.primary, pass.primary, metricSize, true)
		if pass.counts != "" {
			cText := "(" + pass.counts + ")"
			cEl := captionNum(cText).Style(style.MinWidth(0), style.SingleLine(true)).Selectable()
			design.TooltipIfTruncated(cEl, cText, cText, t.Type.Caption, false)
		}
		if fText := formatSweepPairedFlips(flips); fText != "" {
			fEl := ui.Text(fText).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(sweepPairedFlipsColor(flips)), style.MinWidth(0), style.SingleLine(true)).Selectable()
			design.TooltipIfTruncated(fEl, fText, fText, t.Type.Caption, false)
		}
	})
	if pass.complete {
		miniProgressBar(pass.ratio, pass.dot, 132)
	}
}

func renderSweepRecommendSpeedBody(speedVal, floorNote string, metricSize float32, okFg style.Color) {
	t := design.TokensOf()
	sEl := ui.Text(speedVal).Style(style.FontWeight(style.Bold), style.FontSize(metricSize), style.FontFeatures("tnum"), style.TextColor(pick(speedVal == "—", t.Color.FgTertiary, okFg)), style.MinWidth(0), style.SingleLine(true)).Selectable()
	design.TooltipIfTruncated(sEl, speedVal, speedVal, metricSize, true)
	fEl := ui.Text(floorNote).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
	design.TooltipIfTruncated(fEl, floorNote, floorNote, t.Type.ShellLabel, false)
}

func (s *viewState) renderSweepNoQualifiedBanner(rec core.SweepRecord, rc *core.SweepRecommendation) {
	t, r, warnScale := design.TokensOf(), s.sweepResultUI(), design.StateScale(design.StateWarning)
	noticeBanner(noticeBannerOptions{
		Kind: design.StateWarning, Size: bannerCompact,
		Title: tr("sweep.recommend.none_title"), Message: trf("sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)),
		Details: func() {
			if len(rc.Nearest) == 0 {
				return
			}
			secondaryCaption(tr("sweep.recommend.nearest"))
			vStack(t.Space.Rel.Atomic, func() {
				for _, idx := range rc.Nearest {
					it, ok := rec.ItemByIndex(idx)
					if !ok {
						continue
					}
					itCopy := it
					selected := sweepTableHasSelectedItem(pick(rec.IsCombo() && itCopy.Round != 1, &r.table2, &r.table), itCopy.Index)
					metaParts := []string{itCopy.Request.Engine}
					if len(itCopy.Values) > 0 {
						metaParts = appendNonEmpty(metaParts, sweepItemParamSummaryFor(rec, itCopy))
					}
					metaText := strings.Join(metaParts, " · ")
					speedText, pass := formatSweepSpeed(itCopy.Metrics, core.SweepDisplayMetric(rec)), summarizeSweepPassRate(itCopy.Metrics)
					row := ui.ButtonBase().Key(fmt.Sprintf("sweep-nearest-%d", itCopy.Index)).
						Label(fmt.Sprintf("#%d · %s · %s · %s", itCopy.Index+1, itCopy.Request.Model, metaText, speedText)).
						AccessSelected(selected).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Control)).
						OnClick(func() { s.focusSweepItem(rec, itCopy, false); s.notify() })
					applySweepSelectableStyle(row, selected, t.Color.BorderStrong, t.Color.BorderSubtle)
					var mdlEl, metaEl ui.Element
					row.Children(func() {
						smBadge(fmt.Sprintf("#%d", itCopy.Index+1), pick(selected, design.StateActive, design.StateNeutral), badgeOutline)
						modelIconBox(s.modelIconHint(itCopy.Request.Model), 20, t.Radius.SM)
						ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
							mdlEl = ui.Text(itCopy.Request.Model).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.TextColor(pick(selected, design.StateScale(design.StateActive).Fg, t.Color.FgPrimary)), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
							metaEl = captionNum("· "+metaText).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
						})
						if pass.hasValue {
							captionNum(pass.primary).Style(style.NoShrink(true), style.SingleLine(true))
						}
						ui.Text(speedText).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(warnScale.Fg), style.NoShrink(true), style.SingleLine(true))
					})
					if isElementTextTruncated(mdlEl, itCopy.Request.Model, itCopy.Request.Model, t.Type.Caption, 600) ||
						isElementTextTruncated(metaEl, "· "+metaText, "· "+metaText, t.Type.Caption, 400) {
						fullTip := itCopy.Request.Model + " · " + metaText
						row.Description(fullTip)
						design.Tooltip(row, fullTip)
					}
				}
			})
		},
	})
}

func (s *viewState) renderSweepComboTables(rec core.SweepRecord) {
	t, r := design.TokensOf(), s.sweepResultUI()
	var round1, round2 []core.SweepItem
	for _, it := range rec.Items {
		if it.Round == 1 {
			round1 = append(round1, it)
		} else {
			round2 = append(round2, it)
		}
	}
	round1, promoted := sweepRound1Order(rec, round1), rec.Combo.Promoted
	if !rec.CanRecommend() {
		promoted = nil
	}
	rank := func(it core.SweepItem) int {
		if it.Parent != nil {
			if i := slices.Index(promoted, *it.Parent); i >= 0 {
				return i
			}
		}
		return len(promoted)
	}
	slices.SortStableFunc(round2, func(a, b core.SweepItem) int { return rank(a) - rank(b) })
	s.renderSweepTableSection(sweepTableSectionSpec{
		rec: rec, kind: sweepTableRound1, icon: remixicon.Layers,
		title: tr("sweep.combo.round1_title"), items: round1, promoted: promoted, table: &r.table,
	})

	collapseReveal("sweep-combo-r2-pending-"+rec.ID, rec.CanRecommend() && len(round2) == 0 && rec.Combo.PromotedAt == "" && rec.State == core.SweepStateRunning, 0, func() {
		design.ApplyMaterial(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)), design.MaterialSunken).Children(func() {
			design.Icon(remixicon.Clock).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary), style.NoShrink(true))
			secondaryCaption(tr("sweep.combo.round2_pending"))
		})
	})
	collapseReveal("sweep-combo-r2-table-"+rec.ID, len(round2) > 0, 0, func() {
		s.renderSweepTableSection(sweepTableSectionSpec{
			rec: rec, kind: sweepTableRound2, icon: remixicon.SlidersHorizontal,
			title: tr("sweep.combo.round2_title"), items: round2, table: &r.table2,
		})
	})
}
