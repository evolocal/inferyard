package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"strings"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const (
	maxVisibleScreenNotifications       = 2
	defaultNotificationScreenDuration   = 4500 * time.Millisecond
	attentionNotificationScreenDuration = 6500 * time.Millisecond
	pausedNotificationMinRemaining      = 500 * time.Millisecond
)

func notificationIsAttention(kind design.StateKind, needsDecision bool) bool {
	return needsDecision || kind == design.StateDanger || kind == design.StateWarning
}

type notificationAction struct {
	Label   string
	OnClick func()
}

type studioNotification struct {
	ID               string
	Key              string
	Title            string
	Body             string
	Kind             design.StateKind
	CreatedAt        time.Time
	AutoDismissAfter time.Duration
	NeedsDecision    bool
	VisibleOnScreen  bool
	Handled          bool
	Read             bool
	Announced        bool
	Secondary        *notificationAction
	Primary          *notificationAction
	screenElapsed    time.Duration
	screenLastTick   time.Time
}

func (n *studioNotification) screenDuration() time.Duration {
	if n.AutoDismissAfter > 0 {
		return n.AutoDismissAfter
	}
	if notificationIsAttention(n.Kind, n.NeedsDecision) {
		return attentionNotificationScreenDuration
	}
	return defaultNotificationScreenDuration
}

type notificationCenter struct {
	items              []*studioNotification
	nextID             uint64
	tappedExpanded     bool
	hoverExpanded      bool
	hoverSuppressed    bool
	engagedInExpanded  bool
	wasStackHovered    bool
	wasStackFocused    bool
	hoverEnteredAt     time.Time
	focusEnteredAt     time.Time
	graceStartedAt     time.Time
	screenPaused       bool
	bellOpen           bool
	lastWindowTitle    string
	notifiedIneligible map[string]string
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
	if mode == core.NotificationModeMuted {
		return
	}
	if mode == core.NotificationModeErrors && !notificationIsAttention(n.Kind, n.NeedsDecision) {
		return
	}
	nc := s.notifications()
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now()
	}
	if n.Key != "" {
		for _, existing := range nc.items {
			if existing.Key == n.Key && !existing.Handled {
				sameContent := existing.Title == n.Title && existing.Body == n.Body && existing.Kind == n.Kind
				existing.Title, existing.Body, existing.Kind, existing.CreatedAt = n.Title, n.Body, n.Kind, n.CreatedAt
				existing.AutoDismissAfter, existing.NeedsDecision, existing.Primary, existing.Secondary = n.AutoDismissAfter, n.NeedsDecision, n.Primary, n.Secondary
				if sameContent && !existing.VisibleOnScreen {
					s.syncWindowTitle()
					return
				}
				existing.VisibleOnScreen, existing.Read, existing.Announced = true, false, false
				existing.screenElapsed, existing.screenLastTick = 0, time.Time{}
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

func (s *viewState) dismissNotificationByKey(key string) {
	if key == "" {
		return
	}
	changed := false
	for _, item := range s.notifications().items {
		if item.Key == key && !item.Handled {
			markNotificationDone(item)
			changed = true
		}
	}
	if changed {
		s.syncWindowTitle()
	}
}

func markNotificationDone(item *studioNotification) {
	item.VisibleOnScreen, item.screenLastTick, item.Read, item.Handled = false, time.Time{}, true, true
}

func (s *viewState) dismissNotification(id string) {
	for _, item := range s.notifications().items {
		if item.ID == id {
			markNotificationDone(item)
			break
		}
	}
	s.syncWindowTitle()
}

func (nc *notificationCenter) hideScreenItems() {
	for _, item := range nc.items {
		item.VisibleOnScreen, item.screenLastTick = false, time.Time{}
	}
	nc.resetStackExpansion()
	nc.screenPaused = false
}

func (s *viewState) clearNotifications(screenOnly bool) {
	nc := s.notifications()
	for _, item := range nc.items {
		if !screenOnly || item.VisibleOnScreen {
			markNotificationDone(item)
		}
	}
	nc.resetStackExpansion()
	nc.screenPaused = false
	s.syncWindowTitle()
}

func (s *viewState) markAllNotificationsRead() { s.clearNotifications(false) }

func tickNotificationElapsed(item *studioNotification, now time.Time) {
	if !item.screenLastTick.IsZero() {
		if delta := now.Sub(item.screenLastTick); delta > 0 {
			item.screenElapsed += delta
		}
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
	visible := screen
	var hidden []*studioNotification
	if len(visible) > maxVisible {
		hidden, visible = visible[maxVisible:], visible[:maxVisible]
	}
	for _, item := range hidden {
		if !nc.screenPaused {
			tickNotificationElapsed(item, now)
		}
		item.screenLastTick = time.Time{}
		if item.screenElapsed >= item.screenDuration() {
			expireScreenNotification(item)
		}
	}
	if paused {
		for _, item := range visible {
			if !nc.screenPaused {
				tickNotificationElapsed(item, now)
				if dur := item.screenDuration(); item.screenElapsed >= dur {
					item.screenElapsed = max(0, dur-pausedNotificationMinRemaining)
				}
			}
			item.screenLastTick = time.Time{}
		}
		nc.screenPaused = true
		return 0
	}
	nc.screenPaused = false
	for _, item := range visible {
		tickNotificationElapsed(item, now)
		item.screenLastTick = now
		if item.screenElapsed >= item.screenDuration() {
			expireScreenNotification(item)
		}
	}
	remaining := nc.screenItems()
	if len(remaining) == 0 {
		nc.resetStackExpansion()
		return 0
	}
	if len(remaining) > maxVisible {
		remaining = remaining[:maxVisible]
	}
	var nextWake time.Duration
	for _, item := range remaining {
		if item.screenLastTick.IsZero() {
			item.screenLastTick = now
		}
		rem := item.screenDuration() - item.screenElapsed
		if rem <= 0 {
			expireScreenNotification(item)
			continue
		}
		if nextWake == 0 || rem < nextWake {
			nextWake = rem
		}
	}
	return nextWake
}

func expireScreenNotification(item *studioNotification) {
	item.VisibleOnScreen, item.screenLastTick = false, time.Time{}
	if !notificationIsAttention(item.Kind, item.NeedsDecision) {
		item.Read = true
	}
}

func (nc *notificationCenter) filterItems(pred func(*studioNotification) bool) []*studioNotification {
	out := []*studioNotification{}
	for _, item := range nc.items {
		if pred(item) {
			out = append(out, item)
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
	for _, item := range nc.items {
		if !item.Handled && !item.NeedsDecision {
			item.Read = true
		}
	}
}

func (s *viewState) visibleAttentionUnreadCount() int {
	if s.effectiveNotificationMode() == core.NotificationModeMuted {
		return 0
	}
	return s.notifications().attentionUnreadCount()
}

func (s *viewState) baseWindowTitle() string { return cmp.Or(s.windowTitle, "InferYard Studio") }

func (s *viewState) syncWindowTitle() {
	nc, title := s.notifications(), s.baseWindowTitle()
	if n := s.visibleAttentionUnreadCount(); n > 0 {
		title = fmt.Sprintf("(%d) %s", n, title)
	}
	if title == nc.lastWindowTitle {
		return
	}
	nc.lastWindowTitle = title
	if s.win != nil {
		s.win.SetTitle(title)
	}
}

func runTaskCompletedCleanly(errVal *core.ApiError, exit *core.RunExit) bool {
	if errVal != nil {
		return false
	}
	if exit == nil {
		return true
	}
	if exit.ExitCode != 0 {
		return false
	}
	return exit.Completeness == nil || *exit.Completeness == "complete"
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
		return ok && strings.TrimSpace(p.Task.SweepID) == "" &&
			(p.Task.State == "failed" || (p.Task.State == "done" && !runTaskCompletedCleanly(p.Task.Error, p.Task.Exit)))
	case "download.state":
		p, ok := decodeEventData[struct {
			Task struct {
				State string `json:"state"`
			} `json:"task"`
		}](event.Data)
		return ok && p.Task.State == "failed"
	case "sweep.updated":
		p, ok := decodeEventData[struct {
			State string `json:"state"`
		}](event.Data)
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
	switch diff := time.Since(at); {
	case diff < time.Minute:
		return l10n.T(locale, "notif.time.just_now")
	case diff < time.Hour:
		return l10n.Tf(locale, "common.time.minutes_ago", "count", int(diff.Minutes()))
	case diff < 24*time.Hour:
		return l10n.Tf(locale, "common.time.hours_ago", "count", int(diff.Hours()))
	default:
		return at.Format("01-02 15:04")
	}
}
