package preparation

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareServePlanInMemorySkipsDiskWrites(t *testing.T) {
	tmp := t.TempDir()
	model := writeTestGGUF(t, filepath.Join(tmp, "demo.gguf"), 12,
		ggufKV{"general.name", "DemoModel"},
		ggufKV{"general.architecture", "llama"},
		ggufKV{"llama.context_length", uint32(8192)},
		ggufKV{"llama.block_count", uint32(8)},
	)
	exe := filepath.Join(tmp, "llama-server")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake engine: %v", err)
	}

	// 1. OutDir == "": pure in-memory plan, no serve-plan.json written anywhere.
	port := 48901
	memPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath:     model,
		EnginePath:    exe,
		ContextSize:   4096,
		Port:          &port,
		System:        "Darwin",
		DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan(OutDir=''): %v", err)
	}
	if _, hasPath := memPlan["plan_path"]; hasPath {
		t.Fatalf("expected no plan_path for in-memory serve plan, got %v", memPlan["plan_path"])
	}
	if strVal(memPlan["endpoint"]) != "http://127.0.0.1:48901" {
		t.Fatalf("unexpected endpoint: %v", memPlan["endpoint"])
	}

	// 2. OutDir != "" with SkipWritePlan: true: does not create outDir or write serve-plan.json.
	skippedOut := filepath.Join(tmp, "should-not-write")
	skipPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath:     model,
		EnginePath:    exe,
		ContextSize:   4096,
		Port:          &port,
		OutDir:        skippedOut,
		SkipWritePlan: true,
		System:        "Darwin",
		DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan(SkipWritePlan=true): %v", err)
	}
	if _, hasPath := skipPlan["plan_path"]; hasPath {
		t.Fatalf("expected no plan_path when SkipWritePlan=true, got %v", skipPlan["plan_path"])
	}
	if _, err := os.Stat(filepath.Join(skippedOut, "serve-plan.json")); !os.IsNotExist(err) {
		t.Fatalf("expected no serve-plan.json on disk when SkipWritePlan=true, stat err=%v", err)
	}

	// 3. Explicit CLI path (OutDir != "" && SkipWritePlan: false) still writes serve-plan.json.
	cliOut := filepath.Join(tmp, "cli-out")
	cliPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath:     model,
		EnginePath:    exe,
		ContextSize:   4096,
		Port:          &port,
		OutDir:        cliOut,
		System:        "Darwin",
		DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan(CLI): %v", err)
	}
	wantPath := filepath.Join(cliOut, "serve-plan.json")
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("expected CLI serve-plan.json written to %q: %v", wantPath, err)
	}
	if strVal(cliPlan["plan_path"]) == "" {
		t.Fatalf("expected plan_path set for CLI call")
	}
}
