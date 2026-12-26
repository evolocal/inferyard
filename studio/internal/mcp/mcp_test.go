package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/internal/proxy"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func newTestCoreService(t *testing.T) *core.Service { return newTestCoreServiceIn(t, t.TempDir()) }

func newTestCoreServiceIn(t *testing.T, dir string) *core.Service {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	wsDir := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		cancel()
		t.Fatalf("mkdir workspace: %v", err)
	}
	svc, err := core.New(ctx, core.Options{
		SettingsPath:  filepath.Join(dir, "settings.json"),
		HostStatePath: filepath.Join(dir, "host.json"),
	})
	if err != nil {
		cancel()
		t.Fatalf("core.New failed: %v", err)
	}
	wsRaw, _ := json.Marshal(wsDir)
	if _, apiE := svc.UpdateSettings(map[string]json.RawMessage{"workspace_root": wsRaw}); apiE != nil {
		cancel()
		t.Fatalf("configure workspace_root: %+v", apiE)
	}
	t.Cleanup(func() {
		if id := svc.ActiveSweepID(); id != "" {
			_ = svc.CancelSweep(id)
		}
		cancel()
		shutCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = svc.Shutdown(shutCtx)
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !svc.Device().Refreshing && !svc.Registry().Refreshing {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return svc
}

func callTool(t *testing.T, h *Handler, name string, args M) (M, bool) {
	t.Helper()
	rawReq, _ := json.Marshal(M{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": M{"name": name, "arguments": args}})
	rawResp, _, _ := h.HandlePayload(context.Background(), rawReq)
	var env struct {
		Result M         `json:"result"`
		Error  *rpcError `json:"error"`
	}
	if err := json.Unmarshal(rawResp, &env); err != nil || env.Error != nil {
		t.Fatalf("callTool(%s) bad response: err=%v rpcErr=%+v raw=%s", name, err, env.Error, string(rawResp))
	}
	if isErr, _ := env.Result["isError"].(bool); isErr {
		text := env.Result["content"].([]any)[0].(M)["text"].(string)
		var ep M
		_ = json.Unmarshal([]byte(text), &ep)
		return ep, true
	}
	if sc, ok := env.Result["structuredContent"].(M); ok {
		return sc, false
	}
	return env.Result, false
}

func TestToolCatalogSchemasAndBatchLimits(t *testing.T) {
	h := NewOfflineHandler("offline")
	tools := h.Tools()
	if len(tools) != 55 {
		t.Fatalf("expected 55 registered tools, got %d", len(tools))
	}
	seen := make(map[string]ToolMeta, len(tools))
	for _, tm := range tools {
		if tm.Name == "" || tm.Description == "" || tm.InputSchema["type"] != "object" {
			t.Fatalf("invalid tool metadata: %+v", tm)
		}
		if _, dup := seen[tm.Name]; dup {
			t.Fatalf("duplicate tool name %q", tm.Name)
		}
		seen[tm.Name] = tm
	}
	if p := seen["hf_mirror_probe"]; p.Annotations.ReadOnlyHint == nil || !*p.Annotations.ReadOnlyHint || p.Annotations.OpenWorldHint == nil || !*p.Annotations.OpenWorldHint {
		t.Fatalf("hf_mirror_probe bad annotations: %+v", p.Annotations)
	}
	if !strings.Contains(seen["studio_settings_update"].Description, "use_hf_mirror") {
		t.Fatal("studio_settings_update description missing use_hf_mirror")
	}
	if sw := seen["sweep_start"]; !strings.Contains(sw.Description, "(0, 1]") || !strings.Contains(sw.Description, "0.75") {
		t.Fatalf("unexpected sweep_start description: %q", sw.Description)
	}
	if abProps, _ := seen["agent_bench_start"].InputSchema["properties"].(M); abProps != nil {
		rmProp, _ := abProps["reasoning_mode"].(M)
		if enumVals, _ := rmProp["enum"].([]string); len(enumVals) != 1 || enumVals[0] != "off" {
			t.Fatalf("agent_bench_start reasoning_mode enum = %#v, want [off]", rmProp["enum"])
		}
		aidProp, _ := abProps["agent_id"].(M)
		if _, hasEnum := aidProp["enum"]; hasEnum {
			t.Fatalf("agent_bench_start agent_id must not have closed enum, got %#v", aidProp["enum"])
		}
		if aidProp["type"] != "string" {
			t.Fatalf("agent_bench_start agent_id type = %#v, want string", aidProp["type"])
		}
	}
	if !strings.Contains(seen["agent_bench_drivers"].Description, "pi") || !strings.Contains(seen["agent_bench_start"].Description, "external") {
		t.Fatalf("unexpected agent_bench descriptions: drivers=%q start=%q", seen["agent_bench_drivers"].Description, seen["agent_bench_start"].Description)
	}

	// Oversized batch -> -32600; canceled context batch -> cancelled error for IDs, empty for notifications.
	tooMany := make([]M, maxRPCBatchSize+1)
	for i := range tooMany {
		tooMany[i] = M{"jsonrpc": "2.0", "id": i + 1, "method": "ping"}
	}
	rawTooMany, _ := json.Marshal(tooMany)
	if resp, _, _ := h.HandlePayload(context.Background(), rawTooMany); !strings.Contains(string(resp), "-32600") {
		t.Fatalf("expected -32600 for oversized batch, got %s", string(resp))
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	small, _ := json.Marshal([]M{{"jsonrpc": "2.0", "id": 1, "method": "ping"}})
	respCanceled, _, _ := h.HandlePayload(canceled, small)
	var canceledReplies []rpcResponse
	if err := json.Unmarshal(respCanceled, &canceledReplies); err != nil || len(canceledReplies) != 1 || string(canceledReplies[0].ID) != "1" || canceledReplies[0].Error == nil || canceledReplies[0].Error.Code != -32000 {
		t.Fatalf("expected cancelled JSON-RPC error for canceled batch, got err=%v raw=%s", err, string(respCanceled))
	}
	notifBatch, _ := json.Marshal([]M{{"jsonrpc": "2.0", "method": "notifications/initialized"}})
	if resp, _, _ := h.HandlePayload(canceled, notifBatch); len(resp) != 0 {
		t.Fatalf("expected empty response for canceled notification batch, got %s", string(resp))
	}
}

func TestHandlePayloadMidBatchCancelEmitsCancelledErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := NewHandler(&core.Service{})
	var skippedCalls atomic.Int32
	h.index["cancel_now"] = Tool{
		Meta: ToolMeta{Name: "cancel_now"},
		Handler: func(context.Context, *core.Service, json.RawMessage) (any, error) {
			cancel()
			return M{"ok": true}, nil
		},
	}
	h.index["must_not_run"] = Tool{
		Meta: ToolMeta{Name: "must_not_run"},
		Handler: func(context.Context, *core.Service, json.RawMessage) (any, error) {
			skippedCalls.Add(1)
			return M{"ran": true}, nil
		},
	}

	batch := `[
		{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"cancel_now","arguments":{}}},
		{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"must_not_run","arguments":{}}},
		{"jsonrpc":"2.0","method":"notifications/initialized"},
		{"jsonrpc":"2.0","id":"req-3","method":"ping"}
	]`
	reply, _, _ := h.HandlePayload(ctx, []byte(batch))
	if skippedCalls.Load() != 0 {
		t.Fatalf("expected post-cancel tool not to execute, got %d calls", skippedCalls.Load())
	}
	var resps []rpcResponse
	if err := json.Unmarshal(reply, &resps); err != nil {
		t.Fatalf("unmarshal batch reply: %v (%s)", err, string(reply))
	}
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses (id:1 result, id:2 error, id:req-3 error; notification omitted), got %d: %s", len(resps), string(reply))
	}
	if string(resps[0].ID) != "1" || resps[0].Error != nil {
		t.Fatalf("item 0 expected success for id=1, got %+v", resps[0])
	}
	if string(resps[1].ID) != "2" || resps[1].Error == nil || resps[1].Error.Code != -32000 {
		t.Fatalf("item 1 expected -32000 cancelled error for id=2, got %+v", resps[1])
	}
	if string(resps[2].ID) != `"req-3"` || resps[2].Error == nil || resps[2].Error.Code != -32000 {
		t.Fatalf("item 2 expected -32000 cancelled error for id=req-3, got %+v", resps[2])
	}

	// Single pre-canceled request returns single JSON-RPC error object (not array); notification returns nil.
	singleReply, _, _ := h.HandlePayload(ctx, []byte(`{"jsonrpc":"2.0","id":9,"method":"ping"}`))
	var singleResp rpcResponse
	if err := json.Unmarshal(singleReply, &singleResp); err != nil || string(singleResp.ID) != "9" || singleResp.Error == nil || singleResp.Error.Code != -32000 {
		t.Fatalf("single pre-canceled request: err=%v raw=%s", err, string(singleReply))
	}
	if notifReply, _, _ := h.HandlePayload(ctx, []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); len(notifReply) != 0 {
		t.Fatalf("single pre-canceled notification expected nil, got %s", string(notifReply))
	}
}

func TestLocalServerSecurityAndEndpointValidation(t *testing.T) {
	svc := newTestCoreService(t)
	epPath := filepath.Join(t.TempDir(), "mcp-endpoint.json")
	srv, err := StartLocalServer(svc, ServerOptions{EndpointPath: epPath})
	if err != nil {
		t.Fatalf("StartLocalServer: %v", err)
	}
	defer func() { _ = srv.Close(context.Background()) }()

	info, err := os.Stat(epPath)
	if err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("endpoint file mode check failed: err=%v info=%v", err, info)
	}
	rec, err := ReadEndpointRecord(epPath)
	if err != nil || !strings.HasPrefix(rec.URL, "http://127.0.0.1:") || len(rec.Token) != 64 {
		t.Fatalf("ReadEndpointRecord: err=%v rec=%+v", err, rec)
	}

	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	doReq := func(method, body, auth, origin, host string) int {
		req, _ := http.NewRequest(method, rec.URL, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if host != "" {
			req.Host = host
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s failed: %v", method, err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	ping := `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	tok := "Bearer " + rec.Token
	for _, tc := range []struct {
		name                         string
		method, body, auth, ori, hst string
		want                         int
	}{
		{"no_auth", http.MethodPost, ping, "", "", "", http.StatusUnauthorized},
		{"bad_auth", http.MethodPost, ping, "Bearer wrong", "", "", http.StatusUnauthorized},
		{"origin", http.MethodPost, ping, tok, "https://evil.example", "", http.StatusForbidden},
		{"host", http.MethodPost, ping, tok, "", "evil.example:80", http.StatusForbidden},
		{"get", http.MethodGet, "", tok, "", "", http.StatusMethodNotAllowed},
		{"delete", http.MethodDelete, "", tok, "", "", http.StatusNoContent},
		{"notify", http.MethodPost, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, tok, "", "", http.StatusAccepted},
		{"ok", http.MethodPost, ping, tok, "", "", http.StatusOK},
	} {
		if got := doReq(tc.method, tc.body, tc.auth, tc.ori, tc.hst); got != tc.want {
			t.Fatalf("%s: status=%d want=%d", tc.name, got, tc.want)
		}
	}
	if err := srv.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(epPath); !os.IsNotExist(err) {
		t.Fatalf("endpoint not removed on Close: %v", err)
	}

	// Reject non-HTTP, non-loopback, userinfo, and symlinks.
	dir := t.TempDir()
	for _, badURL := range []string{"https://127.0.0.1:8080/mcp", "file:///etc/passwd", "http://example.com:80/mcp", "http://192.168.1.5:80/mcp", "http://u:p@127.0.0.1:80/mcp"} {
		p := filepath.Join(dir, "bad.json")
		raw, _ := json.Marshal(EndpointRecord{URL: badURL, Token: strings.Repeat("a", 64)})
		_ = os.WriteFile(p, raw, 0o600)
		if _, err := ReadEndpointRecord(p); err == nil {
			t.Fatalf("expected reject for %q", badURL)
		}
	}
	if runtime.GOOS != "windows" {
		target, link := filepath.Join(dir, "real.json"), filepath.Join(dir, "link.json")
		_ = os.WriteFile(target, []byte(`{}`), 0o600)
		_ = os.Symlink(target, link)
		if WriteEndpointRecord(link, EndpointRecord{URL: "http://127.0.0.1:1/mcp", Token: "x"}) == nil {
			t.Fatal("WriteEndpointRecord accepted symlink")
		}
		if _, err := ReadEndpointRecord(link); err == nil {
			t.Fatal("ReadEndpointRecord accepted symlink")
		}
	}
}

func TestStdioBridgeLifecycleConcurrencyAndRedirects(t *testing.T) {
	epPath := filepath.Join(t.TempDir(), "mcp-endpoint.json")
	bridge, err := NewStdioBridge(BridgeOptions{EndpointPath: epPath})
	if err != nil {
		t.Fatalf("NewStdioBridge: %v", err)
	}

	// 1. Offline initialize + studio_not_running tool error.
	if r := bridge.Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)); !strings.Contains(string(r), ServerName) {
		t.Fatalf("offline initialize failed: %s", string(r))
	}
	if r := bridge.Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"studio_status"}}`)); !strings.Contains(string(r), "studio_not_running") {
		t.Fatalf("expected studio_not_running: %s", string(r))
	}

	// 2. Live connect + restart reconnect + concurrent dispatch without deadlock.
	svc1 := newTestCoreService(t)
	srv1, err := StartLocalServer(svc1, ServerOptions{EndpointPath: epPath})
	if err != nil {
		t.Fatalf("StartLocalServer #1: %v", err)
	}
	if r := bridge.Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"studio_status"}}`)); !strings.Contains(string(r), `"structuredContent"`) {
		t.Fatalf("live studio_status failed: %s", string(r))
	}
	_ = srv1.Close(context.Background())

	svc2 := newTestCoreService(t)
	srv2, err := StartLocalServer(svc2, ServerOptions{EndpointPath: epPath})
	if err != nil {
		t.Fatalf("StartLocalServer #2: %v", err)
	}
	defer func() { _ = srv2.Close(context.Background()) }()

	started, unblock := make(chan struct{}), make(chan struct{})
	srv2.handler.index["test_wait"] = Tool{
		Meta: ToolMeta{Name: "test_wait", Description: "wait", InputSchema: M{"type": "object", "properties": M{}}},
		Handler: func(ctx context.Context, _ *core.Service, _ json.RawMessage) (any, error) {
			close(started)
			select {
			case <-unblock:
				return M{"confirmed": true}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	srv2.handler.index["test_go"] = Tool{
		Meta: ToolMeta{Name: "test_go", Description: "go", InputSchema: M{"type": "object", "properties": M{}}},
		Handler: func(_ context.Context, _ *core.Service, _ json.RawMessage) (any, error) {
			close(unblock)
			return M{"unblocked": true}, nil
		},
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	var stdout, stderr bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- bridge.Serve(context.Background(), pr, &stdout, &stderr) }()
	_, _ = pw.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"test_wait\"}}\n")
	<-started
	_, _ = pw.WriteString("{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"test_go\"}}\n")
	_ = pw.Close()
	select {
	case serveErr := <-done:
		if serveErr != nil || !strings.Contains(stdout.String(), `"confirmed":true`) || !strings.Contains(stdout.String(), `"unblocked":true`) {
			t.Fatalf("concurrent Serve failed: err=%v out=%s", serveErr, stdout.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("StdioBridge deadlocked on concurrent request")
	}

	// 3. Never follow HTTP redirects.
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { targetHits.Add(1) }))
	defer targetSrv.Close()
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirSrv.Close()
	redirEP := filepath.Join(t.TempDir(), "redir.json")
	_ = WriteEndpointRecord(redirEP, EndpointRecord{PID: os.Getpid(), URL: redirSrv.URL + MCPHTTPPath, Token: "tok"})
	rb, _ := NewStdioBridge(BridgeOptions{EndpointPath: redirEP})
	var rOut, rErr bytes.Buffer
	_ = rb.Serve(context.Background(), strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), &rOut, &rErr)
	if targetHits.Load() != 0 || !strings.Contains(rOut.String(), "302") {
		t.Fatalf("redirect check failed: hits=%d out=%s", targetHits.Load(), rOut.String())
	}
}

func TestStdioBridgeResponseValidationCompactionAndTimeouts(t *testing.T) {
	writeEP := func(rawURL string) string {
		p := filepath.Join(t.TempDir(), "ep.json")
		if err := WriteEndpointRecord(p, EndpointRecord{PID: os.Getpid(), URL: rawURL, Token: "tok"}); err != nil {
			t.Fatal(err)
		}
		return p
	}

	// Bad HTTP 200/202/204 responses for requests with an ID must emit a valid single-line JSON-RPC error.
	badCases := []struct {
		name        string
		status      int
		contentType string
		body        string
		reqID       string
	}{
		{"empty_200", http.StatusOK, "application/json", "", "1"},
		{"html_200", http.StatusOK, "text/html", "<html>\n<body>502 Proxy Error</body>\n</html>", "2"},
		{"truncated_json_200", http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":3,"result":{"part`, "3"},
		{"scalar_json_200", http.StatusOK, "application/json", "null", "4"},
		{"empty_202_for_request", http.StatusAccepted, "", "", "5"},
		{"empty_204_for_request", http.StatusNoContent, "", "", "6"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			b, err := NewStdioBridge(BridgeOptions{EndpointPath: writeEP(srv.URL + MCPHTTPPath)})
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			reqLine := `{"jsonrpc":"2.0","id":` + tc.reqID + `,"method":"ping"}` + "\n"
			if err := b.Serve(context.Background(), strings.NewReader(reqLine), &out, &bytes.Buffer{}); err != nil {
				t.Fatalf("Serve: %v", err)
			}
			raw := out.String()
			if raw == "" || !strings.HasSuffix(raw, "\n") {
				t.Fatalf("expected single NDJSON line, got %q", raw)
			}
			line := strings.TrimSuffix(raw, "\n")
			if strings.ContainsAny(line, "\r\n") || !json.Valid([]byte(line)) {
				t.Fatalf("invalid NDJSON line: %q", raw)
			}
			var resp rpcResponse
			if err := json.Unmarshal([]byte(line), &resp); err != nil || resp.Error == nil || string(resp.ID) != tc.reqID {
				t.Fatalf("unexpected JSON-RPC error response: err=%v resp=%+v raw=%q", err, resp, raw)
			}
		})
	}

	// Multiline valid JSON-RPC 200 OK must be compacted to single-line NDJSON.
	prettySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 7,\n  \"result\": {\"ok\": true}\n}\n"))
	}))
	defer prettySrv.Close()
	pb, err := NewStdioBridge(BridgeOptions{EndpointPath: writeEP(prettySrv.URL + MCPHTTPPath)})
	if err != nil {
		t.Fatal(err)
	}
	var prettyOut bytes.Buffer
	if err := pb.Serve(context.Background(), strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"ping\"}\n"), &prettyOut, &bytes.Buffer{}); err != nil {
		t.Fatalf("Serve pretty JSON: %v", err)
	}
	prettyLine := strings.TrimSuffix(prettyOut.String(), "\n")
	if strings.ContainsAny(prettyLine, "\r\n") || prettyLine != `{"jsonrpc":"2.0","id":7,"result":{"ok":true}}` {
		t.Fatalf("expected compacted single-line JSON, got %q", prettyOut.String())
	}

	// Notifications (no ID) preserve empty response behavior on HTTP 202, 204, and empty 200.
	for _, status := range []int{http.StatusAccepted, http.StatusNoContent, http.StatusOK} {
		notifSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		nb, err := NewStdioBridge(BridgeOptions{EndpointPath: writeEP(notifSrv.URL + MCPHTTPPath)})
		if err != nil {
			notifSrv.Close()
			t.Fatal(err)
		}
		var notifOut bytes.Buffer
		err = nb.Serve(context.Background(), strings.NewReader("{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n"), &notifOut, &bytes.Buffer{})
		notifSrv.Close()
		if err != nil || notifOut.Len() != 0 {
			t.Fatalf("notification status=%d: err=%v out=%q", status, err, notifOut.String())
		}
	}

	// Default bridge configures bounded ResponseHeaderTimeout and Timeout, preventing slowloris hangs.
	unblock := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	defer slowSrv.Close()
	defer close(unblock)

	sb, err := NewStdioBridge(BridgeOptions{EndpointPath: writeEP(slowSrv.URL + MCPHTTPPath)})
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := sb.client.Transport.(*http.Transport)
	if !ok || sb.client.Timeout <= 0 || tr.ResponseHeaderTimeout <= 0 {
		t.Fatalf("expected bounded timeouts on StdioBridge client, got Timeout=%v ResponseHeaderTimeout=%v", sb.client.Timeout, tr.ResponseHeaderTimeout)
	}
	// Tighten timeout locally to verify slowloris returns promptly.
	tr.ResponseHeaderTimeout = 50 * time.Millisecond
	sb.client.Timeout = 150 * time.Millisecond
	done := make(chan []byte, 1)
	go func() {
		done <- sb.Dispatch(context.Background(), []byte(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"studio_status"}}`))
	}()
	select {
	case rep := <-done:
		if !json.Valid(rep) || !strings.Contains(string(rep), `"id":9`) {
			t.Fatalf("unexpected slowloris reply: %s", string(rep))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("StdioBridge hung on slowloris server")
	}
}

func TestRunStdioDirectShutdownAndErrors(t *testing.T) {
	if RunStdioDirect(context.Background(), nil, strings.NewReader(""), &bytes.Buffer{}) == nil {
		t.Fatal("expected error when handler is nil")
	}
	h := NewHandler(newTestCoreService(t))
	if RunStdioDirect(context.Background(), h, nil, &bytes.Buffer{}) == nil {
		t.Fatal("expected error when stdin is nil")
	}

	// EOF cancels blocked request after drain timeout.
	started, cancelled := make(chan struct{}), make(chan struct{})
	h.index["test_block"] = Tool{
		Meta: ToolMeta{Name: "test_block", Description: "blocks", InputSchema: M{"type": "object", "properties": M{}}},
		Handler: func(ctx context.Context, _ *core.Service, _ json.RawMessage) (any, error) {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
	}
	pr1, pw1, _ := os.Pipe()
	defer pr1.Close()
	doneEOF := make(chan error, 1)
	go func() {
		doneEOF <- runStdioDirectWithTimeout(context.Background(), h, pr1, &bytes.Buffer{}, 50*time.Millisecond)
	}()
	_, _ = pw1.WriteString("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"test_block\"}}\n")
	<-started
	_ = pw1.Close()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("blocked request not cancelled after EOF drain")
	}
	if err := <-doneEOF; err != nil {
		t.Fatalf("EOF drain err: %v", err)
	}

	// Context cancellation exits cleanly with open stdin.
	pr2, pw2, _ := os.Pipe()
	defer pr2.Close()
	defer pw2.Close()
	ctx, cancel := context.WithCancel(context.Background())
	doneCancel := make(chan error, 1)
	go func() { doneCancel <- RunStdioDirect(ctx, h, pr2, &bytes.Buffer{}) }()
	cancel()
	select {
	case err := <-doneCancel:
		if err != nil {
			t.Fatalf("ctx cancel err: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("RunStdioDirect hung after ctx cancel")
	}

	// Oversized stdin line -> -32600 + errStdinLineTooLarge; stdout write error propagates.
	var bigOut bytes.Buffer
	if err := RunStdioDirect(context.Background(), h, strings.NewReader(strings.Repeat("x", maxRPCBodyBytes+32)+"\n"), &bigOut); !errors.Is(err, errStdinLineTooLarge) || !strings.Contains(bigOut.String(), "-32600") {
		t.Fatalf("oversized line failed: err=%v out=%q", err, bigOut.String())
	}
	wantErr := errors.New("broken stdout")
	if err := RunStdioDirect(context.Background(), h, strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":9,\"method\":\"ping\"}\n"), failingWriter{wantErr}); !errors.Is(err, wantErr) {
		t.Fatalf("write err=%v want %v", err, wantErr)
	}
}

func TestServicesListReportsRunningGateway(t *testing.T) {
	svc := newTestCoreService(t)
	h := NewHandler(svc)
	if out, _ := callTool(t, h, "services_list", M{}); out["gateway"] != nil {
		t.Fatalf("gateway reported before it runs: %v", out["gateway"])
	}
	gw, err := core.StartLocalGateway(svc, core.LocalGatewayOptions{ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close(context.Background()) })
	out, _ := callTool(t, h, "services_list", M{})
	if got, _ := out["gateway"].(M); got["base_url"] != gw.BaseURL() || got["current_model"] != core.LocalGatewayCurrentModel {
		t.Fatalf("gateway = %v", out["gateway"])
	}
}

func TestCoreToolsPresetsSettingsGuardsAndSweeps(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	dir := t.TempDir()
	wsDir := filepath.Join(dir, "workspace")
	engPath, modelPath := filepath.Join(wsDir, "engines", "llama-cpp", "llama-server"), filepath.Join(wsDir, "models", "demo.gguf")
	_ = os.MkdirAll(filepath.Dir(engPath), 0o755)
	_ = os.MkdirAll(filepath.Dir(modelPath), 0o755)
	_ = os.WriteFile(engPath, []byte("#!/bin/sh\nexit 1\n"), 0o755)
	_ = os.WriteFile(modelPath, []byte("gguf"), 0o644)

	t.Cleanup(core.SetTestInspectDevice(func(_ context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		return &platforms.DeviceCheckExecution{
			ExitCode: 0, Status: "ready", Completeness: "complete", Limitations: []string{},
			Details: M{"kind": "device_preflight.v1", "models": []any{}, "recommendation": M{}, "platform_capabilities": M{},
				"hardware": M{"apple_silicon": true, "memory_total_bytes": int64(32) << 30, "memory_available_bytes": int64(24) << 30}},
		}, nil
	}))
	sz := int64(4)
	scanRaw, _ := json.Marshal(inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition,
		Models:     []inferyard.ScannedModel{{Path: modelPath, Name: "demo.gguf", Format: "gguf", SizeBytes: &sz, Available: true}},
		Engines:    []inferyard.ScannedEngine{{Path: engPath, Family: "llama-cpp", Version: "b9999", ModifiedNs: 1}},
	})
	var scanDetails M
	dec := json.NewDecoder(bytes.NewReader(scanRaw))
	dec.UseNumber()
	_ = dec.Decode(&scanDetails)
	t.Cleanup(core.SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{ExitCode: 0, Status: "scanned", Completeness: "complete", Limitations: []string{}, Details: scanDetails}, nil
	}))

	svc := newTestCoreServiceIn(t, dir)
	h := NewHandler(svc)

	// Presets CRUD.
	preset := M{"preset_name": "Fast", "model": "demo-model", "engine": "llama-cpp", "context_size": 8192}
	if res, isErr := callTool(t, h, "service_preset_manage", M{"action": "save", "preset": preset}); isErr {
		t.Fatalf("save preset: %v", res)
	}
	if _, isErr := callTool(t, h, "service_preset_manage", M{"action": "save", "preset": preset, "allow_overwrite": false}); !isErr {
		t.Fatal("expected conflict without allow_overwrite")
	}
	if res, isErr := callTool(t, h, "service_preset_manage", M{"action": "save", "preset": preset, "allow_overwrite": true}); isErr {
		t.Fatalf("overwrite preset: %v", res)
	}
	if listed, isErr := callTool(t, h, "service_presets_list", M{"model": "demo-model", "engine": "llama-cpp"}); isErr || len(listed["presets"].([]any)) != 1 {
		t.Fatalf("list presets: isErr=%v res=%v", isErr, listed)
	}
	if res, isErr := callTool(t, h, "service_preset_manage", M{"action": "delete", "model": "demo-model", "engine": "llama-cpp", "preset_name": "Fast"}); isErr {
		t.Fatalf("delete preset: %v", res)
	}

	// Destructive confirmation guards across all 4 destructive tools.
	for _, tc := range []struct {
		name string
		args M
	}{
		{"asset_delete", M{"kind": "model", "name": "foo"}},
		{"workspace_cleanup", M{"scope": "local_workspace"}},
		{"node_remove", M{"node_id": "node-1"}},
		{"services_stop_all", M{}},
	} {
		if res, isErr := callTool(t, h, tc.name, tc.args); !isErr || res["code"] != "confirmation_required" {
			t.Fatalf("%s guard failed: isErr=%v res=%v", tc.name, isErr, res)
		}
	}

	// Settings update + HF mirror probe.
	updated, isErr := callTool(t, h, "studio_settings_update", M{"patch": M{"use_hf_mirror": true}})
	if isErr || updated["effective"].(M)["effective_hf_endpoint"] != core.HFMirrorEndpoint {
		t.Fatalf("settings update failed: isErr=%v res=%+v", isErr, updated)
	}
	t.Cleanup(core.SetTestProbeHFMirror(func(_ context.Context, opts provisioning.HFMirrorProbeOptions) provisioning.HFMirrorProbeResult {
		return provisioning.HFMirrorProbeResult{Endpoint: opts.Endpoint, Status: provisioning.HFMirrorProbeActive, HTTPStatus: 200}
	}))
	if probed, isErr := callTool(t, h, "hf_mirror_probe", M{}); isErr || probed["status"] != provisioning.HFMirrorProbeActive {
		t.Fatalf("hf_mirror_probe failed: isErr=%v res=%+v", isErr, probed)
	}

	// Sweep smoke validation & default normalization.
	reg := svc.Registry()
	if len(reg.Engines) == 0 || len(reg.Models) == 0 {
		t.Fatalf("mock assets did not load: %+v", reg)
	}
	base := M{"model": reg.Models[0].Name, "engine": reg.Engines[0].Name, "context_size": 4096}
	axes := []any{M{"field": "threads", "values": []string{"4"}}}
	for _, bad := range []float64{-0.1, 1.5} {
		if res, isErr := callTool(t, h, "sweep_start", M{"base": base, "axes": axes, "smoke_enabled": true, "smoke_min_pass_rate": bad}); !isErr || res["code"] != "invalid_input" {
			t.Fatalf("smoke_min_pass_rate=%v want invalid_input, got isErr=%v res=%+v", bad, isErr, res)
		}
	}
	res, isErr := callTool(t, h, "sweep_start", M{"base": base, "axes": axes, "smoke_enabled": true, "smoke_min_pass_rate": 0})
	if isErr || res["smoke_enabled"] != true || res["smoke_min_pass_rate"] != core.SweepDefaultSmokeMinPassRate {
		t.Fatalf("sweep_start default smoke failed: isErr=%v res=%+v", isErr, res)
	}
	if id, _ := res["id"].(string); id != "" {
		_ = svc.CancelSweep(id)
	}

	// agent_bench_start rejects reasoning_mode=on and repeats != 1.
	if res, isErr := callTool(t, h, "agent_bench_start", M{"model": reg.Models[0].Name, "engine": reg.Engines[0].Name, "agent_id": "dima", "reasoning_mode": "on"}); !isErr || res["code"] != "invalid_request" {
		t.Fatalf("agent_bench_start reasoning_mode=on want invalid_request, got isErr=%v res=%+v", isErr, res)
	}
	if res, isErr := callTool(t, h, "agent_bench_start", M{"model": reg.Models[0].Name, "engine": reg.Engines[0].Name, "agent_id": "dima", "repeats": 2}); !isErr || res["code"] != "invalid_repeats" {
		t.Fatalf("agent_bench_start repeats=2 want invalid_repeats, got isErr=%v res=%+v", isErr, res)
	}
	if res, isErr := callTool(t, h, "agent_bench_start", M{"model": reg.Models[0].Name, "engine": reg.Engines[0].Name, "agent_id": "dima", "repeats": -1}); !isErr || res["code"] != "invalid_repeats" {
		t.Fatalf("agent_bench_start repeats=-1 want invalid_repeats, got isErr=%v res=%+v", isErr, res)
	}

	// agent_bench_start accepts dynamic external agent IDs without closed MCP enum rejection.
	t.Cleanup(func() { agentbench.SetExternalDrivers(nil) })
	if errs := agentbench.SetExternalDrivers([]agentbench.Driver{testExternalMCPAgentDriver{id: "ext-mcp-agent"}}); len(errs) != 0 {
		t.Fatalf("SetExternalDrivers: %v", errs)
	}
	if res, isErr := callTool(t, h, "agent_bench_start", M{"model": reg.Models[0].Name, "engine": reg.Engines[0].Name, "agent_id": "ext-mcp-agent", "repeats": 2}); !isErr || res["code"] != "invalid_repeats" {
		t.Fatalf("agent_bench_start with external agent_id should pass MCP schema and driver lookup, got isErr=%v res=%+v", isErr, res)
	}
	if res, isErr := callTool(t, h, "agent_bench_start", M{"model": reg.Models[0].Name, "engine": reg.Engines[0].Name, "agent_id": "unknown-ext-agent"}); !isErr || res["code"] != "agent_driver_unsupported" {
		t.Fatalf("agent_bench_start with unregistered agent_id should return core agent_driver_unsupported (not MCP enum invalid_request), got isErr=%v res=%+v", isErr, res)
	}
}

type testExternalMCPAgentDriver struct{ id string }

func (d testExternalMCPAgentDriver) ID() string          { return d.id }
func (d testExternalMCPAgentDriver) DisplayName() string { return "Ext MCP Agent" }
func (d testExternalMCPAgentDriver) BaseOverheadBytes() int {
	return 0
}
func (d testExternalMCPAgentDriver) DefaultProtocolMode(map[string]string) proxy.ProtocolMode {
	return agentbench.ProtocolModeNativeChat
}
func (d testExternalMCPAgentDriver) Detect(context.Context, string) agentbench.DriverInfo {
	return agentbench.DriverInfo{ID: d.id, DisplayName: "Ext MCP Agent", External: true}
}
func (d testExternalMCPAgentDriver) Run(context.Context, agentbench.DriverRunRequest) (agentbench.DriverRunOutcome, error) {
	return agentbench.DriverRunOutcome{}, errors.New("not implemented")
}
