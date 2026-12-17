package pages

import (
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func human(code string) string {
	if msg, ok := humanKnown(code); ok {
		return msg
	}
	return l10n.TRf("err.unknown_code", "code", code)
}

func humanKnown(code string) (string, bool) { return humanKnownFor("", code) }

func (s *viewState) guideWork(fn func() (string, *core.ApiError)) { s.guideWorkAs("", fn) }
func (s *viewState) guideWorkWithRefresh(mask refreshMask, fn func() (string, *core.ApiError)) {
	s.guideWorkAsWithRefresh("", mask, fn)
}

func (s *viewState) guideWorkAs(action string, fn func() (string, *core.ApiError)) {
	s.guideWorkAsWithRefresh(action, refreshAll, fn)
}

func (s *viewState) guideWorkAsWithRefresh(action string, mask refreshMask, fn func() (string, *core.ApiError)) {
	if s.busy {
		return
	}
	s.workAsWithRefresh(action, mask, func() (string, *core.ApiError) {
		message, e := fn()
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
		return message, nil
	})
}

func (s *viewState) feedback(c *ui.Context) {
	t := tokens(c)
	if s.failure != nil && s.failurePage != "" && s.failurePage != s.selected {
		s.failure, s.failurePage = nil, ""
		s.standalone.bannerRepairTarget = standaloneRepairTarget{}
	}
	showFailure := s.failure != nil && !s.stepOwnsError(s.failure)
	collapseReveal(c, "feedback-failure-banner", showFailure, t.Space.Rel.Atomic, func() {
		errorRecoveryBannerInReveal(c, s.failure, func() {
			if s.failure.Code == "workspace_artifact_unreadable" {
				s.cleanWorkspaceArtifactsButton(c)
			}
			s.mlxRepairErrorBannerAction(c, s.failure)
			outlineIconButton(c, remixicon.X, tr(c, "dashboard.feedback.close")).OnClick(func() {
				s.failure, s.failurePage = nil, ""
				s.standalone.bannerRepairTarget = standaloneRepairTarget{}
			})
		})
	})
	collapseReveal(c, "feedback-refresh-failure", s.showsRefreshFailure(), t.Space.Rel.Atomic, func() {
		errorRecoveryBannerInReveal(c, s.refreshFailure, func() {
			if refreshFailureCanCleanWorkspace(s.refreshFailure) {
				s.cleanWorkspaceArtifactsButton(c)
			}
			refreshIconButton(c, tr(c, "common.retry"), s.refreshing).OnClick(s.refreshAction)
			outlineIconButton(c, remixicon.X, tr(c, "dashboard.feedback.close")).OnClick(func() {
				s.refreshFailure = nil
			})
		})
	})
	s.environmentStrip(c)
}

func (s *viewState) showsRefreshFailure() bool {
	return s.failure == nil &&
		s.refreshFailure != nil &&
		!s.remoteView() &&
		canonicalPageID(s.selected) == "benchmarks" &&
		s.detailID == ""
}

func refreshFailureCanCleanWorkspace(e *core.ApiError) bool {
	return e != nil && (e.Code == "workspace_artifact_unreadable" || e.Code == "cli_blocked")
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
	key := s.engineFailureKey()
	return key != "" && key != s.engineFailureCleared
}

func (s *viewState) stepDiagnosis() (cause *core.ApiError, failed bool) {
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

func (s *viewState) stepFailed() bool                  { _, failed := s.stepDiagnosis(); return failed }
func (s *viewState) activeTaskFailure() *core.ApiError { cause, _ := s.stepDiagnosis(); return cause }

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
		if current := s.currentRoundTask(bundle); current != nil && current.TaskId != task.TaskId {
			return true
		}
	}
	created, err := time.Parse(time.RFC3339Nano, task.CreatedAt)
	if bundle == "" || err != nil {
		return false
	}
	for _, other := range s.tasks {
		if other.Kind != "context_speed" && emptyText(other.Bundle) == bundle {
			if stamp, err := time.Parse(time.RFC3339Nano, other.CreatedAt); err == nil && stamp.After(created) {
				return true
			}
		}
	}
	return false
}

type dashboardSnapshot struct {
	candidate        string
	candidateInvalid bool
	stale            bool
	unknown          bool
	startup          core.Startup
	failure          *core.ApiError
}

func (s *viewState) readDashboard(p *inferyard.WorkspaceProgress) dashboardSnapshot {
	var result dashboardSnapshot
	if p == nil {
		return result
	}
	for _, b := range p.Bundles {
		if b.Phase == "run_complete" {
			continue
		}
		result.candidate = emptyText(b.CandidatePath)
		if result.candidate == "" && b.BoundPath != nil {
			result.candidate = filepath.Join(*b.BoundPath, "config.toml")
		}
		if result.candidate == "" {
			break
		}
		result.startup, result.failure = s.service.StartupCached(result.candidate)
		if result.failure != nil {
			result.candidateInvalid = true
		}
		if b.BoundPath != nil && result.failure == nil {
			alive, e := s.service.BindingAlive(*b.BoundPath)
			result.stale, result.unknown, result.failure = !alive && e == nil, e != nil, e
		}
		break
	}
	return result
}

func (s *viewState) ensureManualProcesses() {
	if s.service == nil || s.processesLoading || (!s.processesLoadedAt.IsZero() && time.Since(s.processesLoadedAt) < 3*time.Second) {
		return
	}
	if s.win == nil && s.updateWindow == nil {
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
		host, port := "", ""
		for i := 0; i+1 < len(v.startup.Args); i++ {
			switch v.startup.Args[i] {
			case "--host":
				host = v.startup.Args[i+1]
			case "--port":
				port = v.startup.Args[i+1]
			}
		}
		if host != "" && port != "" {
			s.bindEndpoint = "http://" + net.JoinHostPort(host, port)
		}
	}
	s.startup, s.bindingStale = v.startup, v.stale
	s.candidateInvalid = v.candidateInvalid
}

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

func eventTaskState(data json.RawMessage) (string, bool) {
	var payload struct {
		Task struct {
			State string `json:"state"`
		} `json:"task"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return "", false
	}
	return payload.Task.State, true
}

var staticEventRefreshMasks = map[string]refreshMask{
	"update.state":                refreshNone,
	"env.state":                   refreshNone,
	"device.memory":               refreshNone,
	"services.memory":             refreshNone,
	"engine.updates":              refreshNone,
	"run.progress":                refreshNone,
	"run.resources":               refreshNone,
	"download.progress":           refreshNone,
	"engine.check":                refreshNone,
	"chat.updated":                refreshNone,
	"cli_link.updated":            refreshNone,
	"settings.updated":            refreshCore,
	"services.state":              refreshCore,
	"gateway.state":               refreshCore,
	"engine.state":                refreshCore,
	"service.exited":              refreshCore,
	"service.exit_notice_cleared": refreshCore,
	"device.updated":              refreshCore | refreshRegistry | refreshEngineVfy,
	"assets.updated":              refreshCore | refreshRegistry | refreshEngineVfy,
	"report.created":              refreshCore | refreshReports | refreshProgress,
	"sweep.updated":               refreshCore | refreshHistory | refreshReports,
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
	for _, event := range events {
		m, all := refreshMaskForEvent(event)
		if all {
			return refreshAll
		}
		mask |= m
	}
	return mask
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

func reasoningModeSummaryLabelFor(c *ui.Context, mode string) string {
	return tr(c, pick(core.NormalizeReasoningMode(mode) == core.ReasoningModeOn, "dashboard.exec.thinking_on", "dashboard.exec.thinking_none"))
}

func reasoningModeSummaryLabel(mode string) string { return reasoningModeSummaryLabelFor(nil, mode) }

func taskThinkingBadge(c *ui.Context, task core.RunTask) (string, stateKind, bool) {
	if strings.TrimSpace(task.ReasoningMode) == "" {
		return "", stateNeutral, false
	}
	mode := core.NormalizeReasoningMode(task.ReasoningMode)
	kind := pick(mode == core.ReasoningModeOn, stateInfo, stateNeutral)
	return trf(c, "dashboard.exec.thinking_badge", "state", reasoningModeSummaryLabelFor(c, mode)), kind, true
}

func (s *viewState) benchmarkReasoningView(c *ui.Context) {
	collapseReveal(c, "benchmark-reasoning-mode", s.engine != "", tokens(c).Space.Rel.Atomic, func() {
		s.reasoningModeView(c)
	})
}

func (s *viewState) reasoningModeView(c *ui.Context) {
	prev := s.effectiveReasoningMode()
	enabled := prev == core.ReasoningModeOn
	labeledCheckboxRow(c, tr(c, "dashboard.candidate.reasoning_mode_switch"), tr(c, "dashboard.candidate.reasoning_mode_hint"), &enabled)
	if next := pick(enabled, core.ReasoningModeOn, core.ReasoningModeOff); next != prev {
		s.reasoningMode = next
	}
}

func (s *viewState) reasoningModeSettingRow(c *ui.Context) {
	prev := reasoningModeFromSettings(s.settings)
	enabled := prev == core.ReasoningModeOn
	labeledSwitchRow(c, tr(c, "dashboard.candidate.reasoning_mode"), tr(c, "dashboard.candidate.reasoning_mode_hint"), tr(c, "dashboard.candidate.reasoning_mode_switch"), &enabled)
	if next := pick(enabled, core.ReasoningModeOn, core.ReasoningModeOff); next != prev {
		s.changeReasoningMode(next)
	}
}

func (s *viewState) changeReasoningMode(mode string) {
	prev, next := s.effectiveReasoningMode(), core.NormalizeReasoningMode(mode)
	if next == prev {
		return
	}
	applyMode := func(settingsVal, effectiveVal string) {
		s.reasoningMode = effectiveVal
		s.settings.Settings.ReasoningMode = settingsVal
		s.settings.Effective.ReasoningMode = effectiveVal
	}
	applyMode(next, next)
	s.reasoningModePersist.persist(s, settingPersistSpec[string]{
		key: "reasoning_mode", value: next, fallback: prev,
		apply: func(resp core.SettingsResponse) {
			applyMode(resp.Settings.ReasoningMode, reasoningModeFromSettings(resp))
			s.bumpSettingsEpoch()
		},
		rollback: func(lastSaved *core.SettingsResponse, fallback string) {
			confirmed := fallback
			if lastSaved != nil {
				confirmed = reasoningModeFromSettings(*lastSaved)
			}
			applyMode(confirmed, confirmed)
			s.bumpSettingsEpoch()
		},
	})
}
