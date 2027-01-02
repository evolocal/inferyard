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
			s.reactiveSection(func() {
				s.renderChatAssistantMessage(&msg, true, nil)
			})()
		})
	}, 760, 480, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	advanceSettle(tt, time.Second)

	requireTexts(t, tt, thought, tr("chat.notice.truncated_length"))
	rdCapture(t, tt, "ux-chat-truncated-thinking.png", 760, 480)

	btn := requireRole(t, tt, ui.RoleButton, tr("chat.thinking.header"))
	tt.ClickAt(ui.Point{X: btn.Bounds.X + btn.Bounds.W/2, Y: btn.Bounds.Y + btn.Bounds.H/2})
	tt.Frame()
	advanceSettle(tt, time.Second)
	if val, ok := s.chat.expandedThinking["a-truncated"]; !ok || val {
		t.Fatalf("expected explicit collapsed state false, got ok=%v val=%v", ok, val)
	}
	requireNoTexts(t, tt, thought)

	btn = requireRole(t, tt, ui.RoleButton, tr("chat.thinking.header"))
	tt.ClickAt(ui.Point{X: btn.Bounds.X + btn.Bounds.W/2, Y: btn.Bounds.Y + btn.Bounds.H/2})
	tt.Frame()
	advanceSettle(tt, time.Second)
	if val, ok := s.chat.expandedThinking["a-truncated"]; !ok || !val {
		t.Fatalf("expected explicit expanded state true, got ok=%v val=%v", ok, val)
	}
	requireTexts(t, tt, thought)
}

func TestChatAssistantDoesNotRevealHiddenThinkingWhenStoppedWithEmptyBody(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s, _ := t1ChatState(t, nil)
	const hiddenThought = "Secret internal reasoning on stopped hidden turn"
	msg := core.ChatMessage{
		ID:                      "a-stopped-hidden",
		Role:                    "assistant",
		Thinking:                hiddenThought,
		ThinkingHiddenByDefault: true,
		Content:                 "",
		Status:                  core.ChatStatusStopped,
		CreatedAt:               time.Now().UTC(),
	}

	tt := ui.NewTesterWith(func() {
		ui.Themed(studioTheme).Children(func() {
			s.reactiveSection(func() {
				s.renderChatAssistantMessage(&msg, true, nil)
			})()
		})
	}, 760, 480, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	advanceSettle(tt, time.Second)

	requireNoTexts(t, tt, hiddenThought)
}
