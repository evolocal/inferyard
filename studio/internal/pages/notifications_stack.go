package pages

import (
	"time"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
)

var notifStackEase = ui.CubicBezier(0.32, 0.72, 0, 1)

func (s *viewState) announceNotifications() {
	c := ui.Current()
	for _, item := range s.notifications().items {
		if item.Announced {
			continue
		}
		item.Announced = true
		text := item.Title
		if item.Body != "" {
			text = trf("notif.announce_with_body", "title", item.Title, "body", item.Body)
		}
		c.Announce(text)
	}
}

type notifStackCardSpec struct {
	item         *studioNotification
	depth        int
	canExpand    bool
	expanded     bool
	reduced      bool
	animateEnter bool
	recordHeight func(float32)
}

type notifStackLayout struct {
	visible   []*studioNotification
	roots     []ui.Element
	heights   []float32
	cardWidth float32
	expanded  bool
	reduced   bool
}

func updateNotifStackHoverFocus(nc *notificationCenter, now time.Time, stackHovered, stackFocused bool) {
	if !stackHovered {
		nc.hoverSuppressed, nc.hoverEnteredAt = false, time.Time{}
	} else if !nc.wasStackHovered {
		nc.hoverEnteredAt = now
	}
	if !stackFocused {
		nc.focusEnteredAt = time.Time{}
	} else if !nc.wasStackFocused {
		nc.focusEnteredAt = now
	}
	nc.wasStackHovered, nc.wasStackFocused = stackHovered, stackFocused
}

func scheduleNotifRefresh(c *ui.Context, st *notifOverlayState, wait time.Duration) {
	if c == nil || st == nil || st.tick == nil || wait <= 0 {
		return
	}
	wp := weak.Make(c)
	cancel := c.After(wait, func() {
		st.bumpAsync(wp.Value())
	})
	ui.OnCleanup(cancel)
}

func maybeExpandNotifStack(nc *notificationCenter, st *notifOverlayState, coord *design.HoverCoordinator, now time.Time, stackHovered, stackFocused bool) {
	c := ui.Current()
	if nc.hoverExpanded || nc.tappedExpanded || nc.hoverSuppressed {
		return
	}
	if stackHovered {
		if wait := design.CardOpenDelay - now.Sub(nc.hoverEnteredAt); wait > 0 {
			scheduleNotifRefresh(c, st, wait)
		} else if !coord.IsFast(now) {
			nc.hoverExpanded = true
		}
	}
	if !(nc.hoverExpanded || nc.tappedExpanded) && stackFocused {
		if wait := design.CardOpenDelay - now.Sub(nc.focusEnteredAt); wait > 0 {
			scheduleNotifRefresh(c, st, wait)
		} else {
			nc.hoverExpanded = true
		}
	}
}

func maybeCollapseNotifStack(nc *notificationCenter, st *notifOverlayState, now time.Time, active bool) {
	c := ui.Current()
	if !(nc.hoverExpanded || nc.tappedExpanded) {
		return
	}
	if active {
		nc.engagedInExpanded, nc.graceStartedAt = true, time.Time{}
		return
	}
	if !nc.engagedInExpanded {
		return
	}
	if nc.graceStartedAt.IsZero() {
		nc.graceStartedAt = now
	}
	if wait := design.CardCloseGrace - now.Sub(nc.graceStartedAt); wait > 0 {
		scheduleNotifRefresh(c, st, wait)
	} else {
		nc.collapseStack()
	}
}

func updateNotifStackExpansion(nc *notificationCenter, st *notifOverlayState, stack ui.Element, coord *design.HoverCoordinator, now time.Time) {
	if nc.hoverExpanded || nc.tappedExpanded {
		collapse := func() {
			nc.collapseStack()
			nc.hoverSuppressed = true
			st.bump()
		}
		stack.OverlayShortcut(0, ui.KeyEscape, collapse)
		stack.OnPressOutside(collapse)
	}
	maybeExpandNotifStack(nc, st, coord, now, nc.wasStackHovered, nc.wasStackFocused)
	maybeCollapseNotifStack(nc, st, now, nc.wasStackHovered || nc.wasStackFocused)
}

func (s *viewState) renderNotifClearAllRow(reduced, animateEnter bool) ui.Element {
	enterExit := style.Of(style.Opacity(0), style.Y(-4))
	if reduced {
		enterExit = style.Opacity(0)
	}
	clearTr := ui.Animate(&ui.Transition{
		Animation:    design.ToastSpring(),
		ExitDuration: design.CardExitDuration,
		Colors:       reduced,
		Opacity:      true,
		Pose:         true,
	})
	attrs := []style.Attr{
		style.Position(style.Absolute), style.Left(0), style.Right(0), style.Justify(style.End),
		style.Exit(enterExit), clearTr,
	}
	if animateEnter {
		attrs = append(attrs, style.Enter(enterExit))
	}
	clearRow := ui.Row().Key("notif-clear-all").Style(attrs...).PassThrough(true)
	clearRow.Children(func() {
		inlineButton(design.ButtonGhost, tr("notif.clear_all")).
			OnClick(func() { s.clearNotifications(true); s.notify() })
	})
	return clearRow
}

func layoutNotifStackPoses(stack ui.Element, lay notifStackLayout) {
	n := len(lay.visible)
	front := lay.heights[0]
	if front <= 0 && n > 0 {
		front = estimateNotificationCardHeight(lay.visible[0], lay.cardWidth)
	}
	const peek, listGap = float32(12), float32(8)
	var offset float32
	for i := 0; i < n; i++ {
		depth := float32(i)
		h := lay.heights[i]
		if h <= 0 {
			h = estimateNotificationCardHeight(lay.visible[i], lay.cardWidth)
		}
		pose := style.Transform{Y: offset}
		offset += h + listGap
		if depth > 0 && !lay.expanded {
			pose = style.Transform{Y: peek * depth, Scale: pick(lay.reduced, float32(1), 1-0.05*depth)}
			if front > 0 {
				lay.roots[i].Style(style.Height(front))
			}
		}
		lay.roots[i].Style(style.Pose(pose))
	}
	stackHeight := front + peek*float32(max(0, n-1))
	if lay.expanded {
		clearOffset := max(0, offset)
		if len(lay.roots) > n {
			lay.roots[n].Style(style.Pose(style.Transform{Y: clearOffset}))
		}
		stackHeight = clearOffset + 32
	}
	stack.Style(style.Height(stackHeight))
}

func (s *viewState) renderNotifOverlayStack(st *notifOverlayState, cardWidth float32, reduced bool) {
	c := ui.Current()
	nc := s.notifications()
	screen, coord := nc.screenItems(), design.SyncHoverCoordinator()
	hoveredPtr := pageWindowState("notif-stack-hovered", func() bool { return false })
	focusedPtr := pageWindowState("notif-stack-focused", func() bool { return false })
	if len(screen) == 0 {
		if hoveredPtr != nil {
			*hoveredPtr = false
		}
		if focusedPtr != nil {
			*focusedPtr = false
		}
		st.resetEntered()
		nc.resetStackExpansion()
		nc.screenPaused = false
		ui.Box().Key("studio-notif-stack").Style(style.Width(cardWidth), style.Height(0)).PassThrough(true)
		return
	}
	now, stack := design.FrameNow(), ui.Box().Key("studio-notif-stack").Style(style.Width(cardWidth)).PassThrough(true)
	st.ensurePressObserver(c)
	wp := weak.Make(c)
	if hoveredPtr != nil {
		stack.OnHover(func(in bool) {
			if *hoveredPtr != in {
				*hoveredPtr = in
				st.bumpAsync(wp.Value())
			}
		})
	}
	if focusedPtr != nil {
		watchChanges(stack.FocusWithin, func(focused, _ bool) {
			if *focusedPtr != focused {
				*focusedPtr = focused
				st.bumpAsync(wp.Value())
			}
		})
	}
	stackHovered := hoveredPtr != nil && *hoveredPtr
	stackFocused := focusedPtr != nil && *focusedPtr
	updateNotifStackHoverFocus(nc, now, stackHovered, stackFocused)
	visible := screen[:min(len(screen), maxVisibleScreenNotifications)]
	if len(visible) <= 1 {
		nc.collapseStack()
	} else {
		updateNotifStackExpansion(nc, st, stack, coord, now)
	}
	expanded := len(visible) > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	if nextWake := nc.advanceScreenTimers(now, maxVisibleScreenNotifications, stackHovered || stackFocused || expanded); nextWake > 0 {
		scheduleNotifRefresh(c, st, nextWake)
	}
	s.syncWindowTitle()
	screen = nc.screenItems()
	if len(screen) == 0 {
		st.resetEntered()
		nc.resetStackExpansion()
		stack.Style(style.Height(0)).PassThrough(true)
		return
	}
	s.renderNotifVisibleCards(st, nc, stack, screen[:min(len(screen), maxVisibleScreenNotifications)], cardWidth, reduced)
}

func (s *viewState) renderNotifVisibleCards(st *notifOverlayState, nc *notificationCenter, stack ui.Element, visible []*studioNotification, cardWidth float32, reduced bool) {
	n := len(visible)
	expanded := n > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	if n <= 1 {
		nc.collapseStack()
	}
	activeIDs := make(map[string]struct{}, n)
	for _, item := range visible {
		activeIDs[item.ID] = struct{}{}
	}
	for id := range st.enteredKeys {
		if _, ok := activeIDs[id]; !ok {
			delete(st.enteredKeys, id)
		}
	}
	heights, roots := make([]float32, n), make([]ui.Element, n)
	stack.Children(func() {
		for i := n - 1; i >= 0; i-- {
			id := visible[i].ID
			_, seen := st.enteredKeys[id]
			st.enteredKeys[id] = struct{}{}
			roots[i] = s.notificationStackCard(st, notifStackCardSpec{
				item: visible[i], depth: i, canExpand: n > 1, expanded: expanded, reduced: reduced,
				animateEnter: !seen,
				recordHeight: func(h float32) { heights[i] = h },
			})
		}
		if n > 1 && (nc.hoverExpanded || nc.tappedExpanded) {
			expanded = true
		}
		if expanded && n > 0 {
			animateClear := !st.clearShown
			st.clearShown = true
			roots = append(roots, s.renderNotifClearAllRow(reduced, animateClear))
		} else {
			st.clearShown = false
		}
	})
	layoutNotifStackPoses(stack, notifStackLayout{
		visible: visible, roots: roots, heights: heights,
		cardWidth: cardWidth, expanded: expanded, reduced: reduced,
	})
}

func (s *viewState) studioNotifications() {
	s.announceNotifications()
	t, reduced := design.TokensOf(), currentPreferences().ReduceMotion
	topInset := sidebar.HeaderHeight() + t.Space.Rel.Group
	width := currentWindowSize().Width
	cardWidth := min(float32(344), max(240, width-32))
	st := notifOverlayStateFor()
	owner := activeFrameViewState()

	ui.Overlay(func() {
		ui.Box().Key("studio-notif-overlay").Lang(uiLang()).Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Align(style.End), style.Justify(style.Start), style.Padding(topInset, t.Space.Inset.Surface, t.Space.Inset.Surface, t.Space.Inset.Surface)).PassThrough(true).
			Children(func() {
				ui.DynamicOn(st.tick.Get, func(_ uint64) {
					if owner != nil {
						defer owner.bindFrameViewState()()
					}
					s.renderNotifOverlayStack(st, cardWidth, reduced)
				})
			})
	})
}

func (s *viewState) notificationStackCard(st *notifOverlayState, spec notifStackCardSpec) ui.Element {
	item := spec.item
	t := design.TokensOf()
	attrs := []style.Attr{
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0),
		style.Radius(t.Radius.Surface), style.Background(t.Color.Elevated),
		style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault),
		style.Overflow(style.Clip), style.Origin(0.5, 0),
	}
	if !design.MotionInstant() {
		if spec.reduced {
			attrs = append(attrs,
				style.Exit(style.Opacity(0)),
				ui.Animate(&ui.Transition{
					Animation:    ui.Animation{Duration: design.MotionDuration(design.CardEnterDuration), Ease: ui.EaseOut},
					ExitDuration: design.MotionDuration(design.CardExitDuration),
					Colors:       true,
					Opacity:      true,
				}),
			)
		} else {
			attrs = append(attrs,
				style.Exit(style.X(48), style.Opacity(0)),
				ui.Animate(&ui.Transition{
					Animation:    design.ToastSpring(),
					ExitDuration: design.MotionToast.Dur(design.MotionToast.Tokens().Exit),
					ExitEase:     design.MotionEaseIn,
					Height:       true,
					Shadow:       true,
					Opacity:      true,
					Pose:         true,
				}),
			)
		}
	}
	root := ui.Box().Key("notif-card-" + item.ID).Style(attrs...).Role(ui.RoleStatus).Label(item.Title).OnHover(func(bool) {})
	if spec.animateEnter {
		design.EdgeEntrance(root, -1)
	}
	switch {
	case spec.expanded:
		design.ApplyShadow(root, t.Elevation.XS)
	case spec.depth == 0:
		design.ApplyShadow(root, t.Elevation.LG)
	default:
		root.Style(style.Shadow(style.BoxShadow{}))
	}
	if !spec.expanded {
		itemID := item.ID
		root.OnShortcut(0, ui.KeyEscape, func() {
			s.dismissNotification(itemID)
			s.notify()
		})
	}

	root.Children(func() {
		bodyAttrs := []style.Attr{style.Width(style.Fill), style.Padding(t.Card.Padding), style.Gap(t.Space.Rel.Tight)}
		expandable := spec.canExpand && !spec.expanded && spec.depth == 0
		if expandable {
			bodyAttrs = append(bodyAttrs, style.Radius(max(4, t.Radius.Surface-1)))
		}
		body := ui.Column().Style(bodyAttrs...)
		if expandable {
			expand := func() {
				nc := s.notifications()
				nc.tappedExpanded, nc.engagedInExpanded, nc.hoverSuppressed, nc.graceStartedAt = true, true, false, time.Time{}
				st.bump()
			}
			body.Role(ui.RoleButton).Label(item.Title).FocusRingOffset(-2).Focusable().
				OnClick(expand).OnShortcut(0, ui.KeyEnter, expand)
		}
		body.Children(func() { s.notificationCardInner(item, true) })
		if h := body.LayoutBounds().H; h > 0 {
			spec.recordHeight(h)
		}
	})
	return root
}
