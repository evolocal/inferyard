package core

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func readManifestFileForTest(t *testing.T, enginesRoot string) enginesManifestFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(enginesRoot, enginesManifestFilename))
	if err != nil {
		t.Fatalf("read %s: %v", enginesManifestFilename, err)
	}
	var doc enginesManifestFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", enginesManifestFilename, err)
	}
	return doc
}

func TestEngineManifestRoundTripAndLegacySync(t *testing.T) {
	enginesRoot := filepath.Join(t.TempDir(), "engines")
	engineDir := filepath.Join(enginesRoot, "mlx-lm-0.32.2")
	want := managedEngineReceipt{
		Definition:  managedEngineDefinition,
		Family:      "mlx-lm",
		Version:     "0.32.2",
		ReleaseID:   "mlx-lm-0.32.2",
		BuildID:     "darwin-arm64-venv",
		InstallMode: managedEngineVenvInstallMode,
		SourceURL:   "https://user:secret@example.com/wheels/mlx_lm-0.32.2.whl?token=abc#frag",
		InstalledAt: "2026-12-08T10:00:00Z",
	}
	mustAPI(t, writeManagedEngineReceipt(engineDir, want))

	manifestPath := filepath.Join(enginesRoot, enginesManifestFilename)
	if runtime.GOOS != "windows" {
		info, err := os.Stat(manifestPath)
		must(t, err)
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("manifest perm = %o, want 0600", info.Mode().Perm())
		}
	}

	doc := readManifestFileForTest(t, enginesRoot)
	if doc.Definition != enginesManifestDefinition || strings.TrimSpace(doc.UpdatedAt) == "" {
		t.Fatalf("unexpected manifest header: %+v", doc)
	}
	entry, ok := doc.Engines["mlx-lm-0.32.2"]
	if !ok {
		t.Fatalf("missing manifest entry: %+v", doc.Engines)
	}
	wantSanitizedURL := "https://example.com/wheels/mlx_lm-0.32.2.whl"
	if entry.SourceURL != wantSanitizedURL || entry.Family != "mlx-lm" || entry.Version != "0.32.2" {
		t.Fatalf("unexpected manifest entry: %+v", entry)
	}

	legacyRaw, err := os.ReadFile(filepath.Join(engineDir, managedEngineReceiptName))
	must(t, err)
	if strings.Contains(string(legacyRaw), "secret") || strings.Contains(string(legacyRaw), "token=abc") || strings.Contains(string(legacyRaw), "#frag") {
		t.Fatalf("legacy receipt leaked sensitive URL parts: %s", legacyRaw)
	}

	// Removing legacy receipt still resolves cleanly from engines.manifest.json.
	must(t, os.Remove(filepath.Join(engineDir, managedEngineReceiptName)))
	got, ok := readManagedEngineReceipt(engineDir)
	if !ok || got.Family != "mlx-lm" || got.Version != "0.32.2" || got.SourceURL != wantSanitizedURL {
		t.Fatalf("readManagedEngineReceipt from manifest failed: ok=%v got=%+v", ok, got)
	}

	// Manifest entry takes priority while missing fields merge from legacy receipt.
	mustWriteJSON(t, filepath.Join(engineDir, managedEngineReceiptName), managedEngineReceipt{
		Definition: managedEngineDefinition, Family: "mlx-lm", Version: "0.31.0",
		ReleaseID: "rel-legacy", BuildID: "build-legacy", InstallMode: managedEngineVenvInstallMode,
		SourceURL: "https://u:p@example.com/legacy.whl?sig=1#top", InstalledAt: "2026-12-01T00:00:00Z",
	}, 0o600)
	must(t, upsertEngineManifestEntry(engineDir, managedEngineReceipt{
		Family: "mlx-lm", Version: "0.32.2", InstallMode: managedEngineVenvInstallMode,
	}))
	merged, ok := readManagedEngineReceipt(engineDir)
	if !ok || merged.Version != "0.32.2" || merged.ReleaseID != "rel-legacy" || merged.BuildID != "build-legacy" ||
		merged.SourceURL != "https://example.com/legacy.whl" || merged.InstalledAt != "2026-12-01T00:00:00Z" {
		t.Fatalf("unexpected merged receipt: ok=%v got=%+v", ok, merged)
	}
}

func TestEngineManifestConcurrentUpsertAndRemove(t *testing.T) {
	enginesRoot := filepath.Join(t.TempDir(), "engines")
	mustMkdir(t, enginesRoot)

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers*3)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			keepDir := filepath.Join(enginesRoot, fmt.Sprintf("keep-%02d", idx))
			dropDir := filepath.Join(enginesRoot, fmt.Sprintf("drop-%02d", idx))
			r := managedEngineReceipt{
				Family:      "llama-cpp",
				Version:     fmt.Sprintf("b%d", 8000+idx),
				InstallMode: "binary",
				SourceURL:   fmt.Sprintf("https://u:p@example.com/r/b%d?tok=%d#h", 8000+idx, idx),
			}
			if err := upsertEngineManifestEntry(keepDir, r); err != nil {
				errs <- err
				return
			}
			if err := upsertEngineManifestEntry(dropDir, r); err != nil {
				errs <- err
				return
			}
			if _, ok := readEngineManifestEntry(keepDir); !ok {
				errs <- fmt.Errorf("missing keep-%02d immediately after upsert", idx)
				return
			}
			if err := removeEngineManifestEntry(dropDir); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent manifest error: %v", err)
	}

	doc := readManifestFileForTest(t, enginesRoot)
	if len(doc.Engines) != workers {
		t.Fatalf("manifest entry count = %d, want %d (%+v)", len(doc.Engines), workers, doc.Engines)
	}
	for i := range workers {
		key := fmt.Sprintf("keep-%02d", i)
		entry, ok := doc.Engines[key]
		if !ok || entry.Version != fmt.Sprintf("b%d", 8000+i) || strings.Contains(entry.SourceURL, "tok=") {
			t.Fatalf("unexpected entry %s: ok=%v entry=%+v", key, ok, entry)
		}
	}
}
