package pages

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	maxVisibleScreenNotifications       = 2
	defaultNotificationScreenDuration   = 4500 * time.Millisecond
	attentionNotificationScreenDuration = 6500 * time.Millisecond
	pausedNotificationMinRemaining      = 500 * time.Millisecond
)

func notificationIsAttention(kind stateKind, needsDecision bool) bool {
	return needsDecision || kind == stateDanger || kind == stateWarning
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
	Kind             stateKind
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
		if !nc.screenPaused && !item.screenLastTick.IsZero() {
			if delta := now.Sub(item.screenLastTick); delta > 0 {
				item.screenElapsed += delta
			}
		}
		item.screenLastTick = time.Time{}
		if item.screenElapsed >= item.screenDuration() {
			expireScreenNotification(item)
		}
	}
	if paused {
		for _, item := range visible {
			if !nc.screenPaused && !item.screenLastTick.IsZero() {
				if delta := now.Sub(item.screenLastTick); delta > 0 {
					item.screenElapsed += delta
					if dur := item.screenDuration(); item.screenElapsed >= dur {
						item.screenElapsed = max(0, dur-pausedNotificationMinRemaining)
					}
				}
			}
			item.screenLastTick = time.Time{}
		}
		nc.screenPaused = true
		return 0
	}

	nc.screenPaused = false
	for _, item := range visible {
		if !item.screenLastTick.IsZero() {
			if delta := now.Sub(item.screenLastTick); delta > 0 {
				item.screenElapsed += delta
			}
		}
		item.screenLastTick = now
		if item.screenElapsed >= item.screenDuration() {
			expireScreenNotification(item)
		}
	}

	remainingScreen := nc.screenItems()
	if len(remainingScreen) == 0 {
		nc.resetStackExpansion()
		return 0
	}
	if len(remainingScreen) > maxVisible {
		remainingScreen = remainingScreen[:maxVisible]
	}
	var nextWake time.Duration
	for _, item := range remainingScreen {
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

func (nc *notificationCenter) screenItems() []*studioNotification {
	out := []*studioNotification{}
	for _, item := range nc.items {
		if item.VisibleOnScreen && !item.Handled {
			out = append(out, item)
		}
	}
	return out
}

func (nc *notificationCenter) inboxItems() []*studioNotification {
	out := []*studioNotification{}
	for _, item := range nc.items {
		if !item.Handled {
			out = append(out, item)
		}
	}
	return out
}

func (nc *notificationCenter) unreadCount() int {
	count := 0
	for _, item := range nc.items {
		if !item.Read && !item.Handled {
			count++
		}
	}
	return count
}

func (nc *notificationCenter) attentionUnreadCount() int {
	count := 0
	for _, item := range nc.items {
		if !item.Read && !item.Handled && notificationIsAttention(item.Kind, item.NeedsDecision) {
			count++
		}
	}
	return count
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
		if !ok {
			return false
		}
		return p.Engine.State == "orphaned" || (p.Engine.State == "failed" && strings.TrimSpace(p.Engine.SweepID) == "")
	case "run.state":
		p, ok := decodeEventData[struct {
			Task struct {
				State   string         `json:"state"`
				SweepID string         `json:"sweep_id"`
				Exit    *core.RunExit  `json:"exit"`
				Error   *core.ApiError `json:"error"`
			} `json:"task"`
		}](event.Data)
		if !ok || strings.TrimSpace(p.Task.SweepID) != "" {
			return false
		}
		return p.Task.State == "failed" || (p.Task.State == "done" && !runTaskCompletedCleanly(p.Task.Error, p.Task.Exit))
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

func (s *viewState) notificationBell(maxCanvasWidth float32) {
	t, theme, nc := tokens(), currentTheme(), s.notifications()
	unread := s.visibleAttentionUnreadCount()
	label := pick(unread > 0, trf("notif.bell_unread", "count", unread), tr("notif.title"))
	ui.Column().Key("notification-bell").Style(style.NoShrink(true)).Children(func() {
		anchorAttrs := []style.Attr{
			style.Width(sidebarFooterIconSize),
			style.Height(sidebarFooterIconSize),
			style.Radius(t.Radius.Control),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Hover(style.Background(style.Palette.Text.Alpha(0.08))),
			style.Pressed(style.Background(style.Palette.Text.Alpha(0.14))),
		}
		if nc.bellOpen {
			anchorAttrs = append(anchorAttrs, style.Background(style.Palette.Text.Alpha(0.10)))
		}
		hoveredSig := ui.NewSignal(false)
		anchor := ui.ButtonBase().Style(anchorAttrs...).Label(label).OnHover(func(in bool) {
			hoveredSig.Set(in)
		})
		anchor.Children(func() {
			ui.Dynamic(func() {
				iconColor := pick(unread > 0 || nc.bellOpen || hoveredSig.Get(), t.Color.FgPrimary, t.Color.FgSecondary)
				remixicon.Icon(remixicon.Bell, 15, iconColor, anchor)
			})
			if unread > 0 {
				countText := pick(unread > 99, "99+", fmt.Sprintf("%d", unread))
				badgeBg := paletteFor(theme.Dark).Buttons.DangerSolid
				if badgeBg.A == 0 {
					badgeBg = t.Color.Danger.Solid
				}
				ui.Box().Style(style.Position(style.Absolute), style.Top(1), style.Right(1), style.MinWidth(14), style.Height(14), style.Padding(0, t.Space.Rel.Atomic), style.Radius(t.Radius.Full), style.Background(badgeBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Text(countText).Style(style.FontSize(theme.Rem(.68)), style.FontWeight(style.Bold), style.FontFeatures("tnum"), style.TextColor(solidContrastFg(badgeBg)), style.SingleLine(true))
				})
			}
		})
		anchor.OnClick(func() {
			next := !nc.bellOpen
			s.closeSidebarPopoversExcept(&nc.bellOpen)
			nc.bellOpen = next
			if next {
				nc.markPassiveRead()
				s.syncWindowTitle()
			}
			s.notify()
		})
		if !nc.bellOpen {
			studioTooltip(anchor, label)
		}
		popWidth := float32(344)
		if maxCanvasWidth > 0 {
			popWidth = min(popWidth, max(float32(200), maxCanvasWidth))
		}
		studioPopover(anchor, &nc.bellOpen, popoverMotion{kind: motionSubmenu, width: popWidth}, func(panel ui.Element) {
			panel.Style(
				style.Margin(0, 0, 0, t.Space.Rel.Group),
				style.Padding(0),
				style.Gap(0),
				style.Width(popWidth),
				style.MaxWidth(style.Percent(100)),
			).Label(tr("notif.list_label"))
			popoverBody(panel, func() { s.notificationInboxPanel() })
		}, ui.Placement{Side: ui.SideRight, Align: style.End, EdgeMargin: t.Space.Rel.Group})
	})
}

func (s *viewState) notificationInboxPanel() {
	t, inbox := tokens(), s.notifications().inboxItems()
	ui.Column().Key("notif-inbox-panel").Style(style.Width(style.Fill), style.MinHeight(140), sizeHeightTransition()).Children(func() {
		hRow(t.Space.Rel.Tight, func() {
			titleText := tr("notif.title")
			titleEl := ui.Text(titleText).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(3)
			studioTooltipIfTruncated(titleEl, titleText, titleText, t.Type.Body, true)
			if len(inbox) > 0 {
				inlineButton(design.ButtonGhost, tr("notif.mark_all_read")).OnClick(func() {
					s.markAllNotificationsRead()
					s.notify()
				})
			}
		}).Style(style.MinHeight(t.Control.SM), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface))
		cardDivider()
		if len(inbox) == 0 {
			ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(t.Space.Inset.Page, t.Space.Inset.Surface), style.Gap(t.Space.Rel.Tight)).Children(func() {
				ui.Box().Style(style.Width(36), style.Height(36), style.Radius(t.Radius.Full), style.Background(t.Color.Sunken), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					design.Icon(remixicon.Bell).Style(style.Width(16), style.Height(16), style.TextColor(t.Color.FgTertiary)).Role(ui.RoleNone)
				})
				secondaryCaption(tr("notif.empty"))
			})
			return
		}
		scrollHost := ui.Column().Key("notif-inbox-scroll-host").Style(style.Width(style.Fill), style.MaxHeight(380))
		var scrollSt *ui.ScrollState
		if slot := pageWindowState("notif-inbox-scroll-state", ui.NewScrollState); slot != nil {
			scrollSt = *slot
		}
		if scrollSt == nil {
			scrollSt = ui.NewScrollState()
		}
		scrollHost.Children(func() {
			sc := ui.ScrollView().Key("notif-inbox-scroll").Style(style.Width(style.Fill), style.MaxHeight(380)).
				TrackScroll(scrollSt).Scrollbars(false)
			ui.Effect(func() {
				y, maxY := scrollSt.Y(), scrollSt.MaxY()
				hostH := scrollHost.Size().Get().Height
				if hostH <= 0 {
					hostH = 380
				}
				fadeFrac := min(float32(0.14), max(float32(0.04), 18/hostH))
				canTop := y > 1
				canBottom := maxY > 1 && y < maxY-1
				if g, ok := verticalFadeMask(canTop, canBottom, fadeFrac); ok {
					sc.Mask(ui.Mask{Image: g})
				} else {
					sc.Mask()
				}
			})
			now := time.Now()
			anchors := make([]scrollGroupAnchor, 0, len(inbox))
			sc.Children(func() {
				inboxCardRadius := concentricRadius(t.Radius.Surface, t.Space.Rel.Tight)
				listHost := ui.Column().Key("notif-inbox-list").Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.Surface, scrollbarGutter)), style.Gap(t.Space.Rel.Tight))
				items := beginStaggerList(listHost, 0)
				listHost.Children(func() {
					for _, item := range inbox {
						item := item
						lbl := recencyGroupLabel(now, item.CreatedAt)
						items.item("inbox-"+item.ID, func() {
							isAttention := !item.Read && notificationIsAttention(item.Kind, item.NeedsDecision)
							cardBg := pick(isAttention, t.Color.Surface, t.Color.Sunken)
							cardBorder := pick(isAttention, t.Color.BorderDefault, t.Color.BorderSubtle)
							cardEl := ui.Box().Style(style.Width(style.Fill), style.Padding(t.Space.Inset.NestedX), style.Radius(inboxCardRadius), style.Background(cardBg), style.BorderWidth(1), style.BorderColor(cardBorder))
							cardEl.Children(func() {
								s.notificationCardInner(item, false)
							})
							if lbl != "" {
								anchors = append(anchors, scrollGroupAnchor{label: lbl, target: cardEl})
							}
						})
					}
					items.end()
				})
			})
			design.RenderOverlayScrollbars(scrollHost, sc, design.OverlayScrollbarOptions{
				Key:          "notif-inbox",
				Scroll:       scrollSt,
				Vertical:     true,
				SurfaceColor: t.Color.Elevated,
				GroupLabel:   buildGroupLabelLookup(sc, scrollSt.Y, anchors),
			})
		})
	})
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
