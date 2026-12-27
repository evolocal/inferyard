package pages

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (v *viewState) skipCurrentCase(taskID, caseID string) {
	if v == nil || strings.TrimSpace(taskID) == "" || v.service == nil {
		return
	}
	if _, err := v.service.SkipCase(taskID, caseID); err != nil {
		v.failure, v.failurePage = err, v.selected
		return
	}
	v.enqueueStatusToast(l10n.TR("detail.action.skip_case_toast"))
}

func (v *viewState) inlineRunDetailView() {
	task := v.running()
	if task == nil {
		return
	}
	d := &core.RunTaskDetail{Task: *task, Progress: v.runProgress}
	rptEach([]*core.RunTaskDetail{v.detail, v.activeRunDetail}, func(_ int, x *core.RunTaskDetail) {
		rptWhen(x != nil && x.Task.TaskId == task.TaskId, func() { d = x })
	})
	v.syncViewedDetailTask(d.Task.TaskId)
	live := !terminal(d.Task.State) && d.Task.State != "cancelling"
	est := core.EstimateRunTiming(d.Task, d.Progress, time.Now())
	layoutDataCanvas(func() {
		vStack(design.TokensOf().Space.Rel.Section, func() {
			if d.Progress != nil {
				layoutSplitInspector(
					func() { v.inlineDetailCasesCard(d) },
					func() { v.detailCaseInspectorCard(d, est, live) },
					420,
				)
			} else {
				v.inlineDetailCasesCard(d)
			}
			v.resourceViewForTask(d.Task, d.Resources)
		})
	})
	v.detailCaseDrawer(d)
}

func (v *viewState) inlineDetailCasesCard(d *core.RunTaskDetail) {
	live, id := !terminal(d.Task.State) && d.Task.State != "cancelling", d.Task.TaskId
	est := core.EstimateRunTiming(d.Task, d.Progress, time.Now())
	body := pick(d.Progress == nil, func() { detailWaitingProgressRow("inline-detail-waiting-"+id, live) }, func() {
		v.detailTimingAndSkipStrip(d, est, live)
		v.detailCasesTable(d.Progress, live)
	})
	rptProgressCard("inline-detail-cases-card-"+id, "inline-detail-progress-body-"+id, rptFn(d.Progress != nil, func() { detailOutcomeBadges(countCaseOutcomes(d.Progress.Cases), d.Progress.Total) }), func() { v.detailRunPathRow("inline-detail-run-path-"+id, emptyText(d.Task.RunPath)) }, body)
}

const slowSkipCueThreshold = 15 * time.Second

func caseSlowSkipSignal(startedAt *string, fallbackMS *int64, live bool) (*ui.Signal[bool], bool) {
	if !live {
		return nil, false
	}
	c := safeCurrentContext()
	nowAt := time.Now()
	if c != nil {
		if cn := c.Now(); !cn.IsZero() {
			nowAt = cn
		}
	}
	elapsed := time.Duration(0)
	hasClock := false
	if startedAt != nil && strings.TrimSpace(*startedAt) != "" {
		if started, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*startedAt)); err == nil && !started.IsZero() && !nowAt.Before(started) {
			elapsed = nowAt.Sub(started)
			hasClock = true
		}
	}
	if !hasClock && fallbackMS != nil && *fallbackMS > 0 {
		elapsed = time.Duration(*fallbackMS) * time.Millisecond
		hasClock = true
	}
	if !hasClock {
		return nil, false
	}
	if elapsed >= slowSkipCueThreshold {
		return nil, true
	}
	if c == nil {
		return nil, false
	}
	sig, stopped := ui.NewSignal(false), false
	cancel := c.After(slowSkipCueThreshold-elapsed, func() {
		emitIf(!stopped, func() { sig.Set(true) })
	})
	ui.OnCleanup(func() {
		stopped = true
		emitIf(cancel != nil, func() { cancel(); cancel = nil })
	})
	return sig, false
}

func caseRowLiveElapsedSignal(it core.CaseProgress, live bool) (*ui.Signal[string], string) {
	if !live || (it.State != "running" && it.State != "starting") || it.DurationMs != nil {
		return nil, ""
	}
	started := strings.TrimSpace(emptyText(it.StartedAt))
	if started == "" {
		return nil, ""
	}
	return liveElapsedSignal(safeCurrentContext(), started, func(d time.Duration) string {
		return formatCompactDurationMS(d.Milliseconds())
	}, nil)
}

func (v *viewState) renderCaseReasoningBlock(blockKey, reasoning string, chars int, startedAt *string, liveThinking, defaultExpanded bool, buf *design.StreamBuffer, maxBodyH float32) {
	trimmed := strings.TrimSpace(reasoning)
	count := max(chars, utf8.RuneCountInString(reasoning))
	if trimmed == "" && count == 0 {
		return
	}
	type toggleKey struct{ key string }
	type toggleState struct {
		userToggled bool
		expanded    bool
	}
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	st := pageStateOr(toggleKey{blockKey}, func() toggleState { return toggleState{} })
	expanded := pick(st.userToggled, st.expanded, defaultExpanded)
	title := pick(liveThinking, trf("detail.reasoning.live_chars", "chars", count), trf("detail.reasoning.chars", "chars", count))
	var liveDurSig *ui.Signal[string]
	var liveDurInit string
	if liveThinking && startedAt != nil && strings.TrimSpace(*startedAt) != "" {
		liveDurSig, liveDurInit = liveElapsedSignal(safeCurrentContext(), strings.TrimSpace(*startedAt), func(d time.Duration) string {
			return formatCompactDurationMS(d.Milliseconds())
		}, nil)
	}
	keyCol(blockKey, g.Atomic, func() {
		fg := s.Of(s.TextColor(c.FgSecondary), s.GroupHover(s.TextColor(c.FgPrimary)))
		ic := pick(expanded, remixicon.ChevronDown, remixicon.ChevronRight)
		toggle := ui.Row().Key(blockKey+"-toggle").Group().Role(ui.RoleButton).Focusable().Expanded(expanded).
			Label(title + " · " + tr(pick(expanded, "detail.reasoning.collapse", "detail.reasoning.expand"))).
			Style(s.AlignSelf(s.Start), s.MinHeight(t.Control.SM), s.Align(s.Center), s.Gap(g.Atomic), s.Padding(0, in.ControlCompact, 0, in.ControlY), s.Radius(t.Radius.SM), s.Hover(s.Background(c.SurfaceHover))).
			OnClick(v.withNotify(func() { st.userToggled, st.expanded = true, !expanded }))
		toggle.Children(func() {
			centeredSlot(14, 14, func() { design.Icon(ic).Style(s.Width(13), s.Height(13), rptNS, fg).Role(ui.RoleNone) })
			ui.Text(title).Style(s.FontSize(ty.Caption), s.FontWeight(600), s.FontFeatures("tnum"), fg, rpt1L)
			rptWhen(liveDurSig != nil || liveDurInit != "", func() {
				tertiaryCaption("·").Style(rpt1L)
				if liveDurSig != nil {
					captionNumSignal(liveDurSig).Style(rpt1L, s.TextColor(c.FgSecondary))
				} else {
					capTxt(liveDurInit, c.FgSecondary, rptTNum)
				}
			})
			rptWhen(liveThinking, func() { design.DotTyping(10, c.Accent, "") })
		})
		collapseReveal(blockKey+"-body", expanded && trimmed != "", g.Atomic, func() {
			vis := reasoning
			if buf != nil {
				vis = cmp.Or(buf.VisibleText(), reasoning)
			}
			bodyContent := func() {
				ui.Row().Style(rptFill, s.Gap(g.Tight), s.Padding(in.ControlY, in.ControlY, in.ControlY, in.NestedY)).Children(func() {
					ui.Box().Style(s.Width(2), s.Height(s.Fill), rptNS, s.Radius(1), s.Background(pick(liveThinking, c.Accent, c.BorderDefault)))
					ui.Box().Style(growMin0).Children(func() {
						if buf != nil {
							design.StreamText(vis, design.StreamTextOptions{
								Key:        blockKey + "-stream",
								Font:       ui.Font{Family: geistFontFamily, Size: ty.Caption, Lang: uiLang()},
								LineHeight: 1.55,
								Color:      c.FgSecondary,
								Dark:       currentTheme().Dark,
								Reduced:    !design.MotionAnimated(),
								Selectable: true,
								Buffer:     buf,
							})
							return
						}
						ui.Text(vis).Style(s.FontSize(ty.Caption), s.LineHeight(1.55), s.TextColor(c.FgSecondary)).Selectable()
					})
				})
			}
			if maxBodyH > 0 {
				design.ApplyMaterial(ui.Box().Style(rptFill, s.MaxHeight(maxBodyH), s.Overflow(s.Clip)), design.MaterialSunken).Children(func() {
					if buf != nil {
						renderStreamedScrollWrap(blockKey+"-scroll", buf, bodyContent)
						return
					}
					ui.ScrollView().Key(blockKey + "-scroll").Style(rptWFill, s.MaxHeight(maxBodyH)).Children(bodyContent)
				})
				return
			}
			bodyContent()
		})
	})
}

func (v *viewState) detailTimingAndSkipStrip(d *core.RunTaskDetail, est core.RunTimingEstimate, live bool) {
	p := d.Progress
	if p == nil {
		return
	}
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	curSig, curTxt := v.caseLiveElapsedText(est.CurrentCaseStartedAt, est.CurrentCaseElapsedMS, live)
	avgTxt := pick(est.AverageCaseMS != nil, trf("detail.timing.avg_case", "duration", formatCompactDurationFloatMS(rptPtr(est.AverageCaseMS))), "")
	etaTxt := pick(live && est.EstimatedRemainingMS != nil, trf("detail.timing.eta_remaining", "duration", formatCompactDurationMS(rptPtr(est.EstimatedRemainingMS))), "")
	canSkip := live && p.CanSkipCurrentCase
	if curSig == nil && curTxt == "" && avgTxt == "" && etaTxt == "" && !canSkip {
		return
	}
	curCaseID := cmp.Or(est.CurrentCaseID, emptyText(p.CurrentCaseId))
	slowSig, initSlow := caseSlowSkipSignal(est.CurrentCaseStartedAt, est.CurrentCaseElapsedMS, canSkip)
	renderSkipArea := func(slow bool) {
		hCenter(g.Tight, func() {
			rptWhen(slow, func() {
				capTxt(tr("detail.timing.slow_skip_hint"), design.StateScale(rptSW).Fg, rpt1L)
			})
			var btn ui.Element
			if slow && !currentPreferences().HighContrast {
				sc := design.StateScale(rptSW)
				vt := design.TactileLightTintedTokens(sc.SubtleBg, sc.SubtleBg.Mix(c.SurfaceHover, .25), c.SurfacePressed, sc.Border, sc.Solid, sc.Solid, sc.Fg, currentTheme().Dark)
				btn = renderCustomTactileButton(design.ButtonOutline, vt, design.SizeSM, buttonIconTrailing, remixicon.ArrowRight, tr("detail.action.skip_case"), false)
			} else {
				btn = sizedIconLabelButton(pick(slow, design.ButtonOutline, design.ButtonSecondary), design.SizeSM, buttonIconTrailing, remixicon.ArrowRight, tr("detail.action.skip_case"))
				rptWhen(slow, func() { btn.Style(border1(design.StateScale(rptSW).Border)) })
			}
			btn.Key("detail-skip-case-btn").OnClick(v.withNotify(func() { v.skipCurrentCase(d.Task.TaskId, curCaseID) }))
		})
	}
	hWrapCenter(g.Tight, func() {
		rptWhen(curSig != nil || curTxt != "", func() {
			hCenter(g.Atomic, func() {
				rptIcon(remixicon.Clock, 12, c.AccentFg)
				if curSig != nil {
					captionNumSignal(curSig).Style(rpt1L, s.FontWeight(600), s.TextColor(c.FgPrimary))
				} else {
					capTxt(curTxt, c.FgPrimary, s.FontWeight(600), rptTNum)
				}
			})
		})
		rptWhen(avgTxt != "", func() { smBadge(avgTxt, rptSN, badgeOutline) })
		rptWhen(etaTxt != "", func() { smBadge(etaTxt, rptSI, badgeSoft) })
		rptWhen(canSkip, func() {
			ui.Spacer()
			if slowSig != nil {
				ui.Dynamic(func() { renderSkipArea(slowSig.Get()) })
			} else {
				renderSkipArea(initSlow)
			}
		})
	}).Style(rptFill)
}

func (v *viewState) detailCaseInspectorCard(d *core.RunTaskDetail, est core.RunTimingEstimate, live bool) {
	t := design.TokensOf()
	g, c := t.Space.Rel, t.Color
	p := d.Progress
	if p == nil {
		return
	}
	var focusCase *core.CaseProgress
	if v.detailCaseID != "" {
		if idx := slices.IndexFunc(p.Cases, func(cp core.CaseProgress) bool { return cp.CaseId == v.detailCaseID }); idx >= 0 {
			focusCase = &p.Cases[idx]
		}
	}
	if focusCase == nil && live {
		curID := cmp.Or(est.CurrentCaseID, emptyText(p.CurrentCaseId))
		if curID != "" {
			if idx := slices.IndexFunc(p.Cases, func(cp core.CaseProgress) bool { return cp.CaseId == curID }); idx >= 0 {
				focusCase = &p.Cases[idx]
			}
		}
	}
	if focusCase == nil {
		for i := len(p.Cases) - 1; i >= 0; i-- {
			q := emptyText(p.Cases[i].QualityState)
			if len(p.Cases[i].RuleChecks) > 0 && (q == "fail" || q == "failed") {
				focusCase = &p.Cases[i]
				break
			}
		}
	}
	if focusCase == nil {
		for i := len(p.Cases) - 1; i >= 0; i-- {
			if len(p.Cases[i].RuleChecks) > 0 {
				focusCase = &p.Cases[i]
				break
			}
		}
	}
	var latestChecked *core.CaseProgress
	if live && (focusCase == nil || len(focusCase.RuleChecks) == 0) {
		for i := len(p.Cases) - 1; i >= 0; i-- {
			if len(p.Cases[i].RuleChecks) > 0 {
				latestChecked = &p.Cases[i]
				break
			}
		}
	}

	title := tr(pick(live, "detail.inspector.live_title", "detail.inspector.title"))
	cardColumn(g.Group, func() {
		hWrap(g.Tight, func() {
			heading(title, 2)
			ui.Spacer()
			rptWhen(focusCase != nil, func() {
				cid := focusCase.CaseId
				inlineButton(design.ButtonLink, tr("detail.inspector.open_full")).OnClick(v.withNotify(func() {
					v.detailCaseID = cid
				}))
			})
		}).Style(s.MinHeight(badgeRowMinHeight()))
		if focusCase == nil {
			capTxt(tr("detail.inspector.empty_hint"), c.FgSecondary, s.Pretty(true))
			return
		}
		fc := *focusCase
		qKind, hasQ := reportQualityBadgeKind(fc.QualityState)
		qRaw := emptyText(fc.QualityState)
		hWrapCenter(g.Tight, func() {
			capTxt(trf("detail.inspector.case_heading", "case_id", fc.CaseId), c.FgPrimary, s.FontWeight(600), rptTNum)
			inlineBadge(stateLabelFor(design.ContextLocale(), fc.State), caseStateKind(fc.State), badgeOptions{Size: design.SizeSM, Style: pick(live && (fc.State == "running" || fc.State == "starting"), badgeDot, badgeSoft), Live: live && (fc.State == "running" || fc.State == "starting")})
			rptWhen(hasQ, func() { rptSoft(caseQualityFor(fc), qKind) })
		})
		if len(fc.RuleChecks) > 0 {
			renderRuleChecksPanelBounded("detail-insp-rules-"+fc.CaseId, fc.RuleChecks, false, 340)
		} else if latestChecked != nil {
			capTxt(trf("detail.inspector.latest_checked", "case_id", latestChecked.CaseId), c.FgSecondary, rptTNum)
			renderRuleChecksPanelBounded("detail-insp-latest-rules-"+latestChecked.CaseId, latestChecked.RuleChecks, false, 340)
		}
		resp, ref := emptyText(fc.Response), emptyText(fc.ReferenceAnswer)
		think := emptyText(fc.ReasoningResponse)
		thinkChars := max(fc.ReasoningChars, utf8.RuneCountInString(think))
		hasThink := strings.TrimSpace(think) != "" || thinkChars > 0
		hasResp := strings.TrimSpace(resp) != ""
		isLiveThinking := live && (fc.State == "running" || fc.State == "starting") && !hasResp && hasThink
		if hasThink {
			thinkKey := "insp-think-" + d.Task.TaskId + "-" + fc.CaseId
			thinkBuf := v.streams.Sync(thinkKey, think, isLiveThinking)
			v.renderCaseReasoningBlock(thinkKey, think, thinkChars, fc.StartedAt, isLiveThinking, isLiveThinking || !hasResp, thinkBuf, 200)
		}
		showRef := (qRaw == "fail" || qRaw == "failed") && strings.TrimSpace(ref) != ""
		if hasResp || showRef {
			renderOutputReferenceSideBySide(
				"detail-insp-diff-"+fc.CaseId,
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
		} else if !hasThink && len(fc.RuleChecks) == 0 && latestChecked == nil {
			capTxt(tr("detail.inspector.empty_hint"), c.FgSecondary, s.Pretty(true))
		}
	}).Key("detail-case-inspector-" + d.Task.TaskId)
}

func (v *viewState) detailProgress(d *core.RunTaskDetail) {
	tok, p, live := design.TokensOf(), d.Progress, !terminal(d.Task.State) && d.Task.State != "cancelling"
	g, in, c, ty := tok.Space.Rel, tok.Space.Inset, tok.Color, tok.Type
	if p == nil {
		detailWaitingProgressRow("detail-waiting-elapsed-"+d.Task.TaskId, live)
		progressBar(-1, tr("detail.progress_bar_label")).Style(s.Height(tok.Space.Scale.S2))
		return
	}
	est := core.EstimateRunTiming(d.Task, p, time.Now())
	baseLbl, val := l10n.TRf("dashboard.run.cases_progress", "done", p.Done, "total", progressTotal(p.Total)), progressValue(p.Done, p.Total)
	mH := ui.Current().ShapeText("100.0%", s.Of(s.FontSize(ty.Metric), s.FontWeight(700), s.FontFeatures("tnum")), 0).Height
	pCol, pW := tok.State.ForKind(pick(val >= 1, rptSS, rptSA)), tabularSampleWidth("100.0%", ty.Metric, 700)
	pSt, hdrTxt := scFont(ty.Metric, s.Bold, pCol, true), pick(emptyText(p.Phase) != "", stateLabel(emptyText(p.Phase))+" · "+baseLbl, baseLbl)
	pctRow := func() {
		ui.Row().Style(s.MinWidth(pW), s.Justify(s.End), rptNS).Children(func() { rptWhen(val >= 0, func() { ui.Textf("%.1f%%", val*100).Style(pSt, rpt1L) }) })
	}
	hWrap(g.Tight, rptDo(func() {
		balancedText(hdrTxt).Style(s.FontWeight(s.Bold), s.FontSize(ty.Section), s.FontFeatures("tnum"))
	}, func() { ui.Spacer(); pctRow() })).Key("detail-elapsed-" + d.Task.TaskId).Style(s.MinHeight(max(tok.Control.SM, float32(math.Ceil(float64(mH))))))
	progressBar(val, tr("detail.progress_bar_label")).Style(s.Height(tok.Space.Scale.S2))
	leadIcon := pick(live, func() { design.DotLoader(dots.PatternOrbit, 14, c.Active.Solid, "") }, func() { rptIcon(remixicon.Play, 13, c.FgTertiary) })
	curLbl := trf("detail.current_case", "case_id", reportText(emptyText(p.CurrentCaseId)))
	hWrap(g.Tight, rptDo(func() { rptBox(14, 14, leadIcon) }, func() { truncTextMiddle(curLbl, ty.Caption, 400, c.FgPrimary, true).Style(rptG1, rptMaxW) }, func() { detailOutcomeBadges(countCaseOutcomes(p.Cases), p.Total) })).Style(s.Padding(in.NestedY, 0))
	v.detailTimingAndSkipStrip(d, est, live)
	v.detailCasesTable(p, live)
}

func (v *viewState) detailCasesTable(p *core.RunProgress, live bool) {
	tok, rem, maxH := design.TokensOf(), currentTheme().Rem, float32(300)
	g, c := tok.Space.Rel, tok.Color
	vis, page, pages := paginateSlice(p.Cases, &v.casesTablePage, 50)
	pgS, prevT, nextT := trf("detail.table.page_status", "page", page+1, "totalPages", pages, "count", len(p.Cases)), tr("common.pagination.prev_cases"), tr("common.pagination.next_cases")
	collapseReveal("detail-cases-pagination", pages > 1, 0, func() { renderPagerBar(&v.casesTablePage, pages, pgS, prevT, nextT, tok.Control.MD) })
	hasErrCat := slices.ContainsFunc(vis, func(it core.CaseProgress) bool { return strings.TrimSpace(emptyText(it.ErrorCategory)) != "" })
	cols := []ui.TableColumn{
		{Title: tr("common.col.case"), MinWidth: rem(9.5)},
		{Title: tr("common.status"), MinWidth: rem(5.8)},
		{Title: tr("common.col.category"), MinWidth: rem(6.5)},
		{Title: tr("common.col.quality"), MinWidth: rem(5.5)},
		numericColumnOf(ui.TableColumn{Title: tr("common.duration"), MinWidth: rem(6.4)}),
	}
	if hasErrCat {
		cols = append(cols, ui.TableColumn{Title: tr("detail.col.error_category"), MinWidth: rem(9.5)})
	}
	selectableTable(&v.casesTable, func(i int) any { return vis[i].CaseId }, func(i int) string { return vis[i].CaseId })
	lbl, rowMinH, emptyH := tr("detail.cases_table_label"), max(tok.Control.LG-currentTheme().Space(3), captionLineHeight()+g.Atomic*2+2), min(ui.Current().Theme().Space(8)*2+1, maxH)
	nowAt := time.Now()
	insetTableBox("detail-cases-inset", true, func() {
		pageTable(&v.casesTable, lbl, cols, len(vis), func(row, col int) {
			it := vis[row]
			cat := pick(it.Category != nil, categoryLabelFor(emptyText(it.Category)), "")
			dur, hasDur := formatDurationMs(it.DurationMs), it.DurationMs != nil
			if !hasDur {
				if it.ElapsedMs != nil {
					dur, hasDur = formatCompactDurationMS(*it.ElapsedMs), true
				} else if el, ok := core.CaseElapsedMS(it, nowAt); ok {
					dur, hasDur = formatCompactDurationMS(el), true
				}
			}
			ec := localizeCaseErrorCategory(emptyText(it.ErrorCategory))
			[6]func(){
				func() { rptCell(it.CaseId, 0, s.Color{}, false, true, true, true, it.CaseId) },
				func() {
					isRun := live && (it.State == "running" || it.State == "starting")
					inlineBadge(stateLabelFor(design.ContextLocale(), it.State), caseStateKind(it.State), badgeOptions{Size: design.SizeSM, Style: pick(isRun, badgeDot, badgeSoft), Live: isRun})
				},
				func() {
					rptCell(cmp.Or(cat, "—"), 0, pick(cat != "", c.FgSecondary, c.FgTertiary), false, false, false, true, cat)
				},
				func() {
					ui.Row().Style(s.MinHeight(rowMinH), s.Align(s.Center)).Children(func() { rptQualityCell(it.QualityState, caseQualityFor(it), true) })
				},
				func() {
					elSig, elInit := caseRowLiveElapsedSignal(it, live)
					renderDur := func() {
						if elSig != nil {
							captionNumSignal(elSig).Style(rptM0, rpt1L, s.TextColor(c.FgPrimary))
							return
						}
						dTxt, dHas := cmp.Or(elInit, dur), elInit != "" || hasDur
						rptCell(dTxt, 0, pick(dHas, c.FgPrimary, c.FgTertiary), false, true, false, true, pick(dHas, dTxt, ""))
					}
					if hasErrCat {
						renderDur()
						return
					}
					fillRow(g.Atomic, rptDo(func() { ui.Spacer() }, renderDur, func() { rptIcon(remixicon.ChevronRight, 14, c.FgTertiary).Role(ui.RoleNone) }))
				},
				func() {
					dFg := pick(ec != "", design.StateScale(rptSD).Fg, c.FgTertiary)
					fillRow(g.Atomic, rptDo(func() { rptCell(cmp.Or(ec, "—"), 0, dFg, false, false, true, true, ec).Style(rptG1) }, func() { rptIcon(remixicon.ChevronRight, 14, c.FgTertiary).Role(ui.RoleNone) }))
				},
			}[col]()
		}).Style(s.MaxHeight(maxH), styleIf(len(vis) == 0, s.MinHeight(emptyH))).Label(lbl)
	})
	rptOnRowSelect(&v.casesTable, len(vis), func(idx int) { v.detailCaseID = vis[idx].CaseId })
}
