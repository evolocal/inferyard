package pages

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	reportsTabList = iota
	reportsTabSpeed
	reportsTabSweeps
	compareMissing = "—"
	shareIconWidth = 38
)

type (
	reportsListUIState struct{ query, sourceFilter string }
	cmpCol             struct {
		w  float32
		fn func()
	}
	osOpsPlatform  struct{ ID, LabelKey string }
	osOpsScoreItem struct {
		ID, LabelKey  string
		HasValue      bool
		Passed, Total *int
		PassRate      *float64
	}
	osOpsBreakdown struct {
		Items [3]osOpsScoreItem
		Any   bool
	}
	compareCategoryRow struct {
		ID, Label   string
		Left, Right *core.ReportCategory
	}
)

var canonicalOSOpsPlatforms = [3]osOpsPlatform{{"os_windows", "common.os.windows"}, {"os_linux", "common.os.linux"}, {"os_macos", "common.os.macos"}}

func (s *viewState) reportsView() {
	switch {
	case s.nodes.compareOpen:
		s.reportCompareView()
	case s.speed != nil && s.speed.opened != nil:
		s.speedResultView()
	case s.openedReport != nil:
		s.reportView()
	default:
		s.reportsTab = pick(s.reportsTab < reportsTabList || s.reportsTab > reportsTabSweeps, reportsTabList, s.reportsTab)
		t := design.TokensOf()
		ui.Column().Key("reports-tabs").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group)).Children(func() {
			s.pageUnderlineTabs(&s.reportsTab, tr("reports.tab.reports"), tr("common.context_speed"), tr("sweep.tab"))
			design.TabPanel("reports", s.reportsTab, t.Space.Rel.Group, func() {
				switch s.reportsTab {
				case reportsTabSpeed:
					if s.speed == nil || len(s.speed.history) == 0 {
						emptyGuideCard(emptyGuideOptions{Icon: remixicon.Gauge, Title: tr("common.context_speed"), Description: tr("reports.speed.empty_description"), Surface: emptyCard})
					} else {
						s.speedHistoryView()
					}
				case reportsTabSweeps:
					s.sweepsReportsTabView()
				default:
					s.reportsTableView()
				}
			})
		})
		s.reportSourcesDialog()
		s.reportComparePicker()
	}
}
func historySourceTitle(r core.RunSummary) string {
	return strings.Join(appendNonEmpty([]string{displayValue(historyModel(r))}, core.ReportEngineDisplay(core.ReportEngine{BinaryPath: r.Engine, Family: r.EngineFamily})), " · ")
}
func historySourceMeta(r core.RunSummary) string {
	st := historyStarted(r)
	return strings.Join(appendNonEmpty([]string{historyBundleDisplay(r), runScore(r)}, pick(st != "" && st != "—", st, shortRunIDTime(r.RunId))), " · ")
}
func (s *viewState) matchReportRunAssets(ref string, run core.ReportRun) (nodeID, modelName, engineName string, ok bool) {
	nodeID, reg := core.LocalNodeID, s.registry
	if nID, _, isRemote := remoteReportReferenceParts(ref); isRemote {
		node, found := s.findNode(nID)
		if !found || !node.Online {
			return "", "", "", false
		}
		nodeID, reg = nID, core.ProjectNodeRegistry(node)
	}
	wantM := strings.TrimSpace(run.Model)
	wantNorm := normalizeMatchToken(wantM)
	i := pick(wantM == "", -1, slices.IndexFunc(reg.Models, func(m core.ModelAsset) bool {
		return m.Available && (strings.EqualFold(m.Name, wantM) || strings.EqualFold(modelLabel(m), wantM) || (wantNorm != "" && normalizeMatchToken(m.Name) == wantNorm))
	}))
	if i < 0 {
		return "", "", "", false
	}
	modelName = reg.Models[i].Name
	wantEng, wantFam, wantBin := strings.TrimSpace(core.ReportEngineDisplay(run.Profile.Engine)), strings.TrimSpace(emptyText(run.Profile.Engine.Family)), strings.TrimSpace(emptyText(run.Profile.Engine.BinaryPath))
	for _, eng := range reg.Engines {
		if (wantBin != "" && cleanMatchPath(eng.Path) == cleanMatchPath(wantBin)) || (wantEng != "" && strings.EqualFold(eng.Name, wantEng)) {
			engineName = eng.Name
			break
		}
		rptWhen(engineName == "" && wantFam != "" && strings.EqualFold(eng.Family, wantFam), func() { engineName = eng.Name })
	}
	rptWhen(engineName == "" && len(reg.Engines) > 0, func() { engineName = reg.Engines[0].Name })
	return nodeID, modelName, engineName, engineName != ""
}
func (s *viewState) canRunReportRun(ref string, run core.ReportRun) bool {
	_, _, _, ok := s.matchReportRunAssets(ref, run)
	return ok
}
func (s *viewState) openServiceParamsFromReportRun(ref string, run core.ReportRun) {
	nodeID, modelName, engineName, ok := s.matchReportRunAssets(ref, run)
	if !ok {
		return
	}
	rptWhen(nodeID != "" && nodeID != s.activeNodeID(), func() { s.selectViewNode(nodeID) })
	s.navigateTo("services", "")
	s.openServiceParamsDrawerForPreset(core.ServicePreset{Model: modelName, Engine: engineName, ContextSize: pick(rptPtr(run.ContextSize) > 0, rptPtr(run.ContextSize), int64(8192))})
}
func (s *viewState) runRemoteReport(report core.UnifiedReportSummary, action string) {
	nodeID, reportID, ok := remoteReportReferenceParts(report.ReportRef)
	if !ok || s.busy {
		return
	}
	s.workAs("remote-report-"+action, func() (string, *core.ApiError) {
		fn := pick(action == "resume", s.nodes.resumeRemoteFn, s.nodes.rerunRemoteFn)
		if fn == nil && s.service != nil {
			fn = pick(action == "resume", s.service.ResumeRemoteReport, s.service.RerunRemoteReport)
		}
		if fn == nil {
			return "", core.Err("not_found")
		}
		if _, err := fn(s.nodeContext(), nodeID, reportID); err != nil {
			return "", err
		}
		return l10n.TR(pick(action == "resume", "nodes.reports.resumed", "nodes.reports.rerunning")), nil
	})
}
func unifiedReportNodeName(report core.UnifiedReportSummary) string {
	n := strings.TrimSpace(report.NodeName)
	return pick(!report.IsRemote && (n == "" || n == core.LocalNodeID), tr("nodes.role.local"), n)
}
func (s *viewState) comparisonReportNameFor(reference string) string {
	for _, r := range s.reportSummaries() {
		if r.ReportRef == reference {
			return unifiedReportNodeName(r) + " · " + reportHeadingFor(r.ReportSummary)
		}
	}
	return reference
}
func (s *viewState) remoteNodeDisplayName(nodeID string) string {
	if i := slices.IndexFunc(s.nodes.snapshots, func(n core.NodeSnapshot) bool { return n.Record.NodeID == nodeID }); i >= 0 {
		return nodeDisplayName(s.nodes.snapshots[i])
	}
	return nodeID
}

func (s *viewState) openReportComparePicker() {
	reports := s.reportSummaries()
	if len(reports) < 2 {
		return
	}
	hasRef := func(ref string) bool {
		return slices.ContainsFunc(reports, func(r core.UnifiedReportSummary) bool { return r.ReportRef == ref })
	}
	rptWhen(!hasRef(s.nodes.compareLeftRef), func() { s.nodes.compareLeftRef = reports[0].ReportRef })
	if !hasRef(s.nodes.compareRightRef) || s.nodes.compareRightRef == s.nodes.compareLeftRef {
		s.nodes.compareRightRef = ""
		if idx := slices.IndexFunc(reports, func(r core.UnifiedReportSummary) bool { return r.ReportRef != s.nodes.compareLeftRef }); idx >= 0 {
			s.nodes.compareRightRef = reports[idx].ReportRef
		}
	}
	s.nodes.comparePickerOpen = true
}
func (s *viewState) reportComparePicker() {
	studioDialog(&s.nodes.comparePickerOpen, design.DialogOptions{Label: tr("nodes.compare.title")}, func(panel ui.Element) {
		panel.Key("report-compare-picker").Style(style.Width(ui.Current().Theme().Space(140)), style.MaxWidth(style.Percent(92)))
		blocked := s.nodes.compareLeftRef == "" || s.nodes.compareRightRef == "" || s.nodes.compareLeftRef == s.nodes.compareRightRef
		refSel := func(key, lblKey string, sel *string, excl string) {
			reports := s.reportSummaries()
			opts := make([]design.NativeSelectOption[string], len(reports))
			for i, r := range reports {
				opts[i] = design.NativeSelectOption[string]{Value: r.ReportRef, Label: s.comparisonReportNameFor(r.ReportRef), Disabled: excl != "" && r.ReportRef == excl && r.ReportRef != *sel}
			}
			studioSelectField(studioSelectFieldSpec[string]{Key: key, Name: tr(lblKey), Selected: sel, Options: opts})
		}
		design.DialogScrollScaffold("report-compare-picker-scroll",
			func() { heading(tr("nodes.compare.title"), 2) },
			func() {
				refSel("compare-left-select", "nodes.compare.left", &s.nodes.compareLeftRef, s.nodes.compareRightRef)
				refSel("compare-right-select", "nodes.compare.right", &s.nodes.compareRightRef, s.nodes.compareLeftRef)
			},
			func() {
				rptClick(button(tr("common.cancel")), func() { s.nodes.comparePickerOpen = false })
				design.WithDisabledTooltip(pick(blocked, tr("nodes.compare.same_report_disabled"), ""), func() ui.Element {
					return rptClick(primaryButton(tr("nodes.compare.run")).Disabled(blocked), s.loadReportComparison)
				})
			},
		)
	})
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
	if id := cmp.Or(lookup.byReportPath.get(normalizeReportLookupKey(ref)), pick(!lookup.partial && nodeID == core.LocalNodeID, lookup.byReportID.get(displayName(ref)), "")); id != "" {
		return id
	}
	if report.index != nil && report.run >= 0 && report.run < len(report.index.Runs) {
		run := report.index.Runs[report.run]
		return cmp.Or(lookup.byPath.get(cleanMatchPath(run.Source.Path)), pick(!lookup.partial, lookup.byRunID.get(strings.TrimSpace(run.Source.RunID)), ""))
	}
	return ""
}
func (s *viewState) openNewSweepBenchmark() {
	if s.remoteView() {
		if !s.activeNode().Online || s.busy {
			return
		}
		if r := s.sweepResult; r != nil {
			r.returnToReports, r.returnReportRef, r.returnReportRun = false, "", 0
		}
		s.closeSweep()
		s.closeOpenedReport()
		s.openRemoteNewBenchmark()
		s.navigateToNow("benchmarks", "")
	} else if s.newTaskEntryHint() != "" {
		return
	} else {
		s.newBenchmark()
	}
	w := s.ensureSpeedWorkspace()
	w.selected, w.sweep, w.typeTab, w.typeTabSeen = false, true, 2, 2
}

func (s *viewState) sweepsReportsTabView() {
	t := design.TokensOf()
	if s.sweepsError != nil {
		errorRecoveryBanner(s.sweepsError, func() { rptClick(refreshIconButton(tr("reports.list.retry_load"), false), s.refreshAction) })
		if len(s.sweeps) == 0 {
			return
		}
	}
	loadCard := func() {
		row := ui.Row().Key("reports-sweeps-loading").Style(style.Width(style.Fill), style.MinHeight(220), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.Padding))
		design.ApplyMaterial(row, design.MaterialCard).Children(func() { activitySpinner(tr("reports.list.loading")); secondaryCaption(tr("reports.list.loading")) })
	}
	rptLoadHost("reports-sweeps-host", "reports-sweeps-load", 220, t.Space.Rel.Group, !s.loaded || s.hydrating, loadCard, func() {
		if len(s.sweeps) == 0 {
			canStart := (!s.remoteView() && s.newTaskEntryHint() == "") || (s.remoteView() && s.activeNode().Online && !s.busy)
			emptyGuideCard(emptyGuideOptions{Icon: remixicon.SlidersHorizontal, Title: tr("reports.sweeps.empty_title"), Description: tr("reports.sweeps.empty_description"), Surface: emptyCard, Action: rptFn(canStart, func() { rptClick(primaryButton(tr("sweep.action.start")), s.openNewSweepBenchmark) })})
			return
		}
		multiNode := len(s.nodes.snapshots) > 1 || slices.ContainsFunc(s.sweeps, func(rec core.SweepRecord) bool {
			return cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID) != core.LocalNodeID
		})
		staggerColumn("reports-sweeps-list", t.Space.Rel.Group, func(items *design.StaggerList) {
			for _, rec := range s.sweeps {
				rc := rec
				items.Item("report-sweep-"+rc.ID, func() { s.renderReportSweepCard(rc, multiNode) })
			}
		})
	})
}

func (s *viewState) renderReportSweepCard(rec core.SweepRecord, multiNode bool) {
	t, title := design.TokensOf(), sweepRecordTitle(rec)
	done, failed, excluded, skipped, active := sweepProgressCounts(rec)
	total, finished := len(rec.Items), done+failed+excluded+skipped
	attrs := rptPushIf([]style.Attr{style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX)}, !ui.Current().Preferences().HighContrast, style.Hover(style.BorderWidth(t.Card.Edge), style.BorderColor(t.Color.BorderStrong)))
	design.ApplyMaterial(rptCol("reports-sweep-card-"+rec.ID, attrs...), design.MaterialCard).Children(func() {
		hWrapCenter(t.Space.Rel.Group, func() {
			hdr := rptClick(ui.Row().Key("open-report-sweep-"+rec.ID).Style(style.Grow(1), style.MinWidth(200), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY), style.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().Label(title), func() { s.openSweepFromReports(rec.ID, "") })
			applyHoverPressBg(hdr, style.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
				s.renderSweepRecordIcon(rec, 40, 18, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding))
				vGrow(t.Space.Rel.Atomic, func() {
					singleEng, multiEng := s.sweepRecordEngineInfo(rec)
					nodeID := cmp.Or(strings.TrimSpace(rec.NodeID), core.LocalNodeID)
					hWrapCenter(t.Space.Rel.Tight, func() {
						titleEl := ui.Text(title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.CardTitle), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
						tooltipOnParentIfTruncated(hdr, titleEl, title, t.Type.CardTitle, 700)
						smBadge(tr(pick(rec.IsCombo(), "sweep.mode.combo", "sweep.mode.params")), design.StateNeutral, badgeOutline)
						rptWhen(!multiEng && singleEng != "" && nodeID == core.LocalNodeID, func() { computeBackendBadge(s.engineComputeBackendByName(singleEng)) })
						if multiNode || nodeID != core.LocalNodeID {
							lbl, kind := tr("nodes.role.local"), design.StateNeutral
							if nodeID != core.LocalNodeID {
								kind, lbl = design.StateInfo, s.remoteNodeDisplayName(nodeID)
								if n, ok := s.findNode(nodeID); ok {
									lbl = s.nodeName(n)
								}
							}
							inlineBadge(lbl, kind, badgeOptions{Size: design.SizeSM})
						}
						rptWhen(s.sweepResultUI().staleIDs[rec.ID], func() { inlineBadge(tr("sweep.result.stale"), design.StateWarning, badgeOptions{Size: design.SizeSM}) })
					}).Style(style.Width(style.Fill), style.MinWidth(0))
					sampleN := max(99, len(rec.Items))
					countsW := tabularSampleWidth(trf("sweep.result.counts", "done", sampleN, "total", sampleN, "failed", 99, "excluded", 99), t.Type.Caption, 400)
					countsTxt, floorTxt, elapsedTxt := trf("sweep.result.counts", "done", done, "total", len(rec.Items), "failed", failed, "excluded", excluded), trf("sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS)), trf("sweep.result.elapsed", "duration", sweepElapsedText(rec, time.Now))
					rptDotJoin([]func(){
						func() { captionNum(countsTxt).Style(style.MinWidth(countsW)) },
						func() { captionNum(floorTxt).Style(style.MinWidth(0)) },
						func() { captionNum(elapsedTxt).Style(style.MinWidth(0)) },
					})
				})
			})
			design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
				smBadge(sweepStateLabelFor(rec.State), sweepStateKind(rec.State), badgeDot).Style(style.MinWidth(sweepStateBadgeMinWidth()))
				if rec.State == core.SweepStateInterrupted && !s.sweepContinueBlocked(rec) {
					btn := outlineIconButton(remixicon.Play, tr("sweep.action.continue")).Style(style.AlignSelf(style.Center)).Disabled(s.busy || s.activeSweepID() != "")
					rptClick(btn, func() { s.continueSweep(rec.ID, false) })
				}
			})
		}).Style(style.Width(style.Fill))

		rc, showProg := rec.EffectiveRecommendation(), rec.State == core.SweepStateRunning && total > 0
		collapseReveal("reports-sweep-footer-"+rec.ID, showProg || rc != nil, 0, func() {
			rptCol("", style.MinHeight(40), style.Justify(style.Center), sizeHeightTransition()).Children(func() {
				if showProg {
					progressBar(float64(finished)/float64(total), trf("sweep.result.progress", "finished", finished, "total", total, "remaining", active)).Style(style.Height(5))
					return
				}
				cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
					var w core.SweepItem
					var hasW bool
					if rc.Index != nil {
						w, hasW = rec.ItemByIndex(*rc.Index)
					}
					if !hasW {
						rptIcon(remixicon.TriangleAlert, 14, t.State.ForKind(design.StateWarning))
						truncText(tr("sweep.recommend.none_title")+" · "+trf("sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)), t.Type.Caption, 400, t.Color.FgSecondary, false).Style(style.Grow(1))
						return
					}
					combo := pick(rec.IsCombo(), sweepItemCombo(w), cmp.Or(sweepItemParamSummary(rec, w), fmt.Sprintf("#%d", w.Index+1)))
					paramSub, metric := pick(rec.IsCombo() && len(w.Values) > 0, sweepItemParamSummary(rec, w), ""), core.SweepDisplayMetric(rec)
					mLabel, spd, pass, mem := tr(pick(metric == core.SweepSpeedDecode, "common.metric.decode_speed", "common.metric.output_throughput")), formatSweepSpeed(w.Metrics, metric), formatSweepPassRate(w.Metrics), formatSweepPeakMemory(w.Metrics)
					rptIcon(remixicon.Star, 14, semanticAccentColor(design.StateScale(design.StateSuccess)))
					smBadge(tr("sweep.recommend.title"), design.StateSuccess, badgeSoft)
					truncTextMiddle(combo, t.Type.Caption, 700, t.Color.FgPrimary, true)
					rptWhen(paramSub != "", func() {
						rptCell("· "+paramSub, t.Type.Caption, t.Color.FgSecondary, false, true, false, false, paramSub)
					})
					rptGrow()
					hWrapCenter(t.Space.Rel.Tight, func() {
						rptWhen(pass != "—", func() { rptNum(pass, t.Type.Caption, true, false) })
						rptWhen(spd != "—", func() { design.Tooltip(smBadge(spd, design.StateNeutral, badgeOutline), mLabel+" · "+spd) })
						rptWhen(mem != "—", func() { rptCap(mem) })
					}).Style(style.NoShrink(true))
				})
			})
		})
	})
}

func (s *viewState) reportSourceView(report *reportViewState, run core.ReportRun, sweepID string) {
	ref := pick(report != nil, strings.TrimSpace(rptPtr(report).reference), "")
	openBatch := func() {
		btn := outlineIconButton(remixicon.SlidersHorizontal, tr("sweep.history.open_batch")).Label(trf("reports.list.open_batch_aria", "id", sweepShortID(sweepID)))
		rptClick(btn, func() { s.openSweepFromReports(sweepID, ref) })
	}
	reportSectionCard(remixicon.Server, tr("reports.detail.source.title"), rptFn(sweepID != "", openBatch), func() {
		var items []factGridItem
		if ref != "" {
			if idx := slices.IndexFunc(s.reportSummaries(), func(u core.UnifiedReportSummary) bool { return u.ReportRef == ref && u.IsRemote }); idx >= 0 {
				u := s.reportSummaries()[idx]
				items = append(items, factGridItem{Label: tr("reports.detail.source.machine"), Value: strings.Join(rptPushIf([]string{unifiedReportNodeName(u), tr(pick(u.VerifiedFromRaw, "nodes.reports.verified", "nodes.reports.unverified"))}, !u.SourceOnline, tr("nodes.remote.offline")), " · ")})
			}
		}
		items = rptPushIf(append(items, factGridItem{Label: tr("common.stage.run"), Value: strings.TrimSpace(run.Source.RunID), Monospace: true, SingleLine: true}), sweepID != "", factGridItem{Label: tr("reports.detail.source.batch"), Value: trf("sweep.history.mode", "id", sweepShortID(sweepID)), Monospace: true})
		stop := run.Summary.StopReason
		items = append(items, factGridItem{Label: tr("common.stop_reason"), ValueNode: rptFn(stop != "", func() { smBadge(stopReasonLabelFor(stop), stopReasonStateKind(stop), badgeDot) })})
		if srcPath := strings.TrimSpace(run.Source.Path); srcPath != "" {
			items = append(items, factGridItem{Label: tr("dashboard.history.run_path_label"), Value: srcPath, FullWidth: true, Monospace: true, SingleLine: true, Copyable: true})
		}
		factGrid(items)
	})
}

func reportSweepHistoryBadge(key string, onClick func()) {
	t, scale, label := design.TokensOf(), design.StateScale(design.StateInfo), tr("sweep.history.badge")
	btn := ui.ButtonBase().Key(key).Label(label).Style(
		style.NoShrink(true), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
		style.Radius(t.Radius.Full), style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(scale.Border), style.Hover(style.Background(t.Color.SurfaceHover)),
	).OnClick(onClick).OnShortcut(0, ui.KeyEnter, onClick)
	btn.Children(func() {
		ui.Text(label).Style(style.FontSize(currentTheme().Rem(.86)), style.FontFeatures("tnum"), style.TextColor(scale.Fg), style.SingleLine(true))
	})
}

func (s *viewState) reportSourcesDialog() {
	t, ch, trd := design.TokensOf(), &s.reportChoices, func(k string) string { return tr("reports.dialog." + k) }
	title := tr("reports.action.create_from_history")
	drawer(&s.reportDialogOpen, drawerOptions{
		Label: title, Title: title, Width: currentTheme().Space(140),
		GuardClose: s.reportDialogOpen && ch.Len() > 0, SuspendDismiss: s.reportDiscardConfirm,
		OnCloseAttempt: func() { s.reportDiscardConfirm = true; notifyActiveView() },
	}, func(panel ui.Element) {
		panel.Key("report-sources-drawer")
		body := ui.Column().Key("report-sources-body").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Gap(t.Space.Rel.Group))
		hydrating := !s.loaded || s.hydrating
		showHydrating := delayedVisible(body, "report-sources-load", hydrating)
		spinner := func() { activitySpinner(trd("loading")); secondaryCaption(trd("loading")) }
		body.Children(func() {
			secondaryCaption(trd("select_runs"))
			runs, box := s.historyRuns(), func(extra ...style.Attr) ui.Element {
				return ui.Column().Style(append([]style.Attr{style.Width(style.Fill), style.Grow(1), style.MinHeight(220)}, extra...)...)
			}
			switch {
			case s.historyError != nil:
				errFn := func() {
					errorRecoveryBanner(s.historyError, func() { rptClick(refreshIconButton(trd("retry_load"), false), s.refreshAction) })
				}
				if len(runs) == 0 {
					box().Children(errFn)
				} else {
					errFn()
				}
			case len(runs) > 0:
				collapseReveal("report-sources-hydrating", showHydrating, 0, func() { hRow(t.Space.Rel.Tight, spinner) })
			case hydrating:
				ui.Row().Key("report-sources-empty-loading").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(220), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() { rptWhen(showHydrating, spinner) })
			default:
				newAct := func() {
					rptClick(primaryButton(tr("shell.nav.new_task")), func() { s.reportDialogOpen = false; s.newBenchmark() })
				}
				box(style.Justify(style.Center)).Children(func() {
					emptyGuideCard(emptyGuideOptions{Icon: remixicon.FileText, Title: trd("empty"), Surface: emptySunken, Action: newAct})
				})
			}
			for p := range ch.All() {
				rptWhen(!slices.ContainsFunc(runs, func(r core.RunSummary) bool { return r.Path == p }), func() { ch.Remove(p) })
			}
			if len(runs) > 0 {
				itemRad, srcSearch := design.ConcentricRadius(t.Radius.Inset, t.Space.Rel.Atomic), cmp.Or(pageWindowState("report-sources-search", func() selectSearchState { return selectSearchState{} }), &selectSearchState{})
				_ = bindSignal(&srcSearch.query, true)
				box(style.Gap(t.Space.Rel.Atomic), siblingPositionTransition()).Key("report-sources-wrap").Children(func() {
					multiSelectFilterToolbar("report-sources-bar", trd("sources_list_aria"), &srcSearch.query, len(runs), ch.Len() >= min(len(runs), 100), ch.Len() == 0,
						func() {
							for _, r := range runs {
								if ch.Len() >= 100 {
									break
								}
								rptWhen(selectQueryMatches(srcSearch.query, historySourceTitle(r), historySourceMeta(r)), func() { ch.Add(r.Path) })
							}
							notifyActiveView()
						},
						func() { ch.Clear(); notifyActiveView() },
					)
					host, scroll := design.ApplyMaterial(ui.Column().Key("report-sources-host").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(200), style.Overflow(style.Clip)), design.MaterialSunken), rptScroll("report-sources-scroll")
					host.Children(func() {
						sc := ui.ScrollView().Key("report-sources").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).TrackScroll(scroll).Scrollbars(false).Label(trd("sources_list_aria"))
						ui.Effect(func() {
							y, maxY, h := scroll.Y(), scroll.MaxY(), cmp.Or(host.Size().Get().Height, float32(240))
							if g, ok := verticalFadeMask(y > 1, maxY > 1 && y < maxY-1, min(float32(0.14), max(float32(0.04), 18/h))); ok {
								sc.Mask(ui.Mask{Image: g})
							} else {
								sc.Mask()
							}
						})
						padX := max(t.Space.Inset.NestedX, scrollbarGutter)
						sc.Children(func() {
							ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, padX, t.Space.Inset.NestedY, padX)).Children(func() {
								matched := 0
								for _, r := range runs {
									primary, meta := historySourceTitle(r), historySourceMeta(r)
									if !selectQueryMatches(srcSearch.query, primary, meta) {
										continue
									}
									matched++
									path, checked := r.Path, ch.Has(r.Path)
									setC := func(on bool) { pick(on, ch.Add, ch.Remove)(path) }
									sig, cbH := ui.NewSignal(checked), false
									watchChanges(sig.Get, func(on, _ bool) { rptWhen(on != ch.Has(path), func() { cbH = true; setC(on); notifyActiveView() }) })
									row := rptCol(path, style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(itemRad), pick(checked, style.Background(t.Color.AccentSelection), style.Hover(style.Background(t.Color.SurfaceHover)))).
										Children(func() { design.Checkbox(sig, primary).Disabled(s.busy); captionNum(meta).Style(style.MinWidth(0)) })
									rptWhen(!s.busy, func() {
										row.OnClick(func() { rptWhen(!cbH, func() { setC(!ch.Has(path)); notifyActiveView() }); cbH = false })
									})
								}
								rptWhen(matched == 0, func() { studioSelectNoMatch(srcSearch.query, len(runs)) })
							})
						})
						design.RenderOverlayScrollbars(host, sc, design.OverlayScrollbarOptions{Key: "report-sources", Scroll: scroll, Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: t.Color.Sunken})
					})
				})
			}
			count := ch.Len()
			cardDivider()
			hWrapCenter(t.Space.Rel.Tight, func() {
				ui.Text(trf("reports.dialog.selected_count", "count", count)).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(pick(count > 100, t.Color.Danger.Fg, t.Color.FgSecondary)), style.Grow(1))
				rptClick(button(tr("common.close")), func() { s.reportDiscardConfirm, s.reportDialogOpen = ch.Len() > 0, ch.Len() > 0 })
				design.WithDisabledTooltip(pick(count < 1 || count > 100, trd("selection_range_hint"), ""), func() ui.Element {
					return rptClick(primaryActionButton(trd("create"), s.actionBusy("create-report")).Disabled(s.busy || count < 1 || count > 100), func() {
						var paths []string
						for _, r := range runs {
							paths = rptPushIf(paths, ch.Has(r.Path), r.Path)
						}
						s.reportDialogOpen = false
						s.createReportFromPaths(paths)
					})
				})
			}).Style(style.Width(style.Fill))
		})
	})
	confirmAlertDialog(&s.reportDiscardConfirm, trd("discard_aria"), trd("discard_title"), trd("discard_message"), trd("discard_confirm"), trd("discard_cancel"), false, func() { ch.Clear(); s.reportDialogOpen = false; notifyActiveView() })
}

func compareColumnWidth() float32 {
	return ui.Current().Theme().Space(pick(isCompactContent(0), float32(36), float32(48)))
}
func compareColsRow(padY bool, leading func(), cols ...cmpCol) {
	t := design.TokensOf()
	ui.Row().Style(rptPushIf([]style.Attr{style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Group)}, padY, style.Padding(t.Space.Inset.ControlY, 0))...).Children(func() {
		ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(leading)
		for _, c := range cols {
			ui.Box().Style(style.Width(c.w), style.NoShrink(true), style.Align(style.End)).Children(c.fn)
		}
	})
}
func cmpHdrCol(w float32, hdr string, backends []string) cmpCol {
	t := design.TokensOf()
	return cmpCol{w, func() {
		ui.Column().Style(style.Width(w), style.NoShrink(true), style.Align(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			rptCell(hdr, t.Type.Caption, t.Color.FgSecondary, true, false, true, false, hdr).Style(style.MaxWidth(w))
			if len(backends) > 0 {
				ui.Row().Style(style.Wrap(true), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					for _, b := range backends {
						computeBackendBadge(b)
					}
				})
			}
		})
	}}
}
func cmpValCol(w float32, val string, size float32, sel bool) cmpCol {
	t := design.TokensOf()
	fg, tip := pick(val == compareMissing, t.Color.FgTertiary, t.Color.FgPrimary), pick(val != compareMissing, val, "")
	return cmpCol{w, func() { rptCell(val, size, fg, false, true, true, sel, tip).Style(style.MaxWidth(w)) }}
}
func formatCompareQualityParts(m core.ReportCompareMetrics) (string, string) {
	if m.Rate == nil {
		return compareMissing, ""
	}
	return fmt.Sprintf("%.1f%%", *m.Rate*100), pick(m.Passed != nil && m.Valid != nil, fmt.Sprintf("(%d/%d)", rptPtr(m.Passed), rptPtr(m.Valid)), "")
}
func formatCompareQuality(m core.ReportCompareMetrics) string {
	r, c := formatCompareQualityParts(m)
	return pick(c == "", r, r+" "+c)
}

func (s *viewState) loadReportComparison() {
	left, right := s.nodes.compareLeftRef, s.nodes.compareRightRef
	if left == "" || right == "" || left == right {
		s.nodes.compareErr = &core.ApiError{Code: "invalid_request", Message: l10n.TR("nodes.compare.select_two")}
		return
	}
	compare := s.nodes.compareReportsFn
	if compare == nil && s.service != nil {
		compare = s.service.CompareReports
	}
	if compare == nil {
		return
	}
	s.nodes.comparePickerOpen, s.nodes.compareOpen, s.nodes.compareLoading, s.nodes.compareErr = false, true, true, nil
	s.workAs("compare-reports", func() (string, *core.ApiError) {
		comparison, err := compare(left, right)
		s.updateView(func() { s.nodes.comparison, s.nodes.compareErr, s.nodes.compareLoading = comparison, err, false })
		return "", err
	})
}

func (s *viewState) reportCompareView() {
	defer s.reportComparePicker()
	t, trc := design.TokensOf(), func(k string) string { return tr("nodes.compare." + k) }
	rptLoadHost("report-compare-host", "report-compare-load", 360, t.Space.Rel.Section, s.nodes.compareLoading, pageLoadingSkeleton, func() {
		if s.nodes.compareErr != nil {
			errorView(s.nodes.compareErr)
			return
		}
		d := s.nodes.comparison
		if d == nil {
			return
		}
		lHdr, rHdr, colW := s.comparisonReportNameFor(d.LeftRef), s.comparisonReportNameFor(d.RightRef), compareColumnWidth()
		oneB := func(b string) []string { return pick(b == "", []string(nil), []string{b}) }
		lb, rb := pick(len(d.LeftBackends) > 0, d.LeftBackends, oneB(d.LeftBackend)), pick(len(d.RightBackends) > 0, d.RightBackends, oneB(d.RightBackend))
		cardColumn(t.Space.Rel.Tight, func() {
			compareColsRow(false, func() { heading(trc("quality"), 2) }, cmpHdrCol(colW, lHdr, lb), cmpHdrCol(colW, rHdr, rb))
			cardDivider()
			splitSub := colW < 170
			lRate, lCnt := formatCompareQualityParts(d.LeftQuality)
			rRate, rCnt := formatCompareQualityParts(d.RightQuality)
			lFull, rFull := formatCompareQuality(d.LeftQuality), formatCompareQuality(d.RightQuality)
			mSize := fitMetricScale(pick(splitSub, []string{lRate, rRate}, []string{lFull, rFull}), t.Type.Metric, 700, colW)
			qCol := func(rate, cnt, full string) cmpCol {
				return cmpCol{colW, func() {
					if splitSub && cnt != "" {
						ui.Column().Style(style.Align(style.End), style.Gap(t.Space.Rel.Atomic)).Children(func() { rptNum(rate, mSize, true, false); rptCap(cnt) })
					} else {
						rptNum(full, mSize, true, full == compareMissing)
					}
				}}
			}
			compareColsRow(true, func() { rptTip(trc("quality"), 2) }, qCol(lRate, lCnt, lFull), qCol(rRate, rCnt, rFull))
		})
		fmtN := func(v *float64, div float64, u string) string {
			return pick(v == nil, compareMissing, fmt.Sprintf("%.1f %s", rptPtr(v)/div, u))
		}
		sideM := func(ok bool, m, fb string) string {
			return pick(ok, cmp.Or(strings.TrimSpace(m), strings.TrimSpace(fb), compareMissing), compareMissing)
		}
		for i, run := range d.Runs {
			cardColumn(t.Space.Rel.Atomic, func() {
				compareColsRow(false, func() {
					hCenter(t.Space.Rel.Tight, func() {
						modelIconBox(s.modelIconHint(run.Model), 28, t.Radius.Inset)
						rptCell(run.Model, t.Type.CardTitle, style.Color{}, true, false, true, false, run.Model)
					}).Style(style.MinWidth(0))
				}, cmpHdrCol(colW, lHdr, oneB(run.LeftBackend)), cmpHdrCol(colW, rHdr, oneB(run.RightBackend)))
				spM, lm, rm := cmp.Or(run.SpeedMetric, core.CompareSpeedOutput), rptPtr(run.Left), rptPtr(run.Right)
				ratio := pick(run.SpeedupRatio != nil, trf("nodes.compare.ratio", "ratio", fmt.Sprintf("%.2f", rptPtr(run.SpeedupRatio))), compareMissing)
				for _, r := range [][3]string{
					{"models", sideM(run.Left != nil, run.LeftModel, run.Model), sideM(run.Right != nil, run.RightModel, run.Model)},
					{"quality", formatCompareQuality(lm), formatCompareQuality(rm)},
					{"latency_p50", fmtN(lm.LatencyP50Ms, 1, "ms"), fmtN(rm.LatencyP50Ms, 1, "ms")},
					{"latency_p95", fmtN(lm.LatencyP95Ms, 1, "ms"), fmtN(rm.LatencyP95Ms, 1, "ms")},
					{pick(spM == core.CompareSpeedDecode, "decode", "output"), fmtN(core.CompareSpeed(run.Left, spM), 1, "tok/s"), fmtN(core.CompareSpeed(run.Right, spM), 1, "tok/s")},
					{pick(spM == core.CompareSpeedDecode, "speedup_decode", "speedup"), compareMissing, ratio},
					{"memory", fmtN(lm.PeakMemoryBytes, 1<<30, "GiB"), fmtN(rm.PeakMemoryBytes, 1<<30, "GiB")},
				} {
					cardDivider()
					compareColsRow(true, func() { rptTip(trc(r[0]), 2) }, cmpValCol(colW, r[1], t.Type.Body, true), cmpValCol(colW, r[2], t.Type.Body, true))
				}
			})
			s.compareRunCategoriesCard(i, run, lHdr, rHdr)
		}
		if len(d.Cases) > 0 {
			reqSum := func(req *core.ReportRequest) string {
				if req == nil {
					return compareMissing
				}
				head := pick(strings.TrimSpace(emptyText(req.Quality)) != "", reportQualityFor(req.Quality), pick(req.State != "", stateLabelFor(design.ContextLocale(), req.State), ""))
				return cmp.Or(strings.Join(appendNonEmpty(nil, head, pick(req.LatencyMS != nil, fmt.Sprintf("%.0f ms", rptPtr(req.LatencyMS)), "")), " · "), compareMissing)
			}
			cardColumn(t.Space.Rel.Atomic, func() {
				compareColsRow(false, func() { rptHeadingRow(remixicon.FileText, 15, t.Color.FgSecondary, trc("cases"), 2) }, cmpHdrCol(colW, lHdr, nil), cmpHdrCol(colW, rHdr, nil))
				for _, it := range d.Cases {
					cardDivider()
					compareColsRow(true, func() { rptCell(it.CaseID, t.Type.Caption, style.Color{}, false, true, true, false, it.CaseID) }, cmpValCol(colW, reqSum(it.Left), t.Type.Caption, false), cmpValCol(colW, reqSum(it.Right), t.Type.Caption, false))
				}
			})
		}
	})
}

func (s *viewState) compareRunCategoriesCard(idx int, run core.ReportCompareRun, leftHeader, rightHeader string) {
	qDone := func(m *core.ReportCompareMetrics) bool {
		return m != nil && ((m.QualityComplete != nil && *m.QualityComplete) || (m.QualityComplete == nil && m.Rate != nil))
	}
	catRows, allOSOps := buildCompareCategoryRows(rptPtr(run.Left).Categories, rptPtr(run.Right).Categories)
	if len(catRows) == 0 {
		return
	}
	t, colW, deltaW := design.TokensOf(), compareColumnWidth(), ui.Current().Theme().Space(pick(isCompactContent(0), float32(16), float32(20)))
	lComp, rComp := qDone(run.Left), qDone(run.Right)
	cardColumn(t.Space.Rel.Atomic, func() {
		compareColsRow(false, func() {
			rptHeadingRow(remixicon.Layers, 15, t.Color.FgSecondary, tr(pick(allOSOps, "nodes.compare.os_breakdown", "nodes.compare.categories")), 2)
		}, cmpHdrCol(colW, leftHeader, nil), cmpHdrCol(colW, rightHeader, nil), cmpHdrCol(deltaW, tr("nodes.compare.delta"), nil))
		for _, r := range catRows {
			cardDivider()
			lVal, rVal := formatCompareCategoryCell(r.Left, lComp), formatCompareCategoryCell(r.Right, rComp)
			dVal, dSign := formatCompareCategoryDelta(r.Left, r.Right, lComp, rComp)
			dColor := pick(dVal == compareMissing, t.Color.FgTertiary, pick(dSign > 0, semanticAccentColor(t.Color.Success), pick(dSign < 0, semanticAccentColor(t.Color.Danger), t.Color.FgSecondary)))
			dAttrs := rptPushIf([]style.Attr{style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(dColor), style.MaxWidth(deltaW), style.SingleLine(true)}, dSign != 0, style.FontWeight(600))
			compareColsRow(true, func() { rptTip(r.Label, 2) }, cmpValCol(colW, lVal, t.Type.Body, true), cmpValCol(colW, rVal, t.Type.Body, true), cmpCol{deltaW, func() { ui.Text(dVal).Style(dAttrs...).Selectable() }})
		}
	}).Key(fmt.Sprintf("report-compare-categories-%d-%s", idx, run.Model))
}

func (s *viewState) resolveLocalRunDirForReport(ref string, run core.ReportRun) string {
	if _, _, remote := remoteReportReferenceParts(ref); remote || run.Diagnostic {
		return ""
	}
	dir := strings.TrimSpace(run.Source.Path)
	if dir == "" || filepath.IsAbs(dir) {
		return cleanMatchPath(dir)
	}
	if !filepath.IsLocal(dir) {
		return ""
	}
	if !filepath.IsAbs(ref) {
		if s.service == nil {
			return ""
		}
		if p, err := s.service.ReportFile(ref + "/studio.json"); err == nil {
			ref = filepath.Dir(p)
		} else {
			return ""
		}
	}
	resolved, err := core.Resolve(ref, dir)
	return pick(err == nil, resolved, "")
}
func resolveCatalogBindingForRun(candidates []string) (string, string) {
	artID, binding, _ := community.ResolveCatalogBinding(candidates, "", "")
	return artID, binding
}
func buildSubmissionFromReportRun(runDir string, run core.ReportRun, visibility, note string) (community.SubmissionPayload, error) {
	return buildSubmissionFromReportRunWithService(nil, runDir, run, visibility, note)
}
func buildSubmissionFromReportRunWithService(svc *core.Service, runDir string, run core.ReportRun, visibility, note string) (community.SubmissionPayload, error) {
	opts := community.ProjectOptions{Visibility: pick(visibility == "anonymous", "anonymous", "public"), Note: note, TruncateNote: true, RunID: run.Source.RunID}
	if svc != nil {
		return svc.ProjectReportRunForCommunity(context.Background(), runDir, run, opts)
	}
	return community.ProjectStudioRun(runDir, community.StudioRunInputFromReportRun(run), opts)
}
func maxLabelButtonWidth(size design.ControlSize, chrome float32, labels []string) (maxW float32) {
	m := design.TactileButtonMetricsFor(size)
	for _, lbl := range labels {
		maxW = max(maxW, float32(math.Ceil(float64(cachedMeasureTextWidth(lbl, m.LabelSize, 600, false))))+chrome)
	}
	return maxW
}
func leadingIconButtonMinWidth(labels ...string) float32 {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	return maxLabelButtonWidth(design.SizeMD, m.IconPaddingX+m.PaddingX+m.Border*2+m.IconSize+m.IconGap+2, labels)
}
func buttonMinWidthForLabels(size design.ControlSize, labels ...string) float32 {
	m := design.TactileButtonMetricsFor(size)
	return maxLabelButtonWidth(size, tactileButtonHorizontalChrome(design.ButtonPrimary, m)+2, labels)
}
func (s *viewState) shareWorkspaceButton() {
	rptClick(inlineButton(design.ButtonSecondary, tr("reports.community.open_me")), func() { s.openMySpace(spaceTabSubmissions, 0) })
}

func (s *viewState) renderCommunityShare(src *shareSource) {
	if src.manifest == "" {
		return
	}
	cardDivider()
	t, auth, trc := design.TokensOf(), s.ensureCommunityAuthLoaded(), func(k string) string { return tr("reports.community." + k) }
	key := shareKey{project: community.SupabaseURL(), userID: auth.UserID, manifest: src.manifest}
	share := s.community.shares[key]
	rptWhen(share == nil, func() { share = &shareState{visibility: "public"}; setMap(&s.community.shares, key, share) })
	rptWhen(share.problem == "reports.community.error_auth" && share.authStamp != s.community.authStamp, func() { share.problem = "" })
	signedIn := auth.Authenticated && key.userID != "" && strings.TrimSpace(auth.GitHubLogin) != ""
	sIcon := func(ic func() *ui.SVG, c style.Color) {
		rptBox(shareIconWidth, 32, func() { design.Icon(ic).Style(style.Width(18), style.Height(18), style.TextColor(c)) })
	}
	rptCol("community-share-"+key.manifest+"-"+key.userID, style.Gap(t.Space.Rel.Tight), sizeHeightTransition()).Children(func() {
		if res := share.result; res.Outcome != "" {
			rej := res.Status == "rejected"
			kind, status := pick(rej, design.StateWarning, design.StateSuccess), pick(res.Status == "pending" || res.Status == "approved" || rej, trc(res.Status), "")
			hWrapCenter(t.Space.Rel.Tight, func() {
				hCenter(t.Space.Rel.Group, func() {
					sIcon(pick(rej, remixicon.CircleAlert, remixicon.CircleCheck), design.StateScale(kind).Fg)
					ui.Text(trc(pick(res.Outcome == "duplicate", "status_duplicate", "status_created"))).Style(style.FontWeight(600), style.TextColor(t.Color.FgPrimary))
				})
				rptWhen(status != "", func() { smBadge(status, pick(res.Status == "pending", design.StateNeutral, kind), badgeSoft) })
				vis := pick(res.Visibility == "anonymous", trc("visibility_anonymous"), pick(res.Visibility == "public" && auth.GitHubLogin != "", "@"+auth.GitHubLogin, ""))
				rptWhen(vis != "", func() { secondaryCaption(vis) })
				rptGrow()
				s.shareWorkspaceButton()
			}).Style(style.Width(style.Fill))
			return
		}
		row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Group))
		compact := compactForWidth(containerWidth(row, 0), 548)
		row.Children(func() {
			anon, attr := share.visibility == "anonymous", trf("reports.community.public_attribution", "login", auth.GitHubLogin)
			basisW := max(currentTheme().Rem(18), cachedMeasureTextWidth(attr, t.Type.Caption, 0, false)+shareIconWidth+t.Space.Rel.Group)
			ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Grow(1), style.Basis(basisW), style.MinWidth(0), style.MaxWidth(style.Percent(100))).Children(func() {
				sIcon(remixicon.Globe, t.Color.FgSecondary)
				vGrow(t.Space.Rel.Atomic, func() {
					hWrapCenter(t.Space.Rel.Tight, func() {
						heading(trc("heading"), 3).Style(style.NoShrink(true))
						rptWhen(signedIn && !anon, func() { secondaryCaption(attr).Style(style.MaxWidth(style.Percent(100))) })
					}).Style(style.Width(style.Fill), style.MinWidth(0))
					secondaryCaption(pick(src.svgCount > 0, trf("reports.community.includes_svg", "count", src.svgCount), pick(src.svg, trc("svg_gallery"), pick(anon, trc("summary_anonymous"), trc(pick(signedIn, "summary", "signed_out"))))))
				})
			})
			ui.Row().Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
				switch {
				case !signedIn, share.problem == "reports.community.error_auth":
					secondaryActionButton(tr("settings.community.sign_in"), s.community.signingIn).Disabled(s.community.signingIn).OnClick(func() { rptWhen(!s.community.signingIn, func() { s.startCommunityGitHubSignIn(); notifyActiveView() }) })
				case share.problem == "reports.community.error_withdrawn", share.problem == "reports.community.error_account":
					s.shareWorkspaceButton()
				case share.problem == "reports.community.error_changed", share.problem == "reports.community.error_suite", share.problem == "reports.community.error_size":
					return
				default:
					segmentedControl(trc("visibility_label"), &share.visibility, []design.NativeSelectOption[string]{{Value: "public", Label: trc("visibility_public"), Disabled: share.busy}, {Value: "anonymous", Label: trc("visibility_anonymous"), Disabled: share.busy}})
					tooLong, noteDis := community.NoteUnits(share.note) > community.MaxNoteUnits, community.NoteUnits(share.note) > community.MaxNoteUnits || share.busy
					noteLbl := trc(pick(share.noteOpen, "hide_note", pick(strings.TrimSpace(share.note) != "", "edit_note", "add_note")))
					noteBtn := pick(compact, func() ui.Element { return cardGhostIconButton(remixicon.MessageSquare, noteLbl) }, func() ui.Element {
						return leadingIconButton(design.ButtonGhost, remixicon.MessageSquare, noteLbl).Style(style.MinWidth(leadingIconButtonMinWidth(trc("add_note"), trc("hide_note"), trc("edit_note"))))
					})()
					noteBtn.Expanded(share.noteOpen).Disabled(noteDis).OnClick(func() { rptWhen(!noteDis, func() { share.noteOpen = !share.noteOpen; notifyActiveView() }) })
					m, idleLbl, busyLbl := design.TactileButtonMetricsFor(design.SizeMD), trc(pick(share.problem != "", "retry", "share_button")), trc("submitting")
					b := styleButtonSize(design.Button("", design.ButtonPrimary).Key("community-share-submit-"+key.manifest), design.SizeMD).Style(style.MinWidth(leadingIconButtonMinWidth(trc("share_button"), trc("retry"))), style.Justify(style.Center), style.Align(style.Center))
					fg, _, _, _ := applyTactileButtonMaterial(b, design.TactileButtonTokensFor(design.ButtonPrimary, currentTheme().Dark), m)
					showSpin := delayedVisible(b, "share-submit-spinner", share.busy)
					busyHold := share.busy || showSpin
					b.Label(pick(busyHold, busyLbl, idleLbl)).Disabled(tooLong || busyHold)
					applyButtonOpticalPaddingWithMetrics(b, m, pick(showSpin, buttonIconNone, buttonIconLeading))
					if showSpin {
						b.Children(func() { design.DotLoader(dots.PatternSpinner, m.IconSize, fg, busyLbl) })
					} else {
						b.Children(func() {
							hCenter(m.IconGap, func() {
								rptIcon(remixicon.CircleArrowUp, m.IconSize, fg).Role(ui.RoleNone)
								ui.Text(idleLbl).Style(style.FontSize(m.LabelSize), style.FontWeight(600), style.SingleLine(true))
							})
						})
						rptWhen(!tooLong && !busyHold, func() { rptClick(b, func() { s.submitCommunityShare(src, key, share) }) })
					}
				}
			})
		})
		collapseReveal("community-share-note-"+key.manifest, signedIn && share.noteOpen && !share.busy, 0, func() {
			_ = bindSignal(&share.note, true)
			cntW := tabularSampleWidth(fmt.Sprintf("%d / %d", community.MaxNoteUnits, community.MaxNoteUnits), t.Type.Caption, 400)
			fillRow(t.Space.Rel.Group, func() {
				field := studioTextBox(&share.note, design.TextBoxOptions{Placeholder: trc("note_placeholder")}).Label(trc("note_label")).Style(style.Grow(1), style.MinWidth(0)).AutoFocus()
				units := community.NoteUnits(share.note)
				var counter ui.Element
				cntAttrs := rptPushIf([]style.Attr{style.SingleLine(true)}, units > community.MaxNoteUnits, style.TextColor(design.StateScale(design.StateDanger).Fg))
				ui.Row().Style(style.MinWidth(cntW), style.NoShrink(true), style.Justify(style.End)).Children(func() { counter = captionNum(fmt.Sprintf("%d / %d", units, community.MaxNoteUnits)).Style(cntAttrs...) })
				field.DescribedBy(counter)
			})
		})
		collapseReveal("community-share-err-reveal-"+key.manifest, share.problem != "", 0, func() {
			isResp := share.problem == "reports.community.error_response"
			noticeBanner(noticeBannerOptions{Key: "community-share-err-" + key.manifest, Kind: pick(isResp, design.StateWarning, design.StateDanger), Size: bannerCompact, Message: tr(share.problem), NoTransition: true, Actions: rptFn(isResp, s.shareWorkspaceButton)})
		})
	})
}

func isOSOpsSuite(raw string) bool {
	l := strings.ToLower(strings.TrimSpace(raw))
	return l == "zh-os-ops" || strings.HasPrefix(l, "zh-os-ops-") || strings.HasPrefix(l, "zh-os-ops ") || strings.HasPrefix(l, "zh-os-ops·") || strings.HasPrefix(l, "zh-os-ops@")
}
func buildOSOpsBreakdown(resolve func(id string) (*int, *int, *float64)) (bd osOpsBreakdown) {
	for i, p := range canonicalOSOpsPlatforms {
		item := osOpsScoreItem{ID: p.ID, LabelKey: p.LabelKey}
		if passed, total, rate := resolve(p.ID); rate != nil {
			item.HasValue, item.Passed, item.Total, item.PassRate, bd.Any = true, passed, total, rate, true
		}
		bd.Items[i] = item
	}
	return bd
}
func osOpsBreakdownFromCategories(cats []core.ReportCategory) osOpsBreakdown {
	return buildOSOpsBreakdown(func(id string) (*int, *int, *float64) {
		if i := slices.IndexFunc(cats, func(c core.ReportCategory) bool { return strings.TrimSpace(c.ID) == id }); i >= 0 {
			if r, p64, t64, ok := categoryRateValue(&cats[i]); ok {
				p, tot := int(p64), int(t64)
				return &p, &tot, &r
			}
		}
		return nil, nil, nil
	})
}
func osOpsBreakdownFromCategoryScores(scores map[string]catalog.CategoryScore) osOpsBreakdown {
	return buildOSOpsBreakdown(func(id string) (*int, *int, *float64) {
		if sc, ok := scores[id]; ok && sc.Total > 0 && sc.Passed >= 0 && sc.Passed <= sc.Total {
			p, tot, r := sc.Passed, sc.Total, sc.PassRate
			rptWhen(math.IsNaN(r) || math.IsInf(r, 0) || r < 0 || r > 1 || (r == 0 && p > 0), func() { r = float64(p) / float64(tot) })
			return &p, &tot, &r
		}
		return nil, nil, nil
	})
}
func osOpsBreakdownFromMedianRates(rates map[string]float64) osOpsBreakdown {
	return buildOSOpsBreakdown(func(id string) (*int, *int, *float64) {
		if r, ok := rates[id]; ok && !math.IsNaN(r) && !math.IsInf(r, 0) && r >= 0 && r <= 1 {
			return nil, nil, &r
		}
		return nil, nil, nil
	})
}
func osOpsBreakdownFromLeaderboardRow(row leaderboardRow) osOpsBreakdown {
	if bd := osOpsBreakdownFromCategoryScores(row.CategoryScores); bd.Any {
		return bd
	}
	return osOpsBreakdownFromMedianRates(row.MedianCategoryPassRates)
}
func osOpsPassRateFor(row leaderboardRow, osID string) *float64 {
	for _, item := range osOpsBreakdownFromLeaderboardRow(row).Items {
		if item.ID == osID {
			return item.PassRate
		}
	}
	return nil
}
func formatOSOps(item osOpsScoreItem, withPct bool) string {
	if !item.HasValue || item.PassRate == nil {
		return "—"
	}
	if item.Passed != nil && rptPtr(item.Total) > 0 {
		return pick(withPct, fmt.Sprintf("%d/%d · %.0f%%", *item.Passed, *item.Total, *item.PassRate*100), fmt.Sprintf("%d/%d", *item.Passed, *item.Total))
	}
	return fmt.Sprintf("%.1f%%", *item.PassRate*100)
}
func formatOSOpsMetricCell(item osOpsScoreItem) string           { return formatOSOps(item, true) }
func formatBatchOSOpsCell(item osOpsScoreItem, comp bool) string { return formatOSOps(item, comp) }
func formatOSOpsInlineText(bd osOpsBreakdown) string {
	if !bd.Any {
		return ""
	}
	return tr(bd.Items[0].LabelKey) + " " + formatOSOps(bd.Items[0], false) + " · " + tr(bd.Items[1].LabelKey) + " " + formatOSOps(bd.Items[1], false) + " · " + tr(bd.Items[2].LabelKey) + " " + formatOSOps(bd.Items[2], false)
}
func osOpsRateDotColor(item osOpsScoreItem) style.Color {
	t := design.TokensOf()
	if !item.HasValue || item.PassRate == nil {
		return t.Color.BorderStrong
	}
	return pick(*item.PassRate >= 0.8, t.Color.Success.Solid, pick(*item.PassRate >= 0.5, t.Color.Info.Solid, t.Color.Warning.Solid))
}

func renderOSOpsInlineStrip(bd osOpsBreakdown, compact bool) {
	if !bd.Any {
		return
	}
	t := design.TokensOf()
	hWrapCenter(t.Space.Rel.Atomic, func() {
		for _, item := range bd.Items {
			val := formatOSOps(item, !compact)
			ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.SM), style.Background(t.Color.Sunken), style.NoShrink(true)).Children(func() {
				rptDot(osOpsRateDotColor(item))
				ui.Text(tr(item.LabelKey)).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgSecondary), style.SingleLine(true))
				ui.Text(val).Style(style.FontSize(t.Type.ShellLabel), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(pick(!item.HasValue || val == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true))
			})
		}
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func renderReportOSOpsSummaryBand(bd osOpsBreakdown, complete bool) {
	if !bd.Any {
		return
	}
	t := design.TokensOf()
	responsiveHost(func(w float32) {
		rptSplit("report-os-ops-band", compactForWidth(w, defaultCompactContainerWidth), 3, func(i int) {
			item := bd.Items[i]
			missing := !item.HasValue || item.PassRate == nil
			valText := pick(!missing && item.Passed != nil && rptPtr(item.Total) > 0, fmt.Sprintf("%d / %d", rptPtr(item.Passed), rptPtr(item.Total)), "—")
			pctText := pick(!missing && complete, fmt.Sprintf("%.0f%%", rptPtr(item.PassRate)*100), "")
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)).Children(func() {
				hRow(t.Space.Rel.Atomic, func() {
					rptDot(osOpsRateDotColor(item))
					secondaryCaption(tr(item.LabelKey)).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true))
					rptWhen(pctText != "", func() { rptCap(pctText).Style(style.NoShrink(true)) })
				})
				ui.Text(valText).Style(style.FontSize(t.Type.Metric), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(pick(missing, t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true)).Selectable()
				rptWhen(!missing && complete, func() { renderHorizontalRatioBar(*item.PassRate, osOpsRateDotColor(item)) })
			})
		})
	})
}

func buildCompareCategoryRows(left, right []core.ReportCategory) (rows []compareCategoryRow, allOSOps bool) {
	if len(left) == 0 && len(right) == 0 {
		return nil, false
	}
	byID, hasOS := [2]map[string]core.ReportCategory{{}, {}}, false
	for side, cats := range [2][]core.ReportCategory{left, right} {
		for _, c := range cats {
			if id := strings.TrimSpace(c.ID); id != "" {
				byID[side][id], hasOS = c, hasOS || id == "os_windows" || id == "os_linux" || id == "os_macos"
			}
		}
	}
	seen, get := map[string]bool{}, func(side int, id string) *core.ReportCategory {
		if c, ok := byID[side][id]; ok {
			return &c
		}
		return nil
	}
	add := func(id string) {
		if id = strings.TrimSpace(id); id == "" || seen[id] {
			return
		}
		seen[id] = true
		l, r, lbl := get(0, id), get(1, id), ""
		for _, p := range canonicalOSOpsPlatforms {
			rptWhen(p.ID == id, func() { lbl = tr(p.LabelKey) })
		}
		if lbl == "" {
			if lbl = categoryLabelFor(id); lbl == "" || lbl == id {
				lbl = cmp.Or(categoryLabelFor(strings.TrimSpace(rptPtr(l).Label)), categoryLabelFor(strings.TrimSpace(rptPtr(r).Label)), lbl)
			}
		}
		rows = append(rows, compareCategoryRow{id, lbl, l, r})
	}
	if hasOS {
		for _, p := range canonicalOSOpsPlatforms {
			add(p.ID)
		}
	}
	for _, cats := range [2][]core.ReportCategory{left, right} {
		for _, c := range cats {
			add(c.ID)
		}
	}
	return rows, hasOS && len(rows) == len(canonicalOSOpsPlatforms)
}

func categoryRateValue(c *core.ReportCategory) (rate float64, passed, total int64, ok bool) {
	if c == nil || c.Rate.Numerator == nil || rptPtr(c.Rate.Denominator) <= 0 || *c.Rate.Numerator < 0 || *c.Rate.Numerator > *c.Rate.Denominator {
		return 0, 0, 0, false
	}
	return float64(*c.Rate.Numerator) / float64(*c.Rate.Denominator), *c.Rate.Numerator, *c.Rate.Denominator, true
}
func formatCompareCategoryCell(c *core.ReportCategory, complete bool) string {
	rate, passed, total, ok := categoryRateValue(c)
	return pick(!ok, compareMissing, pick(complete, fmt.Sprintf("%.1f%% (%d/%d)", rate*100, passed, total), fmt.Sprintf("%d/%d", passed, total)))
}
func formatCompareCategoryDelta(left, right *core.ReportCategory, leftComplete, rightComplete bool) (string, int) {
	lr, _, _, lok := categoryRateValue(left)
	rr, _, _, rok := categoryRateValue(right)
	if !leftComplete || !rightComplete || !lok || !rok {
		return compareMissing, 0
	}
	diffPct := (rr - lr) * 100
	if math.Abs(diffPct) < 0.05 {
		return "0.0%", 0
	}
	return pick(diffPct > 0, fmt.Sprintf("+%.1f%%", diffPct), fmt.Sprintf("%.1f%%", diffPct)), pick(diffPct > 0, 1, -1)
}
