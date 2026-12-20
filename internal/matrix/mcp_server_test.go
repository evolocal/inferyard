package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

	// Early exit surfaces limitation, unconfirmed start times out.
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

	// Status reads progress from SQLite matrix.db, scopes attempts, and scans logs > 256 KiB.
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
