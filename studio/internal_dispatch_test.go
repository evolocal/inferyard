package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/embedded"
	"inferyard/internal/matrix"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/localnode"
)

func seedStudioMatrixResumeFixture(t *testing.T, ver string) (string, string) {
	t.Helper()
	tmp := t.TempDir()
	plan := map[string]any{
		"schema_version":   3,
		"run_id":           "studio-dispatch-e2e",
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
	planRaw, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	planPath := filepath.Join(tmp, "plan.json")
	if err := os.WriteFile(planPath, planRaw, 0o644); err != nil {
		t.Fatalf("write plan: %v", err)
	}
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir out: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "matrix-plan.json"), planRaw, 0o644); err != nil {
		t.Fatalf("write matrix-plan.json: %v", err)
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
	stateRaw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "state.json"), stateRaw, 0o644); err != nil {
		t.Fatalf("write state.json: %v", err)
	}
	return planPath, outDir
}

func TestStudioParseOptionsAndSampleMemoryDispatch(t *testing.T) {
	cases := [][]string{
		{"_internal", "sample-memory", "--max-processes", "8"},
		{"_internal", "matrix-run", "--plan", "/tmp/p.json", "--out", "/tmp/out"},
	}
	for _, argv := range cases {
		var out bytes.Buffer
		opts, err := parseOptions(argv, &out)
		if err != nil {
			t.Fatalf("parseOptions(%v) error: %v", argv, err)
		}
		if !opts.internalMode || !slices.Equal(opts.internalArgs, argv[1:]) {
			t.Fatalf("parseOptions(%v) = %+v", argv, opts)
		}
	}

	var badOut, badErr bytes.Buffer
	if code := runInternalCommand([]string{"sample-memory", "--max-processes", "-1"}, &badOut, &badErr); code != 2 {
		t.Fatalf("sample-memory invalid flag exit=%d, want 2", code)
	}
	if !strings.Contains(badErr.String(), "--max-processes must be positive") {
		t.Fatalf("unexpected sample-memory stderr: %q", badErr.String())
	}

	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return
	}
	var stdout, stderr bytes.Buffer
	if code := runInternalCommand([]string{"sample-memory", "--max-processes", "4"}, &stdout, &stderr); code != 0 {
		t.Fatalf("sample-memory exit=%d stderr=%q", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], `["host",`) || !strings.HasPrefix(lines[len(lines)-1], `["done",`) {
		t.Fatalf("unexpected sample-memory JSONL output: %q", stdout.String())
	}
}

func TestStudioInternalMatrixRunDispatchWithoutGUI(t *testing.T) {
	missingCases := [][]string{
		{"matrix-run"},
		{"matrix-run", "--plan", "/tmp/p.json"},
		{"matrix-run", "--out", "/tmp/out"},
		{"matrix-run", "--plan", "/tmp/p.json", "--out", "/tmp/out", "--json=false"},
		{"matrix-run", "--plan", "/tmp/p.json", "--out", "/tmp/out", "extra"},
	}
	for _, args := range missingCases {
		var stdout, stderr bytes.Buffer
		if code := runInternalCommand(args, &stdout, &stderr); code != matrix.ExitBlocked {
			t.Fatalf("args=%v exit=%d, want %d (stderr=%q)", args, code, matrix.ExitBlocked, stderr.String())
		}
		var env map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &env); err != nil {
			t.Fatalf("args=%v stdout not JSON: %v (%q)", args, err, stdout.String())
		}
		if env["command"] != "matrix run" || env["status"] != "blocked" {
			t.Fatalf("args=%v unexpected envelope: %+v", args, env)
		}
	}

	ver := embedded.ToolVersion()
	planPath, outDir := seedStudioMatrixResumeFixture(t, ver)
	t.Setenv(matrix.StartTokenEnv, "studio-tok-42")

	var parseOut bytes.Buffer
	opts, err := parseOptions([]string{"_internal", "matrix-run", "--plan", planPath, "--out", outDir, "--json"}, &parseOut)
	if err != nil || !opts.internalMode {
		t.Fatalf("parseOptions matrix-run failed: opts=%+v err=%v", opts, err)
	}

	var stdout, stderr bytes.Buffer
	code := runInternalCommand(opts.internalArgs, &stdout, &stderr)
	if code != matrix.ExitPartial {
		t.Fatalf("matrix-run exit=%d, want %d\nstdout=%s\nstderr=%s", code, matrix.ExitPartial, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "[matrix] started token=studio-tok-42 pid=") {
		t.Fatalf("missing started marker on stderr: %q", stderr.String())
	}
	var env map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &env); err != nil {
		t.Fatalf("decode matrix-run stdout JSON: %v\nraw=%s", err, stdout.String())
	}
	if env["command"] != "matrix run" || env["status"] != "partial" {
		t.Fatalf("unexpected matrix-run envelope: %+v", env)
	}
	summaryRaw, err := os.ReadFile(filepath.Join(outDir, "matrix-summary.json"))
	if err != nil {
		t.Fatalf("read matrix-summary.json: %v", err)
	}
	var summary map[string]any
	if err := json.Unmarshal(summaryRaw, &summary); err != nil {
		t.Fatalf("decode matrix-summary.json: %v", err)
	}
	if summary["inferyard_version"] != ver {
		t.Fatalf("matrix-summary inferyard_version = %v, want %q", summary["inferyard_version"], ver)
	}
}

func TestResolveStudioLocalNodeConfig(t *testing.T) {
	daemonBin := filepath.Join(t.TempDir(), "inferyardd")
	if err := os.WriteFile(daemonBin, []byte("daemon"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("disabled_by_env", func(t *testing.T) {
		t.Setenv("INFERYARD_LOCAL_NODE", "0")
		t.Setenv(localnode.EnvDaemonBinary, daemonBin)
		cfg, reason := resolveStudioLocalNodeConfig(nil, "0.0.80", "")
		if cfg != nil || reason != "disabled_by_env" {
			t.Fatalf("got (%+v, %q), want (nil, disabled_by_env)", cfg, reason)
		}
	})

	t.Run("missing_binary_disables_gracefully", func(t *testing.T) {
		t.Setenv("INFERYARD_LOCAL_NODE", "")
		t.Setenv(localnode.EnvDaemonBinary, filepath.Join(t.TempDir(), "missing-inferyardd"))
		cfg, reason := resolveStudioLocalNodeConfig(nil, "0.0.80", "")
		if cfg != nil || reason != "binary_not_found" {
			t.Fatalf("got (%+v, %q), want (nil, binary_not_found)", cfg, reason)
		}
	})

	t.Run("dev_profile_isolates_state_dir_and_host_lock", func(t *testing.T) {
		t.Setenv("INFERYARD_LOCAL_NODE", "")
		t.Setenv("INFERYARD_NODE_STATE_DIR", "")
		t.Setenv("INFERYARD_NODE_SOCKET", "")
		t.Setenv(localnode.EnvDaemonBinary, daemonBin)
		profileDir := filepath.Join(t.TempDir(), "profile")
		hostDir := filepath.Join(t.TempDir(), "hostlock")
		bound := &core.BoundPaths{Settings: filepath.Join(profileDir, "settings.json")}
		cfg, reason := resolveStudioLocalNodeConfig(bound, "0.0.80", filepath.Join(hostDir, "host-state.json"))
		if cfg == nil || reason != "" {
			t.Fatalf("got (%+v, %q), want valid config", cfg, reason)
		}
		wantState := filepath.Join(profileDir, "node")
		if cfg.StateDir != wantState || cfg.HostLockDir != hostDir || cfg.ExpectedVersion != "0.0.80" || cfg.MinProtocolVersion != localnode.CurrentProtocolVersion {
			t.Fatalf("unexpected dev localnode config: %+v", cfg)
		}
	})

	t.Run("long_state_dir_uses_short_socket_path", func(t *testing.T) {
		t.Setenv("INFERYARD_LOCAL_NODE", "")
		t.Setenv("INFERYARD_NODE_SOCKET", "")
		t.Setenv(localnode.EnvDaemonBinary, daemonBin)
		longState := filepath.Join(t.TempDir(), "very-long-worktree-segment-0123456789", "another-very-long-segment-0123456789", "profile", "node")
		t.Setenv("INFERYARD_NODE_STATE_DIR", longState)
		cfg, reason := resolveStudioLocalNodeConfig(nil, "0.0.80", "")
		if cfg == nil || reason != "" {
			t.Fatalf("got (%+v, %q)", cfg, reason)
		}
		wantSock := localnode.ResolveSocketPath(longState, "")
		if cfg.SocketPath == "" || len(cfg.SocketPath) >= 100 || cfg.SocketPath != wantSock {
			t.Fatalf("expected shared short socket path %q for long stateDir, got %q (len=%d)", wantSock, cfg.SocketPath, len(cfg.SocketPath))
		}
	})

	t.Run("explicit_socket_env_preserved", func(t *testing.T) {
		t.Setenv("INFERYARD_LOCAL_NODE", "")
		t.Setenv(localnode.EnvDaemonBinary, daemonBin)
		explicitSock := filepath.Join(t.TempDir(), "custom.sock")
		t.Setenv("INFERYARD_NODE_SOCKET", explicitSock)
		cfg, reason := resolveStudioLocalNodeConfig(nil, "0.0.80", "")
		if cfg == nil || reason != "" || cfg.SocketPath != explicitSock {
			t.Fatalf("got (%+v, %q), want SocketPath=%q", cfg, reason, explicitSock)
		}
	})
}
