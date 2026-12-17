package pages

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderChatNavRow(c *ui.Context) {
	if !s.hasRunningChatTargets() {
		return
	}
	t := tokens(c)
	active := canonicalPageID(s.selected) == "chat"
	label := tr(c, "chat.nav.label")
	fg := pick(active, t.Color.FgPrimary, t.Color.FgSecondary)
	iconFg := pick(active, t.Color.Accent, t.Color.FgSecondary)
	row := ui.Row(c.Key("nav-chat")).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY).Radius(t.Radius.Control).
		Transition(collapseTransition(c)).
		Role(ui.RoleButton).Focusable().AccessSelected(active).Label(label)
	if active {
		row.Background(t.Color.AccentSelection)
	} else if row.Pressed() || row.Hovered() {
		row.Background(pick(row.Pressed(), t.Color.SurfacePressed, t.Color.SurfaceHover))
		fg, iconFg = t.Color.FgPrimary, t.Color.FgPrimary
	}
	if row.Clicked() {
		s.pendingDestructive = destructiveRequest{}
		s.selectPage("chat")
	}
	var txt ui.Element
	row.Children(func() {
		sidebarIconSlot(c, func() { remixicon.Icon(c, remixicon.MessageSquare, 15, iconFg, row) })
		txt = ui.Text(c, label).FontSize(t.Type.Body).TextColor(fg).Grow(1).MinWidth(0).SingleLine()
		if active {
			txt.Bold()
		}
		if s.chatIsStreaming() || len(s.chat.sessions) > 0 {
			pillFont := c.Theme().Rem(.78)
			trailMinW := max(float32(28), tabularSampleWidth(c, "99+", pillFont, 700)+12)
			ui.Box(c.Key("nav-chat-trail")).Shrink(0).MinWidth(trailMinW).MinHeight(16).
				AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				if s.chatIsStreaming() {
					dotLoader(c, dots.PatternTyping, 12, t.Color.Accent, "")
				} else {
					renderSidebarCountPill(c, fmt.Sprintf("%d", len(s.chat.sessions)), false)
				}
			})
		}
	})
	tooltipOnParentIfTruncated(c, row, txt, label, t.Type.Body, pick(active, 700, 400))
}

func (s *viewState) chatPageHeader(c *ui.Context) pageHeaderSpec {
	targets := s.chatTargets()
	target := s.activeChatTarget()
	tightHeader := compactForWidth(c, estimatedContentWidth(c), 680)
	return pageHeaderSpec{
		title: tr(c, "chat.nav.label"),
		badges: func() {
			s.renderChatHeaderModelPicker(c, targets, target)
			switch {
			case s.chatActiveSessionStreaming():
				ui.Row(c.Key("chat-header-status-streaming")).Shrink(0).AlignItems(ui.Center).
					Transition(collapseTransition(c)).Children(func() {
					adaptiveStatusBadge(c, tr(c, "chat.status.streaming"), stateActive, badgeOptions{Size: sizeSM, Style: badgeDot, Live: true}, tightHeader)
				})
			case target != nil && target.IsRemote && target.NeedsTunnel && !target.TunnelOpened:
				ui.Row(c.Key("chat-header-status-unmapped")).Shrink(0).AlignItems(ui.Center).
					Transition(collapseTransition(c)).Children(func() {
					adaptiveStatusBadge(c, tr(c, "chat.badge.unmapped"), stateWarning, badgeOptions{Size: sizeSM, Style: badgeDot}, tightHeader)
				})
			}
		},
		actions: func() {
			if target != nil && target.ContextLength > 0 {
				s.renderChatContextPill(c, target.ContextLength)
			}
			headerPlainIconButton(c, remixicon.History, tr(c, "chat.action.history")).
				OnClick(func() { s.chat.historyOpen = true })
			headerPlainIconButton(c, remixicon.SlidersHorizontal, tr(c, "chat.action.params")).
				OnClick(func() {
					s.syncChatParamInputs()
					s.chat.paramsOpen = true
				})
			ui.Box(c).Width(1).Height(16).Shrink(0).Background(tokens(c).Color.BorderSubtle)
			headerPrimaryCTAButton(c, remixicon.Plus, tr(c, "chat.action.new_chat"), "").
				OnClick(s.chatNewSession)
		},
	}
}

func (s *viewState) renderChatHeaderModelPicker(c *ui.Context, targets []chatTarget, target *chatTarget) {
	if len(targets) == 0 || target == nil {
		return
	}
	t := tokens(c)
	chosen := s.chat.selectedTargetID
	currentLabel := target.displayLabel(c)
	pickerLabel := tr(c, "chat.target.label")
	contentW := estimatedContentWidth(c)
	pickerMaxW := max(float32(160), min(float32(380), contentW*0.42))
	sel := studioSelect(c.Key("chat-target-select"), &chosen)
	var triggerTxt ui.Element
	sel.Trigger.MinHeight(t.Control.SM).MinWidth(0).MaxWidth(pickerMaxW).
		Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX).Radius(t.Radius.Control).
		Transition(siblingPositionTransition(c)).
		Label(pickerLabel).Value(currentLabel).Children(func() {
		triggerTxt = ui.Text(c, currentLabel).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).
			Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
	})
	tooltipOnParentIfTruncated(c, sel.Trigger, triggerTxt, currentLabel, t.Type.Caption, 400)
	sel.Popup(func(panel ui.Element) {
		winW, _ := c.Size()
		maxPopupW := max(float32(220), min(float32(420), winW-32))
		panel.MinWidth(min(pickerMaxW, maxPopupW)).MaxWidth(maxPopupW)
		verticalFadeScroll(c, "chat-target-list", 280, pickerLabel, func() {
			for _, cand := range targets {
				lbl := cand.displayLabel(c)
				active := cand.ID == chosen
				item := sel.Item(cand.ID).Label(lbl)
				var overflowed bool
				item.Children(func() {
					ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
						_, overflowed = fadedMenuText(c, lbl, t.Type.Caption, pick(active, 500, 400), t.Color.FgPrimary)
						ui.Box(c).Size(13, 13).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
							if active {
								components.Icon(c, remixicon.Check).Size(13, 13).TextColor(t.Color.Accent).Role(ui.RoleNone)
							}
						})
					})
				})
				if overflowed {
					studioTooltip(c, item, lbl)
				}
			}
		})
	})
	if sel.Trigger.Changed() && chosen != s.chat.selectedTargetID {
		s.chatSelectTarget(chosen)
	}
}

func (s *viewState) renderChatContextPill(c *ui.Context, limit int) {
	t := tokens(c)
	used := s.chatEstimatedContextTokens()
	ratio := min(1.0, float64(used)/float64(max(1, limit)))
	bg, border, fg := t.Color.Sunken, t.Color.BorderSubtle, t.Color.FgSecondary
	switch {
	case ratio >= 0.9:
		sc := stateScale(c, stateDanger)
		bg, border, fg = sc.SubtleBg, sc.Border, sc.Fg
	case ratio >= 0.75:
		sc := stateScale(c, stateWarning)
		bg, border, fg = sc.SubtleBg, sc.Border, sc.Fg
	}
	text := fmt.Sprintf("%s / %s", formatContextK(used), formatContextK(limit))
	sampleText := fmt.Sprintf("999.9K / %s", formatContextK(limit))
	pillMinW := tabularSampleWidth(c, sampleText, t.Type.ShellDetail, 400) + 18
	meter := ui.Row(c.Key("chat-context-meter")).Shrink(0).Height(24).MinWidth(pillMinW).
		AlignItems(ui.Center).Justify(ui.Center).
		Padding(0, t.Space.Inset.MicroX).Radius(t.Radius.Full).Background(bg).Border(1, border)
	meter.Children(func() {
		ui.Text(c, text).FontSize(t.Type.ShellDetail).FontFeatures("tnum").TextColor(fg).SingleLine()
	})
	studioTooltip(c, meter, fmt.Sprintf("%s · %s (%.0f%%)", tr(c, "chat.context.label"), text, ratio*100))
}

func (s *viewState) chatView(c *ui.Context) {
	s.renderChatMessagesStage(c)
	s.renderChatComposer(c)
}

func (s *viewState) resetChatFollowOnSessionSwitch() {
	if s.chat.lastTrackSessionID == s.chat.activeSessionID {
		return
	}
	s.chat.lastTrackSessionID = s.chat.activeSessionID
	s.chat.lastScrollY, s.chat.lastScrollMaxY = 0, 0
	s.chat.followSettleUntil = time.Time{}
	s.chat.lastStreamMsgID, s.chat.lastStreamStatus = "", ""
}

func (s *viewState) updateChatAutoFollowOnScroll(activeStreaming bool) (maxYChanged bool) {
	curY, curMaxY := s.chat.scroll.Y, s.chat.scroll.MaxY
	userScrolledUp := curY < s.chat.lastScrollY-1 && curY < curMaxY-1
	if userScrolledUp {
		s.chat.autoFollow = false
		s.chat.followSettleUntil = time.Time{}
	}
	scrolledBackToBottom := curY > s.chat.lastScrollY+1 && curMaxY-curY <= 4
	if activeStreaming && scrolledBackToBottom {
		s.chat.autoFollow = true
	}
	maxYChanged = curMaxY != s.chat.lastScrollMaxY
	s.chat.lastScrollY, s.chat.lastScrollMaxY = curY, curMaxY
	return maxYChanged
}

func (s *viewState) pollChatStreamStatusChange(sess *core.ChatSession) bool {
	var lastMsgID string
	var lastStatus core.ChatMessageStatus
	if sess != nil && len(sess.Messages) > 0 {
		last := sess.Messages[len(sess.Messages)-1]
		lastMsgID, lastStatus = last.ID, last.Status
	}
	changed := lastMsgID != "" && (lastMsgID != s.chat.lastStreamMsgID || lastStatus != s.chat.lastStreamStatus)
	s.chat.lastStreamMsgID, s.chat.lastStreamStatus = lastMsgID, lastStatus
	return changed
}

func (s *viewState) settleChatAutoFollow(c *ui.Context, activeStreaming, changed bool) {
	now := c.Now()
	settleDur := design.MotionAccordion.Dur(c, design.MotionAccordion.Tokens(c).Duration) + 40*time.Millisecond
	if activeStreaming || changed {
		if motionAnimated(c) {
			s.chat.followSettleUntil = now.Add(settleDur)
		} else if changed {
			s.chat.followSettleUntil = now
		}
	}
	s.chat.scroll.ScrollTo(0, math.MaxFloat32, ui.Animation{})
	if activeStreaming {
		return
	}
	if !motionAnimated(c) {
		if !changed {
			s.chat.autoFollow = false
			s.chat.followSettleUntil = time.Time{}
		}
		return
	}
	if s.chat.followSettleUntil.IsZero() {
		s.chat.followSettleUntil = now.Add(settleDur)
		c.After(16 * time.Millisecond)
		return
	}
	if now.Before(s.chat.followSettleUntil) {
		c.After(16 * time.Millisecond)
		return
	}
	s.chat.autoFollow = false
	s.chat.followSettleUntil = time.Time{}
}

func (s *viewState) chatActiveSessionAnimating(sess *core.ChatSession) bool {
	if sess == nil || len(sess.Messages) == 0 {
		return false
	}
	last := sess.Messages[len(sess.Messages)-1]
	return s.streams.IsActive("chat-body-"+last.ID) || s.streams.IsActive("chat-think-"+last.ID)
}

func (s *viewState) syncChatAutoFollow(c *ui.Context, sess *core.ChatSession) {
	s.resetChatFollowOnSessionSwitch()
	activeStreaming := s.chatActiveSessionStreaming() || s.chatActiveSessionAnimating(sess)
	maxYChanged := s.updateChatAutoFollowOnScroll(activeStreaming)
	statusChanged := s.pollChatStreamStatusChange(sess)
	if !s.chat.autoFollow {
		return
	}
	s.settleChatAutoFollow(c, activeStreaming, statusChanged || maxYChanged)
}

func (s *viewState) renderChatMessagesStage(c *ui.Context) {
	t := tokens(c)
	sess, target := s.activeChatSession(), s.activeChatTarget()
	s.syncChatAutoFollow(c, sess)
	stageHost := ui.Column(c.Key("chat-messages-stage")).Grow(1).MinHeight(0).FillWidth()
	msgHandles := ui.Local(stageHost, "chat-msg-handles", func() map[string]*ui.Handle { return map[string]*ui.Handle{} })
	stageHost.Children(func() {
		sc := ui.Scroll(c.Key("chat-messages-scroll-" + s.chat.activeSessionID)).Grow(1).MinHeight(0).FillWidth().
			TrackScroll(&s.chat.scroll).Scrollbars(false)
		scRect := sc.Bounds()
		if scRect.W <= 0 || scRect.H <= 0 {
			scRect = sc.LayoutBounds()
		}
		sc.Children(func() {
			design.WithParentScrollViewport(c, scRect, s.chat.scroll.Y, func() {
				chatCol := ui.Column(c).FillWidth().MaxWidth(760).AlignSelf(ui.Center).
					Padding(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Scale.S7, t.Space.Inset.Page).Gap(t.Space.Rel.Group)
				chatColW := containerWidth(c, chatCol, min(float32(760), s.shellContentAreaWidth(c)))
				chatInnerW := max(float32(220), chatColW-t.Space.Inset.Page*2)
				chatCol.Children(func() {
					withContainerWidthHint(c, chatInnerW, func() {
						s.feedback(c)
						needTunnel := target != nil && target.IsRemote && target.NeedsTunnel && !target.TunnelOpened
						collapseReveal(c, "chat-remote-tunnel-reveal", needTunnel, t.Space.Rel.Atomic, func() {
							if target != nil {
								s.renderChatRemoteTunnelNotice(c, target)
							}
						})
						compactNoticeReveal(c, "chat-bench-busy-reveal", target != nil && target.BusyBenchmark,
							t.Space.Rel.Atomic, stateWarning, tr(c, "chat.notice.benchmark_busy"))

						if sess == nil || len(sess.Messages) == 0 {
							s.renderChatReadyEmpty(c, target)
							return
						}
						for idx := range sess.Messages {
							msg := &sess.Messages[idx]
							h := (*msgHandles)[msg.ID]
							if h == nil {
								h = &ui.Handle{}
								(*msgHandles)[msg.ID] = h
							}
							isLast := idx == len(sess.Messages)-1
							s.renderChatMessage(c, msg, idx, isLast, h)
						}
					})
				})
			})
		})

		if s.chat.scroll.Y > 4 {
			ui.Box(c).Absolute().Top(0).Left(0).Right(16).Height(18).PassThrough().
				Gradient(t.Color.Canvas, t.Color.Canvas.Alpha(0), 180)
		}

		var landmarks []design.ScrollbarLandmark
		if sess != nil && len(sess.Messages) > 0 {
			landmarks = buildChatTurnLandmarks(c, sess.Messages, *msgHandles)
		}
		design.RenderOverlayScrollbars(c, stageHost, sc, design.OverlayScrollbarOptions{
			Key:          "chat-" + s.chat.activeSessionID,
			Scroll:       &s.chat.scroll,
			Vertical:     true,
			SurfaceColor: t.Color.Canvas,
			Landmarks:    landmarks,
			OnUserScroll: func() { s.chat.autoFollow = false },
		})

		awayFromBottom := !s.chat.autoFollow && s.chat.scroll.MaxY > 72 && (s.chat.scroll.MaxY-s.chat.scroll.Y) > 72
		if awayFromBottom {
			jumpLabel := tr(c, "chat.action.scroll_bottom")
			ui.Row(c).Absolute().Left(0).Right(0).Bottom(10).Justify(ui.Center).PassThrough().Children(func() {
				btn := ui.ButtonBase(c.Key("chat-scroll-bottom")).MinHeight(30).Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact).
					AlignItems(ui.Center).Justify(ui.Center).
					Radius(t.Radius.Full).Background(t.Color.Elevated).Border(1, t.Color.BorderDefault).
					Label(jumpLabel)
				applyShadow(btn, t.Elevation.XS)
				if btn.Hovered() {
					btn.Background(t.Color.SurfaceHover).Border(1, t.Color.BorderStrong)
				}
				if btn.Clicked() {
					s.chatScrollToBottom()
				}
				btn.Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
						components.Icon(c, remixicon.ChevronDown).Size(14, 14).TextColor(t.Color.FgPrimary).Role(ui.RoleNone)
						ui.Text(c, jumpLabel).FontSize(t.Type.Caption).FontWeight(500).TextColor(t.Color.FgPrimary).SingleLine()
					})
				})
			})
		}
	})
}

func (s *viewState) renderChatRemoteTunnelNotice(c *ui.Context, target *chatTarget) {
	t := tokens(c)
	sc := stateScale(c, stateWarning)
	ui.Row(c.Key("chat-remote-tunnel-banner")).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(12).
		Background(sc.SubtleBg).Border(1, sc.Border).Children(func() {
		components.Icon(c, remixicon.Link).Size(15, 15).Shrink(0).TextColor(sc.Fg).Role(ui.RoleNone)
		prettyText(c, trf(c, "chat.notice.remote_unmapped", "machine", target.MachineName)).
			FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).Grow(1).MinWidth(180)
		tactileLabeledButton(c, labeledActionPrimary, remixicon.Link, tr(c, "chat.action.open_tunnel")).
			OnClick(s.chatOpenRemoteTunnel)
	})
}

func (s *viewState) renderChatReadyEmpty(c *ui.Context, target *chatTarget) {
	t := tokens(c)
	host := ui.Column(c.Key("chat-empty-ready")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Chapter).Padding(t.Space.Scale.S12, 0, 0, 0)
	containerW := containerWidth(c, host, 0)
	host.Children(func() {
		if target != nil {
			headingKey := pick(target.ready(), "chat.empty.ready_heading", "chat.empty.pending_heading")
			vStack(c, t.Space.Rel.Tight, func() {
				ui.Text(c, trf(c, headingKey, "model", target.ModelName)).FontWeight(600).
					FontSize(t.Type.PageTitle).TextColor(t.Color.FgPrimary).MinWidth(0)
				ui.Text(c, trf(c, "chat.empty.ready_meta", "engine", target.EngineName, "ctx", formatContextK(target.ContextLength))).
					FontSize(t.Type.Body).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0)
			})
		}
		starters := []struct{ titleKey, promptKey string }{
			{"chat.starter.code_title", "chat.starter.code_prompt"},
			{"chat.starter.table_title", "chat.starter.table_prompt"},
			{"chat.starter.json_title", "chat.starter.json_prompt"},
			{"chat.starter.summary_title", "chat.starter.summary_prompt"},
		}
		cols := gridColumnsForWidth(c, containerW, 240, t.Space.Rel.Group, 2)
		disabled := target == nil || !target.ready() || s.chatIsStreaming()
		ui.Grid(c).FillWidth().Columns(cols).Gap(t.Space.Rel.Group).Children(func() {
			for i, item := range starters {
				title := tr(c, item.titleKey)
				prompt := tr(c, item.promptKey)
				card := ui.Column(c.Key(fmt.Sprintf("chat-starter-%d", i))).FillWidth().MinWidth(0).
					Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface).Radius(14).
					Background(t.Color.Surface).Border(1, t.Color.BorderSubtle).
					Role(ui.RoleButton).Focusable().Disabled(disabled).Label(title)
				if !disabled && card.Pressed() {
					card.Background(t.Color.SurfacePressed).Border(1, t.Color.BorderStrong)
				} else if !disabled && card.Hovered() {
					card.Background(t.Color.SurfaceHover).Border(1, t.Color.BorderDefault)
				}
				if !disabled && card.Clicked() {
					s.chatSendPrompt(prompt)
				}
				var titleEl ui.Element
				card.Children(func() {
					titleEl = ui.Text(c, title).FontWeight(600).FontSize(t.Type.Caption).TextColor(t.Color.FgPrimary).MinWidth(0).MaxLines(2)
					ui.Text(c, prompt).FontSize(t.Type.Caption).LineHeight(1.45).TextColor(t.Color.FgSecondary).MinWidth(0)
				})
				tooltipOnParentIfTruncated(c, card, titleEl, title, t.Type.Caption, 600)
			}
		})
	})
}
