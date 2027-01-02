package pages

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (v *viewState) sweepCaseLiveElapsedText(rowKey string, itemLP *core.SweepItemLiveProgress) (*ui.Signal[string], string) {
	if itemLP == nil {
		return nil, ""
	}
	if itemLP.CurrentCaseStartedAt != nil && strings.TrimSpace(*itemLP.CurrentCaseStartedAt) != "" {
		return v.caseLiveElapsedText(itemLP.CurrentCaseStartedAt, itemLP.CurrentCaseElapsedMS, true)
	}
	if itemLP.CurrentCaseElapsedMS == nil {
		return nil, ""
	}
	type sweepCaseAnchorKey struct {
		rowKey string
		caseID string
	}
	nowAt := time.Now()
	if c := safeCurrentContext(); c != nil {
		if cn := c.Now(); !cn.IsZero() {
			nowAt = cn
		}
	}
	anchor := pageStateOr(sweepCaseAnchorKey{rowKey: rowKey, caseID: itemLP.CurrentCaseID}, func() string {
		ms := max(int64(0), *itemLP.CurrentCaseElapsedMS)
		return nowAt.Add(-time.Duration(ms) * time.Millisecond).UTC().Format(time.RFC3339Nano)
	})
	return v.caseLiveElapsedText(anchor, itemLP.CurrentCaseElapsedMS, true)
}

func (v *viewState) renderSweepItemLiveProgressRow(key string, rec swpRec, it swpIt, itemLP *core.SweepItemLiveProgress) {
	if itemLP == nil {
		return
	}
	_, clr, in, rel := swpTok()
	stageLbl := cmp.Or(sweepStageLabel(itemLP.Stage), tr("sweep.item.status.running"))
	stageText := stageLbl
	frac := -1.0
	if itemLP.TotalCases != nil && *itemLP.TotalCases > 0 {
		frac = max(0.0, min(1.0, float64(itemLP.CompletedCases)/float64(*itemLP.TotalCases)))
		stageText = trf("sweep.live.stage_cases", "stage", stageLbl, "done", itemLP.CompletedCases, "total", *itemLP.TotalCases)
	}
	target := joinNonEmptyParts(it.Request.Model, it.Request.Engine, pick(len(it.Values) > 0, sweepItemParamSummary(rec, it), ""))
	title := trf("sweep.live.active_trial_title", "index", it.Index+1, "target", cmp.Or(target, rec.Bundle))
	skipTaskID := cmp.Or(
		strings.TrimSpace(itemLP.TaskID),
		strings.TrimSpace(pick(itemLP.Stage == core.SweepStageSmoke, it.SmokeTaskID, it.TaskID)),
		strings.TrimSpace(it.TaskID),
		strings.TrimSpace(itemLP.RunID),
		strings.TrimSpace(it.RunID),
	)
	canSkip := itemLP.CanSkipCurrentCase && skipTaskID != "" && (rec.NodeID == "" || rec.NodeID == core.LocalNodeID)
	curSig, curTxt := v.sweepCaseLiveElapsedText(key, itemLP)
	sunkenColumn(in.NestedY, in.NestedX, rel.Atomic, func() {
		hWrapCenter(rel.Tight, func() {
			capTxt(title, clr.FgPrimary, s.FontWeight(600), swpGrow1L).TruncateMiddle()
			inlineBadge(stageText, swpSA, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
			emitIf(itemLP.ElapsedMS > 0, func() {
				smBadge(trf("sweep.live.elapsed", "duration", formatCompactDurationMS(itemLP.ElapsedMS)), swpSN, badgeOutline)
			})
			emitIf(itemLP.EstimatedRemainingMS != nil, func() {
				smBadge(trf("sweep.live.eta", "duration", formatCompactDurationMS(*itemLP.EstimatedRemainingMS)), swpSI, badgeSoft)
			})
		}).Style(fillMin0)
		progressBar(frac, title).Style(s.Height(4))
		emitIf(itemLP.CurrentCaseID != "" || canSkip, func() {
			hWrapCenter(rel.Tight, func() {
				emitIf(itemLP.CurrentCaseID != "", func() {
					capTxt(trf("detail.current_case", "case_id", itemLP.CurrentCaseID), clr.FgSecondary, s.FontFeatures("tnum"), swp1LMin0).TruncateMiddle()
				})
				emitIf(curSig != nil || curTxt != "", func() {
					emitIf(itemLP.CurrentCaseID != "", func() { tertiaryCaption("·").Style(swp1L) })
					if curSig != nil {
						captionNumSignal(curSig).Style(swp1L, s.FontWeight(600), s.TextColor(clr.FgSecondary))
					} else {
						capTxt(curTxt, clr.FgSecondary, s.FontWeight(600), s.FontFeatures("tnum"), swp1L)
					}
				})
				emitIf(canSkip, func() {
					ui.Spacer()
					sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconTrailing, remixicon.ArrowRight, tr("detail.action.skip_case")).
						Key(key + "-skip-case-btn").
						OnClick(v.withNotify(func() { v.skipCurrentCase(skipTaskID, itemLP.CurrentCaseID) }))
				})
			}).Style(fillMin0)
		})
	}).Key(key)
}

func formatSweepDeltaMemoryBytes(delta float64) (string, design.StateKind) {
	abs := math.Abs(delta)
	sign := pick(delta > 0, "+", "-")
	kind := pick(delta < -10*(1<<20), swpSS, pick(delta > 10*(1<<20), swpSW, swpSN))
	if abs >= float64(1<<30) {
		return swpFmt("%s%.2f GiB", sign, abs/float64(1<<30)), kind
	}
	return swpFmt("%s%.0f MiB", sign, abs/float64(1<<20)), kind
}

func sweepNoiseExplanationText(exp core.SweepRecommendationExplanation) string {
	if exp.ReasonCode != core.SweepReasonTieWithinNoise {
		return ""
	}
	switch exp.TieBreaker {
	case core.SweepTieBreakerLargerContext:
		if exp.WinnerContext != nil && *exp.WinnerContext > 0 {
			return trf("sweep.recommend.noise_note_larger_context", "ctx", formatContextTokens(*exp.WinnerContext))
		}
	case core.SweepTieBreakerHigherSpeed:
		return tr("sweep.recommend.noise_note_higher_speed")
	case core.SweepTieBreakerLowerMemory:
		return tr("sweep.recommend.noise_note_lower_memory")
	}
	return tr("sweep.recommend.noise_note")
}

func sweepLiveProgressLabel(rec swpRec, finished, total, active int, liveProg core.SweepLiveProgress) string {
	dispFinished, dispTotal, dispRemaining := finished, total, active
	if tb := rec.Tiebreak; tb != nil && tb.State == core.SweepTiebreakRunning && tb.TotalBlocks > 0 {
		dispFinished = finished + tb.CompletedBlocks
		dispTotal = total + tb.TotalBlocks
		dispRemaining = liveProg.RemainingItems
	}
	return trf("sweep.result.progress", "finished", dispFinished, "total", dispTotal, "remaining", dispRemaining)
}

func (v *viewState) renderSweepActiveLiveProgressRows(rec swpRec, liveProg core.SweepLiveProgress) {
	rendered := false
	for _, it := range rec.Items {
		if it.Status == core.SweepItemRunning {
			if itemLP := sweepItemLiveProgressFor(it, liveProg); itemLP != nil {
				v.renderSweepItemLiveProgressRow(swpFmt("sweep-intra-live-%s-%d", rec.ID, it.Index), rec, it, itemLP)
				rendered = true
			}
		}
	}
	if !rendered && liveProg.ActiveItem != nil {
		if it, ok := rec.ItemByIndex(liveProg.ActiveItem.ItemIndex); ok {
			v.renderSweepItemLiveProgressRow(swpFmt("sweep-tiebreak-live-%s-%d", rec.ID, it.Index), rec, it, liveProg.ActiveItem)
		}
	}
}

func sweepTiebreakSummaryParts(tb *core.SweepTiebreakABBA) (badgeText string, badgeKind design.StateKind, washoutText string, washoutKind design.StateKind, note string) {
	if tb == nil || tb.State != core.SweepTiebreakDone || tb.Result == nil {
		return "", swpSN, "", swpSN, ""
	}
	res := tb.Result
	aNum, bNum := tb.ItemAIndex+1, tb.ItemBIndex+1
	if w := res.ABBA.Washout; w != nil {
		switch w.Status {
		case tuning.WashoutStatusSettled:
			washoutText, washoutKind = tr("sweep.recommend.tiebreak.washout_settled"), swpSS
		case tuning.WashoutStatusFixedCooldown:
			washoutText, washoutKind = tr("sweep.recommend.tiebreak.washout_fixed"), swpSN
		default:
			washoutText, washoutKind = tr("sweep.recommend.tiebreak.washout_unsettled"), swpSW
		}
	}
	switch {
	case res.Status == tuning.TiebreakStatusConfirmed:
		winNum := pick(res.WinnerSide == "b", bNum, aNum)
		badgeText, badgeKind = tr("sweep.recommend.tiebreak.confirmed_badge"), swpSS
		key := pick(res.Flipped, "sweep.recommend.tiebreak.summary_flipped", "sweep.recommend.tiebreak.summary_confirmed")
		note = trf(key, "a", aNum, "b", bNum, "winner", winNum)
	case res.Status == tuning.TiebreakStatusBlocked:
		badgeText, badgeKind = tr("sweep.recommend.tiebreak.blocked_badge"), swpSD
		note = trf("sweep.recommend.tiebreak.summary_leaning", "a", aNum, "b", bNum)
	default:
		badgeText, badgeKind = tr("sweep.recommend.tiebreak.leaning_badge"), swpSW
		switch {
		case slices.Contains(res.Reasons, "thermal_carryover") || slices.Contains(res.Reasons, "thermal_throttled") || slices.Contains(res.Reasons, "freq_below_baseline"):
			note = trf("sweep.recommend.tiebreak.summary_leaning_thermal", "a", aNum, "b", bNum)
		case slices.Contains(res.Reasons, "baseline_drift"):
			note = trf("sweep.recommend.tiebreak.summary_leaning_drift", "a", aNum, "b", bNum)
		default:
			note = trf("sweep.recommend.tiebreak.summary_leaning", "a", aNum, "b", bNum)
		}
	}
	return badgeText, badgeKind, washoutText, washoutKind, note
}

func renderSweepWhiteBoxDeltas(exp core.SweepRecommendationExplanation) {
	_, clr, in, rel := swpTok()
	hasRunner := exp.RunnerUpIndex != nil
	noiseText := sweepNoiseExplanationText(exp)
	tbBadge, tbKind, woBadge, woKind, tbNote := sweepTiebreakSummaryParts(exp.Tiebreak)
	if !hasRunner && noiseText == "" && tbBadge == "" {
		return
	}
	sunkenColumn(in.NestedY, in.NestedX, rel.Atomic, func() {
		emitIf(hasRunner, func() {
			hWrapCenter(rel.Tight, func() {
				capTxt(trf("sweep.recommend.vs_runner_up", "index", *exp.RunnerUpIndex+1), clr.FgSecondary, s.FontWeight(600), swp1L)
				if exp.QualityDelta != nil {
					qd := *exp.QualityDelta
					if qd == 0 {
						smBadge(tr("sweep.recommend.delta.quality_tied"), swpSN, badgeOutline)
					} else {
						sign := pick(qd > 0, "+", "")
						qCases := trf("sweep.recommend.delta.quality_cases", "delta", swpFmt("%s%d", sign, qd))
						smBadge(trf("sweep.recommend.delta.quality", "delta", qCases), pick(qd > 0, swpSS, swpSW), badgeSoft)
					}
				}
				if exp.SpeedDeltaPct != nil {
					sp := *exp.SpeedDeltaPct
					sign := pick(sp > 0, "+", "")
					spKind := pick(sp > 1.0, swpSS, pick(sp < -1.0, swpSW, swpSN))
					smBadge(trf("sweep.recommend.delta.speed", "delta", swpFmt("%s%.1f", sign, sp)), spKind, badgeSoft)
				}
				if exp.MemoryDeltaBytes != nil && math.Abs(*exp.MemoryDeltaBytes) >= float64(1<<20) {
					memTxt, memKind := formatSweepDeltaMemoryBytes(*exp.MemoryDeltaBytes)
					smBadge(trf("sweep.recommend.delta.memory", "delta", memTxt), memKind, badgeSoft)
				}
				if exp.ContextDelta != nil && *exp.ContextDelta != 0 {
					cd := *exp.ContextDelta
					sign := pick(cd > 0, "+", "-")
					absCtx := pick(cd > 0, cd, -cd)
					smBadge(trf("sweep.recommend.delta.context", "delta", sign+formatContextTokens(absCtx)), pick(cd > 0, swpSI, swpSN), badgeOutline)
				}
			}).Style(fillMin0)
		})
		emitIf(tbBadge != "", func() {
			hWrapCenter(rel.Tight, func() {
				smBadge(tbBadge, tbKind, badgeSoft)
				emitIf(woBadge != "", func() { smBadge(woBadge, woKind, badgeOutline) })
				emitIf(tbNote != "", func() { capTxt(tbNote, clr.FgPrimary, s.Pretty(true)) })
			}).Style(fillMin0).Key("sweep-tiebreak-summary")
		})
		emitIf(noiseText != "", func() {
			capTxt(noiseText, clr.FgPrimary, s.Pretty(true)).Key("sweep-noise-explanation")
		})
	}).Key("sweep-whitebox-deltas")
}

func (v *viewState) swpRecommendation(rec swpRec) {
	if !rec.CanRecommend() {
		return
	}
	if rc := rec.Recommendation; rc != nil {
		t, clr, in, rel := swpTok()
		r, capSz, shSz := v.sweepResultUI(), t.Type.Caption, t.Type.ShellLabel
		if r.pref == "" {
			r.pref = core.SweepPrefRecommended
		}
		pref := core.ParseSweepRankPreference(string(r.pref))
		prefRank := rec.RankWithPreference(pref)
		if rc.Index == nil || prefRank.Explanation.WinnerIndex == nil {
			warnFg, actFg, nearT, rowSt := design.StateScale(swpSW).Fg, design.StateScale(swpSA).Fg, tr("sweep.recommend.nearest"), s.Of(swpWFill, s.Align(s.Center), s.Gap(rel.Tight), s.Padding(in.NestedY, in.NestedX), s.Radius(t.Radius.Control))
			near := swpFn(len(rc.Nearest) > 0, swpDo(func() { secondaryCaption(nearT) }, func() {
				vStack(rel.Atomic, func() {
					for _, idx := range rc.Nearest {
						if it, ok := rec.ItemByIndex(idx); ok {
							tbl := pick(rec.IsCombo() && it.Round != 1, &r.table2, &r.table)
							sel, meta, spTxt, pass, mdl := tbl.selectedKey != nil && tbl.selectedKey == it.Index, joinNonEmptyParts(it.Request.Engine, pick(len(it.Values) > 0, sweepItemParamSummary(rec, it), "")), formatSweepSpeed(it.Metrics, core.SweepDisplayMetric(rec)), summarizeSweepPassRate(it.Metrics), it.Request.Model
							row, mEl, xEl := ui.ButtonBase().Key(swpFmt("sweep-nearest-%d", it.Index)).Label(swpFmt("#%d · %s · %s · %s", it.Index+1, mdl, meta, spTxt)).AccessSelected(sel).Style(rowSt).OnClick(v.withNotify(func() { v.swpFocusItem(rec, it, false) })), ui.Element{}, ui.Element{}
							applySweepSelectableStyle(row, sel, clr.BorderStrong, clr.BorderSubtle)
							mFg, nIdx := pick(sel, actFg, clr.FgPrimary), swpFmt("#%d", it.Index+1)
							c1, c2 := func() { smBadge(nIdx, pick(sel, swpSA, swpSN), badgeOutline) }, func() { modelIconBox(v.modelIconHint(mdl), 20, t.Radius.SM) }
							m1, m2 := func() { mEl = swpTxt(mdl, capSz, 600, mFg, false, swp1LMin0, s.Shrink(1)).TruncateMiddle() }, func() { xEl = captionNum("· " + meta).Style(swpGrow1L).TruncateMiddle() }
							c3, c4, c5 := func() { hCenter(rel.Tight, swpDo(m1, m2)).Style(swpGrow0) }, swpFn(pass.hasValue, func() { captionNum(pass.primary).Style(swpFix1L) }), func() { swpTxt(spTxt, capSz, s.Bold, warnFg, true, swpFix1L) }
							row.Children(swpDo(c1, c2, c3, c4, c5))
							swpTip(row, pick(isElementTextTruncated(mEl, mdl, mdl, capSz, 600) || isElementTextTruncated(xEl, "· "+meta, "· "+meta, capSz, 400), mdl+" · "+meta, ""))
						}
					}
				})
			}))
			noticeBanner(noticeBannerOptions{Kind: swpSW, Size: bannerCompact, Title: tr("sweep.recommend.none_title"), Message: trf("sweep.recommend.none_message", "tps", reportDecimal(rec.SpeedFloorTPS)), Details: near})
		} else if it, ok := rec.ItemByIndex(*prefRank.Explanation.WinnerIndex); ok {
			okSc := design.StateScale(swpSS)
			cardEl := design.ApplyMaterial(ui.Column().Key("sweep-recommend-card").Style(fillMin0, s.Gap(rel.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard)
			reasonCode := cmp.Or(prefRank.Explanation.ReasonCode, rc.Reason)
			if pref == core.SweepPrefRecommended && rc.Reason != "" {
				reasonCode = rc.Reason
			}
			rT := tr(pick(pref == core.SweepPrefRecommended, "sweep.recommend.title", "sweep.pref."+string(pref)))
			rR, mdl, ctSz, tt := tr("sweep.recommend.reason."+reasonCode), it.Request.Model, t.Type.CardTitle, tipTrunc
			rBs := []swpBadgeSpec{{true, swpFmt("#%d", it.Index+1), swpSS, badgeOutline}, {it.Lossy || (pref == core.SweepPrefRecommended && rc.Lossy), tr("sweep.result.lossy"), swpSW, badgeSoft}, {it.NoiseStatus == tuning.NoiseNoisy, tr("sweep.result.noise_noisy"), swpSW, badgeSoft}}
			cRep, cSav, cRun := v.withNotify(func() { swpOpenRep(v, rec.ID, it.ReportPath) }), v.withNotify(func() { v.swpFocusItem(rec, it, true) }), v.withNotify(func() { v.openServiceParamsFromSweepItem(rec, it) })
			pT, l1, l2, l3 := labeledActionPrimary, tr("common.action.view_report"), tr("sweep.action.save_preset"), tr("common.action.run_with_config")
			a1, a2, a3 := swpFn(it.ReportPath != "", func() { leadingIconButton(design.ButtonGhost, remixicon.Eye, l1).OnClick(cRep) }), func() { leadingIconButton(design.ButtonOutline, remixicon.FolderPlus, l2).OnClick(cSav) }, func() { tactileLabeledButton(pT, remixicon.Play, l3).OnClick(cRun) }
			prefOpts := []design.NativeSelectOption[core.SweepRankPreference]{
				{Value: core.SweepPrefRecommended, Label: tr("sweep.pref.recommended")},
				{Value: core.SweepPrefFastest, Label: tr("sweep.pref.fastest")},
				{Value: core.SweepPrefLowestMemory, Label: tr("sweep.pref.lowest_memory")},
				{Value: core.SweepPrefLargestContext, Label: tr("sweep.pref.largest_context")},
			}
			prefBar := func() {
				hWrapCenter(rel.Tight, func() {
					capTxt(tr("sweep.pref.label"), clr.FgSecondary, s.FontWeight(600), swp1L)
					segmentedControl(tr("sweep.pref.label"), &r.pref, prefOpts).Key("sweep-pref-switcher")
				}).Style(fillMin0)
			}
			hLIn, hRIn := swpDo(func() { smBadge(rT, swpSS, badgeSoft) }, func() { swpBadges(rBs...) }, func() { secondaryCaption(rR) }), swpDo(a1, a2, a3)
			hLR := swpDo(func() { hWrapCenter(rel.Tight, hLIn).Style(s.Grow(1), s.MinWidth(200)) }, func() {
				design.TooltipGroup(ui.Row().Style(swpMax100, s.Wrap(true), s.Align(s.Center), s.Gap(rel.Tight)), hRIn)
			})
			hdrRow := func() { hWrap(rel.Tight, hLR) }
			pass, metric := summarizeSweepPassRate(it.Metrics), core.SweepDisplayMetric(rec)
			spVal, memVal, flips, flClr, flrT, cntS := formatSweepSpeed(it.Metrics, metric), formatSweepPeakMemory(it.Metrics), formatSweepPairedFlips(it.PairedFlips), sweepPairedFlipsColor(it.PairedFlips), trf("sweep.result.floor", "tps", reportDecimal(rec.SpeedFloorTPS)), pick(pass.counts != "", "("+pass.counts+")", "")
			body := func() {
				vStack(rel.Group, func() {
					renderSweepWhiteBoxDeltas(prefRank.Explanation)
					m1 := func() { tt(swpTxt(mdl, ctSz, 600, clr.FgPrimary, false, swp1L).TruncateMiddle(), mdl, ctSz, true) }
					pIn := swpDo(func() { v.enginePill(it.Request.Engine) }, func() { renderSweepParamChipsOn(rec, it, false, false) })
					fillRow(rel.Group, swpDo(func() { modelIconBox(v.modelIconHint(mdl), 36, t.Radius.Control) }, func() { vGrow(rel.Atomic, swpDo(m1, func() { hWrap(rel.Tight, pIn) })) }))
					host := ui.Box().Style(fillMin0)
					hostW := containerWidth(host, 0)
					stacked := compactForWidth(hostW, 540)
					mSz, cSt := fitMetricScale([]string{pass.primary, spVal, memVal}, t.Type.Metric, 700, max(float32(110), pick(stacked, hostW-32, (hostW-2)/3-32))), s.Of(swpMin0, s.Gap(rel.Atomic), s.Padding(in.NestedY, 0), pick(stacked, swpWFill, s.Of(s.Grow(1), s.Basis(0))))
					tip := func(x string, sz float32, w int, fg s.Color, sel bool) {
						emitIf(x != "", func() { el := truncText(x, sz, w, fg, true); emitIf(sel, func() { el.Selectable() }) })
					}
					cell := func(lbl string, fn func()) {
						swpCol("", swpDo(func() { tip(lbl, shSz, 400, clr.FgTertiary, false) }, fn), cSt)
					}
					c2, c3, c4 := func() { tip(pass.primary, mSz, 600, pick(pass.hasValue, clr.FgPrimary, clr.FgTertiary), true) }, func() { tip(cntS, capSz, 400, clr.FgSecondary, true) }, func() { tip(flips, capSz, 400, flClr, true) }
					pRow, pSt := swpDo(c2, c3, c4), s.Of(fillMin0, s.Wrap(true), s.Align(s.Baseline), s.Gap(rel.Tight))
					passB := swpDo(func() { swpRow("", pRow, pSt) }, swpFn(pass.complete, func() { miniProgressBar(pass.ratio, pass.dot, 132) }))
					spB, memB := swpDo(func() { tip(spVal, mSz, 700, pick(spVal == "—", clr.FgTertiary, okSc.Fg), true) }, func() { tip(flrT, shSz, 400, clr.FgTertiary, false) }), func() { tip(memVal, mSz, 600, pick(memVal == "—", clr.FgTertiary, clr.FgPrimary), true) }
					prL, spL, pmL := tr("common.metric.pass_rate"), sweepSpeedTitleFor(metric), tr("sweep.table.col.peak_memory")
					wellEl := pick(stacked, func() ui.Element { return ui.Column().Style(fillMin0, s.Gap(rel.Group)) }, func() ui.Element { return ui.Row().Style(fillMin0, s.Align(s.Stretch), s.Gap(rel.Group)) })()
					cAll := swpDo(func() { cell(prL, passB) }, func() { cell(spL, spB) }, func() { cell(pmL, memB) })
					host.Children(func() { wellEl.Children(cAll) })
					v.swpCmdBar("sweep-recommend-cmd", rec.Hardware.OS, it.Command, &r.recommendCmdExpanded)
					v.renderSweepItemCommunityShare(rec, it)
				}).Style(swpMin0)
			}
			cardEl.Children(swpDo(prefBar, swpDiv, hdrRow, body))
		}
	}
}
