package pages

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) onAnyPage(pages ...string) bool {
	return slices.Contains(pages, canonicalPageID(s.selected))
}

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

func (s *viewState) syncPostEventCaches(syncRuns, syncDownloads, syncChecks, syncChat bool, chatDeltaSessionID string) {
	if syncRuns {
		s.syncLiveRunState()
	}
	if s.service == nil {
		return
	}
	if syncChat {
		appliedDelta := false
		if chatDeltaSessionID != "" {
			if sess, streamSess, streamMsg, seq, ok := s.service.ChatSessionSnapshot(chatDeltaSessionID); ok {
				appliedDelta = s.applyChatSessionDelta(sess, streamSess, streamMsg, seq)
			}
		}
		if !appliedDelta {
			s.applyChatSnapshot(s.service.ChatSnapshot())
		}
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
	chatDeltaOnly := true
	chatDeltaSessionID := ""
	for _, event := range events {
		switch event.Type {
		case "chat.updated":
			syncChat = true
			if chatDeltaOnly {
				p, ok := decodeEventData[struct {
					SessionID string `json:"session_id"`
					Delta     bool   `json:"delta"`
				}](event.Data)
				if !ok || !p.Delta || strings.TrimSpace(p.SessionID) == "" || (chatDeltaSessionID != "" && chatDeltaSessionID != p.SessionID) {
					chatDeltaOnly = false
					chatDeltaSessionID = ""
				} else {
					chatDeltaSessionID = p.SessionID
				}
			}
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
	s.syncPostEventCaches(syncRuns, syncDownloads, syncChecks, syncChat, chatDeltaSessionID)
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

func (s *viewState) syncLocalNodeDeviceSnapshot() {
	for i := range s.nodes.snapshots {
		if s.nodes.snapshots[i].Record.NodeID == core.LocalNodeID {
			s.nodes.snapshots[i].DeviceSnapshot = s.device
			s.nodes.snapshots[i].Refreshing = s.device.Refreshing || s.nodes.snapshots[i].AssetsSnapshot.AssetsRefreshing
			return
		}
	}
}

func (s *viewState) ingestCoreEvent(event core.Event) {
	switch event.Type {
	case "device.updated":
		if p, ok := decodeEventData[struct {
			Snapshot   json.RawMessage `json:"snapshot"`
			CapturedAt *string         `json:"captured_at"`
			Error      *core.ApiError  `json:"error"`
		}](event.Data); ok {
			s.device.Refreshing = false
			if p.Error == nil && len(p.Snapshot) > 0 {
				s.device.Snapshot = p.Snapshot
				s.device.CapturedAt = p.CapturedAt
				s.device.HostMemoryCapturedAt = nil
			}
			s.device.LastError = p.Error
			s.syncLocalNodeDeviceSnapshot()
			s.memorySummary = s.memorySummaryForPool(s.localHardwareMemoryBudget(false))
		}
	case "device.memory":
		if p, ok := decodeEventData[struct {
			Snapshot             json.RawMessage `json:"snapshot"`
			HostMemoryCapturedAt *string         `json:"host_memory_captured_at"`
		}](event.Data); ok && len(p.Snapshot) > 0 {
			s.device.Snapshot = p.Snapshot
			s.device.HostMemoryCapturedAt = p.HostMemoryCapturedAt
			s.syncLocalNodeDeviceSnapshot()
			s.memorySummary = s.memorySummaryForPool(s.localHardwareMemoryBudget(false))
		}
	case "services.state", "services.memory":
		if p, ok := decodeEventData[struct {
			Services []core.EngineState `json:"services"`
		}](event.Data); ok {
			s.applyServicesStateEvent(p.Services, event.ID)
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
			Source string `json:"source"`
			Report struct {
				ReportId string `json:"report_id"`
			} `json:"report"`
		}](event.Data)
		if !ok {
			return
		}
		if p.Source == core.ReportEventSourceSweep || p.Source == core.ReportEventSourceManual {
			return
		}
		reportID := strings.TrimSpace(p.Report.ReportId)
		if s.onAnyPage("reports", "benchmarks") {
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
				TaskId     string         `json:"task_id"`
				Kind       string         `json:"kind"`
				State      string         `json:"state"`
				Bundle     *string        `json:"bundle"`
				SweepID    string         `json:"sweep_id"`
				AutoReport bool           `json:"auto_report"`
				Exit       *core.RunExit  `json:"exit"`
				Error      *core.ApiError `json:"error"`
			} `json:"task"`
		}](event.Data)
		if !ok || !terminal(p.Task.State) {
			return
		}
		task := p.Task
		if strings.TrimSpace(task.SweepID) != "" || task.State == "cancelled" {
			return
		}
		cleanDone := runTaskCompletedCleanly(task.Error, task.Exit)
		if task.State == "done" && task.AutoReport && cleanDone {
			return
		}
		if s.onAnyPage("benchmarks") {
			return
		}
		name := l10n.TR("desktop.notif.run.name_default")
		if task.Kind == "context_speed" {
			name = l10n.TR("common.context_speed")
		} else if b := strings.TrimSpace(emptyText(task.Bundle)); b != "" {
			name = l10n.TRf("desktop.notif.run.name_bundle", "bundle", *task.Bundle)
		}
		switch task.State {
		case "done":
			if !cleanDone {
				s.pushActionNotification("run:"+task.TaskId+":incomplete", l10n.TRf("desktop.notif.run.failed.title", "name", name), l10n.TR("notif.run.failed.body"), stateDanger, true, l10n.TR("notif.action.troubleshoot"), func() {
					s.navigateTo("benchmarks", "")
					if task.Kind != "context_speed" {
						s.selectTask(task.TaskId)
					}
				})
				return
			}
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
		}
	case "sweep.updated":
		p, ok := decodeEventData[struct {
			ID    string `json:"id"`
			State string `json:"state"`
			Label string `json:"label"`
		}](event.Data)
		if !ok || strings.TrimSpace(p.ID) == "" {
			return
		}
		sweepID, label := strings.TrimSpace(p.ID), strings.TrimSpace(p.Label)
		switch p.State {
		case core.SweepStateRunning, core.SweepStateCompleted, core.SweepStateCancelled:
			s.dismissNotificationByKey("sweep:" + sweepID + ":interrupted")
		}
		if s.onAnyPage("benchmarks") {
			return
		}
		switch p.State {
		case core.SweepStateCompleted:
			body := pick(label != "", l10n.TRf("notif.sweep.done.body_label", "label", label), l10n.TR("notif.sweep.done.body"))
			s.pushActionNotification("sweep:"+sweepID+":done", l10n.TR("desktop.notif.sweep.done.title"), body, stateSuccess, false, l10n.TR("notif.action.view_details"), func() {
				s.navigateTo("benchmarks", "")
				s.openSweep(sweepID)
			})
		case core.SweepStateInterrupted:
			body := pick(label != "", l10n.TRf("notif.sweep.interrupted.body_label", "label", label), l10n.TR("notif.sweep.interrupted.body"))
			s.pushActionNotification("sweep:"+sweepID+":interrupted", l10n.TR("desktop.notif.sweep.interrupted.title"), body, stateWarning, true, l10n.TR("notif.action.troubleshoot"), func() {
				s.navigateTo("benchmarks", "")
				s.openSweep(sweepID)
			})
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
				ServiceID string `json:"service_id"`
				SweepID   string `json:"sweep_id"`
				State     string `json:"state"`
				Origin    string `json:"origin"`
			} `json:"engine"`
		}](event.Data)
		if !ok {
			return
		}
		svcKey := cmp.Or(strings.TrimSpace(p.Engine.ServiceID), "default")
		failedKey, orphanKey := "engine:failed:"+svcKey, "engine:orphaned:"+svcKey
		switch p.Engine.State {
		case "running":
			if s.engineStartToastID != "" {
				s.resolveProgressToast(s.engineStartToastID, l10n.TR("common.engine_ready"), "", nil)
				s.engineStartToastID = ""
			}
			s.dismissNotificationByKey(failedKey)
			s.dismissNotificationByKey(orphanKey)
		case "stopped":
			if s.engineStartToastID != "" {
				s.enqueueToast(toastSpec{ID: s.engineStartToastID, CloseOnly: true})
				s.engineStartToastID = ""
			}
			s.dismissNotificationByKey(orphanKey)
		case "failed":
			hadStartToast := s.engineStartToastID != ""
			if hadStartToast {
				s.failProgressToast(s.engineStartToastID, l10n.TR("engine.toast.start_failed"))
				s.engineStartToastID = ""
			}
			if hadStartToast || strings.TrimSpace(p.Engine.SweepID) != "" || s.onAnyPage("services") {
				return
			}
			toModels := p.Engine.Origin == core.EngineOriginStandalone && s.engineState.State != "failed" && len(s.exitedNotices) == 0 && len(s.standalone.lastErrors) > 0
			s.pushNavNotification(failedKey, l10n.TR("desktop.notif.engine.failed.title"), l10n.TR("notif.engine.failed.body"), stateDanger, true,
				l10n.TR(pick(toModels, "common.action.open_models", "sidebar.status.open_services")), pick(toModels, "models", "services"))
		case "orphaned":
			if s.onAnyPage("services") {
				return
			}
			s.pushNavNotification(orphanKey, l10n.TR("desktop.notif.engine.orphaned.title"), l10n.TR("notif.engine.orphaned.body"), stateWarning, true, l10n.TR("notif.action.resolve"), "services")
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
		if !ok || p.Engine == "" {
			return
		}
		nc := s.notifications()
		if nc.notifiedIneligible == nil {
			nc.notifiedIneligible = map[string]string{}
		}
		if p.Eligibility.State == core.EngineCheckEligible {
			delete(nc.notifiedIneligible, p.Engine)
			s.dismissNotificationByKey("engine-check:" + p.Engine)
			return
		}
		if p.Engine != s.engine || p.Eligibility.State != core.EngineCheckIneligible {
			return
		}
		reasonKey := cmp.Or(strings.TrimSpace(p.Eligibility.Reason), "ineligible")
		if nc.notifiedIneligible[p.Engine] == reasonKey {
			return
		}
		nc.notifiedIneligible[p.Engine] = reasonKey
		if s.onAnyPage("engines") {
			return
		}
		s.pushNavNotification("engine-check:"+p.Engine, l10n.TR("notif.engine_check.ineligible.title"), l10n.TRf("notif.engine_check.ineligible.body", "engine", p.Engine, "reason", human(p.Eligibility.Reason)), stateWarning, true, l10n.TR("notif.action.view_engines"), "engines")
	}
}

func (s *viewState) ingestDownloadStateEvent(task core.DownloadTask) {
	if task.State != "done" && task.State != "failed" {
		return
	}
	failed := task.State == "failed"
	isEngine := core.IsEngineDownloadKind(task.Kind)
	if (isEngine && s.onAnyPage("engines")) || (!isEngine && s.onAnyPage("models")) || (!failed && s.onAnyPage("overview")) {
		return
	}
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
