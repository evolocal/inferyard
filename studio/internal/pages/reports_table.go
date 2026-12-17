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
		layout := s.computeReportTableLayout(allReports, sweepByRef)
		applyMaterial(ui.Column().Key("reports-unified-table").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), materialCard).Children(func() {
			if !layout.compact {
				renderReportsTableHeader(layout)
				cardDivider()
			}
			for idx, report := range filtered {
				if idx > 0 {
					cardDivider()
				}
				s.unifiedReportTableRowWithSweep(report, multiSource, sweepByRef[report.ReportRef], layout)
			}
		})
	})
}

func renderReportTableRow(spec reportTableRowSpec, layout reportTableLayout) {
	t, report := tokens(), spec.report
	totalRuns := len(report.RunSummaries)
	canToggle := !report.Unreadable && spec.toggleExpanded != nil && totalRuns > 1
	metrics, headingText := summarizeReportRowMetrics(report), reportHeadingFor(report)

	ui.Column().Key(spec.rowKey).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
		rowAttrs := []style.Attr{
			style.Width(style.Fill), style.Align(pick(layout.compact, style.Start, style.Center)),
			style.Gap(layout.colGap), style.Padding(t.Space.Inset.NestedX, layout.padX),
		}
		if spec.open != nil {
			rowAttrs = append(rowAttrs,
				style.Hover(style.Background(t.Color.SurfaceHover)),
				style.Pressed(style.Background(t.Color.SurfacePressed)),
			)
		}
		rowBox := ui.Row().Style(rowAttrs...)
		rowBox.Children(func() {
			var mainBtn ui.Element
			if layout.compact {
				mainBtn = ui.Column().Key("open-"+spec.rowKey).Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
			} else {
				mainBtn = ui.Row().Key("open-"+spec.rowKey).Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(layout.colGap))
			}
			if spec.open != nil {
				mainBtn.Role(ui.RoleButton).Focusable().Label(headingText).OnClick(spec.open)
			}
			mainBtn.Children(func() {
				renderReportIdentityCell(spec, headingText)
				if !report.Unreadable {
					if layout.compact {
						ui.Box().Style(style.Width(style.Fill), style.Padding(0, 0, 0, t.Space.Scale.S10)).Children(func() { renderReportCompactMetrics(metrics) })
					} else {
						renderReportEngineCell(metrics, layout.engineW)
						renderReportPassCell(metrics, layout.passW)
						renderReportSpeedCell(metrics, layout.throughputW)
						renderReportMemoryCell(metrics, layout.memoryW)
					}
				}
			})

			actionsAttrs := []style.Attr{style.NoShrink(true), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)}
			if !layout.compact {
				actionsAttrs = append(actionsAttrs, style.Width(layout.actionsW))
			}
			actionsRow := ui.Row().Style(actionsAttrs...)
			studioTooltipGroup(actionsRow, func() {
				if spec.extraActions != nil {
					spec.extraActions()
				}
				if canToggle {
					renderReportExpandToggleButton(spec, totalRuns)
				}
				outlineIconButton(remixicon.Eye, tr("reports.list.open")).Style(style.AlignSelf(style.Center)).
					Label(trf("reports.list.open_aria", "id", report.ReportId)).OnClick(spec.open)
			})
		})
		if canToggle {
			renderReportExpandedRuns(spec, layout, totalRuns)
		}
	})
}

func renderReportExpandToggleButton(spec reportTableRowSpec, totalRuns int) {
	c := ui.Current()
	t := tokens()
	toggleLabel := pick(spec.expanded, tr("reports.list.collapse_runs"), trf("reports.list.expand_runs", "count", totalRuns))
	toggleIcon := pick(spec.expanded, remixicon.ChevronUp, remixicon.ChevronDown)
	var btn ui.Element
	if spec.expanded && !c.Preferences().HighContrast {
		vt := tactileLightTintedTokens(
			t.Color.AccentSelection, t.Color.AccentSelection, t.Color.SurfacePressed,
			t.Color.Accent.Alpha(.38), t.Color.Accent.Alpha(.55), t.Color.Accent.Alpha(.65),
			t.Color.Accent, c.Theme().Dark,
		)
		btn = studioSquareIconButton(toggleIcon, toggleLabel, vt)
	} else {
		btn = outlineIconButton(toggleIcon, toggleLabel)
	}
	btn.Style(style.AlignSelf(style.Center)).Expanded(spec.expanded).OnClick(spec.toggleExpanded)
}

func renderReportIdentityCell(spec reportTableRowSpec, headingText string) {
	t, report := tokens(), spec.report
	distinctModels := pick(report.Unreadable, 0, reportDistinctModelCount(report))

	ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		if report.Unreadable {
			scale := t.Color.Danger
			ui.Box().Style(style.Width(30), style.Height(30), style.Radius(t.Radius.SM), style.NoShrink(true), style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(scale.Border), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.TextColor(semanticAccentColor(scale)))
			})
		} else {
			modelIconBox(spec.modelHint, 30, t.Radius.SM)
		}
		vGrow(t.Space.Rel.Atomic, func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				if distinctModels > 1 && len(report.RunSummaries) > 0 {
					primary := reportListRunTitle(report.RunSummaries[0])
					titleEl := ui.Text(primary).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
					studioTooltipIfTruncated(titleEl, primary, headingText, t.Type.Body, true)
					smBadge(trf("common.models_count", "count", distinctModels), stateNeutral, badgeSoft)
				} else {
					titleEl := ui.Text(headingText).Style(style.FontWeight(600), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.Shrink(1), style.SingleLine(true)).TruncateMiddle()
					studioTooltipIfTruncated(titleEl, headingText, headingText, t.Type.Body, true)
				}
				if spec.sweepID != "" {
					smBadge(tr("sweep.history.badge"), stateInfo, badgeOutline)
				}
				if !report.Unreadable && spec.exclusivity == core.ExclusivityExternal {
					smBadge(tr("reports.exclusivity.external"), stateWarning, badgeSoft)
				}
			}).Style(style.Width(style.Fill), style.MinWidth(0))
			if report.Unreadable {
				unreadableMsg := tr("reports.list.unreadable_body")
				unreadableEl := ui.Text(unreadableMsg).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.Danger.Fg), style.MinWidth(0), style.SingleLine(true))
				studioTooltipIfTruncated(unreadableEl, unreadableMsg, unreadableMsg, t.Type.Caption, false)
			} else {
				renderReportRowMetaLine(spec)
				if len(report.RunSummaries) == 1 {
					if osOps := osOpsBreakdownFromCategories(report.RunSummaries[0].Categories); osOps.Any {
						renderOSOpsInlineStrip(osOps, true)
					}
				}
			}
		})
	})
}

func renderReportExpandedRuns(spec reportTableRowSpec, layout reportTableLayout, totalRuns int) {
	t, report := tokens(), spec.report
	allDecode, multiBackend, cardMeta := reportSummaryAllDecode(report), len(reportSummaryBackends(report)) > 1, newReportCardMeta(report)
	collapseReveal(spec.rowKey+"-extra-runs", spec.expanded, 0, func() {
		guideX, guideColor := layout.padX+14, t.Color.BorderDefault
		ui.Column().Style(style.Width(style.Fill), style.Background(t.Color.Sunken)).Children(func() {
			cardDivider()
			for idx, run := range report.RunSummaries {
				if idx > 0 {
					ui.Box().Style(style.Width(style.Fill), style.Padding(0, layout.padX, 0, layout.padX+36)).Draw(func(p *ui.Painter, r ui.Rect) {
						if r.H > 0 {
							p.Fill(ui.Rect{X: r.X + guideX, Y: r.Y, W: 2, H: r.H}, guideColor, 0)
						}
					}).Children(func() { cardDivider() })
				}
				renderReportSubRunRow(reportSubRunRowSpec{
					rowKey: spec.rowKey, idx: idx, totalRuns: totalRuns, cardMeta: cardMeta,
					allDecode: allDecode, multiBackend: multiBackend, layout: layout, run: run, openRun: spec.openRun,
				})
			}
		})
	})
}
