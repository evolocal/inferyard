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
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/contracts/stream"
	"inferyard/internal/logging"
)

type ssePropRT func(*http.Request) (*http.Response, error)

func (f ssePropRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func ssePropResp(status int, ct, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{ct}}, Body: io.NopCloser(strings.NewReader(body))}
}

func ssePropServer(rt http.RoundTripper, support int32, turnsLogPath string) *Server {
	s := &Server{
		cfg:              Config{UpstreamBaseURL: "http://127.0.0.1:18080", ServedModel: "prop-model", TurnsLogPath: turnsLogPath},
		upstreamOrigin:   "http://127.0.0.1:18080",
		client:           &http.Client{Transport: rt},
		monoOrigin:       time.Now(),
		protocolModeSeen: make(map[ProtocolMode]struct{}),
		responseHistory:  make(map[string][]any),
	}
	s.responsesSupport.Store(support)
	return s
}

func ssePropGateway(rt http.RoundTripper, support int32, body string) (*ResponsesGatewayBridge, *httptest.ResponseRecorder) {
	gw := NewResponsesGatewayBridge(rt)
	gw.setSupport("http://127.0.0.1:18080", support)
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body)), "http://127.0.0.1:18080", "prop-model", []byte(body), nil)
	return gw, rec
}

type ssePropFillReader struct {
	rem int64
	ch  byte
}

func (r *ssePropFillReader) Read(p []byte) (int, error) {
	if r.rem <= 0 {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), r.rem))
	for i := range p[:n] {
		p[i] = r.ch
	}
	r.rem -= int64(n)
	return n, nil
}

type ssePropChunkReader struct {
	data      []byte
	pos, step int
}

func (r *ssePropChunkReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), r.step, len(r.data)-r.pos)], r.data[r.pos:])
	r.pos += n
	return n, nil
}

type ssePropTurnsTracker interface {
	TurnsLogErrorCount() int
	LastTurnsLogError() error
}

func TestPropProxyOversizedNonStreamingReturns502(t *testing.T) {
	prefix := []byte(`{"id":"chat_prop","choices":[{"index":0,"message":{"role":"assistant","content":"`)
	suffix := []byte(`"},"finish_reason":"stop"}]}`)
	respReq := `{"model":"m","input":"hi","stream":false}`

	rapid.Check(t, func(rt *rapid.T) {
		route := rapid.SampledFrom([]string{"server_chat", "server_responses_native", "server_responses_bridged", "gateway_responses_native", "gateway_responses_bridged"}).Draw(rt, "route")
		upstreamStatus := rapid.SampledFrom([]int{200, 400, 500, 503}).Draw(rt, "status")
		oversized := rapid.IntRange(0, 5).Draw(rt, "sizeBucket") == 0
		fillCh := byte('a' + rapid.IntRange(0, 25).Draw(rt, "fillChar"))
		fillLen := int64(rapid.IntRange(0, 512).Draw(rt, "boundedFill"))
		if oversized {
			fillLen = int64(maxResponseBodyBytes) + int64(rapid.IntRange(1, 32768).Draw(rt, "extra")) - int64(len(prefix)+len(suffix))
		}
		transport := ssePropRT(func(*http.Request) (*http.Response, error) {
			rc := io.NopCloser(io.MultiReader(bytes.NewReader(prefix), &ssePropFillReader{rem: fillLen, ch: fillCh}, bytes.NewReader(suffix)))
			return &http.Response{StatusCode: upstreamStatus, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: rc}, nil
		})

		sup := int32(1)
		if strings.HasSuffix(route, "_bridged") {
			sup = -1
		}
		var srv *Server
		rec := httptest.NewRecorder()
		switch {
		case route == "server_chat":
			srv = ssePropServer(transport, 1, "")
			srv.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":false}`)))
		case strings.HasPrefix(route, "server_"):
			srv = ssePropServer(transport, sup, "")
			srv.handleResponses(rec, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(respReq)))
		default:
			_, rec = ssePropGateway(transport, sup, respReq)
		}

		if oversized {
			doc, ok := stream.DecodeJSONObject(rec.Body.Bytes())
			errObj, _ := doc["error"].(map[string]any)
			if rec.Code != 502 || !ok || errObj["code"] != "upstream_response_too_large" {
				rt.Fatalf("route=%s status=%d oversized: code=%d bodyLen=%d errCode=%v", route, upstreamStatus, rec.Code, rec.Body.Len(), errObj["code"])
			}
			if srv != nil {
				if turns := srv.Turns(); len(turns) != 1 || turns[0].HTTPStatus != 502 || turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != "upstream_response_too_large" {
					rt.Fatalf("route=%s bad turn: %+v", route, turns)
				}
			}
			return
		}
		if rec.Code != upstreamStatus {
			rt.Fatalf("route=%s bounded: got %d, want %d", route, rec.Code, upstreamStatus)
		}
		if upstreamStatus == 200 && sup == -1 {
			if doc, ok := stream.DecodeJSONObject(rec.Body.Bytes()); !ok || doc["status"] != "completed" {
				rt.Fatalf("route=%s bounded bridged invalid: %s", route, rec.Body.String())
			}
		} else if wantLen := len(prefix) + int(fillLen) + len(suffix); rec.Body.Len() != wantLen {
			rt.Fatalf("route=%s bounded len=%d, want %d", route, rec.Body.Len(), wantLen)
		}
	})
}

func TestPropProxyPassthroughSSEAbortsOnMidChunkTCPDrop(t *testing.T) {
	var mu sync.Mutex
	var chunks []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		cur := append([]string(nil), chunks...)
		mu.Unlock()
		if hj, ok := w.(http.Hijacker); ok {
			if conn, rw, err := hj.Hijack(); err == nil {
				_, _ = io.WriteString(rw, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
				for _, ch := range cur {
					_, _ = fmt.Fprintf(rw, "%x\r\n%s\r\n", len(ch), ch)
				}
				_, _ = io.WriteString(rw, "3e8\r\n0123456789")
				_ = rw.Flush()
				_ = conn.Close()
			}
		}
	}))
	defer upstream.Close()

	mustStart := func(cfg Config) *Server {
		s, err := Start(context.Background(), cfg)
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.Close(context.Background()) })
		return s
	}
	srvChat := mustStart(Config{UpstreamBaseURL: upstream.URL})
	srvResp := mustStart(Config{UpstreamBaseURL: upstream.URL, UpstreamSupportsResponses: boolPtr(true)})
	bridge := NewResponsesGatewayBridge(nil)
	gwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bridge.ServeHTTP(w, r, upstream.URL, "prop-model", raw, nil)
	}))
	defer gwSrv.Close()

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	rapid.Check(t, func(rt *rapid.T) {
		route := rapid.SampledFrom([]string{"server_chat", "server_responses_native", "gateway_responses_native"}).Draw(rt, "route")
		curChunks := make([]string, rapid.IntRange(1, 3).Draw(rt, "nChunks"))
		for i := range curChunks {
			txt := rapid.StringMatching(`[a-zA-Z0-9 _-]{1,20}`).Draw(rt, fmt.Sprintf("d_%d", i))
			if route == "server_chat" {
				curChunks[i] = fmt.Sprintf("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\n", txt)
			} else {
				curChunks[i] = fmt.Sprintf("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", txt)
			}
		}
		mu.Lock()
		chunks = curChunks
		mu.Unlock()

		var srv *Server
		prevTurns, targetURL, reqBody := 0, gwSrv.URL+"/v1/responses", `{"model":"m","input":"hi","stream":true}`
		if route == "server_chat" {
			srv, prevTurns, targetURL, reqBody = srvChat, len(srvChat.Turns()), srvChat.BaseURL()+"/chat/completions", `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true}`
		} else if route == "server_responses_native" {
			srv, prevTurns, targetURL = srvResp, len(srvResp.Turns()), srvResp.BaseURL()+"/responses"
		}
		req, _ := http.NewRequest(http.MethodPost, targetURL, strings.NewReader(reqBody))
		req.Header.Set("Content-Type", "application/json")
		if srv != nil {
			req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			rt.Fatalf("route=%s Do: %v", route, doErr)
		}
		_, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr == nil {
			rt.Fatalf("route=%s mid-chunk TCP drop yielded clean EOF", route)
		}
		if srv != nil {
			if turns := srv.Turns(); len(turns) != prevTurns+1 || turns[len(turns)-1].ErrorCategory == nil || *turns[len(turns)-1].ErrorCategory != "stream_error" {
				rt.Fatalf("route=%s unexpected turn: %+v", route, turns)
			}
		}
	})
}

func TestPropResponsesSSEBridgeDedupTruncatedAndCorruptFrames(t *testing.T) {
	terms := map[string]string{
		"done_only":     "data: [DONE]\n\n",
		"finish_stop":   "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n",
		"finish_length": "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"length\"}]}\n\n",
	}
	rapid.Check(t, func(rt *rapid.T) {
		var rawErr any
		var origMap map[string]any
		switch rapid.IntRange(0, 2).Draw(rt, "rawErrKind") {
		case 0:
			origMap = make(map[string]any)
			for _, k := range []string{"message", "type", "code"} {
				if rapid.Bool().Draw(rt, "has_"+k) {
					origMap[k] = rapid.SampledFrom([]any{nil, "", rapid.StringMatching(`[a-z_]{3,10}`).Draw(rt, "v_"+k)}).Draw(rt, "e_"+k)
				}
			}
			rawErr = origMap
		case 1:
			rawErr = rapid.SampledFrom([]string{"", "   ", "engine_oom"}).Draw(rt, "errStr")
		default:
			rawErr = rapid.IntRange(1, 999).Draw(rt, "errInt")
		}
		origLen, norm := len(origMap), normalizeBridgeError(rawErr)
		for _, k := range []string{"message", "type", "code"} {
			if v, _ := norm[k].(string); strings.TrimSpace(v) == "" {
				rt.Fatalf("normalizeBridgeError(%#v) empty %s: %#v", rawErr, k, norm)
			}
		}
		if origMap != nil && len(origMap) != origLen {
			rt.Fatalf("normalizeBridgeError mutated input map")
		}

		var sseBuf, wantReason, wantContent strings.Builder
		for i := 0; i < rapid.IntRange(1, 5).Draw(rt, "nReason"); i++ {
			s1, s2 := rapid.StringMatching(`[a-zA-Z0-9 _-]{1,10}`).Draw(rt, fmt.Sprintf("r1_%d", i)), rapid.StringMatching(`[a-zA-Z0-9 _-]{1,10}`).Draw(rt, fmt.Sprintf("r2_%d", i))
			deltas := []map[string]any{
				{"reasoning_content": s1, "reasoning": s1}, {"reasoning_content": s1, "reasoning": s2},
				{"reasoning_content": s1}, {"reasoning": s1}, {"reasoning_content": "", "reasoning": s2},
			}
			mode := rapid.IntRange(0, len(deltas)-1).Draw(rt, fmt.Sprintf("rm_%d", i))
			wantReason.WriteString([]string{s1, s1, s1, s1, s2}[mode])
			line, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": deltas[mode]}}})
			sseBuf.WriteString("data: " + string(line) + "\n\n")
		}
		for i := 0; i < rapid.IntRange(0, 3).Draw(rt, "nContent"); i++ {
			c := rapid.StringMatching(`[a-zA-Z0-9 ._-]{1,10}`).Draw(rt, fmt.Sprintf("c_%d", i))
			wantContent.WriteString(c)
			line, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": c}}}})
			sseBuf.WriteString("data: " + string(line) + "\n\n")
		}
		termMode := rapid.SampledFrom([]string{"done_only", "finish_stop", "finish_length"}).Draw(rt, "term")
		sseBuf.WriteString(terms[termMode])

		rec := httptest.NewRecorder()
		gotContent, _, bErr := bridgeChatStreamToResponsesSSE(
			rec, &ssePropChunkReader{data: []byte(sseBuf.String()), step: rapid.IntRange(1, 64).Draw(rt, "step")},
			"resp_ok", "prop-model", 1700000000, newTurnObserver(0, true), func() int64 { return 1000 },
		)
		if bErr != nil || gotContent != wantContent.String() {
			rt.Fatalf("legit (%s) err=%v content=%q want=%q", termMode, bErr, gotContent, wantContent.String())
		}
		evs, byType := parseResponsesSSEStream(rec.Body.Bytes())
		var gotReason strings.Builder
		for i, ev := range evs {
			obj, ok := stream.DecodeJSONObject([]byte(ev.Data))
			if seq, sOK := stream.AsNonNegInt(obj["sequence_number"]); !ok || !sOK || int(seq) != i {
				rt.Fatalf("event %d bad JSON or seq: %q", i, ev.Data)
			}
			if obj["type"] == "response.reasoning_summary_text.delta" {
				d, _ := obj["delta"].(string)
				gotReason.WriteString(d)
			}
		}
		if gotReason.String() != wantReason.String() || byType["response.reasoning_summary_text.done"]["text"] != wantReason.String() || byType["response.failed"] != nil {
			rt.Fatalf("reasoning=%q done=%v want=%q failed=%v", gotReason.String(), byType["response.reasoning_summary_text.done"], wantReason.String(), byType["response.failed"])
		}
		if (termMode == "finish_length" && byType["response.incomplete"] == nil) || (termMode != "finish_length" && byType["response.completed"] == nil) {
			rt.Fatalf("termMode=%s missing expected terminal event", termMode)
		}

		failKind := rapid.SampledFrom([]string{"truncated", "empty", "html", "corrupt_json_before_done", "upstream_error"}).Draw(rt, "failKind")
		failCT, failBody := "text/event-stream; charset=utf-8", map[string]string{
			"truncated":      "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cut\"}}]}\n\n",
			"html":           "<html><body>502</body></html>",
			"upstream_error": "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"error\":{\"message\":\"oom\"}}\n\ndata: [DONE]\n\n",
		}[failKind]
		if failKind == "html" {
			failCT = "text/html"
		} else if failKind == "corrupt_json_before_done" {
			bad := rapid.SampledFrom([]string{`{"choices":[`, `not-json`, `[1,2]`, `null`, `{"a":1} extra`}).Draw(rt, "bad")
			failBody = "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: " + bad + "\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
		}

		recFail := httptest.NewRecorder()
		_, _, failErr := bridgeChatStreamToResponsesSSE(recFail, strings.NewReader(failBody), "resp_fail", "prop-model", 1700000000, newTurnObserver(0, true), func() int64 { return 1000 })
		_, failByType := parseResponsesSSEStream(recFail.Body.Bytes())
		if failErr == nil || failByType["response.completed"] != nil || failByType["response.failed"] == nil {
			rt.Fatalf("failKind=%s err=%v body=%s", failKind, failErr, recFail.Body.String())
		}
		if (failKind == "truncated" || failKind == "empty" || failKind == "html") && !errors.Is(failErr, io.ErrUnexpectedEOF) {
			rt.Fatalf("failKind=%s err=%v, want ErrUnexpectedEOF", failKind, failErr)
		}
		gw, gwRec := ssePropGateway(ssePropRT(func(*http.Request) (*http.Response, error) { return ssePropResp(200, failCT, failBody), nil }), -1, `{"model":"m","input":"hi","stream":true}`)
		if _, gwByType := parseResponsesSSEStream(gwRec.Body.Bytes()); gwByType["response.completed"] != nil || gwByType["response.failed"] == nil || len(gw.responseHistory) != 0 {
			rt.Fatalf("gateway failKind=%s hist=%d body=%s", failKind, len(gw.responseHistory), gwRec.Body.String())
		}
	})
}

func TestPropResponsesNonStreamingBridgeRejectsErrorsAndMalformed200(t *testing.T) {
	reqStr := `{"model":"m","input":"hi","stream":false}`
	staticInvalid := map[string]string{
		"empty_200": "", "missing_choices": `{"id":"c1"}`,
		"empty_choices": `{"id":"c1","choices":[]}`, "missing_message": `{"id":"c1","choices":[{"index":0}]}`,
	}

	rapid.Check(t, func(rt *rapid.T) {
		inTok, outTok := rapid.Int64Range(0, 100000).Draw(rt, "inTok"), rapid.Int64Range(0, 100000).Draw(rt, "outTok")
		if u := buildResponsesUsage(&turnObserver{promptTokens: int64Ptr(inTok), completionTokens: int64Ptr(outTok)}); u["total_tokens"] != inTok+outTok {
			rt.Fatalf("total_tokens=%v, want %d", u["total_tokens"], inTok+outTok)
		}
		kind := rapid.SampledFrom([]string{
			"error_obj", "error_str", "truncated_json", "html_200", "empty_200",
			"missing_choices", "empty_choices", "bad_choice", "missing_message", "valid",
		}).Draw(rt, "kind")
		ct, body, wantCat := "application/json", staticInvalid[kind], "invalid_upstream_response"
		switch kind {
		case "error_obj":
			raw, _ := json.Marshal(map[string]any{"error": map[string]any{"message": rapid.StringMatching(`[a-zA-Z0-9 _-]{3,20}`).Draw(rt, "m"), "type": "server_error"}})
			body, wantCat = string(raw), "upstream_error"
		case "error_str":
			raw, _ := json.Marshal(map[string]any{"error": rapid.StringMatching(`[a-zA-Z0-9 _-]{3,20}`).Draw(rt, "m")})
			body, wantCat = string(raw), "upstream_error"
		case "truncated_json":
			full := `{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"hello world"}}]}`
			body = full[:rapid.IntRange(1, len(full)-1).Draw(rt, "cut")]
		case "html_200":
			ct, body = "text/html", "<html><body>502</body></html>"
		case "bad_choice":
			body = `{"id":"c1","choices":[` + rapid.SampledFrom([]string{"123", `"str"`, "null", "[]"}).Draw(rt, "bc") + `]}`
		case "valid":
			raw, _ := json.Marshal(map[string]any{"id": "c_ok", "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": rapid.StringMatching(`[a-zA-Z0-9 _-]{0,20}`).Draw(rt, "txt")}, "finish_reason": "stop"}}})
			body, wantCat = string(raw), ""
		}

		transport := ssePropRT(func(*http.Request) (*http.Response, error) { return ssePropResp(200, ct, body), nil })
		srv := ssePropServer(transport, -1, "")
		srvRec := httptest.NewRecorder()
		srv.handleResponses(srvRec, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(reqStr)))
		gw, gwRec := ssePropGateway(transport, -1, reqStr)

		if kind == "valid" {
			if srvRec.Code != 200 || gwRec.Code != 200 || len(srv.responseHistory) != 1 || len(gw.responseHistory) != 1 || srv.Turns()[0].ErrorCategory != nil {
				rt.Fatalf("valid failed: srv=%d gw=%d hist=(%d,%d)", srvRec.Code, gwRec.Code, len(srv.responseHistory), len(gw.responseHistory))
			}
			return
		}
		if srvRec.Code != 502 || gwRec.Code != 502 {
			rt.Fatalf("kind=%s status srv=%d gw=%d, want 502", kind, srvRec.Code, gwRec.Code)
		}
		for _, raw := range [][]byte{srvRec.Body.Bytes(), gwRec.Body.Bytes()} {
			doc, ok := stream.DecodeJSONObject(raw)
			if _, hasErr := doc["error"].(map[string]any); !ok || doc["status"] == "completed" || !hasErr {
				rt.Fatalf("kind=%s bad error body: %s", kind, string(raw))
			}
		}
		turns := srv.Turns()
		if len(turns) != 1 || turns[0].HTTPStatus != 502 || turns[0].ErrorCategory == nil || *turns[0].ErrorCategory != wantCat || turns[0].FinishReason == nil || *turns[0].FinishReason != "failed" || len(srv.responseHistory) != 0 || len(gw.responseHistory) != 0 {
			rt.Fatalf("kind=%s bad turn/history: turns=%+v hist=(%d,%d)", kind, turns, len(srv.responseHistory), len(gw.responseHistory))
		}
	})
	if u, o := buildResponsesUsage(nil), buildResponsesObject("resp_nil", "m", 1700000000, nil, nil); u["total_tokens"] != int64(0) || o["status"] != "completed" {
		t.Fatalf("nil obs usage=%#v obj=%#v", u, o)
	}
}

func TestPropServerTurnsLogErrorTracking(t *testing.T) {
	prevLogger := logging.Default()
	var logBuf bytes.Buffer
	testLogger, closer, err := logging.New(logging.Config{Level: slog.LevelWarn, Format: logging.FormatJSON, Writer: &logBuf})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	logging.SetDefault(testLogger)
	t.Cleanup(func() { logging.SetDefault(prevLogger); _ = closer.Close() })

	baseDir := t.TempDir()
	blocker := filepath.Join(baseDir, "regular-file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	okRT := ssePropRT(func(*http.Request) (*http.Response, error) {
		return ssePropResp(200, "application/json", `{"id":"ok","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}]}`), nil
	})

	seq := 0
	rapid.Check(t, func(rt *rapid.T) {
		seq++
		pathKind := rapid.SampledFrom([]string{"dir_path", "under_regular_file", "valid_file", "empty_path"}).Draw(rt, "pathKind")
		nTurns := rapid.IntRange(1, 5).Draw(rt, "nTurns")
		logPath := map[string]string{
			"dir_path":           baseDir,
			"under_regular_file": filepath.Join(blocker, "nested", "turns.jsonl"),
			"valid_file":         filepath.Join(baseDir, fmt.Sprintf("ok_%d.jsonl", seq)),
		}[pathKind]

		logBuf.Reset()
		srv := ssePropServer(okRT, 1, logPath)
		for i := 0; i < nTurns; i++ {
			rec := httptest.NewRecorder()
			srv.handleChatCompletions(rec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":false}`)))
			if rec.Code != 200 {
				rt.Fatalf("pathKind=%s status=%d", pathKind, rec.Code)
			}
		}
		if len(srv.Turns()) != nTurns {
			rt.Fatalf("turns=%d want=%d", len(srv.Turns()), nTurns)
		}
		if pathKind == "dir_path" || pathKind == "under_regular_file" {
			if got := strings.Count(logBuf.String(), `"msg":"turns_log_append_failed"`); got != nTurns {
				rt.Fatalf("pathKind=%s logged=%d want=%d", pathKind, got, nTurns)
			}
			if tracker, ok := any(srv).(ssePropTurnsTracker); !ok || tracker.TurnsLogErrorCount() != nTurns || tracker.LastTurnsLogError() == nil {
				rt.Fatalf("pathKind=%s tracker ok=%v", pathKind, ok)
			}
			return
		}
		if tracker, ok := any(srv).(ssePropTurnsTracker); !ok || tracker.TurnsLogErrorCount() != 0 || tracker.LastTurnsLogError() != nil {
			rt.Fatalf("%s tracker ok=%v", pathKind, ok)
		}
		if pathKind == "valid_file" {
			if raw, readErr := os.ReadFile(logPath); readErr != nil || len(strings.Split(strings.TrimSpace(string(raw)), "\n")) != nTurns {
				rt.Fatalf("valid_file readErr=%v want %d lines", readErr, nTurns)
			}
		} else if logBuf.Len() != 0 {
			rt.Fatalf("empty_path unexpected log: %q", logBuf.String())
		}
	})
	if tr, ok := any((*Server)(nil)).(ssePropTurnsTracker); !ok || tr.TurnsLogErrorCount() != 0 || tr.LastTurnsLogError() != nil {
		t.Fatalf("nil *Server tracker invalid: ok=%v", ok)
	}
}
