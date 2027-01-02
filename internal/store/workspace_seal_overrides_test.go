package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSealRunMonotonicOverrideEnrichmentAndImmutability(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	wdb, err := OpenWorkspaceDB(dir, OpenOptions{RootDir: dir})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	t.Cleanup(func() { _ = wdb.Close() })

	baseCfg := `{"engine":{"backend":"metal","family":"llama-cpp"},"model":{"display_name":"Qwen3-4B"}}`
	dec := 55.5
	baseSeal := RunSealParams{
		RunID:              "reseal-run-1",
		Status:             "complete",
		Completeness:       "complete",
		StopReason:         "plan_finished",
		FinishedAt:         "2026-04-01T12:00:00Z",
		ScorerVersion:      "phase2.v3",
		BundleVersion:      "3.0.0",
		PassedCases:        4,
		ValidCases:         4,
		TotalCases:         4,
		DecodeTPS:          &dec,
		TelemetryIndexed:   false,
		ConfigSnapshotJSON: baseCfg,
	}
	if err := wdb.BeginRun(ctx, RunRecord{
		RunID:              "reseal-run-1",
		RunPath:            "db://runs/reseal-run-1",
		BundleID:           "zh-smoke",
		ModelName:          "Qwen3-4B",
		EngineFamily:       "llama-cpp",
		Backend:            "metal",
		StartedAt:          "2026-04-01T11:59:00Z",
		ConfigSnapshotJSON: baseCfg,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	digest, err := wdb.SealRun(ctx, baseSeal)
	if err != nil || !IsValidHexSHA256(digest) {
		t.Fatalf("initial SealRun: digest=%q err=%v", digest, err)
	}

	enriched := baseSeal
	enriched.RunDigest = digest
	enriched.TelemetryIndexed = true
	enriched.MemoryOverride = true
	enriched.ConfigSnapshotJSON = `{"engine":{"backend":"metal","family":"llama-cpp"},"memory_override":true,"model":{"display_name":"Qwen3-4B"},"security_override":true}`
	gotDigest, err := wdb.SealRun(ctx, enriched)
	if err != nil || gotDigest != digest {
		t.Fatalf("monotonic override SealRun = (%q, %v), want (%q, nil)", gotDigest, err, digest)
	}
	stored, found, err := wdb.GetRun(ctx, "reseal-run-1")
	if err != nil || !found {
		t.Fatalf("GetRun: found=%v err=%v", found, err)
	}
	if !stored.TelemetryIndexed || !stored.MemoryOverride || stored.RunDigest != digest {
		t.Fatalf("unexpected stored state: indexed=%v mem=%v digest=%q", stored.TelemetryIndexed, stored.MemoryOverride, stored.RunDigest)
	}
	if !strings.Contains(stored.ConfigSnapshotJSON, `"security_override":true`) || !strings.Contains(stored.ConfigSnapshotJSON, `"memory_override":true`) {
		t.Fatalf("expected persisted overrides in config_snapshot_json, got %s", stored.ConfigSnapshotJSON)
	}

	for name, mutate := range map[string]func(RunSealParams) RunSealParams{
		"downgrade_security_override": func(p RunSealParams) RunSealParams {
			p.ConfigSnapshotJSON = `{"engine":{"backend":"metal","family":"llama-cpp"},"memory_override":true,"model":{"display_name":"Qwen3-4B"}}`
			return p
		},
		"downgrade_memory_override": func(p RunSealParams) RunSealParams {
			p.ConfigSnapshotJSON = `{"engine":{"backend":"metal","family":"llama-cpp"},"model":{"display_name":"Qwen3-4B"},"security_override":true}`
			return p
		},
		"mutate_model_in_config": func(p RunSealParams) RunSealParams {
			p.ConfigSnapshotJSON = `{"engine":{"backend":"metal","family":"llama-cpp"},"memory_override":true,"model":{"display_name":"Tampered"},"security_override":true}`
			return p
		},
		"mutate_finished_at": func(p RunSealParams) RunSealParams {
			p.FinishedAt = "2026-04-02T00:00:00Z"
			return p
		},
		"mutate_passed_cases": func(p RunSealParams) RunSealParams {
			p.PassedCases = 3
			return p
		},
		"mutate_digest": func(p RunSealParams) RunSealParams {
			p.RunDigest = strings.Repeat("a", 64)
			if p.RunDigest == digest {
				p.RunDigest = strings.Repeat("b", 64)
			}
			return p
		},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := wdb.SealRun(ctx, mutate(enriched)); !errors.Is(err, errRunSealed) {
				t.Fatalf("SealRun(%s) = %v, want errRunSealed", name, err)
			}
		})
	}
}
