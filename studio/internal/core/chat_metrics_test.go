package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestChatFirstAnswerMetricsAndClone(t *testing.T) {
	stream := func(t *testing.T, frames []string, delay time.Duration) (ChatTurnMetrics, []ChatStreamDelta) {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			for i, frame := range frames {
				if i == 1 && delay > 0 {
					time.Sleep(delay)
				}
				_, _ = io.WriteString(w, "data: "+frame+"\n\n")
				if fl != nil {
					fl.Flush()
				}
			}
		}))
		defer srv.Close()
		var deltas []ChatStreamDelta
		metrics, err := StreamChatCompletion(context.Background(), srv.Client(), ChatSendRequest{Endpoint: srv.URL, Model: "m", Prompt: "hi", Params: DefaultChatParams()}, nil, func(d ChatStreamDelta) { deltas = append(deltas, d) })
		if err != nil {
			t.Fatalf("StreamChatCompletion: %v", err)
		}
		return metrics, deltas
	}
	t.Run("reasoning_then_content_splits_first_token_and_first_answer", func(t *testing.T) {
		metrics, deltas := stream(t, []string{
			`{"choices":[{"delta":{"reasoning_content":"thinking"}}]}`,
			`{"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}`,
			`[DONE]`,
		}, 25*time.Millisecond)
		if metrics.TTFTMs == nil || metrics.FirstAnswerMs == nil || metrics.ThinkingMs < 1 {
			t.Fatalf("missing metrics: %+v", metrics)
		}
		if *metrics.TTFTMs < 1 || *metrics.FirstAnswerMs < *metrics.TTFTMs {
			t.Fatalf("first answer %d must be >= ttft %d", *metrics.FirstAnswerMs, *metrics.TTFTMs)
		}
		if len(deltas) < 2 || deltas[0].Metrics.TTFTMs == nil || deltas[0].Metrics.FirstAnswerMs != nil || deltas[1].Metrics.FirstAnswerMs == nil {
			t.Fatalf("delta metrics mismatch: %+v", deltas)
		}
		cloned := metrics.Clone()
		if cloned.FirstAnswerMs == nil || *cloned.FirstAnswerMs != *metrics.FirstAnswerMs || cloned.FirstAnswerMs == metrics.FirstAnswerMs {
			t.Fatalf("clone did not deep copy FirstAnswerMs: %+v vs %+v", cloned, metrics)
		}
		*cloned.FirstAnswerMs = 999999
		if *metrics.FirstAnswerMs == 999999 {
			t.Fatal("mutating clone changed original FirstAnswerMs")
		}
		raw, err := json.Marshal(metrics)
		if err != nil || !strings.Contains(string(raw), `"first_answer_ms":`) {
			t.Fatalf("marshal missing first_answer_ms: %s err=%v", raw, err)
		}
		empty, _ := json.Marshal(ChatTurnMetrics{})
		if strings.Contains(string(empty), "first_answer_ms") {
			t.Fatalf("empty metrics must omit first_answer_ms: %s", empty)
		}
	})
	t.Run("reasoning_only_leaves_first_answer_nil", func(t *testing.T) {
		metrics, _ := stream(t, []string{`{"choices":[{"delta":{"reasoning_content":"thinking"}}]}`, `[DONE]`}, 0)
		if metrics.TTFTMs == nil || metrics.FirstAnswerMs != nil || metrics.ThinkingMs < 1 {
			t.Fatalf("reasoning-only metrics mismatch: %+v", metrics)
		}
	})
	t.Run("content_only_records_both", func(t *testing.T) {
		metrics, _ := stream(t, []string{`{"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}`, `[DONE]`}, 0)
		if metrics.TTFTMs == nil || metrics.FirstAnswerMs == nil || *metrics.FirstAnswerMs != *metrics.TTFTMs {
			t.Fatalf("content-only metrics mismatch: %+v", metrics)
		}
	})
	t.Run("whitespace_content_waits_for_visible_answer", func(t *testing.T) {
		metrics, deltas := stream(t, []string{
			`{"choices":[{"delta":{"reasoning_content":"thinking"}}]}`,
			`{"choices":[{"delta":{"content":"\n\n"}}]}`,
			`{"choices":[{"delta":{"content":"answer"},"finish_reason":"stop"}]}`,
			`[DONE]`,
		}, 0)
		if metrics.FirstAnswerMs == nil || len(deltas) < 3 || deltas[1].Metrics.FirstAnswerMs != nil {
			t.Fatalf("whitespace content must not set FirstAnswerMs early: %+v deltas=%+v", metrics, deltas)
		}
	})
}
