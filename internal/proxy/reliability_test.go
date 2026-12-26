package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/logging"
)

type errBodyReader struct {
	data []byte
	err  error
	read bool
}

func (r *errBodyReader) Read(p []byte) (int, error) {
	if r.read {
		return 0, r.err
	}
	r.read = true
	n := copy(p, r.data)
	return n, r.err
}

func (r *errBodyReader) Close() error { return nil }

func newMidChunkAbortUpstream(t *testing.T, chunk1 string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("Hijacker unsupported")
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		// Send valid HTTP 200 chunked SSE header + chunk1, then declare a 1000-byte chunk
		// and close TCP after 10 bytes so the proxy observes io.ErrUnexpectedEOF.
		_, _ = fmt.Fprintf(
			rw,
			"HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n3e8\r\n0123456789",
			len(chunk1), chunk1,
		)
		_ = rw.Flush()
		_ = conn.Close()
	}))
}

func TestPassthroughSSEAbortsDownstreamOnUpstreamMidChunkAbort(t *testing.T) {
	t.Run("gateway_bridge_native_responses", func(t *testing.T) {
		upstream := newMidChunkAbortUpstream(t, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hel\"}\n\n")
		defer upstream.Close()

		bridge := NewResponsesGatewayBridge(nil)
		gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			bridge.ServeHTTP(w, r, upstream.URL, "test", raw, nil)
		}))
		defer gw.Close()

		resp, err := (&http.Client{Timeout: 5 * time.Second}).Post(
			gw.URL+"/v1/responses",
			"application/json",
			strings.NewReader(`{"model":"test","input":"hi","stream":true}`),
		)
		if err != nil {
			t.Fatalf("Post: %v", err)
		}
		defer resp.Body.Close()
		_, readErr := io.ReadAll(resp.Body)
		if readErr == nil {
			t.Fatal("expected non-nil downstream read error on upstream mid-chunk TCP abort, got clean EOF")
		}
	})

	t.Run("server_native_chat", func(t *testing.T) {
		upstream := newMidChunkAbortUpstream(t, "data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hel\"}}]}\n\n")
		defer upstream.Close()

		srv, err := Start(context.Background(), Config{UpstreamBaseURL: upstream.URL})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer srv.Close(context.Background())

		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"hi"}],"stream":true}`))
		req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		defer resp.Body.Close()

		_, readErr := io.ReadAll(resp.Body)
		if readErr == nil {
			t.Fatal("expected non-nil downstream read error on upstream mid-chunk TCP abort, got clean EOF")
		}
		turns := srv.Turns()
		if len(turns) != 1 {
			t.Fatalf("expected 1 recorded turn before abort, got %d", len(turns))
		}
		if turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != "stream_error" {
			t.Fatalf("expected ErrorCategory=stream_error, got %v", turns[0].ErrorCategory)
		}
	})

	t.Run("server_native_responses", func(t *testing.T) {
		upstream := newMidChunkAbortUpstream(t, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hel\"}\n\n")
		defer upstream.Close()

		srv, err := Start(context.Background(), Config{
			UpstreamBaseURL:           upstream.URL,
			UpstreamSupportsResponses: boolPtr(true),
		})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer srv.Close(context.Background())

		resp := postResponsesJSON(t, srv, `{"model":"test","input":"hi","stream":true}`)
		defer resp.Body.Close()

		_, readErr := io.ReadAll(resp.Body)
		if readErr == nil {
			t.Fatal("expected non-nil downstream read error on native responses mid-chunk abort, got clean EOF")
		}
		turns := srv.Turns()
		if len(turns) != 1 || turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != "stream_error" {
			t.Fatalf("expected 1 turn with ErrorCategory=stream_error, got %+v", turns)
		}
	})

	t.Run("client_cancel_does_not_panic_abort_handler", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       &errBodyReader{data: []byte("data: hi\n\n"), err: context.Canceled},
		}
		rec := httptest.NewRecorder()
		passthroughRawSSE(ctx, rec, resp)

		srv := &Server{monoOrigin: time.Now()}
		resp2 := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       &errBodyReader{data: []byte("data: hi\n\n"), err: context.Canceled},
		}
		abort, err := srv.passthroughSSE(ctx, httptest.NewRecorder(), resp2, func(sseEvent, int64) {})
		if abort {
			t.Fatal("expected abort=false when client context is canceled")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func writeOversizedJSON(w http.ResponseWriter, status int, totalBytes int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	prefix := []byte(`{"id":"big","choices":[{"index":0,"message":{"role":"assistant","content":"`)
	suffix := []byte(`"},"finish_reason":"stop"}]}`)
	_, _ = w.Write(prefix)
	remaining := totalBytes - len(prefix) - len(suffix)
	chunk := bytes.Repeat([]byte("a"), 64*1024)
	for remaining > 0 {
		n := min(remaining, len(chunk))
		if _, err := w.Write(chunk[:n]); err != nil {
			return
		}
		remaining -= n
	}
	_, _ = w.Write(suffix)
}

func TestNonStreamingOversizedResponseReturns502InsteadOfTruncated200(t *testing.T) {
	t.Run("readLimitedBody_boundaries", func(t *testing.T) {
		got, err := readLimitedBody(strings.NewReader("12345"), 5)
		if err != nil || string(got) != "12345" {
			t.Fatalf("exact limit: got=(%q, %v), want (%q, nil)", string(got), err, "12345")
		}
		if _, err := readLimitedBody(strings.NewReader("123456"), 5); !errors.Is(err, errResponseBodyTooLarge) {
			t.Fatalf("limit+1: got %v, want errResponseBodyTooLarge", err)
		}
		boom := errors.New("boom")
		if _, err := readLimitedBody(&errBodyReader{data: []byte("12"), err: boom}, 5); !errors.Is(err, boom) {
			t.Fatalf("read error: got %v, want %v", err, boom)
		}
	})

	const overLimit = maxResponseBodyBytes + 1024

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Test-Status") == "500" {
			writeOversizedJSON(w, http.StatusInternalServerError, overLimit)
			return
		}
		writeOversizedJSON(w, http.StatusOK, overLimit)
	}))
	defer upstream.Close()

	assert502TooLarge := func(t *testing.T, status int, raw []byte) {
		t.Helper()
		if status != http.StatusBadGateway {
			t.Fatalf("expected HTTP 502, got %d (len=%d)", status, len(raw))
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("expected valid JSON error body, got %v (len=%d)", err, len(raw))
		}
		errObj, _ := doc["error"].(map[string]any)
		if errObj["code"] != "upstream_response_too_large" {
			t.Fatalf("expected error.code=upstream_response_too_large, got %+v", errObj)
		}
	}

	t.Run("server_chat_completions", func(t *testing.T) {
		srv, err := Start(context.Background(), Config{UpstreamBaseURL: upstream.URL})
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer srv.Close(context.Background())

		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"big"}],"stream":false}`))
		req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()

		assert502TooLarge(t, resp.StatusCode, raw)
		turns := srv.Turns()
		if len(turns) != 1 || turns[0].HTTPStatus != http.StatusBadGateway || turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != "upstream_response_too_large" {
			t.Fatalf("unexpected turn record: %+v", turns)
		}
	})

	t.Run("server_native_and_bridged_responses_and_error_body", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			support bool
			hdr     string
		}{
			{"native_200", true, ""},
			{"bridged_200", false, ""},
			{"native_500", true, "500"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv, err := Start(context.Background(), Config{
					UpstreamBaseURL:           upstream.URL,
					UpstreamSupportsResponses: boolPtr(tc.support),
				})
				if err != nil {
					t.Fatalf("Start: %v", err)
				}
				defer srv.Close(context.Background())

				req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/responses", strings.NewReader(`{"model":"test","input":"big","stream":false}`))
				req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
				req.Header.Set("Content-Type", "application/json")
				if tc.hdr != "" {
					req.Header.Set("X-Test-Status", tc.hdr)
				}
				resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
				if err != nil {
					t.Fatalf("Do: %v", err)
				}
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()

				assert502TooLarge(t, resp.StatusCode, raw)
				turns := srv.Turns()
				if len(turns) != 1 || turns[0].HTTPStatus != http.StatusBadGateway || turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != "upstream_response_too_large" {
					t.Fatalf("unexpected turn record: %+v", turns)
				}
			})
		}
	})

	t.Run("gateway_bridge_native_and_bridged", func(t *testing.T) {
		for _, bridged := range []bool{false, true} {
			bridge := NewResponsesGatewayBridge(upstream.Client().Transport)
			if bridged {
				origin, err := normalizeUpstreamOrigin(upstream.URL)
				if err != nil {
					t.Fatalf("normalizeUpstreamOrigin: %v", err)
				}
				bridge.setSupport(origin, -1)
			}
			body := []byte(`{"model":"test","input":"big","stream":false}`)
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			bridge.ServeHTTP(rec, req, upstream.URL, "test", body, nil)
			assert502TooLarge(t, rec.Code, rec.Body.Bytes())
		}
	})
}

func TestRecordTurnSurfacesAndLogsTurnsLogErrors(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"ok","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer upstream.Close()

	prevLogger := logging.Default()
	var logBuf bytes.Buffer
	testLogger, closer, err := logging.New(logging.Config{
		Level:  slog.LevelWarn,
		Format: logging.FormatJSON,
		Writer: &logBuf,
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	logging.SetDefault(testLogger)
	t.Cleanup(func() {
		logging.SetDefault(prevLogger)
		_ = closer.Close()
	})

	// Point TurnsLogPath to an existing directory so appendTurnJSONL fails with EISDIR.
	dirAsFile := t.TempDir()
	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL: upstream.URL,
		TurnsLogPath:    dirAsFile,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Close(context.Background())

	client := &http.Client{Timeout: 5 * time.Second}
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodPost, srv.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"hi"}],"stream":false}`))
		req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do #%d: %v", i+1, err)
		}
		_, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected proxy request #%d to still succeed with 200, got %d", i+1, resp.StatusCode)
		}
	}

	if got := len(srv.Turns()); got != 2 {
		t.Fatalf("expected 2 in-memory turns, got %d", got)
	}
	if got := srv.TurnsLogErrorCount(); got != 2 {
		t.Fatalf("expected TurnsLogErrorCount=2, got %d", got)
	}
	if srv.LastTurnsLogError() == nil {
		t.Fatal("expected non-nil LastTurnsLogError")
	}

	logged := logBuf.String()
	if !strings.Contains(logged, `"msg":"turns_log_append_failed"`) || !strings.Contains(logged, `"component":"proxy"`) {
		t.Fatalf("expected structured turns_log_append_failed error log, got:\n%s", logged)
	}

	// Valid path reports zero errors and writes the JSONL file.
	goodPath := filepath.Join(t.TempDir(), "turns.jsonl")
	srvOK, err := Start(context.Background(), Config{
		UpstreamBaseURL: upstream.URL,
		TurnsLogPath:    goodPath,
	})
	if err != nil {
		t.Fatalf("Start valid: %v", err)
	}
	defer srvOK.Close(context.Background())

	req, _ := http.NewRequest(http.MethodPost, srvOK.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"hi"}],"stream":false}`))
	req.Header.Set("Authorization", "Bearer "+srvOK.AuthToken())
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("Do valid: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if srvOK.TurnsLogErrorCount() != 0 || srvOK.LastTurnsLogError() != nil {
		t.Fatalf("expected zero turns log errors on valid path, got count=%d err=%v", srvOK.TurnsLogErrorCount(), srvOK.LastTurnsLogError())
	}
	if info, err := os.Stat(goodPath); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty turns.jsonl, stat=(%v, %v)", info, err)
	}
}

func TestBridgedSSE_DualReasoningDeduplication(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		// Chunk 1: both aliases present -> prefer reasoning_content only.
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"think\",\"reasoning\":\"think\"}}]}\n\n")
		// Chunk 2: reasoning_content empty -> fallback to reasoning.
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"\",\"reasoning\":\"-more\"}}]}\n\n")
		// Chunk 3: reasoning_content absent -> fallback to reasoning.
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning\":\"!\"}}]}\n\n")
		// Chunk 4: content + finish.
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ans\"},\"finish_reason\":\"stop\"}]}\n\n")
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

	resp := postResponsesJSON(t, srv, `{"model":"test","input":"hi","stream":true}`)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	body := string(raw)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200, got %d: %s", resp.StatusCode, body)
	}
	if strings.Contains(body, `"text":"thinkthink"`) {
		t.Fatalf("bridged SSE doubled dual-alias reasoning: %s", body)
	}
	if !strings.Contains(body, `"text":"think-more!"`) {
		t.Fatalf("expected deduplicated reasoning text \"think-more!\" in SSE output, got: %s", body)
	}
	if !strings.Contains(body, `"text":"ans"`) {
		t.Fatalf("expected answer text \"ans\" in SSE output, got: %s", body)
	}
}
