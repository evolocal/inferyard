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

var (
	notifStackEase  = ui.CubicBezier(0.32, 0.72, 0, 1)
	toastResizeEase = ui.CubicBezier(0.32, 0.72, 0, 1)
)

// --- Notification center state & lifecycle ---

func notificationIsAttention(kind design.StateKind, needsDecision bool) bool {
	return needsDecision || kind == design.StateDanger || kind == design.StateWarning
}

type notificationAction struct {
	Label   string
	OnClick func()
}

type studioNotification struct {
	ID, Key, Title, Body     string
	Kind                     design.StateKind
	CreatedAt                time.Time
	AutoDismissAfter         time.Duration
	NeedsDecision            bool
	VisibleOnScreen, Handled bool
	Read, Announced          bool
	Secondary, Primary       *notificationAction
	screenElapsed            time.Duration
	screenLastTick           time.Time
}

func (n *studioNotification) screenDuration() time.Duration {
	if n.AutoDismissAfter > 0 {
		return n.AutoDismissAfter
	}
	return pick(notificationIsAttention(n.Kind, n.NeedsDecision), attentionNotificationScreenDuration, defaultNotificationScreenDuration)
}

type notificationCenter struct {
	items                                          []*studioNotification
	nextID                                         uint64
	tappedExpanded, hoverExpanded, hoverSuppressed bool
	engagedInExpanded, wasStackHovered             bool
	wasStackFocused, screenPaused, bellOpen        bool
	hoverEnteredAt, focusEnteredAt, graceStartedAt time.Time
	lastWindowTitle                                string
	notifiedIneligible                             map[string]string
}

func (nc *notificationCenter) collapseStack() {
	nc.tappedExpanded, nc.hoverExpanded, nc.engagedInExpanded, nc.graceStartedAt = false, false, false, time.Time{}
}

func (nc *notificationCenter) resetStackExpansion() {
	nc.collapseStack()
	nc.hoverSuppressed, nc.wasStackHovered, nc.wasStackFocused = false, false, false
	nc.hoverEnteredAt, nc.focusEnteredAt = time.Time{}, time.Time{}
}

func (s *viewState) notifications() *notificationCenter {
	if s.notifs == nil {
		s.notifs = &notificationCenter{}
	}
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
	mode := s.effectiveNotificationMode()
	if mode == core.NotificationModeMuted || (mode == core.NotificationModeErrors && !notificationIsAttention(n.Kind, n.NeedsDecision)) {
		return
	}
	nc := s.notifications()
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now()
	}
	if n.Key != "" {
		for _, ex := range nc.items {
			if ex.Key == n.Key && !ex.Handled {
				same := ex.Title == n.Title && ex.Body == n.Body && ex.Kind == n.Kind
				ex.Title, ex.Body, ex.Kind, ex.CreatedAt = n.Title, n.Body, n.Kind, n.CreatedAt
				ex.AutoDismissAfter, ex.NeedsDecision, ex.Primary, ex.Secondary = n.AutoDismissAfter, n.NeedsDecision, n.Primary, n.Secondary
				if !same || ex.VisibleOnScreen {
					ex.VisibleOnScreen, ex.Read, ex.Announced, ex.screenElapsed, ex.screenLastTick = true, false, false, 0, time.Time{}
				}
				s.syncWindowTitle()
				return
			}
		}
	}
	nc.nextID++
	n.ID = cmp.Or(n.ID, fmt.Sprintf("notif-%d", nc.nextID))
	n.VisibleOnScreen, n.screenElapsed, n.screenLastTick = true, 0, time.Time{}
	nc.items = append([]*studioNotification{&n}, nc.items...)
	if len(nc.items) > 40 {
		nc.items = nc.items[:40]
	}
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
		if it.Key == key && !it.Handled {
			markNotificationDone(it)
			changed = true
		}
	}
	if changed {
		s.syncWindowTitle()
	}
}

func (s *viewState) dismissNotification(id string) {
	for _, it := range s.notifications().items {
		if it.ID == id {
			markNotificationDone(it)
			break
		}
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
		if !screenOnly || it.VisibleOnScreen {
			markNotificationDone(it)
		}
	}
	nc.resetStackExpansion()
	nc.screenPaused = false
	s.syncWindowTitle()
}

func (s *viewState) markAllNotificationsRead() { s.clearNotifications(false) }

func expireScreenNotification(it *studioNotification) {
	it.VisibleOnScreen, it.screenLastTick = false, time.Time{}
	if !notificationIsAttention(it.Kind, it.NeedsDecision) {
		it.Read = true
	}
}

func (nc *notificationCenter) advanceScreenTimers(now time.Time, maxVisible int, paused bool) time.Duration {
	if maxVisible <= 0 {
		maxVisible = maxVisibleScreenNotifications
	}
	screen := nc.screenItems()
	if len(screen) == 0 {
		nc.resetStackExpansion()
		nc.screenPaused = false
		return 0
	}
	tick := func(it *studioNotification) {
		if !it.screenLastTick.IsZero() {
			if d := now.Sub(it.screenLastTick); d > 0 {
				it.screenElapsed += d
			}
		}
	}
	vis := screen
	var hidden []*studioNotification
	if len(vis) > maxVisible {
		hidden, vis = vis[maxVisible:], vis[:maxVisible]
	}
	for _, it := range hidden {
		if !nc.screenPaused {
			tick(it)
		}
		it.screenLastTick = time.Time{}
		if it.screenElapsed >= it.screenDuration() {
			expireScreenNotification(it)
		}
	}
	if paused {
		for _, it := range vis {
			if !nc.screenPaused {
				tick(it)
				if dur := it.screenDuration(); it.screenElapsed >= dur {
					it.screenElapsed = max(0, dur-pausedNotificationMinRemaining)
				}
			}
			it.screenLastTick = time.Time{}
		}
		nc.screenPaused = true
		return 0
	}
	nc.screenPaused = false
	for _, it := range vis {
		tick(it)
		it.screenLastTick = now
		if it.screenElapsed >= it.screenDuration() {
			expireScreenNotification(it)
		}
	}
	remList := nc.screenItems()
	if len(remList) == 0 {
		nc.resetStackExpansion()
		return 0
	}
	var nextWake time.Duration
	for _, it := range remList[:min(len(remList), maxVisible)] {
		if it.screenLastTick.IsZero() {
			it.screenLastTick = now
		}
		rem := it.screenDuration() - it.screenElapsed
		if rem <= 0 {
			expireScreenNotification(it)
		} else if nextWake == 0 || rem < nextWake {
			nextWake = rem
		}
	}
	return nextWake
}

func (nc *notificationCenter) filterItems(pred func(*studioNotification) bool) []*studioNotification {
	out := []*studioNotification{}
	for _, it := range nc.items {
		if pred(it) {
			out = append(out, it)
		}
	}
	return out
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
		if !it.Handled && !it.NeedsDecision {
			it.Read = true
		}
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
	if title != nc.lastWindowTitle {
		nc.lastWindowTitle = title
		if s.win != nil {
			s.win.SetTitle(title)
		}
	}
}

func runTaskCompletedCleanly(errVal *core.ApiError, exit *core.RunExit) bool {
	return errVal == nil && (exit == nil || (exit.ExitCode == 0 && (exit.Completeness == nil || *exit.Completeness == "complete")))
}

func isAttentionCoreEvent(event core.Event) bool {
	switch event.Type {
	case "engine.state":
		p, ok := decodeEventData[struct {
			Engine struct {
				State   string `json:"state"`
				SweepID string `json:"sweep_id"`
			} `json:"engine"`
		}](event.Data)
		return ok && (p.Engine.State == "orphaned" || (p.Engine.State == "failed" && strings.TrimSpace(p.Engine.SweepID) == ""))
	case "run.state":
		p, ok := decodeEventData[struct {
			Task struct {
				State   string         `json:"state"`
				SweepID string         `json:"sweep_id"`
				Exit    *core.RunExit  `json:"exit"`
				Error   *core.ApiError `json:"error"`
			} `json:"task"`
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

func decodeEventData[T any](raw json.RawMessage) (T, bool) {
	var v T
	return v, json.Unmarshal(raw, &v) == nil
}

func (s *viewState) pushActionNotification(key, title, body string, kind design.StateKind, needsDecision bool, actionLabel string, onClick func()) {
	n := studioNotification{Key: key, Title: title, Body: body, Kind: kind, NeedsDecision: needsDecision}
	if actionLabel != "" && onClick != nil {
		n.Primary = &notificationAction{Label: actionLabel, OnClick: onClick}
	}
	s.pushNotification(n)
}

func (s *viewState) pushNavNotification(key, title, body string, kind design.StateKind, needsDecision bool, actionLabel, page string) {
	s.pushActionNotification(key, title, body, kind, needsDecision, actionLabel, func() { s.navigateTo(page, "") })
}

func (s *viewState) ingestCoreEvents(events []core.Event) {
	syncRuns, syncDownloads, syncChecks, syncChat, deltaOnly, deltaSess := false, false, false, false, true, ""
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
		}
		s.ingestCoreEvent(ev)
	}
	s.syncPostEventCaches(syncRuns, syncDownloads, syncChecks, syncChat, deltaSess)
}

func (s *viewState) syncPostEventCaches(syncRuns, syncDownloads, syncChecks, syncChat bool, deltaSess string) {
	if syncRuns {
		s.syncLiveRunState()
	}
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
		if !applied {
			s.applyChatSnapshot(s.service.ChatSnapshot())
		}
	}
	if syncDownloads {
		s.downloadEventGen.Add(1)
		s.downloads = s.service.Downloads()
	}
	if syncRuns || syncDownloads {
		s.updateState.Workloads = s.service.ActiveUpdateWorkloads()
	}
	if syncChecks {
		s.checks = s.service.EngineChecks()
	}
}

func (s *viewState) syncLiveRunState() {
	if s.service == nil {
		return
	}
	s.tasks = s.service.RunTasks()
	s.syncLiveSpeedCurrent(s.tasks)
	prevID := ""
	if s.activeRunDetail != nil {
		prevID = s.activeRunDetail.Task.TaskId
	}
	if active := activeRunTask(s.tasks); active != nil {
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
				s.device.Snapshot, s.device.CapturedAt, s.device.HostMemoryCapturedAt = p.Snapshot, p.CapturedAt, nil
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
			s.device.Snapshot, s.device.HostMemoryCapturedAt = p.Snapshot, p.HostMemoryCapturedAt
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
		if p, ok := decodeEventData[struct{ ID string }](event.Data); ok && strings.TrimSpace(p.ID) != "" {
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
				TaskId     string         `json:"task_id"`
				Kind       string         `json:"kind"`
				State      string         `json:"state"`
				SweepID    string         `json:"sweep_id"`
				Bundle     *string        `json:"bundle"`
				AutoReport bool           `json:"auto_report"`
				Exit       *core.RunExit  `json:"exit"`
				Error      *core.ApiError `json:"error"`
			} `json:"task"`
		}](event.Data)
		if !ok || !terminal(p.Task.State) || strings.TrimSpace(p.Task.SweepID) != "" || p.Task.State == "cancelled" {
			return
		}
		t := p.Task
		cleanDone := runTaskCompletedCleanly(t.Error, t.Exit)
		if (t.State == "done" && t.AutoReport && cleanDone) || s.onAnyPage("benchmarks") {
			return
		}
		name := l10n.TR("desktop.notif.run.name_default")
		if t.Kind == "context_speed" {
			name = l10n.TR("common.context_speed")
		} else if strings.TrimSpace(emptyText(t.Bundle)) != "" {
			name = l10n.TRf("desktop.notif.run.name_bundle", "bundle", *t.Bundle)
		}
		if t.State == "done" && cleanDone {
			s.pushActionNotification("run:"+t.TaskId+":done", l10n.TRf("desktop.notif.run.done.title", "name", name), l10n.TR("notif.run.done.body"), design.StateSuccess, false, l10n.TR("notif.action.view_details"), func() {
				if t.Kind == "context_speed" {
					s.openSpeed(t.TaskId)
				} else {
					s.navigateTo("benchmarks", "")
					s.selectTask(t.TaskId)
				}
			})
		} else if t.State == "done" || t.State == "failed" {
			suffix := pick(t.State == "failed", ":failed", ":incomplete")
			s.pushActionNotification("run:"+t.TaskId+suffix, l10n.TRf("desktop.notif.run.failed.title", "name", name), l10n.TR("notif.run.failed.body"), design.StateDanger, true, l10n.TR("notif.action.troubleshoot"), func() {
				s.navigateTo("benchmarks", "")
				if t.Kind != "context_speed" {
					s.selectTask(t.TaskId)
				}
			})
		}
	case "sweep.updated":
		p, ok := decodeEventData[struct{ ID, State, Label string }](event.Data)
		if !ok || strings.TrimSpace(p.ID) == "" {
			return
		}
		sid, lbl := strings.TrimSpace(p.ID), strings.TrimSpace(p.Label)
		if p.State == core.SweepStateRunning || p.State == core.SweepStateCompleted || p.State == core.SweepStateCancelled {
			s.dismissNotificationByKey("sweep:" + sid + ":interrupted")
		}
		if s.onAnyPage("benchmarks") {
			return
		}
		if p.State == core.SweepStateCompleted {
			s.pushActionNotification("sweep:"+sid+":done", l10n.TR("desktop.notif.sweep.done.title"), pick(lbl != "", l10n.TRf("notif.sweep.done.body_label", "label", lbl), l10n.TR("notif.sweep.done.body")), design.StateSuccess, false, l10n.TR("notif.action.view_details"), func() { s.navigateTo("benchmarks", ""); s.openSweep(sid) })
		} else if p.State == core.SweepStateInterrupted {
			s.pushActionNotification("sweep:"+sid+":interrupted", l10n.TR("desktop.notif.sweep.interrupted.title"), pick(lbl != "", l10n.TRf("notif.sweep.interrupted.body_label", "label", lbl), l10n.TR("notif.sweep.interrupted.body")), design.StateWarning, true, l10n.TR("notif.action.troubleshoot"), func() { s.navigateTo("benchmarks", ""); s.openSweep(sid) })
		}
	case "download.state":
		if p, ok := decodeEventData[struct{ Task core.DownloadTask }](event.Data); ok {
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
		sk := cmp.Or(strings.TrimSpace(p.Engine.ServiceID), "default")
		failK, orphK := "engine:failed:"+sk, "engine:orphaned:"+sk
		switch p.Engine.State {
		case "running":
			if s.engineStartToastID != "" {
				s.resolveProgressToast(s.engineStartToastID, l10n.TR("common.engine_ready"), "", nil)
				s.engineStartToastID = ""
			}
			s.dismissNotificationByKey(failK)
			s.dismissNotificationByKey(orphK)
		case "stopped":
			if s.engineStartToastID != "" {
				s.enqueueToast(toastSpec{ID: s.engineStartToastID, CloseOnly: true})
				s.engineStartToastID = ""
			}
			s.dismissNotificationByKey(orphK)
		case "failed":
			hadStart := s.engineStartToastID != ""
			if hadStart {
				s.failProgressToast(s.engineStartToastID, l10n.TR("engine.toast.start_failed"))
				s.engineStartToastID = ""
			}
			if hadStart || strings.TrimSpace(p.Engine.SweepID) != "" || s.onAnyPage("services") {
				return
			}
			toModels := p.Engine.Origin == core.EngineOriginStandalone && s.engineState.State != "failed" && len(s.exitedNotices) == 0 && len(s.standalone.lastErrors) > 0
			s.pushNavNotification(failK, l10n.TR("desktop.notif.engine.failed.title"), l10n.TR("notif.engine.failed.body"), design.StateDanger, true, l10n.TR(pick(toModels, "common.action.open_models", "sidebar.status.open_services")), pick(toModels, "models", "services"))
		case "orphaned":
			if !s.onAnyPage("services") {
				s.pushNavNotification(orphK, l10n.TR("desktop.notif.engine.orphaned.title"), l10n.TR("notif.engine.orphaned.body"), design.StateWarning, true, l10n.TR("notif.action.resolve"), "services")
			}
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
		if p.Engine != s.engine || p.Eligibility.State != core.EngineCheckIneligible {
			return
		}
		rk := cmp.Or(strings.TrimSpace(p.Eligibility.Reason), "ineligible")
		if nc.notifiedIneligible[p.Engine] == rk {
			return
		}
		setMap(&nc.notifiedIneligible, p.Engine, rk)
		if s.remoteView() || !s.onAnyPage("engines") {
			s.pushNavNotification("engine-check:"+p.Engine, l10n.TR("notif.engine_check.ineligible.title"), l10n.TRf("notif.engine_check.ineligible.body", "engine", p.Engine, "reason", human(p.Eligibility.Reason)), design.StateWarning, true, l10n.TR("notif.action.view_engines"), "engines")
		}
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
	kind, key := pick(failed, design.StateDanger, design.StateSuccess), "dl:"+task.TaskId+":"+task.State
	if task.Kind == "engine_update" {
		target := cmp.Or(strings.TrimSpace(task.DisplayName), strings.TrimSpace(task.OutName))
		s.pushNavNotification(key, l10n.TR(pick(failed, "notif.engine_update.failed.title", "notif.engine_update.done.title")), l10n.TRf(pick(failed, "notif.engine_update.failed.body", "notif.engine_update.done.body"), "target", target), kind, failed, l10n.TR("notif.action.view_engines"), "engines")
		return
	}
	if !failed {
		s.pushDownloadDoneNotification(key, task)
		return
	}
	if task.Kind == "polystrata" {
		s.pushNavNotification(key, l10n.TR("desktop.notif.download.polystrata.failed.title"), l10n.TRf("notif.download.polystrata.failed.body", "label", cmp.Or(strings.TrimSpace(task.DisplayName), "PolyStrata")), kind, true, l10n.TR("notif.action.view_and_retry"), "engines")
		return
	}
	kl, page := l10n.TR(pick(isEng, "common.engine", "common.model")), pick(isEng, "engines", "models")
	target := kl
	if name := cmp.Or(strings.TrimSpace(task.DisplayName), strings.TrimSpace(task.OutName)); name != "" {
		target = l10n.TRf("desktop.notif.download.target", "kind", kl, "name", name)
	}
	s.pushNavNotification(key, l10n.TRf("desktop.notif.download.failed.title", "kind", kl), l10n.TRf("notif.download.failed.body", "target", target), kind, true, l10n.TR("notif.action.view_and_retry"), page)
}

// --- Notification Overlay Stack & Cards ---

type notifOverlayState struct {
	tick          *ui.Signal[uint64]
	enteredKeys   map[string]struct{}
	clearShown    bool
	pendingBump   bool
	pressObserved bool
}

func notifOverlayStateFor() *notifOverlayState {
	st := pageWindowState("pages.notif_overlay", func() notifOverlayState {
		return notifOverlayState{tick: ui.NewSignal(uint64(0)), enteredKeys: map[string]struct{}{}}
	})
	if st == nil {
		return &notifOverlayState{tick: ui.NewSignal(uint64(0)), enteredKeys: map[string]struct{}{}}
	}
	if st.tick == nil {
		st.tick = ui.NewSignal(uint64(0))
	}
	if st.enteredKeys == nil {
		st.enteredKeys = map[string]struct{}{}
	}
	return st
}

func (st *notifOverlayState) bump() {
	if st != nil && st.tick != nil {
		st.pendingBump = false
		st.tick.Update(func(n uint64) uint64 { return n + 1 })
	}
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
	if !st.pressObserved {
		st.pressObserved = true
		wp, hub := weak.Make(c), activeWindowHub()
		c.Post(func() {
			if wp.Value() == nil {
				return
			}
			flush := func() {
				if ctx := wp.Value(); ctx != nil {
					ctx.Post(func() {
						if ctx2 := wp.Value(); ctx2 != nil {
							ctx2.Post(func() {
								if st.pendingBump && !hub.isPressHeld() {
									st.bump()
								}
							})
						}
					})
				}
			}
			design.AddWindowInputObserver(func(ev ui.InputEvent) {
				if ev.Kind == ui.InputPointerUp {
					flush()
				}
			})
			design.AddWindowLeaveObserver(flush)
		})
	}
	wp := weak.Make(c)
	c.Post(func() {
		if wp.Value() != nil {
			apply()
		}
	})
}

func scheduleNotifRefresh(c *ui.Context, st *notifOverlayState, wait time.Duration) {
	if c != nil && st != nil && st.tick != nil && wait > 0 {
		wp := weak.Make(c)
		ui.OnCleanup(c.After(wait, func() { st.bumpAsync(wp.Value()) }))
	}
}

func estimateNotificationCardHeight(item *studioNotification, cardWidth float32) float32 {
	if item == nil {
		return 84
	}
	t := design.TokensOf()
	textW, h := max(float32(140), cardWidth-t.Card.Padding*2-32-t.Space.Rel.Tight), float32(58)
	if item.Body != "" {
		h += max(captionLineHeight(), measureMultiLineHeight(item.Body, t.Type.Caption, textW, 3))
		if textExceedsMaxLines(item.Body, t.Type.Caption, textW, 3) {
			h += t.Control.XS + 2
		}
	}
	if item.Primary != nil || item.Secondary != nil {
		h += 38
	}
	return h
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
	topInset := sidebar.HeaderHeight() + t.Space.Rel.Group
	cardWidth := min(float32(344), max(240, currentWindowSize().Width-32))
	st, owner := notifOverlayStateFor(), activeFrameViewState()

	ui.Overlay(func() {
		ui.Box().Key("studio-notif-overlay").Lang(uiLang()).Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Align(style.End), style.Justify(style.Start), style.Padding(topInset, t.Space.Inset.Surface, t.Space.Inset.Surface, t.Space.Inset.Surface)).PassThrough(true).Children(func() {
			ui.DynamicOn(st.tick.Get, func(_ uint64) {
				if owner != nil {
					defer owner.bindFrameViewState()()
				}
				s.renderNotifOverlayStack(st, cardWidth, reduced)
			})
		})
	})
}

func (s *viewState) renderNotifOverlayStack(st *notifOverlayState, cardWidth float32, reduced bool) {
	c, nc := ui.Current(), s.notifications()
	screen, coord := nc.screenItems(), design.SyncHoverCoordinator()
	hovPtr := pageWindowState("notif-stack-hovered", func() bool { return false })
	focPtr := pageWindowState("notif-stack-focused", func() bool { return false })
	if len(screen) == 0 {
		if hovPtr != nil {
			*hovPtr = false
		}
		if focPtr != nil {
			*focPtr = false
		}
		clear(st.enteredKeys)
		st.clearShown = false
		nc.resetStackExpansion()
		nc.screenPaused = false
		ui.Box().Key("studio-notif-stack").Style(style.Width(cardWidth), style.Height(0)).PassThrough(true)
		return
	}
	now, stack, wp := design.FrameNow(), ui.Box().Key("studio-notif-stack").Style(style.Width(cardWidth)).PassThrough(true), weak.Make(c)
	if hovPtr != nil {
		stack.OnHover(func(in bool) {
			if *hovPtr != in {
				*hovPtr = in
				st.bumpAsync(wp.Value())
			}
		})
	}
	if focPtr != nil {
		watchChanges(stack.FocusWithin, func(f, _ bool) {
			if *focPtr != f {
				*focPtr = f
				st.bumpAsync(wp.Value())
			}
		})
	}
	stackHov, stackFoc := hovPtr != nil && *hovPtr, focPtr != nil && *focPtr
	if !stackHov {
		nc.hoverSuppressed, nc.hoverEnteredAt = false, time.Time{}
	} else if !nc.wasStackHovered {
		nc.hoverEnteredAt = now
	}
	if !stackFoc {
		nc.focusEnteredAt = time.Time{}
	} else if !nc.wasStackFocused {
		nc.focusEnteredAt = now
	}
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
			if stackHov {
				if wait := design.CardOpenDelay - now.Sub(nc.hoverEnteredAt); wait > 0 {
					scheduleNotifRefresh(c, st, wait)
				} else if !coord.IsFast(now) {
					nc.hoverExpanded = true
				}
			}
			if !nc.hoverExpanded && stackFoc {
				if wait := design.CardOpenDelay - now.Sub(nc.focusEnteredAt); wait > 0 {
					scheduleNotifRefresh(c, st, wait)
				} else {
					nc.hoverExpanded = true
				}
			}
		}
		if nc.hoverExpanded || nc.tappedExpanded {
			if stackHov || stackFoc {
				nc.engagedInExpanded, nc.graceStartedAt = true, time.Time{}
			} else if nc.engagedInExpanded {
				if nc.graceStartedAt.IsZero() {
					nc.graceStartedAt = now
				}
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
	screen = nc.screenItems()
	if len(screen) == 0 {
		clear(st.enteredKeys)
		st.clearShown = false
		nc.resetStackExpansion()
		stack.Style(style.Height(0)).PassThrough(true)
		return
	}
	vis = screen[:min(len(screen), maxVisibleScreenNotifications)]
	n := len(vis)
	expanded = n > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	if n <= 1 {
		nc.collapseStack()
	}
	activeIDs := map[string]bool{}
	for _, it := range vis {
		activeIDs[it.ID] = true
	}
	for id := range st.enteredKeys {
		if !activeIDs[id] {
			delete(st.enteredKeys, id)
		}
	}
	heights, roots, t := make([]float32, n), make([]ui.Element, n), design.TokensOf()
	stack.Children(func() {
		for i := n - 1; i >= 0; i-- {
			item, depth := vis[i], i
			_, seen := st.enteredKeys[item.ID]
			st.enteredKeys[item.ID] = struct{}{}
			attrs := []style.Attr{
				style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0),
				style.Radius(t.Radius.Surface), style.Background(t.Color.Elevated), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault),
				style.Overflow(style.Clip), style.Origin(0.5, 0),
			}
			if !design.MotionInstant() {
				if reduced {
					attrs = append(attrs, style.Exit(style.Opacity(0)), ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.MotionDuration(design.CardEnterDuration), Ease: ui.EaseOut}, ExitDuration: design.MotionDuration(design.CardExitDuration), Colors: true, Opacity: true}))
				} else {
					attrs = append(attrs, style.Exit(style.X(48), style.Opacity(0)), ui.Animate(&ui.Transition{Animation: design.ToastSpring(), ExitDuration: design.MotionToast.Dur(design.MotionToast.Tokens().Exit), ExitEase: design.MotionEaseIn, Height: true, Shadow: true, Opacity: true, Pose: true}))
				}
			}
			root := ui.Box().Key("notif-card-" + item.ID).Style(attrs...).Role(ui.RoleStatus).Label(item.Title).OnHover(func(bool) {})
			if !seen {
				design.EdgeEntrance(root, -1)
			}
			if expanded {
				design.ApplyShadow(root, t.Elevation.XS)
			} else if depth == 0 {
				design.ApplyShadow(root, t.Elevation.LG)
			} else {
				root.Style(style.Shadow(style.BoxShadow{}))
			}
			if !expanded {
				id := item.ID
				root.OnShortcut(0, ui.KeyEscape, func() { s.dismissNotification(id); s.notify() })
			}
			root.Children(func() {
				expandable := n > 1 && !expanded && depth == 0
				ba := []style.Attr{style.Width(style.Fill), style.Padding(t.Card.Padding), style.Gap(t.Space.Rel.Tight)}
				if expandable {
					ba = append(ba, style.Radius(max(4, t.Radius.Surface-1)))
				}
				body := ui.Column().Style(ba...)
				if expandable {
					exp := func() {
						nc.tappedExpanded, nc.engagedInExpanded, nc.hoverSuppressed, nc.graceStartedAt = true, true, false, time.Time{}
						st.bump()
					}
					body.Role(ui.RoleButton).Label(item.Title).FocusRingOffset(-2).Focusable().OnClick(exp).OnShortcut(0, ui.KeyEnter, exp)
				}
				body.Children(func() { s.notificationCardInner(item, true) })
				if h := body.LayoutBounds().H; h > 0 {
					heights[depth] = h
				}
			})
			roots[depth] = root
		}
		if expanded && n > 0 {
			ee := pick(reduced, style.Opacity(0), style.Of(style.Opacity(0), style.Y(-4)))
			ca := []style.Attr{style.Position(style.Absolute), style.Left(0), style.Right(0), style.Justify(style.End), style.Exit(ee), ui.Animate(&ui.Transition{Animation: design.ToastSpring(), ExitDuration: design.CardExitDuration, Colors: reduced, Opacity: true, Pose: true})}
			if !st.clearShown {
				ca = append(ca, style.Enter(ee))
			}
			st.clearShown = true
			roots = append(roots, ui.Row().Key("notif-clear-all").Style(ca...).PassThrough(true).Children(func() {
				inlineButton(design.ButtonGhost, tr("notif.clear_all")).OnClick(func() { s.clearNotifications(true); s.notify() })
			}))
		} else {
			st.clearShown = false
		}
	})
	front := heights[0]
	if front <= 0 && n > 0 {
		front = estimateNotificationCardHeight(vis[0], cardWidth)
	}
	var offset float32
	for i := range n {
		h := pick(heights[i] > 0, heights[i], estimateNotificationCardHeight(vis[i], cardWidth))
		pose := style.Transform{Y: offset}
		offset += h + 8
		if i > 0 && !expanded {
			pose = style.Transform{Y: 12 * float32(i), Scale: pick(reduced, float32(1), 1-0.05*float32(i))}
			if front > 0 {
				roots[i].Style(style.Height(front))
			}
		}
		roots[i].Style(style.Pose(pose))
	}
	stackH := front + 12*float32(max(0, n-1))
	if expanded {
		if len(roots) > n {
			roots[n].Style(style.Pose(style.Transform{Y: max(0, offset)}))
		}
		stackH = max(0, offset) + 32
	}
	stack.Style(style.Height(stackH))
}

func (s *viewState) notificationCardInner(item *studioNotification, onScreen bool) {
	t, scale := design.TokensOf(), design.StateScale(item.Kind)
	innerR := pick(onScreen, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding), design.ConcentricRadius(design.ConcentricRadius(t.Radius.Surface, t.Space.Rel.Tight), t.Space.Rel.Group))
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Box().Style(style.Width(32), style.Height(32), style.Radius(innerR), style.NoShrink(true), style.Background(scale.SubtleBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			design.Icon(defaultStateIcon(item.Kind)).Style(style.Width(16), style.Height(16), style.TextColor(scale.Fg)).Role(ui.RoleNone)
		})
		vGrow(t.Space.Rel.Atomic, func() {
			hRow(t.Space.Rel.Tight, func() {
				design.TooltipIfTruncated(ui.Text(item.Title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)), item.Title, item.Title, t.Type.Body, true)
				hShrink(t.Space.Rel.Atomic, func() {
					ui.Row().Style(style.MinWidth(tabularSampleWidth("12-30 23:59", t.Type.Caption, 400)), style.Justify(style.End), style.NoShrink(true)).Children(func() {
						mutedNum(relativeNotificationTimeFor(design.ContextLocale(), item.CreatedAt)).Style(style.SingleLine(true), style.NoShrink(true))
					})
					closeBtn := design.Button("", design.ButtonGhost).Style(style.Width(24), style.Height(24), style.Padding(0), style.Radius(t.Radius.Full), style.NoShrink(true)).Label(trf("notif.dismiss_title", "title", item.Title))
					closeBtn.Children(func() {
						design.Icon(remixicon.X).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
					})
					design.Tooltip(closeBtn, tr("notif.dismiss"))
					closeBtn.OnClick(func() { s.dismissNotification(item.ID); s.notify() })
				})
			})
			if item.Body != "" {
				bodyHost := ui.Column().Key("notif-body-"+item.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition())
				expBody := pageWindowState("notif-body-expanded-"+item.ID, func() bool { return false })
				if expBody == nil {
					v := false
					expBody = &v
				}
				fbW := max(float32(140), float32(344)-t.Card.Padding*2-32-t.Space.Rel.Tight)
				if onScreen {
					if ww := currentWindowSize().Width; ww > 0 {
						fbW = max(float32(140), min(float32(344), max(240, ww-32))-t.Card.Padding*2-32-t.Space.Rel.Tight)
					}
				} else if ew := estimatedContentWidth(); ew > 0 {
					fbW = max(float32(140), ew-t.Space.Rel.Group*2-32-t.Space.Rel.Tight)
				}
				needsToggle := textExceedsMaxLines(item.Body, t.Type.Caption, containerWidth(bodyHost, fbW), 3)
				var overlaySt *notifOverlayState
				if onScreen {
					overlaySt = notifOverlayStateFor()
				}
				bodyHost.Children(func() {
					ba := []style.Attr{style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0)}
					if !*expBody {
						ba = append(ba, style.MaxLines(3))
					}
					trunc := prettyText(item.Body).Style(ba...).Truncated()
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
			}
			if item.Secondary != nil || item.Primary != nil {
				dialogActionsRow(func() {
					for _, pair := range []struct {
						a       *notificationAction
						primary bool
					}{{item.Secondary, false}, {item.Primary, true}} {
						if pair.a == nil {
							continue
						}
						act, prim := pair.a, pair.primary
						sizedButton(pick(prim, design.ButtonPrimary, design.ButtonSecondary), design.SizeSM, act.Label).OnClick(func() {
							s.dismissNotification(item.ID)
							if prim && !onScreen {
								s.notifications().bellOpen = false
							}
							if act.OnClick != nil {
								act.OnClick()
							}
							s.notify()
						})
					}
				}).Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
			}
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
	switch n := utf8.RuneCountInString(strings.TrimSpace(title)); {
	case n <= 10:
		return 2000 * time.Millisecond
	case n <= 20:
		return 2600 * time.Millisecond
	default:
		return 3200 * time.Millisecond
	}
}

func (s *viewState) enqueueToast(spec toastSpec) {
	if strings.TrimSpace(spec.Title) != "" || spec.CloseOnly {
		s.pendingToasts = append(s.pendingToasts, spec)
		if !s.flushingToasts && safeCurrentContext() != nil && activeFrameViewState() == nil {
			s.flushToasts()
		}
	}
}
func (s *viewState) enqueueSimpleToast(id string, kind toastKind, title string, duration time.Duration) {
	if title = strings.TrimSpace(title); title != "" {
		s.enqueueToast(toastSpec{ID: cmp.Or(id, "studio-status-toast"), Kind: kind, Title: title, Duration: duration})
	}
}
func (s *viewState) enqueueStatusToast(title string) {
	if title = strings.TrimSpace(title); title != "" {
		s.enqueueToast(toastSpec{ID: "studio-status-toast", Kind: toastKindStatus, Title: title, Duration: statusToastDuration(title)})
	}
}
func (s *viewState) enqueueErrorToast(title string) {
	if title = strings.TrimSpace(title); title != "" {
		s.recordFeedbackEventForNode(s.requestedNodeID(), "toast.error", "")
		s.enqueueToast(toastSpec{ID: "studio-error-toast", Kind: toastKindDanger, Title: title, Duration: 4 * time.Second})
	}
}
func (s *viewState) enqueueActionToast(id, title, actionLabel, restoredTitle string, duration time.Duration, onAction func()) {
	if duration < 5*time.Second {
		duration = 6 * time.Second
	}
	s.enqueueToast(toastSpec{ID: cmp.Or(id, "studio-action-toast"), Kind: toastKindAction, Title: strings.TrimSpace(title), Action: actionLabel, OnAction: onAction, RestoredTitle: strings.TrimSpace(restoredTitle), Duration: duration})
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
	reduced bool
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
	if st := toastRenderDataStore(); st != nil {
		st.byID[id] = data
	}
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
	queue := s.pendingToasts
	s.pendingToasts = nil
	now := design.FrameNow()
	for _, spec := range queue {
		if spec.CloseOnly {
			c.CloseToast(spec.ID)
			deleteToastRenderDataIfPhase(spec.ID, 0)
			if s.activeToastID == spec.ID {
				s.activeToastID = ""
			}
			continue
		}
		if s.activeToastID != "" && s.activeToastID != spec.ID {
			c.CloseToast(s.activeToastID)
		}
		s.activeToastID = spec.ID
		s.toastPhase++
		phase, timeout := s.toastPhase, cmp.Or(spec.Duration, statusToastDuration(spec.Title))
		var onAction func()
		if spec.OnAction != nil {
			sc := spec
			onAction = func() {
				sc.OnAction()
				if sc.RestoredTitle != "" {
					s.enqueueToast(toastSpec{ID: sc.ID, Kind: toastKindStatus, Title: sc.RestoredTitle, Duration: 1500 * time.Millisecond, Phase: 1})
					s.flushToasts()
				}
			}
		}
		setToastRenderData(spec.ID, toastRenderData{spec.ID, spec.Kind, phase, now, timeout, spec.Kind == toastKindAction || spec.Action != "", spec.FromProgress})
		idCopy := spec.ID
		c.AddToast(ui.Toast{ID: spec.ID, Title: spec.Title, Timeout: timeout, Action: spec.Action, OnAction: onAction, OnClose: func() { deleteToastRenderDataIfPhase(idCopy, phase) }})
	}
}

func studioToasts() {
	st := toastRenderDataStore()
	curTheme, curTokens := currentTheme(), design.TokensOf()
	baseKey, _ := design.CurrentTokensCacheKey()
	curKey := toastThemeKey{TokensCacheKey: baseKey, reduced: currentPreferences().ReduceMotion}
	var themeSig *ui.Signal[*ui.Theme]
	var tokensSig *ui.Signal[design.Tokens]
	var themeKeySig *ui.Signal[toastThemeKey]
	if st == nil {
		themeSig, tokensSig, themeKeySig = ui.NewSignal(curTheme).OwnedWrite(), ui.NewSignal(curTokens).OwnedWrite(), ui.NewSignal(curKey).OwnedWrite()
	} else {
		if st.theme == nil {
			st.theme, st.tokens, st.themeKey = ui.NewSignal(curTheme).OwnedWrite(), ui.NewSignal(curTokens).OwnedWrite(), ui.NewSignal(curKey).OwnedWrite()
		} else if st.themeKey.Peek() != curKey {
			st.theme.Set(curTheme)
			st.tokens.Set(curTokens)
			st.themeKey.Set(curKey)
		}
		themeSig, tokensSig, themeKeySig = st.theme, st.tokens, st.themeKey
		if st.viewportMounted {
			return
		}
		st.viewportMounted = true
	}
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
		interactive := data.ShowClose || parts.Action != ""
		if interactive {
			interactiveToasts.Update(func(n int) int { return n + 1 })
			ui.OnCleanup(func() { interactiveToasts.Update(func(n int) int { return max(0, n-1) }) })
		}
		hovered := ui.NewSignal(false)
		if interactive {
			parts.Root.OnHover(func(in bool) { hovered.Set(in) })
		} else {
			parts.Root.IgnoreInput(true)
		}
		pausedFn := func() bool { return interactive && (hovered.Get() || parts.Root.FocusWithin()) }
		cd := &toastCountdownState{phase: data.Phase, lastFrame: design.FrameNow()}
		pill := parts.Root.Style(
			style.MaxWidth(560), style.Overflow(style.Clip), style.BorderWidth(1), style.Origin(0.5, 0),
			pick(reduced, style.Exit(style.Opacity(0)), style.Exit(style.Y(-6), style.Scale(0.96), style.Opacity(0))),
			ui.Animate(&ui.Transition{
				Animation:    ui.Animation{Duration: design.MotionDuration(pick(reduced, design.ToastReducedDuration, design.ToastResizeDuration)), Ease: toastResizeEase},
				ExitDuration: design.MotionDuration(design.MotionToast.Tokens().Exit), ExitEase: ui.EaseIn,
				Position: !reduced, Width: true, Height: true, Colors: reduced, Opacity: true, Pose: !reduced,
			}),
			style.Dynamic(func() style.Attr {
				t := tokensSig.Get()
				sh := style.BoxShadow{}
				if s := t.Elevation.MD; s.Color.IsSet() && s.Color.A > 0 {
					sh = style.BoxShadow{X: s.X, Y: s.Y, Blur: s.Blur, Spread: s.Spread, Color: s.Color}
				}
				return style.Of(
					style.MinHeight(t.Control.MD+4),
					style.Padding(t.Space.Inset.NestedY, pick(interactive, t.Space.Inset.NestedY, t.Space.Inset.NestedX), t.Space.Inset.NestedY, t.Space.Inset.NestedY),
					style.Radius(t.Radius.Floating), style.Background(t.Color.Elevated), style.BorderColor(t.Color.BorderDefault), style.Shadow(sh),
				)
			}),
		)
		design.EdgeEntrance(pill, -1)
		ui.Themed(themeSig.Get).Style(style.Background(style.Transparent), style.MinWidth(0)).Children(func() {
			ui.DynamicOn(themeKeySig.Get, func(k toastThemeKey) {
				t := design.TokensOf()
				innerR, slotSize := design.ConcentricRadius(t.Radius.Floating, t.Space.Rel.Tight), max(float32(24), currentTheme().Rem(1.9))
				hCenter(t.Space.Rel.Tight, func() {
					ui.Box().Style(style.Width(slotSize), style.Height(slotSize), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						if data.Kind == toastKindProgress || ((data.Kind == toastKindStatus || data.Kind == toastKindDanger) && data.FromProgress) {
							bg, fg, pat := t.Color.Active.SubtleBg, t.Color.Active.Fg, dots.PatternOrbit
							if data.Kind == toastKindStatus {
								bg, fg, pat = t.Color.Success.SubtleBg, t.Color.Success.Fg, dots.PatternCheck
							} else if data.Kind == toastKindDanger {
								bg, fg, pat = t.Color.Danger.SubtleBg, t.Color.Danger.Fg, dots.PatternCross
							}
							ui.Box().Key("toast-dots-slot-"+data.ID).Style(style.Width(slotSize), style.Height(slotSize), style.Radius(innerR), style.Align(style.Center), style.Justify(style.Center), style.Background(bg)).Children(func() {
								design.DotStatusMorph("toast-dots-"+data.ID, pat, 16, fg, "")
							})
							return
						}
						slot := ui.Box().Key(fmt.Sprintf("toast-icon-%d-%d", data.Kind, data.Phase)).Style(style.Width(slotSize), style.Height(slotSize), style.Radius(innerR), style.Align(style.Center), style.Justify(style.Center))
						if data.Kind == toastKindAction {
							slot.Style(style.Background(t.Color.AccentSubtleBg)).Children(func() { studioCountdownRing(data, pausedFn, k.reduced, cd) })
							return
						}
						bg, fg, glyph := t.Color.Success.SubtleBg, t.Color.Success.Fg, remixicon.Check
						if data.Kind == toastKindDanger {
							bg, fg, glyph = t.Color.Danger.SubtleBg, t.Color.Danger.Fg, remixicon.CircleAlert
						} else if data.Kind == toastKindWarning {
							bg, fg, glyph = t.Color.Warning.SubtleBg, t.Color.Warning.Fg, remixicon.TriangleAlert
						}
						slot.Style(style.Background(bg)).Children(func() {
							design.Icon(glyph).Style(style.Width(14), style.Height(14), style.TextColor(fg)).Role(ui.RoleNone)
						})
					})
					body := ui.Row().Key(fmt.Sprintf("toast-body-%d", data.Phase)).Style(style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.MinWidth(0))
					design.ContentEntrance(body, design.MotionToast, 0, 6)
					body.Children(func() {
						design.TooltipIfTruncated(ui.Text(parts.Title).Style(style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MaxWidth(420), style.MinWidth(0), style.MaxLines(2)), parts.Title, parts.Title, t.Type.Body, false)
						if parts.Action != "" || data.ShowClose {
							hShrink(t.Space.Rel.Atomic, func() {
								if parts.Action != "" {
									applyHoverPressBg(parts.ActionButton().Style(style.MinHeight(t.Control.SM), style.Padding(0, t.Space.Inset.NestedX), style.Radius(innerR), style.Align(style.Center), style.Justify(style.Center)).Label(parts.Action), style.Transparent, t.Color.AccentSubtleBg, t.Color.AccentSelection, false).Children(func() {
										ui.Text(parts.Action).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Bold), style.TextColor(t.Color.Active.Fg), style.SingleLine(true))
									})
								}
								if data.ShowClose {
									cl := tr("common.toast.dismiss")
									cb := applyHoverPressBg(parts.CloseButton().Style(style.Width(t.Control.SM), style.Height(t.Control.SM), style.Radius(innerR), style.Align(style.Center), style.Justify(style.Center)).Label(cl), style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
									cb.Children(func() {
										design.Icon(remixicon.X).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
									})
									design.Tooltip(cb, cl)
								}
							})
						}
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
	c, t := ui.Current(), design.TokensOf()
	total := pick(data.Duration > 0, data.Duration, 6*time.Second)
	if cd == nil || cd.phase != data.Phase {
		cd = &toastCountdownState{phase: data.Phase, lastFrame: design.FrameNow()}
	}
	paused := ui.Untrack(pausedFn)
	if paused {
		cd.lastFrame = c.Now()
	}
	secsSig := ui.NewSignal(max(1, int(math.Ceil(max(0, total-cd.elapsed).Seconds()))))
	var cancel func()
	clearTimer := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
	}
	ui.OnCleanup(clearTimer)
	ringSize := max(float32(24), currentTheme().Rem(1.9))
	rad := ringSize/2 - 3.5
	ring := ui.Box().Style(style.Width(ringSize), style.Height(ringSize), style.Align(style.Center), style.Justify(style.Center))
	tickElapsed := func(now time.Time) {
		if !paused && !cd.lastFrame.IsZero() {
			if d := now.Sub(cd.lastFrame); d > 0 && d < 2*time.Second {
				cd.elapsed += d
			}
		}
		cd.lastFrame = now
	}
	var sched func()
	sched = func() {
		clearTimer()
		if !reduced || paused {
			return
		}
		rem := max(0, total-cd.elapsed)
		if rem <= 0 {
			return
		}
		secs := max(1, int(math.Ceil(rem.Seconds())))
		wait := rem - time.Duration(secs-1)*time.Second + 15*time.Millisecond
		if wait <= 0 {
			wait = 200 * time.Millisecond
		}
		cancel = c.After(wait, func() {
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
	if reduced {
		sched()
	}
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
		if !paused && rem > 0 && !reduced && !p.ReduceMotion() {
			p.RepaintNext()
		}
	}).Children(func() {
		ui.Textf("%d", secsSig).Style(style.FontSize(currentTheme().Rem(.80)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
	})
}
