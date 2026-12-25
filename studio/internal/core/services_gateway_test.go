package core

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

	"inferyard/internal/clientconnect"
)

func TestLocalGatewayRoutingSecurityAndSSE(t *testing.T) {
	var seenModel, seenAuth, seenMagpie string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth, seenMagpie = r.Header.Get("Authorization"), r.Header.Get("X-Magpie-Secret")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		for _, chunk := range []string{"data: {\"delta\":\"hi\"}\n\n", "data: [DONE]\n\n"} {
			_, _ = io.WriteString(w, chunk)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()

	s := newTestService(t, initTestWorkspace(t))
	svcID := ServiceIDFor("qwen.gguf", "llama-cpp")
	s.mu.Lock()
	s.services[svcID] = &engineEntry{
		state: EngineState{
			ServiceID: svcID, State: "running", Endpoint: upstream.URL,
			ModelName: "qwen.gguf", ServedModel: "qwen3-8b", EngineName: "llama-cpp", StartedAt: now(),
		},
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	close(s.services[svcID].done)
	s.mu.Unlock()

	gw, err := StartLocalGateway(s, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	must(t, err)
	defer func() { _ = gw.Close(t.Context()) }()
	if !gw.Running() || gw.Port() <= 0 || !strings.HasSuffix(gw.BaseURL(), "/v1") {
		t.Fatalf("bad gateway state: running=%v port=%d url=%q", gw.Running(), gw.Port(), gw.BaseURL())
	}

	base := fmt.Sprintf("http://127.0.0.1:%d", gw.Port())
	// Health check.
	resp, err := http.Get(base + "/health")
	must(t, err)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/health status=%d", resp.StatusCode)
	}

	// /v1/models lists current + running model.
	resp, err = http.Get(base + "/v1/models")
	must(t, err)
	var modelsResp struct{ Data []struct{ ID string } }
	must(t, json.NewDecoder(resp.Body).Decode(&modelsResp))
	_ = resp.Body.Close()
	if len(modelsResp.Data) != 2 || modelsResp.Data[0].ID != LocalGatewayCurrentModel || modelsResp.Data[1].ID != "qwen3-8b" {
		t.Fatalf("unexpected /v1/models: %+v", modelsResp.Data)
	}

	// Proxy "current" rewrites model to upstream served model, strips sensitive headers, streams SSE.
	req, err := http.NewRequest(http.MethodPost, base+"/v1/chat/completions", bytes.NewBufferString(`{"model":"current","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	must(t, err)
	req.Header.Set("Authorization", "Bearer sk-secret")
	req.Header.Set("X-Magpie-Secret", "drop-me")
	resp, err = http.DefaultClient.Do(req)
	must(t, err)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || seenModel != "qwen3-8b" || seenAuth != "" || seenMagpie != "" || !strings.Contains(string(body), "[DONE]") {
		t.Fatalf("proxy mismatch: status=%d model=%q auth=%q magpie=%q body=%q", resp.StatusCode, seenModel, seenAuth, seenMagpie, string(body))
	}

	// Reject non-loopback Host header (DNS rebinding guard) and non-loopback Origin header (CSRF guard).
	badHostReq, _ := http.NewRequest(http.MethodGet, base+"/v1/models", nil)
	badHostReq.Host = fmt.Sprintf("evil.example:%d", gw.Port())
	resp, err = http.DefaultClient.Do(badHostReq)
	must(t, err)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Host, got %d", resp.StatusCode)
	}
	badOriginReq, _ := http.NewRequest(http.MethodGet, base+"/v1/models", nil)
	badOriginReq.Header.Set("Origin", "https://evil.example")
	resp, err = http.DefaultClient.Do(badOriginReq)
	must(t, err)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Origin, got %d", resp.StatusCode)
	}

	// Reject non-loopback listen addr.
	if _, err := StartLocalGateway(s, LocalGatewayOptions{ListenAddr: "0.0.0.0:0"}); err == nil {
		t.Fatal("expected non-loopback listen address rejected")
	}

	// Target key selection + unknown model 503.
	if !s.SetCurrentGatewayTarget(GatewayTargetKeyLocal(svcID, 0)) || s.SetCurrentGatewayTarget("local:missing") {
		t.Fatal("SetCurrentGatewayTarget behavior mismatch")
	}
	missResp, err := http.Post(base+"/v1/chat/completions", "application/json", bytes.NewBufferString(`{"model":"not-running"}`))
	must(t, err)
	_ = missResp.Body.Close()
	if missResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for unknown model, got %d", missResp.StatusCode)
	}
}

func TestServicePresetsExtraArgsAndMemoryBudget(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	p := ServicePreset{
		PresetName: "fast", Model: "qwen.gguf", Engine: "llama-cpp", ContextSize: 8192,
		GPULayers: ptr(32), Threads: ptr(8), ExtraArgs: []string{"-fa", "on", "-ctk", "q8_0"}, LastStartedAt: now(),
	}
	must(t, s.SaveServicePresetChecked(p, false))
	if err := s.SaveServicePresetChecked(p, false); err == nil {
		t.Fatal("expected duplicate preset error when overwrite=false")
	}
	list := s.RecentNodeServices(LocalNodeID)
	if len(list) != 1 || list[0].PresetName != "fast" || *list[0].GPULayers != 32 {
		t.Fatalf("unexpected presets: %+v", list)
	}
	deleted, err := s.DeleteNodeServicePresets(LocalNodeID, []ServicePresetKey{{Model: "qwen.gguf", Engine: "llama-cpp", PresetName: "fast"}})
	must(t, err)
	if deleted != 1 || len(s.RecentNodeServices(LocalNodeID)) != 0 {
		t.Fatalf("expected preset deleted, got deleted=%d", deleted)
	}

	// ExtraArgs security & merging.
	if !HasForbiddenStandaloneExtraArgs([]string{"--host", "0.0.0.0"}) || !HasForbiddenStandaloneExtraArgs([]string{"--port", "9999"}) || !HasForbiddenStandaloneExtraArgs([]string{"--model", "/tmp/x.gguf"}) {
		t.Fatal("expected forbidden standalone flags detected")
	}
	merged := MergeExtraFlags("llama-cpp", []string{"-fa", "off", "--temp", "0.7"}, []string{"-fa", "on", "-np", "4"})
	if !strings.Contains(strings.Join(merged, " "), "-fa on") || !strings.Contains(strings.Join(merged, " "), "--temp 0.7") {
		t.Fatalf("unexpected merged flags: %v", merged)
	}

	// Host available memory hook & budget calculation.
	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return 32 << 30, true }))
	hw := parseHardwareMemoryBudget([]byte(`{"hardware":{"memory_total_bytes":34359738368,"gpu":{"devices":[{"name":"Apple M3","unified_memory_bytes":34359738368}]}}}`), false)
	if !hw.Known || hw.TotalGB < 30 {
		t.Fatalf("unexpected hardware memory pool: %+v", hw)
	}
}

func TestLocalGatewayToolCallsPassthrough(t *testing.T) {
	var seenReq map[string]json.RawMessage
	const upstreamResp = `{"id":"chatcmpl-1","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Beijing\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":42,"completion_tokens":11,"total_tokens":53,"prompt_tokens_details":{"cached_tokens":32}}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenReq)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, upstreamResp)
	}))
	defer upstream.Close()

	s := newTestService(t, initTestWorkspace(t))
	svcID := ServiceIDFor("qwen-vlm", "mlx-lm")
	s.mu.Lock()
	s.services[svcID] = &engineEntry{
		state: EngineState{
			ServiceID: svcID, State: "running", Endpoint: upstream.URL,
			ModelName: "qwen-vlm", ServedModel: "/models/qwen-vlm", EngineName: "mlx-lm", StartedAt: now(),
		},
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	close(s.services[svcID].done)
	s.mu.Unlock()

	gw, err := StartLocalGateway(s, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	must(t, err)
	defer func() { _ = gw.Close(t.Context()) }()

	const reqBody = `{"model":"current","tool_choice":"auto","tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}],"messages":[{"role":"user","content":"weather"},{"role":"assistant","content":"","tool_calls":[{"id":"call_0","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Beijing\"}"}}]},{"role":"tool","tool_call_id":"call_0","content":"{\"temp\":22}"}]}`
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", gw.Port()), "application/json", bytes.NewBufferString(reqBody))
	must(t, err)
	gotBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("gateway status=%d body=%s", resp.StatusCode, string(gotBody))
	}
	if string(seenReq["model"]) != `"/models/qwen-vlm"` {
		t.Fatalf("model rewrite mismatch: %s", string(seenReq["model"]))
	}
	if string(seenReq["tool_choice"]) != `"auto"` || !strings.Contains(string(seenReq["tools"]), `"get_weather"`) || !strings.Contains(string(seenReq["messages"]), `"tool_call_id":"call_0"`) {
		t.Fatalf("gateway mutated tools/messages payload: %v", seenReq)
	}
	if string(gotBody) != upstreamResp {
		t.Fatalf("gateway mutated tool_calls response:\ngot:  %s\nwant: %s", string(gotBody), upstreamResp)
	}
}

func TestLocalGatewayResponsesNativeAndDynamicHeaderStripping(t *testing.T) {
	var lastPath, lastModel string
	var lastHeaders http.Header
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath = r.URL.Path
		lastHeaders = r.Header.Clone()
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		lastModel, _ = req["model"].(string)
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chat-1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`)
		case "/v1/responses":
			if stream, _ := req["stream"].(bool); stream {
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				flusher, _ := w.(http.Flusher)
				for _, ev := range []string{
					"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n",
					"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_native_stream\",\"status\":\"completed\"}}\n\n",
				} {
					_, _ = io.WriteString(w, ev)
					if flusher != nil {
						flusher.Flush()
					}
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"resp_native_1","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"native ok"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	s := newTestService(t, initTestWorkspace(t))
	t.Cleanup(func() { clientconnect.SetExternalConnectors(nil) })
	if errs := clientconnect.SetExternalConnectors([]clientconnect.Connector{
		stubClientConnector{meta: clientconnect.ClientMeta{
			ID: "custom-client", DisplayName: "Custom Client", WireAPI: clientconnect.WireAPIResponses,
			StripHeaderPrefixes: []string{"x-custom-client-"}, External: true,
		}},
	}); len(errs) != 0 {
		t.Fatalf("SetExternalConnectors: %v", errs)
	}
	svcID := ServiceIDFor("qwen.gguf", "llama-cpp")
	s.mu.Lock()
	s.services[svcID] = &engineEntry{
		state: EngineState{
			ServiceID: svcID, State: "running", Endpoint: upstream.URL,
			ModelName: "qwen.gguf", ServedModel: "qwen3-8b", EngineName: "llama-cpp", StartedAt: now(),
		},
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	close(s.services[svcID].done)
	s.mu.Unlock()

	gw, err := StartLocalGateway(s, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	must(t, err)
	defer func() { _ = gw.Close(t.Context()) }()
	base := fmt.Sprintf("http://127.0.0.1:%d", gw.Port())

	send := func(path, body string) (*http.Response, string) {
		req, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
		must(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer secret-tok")
		req.Header.Set("X-Api-Key", "secret-key")
		req.Header.Set("X-Magpie-Secret", "drop-magpie")
		req.Header.Set("X-Custom-Client-Token", "drop-custom")
		req.Header.Set("X-Safe-Trace", "keep-me")
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		return resp, string(raw)
	}

	assertStripped := func(label string) {
		t.Helper()
		for _, hdr := range []string{"Authorization", "X-Api-Key", "Origin", "X-Magpie-Secret", "X-Custom-Client-Token"} {
			if got := lastHeaders.Get(hdr); got != "" {
				t.Fatalf("%s leaked header %s=%q", label, hdr, got)
			}
		}
		if got := lastHeaders.Get("X-Safe-Trace"); got != "keep-me" {
			t.Fatalf("%s dropped safe header X-Safe-Trace=%q", label, got)
		}
	}

	// 1. /v1/chat/completions strips dynamic client header prefix.
	resp, _ := send("/v1/chat/completions", `{"model":"current","messages":[{"role":"user","content":"hi"}]}`)
	if resp.StatusCode != http.StatusOK || lastPath != "/v1/chat/completions" || lastModel != "qwen3-8b" {
		t.Fatalf("chat completions mismatch: status=%d path=%q model=%q", resp.StatusCode, lastPath, lastModel)
	}
	assertStripped("/v1/chat/completions")

	// 2. /v1/responses non-streaming native passthrough with "current" + dynamic header stripping.
	resp, raw := send("/v1/responses", `{"model":"current","input":"hello"}`)
	if resp.StatusCode != http.StatusOK || lastPath != "/v1/responses" || lastModel != "qwen3-8b" || !strings.Contains(raw, "native ok") {
		t.Fatalf("responses native mismatch: status=%d path=%q model=%q body=%q", resp.StatusCode, lastPath, lastModel, raw)
	}
	assertStripped("/v1/responses")

	// 3. /v1/responses streaming native passthrough with explicit running model ID.
	resp, raw = send("/v1/responses", `{"model":"qwen3-8b","input":"stream","stream":true}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(raw, "resp_native_stream") {
		t.Fatalf("responses stream mismatch: status=%d ct=%q body=%q", resp.StatusCode, resp.Header.Get("Content-Type"), raw)
	}

	// 4. Unknown model -> 503, missing model -> 400, GET -> 405.
	resp, _ = send("/v1/responses", `{"model":"not-running","input":"hi"}`)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for unknown responses model, got %d", resp.StatusCode)
	}
	resp, _ = send("/v1/responses", `{"input":"hi"}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing responses model, got %d", resp.StatusCode)
	}
	getResp, err := http.Get(base + "/v1/responses")
	must(t, err)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /v1/responses, got %d", getResp.StatusCode)
	}
}

func TestLocalGatewayResponsesFallbackStreamingNonStreamingAndMultiTurn(t *testing.T) {
	var responsesHits atomic.Int32
	var chatCalls [][]any

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			responsesHits.Add(1)
			http.NotFound(w, r)
		case "/v1/chat/completions":
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			msgs, _ := req["messages"].([]any)
			chatCalls = append(chatCalls, msgs)
			if stream, _ := req["stream"].(bool); stream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"checking \"},\"finish_reason\":null}]}\n\n")
				_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"get_time\",\"arguments\":\"{}\"}}]},\"finish_reason\":null}]}\n\n")
				_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"c2","choices":[{"index":0,"message":{"role":"assistant","content":"It is 12:00 UTC."},"finish_reason":"stop"}],"usage":{"prompt_tokens":18,"completion_tokens\":7}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	s := newTestService(t, initTestWorkspace(t))
	svcID := ServiceIDFor("llama.gguf", "llama-cpp")
	s.mu.Lock()
	s.services[svcID] = &engineEntry{
		state: EngineState{
			ServiceID: svcID, State: "running", Endpoint: upstream.URL,
			ModelName: "llama.gguf", ServedModel: "llama3-8b", EngineName: "llama-cpp", StartedAt: now(),
		},
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	close(s.services[svcID].done)
	s.mu.Unlock()

	gw, err := StartLocalGateway(s, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	must(t, err)
	defer func() { _ = gw.Close(t.Context()) }()
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/v1/responses", gw.Port())

	// Turn 1: streaming fallback to /v1/chat/completions.
	resp1, err := http.Post(endpoint, "application/json", strings.NewReader(`{"model":"current","instructions":"Be concise","input":"what time is it?","stream":true,"tools":[{"type":"function","name":"get_time","parameters":{"type":"object"}}]}`))
	must(t, err)
	sseBytes, _ := io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	sse := string(sseBytes)
	if resp1.StatusCode != http.StatusOK || !strings.Contains(resp1.Header.Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(sse, "response.output_text.delta") || !strings.Contains(sse, "response.function_call_arguments.done") || !strings.Contains(sse, "response.completed") {
		t.Fatalf("bridged SSE failed: status=%d ct=%q body=%s", resp1.StatusCode, resp1.Header.Get("Content-Type"), sse)
	}

	var respID string
	for _, line := range strings.Split(sse, "\n") {
		if strings.HasPrefix(line, "data: ") && strings.Contains(line, `"response.completed"`) {
			var ev struct {
				Response struct {
					ID string `json:"id"`
				} `json:"response"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil {
				respID = ev.Response.ID
			}
		}
	}
	if respID == "" {
		t.Fatalf("missing response id in bridged SSE:\n%s", sse)
	}

	// Turn 2: non-streaming with previous_response_id uses cached fallback and preserves conversation history.
	turn2Req, _ := json.Marshal(map[string]any{
		"model":                "current",
		"previous_response_id": respID,
		"input":                []any{map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "12:00 UTC"}},
		"stream":               false,
	})
	resp2, err := http.Post(endpoint, "application/json", bytes.NewReader(turn2Req))
	must(t, err)
	raw2, _ := io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK || responsesHits.Load() != 1 {
		t.Fatalf("turn 2 fallback failed: status=%d responsesHits=%d body=%s", resp2.StatusCode, responsesHits.Load(), string(raw2))
	}
	var turn2 struct {
		Object string `json:"object"`
		Status string `json:"status"`
		Model  string `json:"model"`
	}
	must(t, json.Unmarshal(raw2, &turn2))
	if turn2.Object != "response" || turn2.Status != "completed" || turn2.Model != "llama3-8b" {
		t.Fatalf("unexpected turn 2 bridged response: %+v", turn2)
	}
	if len(chatCalls) != 2 || len(chatCalls[1]) < 4 {
		t.Fatalf("expected previous_response_id history forwarded to chat completions, got %+v", chatCalls)
	}
}
