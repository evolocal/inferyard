package adapters

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/contracts/timing"
)

func TestPrismAdapterStreamingWhitespaceTTFTAndRedaction(t *testing.T) {
	secret := "secret-prism-token"
	var tick atomic.Int64
	tick.Store(1000)
	clock := func() int64 { return tick.Add(10) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			// Whitespace-only reasoning delta MUST trigger t_first_content_ns for Prism!
			`{"choices":[{"index":0,"delta":{"reasoning_content":" "},"finish_reason":null}]}`,
			// Secret split across two content deltas + literal <think> tag preserved (never stripped!).
			`{"choices":[{"index":0,"delta":{"content":" "},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"<think>hi secret-pri"},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"sm-token!</think>"},"finish_reason":"stop"}],"timings":{"cache_n":0,"prompt_n":12,"prompt_ms":50.0,"predicted_n":5,"predicted_ms":100.0}}`,
			`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":5}}`,
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	adapter, err := NewPrismAdapter(srv.URL, Options{Secret: secret, Clock: clock})
	if err != nil {
		t.Fatalf("new prism adapter: %v", err)
	}
	defer adapter.Close()
	adapter.SetCaptureArrivals(true)

	var events []string
	var capturedTiming map[string]any
	res, err := adapter.Generate(context.Background(), map[string]any{"stream": true}, 5*time.Second, func(kind string, data map[string]any, ts int64) error {
		events = append(events, kind)
		if kind == "engine_timings" {
			capturedTiming = data
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if res["execution_state"] != "completed" || res["protocol_complete"] != true {
		t.Fatalf("unexpected terminal: %#v", res)
	}
	if res["content"] != " <think>hi [REDACTED]!</think>" {
		t.Fatalf("content = %q, want redacted content with preserved <think>", res["content"])
	}
	if res["reasoning"] != " " {
		t.Fatalf("reasoning = %q, want single space", res["reasoning"])
	}
	if !adapter.LastState().Redacted {
		t.Fatal("expected LastState().Redacted == true")
	}
	if res["t_first_content_ns"] == nil || res["t_first_answer_ns"] == nil {
		t.Fatalf("expected non-nil TTFT timestamps on whitespace deltas: %#v", res)
	}
	if capturedTiming == nil || capturedTiming["definition"] != timing.Definition || capturedTiming["final"] != true {
		t.Fatalf("unexpected engine_timings: %#v", capturedTiming)
	}
}
