package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type perfWorkspace struct {
	root            string
	settingsPath    string
	hostStatePath   string
	localReportIDs  []string
	multiReportID   string
	remoteReportRef string
	remoteNodeID    string
	sweepIDs        []string
	sampleReport    []byte
	wantLocalReps   int
	wantRemoteReps  int
	wantHistory     int
	wantSweeps      int
	wantSpeedTasks  int
}

func buildPerfWorkspace(tb testing.TB) *perfWorkspace {
	tb.Helper()
	root := tb.TempDir()
	ws := &perfWorkspace{
		root: root, settingsPath: filepath.Join(root, "settings.json"),
		hostStatePath: filepath.Join(root, "host-state.json"), remoteNodeID: "node-gpu-01",
		wantLocalReps: 20, wantRemoteReps: 12, wantHistory: 20, wantSweeps: 10, wantSpeedTasks: 8,
	}
	mustWritePerfJSON(tb, ws.settingsPath, core.UserSettings{WorkspaceRoot: &root})
	for _, sub := range []string{"bundles", "models", "engines"} {
		mustMkdirPerf(tb, filepath.Join(root, sub))
	}
	runPaths := ws.populateHistoryRuns(tb)
	ws.populateContextSpeed(tb)
	ws.populateLocalReports(tb, runPaths)
	ws.populateRemoteReports(tb)
	ws.populateSweeps(tb)
	return ws
}

func (w *perfWorkspace) newService(tb testing.TB) (*core.Service, func()) {
	tb.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := core.New(ctx, core.Options{SettingsPath: w.settingsPath, HostStatePath: w.hostStatePath})
	if err != nil {
		cancel()
		tb.Fatalf("core.New: %v", err)
	}
	return svc, func() {
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = svc.Shutdown(shutCtx)
	}
}

func waitWarmServiceSettled(svc *core.Service) {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !svc.Device().Refreshing {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (w *perfWorkspace) newViewState(ctx context.Context, svc *core.Service, page string) *viewState {
	s := &viewState{
		ctx: ctx, service: svc,
		navigationViewState: navigationViewState{selected: page},
		benchmarksViewState: benchmarksViewState{denied: map[string]bool{}, speed: &speedWorkspace{context: inferyard.ContextSpeed64K}},
		updateWindow:        func(fn func()) { fn() },
	}
	if svc != nil {
		s.bindNodeReadAPI(svc)
	}
	return s
}

func (w *perfWorkspace) populateHistoryRuns(tb testing.TB) []string {
	tb.Helper()
	resultsRoot := filepath.Join(w.root, "results")
	mustMkdirPerf(tb, resultsRoot)
	var paths []string
	for i := range 10 {
		runID := fmt.Sprintf("run-standalone-%02d", i+1)
		dir := filepath.Join(resultsRoot, runID)
		writeSyntheticRunDir(tb, dir, runID, "", i%2 == 0, i)
		paths = append(paths, dir)
	}
	for b := range 5 {
		batchDir := filepath.Join(resultsRoot, fmt.Sprintf("batch-%02d", b+1))
		mustWritePerfJSON(tb, filepath.Join(batchDir, "batch.json"), map[string]any{"schema_version": 3, "batch_id": fmt.Sprintf("batch-%02d", b+1)})
		for j := range 2 {
			runID := fmt.Sprintf("run-batch-%02d-%02d", b+1, j+1)
			dir := filepath.Join(batchDir, "runs", runID)
			writeSyntheticRunDir(tb, dir, runID, fmt.Sprintf("trial-%d", j+1), true, 10+b*2+j)
			paths = append(paths, dir)
		}
	}
	return paths
}

func (w *perfWorkspace) populateContextSpeed(tb testing.TB) {
	tb.Helper()
	resultsRoot := filepath.Join(w.root, "results")
	tasksRoot := filepath.Join(w.root, "logs", "context-speed-tasks")
	mustMkdirPerf(tb, tasksRoot)
	planSHA := strings.Repeat("a", 64)
	planDoc := map[string]any{
		"schema_version": 3, "plan_sha256": planSHA,
		"experiment": map[string]any{"profile": "context-speed.v1", "budget": map[string]any{"max_requests": 5, "max_wall_seconds": 300.0}},
		"trials": []map[string]any{
			{"trial_id": "t0", "repeat_index": 0}, {"trial_id": "t1", "repeat_index": 1},
			{"trial_id": "t2", "repeat_index": 2}, {"trial_id": "t3", "repeat_index": 3},
			{"trial_id": "t4", "repeat_index": 4},
		},
	}
	for i := range 6 {
		batchDir := filepath.Join(resultsRoot, fmt.Sprintf("cs-batch-%02d", i+1))
		mustWritePerfJSON(tb, filepath.Join(batchDir, "batch.json"), map[string]any{"schema_version": 3})
		planPath := filepath.Join(batchDir, "frozen-plan", "plan.json")
		mustWritePerfJSON(tb, planPath, planDoc)
		mustWritePerfJSON(tb, filepath.Join(batchDir, "frozen-plan", "config.json"), map[string]any{
			"model":      map[string]any{"display_name": fmt.Sprintf("Qwen3-32B-Q4-%d", i+1), "local_path": filepath.Join(w.root, "models", "qwen3.gguf")},
			"engine":     map[string]any{"release": "llama.cpp b5100", "binary_path": filepath.Join(w.root, "engines", "llama-server")},
			"conditions": map[string]any{"context_size": 32768},
		})
		if i < 4 {
			taskID := fmt.Sprintf("cstask%02d", i+1)
			mustWritePerfJSON(tb, filepath.Join(tasksRoot, taskID+".json"), map[string]any{
				"version": 1,
				"task": core.RunTask{
					TaskId: taskID, Kind: "context_speed", State: "done", CreatedAt: fmt.Sprintf("2026-12-%02dT10:00:00Z", i+1),
					ContextSpeed: &core.ContextSpeedTask{
						DisplayModel: fmt.Sprintf("Qwen3-32B-Q4-%d", i+1), DisplayEngine: "llama.cpp b5100",
						Completed: 5, Context: 32768, Stage: "done",
						Plan:  &core.SpeedPlanRef{Path: planPath, SHA256: planSHA, TrialIDs: []string{"t0", "t1", "t2", "t3", "t4"}, MaxWallSeconds: 300},
						Batch: &core.SpeedBatchRef{Path: batchDir},
					},
				},
			})
		}
	}
	for i := 4; i < 6; i++ {
		taskID := fmt.Sprintf("cstask%02d", i+1)
		mustWritePerfJSON(tb, filepath.Join(tasksRoot, taskID+".json"), map[string]any{
			"version": 1,
			"task": core.RunTask{
				TaskId: taskID, Kind: "context_speed", State: "done", CreatedAt: fmt.Sprintf("2026-12-%02dT10:00:00Z", i+1),
				ContextSpeed: &core.ContextSpeedTask{
					DisplayModel: fmt.Sprintf("DeepSeek-R1-Q4-%d", i+1), DisplayEngine: "mlx-lm 0.24",
					Completed: 5, Context: 65536, Stage: "done",
				},
			},
		})
	}
}

func (w *perfWorkspace) populateSweeps(tb testing.TB) {
	tb.Helper()
	sweepsRoot := filepath.Join(w.root, "sweeps")
	mustMkdirPerf(tb, sweepsRoot)
	hwPayload := json.RawMessage(`{"apple_silicon":true,"cpu":"Apple M4 Max","logical_cpus":16,"memory_total_bytes":68719476736,"memory_available_bytes":51539607552}`)
	baseTime := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i := range w.wantSweeps {
		id := fmt.Sprintf("sweep_%02d", i+1)
		created := baseTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano)
		items := make([]core.SweepItem, 8)
		for j := range 8 {
			repIdx := (i*2 + j) % len(w.localReportIDs)
			var qc *bool
			if i >= 2 {
				qc = ptr(true)
			}
			items[j] = core.SweepItem{
				SweepPlanItem: core.SweepPlanItem{
					Index: j, Status: core.SweepItemDone,
					Values:  map[core.RunParamField]string{core.RunParamKVCacheType: "q8_0"},
					Request: core.StandaloneStartRequest{Model: fmt.Sprintf("qwen3-32b-%02d", i+1), Engine: "llama-cpp", ContextSize: 16384},
				},
				Round: 1, RunID: fmt.Sprintf("local-%02d-r1", repIdx+1),
				ReportPath: filepath.Join(w.root, "reports", w.localReportIDs[repIdx]),
				Command:    []string{"/opt/llama/llama-server", "-c", "16384", "--flash-attn"},
				Metrics: &core.ReportCompareMetrics{
					Passed: ptr(int64(34 + j%5)), Valid: ptr(int64(40)), Rate: ptr(float64(34+j%5) / 40.0),
					QualityComplete: qc, LatencyP50Ms: ptr(920.5), DecodeTokensPerSecond: ptr(42.5 + float64(j)),
					OutputTokensPerSecond: ptr(38.0 + float64(j)), PeakMemoryBytes: ptr(float64(22 << 30)),
				},
				Exclusivity: "exclusive",
			}
		}
		mustWritePerfJSON(tb, filepath.Join(sweepsRoot, id, "sweep.json"), core.SweepRecord{
			SchemaVersion: 1, ID: id, State: core.SweepStateCompleted, CreatedAt: created, UpdatedAt: created,
			Family: "llama-cpp", Bundle: core.SweepBundle, SpeedFloorTPS: 20,
			Base:     core.StandaloneStartRequest{Model: fmt.Sprintf("qwen3-32b-%02d", i+1), Engine: "llama-cpp", ContextSize: 16384},
			Hardware: core.SweepHardware{Hardware: hwPayload, CapturedAt: created, OS: "darwin", Arch: "arm64", EngineVersion: "b5100"},
			Items:    items,
		})
		w.sweepIDs = append(w.sweepIDs, id)
	}
}

func TestStudioLoadPerfFixtureValidity(t *testing.T) {
	ws := buildPerfWorkspace(t)
	if _, err := inferyard.ParseStudioReport(ws.sampleReport); err != nil {
		t.Fatalf("sample studio.json invalid: %v", err)
	}
	svc, cleanup := ws.newService(t)
	defer cleanup()

	allReports, apiErr := svc.AllReports()
	if apiErr != nil || len(allReports) != ws.wantLocalReps+ws.wantRemoteReps {
		t.Fatalf("AllReports = (%d, %+v), want %d", len(allReports), apiErr, ws.wantLocalReps+ws.wantRemoteReps)
	}
	for _, r := range allReports {
		if r.Unreadable {
			t.Fatalf("report %s unexpectedly unreadable", r.ReportRef)
		}
	}
	hist, apiErr := svc.History()
	totalRuns := len(hist.StandaloneRuns)
	for _, b := range hist.Batches {
		totalRuns += len(b.Runs)
	}
	if apiErr != nil || totalRuns != ws.wantHistory {
		t.Fatalf("History = (%d, %+v), want %d", totalRuns, apiErr, ws.wantHistory)
	}
	sweeps, skipped, apiErr := svc.ListSweepsStatus()
	if apiErr != nil || skipped != 0 || len(sweeps) != ws.wantSweeps {
		t.Fatalf("ListSweepsStatus = (%d, skipped=%d, err=%+v)", len(sweeps), skipped, apiErr)
	}
	speedTasks, apiErr := svc.ContextSpeedHistory()
	if apiErr != nil || len(speedTasks) < ws.wantSpeedTasks {
		t.Fatalf("ContextSpeedHistory = (%d, err=%+v)", len(speedTasks), apiErr)
	}
	for _, page := range []string{"benchmarks", "reports"} {
		s := ws.newViewState(context.Background(), svc, page)
		s.bootstrap()
		s.refreshMask(refreshAll)
		if !s.loaded || s.hydrating {
			t.Fatalf("page %s did not finish hydrating", page)
		}
		tt := renderThemed(s.view, 1280, 900)
		tt.Frame()
		if len(s.nodes.unifiedReports) != ws.wantLocalReps+ws.wantRemoteReps {
			t.Fatalf("page %s unifiedReports=%d", page, len(s.nodes.unifiedReports))
		}
	}
}
