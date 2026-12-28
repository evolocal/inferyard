package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
)

func mcpSamplePlan(overrides map[string]any) map[string]any {
	plan := map[string]any{
		"schema_version": 3, "run_id": "mx-mcp", "node": "n", "suite": "zh-core",
		"groups": []any{map[string]any{
			"id": "g1", "engines": []any{map[string]any{"name": "E", "path": "/e/llama-server"}},
			"models": []any{map[string]any{"name": "M", "path": "/m/m.gguf"}}, "context_sizes": []any{4096, 8192},
		}},
	}
	for k, v := range overrides {
		plan[k] = v
	}
	return plan
}

func callMCPTool(t *testing.T, srv *MCPServer, name string, args map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": args},
	})
	var out bytes.Buffer
	if err := srv.Serve(bytes.NewReader(append(raw, '\n')), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var reply map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &reply); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	return asMap(reply["result"])
}

type fakeSpawnedChild struct {
	pid      int
	exited   bool
	exitCode int
}

func (f *fakeSpawnedChild) PID() int          { return f.pid }
func (f *fakeSpawnedChild) Poll() (bool, int) { return f.exited, f.exitCode }

func TestMCPToolsSchemaValidateStartAndStatus(t *testing.T) {
	tmp := t.TempDir()
	srv := NewMCPServer(DefaultVersion)
	srv.Tools.PollInterval = 10 * time.Millisecond

	if sch := callMCPTool(t, srv, "schema", map[string]any{"name": "matrix_plan"}); asMap(sch["structuredContent"])["type"] != "object" {
		t.Fatalf("unexpected schema: %+v", sch)
	}
	if bad := callMCPTool(t, srv, "schema", map[string]any{"name": "bundle"}); bad["isError"] != true {
		t.Fatalf("expected schema error: %+v", bad)
	}
	if val := asMap(callMCPTool(t, srv, "matrix_validate", map[string]any{"plan": mcpSamplePlan(nil)})["structuredContent"]); val["valid"] != true || int(val["trial_count"].(float64)) != 2 {
		t.Fatalf("unexpected validate: %+v", val)
	}
	credPlan := mcpSamplePlan(nil)
	credPlan["groups"].([]any)[0].(map[string]any)["variants"] = []any{map[string]any{"label": "bad", "args": []any{"--api-key", "sk-secret"}}}
	credRes := callMCPTool(t, srv, "matrix_validate", map[string]any{"plan": credPlan})
	if credRes["isError"] != true || strings.Contains(asString(asMap(credRes["content"].([]any)[0])["text"]), "sk-secret") {
		t.Fatalf("expected redacted credential error, got %+v", credRes)
	}

	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), mcpSamplePlan(nil))
	outDir := filepath.Join(tmp, "out")
	var heldLock *OutputLock
	srv.Tools.Spawn = func(_ []string, logFile *os.File, token string) (SpawnedProcess, error) {
		var err error
		if heldLock, err = AcquireOutputLock(outDir, 0); err != nil {
			return nil, err
		}
		_, _ = logFile.WriteString(StartedMarker + " token=" + token + " pid=4242\n")
		return &fakeSpawnedChild{pid: 4242}, nil
	}
	defer func() {
		if heldLock != nil {
			_ = heldLock.Release()
		}
	}()

	if started := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outDir}); started["isError"] == true {
		t.Fatalf("matrix_start failed: %+v", started)
	}
	if dup := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outDir}); dup["isError"] != true || asString(asMap(dup["content"].([]any)[0])["text"]) != "matrix_already_running" {
		t.Fatalf("expected matrix_already_running, got %+v", dup)
	}
	if stRun := asMap(callMCPTool(t, srv, "matrix_status", map[string]any{"out": outDir})["structuredContent"]); stRun["running"] != true || stRun["outcome"] != "running" {
		t.Fatalf("expected running status, got %+v", stRun)
	}
	_ = heldLock.Release()
	heldLock = nil

	srv.Tools.Spawn = func(_ []string, logFile *os.File, _ string) (SpawnedProcess, error) {
		_, _ = logFile.WriteString(`{"command":"matrix run","status":"blocked","limitations":["output_not_empty"]}` + "\n")
		return &fakeSpawnedChild{pid: 55, exited: true, exitCode: 2}, nil
	}
	if early := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": filepath.Join(tmp, "early")}); early["isError"] != true || asString(asMap(early["content"].([]any)[0])["text"]) != "output_not_empty" {
		t.Fatalf("expected output_not_empty, got %+v", early)
	}
	srv.Tools.StartTimeout = 50 * time.Millisecond
	srv.Tools.Spawn = func(_ []string, _ *os.File, _ string) (SpawnedProcess, error) { return &fakeSpawnedChild{pid: 66}, nil }
	if unconf := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": filepath.Join(tmp, "unconf")}); unconf["isError"] != true {
		t.Fatalf("expected matrix_start_unconfirmed, got %+v", unconf)
	}

	outStatus := filepath.Join(tmp, "status-dir")
	if stNil := asMap(callMCPTool(t, srv, "matrix_status", map[string]any{"out": outStatus})["structuredContent"]); stNil["outcome"] != nil {
		t.Fatalf("expected nil outcome for absent dir, got %+v", stNil)
	}
	ms, err := openMatrixStateStore(outStatus, "mx-mcp", "sha", nil)
	if err != nil {
		t.Fatal(err)
	}
	st := newMatrixState("2026-01-01T00:00:00Z")
	st.Trials["a"] = map[string]any{"status": "done"}
	st.Trials["b"] = map[string]any{"status": "pending"}
	_ = ms.saveAll(context.Background(), "running", st, []Trial{{TrialID: "a"}, {TrialID: "b"}})
	ms.Close()

	writeJSONTestFile(t, filepath.Join(outStatus, "matrix-summary.json"), map[string]any{"status": "complete"})
	doneLine := `{"command":"matrix run","status":"complete","details":{"summary":"/other/matrix-summary.json"}}`
	bigLog := bytes.NewBufferString(StartedMarker + " token=big pid=9\n")
	for range 320 {
		bigLog.WriteString(strings.Repeat("x", 1023) + "\n")
	}
	bigLog.WriteString(doneLine + "\n")
	_ = os.WriteFile(filepath.Join(outStatus, MatrixLogFile), bigLog.Bytes(), 0o644)
	stBig := asMap(callMCPTool(t, srv, "matrix_status", map[string]any{"out": outStatus})["structuredContent"])
	prog := asMap(stBig["progress"])
	if stBig["outcome"] != "complete" || asMap(stBig["summary"])["status"] != "complete" || int(prog["done"].(float64)) != 1 || int(prog["pending"].(float64)) != 1 {
		t.Fatalf("unexpected scoped/DB status: %+v", stBig)
	}
}

func listMCPTools(t *testing.T, srv *MCPServer) map[string]map[string]any {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	var out bytes.Buffer
	if err := srv.Serve(bytes.NewReader(append(raw, '\n')), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	var reply map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &reply); err != nil {
		t.Fatalf("decode reply: %v", err)
	}
	rows, _ := asMap(reply["result"])["tools"].([]any)
	tools := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		tool := asMap(row)
		tools[asString(tool["name"])] = tool
	}
	return tools
}

func TestMCPEvalToolSchemas(t *testing.T) {
	srv := NewMCPServer(DefaultVersion)
	tools := listMCPTools(t, srv)
	inspect, eval := tools["model_inspect"], tools["eval_start"]
	if inspect == nil || eval == nil || len(tools) != 6 {
		t.Fatalf("tools/list missing eval tools: %v", tools)
	}
	inspectSchema := asMap(inspect["inputSchema"])
	inspectProps := asMap(inspectSchema["properties"])
	if req, _ := asStringSlice(inspectSchema["required"]); !slices.Equal(req, []string{"url"}) {
		t.Fatalf("model_inspect required mismatch: %v", req)
	}
	for _, key := range []string{"url", "kind", "token_env", "suites", "proxy_origin"} {
		if asMap(inspectProps[key]) == nil {
			t.Fatalf("model_inspect missing property %q", key)
		}
	}
	if kinds, _ := asStringSlice(asMap(inspectProps["kind"])["enum"]); !slices.Equal(kinds, []string{"auto", "gguf", "ninfer", "directory"}) {
		t.Fatalf("model_inspect kind enum mismatch: %v", kinds)
	}
	if suites := asMap(inspectProps["suites"]); suites["type"] != "array" || asMap(suites["items"])["type"] != "string" {
		t.Fatalf("model_inspect suites schema mismatch: %v", suites)
	}
	evalSchema := asMap(eval["inputSchema"])
	evalProps := asMap(evalSchema["properties"])
	if req, _ := asStringSlice(evalSchema["required"]); !slices.Equal(req, []string{"url", "out"}) {
		t.Fatalf("eval_start required mismatch: %v", req)
	}
	wantTypes := map[string]string{
		"url": "string", "out": "string", "suites": "array", "variant": "string", "context_size": "integer",
		"engine": "string", "token_env": "string", "skip_bench": "boolean", "allow_unsafe_model": "boolean", "prune_raw": "boolean",
	}
	for key, typ := range wantTypes {
		if got := asMap(evalProps[key])["type"]; got != typ {
			t.Fatalf("eval_start property %q type=%v want %s", key, got, typ)
		}
	}
}

func TestMCPModelInspectTool(t *testing.T) {
	srv := NewMCPServer(DefaultVersion)
	var got provisioning.ModelInspectOptions
	srv.Tools.InspectModel = func(_ context.Context, opts provisioning.ModelInspectOptions) (provisioning.ModelInspectResult, error) {
		got = opts
		return provisioning.ModelInspectResult{
			Definition: provisioning.ModelInspectDefinition, Repository: "org/model", Kind: "gguf",
			Filename: "m.gguf", HumanSummary: "安全：pass（通过）", ModelRequestsSent: 0,
		}, nil
	}
	res := callMCPTool(t, srv, "model_inspect", map[string]any{
		"url": "https://huggingface.co/org/model", "kind": "gguf", "token_env": "HF_TOKEN",
		"suites": []any{"zh-core", "zh-smoke"}, "proxy_origin": "http://127.0.0.1:7890",
	})
	if res["isError"] == true {
		t.Fatalf("model_inspect failed: %+v", res)
	}
	sc := asMap(res["structuredContent"])
	if sc["definition"] != provisioning.ModelInspectDefinition || sc["repository"] != "org/model" || sc["human_summary"] != "安全：pass（通过）" {
		t.Fatalf("unexpected inspect result: %+v", sc)
	}
	if got.URL != "https://huggingface.co/org/model" || got.Kind != "gguf" || got.TokenEnv != "HF_TOKEN" || got.ProxyOrigin != "http://127.0.0.1:7890" || !slices.Equal(got.Suites, []string{"zh-core", "zh-smoke"}) {
		t.Fatalf("unexpected inspect options: %+v", got)
	}
	_ = callMCPTool(t, srv, "model_inspect", map[string]any{"url": "https://huggingface.co/org/model"})
	if got.Kind != "auto" || !slices.Equal(got.Suites, []string{"zh-core"}) || got.TokenEnv != "" {
		t.Fatalf("expected default kind/suites, got %+v", got)
	}

	srv.Tools.InspectModel = func(_ context.Context, _ provisioning.ModelInspectOptions) (provisioning.ModelInspectResult, error) {
		return provisioning.ModelInspectResult{
			Definition: provisioning.ModelInspectDefinition, Repository: "bad/model", Kind: "gguf",
			Security:     modelguard.Report{Verdict: modelguard.VerdictBlock, Findings: []modelguard.Finding{{Code: "prompt_injection", Severity: modelguard.VerdictBlock, Subject: "README.md"}}},
			HumanSummary: "安全：block（阻断，不可覆盖）",
		}, nil
	}
	blocked := callMCPTool(t, srv, "model_inspect", map[string]any{"url": "https://huggingface.co/bad/model"})
	if blocked["isError"] == true {
		t.Fatalf("blocked inspect should pass through as result: %+v", blocked)
	}
	blockedSC := asMap(blocked["structuredContent"])
	if asMap(blockedSC["security"])["verdict"] != "block" || blockedSC["human_summary"] != "安全：block（阻断，不可覆盖）" {
		t.Fatalf("expected security block passthrough, got %+v", blockedSC)
	}

	badToken := callMCPTool(t, srv, "model_inspect", map[string]any{"url": "https://huggingface.co/org/model", "token_env": "hf_live-secret"})
	badText := asString(asMap(badToken["content"].([]any)[0])["text"])
	if badToken["isError"] != true || strings.Contains(badText, "hf_live-secret") {
		t.Fatalf("expected token_env rejection without echoing value, got %+v", badToken)
	}
	if badKind := callMCPTool(t, srv, "model_inspect", map[string]any{"url": "https://huggingface.co/org/model", "kind": "safetensors"}); badKind["isError"] != true {
		t.Fatalf("expected kind rejection, got %+v", badKind)
	}
	if missing := callMCPTool(t, srv, "model_inspect", map[string]any{}); missing["isError"] != true {
		t.Fatalf("expected url required error, got %+v", missing)
	}
}

func TestMCPEvalStartTool(t *testing.T) {
	tmp := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = resolved
	}
	srv := NewMCPServer(DefaultVersion)
	srv.Tools.Executable = func() (string, error) { return "/opt/inferyard", nil }
	var spawned [][]string
	srv.Tools.Spawn = func(argv []string, logFile *os.File, token string) (SpawnedProcess, error) {
		spawned = append(spawned, append([]string(nil), argv...))
		if token == "" {
			t.Fatalf("expected non-empty start token")
		}
		_, _ = logFile.WriteString("eval queued pid=9191\n")
		return &fakeSpawnedChild{pid: 9191}, nil
	}
	outDir := filepath.Join(tmp, "eval-out")
	url := "https://huggingface.co/org/repo"
	res := callMCPTool(t, srv, "eval_start", map[string]any{"url": url, "out": outDir})
	if res["isError"] == true {
		t.Fatalf("eval_start failed: %+v", res)
	}
	sc := asMap(res["structuredContent"])
	if sc["started"] != true || int(sc["pid"].(float64)) != 9191 || sc["out"] != outDir || sc["matrix_out"] != filepath.Join(outDir, "matrix") || sc["log"] != filepath.Join(outDir, "eval.log") || sc["url"] != url {
		t.Fatalf("unexpected eval_start result: %+v", sc)
	}
	if suites, _ := asStringSlice(sc["suites"]); !slices.Equal(suites, []string{"zh-core"}) {
		t.Fatalf("unexpected suites: %v", sc["suites"])
	}
	if want := []string{"/opt/inferyard", "eval", url, "--out", outDir, "--yes", "--suite", "zh-core"}; !slices.Equal(spawned[0], want) {
		t.Fatalf("unexpected default argv: %v", spawned[0])
	}
	if logRaw, err := os.ReadFile(filepath.Join(outDir, "eval.log")); err != nil || !strings.Contains(string(logRaw), "eval queued pid=9191") {
		t.Fatalf("expected eval log written: err=%v raw=%q", err, logRaw)
	}

	msURL := "https://www.modelscope.cn/models/org/repo/files"
	res2 := callMCPTool(t, srv, "eval_start", map[string]any{
		"url": msURL, "out": outDir, "suites": []any{"zh-core", "zh-smoke"}, "variant": "q4_k_m",
		"context_size": 8192, "engine": "llama-cpp", "token_env": "MS_TOKEN",
		"skip_bench": true, "allow_unsafe_model": true, "prune_raw": true,
	})
	if res2["isError"] == true {
		t.Fatalf("multi-suite eval_start failed: %+v", res2)
	}
	want2 := []string{"/opt/inferyard", "eval", msURL, "--out", outDir, "--yes", "--suite", "zh-core", "--suite", "zh-smoke",
		"--variant", "q4_k_m", "--context", "8192", "--engine", "llama-cpp", "--token-env", "MS_TOKEN",
		"--skip-bench", "--allow-unsafe-model", "--prune-raw"}
	if !slices.Equal(spawned[1], want2) {
		t.Fatalf("unexpected full argv: %v", spawned[1])
	}
	payload2 := asMap(res2["structuredContent"])
	wantMultiOuts := []string{filepath.Join(outDir, "matrix-zh-core"), filepath.Join(outDir, "matrix-zh-smoke")}
	if asString(payload2["matrix_out"]) != wantMultiOuts[0] {
		t.Fatalf("multi-suite matrix_out = %v, want %s", payload2["matrix_out"], wantMultiOuts[0])
	}
	gotMultiOuts, _ := asStringSlice(payload2["matrix_outs"])
	if !slices.Equal(gotMultiOuts, wantMultiOuts) {
		t.Fatalf("multi-suite matrix_outs = %v, want %v", gotMultiOuts, wantMultiOuts)
	}
	multiLock, err := AcquireOutputLock(wantMultiOuts[1], 0)
	if err != nil {
		t.Fatal(err)
	}
	dupMulti := callMCPTool(t, srv, "eval_start", map[string]any{"url": msURL, "out": outDir, "suites": []any{"zh-core", "zh-smoke"}})
	_ = multiLock.Release()
	if dupMulti["isError"] != true || asString(asMap(dupMulti["content"].([]any)[0])["text"]) != "eval_already_running" {
		t.Fatalf("expected multi-suite eval_already_running, got %+v", dupMulti)
	}

	heldLock, err := AcquireOutputLock(filepath.Join(outDir, "matrix"), 0)
	if err != nil {
		t.Fatal(err)
	}
	dup := callMCPTool(t, srv, "eval_start", map[string]any{"url": url, "out": outDir})
	_ = heldLock.Release()
	if dup["isError"] != true || asString(asMap(dup["content"].([]any)[0])["text"]) != "eval_already_running" {
		t.Fatalf("expected eval_already_running, got %+v", dup)
	}

	before := len(spawned)
	badURL := callMCPTool(t, srv, "eval_start", map[string]any{"url": "https://example.com/org/repo", "out": outDir})
	badToken := callMCPTool(t, srv, "eval_start", map[string]any{"url": url, "out": outDir, "token_env": "hf_secret-value"})
	badContext := callMCPTool(t, srv, "eval_start", map[string]any{"url": url, "out": outDir, "context_size": -1})
	if badURL["isError"] != true || badToken["isError"] != true || badContext["isError"] != true {
		t.Fatalf("expected invalid args rejected: url=%+v token=%+v ctx=%+v", badURL, badToken, badContext)
	}
	if strings.Contains(asString(asMap(badToken["content"].([]any)[0])["text"]), "hf_secret-value") {
		t.Fatalf("token value echoed: %+v", badToken)
	}
	if len(spawned) != before {
		t.Fatalf("invalid eval_start must not spawn: %v", spawned)
	}
}
