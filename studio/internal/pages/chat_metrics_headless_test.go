package pages

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestChatThinkingMetricsAndHeadersHeadless(t *testing.T) {
	renderWithMessages := func(t *testing.T, msgs ...core.ChatMessage) (*ui.Tester, *viewState) {
		t.Helper()
		s := readyState("chat")
		s.managedServices = []core.EngineState{t1ChatLocalSvc("local-1", "Qwen3-8B", "qwen3-8b", "http://127.0.0.1:18080", 16384)}
		all := append([]core.ChatMessage{t1ChatMsg("u1", "user", "Hi")}, msgs...)
		s.chat.sessions = []core.ChatSession{t1ChatSess("sess-m", "Metrics", 0, all...)}
		s.chat.activeSessionID = "sess-m"
		if n := len(msgs); n > 0 && msgs[n-1].Status == core.ChatStatusThinking {
			s.chat.streamingSessionID, s.chat.streamingMsgID = "sess-m", msgs[n-1].ID
		}
		return t1Render(t, s.view, 1280, 900), s
	}
	t.Run("footer_splits_first_token_and_first_answer_when_thinking_present", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		msg := core.ChatMessage{ID: "a-1", Role: "assistant", Thinking: "reasoning", Content: "answer", Status: core.ChatStatusDone,
			Metrics: core.ChatTurnMetrics{TTFTMs: ptr(int64(1200)), FirstAnswerMs: ptr(int64(3400)), ThinkingMs: 2200, CompletionTokens: 12}}
		tt, _ := renderWithMessages(t, msg)
		requireTexts(t, tt, trf("chat.metric.first_token", "sec", "1.20"), trf("chat.metric.first_answer", "sec", "3.40"), "12 token")
		requireNoTexts(t, tt, trf("chat.metric.ttft", "sec", "1.20"))
	})
	t.Run("footer_first_token_only_while_thinking_and_ttft_without_thinking", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		thinking := core.ChatMessage{ID: "a-2", Role: "assistant", Thinking: "still reasoning", Status: core.ChatStatusThinking,
			Metrics: core.ChatTurnMetrics{TTFTMs: ptr(int64(1200)), ThinkingMs: 1200}}
		tt, _ := renderWithMessages(t, thinking)
		requireTexts(t, tt, trf("chat.metric.first_token", "sec", "1.20"))
		requireNoTexts(t, tt, trf("chat.metric.first_answer", "sec", "1.20"), trf("chat.metric.ttft", "sec", "1.20"))

		plain := core.ChatMessage{ID: "a-3", Role: "assistant", Content: "plain answer", Status: core.ChatStatusDone,
			Metrics: core.ChatTurnMetrics{TTFTMs: ptr(int64(1200)), CompletionTokens: 5}}
		tt2, _ := renderWithMessages(t, plain)
		requireTexts(t, tt2, trf("chat.metric.ttft", "sec", "1.20"), "5 token")
		requireNoTexts(t, tt2, trf("chat.metric.first_token", "sec", "1.20"), trf("chat.metric.first_answer", "sec", "1.20"))
	})
	t.Run("collapsed_thinking_titles_clarify_hidden_reasoning_and_keep_settled_prefix", func(t *testing.T) {
		for _, tc := range []struct {
			loc, activeNeedle, settledPrefix string
		}{
			{l10n.LanguageZhHans, "已按设置折叠", "已折叠思考"},
			{l10n.LanguageEn, "collapsed by setting", "Collapsed thinking"},
		} {
			func() {
				defer l10n.SetTestLocale(tc.loc)()
				if got := chatThinkingHeaderTitle(true, true, 1200, "1.2"); got != trf("chat.thinking.hidden_active_timed", "sec", "1.2") || !strings.Contains(got, tc.activeNeedle) {
					t.Fatalf("%s active hidden title mismatch: %q", tc.loc, got)
				}
				if got := chatThinkingHeaderTitle(true, true, 0, "0.0"); got != tr("chat.thinking.hidden_active") || !strings.Contains(got, tc.activeNeedle) {
					t.Fatalf("%s short active hidden title mismatch: %q", tc.loc, got)
				}
				settled := chatThinkingHeaderTitle(true, false, 1200, "1.2")
				if settled != trf("chat.thinking.hidden_header_timed", "sec", "1.2") || !strings.HasPrefix(settled, tc.settledPrefix) {
					t.Fatalf("%s settled hidden title mismatch: %q", tc.loc, settled)
				}
				msg := core.ChatMessage{ID: "a-h", Role: "assistant", Thinking: "hidden reasoning", ThinkingHiddenByDefault: true, Status: core.ChatStatusThinking,
					Metrics: core.ChatTurnMetrics{ThinkingMs: 1200, ThinkingHiddenByDefault: true, TTFTMs: ptr(int64(1200))}}
				tt, s := renderWithMessages(t, msg)
				active := trf("chat.thinking.hidden_active_timed", "sec", "1.2")
				requireRole(t, tt, ui.RoleButton, active)
				requireTexts(t, tt, trf("chat.metric.first_token", "sec", "1.20"))
				requireNoTexts(t, tt, trf("chat.metric.ttft", "sec", "1.20"))
				s.chat.sessions[0].Messages[1].Status = core.ChatStatusDone
				s.chat.sessions[0].Messages[1].Content = "Final answer"
				s.chat.streamingSessionID, s.chat.streamingMsgID = "", ""
				settleFrames(tt)
				settledTitle := trf("chat.thinking.hidden_header_timed", "sec", "1.2")
				requireRole(t, tt, ui.RoleButton, settledTitle)
				requireTexts(t, tt, "Final answer", tc.settledPrefix)
				requireNoTexts(t, tt, "hidden reasoning")
			}()
		}
	})
}
