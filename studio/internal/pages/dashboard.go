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
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	defaultBenchmarkContextSize      int64 = 8192
	reasoningSVGDefaultContextSize   int64 = 32768
	polystrataMinReusableContextSize int64 = 4096
)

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
	"update.state": refreshNone, "env.state": refreshNone, "device.memory": refreshNone,
	"services.memory": refreshNone, "engine.updates": refreshNone, "run.progress": refreshNone,
	"run.resources": refreshNone, "download.progress": refreshNone, "engine.check": refreshNone,
	"chat.updated": refreshNone, "cli_link.updated": refreshNone, "node.updated": refreshNone,
	"node.switched": refreshNone, "node.download.updated": refreshNone, "node.engine_updates": refreshNone,
	"node.job.updated": refreshNone, "node.pairing_requested": refreshNone, "node.pairing_resolved": refreshNone,
	"node.service.exited": refreshNone, "node.service.updated": refreshNone, "node.tunnel.updated": refreshNone,
	"remote_report.imported": refreshNone, "settings.updated": refreshCore, "services.state": refreshCore,
	"gateway.state": refreshCore, "engine.state": refreshCore, "service.exited": refreshCore,
	"service.exit_notice_cleared": refreshCore,
	"device.updated":              refreshCore | refreshRegistry | refreshEngineVfy,
	"assets.updated":              refreshCore | refreshRegistry | refreshEngineVfy,
	"report.created":              refreshCore | refreshReports | refreshProgress,
	"sweep.updated":               refreshCore | refreshHistory | refreshReports,
	"run.cleaned":                 refreshCore | refreshHistory | refreshProgress,
}

func eventTaskState(data json.RawMessage) (string, bool) {
	var p struct {
		Task struct {
			State string `json:"state"`
		} `json:"task"`
	}
	if json.Unmarshal(data, &p) != nil {
		return "", false
	}
	return p.Task.State, true
}

func refreshMaskForEvent(event core.Event) (refreshMask, bool) {
	if event.Type == "sync.reset" {
		return refreshAll, true
	}
	if m, ok := staticEventRefreshMasks[event.Type]; ok {
		return m, false
	}
	switch event.Type {
	case "download.state":
		if state, ok := eventTaskState(event.Data); ok && state == "done" {
			return refreshCore | refreshRegistry | refreshEngineVfy, false
		}
		return refreshNone, false
	case "run.state":
		if state, ok := eventTaskState(event.Data); ok && state != "" && !terminal(state) {
			return refreshCore, false
		}
		return refreshCore | refreshHistory | refreshProgress, false
	default:
		return refreshCore | refreshProgress, false
	}
}

func refreshMaskFor(events []core.Event, reset bool) refreshMask {
	if reset {
		return refreshAll
	}
	var mask refreshMask
	for _, ev := range events {
		m, all := refreshMaskForEvent(ev)
		if all {
			return refreshAll
		}
		mask |= m
	}
	return mask
}

func human(code string) string {
	if msg, ok := humanKnown(code); ok {
		return msg
	}
	return l10n.TRf("err.unknown_code", "code", code)
}
func humanKnown(code string) (string, bool) { return humanKnownFor("", code) }

func (s *viewState) guideWork(fn func() (string, *core.ApiError)) { s.guideWorkAs("", fn) }
func (s *viewState) guideWorkWithRefresh(m refreshMask, fn func() (string, *core.ApiError)) {
	s.guideWorkAsWithRefresh("", m, fn)
}
func (s *viewState) guideWorkAs(a string, fn func() (string, *core.ApiError)) {
	s.guideWorkAsWithRefresh(a, refreshAll, fn)
}
func (s *viewState) guideWorkAsWithRefresh(action string, mask refreshMask, fn func() (string, *core.ApiError)) {
	if s.busy {
		return
	}
	s.workAsWithRefresh(action, mask, func() (string, *core.ApiError) {
		msg, e := fn()
		if e != nil {
			mapped := *e
			headline, matched := resolveErrorHeadline(e)
			if matched && strings.TrimSpace(stringDetail(e.Details, "detail")) == "" && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details) {
				details := cloneErrorDetails(e.Details)
				details["detail"] = strings.TrimSpace(e.Message)
				mapped.Details = details
			}
			mapped.Message = headline
			return "", &mapped
		}
		return msg, nil
	})
}

func (s *viewState) feedback() {
	t := design.TokensOf()
	if s.failure != nil && s.failurePage != "" && s.failurePage != s.selected {
		s.failure, s.failurePage = nil, ""
		s.standalone.bannerRepairTarget = standaloneRepairTarget{}
	}
	collapseReveal("feedback-failure-banner", s.failure != nil && !s.stepOwnsError(s.failure), t.Space.Rel.Atomic, func() {
		errorRecoveryBannerInReveal(s.failure, func() {
			if s.failure.Code == "workspace_artifact_unreadable" {
				s.cleanWorkspaceArtifactsButton()
			}
			s.mlxRepairErrorBannerAction(s.failure)
			outlineIconButton(remixicon.X, tr("dashboard.feedback.close")).OnClick(func() {
				s.failure, s.failurePage = nil, ""
				s.standalone.bannerRepairTarget = standaloneRepairTarget{}
				s.notify()
			})
		})
	})
	collapseReveal("feedback-refresh-failure", s.showsRefreshFailure(), t.Space.Rel.Atomic, func() {
		errorRecoveryBannerInReveal(s.refreshFailure, func() {
			if refreshFailureCanCleanWorkspace(s.refreshFailure) {
				s.cleanWorkspaceArtifactsButton()
			}
			refreshIconButton(tr("common.retry"), s.refreshing).OnClick(func() { s.refreshAction(); s.notify() })
			outlineIconButton(remixicon.X, tr("dashboard.feedback.close")).OnClick(func() { s.refreshFailure = nil; s.notify() })
		})
	})
	s.environmentStrip()
}

func (s *viewState) showsRefreshFailure() bool {
	return s.failure == nil && s.refreshFailure != nil && !s.remoteView() && canonicalPageID(s.selected) == "benchmarks" && s.detailID == ""
}

func refreshFailureCanCleanWorkspace(e *core.ApiError) bool {
	return e != nil && (e.Code == "workspace_artifact_unreadable" || e.Code == "cli_blocked")
}

func reasoningModeFromSettings(v core.SettingsResponse) string {
	return effectiveSettingValue(v.Effective.ReasoningMode, v.Settings.ReasoningMode, core.NormalizeReasoningMode)
}

func (s *viewState) effectiveReasoningMode() string {
	if strings.TrimSpace(s.reasoningMode) != "" {
		return core.NormalizeReasoningMode(s.reasoningMode)
	}
	return reasoningModeFromSettings(s.settings)
}

func (s *viewState) loadReasoningSettings(v core.SettingsResponse) {
	if !s.reasoningModePersist.saving {
		s.reasoningMode = reasoningModeFromSettings(v)
	}
}

func reasoningModeSummaryLabelFor(mode string) string {
	return tr(pick(core.NormalizeReasoningMode(mode) == core.ReasoningModeOn, "dashboard.exec.thinking_on", "dashboard.exec.thinking_none"))
}
func reasoningModeSummaryLabel(mode string) string { return reasoningModeSummaryLabelFor(mode) }

func taskThinkingBadge(task core.RunTask) (string, design.StateKind, bool) {
	if strings.TrimSpace(task.ReasoningMode) == "" {
		return "", design.StateNeutral, false
	}
	mode := core.NormalizeReasoningMode(task.ReasoningMode)
	return trf("dashboard.exec.thinking_badge", "state", reasoningModeSummaryLabelFor(mode)), pick(mode == core.ReasoningModeOn, design.StateInfo, design.StateNeutral), true
}

type reasoningToggleKey struct{ setting bool }
type reasoningToggleState struct {
	val  bool
	seen string
}

func (s *viewState) syncReasoningToggle(setting bool, prev string, onToggle func(string)) *bool {
	st := pageWindowState(reasoningToggleKey{setting: setting}, func() reasoningToggleState {
		return reasoningToggleState{val: prev == core.ReasoningModeOn, seen: prev}
	})
	if st == nil {
		st = &reasoningToggleState{val: prev == core.ReasoningModeOn, seen: prev}
	}
	if st.seen != prev {
		st.val, st.seen = prev == core.ReasoningModeOn, prev
		if c := ui.Current(); c != nil {
			c.Post(notifyActiveView)
		}
	}
	bindSignal(&st.val, true, func(on bool) {
		next := pick(on, core.ReasoningModeOn, core.ReasoningModeOff)
		st.seen = next
		onToggle(next)
	})
	return &st.val
}

func (s *viewState) benchmarkReasoningView() {
	collapseReveal("benchmark-reasoning-mode", s.engine != "", design.TokensOf().Space.Rel.Atomic, func() { s.reasoningModeView() })
}

func (s *viewState) reasoningModeView() {
	val := s.syncReasoningToggle(false, s.effectiveReasoningMode(), func(next string) { s.reasoningMode = next })
	labeledCheckboxRow(tr("dashboard.candidate.reasoning_mode_switch"), tr("dashboard.candidate.reasoning_mode_hint"), val)
}

func (s *viewState) reasoningModeSettingRow() {
	val := s.syncReasoningToggle(true, reasoningModeFromSettings(s.settings), s.changeReasoningMode)
	labeledSwitchRow(tr("dashboard.candidate.reasoning_mode"), tr("dashboard.candidate.reasoning_mode_hint"), tr("dashboard.candidate.reasoning_mode_switch"), val)
}

func (s *viewState) changeReasoningMode(mode string) {
	prev, next := s.effectiveReasoningMode(), core.NormalizeReasoningMode(mode)
	if next == prev {
		return
	}
	apply := func(sv, ev string) {
		s.reasoningMode, s.settings.Settings.ReasoningMode, s.settings.Effective.ReasoningMode = ev, sv, ev
	}
	apply(next, next)
	s.reasoningModePersist.persist(s, settingPersistSpec[string]{
		key: "reasoning_mode", value: next, fallback: prev,
		apply: func(resp core.SettingsResponse) {
			apply(resp.Settings.ReasoningMode, reasoningModeFromSettings(resp))
			s.bumpSettingsEpoch()
		},
		rollback: func(last *core.SettingsResponse, fb string) {
			if last != nil {
				fb = reasoningModeFromSettings(*last)
			}
			apply(fb, fb)
			s.bumpSettingsEpoch()
		},
	})
}

// --- Workflow State Machine & Dashboard View ---

type dashboardSnapshot struct {
	candidate                        string
	candidateInvalid, stale, unknown bool
	startup                          core.Startup
	failure                          *core.ApiError
}

func (s *viewState) readDashboard(p *inferyard.WorkspaceProgress) dashboardSnapshot {
	var res dashboardSnapshot
	if p == nil {
		return res
	}
	for _, b := range p.Bundles {
		if b.Phase == "run_complete" {
			continue
		}
		res.candidate = emptyText(b.CandidatePath)
		if res.candidate == "" && b.BoundPath != nil {
			res.candidate = filepath.Join(*b.BoundPath, "config.toml")
		}
		if res.candidate == "" {
			break
		}
		res.startup, res.failure = s.service.StartupCached(res.candidate)
		res.candidateInvalid = res.failure != nil
		if b.BoundPath != nil && res.failure == nil {
			alive, e := s.service.BindingAlive(*b.BoundPath)
			res.stale, res.unknown, res.failure = !alive && e == nil, e != nil, e
		}
		break
	}
	return res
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
	svc, ctx := s.service, s.ctx
	go func() {
		procs, err := svc.Processes(ctx)
		s.updateView(func() {
			s.processesLoading, s.processesLoadedAt = false, time.Now()
			if err == nil {
				s.processes = procs
			}
		})
	}()
}

func (s *viewState) applyDashboard(v dashboardSnapshot, e *core.ApiError) {
	if e == nil {
		e = v.failure
	}
	s.refreshFailure = e
	if s.initDir == "" {
		s.initDir = emptyText(s.ready.Workspace.Path)
	}
	if v.candidate != s.candidate {
		s.process, s.processesLoadedAt, s.candidate, s.bindEndpoint = "", time.Time{}, v.candidate, ""
		var host, port string
		for i := 0; i+1 < len(v.startup.Args); i++ {
			if v.startup.Args[i] == "--host" {
				host = v.startup.Args[i+1]
			} else if v.startup.Args[i] == "--port" {
				port = v.startup.Args[i+1]
			}
		}
		if host != "" && port != "" {
			s.bindEndpoint = "http://" + net.JoinHostPort(host, port)
		}
	}
	s.startup, s.bindingStale, s.candidateInvalid = v.startup, v.stale, v.candidateInvalid
}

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

func (s *viewState) engineFailureKey() string {
	if s.engineState.State != "failed" {
		return ""
	}
	code := ""
	if s.engineState.Error != nil {
		code = s.engineState.Error.Code
	}
	return fmt.Sprintf("%s|%d|%s|%s", s.engineState.State, s.engineState.Pid, s.engineState.Endpoint, code)
}

func (s *viewState) engineFailureBlocks() bool {
	k := s.engineFailureKey()
	return k != "" && k != s.engineFailureCleared
}

func (s *viewState) stepDiagnosis() (*core.ApiError, bool) {
	step := s.step()
	if step < 2 || step > 4 {
		return nil, false
	}
	if s.bindFailure != nil {
		return s.bindFailure, true
	}
	if s.task.failure != nil {
		return s.task.failure, true
	}
	if step >= 3 && s.engineFailureBlocks() {
		return s.engineState.Error, true
	}
	return nil, false
}

func (s *viewState) stepFailed() bool                  { _, f := s.stepDiagnosis(); return f }
func (s *viewState) activeTaskFailure() *core.ApiError { c, _ := s.stepDiagnosis(); return c }

func (s *viewState) stepOwnsError(e *core.ApiError) bool {
	if e == nil || canonicalPageID(s.selected) != "benchmarks" || s.detailID != "" {
		return false
	}
	cause, _ := s.stepDiagnosis()
	return cause != nil && cause.Code == e.Code && (cause.Message == e.Message || cause.Message == "" || e.Message == "")
}

func (s *viewState) stepOwnsTaskError(task core.RunTask) bool {
	if task.Error == nil || canonicalPageID(s.selected) != "benchmarks" || s.detailID != "" {
		return false
	}
	cause, failed := s.stepDiagnosis()
	return failed && cause != nil && cause.Code == task.Error.Code && terminal(task.State)
}

func (s *viewState) dashboardTaskNotices() []core.RunTask {
	active := s.running() != nil || s.isPreparingBenchmark()
	var notices []core.RunTask
	for _, task := range s.tasks {
		if task.Kind == "context_speed" || emptyText(task.RunPath) != "" || (task.Queued && task.Bundle != nil && task.Error == nil) {
			continue
		}
		if (task.State == "failed" || (terminal(task.State) && task.Error != nil)) && (active || s.supersededTask(task)) {
			continue
		}
		if !s.stepOwnsTaskError(task) {
			notices = append(notices, task)
		}
	}
	return notices
}

func (s *viewState) supersededTask(task core.RunTask) bool {
	bundle := emptyText(task.Bundle)
	if !s.busy && s.task.stage != "" && bundle != "" {
		if cur := s.currentRoundTask(bundle); cur != nil && cur.TaskId != task.TaskId {
			return true
		}
	}
	created, err := time.Parse(time.RFC3339Nano, task.CreatedAt)
	if bundle == "" || err != nil {
		return false
	}
	return slices.ContainsFunc(s.tasks, func(o core.RunTask) bool {
		if o.Kind == "context_speed" || emptyText(o.Bundle) != bundle {
			return false
		}
		stamp, err := time.Parse(time.RFC3339Nano, o.CreatedAt)
		return err == nil && stamp.After(created)
	})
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
	bindSummary := s.engineState.Endpoint
	if s.engineState.Pid > 0 && s.engineState.Endpoint != "" {
		bindSummary = fmt.Sprintf("PID %d · %s", s.engineState.Pid, s.engineState.Endpoint)
	}
	items := []design.WorkflowStepItem{
		{Label: tr("common.stage.prepare")}, {Label: tr("dashboard.stage.device_check")},
		{Label: tr("dashboard.stage.configure"), Summary: joinParts(appendNonEmpty(nil, s.model, s.engine))},
		{Label: tr("common.stage.bind"), Summary: bindSummary}, {Label: tr("common.stage.run")}, {Label: tr("common.report")},
	}
	return items, step, failed, stepText, stepKind
}

func speedWorkflowSteps(current int, failed bool, r *speedTask) ([]design.WorkflowStepItem, string, design.StateKind) {
	stepText, stepKind := workflowStepMeta(current, 5, failed)
	var cfg, meas string
	if r != nil {
		cfg = fmt.Sprintf("%s · %s", r.model, speedContext(r.context))
		if r.completed > 0 {
			meas = trf("speed.task.completed_count", "completed", r.completed)
		}
	}
	return []design.WorkflowStepItem{
		{Label: tr("common.stage.prepare"), Summary: cfg}, {Label: tr("common.stage.bind")},
		{Label: tr("speed.step.plan")}, {Label: tr("speed.step.measure"), Summary: meas}, {Label: tr("speed.step.read")},
	}, stepText, stepKind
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
		return design.WorkflowProgressInfo{Active: true, Static: task.State == "cancelling", Value: val, PercentLabel: pct, AriaLabel: tr("dashboard.run.progress_bar_label")}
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
		return "prepare_candidate"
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
	for _, n := range names {
		failed[n] = true
	}
	for _, b := range s.taskBundles() {
		if b.Phase == "run_complete" {
			delete(failed, b.Bundle)
		}
	}
	return failed
}

func (s *viewState) isPreparingBenchmark() bool {
	return s.task.failure == nil && (s.probingReuse || (s.busy && s.busyAction == "prepare-benchmark" && s.task.stage == "prepare_candidate"))
}

func (s *viewState) workflowView() {
	action := s.stageAction()
	configuring := action == "prepare_candidate" && !s.isPreparingBenchmark()
	speedTab, sweepTab := configuring && s.speed != nil && s.speed.selected, configuring && s.speed != nil && s.speed.sweep
	altMode := speedTab || sweepTab
	var (
		steps               []design.WorkflowStepItem
		current             int
		failed              bool
		stepCount, rowLabel = "", tr("dashboard.progress.row_label")
		stepKind            design.StateKind
		modeSwitch, subHdr  func()
		prog                design.WorkflowProgressInfo
	)
	switch {
	case speedTab:
		steps, stepCount, stepKind = speedWorkflowSteps(0, false, nil)
		rowLabel = tr("speed.task.progress_card")
	case sweepTab:
		rowLabel = tr("sweep.tab")
	case s.progress != nil:
		steps, current, failed, stepCount, stepKind = s.benchmarkWorkflowSteps()
	}
	if configuring && s.speed != nil {
		modeSwitch = func() { s.speedTypeSwitch() }
	}
	if !altMode && !configuring && s.progress != nil {
		if bundles := s.taskBundles(); len(bundles) > 1 || (len(bundles) == 1 && (s.running() == nil || action != "run")) {
			subHdr = func() {
				failedMap := s.failedBundles()
				for _, b := range bundles {
					minW := bundleStatusBadgeMinWidth(b.Bundle)
					if task := s.liveBundleTask(b.Bundle); task != nil {
						badge(b.Bundle+" · "+taskLabel(*task), pick(task.Queued && task.State == "starting", design.StateNeutral, design.StateActive), badgeOptions{Style: badgeDot}).Style(style.MinWidth(minW))
					} else if failedMap[b.Bundle] {
						badge(trf("dashboard.bundle.failed_badge", "bundle", b.Bundle), design.StateDanger, badgeOptions{Style: badgeDot}).Style(style.MinWidth(minW))
					} else {
						badge(b.Bundle+" · "+stateLabel(b.Phase), bundlePhaseKind(b.Phase), badgeOptions{Style: badgeDot}).Style(style.MinWidth(minW))
					}
				}
			}
		}
	}
	if !altMode {
		prog = s.currentStageProgress(action)
	}
	pipelineCard(design.PipelineCardOptions{
		Key: "workspace-progress-card", ModeSwitch: modeSwitch, Steps: steps, Current: current, Failed: failed,
		RowLabel: rowLabel, StepCount: stepCount, StepKind: stepKind, Progress: prog, SubHeader: subHdr,
		Body: func(embedBar bool) {
			if !altMode && s.progress != nil {
				failedMap := s.failedBundles()
				for _, b := range s.taskBundles() {
					show := s.liveBundleTask(b.Bundle) == nil && !failedMap[b.Bundle] && b.BlockedReason != nil && !(*b.BlockedReason == "no_local_model" && s.availableTaskAssets().model && s.preparingTask())
					compactNoticeReveal("stage-alert-blocked-"+b.Bundle, show, 0, pick(b.Phase == "run_incomplete", design.StateWarning, design.StateDanger), pick(show, human(emptyText(b.BlockedReason)), ""))
				}
				showAborted := (s.task.failure != nil || s.bindFailure != nil) && !s.stageHandlesFailure(action)
				code := ""
				if showAborted {
					if cause, _ := s.stepDiagnosis(); cause != nil {
						code = cause.Code
					}
				}
				compactNoticeReveal("stage-alert-aborted", showAborted, 0, design.StateDanger, pick(showAborted, trf("dashboard.task.aborted", "reason", human(code)), ""))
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
			outlineIconButton(remixicon.Cpu, tr("dashboard.device_check.open_device")).OnClick(func() { s.openOverviewHardwareDetails(); s.navigateTo("overview", ""); s.notify() })
		})
	case "prepare_candidate":
		if s.isPreparingBenchmark() {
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
					for _, b := range s.task.bundles {
						smBadge(b, design.StateNeutral, badgeOutline)
					}
					smBadge(tr("benchmarks.badge.active_flow"), design.StateActive, badgeDot)
				})
				if embedBar {
					progressBar(-1, tr("sidebar.status.queue_preparing"))
				}
			})
			return
		}
		collapseReveal("dashboard-configure-failure", s.task.failure != nil && (s.speed == nil || (!s.speed.selected && !s.speed.sweep)), t.Space.Rel.Atomic, func() {
			failureView(tr("dashboard.stage.configure_failed"), s.task.failure, tr("dashboard.retry.completed_kept"))
		})
		s.candidateFields()
	case "bind":
		s.serviceViewWithBar(embedBar)
	case "run", "resume":
		collapseReveal("dashboard-run-service-view", s.serviceCardVisible(), t.Space.Rel.Group, func() { s.serviceViewWithBar(embedBar); cardDivider() })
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

// --- Candidate Picker & Active Run UI ---

func (w *viewState) engineChoices() ([]design.NativeSelectOption[string], bool, bool) {
	var eligible []string
	for _, e := range orderEnginesWithinTracks(w.registry.Engines) {
		if el := w.eligibility(e.Name); el.State == core.EngineCheckEligible || (!w.checks.Supported && el.State != core.EngineCheckIneligible) {
			eligible = append(eligible, e.Name)
		}
	}
	var opts []design.NativeSelectOption[string]
	if w.engine == "" && len(eligible) > 0 {
		opts = append(opts, design.NativeSelectOption[string]{Value: "", Label: tr("dashboard.candidate.select_engine"), Disabled: true})
	}
	listed := false
	for _, name := range eligible {
		opts = append(opts, design.NativeSelectOption[string]{Value: name, Label: computeBackendChoiceLabel(name, w.engineComputeBackendByName(name))})
		listed = listed || name == w.engine
	}
	revoked := false
	if w.engine != "" && !listed {
		revoked = w.eligibility(w.engine).State == core.EngineCheckIneligible
		opts = append(opts, design.NativeSelectOption[string]{Value: w.engine, Label: computeBackendChoiceLabel(w.engine, w.engineComputeBackendByName(w.engine)) + tr(pick(revoked, "dashboard.engine.ineligible_suffix", "dashboard.engine.checking_suffix")), Disabled: true})
	}
	return opts, revoked, len(eligible) > 0
}

func candidateHintStrip(key string, show bool, body func()) {
	t := design.TokensOf()
	collapseReveal(key, show, t.Space.Rel.Atomic, func() {
		cardInsetWell(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(body)
	})
}

func (w *viewState) candidateCreateDisabled(revoked, hasEligible, engineReady bool, compatCount int) bool {
	return w.environmentMissing() || !w.preflightReady() || w.busy || !engineReady || w.model == "" || compatCount == 0 ||
		revoked || !hasEligible || len(w.checkedBundles()) == 0 || w.engineState.State == "orphaned" || w.localSelectionError() != ""
}

func (w *viewState) candidateFields() {
	w.verifyTaskEngines()
	w.reconcileCandidateSelection()
	t := design.TokensOf()
	renderSel := func() (bool, bool, bool, []core.ModelAsset) {
		engOpts, revoked, hasEligible := w.engineChoices()
		engHint := pick(!w.checks.Supported, tr("common.cli_outdated_verify_hint"), "")
		var engineReady bool
		var compatModels []core.ModelAsset
		ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(contentColumns(260, 2), style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
			if len(engOpts) == 0 {
				disabledSelectFieldStableHint(tr("common.engine"), engHint, tr("dashboard.candidate.select_engine"))
			} else {
				bindSignal(&w.engine, true, func(string) { w.skipAutoModelAdopt = false })
				w.engineSelectField("candidate-engine-select", tr("common.engine"), engHint, &w.engine, engOpts)
			}
			engineReady, compatModels = w.hasSelectedUsableEngine(), w.compatibleModelsForSelectedEngine()
			switch {
			case !engineReady:
				disabledSelectFieldStableHint(tr("dashboard.candidate.model"), "", tr("dashboard.candidate.select_engine_first"))
			case len(compatModels) == 0:
				disabledSelectFieldStableHint(tr("dashboard.candidate.model"), "", tr("dashboard.candidate.no_compatible_models"))
			default:
				mOpts := make([]design.NativeSelectOption[string], 0, len(compatModels)+1)
				if w.model == "" {
					mOpts = append(mOpts, design.NativeSelectOption[string]{Value: "", Label: tr("dashboard.candidate.select_model"), Disabled: true})
				}
				for _, m := range compatModels {
					mOpts = append(mOpts, design.NativeSelectOption[string]{Value: m.Name, Label: modelLabel(m)})
				}
				w.modelSelectField("candidate-model-select", tr("dashboard.candidate.model"), "", &w.model, mOpts)
			}
		})
		w.recordCandidateSelection()
		collapseReveal("candidate-verifying-engines", w.checks.Checking > 0, t.Space.Rel.Atomic, func() {
			prettyText(trf("dashboard.candidate.verifying_engines", "count", w.checks.Checking)).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		meta, summary := w.modelMetadata(w.model), ""
		if w.speed == nil || (!w.speed.selected && !w.speed.sweep) {
			summary = launchSummaryLine(w)
		}
		candidateHintStrip("candidate-meta-strip", meta != "" || summary != "", func() {
			if w.model != "" {
				modelIconBox(w.modelIconHint(w.model), 28, t.Radius.SM)
			}
			if meta != "" {
				ui.Text(meta).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary))
			}
			if summary != "" {
				if meta != "" {
					tertiaryCaption("·").Style(style.NoShrink(true), style.SingleLine(true))
				}
				prettyText(summary).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
			}
		})
		return revoked, hasEligible, engineReady, compatModels
	}
	if w.sweepModeSwitchWithParams(func() { renderSel(); w.sweepSelection() }) {
		return
	}
	revoked, hasEligible, engineReady, compatModels := renderSel()
	if w.speedSelection() {
		return
	}
	w.bundleSelection()
	w.localSelectionView()
	createDisabled := w.candidateCreateDisabled(revoked, hasEligible, engineReady, len(compatModels))
	candidateHintStrip("candidate-engine-revoked", revoked, func() {
		statusBadge(tr("dashboard.candidate.revoked_badge"), t.State.ForKind(design.StateWarning))
		prettyText(trf("dashboard.candidate.revoked_reason", "engine", w.engine, "reason", human(w.eligibility(w.engine).Reason))).Style(style.Grow(1), style.MinWidth(160))
		outlineIconButton(remixicon.Cpu, tr("dashboard.candidate.view_engines")).OnClick(func() { w.navigateTo("engines", ""); w.notify() })
	})
	candidateHintStrip("candidate-no-eligible-engine", !revoked && !hasEligible && w.checks.Checking == 0 && !w.engineVerifyPending, func() {
		if badName, badEl, ok := w.firstIneligibleEngine(); ok {
			statusBadge(tr("common.unavailable"), t.State.ForKind(design.StateWarning))
			prettyText(badName+" · "+human(badEl.Reason)).Style(style.Grow(1), style.MinWidth(160))
			outlineIconButton(remixicon.Cpu, tr("dashboard.candidate.view_engines")).OnClick(func() { w.navigateTo("engines", ""); w.notify() })
			return
		}
		design.Icon(remixicon.Cpu).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary))
		prettyText(tr("dashboard.candidate.no_engines")).Style(style.Grow(1), style.MinWidth(160))
		design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			outlineIconButton(remixicon.Download, tr("common.action.go_overview")).OnClick(func() { w.navigateTo("engines", ""); w.notify() })
			outlineIconButton(remixicon.Link, tr("common.action.register_local_engine")).OnClick(func() { w.openLocalEngineWizard(""); w.notify() })
		})
	})
	candidateHintStrip("candidate-no-compat-models", engineReady && len(compatModels) == 0, func() {
		design.Icon(remixicon.Box).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgSecondary))
		prettyText(tr("dashboard.candidate.no_compatible_models_hint")).Style(style.Grow(1), style.MinWidth(160))
		w.renderDownloadCompatibleModelsButton(w.engine, w.modelsReturnToBenchmark())
	})
	collapseReveal("candidate-orphan-actions", w.engineState.State == "orphaned", t.Space.Rel.Atomic, func() { w.stopOrphanButton() })
	compactNoticeReveal("candidate-battery-warning", macOSBatteryWarning(w.device.Snapshot), t.Space.Rel.Atomic, design.StateWarning, tr("dashboard.candidate.macos_battery_warning"))
	w.renderBenchmarkProcessInterference("candidate-process-interference", true, w.reusableStandalonePIDForBenchmark())
	cardDivider()
	dialogActionsRow(func() {
		primaryButton(tr("dashboard.candidate.start")).Disabled(createDisabled).OnClick(func() { w.startBenchmark(); w.notify() })
	})
}

func (w *viewState) activeRunProgressMetrics(task *core.RunTask) (float64, string) {
	val, lbl := -1.0, tr("dashboard.run.waiting_progress")
	if task.PreparationStage != "" {
		lbl = taskLabelFor(design.ContextLocale(), *task)
	}
	p := w.runProgress
	if p == nil || p.Total == nil || *p.Total <= 0 {
		return val, lbl
	}
	if p.Done > 0 || p.CurrentCaseId != nil {
		val = progressValue(p.Done, p.Total)
	}
	lbl = trf("dashboard.run.cases_progress", "done", p.Done, "total", *p.Total)
	if phase := emptyText(p.Phase); phase != "" && p.Done == 0 && p.CurrentCaseId == nil {
		lbl += " · " + stateLabelFor(design.ContextLocale(), phase)
	}
	return val, lbl
}

func (w *viewState) activeRunViewWithBar(task *core.RunTask, embedBar bool) {
	t, id, p := design.TokensOf(), task.TaskId, w.runProgress
	value, label := w.activeRunProgressMetrics(task)
	hWrap(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(180), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			if w.model != "" {
				modelIconBox(w.modelIconHint(w.model), 30, t.Radius.SM)
			} else {
				design.Icon(remixicon.Play).Style(style.Width(15), style.Height(15), style.TextColor(t.State.ForKind(design.StateActive)))
			}
			if bn := emptyText(task.Bundle); bn != "" {
				truncTextMiddle(bn, t.Type.Section, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			} else {
				heading(tr("dashboard.run.heading"), 3)
			}
			if w.model != "" {
				truncTextMiddle(w.model, t.Type.Caption, 400, t.Color.FgSecondary, false).Style(style.MaxWidth(style.Percent(100)))
			}
			if w.engine != "" {
				w.enginePill(w.engine)
			}
			computeBackendBadge(cmp.Or(task.Backend, w.engineComputeBackendByName(w.engine)))
			if tl, tk, ok := taskThinkingBadge(*task); ok {
				smBadge(tl, tk, badgeSoft)
			}
		})
		design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			w.cancelRunGate(id, task.State, func() {
				if w.task.stage != "" {
					w.newBenchmarkWithSelection(w.engine, w.model)
				} else {
					w.guideWork(func() (string, *core.ApiError) { _, e := w.cancelRunTask(id); return "", e })
				}
				w.notify()
			})
		})
	})
	if embedBar {
		progressBar(value, tr("dashboard.run.progress_bar_label"))
	}
	collapseReveal("run-cancelling-notice-"+id, task.State == "cancelling", t.Space.Rel.Atomic, func() {
		prettyText(tr("dashboard.run.cancelling_notice")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.State.ForKind(design.StateWarning)))
	})
	liveRun := task.State != "cancelling"
	var elapsedSig *ui.Signal[string]
	var elapsedStatic string
	if liveRun {
		elapsedSig, elapsedStatic = w.taskElapsedSignal(emptyText(task.StartedAt), "· ")
	}
	cardInsetWell(ui.Row().Key("run-elapsed-"+id).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(func() {
		ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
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
		ui.Box().Style(style.MinWidth(tabularSampleWidth(trf("dashboard.run.cases_progress", "done", sampleTotal, "total", sampleTotal), t.Type.Body, 400)), style.MaxWidth(style.Percent(100))).Children(func() {
			el := ui.Text(label).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true))
			design.TooltipIfTruncated(el, label, label, t.Type.Body, false)
		})
		ui.Box().Style(style.MinWidth(elapsedPillMinWidth()+tabularSampleWidth("· ", t.Type.Caption, 400)), style.NoShrink(true)).Children(func() {
			if elapsedSig != nil {
				captionNumSignal(elapsedSig).Style(style.SingleLine(true))
			} else if elapsedStatic != "" {
				captionNum(elapsedStatic).Style(style.SingleLine(true))
			}
		})
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.MinHeight(badgeRowMinHeight()), style.Justify(style.End), style.Align(style.Center)).Children(func() {
			if p != nil && p.CurrentCaseId != nil && *p.CurrentCaseId != "" {
				caseText, sc := trf("detail.current_case", "case_id", *p.CurrentCaseId), design.StateScale(design.StateActive)
				bg, bdr := pick(currentPreferences().HighContrast, t.Color.Surface, sc.SubtleBg), pick(currentPreferences().HighContrast, sc.Border, style.Transparent)
				ui.Box().Style(style.MinWidth(pick(isCompactContent(640), float32(0), float32(120))), style.MaxWidth(style.Percent(100)), style.Shrink(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Full), style.Background(bg), style.BorderWidth(1), style.BorderColor(bdr)).Label(caseText).Children(func() {
					truncTextMiddle(caseText, currentTheme().Rem(.86), 400, sc.Fg, true).Style(style.MaxWidth(style.Percent(100)))
				})
			}
		})
		if embedBar {
			ui.Row().Style(style.MinWidth(tabularSampleWidth("100%", t.Type.Section, 700)), style.NoShrink(true), style.Justify(style.End)).Children(func() {
				if value >= 0 {
					ui.Textf("%.0f%%", value*100).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Section), style.FontFeatures("tnum"), style.TextColor(t.State.ForKind(design.StateActive)), style.SingleLine(true))
				}
			})
		}
	})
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
	collapseReveal("run-last-incomplete", slices.ContainsFunc(w.tasks, func(t core.RunTask) bool { return t.State == "failed" || t.State == "cancelled" }), t.Space.Rel.Atomic, func() {
		prettyText(tr("dashboard.run.last_incomplete"))
	})
	b := w.active()
	if b == nil || b.NextAction == "none" {
		return
	}
	collapseReveal("run-blocked-reason", b.BlockedReason != nil, t.Space.Rel.Atomic, func() { prettyText(human(emptyText(b.BlockedReason))) })
	if blockedPlan(*b) {
		return
	}
	ui.Column().Key("dashboard-run-actions").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), siblingPositionTransition()).Children(func() {
		cardDivider()
		dialogActionsRow(func() {
			morphingLabelButton("dashboard-run-cta", design.ButtonPrimary, design.SizeMD, tr(pick(b.NextAction == "resume", "dashboard.run.resume_button", "dashboard.run.start_button"))).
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

func (w *viewState) runServiceReady(b inferyard.BundleProgress) bool {
	return w.engineState.State == "running" || (b.NextAction == "run" && b.BoundPath != nil)
}

func (w *viewState) modelMetadata(name string) string {
	for _, m := range w.registry.Models {
		if m.Name != name {
			continue
		}
		var parts []string
		if m.Architecture != "" {
			parts = append(parts, l10n.TRf("dashboard.model_meta.arch", "arch", m.Architecture))
		}
		if m.SizeBytes != nil {
			parts = append(parts, l10n.TRf("dashboard.model_meta.size_gib", "gib", fmt.Sprintf("%.1f", float64(*m.SizeBytes)/(1<<30))))
		}
		return strings.Join(parts, " · ")
	}
	return ""
}

func bundleDescription(bundle inferyard.BundleProgress) string {
	if txt := inferyard.ResolveLocalizedText(bundle.Description, l10n.CurrentLocale()); txt != "" {
		return txt
	}
	switch bundle.Bundle {
	case inferyard.DefaultBundleCore:
		return l10n.TR("dashboard.bundle.desc_core")
	case inferyard.DefaultBundlePelican:
		return l10n.TR("dashboard.bundle.desc_pelican")
	case inferyard.DefaultBundleOSOps:
		return l10n.TR("dashboard.bundle.desc_os_ops")
	default:
		return ""
	}
}

func (s *viewState) renderBundlePicker(keyPrefix, requiredSlotKey string, bundles []inferyard.BundleProgress, showPhase bool, selectedCount int) {
	t := design.TokensOf()
	ui.Field(tr("common.task_set"), func() {
		gridHost := ui.Box().Style(style.Width(style.Fill), style.MinWidth(0))
		cols := gridColumnsForWidth(containerWidth(gridHost, 0), 260, t.Space.Rel.Tight, min(3, max(1, len(bundles))))
		gridHost.Children(func() {
			ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Tight)).Children(func() {
				for _, bundle := range bundles {
					bundle, name := bundle, bundle.Bundle
					checked := s.selectedBundles[name]
					attrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedX), style.Radius(t.Radius.Control)}
					if checked {
						attrs = append(attrs, style.Background(pick(currentTheme().Dark, t.Color.Elevated, t.Color.Surface)))
					} else {
						attrs = append(attrs, style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)))
					}
					tile := ui.Column().Key(keyPrefix + name).Style(attrs...)
					if checked {
						applyAccentBorderOverlay(tile, t.Color.Accent, t.Radius.Control)
					}
					cbSig := ui.NewSignal(checked)
					ui.Watch(cbSig.Get, func(v, _ bool) {
						if s.selectedBundles[name] != v {
							s.selectedBundles[name] = v
							s.notify()
						}
					})
					tile.OnClick(func() { next := !s.selectedBundles[name]; s.selectedBundles[name] = next; cbSig.Set(next); s.notify() })
					tile.Children(func() {
						hWrap(t.Space.Rel.Tight, func() {
							design.Checkbox(cbSig, name)
							if showPhase {
								ui.Box().Style(style.Grow(1))
								smBadge(stateLabel(bundle.Phase), bundlePhaseKind(bundle.Phase), badgeSoft)
							}
						})
						if desc := bundleDescription(bundle); desc != "" {
							el := prettyText(desc).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.MaxLines(2))
							design.TooltipIfTruncated(el, desc, desc, t.Type.Caption, false)
						}
					})
				}
			})
		})
	})
	ui.Box().Key(requiredSlotKey).Style(style.Width(style.Fill), style.MinHeight(captionLineHeight())).Children(func() {
		if selectedCount == 0 {
			ui.Text(tr("dashboard.candidate.select_bundle_required")).Style(style.FontSize(t.Type.Caption), style.TextColor(t.State.ForKind(design.StateWarning)))
		}
	})
}

func (s *viewState) bundleSelection() {
	if checked := s.checkedBundles(); s.progress != nil {
		s.renderBundlePicker("bundle-card-", "bundle-required-slot", s.progress.Bundles, true, len(checked))
	}
}

func bundleStatusBadgeMinWidth(bundle string) float32 {
	t, loc := design.TokensOf(), design.ContextLocale()
	raw := dotBadgeMinWidth(t.Type.Caption, 14+t.Space.Rel.Atomic,
		bundle+" · "+stateLabelFor(loc, "run_complete"), bundle+" · "+stateLabelFor(loc, "run_incomplete"),
		bundle+" · "+stateLabelFor(loc, "bound_missing"), bundle+" · "+stateLabelFor(loc, "running"),
		bundle+" · "+stateLabelFor(loc, "starting"), bundle+" · "+stateLabelFor(loc, "cancelling"),
		bundle+" · "+l10n.T(loc, "common.task.queued"), bundle+" · "+l10n.T(loc, "common.task.exit.blocked"),
		bundle+" · "+l10n.T(loc, "common.task.exit.incomplete"), bundle+" · "+l10n.T(loc, "common.task.exit.tool_error"),
		bundle+" · "+l10n.T(loc, "common.task.prep.switching_service"), bundle+" · "+l10n.T(loc, "common.task.prep.starting_engine"),
		bundle+" · "+l10n.T(loc, "common.task.prep.binding"), trf("dashboard.bundle.failed_badge", "bundle", bundle))
	return min(raw, max(float32(180), estimatedContentWidth()*0.45))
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
	return selectedProgress(s.progress, s.task.bundles).Bundles
}

func (s *viewState) takeWorkspaceDeviceRequest() (core.WizardRequest, bool) {
	if s.progress == nil || s.progress.DevicePreflight.Status != "missing" || s.deviceChecked == s.progress.Workspace {
		return core.WizardRequest{}, false
	}
	s.deviceChecked = s.progress.Workspace
	return core.WizardRequest{Command: s.nextCommand()}, true
}

func (s *viewState) verifyTaskEngines() {
	if s.service == nil || s.isHeadlessView() || s.engineVerifyPending {
		return
	}
	unchecked := s.hasUncheckedRegistryEngine()
	if !unchecked && (s.win == nil || s.task.stage != "prepare_candidate" || s.busy || s.refreshing) {
		return
	}
	now := time.Now()
	if !unchecked && !s.task.lastVerify.IsZero() && now.Sub(s.task.lastVerify) < 5*time.Second {
		return
	}
	s.task.lastVerify, s.engineVerifyPending = now, true
	go func() {
		s.service.VerifyEngines()
		s.updateView(func() {
			s.engineVerifyPending = false
			if s.ctx == nil || s.ctx.Err() == nil {
				s.checks = s.service.EngineChecks()
			}
		})
	}()
}

func (s *viewState) checkWorkspaceDevice() {
	if s.progress == nil || s.progress.DevicePreflight.Status != "missing" || s.busy || s.ready.CLI.Status != "ok" || s.needsTaskAssets() || s.service == nil {
		return
	}
	req, ok := s.takeWorkspaceDeviceRequest()
	if !ok {
		return
	}
	s.guideWork(func() (string, *core.ApiError) {
		r, e := s.service.WizardExecute(s.ctx, req)
		if e != nil || missingModelResult(r) {
			return "", e
		}
		if r.ExitCode != 0 {
			return "", wizardFailure(r)
		}
		return l10n.TR("dashboard.toast.device_check_done"), nil
	})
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

type engineLogFollowKey struct{ path string }

func (w *viewState) engineLogDiagnosticsView() {
	t, logPath := design.TokensOf(), w.engineState.LogPath
	ui.Column().Key("engine-log-diagnostics").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		design.FoldKeyed("engine-log-tail", tr("dashboard.engine_log.tail_fold"), func() {
			if strings.TrimSpace(logPath) == "" {
				ui.Column().Key("engine-log-tail-body").Style(style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()).Children(func() { secondaryCaption(tr("dashboard.engine_log.empty")) })
				return
			}
			svc := w.service
			tail, err, loaded := w.cachedLogTail("engine:"+logPath, func() (string, error) {
				if svc != nil {
					return svc.EngineLogTail(logPath, 20)
				}
				return core.ReadLogTail(logPath, 20)
			})
			logBuf := w.streams.Sync("log-engine-"+logPath, tail, !loaded || w.engineState.State == "starting")
			follow := pageWindowState(engineLogFollowKey{path: logPath}, newStreamFollowState)
			if follow == nil {
				st := newStreamFollowState()
				follow = &st
			}
			attrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), sizeHeightTransition()}
			if !loaded {
				attrs = append(attrs, style.MinHeight(120), style.Align(style.Center), style.Justify(style.Center))
			}
			ui.Column().Key("engine-log-tail-body").Style(attrs...).Children(func() {
				if !loaded {
					design.StreamWaitIndicator(design.StreamWaitOptions{Key: "engine-log-" + logPath, Label: tr("reports.list.loading"), Font: ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500}, Ink: t.Color.FgPrimary, Dark: currentTheme().Dark, Reduced: !design.MotionAnimated(), Buffer: logBuf})
					return
				}
				if err != nil {
					ui.Text(trf("dashboard.engine_log.read_failed", "error", err.Error())).Style(style.FontSize(t.Type.Caption), style.TextColor(t.State.ForKind(design.StateDanger)))
					return
				}
				if tail == "" {
					secondaryCaption(tr("dashboard.engine_log.empty"))
					return
				}
				activeFn := func() bool { return logBuf.Streaming() || !logBuf.Settled() }
				follow.sync(activeFn())
				follow.watchScroll(activeFn)
				ui.Box().Style(style.Width(style.Fill), style.MaxHeight(260)).Busy(activeFn()).Children(func() {
					design.ApplyMaterial(ui.ScrollView().Key("engine-log-tail-scroll").TrackScroll(follow.scrollState()).Style(style.Width(style.Fill), style.MaxHeight(260)), design.MaterialSunken).Label(tr("dashboard.engine_log.tail_label")).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedY)).Children(func() {
							design.StreamText(logBuf.VisibleText(), design.StreamTextOptions{Key: "engine-log-" + logPath, Font: ui.Font{Family: "monospace", Size: max(11, t.Type.Caption-0.5), Lang: uiLang()}, Color: t.Color.FgPrimary, Dark: currentTheme().Dark, Reduced: !design.MotionAnimated(), Selectable: true, Buffer: logBuf})
						})
					})
					ui.Show(follow.showJumpButton, func() { renderJumpToLatestPill("jump-engine-log", follow.jumpToLatest) })
				})
			})
		})
	})
}

func (w *viewState) serviceViewWithBar(embedBar bool) {
	t, sz := design.TokensOf(), squareIconButtonSize()
	showLogIcon := (w.stepFailed() || w.engineState.State == "failed") && w.engineState.LogPath != ""
	showStopIcon := w.engineState.State == "starting" || w.engineState.State == "running"
	runText, stopText := trf("dashboard.service.running_badge", "pid", w.engineState.Pid, "endpoint", w.engineState.Endpoint), tr("dashboard.service.stopping_badge")
	statusMinW := dotBadgeMinWidth(t.Type.Caption, 14+t.Space.Rel.Atomic, runText, stopText)
	design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
		heading(tr("dashboard.service.heading"), 3)
		if w.engineState.State == "running" || w.engineState.State == "stopping" {
			ui.Box().Key("dashboard-service-status-badge").Style(style.NoShrink(true), collapseTransition()).Children(func() {
				if w.engineState.State == "running" {
					badge(runText, design.StateSuccess, badgeOptions{Style: badgeDot}).Style(style.MinWidth(statusMinW))
				} else {
					badge(stopText, design.StateWarning, badgeOptions{Style: badgeDot, Live: true}).Style(style.MinWidth(statusMinW))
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
	compactNoticeReveal("service-binding-stale", w.bindingStale, t.Space.Rel.Atomic, design.StateDanger, tr("dashboard.service.binding_stale"))
	collapseReveal("service-step-failed", w.stepFailed(), t.Space.Rel.Atomic, func() {
		failureView(tr(pick(w.step() == 3, "dashboard.service.bind_failed_title", "dashboard.service.failed_title")), w.activeTaskFailure(), tr("dashboard.service.failed_hint"))
	})
	collapseReveal("service-log-diag", showLogIcon, t.Space.Rel.Atomic, func() { w.engineLogDiagnosticsView() })
	collapseReveal("service-orphaned-block", w.engineState.State == "orphaned", t.Space.Rel.Atomic, func() {
		noticeBanner(noticeBannerOptions{Key: "service-orphaned-notice", Kind: design.StateWarning, Size: bannerCompact, Message: tr("dashboard.service.orphaned_notice"), NoTransition: true})
		errorRecoveryBannerInReveal(w.engineState.Error, nil)
		w.stopOrphanButton()
	})
	collapseReveal("service-starting-block", w.engineState.State == "starting", t.Space.Rel.Atomic, func() {
		host := ui.Column().Key("engine-starting").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic))
		showBar, elapsed := delayedElapsed(host, "engine-starting", true)
		host.Children(func() {
			hRow(t.Space.Rel.Tight, func() {
				design.DotLoader(dots.PatternOrbit, 14, t.Color.Active.Solid, "")
				ui.Text(trf("dashboard.service.starting", "pid", w.engineState.Pid)).Style(style.FontFeatures("tnum"))
			})
			collapseReveal("service-starting-bar", showBar && embedBar, t.Space.Rel.Atomic, func() { progressBar(-1, tr("dashboard.service.starting_progress")) })
			collapseReveal("service-starting-slow", showBar && elapsed >= loadingSlowThreshold, t.Space.Rel.Atomic, func() { ui.Text(tr("dashboard.service.starting_slow")).Style(style.TextColor(t.Color.FgSecondary)) })
		})
	})
	candidateReady := w.managedEngineCandidate() != ""
	collapseReveal("service-need-candidate", !candidateReady, t.Space.Rel.Atomic, func() { ui.Text(tr("dashboard.service.need_candidate")) })
	collapseReveal("service-locked-run", w.running() != nil, t.Space.Rel.Atomic, func() { ui.Text(tr("dashboard.service.locked_during_run")) })
	collapseReveal("service-binding-bundle", w.binding, t.Space.Rel.Atomic, func() { ui.Text(trf("dashboard.service.binding_bundle", "bundle", displayName(w.bindingBundle))) })
	design.FoldKeyed("bind-discovered-services", tr("dashboard.service.connect_existing_fold"), func() { w.discoveryBody(true) })
	design.Fold(tr("dashboard.service.manual_fold"), func() {
		w.ensureManualProcesses()
		heading(tr("dashboard.service.manual_heading"), 3)
		options := make([]string, 0, len(w.processes))
		for _, p := range w.processes {
			options = append(options, fmt.Sprintf("%d · %s", p.PID, p.Name))
		}
		searchableSelectField(&w.process, searchableSelectSpec{Name: tr("dashboard.service.manual_process"), Placeholder: tr("dashboard.service.manual_process_placeholder"), EmptyFormat: tr("dashboard.service.manual_process_empty"), Options: options})
		monoField(tr("common.service_endpoint"), tr("dashboard.service.manual_endpoint_desc"), "", urlError(w.bindEndpoint), &w.bindEndpoint)
		dialogActionsRow(func() {
			secondaryActionButton(tr("dashboard.service.manual_connect_button"), w.binding).Disabled(w.busy || w.running() != nil || w.process == "" || w.bindEndpoint == "").OnClick(func() {
				if urlError(w.bindEndpoint) != "" {
					return
				}
				pid, _, _ := strings.Cut(w.process, " · ")
				cmd, e := w.bindCommand(pid, w.bindEndpoint)
				w.executeBindingFor(w.bindTargetBundle(), cmd, e)
				w.notify()
			})
		})
	})
	startable := w.engineState.State == "" || w.engineState.State == "stopped" || w.engineState.State == "failed"
	showRebind := w.engineState.State == "running" && w.failure != nil
	cardDivider()
	dialogActionsRow(func() {
		rebindLbl := tr("dashboard.service.rebind_failed_button")
		if b := w.bindTarget(); b != nil && b.BoundPath != nil {
			rebindLbl = tr("dashboard.service.rebind_button")
		}
		morphingLabelButton("service-rebind-btn", pick(showRebind, design.ButtonPrimary, design.ButtonOutline), design.SizeMD, rebindLbl).Disabled(!showRebind || w.busy || w.running() != nil).OnClick(func() {
			if showRebind {
				w.triggerServiceRebind()
				w.notify()
			}
		})
		pick(startable, primaryButton, button)(tr("common.action.start_service")).Disabled(w.busy || !candidateReady || !startable || w.running() != nil).OnClick(func() { w.startEngine(); w.notify() })
	})
}

func (w *viewState) triggerServiceRebind() {
	switch {
	case w.task.stage == "bind":
		w.retryBenchmark()
	case w.bindingPhase():
		w.bindDiscovered(w.engineState.Pid, w.engineState.Endpoint)
	default:
		cmd, e := w.managedBindCommand()
		w.executeBindingFor(w.bindTargetBundle(), cmd, e)
	}
}

type bindingJob struct{ bundle, candidate string }

func (s *viewState) bindingPhase() bool {
	return s.progress != nil && !s.progress.DefaultScopeComplete && s.running() == nil && (s.progress.NextAction == "bind" || s.progress.NextAction == "run") && len(bindingJobs(selectedProgressForTask(s))) > 0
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
		failed, e := runBindingChain(ctx, workspace, jobs, pid, endpoint, s.service.Progress, s.service.WizardExecute, func(b string) { s.updateView(func() { s.bindingBundle = b }) })
		s.updateView(func() { s.binding, s.bindingBundle = false, ""; s.applyBinding(failed, e, pid) })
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
		cur, e := progress(ctx)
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
		announce(job.bundle)
		if e := runWizardCommand(ctx, execute, cmd); e != nil {
			return job.bundle, e
		}
	}
	return "", nil
}

func wizardFailure(r core.WizardResult) *core.ApiError {
	msg := human(string(r.Status))
	if len(r.Limitations) > 0 {
		msg = human(r.Limitations[0])
	}
	return &core.ApiError{Code: string(r.Status), Message: msg, Limitations: r.Limitations}
}

func selectedProgressForTask(s *viewState) *inferyard.WorkspaceProgress {
	return pick(len(s.task.bundles) > 0, selectedProgress(s.progress, s.task.bundles), s.progress)
}

func (w *viewState) active() *inferyard.BundleProgress {
	if w.progress != nil {
		for i := range w.progress.Bundles {
			b := &w.progress.Bundles[i]
			if (len(w.task.bundles) == 0 || slices.Contains(w.task.bundles, b.Bundle)) && b.Phase != "run_complete" {
				return b
			}
		}
	}
	return nil
}

func (w *viewState) bindTarget() *inferyard.BundleProgress {
	if w.progress == nil {
		return nil
	}
	for i := range w.progress.Bundles {
		b := &w.progress.Bundles[i]
		if (len(w.task.bundles) == 0 || slices.Contains(w.task.bundles, b.Bundle)) && b.Phase != "run_complete" && (b.NextAction == "bind" || b.BoundPath == nil) {
			return b
		}
	}
	return w.active()
}

func activeRunTask(tasks []core.RunTask) *core.RunTask {
	var fallback *core.RunTask
	for i := range tasks {
		if terminal(tasks[i].State) {
			continue
		}
		if !tasks[i].Queued {
			return &tasks[i]
		}
		fallback = &tasks[i]
	}
	return fallback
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
	if w.progress.NextAction == "prepare_candidate" {
		args = setArg(args, "--engine", w.engine)
	}
	if w.progress.NextAction == "device_check" && emptyText(w.ready.Models.Path) != "" {
		args = setArg(args, "--models-root", *w.ready.Models.Path)
	}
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

func (w *viewState) managedBindCommand() (string, *core.ApiError) {
	if w.engineState.State != "running" {
		return "", core.Err("invalid_request")
	}
	return w.bindCommand(strconv.FormatInt(w.engineState.Pid, 10), w.engineState.Endpoint)
}

func (w *viewState) bindCommand(pid, endpoint string) (string, *core.ApiError) {
	b := w.bindTarget()
	if b == nil || w.progress == nil {
		return "", core.Err("invalid_request")
	}
	if b.Phase == "bound_missing" {
		args, err := inferyard.SplitCommand(emptyText(b.NextCommand))
		if err != nil {
			args = w.baseCommand()
		}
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
	if e != nil {
		return "", e
	}
	return commandOf(args), nil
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

func waitForEngineStart(ctx context.Context, svc *core.Service, state core.EngineState) (core.EngineState, *core.ApiError) {
	var bus *core.EventBus
	if svc != nil {
		bus = svc.Bus
	}
	return waitForEngineState(ctx, bus, state, svc.Engine)
}

func waitForEngineState(ctx context.Context, bus *core.EventBus, state core.EngineState, readState func() core.EngineState) (core.EngineState, *core.ApiError) {
	var wake <-chan struct{}
	if bus != nil {
		var unsub func()
		wake, unsub, _ = bus.Subscribe()
		defer unsub()
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for state.State == "starting" || state.State == "stopping" {
		if state = readState(); state.State != "starting" && state.State != "stopping" {
			break
		}
		select {
		case <-ctx.Done():
			return state, core.Err("cancelled")
		case <-wake:
		case <-ticker.C:
		}
	}
	return state, nil
}

func (w *viewState) startEngine() {
	if w.task.stage == "bind" && w.task.start.candidate != "" {
		w.retryBenchmark()
		return
	}
	if !w.beginStart() {
		return
	}
	candidate, bundle, workspace := w.candidate, *w.active(), w.progress.Workspace
	ctx, cancel := context.WithCancel(w.ctx)
	w.taskCancel = cancel
	w.guideWork(func() (string, *core.ApiError) {
		defer cancel()
		state, e := w.service.StartEngine(candidate)
		if e != nil {
			return "", e
		}
		if state.State == "starting" || state.State == "stopping" {
			if state, e = waitForEngineStart(ctx, w.service, state); e != nil {
				return "", e
			}
		}
		if state.State != "running" {
			if state.Error != nil {
				return "", state.Error
			}
			return "", core.Err("engine_start_failed")
		}
		if ctx.Err() != nil {
			return "", core.Err("cancelled")
		}
		if bundle.NextAction == "resume" || blockedPlan(bundle) {
			return l10n.TR("dashboard.toast.service_ready"), nil
		}
		cmd, _, e := benchmarkBindCommand(workspace, bundle, state)
		if e != nil {
			return "", e
		}
		if e := runWizardCommand(ctx, w.service.WizardExecute, cmd); e != nil {
			return "", e
		}
		return l10n.TR("dashboard.toast.service_started_bound"), nil
	})
}

func (w *viewState) stopEngine() {
	w.guideWorkWithRefresh(refreshCore, func() (string, *core.ApiError) { _, e := w.stopEngineCall(); return "", e })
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
	w.stepConnection()
	ctx, cancel := context.WithCancel(w.ctx)
	w.taskCancel = cancel
	w.guideWork(func() (string, *core.ApiError) {
		defer cancel()
		if e := runWizardCommand(ctx, w.service.WizardExecute, command); e != nil {
			w.updateView(func() { w.failBindingFor(target, e) })
			return "", e
		}
		w.updateView(w.clearRecoveredBinding)
		return l10n.TR("dashboard.toast.bind_done"), nil
	})
}

func (w *viewState) updateView(fn func()) {
	run := func() {
		if fn != nil {
			fn()
		}
		w.notifyAsync()
	}
	if w.updateWindow != nil {
		w.updateWindow(run)
	} else if w.win != nil {
		w.win.Update(run)
	} else {
		run()
	}
}

func (w *viewState) updateViewIfActive(fn func()) {
	if (w.ctx != nil && w.ctx.Err() != nil) || w.isHeadlessView() {
		return
	}
	w.updateView(func() {
		if w.ctx == nil || w.ctx.Err() == nil {
			fn()
		}
	})
}

func (w *viewState) stepConnection() { w.bindFailure, w.failedBundle = nil, "" }
func (w *viewState) beginStart() bool {
	if w.busy || w.running() != nil || w.candidate == "" || w.candidateInvalid || w.active() == nil {
		return false
	}
	w.beginAttempt()
	return true
}
func (w *viewState) beginAttempt() {
	if w.bindFailure != nil && w.failure != nil && w.failure.Code == w.bindFailure.Code {
		w.failure = nil
	}
	w.bindFailure, w.failedBundle = nil, ""
}
func (w *viewState) failBinding(e *core.ApiError) {
	if e != nil {
		w.bindFailure, w.failure = e, e
	}
}
func (w *viewState) failBindingFor(bundle string, e *core.ApiError) {
	if e != nil {
		if bundle != "" {
			w.failedBundle = bundle
		}
		w.failBinding(e)
	}
}
func (w *viewState) clearRecoveredBinding() {
	w.engineFailureCleared, w.bindFailure, w.task.failure, w.failure = w.engineFailureKey(), nil, nil, nil
	if w.task.stage == "bind" {
		w.task.stage = ""
	}
}

func managedOwnsBundle(b inferyard.BundleProgress, state core.EngineState) bool {
	return state.State == "running" && state.Candidate != "" && b.CandidatePath != nil && state.Candidate == *b.CandidatePath
}

func executeExistingBundle(ctx context.Context, b inferyard.BundleProgress, workspace string, state core.EngineState, execute func(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError)) *core.ApiError {
	if blockedPlan(b) || b.NextAction == "none" {
		return core.Err("invalid_request")
	}
	args, err := inferyard.SplitCommand(emptyText(b.NextCommand))
	if err != nil {
		return core.Err("invalid_request")
	}
	switch {
	case b.NextAction == "resume":
		if state.State != "running" {
			return core.Err("invalid_request")
		}
		args = setArg(setArg(args, "--endpoint-url", state.Endpoint), "--server-pid", strconv.FormatInt(state.Pid, 10))
	case managedOwnsBundle(b, state):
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

func prepareLocalCombination(ctx context.Context, service *core.Service, request core.LocalCandidateRequest) (startChainResult, *core.ApiError) {
	cands, err := service.PrepareLocalCandidates(ctx, request)
	if err != nil {
		return startChainResult{}, err
	}
	settings := service.Settings()
	res := startChainResult{localCandidates: cands, localRequest: &request, workspace: emptyText(settings.Effective.WorkspaceRoot), reportsRoot: emptyText(settings.Effective.ReportsRoot)}
	if len(cands) == 0 {
		return res, core.Err("candidate_mismatch")
	}
	res.candidate = cands[0].CandidatePath
	if request.ServicePID > 0 {
		res.existingService = &core.EngineState{State: "running", Pid: request.ServicePID, Endpoint: request.Endpoint}
	}
	return res, nil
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
	s.probingReuse = true
	s.probeReuseSeq++
	seq, originNode := s.probeReuseSeq, s.activeNodeID()
	s.task = benchmarkTask{stage: "prepare_candidate", bundles: slices.Clone(names)}
	go func() {
		probe := s.service.ProbeServiceConnections(s.ctx, svc.ServiceID)
		s.runOnUI(func() {
			if seq != s.probeReuseSeq || s.activeNodeID() != originNode {
				return
			}
			s.probingReuse = false
			if checkSync(probe) {
				return
			}
			s.pendingExclusivityMode, s.pendingExclusivity, s.pendingExclusivityEvidence = "reuse", "", nil
			s.pendingExclusivityServiceID, s.pendingExclusivityEndpoint, s.pendingExclusivityPID = strings.TrimSpace(svc.ServiceID), strings.TrimSpace(svc.Endpoint), svc.Pid
			s.pendingExclusivityModel, s.pendingExclusivityEngine = modelName, engineName
			s.startBenchmark()
		})
	}()
	return true
}

func (s *viewState) finishBenchmarkRunUI(e *core.ApiError) {
	if s.service != nil {
		s.tasks = s.service.RunTasks()
	}
	s.task.failure = e
	if e != nil {
		s.failedBundle = s.task.bindings.failedBundle
		if e.Code != "cancelled" && s.task.stage == "report" && !s.onAnyPage("benchmarks") {
			s.pushNavNotification("benchmark:report-failed", l10n.TR("reports.toast.create_failed"), l10n.TR("notif.run.failed.body"), design.StateDanger, true, l10n.TR("notif.action.troubleshoot"), "benchmarks")
		}
		return
	}
	s.dismissNotificationByKey("benchmark:report-failed")
}

func (s *viewState) canStartLocalBenchmark(names []string) bool {
	return !s.environmentMissing() && s.preflightReady() && !s.busy && !s.probingReuse && len(names) > 0 && s.model != "" && s.hasSelectedUsableEngine() && s.engineState.State != "orphaned" && s.localSelectionError() == ""
}

func (s *viewState) resolveStandaloneReuseForStart(names []string, matchesPending bool) (bool, *core.EngineState, bool) {
	if matchesPending && s.pendingExclusivityMode == "isolated" {
		return true, nil, false
	}
	svc, ok := s.reusableStandaloneService(s.model, s.engine)
	if !ok {
		return false, nil, false
	}
	if !s.pendingExclusivityMatchesService(&svc) && s.probeReusableStandaloneBeforeStart(svc, names) {
		return false, nil, true
	}
	return true, &svc, false
}

func (s *viewState) startBenchmark() {
	names := s.checkedBundles()
	if !s.canStartLocalBenchmark(names) {
		return
	}
	matchesPending := s.pendingExclusivityMatchesTarget()
	if !matchesPending && (s.pendingExclusivityMode != "" || s.pendingExclusivity != "") {
		s.clearPendingExclusivity()
	}
	skipGuard, reusedSvc, waiting := s.resolveStandaloneReuseForStart(names, matchesPending)
	if waiting || (!skipGuard && !s.guardStandaloneForBenchmark(func() { s.startBenchmark() })) {
		return
	}
	reuseMatched := s.pendingExclusivityMatchesService(reusedSvc)
	initExcl := pick(reuseMatched, s.pendingExclusivity, "")
	initEv := pick(reuseMatched && initExcl == core.ExclusivityExternal, s.pendingExclusivityEvidence, nil)
	s.clearPendingExclusivity()
	s.beginAttempt()
	localReq := s.localCandidateRequest(names, reusedSvc)
	if localReq == nil {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.taskCancel = cancel
	s.task = benchmarkTask{
		stage: "prepare_candidate", bundles: names,
		bindings: &benchmarkBindings{initialExclusivity: initExcl, initialExclusivityEvidence: initEv, isolated: skipGuard && reusedSvc == nil, reuseMode: reusedSvc != nil},
	}
	s.guideWorkAs("prepare-benchmark", func() (string, *core.ApiError) {
		defer cancel()
		result, e := prepareLocalCombination(ctx, s.service, *localReq)
		if e == nil {
			s.runOnUI(func() { s.task.start = result })
			e = s.runBenchmark(ctx, result, names, func(stage string) { s.runOnUI(func() { s.task.stage = stage }) })
		}
		s.runOnUI(func() { s.finishBenchmarkRunUI(e) })
		return "", e
	})
}

func (s *viewState) runBenchmark(ctx context.Context, result startChainResult, names []string, announce func(string)) *core.ApiError {
	return runBenchmarkFlow(ctx, benchmarkFlowRequest{
		backend: s.service, result: result, names: names, bindings: s.task.bindings, announce: announce, queued: func([]string) {},
		report: func(paths []string, out string) {
			s.runOnUI(func() { s.task.runs, s.task.report, s.task.stage = paths, out, "done" })
		},
	})
}

func runBenchmarkFlow(ctx context.Context, flow benchmarkFlowRequest) *core.ApiError {
	if ctx.Err() != nil {
		return core.Err("cancelled")
	}
	if flow.bindings != nil {
		flow.bindings.failedBundle = ""
	}
	return runLocalBenchmarkFlow(ctx, flow)
}

func pendingLocalCandidates(ctx context.Context, local localBenchmarkBackend, result startChainResult, bindings *benchmarkBindings) ([]core.CandidateRun, *core.ApiError) {
	var cands []core.CandidateRun
	for _, c := range result.localCandidates {
		if bindings.completed[c.Bundle] == "" {
			cands = append(cands, c)
		}
	}
	if bindings.localTasks == nil || len(cands) == 0 {
		return cands, nil
	}
	if result.localRequest == nil {
		return nil, core.Err("candidate_mismatch")
	}
	req := *result.localRequest
	req.Bundles = nil
	for _, c := range cands {
		req.Bundles = append(req.Bundles, c.Bundle)
	}
	return local.PrepareLocalCandidates(ctx, req)
}

func candidateTaskCompleted(t core.RunTask) bool {
	return t.State == "done" && t.Error == nil && t.Exit != nil && t.Exit.ExitCode == 0 && emptyText(t.Exit.Completeness) == "complete" && emptyText(t.RunPath) != ""
}

func causeRank(e *core.ApiError) int {
	if e == nil {
		return 0
	}
	return pick(e.Code == "previous_scope_incomplete", 1, 2)
}

func isHigherPriorityFailure(e, best *core.ApiError, order, bestOrder int) bool {
	if best == nil {
		return true
	}
	r, br := causeRank(e), causeRank(best)
	return r > br || (r == br && order < bestOrder)
}

func inspectLocalCandidateTasks(tasks []core.RunTask, bindings *benchmarkBindings, order map[string]int) (int, *core.ApiError, string) {
	rem, stoppedOrder := len(bindings.localTasks), 0
	var stopped *core.ApiError
	var stoppedBundle string
	for _, task := range tasks {
		bundle, ok := bindings.localTasks[task.TaskId]
		if !ok || !terminal(task.State) {
			continue
		}
		rem--
		if candidateTaskCompleted(task) {
			bindings.completed[bundle] = *task.RunPath
			continue
		}
		e := task.Error
		if e == nil {
			e = core.IncompleteRunError(task)
		}
		if isHigherPriorityFailure(e, stopped, order[bundle], stoppedOrder) {
			stopped, stoppedBundle, stoppedOrder = e, bundle, order[bundle]
		}
	}
	return max(rem, 0), stopped, stoppedBundle
}

func waitRunEventOrTick(ctx context.Context, wake <-chan struct{}) bool {
	if wake == nil {
		return taskWait(ctx)
	}
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return true
	case <-timer.C:
		return true
	}
}

func awaitLocalCandidateRuns(ctx context.Context, backend benchmarkBackend, names []string, bindings *benchmarkBindings) *core.ApiError {
	order := make(map[string]int, len(names))
	for i, n := range names {
		order[n] = i
	}
	var wake <-chan struct{}
	if svc, ok := backend.(*core.Service); ok && svc != nil && svc.Bus != nil {
		var unsub func()
		wake, unsub, _ = svc.Bus.Subscribe()
		defer unsub()
	}
	for {
		if rem, stopped, bundle := inspectLocalCandidateTasks(backend.RunTasks(), bindings, order); rem == 0 {
			if stopped != nil {
				bindings.failedBundle = bundle
			}
			return stopped
		}
		if !waitRunEventOrTick(ctx, wake) {
			return core.Err("cancelled")
		}
	}
}

func runLocalBenchmarkFlow(ctx context.Context, flow benchmarkFlowRequest) *core.ApiError {
	local, ok := flow.backend.(localBenchmarkBackend)
	if !ok || flow.bindings == nil {
		return core.Err("invalid_request")
	}
	if flow.bindings.completed == nil {
		flow.bindings.completed = map[string]string{}
	}
	cands, err := pendingLocalCandidates(ctx, local, flow.result, flow.bindings)
	if err != nil {
		return err
	}
	if len(cands) > 0 {
		flow.announce("run")
		tasks, startErr := local.StartCandidateRuns(core.CandidateRunsRequest{
			Candidates: cands, AllowSingleBundle: len(cands) == 1, AutoReport: true,
			ExistingService: flow.result.existingService, InitialExclusivity: flow.bindings.initialExclusivity,
			InitialExclusivityEvidence: flow.bindings.initialExclusivityEvidence,
		})
		if startErr != nil {
			return startErr
		}
		flow.bindings.localTasks = map[string]string{}
		ids := make([]string, 0, len(tasks))
		for _, task := range tasks {
			flow.bindings.localTasks[task.TaskId] = emptyText(task.Bundle)
			ids = append(ids, task.TaskId)
		}
		flow.queued(ids)
		if waitErr := awaitLocalCandidateRuns(ctx, flow.backend, flow.names, flow.bindings); waitErr != nil {
			return waitErr
		}
	}
	paths := make([]string, 0, len(flow.names))
	for _, n := range flow.names {
		p := flow.bindings.completed[n]
		if p == "" {
			return core.Err("run_incomplete")
		}
		paths = append(paths, p)
	}
	return finishBenchmarkReport(ctx, flow.backend, flow.result.workspace, flow.result.reportsRoot, flow.names, paths, flow.announce, flow.report)
}

func isSealedRunDir(runPath string) bool {
	if runPath == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(runPath, "manifest.json"))
	return err == nil && info.Mode().IsRegular()
}

func finishBenchmarkReport(ctx context.Context, backend benchmarkBackend, workspace, reportsRoot string, names, paths []string, announce func(string), report func([]string, string)) *core.ApiError {
	if len(paths) == 0 || len(paths) != len(names) || slices.ContainsFunc(paths, func(p string) bool { return !isSealedRunDir(p) }) {
		return core.Err("run_incomplete")
	}
	announce("report")
	out, e := core.NextOutput(pick(reportsRoot != "", reportsRoot, workspace), pick(reportsRoot != "", "", "reports"), "summary")
	if e != nil {
		return e
	}
	if e := runWizardCommand(ctx, backend.WizardExecute, commandOf(append(append([]string{"report", "--runs"}, paths...), "--out", out))); e != nil {
		return e
	}
	report(paths, out)
	return nil
}

func selectedProgress(p *inferyard.WorkspaceProgress, names []string) *inferyard.WorkspaceProgress {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Bundles = nil
	for _, b := range p.Bundles {
		if slices.Contains(names, b.Bundle) {
			cp.Bundles = append(cp.Bundles, b)
		}
	}
	return &cp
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
	if e != nil {
		return "", "", e
	}
	return commandOf(args), out, nil
}

func (s *viewState) canRetryBenchmark() bool {
	return !s.busy && (s.task.stage == "bind" || len(s.task.start.localCandidates) > 0) && s.task.failure != nil
}
func (s *viewState) beginRetry() bool {
	if !s.canRetryBenchmark() {
		return false
	}
	s.beginAttempt()
	return true
}

func (s *viewState) refreshReusableServiceForRetry() bool {
	if s.task.bindings == nil {
		return false
	}
	if s.task.bindings.isolated {
		return true
	}
	if !s.task.bindings.reuseMode || s.task.start.localRequest == nil || s.selectedEngineAsset() == nil {
		return false
	}
	if svc, ok := s.reusableStandaloneService(s.model, s.engine); ok {
		s.task.start.localRequest.ServicePID, s.task.start.localRequest.Endpoint = svc.Pid, svc.Endpoint
		s.task.start.existingService = &core.EngineState{State: "running", Pid: svc.Pid, Endpoint: svc.Endpoint}
		return true
	}
	s.task.start.localRequest.ServicePID, s.task.start.localRequest.Endpoint, s.task.start.existingService = 0, "", nil
	return false
}

func (s *viewState) retryBenchmark() {
	if !s.canRetryBenchmark() {
		return
	}
	if !s.refreshReusableServiceForRetry() && !s.guardStandaloneForBenchmark(func() { s.retryBenchmark() }) {
		return
	}
	if !s.beginRetry() {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.taskCancel = cancel
	result, names := s.task.start, s.task.bundles
	s.guideWorkAs("prepare-benchmark", func() (string, *core.ApiError) {
		defer cancel()
		e := s.runBenchmark(ctx, result, names, func(stage string) { s.runOnUI(func() { s.task.stage = stage }) })
		s.runOnUI(func() { s.finishBenchmarkRunUI(e) })
		return "", e
	})
}

func (s *viewState) benchmarkDefaultContextForBundles(bundles []string, modelAsset core.ModelAsset, hasModel bool, floor int64) int64 {
	hasSVG, reasoningOn := slices.Contains(bundles, inferyard.DefaultBundlePelican), s != nil && s.effectiveReasoningMode() == core.ReasoningModeOn
	var target int64
	switch {
	case hasSVG && reasoningOn:
		target = reasoningSVGDefaultContextSize
	case hasSVG || (slices.Contains(bundles, inferyard.DefaultBundleOSOps) && reasoningOn):
		target = defaultBenchmarkContextSize
	default:
		return floor
	}
	if target <= floor {
		return floor
	}
	if hasModel && modelAsset.Format != "strata_pack" && modelAsset.ContextLength != nil && *modelAsset.ContextLength > 0 && *modelAsset.ContextLength < target {
		return max(floor, *modelAsset.ContextLength)
	}
	return target
}

func (s *viewState) benchmarkDefaultContext(modelAsset core.ModelAsset, hasModel bool, floor int64) int64 {
	if s == nil {
		return floor
	}
	return s.benchmarkDefaultContextForBundles(s.checkedBundles(), modelAsset, hasModel, floor)
}

func (s *viewState) minReusableStandaloneContext(family string, modelAsset core.ModelAsset, hasModel bool) int64 {
	return s.benchmarkDefaultContext(modelAsset, hasModel, pick(inferyard.SupportsRuntimeConfig(family), polystrataMinReusableContextSize, defaultBenchmarkContextSize))
}

func reusableEngineFamily(eng core.EngineAsset) (string, bool) {
	family := eng.Family
	if family == "" && eng.Kind != "local_installation" {
		family = "llama-cpp"
	}
	if family == "mlx-lm" || family == "omlx" || family == "ninfer" {
		return "", false
	}
	return family, true
}

func (s *viewState) reusableStandaloneService(modelName, engineName string) (core.EngineState, bool) {
	if s == nil || modelName == "" || engineName == "" {
		return core.EngineState{}, false
	}
	eng, hasEng := s.findEngineAsset(engineName)
	family, ok := reusableEngineFamily(eng)
	active := s.activeStandaloneServices()
	if !hasEng || !ok || len(active) != 1 {
		return core.EngineState{}, false
	}
	modelAsset, hasModel := s.findModelAsset(modelName)
	st := active[0]
	if st.State != "running" || st.Pid <= 0 || st.LANAccess || core.HasForbiddenStandaloneExtraArgs(st.ExtraArgs) {
		return core.EngineState{}, false
	}
	modelMatch := (st.ModelName != "" && st.ModelName == modelName) || displayName(st.Model) == modelName || (hasModel && standaloneServiceMatchesModel(st, modelAsset))
	engMatch := st.EngineName == engineName || (st.EngineName == "" && cmp.Or(st.Family, "llama-cpp") == family && (eng.Kind == "local_installation" || eng.Path == "" || st.Executable == "" || filepath.Base(eng.Path) == filepath.Base(st.Executable)))
	if !modelMatch || !engMatch {
		return core.EngineState{}, false
	}
	effCtx := st.ContextSize
	if inferyard.SupportsRuntimeConfig(family) && effCtx <= 0 {
		effCtx = polystrataMinReusableContextSize
	}
	if effCtx < s.minReusableStandaloneContext(family, modelAsset, hasModel) {
		return core.EngineState{}, false
	}
	port := st.Port
	if port <= 0 {
		if localURL, ok := serviceLocalURL(st); ok {
			if idx := strings.LastIndex(localURL, ":"); idx >= 0 {
				port, _ = strconv.Atoi(localURL[idx+1:])
			}
		}
	}
	if port <= 0 {
		return core.EngineState{}, false
	}
	reused := st
	reused.Port, reused.Endpoint = port, fmt.Sprintf("http://127.0.0.1:%d", port)
	return reused, true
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
	t, runs, path := design.TokensOf(), s.completionRuns(), s.completedReportPath()
	ui.Column().Key("completion-body").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(120), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
		if len(runs) == 0 {
			ui.Text(tr("dashboard.completion.empty")).Style(style.TextColor(t.Color.FgSecondary))
			return
		}
		for _, r := range runs {
			host := cardInsetWell(ui.Column().Key("completion-run-"+r.Path).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.NestedX)))
			host.Children(func() {
				hWrap(t.Space.Rel.Tight, func() {
					ui.Box().Style(style.Grow(1), style.MinWidth(140), style.MaxWidth(style.Percent(100))).Children(func() { truncTextMiddle(completionRunTitle(r), t.Type.Body, 700, t.Color.FgPrimary, false) })
					smBadge(stateLabel(r.Status), historyStatusKind(r.Status), badgeDot)
				})
				ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(contentColumns(200, 2), style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
					for _, cell := range [][2]string{{tr("common.metric.pass_rate"), runPassRate(r)}, {tr("common.duration"), runDuration(r)}} {
						vStack(t.Space.Rel.Atomic, func() {
							secondaryCaption(cell[0])
							ui.Text(cell[1]).Style(style.FontWeight(style.Bold), style.FontFeatures("tnum"))
						})
					}
				})
				s.renderRunCommunityShare(host, r)
			})
		}
	})
	s.completionActions(path)
}

func (s *viewState) completionActions(path string) {
	cardDivider()
	design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Wrap(true), style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Tight)), func() {
		outlineIconButton(remixicon.RotateCw, tr("dashboard.completion.run_again")).OnClick(func() { s.newBenchmark(); s.notify() })
		if path != "" {
			primaryButton(tr("common.action.view_report")).OnClick(func() { s.openReport(path); s.notify() })
		} else {
			primaryButton(tr("dashboard.completion.view_reports")).OnClick(func() { s.selected = "reports"; s.notify() })
		}
	})
}

func (s *viewState) completedReportPath() string {
	if s.task.report != "" {
		return s.task.report
	}
	if s.progress != nil {
		return emptyText(s.progress.Report.Path)
	}
	return ""
}

func (s *viewState) completionRuns() []core.RunSummary {
	keys := map[string]bool{}
	for _, p := range s.task.runs {
		keys[p] = true
	}
	if len(keys) == 0 && s.progress != nil {
		for _, id := range s.progress.Report.Runs {
			keys[id] = true
		}
	}
	if len(keys) == 0 {
		return nil
	}
	var runs []core.RunSummary
	for _, run := range s.historyRuns() {
		if keys[run.Path] || keys[run.RunId] {
			runs = append(runs, run)
		}
	}
	return runs
}

func completionRunTitle(run core.RunSummary) string {
	if model := emptyText(run.ModelName); model != "" {
		return model + " · " + text(run.Bundle)
	}
	return text(run.Bundle)
}

func runPassRate(run core.RunSummary) string {
	if run.Score == nil || run.Score.Valid == 0 {
		return "—"
	}
	if gap := run.Score.RateGap(); gap != "" {
		return l10n.TRf("dashboard.completion.pass_rate_gap", "passed", run.Score.Passed, "valid", run.Score.Valid, "gap", gapDescription(*run.Score, gap))
	}
	line := fmt.Sprintf("%d / %d", run.Score.Passed, run.Score.Valid)
	if run.Score.Rate != nil {
		line += fmt.Sprintf(" · %.1f%%", *run.Score.Rate*100)
	}
	return line + failedNote(*run.Score)
}

func failedNote(score core.RunScore) string {
	if score.Failed == 0 {
		return ""
	}
	return l10n.TRf("dashboard.completion.failed_note", "count", score.Failed)
}

func gapDescription(score core.RunScore, gap string) string {
	switch {
	case score.Unscorable > 0:
		return l10n.TRf("dashboard.score.gap_unscorable", "count", score.Unscorable)
	case score.Missing > 0:
		return l10n.TRf("dashboard.score.gap_missing", "count", score.Missing)
	default:
		return l10n.TR("dashboard.score.gap_incomplete")
	}
}

func runDuration(run core.RunSummary) string {
	from, err1 := time.Parse(time.RFC3339Nano, emptyText(run.StartedAt))
	to, err2 := time.Parse(time.RFC3339Nano, emptyText(run.FinishedAt))
	if err1 != nil || err2 != nil || to.Before(from) {
		return "—"
	}
	return formatDurationFor(l10n.CurrentLocale(), to.Sub(from))
}

func formatDurationFor(loc string, d time.Duration) string {
	if d < time.Minute {
		return l10n.Tf(loc, "common.duration.seconds", "seconds", fmt.Sprintf("%.2f", d.Seconds()))
	}
	d = d.Round(time.Second)
	h, m, sec := int(d/time.Hour), int(d/time.Minute)%60, int(d/time.Second)%60
	if h > 0 {
		return l10n.Tf(loc, "common.duration.hours_minutes", "hours", h, "minutes", m)
	}
	return l10n.Tf(loc, "common.duration.minutes_seconds", "minutes", m, "seconds", sec)
}

type taskAssets struct{ model, engine bool }

func (s *viewState) availableTaskAssets() taskAssets { return registryTaskAssets(s.registry) }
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
	if prevModelPath != "" {
		var matches []string
		for _, m := range s.registry.Models {
			if m.Available && m.Format == "strata_pack" && slices.ContainsFunc(m.CoveredPaths, func(p string) bool { return cleanMatchPath(p) == prevModelPath }) {
				matches = append(matches, m.Name)
			}
		}
		if len(matches) == 1 {
			s.model = matches[0]
			return false
		}
		s.model = ""
		return true
	}
	s.model = ""
	return false
}
func (s *viewState) preparingTask() bool {
	if s.running() != nil || s.binding || s.resumeSource != nil {
		return false
	}
	if s.task.stage != "" {
		return s.task.stage == "prepare_candidate"
	}
	return s.progress != nil && (s.progress.NextAction == "device_check" || s.progress.NextAction == "prepare_candidate")
}
func (s *viewState) needsTaskAssets() bool {
	a := s.availableTaskAssets()
	return s.preparingTask() && (!a.model || !a.engine)
}

func (s *viewState) taskAssetsView() {
	assets, t := s.availableTaskAssets(), design.TokensOf()
	spotOpts := s.modelsCatalogOpts(false, core.NodeSnapshot{})
	spotOpts.keyPrefix, spotOpts.showBrowseAll = "dashboard", true
	spotSnap := s.launchableSpotlight(s.modelCatalogSnapshotFor(spotOpts.nodeKey, spotOpts.rawDeviceJSON))
	hasSpotlight := spotSnap.Spotlight.Primary != nil || s.isCatalogSpotlightPending(spotOpts)
	card(tr("onboarding.assets.title"), func() {
		hWrap(t.Space.Rel.Tight, func() {
			for _, a := range []struct {
				kind, label string
				available   bool
			}{{"engine", tr("common.engine"), assets.engine}, {"model", tr("common.model"), assets.model}} {
				st, k := tr("onboarding.assets.pending"), design.StateNeutral
				if a.available {
					st, k = tr("onboarding.assets.found"), design.StateSuccess
				} else if slices.ContainsFunc(s.downloads, func(d core.DownloadTask) bool {
					return (d.Kind == a.kind || d.Kind == "polystrata") && d.State == "downloading"
				}) {
					st, k = tr("common.state.downloading"), design.StateActive
				}
				badge(a.label+" · "+st, k, badgeOptions{Style: badgeDot})
			}
		})
		collapseReveal("onboarding-assets-refreshing", s.registry.Refreshing, 0, func() { ui.Text(tr("onboarding.assets.refreshing")).Style(style.TextColor(t.Color.FgSecondary)) })
		errorView(s.registry.ModelError)
		shown := map[string]bool{}
		for _, b := range s.taskBundles() {
			if r := emptyText(b.BlockedReason); r != "" && r != "no_local_model" && !shown[r] {
				compactNotice(design.StateDanger, human(r))
				shown[r] = true
			}
		}
		collapseReveal("onboarding-stop-orphan", s.engineState.State == "orphaned", 0, func() { s.stopOrphanButton() })
		cardDivider()
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Justify(style.End), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			outlineIconButton(remixicon.FolderOpen, tr("onboarding.assets.use_existing")).OnClick(func() {
				if len(s.registry.Engines) == 0 && len(s.registry.Models) > 0 {
					s.openLocalEngineWizard("")
				} else {
					s.modelsTab = modelsTabInstalled
					s.navigateTo("models", "")
				}
				s.notify()
			})
			if s.activeDownloadCount() > 0 {
				primaryButton(tr("onboarding.assets.view_install")).OnClick(func() { s.navigateTo(s.downloadsPage(), ""); s.notify() })
			} else if !hasSpotlight {
				primaryButton(tr("common.action.go_overview")).OnClick(func() { s.navigateTo("overview", ""); s.notify() })
			}
		})
	})
	collapseReveal("dashboard-starter-panel", hasSpotlight && s.activeDownloadCount() == 0, 0, func() { s.renderCatalogSpotlight(spotSnap, spotOpts) })
}

func (s *viewState) activeDownloadCount() int { return s.countDownloads("downloading") }
func (s *viewState) countDownloads(state string) int {
	n := 0
	for _, task := range s.downloads {
		if task.State == state {
			n++
		}
	}
	return n
}

func (s *viewState) downloadResolved(failed core.DownloadTask, failedIndex int) bool {
	for i, task := range s.downloads {
		if i >= failedIndex {
			break
		}
		if task.Kind == failed.Kind && task.SourceUrl == failed.SourceUrl && task.TaskId != failed.TaskId &&
			(failed.Kind != "polystrata" || failed.DisplayName == "" || task.DisplayName == "" || task.DisplayName == failed.DisplayName) &&
			(task.State == "downloading" || task.State == "done") {
			return true
		}
	}
	return false
}

func (s *viewState) liveBundleTask(bundle string) *core.RunTask {
	for i := range s.tasks {
		if t := &s.tasks[i]; t.Kind != "context_speed" && !terminal(t.State) && emptyText(t.Bundle) == bundle {
			return t
		}
	}
	return nil
}

func missingModelResult(r core.WizardResult) bool {
	return r.ExitCode == 2 && len(r.Limitations) == 1 && r.Limitations[0] == "no_local_model"
}

func aggregateStatus(runs []core.RunSummary) string {
	prio, state := map[string]int{"complete": 1, "partial": 2, "dirty": 3, "cancelled": 4}, ""
	for _, r := range runs {
		if prio[r.Status] > prio[state] {
			state = r.Status
		}
	}
	return stateLabel(state)
}

func (s *viewState) resumeDirty() bool {
	return strings.TrimSpace(s.endpoint) != "" || strings.TrimSpace(s.pid) != ""
}
func (s *viewState) closeResumeDialog() {
	s.resumeSource, s.resumeDiscardConfirm, s.endpoint, s.pid = nil, false, "", ""
}

func (s *viewState) resumeDialog() {
	openSig := ui.NewSignal(s.resumeSource != nil)
	ui.Watch(openSig.Get, func(cur, prev bool) {
		if prev && !cur && s.resumeSource != nil {
			if s.resumeDirty() {
				s.resumeDiscardConfirm = true
				openSig.Set(true)
			} else {
				s.closeResumeDialog()
			}
			s.notify()
		}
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
				el := ui.Text(p).Style(style.MinWidth(0), style.SingleLine(true), style.TextColor(style.Palette.TextMuted)).TruncateMiddle().Selectable()
				design.TooltipIfTruncated(el, p, p, design.TokensOf().Type.Body, false)
				ee, pe := resumeErrors(s.endpoint, s.pid)
				monoField(tr("dashboard.resume.endpoint_label"), tr("dashboard.resume.endpoint_desc"), "", ee, &s.endpoint)
				monoField(tr("dashboard.resume.pid_label"), tr("dashboard.resume.pid_desc"), "", pe, &s.pid)
			},
			func() {
				outlineButton(tr("dashboard.resume.close_button")).OnClick(func() {
					if s.resumeDirty() {
						s.resumeDiscardConfirm = true
					} else {
						s.closeResumeDialog()
					}
					s.notify()
				})
				primaryActionButton(tr("dashboard.resume.confirm_button"), s.actionBusy("resume-run")).Disabled(s.busy || s.denied[s.resumeSource.Path]).OnClick(func() { s.resume(); s.notify() })
			},
		)
	})
	confirmAlertDialog(&s.resumeDiscardConfirm, tr("dashboard.resume.discard_label"), tr("dashboard.resume.discard_title"), tr("dashboard.resume.discard_message"), tr("dashboard.resume.discard_confirm"), tr("dashboard.resume.discard_cancel"), false, func() { s.closeResumeDialog(); s.notify() })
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
				if e.Details["reason"] == "not_resumable" {
					s.denied[req.FromRun] = true
				}
				return
			}
			s.closeResumeDialog()
			if s.task.stage == "done" {
				s.task.stage = ""
			}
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
	switch gap := r.Score.RateGap(); {
	case gap != "":
		rate = l10n.TRf("dashboard.score.with_gap", "gap", gapDescription(*r.Score, gap))
	case r.Score.Rate != nil:
		rate = fmt.Sprintf("%.1f%%", *r.Score.Rate*100)
	}
	if r.Score.Failed > 0 {
		rate += l10n.TRf("dashboard.score.with_failed", "count", r.Score.Failed)
	}
	return fmt.Sprintf("%d/%d · %s", r.Score.Passed, r.Score.Valid, rate)
}

func benchmarkTaskTitle(task core.RunTask) string {
	label := tr("common.context_speed")
	if speed := task.ContextSpeed; task.Kind == "context_speed" && speed != nil {
		parts := appendNonEmpty(nil, cmp.Or(strings.TrimSpace(speed.DisplayModel), strings.TrimSpace(speed.Model)))
		if speed.Context > 0 {
			parts = append(parts, speedContext(speed.Context))
		}
		return strings.Join(append(parts, label), " · ")
	}
	bundle, model := strings.TrimSpace(emptyText(task.Bundle)), strings.TrimSpace(task.ModelName)
	if model != "" {
		return joinParts(appendNonEmpty(nil, model, bundle))
	}
	if eng := strings.TrimSpace(task.EngineName); eng != "" && bundle != "" {
		return eng + " · " + bundle
	}
	if bundle != "" {
		return bundle
	}
	if base := displayName(emptyText(task.RunPath)); base != "" && base != "." && base != "/" {
		return base
	}
	return label
}

func macOSBatteryWarning(raw json.RawMessage) bool {
	snap, err := parseDeviceSnapshot(raw)
	if err != nil || snap == nil {
		return false
	}
	hw := snap.object("hardware")
	plat, _ := hw["platform"].(string)
	online, ok := hw["ac_online"].(bool)
	return plat == "Darwin" && ok && !online
}

func failureView(title string, e *core.ApiError, next string) {
	balancedText(title).Style(style.FontWeight(style.Bold), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)))
	if e != nil {
		errorView(e)
	} else {
		compactNotice(design.StateDanger, tr("dashboard.failure.no_detail"))
	}
	if next != "" {
		prettyText(next).Style(style.TextColor(design.TokensOf().Color.FgSecondary))
	}
}

func localBackendLabel(family string) string {
	switch family {
	case "llama-cpp":
		return pick(runtime.GOOS == "darwin", l10n.TR("dashboard.exec.backend_llamacpp_metal"), "llama.cpp")
	case "mlx-lm":
		return l10n.TR("dashboard.exec.backend_mlx_metal")
	case "omlx":
		return l10n.TR("dashboard.exec.backend_omlx_metal")
	case "":
		return l10n.TR("core.registry.source.local_engine")
	default:
		return cmp.Or(engineFamilyTitle(family, ""), family)
	}
}

func (w *viewState) selectedModel() *core.ModelAsset {
	for i := range w.registry.Models {
		if w.registry.Models[i].Name == w.model {
			return &w.registry.Models[i]
		}
	}
	return nil
}

func localSummaryContextSize(w *viewState) int64 {
	if w == nil {
		return defaultBenchmarkContextSize
	}
	if reused, ok := w.reusableStandaloneService(w.model, w.engine); ok && reused.ContextSize > 0 {
		return reused.ContextSize
	}
	if m := w.selectedModel(); m != nil {
		return w.benchmarkDefaultContext(*m, true, defaultBenchmarkContextSize)
	}
	return w.benchmarkDefaultContext(core.ModelAsset{}, false, defaultBenchmarkContextSize)
}

func prismBackendLabel(w *viewState) string {
	if el, ok := w.checks.Engines[w.engine]; ok {
		if el.Mode == "cpu" {
			return "CPU"
		}
		if label, found := l10nLookupPrefix("", "common.accel.", el.Mode); found {
			return label
		}
		if el.Modes != nil && !el.Modes["metal"] {
			return "CPU"
		}
	}
	if snap, err := parseDeviceSnapshot(w.device.Snapshot); err == nil && snap != nil {
		hw := snap.object("hardware")
		plat, _ := hw["platform"].(string)
		if as, ok := hw["apple_silicon"].(bool); ok && !as {
			return "CPU"
		}
		if plat == "" || plat == "Darwin" {
			for _, item := range hw.object("gpu").list("devices") {
				if deviceItem(item).flag("metal_supported") {
					return l10n.TR("common.accel.metal")
				}
			}
		}
		if plat != "" && plat != "Darwin" {
			return "CPU"
		}
	}
	if el, ok := w.checks.Engines[w.engine]; ok && el.Modes != nil && el.Modes["metal"] {
		return l10n.TR("common.accel.metal")
	}
	return "CPU"
}

func launchSummaryLine(w *viewState) string {
	if w == nil || w.engine == "" || w.model == "" {
		return ""
	}
	thinking, backend := reasoningModeSummaryLabel(w.effectiveReasoningMode()), prismBackendLabel(w)
	if e := w.localEngine(); e != nil {
		backend = localBackendLabel(e.Family)
		if inferyard.SupportsRuntimeConfig(e.Family) {
			return l10n.TRf("dashboard.exec.summary_polystrata_thinking", "backend", backend, "thinking", thinking)
		}
	}
	return l10n.TRf("dashboard.exec.summary_local", "backend", backend, "context", localSummaryContextSize(w), "thinking", thinking)
}

// --- Local Engine Registration Wizard ---

type localEngineWizardState struct {
	family, executable, workingDir, dataDir string
	runtimeRoots                            []string
	candidateFamily, candidateExec          string
	detecting, detectedLoaded               bool
	detectError                             *core.ApiError
	candidates                              []inferyard.DetectedEngine
}

var localEngineFamilyOptions = []design.NativeSelectOption[string]{
	{Value: "strata", Label: "Strata"}, {Value: "polystrata", Label: "PolyStrata"},
	{Value: "llama-cpp", Label: "llama.cpp"}, {Value: "mlx-lm", Label: "mlx-lm"},
	{Value: "omlx", Label: "oMLX"}, {Value: "vllm", Label: "vLLM"},
}

type localEngineWizardStateKey struct{}

func (s *viewState) localEngineWizardView() {
	t := design.TokensOf()
	w := pageWindowState(localEngineWizardStateKey{}, func() localEngineWizardState { return localEngineWizardState{family: "llama-cpp"} })
	if w == nil {
		w = &localEngineWizardState{family: "llama-cpp"}
	}
	if s.wizardPresetFamily != "" {
		if hasSelectOption(localEngineFamilyOptions, s.wizardPresetFamily) {
			w.family = s.wizardPresetFamily
		}
		s.wizardPresetFamily = ""
	}
	w.family = cmp.Or(w.family, "llama-cpp")
	ui.Column().Key("local-engine-wizard").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Box().Style(style.Grow(1), style.MinWidth(220)).Children(func() { selectField(tr("engine.wizard.family_label"), "", &w.family, localEngineFamilyOptions) })
			secondaryActionButton(tr("engine.wizard.detect_button"), w.detecting).Disabled(s.busy || w.detecting).OnClick(func() { s.detectWizardEngines(w); s.notify() })
		})
		collapseReveal("wizard-detect-error", w.detectError != nil, t.Space.Rel.Atomic, func() { errorView(w.detectError) })
		collapseReveal("wizard-detect-empty", w.detectError == nil && w.detectedLoaded && len(w.candidates) == 0, t.Space.Rel.Atomic, func() { secondaryCaption(tr("engine.wizard.detect_empty")) })
		collapseReveal("wizard-detect-found", len(w.candidates) > 0, t.Space.Rel.Tight, func() {
			secondaryCaption(tr("engine.wizard.detect_found"))
			hWrapCenter(t.Space.Rel.Tight, func() {
				for _, cand := range w.candidates {
					cand := cand
					sel := w.family == cand.Family && strings.TrimSpace(w.executable) == cand.Executable
					pick(sel, primaryButton, outlineButton)(cand.Label).AccessSelected(sel).Disabled(s.busy).OnClick(func() { applyDetectedEngine(w, cand); s.notify() })
				}
			})
		})
		submit := func() {
			if !s.busy && wizardCanSubmit(w) {
				s.initAndRegisterWizardEngine(w)
				s.notify()
			}
		}
		execLbl, execDesc := wizardExecutableLabels(w.family)
		validatedPathField(s, execLbl, execDesc, s.browseError(browseExecutable.key, pathError(w.executable)), &w.executable, browseExecutable, submit)
		collapseReveal("wizard-polystrata-data-dir", inferyard.SupportsDataDir(w.family), t.Space.Rel.Atomic, func() {
			monoFieldWithSubmit(tr("engine.wizard.polystrata_data_dir"), tr("engine.wizard.polystrata_data_dir_desc"), "", pathError(w.dataDir), &w.dataDir, submit)
		})
		monoFieldWithSubmit(tr("engine.wizard.working_dir"), tr("engine.wizard.working_dir_desc"), "", pathError(w.workingDir), &w.workingDir, submit)
		hWrapCenter(t.Space.Rel.Tight, func() {
			secondaryActionButton(tr("engine.wizard.recheck"), s.actionBusy("install-recheck")).Disabled(s.busy).OnClick(func() { s.changeInstallation("recheck", ""); s.notify() })
			ui.Box().Style(style.Grow(1))
			busyHoldButton(design.ButtonPrimary, tr("engine.wizard.submit_visible"), s.actionBusy("install-init")).Label(tr("engine.wizard.submit_accessible")).Disabled(s.busy || !wizardCanSubmit(w)).OnClick(func() { s.initAndRegisterWizardEngine(w); s.notify() })
		}).Style(style.Width(style.Fill))
	})
}

func wizardExecutableLabels(family string) (string, string) {
	switch family {
	case "polystrata":
		return l10n.TR("engine.wizard.exec.polystrata_label"), l10n.TR("engine.wizard.exec.polystrata_desc")
	case "mlx-lm", "omlx", "vllm":
		return l10n.TR("engine.wizard.exec.venv_label"), l10n.TR("engine.wizard.exec.venv_desc")
	default:
		return l10n.TR("engine.wizard.exec.default_label"), l10n.TR("engine.wizard.exec.default_desc")
	}
}

func wizardCanSubmit(w *localEngineWizardState) bool {
	if exe := strings.TrimSpace(w.executable); exe == "" || pathError(exe) != "" {
		return false
	}
	if wd := strings.TrimSpace(w.workingDir); wd != "" && pathError(wd) != "" {
		return false
	}
	return !inferyard.SupportsDataDir(w.family) || strings.TrimSpace(w.dataDir) == "" || pathError(strings.TrimSpace(w.dataDir)) == ""
}

func applyDetectedEngine(w *localEngineWizardState, cand inferyard.DetectedEngine) {
	w.family, w.executable, w.workingDir = cand.Family, cand.Executable, cand.WorkingDirectory
	w.runtimeRoots, w.candidateFamily, w.candidateExec, w.dataDir = slices.Clone(cand.RuntimeRoots), cand.Family, cand.Executable, emptyText(cand.DataDir)
}

func (s *viewState) detectWizardEngines(w *localEngineWizardState) {
	if s.service == nil || w.detecting {
		return
	}
	w.detecting, w.detectError = true, nil
	ctx := pick(s.ctx != nil, s.ctx, context.Background())
	run := func() {
		res, err := s.service.DetectLocalEngines(ctx)
		if ctx.Err() == nil {
			s.runOnUI(func() {
				w.detecting, w.detectedLoaded, w.detectError, w.candidates = false, true, err, pick(err == nil, res.Candidates, nil)
			})
		}
	}
	if s.isHeadlessView() {
		run()
		return
	}
	go run()
}

func (s *viewState) initAndRegisterWizardEngine(w *localEngineWizardState) {
	if !wizardCanSubmit(w) || s.service == nil {
		return
	}
	req := core.InitLocalEngineRequest{Family: w.family, Executable: strings.TrimSpace(w.executable), WorkingDirectory: strings.TrimSpace(w.workingDir)}
	if inferyard.SupportsDataDir(w.family) {
		req.DataDir = strings.TrimSpace(w.dataDir)
	}
	if w.family == w.candidateFamily && strings.TrimSpace(w.executable) == w.candidateExec {
		req.RuntimeRoots = slices.Clone(w.runtimeRoots)
	}
	s.workAs("install-init", func() (string, *core.ApiError) {
		_, err := s.service.InitAndRegisterLocalEngine(s.ctx, req)
		return l10n.TR("engine.wizard.toast.registered"), err
	})
}
