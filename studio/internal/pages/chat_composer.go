package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) renderChatComposer(c *ui.Context) {
	target := s.activeChatTarget()
	if target == nil {
		return
	}
	t := tokens(c)
	sess := s.activeChatSession()
	canSend := target.ready() && strings.TrimSpace(s.chat.draft) != "" && !s.chatIsStreaming()
	inputDisabled := !target.ready()

	ui.Box(c).FillWidth().Shrink(0).Padding(t.Space.Inset.ControlY, t.Space.Inset.Page, t.Space.Inset.Surface, t.Space.Inset.Page).Children(func() {
		composer := ui.Column(c.Key("chat-composer")).FillWidth().MaxWidth(760).AlignSelf(ui.Center).
			Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Inset.Surface).Radius(20).Background(t.Color.Surface)
		focused := !inputDisabled && composer.FocusWithin()
		borderCol := pick(focused, t.Color.Accent.Alpha(.58), t.Color.BorderDefault)
		if c.Preferences().HighContrast {
			borderCol = pick(focused, t.Color.Accent, t.Color.BorderStrong)
		}
		composer.Border(1, borderCol)
		applyShadow(composer, t.Elevation.XS)
		composer.Children(func() {
			s.renderChatComposerInput(c, inputDisabled, canSend)
			s.renderChatComposerToolbar(c, sess, canSend)
		})
	})
}

func (s *viewState) renderChatComposerInput(c *ui.Context, inputDisabled, canSend bool) {
	box := studioTextBox(c.Key("chat-composer-input"), &s.chat.draft, components.TextBoxOptions{
		Multiline: true,
	}).FillWidth().MinHeight(36).MaxHeight(160).Disabled(inputDisabled).
		Background(ui.Transparent).Border(0, ui.Transparent).FocusRing(false).Padding(0, scrollbarGutter, 0, 0).
		Placeholder(tr(c, "chat.composer.placeholder")).
		Label(tr(c, "chat.composer.placeholder"))
	box.OnShortcut(ui.Cmd, ui.KeyEnter, func() {
		if canSend {
			s.chatSendPrompt(s.chat.draft)
		}
	})
}

func (s *viewState) renderChatComposerToolbar(c *ui.Context, sess *core.ChatSession, canSend bool) {
	toolbar := ui.Row(c.Key("chat-composer-toolbar")).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).Gap(tokens(c).Space.Rel.Tight)
	studioTooltipGroup(c, toolbar, func() {
		if sess != nil {
			s.renderChatComposerLeadingControls(c, sess)
		}
		ui.Spacer(c)
		s.renderChatComposerSubmitButton(c, canSend)
	})
}

func (s *viewState) renderChatComposerLeadingControls(c *ui.Context, sess *core.ChatSession) {
	t := tokens(c)
	prevThinking := sess.Params.ThinkingMode
	components.Switch(c.Key("chat-thinking-switch"), &sess.Params.ThinkingMode, tr(c, "chat.thinking.label"))
	if sess.Params.ThinkingMode != prevThinking {
		s.chatSaveParams()
	}
	ui.Box(c).Width(1).Height(14).Shrink(0).Background(t.Color.BorderSubtle)
	s.renderChatComposerParamsChip(c, sess)
	if len(sess.Messages) > 0 {
		streaming := s.chatIsStreaming()
		transparent := ui.RGBA(0, 0, 0, 0)
		clearBtn := cardSquareIconButtonR(c, remixicon.Trash, tr(c, "chat.action.clear"), cardSquareButtonStyle{
			size: 26, rad: t.Radius.Full, iconSize: 13,
			bg: transparent, hoverBg: pick(streaming, transparent, t.Color.SurfaceHover),
			pressedBg: pick(streaming, transparent, t.Color.SurfacePressed),
			border: transparent, hoverBorder: transparent, pressedBorder: transparent,
			fg: pick(streaming, t.Color.FgDisabled, t.Color.FgTertiary),
			hoverFg: pick(streaming, t.Color.FgDisabled, t.Color.FgPrimary),
		}).Disabled(streaming)
		if !streaming && clearBtn.Clicked() {
			s.chatClearActiveSession()
		}
	}
}

func (s *viewState) renderChatComposerParamsChip(c *ui.Context, sess *core.ChatSession) {
	t := tokens(c)
	summary := trf(c, "chat.composer.params_chip",
		"temp", fmt.Sprintf("%.2g", sess.Params.Temperature),
		"max", sess.Params.MaxTokens)
	chip := ui.Row(c.Key("chat-composer-params")).MinHeight(26).MaxWidthPercent(100).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).Radius(t.Radius.Full).
		Role(ui.RoleButton).Focusable().Label(tr(c, "chat.action.params"))
	if chip.Pressed() {
		chip.Background(t.Color.SurfacePressed)
	} else if chip.Hovered() {
		chip.Background(t.Color.SurfaceHover)
	}
	if chip.Clicked() {
		s.syncChatParamInputs()
		s.chat.paramsOpen = true
	}
	chip.Children(func() {
		fg := pick(chip.Hovered() || chip.Pressed(), t.Color.FgPrimary, t.Color.FgSecondary)
		components.Icon(c, remixicon.SlidersHorizontal).Size(12, 12).Shrink(0).TextColor(fg).Role(ui.RoleNone)
		ui.Text(c, summary).FontSize(t.Type.ShellLabel).FontFeatures("tnum").TextColor(fg).MinWidth(0).SingleLine()
	})
	studioTooltip(c, chip, tr(c, "chat.action.params")+" · "+summary)
}

func (s *viewState) renderChatComposerSubmitButton(c *ui.Context, canSend bool) {
	t := tokens(c)
	if !s.chatIsStreaming() {
		sendTip := tr(c, "chat.action.send") + " (" + ui.ShortcutText(ui.Cmd, ui.KeyEnter) + ")"
		bg := pick(canSend, t.Color.FgPrimary, t.Color.Sunken)
		fg := pick(canSend, t.Color.Surface, t.Color.FgTertiary)
		btn := ui.ButtonBase(c.Key("chat-send-circle")).Size(32, 32).Shrink(0).
			Radius(t.Radius.Full).AlignItems(ui.Center).Justify(ui.Center).
			Background(bg).Disabled(!canSend).Label(tr(c, "chat.action.send"))
		if canSend && btn.Hovered() {
			btn.Opacity(0.86)
		}
		if canSend && btn.Clicked() {
			s.chatSendPrompt(s.chat.draft)
		}
		btn.Children(func() {
			components.Icon(c, remixicon.ArrowUp).Size(15, 15).TextColor(fg).Role(ui.RoleNone)
		})
		studioTooltip(c, btn, sendTip)
		return
	}
	stopTip := tr(c, "chat.action.stop")
	btn := ui.ButtonBase(c.Key("chat-stop-circle")).Size(32, 32).Shrink(0).
		Radius(t.Radius.Full).AlignItems(ui.Center).Justify(ui.Center).
		Background(t.Color.FgPrimary).Label(stopTip)
	if btn.Hovered() {
		btn.Opacity(0.86)
	}
	if btn.Clicked() {
		s.chatStopStream()
	}
	btn.Children(func() {
		components.Icon(c, remixicon.Square).Size(12, 12).TextColor(t.Color.Surface).Role(ui.RoleNone)
	})
	studioTooltip(c, btn, stopTip)
}
