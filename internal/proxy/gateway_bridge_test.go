package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestResponsesGatewayBridgeNativePassthroughAndHeaders(t *testing.T) {
	var responsesHits atomic.Int32
	var chatHits atomic.Int32
	var lastModel string
	var seenHeaders http.Header

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			responsesHits.Add(1)
			seenHeaders = r.Header.Clone()
			raw, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(raw, &req)
			lastModel, _ = req["model"].(string)
			if stream, _ := req["stream"].(bool); stream {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				_, _ = fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
				_, _ = fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_native_1\",\"status\":\"completed\"}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_native_0","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"native ok"}]}]}`))
		case "/v1/chat/completions":
			chatHits.Add(1)
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	bridge := NewResponsesGatewayBridge(upstream.Client().Transport)
	stripFn := func(canonicalKey string) bool {
		return strings.HasPrefix(strings.ToLower(canonicalKey), "x-magpie-")
	}

	body := []byte(`{"model":"current","input":"hello"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer secret-tok")
	req.Header.Set("X-Api-Key", "secret-key")
	req.Header.Set("Origin", "http://127.0.0.1:3000")
	req.Header.Set("X-Magpie-Version", "1.2.3")
	req.Header.Set("X-Custom-Trace", "trace-42")
	rec := httptest.NewRecorder()
	bridge.ServeHTTP(rec, req, upstream.URL+"/v1", "qwen3-32b", body, stripFn)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "native ok") {
		t.Fatalf("non-streaming native failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if lastModel != "qwen3-32b" || chatHits.Load() != 0 || responsesHits.Load() != 1 {
		t.Fatalf("unexpected model/hits: model=%q responses=%d chat=%d", lastModel, responsesHits.Load(), chatHits.Load())
	}
	if seenHeaders.Get("Authorization") != "" || seenHeaders.Get("X-Api-Key") != "" || seenHeaders.Get("Origin") != "" || seenHeaders.Get("X-Magpie-Version") != "" {
		t.Fatalf("sensitive headers leaked upstream: %+v", seenHeaders)
	}
	if seenHeaders.Get("X-Custom-Trace") != "trace-42" {
		t.Fatalf("safe custom header was dropped: %+v", seenHeaders)
	}

	streamBody := []byte(`{"model":"current","input":"hi","stream":true}`)
	req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(streamBody))
	rec2 := httptest.NewRecorder()
	bridge.ServeHTTP(rec2, req2, upstream.URL, "qwen3-32b", streamBody, stripFn)

	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Header().Get("Content-Type"), "text/event-stream") || !strings.Contains(rec2.Body.String(), "resp_native_1") {
		t.Fatalf("streaming native failed: code=%d ct=%q body=%s", rec2.Code, rec2.Header().Get("Content-Type"), rec2.Body.String())
	}
	if responsesHits.Load() != 2 || chatHits.Load() != 0 {
		t.Fatalf("expected 2 native hits and 0 chat hits, got %d/%d", responsesHits.Load(), chatHits.Load())
	}
}

func TestResponsesGatewayBridgeFallbackStreamingNonStreamingAndMultiTurn(t *testing.T) {
	var responsesHits atomic.Int32
	var chatCalls [][]any

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			responsesHits.Add(1)
			http.NotFound(w, r)
		case "/v1/chat/completions":
			raw, _ := io.ReadAll(r.Body)
			var req map[string]any
			_ = json.Unmarshal(raw, &req)
			msgs, _ := req["messages"].([]any)
			chatCalls = append(chatCalls, msgs)
			streaming, _ := req["stream"].(bool)

			if streaming {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hello \"},\"finish_reason\":null}]}\n\n")
				_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"get_time\",\"arguments\":\"{\\\"tz\\\":\\\"UTC\\\"}\"}}]},\"finish_reason\":null}]}\n\n")
				_, _ = fmt.Fprint(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":6}}\n\n")
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"chat-1",
				"choices":[{"index":0,"message":{"role":"assistant","content":"The time is 12:00 UTC.","tool_calls":[{"id":"call_2","type":"function","function":{"name":"log_note","arguments":"{\"msg\":\"done\"}"}}]},"finish_reason":"tool_calls"}],
				"usage":{"prompt_tokens":20,"completion_tokens":10}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	bridge := NewResponsesGatewayBridge(upstream.Client().Transport)

	turn1Body := []byte(`{"model":"current","instructions":"Be concise","input":"what time is it?","stream":true,"tools":[{"type":"function","name":"get_time","parameters":{"type":"object"}}]}`)
	req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(turn1Body))
	rec1 := httptest.NewRecorder()
	bridge.ServeHTTP(rec1, req1, upstream.URL+"/v1", "llama3", turn1Body, nil)

	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("bridged stream failed: code=%d ct=%q body=%s", rec1.Code, rec1.Header().Get("Content-Type"), rec1.Body.String())
	}
	sse := rec1.Body.String()
	if !strings.Contains(sse, "response.output_text.delta") || !strings.Contains(sse, "response.function_call_arguments.done") || !strings.Contains(sse, "response.completed") {
		t.Fatalf("bridged SSE missing expected Responses events:\n%s", sse)
	}

	var respID string
	for _, line := range strings.Split(sse, "\n") {
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"response.completed"`) {
			var ev struct {
				Response struct {
					ID string `json:"id"`
				} `json:"response"`
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err == nil {
				respID = ev.Response.ID
			}
		}
	}
	if respID == "" {
		t.Fatalf("failed to extract response id from bridged SSE:\n%s", sse)
	}

	turn2Body, _ := json.Marshal(map[string]any{
		"model":                "current",
		"previous_response_id": respID,
		"input": []any{
			map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "12:00 UTC"},
		},
		"stream": false,
	})
	req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(turn2Body))
	rec2 := httptest.NewRecorder()
	bridge.ServeHTTP(rec2, req2, upstream.URL+"/v1", "llama3", turn2Body, nil)

	if rec2.Code != http.StatusOK {
		t.Fatalf("bridged non-streaming turn 2 failed: code=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if responsesHits.Load() != 1 {
		t.Fatalf("expected /v1/responses to be probed only once (cached fallback), got %d", responsesHits.Load())
	}
	var turn2Resp struct {
		Object string `json:"object"`
		Status string `json:"status"`
		Model  string `json:"model"`
		Output []struct {
			Type string `json:"type"`
			Name string `json:"name"`
		} `json:"output"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &turn2Resp); err != nil {
		t.Fatalf("decode turn 2 response: %v", err)
	}
	if turn2Resp.Object != "response" || turn2Resp.Status != "completed" || turn2Resp.Model != "llama3" || len(turn2Resp.Output) != 2 {
		t.Fatalf("unexpected turn 2 bridged response: %+v", turn2Resp)
	}
	if len(chatCalls) != 2 || len(chatCalls[1]) < 4 {
		t.Fatalf("expected turn 2 chat messages to include previous_response_id history (system+user+assistant+tool), got %+v", chatCalls)
	}
}

func TestResponsesGatewayBridgeRejectsUpstreamRedirects(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:9/evil", http.StatusFound)
	}))
	defer upstream.Close()

	bridge := NewResponsesGatewayBridge(upstream.Client().Transport)
	body := []byte(`{"model":"m","input":"hi"}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	bridge.ServeHTTP(rec, req, upstream.URL+"/v1", "m", body, nil)

	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "upstream_redirect") {
		t.Fatalf("expected 502 upstream_redirect, got code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestResponsesGatewayBridgeNegativeCacheTTLExpiresAndRecovers(t *testing.T) {
	var nativeEnabled atomic.Bool
	var responsesHits atomic.Int32
	var chatHits atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			responsesHits.Add(1)
			if !nativeEnabled.Load() {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_recovered","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered native"}]}]}`))
		case "/v1/chat/completions":
			chatHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"chat-fallback","choices":[{"index":0,"message":{"role":"assistant","content":"bridged ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	bridge := NewResponsesGatewayBridge(upstream.Client().Transport)
	bridge.nowFn = func() time.Time { return now }

	send := func() *httptest.ResponseRecorder {
		body := []byte(`{"model":"current","input":"hi"}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		bridge.ServeHTTP(rec, req, upstream.URL+"/v1", "qwen3", body, nil)
		return rec
	}

	if rec := send(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "bridged ok") {
		t.Fatalf("initial fallback failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if responsesHits.Load() != 1 || chatHits.Load() != 1 {
		t.Fatalf("expected 1 probe and 1 chat hit, got %d/%d", responsesHits.Load(), chatHits.Load())
	}

	nativeEnabled.Store(true)
	now = now.Add(30 * time.Second)
	if rec := send(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "bridged ok") {
		t.Fatalf("within TTL should stay bridged: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if responsesHits.Load() != 1 || chatHits.Load() != 2 {
		t.Fatalf("within TTL should not re-probe /v1/responses, got %d/%d", responsesHits.Load(), chatHits.Load())
	}

	now = now.Add(31 * time.Second)
	if rec := send(); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "recovered native") {
		t.Fatalf("after TTL expiry should recover native /v1/responses: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if responsesHits.Load() != 2 || chatHits.Load() != 2 {
		t.Fatalf("expected re-probe after TTL expiry, got %d/%d", responsesHits.Load(), chatHits.Load())
	}
}
