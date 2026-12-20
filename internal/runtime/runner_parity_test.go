package runtime

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
)

func TestBatchRunnerParityPlanHandoffAndResume(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	env := setupPrismTestEnv(t, 0)
	planDir := writeTestBatchPlanFromEnv(t, env, 2, true)
	batchOut := filepath.Join(t.TempDir(), "batch-out")
	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)

	var liveEvents []string
	var liveMu sync.Mutex
	emitter := evidence.NewLiveEventEmitter(func(eventType string, _ map[string]any) {
		liveMu.Lock()
		liveEvents = append(liveEvents, eventType)
		liveMu.Unlock()
	})

	// Step 1: run --plan completes both repeats of wl-a and stops with awaiting_handoff (exit 3).
	step1 := ExecuteBatchRun(context.Background(), BatchRunOptions{
		PlanDir:        planDir,
		OutputRoot:     batchOut,
		LockPath:       lockPath,
		StatePath:      statePath,
		LiveEvents:     emitter,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == env.pid {
				return env.ticks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if step1.ExitCode != 3 || step1.Status != "awaiting_handoff" || step1.Completeness != "incomplete" {
		t.Fatalf("batch step1 expected exit 3 awaiting_handoff, got %+v", step1)
	}
	liveMu.Lock()
	sealedEvents := 0
	for _, k := range liveEvents {
		if k == "batch_trial_sealed" {
			sealedEvents++
		}
	}
	liveMu.Unlock()
	if sealedEvents != 2 {
		t.Fatalf("expected 2 batch_trial_sealed live events, got %d (%v)", sealedEvents, liveEvents)
	}

	// Step 2: handoff to wl-b on a new server process, interrupted on case 1 -> case 2 remains not_executed -> exit 130.
	srvB := newFakePrismServer(t, env.modelPath)
	srvB.answers = env.server.answers
	pidB := env.pid + 3000
	ticksB := env.ticks + 300
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	var once sync.Once
	srvB.onChat = func(w http.ResponseWriter, r *http.Request, _ map[string]any) bool {
		if srvB.chatCount == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cut\"},\"finish_reason\":null}]}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			once.Do(cancelB)
			<-r.Context().Done()
			return true
		}
		return false
	}
	step2 := ExecuteBatchRun(ctxB, BatchRunOptions{
		PlanDir:        planDir,
		OutputRoot:     batchOut,
		Workload:       "wl-b",
		EndpointURL:    srvB.srv.URL,
		ServerPID:      &pidB,
		HandoffNote:    "switched to wl-b service",
		LockPath:       lockPath,
		StatePath:      statePath,
		LiveEvents:     emitter,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == pidB {
				return ticksB, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if step2.ExitCode != 130 || step2.Status != "interrupted" {
		t.Fatalf("batch step2 expected exit 130 interrupted, got %+v", step2)
	}
	runPaths, _ := step2.Details["runs"].([]string)
	if len(runPaths) != 3 {
		t.Fatalf("expected 3 sealed runs after interrupted wl-b, got %v", runPaths)
	}
	interruptedRunDir := runPaths[2]

	// Calling run --plan again without resume returns resume_required (exit 3).
	needResume := ExecuteBatchRun(context.Background(), BatchRunOptions{
		PlanDir:        planDir,
		OutputRoot:     batchOut,
		LockPath:       lockPath,
		StatePath:      statePath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
	})
	if needResume.ExitCode != 3 || needResume.Status != "resume_required" {
		t.Fatalf("expected resume_required exit 3, got %+v", needResume)
	}

	// Step 3: resume --from-run finishes the remaining case and completes the batch!
	srvB.mu.Lock()
	srvB.onChat = nil
	srvB.mu.Unlock()
	step3 := ExecuteBatchRun(context.Background(), BatchRunOptions{
		ResumeFrom:     interruptedRunDir,
		LockPath:       lockPath,
		StatePath:      statePath,
		LiveEvents:     emitter,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == pidB {
				return ticksB, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if step3.ExitCode != 0 || step3.Status != "finished" {
		t.Fatalf("batch resume expected exit 0 finished, got %+v", step3)
	}
	finalRuns, _ := step3.Details["runs"].([]string)
	if len(finalRuns) != 4 {
		t.Fatalf("expected 4 runs in finished batch, got %v", finalRuns)
	}
	for _, rdir := range finalRuns {
		verifyRunDir(t, rdir, false)
	}
	if _, ok, err := analysis.VerifyBatch(context.Background(), batchOut); err != nil || !ok {
		t.Fatalf("VerifyBatch failed: ok=%v err=%v", ok, err)
	}
}
