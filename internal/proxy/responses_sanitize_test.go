package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSanitizeNativeResponsesPayloadStripsHostedToolsAppsAndAdditionalTools(t *testing.T) {
	origTools := []any{
		map[string]any{"type": "function", "name": "exec_command", "parameters": map[string]any{"type": "object"}},
		map[string]any{"type": "function", "name": "web_search", "parameters": map[string]any{"type": "object"}},
		map[string]any{"type": "custom", "name": "apply_patch"},
		map[string]any{"type": "namespace", "name": "local_tools", "tools": []any{}},
		map[string]any{"type": "computer_science", "name": "custom_cs"},
		map[string]any{"type": "web_search", "external_web_access": false},
		map[string]any{"type": "web_search_2025_08_26"},
		map[string]any{"type": "web_search_preview"},
		map[string]any{"type": "web_search_preview_2025_03_11"},
		map[string]any{"type": "web_search-2025-08-26"},
		map[string]any{"type": "file_search"},
		map[string]any{"type": "code_interpreter"},
		map[string]any{"type": "image_generation"},
		map[string]any{"type": "mcp", "server_label": "remote"},
		map[string]any{"type": "tool_search"},
		map[string]any{"type": "computer_use_preview"},
		map[string]any{"type": "computer_use_preview_2025_03_11"},
		map[string]any{"type": "computer"},
		map[string]any{"type": "computer_2025_01_24"},
		map[string]any{"type": "namespace", "name": "mcp__codex_apps__vercel", "tools": []any{map[string]any{"type": "function", "name": "deploy"}}},
		map[string]any{"type": "namespace", "name": "mcp__codex_apps__linear", "tools": []any{}},
	}
	origInput := []any{
		map[string]any{"type": "additional_tools", "role": "developer", "tools": []any{map[string]any{"type": "function", "name": "extra"}}},
		map[string]any{"type": "message", "role": "developer", "content": "Be concise."},
		map[string]any{"role": "user", "content": "Reply OK"},
	}
	payload := map[string]any{
		"model":       "current",
		"tools":       origTools,
		"tool_choice": map[string]any{"type": "web_search_preview_2025_03_11"},
		"input":       origInput,
	}

	got := sanitizeNativeResponsesPayload(payload)

	if len(payload["tools"].([]any)) != len(origTools) || len(payload["input"].([]any)) != len(origInput) {
		t.Fatal("sanitizeNativeResponsesPayload mutated caller payload slices")
	}
	if _, stillHasTC := payload["tool_choice"]; !stillHasTC {
		t.Fatal("sanitizeNativeResponsesPayload mutated caller tool_choice")
	}

	keptTools, ok := got["tools"].([]any)
	if !ok || len(keptTools) != 5 {
		t.Fatalf("expected 5 kept tools, got %d: %+v", len(keptTools), keptTools)
	}
	wantNames := []string{"exec_command", "web_search", "apply_patch", "local_tools", "custom_cs"}
	for i, want := range wantNames {
		item := keptTools[i].(map[string]any)
		if item["name"] != want {
			t.Fatalf("kept tool %d = %v, want %q", i, item, want)
		}
	}
	if _, hasTC := got["tool_choice"]; hasTC {
		t.Fatalf("expected stripped tool_choice deleted, got %+v", got["tool_choice"])
	}

	keptInput, ok := got["input"].([]any)
	if !ok || len(keptInput) != 2 {
		t.Fatalf("expected 2 kept input items without additional_tools, got %+v", keptInput)
	}
	if keptInput[0].(map[string]any)["type"] != "message" || keptInput[1].(map[string]any)["role"] != "user" {
		t.Fatalf("unexpected kept input items: %+v", keptInput)
	}
}

func TestSanitizeNativeResponsesPayloadDeletesEmptyToolsAndDanglingToolChoice(t *testing.T) {
	t.Run("all_tools_stripped_removes_tools_and_tool_choice", func(t *testing.T) {
		payload := map[string]any{
			"model": "m",
			"tools": []any{
				map[string]any{"type": "web_search"},
				map[string]any{"type": "namespace", "name": "mcp__codex_apps__github"},
			},
			"tool_choice": "required",
			"input":       "hello",
		}
		got := sanitizeNativeResponsesPayload(payload)
		if _, exists := got["tools"]; exists {
			t.Fatalf("expected tools key deleted when all tools stripped, got %+v", got["tools"])
		}
		if _, exists := got["tool_choice"]; exists {
			t.Fatalf("expected dangling tool_choice deleted when all tools stripped, got %+v", got["tool_choice"])
		}
	})

	t.Run("namespace_tool_choice_stripped_when_codex_apps", func(t *testing.T) {
		payload := map[string]any{
			"model":       "m",
			"tools":       []any{map[string]any{"type": "function", "name": "exec_command"}},
			"tool_choice": map[string]any{"type": "namespace", "name": "mcp__codex_apps__slack"},
			"input":       "hello",
		}
		got := sanitizeNativeResponsesPayload(payload)
		if _, exists := got["tool_choice"]; exists {
			t.Fatalf("expected codex_apps namespace tool_choice deleted, got %+v", got["tool_choice"])
		}
		if len(got["tools"].([]any)) != 1 {
			t.Fatalf("expected function tool preserved, got %+v", got["tools"])
		}
	})

	t.Run("allowed_tools_tool_choice_filtered", func(t *testing.T) {
		payload := map[string]any{
			"model": "m",
			"tools": []any{
				map[string]any{"type": "function", "name": "exec_command"},
				map[string]any{"type": "web_search"},
			},
			"tool_choice": map[string]any{
				"type": "allowed_tools",
				"mode": "auto",
				"tools": []any{
					map[string]any{"type": "web_search"},
					map[string]any{"type": "function", "name": "exec_command"},
				},
			},
			"input": "hi",
		}
		got := sanitizeNativeResponsesPayload(payload)
		tc := got["tool_choice"].(map[string]any)
		allowed := tc["tools"].([]any)
		if len(allowed) != 1 || allowed[0].(map[string]any)["name"] != "exec_command" {
			t.Fatalf("expected allowed_tools filtered to exec_command, got %+v", allowed)
		}
	})

	t.Run("clean_payload_not_cloned", func(t *testing.T) {
		payload := map[string]any{
			"model":       "m",
			"tools":       []any{map[string]any{"type": "function", "name": "exec_command"}},
			"tool_choice": "auto",
			"input":       []any{map[string]any{"type": "message", "role": "user", "content": "hi"}},
		}
		got := sanitizeNativeResponsesPayload(payload)
		if reflect.ValueOf(got).Pointer() != reflect.ValueOf(payload).Pointer() {
			t.Fatal("expected clean payload returned without cloning")
		}
	})
}

func TestTranslateResponsesToChatSkipsAdditionalToolsAndStrippedToolChoice(t *testing.T) {
	reqMap := map[string]any{
		"model": "m",
		"input": []any{
			map[string]any{"type": "additional_tools", "role": "developer", "tools": []any{map[string]any{"type": "function", "name": "foo"}}},
			map[string]any{"type": "message", "role": "developer", "content": "System rules"},
			map[string]any{"type": "message", "role": "user", "content": "Hello"},
		},
		"tools": []any{
			map[string]any{"type": "function", "name": "exec_command", "parameters": map[string]any{"type": "object"}},
			map[string]any{"type": "namespace", "name": "mcp__codex_apps__vercel", "tools": []any{}},
			map[string]any{"type": "web_search"},
		},
		"tool_choice": map[string]any{"type": "web_search"},
	}

	chatReq, _, msgs, err := translateResponsesToChat(reqMap, "served-m", nil)
	if err != nil {
		t.Fatalf("translateResponsesToChat: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("expected 2 messages (additional_tools skipped, no empty system msg), got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].(map[string]any)["role"] != "system" || msgs[0].(map[string]any)["content"] != "System rules" {
		t.Fatalf("unexpected first message: %+v", msgs[0])
	}
	if _, hasTC := chatReq["tool_choice"]; hasTC {
		t.Fatalf("expected stripped web_search tool_choice omitted, got %+v", chatReq["tool_choice"])
	}
	tools := chatReq["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("expected 1 function tool, got %+v", tools)
	}

	onlyHostedReq := map[string]any{
		"model":       "m",
		"input":       "hi",
		"tools":       []any{map[string]any{"type": "web_search"}},
		"tool_choice": "required",
	}
	chatReq2, _, _, err := translateResponsesToChat(onlyHostedReq, "served-m", nil)
	if err != nil {
		t.Fatalf("translateResponsesToChat hosted-only: %v", err)
	}
	if _, hasTools := chatReq2["tools"]; hasTools {
		t.Fatalf("expected no tools in bridged hosted-only request, got %+v", chatReq2["tools"])
	}
	if _, hasTC := chatReq2["tool_choice"]; hasTC {
		t.Fatalf("expected dangling tool_choice omitted in bridged hosted-only request, got %+v", chatReq2["tool_choice"])
	}
}

func TestResponsesGatewayBridgeSanitizesCachesOnly2xxAndInvalidatesOrigin(t *testing.T) {
	var seenReq map[string]any
	var mode atomic.Int32
	var responsesHits atomic.Int32
	var chatHits atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			responsesHits.Add(1)
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &seenReq)
			switch mode.Load() {
			case 0:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"message":"bad request"}}`)
			case 1:
				http.NotFound(w, r)
			case 2:
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"resp_ok","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
			}
		case "/v1/chat/completions":
			chatHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"chat_ok","choices":[{"index":0,"message":{"role":"assistant","content":"bridged ok"},"finish_reason":"stop"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	bridge := NewResponsesGatewayBridge(upstream.Client().Transport)
	origin, err := normalizeUpstreamOrigin(upstream.URL)
	if err != nil {
		t.Fatalf("normalizeUpstreamOrigin: %v", err)
	}

	reqBody := []byte(`{
		"model":"current",
		"tools":[
			{"type":"function","name":"exec_command","parameters":{"type":"object"}},
			{"type":"web_search"},
			{"type":"tool_search"},
			{"type":"namespace","name":"mcp__codex_apps__vercel","tools":[]}
		],
		"tool_choice":{"type":"web_search"},
		"input":[
			{"type":"additional_tools","role":"developer","tools":[]},
			{"type":"message","role":"user","content":"hello"}
		]
	}`)

	rec1 := httptest.NewRecorder()
	bridge.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)), upstream.URL+"/v1", "qwen", reqBody, nil)
	if rec1.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 forwarded, got %d", rec1.Code)
	}
	if got := bridge.getSupport(origin); got != 0 {
		t.Fatalf("expected 400 NOT to cache support[origin]=1, got %d", got)
	}
	if tools, _ := seenReq["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["name"] != "exec_command" {
		t.Fatalf("expected native upstream request tools sanitized, got %+v", seenReq["tools"])
	}
	if _, hasTC := seenReq["tool_choice"]; hasTC {
		t.Fatalf("expected stripped tool_choice omitted upstream, got %+v", seenReq["tool_choice"])
	}
	if input, _ := seenReq["input"].([]any); len(input) != 1 {
		t.Fatalf("expected additional_tools stripped from upstream input, got %+v", seenReq["input"])
	}

	mode.Store(1)
	rec2 := httptest.NewRecorder()
	bridge.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)), upstream.URL+"/v1", "qwen", reqBody, nil)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "bridged ok") {
		t.Fatalf("expected fallback to chat completions on 404, got code=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if got := bridge.getSupport(origin); got != -1 || chatHits.Load() != 1 {
		t.Fatalf("expected cached -1 and 1 chat hit, got support=%d chatHits=%d", got, chatHits.Load())
	}

	mode.Store(2)
	bridge.InvalidateOrigin(upstream.URL + "/v1")
	if got := bridge.getSupport(origin); got != 0 {
		t.Fatalf("expected InvalidateOrigin to clear support entry, got %d", got)
	}

	rec3 := httptest.NewRecorder()
	bridge.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody)), upstream.URL+"/v1", "qwen", reqBody, nil)
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Body.String(), "resp_ok") {
		t.Fatalf("expected native /v1/responses after invalidation, got code=%d body=%s", rec3.Code, rec3.Body.String())
	}
	if got := bridge.getSupport(origin); got != 1 || responsesHits.Load() != 3 || chatHits.Load() != 1 {
		t.Fatalf("expected support=1 after 200 OK, got support=%d respHits=%d chatHits=%d", got, responsesHits.Load(), chatHits.Load())
	}
}

func TestServerHandleResponsesSanitizesAndCachesOnly2xx(t *testing.T) {
	var mode atomic.Int32
	var seenReq map[string]any

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &seenReq)
			switch mode.Load() {
			case 0:
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"message":"invalid param"}}`)
			case 1:
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":"resp_srv_ok","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL: upstream.URL,
		ServedModel:     "local-qwen",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Close(context.Background())

	body := `{
		"model":"alias",
		"tools":[{"type":"function","name":"exec_command"},{"type":"web_search_preview_2025_03_11"},{"type":"namespace","name":"mcp__codex_apps__linear"}],
		"tool_choice":{"type":"web_search_preview_2025_03_11"},
		"input":[{"type":"additional_tools","role":"developer","tools":[]},{"type":"message","role":"user","content":"ping"}]
	}`

	resp1 := postResponsesJSON(t, srv, body)
	_, _ = io.ReadAll(resp1.Body)
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp1.StatusCode)
	}
	if got := srv.responsesSupport.Load(); got != 0 {
		t.Fatalf("expected Server.responsesSupport to remain 0 on 400, got %d", got)
	}
	if tools, _ := seenReq["tools"].([]any); len(tools) != 1 || tools[0].(map[string]any)["name"] != "exec_command" {
		t.Fatalf("expected Server.handleResponses to sanitize tools, got %+v", seenReq["tools"])
	}
	if _, hasTC := seenReq["tool_choice"]; hasTC {
		t.Fatalf("expected Server.handleResponses to strip dangling tool_choice, got %+v", seenReq["tool_choice"])
	}
	if input, _ := seenReq["input"].([]any); len(input) != 1 {
		t.Fatalf("expected Server.handleResponses to strip additional_tools, got %+v", seenReq["input"])
	}

	mode.Store(1)
	resp2 := postResponsesJSON(t, srv, body)
	_, _ = io.ReadAll(resp2.Body)
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp2.StatusCode)
	}
	if got := srv.responsesSupport.Load(); got != 1 {
		t.Fatalf("expected Server.responsesSupport=1 after 200, got %d", got)
	}
}
