package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func findSweepIDForRunWithLookup(lookup sweepRunLookup, run core.ReportRun) string {
	if id := lookup.byPath.get(cleanMatchPath(run.Source.Path)); id != "" {
		return id
	}
	if !lookup.partial {
		return lookup.byRunID.get(strings.TrimSpace(run.Source.RunID))
	}
	return ""
}

func (s *viewState) findSweepIDForOpenedReport() string {
	report := s.openedReport
	if report == nil {
		return ""
	}
	ref, nodeID := strings.TrimSpace(report.reference), core.LocalNodeID
	if nid, _, ok := remoteReportReferenceParts(ref); ok {
		nodeID = nid
	}
	lookup := s.buildSweepRunLookupForNode(nodeID)
	for _, urep := range s.reportSummaries() {
		if urep.ReportRef == ref || (!urep.IsRemote && nodeID == core.LocalNodeID && (urep.ReportId == ref || cleanMatchPath(urep.Path) == cleanMatchPath(ref))) {
			if id := lookup.sweepIDForUnifiedReport(urep); id != "" {
				return id
			}
			break
		}
	}
	if id := lookup.byReportPath.get(normalizeReportLookupKey(ref)); id != "" {
		return id
	}
	if !lookup.partial && nodeID == core.LocalNodeID {
		if id := lookup.byReportID.get(displayName(ref)); id != "" {
			return id
		}
	}
	if report.index != nil && report.run >= 0 && report.run < len(report.index.Runs) {
		return findSweepIDForRunWithLookup(lookup, report.index.Runs[report.run])
	}
	return ""
}

func (s *viewState) openNewSweepBenchmark() {
	if s.remoteView() {
		if !s.activeNode().Online || s.busy {
			return
		}
		if s.sweepResult != nil {
			s.sweepResult.returnToReports, s.sweepResult.returnReportRef, s.sweepResult.returnReportRun = false, "", 0
		}
		s.closeSweep()
		s.closeOpenedReport()
		s.openRemoteNewBenchmark()
		s.navigateToNow("benchmarks", "")
	} else {
		if s.newTaskEntryHint() != "" {
			return
		}
		s.newBenchmark()
	}
	w := s.ensureSpeedWorkspace()
	w.selected, w.sweep, w.typeTab, w.typeTabSeen = false, true, 2, 2
}

func (s *viewState) sweepsReportsTabView() {
	t := tokens()
	if s.sweepsError != nil {
		errorRecoveryBanner(s.sweepsError, func() {
			refreshIconButton(tr("reports.list.retry_load"), false).OnClick(func() {
				s.refreshAction()
				notifyActiveView()
			})
		})
		if len(s.sweeps) == 0 {
			return
		}
	}
	host := ui.Column().Key("reports-sweeps-host").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(220), style.Gap(t.Space.Rel.Group), sizeHeightTransition())
	loading := !s.loaded || s.hydrating
	showLoading := delayedVisible(host, "reports-sweeps-load", loading)
	host.Children(func() {
		if loading {
			if showLoading {
				applyMaterial(ui.Row().Key("reports-sweeps-loading").Style(style.Width(style.Fill), style.MinHeight(220), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.Padding)), materialCard).Children(func() {
					activitySpinner(tr("reports.list.loading"))
					secondaryCaption(tr("reports.list.loading"))
				})
			}
			return
		}
		if len(s.sweeps) == 0 {
			var emptyAction func()
			if (!s.remoteView() && s.newTaskEntryHint() == "") || (s.remoteView() && s.activeNode().Online && !s.busy) {
				emptyAction = func() {
					primaryButton(tr("sweep.action.start")).OnClick(func() {
						s.openNewSweepBenchmark()
						notifyActiveView()
					})
				}
			}
			emptyGuideCard(emptyGuideOptions{
				Icon: remixicon.SlidersHorizontal, Title: tr("reports.sweeps.empty_title"),
				Description: tr("reports.sweeps.empty_description"), Surface: emptyCard, Action: emptyAction,
			})
			return
		}

		multiNode := len(s.nodes.snapshots) > 1 || slices.ContainsFunc(s.sweeps, func(rec core.SweepRecord) bool {
			return cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID) != core.LocalNodeID
		})
		staggerColumn("", t.Space.Rel.Group, func(items *staggerList) {
			for _, rec := range s.sweeps {
				recCopy := rec
				items.item("report-sweep-"+recCopy.ID, func() { s.renderReportSweepCard(recCopy, multiNode) })
			}
		})
	})
}

func (s *viewState) renderReportSweepCard(rec core.SweepRecord, multiNode bool) {
	c := ui.Current()
	t := tokens()
	done, failed, excluded, skipped, active := sweepProgressCounts(rec)
	total, finished := len(rec.Items), done+failed+excluded+skipped
	openBatch := func() {
		s.openSweepFromReports(rec.ID, "")
		notifyActiveView()
	}

	cardAttrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)}
	if !c.Preferences().HighContrast {
		cardAttrs = append(cardAttrs, style.Hover(style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.BorderStrong)))
	}
	cardBox := applyMaterial(ui.Column().Key("reports-sweep-card-"+rec.ID).Style(cardAttrs...), materialCard)
	cardBox.Children(func() {
		hWrapCenter(t.Space.Rel.Group, func() {
			s.renderReportSweepCardHeader(rec, multiNode, openBatch)
			s.renderReportSweepCardActions(rec, openBatch)
		}).Style(style.Width(style.Fill))
		s.renderReportSweepCardFooter(rec, finished, total, active)
	})
}

func (s *viewState) renderReportSweepCardHeader(rec core.SweepRecord, multiNode bool, openBatch func()) {
	t, title := tokens(), sweepRecordTitle(rec)
	done, failed, excluded, _, _ := sweepProgressCounts(rec)
	iconR := concentricRadius(t.Radius.Surface, t.Card.Padding)
	headerBtn := ui.Row().Key("open-report-sweep-"+rec.ID).Style(style.Grow(1), style.MinWidth(200), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY), style.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().Label(title).OnClick(openBatch)
	applyHoverPressBg(headerBtn, style.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
		s.renderSweepRecordIcon(rec, 40, 18, iconR)
		vGrow(t.Space.Rel.Atomic, func() {
			s.renderReportSweepCardBadges(headerBtn, rec, title, multiNode)
			renderReportSweepCardStats(rec, done, failed, excluded)
		})
	})
}

func (s *viewState) renderReportSweepCardBadges(headerBtn ui.Element, rec core.SweepRecord, title string, multiNode bool) {
	t, r := tokens(), s.sweepResultUI()
	singleEngine, multiEngineCombo := s.sweepRecordEngineInfo(rec)
	nodeID := cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID)
	hWrapCenter(t.Space.Rel.Tight, func() {
		titleEl := ui.Text(title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.CardTitle), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
		tooltipOnParentIfTruncated(headerBtn, titleEl, title, t.Type.CardTitle, 700)
		smBadge(tr(pick(rec.IsCombo(), "sweep.mode.combo", "sweep.mode.params")), stateNeutral, badgeOutline)
		if !multiEngineCombo && singleEngine != "" && nodeID == core.LocalNodeID {
			computeBackendBadge(s.engineComputeBackendByName(singleEngine))
		}
		if multiNode || nodeID != core.LocalNodeID {
			nodeLabel, nodeKind := s.reportSweepNodeBadge(nodeID)
			inlineBadge(nodeLabel, nodeKind, badgeOptions{Size: sizeSM})
		}
		if r.staleIDs[rec.ID] {
			inlineBadge(tr("sweep.result.stale"), stateWarning, badgeOptions{Size: sizeSM})
		}
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func (s *viewState) reportSweepNodeBadge(nodeID string) (string, stateKind) {
	if nodeID == core.LocalNodeID {
		return tr("nodes.role.local"), stateNeutral
	}
	if node, ok := s.findNode(nodeID); ok {
		return s.nodeName(node), stateInfo
	}
	return s.remoteNodeDisplayName(nodeID), stateInfo
}

func renderReportSweepCardStats(rec core.SweepRecord, done, failed, excluded int) {
	t := tokens()
	sampleTotal := max(99, len(rec.Items))
	countsMinW := tabularSampleWidth(trf("sweep.result.counts", "done", sampleTotal, "total", sampleTotal, "failed", 99, "excluded", 99), t.Type.Caption, 400)
	hWrapCenter(t.Space.Rel.Atomic, func() {
		captionNum(trf("sweep.result.counts", "done", done, "total", len(rec.Items), "failed", failed, "excluded", excluded)).Style(style.MinWidth(countsMinW))
		hCenter(t.Space.Rel.Atomic, func() {
			tertiaryCaption("·").Style(style.NoShrink(true))
			captionNum(trf("sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS))).Style(style.MinWidth(0))
		}).Style(style.MinWidth(0))
		hCenter(t.Space.Rel.Atomic, func() {
			tertiaryCaption("·").Style(style.NoShrink(true))
			captionNum(trf("sweep.result.elapsed", "duration", sweepElapsedText(rec, time.Now))).Style(style.MinWidth(0))
		}).Style(style.MinWidth(0))
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func (s *viewState) renderReportSweepCardActions(rec core.SweepRecord, openBatch func()) {
	t := tokens()
	studioTooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
		smBadge(sweepStateLabelFor(rec.State), sweepStateKind(rec.State), badgeDot).Style(style.MinWidth(sweepStateBadgeMinWidth()))
		if rec.State == core.SweepStateInterrupted && !s.sweepContinueBlocked(rec) {
			outlineIconButton(remixicon.Play, tr("sweep.action.continue")).Style(style.AlignSelf(style.Center)).
				Disabled(s.busy || s.activeSweepID() != "").OnClick(func() {
				s.continueSweep(rec.ID, false)
				notifyActiveView()
			})
		} else {
			sz := squareIconButtonSize()
			ui.Box().Style(style.Width(sz), style.Height(sz), style.NoShrink(true))
		}
		outlineIconButton(remixicon.Eye, tr("sweep.history.open_batch")).Style(style.AlignSelf(style.Center)).
			Label(trf("reports.list.open_batch_aria", "id", sweepShortID(rec.ID))).OnClick(openBatch)
	})
}

func (s *viewState) renderReportSweepCardFooter(rec core.SweepRecord, finished, total, active int) {
	t := tokens()
	rc := rec.EffectiveRecommendation()
	showProgress := rec.State == core.SweepStateRunning && total > 0
	collapseReveal("reports-sweep-footer-"+rec.ID, showProgress || rc != nil, 0, func() {
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(40), style.Justify(style.Center), sizeHeightTransition()).Children(func() {
			if showProgress {
				progressBar(float64(finished)/float64(total), trf("sweep.result.progress", "finished", finished, "total", total, "remaining", active)).Style(style.Height(5))
				return
			}
			if rc.Index != nil {
				if winner, ok := rec.ItemByIndex(*rc.Index); ok {
					s.renderReportSweepWinnerStrip(rec, winner)
					return
				}
			}
			cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
				design.Icon(remixicon.TriangleAlert).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(stateColor(stateWarning)))
				truncText(tr("sweep.recommend.none_title")+" · "+trf("sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)), t.Type.Caption, 400, t.Color.FgSecondary, false).Style(style.Grow(1))
			})
		})
	})
}

func (s *viewState) renderReportSweepWinnerStrip(rec core.SweepRecord, winner core.SweepItem) {
	t := tokens()
	comboText := pick(rec.IsCombo(), sweepItemCombo(winner), cmp.Or(sweepItemParamSummary(rec, winner), fmt.Sprintf("#%d", winner.Index+1)))
	paramSub := pick(rec.IsCombo() && len(winner.Values) > 0, sweepItemParamSummary(rec, winner), "")
	metric := core.SweepDisplayMetric(rec)
	metricLabel := tr(pick(metric == core.SweepSpeedDecode, "common.metric.decode_speed", "common.metric.output_throughput"))
	speedStr, passStr, memStr := formatSweepSpeed(winner.Metrics, metric), formatSweepPassRate(winner.Metrics), formatSweepPeakMemory(winner.Metrics)

	cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
		design.Icon(remixicon.Star).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(semanticAccentColor(stateScale(stateSuccess))))
		smBadge(tr("sweep.recommend.title"), stateSuccess, badgeSoft)
		truncTextMiddle(comboText, t.Type.Caption, 700, t.Color.FgPrimary, true)
		if paramSub != "" {
			dispParam := "· " + paramSub
			paramEl := captionNum(dispParam).Style(style.MinWidth(0), style.SingleLine(true))
			studioTooltipIfTruncated(paramEl, dispParam, paramSub, t.Type.Caption, false)
		}
		ui.Box().Style(style.Grow(1))
		hWrapCenter(t.Space.Rel.Tight, func() {
			if passStr != "—" {
				ui.Text(passStr).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
			}
			if speedStr != "—" {
				smBadge(metricLabel+" "+speedStr, stateNeutral, badgeOutline)
			}
			if memStr != "—" {
				captionNum(memStr).Style(style.SingleLine(true))
			}
		}).Style(style.NoShrink(true))
	})
}

func (s *viewState) findRemoteReportSummary(report *reportViewState) *core.UnifiedReportSummary {
	if report == nil || strings.TrimSpace(report.reference) == "" {
		return nil
	}
	ref := strings.TrimSpace(report.reference)
	for _, urep := range s.reportSummaries() {
		if urep.ReportRef == ref && urep.IsRemote {
			cp := urep
			return &cp
		}
	}
	return nil
}

func renderReportStopReasonRow(stopReason string) {
	t := tokens()
	label, val := tr("common.stop_reason"), stopReasonLabelFor(stopReason)
	renderStopVal := func() {
		if stopReason == "" {
			ui.Text(val).Style(style.TextColor(t.Color.FgTertiary))
		} else {
			smBadge(val, stopReasonStateKind(stopReason), badgeDot)
		}
	}
	if compactLayout() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
			secondaryCaption(label)
			renderStopVal()
		})
		return
	}
	stopRow := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY, 0))
	stopRow.Children(func() {
		ui.Box().Style(style.Width(kvLabelWidthFor(containerWidth(stopRow, 0))), style.NoShrink(true)).Children(func() { secondaryCaption(label) })
		renderStopVal()
	})
}

func (s *viewState) reportSourceView(report *reportViewState, run core.ReportRun, sweepID string) {
	var trailing func()
	if sweepID != "" {
		ref := ""
		if report != nil {
			ref = report.reference
		}
		trailing = func() {
			outlineIconButton(remixicon.SlidersHorizontal, tr("sweep.history.open_batch")).
				Label(trf("reports.list.open_batch_aria", "id", sweepShortID(sweepID))).OnClick(func() {
				s.openSweepFromReports(sweepID, ref)
				notifyActiveView()
			})
		}
	}
	remoteSummary := s.findRemoteReportSummary(report)
	reportSectionCard(remixicon.Server, tr("reports.detail.source.title"), trailing, func() {
		vStack(0, func() {
			if remoteSummary != nil {
				parts := []string{unifiedReportNodeName(*remoteSummary), tr(pick(remoteSummary.VerifiedFromRaw, "nodes.reports.verified", "nodes.reports.unverified"))}
				if !remoteSummary.SourceOnline {
					parts = append(parts, tr("nodes.remote.offline"))
				}
				reportKVRow(tr("reports.detail.source.machine"), strings.Join(parts, " · "), false, false, false)
				reportKVDivider()
			}
			reportKVRow(tr("common.stage.run"), reportText(run.Source.RunID), true, run.Source.RunID == "", false)
			if sweepID != "" {
				reportKVDivider()
				reportKVRow(tr("reports.detail.source.batch"), trf("sweep.history.mode", "id", sweepShortID(sweepID)), true, false, false)
			}
			reportKVDivider()
			renderReportStopReasonRow(run.Summary.StopReason)
			if srcPath := strings.TrimSpace(run.Source.Path); srcPath != "" {
				reportKVDivider()
				pathKeyValueRow(tr("dashboard.history.run_path_label"), srcPath)
			}
		})
	})
}

func reportSweepHistoryBadge(key string, onClick func()) {
	t, scale, label := tokens(), stateScale(stateInfo), tr("sweep.history.badge")
	btn := ui.ButtonBase().Key(key).Label(label).Style(
		style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center),
		style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Full),
		style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(scale.Border),
		style.Hover(style.Background(t.Color.SurfaceHover)),
	).OnClick(onClick).OnShortcut(0, ui.KeyEnter, onClick)
	btn.Children(func() {
		ui.Text(label).Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(scale.Fg), style.SingleLine(true))
	})
}
