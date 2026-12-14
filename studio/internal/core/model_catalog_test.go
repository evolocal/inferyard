package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/catalog"
	"os"
	"path/filepath"
	"testing"
)

func TestModelCatalogForHardwarePureGoCacheAndFallbacks(t *testing.T) {
	newCatalogService := func(t *testing.T) *Service {
		t.Helper()
		svc, err := New(t.Context(), Options{
			SettingsPath: filepath.Join(t.TempDir(), "settings.json"),
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { svc.Shutdown(context.Background()) })
		return svc
	}

	t.Run("refreshed catalog.bundle.json is evaluated in pure Go", func(t *testing.T) {
		cacheDir := t.TempDir()
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", cacheDir)
		repoDir := catalog.FindRepoModelsDir()
		if repoDir == "" {
			t.Skip("repo models/ directory not found")
		}
		catDoc, evMap, err := catalog.LoadFromDir(repoDir)
		if err != nil {
			t.Fatal(err)
		}
		bundleBytes, err := json.Marshal(map[string]any{"catalog": catDoc, "evidence": evMap})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cacheDir, "catalog.bundle.json"), bundleBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		svc := newCatalogService(t)
		snap, apiErr := svc.ModelCatalogForHardware(t.Context(), json.RawMessage(`{"platform":"Linux","memory_total_bytes":34359738368}`))
		if apiErr != nil {
			t.Fatalf("ModelCatalogForHardware failed: %+v", apiErr)
		}
		if snap.SourceKind != "cache" {
			t.Fatalf("expected pure-Go cache snapshot, got source_kind=%q", snap.SourceKind)
		}
	})

	t.Run("corrupted catalog.bundle.json falls back to bundled catalog in pure Go", func(t *testing.T) {
		cacheDir := t.TempDir()
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", cacheDir)
		if err := os.WriteFile(filepath.Join(cacheDir, "catalog.bundle.json"), []byte(`{"catalog":{"models":[]}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		svc := newCatalogService(t)
		snap, apiErr := svc.ModelCatalogForHardware(t.Context(), json.RawMessage(`{"platform":"Linux","memory_total_bytes":34359738368}`))
		if apiErr != nil {
			t.Fatalf("ModelCatalogForHardware failed: %+v", apiErr)
		}
		if snap.SourceKind != "bundled" {
			t.Fatalf("expected bundled fallback snapshot, got source_kind=%q", snap.SourceKind)
		}
	})

	t.Run("empty hardware evaluates local hardware in pure Go and updates live snapshot", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		prevLive := LiveModelCatalogSnapshot()
		t.Cleanup(func() { SetLiveModelCatalogSnapshot(prevLive) })
		SetLiveModelCatalogSnapshot(nil)

		svc := newCatalogService(t)
		snap, apiErr := svc.ModelCatalogForHardware(t.Context(), nil)
		if apiErr != nil {
			t.Fatalf("ModelCatalogForHardware(nil) failed: %+v", apiErr)
		}
		if len(snap.Families) == 0 || snap.Hardware.Platform == "" {
			t.Fatalf("expected pure-Go local catalog evaluation, got families=%d hw=%+v", len(snap.Families), snap.Hardware)
		}
		if live := LiveModelCatalogSnapshot(); live == nil || len(live.Families) != len(snap.Families) {
			t.Fatalf("expected live snapshot updated on empty hardware call, got %+v", live)
		}
	})

	t.Run("non-object hardware JSON returns invalid_request", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		svc := newCatalogService(t)
		_, apiErr := svc.ModelCatalogForHardware(t.Context(), json.RawMessage(`["not-an-object"]`))
		if apiErr == nil || apiErr.Code != "invalid_request" {
			t.Fatalf("expected invalid_request for non-object hardware JSON, got %+v", apiErr)
		}
	})
}
