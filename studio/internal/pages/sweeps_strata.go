package pages

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engine"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type strataTuneUIState struct {
	mode, use, goal, planKey, planErr, saveNameDraft, saveError          string
	allowSmallDiffs, allowLossy, autoBenchmark, planLoading, cancelling  bool
	useManualSweep, confirmForBench, saveOpen, saveConfirmOW             bool
	plan                                                                 *tuning.StrataTunePlan
	planCancel                                                           context.CancelFunc
	planTimer                                                            *time.Timer
	job                                                                  *core.StrataAutoTuneJob
	confirmServices                                                      []string
	planFn                                                               func(context.Context, string, string, int64, tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError)
	startFn                                                              func(context.Context, core.StrataAutoTuneRequest) (core.StrataAutoTuneJob, *core.ApiError)
	benchFn                                                              func(context.Context, string, bool, ...string) (core.StrataAutoTuneJob, *core.ApiError)
	cancelFn                                                             func(string) *core.ApiError
	savePresetFn                                                         func(string, string, bool) (core.ServicePreset, *core.ApiError)
}

func engineSupportsNativeAutoTune(fam string) bool {
	spec, ok := engine.AutoTuneSpecOf(fam)
	return ok && spec.Supported
}

func autoTuneEngineDisplayName(fam string) string {
	if d, ok := engine.Lookup(fam); ok {
		if name := swpTrim(d.Meta().DisplayName); name != "" {
			return name
		}
	}
	return "Auto-Tune"
}

func autoTuneDefaultPresetName(fam string) string {
	if spec, ok := engine.AutoTuneSpecOf(fam); ok && swpTrim(spec.DefaultPresetName) != "" {
		return swpTrim(spec.DefaultPresetName)
	}
	return "auto-tuned"
}

func (v *viewState) autoTuneJobFamily(job *core.StrataAutoTuneJob, fallbackEng string) string {
	if job != nil {
		if f := swpTrim(job.Family); f != "" {
			return f
		}
		if e := swpTrim(job.Engine); e != "" {
			return v.serviceParamsEngineFamily(e)
		}
	}
	if e := swpTrim(fallbackEng); e != "" {
		return v.serviceParamsEngineFamily(e)
	}
	return ""
}

func (v *viewState) strataTuneState() *strataTuneUIState {
	if v.strataTune == nil {
		v.strataTune = &strataTuneUIState{mode: "quick", use: "chat", goal: "speed", autoBenchmark: true}
	}
	return v.strataTune
}

func (v *viewState) syncStrataAutoTuneJob() {
	if v.service == nil {
		return
	}
	st := v.strataTuneState()
	st.job = v.service.StrataAutoTuneJobState()
	if st.job == nil || (st.job.State != core.StrataTuneStateRunning && st.job.State != core.StrataTuneStateBenchmarking) {
		st.cancelling = false
	}
}

func (st *strataTuneUIState) buildOptions(fam string) tuning.StrataTuneOptions {
	spec, _ := engine.AutoTuneSpecOf(fam)
	return tuning.StrataTuneOptions{
		Mode:                  cmp.Or(st.mode, "quick"),
		Use:                   cmp.Or(st.use, "chat"),
		Goal:                  cmp.Or(st.goal, "speed"),
		AllowSmallDifferences: spec.SupportsAllowSmallDiffs && st.allowSmallDiffs,
		AllowLossy:            spec.SupportsAllowLossy && st.allowLossy,
	}
}

func (v *viewState) strataTuneContextFor(mod string) int64 {
	if m, ok := v.findModelAsset(mod); ok {
		return cmp.Or(v.recommendedStandaloneContext(m), int64(8192))
	}
	return 8192
}

func (v *viewState) strataTuneContextForEngine(eng, mod string) int64 {
	ctxSz := v.strataTuneContextFor(mod)
	if ts, ok := engine.TuningSpecOf(v.serviceParamsEngineFamily(eng)); ok && ts.SweepMaxContextSize > 0 && ctxSz > ts.SweepMaxContextSize {
		ctxSz = ts.SweepMaxContextSize
	}
	return ctxSz
}

func (v *viewState) ensureStrataTunePlan(eng, mod string) {
	st := v.strataTuneState()
	if eng == "" || mod == "" {
		st.planKey, st.plan, st.planErr, st.planLoading = "", nil, "", false
		return
	}
	fam := v.serviceParamsEngineFamily(eng)
	ctxSz, opts := v.strataTuneContextForEngine(eng, mod), st.buildOptions(fam)
	key := swpFmt("%s|%s|%d|%s|%s|%s|%t|%t", eng, mod, ctxSz, opts.Mode, opts.Use, opts.Goal, opts.AllowSmallDifferences, opts.AllowLossy)
	if st.planKey == key {
		return
	}
	st.planKey, st.plan, st.planErr, st.confirmServices = key, nil, "", nil
	if st.planTimer != nil {
		st.planTimer.Stop()
		st.planTimer = nil
	}
	if st.planCancel != nil {
		st.planCancel()
		st.planCancel = nil
	}
	planFn := st.planFn
	if planFn == nil && v.service != nil {
		planFn = v.service.PlanStrataAutoTune
	}
	if planFn == nil {
		return
	}
	if v.isHeadlessView() {
		p, err := planFn(cmp.Or(v.ctx, context.Background()), eng, mod, ctxSz, opts)
		st.planLoading = false
		if err != nil {
			st.planErr = cmp.Or(err.Message, human(err.Code))
		} else {
			cp := p
			st.plan = &cp
		}
		return
	}
	st.planLoading = true
	pCtx, cancel := context.WithCancel(cmp.Or(v.ctx, context.Background()))
	st.planCancel = cancel
	st.planTimer = time.AfterFunc(150*time.Millisecond, func() {
		if pCtx.Err() != nil {
			return
		}
		p, err := planFn(pCtx, eng, mod, ctxSz, opts)
		if pCtx.Err() != nil {
			return
		}
		v.updateViewIfActive(func() {
			if st.planKey != key {
				return
			}
			st.planLoading = false
			if err != nil {
				st.planErr = cmp.Or(err.Message, human(err.Code))
			} else {
				cp := p
				st.plan, st.planErr = &cp, ""
			}
		})
	})
}

func (v *viewState) strataTuneStartBlockReason(eng, mod string) string {
	st := v.strataTuneState()
	fam := v.serviceParamsEngineFamily(eng)
	engDisplay := autoTuneEngineDisplayName(fam)
	hasO := func(e swpES, ss []swpES) bool {
		return e.State == "orphaned" || swpAny(ss, func(x swpES) bool { return x.State == "orphaned" })
	}
	if v.remoteView() {
		return l10n.TRf("sweep.strata.err.local_only", "engine", engDisplay)
	}
	if k := cmp.Or(
		pick(v.environmentMissing() || !v.preflightReady(), "agent_bench.block.preflight", ""),
		pick(hasO(v.engineState, v.managedServices) || (v.service != nil && hasO(v.service.Engine(), v.service.ManagedServices())), "sweep.block.orphaned", ""),
		pick(v.busy, "agent_bench.block.busy", ""),
		pick(v.activeSweepID() != "", "sweep.conflict.active", ""),
	); k != "" {
		return l10n.TR(k)
	}
	m, ok := v.findModelAsset(mod)
	if eng == "" || mod == "" || !ok || !m.Available || !v.compatibleModel(m) {
		return l10n.TRf("sweep.strata.plan.select_model", "engine", engDisplay)
	}
	if st.planLoading {
		return l10n.TRf("sweep.strata.plan.checking", "engine", engDisplay)
	}
	if st.planErr != "" {
		return st.planErr
	}
	if st.plan == nil || !st.plan.Supported {
		return cmp.Or(swpMap(st.plan, func(p *tuning.StrataTunePlan) string { return p.UnsupportedReason }), l10n.TR("sweep.strata.plan.ineligible"))
	}
	return ""
}

func (v *viewState) runStrataUIAsync(work func() func()) {
	if v.isHeadlessView() {
		if apply := work(); apply != nil {
			apply()
			v.notify()
		}
		return
	}
	go func() {
		if apply := work(); apply != nil {
			v.updateView(apply)
		}
	}()
}

func (v *viewState) startStrataAutoTune(eng, mod string, stopRunning bool) {
	st := v.strataTuneState()
	startFn := st.startFn
	if startFn == nil && v.service != nil {
		startFn = v.service.StartStrataAutoTune
	}
	if startFn == nil {
		return
	}
	fam := v.serviceParamsEngineFamily(eng)
	opts := st.buildOptions(fam)
	req := core.StrataAutoTuneRequest{
		Engine: eng, Model: mod, ContextSize: v.strataTuneContextForEngine(eng, mod),
		Options: opts, AllowLossy: opts.AllowLossy, AutoBenchmark: st.autoBenchmark,
		Bundle: core.SweepBundle, ReasoningMode: v.effectiveReasoningMode(),
		StopRunningServices: stopRunning, ConfirmedStopServices: pick(stopRunning, slices.Clone(st.confirmServices), nil),
	}
	v.runStrataUIAsync(func() func() {
		job, err := startFn(cmp.Or(v.ctx, context.Background()), req)
		return func() {
			if err != nil && err.Code == "conflict" && err.Details["reason"] == "sweep_services_running" {
				svcs, _ := err.Details["services"].([]string)
				st.confirmServices, st.confirmForBench = slices.Clone(svcs), false
				return
			}
			if err != nil {
				v.failure = err
				return
			}
			cp := job
			if cp.Family == "" {
				cp.Family = fam
			}
			if st.plan != nil {
				pcp := *st.plan
				cp.Plan = &pcp
			}
			st.job, st.confirmServices, st.saveOpen, st.saveNameDraft, st.saveError = &cp, nil, false, "", ""
			v.enqueueStatusToast(l10n.TRf("sweep.strata.toast.started", "engine", autoTuneEngineDisplayName(fam)))
		}
	})
}

func (v *viewState) benchmarkStrataAutoTune(jobID string, stopRunning bool) {
	st := v.strataTuneState()
	benchFn := st.benchFn
	if benchFn == nil && v.service != nil {
		benchFn = v.service.BenchmarkStrataAutoTuneJob
	}
	if benchFn == nil {
		return
	}
	confirmed := pick(stopRunning, slices.Clone(st.confirmServices), nil)
	v.runStrataUIAsync(func() func() {
		job, err := benchFn(cmp.Or(v.ctx, context.Background()), jobID, stopRunning, confirmed...)
		return func() {
			if err != nil && err.Code == "conflict" && err.Details["reason"] == "sweep_services_running" {
				svcs, _ := err.Details["services"].([]string)
				st.confirmServices, st.confirmForBench = slices.Clone(svcs), true
				return
			}
			if err != nil {
				v.failure = err
				return
			}
			cp := job
			st.job, st.confirmServices, st.confirmForBench = &cp, nil, false
			fam := v.autoTuneJobFamily(&cp, v.engine)
			v.enqueueStatusToast(l10n.TRf("sweep.strata.toast.bench_started", "engine", autoTuneEngineDisplayName(fam)))
		}
	})
}

func (v *viewState) cancelStrataAutoTune(jobID string) {
	st := v.strataTuneState()
	cancelFn := st.cancelFn
	if cancelFn == nil && v.service != nil {
		cancelFn = v.service.CancelStrataAutoTune
	}
	if cancelFn == nil {
		return
	}
	st.cancelling = true
	v.notify()
	v.runStrataUIAsync(func() func() {
		err := cancelFn(jobID)
		return func() {
			if err != nil {
				st.cancelling = false
				v.failure = err
			}
			if v.service != nil {
				v.syncStrataAutoTuneJob()
			}
		}
	})
}

func (v *viewState) buildPresetFromStrataTuneJob(job *core.StrataAutoTuneJob, presetName string) core.ServicePreset {
	jobFam := v.autoTuneJobFamily(job, v.engine)
	spec, _ := engine.AutoTuneSpecOf(jobFam)
	caps, _ := engine.CapabilitiesOf(jobFam)
	ts, _ := engine.TuningSpecOf(jobFam)
	ctxSize := max(job.ContextSize, int64(8192))
	if ts.SweepMaxContextSize > 0 && ctxSize > ts.SweepMaxContextSize {
		ctxSize = ts.SweepMaxContextSize
	}
	preset := core.ServicePreset{
		PresetName:  presetName,
		Model:       job.Model,
		Engine:      job.Engine,
		ContextSize: ctxSize,
		Formal:      caps.SupportsFormalMode,
	}
	if job.Result != nil && !job.Result.Overlay.IsEmpty() {
		if spec.UsesOverlayConfig {
			preset.StrataTuning = cloneStrataOverlayUI(&job.Result.Overlay)
		} else {
			gpuLayers, threads, remaining := core.SplitOverlayPresetArgs(tuning.OverlayArgsToCLI(job.Result.Overlay.Args))
			preset.GPULayers = gpuLayers
			preset.Threads = threads
			preset.ExtraArgs = remaining
		}
	}
	return preset
}

func (v *viewState) saveStrataTunePreset(job *core.StrataAutoTuneJob, name string, overwrite bool) {
	st := v.strataTuneState()
	trimmed := swpTrim(name)
	if trimmed == "" {
		st.saveError = l10n.TR("sweep.preset.err_empty")
		return
	}
	handleErr := func(err error) bool {
		if err == nil {
			return false
		}
		var ae *core.ApiError
		if errors.As(err, &ae) && ae != nil {
			if ae.Code == "conflict" && ae.Details["reason"] == "preset_exists" {
				st.saveConfirmOW, st.saveError = true, ""
				return true
			}
			st.saveError = cmp.Or(ae.Message, human(ae.Code))
			return true
		}
		st.saveError = l10n.TR("services.params.toast.save_failed")
		return true
	}
	if st.savePresetFn != nil {
		preset, err := st.savePresetFn(job.ID, trimmed, overwrite)
		if err != nil && handleErr(err) {
			return
		}
		v.upsertRecentServiceLocal(preset)
	} else if v.service == nil {
		if !overwrite && v.swpPresetExists(core.LocalNodeID, job.Model, job.Engine, trimmed) {
			st.saveConfirmOW, st.saveError = true, ""
			return
		}
		v.upsertRecentServiceLocal(v.buildPresetFromStrataTuneJob(job, trimmed))
	} else {
		if _, err := v.service.SaveStrataAutoTunePreset(job.ID, trimmed, overwrite); err != nil && handleErr(err) {
			return
		}
		v.recentServices = v.service.RecentServices()
		v.bumpServiceSnapshotSeq()
	}
	st.saveOpen, st.saveConfirmOW, st.saveNameDraft, st.saveError = false, false, "", ""
	v.enqueueStatusToast(l10n.TR("services.params.toast.saved"))
}

func (v *viewState) launchFromStrataTuneJob(job *core.StrataAutoTuneJob) {
	if job == nil {
		return
	}
	preset := v.buildPresetFromStrataTuneJob(job, "")
	v.navigateTo("services", "")
	v.openServiceParamsDrawerForPreset(preset)
}

func (v *viewState) renderStrataAutoTunePanel(eng, mod string) {
	st := v.strataTuneState()
	if st.job == nil && v.service != nil {
		st.job = v.service.StrataAutoTuneJobState()
	}
	_, clr, in, rel := swpTok()
	fam := v.serviceParamsEngineFamily(eng)
	engDisplay := autoTuneEngineDisplayName(fam)
	spec, _ := engine.AutoTuneSpecOf(fam)
	if v.remoteView() {
		compactNotice(swpSI, trf("sweep.strata.err.local_only", "engine", engDisplay))
		return
	}
	job := st.job
	active := job != nil && (job.State == core.StrataTuneStateRunning || job.State == core.StrataTuneStateBenchmarking)
	swpCol("strata-autotune-panel", func() {
		if active {
			v.renderStrataAutoTuneProgressCard(job)
			return
		}
		if job != nil && (job.Family == "" || job.Family == fam || job.Engine == eng) {
			v.renderStrataAutoTuneResultCard(job)
		}
		swpDiv()
		swpSectionHeader(trf("sweep.strata.section.options", "engine", engDisplay), func() { svgGlyph(remixicon.SlidersHorizontal, 14, clr.FgSecondary) }, nil)
		modeOpts := []swpOpt{{Value: "quick", Label: tr("sweep.strata.mode.quick")}, {Value: "thorough", Label: tr("sweep.strata.mode.thorough")}}
		useOpts := []swpOpt{{Value: "chat", Label: tr("sweep.strata.use.chat")}, {Value: "coding", Label: tr("sweep.strata.use.coding")}}
		goalOpts := []swpOpt{{Value: "speed", Label: tr("sweep.strata.goal.speed")}, {Value: "room", Label: tr("sweep.strata.goal.room")}}
		optField := func(label string, dst *string, opts []swpOpt) {
			f := ui.Field(label, func() { segmentedControl(label, dst, opts).Style(s.AlignSelf(s.Start)) })
			f.Style(s.Width(s.Auto), s.MinWidth(0), swpMax100)
		}
		swpRow("strata-autotune-options-row", func() {
			optField(tr("sweep.strata.mode.label"), &st.mode, modeOpts)
			optField(tr("sweep.strata.use.label"), &st.use, useOpts)
			optField(tr("sweep.strata.goal.label"), &st.goal, goalOpts)
		}, fillMin0, s.Wrap(true), s.Align(s.Start), s.GapY(rel.Group), s.GapX(rel.Chapter))
		vStack(rel.Tight, func() {
			if spec.SupportsAllowSmallDiffs {
				labeledCheckboxRow(tr("sweep.strata.allow_small_diffs"), tr("sweep.strata.allow_small_diffs_desc"), &st.allowSmallDiffs)
			}
			if spec.SupportsAllowLossy {
				labeledCheckboxRow(tr("sweep.strata.allow_lossy"), tr("sweep.strata.allow_lossy_desc"), &st.allowLossy)
			}
			labeledCheckboxRow(tr("sweep.strata.auto_benchmark"), tr("sweep.strata.auto_benchmark_desc"), &st.autoBenchmark)
		}).Style(s.PaddingY(in.ControlY))

		v.ensureStrataTunePlan(eng, mod)
		v.renderStrataAutoTunePlanPreview(eng, mod)

		reason := v.strataTuneStartBlockReason(eng, mod)
		showConf := len(st.confirmServices) > 0 && !st.confirmForBench
		swpConfirmBanner("strata-start-confirm", showConf, st.confirmServices, "sweep.confirm.stop_and_start", reason != "",
			v.withNotify(func() { st.confirmServices = nil }),
			v.withNotify(func() { v.startStrataAutoTune(eng, mod, true) }))
		if !showConf {
			swpDiv()
			startVariant := pick(strataAutoTuneResultCardVisible(job, fam, eng), design.ButtonSecondary, design.ButtonPrimary)
			swpRow("", func() {
				btn := leadingIconButton(startVariant, remixicon.Play, trf("sweep.strata.action.start", "engine", engDisplay)).Key("strata-autotune-start").Disabled(reason != "").OnClick(v.withNotify(func() { v.startStrataAutoTune(eng, mod, false) }))
				swpTip(btn, reason)
			}, swpWFill, s.Justify(s.End), s.Align(s.Center))
		}
	}, fillMin0, s.Gap(rel.Group), sizeHeightTransition())
}

func (v *viewState) renderStrataAutoTunePlanPreview(eng, mod string) {
	st := v.strataTuneState()
	t, clr, in, rel := swpTok()
	engDisplay := autoTuneEngineDisplayName(v.serviceParamsEngineFamily(eng))
	m, ok := v.findModelAsset(mod)
	if eng == "" || mod == "" || !ok || !m.Available || !v.compatibleModel(m) {
		compactNotice(swpSI, trf("sweep.strata.plan.select_model", "engine", engDisplay))
		return
	}
	if st.planLoading {
		msg := trf("sweep.strata.plan.checking", "engine", engDisplay)
		cardInsetWell(ui.Row().Key("strata-plan-loading").Style(fillMin0, s.Align(s.Center), s.Gap(rel.Tight), s.Padding(in.NestedY, in.NestedX))).Children(func() {
			design.DotLoader(dots.PatternSpinner, 14, clr.Accent, msg)
			secondaryCaption(msg)
		})
		return
	}
	if st.planErr != "" {
		noticeBanner(noticeBannerOptions{
			Key: "strata-plan-error", Kind: swpSW, Size: bannerCompact, NoTransition: true,
			Message: trf("sweep.strata.plan.failed", "engine", engDisplay, "error", st.planErr),
			Actions: func() {
				outlineButton(tr("sweep.strata.action.retry_plan")).OnClick(v.withNotify(func() { st.planKey = "" }))
			},
		})
		return
	}
	plan := st.plan
	if plan == nil {
		return
	}
	if !plan.Supported {
		noticeBanner(noticeBannerOptions{
			Key: "strata-plan-ineligible", Kind: swpSI, Size: bannerCompact, NoTransition: true,
			Title: tr("sweep.strata.plan.ineligible"), Message: plan.UnsupportedReason,
		})
		return
	}
	hasETA := plan.EstimatedMinutes != nil && *plan.EstimatedMinutes > 0
	etaMins := pick(hasETA, func() string { return strconv.Itoa(max(1, int(math.Round(*plan.EstimatedMinutes)))) }, func() string { return "" })()
	summary := trf("sweep.strata.plan.summary", "count", len(plan.Try))
	switch {
	case len(plan.Try) == 0 && hasETA:
		summary = trf("sweep.strata.plan.summary_defaults_eta", "minutes", etaMins)
	case len(plan.Try) == 0:
		summary = tr("sweep.strata.plan.summary_defaults")
	case hasETA:
		summary = trf("sweep.strata.plan.summary_eta", "count", len(plan.Try), "minutes", etaMins)
	}
	cardInsetWell(ui.Column().Key("strata-plan-ready").Style(fillMin0, s.Gap(rel.Tight), s.Padding(in.NestedY, in.NestedX))).Children(func() {
		hWrapCenter(rel.Tight, func() { smBadge(summary, swpSA, badgeSoft) })
		if len(plan.Try) > 0 {
			hWrap(rel.Atomic, func() {
				for _, arm := range plan.Try {
					lbl := cmp.Or(arm.Description, arm.Name, arm.Knob)
					if lbl == "" {
						continue
					}
					badgeKind := swpSN
					if arm.AnswerClass != "" && arm.AnswerClass != "exact" {
						if clsLbl, kind := strataAnswerClassMeta(arm.AnswerClass); clsLbl != "" {
							lbl += " · " + clsLbl
							badgeKind = kind
						}
					}
					smBadge(lbl, badgeKind, pick(badgeKind == swpSN, badgeOutline, badgeSoft))
				}
			})
		}
		if len(plan.Skipped) > 0 {
			design.FoldKeyed("strata-plan-skipped", trf("sweep.strata.plan.skipped", "count", len(plan.Skipped)), func() {
				vStack(rel.Atomic, func() {
					for _, sk := range plan.Skipped {
						line := cmp.Or(sk.Name, "—")
						if sk.Reason != "" {
							line += ": " + sk.Reason
						}
						swpTxt(line, t.Type.Caption, 400, clr.FgSecondary, false)
					}
				}).Style(s.PaddingTop(in.ControlY))
			})
		}
	})
}
