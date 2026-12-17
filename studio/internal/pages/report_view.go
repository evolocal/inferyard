package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

func (s *viewState) reportView() {
	report := s.openedReport
	if report == nil {
		return
	}
	host := ui.Column().Key("report-view-"+report.reference).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(360), style.Gap(tokens().Space.Rel.Section), sizeHeightTransition())
	showLoading := delayedVisible(host, "report-load", report.loading)
	host.Children(func() {
		if report.loading {
			if showLoading {
				pageLoadingSkeleton()
			}
			return
		}
		if report.failure != nil {
			errorRecoveryBanner(report.failure, func() {
				refreshIconButton(tr("reports.detail.retry_read"), false).OnClick(func() {
					s.retryOpenedReport()
					notifyActiveView()
				})
			})
			return
		}
		if len(report.index.Runs) == 0 {
			emptyGuideCard(emptyGuideOptions{Icon: remixicon.FileText, Title: tr("reports.detail.empty_runs"), Surface: emptyCard})
			return
		}
		report.run = clampReportRunIndex(report.index, report.run)
		facets := report.batchFacets()
		sweepID := s.findSweepIDForOpenedReport()
		run := report.index.Runs[report.run]
		renderPageLandmarkSection("report-lm-header", reportModel(run), func() {
			s.reportHeaderCard(report, facets, sweepID)
		})
		if s.openedReport == nil {
			return
		}
		if len(report.index.Runs) > 1 {
			prevRun := report.run
			renderPageLandmarkSection("report-lm-batch", tr("reports.batch.title"), func() {
				report.batchOverviewView(facets)
			})
			if report.run != prevRun || s.openedReport != report {
				sweepID = s.findSweepIDForOpenedReport()
			}
		}
		run = report.index.Runs[report.run]
		reportMetrics(run)
		if len(run.SVGOutputs) > 0 {
			renderPageLandmarkSection("report-lm-svg", tr("reports.svg.title"), func() {
				s.reportSVGSection(report, run)
			})
		} else {
			s.reportSVGSection(report, run)
		}
		reportTelemetryBand(run)
		renderPageLandmarkSection("report-lm-categories", tr("reports.tables.categories.title"), func() {
			report.categoryView(run)
		})
		renderPageLandmarkSection("report-lm-profile", tr("reports.detail.profile.title"), func() {
			reportSummaryGrid(
				func() { reportProfileView(run) },
				func() { s.reportSourceView(report, run, sweepID) },
			)
		})
		if s.openedReport == nil {
			return
		}
		renderPageLandmarkSection("report-lm-requests", tr("reports.tables.requests.title"), func() {
			report.requestView(run)
		})
		s.reportCaseDrawer(report, run)
	})
}

func (s *viewState) reportHeaderCard(report *reportViewState, facets reportBatchFacets, sweepID string) {
	t, run := tokens(), report.index.Runs[report.run]
	cardColumn(t.Space.Rel.Group, func() {
		header := ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Group))
		header.Children(func() {
			modelIconBox(s.modelIconHint(reportModel(run)), 38, concentricRadius(t.Radius.Surface, t.Card.Padding))
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				s.reportHeaderBadges(report, run, sweepID)
				reportHeaderMeta(report, run)
			})
			if len(report.index.Runs) > 1 {
				report.runPicker(facets)
			}
		})
		s.renderReportCommunityShare(header, report.reference, &report.index.Runs[report.run])
	})
}

func (s *viewState) reportHeaderBadges(report *reportViewState, run core.ReportRun, sweepID string) {
	t, engineName := tokens(), reportRunEngine(run)
	hWrapCenter(t.Space.Rel.Tight, func() {
		if run.Facets.BundleLabel != "" {
			ui.Box().Key("report-hdr-bundle").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
				smBadge(reportText(run.Facets.BundleLabel), stateNeutral, badgeOutline)
			})
		}
		if engineName != "" {
			ui.Box().Key("report-hdr-engine").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
				s.enginePill(engineName)
			})
		}
		if core.ComputeBackendLabel(run.Profile.Engine.Backend) != "" {
			ui.Box().Key("report-hdr-backend").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
				computeBackendBadge(run.Profile.Engine.Backend)
			})
		}
		if run.Summary.StopReason != "" {
			ui.Box().Key("report-hdr-stop").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
				smBadge(stopReasonLabelFor(run.Summary.StopReason), stopReasonStateKind(run.Summary.StopReason), badgeDot)
			})
		}
		if run.Diagnostic {
			ui.Box().Key("report-hdr-diag").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
				smBadge(tr("reports.detail.diagnostic_badge"), stateWarning, badgeSoft)
			})
		}
		if sweepID != "" {
			ui.Box().Key("report-hdr-sweep").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
				reportSweepHistoryBadge("report-detail-sweep-"+report.reference, func() {
					s.openSweepFromReports(sweepID, report.reference)
					notifyActiveView()
				})
			})
		}
		collapseExclusivityBadge("report-hdr-excl-"+report.reference, s.reportExclusivity(report.reference))
	}).Style(style.MinHeight(badgeRowMinHeight()))
}

func reportHeaderMeta(report *reportViewState, run core.ReportRun) {
	t, id := tokens(), displayName(report.reference)
	rid := ""
	if len(report.index.Runs) == 1 {
		if raw := strings.TrimSpace(run.Source.RunID); raw != "" && raw != id {
			rid = raw
		}
	}
	cpu := strings.TrimSpace(emptyText(run.Profile.Machine.CPU))
	hWrapCenter(t.Space.Rel.Atomic, func() {
		idEl := captionNum(id).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true)).TruncateMiddle().Selectable()
		studioTooltipIfTruncated(idEl, id, id, t.Type.Caption, false)
		if rid != "" {
			hCenter(t.Space.Rel.Atomic, func() {
				tertiaryCaption("·").Style(style.NoShrink(true))
				ridEl := captionNum(rid).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true)).TruncateMiddle().Selectable()
				studioTooltipIfTruncated(ridEl, rid, rid, t.Type.Caption, false)
			}).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
		}
		if cpu != "" {
			hCenter(t.Space.Rel.Atomic, func() {
				tertiaryCaption("·").Style(style.NoShrink(true))
				captionNum(cpu).Style(style.MinWidth(0)).Selectable()
			}).Style(style.MinWidth(0))
		}
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func reportSectionCard(icon func() *ui.SVG, title string, trailing func(), body func()) {
	t := tokens()
	cardColumn(t.Space.Rel.Group, func() {
		hWrapCenter(t.Space.Rel.Tight, func() {
			if icon != nil {
				design.Icon(icon).Style(style.Width(15), style.Height(15), style.TextColor(t.Color.FgSecondary), style.NoShrink(true))
			}
			heading(title, 2)
			if trailing != nil {
				ui.Box().Style(style.Grow(1))
				trailing()
			}
		}).Style(style.Width(style.Fill))
		if body != nil {
			body()
		}
	})
}

type reportKVRowOptions struct {
	tabular, muted, emphasize bool
	icon                      func()
}

func reportKVRow(label, value string, tabular, muted, emphasize bool) {
	reportKVRowStyled(label, value, reportKVRowOptions{tabular: tabular, muted: muted, emphasize: emphasize})
}

func reportKVRowStyled(label, value string, opts reportKVRowOptions) {
	t := tokens()
	isMuted := opts.muted || value == "" || value == "—"
	renderText := func() {
		attrs := []style.Attr{style.TextColor(pick(isMuted, t.Color.FgTertiary, t.Color.FgPrimary)), style.Grow(1), style.MinWidth(0)}
		if opts.tabular {
			attrs = append(attrs, style.FontFeatures("tnum"))
		}
		if opts.emphasize && !opts.muted && value != "—" {
			attrs = append(attrs, style.FontWeight(style.Bold))
		}
		ui.Text(value).Style(attrs...).Selectable().
			Label(trf("device.row.aria_label", "label", label, "value", value))
	}
	renderVal := func() {
		if opts.icon == nil {
			renderText()
			return
		}
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(opts.icon)
			renderText()
		})
	}
	if compactLayout() {
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.ControlY, 0)).Children(func() {
			secondaryCaption(label)
			renderVal()
		})
		return
	}
	row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY, 0))
	labelW := kvLabelWidthFor(containerWidth(row, 0))
	row.Children(func() {
		ui.Box().Style(style.Width(labelW), style.NoShrink(true)).Children(func() { secondaryCaption(label) })
		ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(renderVal)
	})
}

func reportKVDivider() { cardDivider() }

func reportSummaryGrid(cards ...func()) {
	if compactLayout() {
		for _, build := range cards {
			build()
		}
		return
	}
	ui.Box().Style(style.Columns(style.Repeat(2, style.Fr(1))), style.Gap(tokens().Space.Rel.Group)).Children(func() {
		for _, build := range cards {
			build()
		}
	})
}

func reportProfileView(run core.ReportRun) {
	reportSectionCard(remixicon.Cpu, tr("reports.detail.profile.title"), nil, func() {
		vStack(0, func() {
			reportKVRow(tr("common.model"), reportModel(run), false, false, true)
			reportKVDivider()
			engine := reportRunEngine(run)
			if engine == "" {
				engine = pick(run.Profile.Engine.Adapter == "local_openai_v1", tr("reports.detail.profile.openai_compatible"), run.Profile.Engine.Adapter)
			}
			backend := cmp.Or(core.ComputeBackendLabel(run.Profile.Engine.Backend), strings.ToUpper(run.Profile.Engine.Backend))
			engineVal := reportText(engine) + " · " + reportText(backend)
			if run.Threads != nil {
				engineVal = trf("reports.detail.profile.engine_value", "engine", reportText(engine), "backend", reportText(backend), "threads", reportNumber(run.Threads))
			}
			t := tokens()
			var engIcon func()
			if strings.TrimSpace(engine) != "" {
				engIcon = func() {
					renderBrandEngineIcon(engine, 14, t.Color.FgPrimary)
					renderBrandBackendIcon(run.Profile.Engine.Backend, 13, t.Color.FgPrimary)
				}
			}
			reportKVRowStyled(tr("common.engine"), engineVal, reportKVRowOptions{tabular: true, icon: engIcon})
			if run.ContextSize != nil && *run.ContextSize > 0 {
				reportKVDivider()
				reportKVRow(tr("common.context_length"), formatContextTokens(*run.ContextSize), true, false, false)
			}
			reportKVDivider()
			machine := run.Profile.Machine
			var machineIcon func()
			if cpuName := emptyText(machine.CPU); cpuName != "" {
				if svg, _ := resolveBrandHardwareIcon(cpuName); svg != nil {
					machineIcon = func() { renderBrandHardwareIcon(cpuName, 14, remixicon.Cpu, t.Color.FgPrimary) }
				}
			}
			reportKVRowStyled(tr("reports.detail.profile.machine"), trf("reports.detail.profile.machine_value", "cpu", reportText(emptyText(machine.CPU)), "cores", reportNumber(machine.LogicalCPUs), "memory", reportScaled(machine.MemoryTotalBytes, 1<<30, "GiB")), reportKVRowOptions{tabular: true, icon: machineIcon})
			reportKVDivider()
			reportKVRow(tr("common.task_set"), reportText(run.Facets.BundleLabel), false, run.Facets.BundleLabel == "", false)
		})
	})
}
