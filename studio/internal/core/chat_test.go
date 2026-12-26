package core

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStreamChatCompletionNaNAndInfParams(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name string
		temp float64
		topP float64
	}{
		{"nan", math.NaN(), math.NaN()},
		{"pos_inf", math.Inf(1), math.Inf(1)},
		{"neg_inf", math.Inf(-1), math.Inf(-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receivedBody = nil
			var got strings.Builder
			_, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{
				Endpoint: srv.URL,
				Model:    "test-model",
				Prompt:   "hello",
				Params:   ChatParams{Temperature: tc.temp, TopP: tc.topP, MaxTokens: 256},
			}, nil, func(d ChatStreamDelta) {
				got.WriteString(d.Content)
			})
			if err != nil {
				t.Fatalf("StreamChatCompletion(%s): %v", tc.name, err)
			}
			if got.String() != "ok" {
				t.Fatalf("content = %q, want ok", got.String())
			}
			var payload map[string]any
			if len(receivedBody) == 0 || json.Unmarshal(receivedBody, &payload) != nil {
				t.Fatalf("expected valid JSON POST body, got %q", string(receivedBody))
			}
			if payload["temperature"] != 0.7 || payload["top_p"] != 0.9 {
				t.Fatalf("normalized params mismatch: temp=%v top_p=%v", payload["temperature"], payload["top_p"])
			}
		})
	}
}

func TestStreamChatCompletionErrorsAndValidResponses(t *testing.T) {
	errCases := []struct {
		name        string
		contentType string
		body        string
		wantSubstr  string
	}{
		{
			name:        "sse_string_error_frame",
			contentType: "text/event-stream",
			body:        "data: {\"error\":\"context_length_exceeded\"}\n\ndata: [DONE]\n\n",
			wantSubstr:  "context_length_exceeded",
		},
		{
			name:        "sse_object_error_without_message",
			contentType: "text/event-stream",
			body:        "data: {\"error\":{\"code\":\"server_error\",\"type\":\"internal\"}}\n\ndata: [DONE]\n\n",
			wantSubstr:  "server_error",
		},
		{
			name:        "sse_truncated_json_chunk",
			contentType: "text/event-stream",
			body:        "data: {\"choices\":[{\"delta\":{\"content\":\"hel\n\ndata: [DONE]\n\n",
			wantSubstr:  "invalid SSE chunk JSON",
		},
		{
			name:        "json_200_error_detail",
			contentType: "application/json",
			body:        `{"detail":"backend overloaded"}`,
			wantSubstr:  "backend overloaded",
		},
		{
			name:        "json_200_empty_object",
			contentType: "application/json",
			body:        `{}`,
			wantSubstr:  "empty",
		},
		{
			name:        "json_200_empty_choices",
			contentType: "application/json",
			body:        `{"id":"c1","choices":[]}`,
			wantSubstr:  "empty",
		},
		{
			name:        "sse_immediate_done_zero_choices",
			contentType: "text/event-stream",
			body:        "data: [DONE]\n\n",
			wantSubstr:  "empty",
		},
		{
			name:        "sse_empty_delta_then_done",
			contentType: "text/event-stream",
			body:        "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantSubstr:  "empty",
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			_, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{
				Endpoint: srv.URL,
				Model:    "test-model",
				Prompt:   "hello",
				Params:   DefaultChatParams(),
			}, nil, nil)
			if err == nil || !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Fatalf("got err=%v, want substring %q", err, tc.wantSubstr)
			}
		})
	}

	okCases := []struct {
		name        string
		contentType string
		body        string
		wantContent string
		wantThink   string
	}{
		{
			name:        "sse_content_with_null_error",
			contentType: "text/event-stream",
			body:        "data: {\"error\":null,\"choices\":[{\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantContent: "hello",
		},
		{
			name:        "sse_reasoning_only",
			contentType: "text/event-stream",
			body:        "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n",
			wantThink:   "thinking",
		},
		{
			name:        "sse_tool_call_only",
			contentType: "text/event-stream",
			body:        "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"id\":\"call_1\",\"type\":\"function\"}]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n",
		},
		{
			name:        "sse_multiline_data_and_usage_event",
			contentType: "text/event-stream",
			body:        ": keep-alive\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"multi\"},\ndata: \"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\ndata: \"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n",
			wantContent: "multi",
		},
		{
			name:        "json_non_streaming_ok",
			contentType: "application/json",
			body:        `{"error":null,"choices":[{"message":{"content":"answer"},"finish_reason":"stop"}]}`,
			wantContent: "answer",
		},
	}
	for _, tc := range okCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			var gotContent, gotThink strings.Builder
			_, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{
				Endpoint: srv.URL,
				Model:    "test-model",
				Prompt:   "hello",
				Params:   DefaultChatParams(),
			}, nil, func(d ChatStreamDelta) {
				gotContent.WriteString(d.Content)
				gotThink.WriteString(d.Thinking)
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotContent.String() != tc.wantContent || gotThink.String() != tc.wantThink {
				t.Fatalf("got content=%q think=%q, want content=%q think=%q", gotContent.String(), gotThink.String(), tc.wantContent, tc.wantThink)
			}
		})
	}
}

func TestStartChatTurnValidationPreservesHistoryAndSessions(t *testing.T) {
	svc := &Service{Bus: NewEventBus()}
	svc.chat = &chatStore{service: svc}
	sess := svc.CreateChatSession("t1", ChatParams{Temperature: 0.4, TopP: 0.8, MaxTokens: 512})
	svc.chat.mu.Lock()
	svc.chat.sessions[0].Messages = []ChatMessage{
		{ID: "u-1", Role: "user", Content: "first question", Status: ChatStatusDone},
		{ID: "a-1", Role: "assistant", Content: "first answer", Status: ChatStatusDone},
		{ID: "u-2", Role: "user", Content: "second question", Status: ChatStatusDone},
	}
	svc.chat.mu.Unlock()

	_, apiErr := svc.EditAndResendChatMessage(sess.ID, "u-1", ChatSendRequest{
		Endpoint: "http://127.0.0.1:8080",
		TargetID: "t2",
		Model:    "m1",
		Prompt:   "   ",
		Params:   ChatParams{Temperature: 1.5, TopP: 0.5, MaxTokens: 1024},
	})
	if apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request, got %+v", apiErr)
	}
	after, _, _, _, ok := svc.ChatSessionSnapshot(sess.ID)
	if !ok || len(after.Messages) != 3 || after.TargetID != "t1" || after.Params.Temperature != 0.4 {
		t.Fatalf("rejected edit mutated session state: ok=%v sess=%+v", ok, after)
	}

	if _, apiErr := svc.SendChatMessage(ChatSendRequest{
		SessionID: "ghost-session",
		Endpoint:  "http://127.0.0.1:8080",
		Model:     "m1",
		Prompt:    " ",
	}); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request for empty send, got %+v", apiErr)
	}
	if _, _, _, _, exists := svc.ChatSessionSnapshot("ghost-session"); exists {
		t.Fatal("rejected SendChatMessage created a ghost session")
	}

	asstOnly := svc.CreateChatSession("t1", DefaultChatParams())
	svc.chat.mu.Lock()
	idx := svc.chat.sessIdx(asstOnly.ID)
	svc.chat.sessions[idx].Messages = []ChatMessage{
		{ID: "a-only", Role: "assistant", Content: "orphan", Status: ChatStatusDone},
	}
	svc.chat.mu.Unlock()
	if _, apiErr := svc.RegenerateChatMessage(asstOnly.ID, ChatSendRequest{
		Endpoint: "http://127.0.0.1:8080",
		Model:    "m1",
	}); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request for regenerate without user prompt, got %+v", apiErr)
	}
	afterRegen, _, _, _, ok := svc.ChatSessionSnapshot(asstOnly.ID)
	if !ok || len(afterRegen.Messages) != 1 || afterRegen.Messages[0].ID != "a-only" {
		t.Fatalf("rejected regenerate destroyed messages: %+v", afterRegen.Messages)
	}
}

func TestStreamChatCompletionFlushesTrailingEventAtEOFAfterFinishReason(t *testing.T) {
	t.Run("usage_at_eof", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":18,\"completion_tokens\":7}}")
		}))
		defer srv.Close()

		var got strings.Builder
		metrics, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{
			Endpoint: srv.URL,
			Model:    "test-model",
			Prompt:   "hello",
			Params:   DefaultChatParams(),
		}, nil, func(d ChatStreamDelta) {
			got.WriteString(d.Content)
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got.String() != "ok" || metrics.PromptTokens != 18 || metrics.CompletionTokens != 7 {
			t.Fatalf("got content=%q metrics=%+v, want content=ok prompt=18 completion=7", got.String(), metrics)
		}
	})

	t.Run("truncated_usage_at_eof", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":18")
		}))
		defer srv.Close()

		_, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{
			Endpoint: srv.URL,
			Model:    "test-model",
			Prompt:   "hello",
			Params:   DefaultChatParams(),
		}, nil, func(ChatStreamDelta) {})
		if err == nil || !strings.Contains(err.Error(), "invalid SSE chunk JSON") {
			t.Fatalf("expected invalid SSE chunk JSON error for truncated trailing event at EOF, got %v", err)
		}
	})

	t.Run("done_at_eof_without_trailing_blank_line", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]")
		}))
		defer srv.Close()

		var got strings.Builder
		_, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{
			Endpoint: srv.URL,
			Model:    "test-model",
			Prompt:   "hello",
			Params:   DefaultChatParams(),
		}, nil, func(d ChatStreamDelta) {
			got.WriteString(d.Content)
		})
		if err != nil || got.String() != "ok" {
			t.Fatalf("expected clean [DONE] EOF completion, got content=%q err=%v", got.String(), err)
		}
	})
}

func TestTruncateErrorTextPreservesValidUTF8(t *testing.T) {
	s := "x" + strings.Repeat("错", 300)
	got := truncateErrorText(s)
	if !utf8.ValidString(got) {
		t.Fatalf("truncateErrorText produced invalid UTF-8")
	}
	if gotRunes := len([]rune(got)); gotRunes != 241 {
		t.Fatalf("expected 240 runes + ellipsis (241), got %d", gotRunes)
	}
}

func TestStreamChatCompletionUniformReasoningEffort(t *testing.T) {
	var receivedBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name     string
		model    string
		thinking bool
		want     string
	}{
		{"qwen4_thinking_on", "qwen4-35b-a3b-balanced", true, "medium"},
		{"other_thinking_on", "qwen3-8b-q4", true, "medium"},
		{"qwen4_thinking_off", "qwen4-35b-a3b-balanced", false, "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receivedBody = nil
			params := DefaultChatParams()
			params.ThinkingMode = tc.thinking
			_, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{
				Endpoint:     srv.URL,
				EngineFamily: "strata",
				Model:        tc.model,
				Prompt:       "hello",
				Params:       params,
			}, nil, nil)
			if err != nil {
				t.Fatalf("StreamChatCompletion(%s): %v", tc.name, err)
			}
			var payload map[string]any
			if err := json.Unmarshal(receivedBody, &payload); err != nil {
				t.Fatalf("unmarshal payload: %v", err)
			}
			if payload["reasoning_effort"] != tc.want {
				t.Fatalf("reasoning_effort = %v, want %q", payload["reasoning_effort"], tc.want)
			}
		})
	}
}
