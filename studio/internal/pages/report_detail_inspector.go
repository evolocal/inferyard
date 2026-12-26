package pages

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (v *viewState) ruleChecksForRequest(rep *reportViewState, run core.ReportRun, req core.ReportRequest) []core.RuleCheck {
	if len(req.RuleChecks) > 0 {
		return req.RuleChecks
	}
	if rep == nil {
		return nil
	}
	if !rep.ruleChecksLoaded && v != nil && v.service != nil && rptTrim(rep.reference) != "" {
		rep.ruleChecksLoaded = true
		if m, err := v.service.ReportRuleChecks(rep.reference); err == nil {
			rep.ruleChecks = m
		}
	}
	return rep.ruleChecks[rptTrim(run.Source.RunID)][rptTrim(req.CaseID)]
}

func (r *reportViewState) runPicker(facets reportBatchFacets) {
	t, runs := design.TokensOf(), r.index.Runs
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	pickerLabel, cur := tr("reports.detail.select_run"), runs[r.run]
	tParts := rptPushIf(rptPushIf(rptPushIf([]string{reportModel(cur)}, reportRunEngine(cur) != "" && (facets.multiEngine || !facets.multiModel), reportRunEngine(cur)), rptPtr(cur.ContextSize) > 0 && facets.multiContext, formatContextTokens(rptPtr(cur.ContextSize))), facets.multiBundle && rptTrim(cur.Facets.BundleLabel) != "", displayValue(cur.Facets.BundleLabel))
	curTitle, curMetric := strings.Join(pick(facets.comboCounts[reportRunComboKey(cur)] > 1, appendNonEmpty(tParts, shortRunIDTime(cur.Source.RunID)), tParts), " · "), reportRunCompactMetricFor(cur, facets.allDecodeSpeed)
	leadRun := func(run core.ReportRun, idx int, iconSz float32) {
		mutedNum(rptFmt("#%d", idx+1)).Style(s.MinWidth(currentTheme().Rem(2.4)), rpt1L, rptNS)
		rptBox(iconSz+1, iconSz+1, func() { renderBrandModelIcon(resolveModelIdentityByText(reportModel(run), "").Org, iconSz) })
	}
	open, _, reopen := activeWindowHub().bindSelectState(safeCurrentContext(), &r.run)
	qSig, fg1 := bindSignal(&r.runQuery, false), c.FgPrimary
	clrQ := func() { r.runQuery = ""; qSig.Set("") }
	ui.Watch(open.Get, func(isOpen, prev bool) {
		if prev && !isOpen {
			reopen = false
			rptWhen(qSig.Peek() != "" || r.runQuery != "", clrQ)
		}
	})
	minH := max(t.Control.MD, singleLineTextHeight(ty.Caption)+in.ControlY*2+4)
	design.TooltipGroup(ui.Row().Style(s.Wrap(true), rptM0, rptMaxW, s.Align(s.Center), s.Gap(g.Tight)), func() {
		secondaryCaption(pickerLabel).Style(rpt1L, rptNS).Role(ui.RoleNone)
		trigger := ui.ButtonBase().Key("report-run-picker").Role(ui.RolePopUpButton).
			Style(s.Width(280), rptMaxW, s.Align(s.Center)).
			Label(pickerLabel).Value(reportRunLabelFor(r.run, cur, facets)).Expanded(open.Get)
		guardElementPress(trigger)
		styleSelectTriggerButton(trigger, open, minH)
		trigger.OnClick(func() { open.Set(!open.Peek()) }).OnKey(func(k ui.KeyEvent) bool {
			if k.Mods == 0 && (k.Key == ui.KeyDown || k.Key == ui.KeyUp) && !open.Peek() {
				open.Set(true)
				return true
			}
			return false
		})
		var trigEl ui.Element
		tTxt := func() { trigEl = scLine(curTitle, ty.Caption, s.Bold, fg1, true, rptG1, rptM0).TruncateMiddle() }
		trigRow := rptDo(func() { leadRun(cur, r.run, 14) }, tTxt, rptFn(curMetric != "", func() { rptCap(curMetric).Style(rptNS) }))
		trigger.Children(func() { fillRow(g.Tight, trigRow) })
		tooltipOnParentIfTruncated(trigger, trigEl, curTitle, ty.Caption, 700)
		dismissGetterOnParentScroll(open.Get, func() { open.Set(false) })

		var activePanel ui.Element
		ui.PopoverBase(trigger, open, func(panel ui.Element) {
			dark, hc := ui.Current().Theme().Dark, currentPreferences().HighContrast
			panel.Lang(uiLang()).Role(ui.RoleListBox).Label(pickerLabel).Style(
				s.Direction(s.Vertical),
				s.Padding(in.ControlY),
				s.Background(c.Elevated),
				s.Radius(t.Radius.Surface),
				border1(pick(hc, c.BorderStrong, c.BorderDefault)),
				design.FloatingMenuShadow(dark, hc),
				s.TextColor(c.FgPrimary),
				selectPopupWidthAttrs(trigger, 440, 560),
			)
			bindPopupPanelLifecycle(panel, &activePanel, reopen, 440, func() {
				var visEls []ui.Element
				var visIdxs []int
				var searchIn ui.Element
				closeToTrigger := func() { open.Set(false); trigger.Focus() }
				pickIdx := func(idx int) {
					r.selectRun(idx)
					open.Set(false)
					trigger.Focus()
					notifyActiveView()
				}
				focusAt := func(pos int) {
					rptWhen(pos >= 0 && pos < len(visEls) && visEls[pos].Valid(), func() { visEls[pos].Focus() })
				}
				srchP, srchA, emptyM := tr("reports.detail.search_runs_placeholder"), tr("reports.detail.search_runs_aria"), tr("reports.detail.search_runs_empty")
				rptWhen(len(runs) >= 6, func() {
					searchIn = popoverSearchInput(
						"report-run-search", qSig, srchP, srchA,
						func() { focusAt(0) },
						func() { focusAt(len(visEls) - 1) },
						func() { rptWhen(len(visIdxs) > 0, func() { pickIdx(visIdxs[0]) }) },
						closeToTrigger,
					)
					rptWhen(reopen, func() { searchIn.Focus() })
				})
				itemRad := design.ConcentricRadius(t.Radius.Surface, in.ControlY)
				menuVerticalFadeScroll("report-run-picker", 320, pickerLabel, func() {
					ui.Dynamic(func() {
						q, matched := qSig.Get(), 0
						visEls, visIdxs = visEls[:0], visIdxs[:0]
						vStack(g.Atomic, func() {
							for i, run := range runs {
								if selectQueryMatches(q, rptFmt("#%d", i+1), reportModel(run), run.Model, reportRunEngine(run), run.Facets.BundleLabel, run.Source.RunID, run.Profile.Engine.Backend, pick(rptPtr(run.ContextSize) > 0, formatContextTokens(rptPtr(run.ContextSize)), "")) {
									matched++
									idx, optPos := i, len(visEls)
									act, sub, score, mdl, sp := i == r.run, strings.Join(reportRunSubtitleParts(run, facets), " · "), reportRunScoreSummaryFor(run), reportModel(run), reportRunSpeedValue(run, facets.allDecodeSpeed)
									perf, wt := joinNonEmptyParts(pick(sp != nil, reportDecimal(rptPtr(sp))+" tok/s", ""), pick(run.Dashboard.SampledPeakRSSBytes != nil, reportScaled(run.Dashboard.SampledPeakRSSBytes, 1<<30, "GiB"), "")), pick(act, 700, 400)
									item := ui.ButtonBase().Role(ui.RoleOption).Label(reportRunLabelFor(i, run, facets)).Checked(act).Style(
										fillMin0, s.Padding(in.NestedY, in.NestedY), s.Radius(itemRad),
										s.Align(s.Center), s.Justify(s.Start), s.TextColor(c.FgPrimary),
										s.Background(pick(act, c.AccentSelection, s.Transparent)),
										s.Hover(s.Background(pick(act, c.AccentSelection, c.SurfaceHover))),
										s.Focused(s.Background(pick(act, c.AccentSelection, c.SurfaceHover))),
										s.Pressed(s.Background(c.SurfacePressed)),
									)
									guardElementPress(item)
									item.OnClick(func() { pickIdx(idx) }).OnKey(func(k ui.KeyEvent) bool {
										if k.Mods != 0 {
											return false
										}
										switch k.Key {
										case ui.KeyDown:
											focusAt(min(len(visEls)-1, optPos+1))
											return true
										case ui.KeyUp:
											if optPos == 0 && searchIn.Valid() {
												searchIn.Focus()
											} else {
												focusAt(optPos - 1)
											}
											return true
										case ui.KeyEscape:
											closeToTrigger()
											return true
										case ui.KeyTab:
											open.Set(false)
										}
										return false
									})
									var tEl, sEl ui.Element
									mid := rptDo(func() { tEl = scLine(mdl, ty.Body, s.Weight(wt), fg1, true, rptM0).TruncateMiddle() }, rptFn(sub != "", func() { sEl = captionNum(sub).Style(rptM0, rpt1L) }))
									rhs, chk := rptDo(func() { rptNum(score, ty.Caption, true, false) }, rptFn(perf != "", func() { rptCap(perf) })), func() { rptWhen(act, func() { rptIcon(remixicon.Check, 13, c.Accent).Role(ui.RoleNone) }) }
									rCol := func() { ui.Column().Style(rptNS, s.Align(s.End), s.Gap(g.Atomic)).Children(rhs) }
									rowF := rptDo(func() { leadRun(run, i, 15) }, func() { vGrow(g.Atomic, mid) }, rCol, func() { rptBox(14, 0, chk) })
									item.Children(func() { fillRow(g.Tight, rowF) })
									tips := []string(nil)
									appendTruncatedTip(&tips, tEl, mdl, ty.Body, wt)
									rptWhen(sub != "", func() { appendTruncatedTip(&tips, sEl, sub, ty.Caption, 400) })
									rptWhen(len(tips) > 0, func() { design.Tooltip(item, strings.Join(tips, "\n")) })
									visEls, visIdxs = append(visEls, item), append(visIdxs, idx)
								}
							}
						})
						emFn := func() { prettyText(emptyM).Style(s.FontSize(ty.Caption), s.TextColor(c.FgSecondary)) }
						rptWhen(matched == 0, rptWrap(emFn, rptWFill, s.Padding(in.NestedY, in.NestedX)))
					})
				})
			})
		}, ui.Placement{Offset: g.Atomic, EdgeMargin: g.Group, SwallowOutside: true})
		ui.Effect(func() {
			ui.OnCleanup(func() { rptWhen(open.Peek() && activePanel.Valid(), func() { activePanel.Style(ui.Animate(nil)) }) })
		})
		rptClick(outlineIconButton(remixicon.ArrowLeft, tr("reports.detail.prev_run")).Style(s.Width(t.Control.MD), s.Height(t.Control.MD)).Disabled(r.run <= 0), func() { r.selectRun(r.run - 1) })
		rptClick(outlineIconButton(remixicon.ArrowRight, tr("reports.detail.next_run")).Style(s.Width(t.Control.MD), s.Height(t.Control.MD)).Disabled(r.run >= len(runs)-1), func() { r.selectRun(r.run + 1) })
	})
}

func (v *viewState) reportRequestInspectorPane(r *reportViewState, run core.ReportRun, filtered []int) {
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	reqs := run.Requests
	inspIdx := -1
	if r.detailCaseOpen && r.detailCaseIndex >= 0 && slices.Contains(filtered, r.detailCaseIndex) {
		inspIdx = r.detailCaseIndex
	} else if selKey, ok := r.requests.selectedKey.(int); ok && slices.Contains(filtered, selKey) {
		inspIdx = selKey
	}
	if inspIdx < 0 {
		for _, idx := range filtered {
			q := emptyText(reqs[idx].Quality)
			if (q == "fail" || q == "failed") && len(v.ruleChecksForRequest(r, run, reqs[idx])) > 0 {
				inspIdx = idx
				break
			}
		}
	}
	if inspIdx < 0 {
		for _, idx := range filtered {
			if len(v.ruleChecksForRequest(r, run, reqs[idx])) > 0 {
				inspIdx = idx
				break
			}
		}
	}
	design.ApplyMaterial(ui.Column().Key("report-case-inspector").Style(fillMin0, s.Gap(g.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialSunken).Children(func() {
		hWrapCenter(g.Tight, func() {
			heading(tr("detail.inspector.title"), 3)
			ui.Spacer()
			rptWhen(inspIdx >= 0, func() {
				target := inspIdx
				inlineButton(design.ButtonLink, tr("detail.inspector.open_full")).OnClick(v.withNotify(func() {
					r.detailCaseIndex, r.detailCaseOpen = target, true
				}))
			})
		})
		if inspIdx < 0 {
			capTxt(tr("detail.inspector.empty_hint"), c.FgSecondary, s.Pretty(true))
			return
		}
		req := reqs[inspIdx]
		checks := v.ruleChecksForRequest(r, run, req)
		qKind, hasQ := reportQualityBadgeKind(req.Quality)
		qRaw := emptyText(req.Quality)
		hWrapCenter(g.Tight, func() {
			capTxt(trf("detail.inspector.case_heading", "case_id", reportText(req.CaseID)), c.FgPrimary, s.FontWeight(600), rptTNum)
			rptWhen(hasQ, func() { rptSoft(reportQualityFor(req.Quality), qKind) })
		})
		renderRuleChecksPanel("report-insp-rules-"+req.CaseID, checks, len(checks) == 0 && hasQ)
		resp, ref := emptyText(req.Response), emptyText(req.ReferenceAnswer)
		showRef := (qRaw == "fail" || qRaw == "failed") && rptTrim(ref) != ""
		if rptTrim(resp) != "" || showRef {
			renderOutputReferenceSideBySide(
				"report-insp-diff-"+req.CaseID,
				resp, ref, showRef,
				pick(hasQ, qKind, rptSA),
				func() {
					v.copyToClipboardKeys(resp, "detail.case_drawer.copied", "detail.case_drawer.copy_failed")
					notifyActiveView()
				},
				func() {
					v.copyToClipboardKeys(ref, "detail.case_drawer.copied", "detail.case_drawer.copy_failed")
					notifyActiveView()
				},
			)
		}
	})
}

func (v *viewState) reportRequestView(r *reportViewState, run core.ReportRun) {
	ctx, t, reqs := ui.Current(), design.TokensOf(), run.Requests
	g, c := t.Space.Rel, t.Color
	total := len(reqs)
	qSig := bindSignal(&r.requestsQuery, false, func(string) { r.requestsPage = 0 })
	fSig := bindSignal(&r.requestsFilter, true, func(string) { r.requestsPage = 0 })
	filterFor := func(q, filt string) (out []int) {
		for i, req := range reqs {
			qRaw := emptyText(req.Quality)
			okF := (filt != "pass" && filt != "fail" && filt != "unscorable") || qRaw == filt
			out = rptPushIf(out, okF && selectQueryMatches(q, req.CaseID+" "+req.CategoryLabel+" "+categoryLabelFor(req.CategoryLabel)+" "+req.State+" "+qRaw), i)
		}
		return out
	}
	trailing := rptFn(total > 0, func() {
		ui.Dynamic(func() {
			filtered := filterFor(qSig.Get(), fSig.Get())
			pages := max(1, (len(filtered)+reportRequestPageSize-1)/reportRequestPageSize)
			r.requestsPage = min(max(0, r.requestsPage), pages-1)
			totLbl, maxP := trf("reports.tables.requests.total", "count", total), max(1, (total+reportRequestPageSize-1)/reportRequestPageSize)
			bW, bTxt := tabularSampleWidth(rptFmt("%d / %s", total, totLbl), ctx.Theme().Rem(.86), 400)+g.Tight*2, pick(len(filtered) != total, rptFmt("%d / %s", len(filtered), totLbl), totLbl)
			pgW, pgTxt := tabularSampleWidth(trf("chart.table.page_status", "page", maxP, "totalPages", maxP, "count", total), t.Type.Caption, 400), trf("chart.table.page_status", "page", r.requestsPage+1, "totalPages", pages, "count", len(filtered))
			pL, nL := tr("common.pagination.prev_cases"), tr("common.pagination.next_cases")
			tRow := rptDo(func() { rptSoft(bTxt, rptSN).Style(s.MinWidth(bW)) }, rptWrap(func() { rptCap(pgTxt) }, s.MinWidth(pgW), rptNS, s.Align(s.End)), func() { renderPagerArrows(&r.requestsPage, pages, pL, nL) })
			design.TooltipGroup(ui.Row().Style(s.Wrap(true), s.Align(s.Center), s.Gap(g.Tight)), tRow)
		})
	})
	reportSectionCard(remixicon.FileText, tr("reports.tables.requests.title"), trailing, func() {
		if total == 0 {
			secondaryCaption(tr("reports.tables.requests.empty"))
			return
		}
		hasUnsc := slices.ContainsFunc(reqs, func(req core.ReportRequest) bool { return emptyText(req.Quality) == "unscorable" })
		hasScored := hasUnsc || slices.ContainsFunc(reqs, func(req core.ReportRequest) bool { q := emptyText(req.Quality); return q == "pass" || q == "fail" })
		clearF := func() {
			r.requestsQuery, r.requestsFilter, r.requestsPage = "", "", 0
			qSig.Set("")
			fSig.Set("")
		}
		showFilters := len(reqs) >= 5 || hasScored || rptTrim(r.requestsQuery) != "" || r.requestsFilter != ""
		rptWhen(showFilters, func() {
			qOpts := rptPushIf([]design.NativeSelectOption[string]{{Value: "", Label: tr("dashboard.history.filter.all")}, {Value: "pass", Label: tr("reports.quality.pass")}, {Value: "fail", Label: tr("reports.quality.fail")}}, hasUnsc || r.requestsFilter == "unscorable", design.NativeSelectOption[string]{Value: "unscorable", Label: tr("reports.quality.unscorable")})
			sPh, qCol, clrLbl := tr("reports.tables.requests.search_placeholder"), tr("common.col.quality"), tr("common.table.clear_filters")
			hWrap(g.Tight, rptDo(
				func() { searchQueryBox(&r.requestsQuery, sPh, 220) },
				rptFn(hasScored || r.requestsFilter != "", func() { segmentedControl(qCol, &r.requestsFilter, qOpts) }),
				func() {
					outlineIconButton(remixicon.X, clrLbl).Style(s.Width(t.Control.MD), s.Height(t.Control.MD)).Disabled(func() bool { return rptTrim(qSig.Get()) == "" && fSig.Get() == "" }).OnClick(func() { clearF(); notifyActiveView() })
				},
			))
		})
		ui.Dynamic(func() {
			filtered := filterFor(qSig.Get(), fSig.Get())
			pages := max(1, (len(filtered)+reportRequestPageSize-1)/reportRequestPageSize)
			r.requestsPage = min(max(0, r.requestsPage), pages-1)
			rptCol("report-requests-body", s.MinHeight(240), sizeHeightTransition()).Children(func() {
				if len(filtered) == 0 {
					tableNoMatchEmptyState(func() { clearF(); notifyActiveView() })
					return
				}
				vis, _, _ := paginateSlice(filtered, &r.requestsPage, reportRequestPageSize)
				selectableTable(&r.requests, func(i int) any { return vis[i] }, func(i int) string { return reqs[vis[i]].CaseID })
				rem := currentTheme().Rem
				cols := []ui.TableColumn{{Title: tr("common.col.case"), MinWidth: rem(14)}, {Title: tr("common.col.category"), MinWidth: rem(11.5)}, {Title: tr("reports.tables.col_execution"), MinWidth: rem(9.5)}, {Title: tr("common.col.quality"), MinWidth: rem(9.5)}, numericColumnOf(ui.TableColumn{Title: tr("reports.tables.col_latency"), MinWidth: rem(7.5)})}
				tablePane := func() {
					insetTableBox("", false, func() {
						pageTable(&r.requests, tr("reports.tables.requests.aria_label"), cols, len(vis), func(row, col int) {
							req := reqs[vis[row]]
							switch col {
							case 0:
								rptCell(reportText(req.CaseID), 0, s.Color{}, false, true, true, true, pick(req.CaseID != "", reportText(req.CaseID), ""))
							case 1:
								cl := categoryLabelFor(req.CategoryLabel)
								rptCell(reportText(cl), 0, pick(cl == "", c.FgTertiary, c.FgSecondary), false, false, false, false, pick(cl != "", reportText(cl), ""))
							case 2:
								stKind := caseStateKind(req.State)
								isLive := stKind == rptSA
								inlineBadge(reportText(stateLabelFor(design.ContextLocale(), req.State)), stKind, badgeOptions{Size: design.SizeSM, Style: pick(isLive, badgeDot, badgeSoft), Live: isLive})
							case 3:
								rptQualityCell(req.Quality, reportQualityFor(req.Quality), false)
							case 4:
								hCenter(g.Atomic, rptDo(func() { rptNum(reportScaled(req.LatencyMS, 1000, "s"), 0, false, req.LatencyMS == nil).Style(rptM0) }, func() { rptIcon(remixicon.ChevronRight, 14, c.FgTertiary).Role(ui.RoleNone) })).Style(rptWFill, s.Justify(s.End))
							}
						}).Key("report-requests").Style(s.MaxHeight(ctx.Theme().Space(10)*10 + ctx.Theme().Space(9)))
					})
					rptOnRowSelect(&r.requests, len(vis), func(idx int) { r.detailCaseIndex, r.detailCaseOpen = vis[idx], true; ctx.Post(notifyActiveView) })
				}
				layoutSplitInspector(tablePane, func() { v.reportRequestInspectorPane(r, run, filtered) }, 420)
			})
		})
	})
}
