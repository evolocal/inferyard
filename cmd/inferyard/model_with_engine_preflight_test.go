package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
)

func TestModelAcquireWithEngineResumeCompletedDirAbortsBeforeInstall(t *testing.T) {
	t.Run("completed gguf dir with source.json rejects before engine install", func(t *testing.T) {
		resetModelAcquireHooks(t)
		forbidEngineAndAcquire(t, "completed gguf resume preflight")
		outDir := filepath.Join(t.TempDir(), "qwen4-gguf")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "source.json"), []byte(`{"status":"prepared"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		code, doc, _, _ := captureModelCLI(t, []string{
			"--source", "model-qwen4-35b-a3b-q4km",
			"--out", outDir,
			"--resume", "--with-engine", "-y",
		})
		if lims, _ := doc["limitations"].([]any); code != exitBlocked || doc["status"] != "blocked" || len(lims) != 1 || lims[0] != "output_exists" {
			t.Fatalf("expected exitBlocked output_exists, got code=%d doc=%+v", code, doc)
		}
	})

	t.Run("completed mlx dir with source.json rejects before venv install", func(t *testing.T) {
		resetModelAcquireHooks(t)
		forbidEngineAndAcquire(t, "completed mlx resume preflight")
		outDir := filepath.Join(t.TempDir(), "qwen4-mlx")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "source.json"), []byte(`{"status":"prepared"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		code, doc, _, _ := captureModelCLI(t, []string{
			"--source", "model-qwen4-35b-a3b-mlx-4bit",
			"--out", outDir,
			"--resume", "--with-engine", "--yes",
		})
		if lims, _ := doc["limitations"].([]any); code != exitBlocked || doc["status"] != "blocked" || len(lims) != 1 || lims[0] != "output_exists" {
			t.Fatalf("expected exitBlocked output_exists, got code=%d doc=%+v", code, doc)
		}
	})

	t.Run("incomplete resume dir with only .part file proceeds normally", func(t *testing.T) {
		resetModelAcquireHooks(t)
		modelAcquireDetectHardware = func(string) modelAcquireHardware {
			return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
		}
		modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
			return &engines.DetectExecution{Details: map[string]any{
				"candidates": []map[string]any{{
					"family":     "llama-cpp",
					"executable": "/opt/llama-server",
					"version":    "b12973",
				}},
			}}, nil
		}
		acquireCalls := 0
		modelAcquireFn = func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
			acquireCalls++
			return map[string]any{"status": "prepared"}, nil
		}
		outDir := filepath.Join(t.TempDir(), "qwen4-partial")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "Qwen4-35B-A3B-Q4_K_M.gguf.part"), []byte("partial"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, doc, _, _ := captureModelCLI(t, []string{
			"--source", "model-qwen4-35b-a3b-q4km",
			"--out", outDir,
			"--resume", "--with-engine", "-y",
		})
		if code != exitOK || acquireCalls != 1 {
			t.Fatalf("expected partial resume to proceed: code=%d acquireCalls=%d doc=%+v", code, acquireCalls, doc)
		}
	})
}
