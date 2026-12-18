package e2e

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/platforms"
)

func TestFakeGGUFFitsTight8GBAppleSiliconAt64K(t *testing.T) {
	modelPath := filepath.Join(t.TempDir(), "fake-262k.gguf")
	if err := os.WriteFile(modelPath, append(fakeGGUFWithContext(262144), make([]byte, 4096)...), 0o600); err != nil {
		t.Fatal(err)
	}
	models, err := platforms.DiscoverModels(context.Background(), nil, modelPath)
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	if len(models) != 1 || models[0]["status"] != "available" {
		t.Fatalf("expected available fake GGUF model, got %+v", models)
	}
	if models[0]["block_count"] != int64(1) || models[0]["head_count_kv"] != int64(1) || models[0]["head_dim"] != int64(64) {
		t.Fatalf("expected minimal KV arch fields on fake GGUF, got %+v", models[0])
	}

	tightHW := map[string]any{
		"platform":               "Darwin",
		"apple_silicon":          true,
		"logical_cpus":           int64(8),
		"memory_total_bytes":     int64(8 * platforms.GIB),
		"memory_available_bytes": int64(164 * platforms.GIB / 100), // ~1.64 GiB available on 8 GB M2 runner
		"disk_free_bytes":        int64(100 * platforms.GIB),
		"gpu":                    map[string]any{"devices": []any{map[string]any{"name": "Apple M2", "metal_supported": true}}},
	}
	rec := platforms.RecommendWithContext(tightHW, models, false, 65536)
	if rec["status"] != "recommended" {
		t.Fatalf("expected synthetic fake GGUF to pass 64K preflight on 1.64 GiB 8 GB M2, got %+v", rec)
	}
}
