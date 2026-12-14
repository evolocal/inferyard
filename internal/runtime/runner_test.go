package runtime

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
)

func TestRunnerProbePrism(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	res := ExecuteProbe(context.Background(), SingleRunOptions{
		ConfigPath:     env.configPath,
		LockPath:       filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath:      filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
	})
	if res.ExitCode != 0 || res.Status != "finished" {
		t.Fatalf("probe failed: %+v", res)
	}
	if res.RunID == nil || res.EvidenceDir == nil {
		t.Fatalf("missing run_id or evidence_dir: %+v", res)
	}
	if !slices.Contains(res.Limitations, "check_only_no_formal_cases") {
		t.Fatalf("limitations = %v, want check_only_no_formal_cases", res.Limitations)
	}
	ev, err := evidence.LoadTrialEvidence(*res.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("LoadTrialEvidence: %v", err)
	}
	for _, stage := range []string{"ordinary", "stream"} {
		eff, err := ev.Observation("effective_parameters", stage, "")
		if err != nil || eff == nil {
			t.Fatalf("effective_parameters(%s) missing: err=%v", stage, err)
		}
	}
}

func TestRunnerSingleRunPrismAndRerun(t *testing.T) {
	env := setupPrismTestEnv(t, 1)
	t.Setenv(hostLockDirEnv, env.lockDir)

	res := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath:     env.configPath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
	})
	if res.ExitCode != 0 || res.Status != "finished" || res.Completeness != "complete" {
		t.Fatalf("single run failed: %+v", res)
	}
	if asString(res.Details["compute_backend"]) != "cpu" || asString(res.Details["compute_backend_label"]) != "CPU" {
		t.Fatalf("unexpected backend details: %#v", res.Details)
	}

	// Same PID rerun must be rejected with rerun_requires_new_service.
	samePID := env.pid
	blocked := ExecuteSingleRun(context.Background(), SingleRunOptions{
		RerunFrom:      *res.EvidenceDir,
		EndpointURL:    env.server.srv.URL,
		ServerPID:      &samePID,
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
	if blocked.ExitCode != 2 || !slices.Contains(blocked.Limitations, "rerun_requires_new_service") {
		t.Fatalf("same-PID rerun expected exit 2 rerun_requires_new_service, got %+v", blocked)
	}

	// Valid rerun on a new service process succeeds and records parent observation.
	srv2 := newFakePrismServer(t, env.modelPath)
	srv2.answers = env.server.answers
	newPID := env.pid + 1000
	newTicks := env.ticks + 99
	rerunOut := filepath.Join(env.dir, "rerun-out")
	rerun := ExecuteSingleRun(context.Background(), SingleRunOptions{
		RerunFrom:      *res.EvidenceDir,
		OutputRoot:     rerunOut,
		EndpointURL:    srv2.srv.URL,
		ServerPID:      &newPID,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
		ProcessStartTicksFn: func(pid int) (int64, error) {
			if pid == newPID {
				return newTicks, nil
			}
			return 0, os.ErrNotExist
		},
	})
	if rerun.ExitCode != 0 || rerun.Status != "finished" || rerun.Completeness != "complete" {
		t.Fatalf("rerun failed: %+v", rerun)
	}
	ev, err := evidence.LoadTrialEvidence(*rerun.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("load rerun evidence: %v", err)
	}
	parentObs, err := ev.Observation("parent", "prepare", "")
	if err != nil || parentObs == nil || asString(parentObs["run_id"]) != *res.RunID {
		t.Fatalf("parent observation mismatch: obs=%#v err=%v", parentObs, err)
	}
}

func TestRunnerContextSpeedRejected(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	csBundle := filepath.Join(repoRootForTest(t), "benchmarks", "bundles", "zh-context-speed.json")
	cfgRaw, err := os.ReadFile(env.configPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := canonicaljson.ParseStrict(cfgRaw)
	if err != nil {
		t.Fatal(err)
	}
	cfg := parsed.(map[string]any)
	asMap(cfg["bundle"])["path"] = csBundle
	asMap(cfg["bundle"])["version"] = "2026.10.1"
	cfgBytes, _ := canonicaljson.MarshalCompact(cfg)
	if err := os.WriteFile(env.configPath, cfgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	res := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath:     env.configPath,
		LockPath:       filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath:      filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
	})
	if res.ExitCode != 2 || res.Status != "blocked" || !slices.Contains(res.Limitations, "context_speed_requires_new_plan_and_batch") {
		t.Fatalf("expected context_speed rejection, got %+v", res)
	}
}

func TestRunnerCancellationSealsIncomplete(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var once sync.Once
	env.server.onChat = func(w http.ResponseWriter, r *http.Request, _ map[string]any) bool {
		if env.server.chatCount == 2 {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"},\"finish_reason\":null}]}\n\n"))
			if fl != nil {
				fl.Flush()
			}
			once.Do(cancel)
			<-r.Context().Done()
			return true
		}
		return false
	}

	res := ExecuteSingleRun(ctx, SingleRunOptions{
		ConfigPath:     env.configPath,
		LockPath:       filepath.Join(env.lockDir, hostlock.LockFileName),
		StatePath:      filepath.Join(env.lockDir, hostlock.StateFileName),
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
	})
	if res.ExitCode != 130 || res.Status != "interrupted" || res.Completeness != "incomplete" {
		t.Fatalf("expected exit 130 interrupted incomplete, got %+v", res)
	}
	if res.EvidenceDir == nil {
		t.Fatal("expected sealed evidence dir on cancellation")
	}
	reasons, err := evidence.VerifyManifest(*res.EvidenceDir)
	if err != nil || len(reasons) != 0 {
		t.Fatalf("VerifyManifest on cancelled run failed: err=%v reasons=%v", err, reasons)
	}
}

func TestRunnerDirtyLockAndManualRecovery(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)

	l, err := hostlock.Acquire(lockPath, statePath)
	if err != nil {
		t.Fatal(err)
	}
	token, err := l.MarkDirty("old-run-id", "http://127.0.0.1:9999", 999991, 111, "old-req", "run")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Release()

	// Without recovery confirmation, different PID must be blocked.
	blocked := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath:     env.configPath,
		LockPath:       lockPath,
		StatePath:      statePath,
		PreflightFn:    env.mockPreflight(),
		SamplerFactory: mockMemorySampler,
		EnvironmentFn:  mockEnvSnapshot,
	})
	if blocked.ExitCode != 2 || !slices.Contains(blocked.Limitations, "dirty_service_requires_bound_recovery") {
		t.Fatalf("expected dirty_service_requires_bound_recovery, got %+v", blocked)
	}

	// With recovery token & note (old PID dead), run succeeds and records recovery observation.
	recovered := ExecuteSingleRun(context.Background(), SingleRunOptions{
		ConfigPath:     env.configPath,
		LockPath:       lockPath,
		StatePath:      statePath,
		RecoveryToken:  token,
		RecoveryNote:   "restarted server cleanly",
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
	if recovered.ExitCode != 0 || recovered.Status != "finished" {
		t.Fatalf("recovered run failed: %+v", recovered)
	}
	ev, err := evidence.LoadTrialEvidence(*recovered.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatal(err)
	}
	recObs, err := ev.Observation("recovery", "post_idle", "")
	if err != nil || recObs == nil || asString(recObs["dirty_token"]) != token {
		t.Fatalf("expected recovery observation with token %s, got %#v err=%v", token, recObs, err)
	}
}
