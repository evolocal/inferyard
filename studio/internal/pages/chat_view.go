package pages

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) chatView() {
	s.renderChatMessagesStage()
	s.renderChatComposer()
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
	sc := s.chat.scrollState()
	curY, curMaxY := ui.Untrack(sc.Y), ui.Untrack(sc.MaxY)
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

func (s *viewState) settleChatAutoFollow(activeStreaming, changed bool) {
	c := ui.Current()
	now := c.Now()
	scSt := s.chat.scrollState()
	settleDur := design.MotionAccordion.Dur(design.MotionAccordion.Tokens().Duration) + 40*time.Millisecond
	if activeStreaming || changed {
		if design.MotionAnimated() {
			s.chat.followSettleUntil = now.Add(settleDur)
		} else if changed {
			s.chat.followSettleUntil = now
		}
	}
	scSt.ScrollTo(0, math.MaxFloat32, ui.Animation{})
	if activeStreaming {
		return
	}
	if !design.MotionAnimated() {
		if !changed {
			s.chat.autoFollow = false
			s.chat.followSettleUntil = time.Time{}
		}
		return
	}
	if s.chat.followSettleUntil.IsZero() {
		s.chat.followSettleUntil = now.Add(settleDur)
	}
	if !now.Before(s.chat.followSettleUntil) {
		s.chat.autoFollow = false
		s.chat.followSettleUntil = time.Time{}
		return
	}
	loop := ui.OnFrame(func(f ui.Frame) bool {
		if !s.chat.autoFollow || s.chat.followSettleUntil.IsZero() {
			return false
		}
		scSt.ScrollTo(0, math.MaxFloat32, ui.Animation{})
		if !f.Now.Before(s.chat.followSettleUntil) {
			s.chat.autoFollow = false
			s.chat.followSettleUntil = time.Time{}
			return false
		}
		return true
	})
	ui.OnCleanup(loop.Stop)
}

func (s *viewState) chatActiveSessionAnimating(sess *core.ChatSession) bool {
	if sess == nil || len(sess.Messages) == 0 {
		return false
	}
	last := sess.Messages[len(sess.Messages)-1]
	return s.streams.IsActive("chat-body-"+last.ID) || s.streams.IsActive("chat-think-"+last.ID)
}

func (s *viewState) syncChatAutoFollow(sess *core.ChatSession) {
	s.resetChatFollowOnSessionSwitch()
	activeStreaming := s.chatActiveSessionStreaming() || s.chatActiveSessionAnimating(sess)
	maxYChanged := s.updateChatAutoFollowOnScroll(activeStreaming)
	statusChanged := s.pollChatStreamStatusChange(sess)
	if !s.chat.autoFollow {
		return
	}
	s.settleChatAutoFollow(activeStreaming, statusChanged || maxYChanged)
}

func (s *viewState) renderChatMessagesStage() {
	t := design.TokensOf()
	sess, target := s.activeChatSession(), s.activeChatTarget()
	scSt := s.chat.scrollState()
	s.syncChatAutoFollow(sess)
	stageHost := ui.Column().Key("chat-messages-stage").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill))
	msgTargets := map[string]ui.Element{}
	ui.Watch(func() [2]float32 { return [2]float32{scSt.Y(), scSt.MaxY()} }, func(cur, _ [2]float32) {
		curY, curMaxY := cur[0], cur[1]
		activeStreaming := s.chatActiveSessionStreaming() || s.chatActiveSessionAnimating(sess)
		if curY < s.chat.lastScrollY-1 && curY < curMaxY-1 {
			s.chat.autoFollow = false
			s.chat.followSettleUntil = time.Time{}
		} else if activeStreaming && curY > s.chat.lastScrollY+1 && curMaxY-curY <= 4 {
			s.chat.autoFollow = true
		}
		s.chat.lastScrollY, s.chat.lastScrollMaxY = curY, curMaxY
		settling := s.chat.autoFollow && !s.chat.followSettleUntil.IsZero()
		if (activeStreaming || settling) && s.chat.autoFollow && curMaxY > curY+1 {
			scSt.ScrollTo(0, math.MaxFloat32, ui.Animation{})
		}
	})
	stageHost.Children(func() {
		sc := ui.ScrollView().Key("chat-messages-scroll-"+s.chat.activeSessionID).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).
			TrackScroll(scSt).Scrollbars(false)
		scRect := sc.Bounds()
		if scRect.W <= 0 || scRect.H <= 0 {
			scRect = sc.LayoutBounds()
		}
		sc.Children(func() {
			design.WithParentScrollViewport(scRect, ui.Untrack(scSt.Y), func() {
				chatCol := ui.Column().Style(
					style.Width(style.Fill), style.MaxWidth(760), style.AlignSelf(style.Center),
					style.Padding(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Scale.S7, t.Space.Inset.Page),
					style.Gap(t.Space.Rel.Group),
				)
				chatColW := containerWidth(chatCol, min(float32(760), s.shellContentAreaWidth()))
				chatInnerW := max(float32(220), chatColW-t.Space.Inset.Page*2)
				chatCol.Children(func() {
					withContainerWidthHint(chatInnerW, func() {
						s.feedback()
						needTunnel := target != nil && target.IsRemote && target.NeedsTunnel && !target.TunnelOpened
						collapseReveal("chat-remote-tunnel-reveal", needTunnel, t.Space.Rel.Atomic, func() {
							if target != nil {
								s.renderChatRemoteTunnelNotice(target)
							}
						})
						compactNoticeReveal("chat-bench-busy-reveal", target != nil && target.BusyBenchmark,
							t.Space.Rel.Atomic, design.StateWarning, tr("chat.notice.benchmark_busy"))

						if sess == nil || len(sess.Messages) == 0 {
							s.renderChatReadyEmpty(target)
							return
						}
						for idx := range sess.Messages {
							msg := &sess.Messages[idx]
							var el ui.Element
							isLast := idx == len(sess.Messages)-1
							s.renderChatMessage(msg, idx, isLast, &el)
							msgTargets[msg.ID] = el
						}
					})
				})
			})
		})

		ui.Show(func() bool { return scSt.Y() > 4 }, func() {
			ui.Box().Style(
				style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(16), style.Height(18),
				ui.GradientFill(ui.LinearGradient{From: t.Color.Canvas, To: t.Color.Canvas.Alpha(0), Angle: 180}),
			).PassThrough(true)
		})

		var landmarks []design.ScrollbarLandmark
		if sess != nil && len(sess.Messages) > 0 {
			landmarks = buildChatTurnLandmarks(sess.Messages, msgTargets)
		}
		design.RenderOverlayScrollbars(stageHost, sc, design.OverlayScrollbarOptions{
			Key:          "chat-" + s.chat.activeSessionID,
			Scroll:       scSt,
			Vertical:     true,
			SurfaceColor: t.Color.Canvas,
			Landmarks:    landmarks,
			OnUserScroll: func() {
				s.chat.autoFollow = false
				s.notify()
			},
		})

		ui.Show(func() bool {
			return !s.chat.autoFollow && scSt.MaxY() > 72 && (scSt.MaxY()-scSt.Y()) > 72
		}, func() {
			jumpLabel := tr("chat.action.scroll_bottom")
			ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(10), style.Justify(style.Center)).PassThrough(true).Children(func() {
				btn := ui.ButtonBase().Key("chat-scroll-bottom").Style(
					style.MinHeight(30), style.Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact),
					style.Align(style.Center), style.Justify(style.Center), style.Radius(t.Radius.Full),
					style.Background(t.Color.Elevated), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault),
					style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderStrong)),
				).Label(jumpLabel)
				design.ApplyShadow(btn, t.Elevation.XS)
				btn.OnClick(func() {
					s.chatScrollToBottom()
					s.notify()
				})
				btn.Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
						design.Icon(remixicon.ChevronDown).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgPrimary)).Role(ui.RoleNone)
						ui.Text(jumpLabel).Style(style.FontSize(t.Type.Caption), style.FontWeight(500), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
					})
				})
			})
		})
	})
}

func (s *viewState) renderChatRemoteTunnelNotice(target *chatTarget) {
	t := design.TokensOf()
	sc := design.StateScale(design.StateWarning)
	ui.Row().Key("chat-remote-tunnel-banner").Style(
		style.Width(style.Fill), style.Wrap(true), style.Align(style.Center),
		style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		style.Radius(12), style.Background(sc.SubtleBg), style.BorderWidth(1), style.BorderColor(sc.Border),
	).Children(func() {
		design.Icon(remixicon.Link).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(sc.Fg)).Role(ui.RoleNone)
		prettyText(trf("chat.notice.remote_unmapped", "machine", target.MachineName)).
			Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(180))
		tactileLabeledButton(labeledActionPrimary, remixicon.Link, tr("chat.action.open_tunnel")).
			OnClick(func() {
				s.chatOpenRemoteTunnel()
				s.notify()
			})
	})
}

func (s *viewState) renderChatReadyEmpty(target *chatTarget) {
	t := design.TokensOf()
	host := ui.Column().Key("chat-empty-ready").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Chapter), style.Padding(t.Space.Scale.S12, 0, 0, 0))
	containerW := containerWidth(host, 0)
	host.Children(func() {
		if target != nil {
			headingKey := pick(target.ready(), "chat.empty.ready_heading", "chat.empty.pending_heading")
			vStack(t.Space.Rel.Tight, func() {
				ui.Text(trf(headingKey, "model", target.ModelName)).Style(style.FontWeight(600), style.FontSize(t.Type.PageTitle), style.TextColor(t.Color.FgPrimary), style.MinWidth(0))
				ui.Text(trf("chat.empty.ready_meta", "engine", target.EngineName, "ctx", formatContextK(target.ContextLength))).
					Style(style.FontSize(t.Type.Body), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0))
			})
		}
		starters := []struct{ titleKey, promptKey string }{
			{"chat.starter.code_title", "chat.starter.code_prompt"},
			{"chat.starter.table_title", "chat.starter.table_prompt"},
			{"chat.starter.json_title", "chat.starter.json_prompt"},
			{"chat.starter.summary_title", "chat.starter.summary_prompt"},
		}
		cols := gridColumnsForWidth(containerW, 240, t.Space.Rel.Group, 2)
		disabled := target == nil || !target.ready() || s.chatIsStreaming()
		ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
			for i, item := range starters {
				title := tr(item.titleKey)
				prompt := tr(item.promptKey)
				cardAttrs := []style.Attr{
					style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic),
					style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Radius(14),
					style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle),
				}
				if !disabled {
					cardAttrs = append(cardAttrs,
						style.Hover(style.Background(t.Color.SurfaceHover), style.BorderColor(t.Color.BorderDefault)),
						style.Pressed(style.Background(t.Color.SurfacePressed), style.BorderColor(t.Color.BorderStrong)),
					)
				}
				card := ui.Column().Key(fmt.Sprintf("chat-starter-%d", i)).Style(cardAttrs...).
					Role(ui.RoleButton).Focusable().Disabled(disabled).Label(title)
				if !disabled {
					card.OnClick(func() {
						s.chatSendPrompt(prompt)
						s.notify()
					})
				}
				var titleEl ui.Element
				card.Children(func() {
					titleEl = ui.Text(title).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.MaxLines(2))
					ui.Text(prompt).Style(style.FontSize(t.Type.Caption), style.LineHeight(1.45), style.TextColor(t.Color.FgSecondary), style.MinWidth(0))
				})
				tooltipOnParentIfTruncated(card, titleEl, title, t.Type.Caption, 600)
			}
		})
	})
}
