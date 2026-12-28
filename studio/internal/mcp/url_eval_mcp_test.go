package mcp

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
)

const testURLRevision = "0123456789abcdef0123456789abcdef01234567"

func TestMain(m *testing.M) {
	_ = os.Setenv("GODEBUG", "x509sslcertoverrideplatform=1")
	tlsSrv := httptest.NewUnstartedServer(http.NotFoundHandler())
	tlsSrv.StartTLS()
	certFile, err := os.CreateTemp("", "inferyard-mcp-test-cert-*.pem")
	if err == nil {
		_ = pem.Encode(certFile, &pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw})
		_ = certFile.Close()
		_ = os.Setenv("SSL_CERT_FILE", certFile.Name())
	}
	tlsSrv.Close()
	code := m.Run()
	if certFile != nil {
		_ = os.Remove(certFile.Name())
	}
	os.Exit(code)
}

func newFakeHFServer(t *testing.T, repo, file string, size int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/revision/main"):
			_, _ = w.Write([]byte(`{"sha":"` + testURLRevision + `"}`))
		case strings.Contains(r.URL.Path, "/tree/"):
			_, _ = w.Write([]byte(fmt.Sprintf(`[{"type":"file","path":%q,"size":%d}]`, file, size)))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Setenv("HF_ENDPOINT", srv.URL)
	t.Cleanup(srv.Close)
	return srv
}

func setBlockedRepoPolicy(t *testing.T, repo string) {
	t.Helper()
	t.Cleanup(modelguard.ClearRuntimePolicy)
	modelguard.SetRuntimePolicy(modelguard.Policy{
		SchemaVersion: modelguard.PolicySchemaVersion,
		Definition:    modelguard.PolicyDefinition,
		Advisories: []modelguard.Advisory{{
			ID: "EVO-SEC-2026-9001", Status: "active", Severity: modelguard.VerdictBlock, Scope: "repo",
			Platform: "huggingface", Repo: repo, Summary: "Blocked test repo", AddedAt: "2026-12-28",
		}},
	})
}

func TestURLToolsCatalogSchemas(t *testing.T) {
	h := NewOfflineHandler("offline")
	rawReq := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	rawResp, _, _ := h.HandlePayload(context.Background(), rawReq)
	var env struct {
		Result struct {
			Tools []ToolMeta `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rawResp, &env); err != nil {
		t.Fatalf("tools/list decode: %v raw=%s", err, string(rawResp))
	}
	seen := map[string]ToolMeta{}
	for _, tm := range env.Result.Tools {
		seen[tm.Name] = tm
	}
	resolveTool, ok := seen["model_resolve_url"]
	if !ok {
		t.Fatal("tools/list missing model_resolve_url")
	}
	if !strings.Contains(resolveTool.Description, "zero-weight-download") || !strings.Contains(resolveTool.Description, "variants") || !strings.Contains(resolveTool.Description, "human_summary") {
		t.Fatalf("unexpected model_resolve_url description: %q", resolveTool.Description)
	}
	resolveProps, _ := resolveTool.InputSchema["properties"].(M)
	if resolveProps == nil {
		t.Fatal("model_resolve_url missing inputSchema properties")
	}
	for _, k := range []string{"url", "token_env", "suites"} {
		if _, ok := resolveProps[k]; !ok {
			t.Fatalf("model_resolve_url schema missing %q: %+v", k, resolveProps)
		}
	}
	suitesProp, _ := resolveProps["suites"].(M)
	if suProp, ok := suitesProp["type"].(string); !ok || suProp != "array" {
		t.Fatalf("model_resolve_url suites schema = %+v, want array", suitesProp)
	}
	startTool, ok := seen["eval_url_start"]
	if !ok {
		t.Fatal("tools/list missing eval_url_start")
	}
	if !strings.Contains(startTool.Description, "token_env") || !strings.Contains(startTool.Description, "zh-core") || !strings.Contains(startTool.Description, "advisory") {
		t.Fatalf("unexpected eval_url_start description: %q", startTool.Description)
	}
	startProps, _ := startTool.InputSchema["properties"].(M)
	if startProps == nil {
		t.Fatal("eval_url_start missing inputSchema properties")
	}
	for _, k := range []string{"node_id", "source_url", "variant", "mode", "suites", "context_size", "engine", "token_env", "out_name", "allow_unsafe_model"} {
		if _, ok := startProps[k]; !ok {
			t.Fatalf("eval_url_start schema missing %q: %+v", k, startProps)
		}
	}
	modeProp, _ := startProps["mode"].(M)
	enumVals, _ := modeProp["enum"].([]any)
	enumParts := make([]string, len(enumVals))
	for i, v := range enumVals {
		enumParts[i], _ = v.(string)
	}
	if strings.Join(enumParts, ",") != "download,run,eval" {
		t.Fatalf("eval_url_start mode enum = %#v", modeProp["enum"])
	}
	if req, _ := startTool.InputSchema["required"].([]any); len(req) != 1 || req[0] != "source_url" {
		t.Fatalf("eval_url_start required = %#v, want [source_url]", startTool.InputSchema["required"])
	}
	if startTool.Annotations.ReadOnlyHint == nil || *startTool.Annotations.ReadOnlyHint || startTool.Annotations.OpenWorldHint == nil || !*startTool.Annotations.OpenWorldHint {
		t.Fatalf("eval_url_start bad annotations: %+v", startTool.Annotations)
	}
}

func TestModelResolveURLReturnsFullInspectResult(t *testing.T) {
	newFakeHFServer(t, "TestOrg/TestRepo", "model.gguf", 4)
	svc := newTestCoreService(t)
	h := NewHandler(svc)
	out, isErr := callTool(t, h, "model_resolve_url", M{"url": "https://huggingface.co/TestOrg/TestRepo/blob/main/model.gguf"})
	if isErr {
		t.Fatalf("model_resolve_url failed: %+v", out)
	}
	pinned := "https://huggingface.co/TestOrg/TestRepo/blob/" + testURLRevision + "/model.gguf"
	if out["pinned_url"] != pinned || out["revision"] != testURLRevision || out["platform"] != "huggingface" || out["repository"] != "TestOrg/TestRepo" {
		t.Fatalf("unexpected resolve metadata: %+v", out)
	}
	if dl, _ := out["download_url"].(string); !strings.Contains(dl, "/TestOrg/TestRepo/resolve/"+testURLRevision+"/model.gguf") {
		t.Fatalf("unexpected download_url: %q", dl)
	}
	if out["filename"] != "model.gguf" || out["bytes"] != float64(4) {
		t.Fatalf("unexpected filename/bytes: %+v", out)
	}
	for _, k := range []string{"definition", "source_url", "already_pinned", "needs_variant_select", "variants", "recommended_variant", "security", "engine", "suites", "human_summary", "next_command", "model_requests_sent"} {
		if _, ok := out[k]; !ok {
			t.Fatalf("model_resolve_url missing field %q: %+v", k, out)
		}
	}
	variants, _ := out["variants"].([]any)
	if len(variants) != 1 {
		t.Fatalf("variants = %+v, want 1", out["variants"])
	}
	variant, _ := variants[0].(M)
	if variant["filename"] != "model.gguf" || variant["pinned_url"] != pinned || variant["id"] != out["recommended_variant"] {
		t.Fatalf("unexpected variant: %+v", variant)
	}
	security, _ := out["security"].(M)
	if security["verdict"] != "pass" || security["can_override"] != true {
		t.Fatalf("unexpected security: %+v", security)
	}
	suites, _ := out["suites"].(M)
	selected, _ := suites["selected"].([]any)
	available, _ := suites["available"].([]any)
	if len(selected) != 1 || selected[0] != "zh-core" || suites["default"] != "zh-core" || len(available) == 0 {
		t.Fatalf("unexpected suites: %+v", suites)
	}
	if summary, _ := out["human_summary"].(string); !strings.Contains(summary, "TestOrg/TestRepo") || !strings.Contains(summary, "zh-core") {
		t.Fatalf("unexpected human_summary: %q", summary)
	}
	if cmd, _ := out["next_command"].(string); !strings.Contains(cmd, pinned) || !strings.Contains(cmd, "--suite zh-core") {
		t.Fatalf("unexpected next_command: %q", cmd)
	}
	engine, _ := out["engine"].(M)
	if engine["family"] == nil || len(engine) == 0 {
		t.Fatalf("unexpected engine: %+v", engine)
	}
}

func TestModelResolveURLPassesThroughBlockedInspectResult(t *testing.T) {
	setBlockedRepoPolicy(t, "BlockedOrg/BlockedRepo")
	svc := newTestCoreService(t)
	h := NewHandler(svc)
	url := "https://huggingface.co/BlockedOrg/BlockedRepo/blob/" + testURLRevision + "/model.gguf"
	out, isErr := callTool(t, h, "model_resolve_url", M{"url": url})
	if isErr {
		t.Fatalf("blocked preflight must pass through as a result: %+v", out)
	}
	if out["pinned_url"] != url || out["revision"] != testURLRevision || out["filename"] != "model.gguf" {
		t.Fatalf("blocked passthrough metadata mismatch: %+v", out)
	}
	security, _ := out["security"].(M)
	if security["verdict"] != "block" || security["can_override"] != false {
		t.Fatalf("expected non-overridable block, got %+v", security)
	}
	if summary, _ := out["human_summary"].(string); !strings.Contains(summary, "block") || !strings.Contains(summary, "不可覆盖") {
		t.Fatalf("unexpected blocked human_summary: %q", summary)
	}
	if _, hasNext := out["next_command"]; hasNext {
		t.Fatalf("blocked preflight must not emit next_command: %+v", out["next_command"])
	}
	suites, _ := out["suites"].(M)
	if selected, _ := suites["selected"].([]any); len(selected) != 1 || selected[0] != "zh-core" {
		t.Fatalf("unexpected blocked suites: %+v", suites)
	}
}

func TestEvalURLStartBlocksAndRejectsInvalidRequests(t *testing.T) {
	setBlockedRepoPolicy(t, "BlockedOrg/BlockedRepo")
	svc := newTestCoreService(t)
	h := NewHandler(svc)
	blockedURL := "https://huggingface.co/BlockedOrg/BlockedRepo/blob/" + testURLRevision + "/model.gguf"
	res, isErr := callTool(t, h, "eval_url_start", M{"source_url": blockedURL, "mode": "download"})
	if !isErr || res["code"] != "model_security_blocked" {
		t.Fatalf("advisory block must fail with model_security_blocked, got isErr=%v res=%+v", isErr, res)
	}
	details, _ := res["details"].(M)
	if _, ok := details["security_report"]; !ok {
		t.Fatalf("blocked error missing security_report details: %+v", res)
	}
	if res, isErr := callTool(t, h, "eval_url_start", M{"source_url": blockedURL, "mode": "download", "allow_unsafe_model": true}); !isErr || res["code"] != "model_security_blocked" {
		t.Fatalf("allow_unsafe_model must never bypass an advisory, got isErr=%v res=%+v", isErr, res)
	}
	if res, isErr := callTool(t, h, "eval_url_start", M{"mode": "download"}); !isErr || res["code"] != "invalid_request" {
		t.Fatalf("empty source_url must be rejected, got isErr=%v res=%+v", isErr, res)
	}
	if res, isErr := callTool(t, h, "eval_url_start", M{"source_url": blockedURL, "mode": "download", "token_env": "BAD-NAME"}); !isErr || res["code"] != "invalid_request" {
		t.Fatalf("invalid token_env must be rejected, got isErr=%v res=%+v", isErr, res)
	}
	if res, isErr := callTool(t, h, "eval_url_start", M{"source_url": blockedURL, "mode": "legacy"}); !isErr || res["code"] != "invalid_request" {
		t.Fatalf("invalid mode must be rejected, got isErr=%v res=%+v", isErr, res)
	}
}

func TestEvalURLStartStartsWithDefaultSuite(t *testing.T) {
	newFakeHFServer(t, "TestOrg/TestRepo", "model.gguf", 4)
	var (
		captureMu      sync.Mutex
		capturedSource string
	)
	t.Cleanup(core.SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		captureMu.Lock()
		capturedSource = opts.Source
		captureMu.Unlock()
		if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(opts.OutDir, "model.gguf"), []byte("GGUF"), 0o600); err != nil {
			return nil, err
		}
		return map[string]any{"bytes": int64(4), "sha256": strings.Repeat("b", 64)}, nil
	}))
	svc := newTestCoreService(t)
	h := NewHandler(svc)
	out, isErr := callTool(t, h, "eval_url_start", M{
		"source_url": "https://huggingface.co/TestOrg/TestRepo/blob/main/model.gguf",
		"mode":       "download",
		"out_name":   "url-eval-mcp-test",
	})
	if isErr {
		t.Fatalf("eval_url_start failed: %+v", out)
	}
	if suites, _ := out["suites"].([]any); len(suites) != 1 || suites[0] != "zh-core" {
		t.Fatalf("default suites = %+v, want [zh-core]", out["suites"])
	}
	if out["node_id"] != "local" || out["mode"] != "download" || out["follow_up_pending"] != false {
		t.Fatalf("unexpected eval_url_start result: %+v", out)
	}
	inspect, _ := out["inspect"].(M)
	pinned := "https://huggingface.co/TestOrg/TestRepo/blob/" + testURLRevision + "/model.gguf"
	if inspect["pinned_url"] != pinned || inspect["revision"] != testURLRevision {
		t.Fatalf("unexpected inspect result: %+v", inspect)
	}
	selected, _ := out["selected_variant"].(M)
	if selected["filename"] != "model.gguf" || selected["pinned_url"] != pinned {
		t.Fatalf("unexpected selected_variant: %+v", selected)
	}
	task, _ := out["download_task"].(M)
	taskID, _ := task["task_id"].(string)
	if taskID == "" || task["source_url"] != pinned {
		t.Fatalf("download task not created from pinned URL: task=%+v", task)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		state := ""
		for _, d := range svc.Downloads() {
			if d.TaskId == taskID {
				state = d.State
			}
		}
		if state == "done" {
			break
		}
		if state == "failed" || state == "cancelled" {
			t.Fatalf("download task ended in state %s", state)
		}
		if time.Now().After(deadline) {
			t.Fatalf("download task did not finish, last state=%q", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
	captureMu.Lock()
	gotSource := capturedSource
	captureMu.Unlock()
	if gotSource != pinned {
		t.Fatalf("download task not started from pinned URL: source=%q want=%q", gotSource, pinned)
	}
}
