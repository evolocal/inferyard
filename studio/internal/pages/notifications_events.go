package pages

import (
	"cmp"
	"encoding/json"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func decodeEventData[T any](raw json.RawMessage) (T, bool) {
	var v T
	return v, json.Unmarshal(raw, &v) == nil
}

func (s *viewState) pushActionNotification(key, title, body string, kind stateKind, needsDecision bool, actionLabel string, onClick func()) {
	n := studioNotification{Key: key, Title: title, Body: body, Kind: kind, NeedsDecision: needsDecision}
	if actionLabel != "" && onClick != nil {
		n.Primary = &notificationAction{Label: actionLabel, OnClick: onClick}
	}
	s.pushNotification(n)
}

func (s *viewState) pushNavNotification(key, title, body string, kind stateKind, needsDecision bool, actionLabel, page string) {
	s.pushActionNotification(key, title, body, kind, needsDecision, actionLabel, func() { s.navigateTo(page, "") })
}

func (s *viewState) syncPostEventCaches(syncRuns, syncDownloads, syncChecks, syncChat bool) {
	if syncRuns {
		s.syncLiveRunState()
	}
	if s.service == nil {
		return
	}
	if syncChat {
		s.applyChatSnapshot(s.service.ChatSnapshot())
	}
	if syncDownloads {
		s.downloads = s.service.Downloads()
	}
	if syncRuns || syncDownloads {
		s.updateState.Workloads = s.service.ActiveUpdateWorkloads()
	}
	if syncChecks {
		s.checks = s.service.EngineChecks()
	}
}

func (s *viewState) ingestCoreEvents(events []core.Event) {
	syncRuns, syncDownloads, syncChecks, syncChat := false, false, false, false
	for _, event := range events {
		switch event.Type {
		case "chat.updated":
			syncChat = true
			continue
		case "run.progress", "run.resources", "run.state":
			syncRuns = true
		case "download.progress", "download.state":
			syncDownloads = true
		case "engine.check":
			syncChecks = true
		}
		s.ingestCoreEvent(event)
	}
	s.syncPostEventCaches(syncRuns, syncDownloads, syncChecks, syncChat)
}

func (s *viewState) syncLiveRunState() {
	if s.service == nil {
		return
	}
	tasks := s.service.RunTasks()
	s.tasks = tasks
	s.syncLiveSpeedCurrent(tasks)
	prevID := ""
	if s.activeRunDetail != nil {
		prevID = s.activeRunDetail.Task.TaskId
	}
	if active := activeRunTask(tasks); active != nil {
		if d, e := s.service.RunDetail(active.TaskId); e == nil {
			s.runProgress, s.activeRunDetail = d.Progress, &d
			if d.Task.TaskId != prevID && s.detailID == "" {
				s.resetDetailViewState()
				s.viewedDetailTaskID = d.Task.TaskId
			}
			if s.detailID == active.TaskId {
				s.detail, s.detailError = &d, nil
				return
			}
		}
	} else {
		s.runProgress, s.activeRunDetail = nil, nil
		if prevID != "" && s.detailID == "" {
			s.resetDetailViewState()
			s.viewedDetailTaskID = ""
		}
	}
	if s.detailID != "" {
		if d, e := s.service.RunDetail(s.detailID); e == nil {
			s.detail, s.detailError = &d, nil
		} else {
			s.detailError = e
		}
	}
}

func (s *viewState) ingestCoreEvent(event core.Event) {
	switch event.Type {
	case "device.memory":
		if p, ok := decodeEventData[struct {
			Snapshot             json.RawMessage `json:"snapshot"`
			HostMemoryCapturedAt *string         `json:"host_memory_captured_at"`
		}](event.Data); ok && len(p.Snapshot) > 0 {
			s.device.Snapshot = p.Snapshot
			s.device.HostMemoryCapturedAt = p.HostMemoryCapturedAt
			s.memorySummary = s.memorySummaryForPool(s.localHardwareMemoryBudget(false))
		}
	case "services.state", "services.memory":
		if p, ok := decodeEventData[struct {
			Services []core.EngineState `json:"services"`
		}](event.Data); ok {
			s.applyServicesStateEvent(p.Services)
		}
	case "service.exited":
		if p, ok := decodeEventData[struct {
			Notice *core.ServiceExitNotice `json:"notice"`
		}](event.Data); ok && p.Notice != nil {
			s.appendExitedNotice(*p.Notice)
		}
	case "service.exit_notice_cleared":
		if p, ok := decodeEventData[struct {
			ID string `json:"id"`
		}](event.Data); ok && strings.TrimSpace(p.ID) != "" {
			s.removeExitedNotice(strings.TrimSpace(p.ID))
		} else {
			s.syncExitedNotices(nil)
		}
	case "report.created":
		p, ok := decodeEventData[struct {
			Report struct {
				ReportId string `json:"report_id"`
			} `json:"report"`
		}](event.Data)
		if !ok {
			return
		}
		reportID := strings.TrimSpace(p.Report.ReportId)
		if reportID != "" && s.lastManualReportID == reportID {
			s.lastManualReportID = ""
			return
		}
		body := pick(reportID != "", l10n.TRf("notif.report_created.body_id", "id", reportID), l10n.TR("notif.report_created.body"))
		s.pushActionNotification("report:"+reportID, l10n.TR("common.report_ready"), body, stateSuccess, false, l10n.TR("common.action.view_report"), func() {
			if reportID != "" {
				s.openReport(reportID)
			} else {
				s.navigateTo("reports", "")
			}
		})
	case "run.state":
		p, ok := decodeEventData[struct {
			Task struct {
				TaskId string  `json:"task_id"`
				Kind   string  `json:"kind"`
				State  string  `json:"state"`
				Bundle *string `json:"bundle"`
			} `json:"task"`
		}](event.Data)
		if !ok || !terminal(p.Task.State) {
			return
		}
		task := p.Task
		name := l10n.TR("desktop.notif.run.name_default")
		if task.Kind == "context_speed" {
			name = l10n.TR("common.context_speed")
		} else if b := strings.TrimSpace(emptyText(task.Bundle)); b != "" {
			name = l10n.TRf("desktop.notif.run.name_bundle", "bundle", *task.Bundle)
		}
		switch task.State {
		case "done":
			s.pushActionNotification("run:"+task.TaskId+":done", l10n.TRf("desktop.notif.run.done.title", "name", name), l10n.TR("notif.run.done.body"), stateSuccess, false, l10n.TR("notif.action.view_details"), func() {
				if task.Kind == "context_speed" {
					s.openSpeed(task.TaskId)
				} else {
					s.navigateTo("benchmarks", "")
					s.selectTask(task.TaskId)
				}
			})
		case "failed":
			s.pushActionNotification("run:"+task.TaskId+":failed", l10n.TRf("desktop.notif.run.failed.title", "name", name), l10n.TR("notif.run.failed.body"), stateDanger, true, l10n.TR("notif.action.troubleshoot"), func() {
				s.navigateTo("benchmarks", "")
				if task.Kind != "context_speed" {
					s.selectTask(task.TaskId)
				}
			})
		case "cancelled":
			s.pushActionNotification("run:"+task.TaskId+":cancelled", l10n.TRf("desktop.notif.run.cancelled.title", "name", name), l10n.TR("notif.run.cancelled.body"), stateInfo, false, "", nil)
		}
	case "download.state":
		if p, ok := decodeEventData[struct {
			Task core.DownloadTask `json:"task"`
		}](event.Data); ok {
			s.ingestDownloadStateEvent(p.Task)
		}
	case "engine.state":
		p, ok := decodeEventData[struct {
			Engine struct {
				State  string `json:"state"`
				Origin string `json:"origin"`
			} `json:"engine"`
		}](event.Data)
		if !ok {
			return
		}
		switch p.Engine.State {
		case "running":
			if s.engineStartToastID != "" {
				s.resolveProgressToast(s.engineStartToastID, l10n.TR("common.engine_ready"), "", nil)
				s.engineStartToastID = ""
			}
		case "failed":
			if s.engineStartToastID != "" {
				s.failProgressToast(s.engineStartToastID, l10n.TR("engine.toast.start_failed"))
				s.engineStartToastID = ""
			}
			toModels := p.Engine.Origin == core.EngineOriginStandalone && s.engineState.State != "failed" && len(s.exitedNotices) == 0 && len(s.standalone.lastErrors) > 0
			s.pushNavNotification("engine:failed", l10n.TR("desktop.notif.engine.failed.title"), l10n.TR("notif.engine.failed.body"), stateDanger, true,
				l10n.TR(pick(toModels, "common.action.open_models", "sidebar.status.open_services")), pick(toModels, "models", "services"))
		case "orphaned":
			s.pushNavNotification("engine:orphaned", l10n.TR("desktop.notif.engine.orphaned.title"), l10n.TR("notif.engine.orphaned.body"), stateWarning, true, l10n.TR("notif.action.resolve"), "services")
		}
	case "update.state":
		if p, ok := decodeEventData[struct {
			Update core.UpdateState `json:"update"`
		}](event.Data); ok {
			s.applyUpdateState(p.Update)
		}
	case "env.state":
		if p, ok := decodeEventData[struct {
			Environment core.EnvironmentState `json:"environment"`
		}](event.Data); ok {
			s.applyEnvironmentState(p.Environment)
		}
	case "engine.updates":
		if p, ok := decodeEventData[struct {
			Status core.EngineUpdatesStatus `json:"status"`
			Manual bool                     `json:"manual"`
		}](event.Data); ok {
			s.applyEngineUpdatesStatus(p.Status, p.Manual)
		}
	case "engine.check":
		p, ok := decodeEventData[struct {
			Engine      string                 `json:"engine"`
			Eligibility core.EngineEligibility `json:"eligibility"`
		}](event.Data)
		if ok && p.Engine != "" && p.Engine == s.engine && p.Eligibility.State == core.EngineCheckIneligible {
			s.pushNavNotification("engine-check:"+p.Engine, l10n.TR("notif.engine_check.ineligible.title"), l10n.TRf("notif.engine_check.ineligible.body", "engine", p.Engine, "reason", human(p.Eligibility.Reason)), stateWarning, true, l10n.TR("notif.action.view_engines"), "engines")
		}
	}
}

func (s *viewState) ingestDownloadStateEvent(task core.DownloadTask) {
	if task.State != "done" && task.State != "failed" {
		return
	}
	failed := task.State == "failed"
	kind, key := pick(failed, stateDanger, stateSuccess), "dl:"+task.TaskId+":"+task.State
	switch task.Kind {
	case "engine_update":
		target := cmp.Or(strings.TrimSpace(task.DisplayName), strings.TrimSpace(task.OutName))
		titleKey := pick(failed, "notif.engine_update.failed.title", "notif.engine_update.done.title")
		bodyKey := pick(failed, "notif.engine_update.failed.body", "notif.engine_update.done.body")
		s.pushNavNotification(key, l10n.TR(titleKey), l10n.TRf(bodyKey, "target", target), kind, failed, l10n.TR("notif.action.view_engines"), "engines")
	case "polystrata":
		label := cmp.Or(strings.TrimSpace(task.DisplayName), "PolyStrata")
		if failed {
			s.pushNavNotification(key, l10n.TR("desktop.notif.download.polystrata.failed.title"), l10n.TRf("notif.download.polystrata.failed.body", "label", label), kind, true, l10n.TR("notif.action.view_and_retry"), "engines")
		} else {
			s.pushActionNotification(key, l10n.TR("desktop.notif.download.polystrata.done.title"), l10n.TRf("notif.download.polystrata.done.body", "label", label), kind, false, l10n.TR("notif.action.go_benchmark"), func() { s.startBenchmarkFromPolystrataTask(task) })
		}
	default:
		isEngine := isEngineDownloadKind(task.Kind) || task.Kind == "engine_install"
		kindLabel, targetPage := l10n.TR(pick(isEngine, "common.engine", "common.model")), pick(isEngine, "engines", "models")
		target := kindLabel
		if strings.TrimSpace(task.OutName) != "" {
			target = l10n.TRf("desktop.notif.download.target", "kind", kindLabel, "name", task.OutName)
		}
		titleKey := pick(failed, "desktop.notif.download.failed.title", "desktop.notif.download.done.title")
		bodyKey := pick(failed, "notif.download.failed.body", "notif.download.done.body")
		actKey := pick(failed, "notif.action.view_and_retry", pick(isEngine, "notif.action.view_engines", "common.action.open_models"))
		s.pushNavNotification(key, l10n.TRf(titleKey, "kind", kindLabel), l10n.TRf(bodyKey, "target", target), kind, failed, l10n.TR(actKey), targetPage)
	}
}
