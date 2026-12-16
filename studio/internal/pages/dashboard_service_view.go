package pages

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

var openLogPathFunc = core.OpenPathInOS

func (w *viewState) openEngineLogFile(logPath string) {
	target := logPath
	if w.service != nil && !filepath.IsAbs(target) {
		if resolved, err := w.service.ResolveEngineLogPath(target); err == nil {
			target = resolved
		}
	}
	if err := openLogPathFunc(target); err != nil {
		w.failure = &core.ApiError{Code: "io_error", Message: l10n.TRf("common.open_log_failed", "error", err.Error())}
		w.failurePage = w.selected
	}
}

func (w *viewState) engineLogDiagnosticsView(c *ui.Context) {
	t := tokens(c)
	logPath := w.engineState.LogPath
	ui.Column(c.Key("engine-log-diagnostics")).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
		componentFoldKeyed(c, "engine-log-tail", tr(c, "dashboard.engine_log.tail_fold"), func() {
			body := ui.Column(c.Key("engine-log-tail-body")).FillWidth().MinWidth(0).Transition(sizeHeightTransition(c))
			if strings.TrimSpace(logPath) == "" {
				body.Children(func() { secondaryCaption(c, tr(c, "dashboard.engine_log.empty")) })
				return
			}
			svc := w.service
			tail, err, loaded := w.cachedLogTail("engine:"+logPath, func() (string, error) {
				if svc != nil {
					return svc.EngineLogTail(logPath, 20)
				}
				return core.ReadLogTail(logPath, 20)
			})
			liveTail := !loaded || w.engineState.State == "starting"
			logBuf := w.streams.Sync(c, "log-engine-"+logPath, design.StreamConfig{
				Effect: design.StreamEffectPixelTrail,
				Unit:   design.StreamUnitLetter,
			}, tail, liveTail)
			follow := ui.Local(body, "follow", func() streamFollowState { return streamFollowState{} })
			if !loaded {
				body.MinHeight(120).AlignItems(ui.Center).Justify(ui.Center)
			}
			body.Children(func() {
				if !loaded {
					design.StreamWaitIndicator(c, design.StreamWaitOptions{
						Key:     "engine-log-" + logPath,
						Label:   tr(c, "reports.list.loading"),
						Font:    ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500},
						Ink:     t.Color.FgPrimary,
						Dark:    c.Theme().Dark,
						Reduced: !motionAnimated(c),
						Buffer:  logBuf,
					})
					return
				}
				if err != nil {
					ui.Text(c, trf(c, "dashboard.engine_log.read_failed", "error", err.Error())).FontSize(t.Type.Caption).TextColor(stateColor(c, stateDanger))
					return
				}
				if tail == "" {
					secondaryCaption(c, tr(c, "dashboard.engine_log.empty"))
					return
				}
				visible := logBuf.VisibleText()
				follow.sync(logBuf.Streaming() || !logBuf.Settled())
				ui.Box(c).FillWidth().MaxHeight(260).Busy(logBuf.Streaming() || !logBuf.Settled()).Children(func() {
					applyMaterial(c, ui.Scroll(c.Key("engine-log-tail-scroll")).TrackScroll(&follow.scroll).FillWidth().MaxHeight(260), materialSunken).
						Label(tr(c, "dashboard.engine_log.tail_label")).Children(func() {
						ui.Column(c).FillWidth().Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedY).Children(func() {
							design.StreamText(c, visible, design.StreamTextOptions{
								Key:        "engine-log-" + logPath,
								Font:       ui.Font{Family: "monospace", Size: max(11, t.Type.Caption-0.5), Lang: uiLang(c)},
								Color:      t.Color.FgPrimary,
								Dark:       c.Theme().Dark,
								Reduced:    !motionAnimated(c),
								Selectable: true,
								Buffer:     logBuf,
							})
						})
					})
					if follow.showJumpButton() {
						renderJumpToLatestPill(c, "jump-engine-log", follow.jumpToLatest)
					}
				})
			})
		})
	})
}

func (w *viewState) serviceViewWithBar(c *ui.Context, embedBar bool) {
	t := tokens(c)
	showLogIcon := (w.stepFailed() || w.engineState.State == "failed") && w.engineState.LogPath != ""
	showStopIcon := w.engineState.State == "starting" || w.engineState.State == "running"
	w.renderDashboardServiceHeader(c, showLogIcon, showStopIcon)
	compactNoticeReveal(c, "service-binding-stale", w.bindingStale, t.Space.Rel.Atomic, stateDanger, tr(c, "dashboard.service.binding_stale"))
	collapseReveal(c, "service-step-failed", w.stepFailed(), t.Space.Rel.Atomic, func() {
		title := tr(c, pick(w.step() == 3, "dashboard.service.bind_failed_title", "dashboard.service.failed_title"))
		failureView(c, title, w.activeTaskFailure(), tr(c, "dashboard.service.failed_hint"))
	})
	collapseReveal(c, "service-log-diag", showLogIcon, t.Space.Rel.Atomic, func() { w.engineLogDiagnosticsView(c) })
	collapseReveal(c, "service-orphaned-block", w.engineState.State == "orphaned", t.Space.Rel.Atomic, func() {
		noticeBanner(c, noticeBannerOptions{
			Key: "service-orphaned-notice", Kind: stateWarning, Size: bannerCompact,
			Message: tr(c, "dashboard.service.orphaned_notice"), NoTransition: true,
		})
		errorRecoveryBannerInReveal(c, w.engineState.Error, nil)
		w.stopOrphanButton(c)
	})
	w.renderDashboardServiceStarting(c, embedBar)
	candidateReady := w.managedEngineCandidate() != ""
	collapseReveal(c, "service-need-candidate", !candidateReady, t.Space.Rel.Atomic, func() { ui.Text(c, tr(c, "dashboard.service.need_candidate")) })
	collapseReveal(c, "service-locked-run", w.running() != nil, t.Space.Rel.Atomic, func() { ui.Text(c, tr(c, "dashboard.service.locked_during_run")) })
	collapseReveal(c, "service-binding-bundle", w.binding, t.Space.Rel.Atomic, func() {
		ui.Text(c, trf(c, "dashboard.service.binding_bundle", "bundle", displayName(w.bindingBundle)))
	})
	componentFoldKeyed(c, "bind-discovered-services", tr(c, "dashboard.service.connect_existing_fold"), func() { w.discoveryBody(c, true) })
	w.renderDashboardServiceManualFold(c)
	w.renderDashboardServiceActions(c, candidateReady)
}

func (w *viewState) renderDashboardServiceHeader(c *ui.Context, showLogIcon, showStopIcon bool) {
	t, sz := tokens(c), squareIconButtonSize(c)
	runningText := trf(c, "dashboard.service.running_badge", "pid", w.engineState.Pid, "endpoint", w.engineState.Endpoint)
	stoppingText := tr(c, "dashboard.service.stopping_badge")
	statusMinW := dotBadgeMinWidth(c, t.Type.Caption, 14+t.Space.Rel.Atomic, runningText, stoppingText)
	studioTooltipGroup(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
		heading(c, tr(c, "dashboard.service.heading"), 3)
		if w.engineState.State == "running" || w.engineState.State == "stopping" {
			ui.Box(c.Key("dashboard-service-status-badge")).Shrink(0).Transition(collapseTransition(c)).Children(func() {
				if w.engineState.State == "running" {
					badge(c, runningText, stateSuccess, badgeOptions{Style: badgeDot}).MinWidth(statusMinW)
				} else {
					badge(c, stoppingText, stateWarning, badgeOptions{Style: badgeDot, Live: true}).MinWidth(statusMinW)
				}
			})
		}
		ui.Box(c).Grow(1)
		ui.Box(c).Size(sz, sz).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if showLogIcon {
				outlineIconButton(c, remixicon.FileText, tr(c, "common.action.open_log")).OnClick(func() { w.openEngineLogFile(w.engineState.LogPath) })
			}
		})
		ui.Box(c).Size(sz, sz).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if showStopIcon && w.stopEngineGate(c) {
				w.stopEngine()
			}
		})
	})
}

func (w *viewState) renderDashboardServiceStarting(c *ui.Context, embedBar bool) {
	t := tokens(c)
	collapseReveal(c, "service-starting-block", w.engineState.State == "starting", t.Space.Rel.Atomic, func() {
		host := ui.Column(c.Key("engine-starting")).FillWidth().Gap(t.Space.Rel.Atomic)
		showBar, elapsed := delayedElapsed(c, host, "engine-starting", true)
		host.Children(func() {
			hRow(c, t.Space.Rel.Tight, func() {
				dotLoader(c, dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				ui.Text(c, trf(c, "dashboard.service.starting", "pid", w.engineState.Pid)).FontFeatures("tnum")
			})
			collapseReveal(c, "service-starting-bar", showBar && embedBar, t.Space.Rel.Atomic, func() {
				progressBar(c, -1, tr(c, "dashboard.service.starting_progress"))
			})
			collapseReveal(c, "service-starting-slow", showBar && elapsed >= loadingSlowThreshold, t.Space.Rel.Atomic, func() {
				ui.Text(c, tr(c, "dashboard.service.starting_slow")).TextColor(t.Color.FgSecondary)
			})
		})
	})
}

func (w *viewState) renderDashboardServiceManualFold(c *ui.Context) {
	componentFold(c, tr(c, "dashboard.service.manual_fold"), func() {
		w.ensureManualProcesses()
		heading(c, tr(c, "dashboard.service.manual_heading"), 3)
		options := make([]string, 0, len(w.processes))
		for _, p := range w.processes {
			options = append(options, fmt.Sprintf("%d · %s", p.PID, p.Name))
		}
		searchableSelectField(c, &w.process, searchableSelectSpec{
			Name:        tr(c, "dashboard.service.manual_process"),
			Placeholder: tr(c, "dashboard.service.manual_process_placeholder"),
			EmptyFormat: tr(c, "dashboard.service.manual_process_empty"),
			Options:     options,
		})
		monoField(c, tr(c, "common.service_endpoint"), tr(c, "dashboard.service.manual_endpoint_desc"), "", urlError(w.bindEndpoint), &w.bindEndpoint)
		dialogActionsRow(c, func() {
			secondaryActionButton(c, tr(c, "dashboard.service.manual_connect_button"), w.binding).
				Disabled(w.busy || w.running() != nil || w.process == "" || w.bindEndpoint == "").OnClick(func() {
				if urlError(w.bindEndpoint) != "" {
					return
				}
				pid, _, _ := strings.Cut(w.process, " · ")
				command, e := w.bindCommand(pid, w.bindEndpoint)
				w.executeBindingFor(w.bindTargetBundle(), command, e)
			})
		})
	})
}

func (w *viewState) renderDashboardServiceActions(c *ui.Context, candidateReady bool) {
	startable := w.engineState.State == "" || w.engineState.State == "stopped" || w.engineState.State == "failed"
	showRebind := w.engineState.State == "running" && w.failure != nil
	cardDivider(c)
	dialogActionsRow(c, func() {
		rebindLabel := tr(c, "dashboard.service.rebind_failed_button")
		if b := w.bindTarget(); b != nil && b.BoundPath != nil {
			rebindLabel = tr(c, "dashboard.service.rebind_button")
		}
		rebindVariant := pick(showRebind, components.ButtonPrimary, components.ButtonOutline)
		if morphingLabelButton(c, "service-rebind-btn", rebindVariant, sizeMD, rebindLabel).
			Disabled(!showRebind || w.busy || w.running() != nil).Clicked() && showRebind {
			w.triggerServiceRebind()
		}
		startBtn := pick(startable, primaryButton, button)
		startBtn(c, tr(c, "common.action.start_service")).Disabled(w.busy || !candidateReady || !startable || w.running() != nil).OnClick(w.startEngine)
	})
}

func (w *viewState) triggerServiceRebind() {
	switch {
	case w.task.stage == "bind":
		w.retryBenchmark()
	case w.bindingPhase():
		w.bindDiscovered(w.engineState.Pid, w.engineState.Endpoint)
	default:
		command, e := w.managedBindCommand()
		w.executeBindingFor(w.bindTargetBundle(), command, e)
	}
}

type bindingJob struct{ bundle, candidate string }

func (s *viewState) bindingPhase() bool {
	if s.progress == nil || s.progress.DefaultScopeComplete || s.running() != nil || (s.progress.NextAction != "bind" && s.progress.NextAction != "run") {
		return false
	}
	return len(bindingJobs(selectedProgressForTask(s))) > 0
}

func bindingJobs(p *inferyard.WorkspaceProgress) []bindingJob {
	var jobs []bindingJob
	if p != nil {
		for _, b := range p.Bundles {
			if b.Phase == "bound_missing" {
				jobs = append(jobs, bindingJob{b.Bundle, emptyText(b.CandidatePath)})
			}
		}
	}
	return jobs
}

func (s *viewState) bindDiscovered(pid int64, endpoint string) {
	if s.busy || !s.bindingPhase() || pid <= 0 || endpoint == "" {
		return
	}
	workspace, jobs := s.progress.Workspace, bindingJobs(selectedProgressForTask(s))
	s.binding = true
	s.stepConnection()
	ctx, cancel := context.WithCancel(s.ctx)
	s.taskCancel = cancel
	s.guideWork(func() (string, *core.ApiError) {
		defer cancel()
		failedBundle, e := runBindingChain(ctx, workspace, jobs, pid, endpoint, s.service.Progress, s.service.WizardExecute,
			func(bundle string) { s.updateView(func() { s.bindingBundle = bundle }) })
		s.updateView(func() {
			s.binding, s.bindingBundle = false, ""
			s.applyBinding(failedBundle, e, pid)
		})
		if e != nil {
			return "", e
		}
		return l10n.TR("dashboard.toast.all_bundles_bound"), nil
	})
}

func (s *viewState) applyBinding(failedBundle string, e *core.ApiError, _ int64) {
	s.bindingOutcome(failedBundle, e)
}

func (s *viewState) bindingOutcome(failedBundle string, e *core.ApiError) {
	if e != nil {
		s.failedBundle = failedBundle
		s.failBinding(e)
		return
	}
	s.failedBundle = ""
	s.clearRecoveredBinding()
}

func runBindingChain(ctx context.Context, workspace string, jobs []bindingJob, pid int64, endpoint string,
	progress func(context.Context) (core.ProgressResponse, *core.ApiError),
	execute func(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError),
	announce func(string),
) (string, *core.ApiError) {
	for _, job := range jobs {
		if ctx.Err() != nil {
			return "", core.Err("cancelled")
		}
		current, e := progress(ctx)
		if e != nil {
			return job.bundle, e
		}
		p := current.Progress
		if current.ExitCode != 0 || p == nil || p.Workspace != workspace || (p.NextAction != "bind" && p.NextAction != "run") {
			return job.bundle, core.Err("binding_progress_changed")
		}
		var command string
		for _, b := range p.Bundles {
			if b.Bundle == job.bundle && b.Phase == "bound_missing" && b.NextAction == "bind" &&
				emptyText(b.CandidatePath) == job.candidate && job.candidate != "" {
				if _, err := inferyard.SplitCommand(emptyText(b.NextCommand)); err != nil {
					return job.bundle, core.Err("binding_progress_changed")
				}
				one := *p
				one.Bundles = []inferyard.BundleProgress{b}
				view := viewState{benchmarksViewState: benchmarksViewState{progress: &one, candidate: job.candidate}}
				if command, e = view.bindCommand(strconv.FormatInt(pid, 10), endpoint); e != nil {
					return job.bundle, e
				}
				break
			}
		}
		if command == "" {
			return job.bundle, core.Err("binding_progress_changed")
		}
		announce(job.bundle)
		if e := runWizardCommand(ctx, execute, command); e != nil {
			return job.bundle, e
		}
	}
	return "", nil
}

func wizardFailure(r core.WizardResult) *core.ApiError {
	message := human(string(r.Status))
	if len(r.Limitations) > 0 {
		message = human(r.Limitations[0])
	}
	return &core.ApiError{Code: string(r.Status), Message: message, Limitations: r.Limitations}
}

func selectedProgressForTask(s *viewState) *inferyard.WorkspaceProgress {
	if len(s.task.bundles) > 0 {
		return selectedProgress(s.progress, s.task.bundles)
	}
	return s.progress
}
