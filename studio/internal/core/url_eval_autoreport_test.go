package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/bundles"
	"inferyard/internal/modelguard"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

func setupHelperLlamaWorkspace(t *testing.T) (string, *Service) {
	t.Helper()
	t.Setenv("ENGINE_HELPER", "1")
	t.Setenv("INFERYARD_HOST_LOCK_DIR", t.TempDir())
	ws := initTestWorkspace(t)
	rawBundle, bErr := bundles.BundleBytes("zh-svg-pelican")
	must(t, bErr)
	mustWriteFile(t, filepath.Join(ws, "bundles", "zh-svg-pelican.json"), rawBundle, 0o600)
	bin, err := os.Executable()
	must(t, err)
	engDir := filepath.Join(ws, "engines", "llama-b13735")
	must(t, os.MkdirAll(engDir, 0o755))
	binName := "llama-server"
	if runtime.GOOS == "windows" {
		binName = "llama-server.exe"
	}
	llamaBin := filepath.Join(engDir, binName)
	if os.Link(bin, llamaBin) != nil {
		rawBin, rErr := os.ReadFile(bin)
		must(t, rErr)
		mustWriteFile(t, llamaBin, rawBin, 0o755)
	}
	mustWriteFile(t, filepath.Join(engDir, "runtime-receipt.json"), []byte(fmt.Sprintf(`{"engine_binary":%q}`, binName)), 0o600)
	s := newTestService(t, ws)
	pollUntilCond(t, 8*time.Second, func() bool {
		reg := s.Registry()
		return !reg.Refreshing && len(reg.Engines) > 0
	})
	return ws, s
}

func TestStartURLEvalAutoReportsEndToEnd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper helper requires POSIX sh")
	}
	_, s := setupHelperLlamaWorkspace(t)
	stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
	})
	t.Cleanup(SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		must(t, os.MkdirAll(opts.OutDir, 0o755))
		data := buildCoreTestGGUF("qwen3")
		mustWriteFile(t, filepath.Join(opts.OutDir, "qwen3.gguf"), data, 0o600)
		return map[string]any{"bytes": int64(len(data)), "sha256": strings.Repeat("d", 64)}, nil
	}))

	_, unsub, cursor := s.Bus.Subscribe()
	t.Cleanup(unsub)

	res, apiErr := s.StartURLEval(t.Context(), URLEvalRequest{
		SourceURL: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF",
		Mode:      "eval",
		Suites:    []string{"zh-svg-pelican"},
		OutName:   "e2e-autoreport",
	})
	if apiErr != nil {
		t.Fatalf("StartURLEval: %+v", apiErr)
	}
	if !res.FollowUpPending {
		t.Fatal("expected FollowUpPending=true for eval mode")
	}

	var doneTask RunTask
	var reportEvent map[string]any
	drainEvents := func() {
		events, _, next := s.Bus.After(cursor)
		cursor = next
		for _, ev := range events {
			if ev.Type == urlEvalEventKind {
				var p map[string]any
				if json.Unmarshal(ev.Data, &p) == nil && p["stage"] == "failed" {
					t.Fatalf("url_eval.state failed before benchmark completed: %+v", p)
				}
			}
			if ev.Type == "report.created" {
				var payload map[string]any
				if json.Unmarshal(ev.Data, &payload) == nil {
					reportEvent = payload
				}
			}
		}
	}
	runDeadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(runDeadline) {
		drainEvents()
		for _, tk := range s.RunTasks() {
			if terminal(tk.State) {
				doneTask = tk
				break
			}
		}
		if doneTask.TaskId != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if doneTask.TaskId == "" {
		t.Fatalf("benchmark task did not finish within 20s (tasks=%+v)", s.RunTasks())
	}
	if doneTask.State != "done" || doneTask.Error != nil || doneTask.Exit == nil || doneTask.Exit.ExitCode != 0 || str(doneTask.RunPath) == "" {
		var lims []string
		var det map[string]any
		if doneTask.Error != nil {
			lims, det = doneTask.Error.Limitations, doneTask.Error.Details
		}
		t.Fatalf("benchmark task did not finish cleanly: state=%s stage=%s exit=%+v err=%+v lims=%v details=%+v", doneTask.State, doneTask.PreparationStage, doneTask.Exit, doneTask.Error, lims, det)
	}
	runID := str(doneTask.RunId)

	deadline := time.Now().Add(4 * time.Second)
	for reportEvent == nil && time.Now().Before(deadline) {
		drainEvents()
		if reportEvent != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	_, summaries, repErr := s.Reports()
	if repErr != nil {
		t.Fatalf("Reports(): %+v", repErr)
	}
	if reportEvent == nil || len(summaries) == 0 {
		t.Fatalf("StartURLEval(mode=eval) finished run %q cleanly with AutoReport=%v, but never generated a Studio report or emitted report.created (reports=%d)", runID, doneTask.AutoReport, len(summaries))
	}
	if src, _ := reportEvent["source"].(string); src != ReportEventSourceBenchmark {
		t.Fatalf("report.created source = %q, want %q", src, ReportEventSourceBenchmark)
	}
	found := false
	for _, sum := range summaries {
		if runID == "" || slices.Contains(sum.RunIds, runID) {
			studioJSON := filepath.Join(sum.Path, "studio.json")
			raw, err := os.ReadFile(studioJSON)
			if err != nil {
				t.Fatalf("read generated studio.json %s: %v", studioJSON, err)
			}
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatalf("parse studio.json: %v", err)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("no generated report referenced run_id %q (summaries=%+v)", runID, summaries)
	}
}

func TestStartCandidateRunsAutoReportGuardsAndSkipsFailure(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	if _, err := s.StartCandidateRuns(CandidateRunsRequest{
		Candidates: []CandidateRun{{CandidatePath: "x", Bundle: "zh-core", Family: "llama-cpp"}}, AllowSingleBundle: true,
		AutoReport: true, ExternalAutoReport: true,
	}); err == nil || err.Code != "invalid_request" {
		t.Fatalf("expected invalid_request for mutually exclusive flags, got %+v", err)
	}
	failedTask := RunTask{TaskId: "t-fail", State: "failed", AutoReport: true}
	s.mu.Lock()
	s.runs = append(s.runs, &runEntry{Task: failedTask})
	s.mu.Unlock()
	s.autoReportCandidateRuns(t.Context(), []RunTask{failedTask})
	_, summaries, err := s.Reports()
	if err != nil {
		t.Fatalf("Reports(): %+v", err)
	}
	if len(summaries) != 0 {
		t.Fatalf("failed run must not generate a report, got %+v", summaries)
	}
}

func TestSelectURLEvalEngineRejectsIncompatibleDefault(t *testing.T) {
	engines := []EngineAsset{{Name: "llama.cpp · b13735", Family: "llama-cpp", IsDefault: true}}
	if got, ok := selectURLEvalEngine(engines, "llama.cpp · b13735", "", "mlx-lm"); ok || got != "" {
		t.Fatalf("must not fall back to incompatible default engine for required family: got=%q ok=%v", got, ok)
	}
	if got, ok := selectURLEvalEngine(engines, "llama.cpp · b13735", "", "llama-cpp"); !ok || got != "llama.cpp · b13735" {
		t.Fatalf("expected matching family selected: got=%q ok=%v", got, ok)
	}
	if got, ok := selectURLEvalEngine(engines, "llama.cpp · b13735", "", ""); !ok || got != "llama.cpp · b13735" {
		t.Fatalf("expected default fallback only when required family is empty: got=%q ok=%v", got, ok)
	}
}

func TestInspectModelURLForNodeUsesRemoteHardwareAndDisk(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	freeBytes := int64(2 << 40)
	rec := NodeRecord{NodeID: "remote-gpu"}
	recUnknown := NodeRecord{NodeID: "remote-unknown"}
	s.nodes.mu.Lock()
	s.nodes.records[rec.NodeID] = rec
	s.nodes.runtimes[rec.NodeID] = &RemoteNodeRuntime{NodeID: rec.NodeID, NodeSnapshot: NodeSnapshot{
		Record:         rec,
		Online:         true,
		DeviceSnapshot: DeviceResponse{Snapshot: json.RawMessage(fmt.Sprintf(`{"platform":"linux","memory_total_bytes":68719476736,"models_disk_free_bytes":%d}`, freeBytes))},
	}}
	s.nodes.records[recUnknown.NodeID] = recUnknown
	s.nodes.runtimes[recUnknown.NodeID] = &RemoteNodeRuntime{NodeID: recUnknown.NodeID, NodeSnapshot: NodeSnapshot{
		Record: recUnknown, Online: true,
	}}
	s.nodes.mu.Unlock()

	seen := stubURLEvalInspect(t, func(opts provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
		return testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true}), nil
	})
	if _, apiErr := s.InspectModelURLForNode(t.Context(), "remote-gpu", "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", "", nil); apiErr != nil {
		t.Fatalf("InspectModelURLForNode(remote-gpu): %+v", apiErr)
	}
	if _, apiErr := s.InspectModelURLForNode(t.Context(), "remote-unknown", "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF", "", nil); apiErr != nil {
		t.Fatalf("InspectModelURLForNode(remote-unknown): %+v", apiErr)
	}
	if len(*seen) != 2 {
		t.Fatalf("inspect calls = %d, want 2", len(*seen))
	}
	got, gotUnk := (*seen)[0], (*seen)[1]
	if got.DiskPath != "" || got.Hardware == nil || got.Hardware.Platform != "linux" || got.Hardware.DiskFreeBytes == nil || *got.Hardware.DiskFreeBytes != freeBytes {
		t.Fatalf("remote inspect must pass target node hardware/disk without local DiskPath: %+v hw=%+v", got, got.Hardware)
	}
	if gotUnk.DiskPath != "" || gotUnk.Hardware == nil || gotUnk.Hardware.DiskFreeBytes != nil {
		t.Fatalf("unprobed remote node must keep DiskFreeBytes=nil instead of probing local disk: %+v hw=%+v", gotUnk, gotUnk.Hardware)
	}
}

func TestPrepareLocalCandidatesForwardsAllowUnsafeModel(t *testing.T) {
	ws, s := setupHelperLlamaWorkspace(t)
	modelDir := filepath.Join(ws, "models", "unsafe-model")
	must(t, os.MkdirAll(modelDir, 0o755))
	mustWriteFile(t, filepath.Join(modelDir, "qwen3.gguf"), buildCoreTestGGUF("qwen3"), 0o600)
	modelName, ok := s.resolveURLEvalModel(t.Context(), modelDir)
	if !ok {
		t.Fatal("resolveURLEvalModel failed")
	}
	engName := s.Registry().Engines[0].Name
	origCreate := createLocalCandidates
	var captured preparation.CreateCandidateOptions
	createLocalCandidates = func(_ context.Context, opts preparation.CreateCandidateOptions) (map[string]any, error) {
		captured = opts
		return nil, context.Canceled
	}
	t.Cleanup(func() { createLocalCandidates = origCreate })
	_, _ = s.PrepareLocalCandidates(t.Context(), LocalCandidateRequest{
		ModelName: modelName, EngineName: engName, Bundles: []string{"zh-svg-pelican"}, AllowUnsafeModel: true,
	})
	if !captured.AllowUnsafeModel {
		t.Fatalf("PrepareLocalCandidates did not forward AllowUnsafeModel=true: %+v", captured)
	}
}
