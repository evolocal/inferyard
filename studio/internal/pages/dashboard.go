package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	defaultBenchmarkContextSize    int64 = 8192
	reasoningSVGDefaultContextSize int64 = 32768
)

func engineMinReusableContext(family string) int64 {
	if ts, ok := engine.TuningSpecOf(family); ok && ts.MinReusableContext > 0 {
		return ts.MinReusableContext
	}
	return defaultBenchmarkContextSize
}

// --- Refresh Mask & Feedback / Reasoning Mode ---

type refreshMask uint16

const (
	refreshNone refreshMask = 0
	refreshCore refreshMask = 1 << iota
	refreshProgress
	refreshHistory
	refreshReports
	refreshRegistry
	refreshEngineVfy
	refreshAll = refreshCore | refreshProgress | refreshHistory | refreshReports | refreshRegistry | refreshEngineVfy
)

var staticEventRefreshMasks = map[string]refreshMask{
	"update.state": refreshNone, "env.state": refreshNone, "device.memory": refreshNone, "services.memory": refreshNone,
	"engine.updates": refreshNone, "run.progress": refreshNone, "run.resources": refreshNone, "download.progress": refreshNone,
	"engine.check": refreshNone, "chat.updated": refreshNone, "cli_link.updated": refreshNone, "node.updated": refreshNone,
	"node.switched": refreshNone, "node.download.updated": refreshNone, "node.engine_updates": refreshNone, "node.job.updated": refreshNone,
	"node.pairing_requested": refreshNone, "node.pairing_resolved": refreshNone, "node.service.exited": refreshNone, "node.service.updated": refreshNone,
	"node.tunnel.updated": refreshNone, "node.tsnet.updated": refreshNone, "remote_report.imported": refreshNone, "settings.updated": refreshCore, "services.state": refreshCore,
	"gateway.state": refreshCore, "engine.state": refreshCore, "service.exited": refreshCore, "service.exit_notice_cleared": refreshCore,
	"device.updated": refreshCore | refreshRegistry | refreshEngineVfy, "assets.updated": refreshCore | refreshRegistry | refreshEngineVfy,
	"report.created": refreshCore | refreshReports | refreshProgress, "sweep.updated": refreshCore | refreshHistory | refreshReports,
	"run.cleaned": refreshCore | refreshHistory | refreshProgress,
}

func refreshMaskForEvent(event core.Event) (refreshMask, bool) {
	if event.Type == "sync.reset" {
		return refreshAll, true
	}
	if m, ok := staticEventRefreshMasks[event.Type]; ok {
		return m, false
	}
	var p struct{ Task struct{ State string } }
	ok, st := json.Unmarshal(event.Data, &p) == nil, ""
	emitIf(ok, func() { st = p.Task.State })
	switch event.Type {
	case "download.state":
		return pick(ok && st == "done", refreshCore|refreshRegistry|refreshEngineVfy, refreshNone), false
	case "run.state":
		return pick(ok && st != "" && !terminal(st), refreshCore, refreshCore|refreshHistory|refreshProgress), false
	case "strata_tune.updated":
		var sp struct{ Job struct{ State string } }
		if json.Unmarshal(event.Data, &sp) == nil && (sp.Job.State == core.StrataTuneStateRunning || sp.Job.State == core.StrataTuneStateBenchmarking) {
			return refreshNone, false
		}
		return refreshCore | refreshHistory | refreshReports, false
	}
	return refreshCore | refreshProgress, false
}
func refreshMaskFor(events []core.Event, reset bool) (mask refreshMask) {
	if reset {
		return refreshAll
	}
	for _, ev := range events {
		m, all := refreshMaskForEvent(ev)
		if all {
			return refreshAll
		}
		mask |= m
	}
	return
}
func human(code string) string {
	if msg, ok := humanKnown(code); ok {
		return msg
	}
	return l10n.TR("err.operation_failed")
}
func humanKnown(code string) (string, bool)                       { return humanKnownFor("", code) }
func (s *viewState) guideWork(fn func() (string, *core.ApiError)) { s.guideWorkAs("", fn) }
func (s *viewState) guideWorkAs(a string, fn func() (string, *core.ApiError)) {
	s.guideWorkAsWithRefresh(a, refreshAll, fn)
}
func (s *viewState) guideWorkAsWithRefresh(action string, mask refreshMask, fn func() (string, *core.ApiError)) {
	if s.busy {
		return
	}
	s.workAsWithRefresh(action, mask, func() (string, *core.ApiError) {
		msg, e := fn()
		if e == nil {
			return msg, nil
		}
		mapped, headline, matched := *e, "", false
		headline, matched = resolveErrorHeadline(e)
		emitIf(matched && strings.TrimSpace(stringDetail(e.Details, "detail")) == "" && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details), func() {
			mapped.Details = cloneErrorDetails(e.Details)
			mapped.Details["detail"] = strings.TrimSpace(e.Message)
		})
		mapped.Message = headline
		return "", &mapped
	})
}
func (s *viewState) dashRunCancellable(action string, fn func(context.Context) (string, *core.ApiError)) {
	ctx, cancel := context.WithCancel(s.ctx)
	s.taskCancel = cancel
	s.guideWorkAs(action, func() (string, *core.ApiError) { defer cancel(); return fn(ctx) })
}
func dashSubscribeBus(bus *core.EventBus) (<-chan struct{}, func()) {
	if bus == nil {
		return nil, func() {}
	}
	wake, unsub, _ := bus.Subscribe()
	return wake, unsub
}
func (s *viewState) feedback() {
	t, clearFailure := design.TokensOf(), func() { s.failure, s.failurePage, s.standalone.bannerRepairTarget = nil, "", standaloneRepairTarget{} }
	emitIf(s.failure != nil && s.failurePage != "" && s.failurePage != s.selected, clearFailure)
	ownsErr := false
	if s.failure != nil && canonicalPageID(s.selected) == "benchmarks" && s.detailID == "" {
		c := s.activeTaskFailure()
		ownsErr = c != nil && c.Code == s.failure.Code && (c.Message == s.failure.Message || c.Message == "" || s.failure.Message == "")
	}
	collapseReveal("feedback-failure-banner", s.failure != nil && !ownsErr, t.Space.Rel.Atomic, func() {
		errorRecoveryBannerInReveal(s.failure, func() {
			emitIf(s.failure.Code == "workspace_artifact_unreadable", s.cleanWorkspaceArtifactsButton)
			s.mlxRepairErrorBannerAction(s.failure)
			outlineIconButton(remixicon.X, tr("dashboard.feedback.close")).OnClick(s.withNotify(clearFailure))
		})
	})
	collapseReveal("feedback-refresh-failure", s.showsRefreshFailure(), t.Space.Rel.Atomic, func() {
		errorRecoveryBannerInReveal(s.refreshFailure, func() {
			emitIf(s.refreshFailure != nil && (s.refreshFailure.Code == "workspace_artifact_unreadable" || s.refreshFailure.Code == "cli_blocked"), s.cleanWorkspaceArtifactsButton)
			refreshIconButton(tr("common.retry"), s.refreshing).OnClick(s.withNotify(s.refreshAction))
			outlineIconButton(remixicon.X, tr("dashboard.feedback.close")).OnClick(s.withNotify(func() { s.refreshFailure = nil }))
		})
	})
	s.environmentStrip()
}
func (s *viewState) showsRefreshFailure() bool {
	return s.failure == nil && s.refreshFailure != nil && !s.remoteView() && canonicalPageID(s.selected) == "benchmarks" && s.detailID == ""
}
func reasoningModeFromSettings(v core.SettingsResponse) string {
	return effectiveSettingValue(v.Effective.ReasoningMode, v.Settings.ReasoningMode, core.NormalizeReasoningMode)
}
func (s *viewState) effectiveReasoningMode() string {
	return pick(strings.TrimSpace(s.reasoningMode) != "", core.NormalizeReasoningMode(s.reasoningMode), reasoningModeFromSettings(s.settings))
}
func (s *viewState) loadReasoningSettings(v core.SettingsResponse) {
	emitIf(!s.reasoningModePersist.saving, func() { s.reasoningMode = reasoningModeFromSettings(v) })
}
func reasoningModeSummaryLabelFor(mode string) string {
	return tr(pick(core.NormalizeReasoningMode(mode) == core.ReasoningModeOn, "dashboard.exec.thinking_on", "dashboard.exec.thinking_none"))
}
func taskThinkingBadge(task core.RunTask) (string, design.StateKind, bool) {
	if strings.TrimSpace(task.ReasoningMode) == "" {
		return "", design.StateNeutral, false
	}
	mode := core.NormalizeReasoningMode(task.ReasoningMode)
	return trf("dashboard.exec.thinking_badge", "state", reasoningModeSummaryLabelFor(mode)), pick(mode == core.ReasoningModeOn, design.StateInfo, design.StateNeutral), true
}

type reasoningToggleState struct {
	val  bool
	seen string
}

func (s *viewState) syncReasoningToggle(setting bool, prev string, onToggle func(string)) *bool {
	type key struct{ setting bool }
	st := pageStateOr(key{setting}, func() reasoningToggleState { return reasoningToggleState{prev == core.ReasoningModeOn, prev} })
	emitIf(st.seen != prev, func() {
		st.val, st.seen = prev == core.ReasoningModeOn, prev
		emitIf(ui.Current() != nil, func() { ui.Current().Post(notifyActiveView) })
	})
	bindSignal(&st.val, true, func(on bool) { st.seen = pick(on, core.ReasoningModeOn, core.ReasoningModeOff); onToggle(st.seen) })
	return &st.val
}
func (s *viewState) benchmarkReasoningView() {
	collapseReveal("benchmark-reasoning-mode", s.engine != "", design.TokensOf().Space.Rel.Atomic, s.reasoningModeView)
}
func (s *viewState) reasoningModeView() {
	labeledCheckboxRow(tr("dashboard.candidate.reasoning_mode_switch"), tr("dashboard.candidate.reasoning_mode_hint"), s.syncReasoningToggle(false, s.effectiveReasoningMode(), func(next string) { s.reasoningMode = next }))
}
func (s *viewState) reasoningModeSettingRow() {
	val := s.syncReasoningToggle(true, reasoningModeFromSettings(s.settings), func(mode string) {
		prev, next := s.effectiveReasoningMode(), core.NormalizeReasoningMode(mode)
		if next == prev {
			return
		}
		apply := func(sv, ev string, bump bool) {
			s.reasoningMode, s.settings.Settings.ReasoningMode, s.settings.Effective.ReasoningMode = ev, sv, ev
			emitIf(bump, s.bumpSettingsEpoch)
		}
		apply(next, next, false)
		s.reasoningModePersist.persist(s, settingPersistSpec[string]{
			key: "reasoning_mode", value: next, fallback: prev,
			apply: func(r core.SettingsResponse) { apply(r.Settings.ReasoningMode, reasoningModeFromSettings(r), true) },
			rollback: func(last *core.SettingsResponse, fb string) {
				emitIf(last != nil, func() { fb = reasoningModeFromSettings(*last) })
				apply(fb, fb, true)
			},
		})
	})
	labeledSwitchRow(tr("dashboard.candidate.reasoning_mode"), tr("dashboard.candidate.reasoning_mode_hint"), tr("dashboard.candidate.reasoning_mode_switch"), val)
}

// --- Workflow State Machine & Dashboard View ---

type dashboardSnapshot struct {
	candidate                        string
	candidateInvalid, stale, unknown bool
	startup                          core.Startup
	failure                          *core.ApiError
}

func (s *viewState) readDashboard(p *inferyard.WorkspaceProgress) (res dashboardSnapshot) {
	if p == nil {
		return
	}
	for _, b := range p.Bundles {
		if b.Phase == "run_complete" {
			continue
		}
		res.candidate = cmp.Or(emptyText(b.CandidatePath), pick(b.BoundPath != nil, func() string { return filepath.Join(*b.BoundPath, "config.toml") }, func() string { return "" })())
		emitIf(res.candidate != "", func() {
			res.startup, res.failure = s.service.StartupCached(res.candidate)
			res.candidateInvalid = res.failure != nil
			emitIf(b.BoundPath != nil && res.failure == nil, func() {
				alive, e := s.service.BindingAlive(*b.BoundPath)
				res.stale, res.unknown, res.failure = !alive && e == nil, e != nil, e
			})
		})
		break
	}
	return
}
func (s *viewState) ensureManualProcesses() {
	if s.service == nil || s.processesLoading || (!s.processesLoadedAt.IsZero() && time.Since(s.processesLoadedAt) < 3*time.Second) {
		return
	}
	if s.isHeadlessView() {
		if procs, err := s.service.Processes(s.ctx); err == nil {
			s.processes, s.processesLoadedAt = procs, time.Now()
		}
		return
	}
	s.processesLoading = true
	go func() {
		procs, err := s.service.Processes(s.ctx)
		s.updateView(func() {
			s.processesLoading, s.processesLoadedAt = false, time.Now()
			emitIf(err == nil, func() { s.processes = procs })
		})
	}()
}
func (s *viewState) applyDashboard(v dashboardSnapshot, e *core.ApiError) {
	s.refreshFailure, s.initDir = cmp.Or(e, v.failure), cmp.Or(s.initDir, emptyText(s.ready.Workspace.Path))
	emitIf(v.candidate != s.candidate, func() {
		s.process, s.processesLoadedAt, s.candidate, s.bindEndpoint = "", time.Time{}, v.candidate, ""
		var host, port string
		for i := 0; i+1 < len(v.startup.Args); i++ {
			emitIf(v.startup.Args[i] == "--host", func() { host = v.startup.Args[i+1] })
			emitIf(v.startup.Args[i] == "--port", func() { port = v.startup.Args[i+1] })
		}
		emitIf(host != "" && port != "", func() { s.bindEndpoint = "http://" + net.JoinHostPort(host, port) })
	})
	s.startup, s.bindingStale, s.candidateInvalid = v.startup, v.stale, v.candidateInvalid
}

var dashStageStepMap = map[string]int{"device_check": 1, "prepare_candidate": 2, "bind": 3, "run": 4, "resume": 4, "report": 5, "done": 6}

func (w *viewState) step() int {
	if w.task.stage != "" && !(w.task.stage == "done" && w.running() != nil) {
		if w.task.stage == "prepare_candidate" {
			return pick(w.localEngine() == nil && !w.skipsLegacyDevicePreflight() && w.progress != nil && w.progress.DevicePreflight.Status == "missing", 1, 2)
		}
		if st, ok := dashStageStepMap[w.task.stage]; ok {
			return st
		}
	}
	switch {
	case w.running() != nil:
		return 4
	case w.binding || w.bindingPhase():
		return 3
	case w.progress == nil:
		return 0
	case w.progress.DefaultScopeComplete:
		return 6
	case w.progress.NextAction == "device_check":
		return pick(w.skipsLegacyDevicePreflight(), 2, 1)
	}
	return cmp.Or(dashStageStepMap[w.progress.NextAction], 5)
}
func (s *viewState) engineFailureKey() string {
	if s.engineState.State != "failed" {
		return ""
	}
	code := ""
	emitIf(s.engineState.Error != nil, func() { code = s.engineState.Error.Code })
	return fmt.Sprintf("%s|%d|%s|%s", s.engineState.State, s.engineState.Pid, s.engineState.Endpoint, code)
}
func (s *viewState) stepDiagnosis() (*core.ApiError, bool) {
	step := s.step()
	if step < 2 || step > 4 {
		return nil, false
	}
	if c := cmp.Or(s.bindFailure, s.task.failure); c != nil {
		return c, true
	}
	if k := s.engineFailureKey(); step >= 3 && k != "" && k != s.engineFailureCleared {
		return s.engineState.Error, true
	}
	return nil, false
}
func (s *viewState) stepFailed() bool                  { _, f := s.stepDiagnosis(); return f }
func (s *viewState) activeTaskFailure() *core.ApiError { c, _ := s.stepDiagnosis(); return c }
func (s *viewState) dashboardTaskNotices() (notices []core.RunTask) {
	active, cause, failed := s.running() != nil || s.isPreparingBenchmark(), (*core.ApiError)(nil), false
	emitIf(canonicalPageID(s.selected) == "benchmarks" && s.detailID == "", func() { cause, failed = s.stepDiagnosis() })
	for _, task := range s.tasks {
		if task.Kind == "agent_bench" || emptyText(task.RunPath) != "" || (task.Queued && task.Bundle != nil && task.Error == nil) {
			continue
		}
		superseded := false
		if bundle := emptyText(task.Bundle); bundle != "" {
			if cur := s.currentRoundTask(bundle); !s.busy && s.task.stage != "" && cur != nil && cur.TaskId != task.TaskId {
				superseded = true
			} else if created, err := time.Parse(time.RFC3339Nano, task.CreatedAt); err == nil {
				superseded = slices.ContainsFunc(s.tasks, func(o core.RunTask) bool {
					stamp, err := time.Parse(time.RFC3339Nano, o.CreatedAt)
					return o.Kind != "agent_bench" && emptyText(o.Bundle) == bundle && err == nil && stamp.After(created)
				})
			}
		}
		if ((task.State == "failed" || (terminal(task.State) && task.Error != nil)) && (active || superseded)) || (task.Error != nil && failed && cause != nil && cause.Code == task.Error.Code && terminal(task.State)) {
			continue
		}
		notices = append(notices, task)
	}
	return
}
func (s *viewState) dashboardView() {
	if s.activeAgentBenchCurrent() != nil {
		s.agentBenchTaskView()
		return
	}
	if s.newTaskPending {
		host := ui.Column().Key("new-task-pending").Style(wFill, style.MinHeight(240), sizeHeightTransition())
		emitIf(delayedVisible(host, "new-task-pending", true), func() {
			host.Children(func() {
				card(tr("dashboard.cancelling.title"), func() {
					ui.Text(tr("dashboard.cancelling.body")).Style(style.TextColor(design.TokensOf().Color.FgSecondary))
					progressBar(-1, tr("dashboard.cancelling.progress"))
				})
			})
		})
		return
	}
	if a := registryTaskAssets(s.registry); s.preparingTask() && (!a.model || !a.engine) {
		layoutFocusedFlow(func() { s.taskAssetsView() })
		return
	}
	t := design.TokensOf()
	layoutFocusedFlow(func() {
		vStack(t.Space.Rel.Group, func() {
			s.workflowView()
			collapseReveal("dashboard-retry-banner", len(s.task.start.localCandidates) > 0 && s.task.failure != nil && !s.busy, t.Space.Rel.Atomic, func() {
				noticeBanner(noticeBannerOptions{Key: "dashboard-retry-notice", Kind: design.StateWarning, Size: bannerCompact, Message: tr("dashboard.retry.completed_kept"), NoTransition: true,
					Actions: func() {
						leadingIconButton(design.ButtonSecondary, remixicon.RotateCw, tr("dashboard.retry.button")).OnClick(s.withNotify(s.retryBenchmark))
					}})
			})
			notices := s.dashboardTaskNotices()
			collapseReveal("dashboard-task-notices", len(notices) > 0, t.Space.Rel.Atomic, func() {
				for _, task := range notices {
					keyCol("dashboard-task-notice-"+task.TaskId, t.Space.Rel.Atomic, func() { ui.Text(taskLabel(task)); errorRecoveryBannerInReveal(task.Error, nil) })
				}
			})
		})
	})
	s.inlineRunDetailView()
}
func workflowStepMeta(current, total int, failed bool) (string, design.StateKind) {
	return pick(current >= total, fmt.Sprintf("%d / %d", total, total), fmt.Sprintf("%d / %d", min(total, max(1, current+1)), total)), pick(current >= total, design.StateSuccess, pick(failed, design.StateDanger, design.StateActive))
}
func (s *viewState) benchmarkWorkflowSteps() ([]design.WorkflowStepItem, int, bool, string, design.StateKind) {
	step, failed := s.step(), s.stepFailed()
	stepText, stepKind := workflowStepMeta(step, 6, failed)
	bindSummary := pick(s.engineState.Pid > 0 && s.engineState.Endpoint != "", fmt.Sprintf("PID %d · %s", s.engineState.Pid, s.engineState.Endpoint), s.engineState.Endpoint)
	return []design.WorkflowStepItem{
		{Label: tr("common.stage.prepare")}, {Label: tr("dashboard.stage.device_check")},
		{Label: tr("dashboard.stage.configure"), Summary: joinParts(appendNonEmpty(nil, s.model, s.engine))},
		{Label: tr("common.stage.bind"), Summary: bindSummary}, {Label: tr("common.stage.run")}, {Label: tr("common.report")},
	}, step, failed, stepText, stepKind
}
func (s *viewState) workflowView() {
	action := ""
	emitIf(s.progress != nil, func() { action = pick(s.progress.DefaultScopeComplete, "done", s.progress.NextAction) })
	emitIf(s.running() != nil, func() { action = "run" })
	emitIf(s.binding || s.bindingPhase(), func() { action = "bind" })
	emitIf(s.task.stage != "" && !(s.task.stage == "done" && s.running() != nil), func() {
		action = pick(s.task.stage == "prepare_candidate" && s.localEngine() == nil && !s.skipsLegacyDevicePreflight() && s.progress != nil && s.progress.DevicePreflight.Status == "missing", "device_check", s.task.stage)
	})
	action = pick(action == "device_check" && s.skipsLegacyDevicePreflight(), "prepare_candidate", action)
	configuring := action == "prepare_candidate" && !s.isPreparingBenchmark()
	agentTab, sweepTab := configuring && s.agentBench != nil && s.agentBench.selected, configuring && s.agentBench != nil && s.agentBench.sweep
	altMode, rowLabel, stepCount := agentTab || sweepTab, tr("dashboard.progress.row_label"), ""
	var (
		steps              []design.WorkflowStepItem
		current            int
		failed             bool
		stepKind           design.StateKind
		modeSwitch, subHdr func()
		prog               design.WorkflowProgressInfo
	)
	switch {
	case agentTab:
		steps, stepCount, stepKind = agentWorkflowSteps(0, false, nil)
		rowLabel = tr("agent_bench.task.progress_card")
	case sweepTab:
		rowLabel = tr("sweep.tab")
	case s.progress != nil:
		// Standard benchmarks replace the legacy 6-step (3/6) stepper with a 1-line preflight strip.
		failed = s.stepFailed()
	}
	emitIf(configuring && s.agentBench != nil, func() { modeSwitch = func() { s.agentBenchTypeSwitch() } })
	if !altMode {
		if bundles := s.taskBundles(); !configuring && s.progress != nil && (len(bundles) > 1 || (len(bundles) == 1 && (s.running() == nil || action != "run"))) {
			subHdr = func() {
				failedMap, t, loc := s.failedBundles(), design.TokensOf(), design.ContextLocale()
				suffixes := make([]string, 0, len(dashBundleStateSamples)+len(dashBundleKeySamples))
				for _, st := range dashBundleStateSamples {
					suffixes = append(suffixes, " · "+stateLabelFor(loc, st))
				}
				for _, k := range dashBundleKeySamples {
					suffixes = append(suffixes, " · "+l10n.T(loc, k))
				}
				for _, b := range bundles {
					samples := make([]string, len(suffixes)+1)
					for i, sf := range suffixes {
						samples[i] = b.Bundle + sf
					}
					samples[len(suffixes)] = trf("dashboard.bundle.failed_badge", "bundle", b.Bundle)
					minW := min(dotBadgeMinWidth(t.Type.Caption, 14+t.Space.Rel.Atomic, samples...), max(float32(180), estimatedContentWidth()*0.45))
					live := false
					lbl, kind := b.Bundle+" · "+stateLabel(b.Phase), bundlePhaseKind(b.Phase)
					if task := s.liveBundleTask(b.Bundle); task != nil {
						isQueued := task.Queued || task.State == "queued"
						lbl, kind, live = b.Bundle+" · "+taskLabel(*task), pick(isQueued, design.StateNeutral, design.StateActive), !isQueued
					} else if failedMap[b.Bundle] {
						lbl, kind = samples[len(suffixes)], design.StateDanger
					}
					badge(lbl, kind, badgeOptions{Style: pick(live, badgeDot, badgeSoft), Live: live}).Style(style.MinWidth(minW))
				}
			}
		}
		switch {
		case s.isPreparingBenchmark():
			prog = design.WorkflowProgressInfo{Active: true, Value: -1, AriaLabel: tr("sidebar.status.queue_preparing")}
		case action == "bind" && s.engineState.State == "starting":
			prog = design.WorkflowProgressInfo{Active: true, Value: -1, AriaLabel: tr("dashboard.service.starting_progress")}
		case s.running() != nil && (action == "run" || action == "resume"):
			task, val, pct, p := s.running(), -1.0, "", s.runProgress
			emitIf(p != nil && p.Total != nil && *p.Total > 0 && (p.Done > 0 || p.CurrentCaseId != nil), func() {
				val = progressValue(p.Done, p.Total)
				emitIf(val >= 0, func() { pct = fmt.Sprintf("%.0f%%", val*100) })
			})
			prog = design.WorkflowProgressInfo{Active: true, Static: task.State == "cancelling", Value: val, PercentLabel: pct, AriaLabel: tr("dashboard.run.progress_bar_label")}
		}
	}
	stageHandles := (action == "prepare_candidate" && s.task.failure != nil && !s.isPreparingBenchmark()) || (action == "bind" && s.stepFailed()) || ((action == "run" || action == "resume") && s.stepFailed() && (s.running() == nil || s.serviceCardVisible()))
	pipelineCard(design.PipelineCardOptions{
		Key: "workspace-progress-card", ModeSwitch: modeSwitch, Steps: steps, Current: current, Failed: failed,
		RowLabel: rowLabel, StepCount: stepCount, StepKind: stepKind, Progress: prog, SubHeader: subHdr,
		Body: func(embedBar bool) {
			if !altMode && s.progress != nil {
				failedMap := s.failedBundles()
				for _, b := range s.taskBundles() {
					show := s.liveBundleTask(b.Bundle) == nil && !failedMap[b.Bundle] && b.BlockedReason != nil && !(*b.BlockedReason == "no_local_model" && registryTaskAssets(s.registry).model && s.preparingTask())
					compactNoticeReveal("stage-alert-blocked-"+b.Bundle, show, 0, pick(b.Phase == "run_incomplete", design.StateWarning, design.StateDanger), pick(show, human(emptyText(b.BlockedReason)), ""))
				}
				showAborted, cause := (s.task.failure != nil || s.bindFailure != nil) && !stageHandles, s.activeTaskFailure()
				compactNoticeReveal("stage-alert-aborted", showAborted, 0, design.StateDanger, pick(showAborted, trf("dashboard.task.aborted", "reason", human(pick(cause != nil, func() string { return cause.Code }, func() string { return "" })())), ""))
			}
			s.renderStageBody(action, embedBar)
		},
	})
}
func (s *viewState) failedBundles() map[string]bool {
	failed := map[string]bool{}
	if !s.stepFailed() {
		return failed
	}
	names := s.task.bundles
	if s.failedBundle != "" {
		names = []string{s.failedBundle}
	} else if act := s.active(); act != nil {
		names = []string{act.Bundle}
	}
	for _, n := range names {
		failed[n] = true
	}
	for _, b := range s.taskBundles() {
		emitIf(b.Phase == "run_complete", func() { delete(failed, b.Bundle) })
	}
	return failed
}
func bundlePhaseKind(phase string) design.StateKind {
	return pick(phase == "run_complete", design.StateSuccess, pick(phase == "run_incomplete", design.StateWarning, design.StateNeutral))
}
func (s *viewState) serviceCardVisible() bool {
	b := s.bindTarget()
	return s.running() == nil && !(s.task.stage != "" && s.task.failure == nil) && b != nil && !blockedPlan(*b) && (b.CandidatePath != nil || b.BoundPath != nil)
}
func (s *viewState) isPreparingBenchmark() bool {
	return s.task.failure == nil && (s.probingReuse || (s.busy && s.busyAction == "prepare-benchmark" && s.task.stage == "prepare_candidate"))
}

var (
	dashBundleStateSamples = []string{"run_complete", "run_incomplete", "bound_missing", "running", "starting", "cancelling"}
	dashBundleKeySamples   = []string{"common.task.queued", "common.task.exit.blocked", "common.task.exit.incomplete", "common.task.exit.tool_error", "common.task.prep.switching_service", "common.task.prep.starting_engine", "common.task.prep.binding"}
)

func (s *viewState) renderStageBody(action string, embedBar bool) {
	t := design.TokensOf()
	switch action {
	case "device_check":
		emitIf(s.progress != nil && s.progress.DevicePreflight.Status == "missing" && !s.busy && s.ready.CLI.Status == "ok" && !(s.preparingTask() && (!registryTaskAssets(s.registry).model || !registryTaskAssets(s.registry).engine)) && s.service != nil && s.deviceChecked != s.progress.Workspace, func() {
			s.deviceChecked = s.progress.Workspace
			req := core.WizardRequest{Command: s.nextCommand()}
			s.guideWork(func() (string, *core.ApiError) {
				r, e := s.service.WizardExecute(s.ctx, req)
				if e != nil || (r.ExitCode == 2 && len(r.Limitations) == 1 && r.Limitations[0] == "no_local_model") {
					return "", e
				}
				var apiErr *core.ApiError
				if r.ExitCode != 0 {
					apiErr = wizardFailure(r)
				}
				return pick(r.ExitCode == 0, l10n.TR("dashboard.toast.device_check_done"), ""), apiErr
			})
		})
		hWrap(t.Space.Rel.Tight, func() {
			ui.Text(tr("dashboard.device_check.running")).Style(growMin0)
			outlineIconButton(remixicon.Cpu, tr("dashboard.device_check.open_device")).OnClick(s.withNotify(func() { s.openOverviewHardwareDetails(); s.navigateTo("overview", "") }))
		})
	case "prepare_candidate":
		if s.isPreparingBenchmark() {
			keyCol("preparing-benchmark-card", t.Space.Rel.Tight, func() {
				hWrap(t.Space.Rel.Tight, func() {
					emitIf(s.model != "", func() {
						rowOf(t.Space.Rel.Tight, func() {
							modelIconBox(s.modelIconHint(s.model), 26, t.Radius.SM)
							truncTextMiddle(s.model, t.Type.Section, 700, t.Color.FgPrimary, false)
						}, style.MinWidth(0), maxFill)
					})
					emitIf(s.engine != "", func() { s.enginePill(s.engine) })
					for _, b := range s.task.bundles {
						smBadge(b, design.StateNeutral, badgeOutline)
					}
					inlineBadge(tr("benchmarks.badge.active_flow"), design.StateActive, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true})
				})
				emitIf(embedBar, func() { progressBar(-1, tr("sidebar.status.queue_preparing")) })
			})
			return
		}
		retryNote := pick(len(s.task.start.localCandidates) > 0 && s.task.failure != nil && !s.busy, "", tr("dashboard.retry.completed_kept"))
		collapseReveal("dashboard-configure-failure", s.task.failure != nil && (s.agentBench == nil || (!s.agentBench.selected && !s.agentBench.sweep)), t.Space.Rel.Atomic, func() {
			failureView(tr("dashboard.stage.configure_failed"), s.task.failure, retryNote)
		})
		s.candidateFields()
	case "bind":
		s.serviceViewWithBar(embedBar)
	case "run", "resume":
		retryNote := pick(len(s.task.start.localCandidates) > 0 && s.task.failure != nil && !s.busy, "", tr("dashboard.retry.completed_kept"))
		collapseReveal("dashboard-run-service-view", s.serviceCardVisible(), t.Space.Rel.Group, func() { s.serviceViewWithBar(embedBar) })
		collapseReveal("run-step-failed", s.stepFailed() && s.running() == nil && !s.serviceCardVisible(), t.Space.Rel.Atomic, func() {
			heading(tr("dashboard.run.heading"), 3)
			failureView(tr("common.state.run_incomplete"), s.activeTaskFailure(), retryNote)
		})
		if task := s.running(); task != nil {
			s.activeRunViewWithBar(task, embedBar)
			return
		}
		emitIf(!(s.stepFailed() && !s.serviceCardVisible()), func() { heading(tr("dashboard.run.heading"), 3) })
		collapseReveal("run-last-incomplete", slices.ContainsFunc(s.tasks, func(t core.RunTask) bool { return t.State == "failed" || t.State == "cancelled" }), t.Space.Rel.Atomic, func() { prettyText(tr("dashboard.run.last_incomplete")) })
		b := s.active()
		if b == nil || b.NextAction == "none" {
			return
		}
		collapseReveal("run-blocked-reason", b.BlockedReason != nil, t.Space.Rel.Atomic, func() { prettyText(human(emptyText(b.BlockedReason))) })
		if blockedPlan(*b) {
			return
		}
		keyCol("dashboard-run-actions", t.Space.Rel.Group, func() {
			dialogActionsRow(func() {
				ready := s.engineState.State == "running" || (b.NextAction == "run" && b.BoundPath != nil)
				morphingLabelButton("dashboard-run-cta", design.ButtonPrimary, design.SizeMD, tr(pick(b.NextAction == "resume", "dashboard.run.resume_button", "dashboard.run.start_button"))).Disabled(s.busy || !ready).OnClick(s.withNotify(func() {
					bundle, state, workspace := *b, s.engineState, s.progress.Workspace
					s.dashRunCancellable("", func(ctx context.Context) (string, *core.ApiError) {
						return l10n.TR("dashboard.toast.run_queued"), executeExistingBundle(ctx, bundle, workspace, state, s.service.WizardExecute)
					})
				}))
			})
		}, siblingPositionTransition())
	case "report":
		if s.task.stage != "" {
			ui.Text(tr("dashboard.report.generating"))
		} else {
			hWrap(t.Space.Rel.Tight, func() {
				ui.Text(tr("dashboard.report.open_hint")).Style(growMin0)
				primaryIconButton(remixicon.Eye, tr("common.action.view_report")).OnClick(s.withNotify(func() { s.selected = "reports" }))
			})
		}
	case "done":
		s.completionView()
	default:
		ui.Text(cmp.Or(pick(s.progress == nil, tr("dashboard.progress.unreadable"), ""), trf("dashboard.progress.unknown_stage", "stage", action)))
	}
}

// --- Candidate Picker & Active Run UI ---

func candidateHintStrip(key string, show bool, body func()) {
	t := design.TokensOf()
	collapseReveal(key, show, t.Space.Rel.Atomic, func() {
		ui.Row().Style(wFill, style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(body)
	})
}
func (w *viewState) renderCandidateEngineModelPicker() (bool, bool, bool, []core.ModelAsset) {
	t := design.TokensOf()
	opt := func(v, l string, dis bool) design.NativeSelectOption[string] {
		return design.NativeSelectOption[string]{Value: v, Label: l, Disabled: dis}
	}
	var eligible []string
	for _, e := range orderEnginesWithinTracks(w.registry.Engines) {
		if el := w.eligibility(e.Name); el.State == core.EngineCheckEligible || (!w.checks.Supported && el.State != core.EngineCheckIneligible) {
			eligible = append(eligible, e.Name)
		}
	}
	var engOpts []design.NativeSelectOption[string]
	emitIf(w.engine == "" && len(eligible) > 0, func() { engOpts = append(engOpts, opt("", tr("dashboard.candidate.select_engine"), true)) })
	listed := false
	for _, name := range eligible {
		engOpts = append(engOpts, opt(name, computeBackendChoiceLabel(name, w.engineComputeBackendByName(name)), false))
		listed = listed || name == w.engine
	}
	revoked := w.engine != "" && !listed && w.eligibility(w.engine).State == core.EngineCheckIneligible
	emitIf(w.engine != "" && !listed, func() {
		engOpts = append(engOpts, opt(w.engine, computeBackendChoiceLabel(w.engine, w.engineComputeBackendByName(w.engine))+tr(pick(revoked, "dashboard.engine.ineligible_suffix", "dashboard.engine.checking_suffix")), true))
	})
	hasEligible, engHint := len(eligible) > 0, pick(!w.checks.Supported, tr("common.cli_outdated_verify_hint"), "")
	var engineReady bool
	var compatModels []core.ModelAsset
	gridCols(contentColumns(260, 2), t.Space.Rel.Group).Style(style.Align(style.Start)).Children(func() {
		if len(engOpts) == 0 {
			disabledSelectFieldStableHint(tr("common.engine"), engHint, tr("dashboard.candidate.select_engine"))
		} else {
			bindSignal(&w.engine, true, func(string) { w.skipAutoModelAdopt = false })
			w.engineSelectField("candidate-engine-select", tr("common.engine"), engHint, &w.engine, engOpts)
		}
		engineReady, compatModels = w.hasSelectedUsableEngine(), w.compatibleModelsForSelectedEngine()
		if !engineReady || len(compatModels) == 0 {
			disabledSelectFieldStableHint(tr("dashboard.candidate.model"), "", tr(pick(!engineReady, "dashboard.candidate.select_engine_first", "dashboard.candidate.no_compatible_models")))
		} else {
			richOpts := w.buildCandidateRichModelOptions(compatModels)
			fieldWithOptionalStableHint(tr("dashboard.candidate.model"), "", true, func() {
				renderRichModelPicker("candidate-model-select", &w.model, richOpts, tr("dashboard.candidate.model"), nil)
			})
		}
	})
	w.recordCandidateSelection()
	collapseReveal("candidate-verifying-engines", w.checks.Checking > 0, t.Space.Rel.Atomic, func() {
		capTxt(trf("dashboard.candidate.verifying_engines", "count", w.checks.Checking), t.Color.FgSecondary, style.Pretty(true), style.FontFeatures("tnum"))
	})
	meta := ""
	if m := w.selectedModel(); m != nil {
		var sizePart string
		emitIf(m.SizeBytes != nil, func() {
			sizePart = l10n.TRf("dashboard.model_meta.size_gib", "gib", fmt.Sprintf("%.1f", float64(*m.SizeBytes)/(1<<30)))
		})
		meta = joinNonEmptyParts(pick(m.Architecture != "", l10n.TRf("dashboard.model_meta.arch", "arch", m.Architecture), ""), sizePart)
	}
	summary := pick(w.agentBench == nil || (!w.agentBench.selected && !w.agentBench.sweep), launchSummaryLine(w), "")
	candidateHintStrip("candidate-meta-strip", meta != "" || summary != "", func() {
		emitIf(w.model != "", func() { modelIconBox(w.modelIconHint(w.model), 28, t.Radius.SM) })
		emitIf(meta != "", func() { capTxt(meta, t.Color.FgPrimary, style.FontFeatures("tnum")) })
		emitIf(summary != "", func() {
			emitIf(meta != "", func() { tertiaryCaption("·").Style(singleEnd) })
			capTxt(summary, t.Color.FgSecondary, style.Pretty(true), style.FontFeatures("tnum"))
		})
	})
	return revoked, hasEligible, engineReady, compatModels
}

func (w *viewState) candidateFields() {
	w.verifyTaskEngines()
	w.reconcileCandidateSelection()
	t := design.TokensOf()
	if w.sweepModeSwitchWithParams(func() { _, _, _, _ = w.renderCandidateEngineModelPicker(); w.sweepSelection() }) {
		return
	}
	if w.agentBench == nil || (!w.agentBench.selected && !w.agentBench.sweep) {
		w.renderBenchmarkPreflightStrip()
	}
	revoked, hasEligible, engineReady, compatModels := w.renderCandidateEngineModelPicker()
	if w.agentBenchSelection() {
		return
	}
	checked := w.checkedBundles()
	emitIf(w.progress != nil, func() {
		w.renderBundlePicker("bundle-card-", "bundle-required-slot", w.progress.Bundles, true, len(checked))
	})
	w.localSelectionView()
	createDisabled := w.environmentMissing() || !w.preflightReady() || w.busy || !engineReady || w.model == "" || len(compatModels) == 0 ||
		revoked || !hasEligible || len(checked) == 0 || w.engineState.State == "orphaned" || w.localSelectionError() != ""
	hintRow := func(lead func(), text string, tail func()) {
		lead()
		prettyText(text).Style(style.Grow(1), style.MinWidth(160))
		tail()
	}
	viewEnginesBtn := func() {
		outlineIconButton(remixicon.Cpu, tr("dashboard.candidate.view_engines")).OnClick(w.withNotify(func() { w.navigateTo("engines", "") }))
	}
	candidateHintStrip("candidate-engine-revoked", revoked, func() {
		hintRow(func() { statusBadge(tr("dashboard.candidate.revoked_badge"), t.State.ForKind(design.StateWarning)) }, trf("dashboard.candidate.revoked_reason", "engine", w.engine, "reason", human(w.eligibility(w.engine).Reason)), viewEnginesBtn)
	})
	candidateHintStrip("candidate-no-eligible-engine", !revoked && !hasEligible && w.checks.Checking == 0 && !w.engineVerifyPending, func() {
		if badName, badEl, ok := w.firstIneligibleEngine(); ok {
			hintRow(func() { statusBadge(tr("common.unavailable"), t.State.ForKind(design.StateWarning)) }, badName+" · "+human(badEl.Reason), viewEnginesBtn)
			return
		}
		hintRow(func() { svgGlyph(remixicon.Cpu, 14, t.Color.FgSecondary) }, tr("dashboard.candidate.no_engines"), func() {
			tipRow(t.Space.Rel.Tight, func() {
				outlineIconButton(remixicon.Download, tr("common.action.go_overview")).OnClick(w.withNotify(func() { w.navigateTo("engines", "") }))
				outlineIconButton(remixicon.Link, tr("common.action.register_local_engine")).OnClick(w.withNotify(func() { w.openLocalEngineWizard("") }))
			}, noShrink)
		})
	})
	candidateHintStrip("candidate-no-compat-models", engineReady && len(compatModels) == 0, func() {
		hintRow(func() { svgGlyph(remixicon.Box, 14, t.Color.FgSecondary) }, tr("dashboard.candidate.no_compatible_models_hint"), func() {
			w.renderDownloadCompatibleModelsButton(w.engine, w.modelsReturnToBenchmark())
		})
	})
	collapseReveal("candidate-orphan-actions", w.engineState.State == "orphaned", t.Space.Rel.Atomic, w.stopOrphanButton)
	onBat := false
	if snap, err := parseDeviceSnapshot(w.device.Snapshot); err == nil && snap != nil {
		hw := snap.object("hardware")
		online, ok := hw["ac_online"].(bool)
		onBat = hw["platform"] == "Darwin" && ok && !online
	}
	compactNoticeReveal("candidate-battery-warning", onBat, t.Space.Rel.Atomic, design.StateWarning, tr("dashboard.candidate.macos_battery_warning"))
	w.renderBenchmarkProcessInterference("candidate-process-interference", true, w.reusableStandalonePIDForBenchmark())
	w.renderBenchmarkCostSummaryBar(checked, createDisabled)
}
func (w *viewState) activeRunViewWithBar(task *core.RunTask, embedBar bool) {
	t, id, p := design.TokensOf(), task.TaskId, w.runProgress
	value, label := -1.0, pick(task.PreparationStage != "", taskLabelFor(design.ContextLocale(), *task), tr("dashboard.run.waiting_progress"))
	if p != nil && p.Total != nil && *p.Total > 0 {
		emitIf(p.Done > 0 || p.CurrentCaseId != nil, func() { value = progressValue(p.Done, p.Total) })
		label = trf("dashboard.run.cases_progress", "done", p.Done, "total", *p.Total)
		if phase := emptyText(p.Phase); phase != "" && p.Done == 0 && p.CurrentCaseId == nil {
			label += " · " + stateLabelFor(design.ContextLocale(), phase)
		}
	}
	hWrap(t.Space.Rel.Tight, func() {
		rowOf(t.Space.Rel.Tight, func() {
			if w.model != "" {
				modelIconBox(w.modelIconHint(w.model), 30, t.Radius.SM)
			} else {
				svgGlyph(remixicon.Play, 15, t.State.ForKind(design.StateActive))
			}
			if bn := emptyText(task.Bundle); bn != "" {
				truncTextMiddle(bn, t.Type.Section, 700, t.Color.FgPrimary, false).Style(maxFill)
			} else {
				heading(tr("dashboard.run.heading"), 3)
			}
			emitIf(w.model != "", func() { truncTextMiddle(w.model, t.Type.Caption, 400, t.Color.FgSecondary, false).Style(maxFill) })
			emitIf(w.engine != "", func() { w.enginePill(w.engine) })
			computeBackendBadge(cmp.Or(task.Backend, w.engineComputeBackendByName(w.engine)))
			if tl, tk, ok := taskThinkingBadge(*task); ok {
				smBadge(tl, tk, badgeSoft)
			}
		}, style.Grow(1), style.MinWidth(180), style.Wrap(true))
		tipRow(t.Space.Rel.Tight, func() {
			w.cancelRunGate(id, task.State, w.withNotify(func() {
				if w.task.stage != "" {
					w.newBenchmarkWithSelection(w.engine, w.model)
				} else {
					w.guideWork(func() (string, *core.ApiError) { _, e := w.cancelRunTask(id); return "", e })
				}
			}))
		}, noShrink)
	})
	emitIf(embedBar, func() { progressBar(value, tr("dashboard.run.progress_bar_label")) })
	collapseReveal("run-cancelling-notice-"+id, task.State == "cancelling", t.Space.Rel.Atomic, func() {
		capTxt(tr("dashboard.run.cancelling_notice"), t.State.ForKind(design.StateWarning), style.Pretty(true))
	})
	liveRun := task.State != "cancelling"
	var elapsedSig *ui.Signal[string]
	var elapsedStatic string
	emitIf(liveRun, func() { elapsedSig, elapsedStatic = w.taskElapsedSignal(emptyText(task.StartedAt), "· ") })
	timingEst := core.EstimateRunTiming(*task, p, time.Now())
	keyRow("run-elapsed-"+id, t.Space.Rel.Tight, func() {
		centeredSlot(15, 15, func() {
			if liveRun {
				design.DotEqualizer("dash-run-eq-"+id, 15, t.Color.Active.Solid, "")
			} else {
				design.StaticStatusDot(t.Color.Active.Solid)
			}
		})
		sampleTotal := max(int64(999), pick(p != nil && p.Total != nil, func() int64 { return *p.Total }, func() int64 { return 0 })())
		boxOf(func() { tipTrunc(ui.Text(label).Style(tnumSingle, style.MinWidth(0)), label, t.Type.Body, false) }, style.MinWidth(tabularSampleWidth(trf("dashboard.run.cases_progress", "done", sampleTotal, "total", sampleTotal), t.Type.Body, 400)), maxFill)
		boxOf(func() {
			emitIf(elapsedSig != nil, func() { captionNumSignal(elapsedSig).Style(style.SingleLine(true)) })
			emitIf(elapsedSig == nil && elapsedStatic != "", func() { captionNum(elapsedStatic).Style(style.SingleLine(true)) })
		}, style.MinWidth(elapsedPillMinWidth()+tabularSampleWidth("· ", t.Type.Caption, 400)), noShrink)
		emitIf(liveRun && timingEst.EstimatedRemainingMS != nil, func() {
			smBadge(trf("detail.timing.eta_remaining", "duration", formatCompactDurationMS(*timingEst.EstimatedRemainingMS)), design.StateInfo, badgeSoft)
		})
		rowOf(0, func() {
			if cid := pick(p != nil, func() string { return emptyText(p.CurrentCaseId) }, func() string { return "" })(); cid != "" {
				caseText, sc, hc := trf("detail.current_case", "case_id", cid), design.StateScale(design.StateActive), currentPreferences().HighContrast
				boxOf(func() { truncTextMiddle(caseText, currentTheme().Rem(.86), 400, sc.Fg, true).Style(maxFill) },
					style.MinWidth(pick(isCompactContent(640), float32(0), float32(120))), maxFill, style.Shrink(1), centerXY,
					style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Full),
					style.Background(pick(hc, t.Color.Surface, sc.SubtleBg)), border1(pick(hc, sc.Border, style.Transparent))).Label(caseText)
			}
		}, growMin0, style.MinHeight(badgeRowMinHeight()), style.Justify(style.End))
		emitIf(embedBar, func() {
			rowOf(0, func() {
				emitIf(value >= 0, func() {
					txtOf(fmt.Sprintf("%.0f%%", value*100), t.Type.Section, t.State.ForKind(design.StateActive), style.FontWeight(style.Bold), tnumSingle)
				})
			}, style.MinWidth(tabularSampleWidth("100%", t.Type.Section, 700)), noShrink, style.Justify(style.End))
		})
	}, wFill, style.Padding(t.Space.Inset.NestedY, 0))
}

var dashBundleDescKeys = map[string]string{
	inferyard.DefaultBundleCore:    "dashboard.bundle.desc_core",
	inferyard.DefaultBundlePelican: "dashboard.bundle.desc_pelican",
	inferyard.DefaultBundleOSOps:   "dashboard.bundle.desc_os_ops",
}

func benchmarkBundleMeta(bundle string) (questions, minMin, maxMin int, known bool) {
	switch inferyard.CanonicalBundleName(strings.TrimSpace(bundle)) {
	case inferyard.DefaultBundleCore:
		return 120, 6, 12, true
	case inferyard.DefaultBundlePelican:
		return 1, 1, 2, true
	case inferyard.DefaultBundleOSOps:
		return 30, 5, 10, true
	default:
		return 0, 0, 0, false
	}
}

func benchmarkBundleMetaText(bundle string) string {
	q, minM, maxM, known := benchmarkBundleMeta(bundle)
	if !known {
		return tr("dashboard.bundle.meta_external")
	}
	key := pick(q == 1, "dashboard.bundle.meta_single_eta", "dashboard.bundle.meta_count_eta")
	return trf(key, "questions", q, "min", minM, "max", maxM)
}

func benchmarkSelectionCostSummary(bundles []string) string {
	if len(bundles) == 0 {
		return tr("dashboard.cost.none_selected")
	}
	totalQ, totalMin, totalMax, knownCount, unknownCount := 0, 0, 0, 0, 0
	for _, b := range bundles {
		q, minM, maxM, known := benchmarkBundleMeta(b)
		if known {
			knownCount++
			totalQ += q
			totalMin += minM
			totalMax += maxM
		} else {
			unknownCount++
		}
	}
	if knownCount == 0 {
		return trf("dashboard.cost.selected_summary_external", "suites", len(bundles))
	}
	if unknownCount > 0 {
		return trf("dashboard.cost.selected_summary_mixed", "suites", len(bundles), "questions", totalQ, "min", totalMin)
	}
	if len(bundles) == 1 {
		return trf("dashboard.cost.selected_summary_one", "questions", totalQ, "min", totalMin, "max", totalMax)
	}
	return trf("dashboard.cost.selected_summary", "suites", len(bundles), "questions", totalQ, "min", totalMin, "max", totalMax)
}

func (s *viewState) benchmarkHardwareLine() string {
	snap, err := parseDeviceSnapshot(s.device.Snapshot)
	if err != nil || snap == nil {
		return ""
	}
	hw, missing := snap.object("hardware"), tr("common.unknown")
	cpu, mem := deviceMeasurementFor(hw, "cpu_model", false), deviceBytesFor(hw["memory_total_bytes"])
	return joinNonEmptyParts(pick(cpu != missing, cpu, ""), pick(mem != missing, mem, ""))
}

func (w *viewState) assessBenchmarkModelMemory(m core.ModelAsset) core.DualLayerMemoryAssessment {
	fam := w.serviceParamsEngineFamily(w.engine)
	ctxSz := w.benchmarkDefaultContext(m, true, defaultBenchmarkContextSize)
	return core.AssessDualLayerMemory(w.device.Snapshot, w.device.CapturedAt, w.activeStandaloneServices(), m, fam, ctxSz, nil, nil, "")
}

func (w *viewState) buildCandidateRichModelOptions(models []core.ModelAsset) []richModelOption {
	active := w.activeStandaloneServices()
	opts := make([]richModelOption, 0, len(models))
	for _, m := range models {
		assess := w.assessBenchmarkModelMemory(m)
		running := slices.ContainsFunc(active, func(svc core.EngineState) bool {
			return svc.State == "running" && (svc.ModelName == m.Name || standaloneServiceMatchesModel(svc, m))
		})
		opts = append(opts, buildRichModelOption(m, w.engine, assess, running))
	}
	return opts
}

func (s *viewState) renderBenchmarkPreflightStrip() {
	type preflightExpandKey struct{}
	t := design.TokensOf()
	expanded := pageStateOr(preflightExpandKey{}, func() bool { return false })
	ready := !s.environmentMissing() && s.preflightReady() && !s.stepFailed()
	hwLine := s.benchmarkHardwareLine()
	scale := design.StateScale(pick(ready, design.StateSuccess, design.StateWarning))
	hc := currentPreferences().HighContrast

	var summary string
	if ready {
		if hwLine != "" {
			summary = trf("dashboard.preflight.ready_summary_hw", "hardware", hwLine)
		} else {
			summary = tr("dashboard.preflight.ready_summary")
		}
	} else {
		summary = tr("dashboard.preflight.needs_attention")
	}

	keyCol("dashboard-preflight-strip", t.Space.Rel.Atomic, func() {
		toggleLabel := tr(pick(*expanded, "dashboard.preflight.collapse", "dashboard.preflight.expand"))
		strip := ui.ButtonBase().Key("dashboard-preflight-summary").Role(ui.RoleButton).Expanded(*expanded).Label(summary).Style(
			fillMin0, style.Align(style.Center), style.Gap(t.Space.Rel.Tight),
			style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
			style.Radius(t.Radius.Control),
			style.Background(pick(hc, t.Color.Surface, scale.SubtleBg)),
			border1(scale.Border),
			style.Hover(style.Background(pick(hc, t.Color.SurfaceHover, scale.SubtleBg.Mix(t.Color.SurfaceHover, .25)))),
			style.Cursor(style.CursorPointer),
		).OnClick(s.withNotify(func() { *expanded = !*expanded }))
		strip.Children(func() {
			svgGlyph(pick(ready, remixicon.CircleCheck, remixicon.TriangleAlert), 14, scale.Fg)
			capTxt(summary, scale.Fg, style.FontWeight(600), growMin0, style.SingleLine(true)).TruncateMiddle()
			hShrink(t.Space.Rel.Atomic, func() {
				capTxt(toggleLabel, scale.Fg, style.SingleLine(true))
				svgGlyph(pick(*expanded, remixicon.ChevronUp, remixicon.ChevronDown), 13, scale.Fg)
			})
		})

		collapseReveal("dashboard-preflight-details", *expanded || !ready, t.Space.Rel.Atomic, func() {
			eligEngines := 0
			for _, e := range s.registry.Engines {
				if el := s.eligibility(e.Name); el.State == core.EngineCheckEligible || (!s.checks.Supported && el.State != core.EngineCheckIneligible) {
					eligEngines++
				}
			}
			availModels := 0
			for _, m := range s.registry.Models {
				if m.Available {
					availModels++
				}
			}
			envOK, hwOK := !s.environmentMissing(), s.preflightReady()
			checkItem := func(ok bool, text string) {
				itemScale := design.StateScale(pick(ok, design.StateSuccess, design.StateWarning))
				hCenter(t.Space.Rel.Tight, func() {
					svgGlyph(pick(ok, remixicon.CircleCheck, remixicon.TriangleAlert), 13, itemScale.Fg)
					capTxt(text, pick(ok, t.Color.FgPrimary, itemScale.Fg), style.Pretty(true), style.MinWidth(0))
				}).Style(fillMin0)
			}
			sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				checkItem(envOK, tr(pick(envOK, "dashboard.preflight.item.env_ok", "dashboard.preflight.item.env_pending")))
				hwText := tr("dashboard.preflight.item.hw_pending")
				if hwOK {
					hwText = pick(hwLine != "", trf("dashboard.preflight.item.hw_ok", "hardware", hwLine), tr("dashboard.preflight.item.hw_ok_simple"))
				}
				checkItem(hwOK, hwText)
				checkItem(eligEngines > 0 && availModels > 0, trf("dashboard.preflight.item.assets_ok", "engines", eligEngines, "models", availModels))
				hRow(t.Space.Rel.Tight, func() {
					ui.Spacer()
					outlineIconButton(remixicon.Cpu, tr("dashboard.device_check.open_device")).OnClick(s.withNotify(func() {
						s.openOverviewHardwareDetails()
						s.navigateTo("overview", "")
					}))
				})
			})
		})
	})
}

func (w *viewState) renderBenchmarkCostSummaryBar(checked []string, createDisabled bool) {
	t := design.TokensOf()
	costText := benchmarkSelectionCostSummary(checked)
	var assess core.DualLayerMemoryAssessment
	if m := w.selectedModel(); m != nil && w.engine != "" {
		assess = w.assessBenchmarkModelMemory(*m)
	}
	design.ApplyMaterial(ui.Column().Key("dashboard-cost-summary-bar").Style(
		fillMin0, style.Gap(t.Space.Rel.Tight),
		style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface),
	), design.MaterialSunken).Children(func() {
		hWrapCenter(t.Space.Rel.Group, func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				hCenter(t.Space.Rel.Tight, func() {
					svgGlyph(remixicon.Clock, 14, pick(len(checked) > 0, t.Color.AccentFg, t.Color.FgTertiary))
					bodyTxt(costText, pick(len(checked) > 0, t.Color.FgPrimary, t.Color.FgSecondary), style.FontWeight(600), style.FontFeatures("tnum"), style.Pretty(true), style.MinWidth(0))
				}).Style(fillMin0)
				emitIf(assess.Live.Known || assess.Hardware.Known, func() {
					renderDualLayerMemoryBadges(assess)
				})
			})
			primaryButton(tr("dashboard.candidate.start")).Disabled(createDisabled).OnClick(w.withNotify(w.startBenchmark))
		}).Style(fillMin0)
	})
}

func (s *viewState) renderBundlePicker(keyPrefix, requiredSlotKey string, bundles []inferyard.BundleProgress, showPhase bool, selectedCount int) {
	t := design.TokensOf()
	ui.Field(tr("common.task_set"), func() {
		gridHost := ui.Box().Style(fillMin0)
		cols := gridColumnsForWidth(containerWidth(gridHost, 0), 260, t.Space.Rel.Tight, min(3, max(1, len(bundles))))
		gridHost.Children(func() {
			gridCols(cols, t.Space.Rel.Tight).Children(func() {
				for _, bundle := range bundles {
					bundle, name := bundle, bundle.Bundle
					checked, cbSig := s.selectedBundles[name], ui.NewSignal(s.selectedBundles[name])
					ui.Watch(cbSig.Get, func(v, _ bool) {
						emitIf(s.selectedBundles[name] != v, func() { s.selectedBundles[name] = v; s.notify() })
					})
					tile := ui.Column().Key(keyPrefix+name).Style(fillMin0, style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX), style.Radius(t.Radius.Control),
						style.Background(pick(checked, t.Color.AccentSubtleBg, t.Color.Sunken)),
						border1(pick(checked, t.Color.BorderStrong, t.Color.BorderSubtle)),
						styleIf(!checked, style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong))))
					tile.OnClick(s.withNotify(func() { next := !s.selectedBundles[name]; s.selectedBundles[name] = next; cbSig.Set(next) })).Children(func() {
						hWrap(t.Space.Rel.Tight, func() {
							design.Checkbox(cbSig, name)
							emitIf(showPhase, func() {
								ui.Box().Style(style.Grow(1))
								smBadge(stateLabel(bundle.Phase), bundlePhaseKind(bundle.Phase), badgeSoft)
							})
						})
						desc := inferyard.ResolveLocalizedText(bundle.Description, l10n.CurrentLocale())
						emitIf(desc == "" && dashBundleDescKeys[bundle.Bundle] != "", func() { desc = l10n.TR(dashBundleDescKeys[bundle.Bundle]) })
						emitIf(desc != "", func() {
							tipTrunc(capTxt(desc, t.Color.FgSecondary, style.Pretty(true), style.MinWidth(0), style.MaxLines(2)), desc, t.Type.Caption, false)
						})
						metaText := benchmarkBundleMetaText(name)
						hCenter(t.Space.Rel.Atomic, func() {
							svgGlyph(remixicon.Clock, 11, t.Color.FgTertiary)
							txtOf(metaText, t.Type.ShellLabel, t.Color.FgSecondary, tnumSingle, style.MinWidth(0))
						}).Style(fillMin0)
					})
				}
			})
		})
	})
	boxOf(func() {
		emitIf(selectedCount == 0, func() { capTxt(tr("dashboard.candidate.select_bundle_required"), t.State.ForKind(design.StateWarning)) })
	}, wFill, style.MinHeight(captionLineHeight())).Key(requiredSlotKey)
}
func blockedPlan(b inferyard.BundleProgress) bool {
	args, e := inferyard.SplitCommand(emptyText(b.NextCommand))
	return e == nil && slices.Contains(args, "--plan")
}
func (s *viewState) taskBundles() []inferyard.BundleProgress {
	if s.progress == nil {
		return nil
	}
	if len(s.task.bundles) == 0 {
		return s.progress.Bundles
	}
	return retainSlice(s.progress.Bundles, func(b inferyard.BundleProgress) bool { return slices.Contains(s.task.bundles, b.Bundle) })
}
func (s *viewState) verifyTaskEngines() {
	if s.service == nil || s.isHeadlessView() || s.engineVerifyPending {
		return
	}
	unchecked := s.hasUncheckedRegistryEngine()
	if !unchecked && (s.win == nil || s.task.stage != "prepare_candidate" || s.busy || s.refreshing || (!s.task.lastVerify.IsZero() && time.Since(s.task.lastVerify) < 5*time.Second)) {
		return
	}
	s.task.lastVerify, s.engineVerifyPending = time.Now(), true
	go func() {
		s.service.VerifyEngines()
		s.updateView(func() {
			s.engineVerifyPending = false
			emitIf(s.ctx == nil || s.ctx.Err() == nil, func() { s.checks = s.service.EngineChecks() })
		})
	}()
}

// --- Service Binding, Logs & Actions ---

var openLogPathFunc = core.OpenPathInOS

func (w *viewState) openEngineLogFile(logPath string) {
	target := logPath
	if w.service != nil && !filepath.IsAbs(target) {
		if resolved, err := w.service.ResolveEngineLogPath(target); err == nil {
			target = resolved
		}
	}
	if err := openLogPathFunc(target); err != nil {
		w.failure, w.failurePage = &core.ApiError{Code: "io_error", Message: l10n.TRf("common.open_log_failed", "error", err.Error())}, w.selected
	}
}

func (w *viewState) engineLogDiagnosticsView() {
	type followKey struct{ path string }
	t, logPath := design.TokensOf(), w.engineState.LogPath
	keyCol("engine-log-diagnostics", t.Space.Rel.Atomic, func() {
		design.FoldKeyed("engine-log-tail", tr("dashboard.engine_log.tail_fold"), func() {
			if strings.TrimSpace(logPath) == "" {
				keyCol("engine-log-tail-body", 0, func() { secondaryCaption(tr("dashboard.engine_log.empty")) }, sizeHeightTransition())
				return
			}
			tail, err, loaded := w.cachedLogTail("engine:"+logPath, func() (string, error) {
				if w.service != nil {
					return w.service.EngineLogTail(logPath, 20)
				}
				return core.ReadLogTail(logPath, 20)
			})
			logBuf, follow := w.streams.Sync("log-engine-"+logPath, tail, !loaded || w.engineState.State == "starting"), pageStateOr(followKey{logPath}, newStreamFollowState)
			keyCol("engine-log-tail-body", 0, func() {
				switch {
				case !loaded:
					design.StreamWaitIndicator(design.StreamWaitOptions{Key: "engine-log-" + logPath, Label: tr("reports.list.loading"), Font: ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500}, Ink: t.Color.FgPrimary, Dark: currentTheme().Dark, Reduced: !design.MotionAnimated(), Buffer: logBuf})
				case err != nil:
					capTxt(trf("dashboard.engine_log.read_failed", "error", err.Error()), t.State.ForKind(design.StateDanger))
				case tail == "":
					secondaryCaption(tr("dashboard.engine_log.empty"))
				default:
					activeFn := func() bool { return logBuf.Streaming() || !logBuf.Settled() }
					follow.sync(activeFn())
					follow.watchScroll(activeFn)
					_, bodyBg, bdrCol := studioCodeSurfaceColors(false)
					logHost := ui.Column().Key("engine-log-tail-host").Style(wFill, style.MaxHeight(260), style.Radius(t.Radius.Inset), style.Overflow(style.Clip), style.Background(bodyBg)).Busy(activeFn())
					if currentPreferences().HighContrast {
						design.ApplyBorderOverlay(logHost, 1.5, bdrCol, t.Radius.Inset)
					} else {
						logHost.Style(border1(bdrCol))
					}
					logHost.Children(func() {
						sc := ui.ScrollView().Key("engine-log-tail-scroll").TrackScroll(follow.scrollState()).Scrollbars(false).Style(wFill, style.MaxHeight(260)).Label(tr("dashboard.engine_log.tail_label"))
						sc.Children(func() {
							boxOf(func() {
								renderStudioStreamCode("engine-log-"+logPath, logBuf.VisibleText(), "log", ui.Font{Family: "monospace", Size: t.Type.ShellLabel, Lang: uiLang()}, 1.55, t.Color.FgPrimary, false, logBuf)
							}, wFill, style.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedX))
						})
						design.RenderOverlayScrollbars(logHost, sc, design.OverlayScrollbarOptions{Key: "engine-log-" + logPath, Scroll: follow.scrollState(), Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: bodyBg})
						ui.Show(follow.showJumpButton, func() { renderJumpToLatestPill("jump-engine-log", follow.jumpToLatest) })
					})
				}
			}, sizeHeightTransition(), styleIf(!loaded, style.MinHeight(120), centerXY))
		})
	})
}
func (w *viewState) serviceViewWithBar(embedBar bool) {
	t, sz := design.TokensOf(), squareIconButtonSize()
	rev := func(k string, on bool, fn func()) { collapseReveal(k, on, t.Space.Rel.Atomic, fn) }
	showLogIcon, showStopIcon := (w.stepFailed() || w.engineState.State == "failed") && w.engineState.LogPath != "", w.engineState.State == "starting" || w.engineState.State == "running"
	runText, stopText := trf("dashboard.service.running_badge", "pid", w.engineState.Pid, "endpoint", w.engineState.Endpoint), tr("dashboard.service.stopping_badge")
	statusMinW := dotBadgeMinWidth(t.Type.Caption, 14+t.Space.Rel.Atomic, runText, stopText)
	tipRow(t.Space.Rel.Tight, func() {
		heading(tr("dashboard.service.heading"), 3)
		emitIf(w.engineState.State == "running" || w.engineState.State == "stopping", func() {
			collapseSlot("dashboard-service-status-badge", func() {
				isRun := w.engineState.State == "running"
				badge(pick(isRun, runText, stopText), pick(isRun, design.StateSuccess, design.StateWarning), badgeOptions{Style: badgeDot, Live: !isRun}).Style(style.MinWidth(statusMinW))
			})
		})
		ui.Box().Style(style.Grow(1))
		centeredSlot(sz, sz, func() {
			emitIf(showLogIcon, func() {
				outlineIconButton(remixicon.FileText, tr("common.action.open_log")).OnClick(w.withNotify(func() { w.openEngineLogFile(w.engineState.LogPath) }))
			})
		})
		centeredSlot(sz, sz, func() { emitIf(showStopIcon, func() { w.stopEngineGate(w.withNotify(w.stopEngine)) }) })
	}, wFill, style.Wrap(true))
	compactNoticeReveal("service-binding-stale", w.bindingStale, t.Space.Rel.Atomic, design.StateDanger, tr("dashboard.service.binding_stale"))
	rev("service-step-failed", w.stepFailed(), func() {
		failureView(tr(pick(w.step() == 3, "dashboard.service.bind_failed_title", "dashboard.service.failed_title")), w.activeTaskFailure(), tr("dashboard.service.failed_hint"))
	})
	rev("service-log-diag", showLogIcon, w.engineLogDiagnosticsView)
	rev("service-orphaned-block", w.engineState.State == "orphaned", func() {
		if w.engineState.Error != nil {
			errorRecoveryBannerInReveal(w.engineState.Error, w.stopOrphanButton)
		} else {
			noticeBanner(noticeBannerOptions{
				Key: "service-orphaned-notice", Kind: design.StateWarning, Size: bannerCompact,
				Message: tr("dashboard.service.orphaned_notice"), Actions: w.stopOrphanButton, NoTransition: true,
			})
		}
	})
	rev("service-starting-block", w.engineState.State == "starting", func() {
		host := ui.Column().Key("engine-starting").Style(wFill, style.Gap(t.Space.Rel.Atomic))
		showBar, elapsed := delayedElapsed(host, "engine-starting", true)
		host.Children(func() {
			hRow(t.Space.Rel.Tight, func() {
				design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				ui.Text(trf("dashboard.service.starting", "pid", w.engineState.Pid)).Style(style.FontFeatures("tnum"))
			})
			rev("service-starting-bar", showBar && embedBar, func() { progressBar(-1, tr("dashboard.service.starting_progress")) })
			rev("service-starting-slow", showBar && elapsed >= loadingSlowThreshold, func() { ui.Text(tr("dashboard.service.starting_slow")).Style(style.TextColor(t.Color.FgSecondary)) })
		})
	})
	candidateReady := w.managedEngineCandidate() != ""
	for _, note := range [3]struct {
		k, m string
		on   bool
	}{
		{"service-need-candidate", tr("dashboard.service.need_candidate"), !candidateReady},
		{"service-locked-run", tr("dashboard.service.locked_during_run"), w.running() != nil},
		{"service-binding-bundle", trf("dashboard.service.binding_bundle", "bundle", displayName(w.bindingBundle)), w.binding},
	} {
		n := note
		rev(n.k, n.on, func() { ui.Text(n.m) })
	}
	design.FoldKeyed("bind-discovered-services", tr("dashboard.service.connect_existing_fold"), func() { w.discoveryBody(true) })
	design.Fold(tr("dashboard.service.manual_fold"), func() {
		w.ensureManualProcesses()
		heading(tr("dashboard.service.manual_heading"), 3)
		options := make([]string, len(w.processes))
		for i, p := range w.processes {
			options[i] = fmt.Sprintf("%d · %s", p.PID, p.Name)
		}
		searchableSelectField(&w.process, searchableSelectSpec{Name: tr("dashboard.service.manual_process"), Placeholder: tr("dashboard.service.manual_process_placeholder"), EmptyFormat: tr("dashboard.service.manual_process_empty"), Options: options})
		monoField(tr("common.service_endpoint"), tr("dashboard.service.manual_endpoint_desc"), "", urlError(w.bindEndpoint), &w.bindEndpoint)
		dialogActionsRow(func() {
			secondaryActionButton(tr("dashboard.service.manual_connect_button"), w.binding).Disabled(w.busy || w.running() != nil || w.process == "" || w.bindEndpoint == "").OnClick(w.withNotify(func() {
				emitIf(urlError(w.bindEndpoint) == "", func() {
					pid, _, _ := strings.Cut(w.process, " · ")
					cmd, e := w.bindCommand(pid, w.bindEndpoint)
					w.executeBindingFor(w.bindTargetBundle(), cmd, e)
				})
			}))
		})
	})
	startable, showRebind := w.engineState.State == "" || w.engineState.State == "stopped" || w.engineState.State == "failed", w.engineState.State == "running" && w.failure != nil
	dialogActionsRow(func() {
		b := w.bindTarget()
		rebindLbl := tr(pick(b != nil && b.BoundPath != nil, "dashboard.service.rebind_button", "dashboard.service.rebind_failed_button"))
		morphingLabelButton("service-rebind-btn", pick(showRebind, design.ButtonPrimary, design.ButtonOutline), design.SizeMD, rebindLbl).Disabled(!showRebind || w.busy || w.running() != nil).OnClick(w.withNotify(func() {
			if !showRebind {
				return
			}
			switch {
			case w.task.stage == "bind":
				w.retryBenchmark()
			case w.bindingPhase():
				w.bindDiscovered(w.engineState.Pid, w.engineState.Endpoint)
			case w.engineState.State != "running":
				w.executeBindingFor(w.bindTargetBundle(), "", core.Err("invalid_request"))
			default:
				cmd, e := w.bindCommand(strconv.FormatInt(w.engineState.Pid, 10), w.engineState.Endpoint)
				w.executeBindingFor(w.bindTargetBundle(), cmd, e)
			}
		}))
		pick(startable, primaryButton, button)(tr("common.action.start_service")).Disabled(w.busy || !candidateReady || !startable || w.running() != nil).OnClick(w.withNotify(w.startEngine))
	})
}

type bindingJob struct{ bundle, candidate string }

func (s *viewState) pendingBindJobs() (jobs []bindingJob) {
	for _, b := range s.taskBundles() {
		emitIf(b.Phase == "bound_missing", func() { jobs = append(jobs, bindingJob{b.Bundle, emptyText(b.CandidatePath)}) })
	}
	return
}
func (s *viewState) bindingPhase() bool {
	return s.progress != nil && !s.progress.DefaultScopeComplete && s.running() == nil && (s.progress.NextAction == "bind" || s.progress.NextAction == "run") && len(s.pendingBindJobs()) > 0
}
func (s *viewState) bindDiscovered(pid int64, endpoint string) {
	if s.busy || !s.bindingPhase() || pid <= 0 || endpoint == "" {
		return
	}
	workspace, jobs := s.progress.Workspace, s.pendingBindJobs()
	s.binding, s.bindFailure, s.failedBundle = true, nil, ""
	s.dashRunCancellable("", func(ctx context.Context) (string, *core.ApiError) {
		failed, e := func() (string, *core.ApiError) {
			for _, job := range jobs {
				if ctx.Err() != nil {
					return "", core.Err("cancelled")
				}
				cur, e := s.service.Progress(ctx)
				if e != nil {
					return job.bundle, e
				}
				p := cur.Progress
				if cur.ExitCode != 0 || p == nil || p.Workspace != workspace || (p.NextAction != "bind" && p.NextAction != "run") {
					return job.bundle, core.Err("binding_progress_changed")
				}
				var cmd string
				for _, b := range p.Bundles {
					if b.Bundle == job.bundle && b.Phase == "bound_missing" && b.NextAction == "bind" && emptyText(b.CandidatePath) == job.candidate && job.candidate != "" {
						if _, err := inferyard.SplitCommand(emptyText(b.NextCommand)); err != nil {
							return job.bundle, core.Err("binding_progress_changed")
						}
						one := *p
						one.Bundles = []inferyard.BundleProgress{b}
						view := viewState{benchmarksViewState: benchmarksViewState{progress: &one, candidate: job.candidate}}
						if cmd, e = view.bindCommand(strconv.FormatInt(pid, 10), endpoint); e != nil {
							return job.bundle, e
						}
						break
					}
				}
				if cmd == "" {
					return job.bundle, core.Err("binding_progress_changed")
				}
				bName := job.bundle
				s.updateView(func() { s.bindingBundle = bName })
				if e := runWizardCommand(ctx, s.service.WizardExecute, cmd); e != nil {
					return bName, e
				}
			}
			return "", nil
		}()
		s.updateView(func() {
			s.binding, s.bindingBundle = false, ""
			if e != nil {
				s.failBindingFor(failed, e)
			} else {
				s.failedBundle = ""
				s.clearRecoveredBinding()
			}
		})
		return pick(e == nil, l10n.TR("dashboard.toast.all_bundles_bound"), ""), e
	})
}
func wizardFailure(r core.WizardResult) *core.ApiError {
	return &core.ApiError{Code: string(r.Status), Message: human(pick(len(r.Limitations) > 0, func() string { return r.Limitations[0] }, func() string { return string(r.Status) })()), Limitations: r.Limitations}
}
func (w *viewState) findTaskBundle(pred func(*inferyard.BundleProgress) bool) *inferyard.BundleProgress {
	if w.progress != nil {
		for i := range w.progress.Bundles {
			if b := &w.progress.Bundles[i]; (len(w.task.bundles) == 0 || slices.Contains(w.task.bundles, b.Bundle)) && b.Phase != "run_complete" && pred(b) {
				return b
			}
		}
	}
	return nil
}
func (w *viewState) active() *inferyard.BundleProgress {
	return w.findTaskBundle(func(*inferyard.BundleProgress) bool { return true })
}
func (w *viewState) bindTarget() *inferyard.BundleProgress {
	if b := w.findTaskBundle(func(b *inferyard.BundleProgress) bool { return b.NextAction == "bind" || b.BoundPath == nil }); b != nil {
		return b
	}
	return w.active()
}
func activeRunTask(tasks []core.RunTask) (fallback *core.RunTask) {
	for i := range tasks {
		if terminal(tasks[i].State) {
			continue
		}
		if !tasks[i].Queued {
			return &tasks[i]
		}
		fallback = &tasks[i]
	}
	return
}
func (w *viewState) running() *core.RunTask { return activeRunTask(w.tasks) }
func (w *viewState) baseCommand() []string {
	if w.progress == nil {
		return nil
	}
	cmd := emptyText(w.progress.NextCommand)
	if b := w.active(); b != nil && b.NextAction == "resume" {
		cmd = emptyText(b.NextCommand)
	}
	args, e := inferyard.SplitCommand(cmd)
	if e != nil {
		return nil
	}
	emitIf(w.progress.NextAction == "prepare_candidate", func() { args = setArg(args, "--engine", w.engine) })
	emitIf(w.progress.NextAction == "device_check" && emptyText(w.ready.Models.Path) != "", func() { args = setArg(args, "--models-root", *w.ready.Models.Path) })
	return args
}
func (w *viewState) nextCommand() string {
	args := w.baseCommand()
	if args == nil {
		return ""
	}
	if w.progress.NextAction == "bind" {
		pid, _, _ := strings.Cut(w.process, " · ")
		args = setArg(setArg(args, "--pid", pid), "--endpoint", w.bindEndpoint)
	}
	return commandOf(args)
}
func (w *viewState) bindCommand(pid, endpoint string) (string, *core.ApiError) {
	b := w.bindTarget()
	if b == nil || w.progress == nil {
		return "", core.Err("invalid_request")
	}
	if b.Phase == "bound_missing" {
		args, err := inferyard.SplitCommand(emptyText(b.NextCommand))
		emitIf(err != nil, func() { args = w.baseCommand() })
		if len(args) < 2 || args[0] != "config" || args[1] != "bind" {
			return "", core.Err("invalid_request")
		}
		return commandOf(setArg(setArg(args, "--pid", pid), "--endpoint", endpoint)), nil
	}
	val, err := strconv.ParseInt(pid, 10, 64)
	if err != nil {
		return "", core.Err("invalid_request")
	}
	out, e := core.NextOutput(w.progress.Workspace, "bound", b.Bundle)
	if e != nil {
		return "", e
	}
	args, e := core.BindArgs(w.candidate, out, val, endpoint)
	return pick(e == nil, commandOf(args), ""), e
}
func runWizardCommand(ctx context.Context, execute func(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError), command string) *core.ApiError {
	r, e := execute(ctx, core.WizardRequest{Command: command})
	if e != nil {
		return e
	}
	if r.ExitCode != 0 {
		return wizardFailure(r)
	}
	return nil
}
func (s *viewState) startEngine() {
	if s.task.stage == "bind" && s.task.start.candidate != "" {
		s.retryBenchmark()
		return
	}
	if !s.beginStart() {
		return
	}
	candidate, bundle, workspace := s.candidate, *s.active(), s.progress.Workspace
	s.dashRunCancellable("", func(ctx context.Context) (string, *core.ApiError) {
		state, e := s.service.StartEngine(candidate)
		if e == nil && (state.State == "starting" || state.State == "stopping") {
			wake, unsub := dashSubscribeBus(s.service.Bus)
			defer unsub()
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for state.State == "starting" || state.State == "stopping" {
				if state = s.service.Engine(); state.State != "starting" && state.State != "stopping" {
					break
				}
				select {
				case <-ctx.Done():
					return "", core.Err("cancelled")
				case <-wake:
				case <-ticker.C:
				}
			}
		}
		if e != nil {
			return "", e
		}
		if state.State != "running" {
			return "", cmp.Or(state.Error, core.Err("engine_start_failed"))
		}
		if ctx.Err() != nil {
			return "", core.Err("cancelled")
		}
		if bundle.NextAction == "resume" || blockedPlan(bundle) {
			return l10n.TR("dashboard.toast.service_ready"), nil
		}
		cmd, _, e := benchmarkBindCommand(workspace, bundle, state)
		if e == nil {
			e = runWizardCommand(ctx, s.service.WizardExecute, cmd)
		}
		return pick(e == nil, l10n.TR("dashboard.toast.service_started_bound"), ""), e
	})
}
func (w *viewState) stopEngine() {
	w.guideWorkAsWithRefresh("", refreshCore, func() (string, *core.ApiError) { _, e := w.stopEngineCall(); return "", e })
}
func setArg(args []string, flag, value string) []string {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			args[i+1] = value
			return args
		}
	}
	return append(args, flag, value)
}
func commandOf(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = quote(a)
	}
	return "inferyard " + strings.Join(out, " ")
}
func (w *viewState) bindTargetBundle() string {
	if b := w.bindTarget(); b != nil {
		return b.Bundle
	}
	return ""
}
func (w *viewState) executeBindingFor(target, command string, e *core.ApiError) {
	if e != nil {
		w.failBindingFor(target, e)
		return
	}
	if w.busy {
		return
	}
	w.bindFailure, w.failedBundle = nil, ""
	w.dashRunCancellable("", func(ctx context.Context) (string, *core.ApiError) {
		if e := runWizardCommand(ctx, w.service.WizardExecute, command); e != nil {
			w.updateView(func() { w.failBindingFor(target, e) })
			return "", e
		}
		w.updateView(w.clearRecoveredBinding)
		return l10n.TR("dashboard.toast.bind_done"), nil
	})
}
func (w *viewState) updateView(fn func()) {
	run := func() { emitIf(fn != nil, fn); w.notifyAsync() }
	if w.updateWindow != nil {
		w.updateWindow(run)
	} else if w.win != nil {
		w.win.Update(run)
	} else {
		run()
	}
}
func (w *viewState) updateViewIfActive(fn func()) {
	emitIf((w.ctx == nil || w.ctx.Err() == nil) && !w.isHeadlessView(), func() { w.updateView(func() { emitIf(w.ctx == nil || w.ctx.Err() == nil, fn) }) })
}
func (w *viewState) beginStart() bool {
	if w.busy || w.running() != nil || w.candidate == "" || w.candidateInvalid || w.active() == nil {
		return false
	}
	w.beginAttempt()
	return true
}
func (w *viewState) beginAttempt() {
	emitIf(w.bindFailure != nil && w.failure != nil && w.failure.Code == w.bindFailure.Code, func() { w.failure = nil })
	w.bindFailure, w.failedBundle = nil, ""
}
func (w *viewState) failBindingFor(bundle string, e *core.ApiError) {
	emitIf(e != nil, func() { emitIf(bundle != "", func() { w.failedBundle = bundle }); w.bindFailure, w.failure = e, e })
}
func (w *viewState) clearRecoveredBinding() {
	w.engineFailureCleared, w.bindFailure, w.task.failure, w.failure = w.engineFailureKey(), nil, nil, nil
	emitIf(w.task.stage == "bind", func() { w.task.stage = "" })
}
func executeExistingBundle(ctx context.Context, b inferyard.BundleProgress, workspace string, state core.EngineState, execute func(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError)) *core.ApiError {
	args, err := inferyard.SplitCommand(emptyText(b.NextCommand))
	if blockedPlan(b) || b.NextAction == "none" || err != nil {
		return core.Err("invalid_request")
	}
	switch {
	case b.NextAction == "resume":
		if state.State != "running" {
			return core.Err("invalid_request")
		}
		args = setArg(setArg(args, "--endpoint-url", state.Endpoint), "--server-pid", strconv.FormatInt(state.Pid, 10))
	case state.State == "running" && state.Candidate != "" && b.CandidatePath != nil && state.Candidate == *b.CandidatePath:
		cmd, out, e := benchmarkBindCommand(workspace, b, state)
		if e != nil {
			return e
		}
		if e := runWizardCommand(ctx, execute, cmd); e != nil {
			return e
		}
		args = []string{"run", "--config", filepath.Join(out, "config.toml")}
	case b.NextAction == "run" && b.BoundPath != nil:
	default:
		return core.Err("invalid_request")
	}
	if ctx.Err() != nil {
		return core.Err("cancelled")
	}
	return runWizardCommand(ctx, execute, commandOf(args))
}

// --- Local Benchmark Prepare, Run, Reuse & Retry ---

type startChainResult struct {
	candidate, workspace, reportsRoot string
	localCandidates                   []core.CandidateRun
	existingService                   *core.EngineState
	localRequest                      *core.LocalCandidateRequest
}
type benchmarkBindings struct {
	pid, startTicks                            int64
	configs, candidates, localTasks, completed map[string]string
	failedBundle, initialExclusivity           string
	initialExclusivityEvidence                 *core.ExclusivityEvidence
	isolated, reuseMode                        bool
}
type benchmarkBackend interface {
	StartEngine(string) (core.EngineState, *core.ApiError)
	Engine() core.EngineState
	Progress(context.Context) (core.ProgressResponse, *core.ApiError)
	WizardExecute(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError)
	StartRuns(core.StartRunsRequest) ([]core.RunTask, *core.ApiError)
	RunTasks() []core.RunTask
}
type localBenchmarkBackend interface {
	PrepareLocalCandidates(context.Context, core.LocalCandidateRequest) ([]core.CandidateRun, *core.ApiError)
	StartCandidateRuns(core.CandidateRunsRequest) ([]core.RunTask, *core.ApiError)
}
type benchmarkFlowRequest struct {
	backend  benchmarkBackend
	result   startChainResult
	names    []string
	bindings *benchmarkBindings
	announce func(string)
	queued   func([]string)
	report   func([]string, string)
}

func (s *viewState) probeReusableStandaloneBeforeStart(svc core.EngineState, names []string) bool {
	modelName, engineName := s.model, s.engine
	checkSync := func(probe core.ExternalConnProbe) bool {
		if probe.Status != core.ExclusivityExternal {
			return false
		}
		budget := s.checkMemoryBudget(modelName, "", svc.ContextSize, svc.GPULayers)
		s.extCheckDialog = extConnCheckDialogState{
			open: true, autoStart: true, serviceID: svc.ServiceID, servicePID: svc.Pid, modelName: modelName, engineName: engineName,
			endpoint: svc.Endpoint, contextSize: svc.ContextSize, gpuLayers: svc.GPULayers, probe: probe, memoryBudget: budget, hasBudget: budget.Known,
		}
		return true
	}
	if s.probeServiceConnFunc != nil {
		return checkSync(s.probeServiceConnFunc(s.ctx, svc.ServiceID))
	}
	if s.service == nil || svc.ServiceID == "" {
		return false
	}
	if s.win == nil {
		return checkSync(s.service.ProbeServiceConnections(s.ctx, svc.ServiceID))
	}
	s.probingReuse, s.probeReuseSeq = true, s.probeReuseSeq+1
	seq, originNode := s.probeReuseSeq, s.activeNodeID()
	s.task = benchmarkTask{stage: "prepare_candidate", bundles: slices.Clone(names)}
	go func() {
		probe := s.service.ProbeServiceConnections(s.ctx, svc.ServiceID)
		s.runOnUI(func() {
			if seq != s.probeReuseSeq || s.activeNodeID() != originNode {
				return
			}
			s.probingReuse = false
			emitIf(!checkSync(probe), func() {
				s.pendingExclusivityMode, s.pendingExclusivity, s.pendingExclusivityEvidence = "reuse", "", nil
				s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID = strings.TrimSpace(svc.ServiceID), strings.TrimSpace(svc.Endpoint), svc.Pid
				s.pendingExclusivityModel, s.pendingExclusivityEngine = modelName, engineName
				s.startBenchmark()
			})
		})
	}()
	return true
}
func (s *viewState) finishBenchmarkRunUI(e *core.ApiError) {
	emitIf(s.service != nil, func() { s.tasks = s.service.RunTasks() })
	s.task.failure = e
	if e == nil {
		s.dismissNotificationByKey("benchmark:report-failed")
		return
	}
	s.failedBundle = s.task.bindings.failedBundle
	emitIf(e.Code != "cancelled" && s.task.stage == "report" && !s.onAnyPage("benchmarks"), func() {
		s.pushNavNotification("benchmark:report-failed", l10n.TR("reports.toast.create_failed"), l10n.TR("notif.run.failed.body"), design.StateDanger, true, l10n.TR("notif.action.troubleshoot"), "benchmarks")
	})
}
func (s *viewState) canStartLocalBenchmark(names []string) bool {
	return !s.environmentMissing() && s.preflightReady() && !s.busy && !s.probingReuse && len(names) > 0 && s.model != "" && s.hasSelectedUsableEngine() && s.engineState.State != "orphaned" && s.localSelectionError() == ""
}
func (w *viewState) startBenchmark() {
	names := w.checkedBundles()
	if !w.canStartLocalBenchmark(names) {
		return
	}
	matchesPending := w.pendingExclusivityMatchesTarget()
	emitIf(!matchesPending && (w.pendingExclusivityMode != "" || w.pendingExclusivity != ""), w.clearPendingExclusivity)
	skipGuard, reusedSvc := matchesPending && w.pendingExclusivityMode == "isolated", (*core.EngineState)(nil)
	if !skipGuard {
		if svc, ok := w.reusableStandaloneService(w.model, w.engine); ok {
			if !w.pendingExclusivityMatchesService(&svc) && w.probeReusableStandaloneBeforeStart(svc, names) {
				return
			}
			skipGuard, reusedSvc = true, &svc
		}
	}
	if !skipGuard && !w.guardStandaloneForBenchmark(w.startBenchmark) {
		return
	}
	reuseMatched := w.pendingExclusivityMatchesService(reusedSvc)
	initExcl := pick(reuseMatched, w.pendingExclusivity, "")
	initEv := pick(reuseMatched && initExcl == core.ExclusivityExternal, w.pendingExclusivityEvidence, nil)
	w.clearPendingExclusivity()
	w.beginAttempt()
	localReq := w.localCandidateRequest(names, reusedSvc)
	if localReq == nil {
		return
	}
	w.task = benchmarkTask{stage: "prepare_candidate", bundles: names, bindings: &benchmarkBindings{initialExclusivity: initExcl, initialExclusivityEvidence: initEv, isolated: skipGuard && reusedSvc == nil, reuseMode: reusedSvc != nil}}
	w.runBenchmarkAsync(names, func(ctx context.Context) (startChainResult, *core.ApiError) {
		cands, e := w.service.PrepareLocalCandidates(ctx, *localReq)
		if e != nil || len(cands) == 0 {
			return startChainResult{}, cmp.Or(e, core.Err("candidate_mismatch"))
		}
		settings := w.service.Settings()
		res := startChainResult{candidate: cands[0].CandidatePath, localCandidates: cands, localRequest: localReq, workspace: emptyText(settings.Effective.WorkspaceRoot), reportsRoot: emptyText(settings.Effective.ReportsRoot)}
		emitIf(localReq.ServicePID > 0, func() {
			res.existingService = &core.EngineState{State: "running", Pid: localReq.ServicePID, Endpoint: localReq.Endpoint}
		})
		w.runOnUI(func() { w.task.start = res })
		return res, nil
	})
}
func (s *viewState) runBenchmarkAsync(names []string, prepare func(context.Context) (startChainResult, *core.ApiError)) {
	s.dashRunCancellable("prepare-benchmark", func(ctx context.Context) (string, *core.ApiError) {
		result, e := prepare(ctx)
		if e == nil {
			e = runBenchmarkFlow(ctx, benchmarkFlowRequest{
				backend: s.service, result: result, names: names, bindings: s.task.bindings, queued: func([]string) {},
				announce: func(stage string) { s.runOnUI(func() { s.task.stage = stage }) },
				report: func(paths []string, out string) {
					s.runOnUI(func() { s.task.runs, s.task.report, s.task.stage = paths, out, "done" })
				},
			})
		}
		s.runOnUI(func() { s.finishBenchmarkRunUI(e) })
		return "", e
	})
}
func runBenchmarkFlow(ctx context.Context, flow benchmarkFlowRequest) *core.ApiError {
	if ctx.Err() != nil {
		return core.Err("cancelled")
	}
	local, ok := flow.backend.(localBenchmarkBackend)
	if !ok || flow.bindings == nil {
		return core.Err("invalid_request")
	}
	flow.bindings.failedBundle = ""
	emitIf(flow.bindings.completed == nil, func() { flow.bindings.completed = map[string]string{} })
	cands := retainSlice(flow.result.localCandidates, func(c core.CandidateRun) bool { return flow.bindings.completed[c.Bundle] == "" })
	if flow.bindings.localTasks != nil && len(cands) > 0 {
		if flow.result.localRequest == nil {
			return core.Err("candidate_mismatch")
		}
		req := *flow.result.localRequest
		req.Bundles = make([]string, len(cands))
		for i, c := range cands {
			req.Bundles[i] = c.Bundle
		}
		var err *core.ApiError
		if cands, err = local.PrepareLocalCandidates(ctx, req); err != nil {
			return err
		}
	}
	if len(cands) > 0 {
		flow.announce("run")
		tasks, startErr := local.StartCandidateRuns(core.CandidateRunsRequest{
			Candidates: cands, AllowSingleBundle: len(cands) == 1, AutoReport: true,
			ExistingService: flow.result.existingService, InitialExclusivity: flow.bindings.initialExclusivity, InitialExclusivityEvidence: flow.bindings.initialExclusivityEvidence,
		})
		if startErr != nil {
			return startErr
		}
		flow.bindings.localTasks = make(map[string]string, len(tasks))
		ids, order := make([]string, len(tasks)), make(map[string]int, len(flow.names))
		for i, task := range tasks {
			flow.bindings.localTasks[task.TaskId], ids[i] = emptyText(task.Bundle), task.TaskId
		}
		flow.queued(ids)
		for i, n := range flow.names {
			order[n] = i
		}
		var bus *core.EventBus
		if svc, ok := flow.backend.(*core.Service); ok && svc != nil {
			bus = svc.Bus
		}
		wake, unsub := dashSubscribeBus(bus)
		defer unsub()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		rank := func(e *core.ApiError) int {
			return pick(e == nil, 0, pick(e != nil && e.Code == "previous_scope_incomplete", 1, 2))
		}
		for {
			rem, stoppedOrder, stopped, bundle := len(flow.bindings.localTasks), 0, (*core.ApiError)(nil), ""
			for _, task := range flow.backend.RunTasks() {
				b, tracked := flow.bindings.localTasks[task.TaskId]
				if !tracked || !terminal(task.State) {
					continue
				}
				rem--
				if task.State == "done" && task.Error == nil && task.Exit != nil && task.Exit.ExitCode == 0 && emptyText(task.Exit.Completeness) == "complete" && emptyText(task.RunPath) != "" {
					flow.bindings.completed[b] = *task.RunPath
					continue
				}
				e := cmp.Or(task.Error, core.IncompleteRunError(task))
				if r, br := rank(e), rank(stopped); stopped == nil || r > br || (r == br && order[b] < stoppedOrder) {
					stopped, bundle, stoppedOrder = e, b, order[b]
				}
			}
			if rem <= 0 {
				if stopped != nil {
					flow.bindings.failedBundle = bundle
					return stopped
				}
				break
			}
			select {
			case <-ctx.Done():
				return core.Err("cancelled")
			case <-wake:
			case <-ticker.C:
			}
		}
	}
	paths := make([]string, 0, len(flow.names))
	for _, n := range flow.names {
		p := flow.bindings.completed[n]
		if info, err := os.Stat(filepath.Join(p, "manifest.json")); p == "" || err != nil || !info.Mode().IsRegular() {
			return core.Err("run_incomplete")
		}
		paths = append(paths, p)
	}
	if len(paths) == 0 {
		return core.Err("run_incomplete")
	}
	flow.announce("report")
	out, e := core.NextOutput(cmp.Or(flow.result.reportsRoot, flow.result.workspace), pick(flow.result.reportsRoot != "", "", "reports"), "summary")
	if e == nil {
		e = runWizardCommand(ctx, flow.backend.WizardExecute, commandOf(append(append([]string{"report", "--runs"}, paths...), "--out", out)))
	}
	emitIf(e == nil, func() { flow.report(paths, out) })
	return e
}
func benchmarkBindCommand(workspace string, b inferyard.BundleProgress, state core.EngineState) (string, string, *core.ApiError) {
	if b.CandidatePath == nil || state.Pid <= 0 || state.Endpoint == "" {
		return "", "", core.Err("invalid_request")
	}
	out, e := core.NextOutput(workspace, "bound", b.Bundle)
	if e != nil {
		return "", "", e
	}
	args, e := core.BindArgs(*b.CandidatePath, out, state.Pid, state.Endpoint)
	return pick(e == nil, commandOf(args), ""), pick(e == nil, out, ""), e
}
func (s *viewState) retryBenchmark() {
	if s.busy || (s.task.stage != "bind" && len(s.task.start.localCandidates) == 0) || s.task.failure == nil {
		return
	}
	reuseOK := s.task.bindings != nil && s.task.bindings.isolated
	if !reuseOK && s.task.bindings != nil && s.task.bindings.reuseMode && s.task.start.localRequest != nil && s.selectedEngineAsset() != nil {
		if svc, ok := s.reusableStandaloneService(s.model, s.engine); ok {
			s.task.start.localRequest.ServicePID, s.task.start.localRequest.Endpoint = svc.Pid, svc.Endpoint
			s.task.start.existingService, reuseOK = &core.EngineState{State: "running", Pid: svc.Pid, Endpoint: svc.Endpoint}, true
		} else {
			s.task.start.localRequest.ServicePID, s.task.start.localRequest.Endpoint, s.task.start.existingService = 0, "", nil
		}
	}
	if !reuseOK && !s.guardStandaloneForBenchmark(s.retryBenchmark) {
		return
	}
	s.beginAttempt()
	result := s.task.start
	s.runBenchmarkAsync(s.task.bundles, func(context.Context) (startChainResult, *core.ApiError) { return result, nil })
}
func (s *viewState) benchmarkDefaultContextForBundles(bundles []string, modelAsset core.ModelAsset, hasModel bool, floor int64) int64 {
	hasSVG, reasoningOn := slices.Contains(bundles, inferyard.DefaultBundlePelican), s != nil && s.effectiveReasoningMode() == core.ReasoningModeOn
	target := pick(hasSVG && reasoningOn, reasoningSVGDefaultContextSize, pick(hasSVG || (slices.Contains(bundles, inferyard.DefaultBundleOSOps) && reasoningOn), defaultBenchmarkContextSize, int64(0)))
	if target <= floor {
		return floor
	}
	if hasModel && modelAsset.Format != "strata_pack" && modelAsset.ContextLength != nil && *modelAsset.ContextLength > 0 && *modelAsset.ContextLength < target {
		return max(floor, *modelAsset.ContextLength)
	}
	return target
}
func (s *viewState) benchmarkDefaultContext(modelAsset core.ModelAsset, hasModel bool, floor int64) int64 {
	return pick(s != nil, func() int64 {
		return s.benchmarkDefaultContextForBundles(s.checkedBundles(), modelAsset, hasModel, floor)
	}, func() int64 { return floor })()
}
func (s *viewState) minReusableStandaloneContext(family string, modelAsset core.ModelAsset, hasModel bool) int64 {
	return s.benchmarkDefaultContext(modelAsset, hasModel, engineMinReusableContext(family))
}
func (s *viewState) reusableStandaloneService(modelName, engineName string) (core.EngineState, bool) {
	if s == nil || modelName == "" || engineName == "" {
		return core.EngineState{}, false
	}
	eng, hasEng := s.findEngineAsset(engineName)
	family, active := cmp.Or(eng.Family, pick(eng.Kind != "local_installation", "llama-cpp", "")), s.activeStandaloneServices()
	caps, known := engine.CapabilitiesOf(family)
	if !hasEng || (known && !caps.SupportsServiceReuse) || len(active) != 1 {
		return core.EngineState{}, false
	}
	modelAsset, hasModel := s.findModelAsset(modelName)
	svc := active[0]
	if svc.State != "running" || svc.Pid <= 0 || svc.LANAccess || core.HasForbiddenStandaloneExtraArgs(svc.ExtraArgs) {
		return core.EngineState{}, false
	}
	modelMatch := (svc.ModelName != "" && svc.ModelName == modelName) || displayName(svc.Model) == modelName || (hasModel && standaloneServiceMatchesModel(svc, modelAsset))
	engMatch := svc.EngineName == engineName || (svc.EngineName == "" && cmp.Or(svc.Family, "llama-cpp") == family && (eng.Kind == "local_installation" || eng.Path == "" || svc.Executable == "" || filepath.Base(eng.Path) == filepath.Base(svc.Executable)))
	effCtx := pick(caps.RequiresRuntimeConfig && svc.ContextSize <= 0, engineMinReusableContext(family), svc.ContextSize)
	if !modelMatch || !engMatch || effCtx < s.minReusableStandaloneContext(family, modelAsset, hasModel) {
		return core.EngineState{}, false
	}
	port := svc.Port
	if localURL, ok := serviceLocalURL(svc); port <= 0 && ok {
		if idx := strings.LastIndex(localURL, ":"); idx >= 0 {
			port, _ = strconv.Atoi(localURL[idx+1:])
		}
	}
	if port <= 0 {
		return core.EngineState{}, false
	}
	svc.Port, svc.Endpoint = port, fmt.Sprintf("http://127.0.0.1:%d", port)
	return svc, true
}
func (s *viewState) standaloneRunningForBenchmarkConflict() bool {
	return len(s.activeStandaloneServices()) > 0
}
func (s *viewState) guardStandaloneForBenchmark(action func()) bool {
	if !s.standaloneRunningForBenchmarkConflict() {
		return true
	}
	s.standalone.benchmarkConfirm, s.standalone.benchmarkAction = true, action
	return false
}

// --- Completion, Onboarding Assets, Resume Dialog & Helpers ---

func (s *viewState) completionView() {
	t, keys, path := design.TokensOf(), map[string]bool{}, s.task.report
	for _, p := range pick(len(s.task.runs) == 0 && s.progress != nil, func() []string { return s.progress.Report.Runs }, func() []string { return s.task.runs })() {
		keys[p] = true
	}
	runs := retainSlice(s.historyRuns(), func(r core.RunSummary) bool { return len(keys) > 0 && (keys[r.Path] || keys[r.RunId]) })
	emitIf(path == "" && s.progress != nil, func() { path = emptyText(s.progress.Report.Path) })
	keyCol("completion-body", t.Space.Rel.Group, func() {
		if len(runs) == 0 {
			secondaryCaption(tr("dashboard.completion.empty"))
			return
		}
		for _, r := range runs {
			host := ui.Column().Key("completion-run-"+r.Path).Style(fillMin0, style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.NestedY, 0))
			host.Children(func() {
				hWrap(t.Space.Rel.Tight, func() {
					title := pick(emptyText(r.ModelName) != "", emptyText(r.ModelName)+" · "+text(r.Bundle), text(r.Bundle))
					boxOf(func() { truncTextMiddle(title, t.Type.Body, 700, t.Color.FgPrimary, false) }, style.Grow(1), style.MinWidth(140), maxFill)
					smBadge(stateLabel(r.Status), historyStatusKind(r.Status), badgeSoft)
				})
				gridCols(contentColumns(200, 2), t.Space.Rel.Group).Children(func() {
					for _, cell := range [2][2]string{{tr("common.metric.pass_rate"), runPassRate(r)}, {tr("common.duration"), runDuration(r)}} {
						vStack(t.Space.Rel.Atomic, func() {
							secondaryCaption(cell[0])
							ui.Text(cell[1]).Style(style.FontWeight(style.Bold), style.FontFeatures("tnum"))
						})
					}
				})
				s.renderRunCommunityShare(host, r)
			})
		}
	}, style.MinHeight(120), sizeHeightTransition())
	tipRow(t.Space.Rel.Tight, func() {
		outlineIconButton(remixicon.RotateCw, tr("dashboard.completion.run_again")).OnClick(s.withNotify(s.newBenchmark))
		primaryButton(tr(pick(path != "", "common.action.view_report", "dashboard.completion.view_reports"))).OnClick(s.withNotify(func() {
			if path != "" {
				s.openReport(path)
			} else {
				s.selected = "reports"
			}
		}))
	}, wFill, style.Justify(style.End), style.Wrap(true))
}
func runPassRate(run core.RunSummary) string {
	if run.Score == nil || run.Score.Valid == 0 {
		return "—"
	}
	if run.Score.RateGap() != "" {
		return l10n.TRf("dashboard.completion.pass_rate_gap", "passed", run.Score.Passed, "valid", run.Score.Valid, "gap", gapDescription(*run.Score))
	}
	line := fmt.Sprintf("%d / %d", run.Score.Passed, run.Score.Valid)
	emitIf(run.Score.Rate != nil, func() { line += fmt.Sprintf(" · %.1f%%", *run.Score.Rate*100) })
	emitIf(run.Score.Failed > 0, func() { line += l10n.TRf("dashboard.completion.failed_note", "count", run.Score.Failed) })
	return line
}
func gapDescription(score core.RunScore) string {
	return pick(score.Unscorable > 0, l10n.TRf("dashboard.score.gap_unscorable", "count", score.Unscorable), pick(score.Missing > 0, l10n.TRf("dashboard.score.gap_missing", "count", score.Missing), l10n.TR("dashboard.score.gap_incomplete")))
}
func runDuration(run core.RunSummary) string {
	from, err1 := time.Parse(time.RFC3339Nano, emptyText(run.StartedAt))
	to, err2 := time.Parse(time.RFC3339Nano, emptyText(run.FinishedAt))
	return pick(err1 != nil || err2 != nil || to.Before(from), "—", formatDurationFor(l10n.CurrentLocale(), to.Sub(from)))
}
func formatDurationFor(loc string, d time.Duration) string {
	if d < time.Minute {
		return l10n.Tf(loc, "common.duration.seconds", "seconds", fmt.Sprintf("%.2f", d.Seconds()))
	}
	d = d.Round(time.Second)
	h, m, sec := int(d/time.Hour), int(d/time.Minute)%60, int(d/time.Second)%60
	return pick(h > 0, l10n.Tf(loc, "common.duration.hours_minutes", "hours", h, "minutes", m), l10n.Tf(loc, "common.duration.minutes_seconds", "minutes", m, "seconds", sec))
}

type taskAssets struct{ model, engine bool }

func registryTaskAssets(reg core.Registry) taskAssets {
	return taskAssets{engine: len(reg.Engines) > 0, model: slices.ContainsFunc(reg.Models, func(m core.ModelAsset) bool { return m.Available })}
}
func (s *viewState) selectedModelPath() string {
	if m := s.selectedModel(); m != nil {
		return cleanMatchPath(m.Path)
	}
	return ""
}
func (s *viewState) reconcileSelectedModel(prevModelPath string) bool {
	if s.model == "" || slices.ContainsFunc(s.registry.Models, func(m core.ModelAsset) bool { return m.Name == s.model && m.Available }) {
		return false
	}
	var matches []string
	emitIf(prevModelPath != "", func() {
		for _, m := range s.registry.Models {
			emitIf(m.Available && m.Format == "strata_pack" && slices.ContainsFunc(m.CoveredPaths, func(p string) bool { return cleanMatchPath(p) == prevModelPath }), func() { matches = append(matches, m.Name) })
		}
	})
	if len(matches) == 1 {
		s.model = matches[0]
		return false
	}
	s.model = ""
	return prevModelPath != ""
}
func (s *viewState) preparingTask() bool {
	if s.running() != nil || s.binding || s.resumeSource != nil {
		return false
	}
	return pick(s.task.stage != "", s.task.stage == "prepare_candidate", s.progress != nil && (s.progress.NextAction == "device_check" || s.progress.NextAction == "prepare_candidate"))
}
func (s *viewState) taskAssetsView() {
	assets, t, spotOpts := registryTaskAssets(s.registry), design.TokensOf(), s.modelsCatalogOpts(false, core.NodeSnapshot{})
	spotOpts.keyPrefix, spotOpts.showBrowseAll = "dashboard", true
	spotSnap := s.launchableSpotlight(s.modelCatalogSnapshotFor(spotOpts.nodeKey, spotOpts.rawDeviceJSON))
	hasSpotlight := spotSnap.Spotlight.Primary != nil || s.isCatalogSpotlightPending(spotOpts)
	card(tr("onboarding.assets.title"), func() {
		hWrap(t.Space.Rel.Tight, func() {
			for _, a := range [2]struct {
				kind, label string
				available   bool
			}{{"engine", tr("common.engine"), assets.engine}, {"model", tr("common.model"), assets.model}} {
				dl := !a.available && slices.ContainsFunc(s.downloads, func(d core.DownloadTask) bool {
					return (d.Kind == a.kind || d.Kind == "polystrata") && d.State == "downloading"
				})
				st := tr(pick(a.available, "onboarding.assets.found", pick(dl, "common.state.downloading", "onboarding.assets.pending")))
				badge(a.label+" · "+st, pick(a.available, design.StateSuccess, pick(dl, design.StateActive, design.StateNeutral)), badgeOptions{Style: pick(dl, badgeDot, badgeSoft), Live: dl})
			}
		})
		collapseReveal("onboarding-assets-refreshing", s.registry.Refreshing, 0, func() { secondaryCaption(tr("onboarding.assets.refreshing")) })
		errorView(s.registry.ModelError)
		shown := map[string]bool{}
		for _, b := range s.taskBundles() {
			if r := emptyText(b.BlockedReason); r != "" && r != "no_local_model" && !shown[r] {
				compactNotice(design.StateDanger, human(r))
				shown[r] = true
			}
		}
		collapseReveal("onboarding-stop-orphan", s.engineState.State == "orphaned", 0, s.stopOrphanButton)
		tipRow(t.Space.Rel.Tight, func() {
			outlineIconButton(remixicon.FolderOpen, tr("onboarding.assets.use_existing")).OnClick(s.withNotify(func() {
				if len(s.registry.Engines) == 0 && len(s.registry.Models) > 0 {
					s.openLocalEngineWizard("")
				} else {
					s.browseInstalledModels("all", "")
				}
			}))
			emitIf(s.activeDownloadCount() > 0 || !hasSpotlight, func() {
				hasDL := s.activeDownloadCount() > 0
				primaryButton(tr(pick(hasDL, "onboarding.assets.view_install", "common.action.go_overview"))).OnClick(s.withNotify(func() {
					s.navigateTo(pick(hasDL, s.downloadsPage, func() string { return "overview" })(), "")
				}))
			})
		}, wFill, style.Justify(style.End), style.Wrap(true))
	})
	collapseReveal("dashboard-starter-panel", hasSpotlight && s.activeDownloadCount() == 0, 0, func() { s.renderCatalogSpotlight(spotSnap, spotOpts) })
}
func (s *viewState) activeDownloadCount() (n int) {
	for _, task := range s.downloads {
		emitIf(task.State == "downloading", func() { n++ })
	}
	return
}
func (s *viewState) downloadResolved(failed core.DownloadTask, failedIndex int) bool {
	return slices.ContainsFunc(s.downloads[:min(failedIndex, len(s.downloads))], func(task core.DownloadTask) bool {
		return task.Kind == failed.Kind && task.SourceUrl == failed.SourceUrl && task.TaskId != failed.TaskId && (failed.Kind != "polystrata" || failed.DisplayName == "" || task.DisplayName == "" || task.DisplayName == failed.DisplayName) && (task.State == "downloading" || task.State == "done")
	})
}
func (s *viewState) liveBundleTask(bundle string) *core.RunTask {
	for i := range s.tasks {
		if t := &s.tasks[i]; t.Kind != "agent_bench" && !terminal(t.State) && emptyText(t.Bundle) == bundle {
			return t
		}
	}
	return nil
}
func aggregateStatus(runs []core.RunSummary) string {
	prio, state := map[string]int{"complete": 1, "partial": 2, "dirty": 3, "cancelled": 4}, ""
	for _, r := range runs {
		emitIf(prio[r.Status] > prio[state], func() { state = r.Status })
	}
	return stateLabel(state)
}
func (s *viewState) closeResumeDialog() {
	s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = nil, false, "", ""
}
func (s *viewState) resumeDialog() {
	closeOrConfirm := func(keepOpen func()) {
		if strings.TrimSpace(s.endpoint) != "" || strings.TrimSpace(s.pid) != "" {
			s.resumeDiscardConfirm = true
			emitIf(keepOpen != nil, keepOpen)
		} else {
			s.closeResumeDialog()
		}
	}
	openSig := ui.NewSignal(s.resumeSource != nil)
	ui.Watch(openSig.Get, func(cur, prev bool) {
		emitIf(prev && !cur && s.resumeSource != nil, func() { closeOrConfirm(func() { openSig.Set(true) }); s.notify() })
	})
	studioDialogSig(openSig, design.DialogOptions{Key: "resume-dialog", Label: tr("dashboard.resume.dialog_label"), DisableBackdropClose: s.resumeDiscardConfirm, DisableEscapeClose: s.resumeDiscardConfirm}, currentTheme().Space(115), func(panel ui.Element) {
		if s.resumeSource == nil {
			return
		}
		panel.Key("resume-dialog").Style(style.MaxWidth(style.Percent(90)))
		design.DialogScrollScaffold("resume-dialog-scroll",
			func() { heading(trf("dashboard.resume.heading", "id", s.resumeSource.RunId), 2) },
			func() {
				p := s.resumeSource.Path
				tipTrunc(ui.Text(p).Style(singleMin0, style.TextColor(design.TokensOf().Color.FgSecondary)).TruncateMiddle().Selectable(), p, design.TokensOf().Type.Body, false)
				ee, pe := resumeErrors(s.endpoint, s.pid)
				monoField(tr("dashboard.resume.endpoint_label"), tr("dashboard.resume.endpoint_desc"), "", ee, &s.endpoint)
				monoField(tr("dashboard.resume.pid_label"), tr("dashboard.resume.pid_desc"), "", pe, &s.pid)
			},
			func() {
				outlineButton(tr("dashboard.resume.close_button")).OnClick(s.withNotify(func() { closeOrConfirm(nil) }))
				primaryActionButton(tr("dashboard.resume.confirm_button"), s.actionBusy("resume-run")).Disabled(s.busy || s.denied[s.resumeSource.Path]).OnClick(s.withNotify(s.resume))
			},
		)
	})
	confirmAlertDialog(&s.resumeDiscardConfirm, tr("dashboard.resume.discard_label"), tr("dashboard.resume.discard_title"), tr("dashboard.resume.discard_message"), tr("dashboard.resume.discard_confirm"), tr("dashboard.resume.discard_cancel"), false, s.withNotify(s.closeResumeDialog))
}
func (s *viewState) resume() {
	if ee, pe := resumeErrors(s.endpoint, s.pid); ee != "" || pe != "" {
		s.submissionFailed(&core.ApiError{Code: "invalid_request", Message: cmp.Or(pe, ee)})
		return
	}
	req := core.ResumeRunRequest{FromRun: s.resumeSource.Path}
	if ep, pid := strings.TrimSpace(s.endpoint), strings.TrimSpace(s.pid); pid != "" {
		v, _ := strconv.ParseInt(pid, 10, 64)
		req.EndpointUrl, req.ServerPid = &ep, &v
	}
	s.workAs("resume-run", func() (string, *core.ApiError) {
		task, e := s.service.Resume(req)
		s.updateViewIfActive(func() {
			if e != nil {
				emitIf(e.Details["reason"] == "not_resumable", func() { s.denied[req.FromRun] = true })
				return
			}
			s.closeResumeDialog()
			emitIf(s.task.stage == "done", func() { s.task.stage = "" })
			s.selected = "benchmarks"
			s.selectTask(task.TaskId)
		})
		return l10n.TR("dashboard.toast.resume_queued"), e
	})
}
func selectableTable(state *pageTableState, key func(int) any, label func(int) string) {
	if state.Selected == nil {
		idx := -1
		state.Selected = &idx
	}
	state.Key, state.Label = key, label
}
func selectedRow(state *pageTableState, count int) int {
	if state.Selected == nil || *state.Selected < 0 || *state.Selected >= count {
		return -1
	}
	return *state.Selected
}
func runScore(r core.RunSummary) string {
	if r.Score == nil {
		return l10n.TR("dashboard.score.unrecorded")
	}
	rate := l10n.TR("dashboard.score.no_valid_cases")
	switch {
	case r.Score.RateGap() != "":
		rate = l10n.TRf("dashboard.score.with_gap", "gap", gapDescription(*r.Score))
	case r.Score.Rate != nil:
		rate = fmt.Sprintf("%.1f%%", *r.Score.Rate*100)
	}
	emitIf(r.Score.Failed > 0, func() { rate += l10n.TRf("dashboard.score.with_failed", "count", r.Score.Failed) })
	return fmt.Sprintf("%d/%d · %s", r.Score.Passed, r.Score.Valid, rate)
}
func benchmarkTaskTitle(task core.RunTask) string {
	label := tr("common.agent_interaction")
	if ab := task.AgentBench; task.Kind == "agent_bench" && ab != nil {
		return joinNonEmptyParts(cmp.Or(strings.TrimSpace(ab.DisplayModel), strings.TrimSpace(ab.Model)), pick(ab.AgentID != "", agentDriverLabel(ab.AgentID), ""), pick(ab.Context > 0, agentContextLabel(ab.Context), ""), label)
	}
	bundle, model, eng, base := strings.TrimSpace(emptyText(task.Bundle)), strings.TrimSpace(task.ModelName), strings.TrimSpace(task.EngineName), displayName(emptyText(task.RunPath))
	if model != "" {
		return joinNonEmptyParts(model, bundle)
	}
	return cmp.Or(pick(eng != "" && bundle != "", eng+" · "+bundle, ""), bundle, pick(base != "" && base != "." && base != "/", base, ""), label)
}
func failureView(title string, e *core.ApiError, next string) {
	balancedText(title).Style(style.FontWeight(style.Bold), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)))
	emitIf(e != nil, func() { errorView(e) })
	emitIf(e == nil, func() { compactNotice(design.StateDanger, tr("dashboard.failure.no_detail")) })
	emitIf(next != "", func() { prettyText(next).Style(style.TextColor(design.TokensOf().Color.FgSecondary)) })
}
func (w *viewState) selectedModel() *core.ModelAsset {
	if idx := slices.IndexFunc(w.registry.Models, func(m core.ModelAsset) bool { return m.Name == w.model }); idx >= 0 {
		return &w.registry.Models[idx]
	}
	return nil
}
func launchSummaryLine(w *viewState) string {
	if w == nil || w.engine == "" || w.model == "" {
		return ""
	}
	thinking, backend := reasoningModeSummaryLabelFor(w.effectiveReasoningMode()), ""
	if e := w.localEngine(); e != nil {
		backend = cmp.Or(map[string]string{
			"llama-cpp": pick(runtime.GOOS == "darwin", l10n.TR("dashboard.exec.backend_llamacpp_metal"), "llama.cpp"),
			"mlx-lm":    l10n.TR("dashboard.exec.backend_mlx_metal"), "omlx": l10n.TR("dashboard.exec.backend_omlx_metal"), "splash": l10n.TR("dashboard.exec.backend_splash_metal"), "": l10n.TR("core.registry.source.local_engine"),
		}[e.Family], engineFamilyTitle(e.Family, ""), e.Family)
		if caps, _ := engine.CapabilitiesOf(e.Family); caps.RequiresRuntimeConfig {
			return l10n.TRf("dashboard.exec.summary_polystrata_thinking", "backend", backend, "thinking", thinking)
		}
	} else if sel := w.selectedEngineAsset(); sel != nil && sel.Family == "splash" {
		backend = l10n.TR("dashboard.exec.backend_splash_metal")
	} else {
		if el, ok := w.checks.Engines[w.engine]; ok {
			if el.Mode == "cpu" {
				backend = "CPU"
			} else if label, found := l10nLookupPrefix("", "common.accel.", el.Mode); found {
				backend = label
			} else if el.Modes != nil && !el.Modes["metal"] {
				backend = "CPU"
			}
		}
		if backend == "" {
			if snap, err := parseDeviceSnapshot(w.device.Snapshot); err == nil && snap != nil {
				hw := snap.object("hardware")
				plat, _ := hw["platform"].(string)
				if as, ok := hw["apple_silicon"].(bool); ok && !as {
					backend = "CPU"
				} else if (plat == "" || plat == "Darwin") && slices.ContainsFunc(hw.object("gpu").list("devices"), func(it any) bool { return deviceItem(it).flag("metal_supported") }) {
					backend = l10n.TR("common.accel.metal")
				} else if plat != "" && plat != "Darwin" {
					backend = "CPU"
				}
			}
		}
		backend = cmp.Or(backend, pick(w.checks.Engines[w.engine].Modes["metal"], l10n.TR("common.accel.metal"), "CPU"))
	}
	ctxSz := defaultBenchmarkContextSize
	if reused, ok := w.reusableStandaloneService(w.model, w.engine); ok && reused.ContextSize > 0 {
		ctxSz = reused.ContextSize
	} else {
		m := w.selectedModel()
		ctxSz = w.benchmarkDefaultContext(pick(m != nil, func() core.ModelAsset { return *m }, func() core.ModelAsset { return core.ModelAsset{} })(), m != nil, defaultBenchmarkContextSize)
	}
	return l10n.TRf("dashboard.exec.summary_local", "backend", backend, "context", ctxSz, "thinking", thinking)
}

// --- Local Engine Registration Wizard ---

type localEngineWizardState struct {
	family, executable, workingDir, dataDir, candidateFamily, candidateExec string
	runtimeRoots                                                            []string
	detecting, detectedLoaded                                               bool
	detectError                                                             *core.ApiError
	candidates                                                              []inferyard.DetectedEngine
}

var localEngineFamilyOptions = func() []design.NativeSelectOption[string] {
	var out []design.NativeSelectOption[string]
	for _, d := range engine.All() {
		if m := d.Meta(); m.SupportsWizard || (!m.ExternalApp && d.Capabilities().SupportsFormalBenchmark) {
			out = append(out, design.NativeSelectOption[string]{Value: d.ID(), Label: m.DisplayName})
		}
	}
	return out
}()

func wizardExecCopyKeys(family string) [2]string {
	if upd, ok := engine.UpdateSpecOf(family); ok && upd.Strategy == engine.UpdateStrategyManagedVenv {
		return [2]string{"engine.wizard.exec.venv_label", "engine.wizard.exec.venv_desc"}
	}
	if family == inferyard.PolystrataFamily {
		return [2]string{"engine.wizard.exec.polystrata_label", "engine.wizard.exec.polystrata_desc"}
	}
	return [2]string{"engine.wizard.exec.default_label", "engine.wizard.exec.default_desc"}
}

func (s *viewState) localEngineWizardView() {
	type wizKey struct{}
	t, w := design.TokensOf(), pageStateOr(wizKey{}, func() localEngineWizardState { return localEngineWizardState{family: "llama-cpp"} })
	emitIf(s.wizardPresetFamily != "", func() {
		emitIf(hasSelectOption(localEngineFamilyOptions, s.wizardPresetFamily), func() { w.family = s.wizardPresetFamily })
		s.wizardPresetFamily = ""
	})
	w.family = cmp.Or(w.family, "llama-cpp")
	canSubmit := func() bool {
		exe, wd, dd := strings.TrimSpace(w.executable), strings.TrimSpace(w.workingDir), strings.TrimSpace(w.dataDir)
		return exe != "" && pathError(exe) == "" && (wd == "" || pathError(wd) == "") && (!inferyard.SupportsDataDir(w.family) || dd == "" || pathError(dd) == "")
	}
	doSubmit := func() {
		if !canSubmit() || s.service == nil {
			return
		}
		req := core.InitLocalEngineRequest{Family: w.family, Executable: strings.TrimSpace(w.executable), WorkingDirectory: strings.TrimSpace(w.workingDir)}
		emitIf(inferyard.SupportsDataDir(w.family), func() { req.DataDir = strings.TrimSpace(w.dataDir) })
		emitIf(w.family == w.candidateFamily && strings.TrimSpace(w.executable) == w.candidateExec, func() { req.RuntimeRoots = slices.Clone(w.runtimeRoots) })
		s.workAs("install-init", func() (string, *core.ApiError) {
			_, err := s.service.InitAndRegisterLocalEngine(s.ctx, req)
			return l10n.TR("engine.wizard.toast.registered"), err
		})
	}
	keyCol("local-engine-wizard", t.Space.Rel.Group, func() {
		ui.Row().Style(wFill, style.Wrap(true), style.Align(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
			boxOf(func() { selectField(tr("engine.wizard.family_label"), "", &w.family, localEngineFamilyOptions) }, style.Grow(1), style.MinWidth(220))
			secondaryActionButton(tr("engine.wizard.detect_button"), w.detecting).Disabled(s.busy || w.detecting).OnClick(s.withNotify(func() {
				if s.service == nil || w.detecting {
					return
				}
				w.detecting, w.detectError = true, nil
				ctx := cmp.Or[context.Context](s.ctx, context.Background())
				run := func() {
					res, err := s.service.DetectLocalEngines(ctx)
					emitIf(ctx.Err() == nil, func() {
						s.runOnUI(func() {
							w.detecting, w.detectedLoaded, w.detectError, w.candidates = false, true, err, pick[[]inferyard.DetectedEngine](err == nil, res.Candidates, nil)
						})
					})
				}
				if s.isHeadlessView() {
					run()
				} else {
					go run()
				}
			}))
		})
		collapseReveal("wizard-detect-error", w.detectError != nil, t.Space.Rel.Atomic, func() { errorView(w.detectError) })
		collapseReveal("wizard-detect-empty", w.detectError == nil && w.detectedLoaded && len(w.candidates) == 0, t.Space.Rel.Atomic, func() { secondaryCaption(tr("engine.wizard.detect_empty")) })
		collapseReveal("wizard-detect-found", len(w.candidates) > 0, t.Space.Rel.Tight, func() {
			secondaryCaption(tr("engine.wizard.detect_found"))
			hWrapCenter(t.Space.Rel.Tight, func() {
				for _, cand := range w.candidates {
					cand := cand
					sel := w.family == cand.Family && strings.TrimSpace(w.executable) == cand.Executable
					pick(sel, button, outlineButton)(cand.Label).AccessSelected(sel).Disabled(s.busy).OnClick(s.withNotify(func() {
						w.family, w.executable, w.workingDir, w.runtimeRoots, w.candidateFamily, w.candidateExec, w.dataDir = cand.Family, cand.Executable, cand.WorkingDirectory, slices.Clone(cand.RuntimeRoots), cand.Family, cand.Executable, emptyText(cand.DataDir)
					}))
				}
			})
		})
		submit, ek := s.withNotify(func() { emitIf(!s.busy && canSubmit(), doSubmit) }), wizardExecCopyKeys(w.family)
		validatedPathField(s, l10n.TR(ek[0]), l10n.TR(ek[1]), s.browseError(browseExecutable.key, pathError(w.executable)), &w.executable, browseExecutable, submit)
		collapseReveal("wizard-polystrata-data-dir", inferyard.SupportsDataDir(w.family), t.Space.Rel.Atomic, func() {
			monoFieldWithSubmit(tr("engine.wizard.polystrata_data_dir"), tr("engine.wizard.polystrata_data_dir_desc"), "", pathError(w.dataDir), &w.dataDir, submit)
		})
		monoFieldWithSubmit(tr("engine.wizard.working_dir"), tr("engine.wizard.working_dir_desc"), "", pathError(w.workingDir), &w.workingDir, submit)
		hWrapCenter(t.Space.Rel.Tight, func() {
			secondaryActionButton(tr("engine.wizard.recheck"), s.actionBusy("install-recheck")).Disabled(s.busy).OnClick(s.withNotify(func() { s.changeInstallation("recheck", "") }))
			ui.Box().Style(style.Grow(1))
			busyHoldButton(design.ButtonPrimary, tr("engine.wizard.submit_visible"), s.actionBusy("install-init")).Label(tr("engine.wizard.submit_accessible")).Disabled(s.busy || !canSubmit()).OnClick(s.withNotify(doSubmit))
		}).Style(wFill)
	})
}
