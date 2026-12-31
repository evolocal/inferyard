package pages

import (
	"maps"
	"math"
	"sort"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func cloneStrataOverlayUI(ov *tuning.StrataTuneOverlay) *tuning.StrataTuneOverlay {
	if ov == nil {
		return nil
	}
	cp := *ov
	if ov.GainPct != nil {
		v := *ov.GainPct
		cp.GainPct = &v
	}
	if ov.BaseDecodeTokS != nil {
		v := *ov.BaseDecodeTokS
		cp.BaseDecodeTokS = &v
	}
	if ov.ChosenDecodeTokS != nil {
		v := *ov.ChosenDecodeTokS
		cp.ChosenDecodeTokS = &v
	}
	cp.Args, cp.Env, cp.PerRequest = maps.Clone(ov.Args), maps.Clone(ov.Env), maps.Clone(ov.PerRequest)
	return &cp
}

func strataAnswerClassMeta(cls string) (string, design.StateKind) {
	switch strings.ToLower(strings.TrimSpace(cls)) {
	case "exact":
		return tr("sweep.strata.answer.exact"), swpSS
	case "placement":
		return tr("sweep.strata.answer.placement"), swpSW
	case "nonrepeatable":
		return tr("sweep.strata.answer.nonrepeatable"), swpSW
	case "quality":
		return tr("sweep.strata.answer.quality"), swpSD
	default:
		return "", swpSN
	}
}

func strataAnswerClassDesc(cls, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(cls)) {
	case "exact":
		return tr("sweep.strata.answer.desc.exact")
	case "placement":
		return tr("sweep.strata.answer.desc.placement")
	case "nonrepeatable":
		return tr("sweep.strata.answer.desc.nonrepeatable")
	case "quality":
		return tr("sweep.strata.answer.desc.quality")
	default:
		return strings.TrimSpace(fallback)
	}
}

func renderStrataAnswerClassBadge(cls string) {
	if lbl, kind := strataAnswerClassMeta(cls); lbl != "" {
		smBadge(lbl, kind, badgeSoft)
	}
}

func strataOverlayChips(ov *tuning.StrataTuneOverlay) []string {
	if ov == nil {
		return nil
	}
	var out []string
	if len(ov.Args) > 0 {
		keys := make([]string, 0, len(ov.Args))
		for k := range ov.Args {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			switch val := ov.Args[k].(type) {
			case nil:
				out = append(out, k+"=off")
			case bool:
				out = append(out, pick(val, k, k+"=false"))
			default:
				out = append(out, swpFmt("%s=%v", k, val))
			}
		}
	}
	if len(ov.Env) > 0 {
		keys := make([]string, 0, len(ov.Env))
		for k := range ov.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, k+"="+ov.Env[k])
		}
	}
	if len(ov.PerRequest) > 0 {
		keys := make([]string, 0, len(ov.PerRequest))
		for k := range ov.PerRequest {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			out = append(out, swpFmt("%s=%v", k, ov.PerRequest[k]))
		}
	}
	return out
}

func renderStrataOverlayChips(ov *tuning.StrataTuneOverlay) {
	renderStrataOverlayChipsOn(ov, false)
}

func renderStrataOverlayChipsOn(ov *tuning.StrataTuneOverlay, onSunken bool) {
	chips := strataOverlayChips(ov)
	if len(chips) == 0 {
		return
	}
	t, clr, in, rel := swpTok()
	sz, bg := t.Type.ShellLabel, pick(onSunken, clr.Surface, clr.Sunken)
	chipSt := s.Of(swpNoShr, swpMax100, swpMin0, s.Padding(in.MicroY, in.MicroX), s.Radius(t.Radius.SM), s.Background(bg), border1(clr.BorderSubtle))
	hWrap(rel.Atomic, func() {
		for _, ch := range chips {
			var el ui.Element
			swpBox(func() {
				el = swpTxt(ch, sz, 500, clr.FgPrimary, true, s.Font("monospace"), swp1LMin0).TruncateMiddle()
			}, chipSt).Label(ch)
			tipTrunc(el, ch, sz, false)
		}
	})
}

func (v *viewState) renderStrataAutoTuneProgressCard(job *core.StrataAutoTuneJob) {
	st := v.strataTuneState()
	t, _, in, rel := swpTok()
	actSc := design.StateScale(swpSA)
	isBench := job.State == core.StrataTuneStateBenchmarking
	engDisplay := autoTuneEngineDisplayName(v.autoTuneJobFamily(job, v.engine))
	title := pick(isBench, tr("sweep.strata.progress.benchmarking"), trf("sweep.strata.progress.title", "engine", engDisplay))
	frac := -1.0
	if !isBench && job.Progress.Step > 0 && job.Progress.TotalSteps > 0 {
		frac = min(1.0, float64(job.Progress.Step)/float64(job.Progress.TotalSteps))
	}
	cardEl := cardInsetWell(ui.Column().Key("strata-progress-card").Style(fillMin0, s.Gap(rel.Tight), s.Padding(in.NestedX, in.Surface)))
	cardEl.Children(func() {
		hWrap(rel.Tight, func() {
			if frac >= 0 {
				design.DotProgressMorph("strata-prog-dots-"+job.ID, dots.PatternProgressRing, frac, 18, actSc.Solid, title)
			} else {
				design.DotLoader(dots.PatternOrbit, 18, actSc.Solid, title)
			}
			swpTxt(title, t.Type.Section, 600, actSc.Fg, false, s.Grow(1), s.MinWidth(160))
			if !isBench && job.Progress.Step > 0 && job.Progress.TotalSteps > 0 {
				smBadge(trf("sweep.strata.progress.step", "step", job.Progress.Step, "total", job.Progress.TotalSteps), swpSA, badgeSoft)
			}
			if job.Progress.BestGainPct != nil && *job.Progress.BestGainPct > 0 {
				smBadge(trf("sweep.strata.progress.best_gain", "gain", swpFmt("+%.1f%%", *job.Progress.BestGainPct)), swpSS, badgeSoft)
			}
			outlineButton(tr("sweep.strata.action.cancel")).Key("strata-autotune-cancel").Disabled(st.cancelling).OnClick(v.withNotify(func() { v.cancelStrataAutoTune(job.ID) }))
		})
		detail := localizedAutoTuneProgressDetail(job.Progress)
		var etaText string
		if !isBench {
			if job.Progress.ETASeconds > 0 {
				rem := max(1, int(math.Ceil(job.Progress.ETASeconds/60.0)))
				etaText = trf("sweep.strata.progress.eta", "minutes", rem)
			} else if job.Plan != nil && job.Plan.EstimatedMinutes != nil && *job.Plan.EstimatedMinutes > 0 {
				rem := max(1, int(math.Ceil(*job.Plan.EstimatedMinutes-job.Progress.ElapsedSeconds/60.0)))
				etaText = trf("sweep.strata.progress.eta", "minutes", rem)
			}
		}
		if detail != "" || etaText != "" {
			hWrap(rel.Tight, func() {
				if detail != "" {
					secondaryCaption(detail).Style(s.Grow(1), s.MinWidth(140))
				}
				if etaText != "" {
					mutedNum(etaText).Style(swpFix1L)
				}
			})
		}
		progressBar(frac, title)
	})
}

func strataTuneLeaningKeys(errCode string) (string, string) {
	switch errCode {
	case "abba_baseline_drift":
		return "sweep.strata.result.leaning_drift", "sweep.strata.result.leaning_drift_desc"
	case "abba_thermal_carryover":
		return "sweep.strata.result.leaning_thermal", "sweep.strata.result.leaning_thermal_desc"
	default:
		return "sweep.strata.result.leaning", "sweep.strata.result.leaning_desc"
	}
}

func strataTuneOutcomeHeadline(res *tuning.StrataTuneResult, engDisplay string) string {
	if res == nil {
		return trf("sweep.strata.result.title", "engine", engDisplay)
	}
	if core.IsStrataTuneLeaning(res.Outcome) {
		titleKey, _ := strataTuneLeaningKeys(res.ErrorCode)
		return tr(titleKey)
	}
	if core.IsStrataTuneDefaultConfirmed(res.Outcome) {
		return tr("sweep.strata.result.default_confirmed")
	}
	gain := "+0.0%"
	if res.GainPct != nil {
		gain = swpFmt("%+.1f%%", *res.GainPct)
	}
	if res.BaseDecodeTokS != nil && res.ChosenDecodeTokS != nil {
		return trf("sweep.strata.result.faster_detail", "gain", gain, "base", reportDecimal(*res.BaseDecodeTokS), "tuned", reportDecimal(*res.ChosenDecodeTokS))
	}
	return trf("sweep.strata.result.faster", "gain", gain)
}

func strataAutoTuneResultCardVisible(job *core.StrataAutoTuneJob, fam, eng string) bool {
	return job != nil &&
		(job.Family == "" || job.Family == fam || job.Engine == eng) &&
		job.State != core.StrataTuneStateCancelled &&
		!(job.State == core.StrataTuneStateFailed && job.Result == nil) &&
		job.Result != nil && job.Result.Supported && job.Result.Outcome != "unsupported"
}

func humanizeStrataErr(raw string) string {
	code := strings.TrimSpace(raw)
	if code == "" {
		return tr("common.state.failed")
	}
	if msg, ok := humanKnown(code); ok {
		return msg
	}
	return code
}

func (v *viewState) renderStrataAutoTuneResultCard(job *core.StrataAutoTuneJob) {
	st := v.strataTuneState()
	t, _, in, rel := swpTok()
	jobFam := v.autoTuneJobFamily(job, v.engine)
	engDisplay := autoTuneEngineDisplayName(jobFam)
	defPreset := autoTuneDefaultPresetName(jobFam)
	switch {
	case job.State == core.StrataTuneStateCancelled:
		noticeBanner(noticeBannerOptions{Key: "strata-res-cancelled", Kind: swpSN, Size: bannerCompact, NoTransition: true, Message: trf("sweep.strata.result.cancelled", "engine", engDisplay)})
		return
	case job.State == core.StrataTuneStateFailed && job.Result == nil:
		raw := strings.TrimSpace(job.Error)
		knownMsg, known := humanKnown(raw)
		apiErr := &core.ApiError{Code: pick(known, raw, "auto_tune_failed"), Message: pick(known, knownMsg, tr("err.internal_error"))}
		if !known && raw != "" {
			apiErr.Details = map[string]any{"detail": raw}
		}
		headline := trf("sweep.strata.result.failed", "engine", engDisplay, "error", pick(known, knownMsg, tr("common.state.failed")))
		canRetry := job.Engine != "" && job.Model != "" && v.strataTuneStartBlockReason(job.Engine, job.Model) == ""
		renderErrorRecoveryBanner(errorRecoveryBannerSpec{
			customHeadline: headline,
			err:            apiErr,
			actions: swpFn(canRetry, func() {
				refreshIconButton(tr("common.retry"), false).OnClick(v.withNotify(func() { v.startStrataAutoTune(job.Engine, job.Model, false) }))
			}),
		})
		return
	case job.Result != nil && (!job.Result.Supported || job.Result.Outcome == "unsupported"):
		noticeBanner(noticeBannerOptions{Key: "strata-res-unsupported", Kind: swpSI, Size: bannerCompact, NoTransition: true, Title: tr("sweep.strata.result.unsupported"), Message: localizedAutoTuneUnsupportedCodeReason(job.Result.ErrorCode, job.Result.Message)})
		return
	case job.Result == nil:
		return
	}
	res := job.Result
	leaning := core.IsStrataTuneLeaning(res.Outcome)
	stateSc := design.StateScale(pick(leaning, swpSW, swpSS))
	cardEl := cardInsetWell(ui.Column().Key("strata-result-card").Style(fillMin0, s.Gap(0), s.Overflow(s.Clip)))
	cardEl.Children(func() {
		hWrap(rel.Tight, func() {
			svgGlyph(pick(leaning, remixicon.TriangleAlert, remixicon.CircleCheck), 16, semanticAccentColor(stateSc))
			swpTxt(strataTuneOutcomeHeadline(res, engDisplay), t.Type.Section, 600, stateSc.Fg, true, s.Grow(1), s.MinWidth(180))
			if !leaning {
				renderStrataAnswerClassBadge(res.AnswerClass)
			}
		}).Style(s.Padding(in.NestedX, in.Surface))
		cardDivider()
		vStack(0, func() {
			vStack(rel.Group, func() {
				if leaning {
					_, descKey := strataTuneLeaningKeys(res.ErrorCode)
					secondaryCaption(tr(descKey))
				} else if desc := strataAnswerClassDesc(res.AnswerClass, res.AnswerNotice); desc != "" {
					secondaryCaption(desc)
				}
				renderStrataOverlayChipsOn(&res.Overlay, true)
				if job.Error != "" {
					compactNotice(swpSD, trf("sweep.strata.result.benchmark_failed", "error", humanizeStrataErr(job.Error)))
				}
				if job.Metrics != nil {
					pass := summarizeSweepPassRate(job.Metrics)
					spVal := formatSweepSpeed(job.Metrics, core.SweepSpeedDecode)
					if spVal == "—" {
						spVal = formatSweepSpeed(job.Metrics, core.SweepSpeedOutput)
					}
					memVal := formatSweepPeakMemory(job.Metrics)
					factGridWell([]factGridItem{
						{Label: tr("common.metric.pass_rate"), Value: pick(pass.counts != "", pass.primary+" ("+pass.counts+")", pass.primary), Monospace: true},
						{Label: tr("common.metric.decode_speed"), Value: spVal, Monospace: true},
						{Label: tr("sweep.table.col.peak_memory"), Value: memVal, Monospace: true},
					}, factGridOptions{MaxCols: 3, MinColWidth: 140})
				}
				if job.RunPath != "" {
					v.renderStrataTuneCommunityShare(job)
					cardDivider()
				}
			})
			collapseRevealPadded("strata-bench-confirm", st.confirmForBench && len(st.confirmServices) > 0, collapseSpacing{Top: rel.Group}, func() {
				a1 := func() { outlineButton(tr("common.cancel")).OnClick(v.withNotify(func() { st.confirmServices, st.confirmForBench = nil, false })) }
				a2 := func() { primaryButton(tr("sweep.confirm.stop_and_start")).OnClick(v.withNotify(func() { v.benchmarkStrataAutoTune(job.ID, true) })) }
				noticeBanner(noticeBannerOptions{
					Key: "strata-bench-confirm-notice", Kind: swpSW, Size: bannerCompact, NoTransition: true,
					Message: trf("sweep.confirm.services", "services", strings.Join(st.confirmServices, ", ")),
					Actions: swpDo(a1, a2),
				})
			})
			launchRole := pick(st.saveOpen || (st.confirmForBench && len(st.confirmServices) > 0), labeledActionSecondary, labeledActionPrimary)
			hWrap(rel.Tight, func() {
				if job.ReportPath != "" {
					tactileLabeledButton(labeledActionSecondary, remixicon.Eye, tr("common.action.view_report")).OnClick(v.withNotify(func() { v.openReport(job.ReportPath) }))
				}
				if job.RunPath == "" && core.IsStrataTuneBenchmarkable(res) {
					tactileLabeledButton(labeledActionSecondary, remixicon.Activity, tr("sweep.strata.action.benchmark")).Key("strata-res-bench-btn").OnClick(v.withNotify(func() { v.benchmarkStrataAutoTune(job.ID, false) }))
				}
				if !leaning {
					tactileLabeledButton(labeledActionSecondary, remixicon.FolderPlus, tr("sweep.action.save_preset")).Key("strata-res-save-toggle").OnClick(v.withNotify(func() {
						st.saveOpen = !st.saveOpen
						if st.saveOpen && swpTrim(st.saveNameDraft) == "" {
							st.saveNameDraft = defPreset
						}
						st.saveConfirmOW, st.saveError = false, ""
					}))
				}
				tactileLabeledButton(launchRole, remixicon.Play, tr("sweep.strata.action.launch")).Key("strata-res-launch-btn").OnClick(v.withNotify(func() { v.launchFromStrataTuneJob(job) }))
			}).Style(s.Justify(s.End), s.PaddingTop(rel.Group))
			collapseRevealPadded("strata-save-preset-wrap", st.saveOpen, collapseSpacing{Top: rel.Group}, func() {
				cardDivider()
				swpCol("strata-save-preset-box", func() {
					draftSig := bindSignal(&st.saveNameDraft, false, func(string) { st.saveConfirmOW, st.saveError = false, "" })
					validatedField(validatedFieldOptions{
						Label: tr("common.preset_name"), Error: st.saveError,
						Input: func() { studioTextBox(&st.saveNameDraft, design.TextBoxOptions{Placeholder: defPreset}).Style(swpWFill) },
					})
					if st.saveConfirmOW {
						noticeBanner(noticeBannerOptions{
							Key: "strata-save-ow-notice", Kind: swpSW, Size: bannerCompact, NoTransition: true,
							Message: trf("sweep.preset.overwrite_prompt", "name", swpTrim(st.saveNameDraft)),
						})
					}
					ui.Dynamic(func() {
						dis := swpTrim(draftSig.Get()) == ""
						lbl := tr(pick(st.saveConfirmOW, "sweep.preset.confirm_overwrite", "sweep.preset.save_button"))
						dialogActionsRow(func() {
							outlineButton(tr("common.cancel")).OnClick(v.withNotify(func() { st.saveOpen, st.saveConfirmOW, st.saveNameDraft, st.saveError = false, false, "", "" }))
							primaryButton(lbl).Key("strata-save-preset-submit").Disabled(dis).OnClick(v.withNotify(func() { v.saveStrataTunePreset(job, st.saveNameDraft, st.saveConfirmOW) }))
						})
					})
				}, swpWFill, s.Gap(rel.Tight), s.Padding(in.NestedY, 0))
			})
		}).Style(swpMin0, s.Padding(in.NestedX, in.Surface))
	})
}
