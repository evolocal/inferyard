package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/hostlock"
	"inferyard/internal/matrix"
	"inferyard/internal/platforms"
)

func w4cSamplePlan(ver string) M {
	return M{"schema_version": 3, "run_id": "mcp-e2e", "node": "ci", "expected_version": ver, "suite": "zh-svg-pelican", "reasoning_mode": "off", "groups": S{M{"id": "g1", "engines": S{M{"name": "E", "path": "/nonexistent/llama-server", "family": "llama-cpp"}}, "models": S{M{"name": "M", "path": "/nonexistent/m.gguf"}}, "context_sizes": S{4096}, "variants": S{M{"label": "base", "args": S{}}}}}}
}

func seedTerminalResumeDir(t *testing.T, outDir string, plan M) {
	t.Helper()
	writeJSONFile(t, filepath.Join(outDir, "matrix-plan.json"), plan)
	writeJSONFile(t, filepath.Join(outDir, "state.json"), M{"started_at": "2026-01-01T00:00:00+00:00", "smoke": M{}, "trials": M{"g1--e0m0--c4096--base": M{"trial_id": "g1--e0m0--c4096--base", "group": "g1", "engine": "E", "model": "M", "context_size": 4096, "variant": "base", "extra_args": S{}, "suite": "zh-svg-pelican", "status": "smoke_blocked", "reason": "smoke_below_threshold", "passed": nil, "total": nil, "decode_tokens_per_second": nil, "output_tokens_per_second": nil, "speed_metric": nil, "below_speed_floor": nil, "peak_rss_bytes": nil, "run_path": nil}}})
}

func TestW4cMatrixCLIContractErrorsAndPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin, tmp := sharedInferyardBin(t), t.TempDir()
	for _, argv := range [][]string{{"matrix", "--help"}, {"matrix", "run", "-h"}, {"mcp", "--help"}} {
		c, out, _ := runCLICmd(t, bin, nil, argv...)
		want(t, c == 0 && strings.Contains(out, "usage:"), "%v: %d %q", argv, c, out)
	}
	c, _, _ := runCLICmd(t, bin, nil, "matrix")
	want(t, c == 2, "bare matrix: %d", c)
	badPlan, badPath := w4cSamplePlan(version), filepath.Join(tmp, "bad.json")
	badPlan["groups"].(S)[0].(M)["variants"] = S{M{"label": "evil", "args": S{"--api-key", "sk-topsecret"}}}
	writeJSONFile(t, badPath, badPlan)
	c, o, e := runCLICmd(t, bin, nil, "matrix", "run", "--plan", badPath, "--out", filepath.Join(tmp, "bad-out"))
	want(t, c == 2 && !strings.Contains(o+e, "sk-topsecret"), "credential plan: %d %q %q", c, o, e)
	spacedDir := filepath.Join(tmp, " spaced dir")
	plan, planPath, outDir := w4cSamplePlan(version), filepath.Join(spacedDir, " plan.json"), filepath.Join(spacedDir, " out")
	writeJSONFile(t, planPath, plan)
	seedTerminalResumeDir(t, outDir, plan)
	c, stdout, stderr := runCLICmd(t, bin, []string{matrix.StartTokenEnv + "=tok123"}, "matrix", "run", "--plan", planPath, "--out", outDir, "--json")
	env := decodeJSONEnv(t, stdout)
	want(t, c == 3 && strings.Contains(stderr, "[matrix] started token=tok123 pid=") && env["command"] == "matrix run" && env["status"] == "partial" && strings.HasSuffix(env["evidence_dir"].(string), " out"), "resumed matrix: %d %q %+v", c, stderr, env)
	c, _, _ = runCLICmd(t, bin, nil, "matrix", "run", "--plan", planPath, "--out", outDir, "--prune-raw=false")
	want(t, c == 2, "--prune-raw=false: %d", c)
	c, stdout, _ = runCLICmd(t, bin, nil, "matrix", "run", "--plan", planPath, "--out", outDir, "--prune-raw", "--json")
	det := decodeJSONEnv(t, stdout)["details"].(M)
	want(t, c == 3 && det["pruned_raw"] == false && det["prune_skipped_reason"] == "matrix_incomplete", "prune partial: %d %+v", c, det)
}

func TestW4cMCPRealBinaryStdioLifecycle(t *testing.T) {
	bin, tmp := sharedInferyardBin(t), t.TempDir()
	cmd := exec.Command(bin, "mcp")
	cmd.Env = append(os.Environ(), "INFERYARD_NO_DAEMON=1")
	stdin, stdout := must(cmd.StdinPipe())(t), must(cmd.StdoutPipe())(t)
	var stderrBuf syncBuffer
	cmd.Stderr = &stderrBuf
	noErr(t, cmd.Start())
	killTimer := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
	defer func() { killTimer.Stop(); _ = stdin.Close(); _ = cmd.Wait() }()
	reader := bufio.NewReader(stdout)
	rpc := func(id int, method string, params M) M {
		t.Helper()
		msg := M{"jsonrpc": "2.0", "id": id, "method": method}
		if params != nil {
			msg["params"] = params
		}
		_, err := stdin.Write(append(must(json.Marshal(msg))(t), '\n'))
		noErr(t, err)
		line, err := reader.ReadString('\n')
		want(t, err == nil, "read %s: %v (stderr=%s)", method, err, stderrBuf.String())
		return decodeJSONEnv(t, line)["result"].(M)
	}
	call := func(id int, name string, args M) M { return rpc(id, "tools/call", M{"name": name, "arguments": args}) }
	r := rpc(1, "initialize", M{"protocolVersion": "2024-11-05", "capabilities": M{}})
	want(t, r["protocolVersion"] == "2024-11-05" && r["serverInfo"].(M)["name"] == "inferyard", "initialize: %+v", r)
	want(t, len(rpc(2, "tools/list", nil)["tools"].(S)) == 4 && call(3, "schema", M{"name": "matrix_summary"})["isError"] != true && call(4, "matrix_validate", M{"plan": w4cSamplePlan("0.0.0-mismatch")})["structuredContent"].(M)["valid"] == false, "tools/list/schema/validate failed")
	plan, planPath, outDir := w4cSamplePlan(version), filepath.Join(tmp, "mcp-plan.json"), filepath.Join(tmp, "mcp-out")
	writeJSONFile(t, planPath, plan)
	seedTerminalResumeDir(t, outDir, plan)
	lk := must(matrix.AcquireOutputLock(outDir, 0))(t)
	dupRes := call(5, "matrix_start", M{"plan_path": planPath, "out": outDir})
	_ = lk.Release()
	want(t, dupRes["isError"] == true && strings.Contains(dupRes["content"].(S)[0].(M)["text"].(string), "matrix_already_running"), "dup: %+v", dupRes)
	want(t, call(6, "matrix_start", M{"plan_path": planPath, "out": outDir})["isError"] != true, "matrix_start failed")
	var st M
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if st = call(7, "matrix_status", M{"out": outDir})["structuredContent"].(M); st["running"] == false && st["summary"] != nil {
			break
		}
	}
	want(t, st["running"] == false && st["summary"] != nil && st["summary"].(M)["status"] == "partial", "matrix_status: %+v", st)
}

func TestW4cReviewMatrixHostLockDirBlockedBeforeTrial(t *testing.T) {
	bin, tmp := sharedInferyardBin(t), t.TempDir()
	if r, err := filepath.EvalSymlinks(tmp); err == nil {
		tmp = r
	}
	lockDir, pid := filepath.Join(tmp, "isolated-lock"), os.Getpid()
	noErr(t, os.MkdirAll(lockDir, 0o700))
	lk := must(hostlock.Acquire(filepath.Join(lockDir, hostlock.LockFileName), filepath.Join(lockDir, hostlock.StateFileName)))(t)
	_, err := lk.MarkDirty("prior-live-run", "http://127.0.0.1:48123", int64(pid), must(platforms.ProcessStartTicks(pid))(t), "req-1", "run")
	_ = lk.Release()
	noErr(t, err)
	planPath := filepath.Join(tmp, "dirty-plan.json")
	writeJSONFile(t, planPath, M{"schema_version": 3, "run_id": "w4c-dirty-lock-check", "node": "review-node", "expected_version": matrix.DefaultVersion, "suite": "zh-core", "reasoning_mode": "off", "groups": S{M{"id": "g1", "engines": S{M{"name": "Missing", "path": filepath.Join(tmp, "missing-llama"), "family": "llama-cpp"}}, "models": S{M{"name": "M", "path": filepath.Join(tmp, "missing.gguf")}}, "context_sizes": S{4096}}}})
	c, out, stderr := runCLICmd(t, bin, []string{"INFERYARD_NO_DAEMON=1", "INFERYARD_HOST_LOCK_DIR=" + lockDir}, "matrix", "run", "--plan", planPath, "--out", filepath.Join(tmp, "matrix-out"))
	env := decodeJSONEnv(t, out)
	lims := stringSliceFromAny(env["limitations"])
	want(t, c == 2 && env["status"] == "blocked" && len(lims) == 1 && lims[0] == "host_lock_dirty", "expected 2/host_lock_dirty: %d %s %s", c, stderr, out)
	want(t, decodeJSONEnv(t, string(must(os.ReadFile(env["details"].(M)["summary"].(string)))(t)))["blocked_reason"] == "host_lock_dirty", "matrix-summary.json")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
