package catalog

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestEvidenceLaunchConfigMemoryOverrideSanitizeAndSchema(t *testing.T) {
	onlyOverride := sanitizeEvidenceLaunchConfig(&EvidenceLaunchConfig{MemoryOverride: true})
	if onlyOverride == nil || !onlyOverride.MemoryOverride {
		t.Fatalf("expected MemoryOverride-only launch config to be preserved, got %+v", onlyOverride)
	}

	raw := sanitizeRawEvidenceLaunchConfig(map[string]any{
		"context_size":    int64(8192),
		"memory_override": true,
	})
	if raw == nil || !raw.MemoryOverride || raw.ContextSize == nil || *raw.ContextSize != 8192 {
		t.Fatalf("sanitizeRawEvidenceLaunchConfig = %+v", raw)
	}

	doc := map[string]any{
		"schema_version": 1,
		"definition":     "model-evidence.v1",
		"artifact_id":    "test-model-q4",
		"entries": []any{
			map[string]any{
				"engine":         "llama-cpp",
				"backends":       []any{"metal"},
				"suite":          "zh-core",
				"bundle_version": "3.0.0",
				"scorer_version": "phase2.v3",
				"passed":         30,
				"total":          40,
				"pass_rate":      0.75,
				"speed_tps":      25.5,
				"speed_metric":   "decode_tps",
				"peak_mem_bytes": int64(8 << 30),
				"hardware_label": "Apple M4 32GB",
				"launch_config": map[string]any{
					"memory_override": true,
					"context_size":    8192,
				},
			},
		},
	}
	if errs := validateEvidenceDocs([]rawEvidenceFile{{Key: "test-model-q4", Doc: doc}}, map[string]bool{"test-model-q4": true}, false); len(errs) > 0 {
		t.Fatalf("expected evidence schema to accept launch_config.memory_override, got %v", errs)
	}
}

func TestExtractEvidenceLaunchConfigWithOverrideReadsManifest(t *testing.T) {
	runDir := t.TempDir()
	raw, _ := json.Marshal(map[string]any{"schema_version": 3, "sealed": true, "memory_override": true})
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	lc := extractEvidenceLaunchConfigWithOverride("llama-cpp", nil, nil, nil, false, runDir)
	if lc == nil || !lc.MemoryOverride {
		t.Fatalf("expected manifest memory_override=true to initialize launch_config, got %+v", lc)
	}
}
