package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDeleteManagedAssetSingleGGUFFolderAndSiblings(t *testing.T) {
	_, base := isolatedHomeAndBase(t)
	modelsRoot := filepath.Join(base, "models")
	slugDir, sharedDir := filepath.Join(modelsRoot, "smol-slug"), filepath.Join(modelsRoot, "shared-slug")

	soleGGUF := filepath.Join(slugDir, "smol.gguf")
	mustWriteFile(t, soleGGUF, []byte("gguf"), 0o644)
	mustWriteFile(t, filepath.Join(slugDir, "source.json"), []byte("{}"), 0o644)
	mustWriteFile(t, filepath.Join(slugDir, "smol.gguf.part"), []byte("p"), 0o644)
	mustWriteFile(t, filepath.Join(slugDir, "model-assets.json"), []byte("{}"), 0o644)

	sharedGGUF, siblingFile := filepath.Join(sharedDir, "main.gguf"), filepath.Join(sharedDir, "notes.txt")
	mustWriteFile(t, sharedGGUF, []byte("gguf"), 0o644)
	mustWriteFile(t, siblingFile, []byte("keep"), 0o644)

	models := []inferyard.ScannedModel{
		{Path: soleGGUF, Name: "smol", Format: "gguf", SizeBytes: ptr(int64(4)), Available: true},
		{Path: sharedGGUF, Name: "main", Format: "gguf", SizeBytes: ptr(int64(4)), Available: true},
	}
	t.Cleanup(SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		list := []inferyard.ScannedModel{}
		for _, m := range models {
			if _, err := os.Stat(m.Path); err == nil {
				list = append(list, m)
			}
		}
		return mockAssetScanExecution(list, nil), nil
	}))
	s := testService(t)
	s.mu.Lock()
	s.settings.WorkspaceRoot = &base
	s.assets.Parsed = &inferyard.AssetScan{Definition: inferyard.AssetScanDefinition, Models: models, Engines: []inferyard.ScannedEngine{}}
	s.mu.Unlock()

	mustAPI(t, s.DeleteManagedAsset("model", "smol.gguf"))
	mustNotExist(t, slugDir)
	wait(t, func() bool { return !s.Registry().Refreshing })

	mustAPI(t, s.DeleteManagedAsset("model", "main.gguf"))
	mustNotExist(t, sharedGGUF)
	mustExist(t, siblingFile)
}

func TestDeleteManagedAssetRefusesBusyWorkspaceAndSafetyViolations(t *testing.T) {
	_, base := isolatedHomeAndBase(t)
	modelsRoot, resultsRoot := filepath.Join(base, "models"), filepath.Join(base, "results")
	safeGGUF, evidenceDir := filepath.Join(modelsRoot, "safe.gguf"), filepath.Join(modelsRoot, "run-evidence")
	mustMkdir(t, resultsRoot)
	mustWriteFile(t, safeGGUF, []byte("gguf"), 0o644)
	mustWriteFile(t, filepath.Join(evidenceDir, "manifest.json"), []byte("{}"), 0o644)

	s := testService(t)
	s.mu.Lock()
	s.settings.WorkspaceRoot = &base
	s.assets.Parsed = &inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition,
		Models:     []inferyard.ScannedModel{{Path: safeGGUF, Name: "safe", Format: "gguf", Available: true}, {Path: evidenceDir, Name: "run-evidence", Format: "directory", Available: true}},
	}
	s.mu.Unlock()

	for _, tc := range []struct {
		label string
		set   func()
	}{
		{"downloading", func() { s.downloads = []*downloadEntry{{Task: DownloadTask{TaskId: "dl-1", State: "downloading"}}} }},
		{"running engine", func() { s.downloads = nil; s.engine = &engineEntry{state: EngineState{State: "running"}} }},
		{"active run", func() { s.engine = nil; s.runs = []*runEntry{{Task: RunTask{TaskId: "run-1", State: "running"}}} }},
	} {
		s.mu.Lock()
		tc.set()
		s.mu.Unlock()
		if err := s.DeleteManagedAsset("model", "safe.gguf"); err == nil || err.Code != "conflict" || err.Details["reason"] != "workspace_busy" {
			t.Fatalf("%s: expected workspace_busy conflict, got %+v", tc.label, err)
		}
	}
	s.mu.Lock()
	s.runs = nil
	s.mu.Unlock()
	if err := s.DeleteManagedAsset("model", "run-evidence"); err == nil || err.Code != "asset_not_deletable" {
		t.Fatalf("expected asset_not_deletable for sealed evidence marker, got %+v", err)
	}
	mustExist(t, filepath.Join(evidenceDir, "manifest.json"))

	overlapModel := filepath.Join(resultsRoot, "nested-model")
	mustMkdir(t, overlapModel)
	raw, _ := json.Marshal(inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition,
		Models:     []inferyard.ScannedModel{{Path: overlapModel, Name: "nested-model", Format: "directory", Available: true}},
		Engines:    []inferyard.ScannedEngine{},
	})
	s.mu.Lock()
	s.settings.ExtraModelsRoots, s.assets.Parsed, s.assets.Snapshot = []string{resultsRoot}, nil, raw
	s.mu.Unlock()
	if err := s.DeleteManagedAsset("model", "nested-model"); err == nil || err.Code != "asset_not_deletable" {
		t.Fatalf("expected asset_not_deletable for ResultsRoot overlap, got %+v", err)
	}
}

func TestDeleteManagedAssetInternalAndEscapingSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks not used on Windows test fixture")
	}
	_, base := isolatedHomeAndBase(t)
	ws, modelsRoot := filepath.Join(base, "ws"), filepath.Join(base, "models")
	outsideSecret := filepath.Join(base, "outside-secret.txt")
	mustMkdir(t, modelsRoot)
	mustWriteFile(t, outsideSecret, []byte("keep"), 0o644)

	safeEngineDir := filepath.Join(ws, "engines", "llama-safe")
	safeBin := filepath.Join(safeEngineDir, "bin", "llama-server")
	mustWriteFile(t, safeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	mustWriteFile(t, filepath.Join(safeEngineDir, "bin", "libfoo.0.dylib"), []byte("lib"), 0o644)
	mustWriteFile(t, filepath.Join(safeEngineDir, "engine-prepare.json"), []byte(`{"out":"`+filepath.ToSlash(safeEngineDir)+`"}`), 0o644)
	must(t, os.Symlink("libfoo.0.dylib", filepath.Join(safeEngineDir, "bin", "libfoo.dylib")))

	escapeEngineDir := filepath.Join(ws, "engines", "llama-escape")
	escapeBin := filepath.Join(escapeEngineDir, "bin", "llama-server")
	mustWriteFile(t, escapeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	mustWriteFile(t, filepath.Join(escapeEngineDir, "engine-prepare.json"), []byte(`{"out":"`+filepath.ToSlash(escapeEngineDir)+`"}`), 0o644)
	must(t, os.Symlink(outsideSecret, filepath.Join(escapeEngineDir, "bin", "escape.dylib")))

	t.Cleanup(SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		engines := []inferyard.ScannedEngine{}
		for _, bin := range []string{safeBin, escapeBin} {
			if info, err := os.Stat(bin); err == nil {
				engines = append(engines, inferyard.ScannedEngine{Path: bin, ModifiedNs: info.ModTime().UnixNano()})
			}
		}
		return mockAssetScanExecution(nil, engines), nil
	}))
	s := testService(t)
	s.mu.Lock()
	s.settings.WorkspaceRoot, s.settings.ExtraModelsRoots = &ws, []string{modelsRoot}
	s.mu.Unlock()

	var safeName, escapeName string
	for _, eng := range s.Registry().Engines {
		switch eng.Path {
		case safeBin:
			safeName = eng.Name
		case escapeBin:
			escapeName = eng.Name
		}
	}
	if safeName == "" || escapeName == "" || safeName == escapeName {
		t.Fatalf("expected distinct scanned engines, got %+v", s.Registry().Engines)
	}
	mustAPI(t, s.DeleteManagedAsset("engine", safeName))
	mustNotExist(t, safeEngineDir)
	wait(t, func() bool { return !s.Registry().Refreshing })
	if err := s.DeleteManagedAsset("engine", escapeName); err == nil || err.Code != "asset_not_deletable" {
		t.Fatalf("expected asset_not_deletable for escaping symlink, got %+v", err)
	}
	mustExist(t, escapeEngineDir)
	mustExist(t, outsideSecret)
}

func TestRegistryStorageMetricsDedupeAndSymlinkDeleteProtection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks not used on Windows test fixture")
	}
	_, base := isolatedHomeAndBase(t)
	modelsRoot := filepath.Join(base, "models")

	iq3Dir := filepath.Join(modelsRoot, "model-iq3s")
	q2Dir := filepath.Join(modelsRoot, "model-q2kxl")
	sharedBaseDir := filepath.Join(modelsRoot, "shared-base")
	consumerDir := filepath.Join(modelsRoot, "split-consumer")
	originDir := filepath.Join(modelsRoot, "dir-origin")
	dirConsumer := filepath.Join(modelsRoot, "dir-consumer")
	selfDir := filepath.Join(modelsRoot, "dir-self")

	ngramFile := filepath.Join(iq3Dir, "Qwen4-35B-A3B-ngram-Q8_0.gguf")
	iq3S1 := filepath.Join(iq3Dir, "IQ3_S-00001-of-00002.gguf")
	iq3S2 := filepath.Join(iq3Dir, "IQ3_S-00002-of-00002.gguf")
	q2S1 := filepath.Join(q2Dir, "Q2_K_XL-00001-of-00002.gguf")
	q2S2 := filepath.Join(q2Dir, "Q2_K_XL-00002-of-00002.gguf")
	sharedBase := filepath.Join(sharedBaseDir, "base.gguf")
	consS1 := filepath.Join(consumerDir, "Cons-00001-of-00002.gguf")
	consS2 := filepath.Join(consumerDir, "Cons-00002-of-00002.gguf")

	mustWriteFile(t, ngramFile, make([]byte, 400), 0o644)
	mustWriteFile(t, iq3S1, make([]byte, 1000), 0o644)
	mustWriteFile(t, q2S1, make([]byte, 800), 0o644)
	mustWriteFile(t, sharedBase, make([]byte, 500), 0o644)
	mustWriteFile(t, consS1, make([]byte, 300), 0o644)
	must(t, os.Symlink(filepath.Base(ngramFile), iq3S2))
	must(t, os.Symlink(filepath.Join("..", "model-iq3s", filepath.Base(ngramFile)), q2S2))
	must(t, os.Symlink(filepath.Join("..", "shared-base", "base.gguf"), consS2))

	mustWriteFile(t, filepath.Join(originDir, "model.safetensors"), make([]byte, 600), 0o644)
	mustMkdir(t, dirConsumer)
	must(t, os.Symlink(filepath.Join("..", "dir-origin", "model.safetensors"), filepath.Join(dirConsumer, "model.safetensors")))

	mustWriteFile(t, filepath.Join(selfDir, "real.safetensors"), make([]byte, 200), 0o644)
	must(t, os.Symlink("real.safetensors", filepath.Join(selfDir, "alias.safetensors")))

	scannedModels := []inferyard.ScannedModel{
		{Path: iq3S1, Name: "IQ3_S", Format: "gguf", SizeBytes: ptr(int64(1400)), Available: true},
		{Path: q2S1, Name: "Q2_K_XL", Format: "gguf", SizeBytes: ptr(int64(1200)), Available: true},
		{Path: sharedBase, Name: "shared-base", Format: "gguf", SizeBytes: ptr(int64(500)), Available: true},
		{Path: consS1, Name: "Cons", Format: "gguf", SizeBytes: ptr(int64(800)), Available: true},
		{Path: originDir, Name: "dir-origin", Format: "directory", SizeBytes: ptr(int64(600)), Available: true},
		{Path: selfDir, Name: "dir-self", Format: "directory", SizeBytes: ptr(int64(200)), Available: true},
	}
	t.Cleanup(SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		list := []inferyard.ScannedModel{}
		for _, m := range scannedModels {
			if _, err := os.Stat(m.Path); err == nil {
				list = append(list, m)
			}
		}
		return mockAssetScanExecution(list, nil), nil
	}))
	s := testService(t)
	s.mu.Lock()
	s.settings.WorkspaceRoot = &base
	s.assets.Parsed = &inferyard.AssetScan{Definition: inferyard.AssetScanDefinition, Models: scannedModels, Engines: []inferyard.ScannedEngine{}}
	s.mu.Unlock()

	reg := s.Registry()
	// Shared ngramFile (400) and sharedBase (500) must each be counted once:
	// 1000 + 800 + 400 + 500 + 300 + 600 + 200 = 3800 (not 4700).
	if reg.TotalModelBytes != 3800 {
		t.Fatalf("TotalModelBytes = %d, want deduped 3800", reg.TotalModelBytes)
	}

	byPath := map[string]ModelAsset{}
	for _, m := range reg.Models {
		byPath[m.Path] = m
	}
	canonBase, _ := canonical(sharedBase)
	canonOrigin, _ := canonical(originDir)
	canonQ2, _ := canonical(q2S1)
	canonSelf, _ := canonical(selfDir)
	canonNgram, _ := canonical(ngramFile)
	canonIQ3Dir, _ := canonical(iq3Dir)
	canonQ2Dir, _ := canonical(q2Dir)

	if byPath[canonBase].Deletable {
		t.Fatalf("shared-base referenced by split-consumer symlink must not be Deletable: %+v", byPath[canonBase])
	}
	if byPath[canonOrigin].Deletable {
		t.Fatalf("dir-origin referenced by dir-consumer symlink must not be Deletable: %+v", byPath[canonOrigin])
	}
	if !byPath[canonQ2].Deletable {
		t.Fatalf("q2kxl holding outbound symlink to shared shard must remain Deletable: %+v", byPath[canonQ2])
	}
	if !byPath[canonSelf].Deletable {
		t.Fatalf("dir-self with only internal symlink must remain Deletable: %+v", byPath[canonSelf])
	}

	// Direct direction check: deleting iq3s/ngram-Q8_0.gguf or iq3s dir is blocked, while deleting q2kxl dir is not.
	refs := collectModelSymlinkRefs([]string{modelsRoot})
	if !isTargetReferencedByOtherModelSymlink(canonNgram, canonNgram, false, refs) {
		t.Fatal("expected iq3s/ngram-Q8_0.gguf to be protected by q2kxl symlink")
	}
	if !isTargetReferencedByOtherModelSymlink(canonIQ3Dir, canonIQ3Dir, true, refs) {
		t.Fatal("expected iq3s directory containing symlink target to be protected")
	}
	if isTargetReferencedByOtherModelSymlink(canonQ2Dir, canonQ2Dir, true, refs) {
		t.Fatal("deleting q2kxl dir (outbound symlink) must not be blocked by symlink target protection")
	}

	// Inspect/Delete fail on protected targets and leave them intact.
	if _, err := s.InspectDeleteAsset("model", byPath[canonBase].Name); err == nil || err.Code != "asset_not_deletable" {
		t.Fatalf("expected asset_not_deletable inspecting shared-base, got %+v", err)
	}
	if err := s.DeleteManagedAsset("model", byPath[canonBase].Name); err == nil || err.Code != "asset_not_deletable" {
		t.Fatalf("expected asset_not_deletable deleting shared-base, got %+v", err)
	}
	if err := s.DeleteManagedAsset("model", byPath[canonOrigin].Name); err == nil || err.Code != "asset_not_deletable" {
		t.Fatalf("expected asset_not_deletable deleting dir-origin, got %+v", err)
	}
	mustExist(t, sharedBase)
	mustExist(t, filepath.Join(originDir, "model.safetensors"))

	// Deleting q2kxl and dir-self succeeds and preserves the shared target in iq3s.
	mustAPI(t, s.DeleteManagedAsset("model", byPath[canonQ2].Name))
	mustNotExist(t, q2S1)
	mustExist(t, ngramFile)
	wait(t, func() bool { return !s.Registry().Refreshing })

	mustAPI(t, s.DeleteManagedAsset("model", byPath[canonSelf].Name))
	mustNotExist(t, selfDir)
}
