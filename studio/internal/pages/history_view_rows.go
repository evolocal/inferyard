package pages

import (
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func historyTableColumns(c *ui.Context) []ui.TableColumn {
	rem := c.Theme().Rem
	return []ui.TableColumn{
		{Title: tr(c, "common.model"), MinWidth: rem(18)},
		{Title: tr(c, "common.task_set"), MinWidth: rem(11)},
		{Title: tr(c, "common.status"), MinWidth: rem(15)},
		{Title: tr(c, "common.metric.score"), MinWidth: rem(13.5)},
		{Title: tr(c, "dashboard.history.col_started"), MinWidth: rem(12.5)},
	}
}

func (s *viewState) renderHistoryTable(c *ui.Context, filtered []core.RunSummary) {
	lookup, openedSweepFromBadge := s.buildSweepRunLookup(), false
	selectableTable(&s.historyTable, func(i int) any { return filtered[i].Path }, func(i int) string { return filtered[i].RunId })
	c.Key("history-table")
	tableLabel := tr(c, "dashboard.history.table_label")
	pageTable(c, &s.historyTable, tableLabel, historyTableColumns(c), len(filtered), func(row, col int) {
		s.renderHistoryTableCell(c, filtered[row], col, lookup, &openedSweepFromBadge)
	}).MaxHeight(c.Theme().Space(10)*10 + c.Theme().Space(9)).Label(tableLabel)
	if !openedSweepFromBadge && s.openedSweepID() == "" && (s.historyTable.clicked || s.historyTable.submitted) {
		if idx := selectedRow(&s.historyTable, len(filtered)); idx >= 0 {
			s.openHistoryRunDetail(filtered[idx].Path)
		}
	}
}

func (s *viewState) renderHistoryTableCell(c *ui.Context, r core.RunSummary, col int, lookup sweepRunLookup, openedSweep *bool) {
	switch col {
	case 0:
		s.renderHistoryModelCell(c, r)
	case 1:
		renderHistoryBundleCell(c, r)
	case 2:
		s.renderHistoryStatusCell(c, r, lookup, openedSweep)
	case 3:
		renderHistoryScoreCell(c, r)
	case 4:
		renderHistoryStartedCell(c, r)
	}
}

func (s *viewState) renderHistoryModelCell(c *ui.Context, r core.RunSummary) {
	t := tokens(c)
	modelTitle := historyModel(r)
	hCenter(c, t.Space.Rel.Tight, func() {
		modelIconBox(c, s.modelIconHint(modelTitle), 22, t.Radius.XS)
		mdlEl := ui.Text(c, modelTitle).Bold().SingleLine().TruncateMiddle().Grow(1).MinWidth(0)
		studioTooltipIfTruncated(c, mdlEl, modelTitle, modelTitle, t.Type.Body, true)
		computeBackendBadge(c, emptyText(r.Backend))
	}).FillWidth().MinWidth(0)
}

func renderHistoryBundleCell(c *ui.Context, r core.RunSummary) {
	bundleDisp := historyBundleDisplay(r)
	bEl := ui.Text(c, bundleDisp).MinWidth(0).SingleLine().TruncateMiddle()
	if bundleDisp != "—" {
		studioTooltipIfTruncated(c, bEl, bundleDisp, bundleDisp, tokens(c).Type.Body, false)
	}
}

func (s *viewState) renderHistoryStatusCell(c *ui.Context, r core.RunSummary, lookup sweepRunLookup, openedSweep *bool) {
	t, loc := tokens(c), contextLocale(c)
	sid, resumable := lookup.sweepIDForRun(r), s.canResumeHistoryRun(r)
	// Avoid nesting a horizontal scroll container inside historyTable's dual-axis scroll viewport;
	// keep badges inline in a clipped row so horizontal trackpad gestures scroll the table cleanly.
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).ClipX().Children(func() {
		smBadge(c, stateLabelFor(loc, r.Status), historyStatusKind(r.Status), badgeDot)
		if sid != "" && sweepHistoryBadgeClicked(c, "history-sweep-"+r.Path) {
			*openedSweep = true
			s.openSweepFromHistory(sid, true)
		}
		if resumable {
			smBadge(c, tr(c, "dashboard.history.badge_resumable"), stateWarning, badgeSoft)
		}
	})
}

func renderHistoryScoreCell(c *ui.Context, r core.RunSummary) {
	scoreStr := runScore(r)
	scoreEl := ui.Text(c, scoreStr).FontFeatures("tnum").MinWidth(0).SingleLine()
	studioTooltipIfTruncated(c, scoreEl, scoreStr, scoreStr, tokens(c).Type.Body, false)
}

func renderHistoryStartedCell(c *ui.Context, r core.RunSummary) {
	t := tokens(c)
	fullTS := historyStarted(r)
	tsRow := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic)
	colAvailW := max(float32(60), containerWidth(c, tsRow, c.Theme().Rem(12.5))-14-t.Space.Rel.Atomic)
	shownTS := compactTimestamp(c, fullTS, t.Type.Caption, colAvailW)
	tsRow.Children(func() {
		tsEl := ui.Text(c, shownTS).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).Grow(1).MinWidth(0).SingleLine()
		if fullTS != "—" {
			studioTooltipIfTruncated(c, tsEl, shownTS, fullTS, t.Type.Caption, false)
		}
		components.Icon(c, remixicon.ChevronRight).Size(14, 14).Shrink(0).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
	})
}

func (s *viewState) renderHistoryRunDrawerContent(c *ui.Context, run core.RunSummary) {
	sweepID, sweepAmbiguous := s.sweepAttributionForRun(run)
	drawerScrollScaffold(c, "history-drawer-scroll-"+run.Path, func() {
		s.renderHistoryDrawerBody(c, run, sweepID, sweepAmbiguous)
	}, func() {
		s.renderHistoryDrawerActions(c, run, sweepID)
	})
}

func (s *viewState) renderHistoryDrawerBody(c *ui.Context, run core.RunSummary, sweepID string, sweepAmbiguous bool) {
	t := tokens(c)
	s.renderHistoryDrawerHero(c, run, sweepID)
	metrics := ui.Grid(c).Columns(pick(compactLayout(c), 1, 2)).Gap(t.Space.Rel.Tight)
	metrics.Children(func() {
		metricCard(c, tr(c, "common.metric.score"), runScore(run), "", "")
		metricCard(c, tr(c, "common.duration"), runDuration(run), "", "")
	})
	s.renderRunCommunityShare(c, metrics, run)
	s.renderHistoryDrawerDetails(c, run, sweepID, sweepAmbiguous)
}

func (s *viewState) renderHistoryDrawerHero(c *ui.Context, run core.RunSummary, sweepID string) {
	t, loc := tokens(c), contextLocale(c)
	modelTitle, bundleLabel := historyModel(run), historyBundleDisplay(run)
	engineLabel := strings.TrimSpace(emptyText(run.Engine))
	sealedLabel := tr(c, pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed"))
	sealedKind := pick(run.Sealed, stateInfo, stateWarning)

	applyMaterial(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Group).Padding(t.Card.Padding), materialSunken).Children(func() {
		modelIconBox(c, s.modelIconHint(modelTitle), 36, t.Radius.SM)
		vGrow(c, t.Space.Rel.Atomic, func() {
			heroEl := ui.Text(c, modelTitle).Bold().FontSize(t.Type.CardTitle).MinWidth(0).MaxLines(2).Selectable()
			studioTooltipIfTruncated(c, heroEl, modelTitle, modelTitle, t.Type.CardTitle, true)
			hWrapCenter(c, t.Space.Rel.Atomic, func() {
				if bundleLabel != "—" {
					smBadge(c, bundleLabel, stateNeutral, badgeOutline)
				}
				if engineLabel != "" {
					s.enginePill(c, engineLabel)
				}
				computeBackendBadge(c, emptyText(run.Backend))
				smBadge(c, stateLabelFor(loc, run.Status), historyStatusKind(run.Status), badgeDot)
				if sweepID != "" && sweepHistoryBadgeClicked(c, "history-drawer-sweep-"+run.Path) {
					s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory)
					return
				}
				smBadge(c, sealedLabel, sealedKind, badgeSoft)
			})
		})
	})
}

func (s *viewState) renderHistoryDrawerDetails(c *ui.Context, run core.RunSummary, sweepID string, sweepAmbiguous bool) {
	t, loc := tokens(c), contextLocale(c)
	sealedLabel := tr(c, pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed"))
	applyMaterial(c, ui.Column(c).FillWidth().Gap(0).Padding(t.Space.Inset.NestedY, t.Card.Padding), materialCard).Children(func() {
		keyValueRow(c, tr(c, "dashboard.history.col_run_id"), run.RunId, true)
		reportKVDivider(c)
		s.renderHistoryModeRow(c, run, sweepID, sweepAmbiguous)
		reportKVDivider(c)
		evidenceVal := sealedLabel
		if comp := strings.TrimSpace(emptyText(run.Completeness)); comp != "" {
			evidenceVal = sealedLabel + " · " + stateLabelFor(loc, comp)
		}
		keyValueRow(c, tr(c, "dashboard.history.evidence_label"), evidenceVal, false)
		reportKVDivider(c)
		keyValueRow(c, tr(c, "dashboard.history.col_started"), historyStarted(run), true)
		if fin := strings.TrimSpace(emptyText(run.FinishedAt)); fin != "" {
			reportKVDivider(c)
			keyValueRow(c, tr(c, "dashboard.history.col_finished"), formatTimestamp(fin), true)
		}
		if run.StopReason != nil && strings.TrimSpace(*run.StopReason) != "" {
			reportKVDivider(c)
			keyValueRow(c, tr(c, "common.stop_reason"), stopReasonLabelFor(c, *run.StopReason), false)
		}
		reportKVDivider(c)
		pathKeyValueRow(c, tr(c, "dashboard.history.run_path_label"), run.Path)
	})
}

func (s *viewState) renderHistoryModeRow(c *ui.Context, run core.RunSummary, sweepID string, sweepAmbiguous bool) {
	t := tokens(c)
	if sweepID != "" {
		modeVal := trf(c, "sweep.history.mode", "id", truncateCodeGroups(sweepID, 1, 1))
		modeRow := ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Start).Gap(t.Space.Rel.Section).Padding(t.Space.Inset.ControlY, 0)
		labelW := kvLabelWidthFor(c, containerWidth(c, modeRow, 0))
		modeRow.Children(func() {
			ui.Box(c).Width(labelW).Shrink(0).Children(func() {
				ui.Text(c, tr(c, "dashboard.history.mode_label")).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
			})
			valEl := ui.Text(c, modeVal).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(140).Selectable()
			studioTooltipIfTruncated(c, valEl, modeVal, sweepID, t.Type.Body, false)
		})
		return
	}
	modeVal := tr(c, "dashboard.history.mode_standalone")
	switch {
	case s.findBatchForHistoryRun(run.Path) != nil:
		batch := s.findBatchForHistoryRun(run.Path)
		modeVal = trf(c, "dashboard.history.batch_header", "id", batch.BatchId, "status", aggregateStatus(batch.Runs))
	case run.BatchId != nil && *run.BatchId != "":
		modeVal = *run.BatchId
	case sweepAmbiguous:
		modeVal = tr(c, "sweep.history.mode_ambiguous")
	case s.sweepsError != nil || s.sweepsPartial:
		modeVal = tr(c, "sweep.history.mode_unknown")
	}
	keyValueRow(c, tr(c, "dashboard.history.mode_label"), modeVal, false)
}

func (s *viewState) renderHistoryDrawerActions(c *ui.Context, run core.RunSummary, sweepID string) {
	if sweepID != "" && outlineIconButton(c, remixicon.SlidersHorizontal, tr(c, "sweep.history.open_batch")).Clicked() {
		s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory)
		return
	}
	if task := s.findTaskForHistoryRun(run); task != nil && outlineIconButton(c, remixicon.Info, tr(c, "dashboard.history.live_detail")).Clicked() {
		s.historyDetailPath = ""
		s.selectTask(task.TaskId)
		s.selected = "benchmarks"
		return
	}
	if s.renderHistoryRerunAction(c, run) {
		return
	}
	s.renderHistoryResumeAction(c, run)
	s.renderHistoryReportAction(c, run)
}

func (s *viewState) renderHistoryRerunAction(c *ui.Context, run core.RunSummary) bool {
	loc := contextLocale(c)
	rerunBlocked := ""
	if s.environmentMissing() {
		rerunBlocked = l10n.T(loc, "shell.nav.new_task_hint.env_missing")
	} else if s.roundWorkActive() {
		rerunBlocked = l10n.T(loc, "shell.nav.new_task_hint.round_active")
	}
	if rerunBlocked != "" {
		iconButtonWithTooltip(c, rerunBlocked, func() ui.Element {
			return outlineIconButton(c, remixicon.RotateCw, "").Label(tr(c, "dashboard.history.rerun_same")).Disabled(true)
		})
		return false
	}
	if outlineIconButton(c, remixicon.RotateCw, tr(c, "dashboard.history.rerun_same")).Clicked() {
		s.rerunFromHistoryRun(run)
		return true
	}
	return false
}

func (s *viewState) renderHistoryResumeAction(c *ui.Context, run core.RunSummary) {
	if s.canResumeHistoryRun(run) {
		outlineIconButton(c, remixicon.Play, tr(c, "dashboard.history.resume_button")).Disabled(s.busy).OnClick(func() {
			source := run
			s.historyDetailPath, s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = "", &source, false, "", ""
		})
		return
	}
	if run.BatchId != nil && run.Status != "complete" && run.Status != "completed" {
		iconButtonWithTooltip(c, tr(c, "dashboard.history.not_resumable"), func() ui.Element {
			return outlineIconButton(c, remixicon.Play, "").Label(tr(c, "dashboard.history.resume_button")).Disabled(true)
		})
	}
}

func (s *viewState) renderHistoryReportAction(c *ui.Context, run core.RunSummary) {
	if repID := s.findReportForRun(run); repID != "" {
		if primaryIconButton(c, remixicon.Eye, tr(c, "common.action.view_report")).Clicked() {
			s.historyDetailPath = ""
			s.openReport(repID)
		}
		return
	}
	if primaryIconButton(c, remixicon.FileText, tr(c, "reports.dialog.create")).Disabled(s.busy || s.actionBusy("create-report")).Clicked() {
		s.historyDetailPath = ""
		s.createReportFromPaths(c, []string{run.Path})
	}
}
