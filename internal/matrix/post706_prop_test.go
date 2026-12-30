package matrix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

func TestPropMatrixPublishStudioReportConcurrentNoCollision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		reportsRoot := filepath.Join(tmp, "reports")
		runID := "run-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "runID")
		workers := rapid.IntRange(6, 14).Draw(rt, "workers")

		srcPaths := make([]string, workers)
		expected := make(map[string]bool, workers)
		for i := 0; i < workers; i++ {
			payload := fmt.Sprintf(`{"run_id":%q,"worker":%d,"token":%q}`, runID, i, rapid.StringMatching(`[a-z0-9]{6,12}`).Draw(rt, fmt.Sprintf("tok_%d", i)))
			p := filepath.Join(tmp, fmt.Sprintf("src-%d.json", i))
			if err := os.WriteFile(p, []byte(payload), 0o600); err != nil {
				rt.Fatalf("write src: %v", err)
			}
			srcPaths[i] = p
			expected[payload] = true
		}

		var wg sync.WaitGroup
		errs := make([]error, workers)
		start := make(chan struct{})
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				_, errs[idx] = publishStudioReport(srcPaths[idx], runID, reportsRoot)
			}(i)
		}
		close(start)
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				rt.Fatalf("concurrent publishStudioReport worker %d failed: %v", i, err)
			}
		}

		dstDir := filepath.Join(reportsRoot, runID)
		raw, err := os.ReadFile(filepath.Join(dstDir, "studio.json"))
		if err != nil {
			rt.Fatalf("read published studio.json: %v", err)
		}
		if !json.Valid(raw) || !expected[string(raw)] {
			rt.Fatalf("published studio.json corrupt or unexpected: %q", string(raw))
		}
		entries, err := os.ReadDir(dstDir)
		if err != nil {
			rt.Fatalf("readdir %s: %v", dstDir, err)
		}
		for _, ent := range entries {
			if strings.Contains(ent.Name(), ".tmp") {
				rt.Fatalf("leftover temp file in %s: %s", dstDir, ent.Name())
			}
		}
	})
}

func TestPropMatrixTuningLedgerErrorsFailClosed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		tmp := t.TempDir()
		runID := "mx-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "runID")
		obstacleKind := rapid.SampledFrom([]string{"directory", "corrupt_jsonl"}).Draw(rt, "obstacleKind")
		corruptLine := "{" + rapid.StringMatching(`[A-Z0-9_]{4,16}`).Draw(rt, "corrupt") + "\n"

		plan := map[string]any{
			"schema_version": 3,
			"run_id":         runID,
			"node":           "test-node",
			"suite":          "zh-core",
			"reasoning_mode": "off",
			"groups": []any{map[string]any{
				"id":            "g1",
				"engines":       []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
				"models":        []any{map[string]any{"name": "M", "path": "/m/m.gguf"}},
				"context_sizes": []any{4096},
				"variants":      []any{map[string]any{"label": "baseline", "args": []any{}}},
			}},
		}
		planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), plan)
		outDir := filepath.Join(tmp, "out")
		ledgerPath := filepath.Join(outDir, tuningLedgerFilename)

		var stderr bytes.Buffer
		deps := MatrixDeps{
			RunTrial: func(_ context.Context, jobDir string, _ map[string]any) (TrialOutcome, error) {
				runDir := filepath.Join(jobDir, "run")
				_ = os.MkdirAll(runDir, 0o755)
				if obstacleKind == "directory" {
					_ = os.MkdirAll(ledgerPath, 0o755)
				} else {
					_ = os.MkdirAll(outDir, 0o755)
					_ = os.WriteFile(ledgerPath, []byte(corruptLine), 0o600)
				}
				return TrialOutcome{
					State:   "done",
					RunPath: runDir,
					Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": 30.0},
				}, nil
			},
			ExportReport:   fakeExporter(t),
			Probes:         okProbes(32),
			SettleDuration: zeroDurationPtr(),
			Stderr:         &stderr,
		}

		code, sum, err := RunMatrix(context.Background(), planPath, outDir, deps)
		if err != nil {
			rt.Fatalf("RunMatrix unexpected err: %v", err)
		}
		if code != ExitPartial || sum["status"] != "partial" || sum["blocked_reason"] != "tuning_ledger_failed" {
			rt.Fatalf("obstacle=%s: got code=%d status=%v blocked_reason=%v, want ExitPartial/partial/tuning_ledger_failed", obstacleKind, code, sum["status"], sum["blocked_reason"])
		}
	})
}

func TestPropMatrixShortCircuitKeyRespectsGPULayersAndContext(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		modelPath := "/models/" + rapid.StringMatching(`[a-z0-9_-]{3,10}`).Draw(rt, "model") + ".gguf"
		enginePath := "/engines/" + rapid.StringMatching(`[a-z0-9_-]{3,10}`).Draw(rt, "engine")
		family := rapid.SampledFrom([]string{"llama-cpp", "vllm", "mlx-lm", "strata", "splash"}).Draw(rt, "family")
		smallCtx := rapid.IntRange(1024, 16384).Draw(rt, "smallCtx")
		largeCtx := smallCtx + rapid.IntRange(1024, 32768).Draw(rt, "ctxDelta")

		gpuA := rapid.IntRange(0, 99).Draw(rt, "gpuA")
		gpuB := rapid.IntRange(0, 99).Filter(func(v int) bool { return v != gpuA }).Draw(rt, "gpuB")
		useNilA := rapid.Bool().Draw(rt, "useNilA")
		var layersA, layersB *int
		if useNilA {
			layersA = nil
			layersB = &gpuB
		} else {
			layersA = &gpuA
			if rapid.Bool().Draw(rt, "useNilB") {
				layersB = nil
			} else {
				layersB = &gpuB
			}
		}

		reasonCode := rapid.SampledFrom([]string{
			"engine_oom", "model_preload_failed", "startup_timeout", "engine_start_failed",
		}).Draw(rt, "reasonCode")

		baseTrial := Trial{
			Model:       ModelSpec{Path: modelPath},
			Engine:      EngineSpec{Path: enginePath, Family: family},
			ContextSize: largeCtx,
			GPULayers:   layersA,
			ExtraArgs:   []string{"-fa", "on"},
		}
		smallerCtxTrial := baseTrial
		smallerCtxTrial.ContextSize = smallCtx
		diffGPUTrial := baseTrial
		diffGPUTrial.GPULayers = layersB
		diffArgsTrial := baseTrial
		diffArgsTrial.ExtraArgs = []string{"-fa", "off"}

		tracker := seedOOMShortCircuit([]Trial{baseTrial}, []map[string]any{
			{"status": "failed", "reason": reasonCode + ": failed to allocate"},
		})

		sameRec := map[string]any{}
		if !tracker.apply(baseTrial, sameRec) {
			rt.Fatalf("identical trial must be short-circuited after %s", reasonCode)
		}
		if sameRec["status"] != "failed" || sameRec["reason"] != "previous_trial_startup_failed: "+reasonCode {
			rt.Fatalf("unexpected short-circuit record: %+v", sameRec)
		}

		for label, other := range map[string]Trial{
			"smaller_context": smallerCtxTrial,
			"diff_gpu_layers": diffGPUTrial,
			"diff_extra_args": diffArgsTrial,
		} {
			rec := map[string]any{}
			if tracker.apply(other, rec) {
				rt.Fatalf("trial %s must NEVER be short-circuited by base trial failure", label)
			}
		}

		tracker.record(baseTrial, map[string]any{"status": "done"})
		tracker.record(baseTrial, map[string]any{"status": "failed", "reason": reasonCode})
		afterDoneRec := map[string]any{}
		if tracker.apply(baseTrial, afterDoneRec) {
			rt.Fatal("succeeded key must never be re-short-circuited")
		}

		nonStartup := seedOOMShortCircuit([]Trial{baseTrial}, []map[string]any{
			{"status": "failed", "reason": "cancelled: user aborted"},
		})
		if nonStartup.apply(baseTrial, map[string]any{}) {
			rt.Fatal("non-startup failure reason must not trigger short-circuit")
		}
	})
}

func TestPropMatrixTransientWindowsRenameErrClassification(t *testing.T) {
	randomizeCase := func(rt *rapid.T, s string) string {
		var b strings.Builder
		for i, r := range s {
			if rapid.Bool().Draw(rt, fmt.Sprintf("up_%d", i)) {
				b.WriteString(strings.ToUpper(string(r)))
			} else {
				b.WriteString(strings.ToLower(string(r)))
			}
		}
		return b.String()
	}

	if isTransientWindowsRenameErr(nil) {
		t.Fatal("isTransientWindowsRenameErr(nil) = true, want false")
	}

	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.StringMatching(`[a-z0-9 :_-]{0,16}`).Draw(rt, "prefix")
		suffix := rapid.StringMatching(`[a-z0-9 :_-]{0,16}`).Draw(rt, "suffix")

		wrappedPerm := fmt.Errorf("%s: %w (%s)", prefix, os.ErrPermission, suffix)
		if !isTransientWindowsRenameErr(wrappedPerm) {
			rt.Fatalf("wrapped os.ErrPermission %q classified non-transient", wrappedPerm)
		}

		phrase := rapid.SampledFrom([]string{"access is denied", "being used by another process"}).Draw(rt, "phrase")
		mixed := prefix + randomizeCase(rt, phrase) + suffix
		if !isTransientWindowsRenameErr(errors.New(mixed)) {
			rt.Fatalf("transient message %q classified non-transient", mixed)
		}

		unrelated := rapid.SampledFrom([]error{
			os.ErrNotExist,
			os.ErrExist,
			errors.New("disk full: " + prefix),
			errors.New("invalid argument: " + suffix),
		}).Draw(rt, "unrelated")
		if isTransientWindowsRenameErr(unrelated) {
			rt.Fatalf("unrelated error %q classified transient", unrelated)
		}
	})
}
