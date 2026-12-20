package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"

	"github.com/egoist/mygo/style"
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

func (s *viewState) dashboardView() {
	if s.activeSpeedCurrent() != nil {
		s.speedTaskView()
		return
	}
	if s.newTaskPending {
		host := ui.Column().Key("new-task-pending").Style(style.Width(style.Fill), style.MinHeight(240), sizeHeightTransition())
		show := delayedVisible(host, "new-task-pending", true)
		host.Children(func() {
			if show {
				card(tr("dashboard.cancelling.title"), func() {
					ui.Text(tr("dashboard.cancelling.body")).Style(style.TextColor(style.Palette.TextMuted))
					progressBar(-1, tr("dashboard.cancelling.progress"))
				})
			}
		})
		return
	}
	if s.needsTaskAssets() {
		s.taskAssetsView()
		return
	}
	t := design.TokensOf()
	s.workflowView()
	collapseReveal("dashboard-retry-banner", len(s.task.start.localCandidates) > 0 && s.task.failure != nil && !s.busy, t.Space.Rel.Atomic, func() {
		noticeBanner(noticeBannerOptions{
			Key: "dashboard-retry-notice", Kind: design.StateWarning, Message: tr("dashboard.retry.completed_kept"), NoTransition: true,
			Actions: func() {
				primaryIconButton(remixicon.RotateCw, tr("dashboard.retry.button")).OnClick(func() { s.retryBenchmark(); s.notify() })
			},
		})
	})
	notices := s.dashboardTaskNotices()
	collapseReveal("dashboard-task-notices", len(notices) > 0, t.Space.Rel.Atomic, func() {
		for _, task := range notices {
			ui.Column().Key("dashboard-task-notice-"+task.TaskId).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Text(taskLabel(task))
				errorRecoveryBannerInReveal(task.Error, nil)
			})
		}
	})
	s.inlineRunDetailView()
}

func workflowStepMeta(current, total int, failed bool) (string, design.StateKind) {
	if current >= total {
		return fmt.Sprintf("%d / %d", total, total), design.StateSuccess
	}
	return fmt.Sprintf("%d / %d", min(total, max(1, current+1)), total), pick(failed, design.StateDanger, design.StateActive)
}

func (s *viewState) benchmarkWorkflowSteps() ([]design.WorkflowStepItem, int, bool, string, design.StateKind) {
	step, failed := s.step(), s.stepFailed()
	stepText, stepKind := workflowStepMeta(step, 6, failed)
	configSummary := joinParts(appendNonEmpty(nil, s.model, s.engine))
	bindSummary := s.engineState.Endpoint
	if s.engineState.Pid > 0 && s.engineState.Endpoint != "" {
		bindSummary = fmt.Sprintf("PID %d · %s", s.engineState.Pid, s.engineState.Endpoint)
	}
	items := []design.WorkflowStepItem{
		{Label: tr("common.stage.prepare")},
		{Label: tr("dashboard.stage.device_check")},
		{Label: tr("dashboard.stage.configure"), Summary: configSummary},
		{Label: tr("common.stage.bind"), Summary: bindSummary},
		{Label: tr("common.stage.run")},
		{Label: tr("common.report")},
	}
	return items, step, failed, stepText, stepKind
}

func speedWorkflowSteps(current int, failed bool, r *speedTask) ([]design.WorkflowStepItem, string, design.StateKind) {
	stepText, stepKind := workflowStepMeta(current, 5, failed)
	var configSummary, measureSummary string
	if r != nil {
		configSummary = fmt.Sprintf("%s · %s", r.model, speedContext(r.context))
		if r.completed > 0 {
			measureSummary = trf("speed.task.completed_count", "completed", r.completed)
		}
	}
	items := []design.WorkflowStepItem{
		{Label: tr("common.stage.prepare"), Summary: configSummary},
		{Label: tr("common.stage.bind")},
		{Label: tr("speed.step.plan")},
		{Label: tr("speed.step.measure"), Summary: measureSummary},
		{Label: tr("speed.step.read")},
	}
	return items, stepText, stepKind
}

func (s *viewState) currentStageProgress(action string) design.WorkflowProgressInfo {
	if s.isPreparingBenchmark() {
		return design.WorkflowProgressInfo{Active: true, Value: -1, AriaLabel: tr("sidebar.status.queue_preparing")}
	}
	if action == "bind" && s.engineState.State == "starting" {
		return design.WorkflowProgressInfo{Active: true, Value: -1, AriaLabel: tr("dashboard.service.starting_progress")}
	}
	if task := s.running(); task != nil && (action == "run" || action == "resume") {
		val, pct, p := -1.0, "", s.runProgress
		if p != nil && p.Total != nil && *p.Total > 0 && (p.Done > 0 || p.CurrentCaseId != nil) {
			if val = progressValue(p.Done, p.Total); val >= 0 {
				pct = fmt.Sprintf("%.0f%%", val*100)
			}
		}
		return design.WorkflowProgressInfo{
			Active: true, Static: task.State == "cancelling", Value: val,
			PercentLabel: pct, AriaLabel: tr("dashboard.run.progress_bar_label"),
		}
	}
	return design.WorkflowProgressInfo{}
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

func bundlePhaseKind(phase string) design.StateKind {
	switch phase {
	case "run_complete":
		return design.StateSuccess
	case "run_incomplete":
		return design.StateWarning
	default:
		return design.StateNeutral
	}
}

func (s *viewState) renderBundleStatusRow() {
	bundles := s.taskBundles()
	if len(bundles) == 0 {
		return
	}
	failed := s.failedBundles()
	for _, b := range bundles {
		minW := bundleStatusBadgeMinWidth(b.Bundle)
		if task := s.liveBundleTask(b.Bundle); task != nil {
			kind := pick(task.Queued && task.State == "starting", design.StateNeutral, design.StateActive)
			badge(b.Bundle+" · "+taskLabel(*task), kind, badgeOptions{Style: badgeDot}).Style(style.MinWidth(minW))
			continue
		}
		if failed[b.Bundle] {
			badge(trf("dashboard.bundle.failed_badge", "bundle", b.Bundle), design.StateDanger, badgeOptions{Style: badgeDot}).Style(style.MinWidth(minW))
			continue
		}
		badge(b.Bundle+" · "+stateLabel(b.Phase), bundlePhaseKind(b.Phase), badgeOptions{Style: badgeDot}).Style(style.MinWidth(minW))
	}
}

func (s *viewState) renderStageAlerts(action string) {
	failed := s.failedBundles()
	for _, b := range s.taskBundles() {
		showBlocked := s.liveBundleTask(b.Bundle) == nil && !failed[b.Bundle] && b.BlockedReason != nil &&
			!(*b.BlockedReason == "no_local_model" && s.availableTaskAssets().model && s.preparingTask())
		msg := ""
		if showBlocked {
			msg = human(*b.BlockedReason)
		}
		compactNoticeReveal("stage-alert-blocked-"+b.Bundle, showBlocked, 0, pick(b.Phase == "run_incomplete", design.StateWarning, design.StateDanger), msg)
	}
	showAborted := (s.task.failure != nil || s.bindFailure != nil) && !s.stageHandlesFailure(action)
	abortedMsg := ""
	if showAborted {
		cause, _ := s.stepDiagnosis()
		code := ""
		if cause != nil {
			code = cause.Code
		}
		abortedMsg = trf("dashboard.task.aborted", "reason", human(code))
	}
	compactNoticeReveal("stage-alert-aborted", showAborted, 0, design.StateDanger, abortedMsg)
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

func (s *viewState) renderPreparingBenchmarkView(embedBar bool) {
	t := design.TokensOf()
	ui.Column().Key("preparing-benchmark-card").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight)).Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			if s.model != "" {
				ui.Row().Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
					modelIconBox(s.modelIconHint(s.model), 26, t.Radius.SM)
					truncTextMiddle(s.model, t.Type.Section, 700, t.Color.FgPrimary, false)
				})
			}
			if s.engine != "" {
				s.enginePill(s.engine)
			}
			for _, bundle := range s.task.bundles {
				smBadge(bundle, design.StateNeutral, badgeOutline)
			}
			smBadge(tr("benchmarks.badge.active_flow"), design.StateActive, badgeDot)
		})
		if embedBar {
			progressBar(-1, tr("sidebar.status.queue_preparing"))
		}
	})
}

func (s *viewState) workflowView() {
	action := s.stageAction()
	configuring := action == "prepare_candidate" && !s.isPreparingBenchmark()
	speedTabSelected := configuring && s.speed != nil && s.speed.selected
	sweepTabSelected := configuring && s.speed != nil && s.speed.sweep
	altModeSelected := speedTabSelected || sweepTabSelected

	var steps []design.WorkflowStepItem
	var current int
	var failed bool
	var stepCount string
	var stepKind design.StateKind
	rowLabel := tr("dashboard.progress.row_label")
	switch {
	case speedTabSelected:
		steps, stepCount, stepKind = speedWorkflowSteps(0, false, nil)
		rowLabel = tr("speed.task.progress_card")
	case sweepTabSelected:
		rowLabel = tr("sweep.tab")
	case s.progress != nil:
		steps, current, failed, stepCount, stepKind = s.benchmarkWorkflowSteps()
	}

	var modeSwitch, subHeader func()
	if configuring && s.speed != nil {
		modeSwitch = func() { s.speedTypeSwitch() }
	}
	if !altModeSelected && !configuring && s.progress != nil {
		bundles := s.taskBundles()
		if len(bundles) > 1 || (len(bundles) == 1 && (s.running() == nil || action != "run")) {
			subHeader = func() { s.renderBundleStatusRow() }
		}
	}
	var prog design.WorkflowProgressInfo
	if !altModeSelected {
		prog = s.currentStageProgress(action)
	}

	pipelineCard(design.PipelineCardOptions{
		Key: "workspace-progress-card", ModeSwitch: modeSwitch, Steps: steps, Current: current, Failed: failed,
		RowLabel: rowLabel, StepCount: stepCount, StepKind: stepKind, Progress: prog, SubHeader: subHeader,
		Body: func(embedBar bool) {
			if !altModeSelected && s.progress != nil {
				s.renderStageAlerts(action)
			}
			s.renderStageBody(action, embedBar)
		},
	})
}

func (s *viewState) renderStageBody(action string, embedBar bool) {
	t := design.TokensOf()
	switch action {
	case "device_check":
		s.checkWorkspaceDevice()
		hWrap(t.Space.Rel.Tight, func() {
			ui.Text(tr("dashboard.device_check.running")).Style(style.Grow(1), style.MinWidth(0))
			outlineIconButton(remixicon.Cpu, tr("dashboard.device_check.open_device")).OnClick(func() {
				s.openOverviewHardwareDetails()
				s.navigateTo("overview", "")
				s.notify()
			})
		})
	case "prepare_candidate":
		if s.isPreparingBenchmark() {
			s.renderPreparingBenchmarkView(embedBar)
			return
		}
		collapseReveal("dashboard-configure-failure", s.task.failure != nil && (s.speed == nil || (!s.speed.selected && !s.speed.sweep)), t.Space.Rel.Atomic, func() {
			failureView(tr("dashboard.stage.configure_failed"), s.task.failure, tr("dashboard.retry.completed_kept"))
		})
		s.candidateFields()
	case "bind":
		s.serviceViewWithBar(embedBar)
	case "run", "resume":
		collapseReveal("dashboard-run-service-view", s.serviceCardVisible(), t.Space.Rel.Group, func() {
			s.serviceViewWithBar(embedBar)
			cardDivider()
		})
		s.runViewWithBar(embedBar)
	case "report":
		if s.task.stage != "" {
			ui.Text(tr("dashboard.report.generating"))
		} else {
			hWrap(t.Space.Rel.Tight, func() {
				ui.Text(tr("dashboard.report.open_hint")).Style(style.Grow(1), style.MinWidth(0))
				primaryIconButton(remixicon.Eye, tr("common.action.view_report")).OnClick(func() { s.selected = "reports"; s.notify() })
			})
		}
	case "done":
		s.completionView()
	default:
		ui.Text(cmp.Or(pick(s.progress == nil, tr("dashboard.progress.unreadable"), ""), trf("dashboard.progress.unknown_stage", "stage", action)))
	}
}
