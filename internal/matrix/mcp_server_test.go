package matrix

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mcpSamplePlan(overrides map[string]any) map[string]any {
	plan := map[string]any{
		"schema_version": 3,
		"run_id":         "mx-mcp",
		"node":           "n",
		"suite":          "zh-core",
		"groups": []any{
			map[string]any{
				"id":            "g1",
				"engines":       []any{map[string]any{"name": "E", "path": "/e/llama-server"}},
				"models":        []any{map[string]any{"name": "M", "path": "/m/m.gguf"}},
				"context_sizes": []any{4096, 8192},
			},
		},
	}
	for k, v := range overrides {
		plan[k] = v
	}
	return plan
}

func runMCPSession(t *testing.T, srv *MCPServer, messages ...any) []map[string]any {
	t.Helper()
	var in bytes.Buffer
	for _, msg := range messages {
		raw, err := json.Marshal(msg)
		if err != nil {
			t.Fatalf("marshal msg: %v", err)
		}
		in.Write(raw)
		in.WriteByte('\n')
	}
	var out bytes.Buffer
	if err := srv.Serve(&in, &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if strings.TrimSpace(out.String()) == "" {
		return nil
	}
	replies := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var doc map[string]any
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			t.Fatalf("decode reply %q: %v", line, err)
		}
		replies = append(replies, doc)
	}
	return replies
}

func callMCPTool(t *testing.T, srv *MCPServer, name string, args map[string]any) map[string]any {
	t.Helper()
	replies := runMCPSession(t, srv, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	})
	if len(replies) != 1 {
		t.Fatalf("expected 1 reply, got %d", len(replies))
	}
	return asMap(replies[0]["result"])
}

type fakeSpawnedChild struct {
	pid      int
	exited   bool
	exitCode int
}

func (f *fakeSpawnedChild) PID() int             { return f.pid }
func (f *fakeSpawnedChild) Poll() (bool, int)    { return f.exited, f.exitCode }

func TestMCPSchemaValidateAndSecretRedaction(t *testing.T) {
	srv := NewMCPServer(DefaultVersion)
	sch := callMCPTool(t, srv, "schema", map[string]any{"name": "matrix_plan"})
	if asMap(sch["structuredContent"])["type"] != "object" {
		t.Fatalf("unexpected schema response: %+v", sch)
	}
	badSch := callMCPTool(t, srv, "schema", map[string]any{"name": "bundle"})
	if badSch["isError"] != true {
		t.Fatalf("expected error for unsupported schema name, got %+v", badSch)
	}

	val := callMCPTool(t, srv, "matrix_validate", map[string]any{"plan": mcpSamplePlan(nil)})
	sc := asMap(val["structuredContent"])
	if sc["valid"] != true || int(sc["trial_count"].(float64)) != 2 {
		t.Fatalf("unexpected validate result: %+v", sc)
	}
	stale := callMCPTool(t, srv, "matrix_validate", map[string]any{"plan": mcpSamplePlan(map[string]any{"expected_version": "0.0.0"})})
	if probs := asMap(stale["structuredContent"])["problems"].([]any); len(probs) != 1 || probs[0] != "version_mismatch" {
		t.Fatalf("expected version_mismatch, got %+v", stale)
	}

	credPlan := mcpSamplePlan(nil)
	credPlan["groups"].([]any)[0].(map[string]any)["variants"] = []any{
		map[string]any{"label": "bad", "args": []any{"--api-key", "sk-secret"}},
	}
	credRes := callMCPTool(t, srv, "matrix_validate", map[string]any{"plan": credPlan})
	text := asString(asMap(credRes["content"].([]any)[0])["text"])
	if credRes["isError"] != true || strings.Contains(text, "sk-secret") {
		t.Fatalf("expected redacted credential error, got %+v", credRes)
	}
}

func TestMCPStartLockGuardEarlyExitAndStatusScoping(t *testing.T) {
	tmp := t.TempDir()
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), mcpSamplePlan(nil))
	outDir := filepath.Join(tmp, "out")

	srv := NewMCPServer(DefaultVersion)
	srv.Tools.PollInterval = 10 * time.Millisecond
	var heldLock *OutputLock
	var spawnedArgv []string
	srv.Tools.Spawn = func(argv []string, logFile *os.File, token string) (SpawnedProcess, error) {
		spawnedArgv = append([]string(nil), argv...)
		var err error
		heldLock, err = AcquireOutputLock(outDir, 0)
		if err != nil {
			return nil, err
		}
		_, _ = logFile.WriteString(StartedMarker + " token=" + token + " pid=4242\n")
		_ = logFile.Sync()
		return &fakeSpawnedChild{pid: 4242}, nil
	}
	defer func() {
		if heldLock != nil {
			_ = heldLock.Release()
		}
	}()

	started := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outDir})
	if started["isError"] == true || int(asMap(started["structuredContent"])["pid"].(float64)) != 4242 {
		t.Fatalf("unexpected start result: %+v", started)
	}
	if len(spawnedArgv) < 7 || spawnedArgv[1] != "matrix" || spawnedArgv[2] != "run" {
		t.Fatalf("unexpected spawned argv: %v", spawnedArgv)
	}
	dup := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outDir})
	if dup["isError"] != true || asString(asMap(dup["content"].([]any)[0])["text"]) != "matrix_already_running" {
		t.Fatalf("expected matrix_already_running, got %+v", dup)
	}
	stRunning := callMCPTool(t, srv, "matrix_status", map[string]any{"out": outDir})
	if asMap(stRunning["structuredContent"])["running"] != true || asMap(stRunning["structuredContent"])["outcome"] != "running" {
		t.Fatalf("expected running status, got %+v", stRunning)
	}
	_ = heldLock.Release()
	heldLock = nil

	// Early exit with exit code 2 surfaces limitation.
	outEarly := filepath.Join(tmp, "early")
	srv.Tools.Spawn = func(_ []string, logFile *os.File, _ string) (SpawnedProcess, error) {
		_, _ = logFile.WriteString(`{"command":"matrix run","status":"blocked","limitations":["output_not_empty"]}` + "\n")
		_ = logFile.Sync()
		return &fakeSpawnedChild{pid: 55, exited: true, exitCode: 2}, nil
	}
	earlyRes := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": outEarly})
	if earlyRes["isError"] != true || asString(asMap(earlyRes["content"].([]any)[0])["text"]) != "output_not_empty" {
		t.Fatalf("expected output_not_empty, got %+v", earlyRes)
	}

	// Unconfirmed start times out cleanly.
	srv.Tools.StartTimeout = 80 * time.Millisecond
	srv.Tools.Spawn = func(_ []string, _ *os.File, _ string) (SpawnedProcess, error) {
		return &fakeSpawnedChild{pid: 66}, nil
	}
	unconf := callMCPTool(t, srv, "matrix_start", map[string]any{"plan_path": planPath, "out": filepath.Join(tmp, "unconf")})
	if unconf["isError"] != true || !strings.Contains(asString(asMap(unconf["content"].([]any)[0])["text"]), "matrix_start_unconfirmed") {
		t.Fatalf("expected matrix_start_unconfirmed, got %+v", unconf)
	}

	// Status attempt scoping + bounded large-log backward scan.
	outStatus := filepath.Join(tmp, "status-dir")
	if stNil := callMCPTool(t, srv, "matrix_status", map[string]any{"out": outStatus}); asMap(stNil["structuredContent"])["outcome"] != nil {
		t.Fatalf("expected nil outcome for absent dir, got %+v", stNil)
	}
	if _, err := os.Stat(outStatus); !os.IsNotExist(err) {
		t.Fatal("matrix_status must not create missing dir")
	}
	_ = os.MkdirAll(outStatus, 0o755)
	writeJSONTestFile(t, filepath.Join(outStatus, "matrix-summary.json"), map[string]any{"status": "complete"})
	writeJSONTestFile(t, filepath.Join(outStatus, "state.json"), map[string]any{
		"trials": map[string]any{"a": map[string]any{"status": "done"}, "b": map[string]any{"status": "pending"}},
	})
	doneLine := `{"command":"matrix run","status":"complete","details":{"summary":"/other/matrix-summary.json"}}`
	dupLine := `{"command":"matrix run","status":"blocked","limitations":["matrix_already_running"]}`
	_ = os.WriteFile(filepath.Join(outStatus, MatrixLogFile), []byte(StartedMarker+" token=a pid=1\n"+doneLine+"\n"+dupLine+"\n"), 0o644)
	st1 := asMap(callMCPTool(t, srv, "matrix_status", map[string]any{"out": outStatus})["structuredContent"])
	if st1["outcome"] != "complete" || asMap(st1["summary"])["status"] != "complete" {
		t.Fatalf("expected scoped complete status, got %+v", st1)
	}
	// New attempt without result -> stopped_without_result & nil summary.
	_ = os.WriteFile(filepath.Join(outStatus, MatrixLogFile), []byte(StartedMarker+" token=a pid=1\n"+doneLine+"\n"+StartedMarker+" token=b pid=2\n[matrix] run b\n"), 0o644)
	st2 := asMap(callMCPTool(t, srv, "matrix_status", map[string]any{"out": outStatus})["structuredContent"])
	if st2["outcome"] != "stopped_without_result" || st2["result"] != nil || st2["summary"] != nil {
		t.Fatalf("expected stopped_without_result, got %+v", st2)
	}

	// Log > 256 KiB with STARTED_MARKER ~300 KiB before EOF still resolved by backward scan.
	bigLog := bytes.NewBufferString(StartedMarker + " token=big pid=9\n")
	pad := strings.Repeat("x", 1023) + "\n"
	for i := 0; i < 320; i++ {
		bigLog.WriteString(pad)
	}
	bigLog.WriteString(doneLine + "\n")
	_ = os.WriteFile(filepath.Join(outStatus, MatrixLogFile), bigLog.Bytes(), 0o644)
	st3 := asMap(callMCPTool(t, srv, "matrix_status", map[string]any{"out": outStatus})["structuredContent"])
	if st3["outcome"] != "complete" || asMap(st3["summary"])["status"] != "complete" {
		t.Fatalf("expected backward scan to resolve complete outcome, got %+v", st3)
	}
}
