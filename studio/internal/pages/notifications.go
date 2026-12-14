package pages

import (
	"cmp"
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	maxVisibleScreenNotifications       = 3
	defaultNotificationScreenDuration   = 6 * time.Second
	attentionNotificationScreenDuration = 8 * time.Second
	pausedNotificationMinRemaining      = 500 * time.Millisecond
)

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
	if n.NeedsDecision || n.Kind == stateDanger || n.Kind == stateWarning {
		return attentionNotificationScreenDuration
	}
	return defaultNotificationScreenDuration
}

type notificationCenter struct {
	items             []*studioNotification
	nextID            uint64
	tappedExpanded    bool
	hoverExpanded     bool
	hoverSuppressed   bool
	engagedInExpanded bool
	wasStackHovered   bool
	wasStackFocused   bool
	hoverEnteredAt    time.Time
	focusEnteredAt    time.Time
	graceStartedAt    time.Time
	screenPaused      bool
	bellOpen          bool
	lastWindowTitle   string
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

func (s *viewState) pushNotification(n studioNotification) {
	nc := s.notifications()
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now()
	}
	if n.Key != "" {
		for _, existing := range nc.items {
			if existing.Key == n.Key && !existing.Handled {
				existing.Title, existing.Body, existing.Kind, existing.CreatedAt = n.Title, n.Body, n.Kind, n.CreatedAt
				existing.AutoDismissAfter, existing.NeedsDecision, existing.Primary, existing.Secondary = n.AutoDismissAfter, n.NeedsDecision, n.Primary, n.Secondary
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
			item.VisibleOnScreen = false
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
			item.VisibleOnScreen, item.screenLastTick = false, time.Time{}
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
			item.VisibleOnScreen, item.screenLastTick = false, time.Time{}
			continue
		}
		if nextWake == 0 || rem < nextWake {
			nextWake = rem
		}
	}
	return nextWake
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

func (s *viewState) baseWindowTitle() string { return cmp.Or(s.windowTitle, "InferYard Studio") }

func (s *viewState) syncWindowTitle() {
	nc, title := s.notifications(), s.baseWindowTitle()
	if n := nc.unreadCount(); n > 0 {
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

func (s *viewState) shouldSuppressOSNotification(event core.Event) bool {
	if s.win == nil || !s.win.IsFocused() {
		return false
	}
	cur := canonicalPageID(s.selected)
	switch event.Type {
	case "report.created":
		return cur == "reports" || cur == "benchmarks"
	case "run.state":
		return cur == "benchmarks"
	case "download.state":
		return cur == "overview" || cur == "models" || cur == "engines"
	case "engine.state":
		return cur == "overview" || cur == "services" || cur == "benchmarks"
	default:
		return false
	}
}

func (s *viewState) notificationBell(c *ui.Context, maxCanvasWidth float32) {
	t, theme, nc := tokens(c), c.Theme(), s.notifications()
	unread := nc.unreadCount()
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
				ui.Box(c).Absolute().Top(1).Right(1).MinWidth(14).Height(14).Padding(0, 3).Radius(t.Radius.Full).
					Background(badgeBg).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					ui.Text(c, countText).FontSize(theme.Rem(.68)).Bold().FontFeatures("tnum").TextColor(solidContrastFg(badgeBg)).SingleLine()
				})
			}
		})
		if anchor.Clicked() {
			next := !nc.bellOpen
			s.closeSidebarPopoversExcept(&nc.bellOpen)
			nc.bellOpen = next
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
				Margin(0, 0, 0, t.Density.Stack).Padding(0).Gap(0).
				Width(popWidth).MaxWidthPercent(100).Label(tr(c, "notif.list_label"))
			popoverBody(c, panel, func() { s.notificationInboxPanel(c) })
		})
	})
}

func (s *viewState) notificationInboxPanel(c *ui.Context) {
	t, inbox := tokens(c), s.notifications().inboxItems()
	ui.Column(c.Key("notif-inbox-panel")).FillWidth().MinHeight(140).Transition(sizeHeightTransition(c)).Children(func() {
		hRow(c, t.Density.Row, func() {
			titleText := tr(c, "notif.title")
			titleEl := ui.Text(c, titleText).Bold().FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Role(ui.RoleHeading).Level(3).Grow(1).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, titleEl, titleText, titleText, t.Type.Body, true)
			if len(inbox) > 0 {
				inlineButton(c, components.ButtonGhost, tr(c, "notif.mark_all_read")).OnClick(s.markAllNotificationsRead)
			}
		}).MinHeight(t.Control.SM).Padding(t.Density.Stack, t.Density.Section)
		cardDivider(c)
		if len(inbox) == 0 {
			ui.Column(c).FillWidth().AlignItems(ui.Center).Justify(ui.Center).
				Padding(t.Density.Page, t.Density.Section).Gap(t.Density.Row).Children(func() {
				ui.Box(c).Size(36, 36).Radius(t.Radius.Full).Background(t.Color.Sunken).
					AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					components.Icon(c, remixicon.Bell).Size(16, 16).TextColor(t.Color.FgTertiary).Role(ui.RoleNone)
				})
				secondaryCaption(c, tr(c, "notif.empty"))
			})
			return
		}
		ui.Scroll(c.Key("notif-inbox-scroll")).FillWidth().MaxHeight(380).Children(func() {
			inboxCardRadius := concentricRadius(t.Radius.Surface, t.Density.Row)
			listHost := ui.Column(c.Key("notif-inbox-list")).FillWidth().
				Padding(t.Density.Row, max(t.Density.Stack, scrollbarGutter), t.Density.Row, t.Density.Stack).Gap(t.Density.Row)
			items := beginStaggerList(c, listHost, 0)
			listHost.Children(func() {
				for _, item := range inbox {
					items.item("inbox-"+item.ID, func() {
						ui.Box(c).FillWidth().Padding(t.Density.Stack).Radius(inboxCardRadius).
							Background(t.Color.Surface).Border(1, t.Color.BorderSubtle).Children(func() {
							s.notificationCardInner(c, item, false)
						})
					})
				}
				items.end()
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
