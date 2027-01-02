package pages

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestChatAssistantKeepsThinkingExpandedWhenAnswerBodyIsEmptyAfterCompletion(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s, _ := t1ChatState(t, nil)
	const thought = "Step 1: analyzing semaphore race condition before final answer"
	msg := core.ChatMessage{
		ID:        "a-truncated",
		Role:      "assistant",
		Thinking:  thought,
		Content:   "",
		Status:    core.ChatStatusDone,
		Metrics:   core.ChatTurnMetrics{FinishReason: "length"},
		CreatedAt: time.Now().UTC(),
	}

	tt := ui.NewTesterWith(func() {
		ui.Themed(studioTheme).Children(func() {
			s.renderChatAssistantMessage(&msg, true, nil)
		})
	}, 760, 480, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	advanceSettle(tt, time.Second)

	requireTexts(t, tt, thought, tr("chat.notice.truncated_length"))
	rdCapture(t, tt, "ux-chat-truncated-thinking.png", 760, 480)
}
