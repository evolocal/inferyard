package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (r *reportViewState) selectRun(index int) {
	if r.index == nil || index < 0 || index >= len(r.index.Runs) || index == r.run {
		return
	}
	r.run, r.runQuery, r.requestsPage, r.requestsQuery, r.requestsFilter = index, "", 0, "", ""
	r.categories = pageTableState{
		lastViewportW: r.categories.lastViewportW,
		lastWinW:      r.categories.lastWinW,
		lastWinH:      r.categories.lastWinH,
	}
	r.requests = pageTableState{
		lastViewportW: r.requests.lastViewportW,
		lastWinW:      r.requests.lastWinW,
		lastWinH:      r.requests.lastWinH,
	}
	r.detailCaseOpen, r.detailCaseIndex, r.svgIndex = false, -1, 0
	r.releaseSVGStage()
}

func (r *reportViewState) runPicker(facets reportBatchFacets) {
	t, runs := design.TokensOf(), r.index.Runs
	pickerLabel := tr("reports.detail.select_run")

	design.TooltipGroup(ui.Row().Style(s.Wrap(true), s.MinWidth(0), s.MaxWidth(s.Percent(100)), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)), func() {
		secondaryCaption(pickerLabel).Style(s.SingleLine(true), s.NoShrink(true)).Role(ui.RoleNone)
		chosen := r.run
		selSig := bindLocalSignal(&chosen, false, func(idx int) {
			r.selectRun(idx)
			notifyActiveView()
		})
		sel := design.Select(selSig)
		sel.Trigger.Key("report-run-picker").Style(
			s.MinHeight(max(t.Control.MD, singleLineTextHeight(t.Type.Body)+t.Space.Inset.ControlY*2+4)),
			s.Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX),
			s.Radius(t.Radius.Control),
		)
		selectRun := &studioSelectParts[int]{SelectParts: sel, selected: selSig}
		querySig := bindSignal(&r.runQuery, false)
		ui.Watch(selectRun.Open, func(open, prev bool) {
			if prev && !open && querySig.Peek() != "" {
				r.runQuery = ""
				querySig.Set("")
			}
		})
		r.runPickerTrigger(selectRun, pickerLabel, facets)
		selectRun.Popup(func(panel ui.Element) {
			r.runPickerPopup(selectRun, panel, querySig, pickerLabel, facets)
		})
		outlineIconButton(remixicon.ArrowLeft, tr("reports.detail.prev_run")).Disabled(r.run <= 0).OnClick(func() {
			r.selectRun(r.run - 1)
			notifyActiveView()
		})
		outlineIconButton(remixicon.ArrowRight, tr("reports.detail.next_run")).Disabled(r.run >= len(runs)-1).OnClick(func() {
			r.selectRun(r.run + 1)
			notifyActiveView()
		})
	})
}

func (r *reportViewState) runPickerTrigger(selectRun *studioSelectParts[int], pickerLabel string, facets reportBatchFacets) {
	t, current := design.TokensOf(), r.index.Runs[r.run]
	currentAria := reportRunLabelFor(r.run, current, facets)
	currentTitle := reportRunTriggerTitle(current, facets)
	currentMetric := reportRunCompactMetricFor(current, facets.allDecodeSpeed)
	var triggerTitleEl ui.Element
	selectRun.Trigger.Style(s.Width(280), s.MaxWidth(s.Percent(100))).Label(pickerLabel).Value(currentAria).Children(func() {
		hCenter(t.Space.Rel.Tight, func() {
			ui.Box().Style(s.Width(6), s.Height(6), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(reportRunDotColor(current)))
			mutedNum(fmt.Sprintf("#%d", r.run+1)).Style(s.MinWidth(currentTheme().Rem(2.4)), s.SingleLine(true), s.NoShrink(true))
			renderBrandModelIcon(reportModel(current), 14)
			triggerTitleEl = ui.Text(currentTitle).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary), s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
			if currentMetric != "" {
				captionNum(currentMetric).Style(s.SingleLine(true), s.NoShrink(true))
			}
		}).Style(s.Width(s.Fill), s.MinWidth(0))
	})
	tooltipOnParentIfTruncated(selectRun.Trigger, triggerTitleEl, currentTitle, t.Type.Caption, 700)
}

func (r *reportViewState) runPickerPopup(selectRun *studioSelectParts[int], panel ui.Element, querySig *ui.Signal[string], pickerLabel string, facets reportBatchFacets) {
	c := ui.Current()
	t, runs := design.TokensOf(), r.index.Runs
	winW := c.Size().Get().Width
	popupMaxW := float32(560)
	if winW > 0 {
		popupMaxW = min(popupMaxW, max(float32(260), winW-32))
	}
	panel.Style(s.MinWidth(min(float32(440), popupMaxW)), s.MaxWidth(popupMaxW))
	vStack(t.Space.Rel.Atomic, func() {
		if len(runs) >= 6 {
			selectRun.SelectParts.SearchField(querySig).Placeholder(tr("reports.detail.search_runs_placeholder")).Label(tr("reports.detail.search_runs_aria"))
		}
		verticalFadeScroll("report-run-picker", 320, pickerLabel, func() {
			ui.Dynamic(func() {
				q := querySig.Get()
				matched := 0
				vStack(t.Space.Rel.Atomic, func() {
					for i, run := range runs {
						if !reportRunMatchesQuery(i, run, q) {
							continue
						}
						matched++
						r.runPickerPopupItem(selectRun, i, facets)
					}
				})
				if matched == 0 {
					ui.Box().Style(s.Width(s.Fill), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
						prettyText(tr("reports.detail.search_runs_empty")).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
					})
				}
			})
		})
	})
}

func (r *reportViewState) runPickerPopupItem(selectRun *studioSelectParts[int], idx int, facets reportBatchFacets) {
	t, run, selected := design.TokensOf(), r.index.Runs[idx], idx == r.run
	sub := strings.Join(reportRunSubtitleParts(run, facets), " · ")
	scoreLine, perfLine, modelText := reportRunScoreSummaryFor(run), reportRunPerfSummary(run, facets.allDecodeSpeed), reportModel(run)
	item := selectRun.Item(idx).Label(reportRunLabelFor(idx, run, facets))
	var titleEl, subEl ui.Element
	item.Children(func() {
		hCenter(t.Space.Rel.Tight, func() {
			ui.Box().Style(s.Width(6), s.Height(6), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(reportRunDotColor(run)))
			mutedNum(fmt.Sprintf("#%d", idx+1)).Style(s.MinWidth(currentTheme().Rem(2.4)), s.NoShrink(true), s.SingleLine(true))
			ui.Box().Style(s.Width(16), s.Height(16), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() { renderBrandModelIcon(modelText, 15) })
			vGrow(t.Space.Rel.Atomic, func() {
				titleAttrs := []s.Attr{s.FontSize(t.Type.Body), s.TextColor(t.Color.FgPrimary), s.MinWidth(0), s.SingleLine(true)}
				if selected {
					titleAttrs = append(titleAttrs, s.FontWeight(s.Bold))
				}
				titleEl = ui.Text(modelText).Style(titleAttrs...).TruncateMiddle()
				if sub != "" {
					subEl = captionNum(sub).Style(s.MinWidth(0), s.SingleLine(true))
				}
			})
			ui.Column().Style(s.NoShrink(true), s.Align(s.End), s.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Text(scoreLine).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(pick(scoreLine == "—", t.Color.FgTertiary, t.Color.FgPrimary)), s.SingleLine(true))
				if perfLine != "" {
					captionNum(perfLine).Style(s.SingleLine(true))
				}
			})
			ui.Box().Style(s.Width(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				if selected {
					design.Icon(remixicon.Check).Style(s.Width(13), s.Height(13), s.TextColor(t.Color.Accent)).Role(ui.RoleNone)
				}
			})
		}).Style(s.Width(s.Fill), s.MinWidth(0))
	})
	var tips []string
	if isElementTextTruncated(titleEl, modelText, modelText, t.Type.Body, pick(selected, 700, 400)) {
		tips = append(tips, modelText)
	}
	if sub != "" && isElementTextTruncated(subEl, sub, sub, t.Type.Caption, 400) {
		tips = append(tips, sub)
	}
	if len(tips) > 0 {
		design.Tooltip(item, strings.Join(tips, "\n"))
	}
}

type batchOverviewCols struct {
	bundle, quality, osWin, osLin, osMac, speed, latency, mem int
}

func (r *reportViewState) batchOverviewView(facets reportBatchFacets) {
	runs := r.index.Runs
	if len(runs) <= 1 {
		return
	}
	trailing := func() { r.batchOverviewTrailing(len(runs)) }
	reportSectionCard(remixicon.List, tr("reports.batch.title"), trailing, func() {
		collapseReveal("report-batch-overview-body", !r.overviewCollapsed, 0, func() {
			r.batchOverviewTable(facets)
		})
	})
}

func (r *reportViewState) batchOverviewTrailing(runCount int) {
	t := design.TokensOf()
	design.TooltipGroup(ui.Row().Style(s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.NoShrink(true)), func() {
		ui.Box().Key("batch-overview-count").Style(s.NoShrink(true), siblingPositionTransition()).Children(func() {
			smBadge(trf("reports.list.run_count", "count", runCount), design.StateNeutral, badgeSoft)
		})
		if !r.overviewCollapsed {
			ui.Box().Key("batch-overview-sort").Style(s.NoShrink(true), collapseTransition()).Children(func() {
				segmentedControl(tr("reports.batch.sort_aria"), &r.overviewSort, []design.NativeSelectOption[int]{
					{Value: batchOverviewSortDefault, Label: batchSortOptionLabel(batchOverviewSortDefault)},
					{Value: batchOverviewSortQuality, Label: batchSortOptionLabel(batchOverviewSortQuality)},
					{Value: batchOverviewSortSpeed, Label: batchSortOptionLabel(batchOverviewSortSpeed)},
				})
			})
		}
		ui.Box().Key("batch-overview-toggle").Style(s.NoShrink(true), siblingPositionTransition()).Children(func() {
			outlineIconButton(pick(r.overviewCollapsed, remixicon.ChevronDown, remixicon.ChevronUp), tr(pick(r.overviewCollapsed, "reports.batch.expand", "reports.batch.collapse"))).
				Expanded(!r.overviewCollapsed).OnClick(func() {
				r.overviewCollapsed = !r.overviewCollapsed
				notifyActiveView()
			})
		})
	})
}

func batchOverviewColumns(facets reportBatchFacets) ([]ui.TableColumn, batchOverviewCols) {
	c := ui.Current()
	speedColTitle := tr(pick(facets.allDecodeSpeed, "common.col.decode_tps", "reports.throughput.output_tokens_per_sec"))
	columns := []ui.TableColumn{
		numericColumnOf(ui.TableColumn{Title: "#", Width: c.Theme().Rem(4.2)}),
		{Title: tr("common.model"), MinWidth: c.Theme().Rem(18)},
		{Title: tr("common.engine"), Width: c.Theme().Rem(10.5), MinWidth: c.Theme().Rem(9.5)},
	}
	cols := batchOverviewCols{bundle: -1, osWin: -1, osLin: -1, osMac: -1}
	if facets.multiBundle {
		cols.bundle = len(columns)
		columns = append(columns, ui.TableColumn{Title: tr("common.task_set"), Width: c.Theme().Rem(9.5), MinWidth: c.Theme().Rem(8.5)})
	}
	cols.quality = len(columns)
	qualityW := c.Theme().Rem(11.5)
	if facets.multiBundle && facets.hasOSOps && !facets.allOSOps {
		qualityW = c.Theme().Rem(22)
	}
	columns = append(columns, numericColumnOf(ui.TableColumn{Title: tr("reports.metrics.answer_pass"), Width: qualityW, MinWidth: qualityW}))
	if facets.allOSOps {
		cols.osWin, cols.osLin, cols.osMac = len(columns), len(columns)+1, len(columns)+2
		columns = append(columns,
			numericColumnOf(ui.TableColumn{Title: tr("common.os.windows"), Width: c.Theme().Rem(8), MinWidth: c.Theme().Rem(7.5)}),
			numericColumnOf(ui.TableColumn{Title: tr("common.os.linux"), Width: c.Theme().Rem(8), MinWidth: c.Theme().Rem(7.5)}),
			numericColumnOf(ui.TableColumn{Title: tr("common.os.macos"), Width: c.Theme().Rem(8), MinWidth: c.Theme().Rem(7.5)}),
		)
	}
	cols.speed, cols.latency, cols.mem = len(columns), len(columns)+1, len(columns)+2
	columns = append(columns,
		numericColumnOf(ui.TableColumn{Title: speedColTitle, Width: c.Theme().Rem(12), MinWidth: c.Theme().Rem(10.5)}),
		numericColumnOf(ui.TableColumn{Title: tr("common.metric.median_latency"), Width: c.Theme().Rem(9.5), MinWidth: c.Theme().Rem(8.5)}),
		numericColumnOf(ui.TableColumn{Title: tr("common.metric.process_memory"), Width: c.Theme().Rem(8.5), MinWidth: c.Theme().Rem(7.5)}),
	)
	return columns, cols
}

func (r *reportViewState) batchOverviewTable(facets reportBatchFacets) {
	c := ui.Current()
	runs := r.index.Runs
	ordered := r.orderedRunIndices(facets)
	columns, cols := batchOverviewColumns(facets)
	r.overview.selectedKey = r.run
	selectableTable(&r.overview, func(row int) any { return ordered[row] }, func(row int) string {
		return reportRunLabelFor(ordered[row], runs[ordered[row]], facets)
	})
	design.ApplyMaterial(ui.Box().Style(s.Width(s.Fill), s.MinWidth(0), s.Overflow(s.Clip)), design.MaterialInset).Children(func() {
		pageTable(&r.overview, tr("reports.batch.aria_label"), columns, len(ordered), func(row, col int) {
			r.renderBatchOverviewCell(cols, facets, ordered[row], col)
		}).Key("report-batch-overview").Style(s.MaxHeight(currentTheme().Space(10)*6 + currentTheme().Space(9)))
	})
	if r.overview.clicked || r.overview.submitted {
		if chosen, ok := r.overview.selectedKey.(int); ok && chosen != r.run {
			r.selectRun(chosen)
			c.Post(notifyActiveView)
		}
	}
}
