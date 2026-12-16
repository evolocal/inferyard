package pages

import (
	"cmp"
	"math"
	"strings"
	"unsafe"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type reportTableRowSpec struct {
	report                                  core.ReportSummary
	rowKey, modelHint, exclusivity, sweepID string
	sourceName                              string
	showSource, isRemote, sourceOnline      bool
	verifiedFromRaw, expanded               bool
	extraActions, open, toggleExpanded      func()
	openRun                                 func(int)
}

func (s *viewState) lookupSweepForUnifiedReport(cache map[string]sweepRunLookup, report core.UnifiedReportSummary) string {
	nodeKey := cmp.Or(strings.TrimSpace(report.NodeID), core.LocalNodeID)
	lookup, ok := cache[nodeKey]
	if !ok {
		lookup = s.buildSweepRunLookupForNode(nodeKey)
		cache[nodeKey] = lookup
	}
	return lookup.sweepIDForUnifiedReport(report)
}

func filterUnifiedReports(c *ui.Context, reports []core.UnifiedReportSummary, sweepIDs map[string]string, query, sourceFilter string) []core.UnifiedReportSummary {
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
			parts := []string{rep.ReportId, rep.ReportRef, unifiedReportNodeName(c, rep), reportHeadingFor(c, rep.ReportSummary)}
			if sid != "" {
				parts = append(parts, "sweep", sid, sweepShortID(sid), tr(c, "sweep.history.badge"))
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

func (s *viewState) reportsTableView(c *ui.Context) {
	t := tokens(c)
	if s.reportsError != nil {
		errorRecoveryBanner(c, s.reportsError, func() {
			refreshIconButton(c, tr(c, "reports.list.retry_load"), false).OnClick(s.refreshAction)
		})
		return
	}
	host := ui.Column(c.Key("reports-table-host")).FillWidth().MinWidth(0).MinHeight(240).Gap(t.Space.Rel.Group).Transition(sizeHeightTransition(c))
	loading := !s.loaded || s.hydrating
	showLoading := delayedVisible(c, host, "reports-table-load", loading)
	host.Children(func() {
		if loading {
			if showLoading {
				applyMaterial(c, ui.Row(c.Key("reports-table-loading")).FillWidth().MinHeight(240).AlignItems(ui.Center).Justify(ui.Center).
					Gap(t.Space.Rel.Tight).Padding(t.Card.Padding), materialCard).Children(func() {
					activitySpinner(c, tr(c, "reports.list.loading"))
					secondaryCaption(c, tr(c, "reports.list.loading"))
				})
			}
			return
		}
		reports := s.reportSummaries()
		if len(reports) == 0 {
			s.renderReportsEmptyState(c)
			return
		}
		sweepByRef, hasSweepReports := s.collectReportSweepMap(reports)
		activeFilter := strings.TrimSpace(s.reportsUI.query) != "" || s.reportsUI.sourceFilter != ""
		filtered := filterUnifiedReports(c, reports, sweepByRef, s.reportsUI.query, s.reportsUI.sourceFilter)
		collapseReveal(c, "reports-table-toolbar-wrap", len(reports) >= 2 || hasSweepReports || activeFilter, 0, func() {
			s.renderReportsTableToolbar(c, len(reports), len(filtered), hasSweepReports)
		})
		ui.Box(c.Key("reports-table-results-slot")).FillWidth().MinWidth(0).Transition(siblingPositionTransition(c)).Children(func() {
			s.renderReportsTableResults(c, reports, filtered, sweepByRef)
		})
	})
}

func (s *viewState) renderReportsEmptyState(c *ui.Context) {
	t := tokens(c)
	emptyGuideCard(c, emptyGuideOptions{
		Icon: remixicon.FileText, Title: tr(c, "reports.list.empty_title"),
		Description: tr(c, "reports.list.empty_description"), Surface: emptyCard,
		Action: func() {
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				primaryButton(c, tr(c, "shell.nav.new_task")).OnClick(s.newBenchmark)
				if len(s.sweeps) > 0 {
					outlineButton(c, tr(c, "reports.action.view_batches")).OnClick(func() { s.reportsTab = reportsTabSweeps })
				}
			}).Justify(ui.Center)
		},
	})
}

func (s *viewState) renderReportsTableToolbar(c *ui.Context, totalCount, filteredCount int, hasSweepReports bool) {
	t := tokens(c)
	activeFilter := strings.TrimSpace(s.reportsUI.query) != "" || s.reportsUI.sourceFilter != ""
	toolbar := ui.Row(c.Key("reports-table-toolbar")).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight)
	toolbarW := containerWidth(c, toolbar, 0)
	fullPH := tr(c, "reports.list.search_placeholder")
	phW := cachedMeasureTextWidth(c, fullPH, t.Type.Body, 0, false)
	wantW := min(float32(300), max(float32(240), float32(math.Ceil(float64(phW)))+28))
	searchW := min(wantW, max(float32(180), toolbarW-32))
	placeholder := pick(phW+24 > searchW, tr(c, "common.select.search_placeholder"), fullPH)
	toolbar.Children(func() {
		searchQueryBox(c, &s.reportsUI.query, placeholder, searchW).Label(fullPH)
		if hasSweepReports || s.reportsUI.sourceFilter != "" {
			ui.Box(c.Key("reports-source-filter")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
				segmentedControl(c, tr(c, "reports.list.filter_label"), &s.reportsUI.sourceFilter, []components.NativeSelectOption[string]{
					{Value: "", Label: tr(c, "dashboard.history.filter.all")},
					{Value: "standalone", Label: tr(c, "reports.list.filter.standalone")},
					{Value: "sweep", Label: tr(c, "sweep.history.badge")},
				})
			})
		}
		ui.Box(c).Grow(1)
		totalCountText := trf(c, "common.table.total_count", "count", totalCount)
		countSummary := pick(filteredCount != totalCount, trf(c, "common.table.filtered_count", "filtered", filteredCount, "total", totalCount), totalCountText)
		countMinW := max(
			tabularSampleWidth(c, totalCountText, t.Type.Caption, 400),
			tabularSampleWidth(c, trf(c, "common.table.filtered_count", "filtered", totalCount, "total", totalCount), t.Type.Caption, 400),
		)
		ui.Box(c.Key("reports-toolbar-count")).MinWidth(countMinW).Shrink(0).AlignItems(ui.End).Transition(siblingPositionTransition(c)).Children(func() { captionNum(c, countSummary).SingleLine() })
		ui.Box(c.Key("reports-toolbar-clear")).Shrink(0).Transition(siblingPositionTransition(c)).Children(func() {
			outlineIconButton(c, remixicon.X, tr(c, "common.table.clear_filters")).Disabled(!activeFilter).OnClick(func() {
				s.reportsUI.query, s.reportsUI.sourceFilter = "", ""
			})
		})
	})
}

func (s *viewState) renderReportsTableResults(c *ui.Context, allReports, filtered []core.UnifiedReportSummary, sweepByRef map[string]string) {
	ui.Column(c.Key("reports-table-results")).FillWidth().MinWidth(0).MinHeight(220).Transition(sizeHeightTransition(c)).Children(func() {
		if len(filtered) == 0 {
			tableNoMatchEmptyState(c, func() { s.reportsUI.query, s.reportsUI.sourceFilter = "", "" })
			return
		}
		multiSource := len(s.nodes.snapshots) > 1 || s.hasCachedRemoteReports()
		layout := s.computeReportTableLayout(c, allReports, sweepByRef)
		applyMaterial(c, ui.Column(c.Key("reports-unified-table")).FillWidth().MinWidth(0).Gap(0).Clip(), materialCard).Children(func() {
			if !layout.compact {
				renderReportsTableHeader(c, layout)
				cardDivider(c)
			}
			for idx, report := range filtered {
				if idx > 0 {
					cardDivider(c)
				}
				s.unifiedReportTableRowWithSweep(c, report, multiSource, sweepByRef[report.ReportRef], layout)
			}
		})
	})
}

func renderReportTableRow(c *ui.Context, spec reportTableRowSpec, layout reportTableLayout) {
	t, report := tokens(c), spec.report
	totalRuns := len(report.RunSummaries)
	canToggle := !report.Unreadable && spec.toggleExpanded != nil && totalRuns > 1
	metrics, headingText := summarizeReportRowMetrics(c, report), reportHeadingFor(c, report)

	ui.Column(c.Key(spec.rowKey)).FillWidth().MinWidth(0).Gap(0).Children(func() {
		rowBox := ui.Row(c).FillWidth().AlignItems(pick(layout.compact, ui.Start, ui.Center)).Gap(layout.colGap).Padding(t.Space.Inset.NestedX, layout.padX)
		rowBox.Children(func() {
			var mainBtn ui.Element
			if layout.compact {
				mainBtn = ui.Column(c.Key("open-" + spec.rowKey)).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic)
			} else {
				mainBtn = ui.Row(c.Key("open-" + spec.rowKey)).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(layout.colGap)
			}
			if spec.open != nil {
				mainBtn.Role(ui.RoleButton).Focusable().Label(headingText).OnClick(spec.open)
				if mainBtn.Pressed() {
					rowBox.Background(t.Color.SurfacePressed)
				} else if rowBox.Hovered() {
					rowBox.Background(t.Color.SurfaceHover)
				}
			}
			mainBtn.Children(func() {
				renderReportIdentityCell(c, spec, headingText)
				if !report.Unreadable {
					if layout.compact {
						ui.Box(c).FillWidth().Padding(0, 0, 0, t.Space.Scale.S10).Children(func() { renderReportCompactMetrics(c, metrics) })
					} else {
						renderReportEngineCell(c, metrics, layout.engineW)
						renderReportPassCell(c, metrics, layout.passW)
						renderReportSpeedCell(c, metrics, layout.throughputW)
						renderReportMemoryCell(c, metrics, layout.memoryW)
					}
				}
			})

			actionsRow := ui.Row(c).Shrink(0).Justify(ui.End).AlignItems(ui.Center).Gap(t.Space.Rel.Tight)
			if !layout.compact {
				actionsRow.Width(layout.actionsW)
			}
			studioTooltipGroup(c, actionsRow, func() {
				if spec.extraActions != nil {
					spec.extraActions()
				}
				if canToggle {
					renderReportExpandToggleButton(c, spec, totalRuns)
				}
				outlineIconButton(c, remixicon.Eye, tr(c, "reports.list.open")).AlignSelf(ui.Center).
					Label(trf(c, "reports.list.open_aria", "id", report.ReportId)).OnClick(spec.open)
			})
		})
		if canToggle {
			renderReportExpandedRuns(c, spec, layout, totalRuns)
		}
	})
}

func renderReportExpandToggleButton(c *ui.Context, spec reportTableRowSpec, totalRuns int) {
	t := tokens(c)
	toggleLabel := pick(spec.expanded, tr(c, "reports.list.collapse_runs"), trf(c, "reports.list.expand_runs", "count", totalRuns))
	toggleIcon := pick(spec.expanded, remixicon.ChevronUp, remixicon.ChevronDown)
	var btn ui.Element
	if spec.expanded && !c.Preferences().HighContrast {
		vt := tactileLightTintedTokens(
			t.Color.AccentSelection, t.Color.AccentSelection, t.Color.SurfacePressed,
			t.Color.Accent.Alpha(.38), t.Color.Accent.Alpha(.55), t.Color.Accent.Alpha(.65),
			t.Color.Accent, c.Theme().Dark,
		)
		btn = studioSquareIconButton(c, toggleIcon, toggleLabel, vt)
	} else {
		btn = outlineIconButton(c, toggleIcon, toggleLabel)
	}
	btn.AlignSelf(ui.Center).Expanded(spec.expanded).OnClick(spec.toggleExpanded)
}

func renderReportIdentityCell(c *ui.Context, spec reportTableRowSpec, headingText string) {
	t, report := tokens(c), spec.report
	distinctModels := pick(report.Unreadable, 0, reportDistinctModelCount(report))

	ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		if report.Unreadable {
			scale := t.Color.Danger
			ui.Box(c).Size(30, 30).Radius(t.Radius.SM).Shrink(0).Background(scale.SubtleBg).Border(1, scale.Border).
				AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				components.Icon(c, remixicon.CircleAlert).Size(15, 15).TextColor(semanticAccentColor(c, scale))
			})
		} else {
			modelIconBox(c, spec.modelHint, 30, t.Radius.SM)
		}
		vGrow(c, t.Space.Rel.Atomic, func() {
			hWrapCenter(c, t.Space.Rel.Tight, func() {
				if distinctModels > 1 && len(report.RunSummaries) > 0 {
					primary := reportListRunTitle(report.RunSummaries[0])
					titleEl := ui.Text(c, primary).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
					studioTooltipIfTruncated(c, titleEl, primary, headingText, t.Type.Body, true)
					smBadge(c, trf(c, "common.models_count", "count", distinctModels), stateNeutral, badgeSoft)
				} else {
					titleEl := ui.Text(c, headingText).FontWeight(600).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).MinWidth(0).Shrink(1).SingleLine().TruncateMiddle()
					studioTooltipIfTruncated(c, titleEl, headingText, headingText, t.Type.Body, true)
				}
				if spec.sweepID != "" {
					smBadge(c, tr(c, "sweep.history.badge"), stateInfo, badgeOutline)
				}
				if !report.Unreadable && spec.exclusivity == core.ExclusivityExternal {
					smBadge(c, tr(c, "reports.exclusivity.external"), stateWarning, badgeSoft)
				}
			}).FillWidth().MinWidth(0)
			if report.Unreadable {
				unreadableMsg := tr(c, "reports.list.unreadable_body")
				unreadableEl := ui.Text(c, unreadableMsg).FontSize(t.Type.Caption).TextColor(t.Color.Danger.Fg).MinWidth(0).SingleLine()
				studioTooltipIfTruncated(c, unreadableEl, unreadableMsg, unreadableMsg, t.Type.Caption, false)
			} else {
				renderReportRowMetaLine(c, spec)
			}
		})
	})
}

func renderReportExpandedRuns(c *ui.Context, spec reportTableRowSpec, layout reportTableLayout, totalRuns int) {
	t, report := tokens(c), spec.report
	allDecode, multiBackend, cardMeta := reportSummaryAllDecode(report), len(reportSummaryBackends(report)) > 1, newReportCardMeta(c, report)
	collapseReveal(c, spec.rowKey+"-extra-runs", spec.expanded, 0, func() {
		guideX, guideColor := layout.padX+14, t.Color.BorderDefault
		ui.Column(c).FillWidth().Background(t.Color.Sunken).Children(func() {
			cardDivider(c)
			for idx, run := range report.RunSummaries {
				if idx > 0 {
					ui.Box(c).FillWidth().Padding(0, layout.padX, 0, layout.padX+36).Draw(func(p *ui.Painter, r ui.Rect) {
						if r.H > 0 {
							p.Fill(ui.Rect{X: r.X + guideX, Y: r.Y, W: 2, H: r.H}, guideColor, 0)
						}
					}).Children(func() { cardDivider(c) })
				}
				renderReportSubRunRow(c, reportSubRunRowSpec{
					rowKey: spec.rowKey, idx: idx, totalRuns: totalRuns, cardMeta: cardMeta,
					allDecode: allDecode, multiBackend: multiBackend, layout: layout, run: run, openRun: spec.openRun,
				})
			}
		})
	})
}
