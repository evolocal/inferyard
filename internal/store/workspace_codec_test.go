package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestCompactConfigSnapshotPreservesNestedOverrides(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantSec bool
		wantMem bool
	}{
		{
			name:    "security_dot_override",
			raw:     `{"model":{"display_name":"Qwen3-4B"},"security":{"override":true}}`,
			wantSec: true,
		},
		{
			name:    "security_dot_security_override",
			raw:     `{"model":{"display_name":"Qwen3-4B"},"security":{"security_override":true}}`,
			wantSec: true,
		},
		{
			name:    "array_nested_security_override",
			raw:     `{"model":{"display_name":"Qwen3-4B"},"candidates":[{"security_override":true}]}`,
			wantSec: true,
		},
		{
			name:    "launch_config_memory_override",
			raw:     `{"model":{"display_name":"Qwen3-4B"},"launch_config":{"memory_override":true}}`,
			wantMem: true,
		},
		{
			name:    "array_nested_memory_override",
			raw:     `{"model":{"display_name":"Qwen3-4B"},"items":[{"memory_override":true}]}`,
			wantMem: true,
		},
		{
			name:    "documents_config_payload_depth5_security_override",
			raw:     `{"documents":{"config":{"payload":{"d1":{"d2":{"d3":{"d4":{"d5":{"security_override":true}}}}}}}}}`,
			wantSec: true,
		},
		{
			name:    "documents_config_payload_depth6_ignored",
			raw:     `{"documents":{"config":{"payload":{"d1":{"d2":{"d3":{"d4":{"d5":{"d6":{"security_override":true}}}}}}}}}}`,
			wantSec: false,
		},
		{
			name:    "clean_config_has_no_overrides",
			raw:     `{"model":{"display_name":"Qwen3-4B"},"engine":{"family":"llama-cpp","backend":"metal"}}`,
			wantSec: false,
			wantMem: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			compacted := compactConfigSnapshotJSON(tc.raw)
			var out map[string]any
			if err := json.Unmarshal([]byte(compacted), &out); err != nil {
				t.Fatalf("unmarshal compacted %q: %v", compacted, err)
			}
			gotSec, _ := out["security_override"].(bool)
			gotMem, _ := out["memory_override"].(bool)
			if gotSec != tc.wantSec || gotMem != tc.wantMem {
				t.Fatalf("compactConfigSnapshotJSON(%s) = %s (sec=%v mem=%v), want sec=%v mem=%v",
					tc.name, compacted, gotSec, gotMem, tc.wantSec, tc.wantMem)
			}
		})
	}
}

func TestUpsertAndSealRunPreservesNestedOverrides(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	rawCfg := `{"model":{"display_name":"Qwen3-4B"},"security":{"override":true},"launch_config":{"memory_override":true}}`
	if err := wdb.UpsertRun(ctx, RunRecord{
		RunID:              "r-nested-ov",
		RunPath:            "db://runs/r-nested-ov",
		ModelName:          "Qwen3-4B",
		ConfigSnapshotJSON: rawCfg,
	}); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}
	if _, err := wdb.SealRun(ctx, RunSealParams{
		RunID:              "r-nested-ov",
		Status:             "complete",
		Completeness:       "complete",
		ConfigSnapshotJSON: rawCfg,
	}); err != nil {
		t.Fatalf("SealRun: %v", err)
	}
	rec, found, err := wdb.GetRun(ctx, "r-nested-ov")
	if err != nil || !found {
		t.Fatalf("GetRun: found=%v err=%v", found, err)
	}
	if !strings.Contains(rec.ConfigSnapshotJSON, `"security_override":true`) || !strings.Contains(rec.ConfigSnapshotJSON, `"memory_override":true`) {
		t.Fatalf("expected compacted snapshot to keep both overrides, got %s", rec.ConfigSnapshotJSON)
	}
}
