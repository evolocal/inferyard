package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"math"
	"strings"
	"unsafe"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) lookupSweepForUnifiedReport(cache map[string]sweepRunLookup, report core.UnifiedReportSummary) string {
	nodeKey := cmp.Or(strings.TrimSpace(report.NodeID), core.LocalNodeID)
	lookup, ok := cache[nodeKey]
	if !ok {
		lookup = s.buildSweepRunLookupForNode(nodeKey)
		cache[nodeKey] = lookup
	}
	return lookup.sweepIDForUnifiedReport(report)
}

func filterUnifiedReports(reports []core.UnifiedReportSummary, sweepIDs map[string]string, query, sourceFilter string) []core.UnifiedReportSummary {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" && sourceFilter == "" {
		return reports
	}
	out := make([]core.UnifiedReportSummary, 0, len(reports))
	for _, rep := range reports {
		sid := sweepIDs[rep.ReportRef]
		if (sourceFilter == "standalone" && sid != "") || (sourceFilter == "sweep" && sid == "") {
			continue
		}
		if q != "" {
			parts := []string{rep.ReportId, rep.ReportRef, unifiedReportNodeName(rep), reportHeadingFor(rep.ReportSummary)}
			if sid != "" {
				parts = append(parts, "sweep", sid, sweepShortID(sid), tr("sweep.history.badge"))
			}
			for _, run := range rep.RunSummaries {
				parts = append(parts, run.RunID, run.Model, run.Engine, run.BundleLabel, run.Backend, core.ComputeBackendLabel(run.Backend), emptyText(run.Title))
			}
			if !strings.Contains(strings.ToLower(strings.Join(parts, " ")), q) {
				continue
			}
		}
		out = append(out, rep)
	}
	return out
}

func (s *viewState) collectReportSweepMap(reports []core.UnifiedReportSummary) (map[string]string, bool) {
	reportsPtr := unsafe.SliceData(reports)
	sweepFP := s.currentSweepFingerprint()
	cache := &s.reportsUI.sweepMapCache
	if cache.valid && cache.reportsPtr == reportsPtr && cache.reportsLen == len(reports) && cache.sweepFP == sweepFP {
		return cache.sweepByRef, cache.hasSweeps
	}
	lookupCache, sweepByRef, hasSweepReports := map[string]sweepRunLookup{}, make(map[string]string, len(reports)), false
	for _, rep := range reports {
		if sid := s.lookupSweepForUnifiedReport(lookupCache, rep); sid != "" {
			sweepByRef[rep.ReportRef], hasSweepReports = sid, true
		}
	}
	*cache = reportSweepMapCache{
		valid: true, reportsPtr: reportsPtr, reportsLen: len(reports),
		sweepFP: sweepFP, sweepByRef: sweepByRef, hasSweeps: hasSweepReports,
	}
	return sweepByRef, hasSweepReports
}

func (s *viewState) reportsTableView() {
	t := tokens()
	if s.reportsError != nil {
		errorRecoveryBanner(s.reportsError, func() {
			refreshIconButton(tr("reports.list.retry_load"), false).OnClick(func() {
				s.refreshAction()
				notifyActiveView()
			})
		})
		return
	}
	host := ui.Column().Key("reports-table-host").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(240), style.Gap(t.Space.Rel.Group), sizeHeightTransition())
	loading := !s.loaded || s.hydrating
	showLoading := delayedVisible(host, "reports-table-load", loading)
	host.Children(func() {
		if loading {
			if showLoading {
				applyMaterial(ui.Row().Key("reports-table-loading").Style(style.Width(style.Fill), style.MinHeight(240), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Card.Padding)), materialCard).Children(func() {
					activitySpinner(tr("reports.list.loading"))
					secondaryCaption(tr("reports.list.loading"))
				})
			}
			return
		}
		reports := s.reportSummaries()
		if len(reports) == 0 {
			s.renderReportsEmptyState()
			return
		}
		sweepByRef, hasSweepReports := s.collectReportSweepMap(reports)
		activeFilter := strings.TrimSpace(s.reportsUI.query) != "" || s.reportsUI.sourceFilter != ""
		filtered := filterUnifiedReports(reports, sweepByRef, s.reportsUI.query, s.reportsUI.sourceFilter)
		collapseReveal("reports-table-toolbar-wrap", len(reports) >= 2 || hasSweepReports || activeFilter, 0, func() {
			s.renderReportsTableToolbar(len(reports), len(filtered), hasSweepReports)
		})
		ui.Box().Key("reports-table-results-slot").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
			s.renderReportsTableResults(reports, filtered, sweepByRef)
		})
	})
}

func (s *viewState) renderReportsEmptyState() {
	t := tokens()
	emptyGuideCard(emptyGuideOptions{
		Icon: remixicon.FileText, Title: tr("reports.list.empty_title"),
		Description: tr("reports.list.empty_description"), Surface: emptyCard,
		Action: func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				primaryButton(tr("shell.nav.new_task")).OnClick(func() {
					s.newBenchmark()
					notifyActiveView()
				})
				if len(s.sweeps) > 0 {
					outlineButton(tr("reports.action.view_batches")).OnClick(func() {
						s.reportsTab = reportsTabSweeps
						notifyActiveView()
					})
				}
			}).Style(style.Justify(style.Center))
		},
	})
}

func (s *viewState) renderReportsTableToolbar(totalCount, filteredCount int, hasSweepReports bool) {
	t := tokens()
	activeFilter := strings.TrimSpace(s.reportsUI.query) != "" || s.reportsUI.sourceFilter != ""
	_ = bindSignal(&s.reportsUI.query, true)
	toolbar := ui.Row().Key("reports-table-toolbar").Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
	toolbarW := containerWidth(toolbar, 0)
	fullPH := tr("reports.list.search_placeholder")
	phW := cachedMeasureTextWidth(fullPH, t.Type.Body, 0, false)
	wantW := min(float32(300), max(float32(240), float32(math.Ceil(float64(phW)))+28))
	searchW := min(wantW, max(float32(180), toolbarW-32))
	placeholder := pick(phW+24 > searchW, tr("common.select.search_placeholder"), fullPH)
	toolbar.Children(func() {
		searchQueryBox(&s.reportsUI.query, placeholder, searchW).Label(fullPH)
		if hasSweepReports || s.reportsUI.sourceFilter != "" {
			ui.Box().Key("reports-source-filter").Style(style.NoShrink(true), collapseTransition()).Children(func() {
				segmentedControl(tr("reports.list.filter_label"), &s.reportsUI.sourceFilter, []design.NativeSelectOption[string]{
					{Value: "", Label: tr("dashboard.history.filter.all")},
					{Value: "standalone", Label: tr("reports.list.filter.standalone")},
					{Value: "sweep", Label: tr("sweep.history.badge")},
				})
			})
		}
		ui.Box().Style(style.Grow(1))
		totalCountText := trf("common.table.total_count", "count", totalCount)
		countSummary := pick(filteredCount != totalCount, trf("common.table.filtered_count", "filtered", filteredCount, "total", totalCount), totalCountText)
		countMinW := max(
			tabularSampleWidth(totalCountText, t.Type.Caption, 400),
			tabularSampleWidth(trf("common.table.filtered_count", "filtered", totalCount, "total", totalCount), t.Type.Caption, 400),
		)
		ui.Box().Key("reports-toolbar-count").Style(style.MinWidth(countMinW), style.NoShrink(true), style.Align(style.End), siblingPositionTransition()).Children(func() { captionNum(countSummary).Style(style.SingleLine(true)) })
		ui.Box().Key("reports-toolbar-clear").Style(style.NoShrink(true), siblingPositionTransition()).Children(func() {
			outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Disabled(!activeFilter).OnClick(func() {
				s.reportsUI.query, s.reportsUI.sourceFilter = "", ""
				notifyActiveView()
			})
		})
	})
}

func (s *viewState) renderReportsTableResults(allReports, filtered []core.UnifiedReportSummary, sweepByRef map[string]string) {
	ui.Column().Key("reports-table-results").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(220), sizeHeightTransition()).Children(func() {
		if len(filtered) == 0 {
			tableNoMatchEmptyState(func() {
				s.reportsUI.query, s.reportsUI.sourceFilter = "", ""
				notifyActiveView()
			})
			return
		}
		multiSource := len(s.nodes.snapshots) > 1 || s.hasCachedRemoteReports()
		responsiveHost(func(w float32) {
			layout := s.computeReportTableLayout(allReports, sweepByRef, w)
			applyMaterial(ui.Column().Key("reports-unified-table").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), materialCard).Children(func() {
				if !layout.compact {
					renderReportsTableHeader(layout)
					cardDivider()
				}
				for idx, report := range filtered {
					if idx > 0 {
						cardDivider()
					}
					s.renderUnifiedReportRow(report, multiSource, sweepByRef[report.ReportRef], layout)
				}
			})
		})
	})
}

func (s *viewState) renderUnifiedReportRow(report core.UnifiedReportSummary, multiSource bool, sweepID string, layout reportTableLayout) {
	modelHint := ""
	if !report.Unreadable {
		modelHint = s.modelIconHint(reportHeadingFor(report.ReportSummary))
		if len(report.RunSummaries) > 0 {
			modelHint += " " + s.modelIconHint(reportText(report.RunSummaries[0].Model))
		}
	}
	exclusivity := pick(report.IsRemote, report.Exclusivity, s.reportExclusivity(report.ReportId))
	cardKey := "unified-report-" + report.ReportRef
	var extraActions func()
	if sweepID != "" || (report.IsRemote && report.SourceOnline) {
		var menuItems []moreMenuItem
		if sweepID != "" {
			menuItems = append(menuItems, moreMenuItem{
				Label: tr("sweep.history.open_batch"),
				Icon:  remixicon.SlidersHorizontal,
				OnClick: func() {
					s.openSweepFromReports(sweepID, "")
					notifyActiveView()
				},
			})
		}
		if report.IsRemote && report.SourceOnline {
			menuItems = append(menuItems,
				moreMenuItem{
					Label:    tr("nodes.reports.resume"),
					Icon:     remixicon.Play,
					Disabled: s.busy || !report.CanResume,
					OnClick: func() {
						s.runRemoteReport(report, "resume")
						notifyActiveView()
					},
				},
				moreMenuItem{
					Label:    tr("nodes.reports.rerun"),
					Icon:     remixicon.RotateCw,
					Disabled: s.busy || !report.CanRerun,
					OnClick: func() {
						s.runRemoteReport(report, "rerun")
						notifyActiveView()
					},
				},
			)
		}
		if len(menuItems) > 2 {
			extraActions = func() {
				moreMenuButton(moreMenuOptions{
					ID:    "report-row-" + report.ReportRef,
					Items: menuItems,
				}).Style(style.AlignSelf(style.Center))
			}
		} else {
			extraActions = func() {
				if sweepID != "" {
					outlineIconButton(remixicon.SlidersHorizontal, tr("sweep.history.open_batch")).Style(style.AlignSelf(style.Center)).
						Label(trf("reports.list.open_batch_aria", "id", report.ReportId)).OnClick(func() {
						s.openSweepFromReports(sweepID, "")
						notifyActiveView()
					})
				}
				if report.IsRemote && report.SourceOnline {
					outlineIconButton(remixicon.Play, tr("nodes.reports.resume")).Style(style.AlignSelf(style.Center)).Disabled(s.busy || !report.CanResume).OnClick(func() {
						s.runRemoteReport(report, "resume")
						notifyActiveView()
					})
					outlineIconButton(remixicon.RotateCw, tr("nodes.reports.rerun")).Style(style.AlignSelf(style.Center)).Disabled(s.busy || !report.CanRerun).OnClick(func() {
						s.runRemoteReport(report, "rerun")
						notifyActiveView()
					})
				}
			}
		}
	}
	renderReportTableRow(reportTableRowSpec{
		report: report.ReportSummary, rowKey: cardKey, modelHint: modelHint, exclusivity: exclusivity,
		sweepID: sweepID, showSource: report.IsRemote || multiSource, isRemote: report.IsRemote,
		sourceName: unifiedReportNodeName(report), sourceOnline: report.SourceOnline, verifiedFromRaw: report.VerifiedFromRaw,
		extraActions: extraActions,
		open: func() {
			s.openReport(report.ReportRef)
			notifyActiveView()
		},
		openRun: func(runIdx int) {
			s.openReportAtRun(report.ReportRef, runIdx)
			notifyActiveView()
		},
		expanded: s.expandedReportCards[cardKey],
		toggleExpanded: func() {
			setMap(&s.expandedReportCards, cardKey, !s.expandedReportCards[cardKey])
			notifyActiveView()
		},
	}, layout)
}
