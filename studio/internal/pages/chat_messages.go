package pages

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderChatMessage(msg *core.ChatMessage, idx int, isLast bool, target *ui.Element) {
	if msg.Role == "user" {
		s.renderChatUserMessage(msg, idx, target)
		return
	}
	s.renderChatAssistantMessage(msg, isLast, target)
}

func (s *viewState) renderChatUserMessage(msg *core.ChatMessage, idx int, target *ui.Element) {
	t := tokens()
	topPad := pick(idx > 0, t.Space.Inset.Surface, float32(0))
	var msgTr style.Attr
	if motionAnimated() {
		k := design.MotionAccordion
		tk := k.Tokens()
		msgTr = ui.Animate(&ui.Transition{
			Animation: ui.Animation{Duration: max(k.Dur(tk.Duration), time.Millisecond), Ease: design.MotionEaseOut},
			Height:    true,
			Position:  true,
		})
	}
	col := ui.Column().Key("chat-msg-"+msg.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(topPad, 0, 0, 0), msgTr)
	if target != nil {
		col.Ref(target)
	}
	col.Children(func() {
		if s.chat.editingMsgID == msg.ID {
			editSig := bindSignal(&s.chat.editingDraft, false)
			card := ui.Column().Key("chat-edit-"+msg.ID).Style(
				style.Width(style.Fill), style.Gap(t.Space.Rel.Tight),
				style.Padding(t.Space.Inset.NestedX, t.Space.Inset.NestedX), style.Radius(16),
				style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.Accent.Alpha(.55)),
			)
			applyShadow(card, t.Elevation.XS)
			card.Children(func() {
				studioTextBox(&s.chat.editingDraft, design.TextBoxOptions{Multiline: true}).
					Key("chat-edit-input-"+msg.ID).
					Style(style.Width(style.Fill), style.MinHeight(48), style.MaxHeight(140), style.Background(style.Transparent), style.BorderWidth(0), style.BorderColor(style.Transparent)).
					FocusRing(false).Label(tr("chat.action.edit"))
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
					outlineButton(tr("common.cancel")).OnClick(func() {
						s.chatCancelEdit()
						s.notify()
					})
					primaryButton(tr("chat.action.save_send")).
						Disabled(func() bool { return strings.TrimSpace(editSig.Get()) == "" }).
						OnClick(func() {
							s.chatCommitEdit()
							s.notify()
						})
				})
			})
			return
		}

		bubbleBg := pick(currentTheme().Dark, t.Color.SurfaceHover, t.Color.Sunken)
		row := ui.Row().Key("chat-user-row-"+msg.ID).Group().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight))
		studioTooltipGroup(row, func() {
			streaming := s.chatIsStreaming()
			actions := ui.Row().Key("chat-user-actions-"+msg.ID).Style(style.Width(52), style.MinHeight(24), style.NoShrink(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Atomic))
			if streaming {
				actions.Style(style.Opacity(0)).PassThrough(true)
			} else {
				actions.Style(style.Opacity(0), style.GroupHover(style.Opacity(1))).Children(func() {
					s.renderChatCopyAction("user-"+msg.ID, tr("chat.action.copy"), msg.Content, true)
					transparent := style.Transparent
					cardSquareIconButtonR(remixicon.SlidersHorizontal, tr("chat.action.edit"), cardSquareButtonStyle{
						size: 24, rad: t.Radius.SM, iconSize: 12,
						bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
						border: transparent, hoverBorder: transparent, pressedBorder: transparent,
						fg: t.Color.FgTertiary, hoverFg: t.Color.FgPrimary,
					}).OnClick(func() {
						s.chatStartEdit(msg.ID)
						s.notify()
					})
				})
			}
			ui.Column().Style(style.MinWidth(0), style.Shrink(1), style.MaxWidth(560), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), style.Radius(18), style.Background(bubbleBg)).Children(func() {
				ui.Text(msg.Content).Style(style.FontSize(t.Type.Body), style.LineHeight(1.55), style.TextColor(t.Color.FgPrimary), style.MinWidth(0)).Selectable()
			})
		})
	})
}

func (s *viewState) renderChatAssistantMessage(msg *core.ChatMessage, isLast bool, target *ui.Element) {
	c := ui.Current()
	t := tokens()
	isThinking := msg.Status == core.ChatStatusThinking
	isStreamingBody := msg.Status == core.ChatStatusStreaming
	isActive := isThinking || isStreamingBody
	reduced := !motionAnimated()

	thinkText := strings.TrimLeft(msg.Thinking, " \t\r\n")
	thinkKey := "chat-think-" + msg.ID
	var thinkBuf *design.StreamBuffer
	if isThinking || s.streams.Has(thinkKey) {
		if thinkText != "" || isThinking {
			thinkBuf = s.streams.Sync(thinkKey, design.StreamConfig{
				Effect: design.StreamEffectDecode,
				Unit:   design.StreamUnitLetter,
			}, thinkText, isThinking)
		} else {
			thinkBuf = s.streams.FinishIfExists(thinkKey)
		}
	}

	bodyText := pick(strings.TrimSpace(msg.Content) != "", msg.Content, "")
	bodyKey := "chat-body-" + msg.ID
	var bodyBuf *design.StreamBuffer
	if isStreamingBody || s.streams.Has(bodyKey) {
		if bodyText != "" || isStreamingBody {
			bodyBuf = s.streams.Sync(bodyKey, design.StreamConfig{
				Effect: design.StreamEffectBlurIn,
				Unit:   design.StreamUnitWord,
			}, bodyText, isStreamingBody)
		} else {
			bodyBuf = s.streams.FinishIfExists(bodyKey)
		}
	}

	if msg.Status == core.ChatStatusDone && bodyBuf != nil && bodyBuf.ConsumeCompletionAnnouncement() {
		c.Announce(tr("chat.status.response_ready"))
	}

	msgBusy := isActive || (thinkBuf != nil && !thinkBuf.Settled()) || (bodyBuf != nil && !bodyBuf.Settled())
	now := c.Now()
	visibleBody := bodyText
	if bodyBuf != nil {
		visibleBody = bodyBuf.VisibleText()
	}
	hasVisibleBody := strings.TrimSpace(visibleBody) != ""
	hasThinkBlock := thinkText != "" && (thinkBuf != nil || !isThinking)

	var waitBuf *design.StreamBuffer
	var waitKey string
	if thinkBuf != nil && thinkBuf.WaitActive(now) {
		waitBuf, waitKey = thinkBuf, "chat-think-"+msg.ID
	} else if bodyBuf != nil && bodyBuf.WaitActive(now) && !isThinking {
		waitBuf, waitKey = bodyBuf, "chat-body-"+msg.ID
	}

	col := ui.Column().Key("chat-msg-"+msg.ID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group)).Busy(msgBusy)
	if target != nil {
		col.Ref(target)
	}
	col.Children(func() {
		if msg.Status == core.ChatStatusStopped {
			ui.Row().Style(style.Width(style.Fill), style.MinHeight(badgeRowMinHeight()), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				smBadge(tr("chat.status.stopped"), stateNeutral, badgeSoft)
			})
		}

		hasAnyContent := hasThinkBlock || hasVisibleBody
		if hasAnyContent || waitBuf != nil {
			ui.Box().Key("chat-stage-"+msg.ID).Style(style.Width(style.Fill), style.MinWidth(0)).Children(func() {
				if hasAnyContent {
					ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group)).Children(func() {
						if hasThinkBlock {
							s.renderChatThinkingBlock(msg, thinkBuf, reduced)
						}
						if hasVisibleBody {
							ui.Column().Key("chat-content-"+msg.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group)).Children(func() {
								s.renderChatMarkdownBlocks(msg.ID, visibleBody, bodyBuf)
							})
						}
					})
				}
				if waitBuf != nil {
					waitLabel := tr(pick(isThinking, "chat.wait.thinking", "chat.wait.generating"))
					waitOpts := design.StreamWaitOptions{
						Key:       waitKey,
						Label:     waitLabel,
						Font:      ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500, Lang: uiLang()},
						Ink:       t.Color.FgPrimary,
						Dark:      currentTheme().Dark,
						Reduced:   reduced,
						Buffer:    waitBuf,
						Overlayed: hasAnyContent,
					}
					if hasAnyContent {
						ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0)).PassThrough(true).Children(func() {
							design.StreamWaitIndicator(waitOpts)
						})
					} else {
						design.StreamWaitIndicator(waitOpts)
					}
				}
			})
		}

		collapseReveal("chat-err-reveal-"+msg.ID, msg.Status == core.ChatStatusError, 0, func() {
			sc := stateScale(stateDanger)
			ui.Row().Key("chat-err-"+msg.ID).Style(
				style.Width(style.Fill), style.Wrap(true), style.Align(style.Center),
				style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
				style.Radius(10), style.Background(sc.SubtleBg), style.BorderWidth(1), style.BorderColor(sc.Border),
			).Children(func() {
				design.Icon(remixicon.CircleAlert).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(sc.Fg)).Role(ui.RoleNone)
				ui.Text(msg.ErrorText).Style(style.FontSize(t.Type.Caption), style.LineHeight(1.5), style.TextColor(sc.Fg), style.Grow(1), style.MinWidth(160)).Selectable()
				if isLast && !s.chatIsStreaming() {
					inlineButton(design.ButtonSecondary, tr("chat.action.retry")).
						OnClick(func() {
							s.chatRegenerateLast()
							s.notify()
						})
				}
			})
		})

		if msg.Status != core.ChatStatusError {
			s.renderChatMessageFooter(msg, isLast, isActive)
		}
	})
}

func (s *viewState) renderChatThinkingBlock(msg *core.ChatMessage, thinkBuf *design.StreamBuffer, reduced bool) {
	t := tokens()
	isThinking := msg.Status == core.ChatStatusThinking
	visibleThink := strings.TrimLeft(msg.Thinking, " \t\r\n")
	settled := true
	if thinkBuf != nil {
		visibleThink = thinkBuf.VisibleText()
		settled = thinkBuf.Settled()
	}
	hasVisibleThink := strings.TrimSpace(visibleThink) != ""

	expanded := s.chatThinkingExpanded(msg.ID) || isThinking || !settled
	title := tr("chat.thinking.header")
	if isThinking {
		if msg.Metrics.ThinkingMs >= 100 {
			title = trf("chat.thinking.active_timed", "sec", fmt.Sprintf("%.1f", float64(msg.Metrics.ThinkingMs)/1000.0))
		} else {
			title = tr("chat.status.thinking")
		}
	} else if msg.Metrics.ThinkingMs > 0 {
		title = trf("chat.thinking.header_timed", "sec", fmt.Sprintf("%.1f", float64(msg.Metrics.ThinkingMs)/1000.0))
	}
	ui.Column().Key("chat-think-"+msg.ID).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		toggleAttrs := []style.Attr{
			style.AlignSelf(style.Start), style.MinHeight(26), style.Align(style.Center),
			style.Gap(t.Space.Rel.Atomic), style.Padding(0, t.Space.Inset.ControlCompact, 0, t.Space.Inset.ControlY),
			style.Radius(t.Radius.SM),
		}
		if !isThinking {
			toggleAttrs = append(toggleAttrs, style.Hover(style.Background(t.Color.SurfaceHover)))
		}
		toggle := ui.Row().Key("chat-think-toggle-" + msg.ID).Group().Style(toggleAttrs...).
			Role(ui.RoleButton).Focusable().Label(title)
		if !isThinking {
			toggle.OnClick(func() {
				s.toggleChatThinkingExpanded(msg.ID)
				s.notify()
			})
		}
		fgAttrs := []style.Attr{style.TextColor(t.Color.FgSecondary)}
		if !isThinking {
			fgAttrs = append(fgAttrs, style.GroupHover(style.TextColor(t.Color.FgPrimary)))
		}
		fgStyle := style.Of(fgAttrs...)
		toggle.Children(func() {
			ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				icon := pick(expanded, remixicon.ChevronDown, remixicon.ChevronRight)
				design.Icon(icon).Style(style.Width(13), style.Height(13), style.NoShrink(true), fgStyle).Role(ui.RoleNone)
			})
			ui.Text(title).Style(style.FontWeight(500), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), fgStyle, style.SingleLine(true))
			if isThinking {
				dotLoader(dots.PatternTyping, 12, t.Color.Accent, "")
			}
		})

		collapseReveal("chat-think-body-"+msg.ID, expanded && hasVisibleThink, t.Space.Rel.Atomic, func() {
			railCol := pick(isThinking, t.Color.Accent, t.Color.BorderDefault)
			ui.Row().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedY)).Children(func() {
				ui.Box().Style(style.Width(2), style.Height(style.Fill), style.NoShrink(true), style.Radius(1), style.Background(railCol))
				ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					design.StreamText(visibleThink, design.StreamTextOptions{
						Key:        "think-" + msg.ID,
						Font:       ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Lang: uiLang()},
						LineHeight: 1.6,
						Color:      t.Color.FgSecondary,
						Dark:       currentTheme().Dark,
						Reduced:    reduced,
						Selectable: true,
						Buffer:     thinkBuf,
					})
				})
			})
		})
	})
}

func (s *viewState) renderChatCopyAction(copyKey, label, text string, compact bool) {
	t := tokens()
	copied := s.chatIsCopied(copyKey)
	icon := pick(copied, remixicon.Check, remixicon.Copy)
	tip := pick(copied, tr("chat.action.copied"), label)
	fg := pick(copied, stateScale(stateSuccess).Fg, t.Color.FgTertiary)
	var btn ui.Element
	if compact {
		transparent := style.Transparent
		btn = cardSquareIconButtonR(icon, tip, cardSquareButtonStyle{
			size: 24, rad: t.Radius.SM, iconSize: 13,
			bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
			border: transparent, hoverBorder: transparent, pressedBorder: transparent,
			fg: fg, hoverFg: pick(copied, fg, t.Color.FgPrimary),
		})
	} else {
		btn = cardGhostIconButton(icon, tip)
		if copied {
			btn.Style(style.TextColor(fg))
		}
	}
	btn.OnClick(func() {
		s.chatCopyText(copyKey, text)
		s.notify()
	})
}

func (s *viewState) renderChatMessageFooter(msg *core.ChatMessage, isLast, isActive bool) {
	t := tokens()
	parts := make([]string, 0, 3)
	if msg.Metrics.TTFTMs != nil {
		parts = append(parts, trf("chat.metric.ttft", "sec", fmt.Sprintf("%.2f", float64(*msg.Metrics.TTFTMs)/1000.0)))
	}
	if msg.Metrics.DecodeTokPerSec != nil {
		parts = append(parts, trf("chat.metric.decode", "rate", fmt.Sprintf("%.1f", *msg.Metrics.DecodeTokPerSec)))
	} else if msg.Metrics.OutputThroughputTokPerSec != nil {
		parts = append(parts, trf("chat.metric.throughput", "rate", fmt.Sprintf("%.1f", *msg.Metrics.OutputThroughputTokPerSec)))
	}
	if msg.Metrics.CompletionTokens > 0 {
		parts = append(parts, trf("chat.metric.tokens", "count", msg.Metrics.CompletionTokens))
	}
	footer := ui.Row().Key("chat-footer-"+msg.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(26), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
	studioTooltipGroup(footer, func() {
		showActions := !isActive && !s.chatIsStreaming()
		if showActions && (msg.Content != "" || isLast) {
			actionAttrs := []style.Attr{style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)}
			if motionAnimated() {
				actionAttrs = append(actionAttrs,
					style.Enter(style.Opacity(0)),
					ui.Animate(&ui.Transition{
						Animation: ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut},
						Opacity:   true,
					}),
				)
			}
			actionRow := ui.Row().Key("chat-footer-actions-" + msg.ID).Style(actionAttrs...)
			actionRow.Children(func() {
				if msg.Content != "" {
					s.renderChatCopyAction("msg-"+msg.ID, tr("chat.action.copy"), msg.Content, true)
				}
				if isLast {
					transparent := style.Transparent
					cardSquareIconButtonR(remixicon.RotateCw, tr("chat.action.regenerate"), cardSquareButtonStyle{
						size: 24, rad: t.Radius.SM, iconSize: 13,
						bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
						border: transparent, hoverBorder: transparent, pressedBorder: transparent,
						fg: t.Color.FgTertiary, hoverFg: t.Color.FgPrimary,
					}).OnClick(func() {
						s.chatRegenerateLast()
						s.notify()
					})
				}
			})
		}
		ui.Spacer()
		if len(parts) > 0 {
			metricsText := strings.Join(parts, " · ")
			mEl := ui.Text(metricsText).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.Shrink(1), style.MinWidth(0), style.SingleLine(true))
			studioTooltipIfTruncated(mEl, metricsText, metricsText, t.Type.ShellLabel, false)
		}
	})
}
