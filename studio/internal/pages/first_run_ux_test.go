package pages

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestFirstRunUXChatEntriesOverviewInstalledAndFreshSession(t *testing.T) {
	if core.DefaultChatParams().ThinkingMode {
		t.Fatal("expected DefaultChatParams().ThinkingMode to default to false")
	}

	staleHistory := []core.ChatSession{{
		ID: "old-en-session", Title: "Old English Chat", TargetID: "svc-stopped-old-model",
		Params: core.DefaultChatParams(),
		Messages: []core.ChatMessage{
			{ID: "u-old", Role: "user", Content: "Old English prompt", Status: core.ChatStatusDone},
			{ID: "a-old", Role: "assistant", Content: "Old English reply", Status: core.ChatStatusDone},
		},
	}}

	// 1. Overview hardware strip offers a direct jump into Models -> Installed when local models exist.
	s, _ := newHeadlessChatState(t, staleHistory)
	s.selected = "overview"
	s.registry = core.Registry{
		Engines: []core.EngineAsset{{Name: "mlx-lm", Family: "mlx-lm", Path: "/engines/mlx-lm"}},
		Models: []core.ModelAsset{{
			Name: "Qwen3-0.6B-4bit", Format: "mlx", Available: true,
			SizeBytes: ptr(int64(335 << 20)), Path: "/models/qwen3-0.6b-4bit",
		}},
	}
	tt := testUI(s.view, 1280, 900)
	tt.Frame()
	installedBtn := l10n.TRf("overview.hw.open_installed_models", "count", 1)
	requireTexts(t, tt, installedBtn)
	click(t, tt, installedBtn)
	tt.Frame()
	if s.selected != "models" || s.modelsTab != modelsTabInstalled {
		t.Fatalf("expected overview installed-models CTA to open models/installed, got selected=%q tab=%d", s.selected, s.modelsTab)
	}

	// 2. Running installed model card exposes a prominent Chat button jumping to a fresh blank session.
	s.managedServices = []core.EngineState{{
		ServiceID: "svc-qwen06", State: "running", Origin: core.EngineOriginStandalone,
		ModelName: "Qwen3-0.6B-4bit", Model: "/models/qwen3-0.6b-4bit",
		EngineName: "mlx-lm", Family: "mlx-lm", Endpoint: "http://127.0.0.1:8088", ContextSize: 8192,
	}}
	bumpTestTester(tt)
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("models.serve.action.chat"))
	click(t, tt, l10n.TR("models.serve.action.chat")+" · Qwen3-0.6B-4bit")
	tt.Frame()
	settleMotion(tt)
	if s.selected != "chat" {
		t.Fatalf("expected model card Chat click to navigate to chat, got %q", s.selected)
	}
	if sess := s.activeChatSession(); sess == nil || len(sess.Messages) != 0 {
		t.Fatalf("expected fresh blank chat session instead of stale history, got %+v", sess)
	}
	if tt.HasText("Old English reply") {
		t.Fatal("stale English history should not appear when opening chat for a newly started model")
	}
	requireTexts(t, tt, l10n.TRf("chat.empty.ready_heading", "model", "Qwen3-0.6B-4bit"))

	// 3. Running Service card also exposes a primary Chat button targeting that service cleanly.
	s.chatSelectSession("old-en-session")
	s.navigateTo("services", "")
	bumpTestTester(tt)
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("services.card.action.chat"))
	tt.Frame()
	settleMotion(tt)
	if s.selected != "chat" || len(s.activeChatSession().Messages) != 0 {
		t.Fatalf("expected service card Chat click to open fresh blank session, got selected=%q msgs=%d", s.selected, len(s.activeChatSession().Messages))
	}

	// 4. Sidebar Chat click resets stale history bound to a stopped model into a fresh blank session.
	s.chatSelectSession("old-en-session")
	s.navigateTo("overview", "")
	bumpTestTester(tt)
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("chat.nav.label"))
	tt.Frame()
	settleMotion(tt)
	if s.selected != "chat" || len(s.activeChatSession().Messages) != 0 {
		t.Fatalf("expected sidebar Chat click with stale stopped-model history to open blank session, got selected=%q msgs=%d", s.selected, len(s.activeChatSession().Messages))
	}
}

func TestChatComposerEnterSendsShiftEnterNewlineAndVisibleHint(t *testing.T) {
	var received atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		received.Store(string(buf[:n]))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Got it.\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	s, svc := newHeadlessChatState(t, nil)
	s.managedServices = []core.EngineState{{
		ServiceID: "enter-1", State: "running", ModelName: "Qwen3-0.6B-4bit",
		ServedModel: "qwen3-0.6b", EngineName: "mlx-lm", Family: "mlx-lm",
		Endpoint: srv.URL, ContextSize: 8192,
	}}
	tt := testUI(s.view, 1280, 840)
	tt.Frame()

	// Shortcut hint is visible directly in the composer bar without hovering.
	wantHint := l10n.TRf("chat.composer.shortcut_hint",
		"send", ui.ShortcutText(0, ui.KeyEnter),
		"newline", ui.ShortcutText(ui.Shift, ui.KeyEnter))
	requireTexts(t, tt, wantHint)

	// Focus composer, type first line, Shift+Enter inserts newline without sending, Enter sends.
	click(t, tt, l10n.TR("chat.composer.placeholder"))
	tt.Type("Line 1")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("Line 2")
	tt.Frame()
	if s.chatIsStreaming() || len(s.activeChatSession().Messages) != 0 {
		t.Fatalf("expected Shift+Enter not to send prompt, got streaming=%v msgs=%d", s.chatIsStreaming(), len(s.activeChatSession().Messages))
	}
	if !strings.Contains(s.chat.draft, "\n") {
		t.Fatalf("expected Shift+Enter to insert newline in draft, got %q", s.chat.draft)
	}

	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	waitChatSnapshot(t, svc, s, "Enter key submit reply", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID == "" && len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) == 2 &&
			snap.Sessions[0].Messages[1].Status == core.ChatStatusDone
	})
	if s.chat.draft != "" {
		t.Fatalf("expected draft cleared after Enter send, got %q", s.chat.draft)
	}
	if got := s.activeChatSession().Messages[0].Content; got != "Line 1\nLine 2" {
		t.Fatalf("expected multiline prompt preserved, got %q", got)
	}
	if raw, _ := received.Load().(string); !strings.Contains(raw, `Line 1\nLine 2`) {
		t.Fatalf("expected server to receive multiline prompt payload, got %q", raw)
	}
}

func TestTopLevelPageSwitchHasNoExitOverlayGhosting(t *testing.T) {
	s := readyState("overview")
	s.registry = core.Registry{
		Models: []core.ModelAsset{{Name: "Local-Only-Model", Format: "gguf", Available: true, Path: "/models/a.gguf"}},
	}
	tt := ui.NewTesterWith(s.view, 1200, 800, ui.TesterOptions{})
	tt.Frame()
	overviewBtn := l10n.TRf("overview.hw.open_installed_models", "count", 1)
	requireTexts(t, tt, overviewBtn)

	// Switch to Services and sample mid-transition (50ms): outgoing Overview content must unmount immediately.
	s.selectPage("services")
	s.notify()
	tt.Frame()
	tt.Advance(50 * time.Millisecond)
	if tt.HasText(overviewBtn) {
		t.Fatalf("detected outgoing Overview text %q lingering mid-transition during page switch", overviewBtn)
	}
	requireTexts(t, tt, l10n.TR("services.empty.title"))
}
