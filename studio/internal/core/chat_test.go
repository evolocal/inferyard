package core

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestChatStreamMissingDecodeTimingsAndStop(t *testing.T) {
	blockCh := make(chan struct{})
	var slowMode atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		if slowMode.Load() {
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-blockCh:
			}
			return
		}
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"mlx reply\"}}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":20}}\n\n")
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer close(blockCh)
	defer srv.Close()

	svc, err := New(t.Context(), Options{SettingsPath: filepath.Join(t.TempDir(), "settings.json")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Shutdown(context.Background()) }()

	// Engine without timings (e.g. mlx-lm) keeps DecodeTokPerSec nil and computes OutputThroughputTokPerSec.
	sess := svc.CreateChatSession("svc-mlx", ChatParams{ThinkingMode: false, Temperature: 0.5, TopP: 0.9, MaxTokens: 256})
	_, apiErr := svc.SendChatMessage(ChatSendRequest{
		SessionID: sess.ID, Endpoint: srv.URL, Model: "Qwen3.5-9B", EngineFamily: "mlx-lm",
		Prompt: "test mlx", Params: sess.Params,
	})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	snap := waitForChatIdle(t, svc, 3*time.Second)
	m := snap.Sessions[0].Messages[1].Metrics
	if m.DecodeTokPerSec != nil {
		t.Fatalf("expected nil DecodeTokPerSec when engine omits timings, got %v", *m.DecodeTokPerSec)
	}
	if m.OutputThroughputTokPerSec == nil || *m.OutputThroughputTokPerSec <= 0 {
		t.Fatalf("expected positive OutputThroughputTokPerSec fallback, got %+v", m)
	}

	// Stop mid-stream cleanly cancels HTTP request and preserves partial tokens.
	slowMode.Store(true)
	_, apiErr = svc.SendChatMessage(ChatSendRequest{
		SessionID: sess.ID, Endpoint: srv.URL, Model: "Qwen3.5-9B", EngineFamily: "mlx-lm",
		Prompt: "slow prompt", Params: sess.Params,
	})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur := svc.ChatSnapshot()
		if len(cur.Sessions[0].Messages) >= 4 && cur.Sessions[0].Messages[3].Content == "partial" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !svc.StopChatStream() {
		t.Fatal("expected StopChatStream to cancel active stream")
	}
	afterStop := svc.ChatSnapshot()
	last := afterStop.Sessions[0].Messages[len(afterStop.Sessions[0].Messages)-1]
	if afterStop.StreamingMessageID != "" || last.Status != ChatStatusStopped || last.Content != "partial" {
		t.Fatalf("expected stopped status preserving partial text, got %+v", last)
	}
}

func TestChatPrematureEOFNonStreamingTimingsShutdownAndLeanEvents(t *testing.T) {
	// 1. Premature SSE EOF without [DONE] or finish_reason preserves partial content and marks error.
	eofSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial text\"}}]}\n\n")
	}))
	defer eofSrv.Close()

	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "settings.json")
	svc, err := New(t.Context(), Options{SettingsPath: settingsPath})
	if err != nil {
		t.Fatal(err)
	}
	_, off, cursor := svc.Bus.Subscribe()
	defer off()

	sess := svc.CreateChatSession("svc-eof", ChatParams{SystemPrompt: "SECRET-SYS-PROMPT", ThinkingMode: false, Temperature: 0.5, TopP: 0.9, MaxTokens: 128})
	if _, apiErr := svc.SendChatMessage(ChatSendRequest{
		SessionID: sess.ID, Endpoint: eofSrv.URL, Model: "m", Prompt: "SECRET-USER-PROMPT", Params: sess.Params,
	}); apiErr != nil {
		t.Fatal(apiErr)
	}
	snap := waitForChatIdle(t, svc, 3*time.Second)
	reply := snap.Sessions[0].Messages[1]
	if reply.Status != ChatStatusError || reply.Content != "partial text" {
		t.Fatalf("expected truncated stream error preserving partial text, got %+v", reply)
	}

	// Verify chat.updated bus events only carry revision seq and never leak chat content.
	events, _, _ := svc.Bus.After(cursor)
	sawChatEvent := false
	for _, ev := range events {
		if ev.Type != "chat.updated" {
			continue
		}
		sawChatEvent = true
		body := string(ev.Data)
		if strings.Contains(body, "SECRET-SYS-PROMPT") || strings.Contains(body, "SECRET-USER-PROMPT") || strings.Contains(body, "partial text") {
			t.Fatalf("chat.updated event leaked conversation content: %s", body)
		}
		if !strings.Contains(body, `"seq"`) {
			t.Fatalf("expected seq field in chat.updated event, got %s", body)
		}
	}
	if !sawChatEvent {
		t.Fatal("expected at least one chat.updated event")
	}

	// 2. Non-streaming JSON fallback must not fabricate TTFT or ThinkingMs.
	jsonSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		time.Sleep(25 * time.Millisecond)
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"reasoning_content":"thought","content":"atomic reply"}}],"usage":{"prompt_tokens":12,"completion_tokens":8}}`)
	}))
	defer jsonSrv.Close()

	_, apiErr := svc.SendChatMessage(ChatSendRequest{
		SessionID: sess.ID, Endpoint: jsonSrv.URL, Model: "m", Prompt: "json fallback", Params: sess.Params,
	})
	if apiErr != nil {
		t.Fatal(apiErr)
	}
	snap = waitForChatIdle(t, svc, 3*time.Second)
	last := snap.Sessions[0].Messages[len(snap.Sessions[0].Messages)-1]
	if last.Status != ChatStatusDone || last.Content != "atomic reply" || last.Thinking != "thought" {
		t.Fatalf("unexpected non-streaming reply: %+v", last)
	}
	if last.Metrics.TTFTMs != nil || last.Metrics.ThinkingMs != 0 {
		t.Fatalf("expected nil TTFT and 0 ThinkingMs for non-streaming JSON, got %+v", last.Metrics)
	}

	// 3. Graceful shutdown mid-stream persists already-streamed partial text as stopped.
	gotChunk := make(chan struct{}, 1)
	hold := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"saved before quit\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case gotChunk <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-hold:
		}
	}))
	defer close(hold)
	defer slowSrv.Close()

	if _, apiErr := svc.SendChatMessage(ChatSendRequest{
		SessionID: sess.ID, Endpoint: slowSrv.URL, Model: "m", Prompt: "quit mid stream", Params: sess.Params,
	}); apiErr != nil {
		t.Fatal(apiErr)
	}
	<-gotChunk
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cur := svc.ChatSnapshot().Sessions[0]
		if cur.Messages[len(cur.Messages)-1].Content == "saved before quit" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = svc.Shutdown(context.Background())

	svc2, err := New(t.Context(), Options{SettingsPath: settingsPath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc2.Shutdown(context.Background()) }()
	restored := svc2.ChatSnapshot().Sessions[0]
	finalMsg := restored.Messages[len(restored.Messages)-1]
	if finalMsg.Status != ChatStatusStopped || finalMsg.Content != "saved before quit" {
		t.Fatalf("expected partial text saved on shutdown, got status=%q content=%q", finalMsg.Status, finalMsg.Content)
	}
}

func waitForChatIdle(t *testing.T, svc *Service, timeout time.Duration) ChatSnapshot {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		snap := svc.ChatSnapshot()
		if snap.StreamingMessageID == "" {
			return snap
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for chat stream to finish")
	return ChatSnapshot{}
}
