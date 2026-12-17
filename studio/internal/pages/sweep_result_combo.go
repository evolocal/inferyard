package pages

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func sweepRecordTitleFor(c *ui.Context, rec core.SweepRecord) string {
	if rec.IsCombo() {
		return l10n.Tf(contextLocale(c), "sweep.combo.title", "engines", len(rec.Combo.Engines), "models", len(rec.Combo.Models))
	}
	return rec.Base.Model + " · " + rec.Base.Engine
}

func sweepRecordTitle(rec core.SweepRecord) string { return sweepRecordTitleFor(nil, rec) }

func sweepItemParamSummaryFor(c *ui.Context, rec core.SweepRecord, it core.SweepItem) string {
	if len(it.Values) == 0 {
		return pick(rec.IsCombo(), l10n.T(contextLocale(c), "sweep.combo.default_params"), "")
	}
	var parts []string
	for _, field := range core.SweepAxesForFamily(cmp.Or(it.Family, rec.Family)) {
		if v, ok := it.Values[field]; ok {
			parts = append(parts, sweepAxisLabelFor(c, field)+": "+sweepValueSummaryFor(c, field, v))
		}
	}
	return strings.Join(parts, " · ")
}

func sweepItemParamSummary(rec core.SweepRecord, it core.SweepItem) string {
	return sweepItemParamSummaryFor(nil, rec, it)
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

func sweepRecommendReasonText(c *ui.Context, reason string) string {
	switch reason {
	case core.SweepReasonOnlyQualified:
		return tr(c, "sweep.recommend.reason.only_qualified")
	case core.SweepReasonBestQuality:
		return tr(c, "sweep.recommend.reason.best_quality")
	case core.SweepReasonTieFaster:
		return tr(c, "sweep.recommend.reason.tie_faster")
	case core.SweepReasonTieLowerMemory:
		return tr(c, "sweep.recommend.reason.tie_lower_memory")
	case core.SweepReasonTieWithinNoise:
		return tr(c, "sweep.recommend.reason.tie_within_noise")
	case core.SweepReasonLosslessPreferred:
		return tr(c, "sweep.recommend.reason.lossless_preferred")
	default:
		return tr(c, "sweep.recommend.reason."+reason)
	}
}

func (s *viewState) renderSweepRecommendation(c *ui.Context, rec core.SweepRecord) {
	rc := rec.Recommendation
	if rc == nil {
		return
	}
	if rc.Index == nil {
		s.renderSweepNoQualifiedBanner(c, rec, rc)
		return
	}
	it, ok := rec.ItemByIndex(*rc.Index)
	if !ok {
		return
	}
	t, r, okScale := tokens(c), s.sweepResultUI(), stateScale(c, stateSuccess)
	hc := c.Preferences().HighContrast
	cardEl := ui.Column(c.Key("sweep-recommend-card")).FillWidth().MinWidth(0).Gap(0).
		Radius(t.Radius.Surface).Background(t.Color.Surface).
		Border(pick(hc, float32(1.5), t.Card.Edge), pick(hc, okScale.Solid, okScale.Border)).Clip()
	applyShadow(cardEl, t.Elevation.XS)

	cardEl.Children(func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			ui.Row(c).Grow(1).MinWidth(200).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				components.Icon(c, remixicon.CircleCheck).Size(15, 15).TextColor(semanticAccentColor(c, okScale)).Shrink(0).Role(ui.RoleNone)
				ui.Text(c, tr(c, "sweep.recommend.title")).FontWeight(600).FontSize(t.Type.Section).TextColor(okScale.Fg).SingleLine()
				smBadge(c, fmt.Sprintf("#%d", it.Index+1), stateSuccess, badgeOutline)
				if rc.Lossy || it.Lossy {
					smBadge(c, tr(c, "sweep.result.lossy"), stateWarning, badgeSoft)
				}
				if it.NoiseStatus == tuning.NoiseNoisy {
					smBadge(c, tr(c, "sweep.result.noise_noisy"), stateWarning, badgeSoft)
				}
				secondaryCaption(c, sweepRecommendReasonText(c, rc.Reason))
			})
			studioTooltipGroup(c, ui.Row(c).MaxWidthPercent(100).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
				if it.ReportPath != "" {
					tactileLabeledButton(c, labeledActionSecondary, remixicon.Eye, tr(c, "common.action.view_report")).
						OnClick(func() { s.openSweepReport(rec.ID, it.ReportPath) })
				}
				tactileLabeledButton(c, labeledActionSecondary, remixicon.FolderPlus, tr(c, "sweep.action.save_preset")).
					OnClick(func() { s.focusSweepItem(rec, it, true) })
				tactileLabeledButton(c, labeledActionPrimary, remixicon.Play, tr(c, "common.action.run_with_config")).
					OnClick(func() { s.openServiceParamsFromSweepItem(rec, it) })
			})
		}).Padding(t.Space.Inset.NestedX, t.Card.PaddingX).Background(okScale.SubtleBg)
		ui.Box(c).FillWidth().Height(1).Background(okScale.Border.Alpha(.55))

		vStack(c, t.Space.Rel.Group, func() {
			hRow(c, t.Space.Rel.Group, func() {
				modelIconBox(c, s.modelIconHint(it.Request.Model), 36, t.Radius.Control)
				vGrow(c, t.Space.Rel.Atomic, func() {
					modelEl := ui.Text(c, it.Request.Model).FontWeight(600).FontSize(t.Type.CardTitle).TextColor(t.Color.FgPrimary).SingleLine().TruncateMiddle()
					reportTruncatedTooltip(c, modelEl, it.Request.Model, it.Request.Model, t.Type.CardTitle, 600)
					hWrap(c, t.Space.Rel.Tight, func() {
						s.enginePill(c, it.Request.Engine)
						renderSweepParamChips(c, rec, it, false)
					})
				})
			}).MinWidth(0)

			s.renderSweepRecommendMetrics(c, rec, it, okScale)
			if len(it.Command) > 0 {
				cmdLine := formatShellCommand(it.Command, strings.EqualFold(rec.Hardware.OS, "windows"))
				s.renderSweepCollapsibleCommandBar(c, "sweep-recommend-cmd", cmdLine, &r.recommendCmdExpanded)
			}
		}).MinWidth(0).Padding(t.Card.PaddingY, t.Card.PaddingX)
	})
}

func (s *viewState) renderSweepRecommendMetrics(c *ui.Context, rec core.SweepRecord, it core.SweepItem, okScale stateColorScale) {
	t := tokens(c)
	pass := summarizeSweepPassRate(c, it.Metrics)
	speedLabel, speedVal := sweepSpeedTitleFor(c, core.SweepDisplayMetric(rec)), formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec))
	memVal, floorNote := formatSweepPeakMemory(it.Metrics), trf(c, "sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS))
	host := ui.Box(c).FillWidth().MinWidth(0)
	hostW := containerWidth(c, host, 0)
	stacked := compactForWidth(c, hostW, 540)
	perCellInnerW := max(float32(110), pick(stacked, hostW-32, (hostW-2)/3-32))
	metricSize := fitMetricScale(c, []string{pass.primary, speedVal, memVal}, t.Type.Metric, 700, perCellInnerW)
	cells := []func(){
		func() {
			renderSweepRecommendMetricCell(c, stacked, t.Space.Rel.Atomic, tr(c, "common.metric.pass_rate"), func() {
				renderSweepRecommendPassRateBody(c, pass, it.PairedFlips, metricSize)
			})
		},
		func() {
			renderSweepRecommendMetricCell(c, stacked, t.Space.Rel.Atomic, speedLabel, func() {
				renderSweepRecommendSpeedBody(c, speedVal, floorNote, metricSize, okScale.Fg)
			})
		},
		func() {
			renderSweepRecommendMetricCell(c, stacked, t.Space.Rel.Atomic, tr(c, "sweep.table.col.peak_memory"), func() {
				mEl := ui.Text(c, memVal).FontWeight(600).FontSize(metricSize).FontFeatures("tnum").
					TextColor(pick(memVal == "—", t.Color.FgTertiary, t.Color.FgPrimary)).MinWidth(0).SingleLine().Selectable()
				studioTooltipIfTruncated(c, mEl, memVal, memVal, metricSize, true)
			})
		},
	}
	host.Children(func() {
		container, div := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Stretch).Gap(0), cardVerticalDivider
		if stacked {
			container, div = ui.Column(c).FillWidth().MinWidth(0).Gap(0), cardDivider
		}
		cardInsetWell(c, container).Children(func() {
			for i, cell := range cells {
				if i > 0 {
					div(c)
				}
				cell()
			}
		})
	})
}

func renderSweepRecommendMetricCell(c *ui.Context, stacked bool, gap float32, label string, body func()) {
	t := tokens(c)
	col := ui.Column(c).MinWidth(0).Gap(gap).Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)
	if stacked {
		col.FillWidth()
	} else {
		col.Grow(1).Basis(0)
	}
	col.Children(func() {
		lblEl := ui.Text(c, label).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
		studioTooltipIfTruncated(c, lblEl, label, label, t.Type.ShellLabel, false)
		body()
	})
}

func renderSweepRecommendPassRateBody(c *ui.Context, pass sweepPassRateDisplay, flips *tuning.PairedFlips, metricSize float32) {
	t := tokens(c)
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		if pass.hasValue {
			ui.Box(c).Size(7, 7).Radius(t.Radius.Full).Shrink(0).Background(pass.dot)
		}
		pEl := ui.Text(c, pass.primary).FontWeight(600).FontSize(metricSize).FontFeatures("tnum").
			TextColor(pick(pass.hasValue, t.Color.FgPrimary, t.Color.FgTertiary)).MinWidth(0).SingleLine().Selectable()
		studioTooltipIfTruncated(c, pEl, pass.primary, pass.primary, metricSize, true)
		if pass.counts != "" {
			cText := "(" + pass.counts + ")"
			cEl := captionNum(c, cText).MinWidth(0).SingleLine().Selectable()
			studioTooltipIfTruncated(c, cEl, cText, cText, t.Type.Caption, false)
		}
		if fText := formatSweepPairedFlips(flips); fText != "" {
			fEl := ui.Text(c, fText).FontSize(t.Type.Caption).FontFeatures("tnum").
				TextColor(sweepPairedFlipsColor(c, flips)).MinWidth(0).SingleLine().Selectable()
			studioTooltipIfTruncated(c, fEl, fText, fText, t.Type.Caption, false)
		}
	}).FillWidth().MinWidth(0)
	if pass.complete {
		miniProgressBar(c, pass.ratio, pass.dot, 132)
	}
}

func renderSweepRecommendSpeedBody(c *ui.Context, speedVal, floorNote string, metricSize float32, okFg ui.Color) {
	t := tokens(c)
	sEl := ui.Text(c, speedVal).Bold().FontSize(metricSize).FontFeatures("tnum").
		TextColor(pick(speedVal == "—", t.Color.FgTertiary, okFg)).MinWidth(0).SingleLine().Selectable()
	studioTooltipIfTruncated(c, sEl, speedVal, speedVal, metricSize, true)
	fEl := ui.Text(c, floorNote).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
	studioTooltipIfTruncated(c, fEl, floorNote, floorNote, t.Type.ShellLabel, false)
}

func (s *viewState) renderSweepNoQualifiedBanner(c *ui.Context, rec core.SweepRecord, rc *core.SweepRecommendation) {
	t, r, warnScale := tokens(c), s.sweepResultUI(), stateScale(c, stateWarning)
	noticeBanner(c, noticeBannerOptions{
		Kind: stateWarning, Size: bannerCompact,
		Title: tr(c, "sweep.recommend.none_title"), Message: trf(c, "sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)),
		Details: func() {
			if len(rc.Nearest) == 0 {
				return
			}
			secondaryCaption(c, tr(c, "sweep.recommend.nearest"))
			vStack(c, t.Space.Rel.Atomic, func() {
				for _, idx := range rc.Nearest {
					it, ok := rec.ItemByIndex(idx)
					if !ok {
						continue
					}
					itCopy := it
					selected := sweepTableHasSelectedItem(pick(rec.IsCombo() && itCopy.Round != 1, &r.table2, &r.table), itCopy.Index)
					metaParts := []string{itCopy.Request.Engine}
					if len(itCopy.Values) > 0 {
						metaParts = appendNonEmpty(metaParts, sweepItemParamSummaryFor(c, rec, itCopy))
					}
					metaText := strings.Join(metaParts, " · ")
					speedText, pass := formatSweepSpeed(itCopy.Metrics, core.SweepDisplayMetric(rec)), summarizeSweepPassRate(c, itCopy.Metrics)
					row := ui.ButtonBase(c.Key(fmt.Sprintf("sweep-nearest-%d", itCopy.Index))).
						Label(fmt.Sprintf("#%d · %s · %s · %s", itCopy.Index+1, itCopy.Request.Model, metaText, speedText)).
						AccessSelected(selected).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
						Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(t.Radius.Control).
						OnClick(func() { s.focusSweepItem(rec, itCopy, false) })
					applySweepSelectableStyle(c, row, selected, t.Color.BorderStrong, t.Color.BorderSubtle)
					var mdlEl, metaEl ui.Element
					row.Children(func() {
						smBadge(c, fmt.Sprintf("#%d", itCopy.Index+1), pick(selected, stateActive, stateNeutral), badgeOutline)
						modelIconBox(c, s.modelIconHint(itCopy.Request.Model), 20, t.Radius.SM)
						ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
							mdlEl = ui.Text(c, itCopy.Request.Model).FontWeight(600).FontSize(t.Type.Caption).
								TextColor(pick(selected, stateScale(c, stateActive).Fg, t.Color.FgPrimary)).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
							metaEl = captionNum(c, "· "+metaText).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
						})
						if pass.hasValue {
							captionNum(c, pass.primary).Shrink(0).SingleLine()
						}
						ui.Text(c, speedText).Bold().FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(warnScale.Fg).Shrink(0).SingleLine()
					})
					if isElementTextTruncated(c, mdlEl, itCopy.Request.Model, itCopy.Request.Model, t.Type.Caption, 600) ||
						isElementTextTruncated(c, metaEl, "· "+metaText, "· "+metaText, t.Type.Caption, 400) {
						fullTip := itCopy.Request.Model + " · " + metaText
						row.Description(fullTip)
						studioTooltip(c, row, fullTip)
					}
				}
			})
		},
	})
}

func (s *viewState) renderSweepComboTables(c *ui.Context, rec core.SweepRecord) {
	t, r := tokens(c), s.sweepResultUI()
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
	s.renderSweepTableSection(c, sweepTableSectionSpec{
		rec: rec, kind: sweepTableRound1, icon: remixicon.Layers,
		title: tr(c, "sweep.combo.round1_title"), items: round1, promoted: promoted, table: &r.table,
	})

	collapseReveal(c, "sweep-combo-r2-pending-"+rec.ID, rec.CanRecommend() && len(round2) == 0 && rec.Combo.PromotedAt == "" && rec.State == core.SweepStateRunning, 0, func() {
		applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).Children(func() {
			components.Icon(c, remixicon.Clock).Size(14, 14).TextColor(t.Color.FgSecondary).Shrink(0)
			secondaryCaption(c, tr(c, "sweep.combo.round2_pending"))
		})
	})
	collapseReveal(c, "sweep-combo-r2-table-"+rec.ID, len(round2) > 0, 0, func() {
		s.renderSweepTableSection(c, sweepTableSectionSpec{
			rec: rec, kind: sweepTableRound2, icon: remixicon.SlidersHorizontal,
			title: tr(c, "sweep.combo.round2_title"), items: round2, table: &r.table2,
		})
	})
}
