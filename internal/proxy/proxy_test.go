package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func boolPtr(v bool) *bool { return &v }

func TestSecurityAndControlEndpoints(t *testing.T) {
	var gotAuth, gotAPIKey, gotOrigin string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("X-Api-Key")
		gotOrigin = r.Header.Get("Origin")
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"qwen-local","object":"model"}]}`))
		case "/v1/tokenize":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tokens":[1,2,3]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	// Reject non-loopback upstream.
	if _, err := Start(context.Background(), Config{UpstreamBaseURL: "http://example.com:8080"}); err == nil {
		t.Fatal("expected Start to reject non-loopback upstream URL")
	}

	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL: upstream.URL + "/v1",
		ServedModel:     "qwen-local",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	if len(srv.AuthToken()) != 64 {
		t.Fatalf("expected 64-char auto-generated hex token, got len=%d", len(srv.AuthToken()))
	}
	if !strings.HasPrefix(srv.BaseURL(), "http://127.0.0.1:") || !strings.HasSuffix(srv.BaseURL(), "/v1") {
		t.Fatalf("unexpected BaseURL: %q", srv.BaseURL())
	}

	client := &http.Client{Timeout: 5 * time.Second}
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", srv.Port())

	// 1. Unauthenticated /health succeeds.
	resp, err := client.Get(healthURL)
	if err != nil {
		t.Fatalf("GET /health failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", resp.StatusCode)
	}

	assertStatus := func(label, urlStr, hostOverride string, hdrs map[string]string, want int) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, urlStr, nil)
		if hostOverride != "" {
			req.Host = hostOverride
		}
		for k, v := range hdrs {
			req.Header.Set(k, v)
		}
		r, rErr := client.Do(req)
		if rErr != nil {
			t.Fatalf("%s failed: %v", label, rErr)
		}
		_ = r.Body.Close()
		if r.StatusCode != want {
			t.Fatalf("%s: expected %d, got %d", label, want, r.StatusCode)
		}
	}

	// 2-4. Wrong bearer token (401), external Host (403), external Origin (403).
	assertStatus("wrong bearer", srv.BaseURL()+"/models", "", map[string]string{"Authorization": "Bearer wrong-token"}, http.StatusUnauthorized)
	assertStatus("external host", healthURL, "evil.example:80", nil, http.StatusForbidden)
	assertStatus("external origin", srv.BaseURL()+"/models", "", map[string]string{"Authorization": "Bearer " + srv.AuthToken(), "Origin": "https://evil.example"}, http.StatusForbidden)

	// 5. Valid X-Api-Key + loopback Origin succeeds and strips auth/origin headers upstream.
	assertStatus("valid X-Api-Key", srv.BaseURL()+"/models", "", map[string]string{"X-Api-Key": srv.AuthToken(), "Origin": fmt.Sprintf("http://127.0.0.1:%d", srv.Port())}, http.StatusOK)
	if gotAuth != "" || gotAPIKey != "" || gotOrigin != "" {
		t.Fatalf("expected auth/origin stripped upstream, got auth=%q key=%q origin=%q", gotAuth, gotAPIKey, gotOrigin)
	}

	// 6. /v1/tokenize falls back from /tokenize (404) to /v1/tokenize (200).
	req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/tokenize", strings.NewReader(`{"content":"hi"}`))
	req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	req.Header.Set("Content-Type", "application/json")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/tokenize failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"tokens":[1,2,3]`) {
		t.Fatalf("unexpected /v1/tokenize response: status=%d body=%s", resp.StatusCode, string(body))
	}
}

func TestNativeChatCompletionsStreamingAndNonStreaming(t *testing.T) {
	var seenModels []string
	var seenIncludeUsage bool
	var mu sync.Mutex

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var reqObj map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reqObj)
		mu.Lock()
		if m, ok := reqObj["model"].(string); ok {
			seenModels = append(seenModels, m)
		}
		if so, ok := reqObj["stream_options"].(map[string]any); ok {
			if inc, _ := so["include_usage"].(bool); inc {
				seenIncludeUsage = true
			}
		}
		mu.Unlock()

		stream, _ := reqObj["stream"].(bool)
		if !stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"chatcmpl-nonstream",
				"object":"chat.completion",
				"choices":[{"index":0,"message":{"role":"assistant","content":"Done.","tool_calls":[
					{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}},
					{"id":"c2","type":"function","function":{"name":"bad_tool","arguments":"{not-json"}}
				]},"finish_reason":"tool_calls"}],
				"usage":{"prompt_tokens":2000,"completion_tokens":40,"prompt_tokens_details":{"cached_tokens":1500},"completion_tokens_details":{"reasoning_tokens":12}},
				"timings":{"cache_n":1500,"prompt_n":500,"predicted_n":40,"prompt_ms":120.5,"predicted_ms":400.0,"prompt_per_second":4149.3,"predicted_per_second":100.0,"draft_n":10}
			}`))
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"think"},"finish_reason":null}]}`,
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null}]}`,
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{\"path\":"}}]},"finish_reason":null}]}`,
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"main.go\"}"}}]},"finish_reason":null}]}`,
			`{"id":"chatcmpl-1","choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"call_2","type":"function","function":{"name":"broken","arguments":"[1,2,3]"}}]},"finish_reason":"tool_calls"}]}`,
			`{"id":"chatcmpl-1","choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":21,"prompt_tokens_details":{"cached_tokens":600},"completion_tokens_details":{"reasoning_tokens":5}},"timings":{"cache_n":600,"prompt_n":400,"predicted_n":21,"prompt_ms":50.0,"predicted_ms":200.0,"prompt_per_second":8000.0,"predicted_per_second":105.0}}`,
		}
		for i, c := range chunks {
			if i == 1 || i == 5 {
				time.Sleep(8 * time.Millisecond)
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
	}))
	defer upstream.Close()

	logPath := filepath.Join(t.TempDir(), "turns.jsonl")
	var cbMu sync.Mutex
	var cbTurns []TurnRecord

	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL: upstream.URL,
		ServedModel:     "served-qwen",
		TurnsLogPath:    logPath,
		OnTurn: func(tr TurnRecord) {
			cbMu.Lock()
			cbTurns = append(cbTurns, tr)
			cbMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	client := &http.Client{Timeout: 5 * time.Second}
	// Turn 1: streaming chat completion.
	req1, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/chat/completions", strings.NewReader(`{
		"model":"client-alias",
		"stream":true,
		"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],
		"messages":[{"role":"user","content":"read main.go"}]
	}`))
	req1.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("stream request failed: %v", err)
	}
	streamBytes, _ := io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusOK || !strings.Contains(string(streamBytes), "[DONE]") {
		t.Fatalf("unexpected stream response: status=%d body=%s", resp1.StatusCode, string(streamBytes))
	}

	// Turn 2: non-streaming chat completion.
	req2, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/chat/completions", strings.NewReader(`{
		"model":"client-alias",
		"stream":false,
		"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],
		"messages":[{"role":"user","content":"read main.go"},{"role":"assistant","content":"ok"}]
	}`))
	req2.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("non-stream request failed: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 non-stream, got %d", resp2.StatusCode)
	}

	if !seenIncludeUsage {
		t.Fatal("expected stream_options.include_usage=true to be injected")
	}
	if len(seenModels) != 2 || seenModels[0] != "served-qwen" || seenModels[1] != "served-qwen" {
		t.Fatalf("expected ServedModel rewrite on all requests, got %v", seenModels)
	}

	turns := srv.Turns()
	if len(turns) != 2 {
		t.Fatalf("expected 2 turns, got %d", len(turns))
	}

	t1 := turns[0]
	if t1.ProtocolMode != ProtocolModeNativeChat || t1.APIEndpoint != "/v1/chat/completions" {
		t.Fatalf("unexpected t1 protocol/endpoint: %+v", t1)
	}
	if t1.PromptTokens == nil || *t1.PromptTokens != 1000 || t1.CachedTokens == nil || *t1.CachedTokens != 600 {
		t.Fatalf("unexpected t1 prompt/cached: %+v", t1)
	}
	if t1.NewPromptTokens == nil || *t1.NewPromptTokens != 400 {
		t.Fatalf("expected NewPromptTokens=400, got %v", t1.NewPromptTokens)
	}
	if t1.ReasoningTokens == nil || *t1.ReasoningTokens != 5 {
		t.Fatalf("expected ReasoningTokens=5, got %v", t1.ReasoningTokens)
	}
	if t1.TTFTMS == nil || t1.FirstAnswerMS == nil || *t1.FirstAnswerMS <= *t1.TTFTMS {
		t.Fatalf("expected FirstAnswerMS > TTFTMS due to reasoning chunk, got ttft=%v firstAnswer=%v", t1.TTFTMS, t1.FirstAnswerMS)
	}
	if t1.ClientDecodeTPS == nil || *t1.ClientDecodeTPS <= 0 {
		t.Fatalf("expected positive ClientDecodeTPS, got %v", t1.ClientDecodeTPS)
	}
	if t1.ToolCallsCount != 2 || t1.ToolCallsValidJSON != 1 {
		t.Fatalf("expected 2 tool calls with 1 valid JSON object, got count=%d valid=%d", t1.ToolCallsCount, t1.ToolCallsValidJSON)
	}
	if t1.EngineTimings == nil || t1.EngineTimings.PredictedPerSecond == nil || *t1.EngineTimings.PredictedPerSecond != 105.0 {
		t.Fatalf("unexpected t1 engine timings: %+v", t1.EngineTimings)
	}

	t2 := turns[1]
	if t2.TTFTMS != nil || t2.GenerationMS != nil || t2.ClientDecodeTPS != nil {
		t.Fatalf("expected non-streaming TTFT/Gen/TPS to stay nil, got ttft=%v gen=%v tps=%v", t2.TTFTMS, t2.GenerationMS, t2.ClientDecodeTPS)
	}
	if t2.EngineTimings == nil || !t2.EngineTimings.Speculative {
		t.Fatalf("expected speculative=true from draft_n in t2 timings, got %+v", t2.EngineTimings)
	}
	if t2.CommonPrefixRatio == nil || *t2.CommonPrefixRatio < 0.8 {
		t.Fatalf("expected high CommonPrefixRatio on Turn 2, got %v", t2.CommonPrefixRatio)
	}

	// Verify OnTurn callback and JSONL log parity.
	cbMu.Lock()
	cbLen := len(cbTurns)
	cbMu.Unlock()
	if cbLen != 2 {
		t.Fatalf("expected 2 OnTurn callbacks, got %d", cbLen)
	}
	f, err := os.Open(logPath)
	if err != nil {
		t.Fatalf("open turns.jsonl failed: %v", err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	lines := 0
	for scanner.Scan() {
		var rec TurnRecord
		if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
			t.Fatalf("unmarshal turns.jsonl line %d: %v", lines, err)
		}
		lines++
	}
	if lines != 2 {
		t.Fatalf("expected 2 lines in turns.jsonl, got %d", lines)
	}
}

func TestNativeResponsesPassthroughAndDimaTypelessItems(t *testing.T) {
	var seenInput []any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		var reqObj map[string]any
		_ = json.NewDecoder(r.Body).Decode(&reqObj)
		seenInput, _ = reqObj["input"].([]any)

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		events := []struct{ ev, data string }{
			{"response.created", `{"type":"response.created","response":{"id":"resp_1","status":"in_progress"}}`},
			{"response.output_text.delta", `{"type":"response.output_text.delta","delta":"hello "}`},
			{"response.output_text.delta", `{"type":"response.output_text.delta","delta":"world"}`},
			{"response.completed", `{"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"hello world"}]}],"usage":{"input_tokens":5000,"input_tokens_details":{"cached_tokens":4200},"output_tokens":18,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":5018}}}`},
		}
		for i, e := range events {
			if i == 2 {
				time.Sleep(5 * time.Millisecond)
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.ev, e.data)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()

	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL:           upstream.URL,
		ServedModel:               "qwen-native-resp",
		UpstreamSupportsResponses: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	// dima omits "type": "message" on input[] items.
	body := `{
		"model":"alias",
		"stream":true,
		"input":[
			{"role":"system","content":"Be concise."},
			{"role":"user","content":"Say hello."}
		]
	}`
	req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/responses", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST /v1/responses failed: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "response.completed") {
		t.Fatalf("unexpected native responses stream: status=%d body=%s", resp.StatusCode, string(raw))
	}
	if len(seenInput) != 2 {
		t.Fatalf("expected 2 typeless input items preserved upstream, got %d", len(seenInput))
	}
	turns := srv.Turns()
	if len(turns) != 1 {
		t.Fatalf("expected 1 turn, got %d", len(turns))
	}
	tr := turns[0]
	if tr.ProtocolMode != ProtocolModeNativeResponses {
		t.Fatalf("expected native_responses, got %s", tr.ProtocolMode)
	}
	if tr.PromptTokens == nil || *tr.PromptTokens != 5000 || tr.CachedTokens == nil || *tr.CachedTokens != 4200 || tr.NewPromptTokens == nil || *tr.NewPromptTokens != 800 {
		t.Fatalf("unexpected native responses usage: %+v", tr)
	}
	if tr.FinishReason == nil || *tr.FinishReason != "stop" {
		t.Fatalf("expected finish_reason=stop, got %v", tr.FinishReason)
	}
}

func TestTurnRoleClassificationAndNullability(t *testing.T) {
	// Sequence:
	// 1. dima auto-title (zero tools, ~400B, 90 prompt tokens) -> auxiliary (PrimaryIndex=0)
	// 2. Turn 1 large tool request (128000 prompt tokens, no timings/cached) -> primary (PrimaryIndex=1)
	// 3. Turn 2 growing tool request (134000 prompt tokens) -> primary (PrimaryIndex=2)
	// 4. Turn 3 sudden >=25% drop (90000 prompt tokens) -> compaction (PrimaryIndex=0)
	promptTokensSeq := []int64{90, 128000, 134000, 90000}
	var idx int
	var mu sync.Mutex

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		pt := promptTokensSeq[idx]
		idx++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// Deliberately omit cached_tokens, reasoning_tokens, and timings to verify strict nullability!
		_, _ = fmt.Fprintf(w, `{
			"id":"c",
			"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":%d,"completion_tokens":10}
		}`, pt)
	}))
	defer upstream.Close()

	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL:   upstream.URL,
		ServedModel:       "model-a",
		TargetFloorTokens: 128000,
		ExpectTools:       true,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	send := func(payload string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/chat/completions", bytes.NewBufferString(payload))
		req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
	}

	toolDef := `[{"type":"function","function":{"name":"bash","parameters":{"type":"object"}}}]`
	// 1. dima auto-title auxiliary request (~380 bytes, tools: []).
	send(`{"model":"m","tools":[],"messages":[{"role":"system","content":"Write a short title for this conversation in under 8 words."},{"role":"user","content":"Inspect repo layout and fix race condition in proxy"}]}`)
	// 2. Turn 1 primary.
	send(fmt.Sprintf(`{"model":"m","tools":%s,"messages":[{"role":"system","content":"%s"},{"role":"user","content":"turn 1"}]}`, toolDef, strings.Repeat("ctx ", 3000)))
	// 3. Turn 2 primary growing.
	send(fmt.Sprintf(`{"model":"m","tools":%s,"messages":[{"role":"system","content":"%s"},{"role":"user","content":"turn 1"},{"role":"assistant","content":"reply 1"},{"role":"user","content":"turn 2"}]}`, toolDef, strings.Repeat("ctx ", 3000)))
	// 4. Turn 3 compaction (>=25% prompt drop).
	send(fmt.Sprintf(`{"model":"m","tools":%s,"messages":[{"role":"system","content":"%s"},{"role":"user","content":"compacted summary"}]}`, toolDef, strings.Repeat("ctx ", 1500)))

	turns := srv.Turns()
	if len(turns) != 4 {
		t.Fatalf("expected 4 turns, got %d", len(turns))
	}

	wantRoles := []TurnRole{TurnRoleAuxiliary, TurnRolePrimary, TurnRolePrimary, TurnRoleCompaction}
	wantPrimaryIdx := []int{0, 1, 2, 0}
	for i := range turns {
		if turns[i].Role != wantRoles[i] || turns[i].PrimaryIndex != wantPrimaryIdx[i] {
			t.Fatalf("turn %d: got role=%s primaryIndex=%d, want role=%s primaryIndex=%d",
				i+1, turns[i].Role, turns[i].PrimaryIndex, wantRoles[i], wantPrimaryIdx[i])
		}
	}

	// Turn 1 (first primary) must have CommonPrefixRatio == nil (auxiliary before it must not pollute!).
	if turns[1].CommonPrefixRatio != nil {
		t.Fatalf("expected first primary turn CommonPrefixRatio=nil, got %v", *turns[1].CommonPrefixRatio)
	}
	// Turn 2 (second primary) must have high CommonPrefixRatio vs Turn 1.
	if turns[2].CommonPrefixRatio == nil || *turns[2].CommonPrefixRatio < 0.95 {
		t.Fatalf("expected Turn 2 CommonPrefixRatio > 0.95, got %v", turns[2].CommonPrefixRatio)
	}

	// Nullability check: missing timings / cached_tokens / reasoning_tokens / new_prompt_tokens stay nil, never 0.
	rawJSON, err := json.Marshal(turns[1])
	if err != nil {
		t.Fatalf("marshal turn failed: %v", err)
	}
	if turns[1].CachedTokens != nil || turns[1].NewPromptTokens != nil || turns[1].ReasoningTokens != nil || turns[1].EngineTimings != nil {
		t.Fatalf("expected nil for unreported metrics, got %+v", turns[1])
	}
	if !strings.Contains(string(rawJSON), `"cached_tokens":null`) || !strings.Contains(string(rawJSON), `"engine_timings":null`) {
		t.Fatalf("expected JSON null for missing metrics, got %s", string(rawJSON))
	}
}
