package pages

import (
	"cmp"
	"fmt"

	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (w *viewState) step() int {
	if w.task.stage != "" && !(w.task.stage == "done" && w.running() != nil) {
		switch w.task.stage {
		case "prepare_candidate":
			if w.localEngine() == nil && !w.skipsLegacyDevicePreflight() && w.progress != nil && w.progress.DevicePreflight.Status == "missing" {
				return 1
			}
			return 2
		case "bind":
			return 3
		case "run":
			return 4
		case "report":
			return 5
		case "done":
			return 6
		}
	}
	if w.running() != nil {
		return 4
	}
	if w.binding || w.bindingPhase() {
		return 3
	}
	if w.progress == nil {
		return 0
	}
	if w.progress.DefaultScopeComplete {
		return 6
	}
	switch w.progress.NextAction {
	case "device_check":
		return pick(w.skipsLegacyDevicePreflight(), 2, 1)
	case "prepare_candidate":
		return 2
	case "bind":
		return 3
	case "run", "resume":
		return 4
	case "done":
		return 6
	default:
		return 5
	}
}

func (s *viewState) dashboardView(c *ui.Context) {
	if s.activeSpeedCurrent() != nil {
		s.speedTaskView(c)
		return
	}
	if s.newTaskPending {
		host := ui.Column(c.Key("new-task-pending")).FillWidth().MinHeight(240).Transition(sizeHeightTransition(c))
		show := delayedVisible(c, host, "new-task-pending", true)
		host.Children(func() {
			if show {
				card(c, tr(c, "dashboard.cancelling.title"), func() {
					ui.Text(c, tr(c, "dashboard.cancelling.body")).TextColor(c.Theme().TextMuted)
					progressBar(c, -1, tr(c, "dashboard.cancelling.progress"))
				})
			}
		})
		return
	}
	if s.needsTaskAssets() {
		s.taskAssetsView(c)
		return
	}
	t := tokens(c)
	s.workflowView(c)
	collapseReveal(c, "dashboard-retry-banner", len(s.task.start.localCandidates) > 0 && s.task.failure != nil && !s.busy, t.Space.Rel.Atomic, func() {
		noticeBanner(c, noticeBannerOptions{
			Key: "dashboard-retry-notice", Kind: stateWarning, Message: tr(c, "dashboard.retry.completed_kept"), NoTransition: true,
			Actions: func() {
				primaryIconButton(c, remixicon.RotateCw, tr(c, "dashboard.retry.button")).OnClick(s.retryBenchmark)
			},
		})
	})
	notices := s.dashboardTaskNotices()
	collapseReveal(c, "dashboard-task-notices", len(notices) > 0, t.Space.Rel.Atomic, func() {
		for _, task := range notices {
			ui.Column(c.Key("dashboard-task-notice-" + task.TaskId)).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
				ui.Text(c, taskLabel(task))
				errorRecoveryBannerInReveal(c, task.Error, nil)
			})
		}
	})
	s.inlineRunDetailView(c)
}

func workflowStepMeta(current, total int, failed bool) (string, stateKind) {
	if current >= total {
		return fmt.Sprintf("%d / %d", total, total), stateSuccess
	}
	return fmt.Sprintf("%d / %d", min(total, max(1, current+1)), total), pick(failed, stateDanger, stateActive)
}

func (s *viewState) benchmarkWorkflowSteps(c *ui.Context) ([]workflowStepItem, int, bool, string, stateKind) {
	step, failed := s.step(), s.stepFailed()
	stepText, stepKind := workflowStepMeta(step, 6, failed)
	configSummary := joinParts(appendNonEmpty(nil, s.model, s.engine))
	bindSummary := s.engineState.Endpoint
	if s.engineState.Pid > 0 && s.engineState.Endpoint != "" {
		bindSummary = fmt.Sprintf("PID %d · %s", s.engineState.Pid, s.engineState.Endpoint)
	}
	items := []workflowStepItem{
		{Label: tr(c, "common.stage.prepare")},
		{Label: tr(c, "dashboard.stage.device_check")},
		{Label: tr(c, "dashboard.stage.configure"), Summary: configSummary},
		{Label: tr(c, "common.stage.bind"), Summary: bindSummary},
		{Label: tr(c, "common.stage.run")},
		{Label: tr(c, "common.report")},
	}
	return items, step, failed, stepText, stepKind
}

func speedWorkflowSteps(c *ui.Context, current int, failed bool, r *speedTask) ([]workflowStepItem, string, stateKind) {
	stepText, stepKind := workflowStepMeta(current, 5, failed)
	var configSummary, measureSummary string
	if r != nil {
		configSummary = fmt.Sprintf("%s · %s", r.model, speedContext(r.context))
		if r.completed > 0 {
			measureSummary = trf(c, "speed.task.completed_count", "completed", r.completed)
		}
	}
	items := []workflowStepItem{
		{Label: tr(c, "common.stage.prepare"), Summary: configSummary},
		{Label: tr(c, "common.stage.bind")},
		{Label: tr(c, "speed.step.plan")},
		{Label: tr(c, "speed.step.measure"), Summary: measureSummary},
		{Label: tr(c, "speed.step.read")},
	}
	return items, stepText, stepKind
}

func (s *viewState) currentStageProgress(c *ui.Context, action string) workflowProgressInfo {
	if s.isPreparingBenchmark() {
		return workflowProgressInfo{Active: true, Value: -1, AriaLabel: tr(c, "sidebar.status.queue_preparing")}
	}
	if action == "bind" && s.engineState.State == "starting" {
		return workflowProgressInfo{Active: true, Value: -1, AriaLabel: tr(c, "dashboard.service.starting_progress")}
	}
	if task := s.running(); task != nil && (action == "run" || action == "resume") {
		val, pct, p := -1.0, "", s.runProgress
		if p != nil && p.Total != nil && *p.Total > 0 && (p.Done > 0 || p.CurrentCaseId != nil) {
			if val = progressValue(p.Done, p.Total); val >= 0 {
				pct = fmt.Sprintf("%.0f%%", val*100)
			}
		}
		return workflowProgressInfo{
			Active: true, Static: task.State == "cancelling", Value: val,
			PercentLabel: pct, AriaLabel: tr(c, "dashboard.run.progress_bar_label"),
		}
	}
	return workflowProgressInfo{}
}

func (s *viewState) stageAction() string {
	action := ""
	if s.progress != nil {
		action = pick(s.progress.DefaultScopeComplete, "done", s.progress.NextAction)
	}
	if s.running() != nil {
		action = "run"
	}
	if s.binding || s.bindingPhase() {
		action = "bind"
	}
	if s.task.stage != "" && !(s.task.stage == "done" && s.running() != nil) {
		action = s.task.stage
		if action == "prepare_candidate" && s.localEngine() == nil && !s.skipsLegacyDevicePreflight() && s.progress != nil && s.progress.DevicePreflight.Status == "missing" {
			action = "device_check"
		}
	}
	if action == "device_check" && s.skipsLegacyDevicePreflight() {
		action = "prepare_candidate"
	}
	return action
}

func (s *viewState) stageHandlesFailure(action string) bool {
	switch action {
	case "prepare_candidate":
		return s.task.failure != nil && !s.isPreparingBenchmark()
	case "bind":
		return s.stepFailed()
	case "run", "resume":
		return s.stepFailed() && (s.running() == nil || s.serviceCardVisible())
	default:
		return false
	}
}

func bundlePhaseKind(phase string) stateKind {
	switch phase {
	case "run_complete":
		return stateSuccess
	case "run_incomplete":
		return stateWarning
	default:
		return stateNeutral
	}
}

func (s *viewState) renderBundleStatusRow(c *ui.Context) {
	bundles := s.taskBundles()
	if len(bundles) == 0 {
		return
	}
	failed := s.failedBundles()
	for _, b := range bundles {
		minW := bundleStatusBadgeMinWidth(c, b.Bundle)
		if task := s.liveBundleTask(b.Bundle); task != nil {
			kind := pick(task.Queued && task.State == "starting", stateNeutral, stateActive)
			badge(c, b.Bundle+" · "+taskLabel(*task), kind, badgeOptions{Style: badgeDot}).MinWidth(minW)
			continue
		}
		if failed[b.Bundle] {
			badge(c, trf(c, "dashboard.bundle.failed_badge", "bundle", b.Bundle), stateDanger, badgeOptions{Style: badgeDot}).MinWidth(minW)
			continue
		}
		badge(c, b.Bundle+" · "+stateLabel(b.Phase), bundlePhaseKind(b.Phase), badgeOptions{Style: badgeDot}).MinWidth(minW)
	}
}

func (s *viewState) renderStageAlerts(c *ui.Context, action string) {
	failed := s.failedBundles()
	for _, b := range s.taskBundles() {
		showBlocked := s.liveBundleTask(b.Bundle) == nil && !failed[b.Bundle] && b.BlockedReason != nil &&
			!(*b.BlockedReason == "no_local_model" && s.availableTaskAssets().model && s.preparingTask())
		msg := ""
		if showBlocked {
			msg = human(*b.BlockedReason)
		}
		compactNoticeReveal(c, "stage-alert-blocked-"+b.Bundle, showBlocked, 0, pick(b.Phase == "run_incomplete", stateWarning, stateDanger), msg)
	}
	showAborted := (s.task.failure != nil || s.bindFailure != nil) && !s.stageHandlesFailure(action)
	abortedMsg := ""
	if showAborted {
		cause, _ := s.stepDiagnosis()
		code := ""
		if cause != nil {
			code = cause.Code
		}
		abortedMsg = trf(c, "dashboard.task.aborted", "reason", human(code))
	}
	compactNoticeReveal(c, "stage-alert-aborted", showAborted, 0, stateDanger, abortedMsg)
}

func (s *viewState) serviceCardVisible() bool {
	if s.running() != nil || (s.task.stage != "" && s.task.failure == nil) {
		return false
	}
	b := s.bindTarget()
	return b != nil && !blockedPlan(*b) && (b.CandidatePath != nil || b.BoundPath != nil)
}

func (s *viewState) failedBundles() map[string]bool {
	failed := map[string]bool{}
	if !s.stepFailed() {
		return failed
	}
	var names []string
	switch {
	case s.failedBundle != "":
		names = []string{s.failedBundle}
	case s.active() != nil:
		names = []string{s.active().Bundle}
	default:
		names = s.task.bundles
	}
	for _, name := range names {
		failed[name] = true
	}
	for _, b := range s.taskBundles() {
		if failed[b.Bundle] && b.Phase == "run_complete" {
			delete(failed, b.Bundle)
		}
	}
	return failed
}

func (s *viewState) isPreparingBenchmark() bool {
	if s.task.failure != nil {
		return false
	}
	return s.probingReuse || (s.busy && s.busyAction == "prepare-benchmark" && s.task.stage == "prepare_candidate")
}

func (s *viewState) renderPreparingBenchmarkView(c *ui.Context, embedBar bool) {
	t := tokens(c)
	ui.Column(c.Key("preparing-benchmark-card")).FillWidth().Gap(t.Space.Rel.Tight).Children(func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			if s.model != "" {
				ui.Row(c).MinWidth(0).MaxWidthPercent(100).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
					modelIconBox(c, s.modelIconHint(s.model), 26, t.Radius.SM)
					truncTextMiddle(c, s.model, t.Type.Section, 700, t.Color.FgPrimary, false)
				})
			}
			if s.engine != "" {
				s.enginePill(c, s.engine)
			}
			for _, bundle := range s.task.bundles {
				smBadge(c, bundle, stateNeutral, badgeOutline)
			}
			smBadge(c, tr(c, "benchmarks.badge.active_flow"), stateActive, badgeDot)
		})
		if embedBar {
			progressBar(c, -1, tr(c, "sidebar.status.queue_preparing"))
		}
	})
}

func (s *viewState) workflowView(c *ui.Context) {
	action := s.stageAction()
	configuring := action == "prepare_candidate" && !s.isPreparingBenchmark()
	speedTabSelected := configuring && s.speed != nil && s.speed.selected
	sweepTabSelected := configuring && s.speed != nil && s.speed.sweep
	altModeSelected := speedTabSelected || sweepTabSelected

	var steps []workflowStepItem
	var current int
	var failed bool
	var stepCount string
	var stepKind stateKind
	rowLabel := tr(c, "dashboard.progress.row_label")
	switch {
	case speedTabSelected:
		steps, stepCount, stepKind = speedWorkflowSteps(c, 0, false, nil)
		rowLabel = tr(c, "speed.task.progress_card")
	case sweepTabSelected:
		rowLabel = tr(c, "sweep.tab")
	case s.progress != nil:
		steps, current, failed, stepCount, stepKind = s.benchmarkWorkflowSteps(c)
	}

	var modeSwitch, subHeader func()
	if configuring && s.speed != nil {
		modeSwitch = func() { s.speedTypeSwitch(c) }
	}
	if !altModeSelected && !configuring && s.progress != nil {
		bundles := s.taskBundles()
		if len(bundles) > 1 || (len(bundles) == 1 && (s.running() == nil || action != "run")) {
			subHeader = func() { s.renderBundleStatusRow(c) }
		}
	}
	var prog workflowProgressInfo
	if !altModeSelected {
		prog = s.currentStageProgress(c, action)
	}

	pipelineCard(c, pipelineCardOptions{
		Key: "workspace-progress-card", ModeSwitch: modeSwitch, Steps: steps, Current: current, Failed: failed,
		RowLabel: rowLabel, StepCount: stepCount, StepKind: stepKind, Progress: prog, SubHeader: subHeader,
		Body: func(embedBar bool) {
			if !altModeSelected && s.progress != nil {
				s.renderStageAlerts(c, action)
			}
			s.renderStageBody(c, action, embedBar)
		},
	})
}

func (s *viewState) renderStageBody(c *ui.Context, action string, embedBar bool) {
	t := tokens(c)
	switch action {
	case "device_check":
		s.checkWorkspaceDevice()
		hWrap(c, t.Space.Rel.Tight, func() {
			ui.Text(c, tr(c, "dashboard.device_check.running")).Grow(1).MinWidth(0)
			outlineIconButton(c, remixicon.Cpu, tr(c, "dashboard.device_check.open_device")).OnClick(func() {
				s.openOverviewHardwareDetails()
				s.navigateTo("overview", "")
			})
		})
	case "prepare_candidate":
		if s.isPreparingBenchmark() {
			s.renderPreparingBenchmarkView(c, embedBar)
			return
		}
		collapseReveal(c, "dashboard-configure-failure", s.task.failure != nil && (s.speed == nil || (!s.speed.selected && !s.speed.sweep)), t.Space.Rel.Atomic, func() {
			failureView(c, tr(c, "dashboard.stage.configure_failed"), s.task.failure, tr(c, "dashboard.retry.completed_kept"))
		})
		s.candidateFields(c)
	case "bind":
		s.serviceViewWithBar(c, embedBar)
	case "run", "resume":
		collapseReveal(c, "dashboard-run-service-view", s.serviceCardVisible(), t.Space.Rel.Group, func() {
			s.serviceViewWithBar(c, embedBar)
			cardDivider(c)
		})
		s.runViewWithBar(c, embedBar)
	case "report":
		if s.task.stage != "" {
			ui.Text(c, tr(c, "dashboard.report.generating"))
		} else {
			hWrap(c, t.Space.Rel.Tight, func() {
				ui.Text(c, tr(c, "dashboard.report.open_hint")).Grow(1).MinWidth(0)
				primaryIconButton(c, remixicon.Eye, tr(c, "common.action.view_report")).OnClick(func() { s.selected = "reports" })
			})
		}
	case "done":
		s.completionView(c)
	default:
		ui.Text(c, cmp.Or(pick(s.progress == nil, tr(c, "dashboard.progress.unreadable"), ""), trf(c, "dashboard.progress.unknown_stage", "stage", action)))
	}
}
