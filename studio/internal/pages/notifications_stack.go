package pages

import (
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"github.com/oneo-me/onevra/source/shells/sidebar"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

var notifStackEase = ui.CubicBezier(0.32, 0.72, 0, 1)

func (s *viewState) announceNotifications(c *ui.Context) {
	for _, item := range s.notifications().items {
		if item.Announced {
			continue
		}
		item.Announced = true
		text := item.Title
		if item.Body != "" {
			text = trf(c, "notif.announce_with_body", "title", item.Title, "body", item.Body)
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

func maybeExpandNotifStack(c *ui.Context, nc *notificationCenter, coord *hoverCoordinator, now time.Time, stackHovered, stackFocused bool) {
	if nc.hoverExpanded || nc.tappedExpanded || nc.hoverSuppressed {
		return
	}
	if stackHovered {
		if wait := cardOpenDelay - now.Sub(nc.hoverEnteredAt); wait > 0 {
			c.After(wait)
		} else if !coord.IsFast(c, now) {
			nc.hoverExpanded = true
		}
	}
	if !(nc.hoverExpanded || nc.tappedExpanded) && stackFocused {
		if wait := cardOpenDelay - now.Sub(nc.focusEnteredAt); wait > 0 {
			c.After(wait)
		} else {
			nc.hoverExpanded = true
		}
	}
}

func maybeCollapseNotifStack(c *ui.Context, nc *notificationCenter, now time.Time, active bool) {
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
		c.After(wait)
	} else {
		nc.collapseStack()
	}
}

func updateNotifStackExpansion(c *ui.Context, nc *notificationCenter, stack ui.Element, coord *hoverCoordinator, now time.Time) {
	if (nc.hoverExpanded || nc.tappedExpanded) && (stack.OverlayShortcut(0, ui.KeyEscape) || stack.PressedOutside()) {
		nc.collapseStack()
		nc.hoverSuppressed = true
	}
	maybeExpandNotifStack(c, nc, coord, now, nc.wasStackHovered, nc.wasStackFocused)
	maybeCollapseNotifStack(c, nc, now, nc.wasStackHovered || nc.wasStackFocused)
}

func (s *viewState) renderNotifClearAllRow(c *ui.Context, reduced bool) ui.Element {
	clearMotion := pick(reduced, &ui.Motion{Opacity: 0}, &ui.Motion{Opacity: 0, Y: -4})
	clearRow := ui.Row(c.Key("notif-clear-all")).Absolute().Left(0).Right(0).Justify(ui.End).PassThrough().
		Transition(ui.ElementTransition{
			Duration: cardEnterDuration, ExitDuration: cardExitDuration, Colors: reduced,
			Enter: clearMotion, Exit: clearMotion,
		})
	clearRow.Children(func() {
		inlineButton(c, components.ButtonGhost, tr(c, "notif.clear_all")).
			OnClick(func() { s.clearNotifications(true) })
	})
	return clearRow
}

func layoutNotifStackPoses(c *ui.Context, stack ui.Element, lay notifStackLayout) {
	n := len(lay.visible)
	anim := toastSpring(c)
	front := lay.heights[0]
	if front <= 0 && n > 0 {
		front = estimateNotificationCardHeight(c, lay.visible[0], lay.cardWidth)
	}
	const peek, listGap = float32(12), float32(8)
	var offset float32
	for i := 0; i < n; i++ {
		depth := float32(i)
		h := lay.heights[i]
		if h <= 0 {
			h = estimateNotificationCardHeight(c, lay.visible[i], lay.cardWidth)
		}
		pose := ui.Pose{Y: offset}
		offset += h + listGap
		if depth > 0 && !lay.expanded {
			pose = ui.Pose{Y: peek * depth, Scale: pick(lay.reduced, float32(1), 1-0.05*depth)}
			if front > 0 {
				lay.roots[i].Height(front)
			}
		}
		lay.roots[i].AnimatePose(pose, anim)
	}
	stackHeight := front + peek*float32(max(0, n-1))
	if lay.expanded {
		clearOffset := max(0, offset)
		if len(lay.roots) > n {
			lay.roots[n].AnimatePose(ui.Pose{Y: clearOffset}, anim)
		}
		stackHeight = clearOffset + 32
	}
	stack.Height(stackHeight)
}

func (s *viewState) renderNotifOverlayStack(c *ui.Context, cardWidth float32, reduced bool) {
	nc := s.notifications()
	screen, coord := nc.screenItems(), syncHoverCoordinator(c)
	if len(screen) == 0 {
		nc.resetStackExpansion()
		nc.screenPaused = false
		ui.Box(c.Key("studio-notif-stack")).Width(cardWidth).Height(0).PassThrough()
		return
	}
	now, stack := frameNow(c), ui.Box(c.Key("studio-notif-stack")).Width(cardWidth).PassThrough()
	stackHovered, stackFocused := stack.Hovered(), stack.FocusWithin()
	updateNotifStackHoverFocus(nc, now, stackHovered, stackFocused)
	visible := screen[:min(len(screen), maxVisibleScreenNotifications)]
	if len(visible) <= 1 {
		nc.collapseStack()
	} else {
		updateNotifStackExpansion(c, nc, stack, coord, now)
	}
	expanded := len(visible) > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	if nextWake := nc.advanceScreenTimers(now, maxVisibleScreenNotifications, stackHovered || stackFocused || expanded); nextWake > 0 {
		c.After(nextWake)
	}
	s.syncWindowTitle()
	screen = nc.screenItems()
	if len(screen) == 0 {
		nc.resetStackExpansion()
		stack.Height(0).PassThrough()
		return
	}
	s.renderNotifVisibleCards(c, nc, stack, screen[:min(len(screen), maxVisibleScreenNotifications)], cardWidth, reduced)
}

func (s *viewState) renderNotifVisibleCards(c *ui.Context, nc *notificationCenter, stack ui.Element, visible []*studioNotification, cardWidth float32, reduced bool) {
	n := len(visible)
	expanded := n > 1 && (nc.hoverExpanded || nc.tappedExpanded)
	if n <= 1 {
		nc.collapseStack()
	}
	heights, roots := make([]float32, n), make([]ui.Element, n)
	stack.Children(func() {
		for i := n - 1; i >= 0; i-- {
			roots[i] = s.notificationStackCard(c, notifStackCardSpec{
				item: visible[i], depth: i, canExpand: n > 1, expanded: expanded, reduced: reduced,
				recordHeight: func(h float32) { heights[i] = h },
			})
		}
		if n > 1 && (nc.hoverExpanded || nc.tappedExpanded) {
			expanded = true
		}
		if expanded && n > 0 {
			roots = append(roots, s.renderNotifClearAllRow(c, reduced))
		}
	})
	layoutNotifStackPoses(c, stack, notifStackLayout{
		visible: visible, roots: roots, heights: heights,
		cardWidth: cardWidth, expanded: expanded, reduced: reduced,
	})
}

func (s *viewState) studioNotifications(c *ui.Context) {
	s.announceNotifications(c)
	t, reduced := tokens(c), c.Preferences().ReduceMotion
	topInset := sidebar.HeaderHeight(c) + t.Space.Rel.Group
	width, _ := c.Size()
	cardWidth := min(float32(344), max(240, width-32))

	ui.Overlay(c, func() {
		ui.Box(c.Key("studio-notif-overlay")).Lang(uiLang(c)).Absolute().Left(0).Top(0).Right(0).Bottom(0).PassThrough().
			AlignItems(ui.End).Justify(ui.Start).Padding(topInset, t.Space.Inset.Surface, t.Space.Inset.Surface, t.Space.Inset.Surface).Children(func() {
			s.renderNotifOverlayStack(c, cardWidth, reduced)
		})
	})
}

func estimateNotificationCardHeight(c *ui.Context, item *studioNotification, cardWidth float32) float32 {
	if item == nil {
		return 84
	}
	t := tokens(c)
	textW := max(float32(140), cardWidth-t.Card.Padding*2-32-t.Space.Rel.Tight)
	h := float32(58)
	if item.Body != "" {
		h += max(captionLineHeight(c), measureMultiLineHeight(c, item.Body, t.Type.Caption, textW, 3))
		if textExceedsMaxLines(c, item.Body, t.Type.Caption, textW, 3) {
			h += t.Control.XS + 2
		}
	}
	if item.Primary != nil || item.Secondary != nil {
		h += 38
	}
	return h
}

func (s *viewState) notificationStackCard(c *ui.Context, spec notifStackCardSpec) ui.Element {
	item := spec.item
	t := tokens(c)
	var cardTr ui.ElementTransition
	if !design.MotionInstant(c) {
		cardTr = ui.ElementTransition{
			Duration: motionDuration(c, notifStackCardDuration), Ease: notifStackEase, ExitDuration: motionToast.Dur(c, motionToast.Tokens(c).Exit),
			ExitEase: motionEaseIn, Height: true, Shadows: true, Exit: &ui.Motion{X: 48, Opacity: 0},
		}
		if spec.reduced {
			cardTr = ui.ElementTransition{
				Duration: motionDuration(c, cardEnterDuration), ExitDuration: motionDuration(c, cardExitDuration), Colors: true, Exit: &ui.Motion{Opacity: 0},
			}
		}
	}

	root := ui.Box(c.Key("notif-card-"+item.ID)).Absolute().Top(0).Left(0).Right(0).
		Radius(t.Radius.Surface).Background(t.Color.Elevated).Border(1, t.Color.BorderDefault).Clip().
		Role(ui.RoleStatus).Label(item.Title).TransformOrigin(.5, 0).Transition(cardTr)
	edgeEntrance(c, root, -1)
	switch {
	case spec.expanded:
		applyShadow(root, t.Elevation.XS)
	case spec.depth == 0:
		applyShadow(root, t.Elevation.LG)
	default:
		root.NoShadow()
	}
	if !spec.expanded && root.Shortcut(0, ui.KeyEscape) {
		s.dismissNotification(item.ID)
	}

	root.Children(func() {
		body := ui.Column(c).FillWidth().Padding(t.Card.Padding).Gap(t.Space.Rel.Tight)
		if spec.canExpand && !spec.expanded && spec.depth == 0 {
			body.Role(ui.RoleButton).Label(item.Title).Radius(max(4, t.Radius.Surface-1)).FocusRingOffset(-2).Focusable()
			if body.Clicked() || body.Shortcut(0, ui.KeyEnter) {
				nc := s.notifications()
				nc.tappedExpanded, nc.engagedInExpanded, nc.hoverSuppressed, nc.graceStartedAt = true, true, false, time.Time{}
				c.Invalidate()
			}
		}
		body.Children(func() { s.notificationCardInner(c, item, true) })
		if h := body.LayoutBounds().H; h > 0 {
			spec.recordHeight(h)
		}
	})
	return root
}

func (s *viewState) renderNotificationCardHeader(c *ui.Context, item *studioNotification) {
	t := tokens(c)
	hRow(c, t.Space.Rel.Tight, func() {
		titleEl := ui.Text(c, item.Title).Bold().FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(0).SingleLine()
		studioTooltipIfTruncated(c, titleEl, item.Title, item.Title, t.Type.Body, true)
		hShrink(c, t.Space.Rel.Atomic, func() {
			tsMinW := tabularSampleWidth(c, "12-30 23:59", t.Type.Caption, 400)
			ui.Row(c).MinWidth(tsMinW).Justify(ui.End).Shrink(0).Children(func() {
				mutedNum(c, relativeNotificationTimeFor(contextLocale(c), item.CreatedAt)).SingleLine().Shrink(0)
			})
			closeBtn := components.Button(c, "", components.ButtonGhost).Size(24, 24).Padding(0).Radius(t.Radius.Full).Shrink(0).
				Label(trf(c, "notif.dismiss_title", "title", item.Title))
			closeBtn.Children(func() { components.Icon(c, remixicon.X).Size(12, 12).TextColor(t.Color.FgSecondary).Role(ui.RoleNone) })
			studioTooltip(c, closeBtn, tr(c, "notif.dismiss"))
			closeBtn.OnClick(func() { s.dismissNotification(item.ID) })
		})
	})
}

func renderNotificationCardBody(c *ui.Context, item *studioNotification, onScreen bool) {
	if item.Body == "" {
		return
	}
	t := tokens(c)
	bodyHost := ui.Column(c.Key("notif-body-" + item.ID)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).Transition(sizeHeightTransition(c))
	expandedBody := ui.Local(bodyHost, "expanded", func() bool { return false })
	fallbackTextW := max(float32(140), float32(344)-t.Card.Padding*2-32-t.Space.Rel.Tight)
	if onScreen {
		if winW, _ := c.Size(); winW > 0 {
			cardW := min(float32(344), max(240, winW-32))
			fallbackTextW = max(float32(140), cardW-t.Card.Padding*2-32-t.Space.Rel.Tight)
		}
	} else if estW := estimatedContentWidth(c); estW > 0 {
		fallbackTextW = max(float32(140), estW-t.Space.Rel.Group*2-32-t.Space.Rel.Tight)
	}
	bodyW := containerWidth(c, bodyHost, fallbackTextW)
	needsToggle := textExceedsMaxLines(c, item.Body, t.Type.Caption, bodyW, 3)
	bodyHost.Children(func() {
		bodyEl := prettyText(c, item.Body).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).MinWidth(0)
		if !*expandedBody {
			bodyEl.MaxLines(3)
		}
		if *expandedBody || needsToggle || bodyEl.Truncated() {
			toggleLbl := tr(c, pick(*expandedBody, "common.show_less", "common.show_more"))
			if morphingLabelButton(c, "notif-toggle-"+item.ID, components.ButtonGhost, sizeSM, toggleLbl).AlignSelf(ui.Start).Clicked() {
				*expandedBody = !*expandedBody
			}
		}
	})
}

func (s *viewState) renderNotificationCardActions(c *ui.Context, item *studioNotification, onScreen bool) {
	if item.Secondary == nil && item.Primary == nil {
		return
	}
	t := tokens(c)
	dialogActionsRow(c, func() {
		renderAction := func(act *notificationAction, primary bool) {
			if act == nil {
				return
			}
			sizedButton(c, pick(primary, components.ButtonPrimary, components.ButtonSecondary), sizeSM, act.Label).OnClick(func() {
				fn := act.OnClick
				s.dismissNotification(item.ID)
				if primary && !onScreen {
					s.notifications().bellOpen = false
				}
				if fn != nil {
					fn()
				}
			})
		}
		renderAction(item.Secondary, false)
		renderAction(item.Primary, true)
	}).Padding(t.Space.Inset.ControlY, 0, 0, 0)
}

func (s *viewState) notificationCardInner(c *ui.Context, item *studioNotification, onScreen bool) {
	t, scale := tokens(c), stateScale(c, item.Kind)
	innerRadius := pick(onScreen, concentricRadius(t.Radius.Surface, t.Card.Padding), concentricRadius(concentricRadius(t.Radius.Surface, t.Space.Rel.Tight), t.Space.Rel.Group))
	ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(t.Space.Rel.Tight).Children(func() {
		ui.Box(c).Size(32, 32).Radius(innerRadius).Shrink(0).Background(scale.SubtleBg).
			AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			components.Icon(c, defaultStateIcon(item.Kind)).Size(16, 16).TextColor(scale.Fg).Role(ui.RoleNone)
		})
		vGrow(c, t.Space.Rel.Atomic, func() {
			s.renderNotificationCardHeader(c, item)
			renderNotificationCardBody(c, item, onScreen)
			s.renderNotificationCardActions(c, item, onScreen)
		})
	})
}
