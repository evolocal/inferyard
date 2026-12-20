package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) computeSweepTableLayout() sweepTableLayout {
	c := ui.Current()
	t := design.TokensOf()
	padX, colGap, rem := t.Card.Padding, t.Space.Rel.Tight, c.Theme().Rem(1)
	roundW := func(floor, mult float32) float32 { return max(floor, float32(math.Round(float64(rem*mult)))) }
	idxW := max(roundW(42, 3.4), tabularSampleWidth("#999", t.Type.Caption, 700)+18)

	badgeFont := c.Theme().Rem(.86)
	statusExtra := max(t.Space.Rel.Tight*2+6, 12+t.Space.Rel.Atomic+4)
	overflowChipW := tabularSampleWidth("+9", badgeFont, 400) + t.Space.Inset.MicroX*2 + t.Space.Rel.Atomic + 2
	var maxStatusSample float32
	for _, sample := range []string{
		sweepItemStatusLabelFor(core.SweepItemRunning),
		sweepItemStatusLabelFor(core.SweepItemDone),
		sweepItemStatusLabelFor(core.SweepItemFailed),
		sweepItemStatusLabelFor(core.SweepItemExcluded),
		sweepItemStatusLabelFor(core.SweepItemSkipped),
		sweepItemStatusLabelFor(core.SweepItemSmokeBlocked),
		sweepItemStatusLabelFor(core.SweepItemPending),
	} {
		if w := tabularSampleWidth(sample, badgeFont, 400); w > maxStatusSample {
			maxStatusSample = w
		}
	}
	statusW := max(roundW(96, 7.6), maxStatusSample+statusExtra+overflowChipW)
	passSampleW := 6 + 5 + tabularSampleWidth("100.0%", t.Type.Caption, 600) + 5 + tabularSampleWidth("1000/1000", t.Type.ShellLabel, 400) + 4
	passW := max(roundW(120, 9.6), passSampleW)
	speedW := max(roundW(112, 9.0), tabularSampleWidth("1024.00 tok/s", t.Type.Caption, 700)+4)
	memW := max(roundW(88, 7.2), tabularSampleWidth("1024.00 GiB", t.Type.Caption, 400)+4)
	toggleW := float32(28)

	availW := c.Size().Get().Width
	if availW > 0 {
		if s.shell != nil && s.shell.LeftExpanded() {
			availW -= reportTableSidebarW
		}
		availW -= 2*t.Space.Inset.Page + 2*padX
	}
	fixedW := idxW + statusW + passW + speedW + memW + toggleW + 6*colGap
	compact := c.Preferences().TextScale > 1 || (availW > 0 && availW-fixedW < 220*fontScaleFactor())
	return sweepTableLayout{compact, padX, colGap, idxW, statusW, passW, speedW, memW, toggleW}
}

func sweepTableIdentityColTitle(kind sweepTableKind) string {
	switch kind {
	case sweepTableRound1:
		return tr("common.col.model_engine")
	case sweepTableRound2:
		return tr("sweep.table.col.combo_params")
	default:
		return tr("sweep.table.col.config")
	}
}

func sweepExcludeSummary(it core.SweepItem) string {
	return sweepPlanExcludeDetail(it.Status, it.Reason, it.EstimatedGB, it.AvailableGB)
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
				rowEls[j].Focus()
				rowEls[j].ScrollIntoView(ui.ScrollIntoViewOptions{})
				notifyActiveView()
			}
		}
		rowEl.OnShortcut(0, ui.KeyUp, func() { move(i - 1) }).
			OnShortcut(0, ui.KeyDown, func() { move(i + 1) }).
			OnShortcut(0, ui.KeyHome, func() { move(0) }).
			OnShortcut(0, ui.KeyEnd, func() { move(len(rowEls) - 1) })
	}
}

func (s *viewState) renderSweepTableSection(spec sweepTableSectionSpec) {
	t, r, layout := design.TokensOf(), s.sweepResultUI(), s.computeSweepTableLayout()
	resolveSweepTableSelection(spec, r)

	vStack(t.Space.Rel.Tight, func() {
		hWrap(t.Space.Rel.Tight, func() {
			ui.Row().Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				if spec.icon != nil {
					design.Icon(spec.icon).Style(style.Width(15), style.Height(15), style.TextColor(t.Color.FgSecondary), style.NoShrink(true)).Role(ui.RoleNone)
				}
				titleEl := ui.Text(spec.title).Style(style.FontWeight(600), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(titleEl, spec.title, spec.title, t.Type.Section, true)
			})
			smBadge(fmt.Sprintf("%d", len(spec.items)), design.StateNeutral, badgeSoft)
			if spec.kind == sweepTableRound1 && len(spec.promoted) > 0 {
				smBadge(trf("sweep.combo.promoted_count", "count", len(spec.promoted)), design.StateSuccess, badgeOutline)
			}
			if layout.compact {
				ui.Spacer()
				ui.Text(sweepSpeedTitleFor(core.SweepDisplayMetric(spec.rec))).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
			}
		})

		tableCard := design.ApplyMaterial(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), design.MaterialCard)
		if !layout.compact {
			tableCard.Role(ui.RoleTable).Label(spec.title)
		}
		rowEls := make([]ui.Element, len(spec.items))
		tableCard.Children(func() {
			if !layout.compact {
				flexTableHeader(layout.padX, layout.colGap, true, []flexTableCol{
					{Title: "#", Width: layout.idxW}, {Title: sweepTableIdentityColTitle(spec.kind)},
					{Title: tr("common.status"), Width: layout.statusW}, {Title: tr("common.metric.pass_rate"), Width: layout.passW},
					{Title: sweepSpeedTitleFor(core.SweepDisplayMetric(spec.rec)), Width: layout.speedW, Right: true},
					{Title: tr("sweep.table.col.peak_memory"), Width: layout.memW, Right: true}, {Width: layout.toggleW},
				})
				cardDivider()
			}
			rc := sweepRowCtx{rec: spec.rec, kind: spec.kind, promoted: spec.promoted, table: spec.table, ui: r, layout: layout}
			for i, it := range spec.items {
				if i > 0 {
					cardDivider()
				}
				rowEls[i] = s.renderSweepTableRow(rc, it, i)
			}
		})
		bindSweepTableRowKeys(rowEls, spec.items, spec.table)
	}).Key(fmt.Sprintf("sweep-table-section-%s-%d", spec.rec.ID, spec.kind)).Style(style.MinWidth(0))
}

type sweepRowCtx struct {
	rec      core.SweepRecord
	kind     sweepTableKind
	promoted []int
	table    *pageTableState
	ui       *sweepResultState
	layout   sweepTableLayout
}

func applySweepRowBackground(rowBox ui.Element, selected, winner, running bool) {
	t := design.TokensOf()
	rest := style.Transparent
	switch {
	case selected:
		rest = t.Color.AccentSelection
	case winner:
		rest = design.StateScale(design.StateSuccess).SubtleBg.Alpha(.38)
	case running:
		rest = t.Color.Active.SubtleBg.Alpha(.32)
	}
	attrs := []style.Attr{style.Background(rest)}
	if !selected {
		attrs = append(attrs, style.Hover(style.Background(t.Color.SurfaceHover)))
	}
	attrs = append(attrs, style.Pressed(style.Background(t.Color.SurfacePressed)))
	rowBox.Style(attrs...)
}

func (s *viewState) renderSweepRowMainButton(rc sweepRowCtx, rowBox ui.Element, it core.SweepItem, rowIdx int, selected bool) ui.Element {
	rowKey := fmt.Sprintf("sweep-row-%s-%d", rc.rec.ID, it.Index)
	var mainBtn ui.Element
	if rc.layout.compact {
		mainBtn = ui.Column().Key(rowKey).Style(style.Grow(1), style.MinWidth(0), style.Gap(design.TokensOf().Space.Rel.Tight)).Role(ui.RoleButton)
	} else {
		mainBtn = ui.Row().Key(rowKey).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(rc.layout.colGap)).Role(ui.RoleRow)
	}
	mainBtn.Focusable().Label(fmt.Sprintf("#%d", it.Index+1)).AccessSelected(selected)
	if selected {
		mainBtn.Ref(&rc.table.focus)
	}
	selectRow := func() {
		*rc.table.Selected, rc.table.selectedKey = rowIdx, it.Index
		s.notify()
	}
	mainBtn.OnClick(selectRow).OnShortcut(0, ui.KeyEnter, selectRow)
	winner := sweepIsRecommendedItem(rc.rec, it.Index)
	applySweepRowBackground(rowBox, selected, winner, it.Status == core.SweepItemRunning)

	var rowTips []string
	mainBtn.Children(func() {
		if rc.layout.compact {
			hRow(rc.layout.colGap, func() {
				sweepRowIndexCell(rc.rec, it, 0, false)
				s.renderSweepRowIdentityCell(rc, it, selected, false, &rowTips)
				renderSweepRowStatusCell(rc.rec, it, 0, false)
			}).Style(style.MinWidth(0))
			renderSweepCompactMetrics(rc.rec, it, winner)
			return
		}
		sweepRowIndexCell(rc.rec, it, rc.layout.idxW, true)
		s.renderSweepRowIdentityCell(rc, it, selected, true, &rowTips)
		renderSweepRowStatusCell(rc.rec, it, rc.layout.statusW, true)
		renderSweepRowPassCell(it, rc.layout.passW)
		renderSweepRowSpeedCell(rc.rec, it, winner, rc.layout.speedW)
		renderSweepRowMemoryCell(it, rc.layout.memW)
	})
	if len(rowTips) > 0 {
		design.Tooltip(mainBtn, strings.Join(rowTips, " · "))
	}
	return mainBtn
}

func renderSweepRowToggle(rc sweepRowCtx, it core.SweepItem, rowIdx int, selected bool) {
	t := design.TokensOf()
	toggleIcon := pick(selected, remixicon.ChevronUp, remixicon.ChevronDown)
	toggleLabel := trf(pick(selected, "sweep.action.collapse_row", "sweep.action.expand_row"), "index", it.Index+1)
	toggleBtn := ui.ButtonBase().Key(fmt.Sprintf("sweep-row-toggle-%s-%d", rc.rec.ID, it.Index)).
		Style(style.Width(rc.layout.toggleW), style.Height(rc.layout.toggleW), style.NoShrink(true), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center)).Label(toggleLabel).Expanded(selected)
	applyHoverPressBg(toggleBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	toggleBtn.OnClick(func() {
		if rc.table.Selected != nil && *rc.table.Selected == rowIdx {
			*rc.table.Selected, rc.table.selectedKey = -1, nil
			setMap(&rc.ui.dismissedAutoExpand, rc.kind, true)
		} else {
			*rc.table.Selected, rc.table.selectedKey = rowIdx, it.Index
		}
		notifyActiveView()
	})
	toggleBtn.Children(func() {
		design.Icon(toggleIcon).Style(style.Width(14), style.Height(14), style.TextColor(pick(selected, t.Color.FgPrimary, t.Color.FgTertiary))).Role(ui.RoleNone)
	})
}

func (s *viewState) renderSweepTableRow(rc sweepRowCtx, it core.SweepItem, rowIdx int) ui.Element {
	selected := rc.table.Selected != nil && *rc.table.Selected == rowIdx
	var rowFocusEl ui.Element

	vStack(0, func() {
		rowMinH := max(float32(48), captionLineHeight()+28)
		rowBox := ui.Row().Style(style.Width(style.Fill), style.MinHeight(rowMinH), style.Align(pick(rc.layout.compact, style.Start, style.Center)), style.Gap(rc.layout.colGap), style.Padding(design.TokensOf().Space.Inset.NestedX, rc.layout.padX), sizeHeightTransition())
		rowBox.Children(func() {
			rowFocusEl = s.renderSweepRowMainButton(rc, rowBox, it, rowIdx, selected)
			renderSweepRowToggle(rc, it, rowIdx, selected)
		})
		collapseReveal(fmt.Sprintf("sweep-detail-wrap-%s-%d", rc.rec.ID, it.Index), selected, 0, func() {
			s.renderSweepItemDetail(rc.rec, it, rc.ui, rc.table, rc.layout)
		})
	}).Key(fmt.Sprintf("sweep-row-wrap-%s-%d", rc.rec.ID, it.Index)).Style(style.MinWidth(0))
	return rowFocusEl
}

func (s *viewState) renderSweepRowIdentityCell(rc sweepRowCtx, it core.SweepItem, selected, asCell bool, rowTips *[]string) {
	t, excluded := design.TokensOf(), it.Status == core.SweepItemExcluded
	titleFg, subFg := pick(excluded, t.Color.FgTertiary, t.Color.FgPrimary), pick(excluded, t.Color.FgTertiary, t.Color.FgSecondary)
	if rc.kind != sweepTableRound1 && rc.kind != sweepTableRound2 {
		cell := ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
		if asCell {
			cell.Role(ui.RoleCell)
		}
		cell.Children(func() {
			hWrap(t.Space.Rel.Tight, func() { renderSweepParamChipsOn(rc.rec, it, excluded, selected) })
			renderSweepExcludeReason(it, rowTips)
			renderSweepSmokeRowReason(rc.rec, it, rowTips)
		})
		return
	}
	cell := ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
	if asCell {
		cell.Role(ui.RoleCell)
	}
	cell.Children(func() {
		modelIconBox(s.modelIconHint(it.Request.Model), 28, t.Radius.SM)
		vGrow(t.Space.Rel.Atomic, func() {
			hRow(t.Space.Rel.Tight, func() {
				mdl := ui.Text(it.Request.Model).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(titleFg), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
				appendTruncatedTip(rowTips, mdl, it.Request.Model, t.Type.Body, 600)
				if rc.kind == sweepTableRound1 && slices.Contains(rc.promoted, it.Index) {
					smBadge(tr("sweep.combo.promoted"), design.StateSuccess, badgeOutline)
				}
			}).Style(style.MinWidth(0))
			if rc.kind == sweepTableRound2 {
				hWrap(t.Space.Rel.Atomic, func() { renderSweepParamChipsOn(rc.rec, it, excluded, selected) })
			}
			isR2 := rc.kind == sweepTableRound2
			iconSz, engSz, engFg := pick(isR2, float32(11), float32(12)), pick(isR2, t.Type.ShellLabel, t.Type.Caption), pick(isR2, t.Color.FgTertiary, subFg)
			hRow(t.Space.Rel.Atomic, func() {
				renderBrandEngineIcon(s.engineIconHint(it.Request.Engine), iconSz, engFg)
				eng := ui.Text(it.Request.Engine).Style(style.FontSize(engSz), style.TextColor(engFg), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
				appendTruncatedTip(rowTips, eng, it.Request.Engine, engSz, 400)
			}).Style(style.MinWidth(0))
			renderSweepExcludeReason(it, rowTips)
			renderSweepSmokeRowReason(rc.rec, it, rowTips)
		})
	})
}

func renderSweepCompactMetrics(rec core.SweepRecord, it core.SweepItem, winner bool) {
	t := design.TokensOf()
	pass := summarizeSweepPassRate(it.Metrics)
	speedStr, memStr := formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec)), formatSweepPeakMemory(it.Metrics)
	hasMetrics := pass.hasValue || speedStr != "—" || memStr != "—"
	collapseReveal(fmt.Sprintf("sweep-compact-metrics-%s-%d", rec.ID, it.Index), hasMetrics, 0, func() {
		hWrap(t.Space.Rel.Group, func() {
			if pass.hasValue {
				hCenter(t.Space.Rel.Atomic, func() {
					renderSweepPassRateValue(pass)
					if flips := formatSweepPairedFlips(it.PairedFlips); flips != "" {
						ui.Text(flips).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(sweepPairedFlipsColor(it.PairedFlips)), style.MinWidth(0), style.SingleLine(true))
					}
					if pass.complete {
						reportRatioBar(pass.ratio, 44, 4, pass.dot)
					}
				})
			}
			if speedStr != "—" {
				renderSweepSpeedText(rec, it, speedStr, winner, 600)
			}
			if memStr != "—" {
				captionNum(memStr).Style(style.SingleLine(true))
			}
		}).Style(style.MinHeight(captionLineHeight()))
	})
}
