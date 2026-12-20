package pages

import (
	"inferyard/studio/internal/design"
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func runTaskStateKind(task core.RunTask) design.StateKind {
	if task.Queued && task.State == "starting" {
		return design.StateNeutral
	}
	if task.Exit != nil {
		switch task.Exit.ExitCode {
		case 0:
			return design.StateSuccess
		case 2, 3:
			return design.StateWarning
		case 4:
			return design.StateDanger
		case 130:
			return design.StateNeutral
		}
	}
	switch task.State {
	case "starting", "running", "cancelling":
		return design.StateActive
	case "done":
		return design.StateSuccess
	case "failed":
		return design.StateDanger
	case "cancelled":
		return design.StateWarning
	}
	return design.StateNeutral
}

func (s *viewState) detailTaskHeaderCard(t core.RunTask, onCancel func()) {
	tok := design.TokensOf()
	kind := runTaskStateKind(t)
	scale := design.StateScale(kind)
	active := !terminal(t.State) && t.State != "cancelling" && !t.Queued
	design.ApplyMaterial(ui.Column().Key("detail-task-card").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(tok.Space.Rel.Group), style.Padding(tok.Card.Padding)), design.MaterialCard).Children(func() {
		hWrap(tok.Space.Rel.Group, func() {
			tileAttrs := []style.Attr{
				style.Width(36), style.Height(36), style.Radius(tok.Radius.Inset), style.NoShrink(true),
				style.Background(scale.SubtleBg), style.Align(style.Center), style.Justify(style.Center),
			}
			if currentPreferences().HighContrast {
				tileAttrs = append(tileAttrs, style.BorderWidth(1), style.BorderColor(scale.Border))
			}
			ui.Box().Style(tileAttrs...).Children(func() {
				if active {
					design.DotMatrix(design.DotMatrixOptions{
						Key: "detail-task-active-" + t.TaskId, Pattern: dots.PatternEqualizer, Lattice: dots.LatticeRounded,
						Size: 20, Grid: 5, Color: semanticAccentColor(scale), Decorative: true,
					})
				} else {
					design.Icon(runTaskIcon(kind)).Style(style.Width(17), style.Height(17), style.TextColor(semanticAccentColor(scale)))
				}
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(tok.Space.Rel.Atomic)).Children(func() {
				hWrapCenter(tok.Space.Rel.Tight, func() {
					heading(benchmarkTaskTitle(t), 2)
					locLabel := taskLabelFor(design.ContextLocale(), t)
					pillBg, pillBorder := scale.SubtleBg, style.Transparent
					if currentPreferences().HighContrast {
						pillBg, pillBorder = tok.Color.Surface, scale.Border
					}
					pill := ui.Row().Style(style.MinWidth(taskStatusBadgeMinWidth()), style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center), style.Gap(tok.Space.Rel.Atomic), style.Padding(tok.Space.Inset.ControlY, tok.Space.Inset.NestedY), style.Radius(tok.Radius.Full), style.Background(pillBg), style.BorderWidth(1), style.BorderColor(pillBorder)).Label(locLabel)
					pill.Children(func() {
						ui.Box().Style(style.Width(10), style.Height(10), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() { design.StaticStatusDot(scale.Solid) })
						ui.Text(locLabel).Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(scale.Fg), style.SingleLine(true))
					})
				})
				taskIDEl := captionNum(t.TaskId).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable()
				design.TooltipIfTruncated(taskIDEl, t.TaskId, t.TaskId, tok.Type.Caption, false)
			})
			wholeRound := !s.remoteView() && s.task.stage != ""
			cancelOption := destructiveOption{
				kind: destructiveCancelRun, id: t.TaskId, label: tr("common.confirm.cancel_run.label"), confirmLabel: tr("common.confirm.cancel_run.confirm"),
				prompt:   cancelRunPrompt(wholeRound),
				disabled: (s.remoteView() && !s.activeNodeOnline()) || (s.busy && s.task.stage == "") || terminal(t.State) || t.State == "cancelling",
			}
			if wholeRound {
				s.dangerIconDestructiveDialog(remixicon.Square, cancelOption, onCancel)
			} else {
				s.dangerIconDestructiveAction(remixicon.Square, cancelOption, onCancel)
			}
		})
		detailRunPathRow("detail-run-path-"+t.TaskId, emptyText(t.RunPath))
		collapseReveal("detail-task-error-"+t.TaskId, t.Error != nil, 0, func() { errorView(t.Error) })
	})
}

func (s *viewState) detailView() {
	tok := design.TokensOf()
	if s.remoteView() {
		s.refreshRemoteViewedDetail()
	}
	collapseReveal("detail-error-banner", s.detailError != nil, 0, func() {
		errorRecoveryBanner(s.detailError, func() {
			refreshIconButton(tr("detail.retry_load"), false).OnClick(func() { s.selectTask(s.detailID); s.notify() })
		})
	})
	if s.detailError != nil && s.detail == nil {
		return
	}
	host := ui.Column().Key("detail-view-"+s.detailID).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(360), style.Gap(tok.Space.Rel.Section), sizeHeightTransition())
	showLoading := delayedVisible(host, "detail-load", s.detail == nil)
	host.Children(func() {
		if s.detail == nil {
			if showLoading {
				detailLoadingSkeleton()
			}
			return
		}
		d := s.detail
		s.syncViewedDetailTask(d.Task.TaskId)
		t := s.effectiveLiveTask(s.enrichTaskForDisplay(d.Task))
		s.detailTaskHeaderCard(t, func() {
			if s.remoteView() {
				s.cancelRemoteTaskByID(t.TaskId)
				s.notify()
				return
			}
			if s.task.stage != "" {
				s.newBenchmarkWithSelection(s.engine, s.model)
				s.notify()
				return
			}
			id := t.TaskId
			s.work(func() (string, *core.ApiError) {
				_, e := s.cancelRunTask(id)
				return "", e
			})
			s.notify()
		})
		s.detailProgressCard(d)
		s.resourceViewForTask(d.Task, d.Resources)
		s.detailCaseDrawer(d)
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

func (s *viewState) inlineRunDetailView() {
	d := s.activeRunDetailSnapshot()
	if d == nil {
		return
	}
	s.syncViewedDetailTask(d.Task.TaskId)
	s.inlineDetailCasesCard(d)
	s.resourceViewForTask(d.Task, d.Resources)
	s.detailCaseDrawer(d)
}

func (s *viewState) inlineDetailCasesCard(d *core.RunTaskDetail) {
	tok := design.TokensOf()
	isRunning := !terminal(d.Task.State) && d.Task.State != "cancelling"
	design.ApplyMaterial(ui.Column().Key("inline-detail-cases-card-"+d.Task.TaskId).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(tok.Space.Rel.Group), style.Padding(tok.Card.Padding)), design.MaterialCard).Children(func() {
		hWrap(tok.Space.Rel.Tight, func() {
			heading(tr("common.loading.live_progress_title"), 2)
			ui.Box().Style(style.Grow(1))
			if d.Progress != nil {
				detailOutcomeBadges(countCaseOutcomes(d.Progress.Cases), d.Progress.Total)
			}
		}).Style(style.MinHeight(badgeRowMinHeight()))
		detailRunPathRow("inline-detail-run-path-"+d.Task.TaskId, emptyText(d.Task.RunPath))
		ui.Column().Key("inline-detail-progress-body-"+d.Task.TaskId).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(tok.Space.Rel.Group), sizeHeightTransition()).Children(func() {
			if d.Progress == nil {
				detailWaitingProgressRow("inline-detail-waiting-"+d.Task.TaskId, isRunning)
				return
			}
			s.detailCasesTable(d.Progress, isRunning)
		})
	})
}

func (s *viewState) detailProgressCard(d *core.RunTaskDetail) {
	tok := design.TokensOf()
	var elapsedSig *ui.Signal[string]
	var elapsedStatic string
	if !terminal(d.Task.State) && d.Task.State != "cancelling" {
		elapsedSig, elapsedStatic = s.taskElapsedSignal(emptyText(d.Task.StartedAt), "")
	}
	design.ApplyMaterial(ui.Column().Key("detail-progress-card-"+d.Task.TaskId).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(tok.Space.Rel.Group), style.Padding(tok.Card.Padding)), design.MaterialCard).Children(func() {
		hWrap(tok.Space.Rel.Tight, func() {
			heading(tr("common.loading.live_progress_title"), 2)
			ui.Box().Style(style.Grow(1))
			if elapsedSig != nil || elapsedStatic != "" {
				cardInsetWell(ui.Row().Style(style.Align(style.Center), style.Gap(tok.Space.Rel.Atomic), style.Padding(tok.Space.Inset.ControlY, tok.Space.Inset.NestedY))).Children(func() {
					design.Icon(remixicon.Clock).Style(style.Width(12), style.Height(12), style.TextColor(tok.Color.FgSecondary), style.NoShrink(true))
					ui.Box().Style(style.MinWidth(elapsedPillMinWidth())).Children(func() {
						attrs := []style.Attr{style.FontSize(tok.Type.Caption), style.FontFeatures("tnum"), style.TextColor(tok.Color.FgPrimary), style.SingleLine(true)}
						if elapsedSig != nil {
							ui.Textf("%s", elapsedSig).Style(attrs...)
						} else {
							ui.Text(elapsedStatic).Style(attrs...)
						}
					})
				})
			}
		}).Style(style.MinHeight(badgeRowMinHeight()))
		ui.Column().Key("detail-progress-body-"+d.Task.TaskId).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(tok.Space.Rel.Group), sizeHeightTransition()).Children(func() {
			s.detailProgress(d)
		})
	})
}

func (s *viewState) detailProgress(d *core.RunTaskDetail) {
	c := ui.Current()
	tok, p := design.TokensOf(), d.Progress
	isRunning := !terminal(d.Task.State) && d.Task.State != "cancelling"
	if p == nil {
		detailWaitingProgressRow("detail-waiting-elapsed-"+d.Task.TaskId, isRunning)
		progressBar(-1, tr("detail.progress_bar_label")).Style(style.Height(10))
		return
	}
	headline, val := progressHeadline(p), progressValue(p.Done, p.Total)
	metricLineH := c.ShapeText("100.0%", style.Of(style.FontSize(tok.Type.Metric), style.FontWeight(700), style.FontFeatures("tnum")), 0).Height
	headlineMinH := max(float32(28), float32(math.Ceil(float64(metricLineH))))
	pctMinW := tabularSampleWidth("100.0%", tok.Type.Metric, 700)
	ui.Row().Key("detail-elapsed-"+d.Task.TaskId).Style(style.Width(style.Fill), style.MinHeight(headlineMinH), style.Wrap(true), style.Align(style.Center), style.Gap(tok.Space.Rel.Tight)).Children(func() {
		balancedText(headline).Style(style.FontWeight(style.Bold), style.FontSize(tok.Type.Section), style.FontFeatures("tnum"))
		ui.Box().Style(style.Grow(1))
		ui.Row().Style(style.MinWidth(pctMinW), style.Justify(style.End), style.NoShrink(true)).Children(func() {
			if val >= 0 {
				pctColor := design.TokensOf().State.ForKind(pick(val >= 1, design.StateSuccess, design.StateActive))
				ui.Textf("%.1f%%", val*100).Style(style.FontWeight(style.Bold), style.FontSize(tok.Type.Metric), style.FontFeatures("tnum"), style.TextColor(pctColor), style.SingleLine(true))
			}
		})
	})
	progressBar(val, tr("detail.progress_bar_label")).Style(style.Height(10))

	outcomes := countCaseOutcomes(p.Cases)
	cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(tok.Space.Rel.Tight), style.Padding(tok.Space.Inset.NestedY, tok.Space.Inset.NestedX))).Children(func() {
		ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if isRunning {
				design.DotLoader(dots.PatternOrbit, 14, tok.Color.Active.Solid, "")
			} else {
				design.Icon(remixicon.Play).Style(style.Width(13), style.Height(13), style.TextColor(tok.Color.FgTertiary))
			}
		})
		truncTextMiddle(trf("detail.current_case", "case_id", reportText(emptyText(p.CurrentCaseId))), tok.Type.Caption, 400, tok.Color.FgPrimary, true).Style(style.Grow(1), style.MaxWidth(style.Percent(100)))
		detailOutcomeBadges(outcomes, p.Total)
	})

	s.detailCasesTable(p, isRunning)
}

func (s *viewState) detailCasesTable(p *core.RunProgress, taskRunning bool) {
	c := ui.Current()
	tok := design.TokensOf()
	const detailCasePageSize = 50
	visibleCases, page, pages := paginateSlice(p.Cases, &s.casesTablePage, detailCasePageSize)
	collapseReveal("detail-cases-pagination", pages > 1, 0, func() {
		renderPagerBar(&s.casesTablePage, pages,
			trf("detail.table.page_status", "page", page+1, "totalPages", pages, "count", len(p.Cases)),
			tr("common.pagination.prev_cases"), tr("common.pagination.next_cases"), tok.Control.MD)
	})
	columns := detailCasesColumns()
	selectableTable(&s.casesTable, func(i int) any { return visibleCases[i].CaseId }, func(i int) string { return visibleCases[i].CaseId })
	tableLabel := tr("detail.cases_table_label")
	rowCellMinH := max(float32(36)-currentTheme().Space(3), captionLineHeight()+tok.Space.Rel.Atomic*2+2)
	insetTableBox("detail-cases-inset", true, func() {
		pageTable(&s.casesTable, tableLabel, columns, len(visibleCases), func(row, col int) {
			renderDetailCaseCell(visibleCases[row], col, taskRunning, rowCellMinH)
		}).Style(style.Height(pick(len(visibleCases) == 0, detailCasesTableHeight(c.Theme(), 0), detailCasesTableMaxHeight))).Label(tableLabel)
	})
	if s.casesTable.clicked || s.casesTable.submitted {
		if idx := selectedRow(&s.casesTable, len(visibleCases)); idx >= 0 {
			s.detailCaseID = visibleCases[idx].CaseId
		}
	}
}

func detailCasesColumns() []ui.TableColumn {
	rem := currentTheme().Rem
	return []ui.TableColumn{
		{Title: tr("common.col.case"), MinWidth: rem(14)},
		{Title: tr("common.status"), MinWidth: rem(9.5)},
		{Title: tr("common.col.category"), MinWidth: rem(11.5)},
		{Title: tr("common.col.quality"), MinWidth: rem(7.5)},
		numericColumnOf(ui.TableColumn{Title: tr("common.duration"), MinWidth: rem(6.5)}),
		{Title: tr("detail.col.error_category"), MinWidth: rem(12)},
	}
}

func renderDetailCaseCell(item core.CaseProgress, col int, taskRunning bool, rowCellMinH float32) {
	tok := design.TokensOf()
	switch col {
	case 0:
		caseEl := ui.Text(item.CaseId).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable()
		design.TooltipIfTruncated(caseEl, item.CaseId, item.CaseId, tok.Type.Body, false)
	case 1:
		live := taskRunning && (item.State == "running" || item.State == "starting")
		inlineBadge(stateLabelFor(design.ContextLocale(), item.State), caseStateKind(item.State), badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: live})
	case 2:
		renderDetailCaseCategoryCell(item)
	case 3:
		renderDetailCaseQualityCell(item, rowCellMinH)
	case 4:
		renderDetailCaseDurationCell(item)
	case 5:
		renderDetailCaseErrorCell(item)
	}
}

func renderDetailCaseCategoryCell(item core.CaseProgress) {
	tok := design.TokensOf()
	rawCat := ""
	if item.Category != nil {
		rawCat = categoryLabelFor(*item.Category)
	}
	catDisp := pick(rawCat != "", rawCat, "—")
	catEl := ui.Text(catDisp).Style(style.TextColor(pick(rawCat != "", tok.Color.FgSecondary, tok.Color.FgTertiary)), style.MinWidth(0), style.SingleLine(true)).Selectable()
	if rawCat != "" {
		design.TooltipIfTruncated(catEl, catDisp, rawCat, tok.Type.Body, false)
	}
}

func renderDetailCaseQualityCell(item core.CaseProgress, rowCellMinH float32) {
	qText := caseQualityFor(item)
	ui.Row().Style(style.MinHeight(rowCellMinH), style.Align(style.Center)).Children(func() {
		switch emptyText(item.QualityState) {
		case "pass", "passed":
			smBadge(qText, design.StateSuccess, badgeSoft)
		case "fail", "failed":
			smBadge(qText, design.StateDanger, badgeSoft)
		case "unscorable":
			smBadge(qText, design.StateWarning, badgeSoft)
		default:
			tertiaryCaption(qText).Style(style.SingleLine(true)).Selectable()
		}
	})
}

func renderDetailCaseDurationCell(item core.CaseProgress) {
	tok := design.TokensOf()
	durText := formatDurationMs(item.DurationMs)
	durEl := ui.Text(durText).Style(style.FontFeatures("tnum"), style.TextColor(pick(item.DurationMs != nil, tok.Color.FgPrimary, tok.Color.FgTertiary)), style.MinWidth(0), style.SingleLine(true)).Selectable()
	if item.DurationMs != nil {
		design.TooltipIfTruncated(durEl, durText, durText, tok.Type.Body, false)
	}
}

func renderDetailCaseErrorCell(item core.CaseProgress) {
	tok := design.TokensOf()
	errText := caseErrorCategoryFor(item)
	hasErr := item.ErrorCategory != nil && *item.ErrorCategory != ""
	errColor := pick(hasErr, design.StateScale(design.StateDanger).Fg, tok.Color.FgTertiary)
	hRow(tok.Space.Rel.Atomic, func() {
		errEl := ui.Text(errText).Style(style.TextColor(errColor), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable()
		if hasErr {
			design.TooltipIfTruncated(errEl, errText, errText, tok.Type.Body, false)
		}
		design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(tok.Color.FgTertiary)).Role(ui.RoleNone)
	}).Style(style.MinWidth(0))
}

const detailCasesTableMaxHeight float32 = 300

func detailCasesTableHeight(theme *ui.Theme, rows int) float32 {
	return min(theme.Space(8)+1+theme.Space(8)*float32(max(1, rows)), detailCasesTableMaxHeight)
}
