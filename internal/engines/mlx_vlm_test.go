package engines

import (
	"os"
	"path/filepath"
	"testing"
)

func makeFakeMLXVenv(t *testing.T, lmModels []string, vlmVersion string, vlmModels []string) (venvDir, pyPath string) {
	t.Helper()
	venvDir = filepath.Join(t.TempDir(), "venv")
	binDir := filepath.Join(venvDir, "bin")
	siteDir := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(siteDir, "mlx_lm", "models"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(venvDir, "pyvenv.cfg"), []byte("version = 3.12.7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pyPath = filepath.Join(binDir, "python3")
	if err := os.WriteFile(pyPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siteDir, "mlx_lm", "__init__.py"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, m := range lmModels {
		if err := os.WriteFile(filepath.Join(siteDir, "mlx_lm", "models", m+".py"), []byte(""), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if vlmVersion != "" {
		distDir := filepath.Join(siteDir, "mlx_vlm-"+vlmVersion+".dist-info")
		if err := os.MkdirAll(distDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(distDir, "METADATA"), []byte("Metadata-Version: 2.1\nName: mlx-vlm\nVersion: "+vlmVersion+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(siteDir, "mlx_vlm", "server"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(siteDir, "mlx_vlm", "__init__.py"), []byte(""), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, m := range vlmModels {
			if err := os.MkdirAll(filepath.Join(siteDir, "mlx_vlm", "models", m), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	return venvDir, pyPath
}

func makeFakeModelConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestVenvPackageVersionAndSemver(t *testing.T) {
	venvDir, pyPath := makeFakeMLXVenv(t, []string{"qwen3", "gemma4"}, "0.8.4", []string{"qwen4_moe"})
	if got := VenvRootFromExecutable(pyPath); got != venvDir {
		t.Fatalf("VenvRootFromExecutable = %q, want %q", got, venvDir)
	}
	if got := VenvPackageVersion(venvDir, "mlx-vlm"); got != "0.8.4" {
		t.Fatalf("VenvPackageVersion(mlx-vlm) = %q, want 0.8.4", got)
	}
	if !MLXVLMVersionSatisfied("0.8.4") || !MLXVLMVersionSatisfied("0.10.0") || MLXVLMVersionSatisfied("0.8.3") || MLXVLMVersionSatisfied("") {
		t.Fatalf("unexpected MLXVLMVersionSatisfied results")
	}
}

func TestResolveMLXStandaloneServer(t *testing.T) {
	t.Run("missing config falls back to mlx_lm.server", func(t *testing.T) {
		plan := ResolveMLXStandaloneServer("/nonexistent/model", "/nonexistent/python")
		if plan.Module != "mlx_lm.server" || plan.NeedsVLM {
			t.Fatalf("unexpected plan: %+v", plan)
		}
	})

	t.Run("supported mlx_lm model stays on mlx_lm.server", func(t *testing.T) {
		_, pyPath := makeFakeMLXVenv(t, []string{"qwen3_5", "gemma4"}, "0.8.4", []string{"qwen4_moe", "gemma4"})
		modelDir := makeFakeModelConfig(t, `{"model_type":"gemma4_unified","vision_config":{}}`)
		plan := ResolveMLXStandaloneServer(modelDir, pyPath)
		if plan.Module != "mlx_lm.server" || plan.NeedsVLM {
			t.Fatalf("expected mlx_lm.server for remapped gemma4_unified, got %+v", plan)
		}
	})

	t.Run("qwen4_moe routes to mlx_vlm.server when installed", func(t *testing.T) {
		_, pyPath := makeFakeMLXVenv(t, []string{"qwen3_5", "gemma4"}, "0.8.4", []string{"qwen4_moe"})
		modelDir := makeFakeModelConfig(t, `{"model_type":"qwen4_moe"}`)
		plan := ResolveMLXStandaloneServer(modelDir, pyPath)
		if plan.Module != "mlx_vlm.server" || !plan.NeedsVLM || !plan.HasVLM || plan.VLMVersion != "0.8.4" {
			t.Fatalf("expected mlx_vlm.server plan, got %+v", plan)
		}
	})

	t.Run("qwen4_moe reports missing mlx_vlm when absent from venv", func(t *testing.T) {
		_, pyPath := makeFakeMLXVenv(t, []string{"qwen3_5", "gemma4"}, "", nil)
		modelDir := makeFakeModelConfig(t, `{"model_type":"qwen4_moe"}`)
		plan := ResolveMLXStandaloneServer(modelDir, pyPath)
		if plan.Module != "" || !plan.NeedsVLM || plan.HasVLM || !plan.HasVenv {
			t.Fatalf("expected missing mlx_vlm plan, got %+v", plan)
		}
	})

	t.Run("no venv still detects qwen4 metadata for preview", func(t *testing.T) {
		modelDir := makeFakeModelConfig(t, `{"model_type":"qwen4_moe"}`)
		plan := ResolveMLXStandaloneServer(modelDir, "")
		if plan.Module != "mlx_vlm.server" || !plan.NeedsVLM {
			t.Fatalf("expected preview mlx_vlm.server plan, got %+v", plan)
		}
	})
}

func TestMLXArgsUseVLMServer(t *testing.T) {
	if !MLXArgsUseVLMServer([]string{"-m", "mlx_vlm.server", "--model", "/m"}) {
		t.Fatalf("expected true for -m mlx_vlm.server")
	}
	if MLXArgsUseVLMServer([]string{"-m", "mlx_lm.server", "--model", "/m"}) {
		t.Fatalf("expected false for -m mlx_lm.server")
	}
}

func TestModelNeedsTiktokenAndResolveMLXPlan(t *testing.T) {
	plainDir := makeFakeModelConfig(t, `{"model_type":"qwen3"}`)
	if ModelNeedsTiktoken(plainDir) {
		t.Fatal("plain config dir must not need tiktoken")
	}

	commentOnlyDir := makeFakeModelConfig(t, `{"model_type":"qwen3"}`)
	if err := os.WriteFile(filepath.Join(commentOnlyDir, "tokenization_qwen.py"), []byte("# import tiktoken\npass\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ModelNeedsTiktoken(commentOnlyDir) {
		t.Fatal("commented tiktoken import must not trigger ModelNeedsTiktoken")
	}

	tikModelDir := makeFakeModelConfig(t, `{"model_type":"qwen4_moe"}`)
	if err := os.WriteFile(filepath.Join(tikModelDir, "tiktoken.model"), []byte("rank 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ModelNeedsTiktoken(tikModelDir) {
		t.Fatal("tiktoken.model must trigger ModelNeedsTiktoken")
	}

	tokPyDir := makeFakeModelConfig(t, `{"model_type":"qwen4_moe"}`)
	if err := os.WriteFile(filepath.Join(tokPyDir, "tokenization_qwen4.py"), []byte("import tiktoken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !ModelNeedsTiktoken(tokPyDir) {
		t.Fatal("tokenization_qwen4.py importing tiktoken must trigger ModelNeedsTiktoken")
	}

	venvDir, pyPath := makeFakeMLXVenv(t, []string{"qwen3"}, "0.8.4", []string{"qwen4_moe"})
	planMissing := ResolveMLXStandaloneServer(tikModelDir, pyPath)
	if !planMissing.NeedsTiktoken || !planMissing.HasVenv || planMissing.HasTiktoken {
		t.Fatalf("expected NeedsTiktoken=true HasTiktoken=false before installing tiktoken: %+v", planMissing)
	}

	tikDist := filepath.Join(venvDir, "lib", "python3.12", "site-packages", "tiktoken-0.9.0.dist-info")
	if err := os.MkdirAll(tikDist, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tikDist, "METADATA"), []byte("Metadata-Version: 2.1\nName: tiktoken\nVersion: 0.9.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	planReady := ResolveMLXStandaloneServer(tikModelDir, pyPath)
	if !planReady.NeedsTiktoken || !planReady.HasVenv || !planReady.HasTiktoken || planReady.Module != "mlx_vlm.server" {
		t.Fatalf("expected NeedsTiktoken=true HasTiktoken=true after installing tiktoken: %+v", planReady)
	}
}
