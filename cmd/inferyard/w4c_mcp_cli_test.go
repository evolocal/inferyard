package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/matrix"
)

func TestW4cMCPRealBinaryStdioLifecycle(t *testing.T) {
	bin := buildW4cCLI(t)
	tmp := t.TempDir()

	cmd := exec.Command(bin, "mcp")
	cmd.Env = append(os.Environ(), "INFERYARD_NO_DAEMON=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start mcp: %v", err)
	}
	defer func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReader(stdout)
	rpc := func(id int, method string, params map[string]any) map[string]any {
		t.Helper()
		msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
		if params != nil {
			msg["params"] = params
		}
		raw, _ := json.Marshal(msg)
		if _, err := stdin.Write(append(raw, '\n')); err != nil {
			t.Fatalf("write rpc %s: %v", method, err)
		}
		lineCh := make(chan string, 1)
		errCh := make(chan error, 1)
		go func() {
			line, rErr := reader.ReadString('\n')
			if rErr != nil {
				errCh <- rErr
				return
			}
			lineCh <- line
		}()
		select {
		case line := <-lineCh:
			var resp map[string]any
			if err := json.Unmarshal([]byte(line), &resp); err != nil {
				t.Fatalf("parse rpc %s reply %q: %v", method, line, err)
			}
			return resp
		case rErr := <-errCh:
			t.Fatalf("read rpc %s failed: %v (stderr=%s)", method, rErr, stderrBuf.String())
		case <-time.After(15 * time.Second):
			t.Fatalf("rpc %s timed out (stderr=%s)", method, stderrBuf.String())
		}
		return nil
	}

	initResp := rpc(1, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}})
	initRes := initResp["result"].(map[string]any)
	if initRes["protocolVersion"] != "2024-11-05" || initRes["serverInfo"].(map[string]any)["name"] != "inferyard" {
		t.Fatalf("unexpected initialize: %+v", initRes)
	}

	listResp := rpc(2, "tools/list", nil)
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 4 {
		t.Fatalf("expected exactly 4 tools, got %d", len(tools))
	}

	schResp := rpc(3, "tools/call", map[string]any{"name": "schema", "arguments": map[string]any{"name": "matrix_summary"}})
	schRes := schResp["result"].(map[string]any)
	if schRes["isError"] == true {
		t.Fatalf("schema error: %+v", schRes)
	}

	badPlan := w4cSamplePlan("0.0.0-mismatch")
	valBad := rpc(4, "tools/call", map[string]any{"name": "matrix_validate", "arguments": map[string]any{"plan": badPlan}})
	valBadSC := valBad["result"].(map[string]any)["structuredContent"].(map[string]any)
	if valBadSC["valid"] != false {
		t.Fatalf("expected invalid version_mismatch, got %+v", valBadSC)
	}

	plan := w4cSamplePlan(version)
	planPath := filepath.Join(tmp, "mcp-plan.json")
	planRaw, _ := json.Marshal(plan)
	_ = os.WriteFile(planPath, planRaw, 0o644)
	outDir := filepath.Join(tmp, "mcp-out")
	seedTerminalResumeDir(t, outDir, plan)

	lk, err := matrix.AcquireOutputLock(outDir, 0)
	if err != nil {
		t.Fatalf("AcquireOutputLock: %v", err)
	}
	dup := rpc(5, "tools/call", map[string]any{"name": "matrix_start", "arguments": map[string]any{"plan_path": planPath, "out": outDir}})
	dupRes := dup["result"].(map[string]any)
	if dupRes["isError"] != true || !strings.Contains(dupRes["content"].([]any)[0].(map[string]any)["text"].(string), "matrix_already_running") {
		_ = lk.Release()
		t.Fatalf("expected matrix_already_running, got %+v", dupRes)
	}
	_ = lk.Release()

	started := rpc(6, "tools/call", map[string]any{"name": "matrix_start", "arguments": map[string]any{"plan_path": planPath, "out": outDir}})
	startRes := started["result"].(map[string]any)
	if startRes["isError"] == true {
		t.Fatalf("matrix_start failed: %+v", startRes)
	}

	deadline := time.Now().Add(15 * time.Second)
	var statusSC map[string]any
	for time.Now().Before(deadline) {
		st := rpc(7, "tools/call", map[string]any{"name": "matrix_status", "arguments": map[string]any{"out": outDir}})
		statusSC = st["result"].(map[string]any)["structuredContent"].(map[string]any)
		if statusSC["running"] == false && statusSC["summary"] != nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if statusSC["running"] != false || statusSC["summary"] == nil {
		t.Fatalf("expected completed matrix_status with summary, got %+v", statusSC)
	}
	if statusSC["summary"].(map[string]any)["status"] != "partial" {
		t.Fatalf("expected partial summary status, got %+v", statusSC["summary"])
	}
}
