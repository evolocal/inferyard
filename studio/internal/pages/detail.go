package pages

import (
	"fmt"
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func runTaskStateKind(task core.RunTask) stateKind {
	if task.Queued && task.State == "starting" {
		return stateNeutral
	}
	if task.Exit != nil {
		switch task.Exit.ExitCode {
		case 0:
			return stateSuccess
		case 2, 3:
			return stateWarning
		case 4:
			return stateDanger
		case 130:
			return stateNeutral
		}
	}
	switch task.State {
	case "starting", "running", "cancelling":
		return stateActive
	case "done":
		return stateSuccess
	case "failed":
		return stateDanger
	case "cancelled":
		return stateWarning
	}
	return stateNeutral
}

func (s *viewState) detailTaskHeaderCard(c *ui.Context, t core.RunTask) bool {
	tok := tokens(c)
	kind := runTaskStateKind(t)
	scale := stateScale(c, kind)
	active := !terminal(t.State) && t.State != "cancelling" && !t.Queued
	var cancelConfirmed bool
	applyMaterial(c, ui.Column(c.Key("detail-task-card")).FillWidth().MinWidth(0).Gap(tok.Space.Rel.Group).Padding(tok.Card.Padding), materialCard).Children(func() {
		hWrap(c, tok.Space.Rel.Group, func() {
			ui.Box(c).Size(36, 36).Radius(tok.Radius.Inset).Shrink(0).
				Background(scale.SubtleBg).Border(1, scale.Border).
				AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				if active {
					dotMatrix(c, dotMatrixOptions{
						Key: "detail-task-active-" + t.TaskId, Pattern: dots.PatternEqualizer, Lattice: dots.LatticeRounded,
						Size: 20, Grid: 5, Color: semanticAccentColor(c, scale), Decorative: true,
					})
				} else {
					components.Icon(c, runTaskIcon(kind)).Size(17, 17).TextColor(semanticAccentColor(c, scale))
				}
			})
			ui.Column(c).Grow(1).MinWidth(180).Gap(tok.Space.Rel.Atomic).Children(func() {
				hWrapCenter(c, tok.Space.Rel.Tight, func() {
					heading(c, benchmarkTaskTitle(c, t), 2)
					locLabel := taskLabelFor(contextLocale(c), t)
					pill := ui.Row(c).MinWidth(taskStatusBadgeMinWidth(c)).Shrink(0).AlignSelf(ui.Center).AlignItems(ui.Center).Justify(ui.Center).Gap(tok.Space.Rel.Atomic).
						Padding(tok.Space.Inset.ControlY, tok.Space.Inset.NestedY).Radius(tok.Radius.Full).
						Background(scale.SubtleBg).Border(1, ui.Color{}).Label(locLabel)
					if c.Preferences().HighContrast {
						pill.Background(tok.Color.Surface).Border(1, scale.Border)
					}
					pill.Children(func() {
						ui.Box(c).Size(10, 10).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() { staticStatusDot(c, scale.Solid) })
						ui.Text(c, locLabel).FontSize(c.Theme().Rem(.86)).FontFeatures("tnum").TextColor(scale.Fg).SingleLine()
					})
				})
				taskIDEl := captionNum(c, t.TaskId).MinWidth(0).SingleLine().TruncateMiddle().Selectable()
				studioTooltipIfTruncated(c, taskIDEl, t.TaskId, t.TaskId, tok.Type.Caption, false)
			})
			wholeRound := !s.remoteView() && s.task.stage != ""
			cancelOption := destructiveOption{
				kind: destructiveCancelRun, id: t.TaskId, label: tr(c, "common.confirm.cancel_run.label"), confirmLabel: tr(c, "common.confirm.cancel_run.confirm"),
				prompt:   cancelRunPrompt(wholeRound),
				disabled: (s.remoteView() && !s.activeNodeOnline()) || (s.busy && s.task.stage == "") || terminal(t.State) || t.State == "cancelling",
			}
			if wholeRound {
				cancelConfirmed = s.dangerIconDestructiveDialog(c, remixicon.Square, cancelOption)
			} else {
				cancelConfirmed = s.dangerIconDestructiveAction(c, remixicon.Square, cancelOption)
			}
		})
		detailRunPathRow(c, "detail-run-path-"+t.TaskId, emptyText(t.RunPath))
		collapseReveal(c, "detail-task-error-"+t.TaskId, t.Error != nil, 0, func() { errorView(c, t.Error) })
	})
	return cancelConfirmed
}

func (s *viewState) detailView(c *ui.Context) {
	tok := tokens(c)
	if s.remoteView() {
		s.refreshRemoteViewedDetail()
	}
	collapseReveal(c, "detail-error-banner", s.detailError != nil, 0, func() {
		errorRecoveryBanner(c, s.detailError, func() {
			refreshIconButton(c, tr(c, "detail.retry_load"), false).OnClick(func() { s.selectTask(s.detailID) })
		})
	})
	if s.detailError != nil && s.detail == nil {
		return
	}
	host := ui.Column(c.Key("detail-view-" + s.detailID)).FillWidth().MinWidth(0).MinHeight(360).Gap(tok.Space.Rel.Section).Transition(sizeHeightTransition(c))
	showLoading := delayedVisible(c, host, "detail-load", s.detail == nil)
	host.Children(func() {
		if s.detail == nil {
			if showLoading {
				detailLoadingSkeleton(c)
			}
			return
		}
		d := s.detail
		s.syncViewedDetailTask(d.Task.TaskId)
		t := s.effectiveLiveTask(s.enrichTaskForDisplay(d.Task))
		if s.detailTaskHeaderCard(c, t) {
			if s.remoteView() {
				s.cancelRemoteTaskByID(t.TaskId)
				return
			}
			if s.task.stage != "" {
				s.newBenchmarkWithSelection(s.engine, s.model)
				return
			}
			id := t.TaskId
			s.work(func() (string, *core.ApiError) {
				_, e := s.cancelRunTask(id)
				return "", e
			})
		}
		s.detailProgressCard(c, d)
		s.resourceViewForTask(c, d.Task, d.Resources)
		s.detailCaseDrawer(c, d)
	})
}

func (s *viewState) activeRunDetailSnapshot() *core.RunTaskDetail {
	task := s.running()
	if task == nil {
		return nil
	}
	if s.activeRunDetail != nil && s.activeRunDetail.Task.TaskId == task.TaskId {
		return s.activeRunDetail
	}
	if s.detail != nil && s.detail.Task.TaskId == task.TaskId {
		return s.detail
	}
	return &core.RunTaskDetail{Task: *task, Progress: s.runProgress}
}

func (s *viewState) inlineRunDetailView(c *ui.Context) {
	d := s.activeRunDetailSnapshot()
	if d == nil {
		return
	}
	s.syncViewedDetailTask(d.Task.TaskId)
	s.inlineDetailCasesCard(c, d)
	s.resourceViewForTask(c, d.Task, d.Resources)
	s.detailCaseDrawer(c, d)
}

func (s *viewState) inlineDetailCasesCard(c *ui.Context, d *core.RunTaskDetail) {
	tok := tokens(c)
	isRunning := !terminal(d.Task.State) && d.Task.State != "cancelling"
	applyMaterial(c, ui.Column(c.Key("inline-detail-cases-card-"+d.Task.TaskId)).FillWidth().MinWidth(0).Gap(tok.Space.Rel.Group).Padding(tok.Card.Padding), materialCard).Children(func() {
		hWrap(c, tok.Space.Rel.Tight, func() {
			heading(c, tr(c, "common.loading.live_progress_title"), 2)
			ui.Box(c).Grow(1)
			if d.Progress != nil {
				detailOutcomeBadges(c, countCaseOutcomes(d.Progress.Cases), d.Progress.Total)
			}
		}).MinHeight(badgeRowMinHeight(c))
		detailRunPathRow(c, "inline-detail-run-path-"+d.Task.TaskId, emptyText(d.Task.RunPath))
		ui.Column(c.Key("inline-detail-progress-body-" + d.Task.TaskId)).FillWidth().MinWidth(0).
			Gap(tok.Space.Rel.Group).Transition(sizeHeightTransition(c)).Children(func() {
			if d.Progress == nil {
				detailWaitingProgressRow(c, "inline-detail-waiting-"+d.Task.TaskId, isRunning)
				return
			}
			s.detailCasesTable(c, d.Progress, isRunning)
		})
	})
}

func (s *viewState) detailProgressCard(c *ui.Context, d *core.RunTaskDetail) {
	tok := tokens(c)
	elapsed := ""
	if !terminal(d.Task.State) && d.Task.State != "cancelling" {
		elapsed = s.formatTaskElapsed(c, emptyText(d.Task.StartedAt))
	}
	applyMaterial(c, ui.Column(c.Key("detail-progress-card-"+d.Task.TaskId)).FillWidth().MinWidth(0).Gap(tok.Space.Rel.Group).Padding(tok.Card.Padding), materialCard).Children(func() {
		hWrap(c, tok.Space.Rel.Tight, func() {
			heading(c, tr(c, "common.loading.live_progress_title"), 2)
			ui.Box(c).Grow(1)
			if elapsed != "" {
				applyMaterial(c, ui.Row(c).AlignItems(ui.Center).Gap(tok.Space.Rel.Atomic).
					Padding(tok.Space.Inset.ControlY, tok.Space.Inset.NestedY), materialSunken).Children(func() {
					components.Icon(c, remixicon.Clock).Size(12, 12).TextColor(tok.Color.FgSecondary).Shrink(0)
					ui.Box(c).MinWidth(elapsedPillMinWidth(c)).Children(func() {
						ui.Text(c, elapsed).FontSize(tok.Type.Caption).FontFeatures("tnum").TextColor(tok.Color.FgPrimary).SingleLine()
					})
				})
			}
		}).MinHeight(badgeRowMinHeight(c))
		ui.Column(c.Key("detail-progress-body-" + d.Task.TaskId)).FillWidth().MinWidth(0).
			Gap(tok.Space.Rel.Group).Transition(sizeHeightTransition(c)).Children(func() {
			s.detailProgress(c, d)
		})
	})
}

func (s *viewState) detailProgress(c *ui.Context, d *core.RunTaskDetail) {
	tok, p := tokens(c), d.Progress
	isRunning := !terminal(d.Task.State) && d.Task.State != "cancelling"
	if p == nil {
		detailWaitingProgressRow(c, "detail-waiting-elapsed-"+d.Task.TaskId, isRunning)
		progressBar(c, -1, tr(c, "detail.progress_bar_label")).Height(10)
		return
	}
	headline, val := progressHeadline(p), progressValue(p.Done, p.Total)
	_, metricLineH := c.MeasureText(0, ui.Span{Text: "100.0%", Size: tok.Type.Metric, Weight: 700, Features: "tnum"})
	headlineMinH := max(float32(28), float32(math.Ceil(float64(metricLineH))))
	pctMinW := tabularSampleWidth(c, "100.0%", tok.Type.Metric, 700)
	ui.Row(c.Key("detail-elapsed-" + d.Task.TaskId)).FillWidth().MinHeight(headlineMinH).Wrap().AlignItems(ui.Center).Gap(tok.Space.Rel.Tight).Children(func() {
		balancedText(c, headline).Bold().FontSize(tok.Type.Section).FontFeatures("tnum")
		ui.Box(c).Grow(1)
		ui.Row(c).MinWidth(pctMinW).Justify(ui.End).Shrink(0).Children(func() {
			if val >= 0 {
				pctColor := stateColor(c, pick(val >= 1, stateSuccess, stateActive))
				ui.Text(c, fmt.Sprintf("%.1f%%", val*100)).Bold().FontSize(tok.Type.Metric).FontFeatures("tnum").TextColor(pctColor).SingleLine()
			}
		})
	})
	progressBar(c, val, tr(c, "detail.progress_bar_label")).Height(10)

	outcomes := countCaseOutcomes(p.Cases)
	applyMaterial(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(tok.Space.Rel.Tight).
		Padding(tok.Space.Inset.NestedY, tok.Space.Inset.NestedX), materialSunken).Children(func() {
		ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if isRunning {
				dotLoader(c, dots.PatternOrbit, 14, tok.Color.Active.Solid, "")
			} else {
				components.Icon(c, remixicon.Play).Size(13, 13).TextColor(tok.Color.FgTertiary)
			}
		})
		truncTextMiddle(c, trf(c, "detail.current_case", "case_id", reportText(emptyText(p.CurrentCaseId))), tok.Type.Caption, 400, tok.Color.FgPrimary, true).Grow(1).MaxWidthPercent(100)
		detailOutcomeBadges(c, outcomes, p.Total)
	})

	s.detailCasesTable(c, p, isRunning)
}

func (s *viewState) detailCasesTable(c *ui.Context, p *core.RunProgress, taskRunning bool) {
	tok := tokens(c)
	const detailCasePageSize = 50
	visibleCases, page, pages := paginateSlice(p.Cases, &s.casesTablePage, detailCasePageSize)
	collapseReveal(c, "detail-cases-pagination", pages > 1, 0, func() {
		renderPagerBar(c, &s.casesTablePage, pages,
			trf(c, "detail.table.page_status", "page", page+1, "totalPages", pages, "count", len(p.Cases)),
			tr(c, "common.pagination.prev_cases"), tr(c, "common.pagination.next_cases"), tok.Control.MD)
	})
	columns := detailCasesColumns(c)
	selectableTable(&s.casesTable, func(i int) any { return visibleCases[i].CaseId }, func(i int) string { return visibleCases[i].CaseId })
	tableLabel := tr(c, "detail.cases_table_label")
	rowCellMinH := max(float32(36)-c.Theme().Space(3), captionLineHeight(c)+tok.Space.Rel.Atomic*2+2)
	insetTableBox(c, "detail-cases-inset", true, func() {
		tbl := pageTable(c, &s.casesTable, tableLabel, columns, len(visibleCases), func(row, col int) {
			renderDetailCaseCell(c, visibleCases[row], col, taskRunning, rowCellMinH)
		}).Label(tableLabel)
		tbl.Height(pick(len(visibleCases) == 0, detailCasesTableHeight(c.Theme(), 0), detailCasesTableMaxHeight))
	})
	if s.casesTable.clicked || s.casesTable.submitted {
		if idx := selectedRow(&s.casesTable, len(visibleCases)); idx >= 0 {
			s.detailCaseID = visibleCases[idx].CaseId
		}
	}
}

func detailCasesColumns(c *ui.Context) []ui.TableColumn {
	rem := c.Theme().Rem
	return []ui.TableColumn{
		{Title: tr(c, "common.col.case"), MinWidth: rem(14)},
		{Title: tr(c, "common.status"), MinWidth: rem(9.5)},
		{Title: tr(c, "common.col.category"), MinWidth: rem(11.5)},
		{Title: tr(c, "common.col.quality"), MinWidth: rem(7.5)},
		{Title: tr(c, "common.duration"), MinWidth: rem(6.5)},
		{Title: tr(c, "detail.col.error_category"), MinWidth: rem(12)},
	}
}

func renderDetailCaseCell(c *ui.Context, item core.CaseProgress, col int, taskRunning bool, rowCellMinH float32) {
	tok := tokens(c)
	switch col {
	case 0:
		caseEl := ui.Text(c, item.CaseId).FontFeatures("tnum").MinWidth(0).SingleLine().TruncateMiddle().Selectable()
		studioTooltipIfTruncated(c, caseEl, item.CaseId, item.CaseId, tok.Type.Body, false)
	case 1:
		live := taskRunning && (item.State == "running" || item.State == "starting")
		inlineBadge(c, stateLabelFor(contextLocale(c), item.State), caseStateKind(item.State), badgeOptions{Size: sizeSM, Style: badgeDot, Live: live})
	case 2:
		renderDetailCaseCategoryCell(c, item)
	case 3:
		renderDetailCaseQualityCell(c, item, rowCellMinH)
	case 4:
		renderDetailCaseDurationCell(c, item)
	case 5:
		renderDetailCaseErrorCell(c, item)
	}
}

func renderDetailCaseCategoryCell(c *ui.Context, item core.CaseProgress) {
	tok := tokens(c)
	rawCat := ""
	if item.Category != nil {
		rawCat = categoryLabelFor(c, *item.Category)
	}
	catDisp := pick(rawCat != "", rawCat, "—")
	catEl := ui.Text(c, catDisp).TextColor(pick(rawCat != "", tok.Color.FgSecondary, tok.Color.FgTertiary)).MinWidth(0).SingleLine().Selectable()
	if rawCat != "" {
		studioTooltipIfTruncated(c, catEl, catDisp, rawCat, tok.Type.Body, false)
	}
}

func renderDetailCaseQualityCell(c *ui.Context, item core.CaseProgress, rowCellMinH float32) {
	qText := caseQualityFor(c, item)
	ui.Row(c).MinHeight(rowCellMinH).AlignItems(ui.Center).Children(func() {
		switch emptyText(item.QualityState) {
		case "pass", "passed":
			smBadge(c, qText, stateSuccess, badgeSoft)
		case "fail", "failed":
			smBadge(c, qText, stateDanger, badgeSoft)
		case "unscorable":
			smBadge(c, qText, stateWarning, badgeSoft)
		default:
			tertiaryCaption(c, qText).SingleLine().Selectable()
		}
	})
}

func renderDetailCaseDurationCell(c *ui.Context, item core.CaseProgress) {
	tok := tokens(c)
	durText := formatDurationMs(item.DurationMs)
	durEl := ui.Text(c, durText).FontFeatures("tnum").
		TextColor(pick(item.DurationMs != nil, tok.Color.FgPrimary, tok.Color.FgTertiary)).MinWidth(0).SingleLine().Selectable()
	if item.DurationMs != nil {
		studioTooltipIfTruncated(c, durEl, durText, durText, tok.Type.Body, false)
	}
}

func renderDetailCaseErrorCell(c *ui.Context, item core.CaseProgress) {
	tok := tokens(c)
	errText := caseErrorCategoryFor(c, item)
	hasErr := item.ErrorCategory != nil && *item.ErrorCategory != ""
	errColor := pick(hasErr, stateScale(c, stateDanger).Fg, tok.Color.FgTertiary)
	hRow(c, tok.Space.Rel.Atomic, func() {
		errEl := ui.Text(c, errText).TextColor(errColor).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().Selectable()
		if hasErr {
			studioTooltipIfTruncated(c, errEl, errText, errText, tok.Type.Body, false)
		}
		components.Icon(c, remixicon.ChevronRight).Size(14, 14).Shrink(0).TextColor(tok.Color.FgTertiary).Role(ui.RoleNone)
	}).MinWidth(0)
}

const detailCasesTableMaxHeight float32 = 300

func detailCasesTableHeight(theme *ui.Theme, rows int) float32 {
	return min(theme.Space(8)+1+theme.Space(8)*float32(max(1, rows)), detailCasesTableMaxHeight)
}
