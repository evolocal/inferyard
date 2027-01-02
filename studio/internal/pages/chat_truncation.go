package pages

import (
	s "github.com/egoist/mygo/style"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func chatThinkingShouldStayExpanded(msg *core.ChatMessage, hiddenThink, userExpanded, isThinking, settled, hasVisBody bool) bool {
	if msg != nil && !isThinking && !hasVisBody && swpTrim(msg.Thinking) != "" {
		return true
	}
	if hiddenThink {
		return userExpanded
	}
	return userExpanded || isThinking || !settled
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
