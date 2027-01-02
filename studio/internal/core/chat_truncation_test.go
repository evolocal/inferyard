package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStreamChatCompletionRecordsLengthFinishReasonAndRaisesThinkingDefaultBudget(t *testing.T) {
	var gotMaxTokens float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		if v, ok := body["max_tokens"].(float64); ok {
			gotMaxTokens = v
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"analyzing concurrency limits...\"},\"finish_reason\":\"\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":2048}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	params := DefaultChatParams()
	params.ThinkingMode = true
	metrics, err := StreamChatCompletion(t.Context(), srv.Client(), ChatSendRequest{
		Endpoint:     srv.URL,
		Model:        "qwen3-8b",
		EngineFamily: "llama-cpp",
		Prompt:       "Write a concurrency limiter",
		Params:       params,
	}, nil, nil)
	if err != nil {
		t.Fatalf("StreamChatCompletion: %v", err)
	}
	if gotMaxTokens < 8192 {
		t.Fatalf("expected thinking mode default max_tokens >= 8192, sent %v", gotMaxTokens)
	}
	raw, err := json.Marshal(metrics)
	if err != nil {
		t.Fatalf("marshal metrics: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal metrics: %v", err)
	}
	if decoded["finish_reason"] != "length" {
		t.Fatalf("expected finish_reason=%q in serialized metrics, got %v (raw=%s)", "length", decoded["finish_reason"], string(raw))
	}
}
