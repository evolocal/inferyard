package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func newGatewayTestService(t *testing.T) (*Service, *mockRemoteHub) {
	t.Helper()
	hub := newMockRemoteHub()
	svc, err := New(context.Background(), Options{
		SettingsPath: filepath.Join(t.TempDir(), "settings.json"),
		RemoteHub:    hub,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Shutdown(ctx)
	})
	return svc, hub
}

func startTestLocalGateway(t *testing.T, svc *Service) *LocalGateway {
	t.Helper()
	gw, err := StartLocalGateway(svc, LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatalf("StartLocalGateway: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = gw.Close(ctx)
	})
	return gw
}

func setTestLocalServices(svc *Service, states ...EngineState) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	svc.services = make(map[string]*engineEntry, len(states))
	for _, st := range states {
		done := make(chan struct{})
		close(done)
		svc.services[st.ServiceID] = &engineEntry{
			state:  st,
			stop:   make(chan struct{}),
			detach: make(chan struct{}),
			done:   done,
		}
	}
}

func TestLocalGatewayZeroModelsHealthAndValidation(t *testing.T) {
	svc, _ := newGatewayTestService(t)
	gw := startTestLocalGateway(t, svc)
	client := &http.Client{Timeout: 5 * time.Second}

	// /health reports ready=false and 0 routes.
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", gw.Port()))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /health, got %d", resp.StatusCode)
	}
	var health struct {
		Status       string `json:"status"`
		Running      bool   `json:"running"`
		Port         int    `json:"port"`
		BaseURL      string `json:"base_url"`
		CurrentModel string `json:"current_model"`
		CurrentReady bool   `json:"current_ready"`
		RouteCount   int    `json:"route_count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatal(err)
	}
	if health.Status != "ok" || !health.Running || health.Port != gw.Port() || health.BaseURL != gw.BaseURL() || health.CurrentModel != LocalGatewayCurrentModel || health.CurrentReady || health.RouteCount != 0 {
		t.Fatalf("unexpected /health payload: %+v", health)
	}

	// Both /v1/models and /models ALWAYS include "current" first even with 0 services.
	for _, path := range []string{"/v1/models", "/models"} {
		mResp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d%s", gw.Port(), path))
		if err != nil {
			t.Fatal(err)
		}
		var list struct {
			Object string               `json:"object"`
			Data   []gatewayModelObject `json:"data"`
		}
		err = json.NewDecoder(mResp.Body).Decode(&list)
		_ = mResp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if mResp.StatusCode != http.StatusOK || list.Object != "list" || len(list.Data) != 1 || list.Data[0].ID != LocalGatewayCurrentModel || list.Data[0].OwnedBy != "inferyard" {
			t.Fatalf("unexpected %s response: status=%d body=%+v", path, mResp.StatusCode, list)
		}
	}

	// Non-POST on chat completions returns 405.
	getChat, err := client.Get(gw.BaseURL() + "/chat/completions")
	if err != nil {
		t.Fatal(err)
	}
	_ = getChat.Body.Close()
	if getChat.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET /v1/chat/completions, got %d", getChat.StatusCode)
	}

	// Missing model returns 400 missing_model.
	badResp, err := client.Post(gw.BaseURL()+"/chat/completions", "application/json", strings.NewReader(`{"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	var errDoc struct {
		Error struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(badResp.Body).Decode(&errDoc)
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest || errDoc.Error.Code != "missing_model" {
		t.Fatalf("expected 400 missing_model, got status=%d err=%+v", badResp.StatusCode, errDoc)
	}

	// Requesting "current" with 0 running services returns 503 model_not_running.
	unavailResp, err := client.Post(gw.BaseURL()+"/chat/completions", "application/json", strings.NewReader(`{"model":"current","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	errDoc.Error.Code = ""
	_ = json.NewDecoder(unavailResp.Body).Decode(&errDoc)
	_ = unavailResp.Body.Close()
	if unavailResp.StatusCode != http.StatusServiceUnavailable || errDoc.Error.Code != "model_not_running" {
		t.Fatalf("expected 503 model_not_running, got status=%d err=%+v", unavailResp.StatusCode, errDoc)
	}
}

func TestLocalGatewayRoutingModelRewriteHeadersAndSSEStreaming(t *testing.T) {
	var (
		mu          sync.Mutex
		seenPath    string
		seenHeaders http.Header
		seenBody    map[string]any
	)
	releaseSecondChunk := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		mu.Lock()
		seenPath = r.URL.Path
		seenHeaders = r.Header.Clone()
		seenBody = decoded
		mu.Unlock()

		if r.URL.Path == "/v1/embeddings" || r.URL.Path == "/v1/completions" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.Path + `"}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"chunk\":1}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		select {
		case <-releaseSecondChunk:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer upstream.Close()

	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())

	svc, _ := newGatewayTestService(t)
	setTestLocalServices(svc, EngineState{
		ServiceID:   "svc-qwen",
		State:       "running",
		EngineName:  "llama.cpp",
		ModelName:   "Qwen3-8B",
		ServedModel: "qwen3-8b-upstream",
		Port:        port,
		Endpoint:    fmt.Sprintf("http://0.0.0.0:%d", port), // wildcard must rewrite to 127.0.0.1
		StartedAt:   "2026-05-01T10:00:00Z",
	})
	gw := startTestLocalGateway(t, svc)

	// Send streaming chat completion targeting "current" with extra fields & stripped headers.
	reqBody := `{
		"model": "current",
		"stream": true,
		"stream_options": {"include_usage": true},
		"reasoning_effort": "high",
		"temperature": 0.25,
		"tools": [{"type":"function","function":{"name":"ping"}}],
		"messages": [{"role":"user","content":"hi"}]
	}`
	req, err := http.NewRequest(http.MethodPost, gw.BaseURL()+"/chat/completions", strings.NewReader(reqBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("X-Api-Key", "secret-key")
	req.Header.Set("X-Magpie-Trace", "internal-trace")
	req.Header.Set("Origin", "http://127.0.0.1:3425")
	req.Header.Set("X-Custom-Pass", "keep-me")

	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 SSE response, got %d", resp.StatusCode)
	}

	// Read first SSE chunk BEFORE releasing the second chunk to prove unbuffered flush.
	reader := bufio.NewReader(resp.Body)
	firstLineCh := make(chan string, 1)
	go func() {
		line, _ := reader.ReadString('\n')
		firstLineCh <- line
	}()
	select {
	case firstLine := <-firstLineCh:
		if !strings.Contains(firstLine, `{"chunk":1}`) {
			t.Fatalf("unexpected first SSE line: %q", firstLine)
		}
	case <-time.After(2 * time.Second):
		close(releaseSecondChunk)
		t.Fatal("timed out waiting for first SSE chunk (proxy buffered stream)")
	}
	close(releaseSecondChunk)
	rest, _ := io.ReadAll(reader)
	if !strings.Contains(string(rest), "[DONE]") {
		t.Fatalf("expected trailing SSE [DONE], got %q", string(rest))
	}

	mu.Lock()
	gotPath, gotHeaders, gotBody := seenPath, seenHeaders, seenBody
	mu.Unlock()
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("expected upstream path /v1/chat/completions, got %q", gotPath)
	}
	if gotBody["model"] != "qwen3-8b-upstream" {
		t.Fatalf("expected rewritten upstream model, got %v", gotBody["model"])
	}
	if gotBody["reasoning_effort"] != "high" || gotBody["temperature"] != 0.25 || gotBody["stream"] != true {
		t.Fatalf("expected extra JSON fields preserved, got %+v", gotBody)
	}
	if _, ok := gotBody["tools"]; !ok {
		t.Fatalf("expected tools preserved, got %+v", gotBody)
	}
	for _, stripped := range []string{"Authorization", "X-Api-Key", "X-Magpie-Trace", "Origin"} {
		if gotHeaders.Get(stripped) != "" {
			t.Fatalf("expected header %s stripped, got %q", stripped, gotHeaders.Get(stripped))
		}
	}
	if gotHeaders.Get("X-Custom-Pass") != "keep-me" {
		t.Fatalf("expected non-sensitive header preserved, got %q", gotHeaders.Get("X-Custom-Pass"))
	}

	// Verify /v1/completions and /v1/embeddings also route cleanly.
	for _, suffix := range []string{"/completions", "/embeddings"} {
		r, err := http.Post(gw.BaseURL()+suffix, "application/json", strings.NewReader(`{"model":"qwen3-8b-upstream","input":"x"}`))
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK || !strings.Contains(string(raw), "/v1"+suffix) {
			t.Fatalf("expected 200 on %s, got %d %s", suffix, r.StatusCode, string(raw))
		}
	}

	// Concrete unknown model MUST return 503 and never silently fall back to current.
	missResp, err := http.Post(gw.BaseURL()+"/chat/completions", "application/json", strings.NewReader(`{"model":"other-model","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = missResp.Body.Close()
	if missResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for non-matching concrete model, got %d", missResp.StatusCode)
	}
}

func TestLocalGatewaySecurityGuardsRedirectsAndShutdown(t *testing.T) {
	svc, _ := newGatewayTestService(t)
	if _, err := StartLocalGateway(svc, LocalGatewayOptions{ListenAddr: "0.0.0.0:0"}); err == nil {
		t.Fatal("expected non-loopback ListenAddr to be rejected")
	}

	// Upstream server that redirects must be rejected with 503.
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:9/elsewhere", http.StatusFound)
	}))
	defer redirectSrv.Close()
	ru, _ := url.Parse(redirectSrv.URL)
	rPort, _ := strconv.Atoi(ru.Port())
	setTestLocalServices(svc, EngineState{
		ServiceID: "svc-redir", State: "running", ServedModel: "redir-model",
		Port: rPort, Endpoint: redirectSrv.URL,
	})

	gw := startTestLocalGateway(t, svc)
	client := &http.Client{Timeout: 5 * time.Second}

	// Non-loopback Host header rejected with 403.
	reqBadHost, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/health", gw.Port()), nil)
	reqBadHost.Host = fmt.Sprintf("evil.example:%d", gw.Port())
	resp, err := client.Do(reqBadHost)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback Host, got %d", resp.StatusCode)
	}

	// Non-loopback Origin rejected with 403; loopback Origin allowed with 200.
	for _, tc := range []struct {
		origin string
		want   int
	}{
		{"https://evil.example", http.StatusForbidden},
		{"http://192.168.1.2:3000", http.StatusForbidden},
		{"http://localhost:3425", http.StatusOK},
		{"http://127.0.0.1:3425", http.StatusOK},
		{"http://[::1]:3425", http.StatusOK},
		{"", http.StatusOK},
	} {
		req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/health", gw.Port()), nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		r, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != tc.want {
			t.Fatalf("origin %q: expected %d, got %d", tc.origin, tc.want, r.StatusCode)
		}
	}

	// Upstream redirect rejected with 503 service_unreachable.
	redirResp, err := client.Post(gw.BaseURL()+"/chat/completions", "application/json", bytes.NewBufferString(`{"model":"current","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when upstream redirects, got %d", redirResp.StatusCode)
	}

	// Closing gateway immediately detaches from Service and refuses new connections.
	if err := gw.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if st := svc.GatewayStatus(); st.Running {
		t.Fatalf("expected GatewayStatus.Running=false after Close, got %+v", st)
	}
	if _, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", gw.Port())); err == nil {
		t.Fatal("expected connection refused after gateway Close")
	}
}

func TestLocalGatewayDefaultPortFallbackScan(t *testing.T) {
	// Occupy default port 11435 if free so we can verify fallback to 11436..11445.
	blocker, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", LocalGatewayDefaultPort))
	if err != nil {
		t.Skipf("default port %d already in use in environment: %v", LocalGatewayDefaultPort, err)
	}
	defer blocker.Close()

	svc, _ := newGatewayTestService(t)
	gw, err := StartLocalGateway(svc, LocalGatewayOptions{})
	if err != nil {
		t.Fatalf("expected fallback port scan to succeed, got %v", err)
	}
	defer func() { _ = gw.Close(context.Background()) }()

	if gw.Port() <= LocalGatewayDefaultPort || gw.Port() > localGatewayMaxPort {
		t.Fatalf("expected fallback port in (%d..%d], got %d", LocalGatewayDefaultPort, localGatewayMaxPort, gw.Port())
	}
	if st := svc.GatewayStatus(); !st.Running || st.Port != gw.Port() || st.BaseURL != gw.BaseURL() {
		t.Fatalf("expected GatewayStatus to reflect fallback port, got %+v", st)
	}
}

func TestLocalGatewayPropagatesUpstreamMidStreamAbort(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"part\"}}]}\n\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		panic(http.ErrAbortHandler)
	}))
	defer upstream.Close()

	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())

	svc, _ := newGatewayTestService(t)
	setTestLocalServices(svc, EngineState{
		ServiceID:   "svc-abort",
		State:       "running",
		EngineName:  "llama.cpp",
		ModelName:   "Qwen3-8B",
		ServedModel: "qwen3-8b",
		Port:        port,
		Endpoint:    upstream.URL,
	})
	gw := startTestLocalGateway(t, svc)

	resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(
		gw.BaseURL()+"/chat/completions",
		"application/json",
		strings.NewReader(`{"model":"current","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	)
	if err != nil {
		t.Fatalf("POST /v1/chat/completions: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 before upstream mid-stream abort, got %d", resp.StatusCode)
	}

	partial, readErr := io.ReadAll(resp.Body)
	if !strings.Contains(string(partial), `"part"`) {
		t.Fatalf("expected partial SSE chunk containing %q, got %q", "part", string(partial))
	}
	if readErr == nil {
		t.Fatalf("expected non-nil read error on upstream mid-stream abort, got nil (body=%q)", string(partial))
	}
}
