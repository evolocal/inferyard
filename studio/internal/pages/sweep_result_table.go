package pages

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type sweepTableKind int

const (
	sweepTableParams sweepTableKind = iota
	sweepTableRound1
	sweepTableRound2
)

type sweepTableLayout struct {
	compact                                                   bool
	padX, colGap, idxW, statusW, passW, speedW, memW, toggleW float32
}

func (s *viewState) computeSweepTableLayout(c *ui.Context) sweepTableLayout {
	t := tokens(c)
	padX, colGap, rem := t.Card.Padding, t.Space.Rel.Tight, c.Theme().Rem(1)
	roundW := func(floor, mult float32) float32 { return max(floor, float32(math.Round(float64(rem*mult)))) }
	idxW := max(roundW(42, 3.4), tabularSampleWidth(c, "#999", t.Type.Caption, 700)+18)

	badgeFont := c.Theme().Rem(.86)
	statusExtra := max(t.Space.Rel.Tight*2+6, 12+t.Space.Rel.Atomic+4)
	var maxStatusSample float32
	for _, sample := range []string{
		sweepItemStatusLabelFor(c, core.SweepItemRunning),
		sweepItemStatusLabelFor(c, core.SweepItemDone),
		sweepItemStatusLabelFor(c, core.SweepItemFailed),
		sweepItemStatusLabelFor(c, core.SweepItemExcluded),
		sweepItemStatusLabelFor(c, core.SweepItemSkipped),
		sweepItemStatusLabelFor(c, core.SweepItemPending),
		tr(c, "sweep.result.below_floor"),
		tr(c, "sweep.result.unranked"),
		tr(c, "sweep.result.interfered"),
		tr(c, "sweep.result.lossy"),
		tr(c, "sweep.result.param_mismatch"),
		tr(c, "sweep.result.noise_noisy"),
		tr(c, "sweep.result.noise_paused"),
	} {
		if w := tabularSampleWidth(c, sample, badgeFont, 400); w > maxStatusSample {
			maxStatusSample = w
		}
	}
	statusW := max(roundW(96, 7.6), maxStatusSample+statusExtra)
	passSampleW := 6 + 5 + tabularSampleWidth(c, "100.0%", t.Type.Caption, 600) + 5 + tabularSampleWidth(c, "1000/1000", t.Type.ShellLabel, 400) + 4
	passW := max(roundW(120, 9.6), passSampleW)
	speedW := max(roundW(112, 9.0), tabularSampleWidth(c, "1024.00 tok/s", t.Type.Caption, 700)+4)
	memW := max(roundW(88, 7.2), tabularSampleWidth(c, "1024.00 GiB", t.Type.Caption, 400)+4)
	toggleW := float32(28)

	availW, _ := c.Size()
	if availW > 0 {
		if s.shell != nil && s.shell.LeftExpanded() {
			availW -= reportTableSidebarW
		}
		availW -= 2*t.Space.Inset.Page + 2*padX
	}
	fixedW := idxW + statusW + passW + speedW + memW + toggleW + 6*colGap
	compact := c.Preferences().TextScale > 1 || (availW > 0 && availW-fixedW < 220*fontScaleFactor(c))
	return sweepTableLayout{compact, padX, colGap, idxW, statusW, passW, speedW, memW, toggleW}
}

func sweepTableIdentityColTitle(c *ui.Context, kind sweepTableKind) string {
	switch kind {
	case sweepTableRound1:
		return tr(c, "common.col.model_engine")
	case sweepTableRound2:
		return tr(c, "sweep.table.col.combo_params")
	default:
		return tr(c, "sweep.table.col.config")
	}
}

func sweepExcludeSummary(c *ui.Context, it core.SweepItem) string {
	return sweepPlanExcludeDetail(c, it.Status, it.Reason, it.EstimatedGB, it.AvailableGB)
}

type sweepTableSectionSpec struct {
	rec      core.SweepRecord
	kind     sweepTableKind
	icon     func() *ui.SVG
	title    string
	items    []core.SweepItem
	promoted []int
	table    *pageTableState
}

func resolveSweepTableSelection(spec sweepTableSectionSpec, r *sweepResultState) {
	if spec.table.Selected == nil {
		idx := -1
		spec.table.Selected = &idx
	}
	hasWinner := spec.rec.Recommendation != nil && spec.rec.Recommendation.Index != nil
	if spec.table.selectedKey == nil && !r.dismissedAutoExpand[spec.kind] && !hasWinner && spec.rec.State != core.SweepStateRunning {
		for _, it := range spec.items {
			if it.Status == core.SweepItemFailed {
				spec.table.selectedKey = it.Index
				break
			}
		}
	}
	*spec.table.Selected = -1
	if spec.table.selectedKey != nil {
		for i, it := range spec.items {
			if it.Index == spec.table.selectedKey {
				*spec.table.Selected = i
				break
			}
		}
	}
}

func bindSweepTableRowKeys(rowEls []ui.Element, items []core.SweepItem, table *pageTableState) {
	for i, rowEl := range rowEls {
		if !rowEl.Valid() {
			continue
		}
		move := func(j int) {
			if j >= 0 && j < len(rowEls) && rowEls[j].Valid() {
				*table.Selected, table.selectedKey = j, items[j].Index
				rowEls[j].Focus().ScrollIntoView()
			}
		}
		rowEl.OnShortcut(0, ui.KeyUp, func() { move(i - 1) }).
			OnShortcut(0, ui.KeyDown, func() { move(i + 1) }).
			OnShortcut(0, ui.KeyHome, func() { move(0) }).
			OnShortcut(0, ui.KeyEnd, func() { move(len(rowEls) - 1) })
	}
}

func (s *viewState) renderSweepTableSection(c *ui.Context, spec sweepTableSectionSpec) {
	t, r, layout := tokens(c), s.sweepResultUI(), s.computeSweepTableLayout(c)
	resolveSweepTableSelection(spec, r)

	vStack(c.Key(fmt.Sprintf("sweep-section-%s-%d", spec.rec.ID, spec.kind)), t.Space.Rel.Tight, func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			ui.Row(c).MinWidth(0).MaxWidthPercent(100).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				if spec.icon != nil {
					components.Icon(c, spec.icon).Size(15, 15).TextColor(t.Color.FgSecondary).Shrink(0).Role(ui.RoleNone)
				}
				titleEl := ui.Text(c, spec.title).FontWeight(600).FontSize(t.Type.Section).TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, titleEl, spec.title, spec.title, t.Type.Section, true)
			})
			smBadge(c, fmt.Sprintf("%d", len(spec.items)), stateNeutral, badgeSoft)
			if spec.kind == sweepTableRound1 && len(spec.promoted) > 0 {
				smBadge(c, trf(c, "sweep.combo.promoted_count", "count", len(spec.promoted)), stateSuccess, badgeOutline)
			}
			if layout.compact {
				ui.Spacer(c)
				ui.Text(c, sweepSpeedTitleFor(c, core.SweepDisplayMetric(spec.rec))).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).Shrink(0).SingleLine()
			}
		})

		tableCard := applyMaterial(c, ui.Column(c).FillWidth().MinWidth(0).Gap(0).Clip(), materialCard)
		if !layout.compact {
			tableCard.Role(ui.RoleTable).Label(spec.title)
		}
		rowEls := make([]ui.Element, len(spec.items))
		tableCard.Children(func() {
			if !layout.compact {
				flexTableHeader(c, layout.padX, layout.colGap, true, []flexTableCol{
					{Title: "#", Width: layout.idxW}, {Title: sweepTableIdentityColTitle(c, spec.kind)},
					{Title: tr(c, "common.status"), Width: layout.statusW}, {Title: tr(c, "common.metric.pass_rate"), Width: layout.passW},
					{Title: sweepSpeedTitleFor(c, core.SweepDisplayMetric(spec.rec)), Width: layout.speedW, Right: true},
					{Title: tr(c, "sweep.table.col.peak_memory"), Width: layout.memW, Right: true}, {Width: layout.toggleW},
				})
				cardDivider(c)
			}
			rc := sweepRowCtx{rec: spec.rec, kind: spec.kind, promoted: spec.promoted, table: spec.table, ui: r, layout: layout}
			for i, it := range spec.items {
				if i > 0 {
					cardDivider(c)
				}
				rowEls[i] = s.renderSweepTableRow(c, rc, it, i)
			}
		})
		bindSweepTableRowKeys(rowEls, spec.items, spec.table)
	}).MinWidth(0)
}

type sweepRowCtx struct {
	rec      core.SweepRecord
	kind     sweepTableKind
	promoted []int
	table    *pageTableState
	ui       *sweepResultState
	layout   sweepTableLayout
}

func applySweepRowBackground(c *ui.Context, rowBox, mainBtn ui.Element, selected, winner, running bool) {
	t := tokens(c)
	switch {
	case mainBtn.Pressed():
		rowBox.Background(t.Color.SurfacePressed)
	case selected:
		rowBox.Background(t.Color.AccentSelection)
	case rowBox.Hovered():
		rowBox.Background(t.Color.SurfaceHover)
	case winner:
		rowBox.Background(stateScale(c, stateSuccess).SubtleBg.Alpha(.38))
	case running:
		rowBox.Background(t.Color.Active.SubtleBg.Alpha(.32))
	}
}

func (s *viewState) renderSweepRowMainButton(c *ui.Context, rc sweepRowCtx, rowBox ui.Element, it core.SweepItem, rowIdx int, selected *bool) ui.Element {
	rowKey := fmt.Sprintf("sweep-row-%s-%d", rc.rec.ID, it.Index)
	var mainBtn ui.Element
	if rc.layout.compact {
		mainBtn = ui.Column(c.Key(rowKey)).Grow(1).MinWidth(0).Gap(tokens(c).Space.Rel.Tight).Role(ui.RoleButton)
	} else {
		mainBtn = ui.Row(c.Key(rowKey)).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(rc.layout.colGap).Role(ui.RoleRow)
	}
	mainBtn.Focusable().Label(fmt.Sprintf("#%d", it.Index+1)).AccessSelected(*selected)
	if *selected {
		mainBtn.Bind(&rc.table.focus)
	}
	if mainBtn.Clicked() || mainBtn.Shortcut(0, ui.KeyEnter) {
		*rc.table.Selected, rc.table.selectedKey, *selected = rowIdx, it.Index, true
		mainBtn.AccessSelected(true)
	}
	winner := sweepIsRecommendedItem(rc.rec, it.Index)
	applySweepRowBackground(c, rowBox, mainBtn, *selected, winner, it.Status == core.SweepItemRunning)

	var rowTips []string
	mainBtn.Children(func() {
		if rc.layout.compact {
			hRow(c, rc.layout.colGap, func() {
				sweepRowIndexCell(c, rc.rec, it, 0, false)
				s.renderSweepRowIdentityCell(c, rc, it, *selected, false, &rowTips)
				renderSweepRowStatusCell(c, rc.rec, it, 0, false)
			}).MinWidth(0)
			renderSweepCompactMetrics(c, rc.rec, it, winner)
			return
		}
		sweepRowIndexCell(c, rc.rec, it, rc.layout.idxW, true)
		s.renderSweepRowIdentityCell(c, rc, it, *selected, true, &rowTips)
		renderSweepRowStatusCell(c, rc.rec, it, rc.layout.statusW, true)
		renderSweepRowPassCell(c, it, rc.layout.passW)
		renderSweepRowSpeedCell(c, rc.rec, it, winner, rc.layout.speedW)
		renderSweepRowMemoryCell(c, it, rc.layout.memW)
	})
	if len(rowTips) > 0 {
		studioTooltip(c, mainBtn, strings.Join(rowTips, " · "))
	}
	return mainBtn
}

func renderSweepRowToggle(c *ui.Context, rc sweepRowCtx, it core.SweepItem, rowIdx int, selected *bool) {
	t := tokens(c)
	toggleIcon := pick(*selected, remixicon.ChevronUp, remixicon.ChevronDown)
	toggleLabel := trf(c, pick(*selected, "sweep.action.collapse_row", "sweep.action.expand_row"), "index", it.Index+1)
	toggleBtn := ui.ButtonBase(c.Key(fmt.Sprintf("sweep-row-toggle-%s-%d", rc.rec.ID, it.Index))).
		Size(rc.layout.toggleW, rc.layout.toggleW).Shrink(0).Radius(t.Radius.Control).
		AlignItems(ui.Center).Justify(ui.Center).Label(toggleLabel).Expanded(*selected)
	applyHoverPressBg(toggleBtn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	if toggleBtn.Clicked() {
		if *selected {
			*rc.table.Selected, rc.table.selectedKey, *selected = -1, nil, false
			setMap(&rc.ui.dismissedAutoExpand, rc.kind, true)
		} else {
			*rc.table.Selected, rc.table.selectedKey, *selected = rowIdx, it.Index, true
		}
	}
	toggleBtn.Children(func() {
		components.Icon(c, toggleIcon).Size(14, 14).TextColor(pick(*selected, t.Color.FgPrimary, t.Color.FgTertiary)).Role(ui.RoleNone)
	})
}

func (s *viewState) renderSweepTableRow(c *ui.Context, rc sweepRowCtx, it core.SweepItem, rowIdx int) ui.Element {
	selected := rc.table.Selected != nil && *rc.table.Selected == rowIdx
	var rowFocusEl ui.Element

	vStack(c.Key(fmt.Sprintf("sweep-row-wrap-%s-%d", rc.rec.ID, it.Index)), 0, func() {
		rowMinH := max(float32(48), captionLineHeight(c)+28)
		rowBox := ui.Row(c).FillWidth().MinHeight(rowMinH).AlignItems(pick(rc.layout.compact, ui.Start, ui.Center)).
			Gap(rc.layout.colGap).Padding(tokens(c).Space.Inset.NestedX, rc.layout.padX).Transition(sizeHeightTransition(c))
		rowBox.Children(func() {
			rowFocusEl = s.renderSweepRowMainButton(c, rc, rowBox, it, rowIdx, &selected)
			renderSweepRowToggle(c, rc, it, rowIdx, &selected)
		})
		collapseReveal(c, fmt.Sprintf("sweep-detail-wrap-%s-%d", rc.rec.ID, it.Index), selected, 0, func() {
			s.renderSweepItemDetail(c, rc.rec, it, rc.ui, rc.table, rc.layout)
		})
	}).MinWidth(0)
	return rowFocusEl
}

func (s *viewState) renderSweepRowIdentityCell(c *ui.Context, rc sweepRowCtx, it core.SweepItem, selected, asCell bool, rowTips *[]string) {
	t, excluded := tokens(c), it.Status == core.SweepItemExcluded
	titleFg, subFg := pick(excluded, t.Color.FgTertiary, t.Color.FgPrimary), pick(excluded, t.Color.FgTertiary, t.Color.FgSecondary)
	if rc.kind != sweepTableRound1 && rc.kind != sweepTableRound2 {
		cell := ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic)
		if asCell {
			cell.Role(ui.RoleCell)
		}
		cell.Children(func() {
			hWrap(c, t.Space.Rel.Tight, func() { renderSweepParamChipsOn(c, rc.rec, it, excluded, selected) })
			renderSweepExcludeReason(c, it, rowTips)
		})
		return
	}
	cell := ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight)
	if asCell {
		cell.Role(ui.RoleCell)
	}
	cell.Children(func() {
		modelIconBox(c, s.modelIconHint(it.Request.Model), 28, t.Radius.SM)
		vGrow(c, t.Space.Rel.Atomic, func() {
			hRow(c, t.Space.Rel.Tight, func() {
				mdl := ui.Text(c, it.Request.Model).FontWeight(600).FontSize(t.Type.Body).TextColor(titleFg).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
				appendTruncatedTip(c, rowTips, mdl, it.Request.Model, t.Type.Body, 600)
				if rc.kind == sweepTableRound1 && slices.Contains(rc.promoted, it.Index) {
					smBadge(c, tr(c, "sweep.combo.promoted"), stateSuccess, badgeOutline)
				}
			}).MinWidth(0)
			if rc.kind == sweepTableRound2 {
				hWrap(c, t.Space.Rel.Atomic, func() { renderSweepParamChipsOn(c, rc.rec, it, excluded, selected) })
			}
			isR2 := rc.kind == sweepTableRound2
			iconSz, engSz, engFg := pick(isR2, float32(11), float32(12)), pick(isR2, t.Type.ShellLabel, t.Type.Caption), pick(isR2, t.Color.FgTertiary, subFg)
			hRow(c, t.Space.Rel.Atomic, func() {
				renderBrandEngineIcon(c, s.engineIconHint(it.Request.Engine), iconSz, engFg)
				eng := ui.Text(c, it.Request.Engine).FontSize(engSz).TextColor(engFg).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
				appendTruncatedTip(c, rowTips, eng, it.Request.Engine, engSz, 400)
			}).MinWidth(0)
			renderSweepExcludeReason(c, it, rowTips)
		})
	})
}

func renderSweepCompactMetrics(c *ui.Context, rec core.SweepRecord, it core.SweepItem, winner bool) {
	t := tokens(c)
	pass := summarizeSweepPassRate(c, it.Metrics)
	speedStr, memStr := formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec)), formatSweepPeakMemory(it.Metrics)
	hasMetrics := pass.hasValue || speedStr != "—" || memStr != "—"
	collapseReveal(c, fmt.Sprintf("sweep-compact-metrics-%s-%d", rec.ID, it.Index), hasMetrics, 0, func() {
		hWrap(c, t.Space.Rel.Group, func() {
			if pass.hasValue {
				hCenter(c, t.Space.Rel.Atomic, func() {
					renderSweepPassRateValue(c, pass)
					if flips := formatSweepPairedFlips(it.PairedFlips); flips != "" {
						ui.Text(c, flips).FontSize(t.Type.ShellLabel).FontFeatures("tnum").
							TextColor(sweepPairedFlipsColor(c, it.PairedFlips)).MinWidth(0).SingleLine()
					}
					if pass.complete {
						reportRatioBar(c, pass.ratio, 44, 4, pass.dot)
					}
				})
			}
			if speedStr != "—" {
				renderSweepSpeedText(c, rec, it, speedStr, winner, 600)
			}
			if memStr != "—" {
				captionNum(c, memStr).SingleLine()
			}
		}).MinHeight(captionLineHeight(c))
	})
}
