package pages

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

type engineLogFollowKey struct{ path string }

func (w *viewState) engineLogDiagnosticsView() {
	t := design.TokensOf()
	logPath := w.engineState.LogPath
	ui.Column().Key("engine-log-diagnostics").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		design.FoldKeyed("engine-log-tail", tr("dashboard.engine_log.tail_fold"), func() {
			if strings.TrimSpace(logPath) == "" {
				ui.Column().Key("engine-log-tail-body").Style(style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()).
					Children(func() { secondaryCaption(tr("dashboard.engine_log.empty")) })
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
			logBuf := w.streams.Sync("log-engine-"+logPath, tail, liveTail)
			follow := pageWindowState(engineLogFollowKey{path: logPath}, newStreamFollowState)
			if follow == nil {
				st := newStreamFollowState()
				follow = &st
			}
			bodyAttrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()}
			if !loaded {
				bodyAttrs = append(bodyAttrs, style.MinHeight(120), style.Align(style.Center), style.Justify(style.Center))
			}
			body := ui.Column().Key("engine-log-tail-body").Style(bodyAttrs...)
			body.Children(func() {
				if !loaded {
					design.StreamWaitIndicator(design.StreamWaitOptions{
						Key:     "engine-log-" + logPath,
						Label:   tr("reports.list.loading"),
						Font:    ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500},
						Ink:     t.Color.FgPrimary,
						Dark:    currentTheme().Dark,
						Reduced: !design.MotionAnimated(),
						Buffer:  logBuf,
					})
					return
				}
				if err != nil {
					ui.Text(trf("dashboard.engine_log.read_failed", "error", err.Error())).Style(style.FontSize(t.Type.Caption), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)))
					return
				}
				if tail == "" {
					secondaryCaption(tr("dashboard.engine_log.empty"))
					return
				}
				visible := logBuf.VisibleText()
				activeFn := func() bool { return logBuf.Streaming() || !logBuf.Settled() }
				follow.sync(activeFn())
				follow.watchScroll(activeFn)
				ui.Box().Style(style.Width(style.Fill), style.MaxHeight(260)).Busy(activeFn()).Children(func() {
					design.ApplyMaterial(ui.ScrollView().Key("engine-log-tail-scroll").TrackScroll(follow.scrollState()).Style(style.Width(style.Fill), style.MaxHeight(260)), design.MaterialSunken).
						Label(tr("dashboard.engine_log.tail_label")).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedY)).Children(func() {
							design.StreamText(visible, design.StreamTextOptions{
								Key:        "engine-log-" + logPath,
								Font:       ui.Font{Family: "monospace", Size: max(11, t.Type.Caption-0.5), Lang: uiLang()},
								Color:      t.Color.FgPrimary,
								Dark:       currentTheme().Dark,
								Reduced:    !design.MotionAnimated(),
								Selectable: true,
								Buffer:     logBuf,
							})
						})
					})
					ui.Show(follow.showJumpButton, func() {
						renderJumpToLatestPill("jump-engine-log", follow.jumpToLatest)
					})
				})
			})
		})
	})
}

func (w *viewState) serviceViewWithBar(embedBar bool) {
	t := design.TokensOf()
	showLogIcon := (w.stepFailed() || w.engineState.State == "failed") && w.engineState.LogPath != ""
	showStopIcon := w.engineState.State == "starting" || w.engineState.State == "running"
	w.renderDashboardServiceHeader(showLogIcon, showStopIcon)
	compactNoticeReveal("service-binding-stale", w.bindingStale, t.Space.Rel.Atomic, design.StateDanger, tr("dashboard.service.binding_stale"))
	collapseReveal("service-step-failed", w.stepFailed(), t.Space.Rel.Atomic, func() {
		title := tr(pick(w.step() == 3, "dashboard.service.bind_failed_title", "dashboard.service.failed_title"))
		failureView(title, w.activeTaskFailure(), tr("dashboard.service.failed_hint"))
	})
	collapseReveal("service-log-diag", showLogIcon, t.Space.Rel.Atomic, func() { w.engineLogDiagnosticsView() })
	collapseReveal("service-orphaned-block", w.engineState.State == "orphaned", t.Space.Rel.Atomic, func() {
		noticeBanner(noticeBannerOptions{
			Key: "service-orphaned-notice", Kind: design.StateWarning, Size: bannerCompact,
			Message: tr("dashboard.service.orphaned_notice"), NoTransition: true,
		})
		errorRecoveryBannerInReveal(w.engineState.Error, nil)
		w.stopOrphanButton()
	})
	w.renderDashboardServiceStarting(embedBar)
	candidateReady := w.managedEngineCandidate() != ""
	collapseReveal("service-need-candidate", !candidateReady, t.Space.Rel.Atomic, func() { ui.Text(tr("dashboard.service.need_candidate")) })
	collapseReveal("service-locked-run", w.running() != nil, t.Space.Rel.Atomic, func() { ui.Text(tr("dashboard.service.locked_during_run")) })
	collapseReveal("service-binding-bundle", w.binding, t.Space.Rel.Atomic, func() {
		ui.Text(trf("dashboard.service.binding_bundle", "bundle", displayName(w.bindingBundle)))
	})
	design.FoldKeyed("bind-discovered-services", tr("dashboard.service.connect_existing_fold"), func() { w.discoveryBody(true) })
	w.renderDashboardServiceManualFold()
	w.renderDashboardServiceActions(candidateReady)
}

func (w *viewState) renderDashboardServiceHeader(showLogIcon, showStopIcon bool) {
	t, sz := design.TokensOf(), squareIconButtonSize()
	runningText := trf("dashboard.service.running_badge", "pid", w.engineState.Pid, "endpoint", w.engineState.Endpoint)
	stoppingText := tr("dashboard.service.stopping_badge")
	statusMinW := dotBadgeMinWidth(t.Type.Caption, 14+t.Space.Rel.Atomic, runningText, stoppingText)
	design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
		heading(tr("dashboard.service.heading"), 3)
		if w.engineState.State == "running" || w.engineState.State == "stopping" {
			ui.Box().Key("dashboard-service-status-badge").Style(style.NoShrink(true), collapseTransition()).Children(func() {
				if w.engineState.State == "running" {
					badge(runningText, design.StateSuccess, badgeOptions{Style: badgeDot}).Style(style.MinWidth(statusMinW))
				} else {
					badge(stoppingText, design.StateWarning, badgeOptions{Style: badgeDot, Live: true}).Style(style.MinWidth(statusMinW))
				}
			})
		}
		ui.Box().Style(style.Grow(1))
		ui.Box().Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if showLogIcon {
				outlineIconButton(remixicon.FileText, tr("common.action.open_log")).OnClick(func() { w.openEngineLogFile(w.engineState.LogPath); w.notify() })
			}
		})
		ui.Box().Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			if showStopIcon {
				w.stopEngineGate(func() { w.stopEngine(); w.notify() })
			}
		})
	})
}

func (w *viewState) renderDashboardServiceStarting(embedBar bool) {
	t := design.TokensOf()
	collapseReveal("service-starting-block", w.engineState.State == "starting", t.Space.Rel.Atomic, func() {
		host := ui.Column().Key("engine-starting").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic))
		showBar, elapsed := delayedElapsed(host, "engine-starting", true)
		host.Children(func() {
			hRow(t.Space.Rel.Tight, func() {
				design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				ui.Text(trf("dashboard.service.starting", "pid", w.engineState.Pid)).Style(style.FontFeatures("tnum"))
			})
			collapseReveal("service-starting-bar", showBar && embedBar, t.Space.Rel.Atomic, func() {
				progressBar(-1, tr("dashboard.service.starting_progress"))
			})
			collapseReveal("service-starting-slow", showBar && elapsed >= loadingSlowThreshold, t.Space.Rel.Atomic, func() {
				ui.Text(tr("dashboard.service.starting_slow")).Style(style.TextColor(t.Color.FgSecondary))
			})
		})
	})
}

func (w *viewState) renderDashboardServiceManualFold() {
	design.Fold(tr("dashboard.service.manual_fold"), func() {
		w.ensureManualProcesses()
		heading(tr("dashboard.service.manual_heading"), 3)
		options := make([]string, 0, len(w.processes))
		for _, p := range w.processes {
			options = append(options, fmt.Sprintf("%d · %s", p.PID, p.Name))
		}
		searchableSelectField(&w.process, searchableSelectSpec{
			Name:        tr("dashboard.service.manual_process"),
			Placeholder: tr("dashboard.service.manual_process_placeholder"),
			EmptyFormat: tr("dashboard.service.manual_process_empty"),
			Options:     options,
		})
		monoField(tr("common.service_endpoint"), tr("dashboard.service.manual_endpoint_desc"), "", urlError(w.bindEndpoint), &w.bindEndpoint)
		dialogActionsRow(func() {
			secondaryActionButton(tr("dashboard.service.manual_connect_button"), w.binding).
				Disabled(w.busy || w.running() != nil || w.process == "" || w.bindEndpoint == "").OnClick(func() {
				if urlError(w.bindEndpoint) != "" {
					return
				}
				pid, _, _ := strings.Cut(w.process, " · ")
				command, e := w.bindCommand(pid, w.bindEndpoint)
				w.executeBindingFor(w.bindTargetBundle(), command, e)
				w.notify()
			})
		})
	})
}

func (w *viewState) renderDashboardServiceActions(candidateReady bool) {
	startable := w.engineState.State == "" || w.engineState.State == "stopped" || w.engineState.State == "failed"
	showRebind := w.engineState.State == "running" && w.failure != nil
	cardDivider()
	dialogActionsRow(func() {
		rebindLabel := tr("dashboard.service.rebind_failed_button")
		if b := w.bindTarget(); b != nil && b.BoundPath != nil {
			rebindLabel = tr("dashboard.service.rebind_button")
		}
		rebindVariant := pick(showRebind, design.ButtonPrimary, design.ButtonOutline)
		morphingLabelButton("service-rebind-btn", rebindVariant, design.SizeMD, rebindLabel).
			Disabled(!showRebind || w.busy || w.running() != nil).OnClick(func() {
			if showRebind {
				w.triggerServiceRebind()
				w.notify()
			}
		})
		startBtn := pick(startable, primaryButton, button)
		startBtn(tr("common.action.start_service")).Disabled(w.busy || !candidateReady || !startable || w.running() != nil).OnClick(func() { w.startEngine(); w.notify() })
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
