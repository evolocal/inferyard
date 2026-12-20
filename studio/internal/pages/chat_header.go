package pages

import (
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderChatNavRow() {
	if !s.hasRunningChatTargets() {
		return
	}
	t := design.TokensOf()
	active := canonicalPageID(s.selected) == "chat"
	label := tr("chat.nav.label")
	fg := pick(active, t.Color.FgPrimary, t.Color.FgSecondary)
	iconFg := pick(active, t.Color.Accent, t.Color.FgSecondary)
	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.Align(style.Center),
		style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY),
		style.Radius(t.Radius.Control), collapseTransition(),
	}
	if active {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
	} else {
		rowAttrs = append(rowAttrs,
			style.Hover(style.Background(t.Color.SurfaceHover)),
			style.Pressed(style.Background(t.Color.SurfacePressed)),
		)
	}
	row := ui.Row().Key("nav-chat").Group().Style(rowAttrs...).
		Role(ui.RoleButton).Focusable().AccessSelected(active).Label(label)
	row.OnClick(func() {
		s.pendingDestructive = destructiveRequest{}
		s.openChatFromSidebar()
		s.notify()
	})
	var txt ui.Element
	row.Children(func() {
		sidebarIconSlot(func() {
			design.Icon(remixicon.MessageSquare).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(iconFg)).Role(ui.RoleNone)
		})
		txtAttrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true)}
		if active {
			txtAttrs = append(txtAttrs, style.FontWeight(style.Bold))
		} else {
			txtAttrs = append(txtAttrs, style.GroupHover(style.TextColor(t.Color.FgPrimary)))
		}
		txt = ui.Text(label).Style(txtAttrs...)
		if s.chatIsStreaming() || len(s.chat.sessions) > 0 {
			pillFont := currentTheme().Rem(.78)
			trailMinW := max(float32(28), tabularSampleWidth("99+", pillFont, 700)+12)
			ui.Box().Key("nav-chat-trail").Style(style.NoShrink(true), style.MinWidth(trailMinW), style.MinHeight(16), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				if s.chatIsStreaming() {
					design.DotLoader(dots.PatternTyping, 12, t.Color.Accent, "")
				} else {
					renderSidebarCountPill(fmt.Sprintf("%d", len(s.chat.sessions)), false)
				}
			})
		}
	})
	tooltipOnParentIfTruncated(row, txt, label, t.Type.Body, pick(active, 700, 400))
}

func (s *viewState) chatPageHeader() pageHeaderSpec {
	targets := s.chatTargets()
	target := s.activeChatTarget()
	tightHeader := compactForWidth(estimatedContentWidth(), 680)
	return pageHeaderSpec{
		title: tr("chat.nav.label"),
		badges: func() {
			s.renderChatHeaderModelPicker(targets, target)
			switch {
			case s.chatActiveSessionStreaming():
				ui.Row().Key("chat-header-status-streaming").Style(style.NoShrink(true), style.Align(style.Center), collapseTransition()).Children(func() {
					adaptiveStatusBadge(tr("chat.status.streaming"), design.StateActive, badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: true}, tightHeader)
				})
			case target != nil && target.IsRemote && target.NeedsTunnel && !target.TunnelOpened:
				ui.Row().Key("chat-header-status-unmapped").Style(style.NoShrink(true), style.Align(style.Center), collapseTransition()).Children(func() {
					adaptiveStatusBadge(tr("chat.badge.unmapped"), design.StateWarning, badgeOptions{Size: design.SizeSM, Style: badgeDot}, tightHeader)
				})
			}
		},
		actions: func() {
			if target != nil && target.ContextLength > 0 {
				s.renderChatContextPill(target.ContextLength)
			}
			headerPlainIconButton(remixicon.History, tr("chat.action.history")).
				OnClick(func() {
					s.chat.historyOpen = true
					s.notify()
				})
			headerPlainIconButton(remixicon.SlidersHorizontal, tr("chat.action.params")).
				OnClick(func() {
					s.syncChatParamInputs()
					s.chat.paramsOpen = true
					s.notify()
				})
			ui.Box().Style(style.Width(1), style.Height(16), style.NoShrink(true), style.Background(design.TokensOf().Color.BorderSubtle))
			headerPrimaryCTAButton(remixicon.Plus, tr("chat.action.new_chat"), "").
				OnClick(func() {
					s.chatNewSession()
					s.notify()
				})
		},
	}
}

func (s *viewState) renderChatHeaderModelPicker(targets []chatTarget, target *chatTarget) {
	c := ui.Current()
	if len(targets) == 0 || target == nil {
		return
	}
	t := design.TokensOf()
	currentLabel := target.displayLabel()
	pickerLabel := tr("chat.target.label")
	contentW := estimatedContentWidth()
	pickerMaxW := max(float32(160), min(float32(380), contentW*0.42))
	bindSignal(&s.chat.selectedTargetID, true, func(next string) {
		s.chatSelectTarget(next)
	})
	sel := studioSelect(&s.chat.selectedTargetID)
	var triggerTxt ui.Element
	sel.Trigger.Key("chat-target-picker").Style(
		style.MinHeight(t.Control.SM), style.MinWidth(0), style.MaxWidth(pickerMaxW),
		style.Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX),
		style.Radius(t.Radius.Control), siblingPositionTransition(),
	).Label(pickerLabel).Value(currentLabel).Children(func() {
		triggerTxt = ui.Text(currentLabel).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
	})
	tooltipOnParentIfTruncated(sel.Trigger, triggerTxt, currentLabel, t.Type.Caption, 400)
	sel.Popup(func(panel ui.Element) {
		winSize := c.Size()
		maxPopupW := func() float32 { return max(float32(220), min(float32(420), winSize.Get().Width-32)) }
		panel.Style(
			style.MinWidth(func() float32 { return min(pickerMaxW, maxPopupW()) }),
			style.MaxWidth(maxPopupW),
		)
		verticalFadeScroll("chat-target-list", 280, pickerLabel, func() {
			chosen := s.chat.selectedTargetID
			for _, cand := range targets {
				lbl := cand.displayLabel()
				active := cand.ID == chosen
				item := sel.Item(cand.ID).Label(lbl)
				var overflowed bool
				item.Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
						_, overflowed = fadedMenuText(lbl, t.Type.Caption, pick(active, 500, 400), t.Color.FgPrimary)
						ui.Box().Style(style.Width(13), style.Height(13), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							if active {
								design.Icon(remixicon.Check).Style(style.Width(13), style.Height(13), style.TextColor(t.Color.Accent)).Role(ui.RoleNone)
							}
						})
					})
				})
				if overflowed {
					design.Tooltip(item, lbl)
				}
			}
		})
	})
}

func (s *viewState) renderChatContextPill(limit int) {
	t := design.TokensOf()
	used := s.chatEstimatedContextTokens()
	ratio := min(1.0, float64(used)/float64(max(1, limit)))
	bg, border, fg := t.Color.Sunken, t.Color.BorderSubtle, t.Color.FgSecondary
	switch {
	case ratio >= 0.9:
		sc := design.StateScale(design.StateDanger)
		bg, border, fg = sc.SubtleBg, sc.Border, sc.Fg
	case ratio >= 0.75:
		sc := design.StateScale(design.StateWarning)
		bg, border, fg = sc.SubtleBg, sc.Border, sc.Fg
	}
	text := fmt.Sprintf("%s / %s", formatContextK(used), formatContextK(limit))
	sampleText := fmt.Sprintf("999.9K / %s", formatContextK(limit))
	pillMinW := tabularSampleWidth(sampleText, t.Type.ShellDetail, 400) + 18
	meter := ui.Row().Key("chat-context-meter").Style(
		style.NoShrink(true), style.Height(24), style.MinWidth(pillMinW),
		style.Align(style.Center), style.Justify(style.Center),
		style.Padding(0, t.Space.Inset.MicroX), style.Radius(t.Radius.Full),
		style.Background(bg), style.BorderWidth(1), style.BorderColor(border),
	)
	meter.Children(func() {
		ui.Text(text).Style(style.FontSize(t.Type.ShellDetail), style.FontFeatures("tnum"), style.TextColor(fg), style.SingleLine(true))
	})
	design.Tooltip(meter, fmt.Sprintf("%s · %s (%.0f%%)", tr("chat.context.label"), text, ratio*100))
}
