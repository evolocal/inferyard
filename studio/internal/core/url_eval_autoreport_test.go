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
