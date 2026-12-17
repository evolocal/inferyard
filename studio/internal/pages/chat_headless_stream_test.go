package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type chatStagedTurn struct {
	thinkArrived chan struct{}
	allowContent chan struct{}
	contentSent  chan struct{}
	allowFinish  chan struct{}
}

type chatTurnGate struct {
	mu            sync.Mutex
	failNext      atomic.Bool
	holdForCancel atomic.Bool
	staged        *chatStagedTurn
	cancelReady   chan struct{}
}

func waitChan(t *testing.T, ch <-chan struct{}, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(4 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func (g *chatTurnGate) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	if g.failNext.Swap(false) {
		http.Error(w, `{"error":{"message":"upstream overloaded"}}`, http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	lastUser := ""
	for i := len(body.Messages) - 1; i >= 0; i-- {
		if body.Messages[i].Role == "user" {
			lastUser = body.Messages[i].Content
			break
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	flusher, _ := w.(http.Flusher)
	writeSSE := func(payload string) {
		_, _ = fmt.Fprint(w, "data: "+payload+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}

	if g.holdForCancel.Swap(false) {
		writeSSE(`{"choices":[{"delta":{"content":"Partial stream before stop"}}]}`)
		g.mu.Lock()
		ch := g.cancelReady
		g.cancelReady = nil
		g.mu.Unlock()
		if ch != nil {
			close(ch)
		}
		<-r.Context().Done()
		return
	}

	g.mu.Lock()
	staged := g.staged
	g.staged = nil
	g.mu.Unlock()

	if staged != nil {
		writeSSE(`{"choices":[{"delta":{"reasoning_content":"Analyzing StreamMetrics layout"}}]}`)
		close(staged.thinkArrived)
		select {
		case <-staged.allowContent:
		case <-r.Context().Done():
			return
		}
		writeSSE(`{"choices":[{"delta":{"content":"Metrics helper:\n\n` + "```go\\ntype StreamMetrics struct { TTFTMs int64 }\\n```" + `"}}]}`)
		close(staged.contentSent)
		select {
		case <-staged.allowFinish:
		case <-r.Context().Done():
			return
		}
	} else {
		reply, _ := json.Marshal("Reply for: " + lastUser)
		writeSSE(`{"choices":[{"delta":{"content":` + string(reply) + `}}]}`)
	}
	writeSSE(`{"choices":[],"usage":{"prompt_tokens":44,"completion_tokens":32},"timings":{"predicted_n":32,"predicted_ms":400.0}}`)
	writeSSE(`[DONE]`)
}

func TestChatHeadlessStreamingStopEditErrorRecoveryAndAutoExit(t *testing.T) {
	staged := &chatStagedTurn{
		thinkArrived: make(chan struct{}),
		allowContent: make(chan struct{}),
		contentSent:  make(chan struct{}),
		allowFinish:  make(chan struct{}),
	}
	gate := &chatTurnGate{staged: staged}
	srv := httptest.NewServer(http.HandlerFunc(gate.serve))
	defer srv.Close()

	s, svc := newHeadlessChatState(t, nil)
	s.managedServices = []core.EngineState{{
		ServiceID: "sse-1", State: "running", ModelName: "Qwen3-8B-Q4_K_M",
		ServedModel: "qwen3-8b", EngineName: "llama.cpp", Family: "llama-cpp",
		Endpoint: srv.URL, ContextSize: 32768,
	}}
	tt := testUI(s.view, 1280, 900)
	tt.Frame()

	// 1. Starter card triggers real SSE: observe Thinking -> Streaming -> Done deterministically.
	click(t, tt, l10n.TR("chat.starter.code_title"))
	waitChan(t, staged.thinkArrived, "thinking SSE chunk")
	waitChatSnapshot(t, svc, s, "thinking delta", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID != "" && len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) == 2 &&
			snap.Sessions[0].Messages[1].Status == core.ChatStatusThinking
	})
	tt.Frame()
	if !s.chatIsStreaming() {
		t.Fatal("expected active streaming during thinking phase")
	}
	requireRole(t, tt, ui.RoleButton, l10n.TR("chat.action.stop"))

	close(staged.allowContent)
	waitChan(t, staged.contentSent, "content SSE chunk")
	waitChatSnapshot(t, svc, s, "streaming content delta", func(snap core.ChatSnapshot) bool {
		return len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) == 2 &&
			snap.Sessions[0].Messages[1].Status == core.ChatStatusStreaming &&
			strings.Contains(snap.Sessions[0].Messages[1].Content, "StreamMetrics")
	})
	tt.Frame()
	close(staged.allowFinish)
	waitChatSnapshot(t, svc, s, "stream completion", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID == "" && len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) == 2 &&
			snap.Sessions[0].Messages[1].Status == core.ChatStatusDone
	})
	tt.Frame()
	last := s.activeChatSession().Messages[1]
	if last.Status != core.ChatStatusDone || !strings.Contains(last.Content, "StreamMetrics") {
		t.Fatalf("expected completed reply with StreamMetrics, got %+v", last)
	}

	// 2. Regenerate + Stop mid-stream via real Stop button.
	cancelReady := make(chan struct{})
	gate.mu.Lock()
	gate.cancelReady = cancelReady
	gate.mu.Unlock()
	gate.holdForCancel.Store(true)
	click(t, tt, l10n.TR("chat.action.regenerate"))
	waitChan(t, cancelReady, "regenerate partial stream")
	waitChatSnapshot(t, svc, s, "regenerate streaming", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID != "" && len(snap.Sessions[0].Messages) == 2 &&
			strings.Contains(snap.Sessions[0].Messages[1].Content, "Partial stream")
	})
	tt.Frame()
	click(t, tt, l10n.TR("chat.action.stop"))
	waitChatSnapshot(t, svc, s, "stopped stream", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID == "" && snap.Sessions[0].Messages[1].Status == core.ChatStatusStopped
	})
	tt.Frame()
	if s.chatIsStreaming() || s.activeChatSession().Messages[1].Status != core.ChatStatusStopped {
		t.Fatalf("expected stopped status after stop click, got %+v", s.activeChatSession().Messages[1])
	}

	// 3. Edit user message: cancel edit first, then edit & resend.
	userMsgID := s.activeChatSession().Messages[0].ID
	s.chatStartEdit(userMsgID)
	bumpTestTester(tt)
	tt.Frame()
	click(t, tt, l10n.TR("common.cancel"))
	tt.Frame()
	if s.chat.editingMsgID != "" {
		t.Fatal("expected cancel to exit edit mode")
	}
	s.chatStartEdit(userMsgID)
	s.chat.editingDraft = "Edited prompt text"
	bumpTestTester(tt)
	tt.Frame()
	click(t, tt, l10n.TR("chat.action.save_send"))
	waitChatSnapshot(t, svc, s, "edited resend done", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID == "" && len(snap.Sessions[0].Messages) == 2 &&
			snap.Sessions[0].Messages[1].Status == core.ChatStatusDone &&
			strings.Contains(snap.Sessions[0].Messages[1].Content, "Edited prompt text")
	})
	tt.Frame()

	// 4. Error + Retry recovery.
	gate.failNext.Store(true)
	s.chatSendPrompt("trigger failure")
	waitChatSnapshot(t, svc, s, "error turn", func(snap core.ChatSnapshot) bool {
		msgs := snap.Sessions[0].Messages
		return snap.StreamingMessageID == "" && len(msgs) == 4 && msgs[3].Status == core.ChatStatusError
	})
	tt.Frame()
	requireRole(t, tt, ui.RoleButton, l10n.TR("chat.action.retry"))
	click(t, tt, l10n.TR("chat.action.retry"))
	waitChatSnapshot(t, svc, s, "retry recovery", func(snap core.ChatSnapshot) bool {
		msgs := snap.Sessions[0].Messages
		return snap.StreamingMessageID == "" && len(msgs) == 4 &&
			msgs[3].Status == core.ChatStatusDone && strings.Contains(msgs[3].Content, "trigger failure")
	})
	tt.Frame()

	// 5. Stopping all services auto-exits Chat to Services and hides Chat nav.
	s.managedServices = nil
	bumpTestTester(tt)
	tt.Frame()
	if s.selected != "services" {
		t.Fatalf("expected auto-exit to services when all services stop, got %q", s.selected)
	}
	if _, ok := tt.AccessNamed(l10n.TR("chat.nav.label")); ok {
		t.Fatal("expected Chat nav hidden after all services stop")
	}
}
