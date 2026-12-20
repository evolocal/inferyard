package pages

import (
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type notifOverlayState struct {
	tick          *ui.Signal[uint64]
	enteredKeys   map[string]struct{}
	clearShown    bool
	pendingBump   bool
	pressObserved bool
}

func notifOverlayStateFor() *notifOverlayState {
	st := pageWindowState("pages.notif_overlay", func() notifOverlayState {
		return notifOverlayState{
			tick:        ui.NewSignal(uint64(0)),
			enteredKeys: map[string]struct{}{},
		}
	})
	if st == nil {
		return &notifOverlayState{
			tick:        ui.NewSignal(uint64(0)),
			enteredKeys: map[string]struct{}{},
		}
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

func (st *notifOverlayState) resetEntered() {
	if st == nil {
		return
	}
	clear(st.enteredKeys)
	st.clearShown = false
}

func (st *notifOverlayState) ensurePressObserver(c *ui.Context) {
	if st == nil || c == nil || st.pressObserved {
		return
	}
	st.pressObserved = true
	wp := weak.Make(c)
	hub := activeWindowHub()
	c.Post(func() {
		if wp.Value() == nil {
			return
		}
		flush := func() {
			if !st.pendingBump || hub.isPressHeld() {
				return
			}
			st.bump()
		}
		scheduleFlush := func() {
			if ctx := wp.Value(); ctx != nil {
				ctx.Post(func() {
					if ctx2 := wp.Value(); ctx2 != nil {
						ctx2.Post(flush)
					}
				})
				return
			}
			flush()
		}
		design.AddWindowInputObserver(func(ev ui.InputEvent) {
			if ev.Kind == ui.InputPointerUp {
				scheduleFlush()
			}
		})
		design.AddWindowLeaveObserver(scheduleFlush)
	})
}

func (st *notifOverlayState) bumpAsync(c *ui.Context) {
	if st == nil || st.tick == nil {
		return
	}
	if c == nil {
		if activeWindowHub().isPressHeld() {
			st.pendingBump = true
			return
		}
		st.bump()
		return
	}
	st.ensurePressObserver(c)
	wp := weak.Make(c)
	c.Post(func() {
		if wp.Value() == nil {
			return
		}
		if activeWindowHub().isPressHeld() {
			st.pendingBump = true
			return
		}
		st.bump()
	})
}

func estimateNotificationCardHeight(item *studioNotification, cardWidth float32) float32 {
	if item == nil {
		return 84
	}
	t := design.TokensOf()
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

func (s *viewState) renderNotificationCardHeader(item *studioNotification) {
	t := design.TokensOf()
	hRow(t.Space.Rel.Tight, func() {
		titleEl := ui.Text(item.Title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		design.TooltipIfTruncated(titleEl, item.Title, item.Title, t.Type.Body, true)
		hShrink(t.Space.Rel.Atomic, func() {
			tsMinW := tabularSampleWidth("12-30 23:59", t.Type.Caption, 400)
			ui.Row().Style(style.MinWidth(tsMinW), style.Justify(style.End), style.NoShrink(true)).Children(func() {
				mutedNum(relativeNotificationTimeFor(design.ContextLocale(), item.CreatedAt)).Style(style.SingleLine(true), style.NoShrink(true))
			})
			closeBtn := design.Button("", design.ButtonGhost).
				Style(style.Width(24), style.Height(24), style.Padding(0), style.Radius(t.Radius.Full), style.NoShrink(true)).
				Label(trf("notif.dismiss_title", "title", item.Title))
			closeBtn.Children(func() {
				design.Icon(remixicon.X).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			})
			design.Tooltip(closeBtn, tr("notif.dismiss"))
			closeBtn.OnClick(func() { s.dismissNotification(item.ID); s.notify() })
		})
	})
}

func renderNotificationCardBody(item *studioNotification, onScreen bool) {
	if item.Body == "" {
		return
	}
	t := design.TokensOf()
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
	var overlaySt *notifOverlayState
	if onScreen {
		overlaySt = notifOverlayStateFor()
	}
	bodyHost.Children(func() {
		bodyAttrs := []style.Attr{style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary), style.MinWidth(0)}
		if !*expandedBody {
			bodyAttrs = append(bodyAttrs, style.MaxLines(3))
		}
		bodyEl := prettyText(item.Body).Style(bodyAttrs...)
		bodyTrunc := bodyEl.Truncated()
		ui.Show(func() bool { return *expandedBody || needsToggle || bodyTrunc.Get() }, func() {
			toggleLbl := tr(pick(*expandedBody, "common.show_less", "common.show_more"))
			morphingLabelButton("notif-toggle-"+item.ID, design.ButtonGhost, design.SizeSM, toggleLbl).Style(style.AlignSelf(style.Start)).OnClick(func() {
				*expandedBody = !*expandedBody
				if onScreen && overlaySt != nil {
					overlaySt.bump()
					return
				}
				notifyActiveView()
			})
		})
	})
}

func (s *viewState) renderNotificationCardActions(item *studioNotification, onScreen bool) {
	if item.Secondary == nil && item.Primary == nil {
		return
	}
	t := design.TokensOf()
	dialogActionsRow(func() {
		renderAction := func(act *notificationAction, primary bool) {
			if act == nil {
				return
			}
			sizedButton(pick(primary, design.ButtonPrimary, design.ButtonSecondary), design.SizeSM, act.Label).OnClick(func() {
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
	t, scale := design.TokensOf(), design.StateScale(item.Kind)
	innerRadius := pick(onScreen, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding), design.ConcentricRadius(design.ConcentricRadius(t.Radius.Surface, t.Space.Rel.Tight), t.Space.Rel.Group))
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
