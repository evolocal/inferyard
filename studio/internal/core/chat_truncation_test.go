package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStreamChatCompletionRecordsLengthFinishReasonAndRespectsExactSessionMaxTokens(t *testing.T) {
	var sentMaxTokens []float64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		if v, ok := body["max_tokens"].(float64); ok {
			sentMaxTokens = append(sentMaxTokens, v)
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
	ApplyChatThinkingModeDefault(&params, true)
	if params.MaxTokens != 8192 {
		t.Fatalf("ApplyChatThinkingModeDefault(true) max_tokens=%d, want 8192", params.MaxTokens)
	}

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

	params.MaxTokens = 4096
	if _, err := StreamChatCompletion(t.Context(), srv.Client(), ChatSendRequest{
		Endpoint:     srv.URL,
		Model:        "qwen3-8b",
		EngineFamily: "llama-cpp",
		Prompt:       "Retry with explicit 4096",
		Params:       params,
	}, nil, nil); err != nil {
		t.Fatalf("StreamChatCompletion explicit 4096: %v", err)
	}

	ApplyChatThinkingModeDefault(&params, false)
	if params.MaxTokens != 4096 {
		t.Fatalf("explicit custom max_tokens must not be overwritten when toggling thinking off, got %d", params.MaxTokens)
	}

	defaultThink := DefaultChatParams()
	ApplyChatThinkingModeDefault(&defaultThink, true)
	ApplyChatThinkingModeDefault(&defaultThink, false)
	if defaultThink.MaxTokens != 2048 {
		t.Fatalf("toggling thinking back off from default 8192 should restore 2048, got %d", defaultThink.MaxTokens)
	}

	if len(sentMaxTokens) != 2 || sentMaxTokens[0] != 8192 || sentMaxTokens[1] != 4096 {
		t.Fatalf("expected sent max_tokens [8192 4096], got %v", sentMaxTokens)
	}
}
