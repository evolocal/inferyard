package preparation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

func candRequirePrepReason(t *testing.T, err error, wantReason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected PreparationError(%q), got nil", wantReason)
	}
	var pe *provisioning.PreparationError
	if !errors.As(err, &pe) {
		t.Fatalf("expected PreparationError(%q), got %T: %v", wantReason, err, err)
	}
	if pe.Reason != wantReason {
		t.Fatalf("got PreparationError(%q), want %q", pe.Reason, wantReason)
	}
}

func candTestGGUFWithTemplate(t *testing.T, p, name string, ctxLen uint32) string {
	t.Helper()
	return writeTestGGUF(t, p, 12,
		ggufKV{"general.name", name},
		ggufKV{"general.architecture", "qwen3"},
		ggufKV{"general.file_type", uint32(15)},
		ggufKV{"qwen3.context_length", ctxLen},
		ggufKV{"qwen3.block_count", uint32(8)},
		ggufKV{"tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}"},
	)
}

func candTestLlamaBin(t *testing.T, dir string) string {
	t.Helper()
	exe := writeBytes(t, filepath.Join(dir, "llama-server"), []byte("#!/bin/sh\necho 'version: 10743 (adfffbe41)'\n"), 0o755)
	writeBytes(t, filepath.Join(dir, "libggml-base.dylib"), []byte("dylib-base"), 0o644)
	writeBytes(t, filepath.Join(dir, "libggml-metal.dylib"), []byte("dylib-metal"), 0o644)
	return exe
}

func candStubEnv(_ context.Context) (map[string]any, error) {
	return map[string]any{
		"ac_online": true,
		"profile":   "macos-low-power:0",
		"governor":  nil,
		"epp":       nil,
	}, nil
}

func TestCandidateCreateRoutingAndPromptCacheGuard(t *testing.T) {
	tmp := t.TempDir()
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "m.gguf"), "Qwen3-Route", 131072)
	llamaExe := candTestLlamaBin(t, filepath.Join(tmp, "bin"))

	// Community path rejects --prompt-cache with local_engine_installation_required.
	_, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile:     "context-speed",
		ContextSize: IntPtr(65536),
		Model:       gguf,
		Engine:      llamaExe,
		Bundle:      "zh-context-speed",
		Results:     filepath.Join(tmp, "results"),
		Out:         filepath.Join(tmp, "cand-cs-pc"),
		PromptCache: "disabled",
	})
	candRequirePrepReason(t, err, "local_engine_installation_required")

	// Model without profile/preflight/workspace routes to local engine path.
	res, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Model:       gguf,
		Engine:      llamaExe,
		Bundle:      "zh-smoke",
		Results:     filepath.Join(tmp, "results"),
		Out:         filepath.Join(tmp, "cand-local-route"),
		PromptCache: "disabled",
		EnvSnapshot: candStubEnv,
	})
	if err != nil {
		t.Fatalf("CreateCandidate local route failed: %v", err)
	}
	if res["family"] != "llama-cpp" {
		t.Fatalf("expected family=llama-cpp, got %v", res["family"])
	}
	cands, ok := res["candidates"].([]any)
	if !ok || len(cands) != 1 {
		t.Fatalf("expected 1 candidate entry, got %#v", res["candidates"])
	}
	desc := cands[0].(map[string]any)["description"].(map[string]any)
	if desc["definition"] != "local-engine-description.v2" {
		t.Fatalf("expected local-engine-description.v2, got %v", desc["definition"])
	}
}

func TestCandidateCreateLocalBatchBudgetsAndGuards(t *testing.T) {
	tmp := t.TempDir()
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "qwen3.gguf"), "Qwen3-Batch", 16384)
	llamaExe := candTestLlamaBin(t, filepath.Join(tmp, "bin"))
	instFile := writeTestInstallation(t, filepath.Join(tmp, "bin", "installation.json"), "llama-cpp", llamaExe, filepath.Join(tmp, "bin"), []string{filepath.Join(tmp, "bin")}, "", nil)
	results := filepath.Join(tmp, "results")

	// Batch 2 bundles: zh-smoke + zh-svg-pelican -> context raised to model cap 16384; SVG timeout 1200, smoke 600.
	out1, out2 := filepath.Join(tmp, "cand-1"), filepath.Join(tmp, "cand-2")
	res, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile,
		Model:        gguf,
		Results:      results,
		Bundles:      []string{"zh-smoke", "zh-svg-pelican"},
		Outs:         []string{out1, out2},
		EnvSnapshot:  candStubEnv,
	})
	if err != nil {
		t.Fatalf("CreateLocalCandidates batch failed: %v", err)
	}
	cands := res["candidates"].([]any)
	if len(cands) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(cands))
	}
	cfg1, err := config.LoadConfig(filepath.Join(out1, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig out1: %v", err)
	}
	cfg2, err := config.LoadConfig(filepath.Join(out2, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig out2: %v", err)
	}
	if cfg1["output"].(map[string]any)["min_available_memory_bytes"] != platforms.MinAvailableMemoryBytes {
		t.Fatalf("expected local min_available_memory_bytes=%d (256 MiB), got %v", platforms.MinAvailableMemoryBytes, cfg1["output"].(map[string]any)["min_available_memory_bytes"])
	}
	if cfg1["conditions"].(map[string]any)["context_size"] != int64(16384) {
		t.Fatalf("expected batch context clamped to 16384, got %v", cfg1["conditions"].(map[string]any)["context_size"])
	}
	if cfg1["execution"].(map[string]any)["timeout_seconds"] != int64(600) {
		t.Fatalf("expected smoke timeout 600, got %v", cfg1["execution"].(map[string]any)["timeout_seconds"])
	}
	if cfg2["execution"].(map[string]any)["timeout_seconds"] != int64(1200) {
		t.Fatalf("expected svg timeout 1200, got %v", cfg2["execution"].(map[string]any)["timeout_seconds"])
	}
	if cfg1["generation"].(map[string]any)["max_tokens"] != int64(4096) {
		t.Fatalf("expected smoke reasoning-on max_tokens 4096, got %v", cfg1["generation"].(map[string]any)["max_tokens"])
	}
	if cfg2["generation"].(map[string]any)["max_tokens"] != int64(16384-256) {
		t.Fatalf("expected svg max_tokens 16128, got %v", cfg2["generation"].(map[string]any)["max_tokens"])
	}

	// Mismatched counts, duplicate bundle, duplicate output, existing output.
	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results,
		Bundles: []string{"zh-smoke", "zh-core"}, Outs: []string{filepath.Join(tmp, "only-one")},
	})
	candRequirePrepReason(t, err, "invalid_input")

	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results,
		Bundles: []string{"zh-smoke", "zh-smoke"}, Outs: []string{filepath.Join(tmp, "d1"), filepath.Join(tmp, "d2")},
	})
	candRequirePrepReason(t, err, "invalid_input")

	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results,
		Bundles: []string{"zh-smoke", "zh-core"}, Outs: []string{filepath.Join(tmp, "dup"), filepath.Join(tmp, "dup")},
	})
	candRequirePrepReason(t, err, "output_exists")

	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results,
		Bundle: "zh-smoke", Out: out1,
	})
	candRequirePrepReason(t, err, "output_exists")

	// Platform guard: mlx-lm disallowed on Linux/x64, llama-cpp disallowed on Linux/arm64.
	mlxVenv := filepath.Join(tmp, "mlx-venv")
	mlxPy := writeBytes(t, filepath.Join(mlxVenv, "bin", "python3"), []byte("#!/bin/sh\n"), 0o755)
	mlxInst := writeTestInstallation(t, filepath.Join(mlxVenv, "installation.json"), "mlx-lm", mlxPy, mlxVenv, []string{mlxVenv}, "", nil)
	mlxModel := writeTestDirModel(t, filepath.Join(tmp, "mlx-model"), map[string]any{"max_position_embeddings": 32768}, nil)
	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: mlxInst, Model: mlxModel, Results: results,
		Bundle: "zh-smoke", Out: filepath.Join(tmp, "mlx-linux"),
		System: "Linux", Arch: "x64",
	})
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		candRequirePrepReason(t, err, "unsupported_platform")
	} else {
		candRequirePrepReason(t, err, "local_engine_requires_darwin_arm64")
	}

	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results,
		Bundle: "zh-smoke", Out: filepath.Join(tmp, "llama-arm"),
		System: "Linux", Arch: "arm64",
	})
	candRequirePrepReason(t, err, "unsupported_platform")
}

func TestCandidateCreateLocalMLXMaterializeAndOMLX(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("mlx-lm and omlx require Darwin/arm64")
	}
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "mlx-state")
	mlxModel := writeTestDirModel(t, filepath.Join(tmp, "mlx-4bit"), map[string]any{"max_position_embeddings": 32768}, nil)
	results := filepath.Join(tmp, "results")

	mlxVenv := filepath.Join(tmp, "mlx-venv")
	mlxPy := writeBytes(t, filepath.Join(mlxVenv, "bin", "python3"), []byte("#!/bin/sh\n"), 0o755)
	mlxInst := writeTestInstallation(t, filepath.Join(mlxVenv, "installation.json"), "mlx-lm", mlxPy, mlxVenv, []string{mlxVenv}, "", nil)
	mlxOut := filepath.Join(tmp, "cand-mlx")
	res, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: mlxInst, Model: mlxModel, Results: results,
		Bundle: "zh-smoke", Out: mlxOut, MLXStateDir: stateDir, EnvSnapshot: candStubEnv,
	})
	if err != nil {
		t.Fatalf("CreateLocalCandidates mlx-lm failed: %v", err)
	}
	cfg, err := config.LoadConfig(filepath.Join(mlxOut, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig mlx: %v", err)
	}
	args, _ := stringSliceFromAny(cfg["engine"].(map[string]any)["startup_args"])
	expectedMat, err := MaterializeFormalMLXScript(stateDir)
	if err != nil {
		t.Fatalf("MaterializeFormalMLXScript: %v", err)
	}
	if len(args) == 0 || args[0] != expectedMat.FormalPath {
		t.Fatalf("expected materialized FormalPath %q in startup_args[0], got %v", expectedMat.FormalPath, args)
	}
	if _, err := os.Stat(expectedMat.FormalPath); err != nil {
		t.Fatalf("materialized MLX script missing: %v", err)
	}
	if _, err := os.Stat(expectedMat.DiagnosticPath); err != nil {
		t.Fatalf("materialized diagnostic MLX script missing: %v", err)
	}
	_ = res

	// oMLX creates omlx-base/ and passes --base-path.
	omlxDir := filepath.Join(tmp, "omlx-bin")
	omlxExe := writeBytes(t, filepath.Join(omlxDir, "omlx"), []byte("#!/bin/sh\n"), 0o755)
	omlxInst := writeTestInstallation(t, filepath.Join(omlxDir, "installation.json"), "omlx", omlxExe, omlxDir, []string{omlxDir}, "", nil)
	omlxOut := filepath.Join(tmp, "cand-omlx")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: omlxInst, Model: mlxModel, Results: results,
		Bundle: "zh-smoke", Out: omlxOut, EnvSnapshot: candStubEnv,
	}); err != nil {
		t.Fatalf("CreateLocalCandidates omlx failed: %v", err)
	}
	if st, err := os.Stat(filepath.Join(omlxOut, "omlx-base")); err != nil || !st.IsDir() {
		t.Fatalf("expected omlx-base dir, got err=%v", err)
	}
}
