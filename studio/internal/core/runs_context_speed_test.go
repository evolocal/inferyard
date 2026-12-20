package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/analysis"
	iyruntime "inferyard/internal/runtime"
	"inferyard/studio/internal/inferyard"
)

func TestRunParamsParseComposeTiersAndShadowing(t *testing.T) {
	req := StandaloneStartRequest{
		ContextSize: 16384, GPULayers: ptr(24), Threads: ptr(6),
		ExtraArgs: []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-np", "4", "--temp", "0.2"},
	}
	p := ParseRunParams("llama-cpp", req)
	if p.FlashAttn != "on" || p.KVCacheType != "q8_0" || p.ParallelSlots != "4" || !slices.Equal(p.ExtraArgs, []string{"--temp", "0.2"}) {
		t.Fatalf("ParseRunParams mismatch: %+v", p)
	}
	memTier := p.WithTier("llama-cpp", RunParamsTierMemory)
	if memTier.FlashAttn != "on" || memTier.KVCacheType != "q8_0" || memTier.ParallelSlots != "" {
		t.Fatalf("WithTier memory mismatch: %+v", memTier)
	}
	if InferRunParamsTier("llama-cpp", RunParams{}.WithTier("llama-cpp", RunParamsTierThroughput)) != RunParamsTierThroughput {
		t.Fatal("expected InferRunParamsTier throughput")
	}
	if InferRunParamsTier("vllm", RunParams{}.WithTier("vllm", RunParamsTierMemory)) != RunParamsTierMemory {
		t.Fatal("expected vllm memory tier")
	}
	if InferRunParamsTier("omlx", RunParams{}.WithTier("omlx", RunParamsTierThroughput)) != RunParamsTierThroughput {
		t.Fatal("expected omlx throughput tier")
	}
	dropped := RunParams{ExtraArgs: []string{"--kv-bits", "8", "--seed", "1"}}.DropShadowedFlags("mlx-lm", RunParamMLXKVBits)
	if !slices.Equal(dropped.ExtraArgs, []string{"--seed", "1"}) {
		t.Fatalf("DropShadowedFlags mismatch: %v", dropped.ExtraArgs)
	}
}

func TestRunQueueExecuteCancelAndExclusivitySQLite(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	bin, err := os.Executable()
	must(t, err)

	cfgDir := filepath.Join(ws, "bound", "b1")
	writeTestCandidate(t, cfgDir, bin, []string{"--port", "18081", "--host", "127.0.0.1"})
	// Rename candidate.toml to config.toml and point output.root inside workspace/results.
	raw, err := os.ReadFile(filepath.Join(cfgDir, "candidate.toml"))
	must(t, err)
	patched := strings.Replace(string(raw), `root = "results"`, `root = "`+filepath.ToSlash(filepath.Join(ws, "results"))+`"`, 1)
	cfgPath := filepath.Join(cfgDir, "config.toml")
	mustWriteFile(t, cfgPath, []byte(patched), 0o600)

	t.Cleanup(SetTestExecuteSingleRun(func(_ context.Context, opts iyruntime.SingleRunOptions) iyruntime.RunResult {
		return iyruntime.RunResult{ExitCode: 0, Status: "complete", Completeness: "complete"}
	}))

	tasks, apiErr := s.StartRuns(StartRunsRequest{ConfigPaths: []string{cfgPath}, AllowSingleBundle: ptr(true)})
	if apiErr != nil || len(tasks) != 1 {
		t.Fatalf("StartRuns: tasks=%+v err=%+v", tasks, apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		detail, err := s.RunDetail(tasks[0].TaskId)
		return err == nil && detail.Task.State == "done"
	})

	// Exclusivity SQLite persistence & report aggregation.
	s.recordRunExclusivityWithEvidence("run-1", ExclusivityExclusive, nil)
	s.recordRunExclusivityWithEvidence("run-2", ExclusivityExternal, &ExclusivityEvidence{Source: "probe", Port: 8080, Clients: []string{"curl"}})
	s.recordReportExclusivity("rep-1", []string{"run-1", "run-2"})
	if got := s.ReportExclusivity("rep-1"); got != ExclusivityExternal {
		t.Fatalf("expected external exclusivity, got %q", got)
	}
	if mergeExclusivityStatus(ExclusivityExclusive, ExclusivityExclusive) != ExclusivityExclusive ||
		mergeExclusivityStatus(ExclusivityExclusive, ExclusivityExternal) != ExclusivityExternal {
		t.Fatal("mergeExclusivityStatus mismatch")
	}

	// Safe workspace child dir cleanup rejects symlinks.
	outside := t.TempDir()
	symChild := filepath.Join(ws, "candidates", "evil-link")
	requireSymlink(t, outside, symChild)
	if _, ok := safeWorkspaceDirectChildDir(ws, "candidates", symChild); ok {
		t.Fatal("expected symlink child rejected by safeWorkspaceDirectChildDir")
	}
}

func TestContextSpeedPlanValidationAndHistoryFallback(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	// Plan validation: 5 trials + valid SHA256.
	planPath := filepath.Join(ws, "context-speed-operations", "t1", "plan.json")
	sha := strings.Repeat("d", 64)
	planDoc := map[string]any{
		"schema_version": 3, "plan_sha256": sha,
		"experiment": map[string]any{"profile": "context-speed.v1", "budget": map[string]any{"max_requests": 5, "max_wall_seconds": 60}},
		"trials": []map[string]any{
			{"trial_id": "tr-0", "repeat_index": 0}, {"trial_id": "tr-1", "repeat_index": 1},
			{"trial_id": "tr-2", "repeat_index": 2}, {"trial_id": "tr-3", "repeat_index": 3},
			{"trial_id": "tr-4", "repeat_index": 4},
		},
	}
	rawPlan, _ := json.Marshal(planDoc)
	mustWriteFile(t, planPath, rawPlan, 0o600)
	ref, apiErr := readSpeedPlan(planPath)
	if apiErr != nil || ref.SHA256 != sha || len(ref.TrialIDs) != 5 {
		t.Fatalf("readSpeedPlan: %+v err=%+v", ref, apiErr)
	}

	// Seed SQLite task AND a disk legacy fixture task in logs/context-speed-tasks/*.json.
	dbTask := RunTask{
		TaskId: "db-speed-1", Kind: "context_speed", State: "done", CreatedAt: "2026-01-02T00:00:00Z",
		ContextSpeed: &ContextSpeedTask{Model: "m1", Engine: "llama-cpp", Context: 8192, Stage: "done", Plan: &ref},
	}
	must(t, s.saveSpeedTaskDB(ws, dbTask))
	diskTask := speedTaskWire{Version: 1, Task: RunTask{
		TaskId: "disk-speed-2", Kind: "context_speed", State: "done", CreatedAt: "2026-01-01T00:00:00Z",
		ContextSpeed: &ContextSpeedTask{Model: "m2", Engine: "llama-cpp", Context: 4096, Stage: "done"},
	}}
	rawDisk, _ := json.Marshal(diskTask)
	mustWriteFile(t, filepath.Join(ws, "logs", "context-speed-tasks", "disk-speed-2.json"), rawDisk, 0o600)

	hist, apiErr := s.ContextSpeedHistory()
	if apiErr != nil || len(hist) != 2 || hist[0].TaskId != "db-speed-1" || hist[1].TaskId != "disk-speed-2" {
		t.Fatalf("ContextSpeedHistory mismatch: %+v err=%+v", hist, apiErr)
	}

	// Save & load persisted ContextSpeedResult from workspace.db.
	res := inferyard.ContextSpeedResult{
		ReadState: "readable",
		Source:    analysis.SpeedSource{PlanSHA256: sha},
		Samples: []analysis.SpeedSample{
			{TrialID: "tr-0"}, {TrialID: "tr-1"}, {TrialID: "tr-2"}, {TrialID: "tr-3"}, {TrialID: "tr-4"},
		},
	}
	must(t, s.saveSpeedResultDB(ws, "db-speed-1", res))
	if loaded, ok := s.loadPersistedSpeedResultFromDB(ws, "db-speed-1", dbTask.ContextSpeed); !ok || loaded.Source.PlanSHA256 != sha {
		t.Fatalf("expected persisted speed result loaded, ok=%v", ok)
	}
}
