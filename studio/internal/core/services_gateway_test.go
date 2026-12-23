package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
