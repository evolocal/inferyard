package core

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	iyruntime "inferyard/internal/runtime"
	"inferyard/internal/supervisor"
	"inferyard/studio/internal/inferyard"
)

func TestClassifyEngineMonitorFailureCoversOOMPreloadAndLowMemTimeout(t *testing.T) {
	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(8 * catalog.GiB), true }))
	dir := t.TempDir()

	emptyLog := filepath.Join(dir, "empty.log")
	mustWriteFile(t, emptyLog, nil, 0o600)
	e137 := classifyEngineMonitorFailure(137, "", emptyLog, "", false, false)
	if e137.Code != "engine_oom" || e137.Details["exit_hint"] != ExitHintOOM {
		t.Fatalf("exit 137 must classify as engine_oom with exit_hint=oom, got %+v", e137)
	}
	eSig := classifyEngineMonitorFailure(-1, "killed", emptyLog, "", false, true)
	if eSig.Code != "engine_oom" || eSig.Details["exit_hint"] != ExitHintOOM {
		t.Fatalf("SIGKILL must classify as engine_oom, got %+v", eSig)
	}

	notice := ServiceExitNotice{LogPath: emptyLog, ExitCode: ptr(137)}
	populateExitNoticeDiagnostics(&notice)
	if notice.Hint != ExitHintOOM {
		t.Fatalf("silent exit 137 exit notice must set ExitHintOOM, got %+v", notice)
	}

	for name, logLine := range map[string]string{
		"cuda":  "RuntimeError: CUDA out of memory. Tried to allocate 2.00 GiB",
		"metal": "kIOGPUCommandBufferErrorOutOfMemory while encoding Metal buffer",
		"vllm":  "ValueError: No available memory for the cache blocks",
	} {
		lp := filepath.Join(dir, name+".log")
		mustWriteFile(t, lp, []byte("booting\n"+logLine+"\n"), 0o600)
		got := classifyEngineMonitorFailure(1, "", lp, "", false, false)
		if got.Code != "engine_oom" || got.Details["exit_hint"] != ExitHintOOM || got.Details["log_tail"] == nil {
			t.Fatalf("%s OOM must classify as engine_oom with log_tail, got %+v", name, got)
		}
		if detectServiceExitHint([]string{logLine}) != ExitHintOOM {
			t.Fatalf("detectServiceExitHint(%s) failed", name)
		}
	}

	preloadLog := filepath.Join(dir, "preload.log")
	mustWriteFile(t, preloadLog, []byte("loading weights\n"), 0o600)
	ePre := classifyEngineMonitorFailure(0, "", preloadLog, "failed to load shard 0", false, false)
	if ePre.Code != "model_preload_failed" || ePre.Details["preload_failures"] != "failed to load shard 0" {
		t.Fatalf("expected model_preload_failed, got %+v", ePre)
	}

	eNormTO := classifyEngineMonitorFailure(0, "", preloadLog, "", true, false)
	if eNormTO.Code != "engine_start_timeout" || eNormTO.Details["exit_hint"] != nil {
		t.Fatalf("normal timeout must not set oom exit_hint, got %+v", eNormTO)
	}

	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return platforms.MinAvailableMemoryBytes / 2, true }))
	eLowMemTO := classifyEngineMonitorFailure(0, "", preloadLog, "", true, false)
	if eLowMemTO.Code != "engine_start_timeout" || eLowMemTO.Details["exit_hint"] != ExitHintOOM || eLowMemTO.Details["low_memory_pressure"] != true {
		t.Fatalf("low-memory timeout must set exit_hint=oom and low_memory_pressure, got %+v", eLowMemTO)
	}
}

func TestEffectiveEngineReadyTimeoutScalesAndRespectsExplicitOverride(t *testing.T) {
	s := &Service{engineTimeout: 4 * time.Second}
	if got := s.effectiveEngineReadyTimeout(&engineEntry{}); got != 4*time.Second {
		t.Fatalf("explicit engineTimeout must be preserved, got %v", got)
	}
	s.engineTimeout = 0
	if got := s.effectiveEngineReadyTimeout(&engineEntry{}); got != supervisor.RecommendedReadyTimeout(0) {
		t.Fatalf("unknown model timeout = %v, want %v", got, supervisor.RecommendedReadyTimeout(0))
	}
	tmpDir := t.TempDir()
	smallPath := filepath.Join(tmpDir, "small.gguf")
	largePath := filepath.Join(tmpDir, "large.gguf")
	mustWriteFile(t, smallPath, []byte("x"), 0o600)
	mustWriteFile(t, largePath, []byte("x"), 0o600)
	s.assets.Parsed = &inferyard.AssetScan{
		Models: []inferyard.ScannedModel{
			{Path: smallPath, Name: "small.gguf", Format: "gguf", SizeBytes: ptr(int64(4 * catalog.GiB)), Available: true},
			{Path: largePath, Name: "large.gguf", Format: "gguf", SizeBytes: ptr(int64(32 * catalog.GiB)), Available: true},
		},
	}
	if got := s.effectiveEngineReadyTimeout(&engineEntry{state: EngineState{ModelName: "small.gguf"}}); got != 120*time.Second {
		t.Fatalf("small model timeout = %v, want 120s", got)
	}
	if got := s.effectiveEngineReadyTimeout(&engineEntry{state: EngineState{ModelName: "large.gguf"}}); got != 360*time.Second {
		t.Fatalf("large model timeout = %v, want 360s", got)
	}
}

func TestStartStandaloneForceMemoryOverride(t *testing.T) {
	ws, s := setupHelperLlamaWorkspace(t)
	modelPath := filepath.Join(ws, "models", "huge.gguf")
	mustWriteFile(t, modelPath, buildCoreTestGGUF("qwen3"), 0o600)
	capAt := now()
	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(8 * catalog.GiB), true }))
	s.withLock(func() {
		s.deviceGeneration++
		s.assetsGen++
		s.device.Snapshot = testMacSnapshotGB(16, 8)
		s.device.CapturedAt = &capAt
		s.assets.Parsed = &inferyard.AssetScan{
			Models: []inferyard.ScannedModel{{
				Path: modelPath, Name: "huge.gguf", Format: "gguf",
				SizeBytes: ptr(int64(32 * catalog.GiB)), Available: true,
			}},
		}
	})
	engName := s.Registry().Engines[0].Name

	_, errNoOv := s.StartStandalone(t.Context(), StandaloneStartRequest{Model: "huge.gguf", Engine: engName, ContextSize: 8192})
	if errNoOv == nil || errNoOv.Code != "insufficient_memory" {
		t.Fatalf("expected insufficient_memory without ForceMemoryOverride, got %+v", errNoOv)
	}

	prepCalled := false
	t.Cleanup(SetTestPrepareServePlan(func(_ context.Context, _ preparation.ServePrepareOptions) (preparation.ServePlan, error) {
		prepCalled = true
		return preparation.ServePlan{}, context.Canceled
	}))
	_, errOv := s.StartStandalone(t.Context(), StandaloneStartRequest{
		Model: "huge.gguf", Engine: engName, ContextSize: 8192, ForceMemoryOverride: true,
	})
	if !prepCalled {
		t.Fatalf("ForceMemoryOverride=true must pass memory gate into prepareServePlan, got err=%+v", errOv)
	}
}

func TestStartCandidateRunsMemoryGateAndOverridePropagation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("helper workspace test targets unix")
	}
	ws, s := setupHelperLlamaWorkspace(t)
	modelPath := filepath.Join(ws, "models", "huge-cand.gguf")
	mustWriteFile(t, modelPath, buildCoreTestGGUF("qwen3"), 0o600)
	capAt := now()
	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(8 * catalog.GiB), true }))
	s.withLock(func() {
		s.deviceGeneration++
		s.assetsGen++
		s.device.Snapshot = testMacSnapshotGB(16, 8)
		s.device.CapturedAt = &capAt
		s.assets.Parsed = &inferyard.AssetScan{
			Models: []inferyard.ScannedModel{{
				Path: modelPath, Name: "huge-cand.gguf", Format: "gguf",
				SizeBytes: ptr(int64(32 * catalog.GiB)), Available: true,
			}},
		}
	})
	engName := s.Registry().Engines[0].Name

	if _, err := s.PrepareLocalCandidates(t.Context(), LocalCandidateRequest{
		ModelName: "huge-cand.gguf", EngineName: engName, Bundles: []string{"zh-svg-pelican"},
	}); err == nil || err.Code != "insufficient_memory" {
		t.Fatalf("PrepareLocalCandidates must reject insufficient memory without override, got %+v", err)
	}

	cands, err := s.PrepareLocalCandidates(t.Context(), LocalCandidateRequest{
		ModelName: "huge-cand.gguf", EngineName: engName, Bundles: []string{"zh-svg-pelican"}, ForceMemoryOverride: true,
	})
	if err != nil || len(cands) != 1 || !cands[0].ForceMemoryOverride {
		t.Fatalf("PrepareLocalCandidates with ForceMemoryOverride=true failed: cands=%+v err=%+v", cands, err)
	}

	candsNoFlag := []CandidateRun{{
		CandidatePath: cands[0].CandidatePath, Bundle: cands[0].Bundle, Family: cands[0].Family, Description: cands[0].Description,
	}}
	if _, blockErr := s.StartCandidateRuns(CandidateRunsRequest{
		Candidates: candsNoFlag, AllowSingleBundle: true,
	}); blockErr == nil || blockErr.Code != "insufficient_memory" {
		t.Fatalf("StartCandidateRuns must reject insufficient memory without override, got %+v", blockErr)
	}

	captured := make(chan iyruntime.SingleRunOptions, 1)
	t.Cleanup(SetTestExecuteSingleRun(func(_ context.Context, opts iyruntime.SingleRunOptions) iyruntime.RunResult {
		captured <- opts
		return iyruntime.RunResult{ExitCode: 0, Status: "completed", Completeness: "complete"}
	}))
	tasks, startErr := s.StartCandidateRuns(CandidateRunsRequest{
		Candidates: cands, AllowSingleBundle: true, ForceMemoryOverride: true,
	})
	if startErr != nil || len(tasks) != 1 || !tasks[0].MemoryOverride {
		t.Fatalf("StartCandidateRuns with ForceMemoryOverride=true failed: tasks=%+v err=%+v", tasks, startErr)
	}
	select {
	case opts := <-captured:
		if !opts.MemoryOverride {
			t.Fatalf("expected SingleRunOptions.MemoryOverride=true, got %+v", opts)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for ExecuteSingleRun, tasks=%+v", s.RunTasks())
	}
}
