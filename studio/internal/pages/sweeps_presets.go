package pages

import (
	"cmp"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func sweepStarterPresetApply(fam, preset string, values swpValMap, custom swpCustMap, m swpMA, hasModel bool) {
	clear(values)
	clear(custom)
	setOpt := func(f swpF, opts ...string) {
		if !slices.Contains(core.SweepAxesForFamily(fam), f) {
			return
		}
		avail := swpAxisOptionsFor(l10n.CurrentLocale(), f, m, hasModel)
		for _, want := range opts {
			if slices.ContainsFunc(avail, func(o [2]string) bool { return o[0] == want }) {
				if values[f] == nil {
					values[f] = map[string]bool{}
				}
				values[f][want] = true
			}
		}
	}
	switch preset {
	case "balanced":
		setOpt(core.SweepAxisContextSize, "8192")
		setOpt(core.RunParamFlashAttn, "on")
		setOpt(core.RunParamKVCacheType, "f16", "q8_0")
		setOpt(core.RunParamMLXKVBits, "off", "8")
		setOpt(core.RunParamKVCacheDtype, "auto", "fp8")
		setOpt(core.RunParamOMLXMemGuard, "balanced")
		setOpt(core.RunParamSplashKVFormat, "bf16", "int8")
	case "low_memory":
		setOpt(core.SweepAxisContextSize, "4096", "8192")
		setOpt(core.RunParamFlashAttn, "on")
		setOpt(core.RunParamKVCacheType, "q8_0", "q4_0")
		setOpt(core.RunParamMLXKVBits, "8", "4")
		setOpt(core.RunParamKVCacheDtype, "fp8")
		setOpt(core.RunParamOMLXMemGuard, "safe")
		setOpt(core.RunParamSplashKVFormat, "int8", "q4_gs32_zpf16")
	case "long_context":
		setOpt(core.SweepAxisContextSize, "16384", "32768")
		setOpt(core.RunParamFlashAttn, "on")
		setOpt(core.RunParamKVCacheType, "q8_0")
		setOpt(core.RunParamMLXKVBits, "8")
		setOpt(core.RunParamKVCacheDtype, "fp8")
		setOpt(core.RunParamOMLXMemGuard, "safe", "balanced")
		setOpt(core.RunParamSplashKVFormat, "int8")
	}
}

func (v *viewState) renderSweepStarterPresets(fam string, m swpMA, hasModel bool) {
	if len(core.SweepAxesForFamily(fam)) == 0 {
		return
	}
	t, clr, _, rel := swpTok()
	l := v.sweepState()
	presets := [3][2]string{
		{"balanced", "sweep.starter.balanced"},
		{"low_memory", "sweep.starter.low_memory"},
		{"long_context", "sweep.starter.long_context"},
	}
	hWrapCenter(rel.Tight, func() {
		capTxt(tr("sweep.starter.label"), clr.FgSecondary, s.FontWeight(600), swp1L)
		for _, p := range presets {
			key, label := p[0], tr(p[1])
			sizedButton(design.ButtonOutline, design.SizeSM, label).Key("sweep-starter-" + key).OnClick(v.withNotify(func() {
				sweepStarterPresetApply(fam, key, l.values, l.customValues, m, hasModel)
				l.planKey = ""
			}))
		}
	}).Style(fillMin0, s.PaddingTop(t.Space.Inset.ControlY))
}

func swpRenderAxisSection(kp, title string, leading func(), fam string, values swpValMap, custom swpCustMap, model swpMA, hasModel bool) {
	if fields := core.SweepAxesForFamily(fam); len(fields) > 0 {
		c, compact := ui.Current(), isCompactContent(600)
		t, clr, in, rel := swpTok()
		leading, lblW, chip, ms := pick(leading != nil, leading, func() { svgGlyph(remixicon.SlidersHorizontal, 14, clr.FgSecondary) }), s.Width(currentTheme().Rem(9.2)), swpOptionChipSig, swpMapSig
		tbSt, rowSt := s.Of(s.Radius(t.Radius.Control), s.MinHeight(t.Control.SM), s.Padding(in.ControlY, in.NestedY), s.FontSize(t.Type.Caption), s.Width(240), swpMax100), s.Of(swpGrow0, s.Wrap(true), s.Align(s.Center), s.Gap(rel.Tight))
		swpCol(kp+"sweep-axes-box", func() {
			cardDivider()
			swpSectionHeader(title, leading, nil)
			for idx, f := range fields {
				values[f] = pick(values[f] == nil, map[string]bool{}, values[f])
				vf, axisTitle, lblEl := values[f], sweepAxisLabelFor(f), func() { balancedText(sweepAxisLabelFor(f)).Style(scFont(t.Type.Caption, s.Bold, clr.FgPrimary, false)) }
				optsF := func() {
					swpEach(swpAxisOptionsFor(uiLang(), f, model, hasModel), func(o [2]string) { chip(swpFmt("%s%s-%s-%d", kp, f, o[0], idx), o[1], ms(vf, o[0])) })
					if isNumericSweepAxis(f) {
						curVal, ph := custom[f], trf("sweep.axis.custom_placeholder", "example", sweepCustomPlaceholder(f))
						slot := cmp.Or(pageWindowState(swpWinKey{"custom", kp + string(f)}, func() string { return curVal }), &curVal)
						*slot = curVal
						sig := bindSignal(slot, false, func(val string) { custom[f] = val })
						fix := func() { emitIf(custom[f] == curVal && sig.Peek() != curVal, func() { sig.Set(curVal) }) }
						emitIf(sig.Peek() != curVal, func() { c.Post(fix) })
						design.TextBox(sig, design.TextBoxOptions{Placeholder: ph, OnSubmit: notifyActiveView}).Key(kp + "sweep-custom-" + string(f)).Style(tbSt).Label(axisTitle + " · " + ph)
					}
				}
				axisHint, hasAxisHint := l10nLookupPrefix(design.ContextLocale(), "sweep.axis_hint.", string(f))
				body := swpDo(
					func() {
						swpElse(compact, lblEl, func() { swpBox(lblEl, lblW, swpNoShr, s.MinHeight(t.Control.SM), s.Justify(s.Center)) })
					},
					func() {
						vGrow(rel.Atomic, func() {
							swpRow(kp+"sweep-axis-"+string(f), optsF, rowSt).Role(ui.RoleGroup).Label(axisTitle)
							emitIf(hasAxisHint && axisHint != "", func() {
								prettyText(axisHint).Style(s.FontSize(t.Type.ShellDetail), s.TextColor(clr.FgTertiary))
							})
						})
					},
				)
				pick(compact, func() ui.Element { return vStack(rel.Atomic, body) }, func() ui.Element { return ui.Row().Style(wFill, s.Align(s.Start), s.Gap(rel.Group)).Children(body) })().Style(s.PaddingY(in.NestedY))
			}
		}, fillMin0, s.Gap(0), siblingPositionTransition())
	}
}

func sweepStageLabel(stage string) string {
	switch strings.TrimSpace(stage) {
	case core.SweepStageStartingService:
		return tr("sweep.stage.starting_service")
	case core.SweepStageWaitingReady:
		return tr("sweep.stage.waiting_ready")
	case core.SweepStageSmoke:
		return tr("sweep.stage.smoke")
	case core.SweepStageBenchmark:
		return tr("sweep.stage.benchmark")
	case core.SweepStageReporting:
		return tr("sweep.stage.reporting")
	case core.SweepStageTiebreakWashout:
		return tr("sweep.stage.tiebreak_washout")
	case core.SweepStageTiebreakABBA:
		return tr("sweep.stage.tiebreak_abba")
	default:
		return ""
	}
}

func sweepItemLiveProgressFor(it swpIt, lp core.SweepLiveProgress) *core.SweepItemLiveProgress {
	if it.LiveProgress != nil {
		return it.LiveProgress
	}
	if lp.ActiveItem != nil && lp.ActiveItem.ItemIndex == it.Index {
		return lp.ActiveItem
	}
	return nil
}

func (v *viewState) sweepLiveProgressFor(rec swpRec, liveTask *swpRT) core.SweepLiveProgress {
	var lp core.SweepLiveProgress
	if v != nil && v.service != nil {
		lp = v.service.SweepProgressForRecord(rec)
	} else {
		var detail *core.RunTaskDetail
		if liveTask != nil {
			detail = &core.RunTaskDetail{Task: *liveTask, Progress: v.activeTaskProgress(*liveTask)}
		}
		lp = core.BuildSweepLiveProgress(rec, detail, time.Now())
	}

	if lp.ActiveItem == nil || (lp.ActiveItem.TotalCases == nil && lp.ActiveItem.EstimatedRemainingMS == nil) {
		for _, it := range rec.Items {
			if it.Status == core.SweepItemRunning && it.LiveProgress != nil {
				cp := *it.LiveProgress
				lp.ActiveItem = &cp
				if cp.TotalCases != nil && *cp.TotalCases > 0 && lp.TotalItems > 0 {
					frac := max(0.0, min(1.0, float64(cp.CompletedCases)/float64(*cp.TotalCases)))
					lp.OverallFraction = max(0.0, min(1.0, (float64(lp.FinishedItems)+frac)/float64(lp.TotalItems)))
				}
				if lp.EstimatedRemainingMS == nil && cp.EstimatedRemainingMS != nil {
					rem := *cp.EstimatedRemainingMS
					lp.EstimatedRemainingMS = &rem
				}
				break
			}
		}
	}
	return lp
}

func (v *viewState) swpListRowWithTask(rec swpRec, liveTask *swpRT) {
	c, loc := safeCurrentContext(), uiLang()
	_, _, in, rel := swpTok()
	done, failed, excluded, skipped, _ := sweepProgressCounts(rec)
	total, finished, title := len(rec.Items), done+failed+excluded+skipped, sweepRecordTitleFor(rec)
	liveProg := v.sweepLiveProgressFor(rec, liveTask)
	single, multi := v.sweepRecordEngineInfo(rec)
	etaSuffix := pick(rec.State == core.SweepStateRunning && liveProg.EstimatedRemainingMS != nil, " · "+trf("sweep.live.eta", "duration", formatCompactDurationMS(swpPtr(liveProg.EstimatedRemainingMS))), "")
	sub, subSig := trf("sweep.list.subtitle", "done", done, "total", total, "elapsed", swpElapsedTextFor(loc, rec, func() time.Time { return pick(!v.currentClock().IsZero(), v.currentClock(), time.Now()) }))+etaSuffix, (*ui.Signal[string])(nil)
	if rec.State == core.SweepStateRunning {
		subSig, _ = liveElapsedSignal(c, rec.CreatedAt, func(d time.Duration) string {
			return l10n.Tf(loc, "sweep.list.subtitle", "done", done, "total", total, "elapsed", formatDurationFor(loc, d)) + etaSuffix
		}, nil)
		swpSet(&sub, subSig != nil, swpMap(subSig, (*ui.Signal[string]).Peek))
	}
	tabL, stL, stK, cL, cDis := tr("sweep.tab"), sweepStateLabelFor(rec.State), sweepStateKind(rec.State), tr("sweep.action.continue"), v.busy || v.activeSweepID() != ""
	onCont, onOpen := v.withNotify(func() { v.continueSweep(rec.ID, false) }), v.withNotify(func() { v.openSweepInOptimize(rec.ID) })
	isRun := rec.State == core.SweepStateRunning
	t1, t2, t3 := swpFn(!multi && single != "", func() { computeBackendBadge(v.engineComputeBackendByName(single)) }), func() { smBadge(tabL, swpSN, badgeOutline) }, func() {
		inlineBadge(stL, stK, badgeOptions{Size: design.SizeSM, Style: pick(isRun, badgeDot, badgeSoft), Live: isRun})
	}
	t4 := swpFn(rec.State == core.SweepStateInterrupted && !v.sweepContinueBlocked(rec), func() { outlineIconButton(remixicon.Play, cL).Disabled(cDis).OnClick(onCont) })
	baseO := listRowOptions{Title: title, Subtitle: sub, SubtitleSignal: subSig, MiddleTruncate: true, Trailing: swpDo(t1, t2, t3, t4), OnClick: onOpen}
	frac := pick(liveProg.OverallFraction > 0, liveProg.OverallFraction, pick(total > 0, float64(finished)/float64(max(1, total)), 0.0))
	pF := func() { progressBar(frac, title).Style(s.Height(4)) }
	pBar := swpFn(total > 0, func() { swpBox(pF, swpWFill, s.PaddingX(in.NestedX), s.PaddingBottom(in.ControlY)) })
	compactListRowCard("bench-sweep-"+rec.ID, func(rad float32) listRowOptions {
		baseO.Leading = func() { v.renderSweepRecordIcon(rec, 32, 16, rad) }
		return baseO
	}, func(r float32) {
		swpRev("bench-sweep-live-"+rec.ID, rec.State == core.SweepStateRunning, swpDo(pBar, func() { v.swpActiveTrialStrip(rec, liveTask, design.ConcentricRadius(r, rel.Atomic)) }))
	})
}

func (v *viewState) swpActiveTrialStrip(rec swpRec, liveTask *swpRT, rad float32) {
	t, clr, in, rel := swpTok()
	liveProg := v.sweepLiveProgressFor(rec, liveTask)
	tid := swpMap(liveTask, func(tk *swpRT) string { return swpTrim(tk.TaskId) })
	idx := swpIdx(rec.Items, func(it swpIt) bool { return tid != "" && (swpTrim(it.TaskID) == tid || swpTrim(it.SmokeTaskID) == tid) })
	swpSet(&idx, idx < 0, swpIdx(rec.Items, func(it swpIt) bool { return it.Status == core.SweepItemRunning }))
	var eff swpRT
	sub, progV, backend, excl, stLbl, stKind, subSig := tr("common.task.prep.starting_engine"), -1.0, "", "", "", swpSA, (*ui.Signal[string])(nil)
	if liveTask != nil {
		eff = v.effectiveLiveTask(v.enrichTaskForDisplay(*liveTask))
		subSig, sub = v.benchmarkLiveProgressSignal(eff)
		if p := v.activeTaskProgress(eff); p != nil && p.Total != nil && *p.Total > 0 && (p.Done > 0 || p.CurrentCaseId != nil) {
			progV = progressValue(p.Done, p.Total)
		}
		backend, excl, stLbl, stKind = eff.Backend, eff.Exclusivity, taskLabelFor(uiLang(), eff), runTaskStateKind(eff)
	}
	it := swpIf(idx >= 0, func() swpIt { return rec.Items[idx] })
	itemLP := swpIf(idx >= 0, func() *core.SweepItemLiveProgress { return sweepItemLiveProgressFor(it, liveProg) })
	if itemLP != nil {
		stageLbl := sweepStageLabel(itemLP.Stage)
		if itemLP.TotalCases != nil && *itemLP.TotalCases > 0 {
			progV = max(0.0, min(1.0, float64(itemLP.CompletedCases)/float64(*itemLP.TotalCases)))
			if stageLbl != "" {
				stLbl = trf("sweep.live.stage_cases", "stage", stageLbl, "done", itemLP.CompletedCases, "total", *itemLP.TotalCases)
			}
		} else if stageLbl != "" && stLbl == "" {
			stLbl = stageLbl
		}
		if subSig == nil {
			var parts []string
			if stageLbl != "" && (itemLP.TotalCases == nil || *itemLP.TotalCases <= 0) {
				parts = append(parts, stageLbl)
			}
			if itemLP.TotalCases != nil && *itemLP.TotalCases > 0 {
				parts = append(parts, trf("sweep.live.stage_cases", "stage", cmp.Or(stageLbl, tr("sweep.stage.benchmark")), "done", itemLP.CompletedCases, "total", *itemLP.TotalCases))
			}
			if itemLP.ElapsedMS > 0 {
				parts = append(parts, trf("sweep.live.elapsed", "duration", formatCompactDurationMS(itemLP.ElapsedMS)))
			}
			if itemLP.EstimatedRemainingMS != nil {
				parts = append(parts, trf("sweep.live.eta", "duration", formatCompactDurationMS(*itemLP.EstimatedRemainingMS)))
			}
			if len(parts) > 0 {
				sub = strings.Join(parts, " · ")
			}
		}
	}
	pSum := swpIf(idx >= 0 && len(it.Values) > 0, func() string { return sweepItemParamSummary(rec, it) })
	mdl, eng, fam := cmp.Or(swpTrim(eff.ModelName), pick(idx >= 0, swpTrim(it.Request.Model), pick(!rec.IsCombo(), swpTrim(rec.Base.Model), ""))), cmp.Or(swpTrim(eff.EngineName), pick(idx >= 0, swpTrim(it.Request.Engine), pick(!rec.IsCombo(), swpTrim(rec.Base.Engine), ""))), cmp.Or(swpTrim(eff.EngineFamily), it.Family, rec.Family)
	heading := trf("sweep.list.current_trial", "item", cmp.Or(joinNonEmptyParts(mdl, pick(rec.IsCombo() || mdl == "", eng, ""), pSum), emptyText(eff.Bundle), rec.Bundle, core.SweepBundle))
	emitIf(backend == "" && eng != "" && !v.remoteView(), func() { backend = v.engineComputeBackendByName(eng) })
	cardDivider()
	swpBox(func() {
		selF, opF := func() { v.selectTask(liveTask.TaskId) }, func() { v.openSweepInOptimize(rec.ID) }
		strip := cardInsetWell(ui.Column().Key("bench-sweep-trial-"+rec.ID).Style(fillMin0, s.Gap(rel.Atomic), s.Padding(in.NestedY, in.NestedX))).Style(s.Radius(rad), s.Hover(s.Background(clr.SurfaceHover))).Label(heading).Role(ui.RoleButton).Focusable().OnClick(v.withNotify(func() { swpElse(liveTask != nil, selF, opF) }))
		var headEl, subEl ui.Element
		mw, stW, bH, iR, posT, capSz, fgP := s.MinWidth(pick(compactForWidth(containerWidth(strip, 0), 560), float32(180), float32(140))), s.MinWidth(taskStatusBadgeMinWidth()), s.MinHeight(badgeRowMinHeight()), design.ConcentricRadius(rad, rel.Atomic), siblingPositionTransition(), t.Type.Caption, clr.FgPrimary
		sub1, sub2 := swpFn(subSig != nil, func() { subEl = captionNumSignal(subSig).Style(swp1LMin0) }), swpFn(subSig == nil && sub != "", func() { subEl = captionNum(sub).Style(swp1LMin0) })
		h1, h2 := func() { headEl = swpTxt(heading, capSz, s.Bold, fgP, true, swp1LMin0).TruncateMiddle() }, func() { swpBox(swpDo(sub1, sub2), swpWFill, s.MinHeight(captionLineHeight())) }
		headCol, stSt := func() { swpCol("", swpDo(h1, h2), s.Grow(1), mw, s.Gap(rel.Atomic)) }, s.Of(stW, bH, swpNoShr, s.Align(s.End), s.Justify(s.Center), posT)
		trialLive := rec.State == core.SweepStateRunning && liveTask != nil && !terminal(eff.State) && !eff.Queued && eff.State != "queued"
		beF, stF := func() { computeBackendBadge(backend) }, swpFn(stLbl != "", func() {
			inlineBadge(stLbl, stKind, badgeOptions{Size: design.SizeSM, Style: pick(trialLive, badgeDot, badgeSoft), Live: trialLive}).Style(stW)
		})
		bIn := swpDo(swpFn(core.ComputeBackendLabel(backend) != "", func() { swpKBox("sweep-trial-backend-"+rec.ID, beF, swpNoShr, posT) }), func() { collapseExclusivityBadge("sweep-trial-excl-"+rec.ID, excl) }, func() { swpKBox("sweep-trial-status-"+rec.ID, stF, stSt) })
		wIn := swpDo(headCol, func() { hWrapCenter(rel.Atomic, bIn).Style(swpMax100) })
		icF, wrF := func() { engineIconBox(v.engineIconHint(cmp.Or(eng, fam)), 24, iR) }, func() { hWrapCenter(rel.Tight, wIn).Style(swpGrow0) }
		strip.Children(swpDo(func() { hCenter(rel.Tight, swpDo(icF, wrF)).Style(fillMin0) }, func() { progressBar(progV, heading).Style(s.Height(4)) }))
		var tips []string
		appendTruncatedTip(&tips, headEl, heading, capSz, 700)
		emitIf(sub != "", func() { appendTruncatedTip(&tips, subEl, sub, capSz, 400) })
		swpTip(strip, strings.Join(tips, "\n"))
	}, swpWFill, s.Padding(in.ControlY, in.NestedX))
}

func (v *viewState) renderRunningSweeps(items *design.StaggerList, tasks []core.RunTask, lookup sweepRunLookup) (bool, map[string]bool) {
	activeID, found, listed, absorbed, liveBy := v.activeSweepID(), false, false, map[string]bool{}, map[string]*swpRT{}
	for i := range tasks {
		if tk := tasks[i]; !terminal(tk.State) && !tk.Queued && tk.State != "queued" {
			sid := lookup.sweepIDForTask(tk)
			emitIf(sid != "" && liveBy[sid] == nil, func() { liveBy[sid] = &tk })
		}
	}
	for _, rec := range v.sweeps {
		if rec.State == core.SweepStateRunning && v.sweepOnActiveNode(rec) {
			live := liveBy[rec.ID]
			found, listed = true, listed || rec.ID == activeID
			emitIf(live != nil, func() { absorbed[live.TaskId] = true })
			items.Item("sweep-"+rec.ID, func() { v.swpListRowWithTask(rec, live) })
		}
	}
	if activeID != "" && !listed && !v.remoteView() {
		found = true
		pL, cL, dis, onC := tr("sweep.state.preparing"), tr("sweep.action.cancel"), v.sweepResultUI().cancellingID == activeID, v.withNotify(func() { v.cancelSweep(activeID) })
		b1, b2 := func() { inlineBadge(pL, swpSA, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true}) }, func() { outlineIconButton(remixicon.Square, cL).Disabled(dis).OnClick(onC) }
		o := listRowOptions{Title: tr("sweep.tab"), Subtitle: pL, Trailing: func() { hCenter(design.TokensOf().Space.Rel.Atomic, swpDo(b1, b2)) }}
		opt := func(rad float32) listRowOptions {
			o.Leading = func() { engineIconBox(v.engineIconHint(v.engine), 32, rad) }
			return o
		}
		items.Item("sweep-prep-"+activeID, func() { compactListRowCard("bench-sweep-prep-"+activeID, opt, nil) })
	}
	return found, absorbed
}
