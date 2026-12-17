package remotenode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/preparation"
)

func setupRemoteMLXFixture(t *testing.T) (modelDir, instPath string) {
	t.Helper()
	tmp := t.TempDir()
	modelDir = filepath.Join(tmp, "qwen-mlx")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSON := func(path string, v any) {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON(filepath.Join(modelDir, "config.json"), map[string]any{
		"model_type":              "qwen3",
		"max_position_embeddings": 32768,
		"quantization":            map[string]any{"bits": 4, "group_size": 64},
	})
	writeJSON(filepath.Join(modelDir, "tokenizer_config.json"), map[string]any{
		"chat_template": "{% for m in messages %}{{ m.content }}{% endfor %}",
	})
	if err := os.WriteFile(filepath.Join(modelDir, "model.safetensors"), []byte("st"), 0o644); err != nil {
		t.Fatal(err)
	}
	py := filepath.Join(tmp, "venv", "bin", "python")
	if err := os.MkdirAll(filepath.Dir(py), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(py, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	instDir := filepath.Join(tmp, "mlx-inst")
	instPath = filepath.Join(instDir, "installation.json")
	writeJSON(instPath, map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "mlx-lm",
		"executable":        py,
		"working_directory": instDir,
		"runtime_roots":     []string{instDir},
		"environment":       map[string]string{},
	})
	return modelDir, instPath
}

func TestPrepareServicePlanDirectFormalMLX(t *testing.T) {
	t.Setenv("INFERYARD_NODE_STATE_DIR", filepath.Join(t.TempDir(), "state"))
	modelDir, instPath := setupRemoteMLXFixture(t)
	svcDir := t.TempDir()

	// Formal=true launches mlx_server.py, strips --max-tokens, keeps valid formal MLX flags.
	res, rpcErr := prepareServicePlanDirect(context.Background(), map[string]any{
		"model_path":    modelDir,
		"installation":  instPath,
		"engine_family": "mlx-lm",
		"context_size":  8192,
		"formal":        true,
		"extra_args":    []string{"--max-tokens", "4096", "--kv-bits", "8", "--kv-group-size", "64"},
	}, svcDir, 49110)
	if rpcErr != nil {
		t.Fatalf("prepareServicePlanDirect formal valid: %+v", rpcErr)
	}
	if !preparation.IsFormalMLXArgv(res.Argv) || slices.Contains(res.Argv, "mlx_lm.server") {
		t.Fatalf("expected formal mlx_server.py argv, got %v", res.Argv)
	}
	if slices.Contains(res.Argv, "--max-tokens") || slices.Contains(res.ExtraArgs, "--max-tokens") {
		t.Fatalf("expected --max-tokens stripped: argv=%v extra=%v", res.Argv, res.ExtraArgs)
	}
	if !slices.Contains(res.Argv, "--kv-bits") || !slices.Contains(res.Argv, "--kv-group-size") {
		t.Fatalf("expected formal tuning args in argv: %v", res.Argv)
	}

	// Conflicting formal MLX flags return mlx_lm_extra_args_unsupported.
	_, rpcErr = prepareServicePlanDirect(context.Background(), map[string]any{
		"model_path":    modelDir,
		"installation":  instPath,
		"engine_family": "mlx-lm",
		"context_size":  8192,
		"formal":        true,
		"extra_args":    []string{"--kv-bits", "8", "--max-kv-size", "4096"},
	}, t.TempDir(), 49111)
	if rpcErr == nil || rpcErr.Code != "mlx_lm_extra_args_unsupported" {
		t.Fatalf("expected mlx_lm_extra_args_unsupported, got %+v", rpcErr)
	}

	// Non-bool formal fails with invalid_params.
	_, rpcErr = prepareServicePlanDirect(context.Background(), map[string]any{
		"model_path":   modelDir,
		"installation": instPath,
		"formal":       "true",
	}, t.TempDir(), 49112)
	if rpcErr == nil || rpcErr.Code != "invalid_params" {
		t.Fatalf("expected invalid_params for non-bool formal, got %+v", rpcErr)
	}

	// Standalone (formal omitted) keeps mlx_lm.server and preserves --max-tokens.
	stdRes, rpcErr := prepareServicePlanDirect(context.Background(), map[string]any{
		"model_path":    modelDir,
		"installation":  instPath,
		"engine_family": "mlx-lm",
		"context_size":  8192,
		"extra_args":    []string{"--max-tokens", "4096"},
	}, t.TempDir(), 49113)
	if rpcErr != nil {
		t.Fatalf("prepareServicePlanDirect standalone: %+v", rpcErr)
	}
	if preparation.IsFormalMLXArgv(stdRes.Argv) || !slices.Contains(stdRes.Argv, "mlx_lm.server") || !slices.Contains(stdRes.Argv, "--max-tokens") {
		t.Fatalf("expected standalone mlx_lm.server with --max-tokens, got %v", stdRes.Argv)
	}
}
