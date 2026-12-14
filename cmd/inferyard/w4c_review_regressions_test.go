package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/hostlock"
	"inferyard/internal/matrix"
	"inferyard/internal/platforms"
)

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(tmp); err == nil {
		return resolved
	}
	return tmp
}

func w2bEnvWithOverrides(overrides map[string]string) []string {
	base := os.Environ()
	out := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, skip := overrides[k]; skip {
				continue
			}
		}
		out = append(out, entry)
	}
	for k, v := range overrides {
		out = append(out, k+"="+v)
	}
	return out
}

func TestW4cReviewMatrixHostLockDirBlockedBeforeTrial(t *testing.T) {
	root := repoRoot(t)
	goBin := buildBinary(t, root, "inferyard", "./cmd/inferyard")
	tmp := canonicalTempDir(t)

	lockDir := filepath.Join(tmp, "isolated-lock")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(lockDir, hostlock.LockFileName)
	statePath := filepath.Join(lockDir, hostlock.StateFileName)
	pid := os.Getpid()
	ticks, err := platforms.ProcessStartTicks(pid)
	if err != nil {
		t.Fatalf("ProcessStartTicks(self): %v", err)
	}
	lk, err := hostlock.Acquire(lockPath, statePath)
	if err != nil {
		t.Fatalf("hostlock.Acquire: %v", err)
	}
	if _, err := lk.MarkDirty("prior-live-run", "http://127.0.0.1:48123", int64(pid), ticks, "req-1", "run"); err != nil {
		_ = lk.Release()
		t.Fatalf("MarkDirty: %v", err)
	}
	if err := lk.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}

	// Plan points to non-existent engine/model paths; if preflight misses the dirty host lock,
	// matrix run would enter the trial and fail with invalid_input (exit 3) instead of blocked (exit 2).
	planDoc := map[string]any{
		"schema_version":   3,
		"run_id":           "w4c-dirty-lock-check",
		"node":             "review-node",
		"expected_version": matrix.DefaultVersion,
		"suite":            "zh-core",
		"reasoning_mode":   "off",
		"groups": []any{map[string]any{
			"id":            "g1",
			"engines":       []any{map[string]any{"name": "Missing", "path": filepath.Join(tmp, "missing-llama"), "family": "llama-cpp"}},
			"models":        []any{map[string]any{"name": "M", "path": filepath.Join(tmp, "missing.gguf")}},
			"context_sizes": []any{4096},
		}},
	}
	planBytes, _ := json.Marshal(planDoc)
	planPath := filepath.Join(tmp, "dirty-plan.json")
	if err := os.WriteFile(planPath, planBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(tmp, "matrix-out")
	env := w2bEnvWithOverrides(map[string]string{
		"INFERYARD_NO_DAEMON":     "1",
		"INFERYARD_HOST_LOCK_DIR": lockDir,
	})
	code, out, stderr := runCLI(t, root, env, goBin, "matrix", "run", "--plan", planPath, "--out", outDir)
	if code != 2 {
		t.Fatalf("expected exit 2 (host_lock_dirty) before trial, got code=%d stderr=%s stdout=%s", code, stderr, out)
	}
	var envResp struct {
		Status      string         `json:"status"`
		Limitations []string       `json:"limitations"`
		Details     map[string]any `json:"details"`
	}
	if err := json.Unmarshal(out, &envResp); err != nil {
		t.Fatalf("invalid JSON response: %v\n%s", err, out)
	}
	if envResp.Status != "blocked" || len(envResp.Limitations) != 1 || envResp.Limitations[0] != "host_lock_dirty" {
		t.Fatalf("expected status=blocked limitations=[host_lock_dirty], got %s", out)
	}
	sumPath, _ := envResp.Details["summary"].(string)
	sumRaw, err := os.ReadFile(sumPath)
	if err != nil {
		t.Fatalf("read matrix-summary.json: %v", err)
	}
	var sumDoc map[string]any
	if err := json.Unmarshal(sumRaw, &sumDoc); err != nil || sumDoc["blocked_reason"] != "host_lock_dirty" {
		t.Fatalf("expected blocked_reason=host_lock_dirty in matrix-summary.json, got %s", sumRaw)
	}
}
