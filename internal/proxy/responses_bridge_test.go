package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func parseResponsesSSEStream(raw []byte) ([]sseEvent, map[string]map[string]any) {
	var p sseParser
	events := append(p.Feed(raw), p.Finish()...)
	byType := make(map[string]map[string]any)
	for _, ev := range events {
		if obj, ok := decodeJSONMap([]byte(ev.Data)); ok {
			t, _ := obj["type"].(string)
			if t == "" {
				t = ev.Event
			}
			byType[t] = obj
		}
	}
	return events, byType
}

func TestResponsesAutoFallbackAndCodexMultiTurnBridge(t *testing.T) {
	var responsesHits atomic.Int32
	var chatHits atomic.Int32
	var mu sync.Mutex
	var capturedChatReqs []map[string]any
	var capturedChatBodies [][]byte

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			responsesHits.Add(1)
			http.NotFound(w, r)
		case "/v1/chat/completions":
			turnNum := chatHits.Add(1)
			raw, _ := io.ReadAll(r.Body)
			var reqObj map[string]any
			_ = json.Unmarshal(raw, &reqObj)
			mu.Lock()
			capturedChatReqs = append(capturedChatReqs, reqObj)
			capturedChatBodies = append(capturedChatBodies, raw)
			mu.Unlock()

			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			if turnNum == 1 {
				chunks := []string{
					`{"id":"c1","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"Inspecting repo"},"finish_reason":null}]}`,
					`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_exec_1","type":"function","function":{"name":"exec_command","arguments":"{\"cmd\":"}}]},"finish_reason":null}]}`,
					`{"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"git status\"}"}}]},"finish_reason":"tool_calls"}]}`,
					`{"id":"c1","choices":[],"usage":{"prompt_tokens":4200,"completion_tokens":28,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":8}},"timings":{"cache_n":0,"prompt_n":4200,"predicted_n":28,"prompt_ms":300.0,"predicted_ms":250.0,"prompt_per_second":14000.0,"predicted_per_second":112.0}}`,
				}
				for i, c := range chunks {
					if i == 1 || i == 3 {
						time.Sleep(5 * time.Millisecond)
					}
					_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
					if flusher != nil {
						flusher.Flush()
					}
				}
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				if flusher != nil {
					flusher.Flush()
				}
				return
			}

			chunks := []string{
				`{"id":"c2","choices":[{"index":0,"delta":{"role":"assistant","content":"All "},"finish_reason":null}]}`,
				`{"id":"c2","choices":[{"index":0,"delta":{"content":"clean!"},"finish_reason":"stop"}]}`,
				`{"id":"c2","choices":[],"usage":{"prompt_tokens":4450,"completion_tokens":12,"prompt_tokens_details":{"cached_tokens":4150}},"timings":{"cache_n":4150,"prompt_n":300,"predicted_n":12,"prompt_ms":25.0,"predicted_ms":100.0,"prompt_per_second":12000.0,"predicted_per_second":120.0}}`,
			}
			for i, c := range chunks {
				if i == 1 {
					time.Sleep(5 * time.Millisecond)
				}
				_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
				if flusher != nil {
					flusher.Flush()
				}
			}
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	// ProbeResponsesSupport must report false on 404 upstream.
	if ProbeResponsesSupport(context.Background(), upstream.URL, nil) {
		t.Fatal("expected ProbeResponsesSupport=false for 404 upstream")
	}
	responsesHits.Store(0)

	// Start with UpstreamSupportsResponses == nil so Turn 1 auto-falls back and caches false.
	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL: upstream.URL,
		ServedModel:     "qwen3-coder",
		ExpectTools:     true,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	client := &http.Client{Timeout: 5 * time.Second}
	codexTools := `[
		{"type":"function","name":"exec_command","description":"Run shell command","parameters":{"type":"object","properties":{"cmd":{"type":"string"}},"required":["cmd"]},"strict":true},
		{"type":"function","name":"read_file","description":"Read file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}},
		{"type":"web_search"}
	]`
	devPrompt := strings.Repeat("You are Codex, an autonomous coding agent. ", 30)

	// Turn 1: codex-cli sends developer message inside input[] + tools + stream: true.
	turn1Req := fmt.Sprintf(`{
		"model":"codex-alias",
		"stream":true,
		"store":false,
		"prompt_cache_key":"sess-1",
		"tools":%s,
		"tool_choice":"auto",
		"max_output_tokens":512,
		"input":[
			{"type":"message","role":"developer","content":[{"type":"input_text","text":%q}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"Check git status."}]}
		]
	}`, codexTools, devPrompt)

	req1, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/responses", strings.NewReader(turn1Req))
	req1.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("Turn 1 request failed: %v", err)
	}
	raw1, _ := io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on Turn 1 auto-fallback, got %d: %s", resp1.StatusCode, string(raw1))
	}

	events1, byType1 := parseResponsesSSEStream(raw1)
	for _, want := range []string{
		"response.created",
		"response.in_progress",
		"response.output_item.added",
		"response.reasoning_summary_text.delta",
		"response.function_call_arguments.delta",
		"response.function_call_arguments.done",
		"response.output_item.done",
		"response.completed",
	} {
		if _, ok := byType1[want]; !ok {
			t.Fatalf("Turn 1 SSE missing event %q (got %d events)", want, len(events1))
		}
	}
	completed1 := byType1["response.completed"]["response"].(map[string]any)
	if completed1["status"] != "completed" || completed1["object"] != "response" {
		t.Fatalf("unexpected Turn 1 completed response envelope: %+v", completed1)
	}

	// Turn 2: codex sends full history including reasoning (skipped), function_call, function_call_output.
	turn2Req := fmt.Sprintf(`{
		"model":"codex-alias",
		"stream":true,
		"store":false,
		"tools":%s,
		"tool_choice":"auto",
		"max_output_tokens":512,
		"input":[
			{"type":"message","role":"developer","content":[{"type":"input_text","text":%q}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"Check git status."}]},
			{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"Inspecting repo"}]},
			{"type":"function_call","call_id":"call_exec_1","name":"exec_command","arguments":"{\"cmd\":\"git status\"}"},
			{"type":"function_call_output","call_id":"call_exec_1","output":{"clean":true,"branch":"main"}}
		]
	}`, codexTools, devPrompt)

	req2, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/responses", strings.NewReader(turn2Req))
	req2.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("Turn 2 request failed: %v", err)
	}
	raw2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on Turn 2, got %d: %s", resp2.StatusCode, string(raw2))
	}

	_, byType2 := parseResponsesSSEStream(raw2)
	for _, want := range []string{
		"response.created",
		"response.output_item.added",
		"response.content_part.added",
		"response.output_text.delta",
		"response.output_text.done",
		"response.content_part.done",
		"response.output_item.done",
		"response.completed",
	} {
		if _, ok := byType2[want]; !ok {
			t.Fatalf("Turn 2 SSE missing event %q", want)
		}
	}

	// Upstream /v1/responses must only have been hit ONCE (cached fallback on Turn 2!).
	if got := responsesHits.Load(); got != 1 {
		t.Fatalf("expected /v1/responses probed once then cached, got %d hits", got)
	}
	if got := chatHits.Load(); got != 2 {
		t.Fatalf("expected 2 bridged /v1/chat/completions calls, got %d", got)
	}

	mu.Lock()
	cReq1 := capturedChatReqs[0]
	cReq2 := capturedChatReqs[1]
	mu.Unlock()

	// Verify developer -> system mapping & built-in web_search skipped (2 function tools).
	msgs1 := cReq1["messages"].([]any)
	if msgs1[0].(map[string]any)["role"] != "system" {
		t.Fatalf("expected developer role mapped to system, got %+v", msgs1[0])
	}
	tools1 := cReq1["tools"].([]any)
	if len(tools1) != 2 {
		t.Fatalf("expected 2 function tools (web_search ignored), got %d", len(tools1))
	}
	// Verify Turn 2 bridged messages: [system, user, assistant(tool_calls), tool(output)].
	msgs2 := cReq2["messages"].([]any)
	if len(msgs2) != 4 {
		t.Fatalf("expected 4 bridged Turn 2 messages (reasoning skipped), got %d: %+v", len(msgs2), msgs2)
	}
	if msgs2[2].(map[string]any)["role"] != "assistant" || msgs2[3].(map[string]any)["role"] != "tool" {
		t.Fatalf("unexpected Turn 2 tool history roles: %+v", msgs2)
	}
	if msgs2[3].(map[string]any)["content"] != `{"branch":"main","clean":true}` {
		t.Fatalf("expected canonical JSON stringified object tool output, got %v", msgs2[3].(map[string]any)["content"])
	}

	turns := srv.Turns()
	if len(turns) != 2 {
		t.Fatalf("expected 2 recorded turns, got %d", len(turns))
	}
	if turns[0].ProtocolMode != ProtocolModeResponsesToChatBridge || turns[1].ProtocolMode != ProtocolModeResponsesToChatBridge {
		t.Fatalf("expected responses_to_chat_bridge on both turns, got %s / %s", turns[0].ProtocolMode, turns[1].ProtocolMode)
	}
	if turns[0].ToolCallsCount != 1 || turns[0].ToolCallsValidJSON != 1 {
		t.Fatalf("expected 1 valid tool call on Turn 1, got count=%d valid=%d", turns[0].ToolCallsCount, turns[0].ToolCallsValidJSON)
	}
	if turns[1].CommonPrefixRatio == nil || *turns[1].CommonPrefixRatio <= 0.7 {
		t.Fatalf("expected CommonPrefixRatio > 0.7 between bridged Turn 1 and Turn 2, got %v", turns[1].CommonPrefixRatio)
	}
	modes := srv.ProtocolModes()
	if len(modes) != 1 || modes[0] != ProtocolModeResponsesToChatBridge {
		t.Fatalf("unexpected ProtocolModes: %v", modes)
	}
}

func TestResponsesBridgeDimaTypelessNonStreamingAndPreviousResponseID(t *testing.T) {
	var mu sync.Mutex
	var chatCalls []map[string]any

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var reqObj map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reqObj)
		mu.Lock()
		chatCalls = append(chatCalls, reqObj)
		callIdx := len(chatCalls)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if callIdx == 1 {
			_, _ = w.Write([]byte(`{
				"id":"cmpl-1",
				"choices":[{"index":0,"message":{"role":"assistant","content":"First reply."},"finish_reason":"stop"}],
				"usage":{"prompt_tokens":300,"completion_tokens":8}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"id":"cmpl-2",
			"choices":[{"index":0,"message":{"role":"assistant","content":"Second reply."},"finish_reason":"length"}],
			"usage":{"prompt_tokens":340,"completion_tokens":16}
		}`))
	}))
	defer upstream.Close()

	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL:           upstream.URL,
		ServedModel:               "local-model",
		UpstreamSupportsResponses: boolPtr(false),
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	client := &http.Client{Timeout: 5 * time.Second}
	// Turn 1: dima typeless input items + non-streaming.
	req1, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/responses", strings.NewReader(`{
		"model":"dima-model",
		"stream":false,
		"input":[
			{"role":"system","content":"System rule"},
			{"role":"user","content":"Hello"}
		]
	}`))
	req1.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("Turn 1 failed: %v", err)
	}
	var out1 map[string]any
	_ = json.NewDecoder(resp1.Body).Decode(&out1)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || out1["status"] != "completed" {
		t.Fatalf("unexpected Turn 1 non-streaming response: status=%d body=%+v", resp1.StatusCode, out1)
	}
	prevID, _ := out1["id"].(string)
	if !strings.HasPrefix(prevID, "resp_") {
		t.Fatalf("expected resp_ ID, got %q", prevID)
	}

	// Turn 2: chain via previous_response_id.
	req2, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/responses", strings.NewReader(fmt.Sprintf(`{
		"model":"dima-model",
		"stream":false,
		"previous_response_id":%q,
		"input":"Follow-up question"
	}`, prevID)))
	req2.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}
	var out2 map[string]any
	_ = json.NewDecoder(resp2.Body).Decode(&out2)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || out2["status"] != "incomplete" {
		t.Fatalf("expected status=incomplete for finish_reason=length, got status=%d body=%+v", resp2.StatusCode, out2)
	}

	mu.Lock()
	msgs2 := chatCalls[1]["messages"].([]any)
	mu.Unlock()
	// Expect [system, user("Hello"), assistant("First reply."), user("Follow-up question")].
	if len(msgs2) != 4 {
		t.Fatalf("expected 4 stitched messages via previous_response_id, got %d: %+v", len(msgs2), msgs2)
	}
	if msgs2[2].(map[string]any)["role"] != "assistant" || msgs2[2].(map[string]any)["content"] != "First reply." {
		t.Fatalf("unexpected stitched assistant message: %+v", msgs2[2])
	}
}

func TestTranslateResponsesConsecutiveFunctionCallsAndAssistantAttach(t *testing.T) {
	reqMap := map[string]any{
		"model":        "m",
		"instructions": "Base instructions",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "Run two tools"},
			map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Running both now."}}},
			map[string]any{"type": "function_call", "call_id": "c1", "name": "tool_a", "arguments": `{"x":1}`},
			map[string]any{"type": "function_call", "call_id": "c2", "name": "tool_b", "arguments": `{"y":2}`},
			map[string]any{"type": "function_call_output", "call_id": "c1", "output": "ok1"},
			map[string]any{"type": "function_call_output", "call_id": "c2", "output": "ok2"},
		},
		"tool_choice": map[string]any{"type": "function", "name": "tool_a"},
	}

	chatReq, _, msgs, err := translateResponsesToChat(reqMap, "served", nil)
	if err != nil {
		t.Fatalf("translateResponsesToChat failed: %v", err)
	}
	// Expect: [system, user, assistant(content+"Running both now."+2 tool_calls), tool(c1), tool(c2)].
	if len(msgs) != 5 {
		t.Fatalf("expected 5 messages, got %d: %+v", len(msgs), msgs)
	}
	asst := msgs[2].(map[string]any)
	if asst["role"] != "assistant" || asst["content"] != "Running both now." {
		t.Fatalf("unexpected assistant message: %+v", asst)
	}
	tcs := asst["tool_calls"].([]any)
	if len(tcs) != 2 {
		t.Fatalf("expected 2 grouped tool_calls, got %d", len(tcs))
	}
	tcObj := chatReq["tool_choice"].(map[string]any)
	if tcObj["type"] != "function" || tcObj["function"].(map[string]any)["name"] != "tool_a" {
		t.Fatalf("unexpected translated tool_choice: %+v", tcObj)
	}
}

func TestProbeResponsesSupportAndOMLXTimings(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"missing model"}`))
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"omlx-1",
				"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
				"usage":{
					"prompt_tokens":4000,
					"completion_tokens":50,
					"prompt_tokens_details":{"cached_tokens":3200},
					"prompt_eval_duration":0.2,
					"generation_duration":0.5,
					"prompt_tokens_per_second":4000.0,
					"generation_tokens_per_second":100.0
				}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	if !ProbeResponsesSupport(context.Background(), upstream.URL, nil) {
		t.Fatal("expected ProbeResponsesSupport=true when /v1/responses returns 400")
	}

	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL: upstream.URL,
		ServedModel:     "omlx-qwen",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("chat request failed: %v", err)
	}
	_ = resp.Body.Close()

	turns := srv.Turns()
	if len(turns) != 1 || turns[0].EngineTimings == nil {
		t.Fatalf("expected oMLX engine timings extracted, got %+v", turns)
	}
	et := turns[0].EngineTimings
	if et.CacheN == nil || *et.CacheN != 3200 || et.PromptN == nil || *et.PromptN != 800 || et.PredictedPerSecond == nil || *et.PredictedPerSecond != 100.0 {
		t.Fatalf("unexpected oMLX timings: %+v", et)
	}
}

func TestResponsesSSEBridgeTerminalEvents(t *testing.T) {
	cases := []struct {
		name             string
		ssePayload       string
		wantEvent        string
		wantStatus       string
		wantFinishReason string
		wantErrCategory  string
		checkExtra       func(t *testing.T, respObj map[string]any)
	}{
		{
			name:             "finish_reason_length_emits_incomplete",
			ssePayload:       "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n",
			wantEvent:        "response.incomplete",
			wantStatus:       "incomplete",
			wantFinishReason: "length",
			checkExtra: func(t *testing.T, respObj map[string]any) {
				details, ok := respObj["incomplete_details"].(map[string]any)
				if !ok || details["reason"] != "max_output_tokens" {
					t.Fatalf("expected incomplete_details.reason=max_output_tokens, got %+v", respObj["incomplete_details"])
				}
			},
		},
		{
			name:             "upstream_error_chunk_emits_failed",
			ssePayload:       "data: {\"error\":{\"type\":\"server_error\",\"message\":\"inference failed\"}}\n\ndata: [DONE]\n\n",
			wantEvent:        "response.failed",
			wantStatus:       "failed",
			wantFinishReason: "failed",
			wantErrCategory:  "stream_error",
			checkExtra: func(t *testing.T, respObj map[string]any) {
				errObj, ok := respObj["error"].(map[string]any)
				if !ok || errObj["message"] != "inference failed" || errObj["type"] != "server_error" {
					t.Fatalf("unexpected response.error: %+v", respObj["error"])
				}
			},
		},
		{
			name:             "finish_reason_stop_emits_completed",
			ssePayload:       "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n",
			wantEvent:        "response.completed",
			wantStatus:       "completed",
			wantFinishReason: "stop",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.ssePayload)
			}))
			defer upstream.Close()

			srv, err := Start(context.Background(), Config{
				UpstreamBaseURL:           upstream.URL,
				ServedModel:               "demo",
				UpstreamSupportsResponses: boolPtr(false),
			})
			if err != nil {
				t.Fatalf("Start failed: %v", err)
			}
			defer srv.Close(context.Background())

			req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/responses", strings.NewReader(`{"model":"demo","input":"hello","stream":true}`))
			req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
			req.Header.Set("Content-Type", "application/json")
			resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
			if err != nil {
				t.Fatalf("POST /responses failed: %v", err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			_, byType := parseResponsesSSEStream(raw)
			if _, hasCompleted := byType["response.completed"]; hasCompleted != (tc.wantEvent == "response.completed") {
				t.Fatalf("has response.completed=%v, wantEvent=%s; raw=\n%s", hasCompleted, tc.wantEvent, string(raw))
			}
			evObj, ok := byType[tc.wantEvent]
			if !ok {
				t.Fatalf("missing terminal event %q; raw=\n%s", tc.wantEvent, string(raw))
			}
			respObj, _ := evObj["response"].(map[string]any)
			if respObj["status"] != tc.wantStatus {
				t.Fatalf("terminal response status=%v want %q", respObj["status"], tc.wantStatus)
			}
			if tc.checkExtra != nil {
				tc.checkExtra(t, respObj)
			}

			turns := srv.Turns()
			if len(turns) != 1 {
				t.Fatalf("expected 1 turn recorded, got %d", len(turns))
			}
			if turns[0].FinishReason == nil || *turns[0].FinishReason != tc.wantFinishReason {
				t.Fatalf("turn finish_reason=%v want %q", turns[0].FinishReason, tc.wantFinishReason)
			}
			gotErrCat := ""
			if turns[0].ErrorCategory != nil {
				gotErrCat = *turns[0].ErrorCategory
			}
			if gotErrCat != tc.wantErrCategory {
				t.Fatalf("turn error_category=%q want %q", gotErrCat, tc.wantErrCategory)
			}
		})
	}

	t.Run("mid_stream_read_error_emits_failed", func(t *testing.T) {
		pr, pw := io.Pipe()
		go func() {
			_, _ = io.WriteString(pw, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n")
			_ = pw.CloseWithError(io.ErrUnexpectedEOF)
		}()
		rec := httptest.NewRecorder()
		obs := newTurnObserver(0, true)
		_, _, err := bridgeChatStreamToResponsesSSE(rec, pr, "resp_err", "demo", 1700000000, obs, func() int64 { return 1000 })
		if err == nil {
			t.Fatal("expected stream read error")
		}
		_, byType := parseResponsesSSEStream(rec.Body.Bytes())
		if _, hasCompleted := byType["response.completed"]; hasCompleted {
			t.Fatalf("must not emit response.completed on read error: %s", rec.Body.String())
		}
		failedEv, ok := byType["response.failed"]
		if !ok {
			t.Fatalf("expected response.failed on read error: %s", rec.Body.String())
		}
		respObj, _ := failedEv["response"].(map[string]any)
		if respObj["status"] != "failed" || respObj["error"] == nil {
			t.Fatalf("unexpected failed response envelope: %+v", respObj)
		}
	})
}
