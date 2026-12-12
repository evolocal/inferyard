package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/catalog"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBuildFallbackModelCatalogSnapshotDelegatesToSharedCatalog(t *testing.T) {
	const gib = int64(1 << 30)

	// Windows RTX 3060 12 GiB + 64 GiB RAM should produce PolyStrata hybrid fits and 3 spotlight side picks.
	winSnap := BuildFallbackModelCatalogSnapshot("Windows", "cuda", 12*gib, 64*gib, 500*gib, "RTX 3060")
	if len(winSnap.Families) == 0 || winSnap.Spotlight.Primary == nil {
		t.Fatalf("expected populated Windows fallback snapshot, got families=%d primary=%+v", len(winSnap.Families), winSnap.Spotlight.Primary)
	}
	if len(winSnap.Spotlight.SidePicks) == 0 {
		t.Fatalf("expected spotlight side picks on Windows fallback snapshot")
	}
	foundHybrid, checkedMaxVRAM := false, false
	for _, fam := range winSnap.Families {
		for _, v := range fam.Variants {
			if v.Fit.Level == "hybrid" && v.Fit.ReasonCode == "hybrid_offload" {
				foundHybrid = true
			}
			// RecommendedArgsBackends filtering: cuda-only args should stay present on cuda.
			if v.ID == "model-qwen3-1.7b-q4km" && len(v.RecommendedArgs) == 0 {
				t.Fatalf("expected cuda recommended_args on %s", v.ID)
			}
			if v.ID == "model-lfm2-8b-a1b-q4km" {
				checkedMaxVRAM = true
				if v.Fit.Level != "fits" || v.Fit.ReasonCode != "smaller_tier_available" {
					t.Fatalf("expected max_vram cap on %s, got %+v", v.ID, v.Fit)
				}
			}
		}
	}
	if !foundHybrid || !checkedMaxVRAM {
		t.Fatalf("expected Windows hybrid (%v) and max_vram cap (%v)", foundHybrid, checkedMaxVRAM)
	}

	// macOS Metal should strip cuda-only recommended_args.
	macSnap := BuildFallbackModelCatalogSnapshot("Darwin", "metal", 48*gib, 64*gib, 500*gib, "Apple M3 Max")
	checkedSmallArgs := false
	for _, fam := range macSnap.Families {
		for _, v := range fam.Variants {
			if v.ID == "model-qwen3-1.7b-q4km" {
				checkedSmallArgs = true
				if len(v.RecommendedArgs) != 0 {
					t.Fatalf("metal must filter out cuda-only recommended_args on %s, got %v", v.ID, v.RecommendedArgs)
				}
			}
		}
	}
	if !checkedSmallArgs {
		t.Fatal("expected model-qwen3-1.7b-q4km in macOS catalog snapshot")
	}

	// Linux CPU-only should produce cpu_runs (never GPU optimal) and use cpu_recommended_args.
	cpuSnap := BuildFallbackModelCatalogSnapshot("Linux", "cpu", 0, 32*gib, 500*gib, "")
	for _, fam := range cpuSnap.Families {
		for _, v := range fam.Variants {
			if v.Fit.Level == "optimal" {
				t.Fatalf("CPU-only host must not yield GPU optimal fit: %s -> %+v", v.ID, v.Fit)
			}
			if v.ID == "model-lfm2-8b-a1b-q4km" && !slices.Equal(v.RecommendedArgs, []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}) {
				t.Fatalf("expected cpu_recommended_args on %s, got %v", v.ID, v.RecommendedArgs)
			}
		}
	}
}

func TestModelCatalogForHardwareUsesPureGoWithoutCLI(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	svc, err := New(t.Context(), Options{
		SettingsPath: filepath.Join(t.TempDir(), "settings.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Shutdown(context.Background())

	hw := json.RawMessage(`{
		"platform":"Darwin","architecture":"arm64","os_version":"15.4","apple_silicon":true,
		"memory_total_bytes":68719476736,"memory_available_bytes":51539607552,
		"models_disk_free_bytes":549755813888,
		"gpu":{"devices":[{"vendor":"Apple","name":"Apple M3 Max","metal_supported":true}]}
	}`)
	snap, apiErr := svc.ModelCatalogForHardware(t.Context(), hw)
	if apiErr != nil {
		t.Fatalf("ModelCatalogForHardware failed: %+v", apiErr)
	}
	if snap.SourceKind != "bundled" || snap.Hardware.Backend != "metal" || len(snap.Families) == 0 {
		t.Fatalf("unexpected bundled snapshot: source=%q backend=%q families=%d", snap.SourceKind, snap.Hardware.Backend, len(snap.Families))
	}
	foundQwen4MLX := false
	seenOn, seenPending := false, false
	for _, fam := range snap.Families {
		for _, v := range fam.Variants {
			if fam.ID == "qwen4-35b-a3b" && v.Engine == "mlx-lm" {
				foundQwen4MLX = true
			}
			if v.ID == "model-qwen3.8-27b-mlx-6bit" {
				if v.Evidence == nil || v.Evidence.ReasoningMode != "on" {
					t.Fatalf("expected reasoning_mode=on on %s, got %+v", v.ID, v.Evidence)
				}
				seenOn = true
			}
			if v.ID == "model-qwen3-0.6b-q8" {
				if v.Evidence != nil || v.CurationTier != "pending" {
					t.Fatalf("expected pending with no thinking-on measurement for %s, got %+v", v.ID, v.Evidence)
				}
				seenPending = true
			}
		}
	}
	if !foundQwen4MLX || !seenOn || !seenPending {
		t.Fatalf("expected qwen4-35b-a3b mlx-lm (%v), reasoning_mode=on (%v), and off-only pending (%v)", foundQwen4MLX, seenOn, seenPending)
	}
}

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
