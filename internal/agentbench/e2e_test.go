package agentbench

import (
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

	"inferyard/internal/proxy"
)

type fakeToolCall struct {
	ID   string
	Name string
	Args string
}

var fixedRepoFiles = []struct {
	Path    string
	Content string
}{
	{
		Path:    "config/limits.json",
		Content: "{\n  \"service\": \"inferyard-router\",\n  \"max_retries\": 3,\n  \"retry_backoff_ms\": 250,\n  \"request_timeout_ms\": 30000\n}\n",
	},
	{
		Path:    "src/cache_router.py",
		Content: "\"\"\"Prefix cache routing helpers for multi-turn agent sessions.\"\"\"\n\ndef build_cache_key(tenant_id: str, prefix_version: str, route_key: str) -> str:\n    \"\"\"Return a deterministic KV-cache routing key for the given request.\"\"\"\n    return f\"{tenant_id}:{prefix_version}:{route_key}\"\n",
	},
	{
		Path:    "src/quota_guard.py",
		Content: "\"\"\"Token and request budget guard for routing workers.\"\"\"\n\ndef is_within_budget(used: int, limit: int) -> bool:\n    \"\"\"Return True when current usage is within the configured limit.\"\"\"\n    if limit < 0 or used < 0:\n        return False\n    return used <= limit\n",
	},
	{
		Path:    "FIX_SUMMARY.md",
		Content: "# Fix Summary\n- BUG-01: updated max_retries=3 and retry_backoff_ms=250 in config/limits.json\n- BUG-02: removed volatile request_timestamp in src/cache_router.py\n- BUG-03: fixed inverted comparison to used <= limit in src/quota_guard.py\n",
	},
}

func buildShellFixCommand() string {
	var b strings.Builder
	for _, f := range fixedRepoFiles {
		fmt.Fprintf(&b, "cat <<'EOF' > %s\n%sEOF\n", f.Path, f.Content)
	}
	b.WriteString("sh scripts/verify_local.sh")
	return b.String()
}

func newFakeChatOnlyUpstream(t *testing.T, servedModel string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	var chatCalls int
	shellFixCmd := buildShellFixCommand()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"data":   []map[string]any{{"id": servedModel, "object": "model"}},
			})
		case "/tokenize", "/v1/tokenize":
			raw, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"count": max(1, len(raw)/4)})
		case "/v1/responses":
			http.NotFound(w, r)
		case "/v1/chat/completions":
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var req map[string]any
			if err := json.Unmarshal(raw, &req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			chatCalls++
			callNum := chatCalls
			mu.Unlock()

			streaming, _ := req["stream"].(bool)
			tools, _ := req["tools"].([]any)
			messages, _ := req["messages"].([]any)
			promptTok := max(int64(256), int64(len(raw)/4))

			if len(tools) == 0 {
				writeFakeChatResponse(w, streaming, servedModel, callNum, promptTok, 0, "Repo Debug Session", nil)
				return
			}

			toolResults := countToolResultMessages(messages)
			readCalls := buildFileReadToolCalls(tools, callNum)
			writeCalls := buildFileWriteToolCalls(tools, callNum)

			if len(writeCalls) > 0 && len(readCalls) > 0 {
				switch {
				case toolResults == 0:
					writeFakeChatResponse(w, streaming, servedModel, callNum, promptTok, 0, "", readCalls)
					return
				case toolResults == len(readCalls):
					writeFakeChatResponse(w, streaming, servedModel, callNum, promptTok, promptTok*80/100, "", writeCalls)
					return
				case toolResults == len(readCalls)+len(writeCalls):
					if verifyCall, ok := buildShellToolCall(tools, "sh scripts/verify_local.sh", callNum); ok {
						writeFakeChatResponse(w, streaming, servedModel, callNum, promptTok, promptTok*85/100, "", []fakeToolCall{verifyCall})
						return
					}
				}
			} else if toolResults == 0 {
				if fixCall, ok := buildShellToolCall(tools, shellFixCmd, callNum); ok {
					writeFakeChatResponse(w, streaming, servedModel, callNum, promptTok, 0, "", []fakeToolCall{fixCall})
					return
				}
			}

			writeFakeChatResponse(
				w, streaming, servedModel, callNum, promptTok, promptTok*85/100,
				"All defects (BUG-01, BUG-02, BUG-03) are fixed, FIX_SUMMARY.md is written, and scripts/verify_local.sh passed.",
				nil,
			)
		default:
			http.NotFound(w, r)
		}
	}))
}

func countToolResultMessages(messages []any) int {
	n := 0
	for _, m := range messages {
		if mm, ok := m.(map[string]any); ok && mm["role"] == "tool" {
			n++
		}
	}
	return n
}

func buildFileReadToolCalls(tools []any, callNum int) []fakeToolCall {
	for _, raw := range tools {
		fn := extractToolFunction(raw)
		if fn == nil {
			continue
		}
		name, _ := fn["name"].(string)
		lower := strings.ToLower(name)
		if lower != "read" && lower != "read_file" && lower != "fs_read" {
			continue
		}
		props, reqSet := extractToolParams(fn)
		pathKey := firstMatchingKey(props, "path", "file_path", "filePath", "target_file")
		if pathKey == "" {
			continue
		}
		targets := []string{"config/limits.json", "src/cache_router.py", "src/quota_guard.py"}
		calls := make([]fakeToolCall, 0, len(targets))
		for i, p := range targets {
			args := map[string]any{pathKey: p}
			fillRequiredArgs(args, props, reqSet)
			b, _ := json.Marshal(args)
			calls = append(calls, fakeToolCall{ID: fmt.Sprintf("call_read_%d_%d", callNum, i), Name: name, Args: string(b)})
		}
		return calls
	}
	return nil
}

func buildFileWriteToolCalls(tools []any, callNum int) []fakeToolCall {
	for _, raw := range tools {
		fn := extractToolFunction(raw)
		if fn == nil {
			continue
		}
		name, _ := fn["name"].(string)
		lower := strings.ToLower(name)
		if lower != "write" && lower != "write_file" && lower != "create_file" && lower != "fs_write" {
			continue
		}
		props, reqSet := extractToolParams(fn)
		pathKey := firstMatchingKey(props, "path", "file_path", "filePath", "target_file")
		contentKey := firstMatchingKey(props, "content", "text", "contents")
		if pathKey == "" || contentKey == "" {
			continue
		}
		calls := make([]fakeToolCall, 0, len(fixedRepoFiles))
		for i, f := range fixedRepoFiles {
			args := map[string]any{pathKey: f.Path, contentKey: f.Content}
			fillRequiredArgs(args, props, reqSet)
			b, _ := json.Marshal(args)
			calls = append(calls, fakeToolCall{ID: fmt.Sprintf("call_write_%d_%d", callNum, i), Name: name, Args: string(b)})
		}
		return calls
	}
	return nil
}

func buildShellToolCall(tools []any, shellCmd string, callNum int) (fakeToolCall, bool) {
	var bestName string
	var bestProps map[string]any
	var bestReq map[string]bool
	bestPrio := 0

	for _, raw := range tools {
		fn := extractToolFunction(raw)
		if fn == nil {
			continue
		}
		name, _ := fn["name"].(string)
		lower := strings.ToLower(name)
		props, reqSet := extractToolParams(fn)
		if len(props) == 0 {
			continue
		}
		prio := 0
		switch lower {
		case "exec_command", "shell_command", "bash", "shell", "exec":
			prio = 100
		default:
			if strings.Contains(lower, "bash") || strings.Contains(lower, "shell") || strings.Contains(lower, "exec") {
				prio = 60
			}
		}
		if prio > bestPrio {
			bestPrio, bestName, bestProps, bestReq = prio, name, props, reqSet
		}
	}
	if bestPrio == 0 {
		return fakeToolCall{}, false
	}
	cmdKey := firstMatchingKey(bestProps, "cmd", "command", "script")
	if cmdKey == "" {
		return fakeToolCall{}, false
	}
	args := map[string]any{}
	if ps, _ := bestProps[cmdKey].(map[string]any); ps != nil && ps["type"] == "array" {
		args[cmdKey] = []string{"sh", "-c", shellCmd}
	} else {
		args[cmdKey] = shellCmd
	}
	fillRequiredArgs(args, bestProps, bestReq)
	b, _ := json.Marshal(args)
	return fakeToolCall{ID: fmt.Sprintf("call_exec_%d", callNum), Name: bestName, Args: string(b)}, true
}

func extractToolFunction(raw any) map[string]any {
	m, _ := raw.(map[string]any)
	fn, _ := m["function"].(map[string]any)
	return fn
}

func extractToolParams(fn map[string]any) (map[string]any, map[string]bool) {
	params, _ := fn["parameters"].(map[string]any)
	props, _ := params["properties"].(map[string]any)
	reqSet := map[string]bool{}
	if reqList, ok := params["required"].([]any); ok {
		for _, item := range reqList {
			if s, ok := item.(string); ok {
				reqSet[s] = true
			}
		}
	}
	return props, reqSet
}

func firstMatchingKey(props map[string]any, keys ...string) string {
	for _, k := range keys {
		if _, ok := props[k]; ok {
			return k
		}
	}
	return ""
}

func fillRequiredArgs(args, props map[string]any, reqSet map[string]bool) {
	for reqKey := range reqSet {
		if _, exists := args[reqKey]; exists {
			continue
		}
		ps, _ := props[reqKey].(map[string]any)
		switch ps["type"] {
		case "string":
			args[reqKey] = "benchmark action"
		case "integer", "number":
			args[reqKey] = 30000
		case "boolean":
			args[reqKey] = false
		}
	}
}

func writeFakeChatResponse(
	w http.ResponseWriter,
	streaming bool,
	model string,
	callNum int,
	promptTok, cachedTok int64,
	content string,
	toolCalls []fakeToolCall,
) {
	id := fmt.Sprintf("chatcmpl-fake-%d", callNum)
	created := time.Now().Unix()
	usage := map[string]any{
		"prompt_tokens": promptTok, "completion_tokens": int64(24), "total_tokens": promptTok + 24,
		"prompt_tokens_details": map[string]any{"cached_tokens": cachedTok},
	}
	timings := map[string]any{
		"cache_n": cachedTok, "prompt_n": max(int64(1), promptTok-cachedTok), "predicted_n": int64(24),
		"prompt_ms": 25.0, "predicted_ms": 200.0,
		"prompt_per_second":    max(100.0, float64(max(int64(1), promptTok-cachedTok))/0.025),
		"predicted_per_second": 120.0,
	}

	if !streaming {
		w.Header().Set("Content-Type", "application/json")
		msg, finish := map[string]any{"role": "assistant", "content": content}, "stop"
		if len(toolCalls) > 0 {
			msg["content"] = nil
			tcs := make([]map[string]any, 0, len(toolCalls))
			for _, tc := range toolCalls {
				tcs = append(tcs, map[string]any{"id": tc.ID, "type": "function", "function": map[string]any{"name": tc.Name, "arguments": tc.Args}})
			}
			msg["tool_calls"], finish = tcs, "tool_calls"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": id, "object": "chat.completion", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
			"usage":   usage, "timings": timings,
		})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	emit := func(payload map[string]any) {
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}

	time.Sleep(15 * time.Millisecond)
	if len(toolCalls) > 0 {
		tcs := make([]map[string]any, 0, len(toolCalls))
		for i, tc := range toolCalls {
			tcs = append(tcs, map[string]any{"index": i, "id": tc.ID, "type": "function", "function": map[string]any{"name": tc.Name, "arguments": tc.Args}})
		}
		emit(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": tcs}, "finish_reason": nil}},
		})
		time.Sleep(15 * time.Millisecond)
		emit(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
			"usage":   usage, "timings": timings,
		})
	} else {
		half := len(content) / 2
		emit(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": content[:half]}, "finish_reason": nil}},
		})
		time.Sleep(15 * time.Millisecond)
		emit(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": content[half:]}, "finish_reason": nil}},
		})
		time.Sleep(10 * time.Millisecond)
		emit(map[string]any{
			"id": id, "object": "chat.completion.chunk", "created": created, "model": model,
			"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			"usage":   usage, "timings": timings,
		})
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func TestLiveDimaDriverEndToEnd(t *testing.T) {
	drv, _ := LookupDriver("dima")
	if info := drv.Detect(context.Background(), ""); !info.Available {
		t.Skipf("dima not available in PATH: %s", info.DetectError)
	}
	sch := compileAgentResultSchema(t)
	upstream := newFakeChatOnlyUpstream(t, "mock-local-qwen")
	defer upstream.Close()

	runDir := filepath.Join(t.TempDir(), "dima-live-run")
	var progressTurns int
	res, err := Run(context.Background(), RunOptions{
		RunDir: runDir, UpstreamBaseURL: upstream.URL + "/v1", ServedModel: "mock-local-qwen",
		AgentID: "dima", ContextTier: Tier128K, ServerPID: os.Getpid(),
		Timeout: 90 * time.Second, TargetStartOverrideTokens: 512,
		OnProgress: func(ev ProgressEvent) {
			if ev.Kind == "turn" {
				progressTurns++
			}
		},
	})
	if err != nil {
		t.Fatalf("agentbench.Run(dima) failed: %v", err)
	}
	assertLiveRunResult(t, sch, runDir, res, "dima", proxy.ProtocolModeNativeChat)
	if progressTurns < 3 {
		t.Fatalf("expected >= 3 progress turn events, got %d", progressTurns)
	}
	if _, err := os.Stat(filepath.Join(runDir, "agent-session.json")); err != nil {
		t.Fatalf("expected exported dima agent-session.json: %v", err)
	}
	assertNoDeletedDimaOrphans(t)
}

func TestLiveCodexDriverEndToEnd(t *testing.T) {
	drv, _ := LookupDriver("codex")
	if info := drv.Detect(context.Background(), ""); !info.Available {
		t.Skipf("codex not available in PATH: %s", info.DetectError)
	}
	sch := compileAgentResultSchema(t)
	upstream := newFakeChatOnlyUpstream(t, "mock-local-qwen")
	defer upstream.Close()

	runDir := filepath.Join(t.TempDir(), "codex-live-run")
	var progressTurns int
	res, err := Run(context.Background(), RunOptions{
		RunDir: runDir, UpstreamBaseURL: upstream.URL + "/v1", ServedModel: "mock-local-qwen",
		AgentID: "codex", ContextTier: Tier128K, Timeout: 90 * time.Second, TargetStartOverrideTokens: 512,
		OnProgress: func(ev ProgressEvent) {
			if ev.Kind == "turn" {
				progressTurns++
			}
		},
	})
	if err != nil {
		t.Fatalf("agentbench.Run(codex) failed: %v", err)
	}
	assertLiveRunResult(t, sch, runDir, res, "codex", proxy.ProtocolModeResponsesToChatBridge)
	if progressTurns < 2 {
		t.Fatalf("expected >= 2 progress turn events, got %d", progressTurns)
	}
}

func assertLiveRunResult(t *testing.T, sch interface{ Validate(any) error }, runDir string, res *Result, wantAgent string, wantMode proxy.ProtocolMode) {
	t.Helper()
	if res.ReadState != ReadStateReadable || !res.Sealed || res.ManifestSHA256 == nil {
		t.Fatalf("unexpected run state: read_state=%s sealed=%v manifest=%v", res.ReadState, res.Sealed, res.ManifestSHA256)
	}
	if res.Metrics.AgentID != wantAgent || res.Metrics.ProtocolMode != wantMode {
		var ver, errMsg string
		exitCode := 0
		if res.Agent != nil {
			ver = res.Agent.Version
		}
		if res.Execution != nil {
			exitCode = res.Execution.DriverExitCode
			if res.Execution.ErrorMessage != nil {
				errMsg = *res.Execution.ErrorMessage
			}
		}
		t.Fatalf("got agent=%q mode=%q (ver=%q turns=%d exit=%d err=%q), want agent=%q mode=%q",
			res.Metrics.AgentID, res.Metrics.ProtocolMode, ver, res.Metrics.PrimaryTurns, exitCode, errMsg, wantAgent, wantMode)
	}
	if res.Metrics.PrimaryTurns < 2 || res.Metrics.TotalToolCalls < 1 || res.Metrics.ValidToolCallRate == nil || *res.Metrics.ValidToolCallRate != 1.0 {
		t.Fatalf("unexpected turns/tools: primary=%d calls=%d rate=%v", res.Metrics.PrimaryTurns, res.Metrics.TotalToolCalls, res.Metrics.ValidToolCallRate)
	}
	if !res.Verification.Passed || res.Verification.PassedCount != 5 || res.Metrics.CompletionStatus != CompletionStatusCompleted {
		t.Fatalf("unexpected verification/status: verif=%+v status=%q", res.Verification, res.Metrics.CompletionStatus)
	}
	if reanalyzed, err := AnalyzeRun(runDir); err != nil || reanalyzed.Metrics.CompletionStatus != CompletionStatusCompleted {
		t.Fatalf("offline AnalyzeRun(%s) failed: err=%v status=%v", runDir, err, reanalyzed)
	}
	resultRaw, err := os.ReadFile(filepath.Join(runDir, "result.json"))
	if err != nil {
		t.Fatalf("read result.json: %v", err)
	}
	var doc any
	dec := json.NewDecoder(strings.NewReader(string(resultRaw)))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("unmarshal result.json: %v", err)
	}
	if err := sch.Validate(doc); err != nil {
		t.Fatalf("result.json failed schema validation: %v\n%s", err, string(resultRaw))
	}
}
