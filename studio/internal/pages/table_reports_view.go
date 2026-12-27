package pages

import (
	"cmp"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func reportQualityDotColor(q core.ReportQuality, ratio float64) style.Color {
	t := design.TokensOf()
	return pick(!q.Complete, t.Color.Active.Solid, pick(ratio < 0.5, t.Color.Warning.Solid, t.Color.Success.Solid))
}

func reportListRunTitle(run core.ReportListRun) string {
	return pick(emptyText(run.Title) != "", displayValue(emptyText(run.Title)), reportText(run.Model))
}

func reportDistinctModelCount(report core.ReportSummary) int {
	seen := map[string]bool{}
	for _, r := range report.RunSummaries {
		if m := reportListRunTitle(r); m != "" && m != "—" {
			seen[m] = true
		}
	}
	return len(seen)
}

func reportSharedBundleLabel(report core.ReportSummary) (string, bool) {
	if len(report.RunSummaries) == 0 {
		return "", false
	}
	shared := ""
	for _, r := range report.RunSummaries {
		b := strings.TrimSpace(r.BundleLabel)
		if b == "" || (shared != "" && shared != b) {
			return "", false
		}
		shared = b
	}
	return displayValue(shared), true
}

func reportHeadingFor(report core.ReportSummary) string {
	if report.Unreadable {
		return trf("reports.list.unreadable_heading", "id", report.ReportId)
	}
	if len(report.RunSummaries) == 0 {
		return report.ReportId
	}
	primary, n := reportListRunTitle(report.RunSummaries[0]), reportDistinctModelCount(report)
	return pick(n > 1, trf("reports.list.multi_model_heading", "model", primary, "count", n), primary)
}

func reportSubheadingFor(report core.ReportSummary) string {
	var parts []string
	if len(report.RunSummaries) <= 1 {
		for _, r := range report.RunSummaries {
			if r.BundleLabel != "" {
				parts = append(parts, displayValue(r.BundleLabel))
				break
			}
		}
	} else if shared, ok := reportSharedBundleLabel(report); ok {
		parts = appendNonEmpty(parts, shared)
	}
	parts = append(parts, trf("reports.list.run_count", "count", len(report.RunIds)))
	emitIf(report.ModifiedAt != nil, func() {
		parts = append(parts, trf("reports.list.updated_inline", "time", displayValue(formatTimestamp(*report.ModifiedAt))))
	})
	return joinParts(parts)
}

func renderSpeedTokens(val string, weight style.Weight) {
	t := design.TokensOf()
	ui.Row().Style(style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		capTxt(val, t.Color.FgPrimary, style.FontWeight(weight), tnumSingle, noShrink)
		shellTxt("tok/s", t.Color.FgTertiary, singleEnd)
	})
}

type reportTableLayout struct {
	compact, hasActions                                          bool
	padX, colGap, engineW, passW, throughputW, memoryW, actionsW float32
}

func (s *viewState) reportsTableView() {
	t := design.TokensOf()
	if s.reportsError != nil {
		errorRecoveryBanner(s.reportsError, func() { refreshIconButton(tr("reports.list.retry_load"), false).OnClick(notifyClick(s.refreshAction)) })
		return
	}
	host := ui.Column().Key("reports-table-host").Style(fillMin0, style.MinHeight(240), style.Gap(t.Space.Rel.Group), sizeHeightTransition())
	loading := !s.loaded || s.hydrating
	showLoading := delayedVisible(host, "reports-table-load", loading)
	host.Children(func() {
		if loading {
			emitIf(showLoading, func() {
				design.ApplyMaterial(rowOf(t.Space.Rel.Tight, func() {
					activitySpinner(tr("reports.list.loading"))
					secondaryCaption(tr("reports.list.loading"))
				}, wFill, style.MinHeight(240), centerXY, style.Padding(t.Card.Padding)).Key("reports-table-loading"), design.MaterialCard)
			})
			return
		}
		reports := s.reportSummaries()
		if len(reports) == 0 {
			emptyState(emptyStateOptions{
				Icon: remixicon.FileText, Title: tr("reports.list.empty_title"), Description: tr("reports.list.empty_description"), Surface: emptyCard,
				Action: func() {
					hWrapCenter(t.Space.Rel.Tight, func() {
						primaryButton(tr("shell.nav.new_task")).OnClick(notifyClick(s.newBenchmark))
						emitIf(len(s.sweeps) > 0, func() {
							outlineButton(tr("reports.action.view_batches")).OnClick(notifyClick(func() { s.reportsTab = reportsTabSweeps }))
						})
					}).Style(style.Justify(style.Center))
				},
			})
			return
		}
		lookupCache, sweepByRef, hasSweeps := map[string]sweepRunLookup{}, make(map[string]string, len(reports)), false
		for _, rep := range reports {
			nk := cmp.Or(strings.TrimSpace(rep.NodeID), core.LocalNodeID)
			lu, ok := lookupCache[nk]
			if !ok {
				lu = s.buildSweepRunLookupForNode(nk)
				lookupCache[nk] = lu
			}
			if sid := lu.sweepIDForUnifiedReport(rep); sid != "" {
				sweepByRef[rep.ReportRef], hasSweeps = sid, true
			}
		}
		querySig := bindSignal(&s.reportsUI.query, false)
		filterReports := func(rawQuery string) (bool, []core.UnifiedReportSummary) {
			q := strings.ToLower(strings.TrimSpace(rawQuery))
			active := q != "" || s.reportsUI.sourceFilter != ""
			if !active {
				return false, reports
			}
			return true, retainSlice(reports, func(rep core.UnifiedReportSummary) bool {
				sid := sweepByRef[rep.ReportRef]
				if (s.reportsUI.sourceFilter == "standalone" && sid != "") || (s.reportsUI.sourceFilter == "sweep" && sid == "") {
					return false
				}
				if q == "" {
					return true
				}
				parts := []string{rep.ReportId, rep.ReportRef, unifiedReportNodeName(rep), reportHeadingFor(rep.ReportSummary)}
				emitIf(sid != "", func() { parts = append(parts, "sweep", sid, sweepShortID(sid), tr("sweep.history.badge")) })
				for _, run := range rep.RunSummaries {
					parts = append(parts, run.RunID, run.Model, run.Engine, run.BundleLabel, run.Backend, core.ComputeBackendLabel(run.Backend), emptyText(run.Title))
				}
				return strings.Contains(strings.ToLower(strings.Join(parts, " ")), q)
			})
		}
		initialActive, _ := filterReports(querySig.Peek())
		clearFilters := notifyClick(func() {
			s.reportsUI.query, s.reportsUI.sourceFilter = "", ""
			querySig.Set("")
		})
		collapseReveal("reports-table-toolbar-wrap", len(reports) >= 2 || hasSweeps || initialActive, 0, func() {
			toolbar := ui.Row().Key("reports-table-toolbar").Style(fillMin0, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
			fullPH := tr("reports.list.search_placeholder")
			phW := cachedMeasureTextWidth(fullPH, t.Type.Body, 0, false)
			searchW := min(min(float32(300), max(float32(240), float32(math.Ceil(float64(phW)))+28)), max(float32(180), containerWidth(toolbar, 0)-32))
			toolbar.Children(func() {
				searchQueryBox(&s.reportsUI.query, pick(phW+24 > searchW, tr("common.select.search_placeholder"), fullPH), searchW).Label(fullPH)
				emitIf(hasSweeps || s.reportsUI.sourceFilter != "", func() {
					collapseSlot("reports-source-filter", func() {
						segmentedControl(tr("reports.list.filter_label"), &s.reportsUI.sourceFilter, []design.NativeSelectOption[string]{
							{Value: "", Label: tr("dashboard.history.filter.all")}, {Value: "standalone", Label: tr("reports.list.filter.standalone")}, {Value: "sweep", Label: tr("sweep.history.badge")},
						})
					})
				})
				ui.Box().Style(style.Grow(1))
				totalTxt := trf("common.table.total_count", "count", len(reports))
				countMinW := max(tabularSampleWidth(totalTxt, t.Type.Caption, 400), tabularSampleWidth(trf("common.table.filtered_count", "filtered", len(reports), "total", len(reports)), t.Type.Caption, 400))
				ui.Dynamic(func() {
					curQ := querySig.Get()
					s.reportsUI.query = curQ
					activeFilter, filtered := filterReports(curQ)
					summary := pick(len(filtered) != len(reports), trf("common.table.filtered_count", "filtered", len(filtered), "total", len(reports)), totalTxt)
					boxOf(func() { captionNum(summary).Style(style.SingleLine(true)) }, style.MinWidth(countMinW), noShrink, style.Align(style.End), siblingPositionTransition()).Key("reports-toolbar-count")
					siblingSlot("reports-toolbar-clear", func() {
						outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Style(style.Width(t.Control.MD), style.Height(t.Control.MD)).Disabled(!activeFilter).OnClick(clearFilters)
					})
				})
			})
		})
		boxOf(func() {
			ui.Dynamic(func() {
				curQ := querySig.Get()
				s.reportsUI.query = curQ
				_, filtered := filterReports(curQ)
				keyCol("reports-table-results", 0, func() {
					if len(filtered) == 0 {
						tableNoMatchEmptyState(clearFilters)
						return
					}
					multiSource := len(s.nodes.snapshots) > 1 || s.hasCachedRemoteReports()
					responsiveHost(func(w float32) {
						layout := computeReportTableLayout(reports, sweepByRef, w)
						design.ApplyMaterial(keyCol("reports-unified-table", 0, func() {
							emitIf(!layout.compact, func() {
								hdrCols := []flexTableCol{
									{Title: tr("reports.list.col.model")},
									{Title: tr("common.engine"), Width: layout.engineW},
									{Title: tr("reports.metrics.answer_pass"), Width: layout.passW},
									{Title: tr("reports.list.col.throughput"), Width: layout.throughputW, Right: true},
									{Title: tr("common.memory"), Width: layout.memoryW, Right: true},
								}
								if layout.hasActions {
									hdrCols = append(hdrCols, flexTableCol{Title: tr("reports.list.col.actions"), Width: layout.actionsW, Right: true})
								}
								flexTableHeader(layout.padX, layout.colGap, false, hdrCols)
								cardDivider()
							})
							for idx, rep := range filtered {
								emitIf(idx > 0, func() { cardDivider() })
								s.renderUnifiedReportRow(rep, multiSource, sweepByRef[rep.ReportRef], layout)
							}
						}, style.Overflow(style.Clip)), design.MaterialCard)
					})
				}, style.MinHeight(220), sizeHeightTransition())
			})
		}, fillMin0, siblingPositionTransition()).Key("reports-table-results-slot")
	})
}

func computeReportTableLayout(reports []core.UnifiedReportSummary, sweepByRef map[string]string, containerW float32) reportTableLayout {
	t, rem := design.TokensOf(), currentTheme().Rem(1)
	padX, colGap := t.Card.Padding, t.Space.Rel.Tight
	colW := func(minW, mult float32) float32 { return max(minW, float32(math.Round(float64(rem*mult)))) }
	hdrW := func(key string) float32 { return tabularSampleWidth(tr(key), t.Type.ShellLabel, 600) }
	engineW := max(colW(106, 8.2), max(hdrW("common.engine"), tabularSampleWidth("llama-server", t.Type.Caption, 400)+18))
	passW := max(colW(116, 9.2), max(hdrW("reports.metrics.answer_pass"), max(tabularSampleWidth(trf("reports.list.best_inline", "value", "120 / 120"), t.Type.Caption, 600)+14, max(float32(72), tabularSampleWidth("120 / 120", t.Type.Caption, 600))+42)))
	throughputW := max(colW(108, 8.2), max(hdrW("reports.list.col.throughput"), max(tabularSampleWidth(tr("common.metric.output_throughput"), t.Type.ShellLabel, 400), tabularSampleWidth("999.99", t.Type.Caption, 600)+3+tabularSampleWidth("tok/s", t.Type.ShellLabel, 400))))
	maxActions := 0
	for _, rep := range reports {
		hasSw, remote := sweepByRef[rep.ReportRef] != "", rep.IsRemote && rep.SourceOnline
		sec := pick(hasSw && remote, 1, min(2, pick(hasSw, 1, 0)+pick(remote, 2, 0)))
		maxActions = max(maxActions, pick(!rep.Unreadable && len(rep.RunSummaries) > 1, 1, 0)+sec)
	}
	hasActions := maxActions > 0
	memSample := tabularSampleWidth("128.45 GiB", t.Type.Caption, 400) + pick(!hasActions, 14+t.Space.Rel.Atomic, float32(0))
	memoryW := max(colW(78, 6.2), max(hdrW("common.memory"), memSample))
	actionsW := pick(hasActions, max(max(float32(56), hdrW("reports.list.col.actions")), float32(maxActions)*squareIconButtonSize()+float32(max(0, maxActions-1))*t.Space.Rel.Tight), float32(0))
	gapCount := pick(hasActions, float32(5), float32(4))
	availW := max(float32(0), pick(containerW > 0, containerW, estimatedContentWidth())-2*padX)
	return reportTableLayout{availW > 0 && availW-(engineW+passW+throughputW+memoryW+actionsW+gapCount*colGap) < 210, hasActions, padX, colGap, engineW, passW, throughputW, memoryW, actionsW}
}
