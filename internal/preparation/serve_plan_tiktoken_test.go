package preparation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/provisioning"
)

func TestPrepareServePlanMLXTiktokenRequiredAndSatisfied(t *testing.T) {
	tmp := t.TempDir()
	sys := hostTestSystem()

	qwen4Dir := writeTestDirModel(t, filepath.Join(tmp, "Qwen4-35B-MLX"), map[string]any{
		"model_type": "qwen4_moe",
		"text_config": map[string]any{
			"model_type":              "qwen4_moe",
			"max_position_embeddings": 65536,
		},
		"quantization": map[string]any{"bits": 4, "group_size": 64},
	}, nil)
	if err := os.WriteFile(filepath.Join(qwen4Dir, "tokenization_qwen4.py"), []byte("import tiktoken\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	instDir := filepath.Join(tmp, "inst-mlx-no-tiktoken")
	venvDir := filepath.Join(instDir, "venv")
	py := makeTestMLXVenv(t, venvDir, sys, "0.8.4")
	inst := writeTestInstallation(t, filepath.Join(instDir, "installation.json"), "mlx-lm", py, instDir, []string{instDir}, "", nil)

	port := 48863
	_, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: inst, ContextSize: 4096, Port: &port, OutDir: filepath.Join(tmp, "out-missing"), System: sys,
	})
	var pe *provisioning.PreparationError
	if !errors.As(err, &pe) || pe.Reason != "tiktoken_required" || pe.Code != 2 {
		t.Fatalf("expected PreparationError(tiktoken_required, code=2), got %#v", err)
	}
	if pe.Details["required_package"] != "tiktoken" || !strings.Contains(pe.Error(), "tiktoken") {
		t.Fatalf("unexpected tiktoken_required details: %+v", pe.Details)
	}

	// Installing tiktoken into the venv satisfies the preflight check.
	tikDist := filepath.Join(venvDir, "lib", "python3.12", "site-packages", "tiktoken-0.9.0.dist-info")
	if err := os.MkdirAll(tikDist, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tikDist, "METADATA"), []byte("Metadata-Version: 2.1\nName: tiktoken\nVersion: 0.9.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: qwen4Dir, InstallationPath: inst, ContextSize: 4096, Port: &port, OutDir: filepath.Join(tmp, "out-ready"), System: sys,
	})
	if err != nil {
		t.Fatalf("PrepareServePlan with tiktoken installed failed: %v", err)
	}
	if plan["family"] != "mlx-lm" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
}
