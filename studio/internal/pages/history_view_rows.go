package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func historyTableColumns() []ui.TableColumn {
	c := ui.Current()
	rem := c.Theme().Rem
	return []ui.TableColumn{
		{Title: tr("common.model"), MinWidth: rem(22)},
		{Title: tr("common.task_set"), Width: rem(9.5), MinWidth: rem(8.5)},
		{Title: tr("common.status"), Width: rem(11), MinWidth: rem(9.5)},
		numericColumnOf(ui.TableColumn{Title: tr("common.metric.score"), Width: rem(11.5), MinWidth: rem(10)}),
		numericColumnOf(ui.TableColumn{Title: tr("dashboard.history.col_started"), Width: rem(14.5), MinWidth: rem(13)}),
	}
}

func (s *viewState) renderHistoryTable(filtered []core.RunSummary) {
	c := ui.Current()
	lookup, openedSweepFromBadge := s.buildSweepRunLookup(), false
	selectableTable(&s.historyTable, func(i int) any { return filtered[i].Path }, func(i int) string { return filtered[i].RunId })
	tableLabel := tr("dashboard.history.table_label")
	pageTable(&s.historyTable, tableLabel, historyTableColumns(), len(filtered), func(row, col int) {
		s.renderHistoryTableCell(filtered[row], col, lookup, &openedSweepFromBadge)
	}).Key("history-table").Style(style.MaxHeight(c.Theme().Space(10)*10 + c.Theme().Space(9))).Label(tableLabel)
	if !openedSweepFromBadge && s.openedSweepID() == "" && (s.historyTable.clicked || s.historyTable.submitted) {
		if idx := selectedRow(&s.historyTable, len(filtered)); idx >= 0 {
			s.openHistoryRunDetail(filtered[idx].Path)
		}
	}
}

func (s *viewState) renderHistoryTableCell(r core.RunSummary, col int, lookup sweepRunLookup, openedSweep *bool) {
	switch col {
	case 0:
		s.renderHistoryModelCell(r)
	case 1:
		renderHistoryBundleCell(r)
	case 2:
		s.renderHistoryStatusCell(r, lookup, openedSweep)
	case 3:
		renderHistoryScoreCell(r)
	case 4:
		renderHistoryStartedCell(r)
	}
}

func (s *viewState) renderHistoryModelCell(r core.RunSummary) {
	t := design.TokensOf()
	modelTitle := historyModel(r)
	hCenter(t.Space.Rel.Tight, func() {
		modelIconBox(s.modelIconHint(modelTitle), 22, t.Radius.XS)
		mdlEl := ui.Text(modelTitle).Style(style.FontWeight(style.Bold), style.SingleLine(true), style.Grow(1), style.MinWidth(0)).TruncateMiddle()
		design.TooltipIfTruncated(mdlEl, modelTitle, modelTitle, t.Type.Body, true)
		computeBackendBadge(emptyText(r.Backend))
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func renderHistoryBundleCell(r core.RunSummary) {
	bundleDisp := historyBundleDisplay(r)
	bEl := ui.Text(bundleDisp).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
	if bundleDisp != "—" {
		design.TooltipIfTruncated(bEl, bundleDisp, bundleDisp, design.TokensOf().Type.Body, false)
	}
}

func (s *viewState) renderHistoryStatusCell(r core.RunSummary, lookup sweepRunLookup, openedSweep *bool) {
	t, loc := design.TokensOf(), design.ContextLocale()
	sid, resumable := lookup.sweepIDForRun(r), s.canResumeHistoryRun(r)
	// Avoid nesting a horizontal scroll container inside historyTable's dual-axis scroll viewport;
	// keep badges inline in a clipped row so horizontal trackpad gestures scroll the table cleanly.
	ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Overflow(style.ClipX)).Children(func() {
		smBadge(stateLabelFor(loc, r.Status), historyStatusKind(r.Status), badgeDot)
		if sid != "" {
			sweepHistoryBadge("history-sweep-"+r.Path, func() {
				*openedSweep = true
				s.openSweepFromHistory(sid, true)
				s.notify()
			})
		}
		if resumable {
			smBadge(tr("dashboard.history.badge_resumable"), design.StateWarning, badgeSoft)
		}
	})
}

func renderHistoryScoreCell(r core.RunSummary) {
	scoreStr := runScore(r)
	scoreEl := ui.Text(scoreStr).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true))
	design.TooltipIfTruncated(scoreEl, scoreStr, scoreStr, design.TokensOf().Type.Body, false)
}

func renderHistoryStartedCell(r core.RunSummary) {
	c := ui.Current()
	t := design.TokensOf()
	fullTS := historyStarted(r)
	tsRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic))
	colAvailW := max(float32(60), containerWidth(tsRow, c.Theme().Rem(12.5))-14-t.Space.Rel.Atomic)
	shownTS := compactTimestamp(fullTS, t.Type.Caption, colAvailW)
	tsRow.Children(func() {
		tsEl := ui.Text(shownTS).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.Shrink(1), style.MinWidth(0), style.SingleLine(true))
		if fullTS != "—" {
			design.TooltipIfTruncated(tsEl, shownTS, fullTS, t.Type.Caption, false)
		}
		design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
	})
}

func (s *viewState) renderHistoryDrawerBody(run core.RunSummary, sweepID string, sweepAmbiguous bool) {
	s.renderHistoryDrawerStatusRow(run, sweepID)
	metricsWell := renderHistoryDrawerMetricsWell(run)
	s.renderRunCommunityShare(metricsWell, run)
	cardDivider()
	s.renderHistoryDrawerDetails(run, sweepID, sweepAmbiguous)
}

func (s *viewState) renderHistoryDrawerStatusRow(run core.RunSummary, sweepID string) {
	t, loc := design.TokensOf(), design.ContextLocale()
	sealedLabel := tr(pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed"))
	sealedKind := pick(run.Sealed, design.StateInfo, design.StateWarning)
	hWrapCenter(t.Space.Rel.Atomic, func() {
		smBadge(stateLabelFor(loc, run.Status), historyStatusKind(run.Status), badgeDot)
		smBadge(sealedLabel, sealedKind, badgeSoft)
		if sweepID != "" {
			sweepHistoryBadge("history-drawer-sweep-"+run.Path, func() {
				s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory)
				s.notify()
			})
		}
	})
}

func renderHistoryDrawerMetricsWell(run core.RunSummary) ui.Element {
	t := design.TokensOf()
	stacked := contentColumns(180, 2) == 1
	metrics := []struct{ label, value string }{
		{tr("common.metric.score"), runScore(run)},
		{tr("common.duration"), runDuration(run)},
	}
	var container ui.Element
	div := cardVerticalDivider
	if stacked {
		container = ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))
		div = cardDivider
	} else {
		container = ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Stretch), style.Gap(0))
	}
	well := cardInsetWell(container)
	well.Children(func() {
		for i, m := range metrics {
			if i > 0 {
				div()
			}
			cellAttrs := []style.Attr{style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)}
			if stacked {
				cellAttrs = append(cellAttrs, style.Width(style.Fill))
			} else {
				cellAttrs = append(cellAttrs, style.Grow(1), style.Basis(0))
			}
			ui.Column().Style(cellAttrs...).Children(func() {
				lblEl := ui.Text(m.label).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
				design.TooltipIfTruncated(lblEl, m.label, m.label, t.Type.Caption, false)
				valEl := ui.Text(m.value).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Metric), style.FontFeatures("tnum"), style.TextColor(pick(m.value == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.MinWidth(0), style.SingleLine(true)).Selectable()
				design.TooltipIfTruncated(valEl, m.value, m.value, t.Type.Metric, true)
			})
		}
	})
	return well
}

func (s *viewState) historyModeDisplay(run core.RunSummary, sweepID string, sweepAmbiguous bool) (string, string) {
	if sweepID != "" {
		return trf("sweep.history.mode", "id", truncateCodeGroups(sweepID, 1, 1)), sweepID
	}
	switch {
	case s.findBatchForHistoryRun(run.Path) != nil:
		batch := s.findBatchForHistoryRun(run.Path)
		return trf("dashboard.history.batch_header", "id", batch.BatchId, "status", aggregateStatus(batch.Runs)), ""
	case run.BatchId != nil && *run.BatchId != "":
		return *run.BatchId, ""
	case sweepAmbiguous:
		return tr("sweep.history.mode_ambiguous"), ""
	case s.sweepsError != nil || s.sweepsPartial:
		return tr("sweep.history.mode_unknown"), ""
	default:
		return tr("dashboard.history.mode_standalone"), ""
	}
}

func (s *viewState) renderHistoryDrawerDetails(run core.RunSummary, sweepID string, sweepAmbiguous bool) {
	t, loc := design.TokensOf(), design.ContextLocale()
	sealedLabel := tr(pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed"))
	evidenceVal := sealedLabel
	if comp := strings.TrimSpace(emptyText(run.Completeness)); comp != "" && comp != run.Status {
		evidenceVal = sealedLabel + " · " + stateLabelFor(loc, comp)
	}
	engineLabel := strings.TrimSpace(emptyText(run.Engine))
	backendLabel := core.ComputeBackendLabel(emptyText(run.Backend))
	modeVal, modeTip := s.historyModeDisplay(run, sweepID, sweepAmbiguous)

	engineItem := factGridItem{
		Label:   tr("common.engine"),
		Value:   cmp.Or(engineLabel, "—"),
		Subtext: backendLabel,
	}
	if engineLabel != "" {
		engHint := s.engineIconHint(engineLabel)
		engineItem.Leading = func() { renderBrandEngineIcon(engHint, 14, t.Color.FgSecondary) }
	}
	modeItem := factGridItem{Label: tr("dashboard.history.mode_label"), Value: modeVal}
	if modeTip != "" {
		modeItem.ValueNode = func() {
			valEl := ui.Text(modeVal).Style(style.FontSize(t.Type.Body), style.FontWeight(500), style.TextColor(t.Color.FgPrimary), style.MinWidth(0)).Selectable()
			design.TooltipIfTruncated(valEl, modeVal, modeTip, t.Type.Body, false)
		}
	}

	items := []factGridItem{
		{Label: tr("common.task_set"), Value: historyBundleDisplay(run)},
		engineItem,
		modeItem,
		{Label: tr("dashboard.history.evidence_label"), Value: evidenceVal},
		{Label: tr("dashboard.history.col_started"), Value: historyStarted(run), Monospace: true},
	}
	if fin := strings.TrimSpace(emptyText(run.FinishedAt)); fin != "" {
		items = append(items, factGridItem{
			Label: tr("dashboard.history.col_finished"), Value: formatTimestamp(fin), Monospace: true,
		})
	}
	if run.StopReason != nil && strings.TrimSpace(*run.StopReason) != "" {
		items = append(items, factGridItem{
			Label: tr("common.stop_reason"), Value: stopReasonLabelFor(*run.StopReason),
		})
	}
	items = append(items, factGridItem{
		Label: tr("dashboard.history.run_path_label"), Value: run.Path,
		FullWidth: true, SingleLine: true, Copyable: true,
	})
	factGrid(items, factGridOptions{MaxCols: 3, MinColWidth: 140})
}

type historyDrawerTool struct {
	icon     func() *ui.SVG
	label    string
	tooltip  string
	disabled bool
	onClick  func()
}

func (s *viewState) buildHistoryDrawerTools(run core.RunSummary, sweepID string) []historyDrawerTool {
	loc := design.ContextLocale()
	var tools []historyDrawerTool
	if !s.remoteView() && strings.TrimSpace(run.Path) != "" {
		runPath := run.Path
		tools = append(tools, historyDrawerTool{
			icon:    remixicon.FolderOpen,
			label:   tr("models.card.open_dir_action"),
			tooltip: tr("models.card.open_dir_action"),
			onClick: func() {
				if err := openLogPathFunc(runPath); err != nil {
					s.failure = &core.ApiError{Code: "io_error", Message: err.Error()}
					s.failurePage = s.selected
				}
			},
		})
	}
	if s.canResumeHistoryRun(run) {
		tools = append(tools, historyDrawerTool{
			icon:     remixicon.Play,
			label:    tr("dashboard.history.resume_button"),
			tooltip:  tr("dashboard.history.resume_button"),
			disabled: s.busy,
			onClick: func() {
				source := run
				s.historyDetailPath, s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = "", &source, false, "", ""
			},
		})
	} else if run.BatchId != nil && run.Status != "complete" && run.Status != "completed" {
		tools = append(tools, historyDrawerTool{
			icon:     remixicon.Play,
			label:    tr("dashboard.history.resume_button"),
			tooltip:  tr("dashboard.history.not_resumable"),
			disabled: true,
		})
	}
	rerunBlocked := ""
	if s.environmentMissing() {
		rerunBlocked = l10n.T(loc, "shell.nav.new_task_hint.env_missing")
	} else if s.roundWorkActive() {
		rerunBlocked = l10n.T(loc, "shell.nav.new_task_hint.round_active")
	}
	tools = append(tools, historyDrawerTool{
		icon:     remixicon.RotateCw,
		label:    tr("dashboard.history.rerun_same"),
		tooltip:  cmp.Or(rerunBlocked, tr("dashboard.history.rerun_same")),
		disabled: rerunBlocked != "",
		onClick: func() {
			s.rerunFromHistoryRun(run)
		},
	})
	if task := s.findTaskForHistoryRun(run); task != nil {
		taskID := task.TaskId
		tools = append(tools, historyDrawerTool{
			icon:    remixicon.Info,
			label:   tr("dashboard.history.live_detail"),
			tooltip: tr("dashboard.history.live_detail"),
			onClick: func() {
				s.historyDetailPath = ""
				s.selectTask(taskID)
				s.selected = "benchmarks"
			},
		})
	}
	if sweepID != "" {
		tools = append(tools, historyDrawerTool{
			icon:    remixicon.SlidersHorizontal,
			label:   tr("sweep.history.open_batch"),
			tooltip: tr("sweep.history.open_batch"),
			onClick: func() {
				s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory)
			},
		})
	}
	return tools
}

func (s *viewState) renderHistoryDrawerToolButton(tool historyDrawerTool) {
	if tool.disabled {
		iconButtonWithTooltip(tool.tooltip, func() ui.Element {
			return outlineIconButton(tool.icon, "").Label(tool.label).Disabled(true)
		})
		return
	}
	outlineIconButton(tool.icon, tool.tooltip).Label(tool.label).OnClick(func() {
		if tool.onClick != nil {
			tool.onClick()
		}
		s.notify()
	})
}

func (s *viewState) renderHistoryDrawerHeaderTools(run core.RunSummary, sweepID string) {
	tools := s.buildHistoryDrawerTools(run, sweepID)
	if len(tools) <= 3 {
		for _, tool := range tools {
			s.renderHistoryDrawerToolButton(tool)
		}
		return
	}
	for _, tool := range tools[:2] {
		s.renderHistoryDrawerToolButton(tool)
	}
	overflow := make([]moreMenuItem, 0, len(tools)-2)
	for _, tool := range tools[2:] {
		overflow = append(overflow, moreMenuItem{
			Label:    tool.label,
			Icon:     tool.icon,
			Disabled: tool.disabled,
			OnClick:  tool.onClick,
		})
	}
	moreMenuButton(moreMenuOptions{
		ID:    "history-drawer-more-" + run.Path,
		Items: overflow,
	})
}

func (s *viewState) renderHistoryDrawerFooter(run core.RunSummary) {
	if repID := s.findReportForRun(run); repID != "" {
		leadingIconButton(design.ButtonPrimary, remixicon.Eye, tr("common.action.view_report")).OnClick(func() {
			s.historyDetailPath = ""
			s.openReport(repID)
			s.notify()
		})
		return
	}
	leadingIconButton(design.ButtonPrimary, remixicon.FileText, tr("reports.dialog.create")).
		Disabled(s.busy || s.actionBusy("create-report")).
		OnClick(func() {
			s.historyDetailPath = ""
			s.createReportFromPaths([]string{run.Path})
			s.notify()
		})
}
