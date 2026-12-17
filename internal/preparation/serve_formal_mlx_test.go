package preparation

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func setupMLXTestFixture(t *testing.T, maxCtx int) (modelDir, instPath, stateDir string) {
	t.Helper()
	tmp := t.TempDir()
	modelDir = writeTestDirModel(t, filepath.Join(tmp, "qwen-mlx"), map[string]any{
		"model_type":              "qwen3",
		"max_position_embeddings": maxCtx,
		"quantization":            map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	py := writeBytes(t, filepath.Join(tmp, "venv", "bin", "python"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	instDir := filepath.Join(tmp, "mlx-inst")
	instPath = writeTestInstallation(t, filepath.Join(instDir, "installation.json"), "mlx-lm", py, instDir, []string{instDir}, "", nil)
	stateDir = filepath.Join(tmp, "state")
	return modelDir, instPath, stateDir
}

func TestPrepareServePlanFormalMLXAndStandaloneIsolation(t *testing.T) {
	modelDir, instPath, stateDir := setupMLXTestFixture(t, 131072)
	outDir := filepath.Join(t.TempDir(), "serve-out")
	port := 48910

	// Standalone (Formal: false) keeps mlx_lm.server and writes serve-plan.json.
	stdPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath:        modelDir,
		ContextSize:      8192,
		Port:             &port,
		OutDir:           outDir,
		InstallationPath: instPath,
		System:           "Darwin",
		StateDir:         stateDir,
	})
	if err != nil {
		t.Fatalf("standalone PrepareServePlan: %v", err)
	}
	if filepath.Base(strVal(stdPlan["plan_path"])) != "serve-plan.json" {
		t.Fatalf("standalone plan_path = %v, want serve-plan.json", stdPlan["plan_path"])
	}
	stdArgv := stdPlan["argv"].([]string)
	if !slices.Contains(stdArgv, "mlx_lm.server") || IsFormalMLXArgv(stdArgv) {
		t.Fatalf("expected standalone mlx_lm.server argv, got %v", stdArgv)
	}

	// Formal (Formal: true) launches mlx_server.py, writes serve-plan-formal.json,
	// strips --max-tokens, and merges valid formal MLX extra args.
	formalPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath:        modelDir,
		ContextSize:      16384,
		Port:             &port,
		OutDir:           outDir,
		InstallationPath: instPath,
		System:           "Darwin",
		StateDir:         stateDir,
		Formal:           true,
		ExtraArgs:        []string{"--max-tokens", "4096", "--kv-bits", "8", "--kv-group-size", "64", "--quantized-kv-start", "0", "--prefill-step-size", "1024"},
	})
	if err != nil {
		t.Fatalf("formal PrepareServePlan: %v", err)
	}
	if filepath.Base(strVal(formalPlan["plan_path"])) != "serve-plan-formal.json" {
		t.Fatalf("formal plan_path = %v, want serve-plan-formal.json", formalPlan["plan_path"])
	}
	formalArgv := formalPlan["argv"].([]string)
	if !IsFormalMLXArgv(formalArgv) || slices.Contains(formalArgv, "mlx_lm.server") {
		t.Fatalf("expected formal mlx_server.py argv, got %v", formalArgv)
	}
	if slices.Contains(formalArgv, "--max-tokens") {
		t.Fatalf("expected --max-tokens stripped from formal argv, got %v", formalArgv)
	}
	for _, want := range []string{"--max-model-len", "16384", "--kv-bits", "8", "--kv-group-size", "64", "--quantized-kv-start", "0", "--prefill-step-size", "1024"} {
		if !slices.Contains(formalArgv, want) {
			t.Fatalf("expected %q in formal argv %v", want, formalArgv)
		}
	}
	// Standalone serve-plan.json must still be untouched on disk.
	if !isRegularFile(filepath.Join(outDir, "serve-plan.json")) || !isRegularFile(filepath.Join(outDir, "serve-plan-formal.json")) {
		t.Fatalf("expected both serve-plan.json and serve-plan-formal.json to coexist")
	}

	// Context > 32768 is rejected for formal mlx-lm even when model supports 131072.
	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath:        modelDir,
		ContextSize:      65536,
		Port:             &port,
		OutDir:           outDir,
		InstallationPath: instPath,
		System:           "Darwin",
		StateDir:         stateDir,
		Formal:           true,
	})
	assertPrepReason(t, err, "model_context_unsupported")

	// Illegal formal MLX combinations are rejected by PrepareServePlan.
	for _, badExtra := range [][]string{
		{"--kv-group-size", "64"},
		{"--quantized-kv-start", "512"},
		{"--kv-bits", "8", "--max-kv-size", "4096"},
		{"--kv-bits", "16"},
		{"--unknown-flag", "1"},
	} {
		_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
			ModelPath:        modelDir,
			ContextSize:      8192,
			Port:             &port,
			OutDir:           outDir,
			InstallationPath: instPath,
			System:           "Darwin",
			StateDir:         stateDir,
			Formal:           true,
			ExtraArgs:        badExtra,
		})
		assertPrepReason(t, err, "mlx_lm_extra_args_unsupported")
	}
}

func TestApplyServiceParamsAndPrepareServicePlanFormalMLX(t *testing.T) {
	modelDir, instPath, _ := setupMLXTestFixture(t, 32768)
	t.Setenv("INFERYARD_NODE_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	svcDir := t.TempDir()

	// PrepareServicePlan forwards "formal": true.
	plan, err := PrepareServicePlan(context.Background(), map[string]any{
		"model_path":   modelDir,
		"installation": instPath,
		"context_size": 8192,
		"formal":       true,
	}, svcDir, 48920)
	if err != nil {
		t.Fatalf("PrepareServicePlan formal: %v", err)
	}
	if !IsFormalMLXArgv(plan["argv"].([]string)) {
		t.Fatalf("expected formal mlx_server.py in PrepareServicePlan argv, got %v", plan["argv"])
	}

	// Non-bool "formal" is rejected.
	if _, err := PrepareServicePlan(context.Background(), map[string]any{
		"model_path":   modelDir,
		"installation": instPath,
		"context_size": 8192,
		"formal":       "yes",
	}, svcDir, 48921); err == nil {
		t.Fatal("expected invalid_input for non-bool formal")
	}

	// ApplyServiceParams strips --max-tokens (both forms) and validates formal whitelist.
	applied, err := ApplyServiceParams(plan, svcDir, ServiceApplyParams{
		Family:    "mlx-lm",
		Formal:    true,
		ExtraArgs: []string{"--max-tokens=2048", "--max-tokens", "4096", "--max-kv-size", "8192"},
		Port:      48920,
	})
	if err != nil {
		t.Fatalf("ApplyServiceParams formal valid: %v", err)
	}
	gotArgv := applied["argv"].([]string)
	if slices.Contains(gotArgv, "--max-tokens") || !slices.Contains(gotArgv, "--max-kv-size") {
		t.Fatalf("unexpected formal applied argv: %v", gotArgv)
	}

	// Illegal combo in ApplyServiceParams fails with mlx_lm_extra_args_unsupported.
	_, err = ApplyServiceParams(plan, svcDir, ServiceApplyParams{
		Family:    "mlx-lm",
		Formal:    true,
		ExtraArgs: []string{"--kv-bits", "4", "--max-kv-size", "4096"},
		Port:      48920,
	})
	assertPrepReason(t, err, "mlx_lm_extra_args_unsupported")

	// Standalone mlx_lm.server preserves --max-tokens unchanged.
	stdPlan := map[string]any{
		"family":   "mlx-lm",
		"endpoint": "http://127.0.0.1:48922",
		"argv":     []string{"/venv/bin/python", "-m", "mlx_lm.server", "--model", modelDir, "--host", "127.0.0.1", "--port", "48922"},
	}
	stdApplied, err := ApplyServiceParams(stdPlan, svcDir, ServiceApplyParams{
		Family:    "mlx-lm",
		Formal:    false,
		ExtraArgs: []string{"--max-tokens", "4096"},
		Port:      48922,
	})
	if err != nil {
		t.Fatalf("ApplyServiceParams standalone mlx-lm: %v", err)
	}
	if !slices.Contains(stdApplied["argv"].([]string), "--max-tokens") {
		t.Fatalf("expected --max-tokens preserved on standalone mlx-lm: %v", stdApplied["argv"])
	}

	// llama-cpp new replaceable flags deduplicate aliases.
	merged := MergeExtraServiceFlags("llama-cpp",
		[]string{"llama-server", "-b", "512", "-ub", "256", "--draft", "2"},
		[]string{"--batch-size", "2048", "--ubatch-size=512", "--draft-max", "4"},
	)
	want := []string{"llama-server", "-b", "2048", "-ub", "512", "--spec-draft-n-max", "4"}
	if !slices.Equal(merged, want) {
		t.Fatalf("MergeExtraServiceFlags llama-cpp = %v, want %v", merged, want)
	}
}

func TestFormalMLXScriptPathAndArgvDetection(t *testing.T) {
	cases := []struct {
		name     string
		argv     []string
		wantPath string
		wantOK   bool
	}{
		{"unix_path", []string{"/venv/bin/python", "/state/mlx_server.py", "--model", "/m"}, "/state/mlx_server.py", true},
		{"leading_py_flags", []string{"/venv/bin/python", "-u", "-B", "/state/mlx_server.py", "--model", "/m"}, "/state/mlx_server.py", true},
		{"windows_path", []string{"python.exe", `C:\state\mlx_server.py`, "--model", "m"}, `C:\state\mlx_server.py`, true},
		{"bare_script", []string{"python3", "mlx_server.py", "--port", "8080"}, "mlx_server.py", true},
		{"standalone_module", []string{"/venv/bin/python", "-m", "mlx_lm.server", "--model", "/m"}, "", false},
		{"module_flag_before_script", []string{"python3", "-m", "mlx_server.py"}, "", false},
		{"other_script", []string{"python3", "/state/other_server.py"}, "", false},
		{"single_element", []string{"python3"}, "", false},
		{"empty", nil, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotPath, gotOK := FormalMLXScriptPath(tc.argv)
			if gotPath != tc.wantPath || gotOK != tc.wantOK {
				t.Fatalf("FormalMLXScriptPath(%v) = (%q, %v), want (%q, %v)", tc.argv, gotPath, gotOK, tc.wantPath, tc.wantOK)
			}
			if IsFormalMLXArgv(tc.argv) != tc.wantOK {
				t.Fatalf("IsFormalMLXArgv(%v) = %v, want %v", tc.argv, IsFormalMLXArgv(tc.argv), tc.wantOK)
			}
			var startupArgs []string
			if len(tc.argv) > 1 {
				startupArgs = tc.argv[1:]
			}
			if IsFormalMLXStartupArgs(startupArgs) != tc.wantOK {
				t.Fatalf("IsFormalMLXStartupArgs(%v) = %v, want %v", startupArgs, IsFormalMLXStartupArgs(startupArgs), tc.wantOK)
			}
		})
	}
}
