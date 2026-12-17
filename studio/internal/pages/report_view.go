package pages

import (
	"cmp"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type reportViewState struct {
	reference                            string
	index                                *core.ReportIndex
	failure                              *core.ApiError
	loading                              bool
	loadSeq                              uint64
	run                                  int
	runQuery                             string
	overview, categories, requests       pageTableState
	overviewSort, requestsPage, svgIndex int
	overviewCollapsed, svgStageErr       bool
	requestsQuery, requestsFilter        string
	svgStage                             svgStageView
	svgLoadedKey                         string
	detailCaseOpen                       bool
	detailCaseIndex                      int
	derived                              reportViewDerivedCache
}

func (s *viewState) readReport(reference string) (*core.ReportIndex, *core.ApiError) {
	if s.service == nil {
		return nil, core.Err("not_found")
	}
	if nodeID, reportID, ok := remoteReportReferenceParts(reference); ok {
		return s.service.RemoteReportIndex(nodeID, reportID)
	}
	return s.service.ReportIndex(reference)
}

func (s *viewState) hasCachedReportExclusivity(reference string) bool {
	if _, _, remote := remoteReportReferenceParts(reference); remote || s.reportExclusivities == nil || reference == "" {
		return false
	}
	if _, ok := s.reportExclusivities[reference]; ok {
		return true
	}
	if base := filepath.Base(reference); base != "" && base != "." && base != "/" {
		_, ok := s.reportExclusivities[base]
		return ok
	}
	return false
}

func (s *viewState) storeReportExclusivity(reference, status string) {
	if _, _, remote := remoteReportReferenceParts(reference); remote || reference == "" || status == "" {
		return
	}
	setMap(&s.reportExclusivities, reference, status)
	if base := filepath.Base(reference); base != "" && base != "." && base != "/" {
		s.reportExclusivities[base] = status
	}
}

func (s *viewState) retryOpenedReport() {
	if s.openedReport == nil {
		return
	}
	returnSweep := s.reportReturnSweepID
	s.openReportAtRun(s.openedReport.reference, s.openedReport.run)
	s.reportReturnSweepID = returnSweep
}

func clampReportRunIndex(index *core.ReportIndex, run int) int {
	if index == nil || len(index.Runs) == 0 || run <= 0 {
		return 0
	}
	return min(run, len(index.Runs)-1)
}

func (s *viewState) openReport(reference string) { s.openReportAtRun(reference, 0) }

func (s *viewState) openReportSync(reference string, runIndex int, remoteRef bool) {
	index, e := s.readReport(reference)
	if s.service != nil && !remoteRef && reference != "" && !s.hasCachedReportExclusivity(reference) {
		s.storeReportExclusivity(reference, s.service.ReportExclusivity(reference))
	}
	s.openedReport = &reportViewState{reference: reference, index: index, failure: e, run: clampReportRunIndex(index, runIndex)}
}

func (s *viewState) hasSummaryRemoteExclusivity(reference string) bool {
	for _, rep := range s.reportSummaries() {
		if rep.ReportRef == reference && strings.TrimSpace(rep.Exclusivity) != "" {
			return true
		}
	}
	return false
}

func (s *viewState) tryOpenCachedReport(reference, nodeID, remoteReportID string, remoteRef bool, runIndex int) bool {
	if s.service == nil {
		return false
	}
	cached, ok := s.service.CachedReportIndex(reference)
	if !ok {
		return false
	}
	s.openedReport = &reportViewState{reference: reference, index: cached, run: clampReportRunIndex(cached, runIndex)}
	svc := s.service
	if remoteRef {
		_, hasRemoteExcl := s.nodes.remoteReportExclusivities[reference]
		if !hasRemoteExcl && !s.hasSummaryRemoteExclusivity(reference) && !s.nodes.remoteReportExclLoading[reference] {
			setMap(&s.nodes.remoteReportExclLoading, reference, true)
			go func() {
				remoteExcl := fetchRemoteReportExclusivity(svc, nodeID, remoteReportID)
				s.updateViewIfActive(func() {
					delete(s.nodes.remoteReportExclLoading, reference)
					setMap(&s.nodes.remoteReportExclusivities, reference, remoteExcl)
				})
			}()
		}
		return true
	}
	if reference != "" && !s.hasCachedReportExclusivity(reference) {
		go func() {
			excl := svc.ReportExclusivity(reference)
			s.updateViewIfActive(func() { s.storeReportExclusivity(reference, excl) })
		}()
	}
	return true
}

func (s *viewState) startAsyncReportLoad(reference, nodeID, remoteReportID string, remoteRef bool, runIndex int) {
	s.reportLoadSeq++
	seq := s.reportLoadSeq
	s.openedReport = &reportViewState{reference: reference, loading: true, loadSeq: seq, run: max(0, runIndex)}
	needExcl := s.service != nil && !remoteRef && reference != "" && !s.hasCachedReportExclusivity(reference)
	_, hasRemoteExcl := s.nodes.remoteReportExclusivities[reference]
	needRemoteExcl, svc := s.service != nil && remoteRef && !hasRemoteExcl, s.service
	go func() {
		index, e := s.readReport(reference)
		var excl, remoteExcl string
		if needExcl && svc != nil {
			excl = svc.ReportExclusivity(reference)
		} else if needRemoteExcl && svc != nil {
			remoteExcl = fetchRemoteReportExclusivity(svc, nodeID, remoteReportID)
		}
		s.updateViewIfActive(func() {
			if excl != "" {
				s.storeReportExclusivity(reference, excl)
			} else if needRemoteExcl {
				setMap(&s.nodes.remoteReportExclusivities, reference, remoteExcl)
			}
			if s.openedReport == nil || s.openedReport.loadSeq != seq {
				return
			}
			s.openedReport.loading, s.openedReport.index, s.openedReport.failure = false, index, e
			s.openedReport.run = clampReportRunIndex(index, s.openedReport.run)
		})
	}()
}

func (s *viewState) openReportAtRun(reference string, runIndex int) {
	if s.speed != nil {
		s.speed.opened = nil
	}
	s.nodes.compareOpen, s.nodes.comparePickerOpen, s.reportReturnSweepID, s.historyDetailPath = false, false, "", ""
	s.closeOpenedReport()
	s.selected = "reports"
	nodeID, remoteReportID, remoteRef := remoteReportReferenceParts(reference)

	if s.win == nil && s.updateWindow == nil {
		s.openReportSync(reference, runIndex, remoteRef)
		return
	}
	if s.tryOpenCachedReport(reference, nodeID, remoteReportID, remoteRef, runIndex) {
		return
	}
	s.startAsyncReportLoad(reference, nodeID, remoteReportID, remoteRef, runIndex)
}

func (s *viewState) reportView(c *ui.Context) {
	report := s.openedReport
	if report == nil {
		return
	}
	host := ui.Column(c.Key("report-view-" + report.reference)).FillWidth().MinWidth(0).MinHeight(360).Gap(tokens(c).Space.Rel.Section).Transition(sizeHeightTransition(c))
	lmHandles := ui.Local(host, "report-landmark-handles", func() map[string]*ui.Handle { return map[string]*ui.Handle{} })
	showLoading := delayedVisible(c, host, "report-load", report.loading)
	host.Children(func() {
		if report.loading {
			if showLoading {
				pageLoadingSkeleton(c)
			}
			return
		}
		if report.failure != nil {
			errorRecoveryBanner(c, report.failure, func() {
				refreshIconButton(c, tr(c, "reports.detail.retry_read"), false).OnClick(s.retryOpenedReport)
			})
			return
		}
		if len(report.index.Runs) == 0 {
			emptyGuideCard(c, emptyGuideOptions{Icon: remixicon.FileText, Title: tr(c, "reports.detail.empty_runs"), Surface: emptyCard})
			return
		}
		report.run = clampReportRunIndex(report.index, report.run)
		facets := report.batchFacets()
		sweepID := s.findSweepIDForOpenedReport()
		run := report.index.Runs[report.run]
		renderPageLandmarkSection(c, *lmHandles, "report-lm-header", reportModel(run), func() {
			s.reportHeaderCard(c, report, facets, sweepID)
		})
		if s.openedReport == nil {
			return
		}
		if len(report.index.Runs) > 1 {
			prevRun := report.run
			renderPageLandmarkSection(c, *lmHandles, "report-lm-batch", tr(c, "reports.batch.title"), func() {
				report.batchOverviewView(c, facets)
			})
			if report.run != prevRun || s.openedReport != report {
				sweepID = s.findSweepIDForOpenedReport()
			}
		}
		run = report.index.Runs[report.run]
		reportMetrics(c, run)
		if len(run.SVGOutputs) > 0 {
			renderPageLandmarkSection(c, *lmHandles, "report-lm-svg", tr(c, "reports.svg.title"), func() {
				s.reportSVGSection(c, report, run)
			})
		} else {
			s.reportSVGSection(c, report, run)
		}
		reportTelemetryBand(c, run)
		renderPageLandmarkSection(c, *lmHandles, "report-lm-categories", tr(c, "reports.tables.categories.title"), func() {
			report.categoryView(c, run)
		})
		renderPageLandmarkSection(c, *lmHandles, "report-lm-profile", tr(c, "reports.detail.profile.title"), func() {
			reportSummaryGrid(c,
				func(c *ui.Context) { reportProfileView(c, run) },
				func(c *ui.Context) { s.reportSourceView(c, report, run, sweepID) },
			)
		})
		if s.openedReport == nil {
			return
		}
		renderPageLandmarkSection(c, *lmHandles, "report-lm-requests", tr(c, "reports.tables.requests.title"), func() {
			report.requestView(c, run)
		})
		s.reportCaseDrawer(c, report, run)
	})
}

func (s *viewState) reportHeaderCard(c *ui.Context, report *reportViewState, facets reportBatchFacets, sweepID string) {
	t, run := tokens(c), report.index.Runs[report.run]
	cardColumn(c, t.Space.Rel.Group, func() {
		header := ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Group)
		header.Children(func() {
			modelIconBox(c, s.modelIconHint(reportModel(run)), 38, concentricRadius(t.Radius.Surface, t.Card.Padding))
			ui.Column(c).Grow(1).MinWidth(220).Gap(t.Space.Rel.Atomic).Children(func() {
				s.reportHeaderBadges(c, report, run, sweepID)
				reportHeaderMeta(c, report, run)
			})
			if len(report.index.Runs) > 1 {
				report.runPicker(c, facets)
			}
		})
		s.renderReportCommunityShare(c, header, report.reference, &report.index.Runs[report.run])
	})
}

func (s *viewState) reportHeaderBadges(c *ui.Context, report *reportViewState, run core.ReportRun, sweepID string) {
	t, engineName := tokens(c), reportRunEngine(run)
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		if run.Facets.BundleLabel != "" {
			ui.Box(c.Key("report-hdr-bundle")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				smBadge(c, reportText(run.Facets.BundleLabel), stateNeutral, badgeOutline)
			})
		}
		if engineName != "" {
			ui.Box(c.Key("report-hdr-engine")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				s.enginePill(c, engineName)
			})
		}
		if core.ComputeBackendLabel(run.Profile.Engine.Backend) != "" {
			ui.Box(c.Key("report-hdr-backend")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				computeBackendBadge(c, run.Profile.Engine.Backend)
			})
		}
		if run.Summary.StopReason != "" {
			ui.Box(c.Key("report-hdr-stop")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				smBadge(c, stopReasonLabelFor(c, run.Summary.StopReason), stopReasonStateKind(run.Summary.StopReason), badgeDot)
			})
		}
		if run.Diagnostic {
			ui.Box(c.Key("report-hdr-diag")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				smBadge(c, tr(c, "reports.detail.diagnostic_badge"), stateWarning, badgeSoft)
			})
		}
		if sweepID != "" {
			clicked := false
			ui.Box(c.Key("report-hdr-sweep")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
				clicked = sweepHistoryBadgeClicked(c, "report-detail-sweep-"+report.reference)
			})
			if clicked {
				s.openSweepFromReports(sweepID, report.reference)
				return
			}
		}
		collapseExclusivityBadge(c, "report-hdr-excl-"+report.reference, s.reportExclusivity(report.reference))
	}).MinHeight(badgeRowMinHeight(c))
}

func reportHeaderMeta(c *ui.Context, report *reportViewState, run core.ReportRun) {
	t, id := tokens(c), displayName(report.reference)
	rid := ""
	if len(report.index.Runs) == 1 {
		if raw := strings.TrimSpace(run.Source.RunID); raw != "" && raw != id {
			rid = raw
		}
	}
	cpu := strings.TrimSpace(emptyText(run.Profile.Machine.CPU))
	hWrapCenter(c, t.Space.Rel.Atomic, func() {
		idEl := captionNum(c, id).MinWidth(0).MaxWidthPercent(100).SingleLine().TruncateMiddle().Selectable()
		studioTooltipIfTruncated(c, idEl, id, id, t.Type.Caption, false)
		if rid != "" {
			hCenter(c, t.Space.Rel.Atomic, func() {
				tertiaryCaption(c, "·").Shrink(0)
				ridEl := captionNum(c, rid).MinWidth(0).MaxWidthPercent(100).SingleLine().TruncateMiddle().Selectable()
				studioTooltipIfTruncated(c, ridEl, rid, rid, t.Type.Caption, false)
			}).MinWidth(0).MaxWidthPercent(100)
		}
		if cpu != "" {
			hCenter(c, t.Space.Rel.Atomic, func() {
				tertiaryCaption(c, "·").Shrink(0)
				captionNum(c, cpu).MinWidth(0).Selectable()
			}).MinWidth(0)
		}
	}).FillWidth().MinWidth(0)
}

func reportSectionCard(c *ui.Context, icon func() *ui.SVG, title string, trailing func(), body func()) {
	t := tokens(c)
	cardColumn(c, t.Space.Rel.Group, func() {
		hWrapCenter(c, t.Space.Rel.Tight, func() {
			if icon != nil {
				components.Icon(c, icon).Size(15, 15).TextColor(t.Color.FgSecondary).Shrink(0)
			}
			heading(c, title, 2)
			if trailing != nil {
				ui.Box(c).Grow(1)
				trailing()
			}
		}).FillWidth()
		if body != nil {
			body()
		}
	})
}

type reportKVRowOptions struct {
	tabular, muted, emphasize bool
	icon                      func()
}

func reportKVRow(c *ui.Context, label, value string, tabular, muted, emphasize bool) {
	reportKVRowStyled(c, label, value, reportKVRowOptions{tabular: tabular, muted: muted, emphasize: emphasize})
}

func reportKVRowStyled(c *ui.Context, label, value string, opts reportKVRowOptions) {
	t := tokens(c)
	isMuted := opts.muted || value == "" || value == "—"
	renderText := func() {
		el := ui.Text(c, value).TextColor(pick(isMuted, t.Color.FgTertiary, t.Color.FgPrimary)).Grow(1).MinWidth(0).Selectable().
			Label(trf(c, "device.row.aria_label", "label", label, "value", value))
		if opts.tabular {
			el.FontFeatures("tnum")
		}
		if opts.emphasize && !opts.muted && value != "—" {
			el.Bold()
		}
	}
	renderVal := func() {
		if opts.icon == nil {
			renderText()
			return
		}
		ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Children(func() {
			ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(opts.icon)
			renderText()
		})
	}
	if compactLayout(c) {
		ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.ControlY, 0).Children(func() {
			secondaryCaption(c, label)
			renderVal()
		})
		return
	}
	row := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Start).Gap(t.Space.Rel.Group).Padding(t.Space.Inset.ControlY, 0)
	labelW := kvLabelWidthFor(c, containerWidth(c, row, 0))
	row.Children(func() {
		ui.Box(c).Width(labelW).Shrink(0).Children(func() { secondaryCaption(c, label) })
		ui.Box(c).Grow(1).MinWidth(0).Children(renderVal)
	})
}

func reportKVDivider(c *ui.Context) { cardDivider(c) }

func stopReasonStateKind(raw string) stateKind {
	switch raw {
	case "plan_finished", "completed":
		return stateSuccess
	case "run_in_progress":
		return stateActive
	case "user_cancelled", "cancelled", "interrupted_checkpoint", "diagnostic_run_not_formal", "unscorable_case", "service_stop_unconfirmed":
		return stateWarning
	default:
		return stateNeutral
	}
}

func reportSummaryGrid(c *ui.Context, cards ...func(*ui.Context)) {
	if compactLayout(c) {
		for _, build := range cards {
			build(c)
		}
		return
	}
	ui.Grid(c).Columns(2).Gap(tokens(c).Space.Rel.Group).Children(func() {
		for _, build := range cards {
			build(c)
		}
	})
}

func stopReasonLabelFor(c *ui.Context, raw string) string {
	switch raw {
	case "":
		return "—"
	case "plan_finished", "completed":
		return tr(c, "common.state.completed")
	case "cancelled":
		return tr(c, "reports.stop_reason.user_cancelled")
	}
	if msg, ok := l10nLookupPrefix(contextLocale(c), "reports.stop_reason.", raw); ok {
		return msg
	}
	return raw
}

func reportModel(run core.ReportRun) string {
	if run.Profile.Title != nil && *run.Profile.Title != "" {
		return displayValue(*run.Profile.Title)
	}
	return reportText(run.Model)
}

func reportProfileView(c *ui.Context, run core.ReportRun) {
	reportSectionCard(c, remixicon.Cpu, tr(c, "reports.detail.profile.title"), nil, func() {
		vStack(c, 0, func() {
			reportKVRow(c, tr(c, "common.model"), reportModel(run), false, false, true)
			reportKVDivider(c)
			engine := reportRunEngine(run)
			if engine == "" {
				engine = pick(run.Profile.Engine.Adapter == "local_openai_v1", tr(c, "reports.detail.profile.openai_compatible"), run.Profile.Engine.Adapter)
			}
			backend := cmp.Or(core.ComputeBackendLabel(run.Profile.Engine.Backend), strings.ToUpper(run.Profile.Engine.Backend))
			engineVal := reportText(engine) + " · " + reportText(backend)
			if run.Threads != nil {
				engineVal = trf(c, "reports.detail.profile.engine_value", "engine", reportText(engine), "backend", reportText(backend), "threads", reportNumber(run.Threads))
			}
			t := tokens(c)
			var engIcon func()
			if strings.TrimSpace(engine) != "" {
				engIcon = func() {
					renderBrandEngineIcon(c, engine, 14, t.Color.FgPrimary)
					renderBrandBackendIcon(c, run.Profile.Engine.Backend, 13, t.Color.FgPrimary)
				}
			}
			reportKVRowStyled(c, tr(c, "common.engine"), engineVal, reportKVRowOptions{tabular: true, icon: engIcon})
			if run.ContextSize != nil && *run.ContextSize > 0 {
				reportKVDivider(c)
				reportKVRow(c, tr(c, "common.context_length"), formatContextTokens(*run.ContextSize), true, false, false)
			}
			reportKVDivider(c)
			machine := run.Profile.Machine
			var machineIcon func()
			if cpuName := emptyText(machine.CPU); cpuName != "" {
				if svg, _ := resolveBrandHardwareIcon(cpuName); svg != nil {
					machineIcon = func() { renderBrandHardwareIcon(c, cpuName, 14, remixicon.Cpu, t.Color.FgPrimary) }
				}
			}
			reportKVRowStyled(c, tr(c, "reports.detail.profile.machine"), trf(c, "reports.detail.profile.machine_value", "cpu", reportText(emptyText(machine.CPU)), "cores", reportNumber(machine.LogicalCPUs), "memory", reportScaled(machine.MemoryTotalBytes, 1<<30, "GiB")), reportKVRowOptions{tabular: true, icon: machineIcon})
			reportKVDivider(c)
			reportKVRow(c, tr(c, "common.task_set"), reportText(run.Facets.BundleLabel), false, run.Facets.BundleLabel == "", false)
		})
	})
}
