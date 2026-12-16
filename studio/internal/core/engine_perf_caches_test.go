package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestEngineMetaCachesInvalidateOnDiskMutations(t *testing.T) {
	_, workspace := isolatedHomeAndBase(t)
	enginesRoot := filepath.Join(workspace, "engines")
	installDir := filepath.Join(enginesRoot, "mlx-lm-0.31.0")
	venvDir := filepath.Join(installDir, "venv")
	createManagedPython(t, venvDir)
	sitePkg := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
	if runtime.GOOS == "windows" {
		sitePkg = filepath.Join(venvDir, "Lib", "site-packages")
	}
	writeDist := func(pkg, ver string) {
		p := filepath.Join(sitePkg, pkg+"-"+ver+".dist-info", "METADATA")
		mustWriteFile(t, p, []byte("Metadata-Version: 2.1\nName: "+pkg+"\nVersion: "+ver+"\n"), 0o600)
	}
	writeDist("mlx_lm", "0.31.0")
	writeDist("mlx_vlm", "0.8.3")

	instPath := writeTestInstallation(t, installDir, "mlx-lm", map[string]any{
		"executable": filepath.ToSlash(managedEnginePython(venvDir)), "environment": map[string]string{},
	})
	if err := upsertEngineManifestEntry(installDir, managedEngineReceipt{
		Family: "mlx-lm", Version: "0.31.0", InstallMode: managedEngineVenvInstallMode,
	}); err != nil {
		t.Fatalf("upsert manifest: %v", err)
	}

	// Prime caches.
	if r, ok := readManagedEngineReceipt(installDir); !ok || r.Version != "0.31.0" {
		t.Fatalf("initial receipt = (%+v, %v), want 0.31.0", r, ok)
	}
	entry := registryEntry{path: instPath, installation: instPath, family: "mlx-lm"}
	if got := readLocalMLXVLMVersion(entry); got != "0.8.3" {
		t.Fatalf("initial mlx-vlm = %q, want 0.8.3", got)
	}
	if !localMLXEntryMissingTiktoken(entry) {
		t.Fatalf("expected missing tiktoken before install")
	}

	// Mutate site-packages on disk (advance dir mtime to ensure cross-FS timestamp distinction).
	writeDist("tiktoken", "0.9.0")
	writeDist("mlx_vlm", "0.8.5")
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(sitePkg, future, future)

	if got := readLocalMLXVLMVersion(entry); got != "0.8.5" {
		t.Fatalf("updated mlx-vlm = %q, want 0.8.5", got)
	}
	if localMLXEntryMissingTiktoken(entry) {
		t.Fatalf("expected tiktoken present after disk mutation")
	}

	// Mutate manifest via API and verify immediate receipt cache invalidation.
	if err := upsertEngineManifestEntry(installDir, managedEngineReceipt{
		Family: "mlx-lm", Version: "0.32.0", InstallMode: managedEngineVenvInstallMode,
	}); err != nil {
		t.Fatalf("upsert manifest v2: %v", err)
	}
	if r, ok := readManagedEngineReceipt(installDir); !ok || r.Version != "0.32.0" {
		t.Fatalf("updated receipt = (%+v, %v), want 0.32.0", r, ok)
	}
}

func TestRegistryAndEnginesCacheInvalidationAndConcurrency(t *testing.T) {
	_, workspace := isolatedHomeAndBase(t)
	s := testService(t)
	enginesRoot := filepath.Join(workspace, "engines")
	dir1 := filepath.Join(enginesRoot, "llama-cpp-b8500")
	bin1 := filepath.Join(dir1, "llama-server")
	if runtime.GOOS == "windows" {
		bin1 += ".exe"
	}
	mustWriteFile(t, bin1, []byte("#!/bin/sh\necho version: 8500\n"), 0o755)
	configureTestService(s, workspace)

	reg1 := s.Registry()
	if len(reg1.Engines) != 1 {
		t.Fatalf("initial Registry().Engines = %d, want 1", len(reg1.Engines))
	}
	// Warm hit returns same result and does not leak mutable slices.
	regWarm := s.Registry()
	if len(regWarm.Engines) != 1 || regWarm.Engines[0].Name != reg1.Engines[0].Name {
		t.Fatalf("warm Registry mismatch: %+v vs %+v", regWarm.Engines, reg1.Engines)
	}
	regWarm.Engines[0].Name = "mutated-by-caller"
	if again := s.Registry(); again.Engines[0].Name == "mutated-by-caller" {
		t.Fatalf("caller mutation leaked into cached Registry")
	}

	// Add a second engine directly on disk -> must invalidate both enginesSnap and registrySnap.
	dir2 := filepath.Join(enginesRoot, "llama-cpp-b8600")
	bin2 := filepath.Join(dir2, "llama-server")
	if runtime.GOOS == "windows" {
		bin2 += ".exe"
	}
	mustWriteFile(t, bin2, []byte("#!/bin/sh\necho version: 8600\n"), 0o755)
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(enginesRoot, future, future)

	reg2 := s.Registry()
	if len(reg2.Engines) != 2 {
		t.Fatalf("Registry after adding second engine = %d, want 2", len(reg2.Engines))
	}

	// Concurrent reads across Registry, EngineUpdateStatus, and CurrentServiceMemorySummary under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if len(s.Registry().Engines) != 2 {
				t.Errorf("concurrent Registry engine count mismatch")
			}
			_ = s.EngineUpdateStatus()
			_ = s.CurrentServiceMemorySummary()
		}()
	}
	wg.Wait()
}

func TestCurrentServiceMemorySummaryFastPathWhenIdle(t *testing.T) {
	_, workspace := isolatedHomeAndBase(t)
	s := testService(t)
	configureTestService(s, workspace)
	s.mu.Lock()
	s.device.Snapshot = json.RawMessage(`{"hardware":{"os":"darwin","arch":"arm64","memory_total_bytes":68719476736,"memory_available_bytes":51539607552,"apple_silicon":true,"unified_memory":true}}`)
	s.mu.Unlock()

	mem := s.CurrentServiceMemorySummary()
	if !mem.Known || mem.TotalGB <= 0 || mem.UsedGB != 0 || !mem.Enough {
		t.Fatalf("unexpected idle memory summary: %+v", mem)
	}
}

func TestApplyDefaultEngineFlagsRemotePathsNoLocalFS(t *testing.T) {
	engines := []EngineAsset{
		{Name: "llama.cpp · b8500", Family: "llama-cpp", Version: "b8500", Path: "/nonexistent-remote-host/engines/b8500/llama-server"},
		{Name: "llama.cpp · b8600", Family: "llama-cpp", Version: "b8600", Path: "/nonexistent-remote-host/engines/b8600/llama-server"},
	}
	ApplyDefaultEngineFlags(engines, nil, nil)
	if engines[0].IsDefault || !engines[1].IsDefault {
		t.Fatalf("expected newer remote version b8600 as default: %+v", engines)
	}
	_ = context.Background()
}
