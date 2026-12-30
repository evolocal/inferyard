package runtime

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
	"pgregory.net/rapid"
)

func TestPropB845_43_SafetyGuardNonFiniteExternalCPU(t *testing.T) {
	ctx := context.Background()
	baseDir := t.TempDir()
	var iter atomic.Int64
	nonFiniteChoices := []float64{math.NaN(), math.Inf(1), math.Inf(-1)}
	stageChoices := []string{"periodic", "start", "end"}

	rapid.Check(t, func(rt *rapid.T) {
		n := iter.Add(1)
		maxExt := rapid.Float64Range(1.0, 100.0).Draw(rt, "max_ext_cpu")
		stage := rapid.SampledFrom(stageChoices).Draw(rt, "stage")
		mode := rapid.IntRange(0, 2).Draw(rt, "mode")

		var sample float64
		switch mode {
		case 0:
			sample = rapid.SampledFrom(nonFiniteChoices).Draw(rt, "non_finite")
		case 1:
			sample = rapid.Float64Range(0.0, maxExt).Draw(rt, "ok_cpu")
		default:
			sample = maxExt + rapid.Float64Range(0.01, 200.0).Draw(rt, "over_cpu")
		}

		journal := openMinimalTestJournal(t, filepath.Join(baseDir, fmt.Sprintf("j-%d", n)), fmt.Sprintf("prop-safety-%d", n), "", nil)
		g := NewSafetyGuard(
			M{"safety": M{"interval_seconds": 0.1, "max_external_cpu_percent": maxExt}},
			journal,
			SafetyOptions{
				Sensors: newStubSensors(42),
				ExternalCPUFn: func() (float64, bool, error) {
					return sample, true, nil
				},
			},
		)
		defer g.Close()

		err := g.Check(ctx, stage)
		last := g.Last()
		if last == nil {
			rt.Fatalf("g.Last() is nil after Check")
		}
		_ = journal.Flush(true)
		rows, trunc, rErr := evidence.ReadJSONL(filepath.Join(journal.Dir(), "safety-checks.jsonl"), false)
		if rErr != nil || trunc || len(rows) != 1 {
			rt.Fatalf("safety-checks.jsonl invalid: len=%d trunc=%v err=%v", len(rows), trunc, rErr)
		}

		switch mode {
		case 0:
			pe, ok := errors.AsType[*evidence.PreflightError](err)
			if !ok || pe.Code != "external_cpu_source_unavailable" {
				rt.Fatalf("non-finite external CPU %v got err=%T(%v), want external_cpu_source_unavailable", sample, err, err)
			}
			if last["external_cpu_percent"] != nil {
				rt.Fatalf("non-finite external CPU leaked into Last(): %v", last["external_cpu_percent"])
			}
			if rows[0]["outcome"] != "error" || asMap(rows[0]["error"])["reason"] != "external_cpu_source_unavailable" {
				rt.Fatalf("unexpected safety-checks row: %+v", rows[0])
			}
		case 1:
			if err != nil {
				rt.Fatalf("finite external CPU %v <= %v unexpectedly failed: %v", sample, maxExt, err)
			}
			if last["external_cpu_percent"] != sample {
				rt.Fatalf("Last()[external_cpu_percent] = %v, want %v", last["external_cpu_percent"], sample)
			}
			if rows[0]["outcome"] != "passed" {
				rt.Fatalf("expected passed outcome, got %+v", rows[0])
			}
		default:
			pe, ok := errors.AsType[*evidence.PreflightError](err)
			if !ok || pe.Code != "external_cpu_safety_threshold_reached" {
				rt.Fatalf("excess external CPU %v > %v got err=%T(%v), want external_cpu_safety_threshold_reached", sample, maxExt, err, err)
			}
			if last["external_cpu_percent"] != sample {
				rt.Fatalf("Last()[external_cpu_percent] = %v, want %v", last["external_cpu_percent"], sample)
			}
		}
	})
}

func TestPropB845_43_SealWorkspaceRunNilStaysUnsealed(t *testing.T) {
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	runsRoot := filepath.Join(ws, "runs")
	reasons := []string{"evidence_reconstruction_failed", "user_cancelled", "safety_tripped", "timeout"}
	var iter atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		n := iter.Add(1)
		runID := fmt.Sprintf("prop-nilseal-%d", n)
		reason := rapid.SampledFrom(reasons).Draw(rt, "stop_reason")
		modelName := rapid.StringMatching(`model-[a-z0-9]{3,10}`).Draw(rt, "model_name")
		bundleVer := rapid.StringMatching(`[0-9]\.[0-9]\.[0-9]`).Draw(rt, "bundle_ver")
		caseCount := rapid.IntRange(1, 5).Draw(rt, "case_count")
		callBegin := rapid.Bool().Draw(rt, "call_begin")

		selected := make([]string, caseCount)
		for i := range caseCount {
			selected[i] = fmt.Sprintf("c%d", i+1)
		}
		cfg := M{
			"schema_version": int64(3),
			"engine":         M{"adapter": "local_openai_v1"},
			"model":          M{"display_name": modelName},
		}
		bundle := M{"schema_version": int64(3), "bundle_id": "b1", "version": bundleVer}
		j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
			OutputRoot:         runsRoot,
			RunID:              runID,
			RunMeta:            M{"schema_version": int64(3), "experiment_id": "exp1", "trial_id": "t1", "kind": "run", "execution_mode": "single"},
			Plan:               M{"schema_version": int64(3)},
			Selection:          M{"schema_version": int64(3)},
			Config:             cfg,
			Bundle:             bundle,
			SkipSyncForTesting: true,
		})
		if err != nil {
			rt.Fatalf("OpenTrialJournal: %v", err)
		}
		defer func() { _ = j.Close() }()

		tr := &trialRun{
			workspaceDB: wdb,
			store:       j,
			cfg:         cfg,
			bundle:      bundle,
			plan:        M{},
			selected:    selected,
			reason:      reason,
			startedAt:   time.Now(),
			single:      true,
		}
		if callBegin {
			tr.beginWorkspaceRun(ctx)
		}
		tr.sealWorkspaceRun(nil)

		got, found, err := wdb.GetRun(ctx, runID)
		if err != nil || !found {
			rt.Fatalf("GetRun(%s) after sealWorkspaceRun(nil): found=%v err=%v", runID, found, err)
		}
		wantStatus := evidence.RunStatus(false, "incomplete", reason, false)
		if got.Sealed || got.TelemetryIndexed {
			rt.Fatalf("sealWorkspaceRun(nil) must keep run unsealed: sealed=%v tel=%v", got.Sealed, got.TelemetryIndexed)
		}
		if got.Completeness != "incomplete" || got.StopReason != reason || got.Status != wantStatus {
			rt.Fatalf("unexpected unsealed state: comp=%q reason=%q status=%q wantStatus=%q", got.Completeness, got.StopReason, got.Status, wantStatus)
		}
		if got.TotalCases != int64(caseCount) || got.ModelName != modelName || got.BundleVersion != bundleVer {
			rt.Fatalf("metadata mismatch: cases=%d model=%q ver=%q", got.TotalCases, got.ModelName, got.BundleVersion)
		}

		completeTD := &analysis.TrialData{
			Root:           j.Dir(),
			ManifestSealed: true,
			Run:            M{"run_id": runID, "trial_id": "t1", "kind": "run"},
			Plan:           M{},
			Selection:      M{"case_ids": selected},
			Config:         cfg,
			Bundle:         bundle,
			Requests: []M{{
				"case_id": "c1", "request_id": "r1", "category": "qa",
				"execution_state": "completed", "quality_state": "pass", "content": "ok",
			}},
			Summary: M{
				"completeness": "complete", "stop_reason": "plan_finished",
				"quality": M{"Q01": M{"qa": M{"passed": int64(1), "valid": int64(1)}}},
			},
		}
		repaired, err := analysis.BackfillTrialToStore(ctx, wdb, completeTD, j.Dir(), "")
		if err != nil || !repaired.Sealed || !repaired.TelemetryIndexed || !store.IsValidHexSHA256(repaired.RunDigest) {
			rt.Fatalf("BackfillTrialToStore repair failed: rec=%+v err=%v", repaired, err)
		}

		tr.reason = "post_seal_noop"
		tr.sealWorkspaceRun(nil)
		after, found, err := wdb.GetRun(ctx, runID)
		if err != nil || !found || !after.Sealed || after.RunDigest != repaired.RunDigest || after.StopReason != "plan_finished" {
			rt.Fatalf("sealWorkspaceRun(nil) mutated already-sealed run: %+v err=%v", after, err)
		}
	})
}
