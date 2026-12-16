package pages

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func (w *viewState) engineChoices(c *ui.Context) ([]components.NativeSelectOption[string], bool, bool) {
	var eligible []string
	for _, e := range orderEnginesWithinTracks(w.registry.Engines) {
		el := w.eligibility(e.Name)
		if el.State == core.EngineCheckEligible || (!w.checks.Supported && el.State != core.EngineCheckIneligible) {
			eligible = append(eligible, e.Name)
		}
	}
	var options []components.NativeSelectOption[string]
	if w.engine == "" && len(eligible) > 0 {
		options = append(options, components.NativeSelectOption[string]{Value: "", Label: tr(c, "dashboard.candidate.select_engine"), Disabled: true})
	}
	listed := false
	for _, name := range eligible {
		options = append(options, components.NativeSelectOption[string]{
			Value: name, Label: computeBackendChoiceLabel(name, w.engineComputeBackendByName(name)),
		})
		listed = listed || name == w.engine
	}
	revoked := false
	if w.engine != "" && !listed {
		el := w.eligibility(w.engine)
		revoked = el.State == core.EngineCheckIneligible
		suffix := tr(c, pick(revoked, "dashboard.engine.ineligible_suffix", "dashboard.engine.checking_suffix"))
		options = append(options, components.NativeSelectOption[string]{
			Value: w.engine, Label: computeBackendChoiceLabel(w.engine, w.engineComputeBackendByName(w.engine)) + suffix, Disabled: true,
		})
	}
	return options, revoked, len(eligible) > 0
}

func candidateHintStrip(c *ui.Context, key string, show bool, body func()) {
	t := tokens(c)
	collapseReveal(c, key, show, t.Space.Rel.Atomic, func() {
		applyMaterial(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
			Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).Children(body)
	})
}

func (w *viewState) renderCandidateSelectionGrid(c *ui.Context) (revoked, hasEligible, engineReady bool, compatModels []core.ModelAsset) {
	t := tokens(c)
	engineOptions, revoked, hasEligible := w.engineChoices(c)
	engineHint := pick(!w.checks.Supported, tr(c, "common.cli_outdated_verify_hint"), "")
	ui.Grid(c).FillWidth().Columns(pick(compactLayout(c), 1, 2)).Gap(t.Space.Rel.Group).Children(func() {
		prevEngine := w.engine
		if len(engineOptions) == 0 {
			disabledSelectFieldStableHint(c, tr(c, "common.engine"), engineHint, tr(c, "dashboard.candidate.select_engine"))
		} else {
			w.engineSelectField(c, "candidate-engine-select", tr(c, "common.engine"), engineHint, &w.engine, engineOptions)
		}
		if w.engine != prevEngine {
			w.skipAutoModelAdopt = false
			w.reconcileModelOnEngineChange(prevEngine)
			engineOptions, revoked, hasEligible = w.engineChoices(c)
		}
		engineReady = w.hasSelectedUsableEngine()
		compatModels = w.compatibleModelsForSelectedEngine()
		w.renderCandidateModelField(c, engineReady, compatModels)
	})
	return revoked, hasEligible, engineReady, compatModels
}

func (w *viewState) renderCandidateModelField(c *ui.Context, engineReady bool, compatModels []core.ModelAsset) {
	switch {
	case !engineReady:
		disabledSelectFieldStableHint(c, tr(c, "dashboard.candidate.model"), "", tr(c, "dashboard.candidate.select_engine_first"))
	case len(compatModels) == 0:
		disabledSelectFieldStableHint(c, tr(c, "dashboard.candidate.model"), "", tr(c, "dashboard.candidate.no_compatible_models"))
	default:
		modelOptions := make([]components.NativeSelectOption[string], 0, len(compatModels)+1)
		if w.model == "" {
			modelOptions = append(modelOptions, components.NativeSelectOption[string]{Value: "", Label: tr(c, "dashboard.candidate.select_model"), Disabled: true})
		}
		for _, m := range compatModels {
			modelOptions = append(modelOptions, components.NativeSelectOption[string]{Value: m.Name, Label: modelLabel(m)})
		}
		w.modelSelectField(c, "candidate-model-select", tr(c, "dashboard.candidate.model"), "", &w.model, modelOptions)
	}
}

func (w *viewState) renderCandidateMetaStrip(c *ui.Context) {
	t := tokens(c)
	meta := w.modelMetadata(w.model)
	summary := ""
	if w.speed == nil || (!w.speed.selected && !w.speed.sweep) {
		summary = launchSummaryLine(w)
	}
	candidateHintStrip(c, "candidate-meta-strip", meta != "" || summary != "", func() {
		if w.model != "" {
			modelIconBox(c, w.modelIconHint(w.model), 28, t.Radius.SM)
		}
		if meta != "" {
			ui.Text(c, meta).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgPrimary)
		}
		if summary != "" {
			if meta != "" {
				tertiaryCaption(c, "·").Shrink(0).SingleLine()
			}
			prettyText(c, summary).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		}
	})
}

func (w *viewState) renderCandidateStatusStrips(c *ui.Context, revoked, hasEligible, engineReady bool, compatModels []core.ModelAsset) {
	t := tokens(c)
	candidateHintStrip(c, "candidate-engine-revoked", revoked, func() {
		el := w.eligibility(w.engine)
		statusBadge(c, tr(c, "dashboard.candidate.revoked_badge"), stateColor(c, stateWarning))
		prettyText(c, trf(c, "dashboard.candidate.revoked_reason", "engine", w.engine, "reason", human(el.Reason))).Grow(1).MinWidth(160)
		outlineIconButton(c, remixicon.Cpu, tr(c, "dashboard.candidate.view_engines")).OnClick(func() { w.navigateTo("engines", "") })
	})
	candidateHintStrip(c, "candidate-no-eligible-engine", !revoked && !hasEligible && w.checks.Checking == 0 && !w.engineVerifyPending, func() {
		if badName, badEl, ok := w.firstIneligibleEngine(); ok {
			statusBadge(c, tr(c, "common.unavailable"), stateColor(c, stateWarning))
			prettyText(c, badName+" · "+human(badEl.Reason)).Grow(1).MinWidth(160)
			outlineIconButton(c, remixicon.Cpu, tr(c, "dashboard.candidate.view_engines")).OnClick(func() { w.navigateTo("engines", "") })
			return
		}
		components.Icon(c, remixicon.Cpu).Size(14, 14).TextColor(t.Color.FgSecondary)
		prettyText(c, tr(c, "dashboard.candidate.no_engines")).Grow(1).MinWidth(160)
		studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
			outlineIconButton(c, remixicon.Download, tr(c, "common.action.go_overview")).OnClick(func() { w.navigateTo("engines", "") })
			outlineIconButton(c, remixicon.Link, tr(c, "common.action.register_local_engine")).OnClick(func() { w.openLocalEngineWizard("") })
		})
	})
	candidateHintStrip(c, "candidate-no-compat-models", engineReady && len(compatModels) == 0, func() {
		components.Icon(c, remixicon.Box).Size(14, 14).TextColor(t.Color.FgSecondary)
		prettyText(c, tr(c, "dashboard.candidate.no_compatible_models_hint")).Grow(1).MinWidth(160)
		outlineIconButton(c, remixicon.Download, tr(c, "common.action.download_model")).OnClick(func() { w.navigateTo("models", "") })
	})
}

func (w *viewState) candidateCreateDisabled(revoked, hasEligible, engineReady bool, compatCount int) bool {
	if w.environmentMissing() || !w.preflightReady() || w.busy || !engineReady || w.model == "" || compatCount == 0 {
		return true
	}
	return revoked || !hasEligible || len(w.checkedBundles()) == 0 || w.engineState.State == "orphaned" || w.localSelectionError() != ""
}

func (w *viewState) candidateFields(c *ui.Context) {
	w.verifyTaskEngines()
	w.reconcileCandidateSelection()
	t := tokens(c)
	renderSelectionAndMeta := func() (bool, bool, bool, []core.ModelAsset) {
		revoked, hasEligible, engineReady, compatModels := w.renderCandidateSelectionGrid(c)
		w.recordCandidateSelection()
		collapseReveal(c, "candidate-verifying-engines", w.checks.Checking > 0, t.Space.Rel.Atomic, func() {
			prettyText(c, trf(c, "dashboard.candidate.verifying_engines", "count", w.checks.Checking)).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		})
		w.renderCandidateMetaStrip(c)
		return revoked, hasEligible, engineReady, compatModels
	}
	if w.sweepModeSwitchWithParams(c, func() {
		renderSelectionAndMeta()
		w.sweepSelection(c)
	}) {
		return
	}
	revoked, hasEligible, engineReady, compatModels := renderSelectionAndMeta()
	if w.speedSelection(c) {
		return
	}
	w.bundleSelection(c)
	w.localSelectionView(c)
	createDisabled := w.candidateCreateDisabled(revoked, hasEligible, engineReady, len(compatModels))
	w.renderCandidateStatusStrips(c, revoked, hasEligible, engineReady, compatModels)
	collapseReveal(c, "candidate-orphan-actions", w.engineState.State == "orphaned", t.Space.Rel.Atomic, func() { w.stopOrphanButton(c) })
	compactNoticeReveal(c, "candidate-battery-warning", macOSBatteryWarning(w.device.Snapshot), t.Space.Rel.Atomic, stateWarning, tr(c, "dashboard.candidate.macos_battery_warning"))
	w.renderBenchmarkProcessInterference(c, "candidate-process-interference", true, w.reusableStandalonePIDForBenchmark())
	cardDivider(c)
	dialogActionsRow(c, func() {
		primaryButton(c, tr(c, "dashboard.candidate.start")).Disabled(createDisabled).OnClick(w.startBenchmark)
	})
}

func (w *viewState) activeRunProgressMetrics(c *ui.Context, task *core.RunTask) (float64, string) {
	value := -1.0
	label := tr(c, "dashboard.run.waiting_progress")
	if task.PreparationStage != "" {
		label = taskLabelFor(contextLocale(c), *task)
	}
	p := w.runProgress
	if p == nil || p.Total == nil || *p.Total <= 0 {
		return value, label
	}
	if p.Done > 0 || p.CurrentCaseId != nil {
		value = progressValue(p.Done, p.Total)
	}
	label = trf(c, "dashboard.run.cases_progress", "done", p.Done, "total", *p.Total)
	if phase := emptyText(p.Phase); phase != "" && p.Done == 0 && p.CurrentCaseId == nil {
		label += " · " + stateLabelFor(contextLocale(c), phase)
	}
	return value, label
}

func (w *viewState) activeRunHeader(c *ui.Context, task *core.RunTask) bool {
	t := tokens(c)
	var cancelConfirmed bool
	hWrap(c, t.Space.Rel.Tight, func() {
		ui.Row(c).Grow(1).MinWidth(180).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			if w.model != "" {
				modelIconBox(c, w.modelIconHint(w.model), 30, t.Radius.SM)
			} else {
				components.Icon(c, remixicon.Play).Size(15, 15).TextColor(stateColor(c, stateActive))
			}
			if bundleName := emptyText(task.Bundle); bundleName != "" {
				truncTextMiddle(c, bundleName, t.Type.Section, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
			} else {
				heading(c, tr(c, "dashboard.run.heading"), 3)
			}
			if w.model != "" {
				truncTextMiddle(c, w.model, t.Type.Caption, 400, t.Color.FgSecondary, false).MaxWidthPercent(100)
			}
			if w.engine != "" {
				w.enginePill(c, w.engine)
			}
			computeBackendBadge(c, cmp.Or(task.Backend, w.engineComputeBackendByName(w.engine)))
			if thinkingLabel, thinkingKind, ok := taskThinkingBadge(c, *task); ok {
				smBadge(c, thinkingLabel, thinkingKind, badgeSoft)
			}
		})
		studioTooltipGroup(c, ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
			cancelConfirmed = w.cancelRunGate(c, task.TaskId, task.State)
		})
	})
	return cancelConfirmed
}

func (w *viewState) activeRunElapsedStrip(c *ui.Context, task *core.RunTask, label string, value float64, embedBar bool) {
	t, p := tokens(c), w.runProgress
	liveRun := task.State != "cancelling"
	elapsed := ""
	if liveRun {
		elapsed = w.formatTaskElapsed(c, emptyText(task.StartedAt))
	}
	applyMaterial(c, ui.Row(c.Key("run-elapsed-"+task.TaskId)).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), materialSunken).Children(func() {
		ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if liveRun {
				dotLoader(c, dots.PatternEqualizer, 14, t.Color.Active.Solid, "")
			} else {
				staticStatusDot(c, t.Color.Active.Solid)
			}
		})
		sampleTotal := int64(999)
		if p != nil && p.Total != nil && *p.Total > sampleTotal {
			sampleTotal = *p.Total
		}
		labelMinW := tabularSampleWidth(c, trf(c, "dashboard.run.cases_progress", "done", sampleTotal, "total", sampleTotal), t.Type.Body, 400)
		ui.Box(c).MinWidth(labelMinW).MaxWidthPercent(100).Children(func() {
			lbl := ui.Text(c, label).FontFeatures("tnum").MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, lbl, label, label, t.Type.Body, false)
		})
		elapsedMinW := elapsedPillMinWidth(c) + tabularSampleWidth(c, "· ", t.Type.Caption, 400)
		ui.Box(c).MinWidth(elapsedMinW).Shrink(0).Children(func() {
			if elapsed != "" {
				captionNum(c, "· "+elapsed).SingleLine()
			}
		})
		ui.Row(c).Grow(1).MinWidth(0).MinHeight(badgeRowMinHeight(c)).Justify(ui.End).AlignItems(ui.Center).Children(func() {
			if p != nil && p.CurrentCaseId != nil && *p.CurrentCaseId != "" {
				caseText := trf(c, "detail.current_case", "case_id", *p.CurrentCaseId)
				scale := stateScale(c, stateActive)
				pill := ui.Box(c).MinWidth(pick(compactLayout(c), float32(0), float32(120))).MaxWidthPercent(100).Shrink(1).
					AlignItems(ui.Center).Justify(ui.Center).
					Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Radius(t.Radius.Full).Label(caseText)
				if c.Preferences().HighContrast {
					pill.Background(t.Color.Surface).Border(1, scale.Border)
				} else {
					pill.Background(scale.SubtleBg).Border(1, ui.Color{})
				}
				pill.Children(func() {
					truncTextMiddle(c, caseText, c.Theme().Rem(.86), 400, scale.Fg, true).MaxWidthPercent(100)
				})
			}
		})
		if embedBar {
			ui.Row(c).MinWidth(tabularSampleWidth(c, "100%", t.Type.Section, 700)).Shrink(0).Justify(ui.End).Children(func() {
				if value >= 0 {
					ui.Text(c, fmt.Sprintf("%.0f%%", value*100)).Bold().FontSize(t.Type.Section).FontFeatures("tnum").TextColor(stateColor(c, stateActive)).SingleLine()
				}
			})
		}
	})
}

func (w *viewState) activeRunViewWithBar(c *ui.Context, task *core.RunTask, embedBar bool) {
	t, id := tokens(c), task.TaskId
	value, label := w.activeRunProgressMetrics(c, task)
	cancelConfirmed := w.activeRunHeader(c, task)
	if embedBar {
		progressBar(c, value, tr(c, "dashboard.run.progress_bar_label"))
	}
	collapseReveal(c, "run-cancelling-notice-"+id, task.State == "cancelling", t.Space.Rel.Atomic, func() {
		prettyText(c, tr(c, "dashboard.run.cancelling_notice")).FontSize(t.Type.Caption).TextColor(stateColor(c, stateWarning))
	})
	w.activeRunElapsedStrip(c, task, label, value, embedBar)
	if !cancelConfirmed {
		return
	}
	if w.task.stage != "" {
		w.newBenchmarkWithSelection(w.engine, w.model)
		return
	}
	w.guideWork(func() (string, *core.ApiError) {
		_, e := w.cancelRunTask(id)
		return "", e
	})
}

func (w *viewState) runViewWithBar(c *ui.Context, embedBar bool) {
	t := tokens(c)
	collapseReveal(c, "run-step-failed", w.stepFailed() && w.running() == nil && !w.serviceCardVisible(), t.Space.Rel.Atomic, func() {
		heading(c, tr(c, "dashboard.run.heading"), 3)
		failureView(c, tr(c, "common.state.run_incomplete"), w.activeTaskFailure(), tr(c, "dashboard.retry.completed_kept"))
	})
	if task := w.running(); task != nil {
		w.activeRunViewWithBar(c, task, embedBar)
		return
	}
	if !(w.stepFailed() && !w.serviceCardVisible()) {
		heading(c, tr(c, "dashboard.run.heading"), 3)
	}
	hasIncomplete := slices.ContainsFunc(w.tasks, func(t core.RunTask) bool { return t.State == "failed" || t.State == "cancelled" })
	collapseReveal(c, "run-last-incomplete", hasIncomplete, t.Space.Rel.Atomic, func() {
		prettyText(c, tr(c, "dashboard.run.last_incomplete"))
	})
	b := w.active()
	if b == nil || b.NextAction == "none" {
		return
	}
	blockedMsg := ""
	if b.BlockedReason != nil {
		blockedMsg = human(*b.BlockedReason)
	}
	collapseReveal(c, "run-blocked-reason", b.BlockedReason != nil, t.Space.Rel.Atomic, func() {
		prettyText(c, blockedMsg)
	})
	if blockedPlan(*b) {
		return
	}
	label := tr(c, pick(b.NextAction == "resume", "dashboard.run.resume_button", "dashboard.run.start_button"))
	ui.Column(c.Key("dashboard-run-actions")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Transition(siblingPositionTransition(c)).Children(func() {
		cardDivider(c)
		dialogActionsRow(c, func() {
			morphingLabelButton(c, "dashboard-run-cta", components.ButtonPrimary, sizeMD, label).
				Disabled(w.busy || !w.runServiceReady(*b)).OnClick(func() {
				bundle, state, workspace := *b, w.engineState, w.progress.Workspace
				ctx, cancel := context.WithCancel(w.ctx)
				w.taskCancel = cancel
				w.guideWork(func() (string, *core.ApiError) {
					defer cancel()
					return l10n.TR("dashboard.toast.run_queued"), executeExistingBundle(ctx, bundle, workspace, state, w.service.WizardExecute)
				})
			})
		})
	})
}
