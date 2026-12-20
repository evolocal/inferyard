package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/hostlock"
	"inferyard/internal/matrix"
)

func writeCleanCLIFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func decodeCleanEnvelope(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &env); err != nil {
		t.Fatalf("decode JSON envelope failed: %v\nstdout=%s", err, stdout)
	}
	return env
}

func TestCleanCLICommandContractAndGuards(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := buildW4cCLI(t)
	tmp := t.TempDir()
	lockDir := filepath.Join(tmp, "hostlock")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	baseEnv := []string{"INFERYARD_HOST_LOCK_DIR=" + lockDir}

	// 1. Help & usage include clean.
	code, stdout, _ := runCLICmd(t, bin, baseEnv, "--help")
	if code != 0 || !strings.Contains(stdout, "clean") {
		t.Fatalf("root --help missing clean: code=%d stdout=%q", code, stdout)
	}
	code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--help")
	if code != 0 || !strings.Contains(stdout, "usage: inferyard clean") {
		t.Fatalf("clean --help failed: code=%d stdout=%q", code, stdout)
	}

	// 2. Explicit false bool flags and mutually exclusive targets return exit 2.
	for _, argv := range [][]string{
		{"clean", "--dry-run=false"},
		{"clean", "--yes=false"},
		{"clean", "--json=false"},
		{"clean", "--workspace", filepath.Join(tmp, "ws"), "--matrix-dir", filepath.Join(tmp, "mx")},
	} {
		code, _, _ = runCLICmd(t, bin, baseEnv, argv...)
		if code != 2 {
			t.Fatalf("%v: expected exit 2, got %d", argv, code)
		}
	}

	// 3. Workspace dry-run, confirmation gate, and full clean preserving models/engines.
	ws := filepath.Join(tmp, "ws")
	writeCleanCLIFile(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1"}`))
	writeCleanCLIFile(t, filepath.Join(ws, "candidates", "c1", "prep.json"), []byte(`{"a":1}`))
	writeCleanCLIFile(t, filepath.Join(ws, "results", "r1", "inputs.json"), []byte(`{"b":2}`))
	writeCleanCLIFile(t, filepath.Join(ws, "models", "m1", "model.gguf"), []byte("weights"))
	writeCleanCLIFile(t, filepath.Join(ws, "engines", "e1", "llama-server"), []byte("bin"))

	code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--workspace", ws, "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("workspace dry-run expected exit 0, got %d (%s)", code, stdout)
	}
	env := decodeCleanEnvelope(t, stdout)
	details := env["details"].(map[string]any)
	if env["command"] != "clean" || env["status"] != "dry_run" || int(details["target_count"].(float64)) != 1 || int(details["removed_count"].(float64)) != 0 {
		t.Fatalf("unexpected dry-run envelope: %+v", env)
	}

	// --scope all without --yes -> confirmation_required (exit 2).
	code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--workspace", ws, "--scope", "all")
	if code != 2 {
		t.Fatalf("scope all without --yes expected exit 2, got %d (%s)", code, stdout)
	}
	env = decodeCleanEnvelope(t, stdout)
	if lims := env["limitations"].([]any); len(lims) != 1 || lims[0] != "confirmation_required" {
		t.Fatalf("expected confirmation_required, got %+v", env)
	}

	// Active host lock -> run_active (exit 2).
	lk, err := hostlock.Acquire(filepath.Join(lockDir, hostlock.LockFileName), filepath.Join(lockDir, hostlock.StateFileName))
	if err != nil {
		t.Fatalf("hostlock.Acquire: %v", err)
	}
	code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--workspace", ws, "--scope", "all", "--yes")
	_ = lk.Release()
	if code != 2 {
		t.Fatalf("active host lock expected exit 2, got %d (%s)", code, stdout)
	}
	env = decodeCleanEnvelope(t, stdout)
	if lims := env["limitations"].([]any); len(lims) != 1 || lims[0] != "run_active" {
		t.Fatalf("expected run_active, got %+v", env)
	}

	// --scope all --yes succeeds after lock release, preserves models & engines.
	code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--workspace", ws, "--scope", "all", "--yes", "--json")
	if code != 0 {
		t.Fatalf("workspace all --yes expected exit 0, got %d (%s)", code, stdout)
	}
	env = decodeCleanEnvelope(t, stdout)
	details = env["details"].(map[string]any)
	if env["status"] != "cleaned" || int(details["removed_count"].(float64)) != 2 {
		t.Fatalf("unexpected cleaned envelope: %+v", env)
	}
	if _, err := os.Stat(filepath.Join(ws, "models", "m1", "model.gguf")); err != nil {
		t.Fatalf("models must be preserved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "engines", "e1", "llama-server")); err != nil {
		t.Fatalf("engines must be preserved: %v", err)
	}

	// 4. Matrix dir incomplete rejection, active lock rejection, complete clean, and symlink rejection.
	mxDir := filepath.Join(tmp, "mx")
	writeCleanCLIFile(t, filepath.Join(mxDir, "matrix-summary.json"), []byte(`{"status":"partial"}`))
	writeCleanCLIFile(t, filepath.Join(mxDir, "trials", "t1", "attempt-1", "results", "e.json"), []byte(`{}`))
	code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--matrix-dir", mxDir, "--scope", "all", "--yes")
	if code != 2 {
		t.Fatalf("incomplete matrix all expected exit 2, got %d (%s)", code, stdout)
	}
	env = decodeCleanEnvelope(t, stdout)
	if lims := env["limitations"].([]any); len(lims) != 1 || lims[0] != "matrix_incomplete" {
		t.Fatalf("expected matrix_incomplete, got %+v", env)
	}

	writeCleanCLIFile(t, filepath.Join(mxDir, "matrix-summary.json"), []byte(`{"status":"complete"}`))
	writeCleanCLIFile(t, filepath.Join(mxDir, "report", "studio.json"), []byte(`{"runs":[]}`))
	writeCleanCLIFile(t, filepath.Join(mxDir, "smoke", "t1", "attempt-1", "results", "s.json"), []byte(`{}`))
	writeCleanCLIFile(t, filepath.Join(mxDir, matrix.NodeStateDir, "services", "s1", "engine.log"), []byte("log"))

	mxLock, err := matrix.AcquireOutputLock(mxDir, 0)
	if err != nil {
		t.Fatalf("AcquireOutputLock: %v", err)
	}
	code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--matrix-dir", mxDir, "--scope", "all", "--yes")
	_ = mxLock.Release()
	if code != 2 {
		t.Fatalf("active matrix lock expected exit 2, got %d (%s)", code, stdout)
	}
	env = decodeCleanEnvelope(t, stdout)
	if lims := env["limitations"].([]any); len(lims) != 1 || lims[0] != "matrix_active" {
		t.Fatalf("expected matrix_active, got %+v", env)
	}

	code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--matrix-dir", mxDir, "--scope", "all", "--yes", "--json")
	if code != 0 {
		t.Fatalf("complete matrix all expected exit 0, got %d (%s)", code, stdout)
	}
	for _, removedName := range []string{"smoke", "trials", matrix.NodeStateDir} {
		if _, err := os.Stat(filepath.Join(mxDir, removedName)); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed, err=%v", removedName, err)
		}
	}
	if _, err := os.Stat(filepath.Join(mxDir, "report", "studio.json")); err != nil {
		t.Fatalf("expected report/studio.json preserved: %v", err)
	}

	if runtime.GOOS != "windows" {
		symWS := filepath.Join(tmp, "ws-link")
		if err := os.Symlink(ws, symWS); err != nil {
			t.Fatal(err)
		}
		code, stdout, _ = runCLICmd(t, bin, baseEnv, "clean", "--workspace", symWS)
		if code != 2 {
			t.Fatalf("symlinked workspace expected exit 2, got %d (%s)", code, stdout)
		}
		env = decodeCleanEnvelope(t, stdout)
		if lims := env["limitations"].([]any); len(lims) != 1 || lims[0] != "symlink_refused" {
			t.Fatalf("expected symlink_refused, got %+v", env)
		}
	}
}
