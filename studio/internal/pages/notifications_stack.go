package pages

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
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

func scheduleNotifRefresh(c *ui.Context, wait time.Duration) {
	if c == nil || wait <= 0 {
		return
	}
	cancel := c.After(wait, notifyActiveView)
	ui.OnCleanup(cancel)
}

func maybeExpandNotifStack(nc *notificationCenter, coord *hoverCoordinator, now time.Time, stackHovered, stackFocused bool) {
	c := ui.Current()
	if nc.hoverExpanded || nc.tappedExpanded || nc.hoverSuppressed {
		return
	}
	if stackHovered {
		if wait := cardOpenDelay - now.Sub(nc.hoverEnteredAt); wait > 0 {
			scheduleNotifRefresh(c, wait)
		} else if !coord.IsFast(now) {
			nc.hoverExpanded = true
		}
	}
	if !(nc.hoverExpanded || nc.tappedExpanded) && stackFocused {
		if wait := cardOpenDelay - now.Sub(nc.focusEnteredAt); wait > 0 {
			scheduleNotifRefresh(c, wait)
		} else {
			nc.hoverExpanded = true
		}
	}
}

func maybeCollapseNotifStack(nc *notificationCenter, now time.Time, active bool) {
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
	if wait := cardCloseGrace - now.Sub(nc.graceStartedAt); wait > 0 {
		scheduleNotifRefresh(c, wait)
	} else {
		nc.collapseStack()
	}
}

func updateNotifStackExpansion(nc *notificationCenter, stack ui.Element, coord *hoverCoordinator, now time.Time) {
	if nc.hoverExpanded || nc.tappedExpanded {
		collapse := func() {
			nc.collapseStack()
			nc.hoverSuppressed = true
			notifyActiveView()
		}
		stack.OverlayShortcut(0, ui.KeyEscape, collapse)
		stack.OnPressOutside(collapse)
	}
	maybeExpandNotifStack(nc, coord, now, nc.wasStackHovered, nc.wasStackFocused)
	maybeCollapseNotifStack(nc, now, nc.wasStackHovered || nc.wasStackFocused)
}

func (s *viewState) renderNotifClearAllRow(reduced bool) ui.Element {
	enterExit := style.Of(style.Opacity(0), style.Y(-4))
	if reduced {
		enterExit = style.Opacity(0)
	}
	clearTr := ui.Animate(&ui.Transition{
		Animation:    toastSpring(),
		ExitDuration: cardExitDuration,
		Colors:       reduced,
		Opacity:      true,
		Pose:         true,
	})
	clearRow := ui.Row().Key("notif-clear-all").Style(
		style.Position(style.Absolute), style.Left(0), style.Right(0), style.Justify(style.End),
		style.Enter(enterExit), style.Exit(enterExit), clearTr,
	).PassThrough(true)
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

func (s *viewState) renderNotifOverlayStack(cardWidth float32, reduced bool) {
	c := ui.Current()
	nc := s.notifications()
	screen, coord := nc.screenItems(), syncHoverCoordinator()
	hoveredPtr := pageWindowState("notif-stack-hovered", func() bool { return false })
	focusedPtr := pageWindowState("notif-stack-focused", func() bool { return false })
	if len(screen) == 0 {
		if hoveredPtr != nil {
			*hoveredPtr = false
		}
		if focusedPtr != nil {
			*focusedPtr = false
		}
		nc.resetStackExpansion()
		nc.screenPaused = false
		ui.Box().Key("studio-notif-stack").Style(style.Width(cardWidth), style.Height(0)).PassThrough(true)
		return
	}
	now, stack := frameNow(), ui.Box().Key("studio-notif-stack").Style(style.Width(cardWidth)).PassThrough(true)
	if hoveredPtr != nil {
		stack.OnHover(func(in bool) {
			if *hoveredPtr != in {
				*hoveredPtr = in
				notifyActiveView()
			}
		})
	}
	if focusedPtr != nil {
		ui.Watch(stack.FocusWithin, func(focused, _ bool) {
			if *focusedPtr != focused {
				*focusedPtr = focused
				notifyActiveView()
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
		updateNotifStackExpansion(nc, stack, coord, now)
	}
	expanded := len(visible) > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	if nextWake := nc.advanceScreenTimers(now, maxVisibleScreenNotifications, stackHovered || stackFocused || expanded); nextWake > 0 {
		scheduleNotifRefresh(c, nextWake)
	}
	s.syncWindowTitle()
	screen = nc.screenItems()
	if len(screen) == 0 {
		nc.resetStackExpansion()
		stack.Style(style.Height(0)).PassThrough(true)
		return
	}
	s.renderNotifVisibleCards(nc, stack, screen[:min(len(screen), maxVisibleScreenNotifications)], cardWidth, reduced)
}

func (s *viewState) renderNotifVisibleCards(nc *notificationCenter, stack ui.Element, visible []*studioNotification, cardWidth float32, reduced bool) {
	n := len(visible)
	expanded := n > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	if n <= 1 {
		nc.collapseStack()
	}
	heights, roots := make([]float32, n), make([]ui.Element, n)
	stack.Children(func() {
		for i := n - 1; i >= 0; i-- {
			roots[i] = s.notificationStackCard(notifStackCardSpec{
				item: visible[i], depth: i, canExpand: n > 1, expanded: expanded, reduced: reduced,
				recordHeight: func(h float32) { heights[i] = h },
			})
		}
		if n > 1 && (nc.hoverExpanded || nc.tappedExpanded) {
			expanded = true
		}
		if expanded && n > 0 {
			roots = append(roots, s.renderNotifClearAllRow(reduced))
		}
	})
	layoutNotifStackPoses(stack, notifStackLayout{
		visible: visible, roots: roots, heights: heights,
		cardWidth: cardWidth, expanded: expanded, reduced: reduced,
	})
}

func (s *viewState) studioNotifications() {
	s.announceNotifications()
	t, reduced := tokens(), currentPreferences().ReduceMotion
	topInset := sidebar.HeaderHeight() + t.Space.Rel.Group
	width := currentWindowSize().Width
	cardWidth := min(float32(344), max(240, width-32))

	ui.Overlay(func() {
		ui.Box().Key("studio-notif-overlay").Lang(uiLang()).Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0), style.Align(style.End), style.Justify(style.Start), style.Padding(topInset, t.Space.Inset.Surface, t.Space.Inset.Surface, t.Space.Inset.Surface)).PassThrough(true).
			Children(func() {
				s.renderNotifOverlayStack(cardWidth, reduced)
			})
	})
}

func estimateNotificationCardHeight(item *studioNotification, cardWidth float32) float32 {
	if item == nil {
		return 84
	}
	t := tokens()
	textW := max(float32(140), cardWidth-t.Card.Padding*2-32-t.Space.Rel.Tight)
	h := float32(58)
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

func (s *viewState) notificationStackCard(spec notifStackCardSpec) ui.Element {
	item := spec.item
	t := tokens()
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
					Animation:    ui.Animation{Duration: motionDuration(cardEnterDuration), Ease: ui.EaseOut},
					ExitDuration: motionDuration(cardExitDuration),
					Colors:       true,
					Opacity:      true,
				}),
			)
		} else {
			attrs = append(attrs,
				style.Exit(style.X(48), style.Opacity(0)),
				ui.Animate(&ui.Transition{
					Animation:    toastSpring(),
					ExitDuration: motionToast.Dur(motionToast.Tokens().Exit),
					ExitEase:     motionEaseIn,
					Height:       true,
					Shadow:       true,
					Opacity:      true,
					Pose:         true,
				}),
			)
		}
	}
	root := ui.Box().Key("notif-card-" + item.ID).Style(attrs...).Role(ui.RoleStatus).Label(item.Title)
	edgeEntrance(root, -1)
	switch {
	case spec.expanded:
		applyShadow(root, t.Elevation.XS)
	case spec.depth == 0:
		applyShadow(root, t.Elevation.LG)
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
				notifyActiveView()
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

func (s *viewState) renderNotificationCardHeader(item *studioNotification) {
	t := tokens()
	hRow(t.Space.Rel.Tight, func() {
		titleEl := ui.Text(item.Title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		studioTooltipIfTruncated(titleEl, item.Title, item.Title, t.Type.Body, true)
		hShrink(t.Space.Rel.Atomic, func() {
			tsMinW := tabularSampleWidth("12-30 23:59", t.Type.Caption, 400)
			ui.Row().Style(style.MinWidth(tsMinW), style.Justify(style.End), style.NoShrink(true)).Children(func() {
				mutedNum(relativeNotificationTimeFor(contextLocale(), item.CreatedAt)).Style(style.SingleLine(true), style.NoShrink(true))
			})
			closeBtn := design.Button("", design.ButtonGhost).
				Style(style.Width(24), style.Height(24), style.Padding(0), style.Radius(t.Radius.Full), style.NoShrink(true)).
				Label(trf("notif.dismiss_title", "title", item.Title))
			closeBtn.Children(func() {
				design.Icon(remixicon.X).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			})
			studioTooltip(closeBtn, tr("notif.dismiss"))
			closeBtn.OnClick(func() { s.dismissNotification(item.ID); s.notify() })
		})
	})
}

func renderNotificationCardBody(item *studioNotification, onScreen bool) {
	if item.Body == "" {
		return
	}
	t := tokens()
	bodyHost := ui.Column().Key("notif-body-"+item.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition())
	expandedBody := pageWindowState("notif-body-expanded-"+item.ID, func() bool { return false })
	if expandedBody == nil {
		v := false
		expandedBody = &v
	}
	fallbackTextW := max(float32(140), float32(344)-t.Card.Padding*2-32-t.Space.Rel.Tight)
	if onScreen {
		if winW := currentWindowSize().Width; winW > 0 {
			cardW := min(float32(344), max(240, winW-32))
			fallbackTextW = max(float32(140), cardW-t.Card.Padding*2-32-t.Space.Rel.Tight)
		}
	} else if estW := estimatedContentWidth(); estW > 0 {
		fallbackTextW = max(float32(140), estW-t.Space.Rel.Group*2-32-t.Space.Rel.Tight)
	}
	bodyW := containerWidth(bodyHost, fallbackTextW)
	needsToggle := textExceedsMaxLines(item.Body, t.Type.Caption, bodyW, 3)
	bodyHost.Children(func() {
		bodyAttrs := []style.Attr{style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0)}
		if !*expandedBody {
			bodyAttrs = append(bodyAttrs, style.MaxLines(3))
		}
		bodyEl := prettyText(item.Body).Style(bodyAttrs...)
		bodyTrunc := bodyEl.Truncated()
		ui.Show(func() bool { return *expandedBody || needsToggle || bodyTrunc.Get() }, func() {
			toggleLbl := tr(pick(*expandedBody, "common.show_less", "common.show_more"))
			morphingLabelButton("notif-toggle-"+item.ID, design.ButtonGhost, sizeSM, toggleLbl).Style(style.AlignSelf(style.Start)).OnClick(func() {
				*expandedBody = !*expandedBody
				notifyActiveView()
			})
		})
	})
}

func (s *viewState) renderNotificationCardActions(item *studioNotification, onScreen bool) {
	if item.Secondary == nil && item.Primary == nil {
		return
	}
	t := tokens()
	dialogActionsRow(func() {
		renderAction := func(act *notificationAction, primary bool) {
			if act == nil {
				return
			}
			sizedButton(pick(primary, design.ButtonPrimary, design.ButtonSecondary), sizeSM, act.Label).OnClick(func() {
				fn := act.OnClick
				s.dismissNotification(item.ID)
				if primary && !onScreen {
					s.notifications().bellOpen = false
				}
				if fn != nil {
					fn()
				}
				s.notify()
			})
		}
		renderAction(item.Secondary, false)
		renderAction(item.Primary, true)
	}).Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
}

func (s *viewState) notificationCardInner(item *studioNotification, onScreen bool) {
	t, scale := tokens(), stateScale(item.Kind)
	innerRadius := pick(onScreen, concentricRadius(t.Radius.Surface, t.Card.Padding), concentricRadius(concentricRadius(t.Radius.Surface, t.Space.Rel.Tight), t.Space.Rel.Group))
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Box().Style(style.Width(32), style.Height(32), style.Radius(innerRadius), style.NoShrink(true), style.Background(scale.SubtleBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			design.Icon(defaultStateIcon(item.Kind)).Style(style.Width(16), style.Height(16), style.TextColor(scale.Fg)).Role(ui.RoleNone)
		})
		vGrow(t.Space.Rel.Atomic, func() {
			s.renderNotificationCardHeader(item)
			renderNotificationCardBody(item, onScreen)
			s.renderNotificationCardActions(item, onScreen)
		})
	})
}
