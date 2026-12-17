package pages

import (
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
		{Title: tr("common.model"), MinWidth: rem(18)},
		{Title: tr("common.task_set"), MinWidth: rem(11)},
		{Title: tr("common.status"), MinWidth: rem(15)},
		{Title: tr("common.metric.score"), MinWidth: rem(13.5)},
		{Title: tr("dashboard.history.col_started"), MinWidth: rem(12.5)},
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
	t := tokens()
	modelTitle := historyModel(r)
	hCenter(t.Space.Rel.Tight, func() {
		modelIconBox(s.modelIconHint(modelTitle), 22, t.Radius.XS)
		mdlEl := ui.Text(modelTitle).Style(style.FontWeight(style.Bold), style.SingleLine(true), style.Grow(1), style.MinWidth(0)).TruncateMiddle()
		studioTooltipIfTruncated(mdlEl, modelTitle, modelTitle, t.Type.Body, true)
		computeBackendBadge(emptyText(r.Backend))
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func renderHistoryBundleCell(r core.RunSummary) {
	bundleDisp := historyBundleDisplay(r)
	bEl := ui.Text(bundleDisp).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
	if bundleDisp != "—" {
		studioTooltipIfTruncated(bEl, bundleDisp, bundleDisp, tokens().Type.Body, false)
	}
}

func (s *viewState) renderHistoryStatusCell(r core.RunSummary, lookup sweepRunLookup, openedSweep *bool) {
	t, loc := tokens(), contextLocale()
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
			smBadge(tr("dashboard.history.badge_resumable"), stateWarning, badgeSoft)
		}
	})
}

func renderHistoryScoreCell(r core.RunSummary) {
	scoreStr := runScore(r)
	scoreEl := ui.Text(scoreStr).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true))
	studioTooltipIfTruncated(scoreEl, scoreStr, scoreStr, tokens().Type.Body, false)
}

func renderHistoryStartedCell(r core.RunSummary) {
	c := ui.Current()
	t := tokens()
	fullTS := historyStarted(r)
	tsRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic))
	colAvailW := max(float32(60), containerWidth(tsRow, c.Theme().Rem(12.5))-14-t.Space.Rel.Atomic)
	shownTS := compactTimestamp(fullTS, t.Type.Caption, colAvailW)
	tsRow.Children(func() {
		tsEl := ui.Text(shownTS).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		if fullTS != "—" {
			studioTooltipIfTruncated(tsEl, shownTS, fullTS, t.Type.Caption, false)
		}
		design.Icon(remixicon.ChevronRight).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
	})
}

func (s *viewState) renderHistoryRunDrawerContent(run core.RunSummary) {
	sweepID, sweepAmbiguous := s.sweepAttributionForRun(run)
	drawerScrollScaffold("history-drawer-scroll-"+run.Path, func() {
		s.renderHistoryDrawerBody(run, sweepID, sweepAmbiguous)
	}, func() {
		s.renderHistoryDrawerActions(run, sweepID)
	})
}

func (s *viewState) renderHistoryDrawerBody(run core.RunSummary, sweepID string, sweepAmbiguous bool) {
	t := tokens()
	s.renderHistoryDrawerHero(run, sweepID)
	metrics := ui.Box().Style(style.Columns(style.Repeat(pick(compactLayout(), 1, 2), style.Fr(1))), style.Gap(t.Space.Rel.Tight))
	metrics.Children(func() {
		metricCard(tr("common.metric.score"), runScore(run), "", "")
		metricCard(tr("common.duration"), runDuration(run), "", "")
	})
	s.renderRunCommunityShare(metrics, run)
	s.renderHistoryDrawerDetails(run, sweepID, sweepAmbiguous)
}

func (s *viewState) renderHistoryDrawerHero(run core.RunSummary, sweepID string) {
	t, loc := tokens(), contextLocale()
	modelTitle, bundleLabel := historyModel(run), historyBundleDisplay(run)
	engineLabel := strings.TrimSpace(emptyText(run.Engine))
	sealedLabel := tr(pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed"))
	sealedKind := pick(run.Sealed, stateInfo, stateWarning)

	applyMaterial(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.Padding)), materialSunken).Children(func() {
		modelIconBox(s.modelIconHint(modelTitle), 36, t.Radius.SM)
		vGrow(t.Space.Rel.Atomic, func() {
			heroEl := ui.Text(modelTitle).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.CardTitle), style.MinWidth(0), style.MaxLines(2)).Selectable()
			studioTooltipIfTruncated(heroEl, modelTitle, modelTitle, t.Type.CardTitle, true)
			hWrapCenter(t.Space.Rel.Atomic, func() {
				if bundleLabel != "—" {
					smBadge(bundleLabel, stateNeutral, badgeOutline)
				}
				if engineLabel != "" {
					s.enginePill(engineLabel)
				}
				computeBackendBadge(emptyText(run.Backend))
				smBadge(stateLabelFor(loc, run.Status), historyStatusKind(run.Status), badgeDot)
				if sweepID != "" {
					sweepHistoryBadge("history-drawer-sweep-"+run.Path, func() {
						s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory)
						s.notify()
					})
				}
				smBadge(sealedLabel, sealedKind, badgeSoft)
			})
		})
	})
}

func (s *viewState) renderHistoryDrawerDetails(run core.RunSummary, sweepID string, sweepAmbiguous bool) {
	t, loc := tokens(), contextLocale()
	sealedLabel := tr(pick(run.Sealed, "dashboard.history.sealed", "dashboard.history.unsealed"))
	applyMaterial(ui.Column().Style(style.Width(style.Fill), style.Gap(0), style.Padding(t.Space.Inset.NestedY, t.Card.Padding)), materialCard).Children(func() {
		keyValueRow(tr("dashboard.history.col_run_id"), run.RunId, true)
		reportKVDivider()
		s.renderHistoryModeRow(run, sweepID, sweepAmbiguous)
		reportKVDivider()
		evidenceVal := sealedLabel
		if comp := strings.TrimSpace(emptyText(run.Completeness)); comp != "" {
			evidenceVal = sealedLabel + " · " + stateLabelFor(loc, comp)
		}
		keyValueRow(tr("dashboard.history.evidence_label"), evidenceVal, false)
		reportKVDivider()
		keyValueRow(tr("dashboard.history.col_started"), historyStarted(run), true)
		if fin := strings.TrimSpace(emptyText(run.FinishedAt)); fin != "" {
			reportKVDivider()
			keyValueRow(tr("dashboard.history.col_finished"), formatTimestamp(fin), true)
		}
		if run.StopReason != nil && strings.TrimSpace(*run.StopReason) != "" {
			reportKVDivider()
			keyValueRow(tr("common.stop_reason"), stopReasonLabelFor(*run.StopReason), false)
		}
		reportKVDivider()
		pathKeyValueRow(tr("dashboard.history.run_path_label"), run.Path)
	})
}

func (s *viewState) renderHistoryModeRow(run core.RunSummary, sweepID string, sweepAmbiguous bool) {
	t := tokens()
	if sweepID != "" {
		modeVal := trf("sweep.history.mode", "id", truncateCodeGroups(sweepID, 1, 1))
		modeRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Start), style.Gap(t.Space.Rel.Section), style.Padding(t.Space.Inset.ControlY, 0))
		labelW := kvLabelWidthFor(containerWidth(modeRow, 0))
		modeRow.Children(func() {
			ui.Box().Style(style.Width(labelW), style.NoShrink(true)).Children(func() {
				ui.Text(tr("dashboard.history.mode_label")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			})
			valEl := ui.Text(modeVal).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(140)).Selectable()
			studioTooltipIfTruncated(valEl, modeVal, sweepID, t.Type.Body, false)
		})
		return
	}
	modeVal := tr("dashboard.history.mode_standalone")
	switch {
	case s.findBatchForHistoryRun(run.Path) != nil:
		batch := s.findBatchForHistoryRun(run.Path)
		modeVal = trf("dashboard.history.batch_header", "id", batch.BatchId, "status", aggregateStatus(batch.Runs))
	case run.BatchId != nil && *run.BatchId != "":
		modeVal = *run.BatchId
	case sweepAmbiguous:
		modeVal = tr("sweep.history.mode_ambiguous")
	case s.sweepsError != nil || s.sweepsPartial:
		modeVal = tr("sweep.history.mode_unknown")
	}
	keyValueRow(tr("dashboard.history.mode_label"), modeVal, false)
}

func (s *viewState) renderHistoryDrawerActions(run core.RunSummary, sweepID string) {
	if sweepID != "" {
		outlineIconButton(remixicon.SlidersHorizontal, tr("sweep.history.open_batch")).OnClick(func() {
			s.openSweepFromHistory(sweepID, s.benchmarksTab == benchmarksTabHistory)
			s.notify()
		})
	}
	if task := s.findTaskForHistoryRun(run); task != nil {
		taskID := task.TaskId
		outlineIconButton(remixicon.Info, tr("dashboard.history.live_detail")).OnClick(func() {
			s.historyDetailPath = ""
			s.selectTask(taskID)
			s.selected = "benchmarks"
			s.notify()
		})
	}
	s.renderHistoryRerunAction(run)
	s.renderHistoryResumeAction(run)
	s.renderHistoryReportAction(run)
}

func (s *viewState) renderHistoryRerunAction(run core.RunSummary) {
	loc := contextLocale()
	rerunBlocked := ""
	if s.environmentMissing() {
		rerunBlocked = l10n.T(loc, "shell.nav.new_task_hint.env_missing")
	} else if s.roundWorkActive() {
		rerunBlocked = l10n.T(loc, "shell.nav.new_task_hint.round_active")
	}
	if rerunBlocked != "" {
		iconButtonWithTooltip(rerunBlocked, func() ui.Element {
			return outlineIconButton(remixicon.RotateCw, "").Label(tr("dashboard.history.rerun_same")).Disabled(true)
		})
		return
	}
	outlineIconButton(remixicon.RotateCw, tr("dashboard.history.rerun_same")).OnClick(func() {
		s.rerunFromHistoryRun(run)
		s.notify()
	})
}

func (s *viewState) renderHistoryResumeAction(run core.RunSummary) {
	if s.canResumeHistoryRun(run) {
		outlineIconButton(remixicon.Play, tr("dashboard.history.resume_button")).Disabled(s.busy).OnClick(func() {
			source := run
			s.historyDetailPath, s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = "", &source, false, "", ""
			s.notify()
		})
		return
	}
	if run.BatchId != nil && run.Status != "complete" && run.Status != "completed" {
		iconButtonWithTooltip(tr("dashboard.history.not_resumable"), func() ui.Element {
			return outlineIconButton(remixicon.Play, "").Label(tr("dashboard.history.resume_button")).Disabled(true)
		})
	}
}

func (s *viewState) renderHistoryReportAction(run core.RunSummary) {
	if repID := s.findReportForRun(run); repID != "" {
		primaryIconButton(remixicon.Eye, tr("common.action.view_report")).OnClick(func() {
			s.historyDetailPath = ""
			s.openReport(repID)
			s.notify()
		})
		return
	}
	primaryIconButton(remixicon.FileText, tr("reports.dialog.create")).Disabled(s.busy || s.actionBusy("create-report")).OnClick(func() {
		s.historyDetailPath = ""
		s.createReportFromPaths([]string{run.Path})
		s.notify()
	})
}
