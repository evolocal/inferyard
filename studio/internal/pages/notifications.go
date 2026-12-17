package pages

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) notificationBell(c *ui.Context, maxCanvasWidth float32) {
	t, theme, nc := tokens(c), c.Theme(), s.notifications()
	unread := s.visibleAttentionUnreadCount()
	label := pick(unread > 0, trf(c, "notif.bell_unread", "count", unread), tr(c, "notif.title"))
	c.Key("notification-bell")
	ui.Column(c).Shrink(0).Children(func() {
		anchor := ui.ButtonBase(c).Size(sidebarFooterIconSize, sidebarFooterIconSize).
			Radius(t.Radius.Control).AlignItems(ui.Center).Justify(ui.Center).Label(label)
		var face ui.Color
		resolved := false
		anchor.Draw(func(p *ui.Painter, r ui.Rect) {
			if !resolved {
				resolved = true
				switch {
				case anchor.Valid() && anchor.Pressed():
					face = theme.Text.Alpha(0.14)
				case nc.bellOpen:
					face = theme.Text.Alpha(0.10)
				case anchor.Valid() && anchor.Hovered():
					face = theme.Text.Alpha(0.08)
				}
			}
			if face.A > 0 {
				p.Fill(r, face, t.Radius.Control)
			}
		})
		anchor.Children(func() {
			iconColor := pick(unread > 0 || nc.bellOpen || anchor.Hovered(), t.Color.FgPrimary, t.Color.FgSecondary)
			remixicon.Icon(c, remixicon.Bell, 15, iconColor, anchor)
			if unread > 0 {
				countText := pick(unread > 99, "99+", fmt.Sprintf("%d", unread))
				badgeBg := paletteFor(c, theme.Dark).Buttons.DangerSolid
				if badgeBg.A == 0 {
					badgeBg = t.Color.Danger.Solid
				}
				ui.Box(c).Absolute().Top(1).Right(1).MinWidth(14).Height(14).Padding(0, t.Space.Rel.Atomic).Radius(t.Radius.Full).
					Background(badgeBg).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					ui.Text(c, countText).FontSize(theme.Rem(.68)).Bold().FontFeatures("tnum").TextColor(solidContrastFg(badgeBg)).SingleLine()
				})
			}
		})
		if anchor.Clicked() {
			next := !nc.bellOpen
			s.closeSidebarPopoversExcept(&nc.bellOpen)
			nc.bellOpen = next
			if next {
				nc.markPassiveRead()
				s.syncWindowTitle()
			}
		}
		if !nc.bellOpen {
			studioTooltip(c, anchor, label)
		}
		popWidth := float32(344)
		if maxCanvasWidth > 0 {
			popWidth = min(popWidth, max(float32(200), maxCanvasWidth))
		}
		studioPopover(c, anchor, &nc.bellOpen, popoverMotion{kind: motionSubmenu, width: popWidth}, func(panel ui.Element) {
			panel.AttachTo(anchor, ui.AnchorTopRight, ui.AnchorBottomLeft).
				Margin(0, 0, 0, t.Space.Rel.Group).Padding(0).Gap(0).
				Width(popWidth).MaxWidthPercent(100).Label(tr(c, "notif.list_label"))
			popoverBody(c, panel, func() { s.notificationInboxPanel(c) })
		})
	})
}

func (s *viewState) notificationInboxPanel(c *ui.Context) {
	t, inbox := tokens(c), s.notifications().inboxItems()
	ui.Column(c.Key("notif-inbox-panel")).FillWidth().MinHeight(140).Transition(sizeHeightTransition(c)).Children(func() {
		hRow(c, t.Space.Rel.Tight, func() {
			titleText := tr(c, "notif.title")
			titleEl := ui.Text(c, titleText).Bold().FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Role(ui.RoleHeading).Level(3).Grow(1).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, titleEl, titleText, titleText, t.Type.Body, true)
			if len(inbox) > 0 {
				inlineButton(c, components.ButtonGhost, tr(c, "notif.mark_all_read")).OnClick(s.markAllNotificationsRead)
			}
		}).MinHeight(t.Control.SM).Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)
		cardDivider(c)
		if len(inbox) == 0 {
			ui.Column(c).FillWidth().AlignItems(ui.Center).Justify(ui.Center).
				Padding(t.Space.Inset.Page, t.Space.Inset.Surface).Gap(t.Space.Rel.Tight).Children(func() {
				ui.Box(c).Size(36, 36).Radius(t.Radius.Full).Background(t.Color.Sunken).
					AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					components.Icon(c, remixicon.Bell).Size(16, 16).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
				})
				secondaryCaption(c, tr(c, "notif.empty"))
			})
			return
		}
		scrollHost := ui.Column(c.Key("notif-inbox-scroll-host")).FillWidth().MaxHeight(380)
		scrollSt := ui.Local(scrollHost, "notif-scroll", func() ui.ScrollState { return ui.ScrollState{} })
		itemHandles := ui.Local(scrollHost, "notif-item-handles", func() map[string]*ui.Handle { return map[string]*ui.Handle{} })
		canTop := scrollSt.Y > 1
		canBottom := scrollSt.MaxY > 1 && scrollSt.Y < scrollSt.MaxY-1
		hostH := scrollHost.LayoutBounds().H
		if hostH <= 0 {
			hostH = 380
		}
		fadeFrac := min(float32(0.14), max(float32(0.04), 18/hostH))
		scrollHost.Children(func() {
			sc := ui.Scroll(c.Key("notif-inbox-scroll")).FillWidth().MaxHeight(380).
				TrackScroll(scrollSt).Scrollbars(false)
			if g, ok := verticalFadeMask(canTop, canBottom, fadeFrac); ok {
				sc.MaskLinearGradient(g)
			}
			now := time.Now()
			anchors := make([]scrollGroupAnchor, 0, len(inbox))
			sc.Children(func() {
				inboxCardRadius := concentricRadius(t.Radius.Surface, t.Space.Rel.Tight)
				listHost := ui.Column(c.Key("notif-inbox-list")).FillWidth().
					Padding(t.Space.Inset.NestedY, max(t.Space.Inset.Surface, scrollbarGutter)).Gap(t.Space.Rel.Tight)
				items := beginStaggerList(c, listHost, 0)
				listHost.Children(func() {
					for _, item := range inbox {
						item := item
						h := (*itemHandles)[item.ID]
						if h == nil {
							h = &ui.Handle{}
							(*itemHandles)[item.ID] = h
						}
						if lbl := recencyGroupLabel(c, now, item.CreatedAt); lbl != "" {
							anchors = append(anchors, scrollGroupAnchor{label: lbl, handle: h})
						}
						items.item("inbox-"+item.ID, func() {
							isAttention := !item.Read && notificationIsAttention(item.Kind, item.NeedsDecision)
							cardBg := pick(isAttention, t.Color.Surface, t.Color.Sunken)
							cardBorder := pick(isAttention, t.Color.BorderDefault, t.Color.BorderSubtle)
							ui.Box(c).FillWidth().Padding(t.Space.Inset.NestedX).Radius(inboxCardRadius).
								Background(cardBg).Border(1, cardBorder).Bind(h).Children(func() {
								s.notificationCardInner(c, item, false)
							})
						})
					}
					items.end()
				})
			})
			design.RenderOverlayScrollbars(c, scrollHost, sc, design.OverlayScrollbarOptions{
				Key:          "notif-inbox",
				Scroll:       scrollSt,
				Vertical:     true,
				SurfaceColor: t.Color.Elevated,
				GroupLabel:   buildGroupLabelLookup(c, sc, scrollSt.Y, anchors),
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
