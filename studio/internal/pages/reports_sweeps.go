package pages

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) sweepsReportsTabView(c *ui.Context) {
	t := tokens(c)
	if s.sweepsError != nil {
		errorRecoveryBanner(c, s.sweepsError, func() {
			refreshIconButton(c, tr(c, "reports.list.retry_load"), false).OnClick(s.refreshAction)
		})
		if len(s.sweeps) == 0 {
			return
		}
	}
	host := ui.Column(c.Key("reports-sweeps-host")).FillWidth().MinWidth(0).MinHeight(220).Gap(t.Space.Rel.Group).Transition(sizeHeightTransition(c))
	loading := !s.loaded || s.hydrating
	showLoading := delayedVisible(c, host, "reports-sweeps-load", loading)
	host.Children(func() {
		if loading {
			if showLoading {
				applyMaterial(c, ui.Row(c.Key("reports-sweeps-loading")).FillWidth().MinHeight(220).AlignItems(ui.Center).Justify(ui.Center).
					Gap(t.Space.Rel.Tight).Padding(t.Card.Padding), materialCard).Children(func() {
					activitySpinner(c, tr(c, "reports.list.loading"))
					secondaryCaption(c, tr(c, "reports.list.loading"))
				})
			}
			return
		}
		if len(s.sweeps) == 0 {
			var emptyAction func()
			if (!s.remoteView() && s.newTaskEntryHint() == "") || (s.remoteView() && s.activeNode().Online && !s.busy) {
				emptyAction = func() { primaryButton(c, tr(c, "sweep.action.start")).OnClick(s.openNewSweepBenchmark) }
			}
			emptyGuideCard(c, emptyGuideOptions{
				Icon: remixicon.SlidersHorizontal, Title: tr(c, "reports.sweeps.empty_title"),
				Description: tr(c, "reports.sweeps.empty_description"), Surface: emptyCard, Action: emptyAction,
			})
			return
		}

		multiNode := len(s.nodes.snapshots) > 1 || slices.ContainsFunc(s.sweeps, func(rec core.SweepRecord) bool {
			return cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID) != core.LocalNodeID
		})
		staggerColumn(c, "", t.Space.Rel.Group, func(items *staggerList) {
			for _, rec := range s.sweeps {
				recCopy := rec
				items.item("report-sweep-"+recCopy.ID, func() { s.renderReportSweepCard(c, recCopy, multiNode) })
			}
		})
	})
}

func (s *viewState) renderReportSweepCard(c *ui.Context, rec core.SweepRecord, multiNode bool) {
	t := tokens(c)
	done, failed, excluded, skipped, active := sweepProgressCounts(rec)
	total, finished := len(rec.Items), done+failed+excluded+skipped
	openBatch := func() { s.openSweepFromReports(rec.ID, "") }

	cardBox := applyMaterial(c, ui.Column(c.Key("reports-sweep-card-"+rec.ID)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Padding(t.Card.PaddingY, t.Card.PaddingX), materialCard)
	if cardBox.Hovered() && !c.Preferences().HighContrast {
		cardBox.Border(t.Card.Edge, t.Color.BorderStrong)
	}
	cardBox.Children(func() {
		hWrapCenter(c, t.Space.Rel.Group, func() {
			s.renderReportSweepCardHeader(c, rec, multiNode, openBatch)
			s.renderReportSweepCardActions(c, rec, openBatch)
		}).FillWidth()
		s.renderReportSweepCardFooter(c, rec, finished, total, active)
	})
}

func (s *viewState) renderReportSweepCardHeader(c *ui.Context, rec core.SweepRecord, multiNode bool, openBatch func()) {
	t, title := tokens(c), sweepRecordTitle(rec)
	done, failed, excluded, _, _ := sweepProgressCounts(rec)
	iconR := concentricRadius(t.Radius.Surface, t.Card.Padding)
	headerBtn := ui.Row(c.Key("open-report-sweep-"+rec.ID)).Grow(1).MinWidth(200).AlignItems(ui.Center).Gap(t.Space.Rel.Group).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY).Radius(t.Radius.Control).Role(ui.RoleButton).Focusable().Label(title).OnClick(openBatch)
	applyHoverPressBg(headerBtn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
		s.renderSweepRecordIcon(c, rec, 40, 18, iconR)
		vGrow(c, t.Space.Rel.Atomic, func() {
			s.renderReportSweepCardBadges(c, headerBtn, rec, title, multiNode)
			renderReportSweepCardStats(c, rec, done, failed, excluded)
		})
	})
}

func (s *viewState) renderReportSweepCardBadges(c *ui.Context, headerBtn ui.Element, rec core.SweepRecord, title string, multiNode bool) {
	t, r := tokens(c), s.sweepResultUI()
	singleEngine, multiEngineCombo := s.sweepRecordEngineInfo(rec)
	nodeID := cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID)
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		titleEl := ui.Text(c, title).Bold().FontSize(t.Type.CardTitle).TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine().TruncateMiddle()
		tooltipOnParentIfTruncated(c, headerBtn, titleEl, title, t.Type.CardTitle, 700)
		smBadge(c, tr(c, pick(rec.IsCombo(), "sweep.mode.combo", "sweep.mode.params")), stateNeutral, badgeOutline)
		if !multiEngineCombo && singleEngine != "" && nodeID == core.LocalNodeID {
			computeBackendBadge(c, s.engineComputeBackendByName(singleEngine))
		}
		if multiNode || nodeID != core.LocalNodeID {
			nodeLabel, nodeKind := s.reportSweepNodeBadge(c, nodeID)
			inlineBadge(c, nodeLabel, nodeKind, badgeOptions{Size: sizeSM})
		}
		if r.staleIDs[rec.ID] {
			inlineBadge(c, tr(c, "sweep.result.stale"), stateWarning, badgeOptions{Size: sizeSM})
		}
	}).FillWidth().MinWidth(0)
}

func (s *viewState) reportSweepNodeBadge(c *ui.Context, nodeID string) (string, stateKind) {
	if nodeID == core.LocalNodeID {
		return tr(c, "nodes.role.local"), stateNeutral
	}
	if node, ok := s.findNode(nodeID); ok {
		return s.nodeName(c, node), stateInfo
	}
	return s.remoteNodeDisplayName(nodeID), stateInfo
}

func renderReportSweepCardStats(c *ui.Context, rec core.SweepRecord, done, failed, excluded int) {
	t := tokens(c)
	sampleTotal := max(99, len(rec.Items))
	countsMinW := tabularSampleWidth(c, trf(c, "sweep.result.counts", "done", sampleTotal, "total", sampleTotal, "failed", 99, "excluded", 99), t.Type.Caption, 400)
	hWrapCenter(c, t.Space.Rel.Atomic, func() {
		captionNum(c, trf(c, "sweep.result.counts", "done", done, "total", len(rec.Items), "failed", failed, "excluded", excluded)).MinWidth(countsMinW)
		hCenter(c, t.Space.Rel.Atomic, func() {
			tertiaryCaption(c, "·").Shrink(0)
			captionNum(c, trf(c, "sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS))).MinWidth(0)
		}).MinWidth(0)
		hCenter(c, t.Space.Rel.Atomic, func() {
			tertiaryCaption(c, "·").Shrink(0)
			captionNum(c, trf(c, "sweep.result.elapsed", "duration", sweepElapsedText(rec, time.Now))).MinWidth(0)
		}).MinWidth(0)
	}).FillWidth().MinWidth(0)
}

func (s *viewState) renderReportSweepCardActions(c *ui.Context, rec core.SweepRecord, openBatch func()) {
	t := tokens(c)
	studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
		smBadge(c, sweepStateLabelFor(c, rec.State), sweepStateKind(rec.State), badgeDot).MinWidth(sweepStateBadgeMinWidth(c))
		if rec.State == core.SweepStateInterrupted && !s.sweepContinueBlocked(rec) {
			outlineIconButton(c, remixicon.Play, tr(c, "sweep.action.continue")).AlignSelf(ui.Center).
				Disabled(s.busy || s.activeSweepID() != "").OnClick(func() { s.continueSweep(rec.ID, false) })
		} else {
			sz := squareIconButtonSize(c)
			ui.Box(c).Size(sz, sz).Shrink(0)
		}
		outlineIconButton(c, remixicon.Eye, tr(c, "sweep.history.open_batch")).AlignSelf(ui.Center).
			Label(trf(c, "reports.list.open_batch_aria", "id", sweepShortID(rec.ID))).OnClick(openBatch)
	})
}

func (s *viewState) renderReportSweepCardFooter(c *ui.Context, rec core.SweepRecord, finished, total, active int) {
	t := tokens(c)
	rc := rec.EffectiveRecommendation()
	showProgress := rec.State == core.SweepStateRunning && total > 0
	collapseReveal(c, "reports-sweep-footer-"+rec.ID, showProgress || rc != nil, 0, func() {
		ui.Column(c).FillWidth().MinWidth(0).MinHeight(40).Justify(ui.Center).Transition(sizeHeightTransition(c)).Children(func() {
			if showProgress {
				progressBar(c, float64(finished)/float64(total), trf(c, "sweep.result.progress", "finished", finished, "total", total, "remaining", active)).Height(5)
				return
			}
			if rc.Index != nil {
				if winner, ok := rec.ItemByIndex(*rc.Index); ok {
					s.renderReportSweepWinnerStrip(c, rec, winner)
					return
				}
			}
			cardInsetWell(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
				components.Icon(c, remixicon.TriangleAlert).Size(14, 14).Shrink(0).TextColor(stateColor(c, stateWarning))
				truncText(c, tr(c, "sweep.recommend.none_title")+" · "+trf(c, "sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)), t.Type.Caption, 400, t.Color.FgSecondary, false).Grow(1)
			})
		})
	})
}

func (s *viewState) renderReportSweepWinnerStrip(c *ui.Context, rec core.SweepRecord, winner core.SweepItem) {
	t := tokens(c)
	comboText := pick(rec.IsCombo(), sweepItemCombo(winner), cmp.Or(sweepItemParamSummary(rec, winner), fmt.Sprintf("#%d", winner.Index+1)))
	paramSub := pick(rec.IsCombo() && len(winner.Values) > 0, sweepItemParamSummary(rec, winner), "")
	metric := core.SweepDisplayMetric(rec)
	metricLabel := tr(c, pick(metric == core.SweepSpeedDecode, "common.metric.decode_speed", "common.metric.output_throughput"))
	speedStr, passStr, memStr := formatSweepSpeed(winner.Metrics, metric), formatSweepPassRate(winner.Metrics), formatSweepPeakMemory(winner.Metrics)

	cardInsetWell(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
		components.Icon(c, remixicon.Star).Size(14, 14).Shrink(0).TextColor(semanticAccentColor(c, stateScale(c, stateSuccess)))
		smBadge(c, tr(c, "sweep.recommend.title"), stateSuccess, badgeSoft)
		truncTextMiddle(c, comboText, t.Type.Caption, 700, t.Color.FgPrimary, true)
		if paramSub != "" {
			dispParam := "· " + paramSub
			paramEl := captionNum(c, dispParam).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, paramEl, dispParam, paramSub, t.Type.Caption, false)
		}
		ui.Box(c).Grow(1)
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			if passStr != "—" {
				ui.Text(c, passStr).FontSize(t.Type.Caption).Bold().FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
			}
			if speedStr != "—" {
				smBadge(c, metricLabel+" "+speedStr, stateNeutral, badgeOutline)
			}
			if memStr != "—" {
				captionNum(c, memStr).SingleLine()
			}
		}).Shrink(0)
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

func renderReportStopReasonRow(c *ui.Context, stopReason string) {
	t := tokens(c)
	label, val := tr(c, "common.stop_reason"), stopReasonLabelFor(c, stopReason)
	renderStopVal := func() {
		if stopReason == "" {
			ui.Text(c, val).TextColor(t.Color.FgTertiary)
		} else {
			smBadge(c, val, stopReasonStateKind(stopReason), badgeDot)
		}
	}
	if compactLayout(c) {
		ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.ControlY, 0).Children(func() {
			secondaryCaption(c, label)
			renderStopVal()
		})
		return
	}
	stopRow := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Group).Padding(t.Space.Inset.ControlY, 0)
	stopRow.Children(func() {
		ui.Box(c).Width(kvLabelWidthFor(c, containerWidth(c, stopRow, 0))).Shrink(0).Children(func() { secondaryCaption(c, label) })
		renderStopVal()
	})
}

func (s *viewState) reportSourceView(c *ui.Context, report *reportViewState, run core.ReportRun, sweepID string) {
	var trailing func()
	if sweepID != "" {
		ref := ""
		if report != nil {
			ref = report.reference
		}
		trailing = func() {
			outlineIconButton(c, remixicon.SlidersHorizontal, tr(c, "sweep.history.open_batch")).
				Label(trf(c, "reports.list.open_batch_aria", "id", sweepShortID(sweepID))).OnClick(func() { s.openSweepFromReports(sweepID, ref) })
		}
	}
	remoteSummary := s.findRemoteReportSummary(report)
	reportSectionCard(c, remixicon.Server, tr(c, "reports.detail.source.title"), trailing, func() {
		vStack(c, 0, func() {
			if remoteSummary != nil {
				parts := []string{unifiedReportNodeName(c, *remoteSummary), tr(c, pick(remoteSummary.VerifiedFromRaw, "nodes.reports.verified", "nodes.reports.unverified"))}
				if !remoteSummary.SourceOnline {
					parts = append(parts, tr(c, "nodes.remote.offline"))
				}
				reportKVRow(c, tr(c, "reports.detail.source.machine"), strings.Join(parts, " · "), false, false, false)
				reportKVDivider(c)
			}
			reportKVRow(c, tr(c, "common.stage.run"), reportText(run.Source.RunID), true, run.Source.RunID == "", false)
			if sweepID != "" {
				reportKVDivider(c)
				reportKVRow(c, tr(c, "reports.detail.source.batch"), trf(c, "sweep.history.mode", "id", sweepShortID(sweepID)), true, false, false)
			}
			reportKVDivider(c)
			renderReportStopReasonRow(c, run.Summary.StopReason)
			if srcPath := strings.TrimSpace(run.Source.Path); srcPath != "" {
				reportKVDivider(c)
				pathKeyValueRow(c, tr(c, "dashboard.history.run_path_label"), srcPath)
			}
		})
	})
}
