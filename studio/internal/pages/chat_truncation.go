package pages

import (
	s "github.com/egoist/mygo/style"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func chatThinkingAutoExpand(msg *core.ChatMessage, hiddenThink, hasVisBody bool) bool {
	return msg != nil && msg.Status == core.ChatStatusDone && !hiddenThink && !hasVisBody && swpTrim(msg.Thinking) != ""
}

func (v *viewState) chatThinkingEffectiveExpanded(msg *core.ChatMessage, hiddenThink, isThinking, settled, hasVisBody bool) bool {
	if msg != nil {
		if val, explicit := v.chat.expandedThinking[msg.ID]; explicit {
			return val
		}
	}
	if hiddenThink {
		return false
	}
	return isThinking || !settled || chatThinkingAutoExpand(msg, hiddenThink, hasVisBody)
}

func (v *viewState) chatToggleThinking(enabled bool) {
	if sess := v.activeChatSession(); sess != nil {
		core.ApplyChatThinkingModeDefault(&sess.Params, enabled)
		v.chatSyncParamInputs()
	}
	v.chatSaveParams()
}

func (v *viewState) renderChatAssistantBodyAndNotices(msg *core.ChatMessage, visibleBody string, bodyBuf *design.StreamBuffer, hasVisBody bool) {
	t, _, in, rel := swpTok()
	if hasVisBody {
		mdF := func() { v.chatMarkdownBlocks(msg.ID, visibleBody, bodyBuf) }
		vStack(rel.Group, mdF).Key("chat-content-" + msg.ID).Style(swpMin0)
	}
	if msg == nil || msg.Status != core.ChatStatusDone {
		return
	}
	if msg.Metrics.FinishReason != "length" {
		return
	}
	sc := design.StateScale(design.StateWarning)
	hcBorderOr(
		hWrap(rel.Tight, func() {
			capTxt(tr("chat.notice.truncated_length"), sc.Fg, s.LineHeight(1.5), s.Grow(1), s.MinWidth(160)).Selectable()
		}).Key("chat-truncated-"+msg.ID).Style(s.Padding(in.NestedY, in.NestedX), s.Radius(t.Radius.Control)),
		t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border,
	)
}
