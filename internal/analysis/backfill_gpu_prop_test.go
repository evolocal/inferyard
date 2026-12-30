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

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		runID := fmt.Sprintf("prop-sealed-%d-%s", iter, rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "suffix"))
		runDir := filepath.Join(ws, "runs", runID)
		initialIndexed := rapid.Bool().Draw(rt, "initialTelemetryIndexed")
		origOffset := rapid.Int64Range(0, 10_000_000).Draw(rt, "origOffsetSec")
		deltaOffset := rapid.Int64Range(60, 10_000_000).Draw(rt, "deltaOffsetSec")
		origFinishedAt := baseTime.Add(time.Duration(origOffset) * time.Second).Format(time.RFC3339)
		newFinishedAt := baseTime.Add(time.Duration(origOffset+deltaOffset) * time.Second).Format(time.RFC3339)

		nSamples := rapid.IntRange(1, 5).Draw(rt, "nSamples")
		samples := make([]map[string]any, nSamples)
		var wantPeakRSS int64
		for i := range nSamples {
			rss := rapid.Int64Range(1024, 1<<30).Draw(rt, "rss")
			if rss > wantPeakRSS {
				wantPeakRSS = rss
			}
			samples[i] = map[string]any{
				"metric_name":  "service_rss",
				"value":        float64(rss),
				"monotonic_ns": int64(1_000_000_000 + i*10_000_000),
				"phase":        "formal",
				"utc":          origFinishedAt,
			}
		}
		repeats := rapid.IntRange(1, 3).Draw(rt, "repeats")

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

		seedRec, seedSeal, seedExtras, seedCases, err := buildStoreRecordsFromTrial(td, canonicalDirPath(runDir), "", "")
		if err != nil {
			rt.Fatalf("buildStoreRecordsFromTrial: %v", err)
		}
		seedRec.Sealed = false
		seedRec.TelemetryIndexed = false
		if err := wdb.UpsertRun(ctx, seedRec); err != nil {
			rt.Fatalf("seed UpsertRun: %v", err)
		}
		seedDigest, err := store.ComputeRunDigest(seedRec, seedExtras, seedCases)
		if err != nil {
			rt.Fatalf("seed ComputeRunDigest: %v", err)
		}
		seedSeal.TelemetryIndexed = initialIndexed
		seedSeal.RunDigest = seedDigest
		if _, err := wdb.SealRun(ctx, seedSeal); err != nil {
			rt.Fatalf("seed SealRun: %v", err)
		}

		before, found, err := wdb.GetRun(ctx, runID)
		if err != nil || !found || !before.Sealed {
			rt.Fatalf("seeded sealed run missing: found=%v sealed=%v err=%v", found, before.Sealed, err)
		}

		if rapid.Bool().Draw(rt, "emptyManifestCreatedAt") {
			td.Manifest = map[string]any{}
		} else {
			td.Manifest = map[string]any{"created_at": newFinishedAt}
		}
		if initialIndexed {
			td.Config = map[string]any{
				"model":  map[string]any{"display_name": "Mutated-Model"},
				"engine": map[string]any{"adapter": "llama-cpp"},
			}
		}

		var firstAfter store.RunRecord
		for callIdx := range repeats {
			got, bErr := BackfillTrialToStore(ctx, wdb, td, runDir, "")
			if bErr != nil {
				rt.Fatalf("BackfillTrialToStore call %d failed: %v", callIdx, bErr)
			}
			stored, sFound, sErr := wdb.GetRun(ctx, runID)
			if sErr != nil || !sFound {
				rt.Fatalf("GetRun after call %d failed: found=%v err=%v", callIdx, sFound, sErr)
			}
			if !got.Sealed || !stored.Sealed {
				rt.Fatalf("call %d unsealed run: got.Sealed=%v stored.Sealed=%v", callIdx, got.Sealed, stored.Sealed)
			}
			if got.FinishedAt != before.FinishedAt || stored.FinishedAt != before.FinishedAt {
				rt.Fatalf("call %d overwrote FinishedAt: got=%q stored=%q want=%q", callIdx, got.FinishedAt, stored.FinishedAt, before.FinishedAt)
			}
			if got.Status != before.Status || stored.Status != before.Status {
				rt.Fatalf("call %d mutated Status: got=%q stored=%q want=%q", callIdx, got.Status, stored.Status, before.Status)
			}
			if got.RunDigest != before.RunDigest || stored.RunDigest != before.RunDigest {
				rt.Fatalf("call %d mutated RunDigest: got=%q stored=%q want=%q", callIdx, got.RunDigest, stored.RunDigest, before.RunDigest)
			}

			if initialIndexed {
				if got.ModelName != before.ModelName || stored.ModelName != before.ModelName {
					rt.Fatalf("already-indexed sealed run mutated ModelName on call %d", callIdx)
				}
			} else {
				if !got.TelemetryIndexed || !stored.TelemetryIndexed {
					rt.Fatalf("call %d failed to set TelemetryIndexed=true", callIdx)
				}
				if stored.PeakMemoryBytes == nil || *stored.PeakMemoryBytes != wantPeakRSS {
					rt.Fatalf("call %d PeakMemoryBytes = %v, want %d", callIdx, stored.PeakMemoryBytes, wantPeakRSS)
				}
				if callIdx == 0 {
					firstAfter = got
				} else if got.RunDigest != firstAfter.RunDigest || got.FinishedAt != firstAfter.FinishedAt || got.Status != firstAfter.Status || got.TelemetryIndexed != firstAfter.TelemetryIndexed {
					rt.Fatalf("call %d not idempotent after telemetry upgrade: got=%+v first=%+v", callIdx, got, firstAfter)
				}
			}
		}
	})
}

func TestPropEnvironmentGPUSummaryStructuredParsingAndDedup(t *testing.T) {
	baseNames := []string{
		"NVIDIA RTX 4090", "Apple M4 Max", "AMD Radeon RX 7900 XTX", "NVIDIA H100", "Intel Arc A770",
	}
	fieldKeys := []string{"name", "model", "chipset"}

	rapid.Check(t, func(rt *rapid.T) {
		inputKind := rapid.SampledFrom([]string{"string", "non_map", "structured"}).Draw(rt, "inputKind")
		switch inputKind {
		case "string":
			s := rapid.String().Draw(rt, "legacyStr")
			if got := EnvironmentGPUSummary(s); got != strings.TrimSpace(s) {
				rt.Fatalf("EnvironmentGPUSummary(%q) = %q, want %q", s, got, strings.TrimSpace(s))
			}
			return
		case "non_map":
			raw := rapid.SampledFrom([]any{nil, 42, true, []any{"RTX 4090"}}).Draw(rt, "nonMap")
			if got := EnvironmentGPUSummary(raw); got != "" {
				rt.Fatalf("EnvironmentGPUSummary(%#v) = %q, want empty", raw, got)
			}
			return
		}

		backend := rapid.SampledFrom([]string{
			"cuda", "metal", "hip", "", "not_observed", "not_used", "none", " NONE ", " Not_Observed ",
		}).Draw(rt, "backend")
		status := rapid.SampledFrom([]string{
			"observed", " OBSERVED ", "", "unavailable", "error", "failed",
		}).Draw(rt, "status")

		nDevs := rapid.IntRange(0, 6).Draw(rt, "nDevs")
		devices := make([]any, 0, nDevs)
		var nonEmptyNames []string
		for range nDevs {
			if rapid.Bool().Draw(rt, "emptyDev") {
				devices = append(devices, map[string]any{"name": "   "})
				continue
			}
			name := rapid.SampledFrom(baseNames).Draw(rt, "gpuName")
			caseMode := rapid.IntRange(0, 2).Draw(rt, "caseMode")
			switch caseMode {
			case 1:
				name = strings.ToLower(name)
			case 2:
				name = strings.ToUpper(name)
			}
			key := rapid.SampledFrom(fieldKeys).Draw(rt, "fieldKey")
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
				rt.Fatalf("EnvironmentGPUSummary(backend=%q, status=%q, devs=%d) = %q, want empty", backend, status, len(nonEmptyNames), got)
			}
			return
		}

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
			rt.Fatalf("EnvironmentGPUSummary parts = %v, want %d groups (%+v)", parts, len(groups), groups)
		}
		totalMultiplicity := 0
		for i, part := range parts {
			g := groups[i]
			wantPart := g.first
			if g.count > 1 {
				wantPart = fmt.Sprintf("%dx %s", g.count, g.first)
			}
			if part != wantPart {
				rt.Fatalf("part[%d] = %q, want %q (all=%q)", i, part, wantPart, got)
			}
			if g.count > 1 {
				nStr, _, _ := strings.Cut(part, "x ")
				nVal, err := strconv.Atoi(nStr)
				if err != nil {
					rt.Fatalf("invalid multiplicity prefix in %q: %v", part, err)
				}
				totalMultiplicity += nVal
			} else {
				totalMultiplicity++
			}
		}
		if totalMultiplicity != len(nonEmptyNames) {
			rt.Fatalf("sum of multiplicities = %d, want %d (got=%q)", totalMultiplicity, len(nonEmptyNames), got)
		}
	})
}
