package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderChatComposer() {
	c := ui.Current()
	target := s.activeChatTarget()
	if target == nil {
		return
	}
	t := tokens()
	sess := s.activeChatSession()
	targetReady := target.ready()
	inputDisabled := !targetReady
	draftSig := bindSignal(&s.chat.draft, false)

	ui.Box().Style(style.Width(style.Fill), style.NoShrink(true), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.Page, t.Space.Inset.Surface, t.Space.Inset.Page)).Children(func() {
		var composer ui.Element
		composer = ui.Column().Key("chat-composer").Style(
			style.Width(style.Fill), style.MaxWidth(760), style.AlignSelf(style.Center),
			style.Gap(t.Space.Rel.Tight),
			style.Padding(t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Inset.Surface),
			style.Radius(20), style.Background(t.Color.Surface),
			style.BorderWidth(1),
			style.BorderColor(func() style.Color {
				focused := !inputDisabled && composer.Valid() && composer.FocusWithin()
				if c.Preferences().HighContrast {
					return pick(focused, t.Color.Accent, t.Color.BorderStrong)
				}
				return pick(focused, t.Color.Accent.Alpha(.58), t.Color.BorderDefault)
			}),
		)
		applyShadow(composer, t.Elevation.XS)
		composer.Children(func() {
			s.renderChatComposerInput(inputDisabled, targetReady, draftSig)
			s.renderChatComposerToolbar(sess, targetReady, draftSig)
		})
	})
}

func (s *viewState) renderChatComposerInput(inputDisabled, targetReady bool, draftSig *ui.Signal[string]) {
	ph := tr("chat.composer.placeholder")
	submitDraft := func(draft string, clear func()) {
		if targetReady && strings.TrimSpace(draft) != "" && !s.chatIsStreaming() {
			s.chatSendPrompt(draft)
			if clear != nil {
				clear()
			}
			s.notify()
		}
	}
	studioTextBox(&s.chat.draft, design.TextBoxOptions{
		Multiline:   true,
		Placeholder: ph,
		OnSubmit: func() {
			submitDraft(draftSig.Peek(), nil)
		},
		OnTextKey: func(k ui.TextKey) bool {
			if k.Key != ui.KeyEnter || (k.Mods != 0 && k.Mods != ui.Cmd) {
				return false
			}
			submitDraft(k.Text(), func() { k.SetText("") })
			return true
		},
	}).Key("chat-composer-input").Style(
		style.Width(style.Fill), style.MinHeight(36), style.MaxHeight(160),
		style.Background(style.Transparent), style.BorderWidth(0), style.BorderColor(style.Transparent),
		style.Padding(0, scrollbarGutter, 0, 0),
	).Disabled(inputDisabled).FocusRing(false).Label(ph)
}

func (s *viewState) renderChatComposerToolbar(sess *core.ChatSession, targetReady bool, draftSig *ui.Signal[string]) {
	t := tokens()
	toolbar := ui.Row().Key("chat-composer-toolbar").Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight))
	studioTooltipGroup(toolbar, func() {
		if sess != nil {
			s.renderChatComposerLeadingControls(sess)
		}
		ui.Spacer()
		if !s.chatIsStreaming() {
			hint := trf("chat.composer.shortcut_hint",
				"send", ui.ShortcutText(0, ui.KeyEnter),
				"newline", ui.ShortcutText(ui.Shift, ui.KeyEnter))
			ui.Text(hint).Key("chat-composer-shortcut-hint").Style(
				style.FontSize(t.Type.ShellLabel),
				style.TextColor(t.Color.FgTertiary),
				style.NoShrink(true),
				style.SingleLine(true),
			)
		}
		s.renderChatComposerSubmitButton(targetReady, draftSig)
	})
}

func (s *viewState) renderChatComposerLeadingControls(sess *core.ChatSession) {
	t := tokens()
	thinkingSig := bindSignal(&sess.Params.ThinkingMode, true, func(bool) {
		s.chatSaveParams()
	})
	design.Switch(thinkingSig, tr("chat.thinking.label")).Key("chat-thinking-switch")
	ui.Box().Style(style.Width(1), style.Height(14), style.NoShrink(true), style.Background(t.Color.BorderSubtle))
	s.renderChatComposerParamsChip(sess)
	if len(sess.Messages) > 0 {
		streaming := s.chatIsStreaming()
		transparent := style.Transparent
		clearBtn := cardSquareIconButtonR(remixicon.Trash, tr("chat.action.clear"), cardSquareButtonStyle{
			size: 26, rad: t.Radius.Full, iconSize: 13,
			bg: transparent, hoverBg: pick(streaming, transparent, t.Color.SurfaceHover),
			pressedBg: pick(streaming, transparent, t.Color.SurfacePressed),
			border:    transparent, hoverBorder: transparent, pressedBorder: transparent,
			fg:      pick(streaming, t.Color.FgDisabled, t.Color.FgTertiary),
			hoverFg: pick(streaming, t.Color.FgDisabled, t.Color.FgPrimary),
		}).Disabled(streaming)
		if !streaming {
			clearBtn.OnClick(func() {
				s.chatClearActiveSession()
				s.notify()
			})
		}
	}
}

func (s *viewState) renderChatComposerParamsChip(sess *core.ChatSession) {
	t := tokens()
	summary := trf("chat.composer.params_chip",
		"temp", fmt.Sprintf("%.2g", sess.Params.Temperature),
		"max", sess.Params.MaxTokens)
	chip := ui.Row().Key("chat-composer-params").Group().Style(
		style.MinHeight(26), style.MaxWidth(style.Percent(100)), style.MinWidth(0),
		style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.Full),
		style.Hover(style.Background(t.Color.SurfaceHover)),
		style.Pressed(style.Background(t.Color.SurfacePressed)),
	).Role(ui.RoleButton).Focusable().Label(tr("chat.action.params"))
	chip.OnClick(func() {
		s.syncChatParamInputs()
		s.chat.paramsOpen = true
		s.notify()
	})
	chip.Children(func() {
		fgAttrs := style.Of(
			style.TextColor(t.Color.FgSecondary),
			style.GroupHover(style.TextColor(t.Color.FgPrimary)),
			style.GroupPressed(style.TextColor(t.Color.FgPrimary)),
		)
		design.Icon(remixicon.SlidersHorizontal).Style(style.Width(12), style.Height(12), style.NoShrink(true), fgAttrs).Role(ui.RoleNone)
		ui.Text(summary).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), fgAttrs, style.MinWidth(0), style.SingleLine(true))
	})
	studioTooltip(chip, tr("chat.action.params")+" · "+summary)
}

func (s *viewState) renderChatComposerSubmitButton(targetReady bool, draftSig *ui.Signal[string]) {
	t := tokens()
	if !s.chatIsStreaming() {
		sendTip := tr("chat.action.send") + " (" + ui.ShortcutText(0, ui.KeyEnter) + ")"
		ui.Dynamic(func() {
			canSend := targetReady && strings.TrimSpace(draftSig.Get()) != "" && !s.chatIsStreaming()
			bg := pick(canSend, t.Color.FgPrimary, t.Color.Sunken)
			fg := pick(canSend, t.Color.Surface, t.Color.FgTertiary)
			attrs := []style.Attr{
				style.Width(32), style.Height(32), style.NoShrink(true),
				style.Radius(t.Radius.Full), style.Align(style.Center), style.Justify(style.Center),
				style.Background(bg),
			}
			if canSend {
				attrs = append(attrs, style.Hover(style.Opacity(0.86)))
			}
			btn := ui.ButtonBase().Key("chat-send-circle").Style(attrs...).Disabled(!canSend).Label(tr("chat.action.send"))
			if canSend {
				btn.OnClick(func() {
					s.chatSendPrompt(draftSig.Peek())
					s.notify()
				})
			}
			btn.Children(func() {
				design.Icon(remixicon.ArrowUp).Style(style.Width(15), style.Height(15), style.TextColor(fg)).Role(ui.RoleNone)
			})
			studioTooltip(btn, sendTip)
		})
		return
	}
	stopTip := tr("chat.action.stop")
	btn := ui.ButtonBase().Key("chat-stop-circle").Style(
		style.Width(32), style.Height(32), style.NoShrink(true),
		style.Radius(t.Radius.Full), style.Align(style.Center), style.Justify(style.Center),
		style.Background(t.Color.FgPrimary),
		style.Hover(style.Opacity(0.86)),
	).Label(stopTip)
	btn.OnClick(func() {
		s.chatStopStream()
		s.notify()
	})
	btn.Children(func() {
		design.Icon(remixicon.Square).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.Surface)).Role(ui.RoleNone)
	})
	studioTooltip(btn, stopTip)
}
