package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/matrix"
)

func buildW4cCLI(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "inferyard")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = filepath.Join(repoRoot(t), "cmd", "inferyard")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build inferyard CLI: %v\n%s", err, out)
	}
	return bin
}

func runCLICmd(t *testing.T, bin string, env []string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), env...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("run %v: %v", args, err)
		}
	}
	return code, outBuf.String(), errBuf.String()
}

func w4cSamplePlan(ver string) map[string]any {
	return map[string]any{
		"schema_version":   3,
		"run_id":           "mcp-e2e",
		"node":             "ci",
		"expected_version": ver,
		"suite":            "zh-svg-pelican",
		"reasoning_mode":   "off",
		"groups": []any{
			map[string]any{
				"id":            "g1",
				"engines":       []any{map[string]any{"name": "E", "path": "/nonexistent/llama-server", "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": "/nonexistent/m.gguf"}},
				"context_sizes": []any{4096},
				"variants":      []any{map[string]any{"label": "base", "args": []any{}}},
			},
		},
	}
}

func seedTerminalResumeDir(t *testing.T, outDir string, plan map[string]any) {
	t.Helper()
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planRaw, _ := json.Marshal(plan)
	if err := os.WriteFile(filepath.Join(outDir, "matrix-plan.json"), planRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	state := map[string]any{
		"started_at": "2026-01-01T00:00:00+00:00",
		"trials": map[string]any{
			"g1--e0m0--c4096--base": map[string]any{
				"trial_id":                 "g1--e0m0--c4096--base",
				"group":                    "g1",
				"engine":                   "E",
				"model":                    "M",
				"context_size":             4096,
				"variant":                  "base",
				"extra_args":               []any{},
				"suite":                    "zh-svg-pelican",
				"status":                   "smoke_blocked",
				"reason":                   "smoke_below_threshold",
				"passed":                   nil,
				"total":                    nil,
				"decode_tokens_per_second": nil,
				"output_tokens_per_second": nil,
				"speed_metric":             nil,
				"below_speed_floor":        nil,
				"peak_rss_bytes":           nil,
				"run_path":                 nil,
			},
		},
		"smoke": map[string]any{},
	}
	stateRaw, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(outDir, "state.json"), stateRaw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestW4cMatrixCLIContractErrorsAndPaths(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := buildW4cCLI(t)
	tmp := t.TempDir()

	for _, argv := range [][]string{{"matrix", "--help"}, {"matrix", "run", "-h"}, {"mcp", "--help"}} {
		code, stdout, _ := runCLICmd(t, bin, nil, argv...)
		if code != 0 || !strings.Contains(stdout, "usage:") {
			t.Fatalf("%v: expected exit 0 with usage, got code=%d stdout=%q", argv, code, stdout)
		}
	}

	code, stdout, _ := runCLICmd(t, bin, nil, "matrix")
	if code != 2 {
		t.Fatalf("bare matrix: expected exit 2, got %d (%s)", code, stdout)
	}

	badPlan := w4cSamplePlan(version)
	badPlan["groups"].([]any)[0].(map[string]any)["variants"] = []any{
		map[string]any{"label": "evil", "args": []any{"--api-key", "sk-topsecret"}},
	}
	badPath := filepath.Join(tmp, "bad.json")
	rawBad, _ := json.Marshal(badPlan)
	_ = os.WriteFile(badPath, rawBad, 0o644)
	code, stdout, stderr := runCLICmd(t, bin, nil, "matrix", "run", "--plan", badPath, "--out", filepath.Join(tmp, "bad-out"))
	if code != 2 || strings.Contains(stdout+stderr, "sk-topsecret") {
		t.Fatalf("credential plan: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	spacedDir := filepath.Join(tmp, " spaced dir")
	plan := w4cSamplePlan(version)
	planPath := filepath.Join(spacedDir, " plan.json")
	_ = os.MkdirAll(spacedDir, 0o755)
	planRaw, _ := json.Marshal(plan)
	_ = os.WriteFile(planPath, planRaw, 0o644)
	outDir := filepath.Join(spacedDir, " out")
	seedTerminalResumeDir(t, outDir, plan)

	code, stdout, stderr = runCLICmd(t, bin, []string{matrix.StartTokenEnv + "=tok123"},
		"matrix", "run", "--plan", planPath, "--out", outDir, "--json")
	if code != 3 {
		t.Fatalf("resumed matrix run: expected exit 3, got %d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "[matrix] started token=tok123 pid=") {
		t.Fatalf("missing STARTED_MARKER on stderr: %q", stderr)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &env); err != nil {
		t.Fatalf("stdout not valid JSON: %v\n%s", err, stdout)
	}
	if env["command"] != "matrix run" || env["status"] != "partial" {
		t.Fatalf("unexpected CLI envelope: %+v", env)
	}
	if !strings.HasSuffix(env["evidence_dir"].(string), " out") {
		t.Fatalf("path whitespace was trimmed: %q", env["evidence_dir"])
	}

	code, _, _ = runCLICmd(t, bin, nil, "matrix", "run", "--plan", planPath, "--out", outDir, "--prune-raw=false")
	if code != 2 {
		t.Fatalf("explicit --prune-raw=false: expected exit 2, got %d", code)
	}

	code, stdout, stderr = runCLICmd(t, bin, nil, "matrix", "run", "--plan", planPath, "--out", outDir, "--prune-raw", "--json")
	if code != 3 {
		t.Fatalf("resumed partial matrix with --prune-raw: expected exit 3, got %d\nstdout=%s\nstderr=%s", code, stdout, stderr)
	}
	var pruneEnv map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &pruneEnv); err != nil {
		t.Fatalf("decode prune stdout: %v\n%s", err, stdout)
	}
	details, _ := pruneEnv["details"].(map[string]any)
	if details["pruned_raw"] != false || details["prune_skipped_reason"] != "matrix_incomplete" {
		t.Fatalf("expected prune skipped with matrix_incomplete, got details=%+v", details)
	}
}
