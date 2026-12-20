package pages

import (
	"cmp"
	"context"

	"inferyard/studio/internal/design"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (w *viewState) engineChoices() ([]design.NativeSelectOption[string], bool, bool) {
	var eligible []string
	for _, e := range orderEnginesWithinTracks(w.registry.Engines) {
		el := w.eligibility(e.Name)
		if el.State == core.EngineCheckEligible || (!w.checks.Supported && el.State != core.EngineCheckIneligible) {
			eligible = append(eligible, e.Name)
		}
	}
	var options []design.NativeSelectOption[string]
	if w.engine == "" && len(eligible) > 0 {
		options = append(options, design.NativeSelectOption[string]{Value: "", Label: tr("dashboard.candidate.select_engine"), Disabled: true})
	}
	listed := false
	for _, name := range eligible {
		options = append(options, design.NativeSelectOption[string]{
			Value: name, Label: computeBackendChoiceLabel(name, w.engineComputeBackendByName(name)),
		})
		listed = listed || name == w.engine
	}
	revoked := false
	if w.engine != "" && !listed {
		el := w.eligibility(w.engine)
		revoked = el.State == core.EngineCheckIneligible
		suffix := tr(pick(revoked, "dashboard.engine.ineligible_suffix", "dashboard.engine.checking_suffix"))
		options = append(options, design.NativeSelectOption[string]{
			Value: w.engine, Label: computeBackendChoiceLabel(w.engine, w.engineComputeBackendByName(w.engine)) + suffix, Disabled: true,
		})
	}
	return options, revoked, len(eligible) > 0
}

func candidateHintStrip(key string, show bool, body func()) {
	t := design.TokensOf()
	collapseReveal(key, show, t.Space.Rel.Atomic, func() {
		cardInsetWell(ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(body)
	})
}

func (w *viewState) renderCandidateSelectionGrid() (revoked, hasEligible, engineReady bool, compatModels []core.ModelAsset) {
	t := design.TokensOf()
	engineOptions, revoked, hasEligible := w.engineChoices()
	engineHint := pick(!w.checks.Supported, tr("common.cli_outdated_verify_hint"), "")
	cols := contentColumns(260, 2)
	ui.Box().Style(s.Width(s.Fill), s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(t.Space.Rel.Group)).Children(func() {
		if len(engineOptions) == 0 {
			disabledSelectFieldStableHint(tr("common.engine"), engineHint, tr("dashboard.candidate.select_engine"))
		} else {
			bindSignal(&w.engine, true, func(string) { w.skipAutoModelAdopt = false })
			w.engineSelectField("candidate-engine-select", tr("common.engine"), engineHint, &w.engine, engineOptions)
		}
		engineReady = w.hasSelectedUsableEngine()
		compatModels = w.compatibleModelsForSelectedEngine()
		w.renderCandidateModelField(engineReady, compatModels)
	})
	return revoked, hasEligible, engineReady, compatModels
}

func (w *viewState) renderCandidateModelField(engineReady bool, compatModels []core.ModelAsset) {
	switch {
	case !engineReady:
		disabledSelectFieldStableHint(tr("dashboard.candidate.model"), "", tr("dashboard.candidate.select_engine_first"))
	case len(compatModels) == 0:
		disabledSelectFieldStableHint(tr("dashboard.candidate.model"), "", tr("dashboard.candidate.no_compatible_models"))
	default:
		modelOptions := make([]design.NativeSelectOption[string], 0, len(compatModels)+1)
		if w.model == "" {
			modelOptions = append(modelOptions, design.NativeSelectOption[string]{Value: "", Label: tr("dashboard.candidate.select_model"), Disabled: true})
		}
		for _, m := range compatModels {
			modelOptions = append(modelOptions, design.NativeSelectOption[string]{Value: m.Name, Label: modelLabel(m)})
		}
		w.modelSelectField("candidate-model-select", tr("dashboard.candidate.model"), "", &w.model, modelOptions)
	}
}

func (w *viewState) renderCandidateMetaStrip() {
	t := design.TokensOf()
	meta := w.modelMetadata(w.model)
	summary := ""
	if w.speed == nil || (!w.speed.selected && !w.speed.sweep) {
		summary = launchSummaryLine(w)
	}
	candidateHintStrip("candidate-meta-strip", meta != "" || summary != "", func() {
		if w.model != "" {
			modelIconBox(w.modelIconHint(w.model), 28, t.Radius.SM)
		}
		if meta != "" {
			ui.Text(meta).Style(s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(t.Color.FgPrimary))
		}
		if summary != "" {
			if meta != "" {
				tertiaryCaption("·").Style(s.NoShrink(true), s.SingleLine(true))
			}
			prettyText(summary).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
		}
	})
}

func (w *viewState) renderCandidateStatusStrips(revoked, hasEligible, engineReady bool, compatModels []core.ModelAsset) {
	t := design.TokensOf()
	candidateHintStrip("candidate-engine-revoked", revoked, func() {
		el := w.eligibility(w.engine)
		statusBadge(tr("dashboard.candidate.revoked_badge"), design.TokensOf().State.ForKind(design.StateWarning))
		prettyText(trf("dashboard.candidate.revoked_reason", "engine", w.engine, "reason", human(el.Reason))).Style(s.Grow(1), s.MinWidth(160))
		outlineIconButton(remixicon.Cpu, tr("dashboard.candidate.view_engines")).OnClick(func() { w.navigateTo("engines", ""); w.notify() })
	})
	candidateHintStrip("candidate-no-eligible-engine", !revoked && !hasEligible && w.checks.Checking == 0 && !w.engineVerifyPending, func() {
		if badName, badEl, ok := w.firstIneligibleEngine(); ok {
			statusBadge(tr("common.unavailable"), design.TokensOf().State.ForKind(design.StateWarning))
			prettyText(badName+" · "+human(badEl.Reason)).Style(s.Grow(1), s.MinWidth(160))
			outlineIconButton(remixicon.Cpu, tr("dashboard.candidate.view_engines")).OnClick(func() { w.navigateTo("engines", ""); w.notify() })
			return
		}
		design.Icon(remixicon.Cpu).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.FgSecondary))
		prettyText(tr("dashboard.candidate.no_engines")).Style(s.Grow(1), s.MinWidth(160))
		design.TooltipGroup(ui.Row().Style(s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)), func() {
			outlineIconButton(remixicon.Download, tr("common.action.go_overview")).OnClick(func() { w.navigateTo("engines", ""); w.notify() })
			outlineIconButton(remixicon.Link, tr("common.action.register_local_engine")).OnClick(func() { w.openLocalEngineWizard(""); w.notify() })
		})
	})
	candidateHintStrip("candidate-no-compat-models", engineReady && len(compatModels) == 0, func() {
		design.Icon(remixicon.Box).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.FgSecondary))
		prettyText(tr("dashboard.candidate.no_compatible_models_hint")).Style(s.Grow(1), s.MinWidth(160))
		w.renderDownloadCompatibleModelsButton(w.engine, w.modelsReturnToBenchmark())
	})
}

func (w *viewState) candidateCreateDisabled(revoked, hasEligible, engineReady bool, compatCount int) bool {
	if w.environmentMissing() || !w.preflightReady() || w.busy || !engineReady || w.model == "" || compatCount == 0 {
		return true
	}
	return revoked || !hasEligible || len(w.checkedBundles()) == 0 || w.engineState.State == "orphaned" || w.localSelectionError() != ""
}

func (w *viewState) candidateFields() {
	w.verifyTaskEngines()
	w.reconcileCandidateSelection()
	t := design.TokensOf()
	renderSelectionAndMeta := func() (bool, bool, bool, []core.ModelAsset) {
		revoked, hasEligible, engineReady, compatModels := w.renderCandidateSelectionGrid()
		w.recordCandidateSelection()
		collapseReveal("candidate-verifying-engines", w.checks.Checking > 0, t.Space.Rel.Atomic, func() {
			prettyText(trf("dashboard.candidate.verifying_engines", "count", w.checks.Checking)).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
		})
		w.renderCandidateMetaStrip()
		return revoked, hasEligible, engineReady, compatModels
	}
	if w.sweepModeSwitchWithParams(func() {
		renderSelectionAndMeta()
		w.sweepSelection()
	}) {
		return
	}
	revoked, hasEligible, engineReady, compatModels := renderSelectionAndMeta()
	if w.speedSelection() {
		return
	}
	w.bundleSelection()
	w.localSelectionView()
	createDisabled := w.candidateCreateDisabled(revoked, hasEligible, engineReady, len(compatModels))
	w.renderCandidateStatusStrips(revoked, hasEligible, engineReady, compatModels)
	collapseReveal("candidate-orphan-actions", w.engineState.State == "orphaned", t.Space.Rel.Atomic, func() { w.stopOrphanButton() })
	compactNoticeReveal("candidate-battery-warning", macOSBatteryWarning(w.device.Snapshot), t.Space.Rel.Atomic, design.StateWarning, tr("dashboard.candidate.macos_battery_warning"))
	w.renderBenchmarkProcessInterference("candidate-process-interference", true, w.reusableStandalonePIDForBenchmark())
	cardDivider()
	dialogActionsRow(func() {
		primaryButton(tr("dashboard.candidate.start")).Disabled(createDisabled).OnClick(func() { w.startBenchmark(); w.notify() })
	})
}

func (w *viewState) activeRunProgressMetrics(task *core.RunTask) (float64, string) {
	value := -1.0
	label := tr("dashboard.run.waiting_progress")
	if task.PreparationStage != "" {
		label = taskLabelFor(design.ContextLocale(), *task)
	}
	p := w.runProgress
	if p == nil || p.Total == nil || *p.Total <= 0 {
		return value, label
	}
	if p.Done > 0 || p.CurrentCaseId != nil {
		value = progressValue(p.Done, p.Total)
	}
	label = trf("dashboard.run.cases_progress", "done", p.Done, "total", *p.Total)
	if phase := emptyText(p.Phase); phase != "" && p.Done == 0 && p.CurrentCaseId == nil {
		label += " · " + stateLabelFor(design.ContextLocale(), phase)
	}
	return value, label
}

func (w *viewState) activeRunHeader(task *core.RunTask, onCancel func()) {
	t := design.TokensOf()
	hWrap(t.Space.Rel.Tight, func() {
		ui.Row().Style(s.Grow(1), s.MinWidth(180), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
			if w.model != "" {
				modelIconBox(w.modelIconHint(w.model), 30, t.Radius.SM)
			} else {
				design.Icon(remixicon.Play).Style(s.Width(15), s.Height(15), s.TextColor(design.TokensOf().State.ForKind(design.StateActive)))
			}
			if bundleName := emptyText(task.Bundle); bundleName != "" {
				truncTextMiddle(bundleName, t.Type.Section, 700, t.Color.FgPrimary, false).Style(s.MaxWidth(s.Percent(100)))
			} else {
				heading(tr("dashboard.run.heading"), 3)
			}
			if w.model != "" {
				truncTextMiddle(w.model, t.Type.Caption, 400, t.Color.FgSecondary, false).Style(s.MaxWidth(s.Percent(100)))
			}
			if w.engine != "" {
				w.enginePill(w.engine)
			}
			computeBackendBadge(cmp.Or(task.Backend, w.engineComputeBackendByName(w.engine)))
			if thinkingLabel, thinkingKind, ok := taskThinkingBadge(*task); ok {
				smBadge(thinkingLabel, thinkingKind, badgeSoft)
			}
		})
		design.TooltipGroup(ui.Row().Style(s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)), func() {
			w.cancelRunGate(task.TaskId, task.State, onCancel)
		})
	})
}

func (w *viewState) activeRunElapsedStrip(task *core.RunTask, label string, value float64, embedBar bool) {
	t, p := design.TokensOf(), w.runProgress
	liveRun := task.State != "cancelling"
	var elapsedSig *ui.Signal[string]
	var elapsedStatic string
	if liveRun {
		elapsedSig, elapsedStatic = w.taskElapsedSignal(emptyText(task.StartedAt), "· ")
	}
	cardInsetWell(ui.Row().Key("run-elapsed-"+task.TaskId).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
		ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			if liveRun {
				design.DotLoader(dots.PatternEqualizer, 14, t.Color.Active.Solid, "")
			} else {
				design.StaticStatusDot(t.Color.Active.Solid)
			}
		})
		sampleTotal := int64(999)
		if p != nil && p.Total != nil && *p.Total > sampleTotal {
			sampleTotal = *p.Total
		}
		labelMinW := tabularSampleWidth(trf("dashboard.run.cases_progress", "done", sampleTotal, "total", sampleTotal), t.Type.Body, 400)
		ui.Box().Style(s.MinWidth(labelMinW), s.MaxWidth(s.Percent(100))).Children(func() {
			lbl := ui.Text(label).Style(s.FontFeatures("tnum"), s.MinWidth(0), s.SingleLine(true))
			design.TooltipIfTruncated(lbl, label, label, t.Type.Body, false)
		})
		elapsedMinW := elapsedPillMinWidth() + tabularSampleWidth("· ", t.Type.Caption, 400)
		ui.Box().Style(s.MinWidth(elapsedMinW), s.NoShrink(true)).Children(func() {
			if elapsedSig != nil {
				captionNumSignal(elapsedSig).Style(s.SingleLine(true))
			} else if elapsedStatic != "" {
				captionNum(elapsedStatic).Style(s.SingleLine(true))
			}
		})
		ui.Row().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(badgeRowMinHeight()), s.Justify(s.End), s.Align(s.Center)).Children(func() {
			if p != nil && p.CurrentCaseId != nil && *p.CurrentCaseId != "" {
				caseText := trf("detail.current_case", "case_id", *p.CurrentCaseId)
				scale := design.StateScale(design.StateActive)
				pillBg, pillBorder := scale.SubtleBg, s.Transparent
				if currentPreferences().HighContrast {
					pillBg, pillBorder = t.Color.Surface, scale.Border
				}
				pill := ui.Box().Style(
					s.MinWidth(pick(isCompactContent(640), float32(0), float32(120))),
					s.MaxWidth(s.Percent(100)), s.Shrink(1),
					s.Align(s.Center), s.Justify(s.Center),
					s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
					s.Radius(t.Radius.Full),
					s.Background(pillBg), s.BorderWidth(1), s.BorderColor(pillBorder),
				).Label(caseText)
				pill.Children(func() {
					truncTextMiddle(caseText, currentTheme().Rem(.86), 400, scale.Fg, true).Style(s.MaxWidth(s.Percent(100)))
				})
			}
		})
		if embedBar {
			ui.Row().Style(s.MinWidth(tabularSampleWidth("100%", t.Type.Section, 700)), s.NoShrink(true), s.Justify(s.End)).Children(func() {
				if value >= 0 {
					ui.Textf("%.0f%%", value*100).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.Section), s.FontFeatures("tnum"), s.TextColor(design.TokensOf().State.ForKind(design.StateActive)), s.SingleLine(true))
				}
			})
		}
	})
}

func (w *viewState) activeRunViewWithBar(task *core.RunTask, embedBar bool) {
	t, id := design.TokensOf(), task.TaskId
	value, label := w.activeRunProgressMetrics(task)
	w.activeRunHeader(task, func() {
		if w.task.stage != "" {
			w.newBenchmarkWithSelection(w.engine, w.model)
			w.notify()
			return
		}
		w.guideWork(func() (string, *core.ApiError) {
			_, e := w.cancelRunTask(id)
			return "", e
		})
		w.notify()
	})
	if embedBar {
		progressBar(value, tr("dashboard.run.progress_bar_label"))
	}
	collapseReveal("run-cancelling-notice-"+id, task.State == "cancelling", t.Space.Rel.Atomic, func() {
		prettyText(tr("dashboard.run.cancelling_notice")).Style(s.FontSize(t.Type.Caption), s.TextColor(design.TokensOf().State.ForKind(design.StateWarning)))
	})
	w.activeRunElapsedStrip(task, label, value, embedBar)
}

func (w *viewState) runViewWithBar(embedBar bool) {
	t := design.TokensOf()
	collapseReveal("run-step-failed", w.stepFailed() && w.running() == nil && !w.serviceCardVisible(), t.Space.Rel.Atomic, func() {
		heading(tr("dashboard.run.heading"), 3)
		failureView(tr("common.state.run_incomplete"), w.activeTaskFailure(), tr("dashboard.retry.completed_kept"))
	})
	if task := w.running(); task != nil {
		w.activeRunViewWithBar(task, embedBar)
		return
	}
	if !(w.stepFailed() && !w.serviceCardVisible()) {
		heading(tr("dashboard.run.heading"), 3)
	}
	hasIncomplete := slices.ContainsFunc(w.tasks, func(t core.RunTask) bool { return t.State == "failed" || t.State == "cancelled" })
	collapseReveal("run-last-incomplete", hasIncomplete, t.Space.Rel.Atomic, func() {
		prettyText(tr("dashboard.run.last_incomplete"))
	})
	b := w.active()
	if b == nil || b.NextAction == "none" {
		return
	}
	blockedMsg := ""
	if b.BlockedReason != nil {
		blockedMsg = human(*b.BlockedReason)
	}
	collapseReveal("run-blocked-reason", b.BlockedReason != nil, t.Space.Rel.Atomic, func() {
		prettyText(blockedMsg)
	})
	if blockedPlan(*b) {
		return
	}
	label := tr(pick(b.NextAction == "resume", "dashboard.run.resume_button", "dashboard.run.start_button"))
	ui.Column().Key("dashboard-run-actions").Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Group), siblingPositionTransition()).Children(func() {
		cardDivider()
		dialogActionsRow(func() {
			morphingLabelButton("dashboard-run-cta", design.ButtonPrimary, design.SizeMD, label).
				Disabled(w.busy || !w.runServiceReady(*b)).OnClick(func() {
				bundle, state, workspace := *b, w.engineState, w.progress.Workspace
				ctx, cancel := context.WithCancel(w.ctx)
				w.taskCancel = cancel
				w.guideWork(func() (string, *core.ApiError) {
					defer cancel()
					return l10n.TR("dashboard.toast.run_queued"), executeExistingBundle(ctx, bundle, workspace, state, w.service.WizardExecute)
				})
				w.notify()
			})
		})
	})
}
