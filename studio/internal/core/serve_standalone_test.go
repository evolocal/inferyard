package core

import (
	"context"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestStartStandaloneRejectsSymlinkServeRootAndInstallationExecutableChange(t *testing.T) {
	var calls atomic.Int32
	s, workspace, model, engine := setupStandaloneTestService(t, true, &calls, nil)

	slug := standaloneSlug(model, engine, 8192)
	otherDir := filepath.Join(workspace, "serve", "other-combo")
	mustMkdir(t, otherDir)
	requireSymlink(t, otherDir, filepath.Join(workspace, "serve", slug))
	if _, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: model, Engine: engine, ContextSize: 8192,
	}); apiErr == nil || apiErr.Code != "invalid_input" {
		t.Fatalf("expected invalid_input for symlinked slug dir, got %+v", apiErr)
	}
	_ = os.RemoveAll(filepath.Join(workspace, "serve"))

	requireSymlink(t, t.TempDir(), filepath.Join(workspace, "serve"))
	if _, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{
		Model: model, Engine: engine, ContextSize: 8192,
	}); apiErr == nil || apiErr.Code != "invalid_input" {
		t.Fatalf("expected invalid_input for symlinked serve dir, got %+v", apiErr)
	}

	instDir := t.TempDir()
	exeSuffix := ""
	if runtime.GOOS == "windows" {
		exeSuffix = ".exe"
	}
	basePython := filepath.Join(instDir, "base-python"+exeSuffix)
	mustWriteFile(t, basePython, []byte("#!/bin/sh\n"), 0o755)
	venvA := filepath.Join(instDir, "venv-a", "bin", "python"+exeSuffix)
	venvB := filepath.Join(instDir, "venv-b", "bin", "python"+exeSuffix)
	for _, link := range []string{venvA, venvB} {
		mustMkdir(t, filepath.Dir(link))
		requireSymlink(t, basePython, link)
	}
	instPath := filepath.Join(instDir, "installation.json")
	writeInst := func(exe string) {
		mustWriteJSON(t, instPath, map[string]any{"executable": exe, "family": "vllm"}, 0o600)
	}
	writeInst(venvA)
	modelDir := filepath.Join(instDir, "hf-model")
	mustMkdir(t, modelDir)
	port := strconv.Itoa(freePort(t))
	planPath := filepath.Join(t.TempDir(), "serve-plan.json")
	mustWriteJSON(t, planPath, inferyard.ServePlan{
		SchemaVersion: 3, Argv: []string{venvA, "--host", "127.0.0.1", "--port", port},
		Environment: map[string]string{}, WorkingDirectory: instDir, Endpoint: "http://127.0.0.1:" + port,
		ModelPath: modelDir, ModelKind: "directory", ContextSize: 8192, Family: "vllm", Adapter: "local_openai_v1", Local: true,
	}, 0o600)
	eng := registryEntry{installation: instPath, family: "vllm"}
	if _, _, _, ok := loadCachedStandalonePlan(planPath, modelDir, eng, 8192); !ok {
		t.Fatalf("expected cached venvA plan to be reusable")
	}
	writeInst(venvB)
	if _, _, _, ok := loadCachedStandalonePlan(planPath, modelDir, eng, 8192); ok {
		t.Fatalf("expected cached plan to invalidate when switching venvA -> venvB symlink")
	}
	writeInst(venvA)
	linkPlan := filepath.Join(t.TempDir(), "serve-plan.json")
	requireSymlink(t, planPath, linkPlan)
	if _, _, _, ok := loadCachedStandalonePlan(linkPlan, modelDir, eng, 8192); ok {
		t.Fatalf("expected symlinked serve-plan.json to be rejected")
	}
}
