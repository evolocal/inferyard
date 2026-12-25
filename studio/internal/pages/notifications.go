package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	maxVisibleScreenNotifications       = 2
	defaultNotificationScreenDuration   = 4500 * time.Millisecond
	attentionNotificationScreenDuration = 6500 * time.Millisecond
	pausedNotificationMinRemaining      = 500 * time.Millisecond
)

var toastResizeEase = ui.CubicBezier(0.32, 0.72, 0, 1)

// --- Notification center state & lifecycle ---

func notificationIsAttention(kind design.StateKind, needsDecision bool) bool {
	return needsDecision || kind == design.StateDanger || kind == design.StateWarning
}

type notificationAction struct {
	Label   string
	OnClick func()
}
type studioNotification struct {
	ID, Key, Title, Body                                     string
	Kind                                                     design.StateKind
	CreatedAt, screenLastTick                                time.Time
	AutoDismissAfter, screenElapsed                          time.Duration
	NeedsDecision, VisibleOnScreen, Handled, Read, Announced bool
	Secondary, Primary                                       *notificationAction
}

func (n *studioNotification) screenDuration() time.Duration {
	return cmp.Or(n.AutoDismissAfter, pick(notificationIsAttention(n.Kind, n.NeedsDecision), attentionNotificationScreenDuration, defaultNotificationScreenDuration))
}

type notificationCenter struct {
	items                                                                              []*studioNotification
	nextID                                                                             uint64
	tappedExpanded, hoverExpanded, hoverSuppressed, engagedInExpanded, wasStackHovered bool
	wasStackFocused, screenPaused, bellOpen                                            bool
	hoverEnteredAt, focusEnteredAt, graceStartedAt                                     time.Time
	lastWindowTitle                                                                    string
	notifiedIneligible                                                                 map[string]string
}

func (nc *notificationCenter) collapseStack() {
	nc.tappedExpanded, nc.hoverExpanded, nc.engagedInExpanded, nc.graceStartedAt = false, false, false, time.Time{}
}
func (nc *notificationCenter) resetStackExpansion() {
	nc.collapseStack()
	nc.hoverSuppressed, nc.wasStackHovered, nc.wasStackFocused, nc.hoverEnteredAt, nc.focusEnteredAt = false, false, false, time.Time{}, time.Time{}
}
func (s *viewState) notifications() *notificationCenter {
	emitIf(s.notifs == nil, func() { s.notifs = &notificationCenter{} })
	return s.notifs
}
func (s *viewState) effectiveNotificationMode() string {
	return core.NormalizeNotificationMode(s.notificationMode)
}
func (s *viewState) osNotificationMode() string {
	if s.service != nil {
		return s.service.NotificationMode()
	}
	return s.effectiveNotificationMode()
}
func (s *viewState) pushNotification(n studioNotification) {
	if mode := s.effectiveNotificationMode(); mode == core.NotificationModeMuted || (mode == core.NotificationModeErrors && !notificationIsAttention(n.Kind, n.NeedsDecision)) {
		return
	}
	nc := s.notifications()
	emitIf(n.CreatedAt.IsZero(), func() { n.CreatedAt = time.Now() })
	if n.Key != "" {
		for _, ex := range nc.items {
			if ex.Key == n.Key && !ex.Handled {
				same := ex.Title == n.Title && ex.Body == n.Body && ex.Kind == n.Kind
				ex.Title, ex.Body, ex.Kind, ex.CreatedAt, ex.AutoDismissAfter, ex.NeedsDecision, ex.Primary, ex.Secondary = n.Title, n.Body, n.Kind, n.CreatedAt, n.AutoDismissAfter, n.NeedsDecision, n.Primary, n.Secondary
				emitIf(!same || ex.VisibleOnScreen, func() {
					ex.VisibleOnScreen, ex.Read, ex.Announced, ex.screenElapsed, ex.screenLastTick = true, false, false, 0, time.Time{}
				})
				s.syncWindowTitle()
				return
			}
		}
	}
	nc.nextID++
	n.ID, n.VisibleOnScreen, n.screenElapsed, n.screenLastTick = cmp.Or(n.ID, fmt.Sprintf("notif-%d", nc.nextID)), true, 0, time.Time{}
	nc.items = append([]*studioNotification{&n}, nc.items...)
	emitIf(len(nc.items) > 40, func() { nc.items = nc.items[:40] })
	s.syncWindowTitle()
}
func markNotificationDone(item *studioNotification) {
	item.VisibleOnScreen, item.screenLastTick, item.Read, item.Handled = false, time.Time{}, true, true
}
func (s *viewState) dismissNotificationByKey(key string) {
	if key == "" {
		return
	}
	changed := false
	for _, it := range s.notifications().items {
		emitIf(it.Key == key && !it.Handled, func() { markNotificationDone(it); changed = true })
	}
	emitIf(changed, s.syncWindowTitle)
}
func (s *viewState) dismissNotification(id string) {
	if idx := slices.IndexFunc(s.notifications().items, func(it *studioNotification) bool { return it.ID == id }); idx >= 0 {
		markNotificationDone(s.notifications().items[idx])
	}
	s.syncWindowTitle()
}
func (nc *notificationCenter) hideScreenItems() {
	for _, it := range nc.items {
		it.VisibleOnScreen, it.screenLastTick = false, time.Time{}
	}
	nc.resetStackExpansion()
	nc.screenPaused = false
}
func (s *viewState) clearNotifications(screenOnly bool) {
	nc := s.notifications()
	for _, it := range nc.items {
		emitIf(!screenOnly || it.VisibleOnScreen, func() { markNotificationDone(it) })
	}
	nc.resetStackExpansion()
	nc.screenPaused = false
	s.syncWindowTitle()
}
func (s *viewState) markAllNotificationsRead() { s.clearNotifications(false) }
func expireScreenNotification(it *studioNotification) {
	it.VisibleOnScreen, it.screenLastTick = false, time.Time{}
	emitIf(!notificationIsAttention(it.Kind, it.NeedsDecision), func() { it.Read = true })
}
func (nc *notificationCenter) advanceScreenTimers(now time.Time, maxVisible int, paused bool) (nextWake time.Duration) {
	maxVisible = pick(maxVisible > 0, maxVisible, maxVisibleScreenNotifications)
	screen := nc.screenItems()
	if len(screen) == 0 {
		nc.resetStackExpansion()
		nc.screenPaused = false
		return 0
	}
	tick := func(it *studioNotification) {
		emitIf(!it.screenLastTick.IsZero() && now.Sub(it.screenLastTick) > 0, func() { it.screenElapsed += now.Sub(it.screenLastTick) })
	}
	vis, hidden := screen, []*studioNotification(nil)
	emitIf(len(vis) > maxVisible, func() { hidden, vis = vis[maxVisible:], vis[:maxVisible] })
	for _, it := range hidden {
		emitIf(!nc.screenPaused, func() { tick(it) })
		it.screenLastTick = time.Time{}
		emitIf(it.screenElapsed >= it.screenDuration(), func() { expireScreenNotification(it) })
	}
	if paused {
		for _, it := range vis {
			emitIf(!nc.screenPaused, func() {
				tick(it)
				emitIf(it.screenElapsed >= it.screenDuration(), func() { it.screenElapsed = max(0, it.screenDuration()-pausedNotificationMinRemaining) })
			})
			it.screenLastTick = time.Time{}
		}
		nc.screenPaused = true
		return 0
	}
	nc.screenPaused = false
	for _, it := range vis {
		tick(it)
		it.screenLastTick = now
		emitIf(it.screenElapsed >= it.screenDuration(), func() { expireScreenNotification(it) })
	}
	remList := nc.screenItems()
	if len(remList) == 0 {
		nc.resetStackExpansion()
		return 0
	}
	for _, it := range remList[:min(len(remList), maxVisible)] {
		emitIf(it.screenLastTick.IsZero(), func() { it.screenLastTick = now })
		if rem := it.screenDuration() - it.screenElapsed; rem <= 0 {
			expireScreenNotification(it)
		} else if nextWake == 0 || rem < nextWake {
			nextWake = rem
		}
	}
	return nextWake
}
func (nc *notificationCenter) filterItems(pred func(*studioNotification) bool) []*studioNotification {
	return retainSlice(nc.items, pred)
}
func (nc *notificationCenter) screenItems() []*studioNotification {
	return nc.filterItems(func(it *studioNotification) bool { return it.VisibleOnScreen && !it.Handled })
}
func (nc *notificationCenter) inboxItems() []*studioNotification {
	return nc.filterItems(func(it *studioNotification) bool { return !it.Handled })
}
func (nc *notificationCenter) unreadCount() int {
	return len(nc.filterItems(func(it *studioNotification) bool { return !it.Read && !it.Handled }))
}
func (nc *notificationCenter) attentionUnreadCount() int {
	return len(nc.filterItems(func(it *studioNotification) bool {
		return !it.Read && !it.Handled && notificationIsAttention(it.Kind, it.NeedsDecision)
	}))
}
func (nc *notificationCenter) markPassiveRead() {
	for _, it := range nc.items {
		emitIf(!it.Handled && !it.NeedsDecision, func() { it.Read = true })
	}
}
func (s *viewState) visibleAttentionUnreadCount() int {
	return pick(s.effectiveNotificationMode() == core.NotificationModeMuted, 0, s.notifications().attentionUnreadCount())
}
func (s *viewState) baseWindowTitle() string { return cmp.Or(s.windowTitle, "InferYard Studio") }
func (s *viewState) syncWindowTitle() {
	nc, title := s.notifications(), s.baseWindowTitle()
	if n := s.visibleAttentionUnreadCount(); n > 0 {
		title = fmt.Sprintf("(%d) %s", n, title)
	}
	emitIf(title != nc.lastWindowTitle, func() { nc.lastWindowTitle = title; emitIf(s.win != nil, func() { s.win.SetTitle(title) }) })
}
func runTaskCompletedCleanly(errVal *core.ApiError, exit *core.RunExit) bool {
	return errVal == nil && (exit == nil || (exit.ExitCode == 0 && (exit.Completeness == nil || *exit.Completeness == "complete")))
}
func isAttentionCoreEvent(event core.Event) bool {
	switch event.Type {
	case "engine.state":
		p, ok := decodeEventData[struct {
			Engine struct {
				State   string
				SweepID string `json:"sweep_id"`
			}
		}](event.Data)
		return ok && (p.Engine.State == "orphaned" || (p.Engine.State == "failed" && strings.TrimSpace(p.Engine.SweepID) == ""))
	case "run.state":
		p, ok := decodeEventData[struct {
			Task struct {
				State   string
				SweepID string `json:"sweep_id"`
				Exit    *core.RunExit
				Error   *core.ApiError
			}
		}](event.Data)
		return ok && strings.TrimSpace(p.Task.SweepID) == "" && (p.Task.State == "failed" || (p.Task.State == "done" && !runTaskCompletedCleanly(p.Task.Error, p.Task.Exit)))
	case "download.state":
		p, ok := decodeEventData[struct{ Task struct{ State string } }](event.Data)
		return ok && p.Task.State == "failed"
	case "sweep.updated":
		p, ok := decodeEventData[struct{ State string }](event.Data)
		return ok && p.State == core.SweepStateInterrupted
	default:
		return false
	}
}
func (s *viewState) shouldSuppressOSNotification(event core.Event) bool {
	if s.win != nil && s.win.IsFocused() {
		return true
	}
	switch s.osNotificationMode() {
	case core.NotificationModeMuted:
		return true
	case core.NotificationModeErrors:
		return !isAttentionCoreEvent(event)
	default:
		return false
	}
}
func relativeNotificationTimeFor(locale string, at time.Time) string {
	if at.IsZero() {
		return l10n.T(locale, "notif.time.just_now")
	}
	switch d := time.Since(at); {
	case d < time.Minute:
		return l10n.T(locale, "notif.time.just_now")
	case d < time.Hour:
		return l10n.Tf(locale, "common.time.minutes_ago", "count", int(d.Minutes()))
	case d < 24*time.Hour:
		return l10n.Tf(locale, "common.time.hours_ago", "count", int(d.Hours()))
	default:
		return at.Format("01-02 15:04")
	}
}

// --- Core bus event ingestion ---

func (s *viewState) onAnyPage(pages ...string) bool {
	return slices.Contains(pages, canonicalPageID(s.selected))
}
func decodeEventData[T any](raw json.RawMessage) (v T, ok bool) {
	return v, json.Unmarshal(raw, &v) == nil
}
func (s *viewState) pushActionNotification(key, title, body string, kind design.StateKind, needsDecision bool, actionLabel string, onClick func()) {
	n := studioNotification{Key: key, Title: title, Body: body, Kind: kind, NeedsDecision: needsDecision}
	emitIf(actionLabel != "" && onClick != nil, func() { n.Primary = &notificationAction{actionLabel, onClick} })
	s.pushNotification(n)
}
func (s *viewState) pushNavNotification(key, title, body string, kind design.StateKind, needsDecision bool, actionLabel, page string) {
	s.pushActionNotification(key, title, body, kind, needsDecision, actionLabel, func() { s.navigateTo(page, "") })
}
func (s *viewState) ingestCoreEvents(events []core.Event) {
	syncRuns, syncDownloads, syncChecks, syncChat, syncStrataTune, deltaOnly, deltaSess := false, false, false, false, false, true, ""
	for _, ev := range events {
		switch ev.Type {
		case "chat.updated":
			syncChat = true
			if deltaOnly {
				p, ok := decodeEventData[struct {
					SessionID string `json:"session_id"`
					Delta     bool   `json:"delta"`
				}](ev.Data)
				if !ok || !p.Delta || strings.TrimSpace(p.SessionID) == "" || (deltaSess != "" && deltaSess != p.SessionID) {
					deltaOnly, deltaSess = false, ""
				} else {
					deltaSess = p.SessionID
				}
			}
			continue
		case "run.progress", "run.resources", "run.state":
			syncRuns = true
		case "download.progress", "download.state":
			syncDownloads = true
		case "engine.check":
			syncChecks = true
		case "strata_tune.updated":
			syncStrataTune = true
		}
		s.ingestCoreEvent(ev)
	}
	s.syncPostEventCaches(syncRuns, syncDownloads, syncChecks, syncChat, deltaSess)
	emitIf(syncStrataTune, s.syncStrataAutoTuneJob)
}
func (s *viewState) syncPostEventCaches(syncRuns, syncDownloads, syncChecks, syncChat bool, deltaSess string) {
	emitIf(syncRuns, s.syncLiveRunState)
	if s.service == nil {
		return
	}
	if syncChat {
		applied := false
		if deltaSess != "" {
			if sess, ss, sm, seq, ok := s.service.ChatSessionSnapshot(deltaSess); ok {
				applied = s.applyChatSessionDelta(sess, ss, sm, seq)
			}
		}
		emitIf(!applied, func() { s.applyChatSnapshot(s.service.ChatSnapshot()) })
	}
	emitIf(syncDownloads, func() { s.downloadEventGen.Add(1); s.downloads = s.service.Downloads() })
	emitIf(syncRuns || syncDownloads, func() { s.updateState.Workloads = s.service.ActiveUpdateWorkloads() })
	emitIf(syncChecks, func() { s.checks = s.service.EngineChecks() })
}
func (s *viewState) syncLiveRunState() {
	if s.service == nil {
		return
	}
	s.tasks = s.service.RunTasks()
	s.syncLiveAgentBenchCurrent(s.tasks)
	prevID := runTaskDetailID(s.activeRunDetail)
	if active := activeRunTask(s.tasks); active != nil {
		if d, e := s.service.RunDetail(active.TaskId); e == nil {
			s.runProgress, s.activeRunDetail = d.Progress, &d
			emitIf(d.Task.TaskId != prevID && s.detailID == "", func() { s.resetDetailViewState(); s.viewedDetailTaskID = d.Task.TaskId })
			if s.detailID == active.TaskId {
				s.detail, s.detailError = &d, nil
				return
			}
		}
	} else {
		s.runProgress, s.activeRunDetail = nil, nil
		emitIf(prevID != "" && s.detailID == "", func() { s.resetDetailViewState(); s.viewedDetailTaskID = "" })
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
	if idx := slices.IndexFunc(s.nodes.snapshots, func(n core.NodeSnapshot) bool { return n.Record.NodeID == core.LocalNodeID }); idx >= 0 {
		s.nodes.snapshots[idx].DeviceSnapshot = s.device
		s.nodes.snapshots[idx].Refreshing = s.device.Refreshing || s.nodes.snapshots[idx].AssetsSnapshot.AssetsRefreshing
	}
}
func (s *viewState) ingestCoreEvent(event core.Event) {
	syncDevMem := func() {
		s.syncLocalNodeDeviceSnapshot()
		s.memorySummary = s.memorySummaryForPool(s.localHardwareMemoryBudget(false))
	}
	switch event.Type {
	case "device.updated":
		if p, ok := decodeEventData[struct {
			Snapshot   json.RawMessage `json:"snapshot"`
			CapturedAt *string         `json:"captured_at"`
			Error      *core.ApiError  `json:"error"`
		}](event.Data); ok {
			s.device.Refreshing, s.device.LastError = false, p.Error
			emitIf(p.Error == nil && len(p.Snapshot) > 0, func() {
				s.device.Snapshot, s.device.CapturedAt, s.device.HostMemoryCapturedAt = p.Snapshot, p.CapturedAt, nil
			})
			syncDevMem()
		}
	case "device.memory":
		if p, ok := decodeEventData[struct {
			Snapshot             json.RawMessage `json:"snapshot"`
			HostMemoryCapturedAt *string         `json:"host_memory_captured_at"`
		}](event.Data); ok && len(p.Snapshot) > 0 {
			s.device.Snapshot, s.device.HostMemoryCapturedAt = p.Snapshot, p.HostMemoryCapturedAt
			syncDevMem()
		}
	case "services.state", "services.memory":
		if p, ok := decodeEventData[struct{ Services []core.EngineState }](event.Data); ok {
			s.applyServicesStateEvent(p.Services, event.ID)
		}
	case "service.exited":
		if p, ok := decodeEventData[struct{ Notice *core.ServiceExitNotice }](event.Data); ok && p.Notice != nil {
			s.appendExitedNotice(*p.Notice)
		}
	case "service.exit_notice_cleared":
		if p, ok := decodeEventData[struct{ ID string }](event.Data); ok && strings.TrimSpace(p.ID) != "" {
			s.removeExitedNotice(strings.TrimSpace(p.ID))
		} else {
			s.syncExitedNotices(nil)
		}
	case "report.created":
		p, ok := decodeEventData[struct {
			Source string
			Report struct {
				ReportId string `json:"report_id"`
			}
		}](event.Data)
		if !ok || p.Source == core.ReportEventSourceSweep || p.Source == core.ReportEventSourceManual || s.onAnyPage("reports", "benchmarks") {
			return
		}
		rid := strings.TrimSpace(p.Report.ReportId)
		s.pushActionNotification("report:"+rid, l10n.TR("common.report_ready"), pick(rid != "", l10n.TRf("notif.report_created.body_id", "id", rid), l10n.TR("notif.report_created.body")), design.StateSuccess, false, l10n.TR("common.action.view_report"), func() {
			if rid != "" {
				s.openReport(rid)
			} else {
				s.navigateTo("reports", "")
			}
		})
	case "run.state":
		p, ok := decodeEventData[struct {
			Task struct {
				TaskId      string `json:"task_id"`
				Kind, State string
				SweepID     string `json:"sweep_id"`
				Bundle      *string
				AutoReport  bool `json:"auto_report"`
				Exit        *core.RunExit
				Error       *core.ApiError
			}
		}](event.Data)
		t := p.Task
		cleanDone := runTaskCompletedCleanly(t.Error, t.Exit)
		if !ok || !terminal(t.State) || strings.TrimSpace(t.SweepID) != "" || t.State == "cancelled" || (t.State == "done" && t.AutoReport && cleanDone) || s.onAnyPage("benchmarks") {
			return
		}
		name := pick(t.Kind == "agent_bench", l10n.TR("common.agent_interaction"), pick(strings.TrimSpace(emptyText(t.Bundle)) != "", l10n.TRf("desktop.notif.run.name_bundle", "bundle", emptyText(t.Bundle)), l10n.TR("desktop.notif.run.name_default")))
		if t.State == "done" && cleanDone {
			s.pushActionNotification("run:"+t.TaskId+":done", l10n.TRf("desktop.notif.run.done.title", "name", name), l10n.TR("notif.run.done.body"), design.StateSuccess, false, l10n.TR("notif.action.view_details"), func() {
				if t.Kind == "agent_bench" {
					s.openAgentBench(t.TaskId)
				} else {
					s.navigateTo("benchmarks", "")
					s.selectTask(t.TaskId)
				}
			})
		} else if t.State == "done" || t.State == "failed" {
			s.pushActionNotification("run:"+t.TaskId+pick(t.State == "failed", ":failed", ":incomplete"), l10n.TRf("desktop.notif.run.failed.title", "name", name), l10n.TR("notif.run.failed.body"), design.StateDanger, true, l10n.TR("notif.action.troubleshoot"), func() {
				s.navigateTo("benchmarks", "")
				emitIf(t.Kind != "agent_bench", func() { s.selectTask(t.TaskId) })
			})
		}
	case "sweep.updated":
		p, ok := decodeEventData[struct{ ID, State, Label string }](event.Data)
		sid, lbl := strings.TrimSpace(p.ID), strings.TrimSpace(p.Label)
		if !ok || sid == "" {
			return
		}
		emitIf(p.State == core.SweepStateRunning || p.State == core.SweepStateCompleted || p.State == core.SweepStateCancelled, func() { s.dismissNotificationByKey("sweep:" + sid + ":interrupted") })
		emitIf(!s.onAnyPage("benchmarks") && (p.State == core.SweepStateCompleted || p.State == core.SweepStateInterrupted), func() {
			done := p.State == core.SweepStateCompleted
			s.pushActionNotification("sweep:"+sid+pick(done, ":done", ":interrupted"), l10n.TR(pick(done, "desktop.notif.sweep.done.title", "desktop.notif.sweep.interrupted.title")),
				pick(lbl != "", l10n.TRf(pick(done, "notif.sweep.done.body_label", "notif.sweep.interrupted.body_label"), "label", lbl), l10n.TR(pick(done, "notif.sweep.done.body", "notif.sweep.interrupted.body"))),
				pick(done, design.StateSuccess, design.StateWarning), !done, l10n.TR(pick(done, "notif.action.view_details", "notif.action.troubleshoot")),
				func() { s.navigateTo("benchmarks", ""); s.openSweep(sid) })
		})
	case "download.state":
		if p, ok := decodeEventData[struct{ Task core.DownloadTask }](event.Data); ok {
			s.ingestDownloadStateEvent(p.Task)
		}
	case "engine.state":
		p, ok := decodeEventData[struct {
			Engine struct {
				ServiceID     string `json:"service_id"`
				SweepID       string `json:"sweep_id"`
				State, Origin string
			}
		}](event.Data)
		if !ok {
			return
		}
		sk := cmp.Or(strings.TrimSpace(p.Engine.ServiceID), "default")
		failK, orphK := "engine:failed:"+sk, "engine:orphaned:"+sk
		switch p.Engine.State {
		case "running":
			emitIf(s.engineStartToastID != "", func() {
				s.resolveProgressToast(s.engineStartToastID, l10n.TR("common.engine_ready"), "", nil)
				s.engineStartToastID = ""
			})
			s.dismissNotificationByKey(failK)
			s.dismissNotificationByKey(orphK)
		case "stopped":
			emitIf(s.engineStartToastID != "", func() {
				s.enqueueToast(toastSpec{ID: s.engineStartToastID, CloseOnly: true})
				s.engineStartToastID = ""
			})
			s.dismissNotificationByKey(orphK)
		case "failed":
			hadStart := s.engineStartToastID != ""
			emitIf(hadStart, func() {
				s.failProgressToast(s.engineStartToastID, l10n.TR("engine.toast.start_failed"))
				s.engineStartToastID = ""
			})
			emitIf(!hadStart && strings.TrimSpace(p.Engine.SweepID) == "" && !s.onAnyPage("services"), func() {
				toModels := p.Engine.Origin == core.EngineOriginStandalone && s.engineState.State != "failed" && len(s.exitedNotices) == 0 && len(s.standalone.lastErrors) > 0
				s.pushNavNotification(failK, l10n.TR("desktop.notif.engine.failed.title"), l10n.TR("notif.engine.failed.body"), design.StateDanger, true, l10n.TR(pick(toModels, "common.action.open_models", "sidebar.status.open_services")), pick(toModels, "models", "services"))
			})
		case "orphaned":
			emitIf(!s.onAnyPage("services"), func() {
				s.pushNavNotification(orphK, l10n.TR("desktop.notif.engine.orphaned.title"), l10n.TR("notif.engine.orphaned.body"), design.StateWarning, true, l10n.TR("notif.action.resolve"), "services")
			})
		}
	case "update.state":
		if p, ok := decodeEventData[struct{ Update core.UpdateState }](event.Data); ok {
			s.applyUpdateState(p.Update)
		}
	case "env.state":
		if p, ok := decodeEventData[struct{ Environment core.EnvironmentState }](event.Data); ok {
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
		if p.Eligibility.State == core.EngineCheckEligible {
			delete(nc.notifiedIneligible, p.Engine)
			s.dismissNotificationByKey("engine-check:" + p.Engine)
			return
		}
		rk := cmp.Or(strings.TrimSpace(p.Eligibility.Reason), "ineligible")
		if p.Engine != s.engine || p.Eligibility.State != core.EngineCheckIneligible || nc.notifiedIneligible[p.Engine] == rk {
			return
		}
		setMap(&nc.notifiedIneligible, p.Engine, rk)
		emitIf(s.remoteView() || !s.onAnyPage("engines"), func() {
			s.pushNavNotification("engine-check:"+p.Engine, l10n.TR("notif.engine_check.ineligible.title"), l10n.TRf("notif.engine_check.ineligible.body", "engine", p.Engine, "reason", human(p.Eligibility.Reason)), design.StateWarning, true, l10n.TR("notif.action.view_engines"), "engines")
		})
	}
}
func (s *viewState) ingestDownloadStateEvent(task core.DownloadTask) {
	if task.State != "done" && task.State != "failed" {
		return
	}
	failed, isEng := task.State == "failed", core.IsEngineDownloadKind(task.Kind)
	if !s.remoteView() && ((isEng && s.onAnyPage("engines")) || (!isEng && s.onAnyPage("models")) || (!failed && s.onAnyPage("overview"))) {
		return
	}
	kind, key, name := pick(failed, design.StateDanger, design.StateSuccess), "dl:"+task.TaskId+":"+task.State, cmp.Or(strings.TrimSpace(task.DisplayName), strings.TrimSpace(task.OutName))
	switch {
	case task.Kind == "engine_update":
		s.pushNavNotification(key, l10n.TR(pick(failed, "notif.engine_update.failed.title", "notif.engine_update.done.title")), l10n.TRf(pick(failed, "notif.engine_update.failed.body", "notif.engine_update.done.body"), "target", name), kind, failed, l10n.TR("notif.action.view_engines"), "engines")
	case !failed:
		s.pushDownloadDoneNotification(key, task)
	case task.Kind == "polystrata":
		s.pushNavNotification(key, l10n.TR("desktop.notif.download.polystrata.failed.title"), l10n.TRf("notif.download.polystrata.failed.body", "label", cmp.Or(strings.TrimSpace(task.DisplayName), "PolyStrata")), kind, true, l10n.TR("notif.action.view_and_retry"), "engines")
	default:
		kl := l10n.TR(pick(isEng, "common.engine", "common.model"))
		target := pick(name != "", l10n.TRf("desktop.notif.download.target", "kind", kl, "name", name), kl)
		s.pushNavNotification(key, l10n.TRf("desktop.notif.download.failed.title", "kind", kl), l10n.TRf("notif.download.failed.body", "target", target), kind, true, l10n.TR("notif.action.view_and_retry"), pick(isEng, "engines", "models"))
	}
}

// --- Notification Overlay Stack & Cards ---

type notifOverlayState struct {
	tick                              *ui.Signal[uint64]
	enteredKeys                       map[string]struct{}
	clearShown, pendingBump, pressObs bool
}

func notifOverlayStateFor() *notifOverlayState {
	st := pageStateOr("pages.notif_overlay", func() notifOverlayState {
		return notifOverlayState{tick: ui.NewSignal(uint64(0)), enteredKeys: map[string]struct{}{}}
	})
	emitIf(st.tick == nil, func() { st.tick = ui.NewSignal(uint64(0)) })
	emitIf(st.enteredKeys == nil, func() { st.enteredKeys = map[string]struct{}{} })
	return st
}
func (st *notifOverlayState) bump() {
	emitIf(st != nil && st.tick != nil, func() { st.pendingBump = false; st.tick.Update(func(n uint64) uint64 { return n + 1 }) })
}
func (st *notifOverlayState) bumpAsync(c *ui.Context) {
	if st == nil || st.tick == nil {
		return
	}
	apply := func() {
		if activeWindowHub().isPressHeld() {
			st.pendingBump = true
			return
		}
		st.bump()
	}
	if c == nil {
		apply()
		return
	}
	wp := weak.Make(c)
	emitIf(!st.pressObs, func() {
		st.pressObs = true
		hub := activeWindowHub()
		postIfAlive := func(fn func(*ui.Context)) {
			if ctx := wp.Value(); ctx != nil {
				ctx.Post(func() { emitIf(wp.Value() != nil, func() { fn(wp.Value()) }) })
			}
		}
		postIfAlive(func(*ui.Context) {
			flush := func() {
				postIfAlive(func(*ui.Context) {
					postIfAlive(func(*ui.Context) { emitIf(st.pendingBump && !hub.isPressHeld(), st.bump) })
				})
			}
			design.AddWindowInputObserver(func(ev ui.InputEvent) { emitIf(ev.Kind == ui.InputPointerUp, flush) })
			design.AddWindowLeaveObserver(flush)
		})
	})
	c.Post(func() { emitIf(wp.Value() != nil, apply) })
}
func scheduleNotifRefresh(c *ui.Context, st *notifOverlayState, wait time.Duration) {
	emitIf(c != nil && st != nil && st.tick != nil && wait > 0, func() {
		wp := weak.Make(c)
		ui.OnCleanup(c.After(wait, func() { st.bumpAsync(wp.Value()) }))
	})
}
func estimateNotificationCardHeight(item *studioNotification, cardWidth float32) float32 {
	if item == nil {
		return 84
	}
	t := design.TokensOf()
	textW, h := max(float32(140), cardWidth-t.Card.Padding*2-32-t.Space.Rel.Tight), float32(58)
	if item.Body != "" {
		h += max(captionLineHeight(), measureMultiLineHeight(item.Body, t.Type.Caption, textW, 3)) + pick(textExceedsMaxLines(item.Body, t.Type.Caption, textW, 3), t.Control.XS+2, float32(0))
	}
	return h + pick(item.Primary != nil || item.Secondary != nil, float32(38), float32(0))
}
func (s *viewState) studioNotifications() {
	c := ui.Current()
	for _, it := range s.notifications().items {
		if !it.Announced {
			it.Announced = true
			c.Announce(pick(it.Body != "", trf("notif.announce_with_body", "title", it.Title, "body", it.Body), it.Title))
		}
	}
	t, reduced := design.TokensOf(), currentPreferences().ReduceMotion
	topInset, cardWidth := sidebar.HeaderHeight()+t.Space.Rel.Group, min(float32(344), max(240, currentWindowSize().Width-32))
	st, owner := notifOverlayStateFor(), activeFrameViewState()
	ui.Overlay(func() {
		boxOf(func() {
			ui.DynamicOn(st.tick.Get, func(_ uint64) {
				if owner != nil {
					defer owner.bindFrameViewState()()
				}
				s.renderNotifOverlayStack(st, cardWidth, reduced)
			})
		}, style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Align(style.End), style.Justify(style.Start), style.Padding(topInset, t.Space.Inset.Surface, t.Space.Inset.Surface, t.Space.Inset.Surface)).Key("studio-notif-overlay").Lang(uiLang()).PassThrough(true)
	})
}
func (s *viewState) renderNotifOverlayStack(st *notifOverlayState, cardWidth float32, reduced bool) {
	c, nc := ui.Current(), s.notifications()
	screen, coord := nc.screenItems(), design.SyncHoverCoordinator()
	hovPtr, focPtr := pageWindowState("notif-stack-hovered", func() bool { return false }), pageWindowState("notif-stack-focused", func() bool { return false })
	clearStack := func(el ui.Element) {
		clear(st.enteredKeys)
		st.clearShown = false
		nc.resetStackExpansion()
		el.Style(style.Height(0)).PassThrough(true)
	}
	if len(screen) == 0 {
		emitIf(hovPtr != nil, func() { *hovPtr = false })
		emitIf(focPtr != nil, func() { *focPtr = false })
		nc.screenPaused = false
		clearStack(ui.Box().Key("studio-notif-stack").Style(style.Width(cardWidth)))
		return
	}
	now, stack, wp := design.FrameNow(), ui.Box().Key("studio-notif-stack").Style(style.Width(cardWidth)).PassThrough(true), weak.Make(c)
	emitIf(hovPtr != nil, func() {
		stack.OnHover(func(in bool) { emitIf(*hovPtr != in, func() { *hovPtr = in; st.bumpAsync(wp.Value()) }) })
	})
	emitIf(focPtr != nil, func() {
		watchChanges(stack.FocusWithin, func(f, _ bool) { emitIf(*focPtr != f, func() { *focPtr = f; st.bumpAsync(wp.Value()) }) })
	})
	stackHov, stackFoc := hovPtr != nil && *hovPtr, focPtr != nil && *focPtr
	trackEdge := func(cur, was bool, ts *time.Time, onFalse func()) {
		if !cur {
			*ts = time.Time{}
			emitIf(onFalse != nil, onFalse)
		} else if !was {
			*ts = now
		}
	}
	trackEdge(stackHov, nc.wasStackHovered, &nc.hoverEnteredAt, func() { nc.hoverSuppressed = false })
	trackEdge(stackFoc, nc.wasStackFocused, &nc.focusEnteredAt, nil)
	nc.wasStackHovered, nc.wasStackFocused = stackHov, stackFoc
	vis := screen[:min(len(screen), maxVisibleScreenNotifications)]
	if len(vis) <= 1 {
		nc.collapseStack()
	} else {
		if nc.hoverExpanded || nc.tappedExpanded {
			collapse := func() { nc.collapseStack(); nc.hoverSuppressed = true; st.bump() }
			stack.OverlayShortcut(0, ui.KeyEscape, collapse)
			stack.OnPressOutside(collapse)
		} else if !nc.hoverSuppressed {
			tryExpand := func(active bool, entered time.Time, checkFast bool) {
				if !active || nc.hoverExpanded {
					return
				}
				if wait := design.CardOpenDelay - now.Sub(entered); wait > 0 {
					scheduleNotifRefresh(c, st, wait)
				} else if !checkFast || !coord.IsFast(now) {
					nc.hoverExpanded = true
				}
			}
			tryExpand(stackHov, nc.hoverEnteredAt, true)
			tryExpand(stackFoc, nc.focusEnteredAt, false)
		}
		if nc.hoverExpanded || nc.tappedExpanded {
			if stackHov || stackFoc {
				nc.engagedInExpanded, nc.graceStartedAt = true, time.Time{}
			} else if nc.engagedInExpanded {
				emitIf(nc.graceStartedAt.IsZero(), func() { nc.graceStartedAt = now })
				if wait := design.CardCloseGrace - now.Sub(nc.graceStartedAt); wait > 0 {
					scheduleNotifRefresh(c, st, wait)
				} else {
					nc.collapseStack()
				}
			}
		}
	}
	expanded := len(vis) > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	if nextWake := nc.advanceScreenTimers(now, maxVisibleScreenNotifications, stackHov || stackFoc || expanded); nextWake > 0 {
		scheduleNotifRefresh(c, st, nextWake)
	}
	s.syncWindowTitle()
	if screen = nc.screenItems(); len(screen) == 0 {
		clearStack(stack)
		return
	}
	vis = screen[:min(len(screen), maxVisibleScreenNotifications)]
	n := len(vis)
	expanded = n > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	emitIf(n <= 1, nc.collapseStack)
	activeIDs := map[string]bool{}
	for _, it := range vis {
		activeIDs[it.ID] = true
	}
	for id := range st.enteredKeys {
		emitIf(!activeIDs[id], func() { delete(st.enteredKeys, id) })
	}
	heights, roots, t, hc := make([]float32, n), make([]ui.Element, n), design.TokensOf(), currentPreferences().HighContrast
	stack.Children(func() {
		for i := n - 1; i >= 0; i-- {
			item, depth := vis[i], i
			_, seen := st.enteredKeys[item.ID]
			st.enteredKeys[item.ID] = struct{}{}
			animAttr := styleIf(!design.MotionInstant(), pick(reduced,
				style.Of(style.Exit(style.Opacity(0)), ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.MotionDuration(design.CardEnterDuration), Ease: ui.EaseOut}, ExitDuration: design.MotionDuration(design.CardExitDuration), Colors: true, Opacity: true})),
				style.Of(style.Exit(style.X(48), style.Opacity(0)), ui.Animate(&ui.Transition{Animation: design.ToastSpring(), ExitDuration: design.MotionDuration(design.MotionToast.Tokens().Exit), ExitEase: design.MotionEaseIn, Height: true, Shadow: !hc, Opacity: true, Pose: true})),
			))
			root := ui.Box().Key("notif-card-"+item.ID).Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Radius(t.Radius.Surface), style.Background(t.Color.Elevated), border1(pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)), style.Overflow(style.Clip), style.Origin(0.5, 0), animAttr).Role(ui.RoleStatus).Label(item.Title).OnHover(func(bool) {})
			emitIf(!seen, func() { design.EdgeEntrance(root, -1) })
			if !hc && (expanded || depth == 0) {
				design.ApplyShadow(root, pick(expanded, t.Elevation.XS, t.Elevation.LG))
			} else {
				root.Style(style.Shadow(style.BoxShadow{}))
			}
			emitIf(!expanded, func() {
				id := item.ID
				root.OnShortcut(0, ui.KeyEscape, s.withNotify(func() { s.dismissNotification(id) }))
			})
			root.Children(func() {
				expandable := n > 1 && !expanded && depth == 0
				body := ui.Column().Style(wFill, style.Padding(t.Card.Padding), style.Gap(t.Space.Rel.Tight), styleIf(expandable, style.Radius(max(4, t.Radius.Surface-1))))
				emitIf(expandable, func() {
					exp := func() {
						nc.tappedExpanded, nc.engagedInExpanded, nc.hoverSuppressed, nc.graceStartedAt = true, true, false, time.Time{}
						st.bump()
					}
					body.Role(ui.RoleButton).Label(item.Title).FocusRingOffset(-2).Focusable().OnClick(exp).OnShortcut(0, ui.KeyEnter, exp)
				})
				body.Children(func() { s.notificationCardInner(item, true) })
				emitIf(body.LayoutBounds().H > 0, func() { heights[depth] = body.LayoutBounds().H })
			})
			roots[depth] = root
		}
		wasShown := st.clearShown
		st.clearShown = expanded && n > 0
		emitIf(st.clearShown, func() {
			ee := pick(reduced, style.Opacity(0), style.Of(style.Opacity(0), style.Y(-4)))
			clearAnim := styleIf(!design.MotionInstant(), ui.Animate(&ui.Transition{
				Animation:    pick(reduced, ui.Animation{Duration: design.MotionDuration(design.CardEnterDuration), Ease: ui.EaseOut}, design.ToastSpring()),
				ExitDuration: design.MotionDuration(design.CardExitDuration), ExitEase: design.MotionEaseIn,
				Colors: reduced, Opacity: true, Pose: !reduced,
			}))
			clearRow := ui.Row().Key("notif-clear-all").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Justify(style.End), style.Exit(ee), styleIf(!wasShown, style.Enter(ee)), clearAnim).PassThrough(true).Children(func() {
				inlineButton(design.ButtonGhost, tr("notif.clear_all")).OnClick(s.withNotify(func() { s.clearNotifications(true) }))
			})
			roots = append(roots, clearRow)
		})
	})
	front, offset := float32(0), float32(0)
	emitIf(n > 0, func() { front = pick(heights[0] > 0, heights[0], estimateNotificationCardHeight(vis[0], cardWidth)) })
	for i := range n {
		h := pick(heights[i] > 0, heights[i], estimateNotificationCardHeight(vis[i], cardWidth))
		pose := style.Transform{Y: offset}
		offset += h + 8
		emitIf(i > 0 && !expanded, func() {
			pose = style.Transform{Y: 12 * float32(i), Scale: pick(reduced, float32(1), 1-0.05*float32(i))}
			emitIf(front > 0, func() { roots[i].Style(style.Height(front)) })
		})
		roots[i].Style(style.Pose(pose))
	}
	stackH := front + 12*float32(max(0, n-1))
	emitIf(expanded, func() {
		emitIf(len(roots) > n, func() { roots[n].Style(style.Pose(style.Transform{Y: max(0, offset)})) })
		stackH = max(0, offset) + 32
	})
	stack.Style(style.Height(stackH))
}
func (s *viewState) notificationCardInner(item *studioNotification, onScreen bool) {
	t, scale := design.TokensOf(), design.StateScale(item.Kind)
	innerR := pick(onScreen, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding), design.ConcentricRadius(design.ConcentricRadius(t.Radius.Surface, t.Space.Rel.Tight), t.Space.Rel.Group))
	ui.Row().Style(wFill, style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
		iconTileBox(32, innerR, scale.SubtleBg, style.Color{}, defaultStateIcon(item.Kind), 16, scale.Fg)
		vGrow(t.Space.Rel.Atomic, func() {
			hRow(t.Space.Rel.Tight, func() {
				tipTrunc(bodyTxt(item.Title, t.Color.FgPrimary, style.FontWeight(style.Bold), growMin0, style.SingleLine(true)), item.Title, t.Type.Body, true)
				hShrink(t.Space.Rel.Atomic, func() {
					rowOf(0, func() { mutedNum(relativeNotificationTimeFor(design.ContextLocale(), item.CreatedAt)).Style(singleEnd) }, style.MinWidth(tabularSampleWidth("12-30 23:59", t.Type.Caption, 400)), style.Justify(style.End), noShrink)
					tactileGhostIconButton(t.Control.XS, t.Radius.SM, trf("notif.dismiss_title", "title", item.Title), tr("notif.dismiss"), func(b ui.Element) {
						remixicon.IconWithHover(remixicon.X, 12, t.Color.FgSecondary, t.Color.FgPrimary, b)
					}).OnClick(s.withNotify(func() { s.dismissNotification(item.ID) }))
				})
			})
			emitIf(item.Body != "", func() {
				bodyHost := ui.Column().Key("notif-body-"+item.ID).Style(fillMin0, style.Gap(t.Space.Rel.Atomic), sizeHeightTransition())
				expBody := pageStateOr("notif-body-expanded-"+item.ID, func() bool { return false })
				fbW := max(float32(140), pick(onScreen, min(float32(344), max(240, pick(currentWindowSize().Width > 0, currentWindowSize().Width-32, float32(344))))-t.Card.Padding*2, pick(estimatedContentWidth() > 0, estimatedContentWidth()-t.Space.Rel.Group*2, float32(344)-t.Card.Padding*2))-32-t.Space.Rel.Tight)
				needsToggle, overlaySt := textExceedsMaxLines(item.Body, t.Type.Caption, containerWidth(bodyHost, fbW), 3), (*notifOverlayState)(nil)
				emitIf(onScreen, func() { overlaySt = notifOverlayStateFor() })
				bodyHost.Children(func() {
					trunc := prettyText(item.Body).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), styleIf(!*expBody, style.MaxLines(3))).Truncated()
					ui.Show(func() bool { return *expBody || needsToggle || trunc.Get() }, func() {
						morphingLabelButton("notif-toggle-"+item.ID, design.ButtonGhost, design.SizeSM, tr(pick(*expBody, "common.show_less", "common.show_more"))).Style(style.AlignSelf(style.Start)).OnClick(func() {
							*expBody = !*expBody
							if onScreen && overlaySt != nil {
								overlaySt.bump()
							} else {
								notifyActiveView()
							}
						})
					})
				})
			})
			emitIf(item.Secondary != nil || item.Primary != nil, func() {
				dialogActionsRow(func() {
					for _, pair := range [2]struct {
						a       *notificationAction
						primary bool
					}{{item.Secondary, false}, {item.Primary, true}} {
						if pair.a == nil {
							continue
						}
						act, prim := pair.a, pair.primary
						sizedButton(pick(prim, design.ButtonSecondary, design.ButtonOutline), design.SizeSM, act.Label).OnClick(s.withNotify(func() {
							s.dismissNotification(item.ID)
							emitIf(prim && !onScreen, func() { s.notifications().bellOpen = false })
							emitIf(act.OnClick != nil, act.OnClick)
						}))
					}
				}).Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
			})
		})
	})
}

// --- Toast Host & Countdown Ring ---

type toastKind int

const (
	toastKindStatus toastKind = iota
	toastKindAction
	toastKindProgress
	toastKindDanger
	toastKindWarning
)

type toastSpec struct {
	ID, Title, Action, RestoredTitle string
	Kind                             toastKind
	OnAction                         func()
	Duration                         time.Duration
	Phase                            int
	CloseOnly, FromProgress          bool
}
type toastRenderData struct {
	ID                      string
	Kind                    toastKind
	Phase                   int
	CreatedAt               time.Time
	Duration                time.Duration
	ShowClose, FromProgress bool
}

func statusToastDuration(title string) time.Duration {
	n := utf8.RuneCountInString(strings.TrimSpace(title))
	return pick(n <= 10, 2000*time.Millisecond, pick(n <= 20, 2600*time.Millisecond, 3200*time.Millisecond))
}
func (s *viewState) enqueueToast(spec toastSpec) {
	if strings.TrimSpace(spec.Title) != "" || spec.CloseOnly {
		s.pendingToasts = append(s.pendingToasts, spec)
		emitIf(!s.flushingToasts && safeCurrentContext() != nil && activeFrameViewState() == nil, s.flushToasts)
	}
}
func (s *viewState) enqueueSimpleToast(id string, kind toastKind, title string, duration time.Duration) {
	emitIf(strings.TrimSpace(title) != "", func() {
		s.enqueueToast(toastSpec{ID: cmp.Or(id, "studio-status-toast"), Kind: kind, Title: strings.TrimSpace(title), Duration: duration})
	})
}
func (s *viewState) enqueueStatusToast(title string) {
	s.enqueueSimpleToast("studio-status-toast", toastKindStatus, title, statusToastDuration(title))
}
func (s *viewState) enqueueErrorToast(title string) {
	if title = strings.TrimSpace(title); title != "" {
		s.recordFeedbackEventForNode(s.requestedNodeID(), "toast.error", "")
		s.enqueueToast(toastSpec{ID: "studio-error-toast", Kind: toastKindDanger, Title: title, Duration: 4 * time.Second})
	}
}
func (s *viewState) enqueueActionToast(id, title, actionLabel, restoredTitle string, duration time.Duration, onAction func()) {
	s.enqueueToast(toastSpec{ID: cmp.Or(id, "studio-action-toast"), Kind: toastKindAction, Title: strings.TrimSpace(title), Action: actionLabel, OnAction: onAction, RestoredTitle: strings.TrimSpace(restoredTitle), Duration: pick(duration < 5*time.Second, 6*time.Second, duration)})
}
func (s *viewState) enqueueProgressToast(id, title string) {
	s.enqueueToast(toastSpec{ID: cmp.Or(id, "studio-progress-toast"), Kind: toastKindProgress, Title: strings.TrimSpace(title), Duration: -1})
}
func (s *viewState) resolveProgressToast(id, title, actionLabel string, onAction func()) {
	s.enqueueToast(toastSpec{ID: cmp.Or(id, "studio-progress-toast"), Kind: toastKindStatus, Title: strings.TrimSpace(title), Action: actionLabel, OnAction: onAction, Duration: pick(actionLabel != "", 4*time.Second, 2200*time.Millisecond), Phase: 1, FromProgress: true})
}
func (s *viewState) failProgressToast(id, title string) {
	s.enqueueToast(toastSpec{ID: cmp.Or(id, "studio-progress-toast"), Kind: toastKindDanger, Title: strings.TrimSpace(title), Duration: 4 * time.Second, Phase: 1, FromProgress: true})
}

type toastThemeKey struct {
	design.TokensCacheKey
	reduced, highContrast bool
}
type toastRenderStore struct {
	byID            map[string]toastRenderData
	viewportMounted bool
	theme           *ui.Signal[*ui.Theme]
	tokens          *ui.Signal[design.Tokens]
	themeKey        *ui.Signal[toastThemeKey]
}

func toastRenderDataStore() *toastRenderStore {
	return pageWindowState("pages.toast_render_data", func() toastRenderStore { return toastRenderStore{byID: map[string]toastRenderData{}} })
}
func setToastRenderData(id string, data toastRenderData) {
	emitIf(toastRenderDataStore() != nil, func() { toastRenderDataStore().byID[id] = data })
}
func deleteToastRenderDataIfPhase(id string, phase int) {
	if st := toastRenderDataStore(); st != nil {
		if cur, ok := st.byID[id]; ok && (phase == 0 || cur.Phase == phase) {
			delete(st.byID, id)
		}
	}
}
func (s *viewState) flushToasts() {
	if s.flushingToasts {
		return
	}
	s.flushingToasts = true
	defer func() { s.flushingToasts = false }()
	c := ui.Current()
	if s.pendingToast != "" {
		msg := s.pendingToast
		s.pendingToast = ""
		s.enqueueStatusToast(msg)
	}
	if len(s.pendingToasts) == 0 {
		return
	}
	queue, now := s.pendingToasts, design.FrameNow()
	s.pendingToasts = nil
	for _, spec := range queue {
		if spec.CloseOnly {
			c.CloseToast(spec.ID)
			deleteToastRenderDataIfPhase(spec.ID, 0)
			emitIf(s.activeToastID == spec.ID, func() { s.activeToastID = "" })
			continue
		}
		emitIf(s.activeToastID != "" && s.activeToastID != spec.ID, func() { c.CloseToast(s.activeToastID) })
		s.activeToastID = spec.ID
		s.toastPhase++
		phase, timeout := s.toastPhase, cmp.Or(spec.Duration, statusToastDuration(spec.Title))
		var onAction func()
		if spec.OnAction != nil {
			sc := spec
			onAction = func() {
				sc.OnAction()
				emitIf(sc.RestoredTitle != "", func() {
					s.enqueueToast(toastSpec{ID: sc.ID, Kind: toastKindStatus, Title: sc.RestoredTitle, Duration: 1500 * time.Millisecond, Phase: 1})
					s.flushToasts()
				})
			}
		}
		setToastRenderData(spec.ID, toastRenderData{spec.ID, spec.Kind, phase, now, timeout, spec.Kind == toastKindAction || spec.Action != "", spec.FromProgress})
		idCopy := spec.ID
		c.AddToast(ui.Toast{ID: spec.ID, Title: spec.Title, Timeout: timeout, Action: spec.Action, OnAction: onAction, OnClose: func() { deleteToastRenderDataIfPhase(idCopy, phase) }})
	}
}
func studioToasts() {
	st, curTheme, curTokens := toastRenderDataStore(), currentTheme(), design.TokensOf()
	baseKey, _ := design.CurrentTokensCacheKey()
	curKey := toastThemeKey{baseKey, currentPreferences().ReduceMotion, currentPreferences().HighContrast}
	if st == nil {
		st = &toastRenderStore{byID: map[string]toastRenderData{}}
	}
	if st.theme == nil {
		st.theme, st.tokens, st.themeKey = ui.NewSignal(curTheme).OwnedWrite(), ui.NewSignal(curTokens).OwnedWrite(), ui.NewSignal(curKey).OwnedWrite()
	} else if st.themeKey.Peek() != curKey {
		st.theme.Set(curTheme)
		st.tokens.Set(curTokens)
		st.themeKey.Set(curKey)
	}
	if st.viewportMounted {
		return
	}
	st.viewportMounted = true
	themeSig, tokensSig, themeKeySig := st.theme, st.tokens, st.themeKey
	interactiveToasts := ui.NewSignal(0).OwnedWrite()
	ui.ToastViewportBase(func(vp ui.Element) {
		vp.Style(style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Start), style.Margin(func() style.Edges {
			t := tokensSig.Get()
			return style.Pad(t.Space.Inset.NestedY, t.Space.Inset.Surface, 0, t.Space.Inset.Surface)
		})).IgnoreInput(func() bool { return interactiveToasts.Get() == 0 })
	}, func(parts ui.ToastParts) {
		reduced := themeKeySig.Peek().reduced
		data := toastRenderData{ID: parts.Toast.ID, Kind: toastKindStatus, Phase: 1, Duration: cmp.Or(parts.Toast.Timeout, statusToastDuration(parts.Toast.Title)), ShowClose: parts.Toast.Action != ""}
		if st != nil {
			if hit, ok := st.byID[parts.Toast.ID]; ok {
				data = hit
			}
		}
		interactive, hovered := data.ShowClose || parts.Action != "", ui.NewSignal(false)
		if interactive {
			interactiveToasts.Update(func(n int) int { return n + 1 })
			ui.OnCleanup(func() { interactiveToasts.Update(func(n int) int { return max(0, n-1) }) })
			parts.Root.OnHover(hovered.Set)
		} else {
			parts.Root.IgnoreInput(true)
		}
		pausedFn, cd := func() bool { return interactive && (hovered.Get() || parts.Root.FocusWithin()) }, &toastCountdownState{phase: data.Phase, lastFrame: design.FrameNow()}
		pill := parts.Root.Style(style.MaxWidth(560), style.Overflow(style.Clip), style.BorderWidth(1), style.Origin(0.5, 0),
			pick(reduced, style.Exit(style.Opacity(0)), style.Exit(style.Y(-6), style.Scale(0.96), style.Opacity(0))),
			styleIf(!design.MotionInstant(), ui.Animate(&ui.Transition{
				Animation:    ui.Animation{Duration: design.MotionDuration(pick(reduced, design.ToastReducedDuration, design.ToastResizeDuration)), Ease: toastResizeEase},
				ExitDuration: design.MotionDuration(design.MotionToast.Tokens().Exit), ExitEase: ui.EaseIn,
				Position: !reduced, Width: true, Height: true, Colors: reduced, Opacity: true, Pose: !reduced,
			})),
			style.Dynamic(func() style.Attr {
				t, hc, sh := tokensSig.Get(), themeKeySig.Get().highContrast, style.BoxShadow{}
				if !hc {
					if s := t.Elevation.MD; s.Color.IsSet() && s.Color.A > 0 {
						sh = style.BoxShadow{X: s.X, Y: s.Y, Blur: s.Blur, Spread: s.Spread, Color: s.Color}
					}
				}
				bdr := pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)
				return style.Of(style.MinHeight(t.Control.MD+4), style.Padding(t.Space.Inset.NestedY, pick(interactive, t.Space.Inset.NestedY, t.Space.Inset.NestedX), t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Floating), style.Background(t.Color.Elevated), style.BorderColor(bdr), style.Shadow(sh))
			}),
		)
		design.EdgeEntrance(pill, -1)
		ui.Themed(themeSig.Get).Style(style.Background(style.Transparent), style.MinWidth(0)).Children(func() {
			ui.DynamicOn(themeKeySig.Get, func(k toastThemeKey) {
				t := design.TokensOf()
				innerR, slotSize := design.ConcentricRadius(t.Radius.Floating, t.Space.Rel.Tight), max(float32(24), currentTheme().Rem(1.9))
				hCenter(t.Space.Rel.Tight, func() {
					centeredSlot(slotSize, slotSize, func() {
						if data.Kind == toastKindProgress || ((data.Kind == toastKindStatus || data.Kind == toastKindDanger) && data.FromProgress) {
							sc, pat := pick(data.Kind == toastKindStatus, t.Color.Success, pick(data.Kind == toastKindDanger, t.Color.Danger, t.Color.Active)), pick(data.Kind == toastKindStatus, dots.PatternCheck, pick(data.Kind == toastKindDanger, dots.PatternCross, dots.PatternOrbit))
							centeredSlot(slotSize, slotSize, func() { design.DotStatusMorph("toast-dots-"+data.ID, pat, 18, sc.Fg, "") }).Key("toast-dots-slot-"+data.ID).Style(style.Radius(innerR), style.Background(sc.SubtleBg))
							return
						}
						slot := ui.Box().Key(fmt.Sprintf("toast-icon-%d-%d", data.Kind, data.Phase)).Style(style.Width(slotSize), style.Height(slotSize), style.Radius(innerR), centerXY)
						if data.Kind == toastKindAction {
							slot.Style(style.Background(t.Color.AccentSubtleBg)).Children(func() { studioCountdownRing(data, pausedFn, k.reduced, cd) })
							return
						}
						sc := pick(data.Kind == toastKindDanger, t.Color.Danger, pick(data.Kind == toastKindWarning, t.Color.Warning, t.Color.Success))
						glyph := pick(data.Kind == toastKindDanger, remixicon.CircleAlert, pick(data.Kind == toastKindWarning, remixicon.TriangleAlert, remixicon.Check))
						slot.Style(style.Background(sc.SubtleBg)).Children(func() { svgGlyph(glyph, 14, sc.Fg) })
					})
					body := ui.Row().Key(fmt.Sprintf("toast-body-%d", data.Phase)).Style(style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.MinWidth(0))
					design.ContentEntrance(body, design.MotionToast, 0, 6)
					body.Children(func() {
						tipTrunc(bodyTxt(parts.Title, t.Color.FgPrimary, style.MaxWidth(420), style.MinWidth(0), style.MaxLines(2)), parts.Title, t.Type.Body, false)
						emitIf(parts.Action != "" || data.ShowClose, func() {
							hShrink(t.Space.Rel.Atomic, func() {
								emitIf(parts.Action != "", func() {
									applyHoverPressBg(parts.ActionButton().Style(style.MinHeight(t.Control.SM), style.Padding(0, t.Space.Inset.NestedX), style.Radius(innerR), centerXY).Label(parts.Action), style.Transparent, t.Color.AccentSubtleBg, t.Color.AccentSelection, false).Children(func() {
										capTxt(parts.Action, t.Color.Active.Fg, style.FontWeight(style.Bold), style.SingleLine(true))
									})
								})
								emitIf(data.ShowClose, func() {
									cl := tr("common.toast.dismiss")
									cb := applyHoverPressBg(parts.CloseButton().Style(style.Width(t.Control.SM), style.Height(t.Control.SM), style.Radius(innerR), centerXY).Label(cl), style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
									cb.Children(func() { svgGlyph(remixicon.X, 14, t.Color.FgSecondary) })
									design.Tooltip(cb, cl)
								})
							})
						})
					})
				}).Style(style.MinWidth(0))
			})
		})
	})
}

type toastCountdownState struct {
	phase     int
	elapsed   time.Duration
	lastFrame time.Time
}

func studioCountdownRing(data toastRenderData, pausedFn func() bool, reduced bool, cd *toastCountdownState) {
	c, t, total := ui.Current(), design.TokensOf(), pick(data.Duration > 0, data.Duration, 6*time.Second)
	if cd == nil || cd.phase != data.Phase {
		cd = &toastCountdownState{phase: data.Phase, lastFrame: design.FrameNow()}
	}
	paused := ui.Untrack(pausedFn)
	emitIf(paused, func() { cd.lastFrame = c.Now() })
	secsSig := ui.NewSignal(max(1, int(math.Ceil(max(0, total-cd.elapsed).Seconds()))))
	var cancel, sched func()
	clearTimer := func() { emitIf(cancel != nil, func() { cancel(); cancel = nil }) }
	ui.OnCleanup(clearTimer)
	ringSize := max(float32(24), currentTheme().Rem(1.9))
	rad, ring := ringSize/2-3.5, ui.Box().Style(style.Width(ringSize), style.Height(ringSize), centerXY)
	tickElapsed := func(now time.Time) {
		emitIf(!paused && !cd.lastFrame.IsZero() && now.Sub(cd.lastFrame) > 0 && now.Sub(cd.lastFrame) < 2*time.Second, func() { cd.elapsed += now.Sub(cd.lastFrame) })
		cd.lastFrame = now
	}
	sched = func() {
		clearTimer()
		rem := max(0, total-cd.elapsed)
		if !reduced || paused || rem <= 0 {
			return
		}
		secs := max(1, int(math.Ceil(rem.Seconds())))
		d := rem - time.Duration(secs-1)*time.Second + 15*time.Millisecond
		cancel = c.After(pick(d > 0, d, 200*time.Millisecond), func() {
			cancel = nil
			tickElapsed(c.Now())
			secsSig.Set(max(1, int(math.Ceil(max(0, total-cd.elapsed).Seconds()))))
			ring.Repaint()
			sched()
		})
	}
	ui.Effect(func() {
		if next := pausedFn(); next != paused {
			tickElapsed(c.Now())
			paused = next
			if paused {
				clearTimer()
			} else {
				sched()
				ring.Repaint()
			}
		}
	})
	emitIf(reduced, sched)
	ring.Draw(func(p *ui.Painter, r ui.Rect) {
		tickElapsed(p.Now())
		rem := max(0, total-cd.elapsed)
		frac := float64(rem) / float64(total)
		if secs := max(1, int(math.Ceil(rem.Seconds()))); secs != secsSig.Peek() {
			c.Post(func() { secsSig.Set(secs) })
		}
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		p.Border(ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}, t.Color.Active.Solid.Alpha(.18), 1.75, rad)
		if frac > 0.01 {
			pts := make([][2]float32, 25)
			for i := range 25 {
				a := -math.Pi/2 + 2*math.Pi*frac*float64(i)/24
				pts[i] = [2]float32{cx + rad*float32(math.Cos(a)), cy + rad*float32(math.Sin(a))}
			}
			p.StrokePolyline(pts, 1.75, t.Color.Active.Solid)
		}
		emitIf(!paused && rem > 0 && !reduced && !p.ReduceMotion(), p.RepaintNext)
	}).Children(func() {
		ui.Textf("%d", secsSig).Style(style.FontSize(currentTheme().Rem(.80)), style.FontWeight(style.Bold), tnumSingle, style.TextColor(t.Color.FgPrimary))
	})
}
