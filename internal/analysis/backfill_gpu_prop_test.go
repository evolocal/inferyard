package analysis

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/store"
	"pgregory.net/rapid"
)

// TestPropBackfillTrialPreservesSealedRunAndFinishedAt verifies INF-696-analysis-01:
// When a run in WorkspaceDB is already sealed:
// - if TelemetryIndexed == true, BackfillTrialToStore is a strict no-op returning
//   the identical RunRecord (same RunDigest, FinishedAt, Status) with zero mutation;
// - if TelemetryIndexed == false, BackfillTrialToStore indexes telemetry, preserves
//   the original FinishedAt, sets TelemetryIndexed == true, and subsequent calls
//   are strictly idempotent.
func TestPropBackfillTrialPreservesSealedRunAndFinishedAt(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	iter := 0
	baseTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	rapid.Check(t, func(t *rapid.T) {
		iter++
		runID := fmt.Sprintf("prop-sealed-%d-%s", iter, rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(t, "suffix"))
		runDir := filepath.Join(ws, "runs", runID)
		initialIndexed := rapid.Bool().Draw(t, "initialTelemetryIndexed")
		origOffset := rapid.Int64Range(0, 10_000_000).Draw(t, "origOffsetSec")
		deltaOffset := rapid.Int64Range(60, 10_000_000).Draw(t, "deltaOffsetSec")
		origFinishedAt := baseTime.Add(time.Duration(origOffset) * time.Second).Format(time.RFC3339)
		newFinishedAt := baseTime.Add(time.Duration(origOffset+deltaOffset) * time.Second).Format(time.RFC3339)

		nSamples := rapid.IntRange(1, 5).Draw(t, "nSamples")
		samples := make([]map[string]any, nSamples)
		for i := range nSamples {
			samples[i] = map[string]any{
				"metric_name":  "service_rss",
				"value":        float64(rapid.Int64Range(1024, 1<<30).Draw(t, "rss")),
				"monotonic_ns": int64(1_000_000_000 + i*10_000_000),
				"phase":        "formal",
				"utc":          origFinishedAt,
			}
		}
		repeats := rapid.IntRange(1, 3).Draw(t, "repeats")

		// Build the canonical TrialData whose run was previously sealed at origFinishedAt.
		td := &TrialData{
			Root: runDir,
			Run:  map[string]any{"run_id": runID},
			Config: map[string]any{
				"model":  map[string]any{"display_name": "Test-Model"},
				"engine": map[string]any{"adapter": "llama-cpp"},
			},
			Bundle:         map[string]any{"bundle_id": "zh-core", "version": "3.0.0"},
			Summary:        map[string]any{"completeness": "complete", "stop_reason": "plan_finished"},
			Manifest:       map[string]any{"created_at": origFinishedAt},
			ManifestSealed: true,
			Samples:        samples,
		}

		// Seed the already-sealed run in WorkspaceDB matching the original trial state.
		seedRec, seedSeal, _, seedTel := buildStoreRecordsFromTrial(td, canonicalRunDirPath(runDir), "", "")
		seedRec.Sealed = false
		seedRec.TelemetryIndexed = false
		if err := wdb.UpsertRun(ctx, seedRec); err != nil {
			t.Fatalf("seed UpsertRun: %v", err)
		}
		if initialIndexed {
			if err := wdb.ReplaceRunTelemetry(ctx, runID, seedTel); err != nil {
				t.Fatalf("seed ReplaceRunTelemetry: %v", err)
			}
		}
		seedSeal.TelemetryIndexed = initialIndexed
		if _, err := wdb.SealRun(ctx, seedSeal); err != nil {
			t.Fatalf("seed SealRun: %v", err)
		}

		before, found, err := wdb.GetRun(ctx, runID)
		if err != nil || !found || !before.Sealed {
			t.Fatalf("seeded sealed run missing: found=%v sealed=%v err=%v", found, before.Sealed, err)
		}

		// Now mutate Manifest["created_at"] to a different timestamp (or empty, triggering time.Now())
		// so any regression that fails to preserve existing.FinishedAt will fail or mutate FinishedAt.
		if rapid.Bool().Draw(t, "emptyManifestCreatedAt") {
			td.Manifest = map[string]any{}
		} else {
			td.Manifest = map[string]any{"created_at": newFinishedAt}
		}
		if initialIndexed {
			// Also mutate non-sealed metadata to verify sealed+indexed runs short-circuit with zero mutation.
			td.Config = map[string]any{
				"model":  map[string]any{"display_name": "Mutated-Model"},
				"engine": map[string]any{"adapter": "llama-cpp"},
			}
		}

		var firstAfter store.RunRecord
		for callIdx := range repeats {
			got, bErr := BackfillTrialToStore(ctx, wdb, td, runDir, "")
			if bErr != nil {
				t.Fatalf("BackfillTrialToStore call %d failed: %v", callIdx, bErr)
			}
			stored, sFound, sErr := wdb.GetRun(ctx, runID)
			if sErr != nil || !sFound {
				t.Fatalf("GetRun after call %d failed: found=%v err=%v", callIdx, sFound, sErr)
			}
			if !got.Sealed || !stored.Sealed {
				t.Fatalf("call %d unsealed run: got.Sealed=%v stored.Sealed=%v", callIdx, got.Sealed, stored.Sealed)
			}
			if got.FinishedAt != before.FinishedAt || stored.FinishedAt != before.FinishedAt {
				t.Fatalf("call %d overwrote FinishedAt: got=%q stored=%q want=%q", callIdx, got.FinishedAt, stored.FinishedAt, before.FinishedAt)
			}
			if got.Status != before.Status || stored.Status != before.Status {
				t.Fatalf("call %d mutated Status: got=%q stored=%q want=%q", callIdx, got.Status, stored.Status, before.Status)
			}

			if initialIndexed {
				if got.RunDigest != before.RunDigest || stored.RunDigest != before.RunDigest {
					t.Fatalf("already-indexed sealed run mutated RunDigest on call %d: got=%q stored=%q want=%q", callIdx, got.RunDigest, stored.RunDigest, before.RunDigest)
				}
				if got.ModelName != before.ModelName || stored.ModelName != before.ModelName {
					t.Fatalf("already-indexed sealed run mutated ModelName on call %d", callIdx)
				}
			} else {
				if !got.TelemetryIndexed || !stored.TelemetryIndexed {
					t.Fatalf("call %d failed to set TelemetryIndexed=true", callIdx)
				}
				telRows, tErr := wdb.ListRunTelemetry(ctx, runID, store.Budget{})
				if tErr != nil || len(telRows) != nSamples {
					t.Fatalf("call %d telemetry rows = %d (err=%v), want %d", callIdx, len(telRows), tErr, nSamples)
				}
				if callIdx == 0 {
					firstAfter = got
				} else if got.RunDigest != firstAfter.RunDigest || got.FinishedAt != firstAfter.FinishedAt || got.Status != firstAfter.Status {
					t.Fatalf("call %d not idempotent after telemetry upgrade: got=%+v first=%+v", callIdx, got, firstAfter)
				}
			}
		}
	})
}

// TestPropEnvironmentGPUSummaryStructuredParsingAndDedup verifies INF-CORE-ad51a97c-01:
// EnvironmentGPUSummary returns "" for inactive backends or non-observed statuses,
// preserves first-seen casing and order while aggregating case-insensitive duplicate
// devices as "Nx Name" joined by " + " with exact total multiplicity, and trims
// legacy string inputs.
func TestPropEnvironmentGPUSummaryStructuredParsingAndDedup(t *testing.T) {
	baseNames := []string{
		"NVIDIA RTX 4090", "Apple M4 Max", "AMD Radeon RX 7900 XTX", "NVIDIA H100", "Intel Arc A770",
	}
	fieldKeys := []string{"name", "model", "chipset"}

	rapid.Check(t, func(t *rapid.T) {
		inputKind := rapid.SampledFrom([]string{"string", "non_map", "structured"}).Draw(t, "inputKind")
		switch inputKind {
		case "string":
			s := rapid.String().Draw(t, "legacyStr")
			if got := EnvironmentGPUSummary(s); got != strings.TrimSpace(s) {
				t.Fatalf("EnvironmentGPUSummary(%q) = %q, want %q", s, got, strings.TrimSpace(s))
			}
			return
		case "non_map":
			raw := rapid.SampledFrom([]any{nil, 42, true, []any{"RTX 4090"}}).Draw(t, "nonMap")
			if got := EnvironmentGPUSummary(raw); got != "" {
				t.Fatalf("EnvironmentGPUSummary(%#v) = %q, want empty", raw, got)
			}
			return
		}

		backend := rapid.SampledFrom([]string{
			"cuda", "metal", "hip", "", "not_observed", "not_used", "none", " NONE ", " Not_Observed ",
		}).Draw(t, "backend")
		status := rapid.SampledFrom([]string{
			"observed", " OBSERVED ", "", "unavailable", "error", "failed",
		}).Draw(t, "status")

		nDevs := rapid.IntRange(0, 6).Draw(t, "nDevs")
		devices := make([]any, 0, nDevs)
		var nonEmptyNames []string
		for range nDevs {
			if rapid.Bool().Draw(t, "emptyDev") {
				devices = append(devices, map[string]any{"name": "   "})
				continue
			}
			name := rapid.SampledFrom(baseNames).Draw(t, "gpuName")
			caseMode := rapid.IntRange(0, 2).Draw(t, "caseMode")
			switch caseMode {
			case 1:
				name = strings.ToLower(name)
			case 2:
				name = strings.ToUpper(name)
			}
			key := rapid.SampledFrom(fieldKeys).Draw(t, "fieldKey")
			devices = append(devices, map[string]any{key: " " + name + " "})
			nonEmptyNames = append(nonEmptyNames, name)
		}

		snapshot := map[string]any{
			"backend": backend,
			"status":  status,
			"devices": devices,
		}
		got := EnvironmentGPUSummary(snapshot)

		normBackend := strings.ToLower(strings.TrimSpace(backend))
		normStatus := strings.ToLower(strings.TrimSpace(status))
		inactiveBackend := normBackend == "not_observed" || normBackend == "not_used" || normBackend == "none"
		inactiveStatus := normStatus != "" && normStatus != "observed"

		if inactiveBackend || inactiveStatus || len(nonEmptyNames) == 0 {
			if got != "" {
				t.Fatalf("EnvironmentGPUSummary(backend=%q, status=%q, devs=%d) = %q, want empty", backend, status, len(nonEmptyNames), got)
			}
			return
		}

		// Verify exact first-seen order, casing, "Nx Name" aggregation, and sum of multiplicities.
		type group struct {
			first string
			count int
		}
		var groups []group
		idxByKey := map[string]int{}
		for _, nm := range nonEmptyNames {
			k := strings.ToLower(nm)
			if idx, ok := idxByKey[k]; ok {
				groups[idx].count++
			} else {
				idxByKey[k] = len(groups)
				groups = append(groups, group{first: nm, count: 1})
			}
		}

		parts := strings.Split(got, " + ")
		if len(parts) != len(groups) {
			t.Fatalf("EnvironmentGPUSummary parts = %v, want %d groups (%+v)", parts, len(groups), groups)
		}
		totalMultiplicity := 0
		for i, part := range parts {
			g := groups[i]
			wantPart := g.first
			if g.count > 1 {
				wantPart = fmt.Sprintf("%dx %s", g.count, g.first)
			}
			if part != wantPart {
				t.Fatalf("part[%d] = %q, want %q (all=%q)", i, part, wantPart, got)
			}
			if g.count > 1 {
				nStr, _, _ := strings.Cut(part, "x ")
				nVal, err := strconv.Atoi(nStr)
				if err != nil {
					t.Fatalf("invalid multiplicity prefix in %q: %v", part, err)
				}
				totalMultiplicity += nVal
			} else {
				totalMultiplicity++
			}
		}
		if totalMultiplicity != len(nonEmptyNames) {
			t.Fatalf("sum of multiplicities = %d, want %d (got=%q)", totalMultiplicity, len(nonEmptyNames), got)
		}
	})
}
