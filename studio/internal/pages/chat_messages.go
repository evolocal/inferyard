package pages

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderChatMessage(c *ui.Context, msg *core.ChatMessage, idx int, isLast bool, handle *ui.Handle) {
	if msg.Role == "user" {
		s.renderChatUserMessage(c, msg, idx, handle)
		return
	}
	s.renderChatAssistantMessage(c, msg, isLast, handle)
}

func (s *viewState) renderChatUserMessage(c *ui.Context, msg *core.ChatMessage, idx int, handle *ui.Handle) {
	t := tokens(c)
	topPad := pick(idx > 0, t.Space.Inset.Surface, float32(0))
	msgTr := sizeHeightTransition(c)
	if motionAnimated(c) {
		msgTr.Position = true
	}
	col := ui.Column(c.Key("chat-msg-"+msg.ID)).FillWidth().MinWidth(0).Padding(topPad, 0, 0, 0).
		Transition(msgTr)
	if handle != nil {
		col.Bind(handle)
	}
	col.Children(func() {
		if s.chat.editingMsgID == msg.ID {
			card := ui.Column(c.Key("chat-edit-"+msg.ID)).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedX, t.Space.Inset.NestedX).Radius(16).
				Background(t.Color.Surface).Border(1, t.Color.Accent.Alpha(.55))
			applyShadow(card, t.Elevation.XS)
			card.Children(func() {
				studioTextBox(c.Key("chat-edit-input-"+msg.ID), &s.chat.editingDraft, components.TextBoxOptions{Multiline: true}).
					FillWidth().MinHeight(48).MaxHeight(140).Background(ui.Transparent).Border(0, ui.Transparent).FocusRing(false).
					Label(tr(c, "chat.action.edit"))
				ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Tight).Children(func() {
					outlineButton(c, tr(c, "common.cancel")).OnClick(s.chatCancelEdit)
					primaryButton(c, tr(c, "chat.action.save_send")).
						Disabled(strings.TrimSpace(s.chat.editingDraft) == "").OnClick(s.chatCommitEdit)
				})
			})
			return
		}

		bubbleBg := pick(c.Theme().Dark, t.Color.SurfaceHover, t.Color.Sunken)
		row := ui.Row(c.Key("chat-user-row-"+msg.ID)).FillWidth().MinWidth(0).AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Tight)
		studioTooltipGroup(c, row, func() {
			streaming := s.chatIsStreaming()
			actions := ui.Row(c.Key("chat-user-actions-"+msg.ID)).Width(52).MinHeight(24).Shrink(0).
				AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Atomic)
			if streaming {
				actions.Opacity(0).PassThrough()
			} else {
				actions.Opacity(pick(row.Hovered(), float32(1), float32(0))).Children(func() {
					s.renderChatCopyAction(c, "user-"+msg.ID, tr(c, "chat.action.copy"), msg.Content, true)
					transparent := ui.RGBA(0, 0, 0, 0)
					if cardSquareIconButtonR(c, remixicon.SlidersHorizontal, tr(c, "chat.action.edit"), cardSquareButtonStyle{
						size: 24, rad: t.Radius.SM, iconSize: 12,
						bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
						border: transparent, hoverBorder: transparent, pressedBorder: transparent,
						fg: t.Color.FgTertiary, hoverFg: t.Color.FgPrimary,
					}).Clicked() {
						s.chatStartEdit(msg.ID)
					}
				})
			}
			ui.Column(c).MinWidth(0).Shrink(1).MaxWidth(560).Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface).Radius(18).Background(bubbleBg).Children(func() {
				ui.Text(c, msg.Content).FontSize(t.Type.Body).LineHeight(1.55).TextColor(t.Color.FgPrimary).MinWidth(0).Selectable()
			})
		})
	})
}

func (s *viewState) renderChatAssistantMessage(c *ui.Context, msg *core.ChatMessage, isLast bool, handle *ui.Handle) {
	t := tokens(c)
	isThinking := msg.Status == core.ChatStatusThinking
	isStreamingBody := msg.Status == core.ChatStatusStreaming
	isActive := isThinking || isStreamingBody
	reduced := !motionAnimated(c)

	var thinkBuf *design.StreamBuffer
	if msg.Thinking != "" || isThinking {
		thinkBuf = s.streams.Sync(c, "chat-think-"+msg.ID, design.StreamConfig{
			Effect: design.StreamEffectDecode,
			Unit:   design.StreamUnitLetter,
		}, msg.Thinking, isThinking)
	} else {
		// Finish any previously created wait/thinking buffer so it never leaks IsActive.
		thinkBuf = s.streams.FinishIfExists(c, "chat-think-"+msg.ID)
	}

	var bodyBuf *design.StreamBuffer
	if msg.Content != "" || isStreamingBody {
		bodyBuf = s.streams.Sync(c, "chat-body-"+msg.ID, design.StreamConfig{
			Effect: design.StreamEffectBlurIn,
			Unit:   design.StreamUnitWord,
		}, msg.Content, isStreamingBody)
	} else {
		bodyBuf = s.streams.FinishIfExists(c, "chat-body-"+msg.ID)
	}

	if msg.Status == core.ChatStatusDone && bodyBuf != nil && bodyBuf.ConsumeCompletionAnnouncement() {
		c.Announce(tr(c, "chat.status.response_ready"))
	}

	msgBusy := isActive || (thinkBuf != nil && !thinkBuf.Settled()) || (bodyBuf != nil && !bodyBuf.Settled())
	now := c.Now()
	visibleBody := ""
	if bodyBuf != nil {
		visibleBody = bodyBuf.VisibleText()
	}
	hasVisibleBody := strings.TrimSpace(visibleBody) != ""
	hasThinkBlock := thinkBuf != nil && msg.Thinking != ""

	// Choose a single wait buffer anchored at the top-left of the message content
	// so the rose never teleports when transitioning from thinking wait to text.
	var waitBuf *design.StreamBuffer
	var waitKey string
	if thinkBuf != nil && thinkBuf.WaitActive(now) {
		waitBuf, waitKey = thinkBuf, "chat-think-"+msg.ID
	} else if bodyBuf != nil && bodyBuf.WaitActive(now) && !isThinking {
		waitBuf, waitKey = bodyBuf, "chat-body-"+msg.ID
	}

	col := ui.Column(c.Key("chat-msg-"+msg.ID)).FillWidth().Gap(t.Space.Rel.Group).Busy(msgBusy)
	if handle != nil {
		col.Bind(handle)
	}
	col.Children(func() {
		if msg.Status == core.ChatStatusStopped {
			ui.Row(c).FillWidth().MinHeight(badgeRowMinHeight(c)).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				smBadge(c, tr(c, "chat.status.stopped"), stateNeutral, badgeSoft)
			})
		}

		hasAnyContent := hasThinkBlock || hasVisibleBody
		if hasAnyContent || waitBuf != nil {
			ui.Box(c.Key("chat-stage-" + msg.ID)).FillWidth().MinWidth(0).Children(func() {
				if hasAnyContent {
					ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Children(func() {
						if hasThinkBlock {
							s.renderChatThinkingBlock(c, msg, thinkBuf, reduced)
						}
						if hasVisibleBody {
							ui.Column(c.Key("chat-content-" + msg.ID)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Children(func() {
								s.renderChatMarkdownBlocks(c, msg.ID, visibleBody, bodyBuf)
							})
						}
					})
				}
				if waitBuf != nil {
					waitOpts := design.StreamWaitOptions{
						Key:       waitKey,
						Label:     tr(c, "chat.wait.thinking"),
						Font:      ui.Font{Family: geistFontFamily, Size: t.Type.Caption, Weight: 500, Lang: uiLang(c)},
						Ink:       t.Color.FgPrimary,
						Dark:      c.Theme().Dark,
						Reduced:   reduced,
						Buffer:    waitBuf,
						Overlayed: hasAnyContent,
					}
					if hasAnyContent {
						ui.Box(c).Absolute().Top(0).Left(0).PassThrough().Children(func() {
							design.StreamWaitIndicator(c, waitOpts)
						})
					} else {
						design.StreamWaitIndicator(c, waitOpts)
					}
				}
			})
		}

		collapseReveal(c, "chat-err-reveal-"+msg.ID, msg.Status == core.ChatStatusError, 0, func() {
			sc := stateScale(c, stateDanger)
			ui.Row(c.Key("chat-err-"+msg.ID)).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
				Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(10).
				Background(sc.SubtleBg).Border(1, sc.Border).Children(func() {
				components.Icon(c, remixicon.CircleAlert).Size(15, 15).Shrink(0).TextColor(sc.Fg).Role(ui.RoleNone)
				ui.Text(c, msg.ErrorText).FontSize(t.Type.Caption).LineHeight(1.5).TextColor(sc.Fg).Grow(1).MinWidth(160).Selectable()
				if isLast && !s.chatIsStreaming() {
					inlineButton(c, components.ButtonSecondary, tr(c, "chat.action.retry")).
						OnClick(s.chatRegenerateLast)
				}
			})
		})

		if msg.Status != core.ChatStatusError {
			s.renderChatMessageFooter(c, msg, isLast, isActive)
		}
	})
}

func (s *viewState) renderChatThinkingBlock(c *ui.Context, msg *core.ChatMessage, thinkBuf *design.StreamBuffer, reduced bool) {
	t := tokens(c)
	isThinking := msg.Status == core.ChatStatusThinking
	visibleThink := thinkBuf.VisibleText()
	hasVisibleThink := strings.TrimSpace(visibleThink) != ""

	expanded := s.chatThinkingExpanded(msg.ID) || isThinking || !thinkBuf.Settled()
	title := tr(c, "chat.thinking.header")
	if msg.Metrics.ThinkingMs > 0 {
		title = trf(c, "chat.thinking.header_timed", "sec", fmt.Sprintf("%.1f", float64(msg.Metrics.ThinkingMs)/1000.0))
	}
	ui.Column(c.Key("chat-think-"+msg.ID)).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
		toggle := ui.Row(c.Key("chat-think-toggle-"+msg.ID)).AlignSelf(ui.Start).MinHeight(26).AlignItems(ui.Center).
			Gap(t.Space.Rel.Atomic).Padding(0, t.Space.Inset.ControlCompact, 0, t.Space.Inset.ControlY).Radius(t.Radius.SM).
			Role(ui.RoleButton).Focusable().Label(title)
		hovered := !isThinking && toggle.Hovered()
		if hovered {
			toggle.Background(t.Color.SurfaceHover)
		}
		if toggle.Clicked() && !isThinking {
			s.toggleChatThinkingExpanded(msg.ID)
		}
		fg := pick(hovered, t.Color.FgPrimary, t.Color.FgSecondary)
		toggle.Children(func() {
			ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				icon := pick(expanded, remixicon.ChevronDown, remixicon.ChevronRight)
				components.Icon(c, icon).Size(13, 13).Shrink(0).TextColor(fg).Role(ui.RoleNone)
			})
			ui.Text(c, title).FontWeight(500).FontSize(t.Type.Caption).FontFeatures("tnum").
				TextColor(fg).SingleLine()
		})

		collapseReveal(c, "chat-think-body-"+msg.ID, expanded && hasVisibleThink, t.Space.Rel.Atomic, func() {
			railCol := pick(isThinking, t.Color.Accent, t.Color.BorderDefault)
			ui.Row(c).FillWidth().Gap(t.Space.Rel.Group).Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.ControlY, t.Space.Inset.NestedY).Children(func() {
				ui.Box(c).Width(2).FillHeight().Shrink(0).Radius(1).Background(railCol)
				ui.Box(c).Grow(1).MinWidth(0).Children(func() {
					design.StreamText(c, visibleThink, design.StreamTextOptions{
						Key:        "think-" + msg.ID,
						Font:       ui.Font{Family: geistFontFamily, Size: t.Type.Caption, LineHeight: 1.6, Lang: uiLang(c)},
						Color:      t.Color.FgSecondary,
						Dark:       c.Theme().Dark,
						Reduced:    reduced,
						Selectable: true,
						Buffer:     thinkBuf,
					})
				})
			})
		})
	})
}

func (s *viewState) renderChatCopyAction(c *ui.Context, copyKey, label, text string, compact bool) {
	t := tokens(c)
	copied := s.chatIsCopied(copyKey)
	icon := pick(copied, remixicon.Check, remixicon.Copy)
	tip := pick(copied, tr(c, "chat.action.copied"), label)
	fg := pick(copied, stateScale(c, stateSuccess).Fg, t.Color.FgTertiary)
	var btn ui.Element
	if compact {
		transparent := ui.RGBA(0, 0, 0, 0)
		btn = cardSquareIconButtonR(c, icon, tip, cardSquareButtonStyle{
			size: 24, rad: t.Radius.SM, iconSize: 13,
			bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
			border: transparent, hoverBorder: transparent, pressedBorder: transparent,
			fg: fg, hoverFg: pick(copied, fg, t.Color.FgPrimary),
		})
	} else {
		btn = cardGhostIconButton(c, icon, tip)
		if copied {
			btn.TextColor(fg)
		}
	}
	if btn.Clicked() {
		s.chatCopyText(c, copyKey, text)
	}
}

func (s *viewState) renderChatMessageFooter(c *ui.Context, msg *core.ChatMessage, isLast, isActive bool) {
	t := tokens(c)
	parts := make([]string, 0, 3)
	if msg.Metrics.TTFTMs != nil {
		parts = append(parts, trf(c, "chat.metric.ttft", "sec", fmt.Sprintf("%.2f", float64(*msg.Metrics.TTFTMs)/1000.0)))
	}
	if msg.Metrics.DecodeTokPerSec != nil {
		parts = append(parts, trf(c, "chat.metric.decode", "rate", fmt.Sprintf("%.1f", *msg.Metrics.DecodeTokPerSec)))
	} else if msg.Metrics.OutputThroughputTokPerSec != nil {
		parts = append(parts, trf(c, "chat.metric.throughput", "rate", fmt.Sprintf("%.1f", *msg.Metrics.OutputThroughputTokPerSec)))
	}
	if msg.Metrics.CompletionTokens > 0 {
		parts = append(parts, trf(c, "chat.metric.tokens", "count", msg.Metrics.CompletionTokens))
	}
	footer := ui.Row(c.Key("chat-footer-"+msg.ID)).FillWidth().MinWidth(0).MinHeight(26).
		AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.ControlY, 0, 0, 0)
	studioTooltipGroup(c, footer, func() {
		// Copy and Regenerate fade in once the answer ends.
		showActions := !isActive && !s.chatIsStreaming()
		if showActions && (msg.Content != "" || isLast) {
			actionRow := ui.Row(c.Key("chat-footer-actions-" + msg.ID)).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic)
			if motionAnimated(c) {
				actionRow.Transition(ui.ElementTransition{
					Duration: 220 * time.Millisecond,
					Ease:     ui.EaseOut,
					Enter:    &ui.Motion{Opacity: 0},
				})
			}
			actionRow.Children(func() {
				if msg.Content != "" {
					s.renderChatCopyAction(c, "msg-"+msg.ID, tr(c, "chat.action.copy"), msg.Content, true)
				}
				if isLast {
					transparent := ui.RGBA(0, 0, 0, 0)
					if cardSquareIconButtonR(c, remixicon.RotateCw, tr(c, "chat.action.regenerate"), cardSquareButtonStyle{
						size: 24, rad: t.Radius.SM, iconSize: 13,
						bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
						border: transparent, hoverBorder: transparent, pressedBorder: transparent,
						fg: t.Color.FgTertiary, hoverFg: t.Color.FgPrimary,
					}).Clicked() {
						s.chatRegenerateLast()
					}
				}
			})
		}
		ui.Spacer(c)
		if len(parts) > 0 {
			metricsText := strings.Join(parts, " · ")
			mEl := ui.Text(c, metricsText).FontSize(t.Type.ShellLabel).FontFeatures("tnum").
				TextColor(t.Color.FgTertiary).Shrink(1).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, mEl, metricsText, metricsText, t.Type.ShellLabel, false)
		}
	})
}
