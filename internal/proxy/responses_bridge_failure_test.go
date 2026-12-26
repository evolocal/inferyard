package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func postResponsesJSON(t *testing.T, srv *Server, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.BaseURL()+"/responses", strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST /responses: %v", err)
	}
	return resp
}

func TestResponsesSSEBridgeTruncatedEOFAndLegitimateTerminals(t *testing.T) {
	truncatedCases := []struct {
		name        string
		contentType string
		body        string
	}{
		{
			name:        "partial_delta_eof_without_done_or_finish_reason",
			contentType: "text/event-stream; charset=utf-8",
			body:        "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial cut-off\"}}]}\n\n",
		},
		{
			name:        "empty_sse_200",
			contentType: "text/event-stream; charset=utf-8",
			body:        "",
		},
		{
			name:        "html_error_page_on_stream_request",
			contentType: "text/html",
			body:        "<html><body>502 Bad Gateway</body></html>",
		},
	}

	for _, tc := range truncatedCases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()

			srv, err := Start(context.Background(), Config{
				UpstreamBaseURL:           upstream.URL,
				ServedModel:               "demo",
				UpstreamSupportsResponses: boolPtr(false),
			})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer srv.Close(context.Background())

			resp := postResponsesJSON(t, srv, `{"model":"demo","input":"hello","stream":true}`)
			raw, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}

			_, byType := parseResponsesSSEStream(raw)
			if _, hasCompleted := byType["response.completed"]; hasCompleted {
				t.Fatalf("must not emit response.completed on truncated stream:\n%s", string(raw))
			}
			failedEv, ok := byType["response.failed"]
			if !ok {
				t.Fatalf("expected response.failed on truncated stream:\n%s", string(raw))
			}
			respObj, _ := failedEv["response"].(map[string]any)
			errObj, _ := respObj["error"].(map[string]any)
			if respObj["status"] != "failed" || errObj["code"] != "stream_truncated" {
				t.Fatalf("unexpected failed payload: %+v", respObj)
			}

			turns := srv.Turns()
			if len(turns) != 1 {
				t.Fatalf("expected 1 turn, got %d", len(turns))
			}
			if turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != "stream_error" {
				t.Fatalf("expected ErrorCategory=stream_error, got %v", turns[0].ErrorCategory)
			}
			if turns[0].FinishReason == nil || *turns[0].FinishReason != "failed" {
				t.Fatalf("expected FinishReason=failed, got %v", turns[0].FinishReason)
			}

			srv.mu.Lock()
			histLen := len(srv.responseHistory)
			srv.mu.Unlock()
			if histLen != 0 {
				t.Fatalf("expected truncated stream not saved in responseHistory, got %d entries", histLen)
			}

			// Gateway bridge must also emit response.failed and skip responseHistory.
			bridge := NewResponsesGatewayBridge(upstream.Client().Transport)
			reqBody := []byte(`{"model":"demo","input":"hello","stream":true}`)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
			rec := httptest.NewRecorder()
			bridge.ServeHTTP(rec, req, upstream.URL, "demo", reqBody, nil)
			_, gwByType := parseResponsesSSEStream(rec.Body.Bytes())
			if _, hasCompleted := gwByType["response.completed"]; hasCompleted {
				t.Fatalf("gateway bridge emitted response.completed on truncated stream:\n%s", rec.Body.String())
			}
			if _, hasFailed := gwByType["response.failed"]; !hasFailed {
				t.Fatalf("gateway bridge missing response.failed:\n%s", rec.Body.String())
			}
			bridge.mu.Lock()
			gwHistLen := len(bridge.responseHistory)
			bridge.mu.Unlock()
			if gwHistLen != 0 {
				t.Fatalf("expected gateway bridge responseHistory empty, got %d", gwHistLen)
			}
		})
	}

	t.Run("direct_bridge_returns_unexpected_eof", func(t *testing.T) {
		rec := httptest.NewRecorder()
		obs := newTurnObserver(0, true)
		_, _, err := bridgeChatStreamToResponsesSSE(
			rec,
			strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"cut\"}}]}\n\n"),
			"resp_trunc", "demo", 1700000000, obs, func() int64 { return 1000 },
		)
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected wrapped io.ErrUnexpectedEOF, got %v", err)
		}
	})

	t.Run("upstream_error_chunk_does_not_save_history", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"error\":{\"type\":\"server_error\",\"message\":\"oom\"}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer upstream.Close()

		srv, err := Start(context.Background(), Config{
			UpstreamBaseURL:           upstream.URL,
			UpstreamSupportsResponses: boolPtr(false),
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer srv.Close(context.Background())

		resp := postResponsesJSON(t, srv, `{"model":"demo","input":"hello","stream":true}`)
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		srv.mu.Lock()
		histLen := len(srv.responseHistory)
		srv.mu.Unlock()
		if histLen != 0 {
			t.Fatalf("expected errored stream not saved in responseHistory, got %d", histLen)
		}
	})

	t.Run("corrupt_sse_json_frame_before_done_emits_failed_and_skips_history", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/responses" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"broken\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer upstream.Close()

		srv, err := Start(context.Background(), Config{
			UpstreamBaseURL:           upstream.URL,
			UpstreamSupportsResponses: boolPtr(false),
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer srv.Close(context.Background())

		resp := postResponsesJSON(t, srv, `{"model":"demo","input":"hello","stream":true}`)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		_, byType := parseResponsesSSEStream(raw)
		if _, hasCompleted := byType["response.completed"]; hasCompleted {
			t.Fatalf("corrupt SSE frame before [DONE] emitted response.completed:\n%s", string(raw))
		}
		if _, hasFailed := byType["response.failed"]; !hasFailed {
			t.Fatalf("corrupt SSE frame before [DONE] missing response.failed:\n%s", string(raw))
		}
		turns := srv.Turns()
		if len(turns) != 1 || turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != "stream_error" {
			t.Fatalf("expected stream_error turn category, got %+v", turns)
		}
		srv.mu.Lock()
		histLen := len(srv.responseHistory)
		srv.mu.Unlock()
		if histLen != 0 {
			t.Fatalf("expected corrupt SSE stream not saved in responseHistory, got %d", histLen)
		}

		bridge := NewResponsesGatewayBridge(upstream.Client().Transport)
		reqBody := []byte(`{"model":"demo","input":"hello","stream":true}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
		rec := httptest.NewRecorder()
		bridge.ServeHTTP(rec, req, upstream.URL, "demo", reqBody, nil)
		_, gwByType := parseResponsesSSEStream(rec.Body.Bytes())
		if _, hasCompleted := gwByType["response.completed"]; hasCompleted {
			t.Fatalf("gateway bridge emitted response.completed on corrupt SSE frame:\n%s", rec.Body.String())
		}
		if _, hasFailed := gwByType["response.failed"]; !hasFailed {
			t.Fatalf("gateway bridge missing response.failed on corrupt SSE frame:\n%s", rec.Body.String())
		}
		bridge.mu.Lock()
		gwHistLen := len(bridge.responseHistory)
		bridge.mu.Unlock()
		if gwHistLen != 0 {
			t.Fatalf("expected gateway bridge responseHistory empty on corrupt frame, got %d", gwHistLen)
		}
	})

	legitCases := []struct {
		name string
		sse  string
	}{
		{
			name: "finish_reason_without_done",
			sse:  "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"complete\"},\"finish_reason\":\"stop\"}]}\n\n",
		},
		{
			name: "done_without_finish_reason",
			sse:  "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"complete\"},\"finish_reason\":null}]}\n\ndata: [DONE]\n\n",
		},
		{
			name: "usage_only_chunk_before_done",
			sse:  "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"complete\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n",
		},
	}

	for _, tc := range legitCases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.sse)
			}))
			defer upstream.Close()

			srv, err := Start(context.Background(), Config{
				UpstreamBaseURL:           upstream.URL,
				UpstreamSupportsResponses: boolPtr(false),
			})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer srv.Close(context.Background())

			resp := postResponsesJSON(t, srv, `{"model":"demo","input":"hello","stream":true}`)
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()

			_, byType := parseResponsesSSEStream(raw)
			if _, ok := byType["response.completed"]; !ok {
				t.Fatalf("expected response.completed for %s:\n%s", tc.name, string(raw))
			}
			turns := srv.Turns()
			if len(turns) != 1 || turns[0].ErrorCategory != nil {
				t.Fatalf("expected clean turn without ErrorCategory, got %+v", turns)
			}
			srv.mu.Lock()
			histLen := len(srv.responseHistory)
			srv.mu.Unlock()
			if histLen != 1 {
				t.Fatalf("expected legitimate stream saved to responseHistory, got %d", histLen)
			}
		})
	}
}

func TestResponsesNonStreamingBridgeRejectsErrorsAndMalformed200(t *testing.T) {
	failCases := []struct {
		name        string
		contentType string
		body        string
		wantCat     string
		wantMsgSub  string
	}{
		{
			name:        "in_band_json_error",
			contentType: "application/json",
			body:        `{"error":{"message":"CUDA out of memory","type":"server_error"}}`,
			wantCat:     "upstream_error",
			wantMsgSub:  "CUDA out of memory",
		},
		{
			name:        "in_band_string_error",
			contentType: "application/json",
			body:        `{"error":"engine overloaded"}`,
			wantCat:     "upstream_error",
			wantMsgSub:  "engine overloaded",
		},
		{
			name:        "truncated_json",
			contentType: "application/json",
			body:        `{"id":"chat-1","choices":[{"index":0,"message":{"content":"hel`,
			wantCat:     "invalid_upstream_response",
			wantMsgSub:  "invalid chat completion JSON",
		},
		{
			name:        "html_error_page",
			contentType: "text/html",
			body:        `<html><body>502 Bad Gateway</body></html>`,
			wantCat:     "invalid_upstream_response",
			wantMsgSub:  "invalid chat completion JSON",
		},
		{
			name:        "empty_200_body",
			contentType: "application/json",
			body:        ``,
			wantCat:     "invalid_upstream_response",
			wantMsgSub:  "invalid chat completion JSON",
		},
		{
			name:        "empty_choices",
			contentType: "application/json",
			body:        `{"id":"chat-1","choices":[]}`,
			wantCat:     "invalid_upstream_response",
			wantMsgSub:  "missing choices",
		},
		{
			name:        "missing_message",
			contentType: "application/json",
			body:        `{"id":"chat-1","choices":[{"index":0}]}`,
			wantCat:     "invalid_upstream_response",
			wantMsgSub:  "missing assistant message",
		},
	}

	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer upstream.Close()

			srv, err := Start(context.Background(), Config{
				UpstreamBaseURL:           upstream.URL,
				UpstreamSupportsResponses: boolPtr(false),
			})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer srv.Close(context.Background())

			resp := postResponsesJSON(t, srv, `{"model":"demo","input":"hello","stream":false}`)
			raw, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil {
				t.Fatalf("ReadAll: %v", err)
			}
			if resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("expected HTTP 502, got %d body=%s", resp.StatusCode, string(raw))
			}

			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("unmarshal proxy error: %v raw=%q", err, string(raw))
			}
			if decoded["status"] == "completed" {
				t.Fatalf("must not return status=completed: %+v", decoded)
			}
			errObj, _ := decoded["error"].(map[string]any)
			msg, _ := errObj["message"].(string)
			if !strings.Contains(msg, tc.wantMsgSub) {
				t.Fatalf("expected error message containing %q, got %+v", tc.wantMsgSub, errObj)
			}

			turns := srv.Turns()
			if len(turns) != 1 {
				t.Fatalf("expected 1 turn, got %d", len(turns))
			}
			if turns[0].HTTPStatus != http.StatusBadGateway {
				t.Fatalf("expected TurnRecord.HTTPStatus=502, got %d", turns[0].HTTPStatus)
			}
			if turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != tc.wantCat {
				t.Fatalf("expected ErrorCategory=%q, got %v", tc.wantCat, turns[0].ErrorCategory)
			}
			if turns[0].FinishReason == nil || *turns[0].FinishReason != "failed" {
				t.Fatalf("expected FinishReason=failed, got %v", turns[0].FinishReason)
			}

			srv.mu.Lock()
			histLen := len(srv.responseHistory)
			srv.mu.Unlock()
			if histLen != 0 {
				t.Fatalf("expected failed non-streaming response not saved to responseHistory, got %d", histLen)
			}

			// Gateway bridge must also return HTTP 502 with error JSON and skip responseHistory.
			bridge := NewResponsesGatewayBridge(upstream.Client().Transport)
			reqBody := []byte(`{"model":"demo","input":"hello","stream":false}`)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(reqBody))
			rec := httptest.NewRecorder()
			bridge.ServeHTTP(rec, req, upstream.URL, "demo", reqBody, nil)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("gateway bridge expected 502, got %d body=%s", rec.Code, rec.Body.String())
			}
			var gwDecoded map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &gwDecoded); err != nil {
				t.Fatalf("unmarshal gateway error: %v", err)
			}
			gwErrObj, _ := gwDecoded["error"].(map[string]any)
			gwMsg, _ := gwErrObj["message"].(string)
			if !strings.Contains(gwMsg, tc.wantMsgSub) {
				t.Fatalf("gateway bridge error message=%q want substring %q", gwMsg, tc.wantMsgSub)
			}
			bridge.mu.Lock()
			gwHistLen := len(bridge.responseHistory)
			bridge.mu.Unlock()
			if gwHistLen != 0 {
				t.Fatalf("expected gateway bridge responseHistory empty, got %d", gwHistLen)
			}
		})
	}

	t.Run("valid_empty_content_completion_still_succeeds", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`)
		}))
		defer upstream.Close()

		srv, err := Start(context.Background(), Config{
			UpstreamBaseURL:           upstream.URL,
			UpstreamSupportsResponses: boolPtr(false),
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer srv.Close(context.Background())

		resp := postResponsesJSON(t, srv, `{"model":"demo","input":"hello","stream":false}`)
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var decoded map[string]any
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.StatusCode != http.StatusOK || decoded["status"] != "completed" {
			t.Fatalf("expected valid empty completion 200 completed, got status=%d body=%s", resp.StatusCode, string(raw))
		}
		turns := srv.Turns()
		if len(turns) != 1 || turns[0].ErrorCategory != nil {
			t.Fatalf("expected clean turn, got %+v", turns)
		}
	})
}
