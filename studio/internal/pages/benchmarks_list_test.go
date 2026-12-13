package pages

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestBenchmarksListRemoteSweepFoldingAndWindowsTitles(t *testing.T) {
	s := sweepLauncherState()
	nodeID, bundle := "node-win-4060", core.SweepBundle
	winRunPath := `C:\Users\tester\.inferyard\node\jobs\aa4a86d93fe1497f963224805af820d4\results\20261201-215627-zh-core`
	winStandalonePath := `C:\Users\tester\.inferyard\node\jobs\1111222233334444\results\20261201-214000-zh-core`
	started, finished := ptr("2026-12-01T13:56:27Z"), ptr("2026-12-01T13:57:10Z")

	sweepRec := core.SweepRecord{
		SchemaVersion: 1, ID: "sweepwincombo01", NodeID: nodeID, State: core.SweepStateRunning,
		CreatedAt: "2026-12-01T13:48:00Z", UpdatedAt: "2026-12-01T13:56:27Z", Bundle: core.SweepBundle, Mode: core.SweepModeCombo,
		Combo: &core.SweepCombo{Engines: []string{"polystrata-cuda", "llama-cuda"}, Models: []string{"Qwen3-8B-Q4_K_M.gguf", "Qwen3-4B-Q4_K_M.gguf", "Gemma3-4B-Q4_K_M.gguf"}},
		Items: []core.SweepItem{
			{
				SweepPlanItem: core.SweepPlanItem{Index: 0, Family: "llama-cpp", Request: core.StandaloneStartRequest{Model: "Qwen3-4B-Q4_K_M.gguf", Engine: "llama-cuda"}, Status: core.SweepItemDone},
				TaskID:        "job-sweep-done-1", RunID: "20261201-215627-zh-core", RunPath: winRunPath, ReportPath: core.RemoteReportReference(nodeID, "report-job-sweep-done-1"),
			},
			{
				SweepPlanItem: core.SweepPlanItem{Index: 1, Family: "llama-cpp", Request: core.StandaloneStartRequest{Model: "Qwen3-8B-Q4_K_M.gguf", Engine: "llama-cuda"}, Status: core.SweepItemRunning},
				TaskID:        "job-sweep-live-2",
			},
		},
	}

	s.sweeps = []core.SweepRecord{sweepRec}
	s.nodes.activeID, s.nodes.reportsLoaded = nodeID, true
	s.nodes.snapshots = []core.NodeSnapshot{
		{Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Local"}},
		{
			Record: core.NodeRecord{NodeID: nodeID, DisplayName: "win-node", Platform: "windows/amd64"}, Online: true,
			Jobs: []core.RemoteNodeJob{
				{
					Task:     core.RunTask{TaskId: "job-sweep-live-2", Kind: "run", State: "starting", Bundle: &bundle, ModelName: "Qwen3-8B-Q4_K_M.gguf", EngineName: "llama-cuda", EngineFamily: "llama-cpp", Backend: "cuda", Exclusivity: core.ExclusivityExclusive, StartedAt: started},
					Progress: &core.RunProgress{Done: 6, Total: ptr(int64(120)), CurrentCaseId: ptr("case-7")},
				},
				{
					Task:           core.RunTask{TaskId: "job-sweep-done-1", Kind: "run", State: "done", Bundle: &bundle, ModelName: "Qwen3-4B-Q4_K_M.gguf", EngineName: "llama-cuda", EngineFamily: "llama-cpp", Backend: "cuda", Exclusivity: core.ExclusivityExclusive, RunPath: &winRunPath, StartedAt: started, FinishedAt: finished},
					RemoteReportID: "report-job-sweep-done-1",
				},
				{
					Task:           core.RunTask{TaskId: "job-standalone-win", Kind: "run", State: "done", Bundle: &bundle, ModelName: "Gemma3-4B-Q4_K_M.gguf", EngineName: "llama-cuda", EngineFamily: "llama-cpp", Backend: "cuda", RunPath: &winStandalonePath, StartedAt: started, FinishedAt: finished},
					RemoteReportID: "report-job-standalone-win",
				},
			},
		},
	}
	s.nodes.unifiedReports = []core.UnifiedReportSummary{
		{NodeID: nodeID, RemoteReportID: "report-job-sweep-done-1", ReportRef: core.RemoteReportReference(nodeID, "report-job-sweep-done-1"), ReportSummary: core.ReportSummary{ReportId: "report-job-sweep-done-1"}},
		{NodeID: nodeID, RemoteReportID: "report-job-standalone-win", ReportRef: core.RemoteReportReference(nodeID, "report-job-standalone-win"), ReportSummary: core.ReportSummary{ReportId: "report-job-standalone-win"}},
	}

	tt := testUI(func(c *ui.Context) { s.benchmarksListView(c) }, 1200, 900)
	tt.Frame()
	requireTexts(t, tt, "Qwen3-8B-Q4_K_M.gguf", "llama-cuda", "Gemma3-4B-Q4_K_M.gguf · zh-core")
	requireNoTexts(t, tt, l10n.TR("common.state.starting"), l10n.TR("sweep.history.badge"), `C:\Users\tester`, "Qwen3-4B-Q4_K_M.gguf", l10n.TR("common.report"))

	trialInfo := requireRole(t, tt, ui.RoleButton, l10n.TRf("sweep.list.current_trial", "item", "Qwen3-8B-Q4_K_M.gguf · llama-cuda"))
	tt.ClickAt(trialInfo.Bounds.X+16, trialInfo.Bounds.Y+16)
	if s.detailID != "job-sweep-live-2" {
		t.Fatalf("clicking nested trial set detailID=%q, want job-sweep-live-2", s.detailID)
	}
	s.detailID = ""
	sweepInfo := requireRole(t, tt, ui.RoleButton, sweepRecordTitle(sweepRec))
	tt.ClickAt(sweepInfo.Bounds.X+16, sweepInfo.Bounds.Y+16)
	if s.openedSweepID() != sweepRec.ID {
		t.Fatalf("clicking sweep header opened %q, want %q", s.openedSweepID(), sweepRec.ID)
	}
}

func TestBenchmarkTaskTitleNeverShowsRawWindowsPath(t *testing.T) {
	winPath := `C:\Users\tester\.inferyard\node\jobs\aa4a86d9\results\20261201-215627-zh-core`
	bundle := core.SweepBundle
	var gotWithModel, gotWithEngine, gotPathOnly string
	testUI(func(c *ui.Context) {
		gotWithModel = benchmarkTaskTitle(c, core.RunTask{Kind: "run", ModelName: "Qwen3-8B.gguf", EngineName: "llama-cuda", Bundle: &bundle, RunPath: &winPath})
		gotWithEngine = benchmarkTaskTitle(c, core.RunTask{Kind: "run", EngineName: "llama-cuda", Bundle: &bundle, RunPath: &winPath})
		gotPathOnly = benchmarkTaskTitle(c, core.RunTask{Kind: "run", RunPath: &winPath})
	}, 600, 200).Frame()
	if gotWithModel != "Qwen3-8B.gguf · zh-core" || gotWithEngine != "llama-cuda · zh-core" || strings.Contains(gotPathOnly, `\`) || gotPathOnly != "20261201-215627-zh-core" {
		t.Fatalf("unexpected task titles: %q / %q / %q", gotWithModel, gotWithEngine, gotPathOnly)
	}
}

type taskBackendFixture struct {
	p        *inferyard.WorkspaceProgress
	requests []core.WizardRequest
	candReq  core.CandidateRunsRequest
	prepared []core.CandidateRun
	tasks    []core.RunTask
}

func (f *taskBackendFixture) StartEngine(string) (core.EngineState, *core.ApiError) {
	return f.Engine(), nil
}
func (f *taskBackendFixture) Engine() core.EngineState {
	return core.EngineState{State: "running", Pid: 71, Endpoint: "http://127.0.0.1:8080"}
}
func (f *taskBackendFixture) Progress(context.Context) (core.ProgressResponse, *core.ApiError) {
	return core.ProgressResponse{Progress: f.p}, nil
}
func (f *taskBackendFixture) PrepareLocalCandidates(context.Context, core.LocalCandidateRequest) ([]core.CandidateRun, *core.ApiError) {
	return f.prepared, nil
}
func (f *taskBackendFixture) StartCandidateRuns(q core.CandidateRunsRequest) ([]core.RunTask, *core.ApiError) {
	f.candReq = q
	return f.tasks, nil
}
func (f *taskBackendFixture) WizardExecute(_ context.Context, q core.WizardRequest) (core.WizardResult, *core.ApiError) {
	f.requests = append(f.requests, q)
	return core.WizardResult{}, nil
}
func (f *taskBackendFixture) StartRuns(core.StartRunsRequest) ([]core.RunTask, *core.ApiError) {
	return f.tasks, nil
}
func (f *taskBackendFixture) RunTasks() []core.RunTask { return f.tasks }

func TestDashboardSelectedRunReportIgnoresUnfinishedPelican(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, "results", "new-run")
	manifest := filepath.Join(run, "manifest.json")
	writeTestFile(t, manifest, []byte("{}\n"))
	candPath := filepath.Join(root, "candidates", "zh-core-1", "candidate.toml")
	f := &taskBackendFixture{
		p: &inferyard.WorkspaceProgress{
			Workspace: root, NextAction: "prepare_candidate", Report: inferyard.ProgressReport{Status: "missing"},
			Bundles: []inferyard.BundleProgress{
				{Bundle: "zh-core", Phase: "run_complete", CandidatePath: &candPath, Runs: []inferyard.ProgressRun{{Path: run, Sealed: true}}},
				{Bundle: "zh-svg-pelican", Phase: "candidate_missing"},
			},
		},
		tasks: []core.RunTask{{TaskId: "new", State: "done", Bundle: ptr("zh-core"), RunPath: &run, Exit: &core.RunExit{ExitCode: 0, Completeness: ptr("complete")}}},
	}
	s := testState()
	s.task.stage = "bind"
	res := startChainResult{workspace: root, candidate: candPath, localCandidates: []core.CandidateRun{{CandidatePath: candPath, Bundle: "zh-core", Family: "llama-cpp"}}}
	e := runBenchmarkFlow(context.Background(), benchmarkFlowRequest{
		backend: f, result: res, names: []string{"zh-core"}, bindings: &benchmarkBindings{},
		announce: func(stage string) { s.task.stage = stage }, queued: func([]string) {},
		report: func(paths []string, out string) { s.task.runs = paths; s.task.report = out; s.task.stage = "done" },
	})
	if e != nil || len(f.requests) != 1 || len(f.candReq.Candidates) != 1 || !f.candReq.AllowSingleBundle {
		t.Fatal(e, f.requests, f.candReq)
	}
	if args, err := inferyard.SplitCommand(f.requests[0].Command); err != nil || args[0] != "report" || args[1] != "--runs" || args[2] != run || strings.Contains(f.requests[0].Command, "pelican") {
		t.Fatal(f.requests[0])
	}
	tt := testUI(s.workflowView, 1120, 1000)
	requireTexts(t, tt, l10n.TR("common.action.view_report"))
	requireNoTexts(t, tt, s.task.report, l10n.TR("engine.badge.eligible"), "missing")

	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	f.requests = nil
	e = runBenchmarkFlow(context.Background(), benchmarkFlowRequest{
		backend: f, result: res, names: []string{"zh-core"}, bindings: &benchmarkBindings{},
		announce: func(string) {}, queued: func([]string) {}, report: func([]string, string) { t.Fatal("unsealed report") },
	})
	if e == nil || e.Code != "run_incomplete" || len(f.requests) != 0 {
		t.Fatal(e, f.requests)
	}
}

func TestCompletionKeepsUnscorableCasesInDenominatorAndRoundScope(t *testing.T) {
	s := testState()
	s.task.stage, s.task.runs = "done", []string{"/results/round-1"}
	s.history.StandaloneRuns = []core.RunSummary{{
		RunId: "round-1", Path: "/results/round-1", Bundle: ptr("zh-core"), Status: "complete",
		Score: &core.RunScore{Passed: 3, Valid: 4, Unscorable: 1},
	}}
	tt := testUI(s.completionView, 1120, 1600)
	gapText := l10n.TRf("dashboard.score.gap_unscorable", "count", 1)
	requireTexts(t, tt, l10n.TRf("dashboard.completion.pass_rate_gap", "passed", 3, "valid", 4, "gap", gapText))
	for _, label := range tt.Texts() {
		if strings.Contains(label, "100.0%") || strings.Contains(label, "3 / 3") {
			t.Fatalf("scoring failure produced %q", label)
		}
	}
	s.selected = "benchmarks"
	history := testUI(s.view, 1120, 1600)
	click(t, history, l10n.TR("reports.tab.history"))
	requireTexts(t, history, "3/4 · "+gapText)

	s2 := testState()
	s2.task.stage, s2.task.report, s2.task.runs = "done", "/reports/round-2", []string{"/results/round-2"}
	s2.progress.Report = inferyard.ProgressReport{Status: "present", Path: ptr("/reports/round-1"), Runs: []string{"round-1", "round-2"}}
	s2.history.StandaloneRuns = []core.RunSummary{
		{RunId: "round-1", Path: "/results/round-1", Bundle: ptr("zh-core"), Status: "complete"},
		{RunId: "round-2", Path: "/results/round-2", Bundle: ptr("zh-svg-pelican"), Status: "complete"},
	}
	tt2 := testUI(s2.completionView, 1120, 1600)
	requireTexts(t, tt2, "zh-svg-pelican", l10n.TR("common.action.view_report"))
	requireNoTexts(t, tt2, "zh-core")
}

func TestExtConnCheckDialogAndLocalBenchmarkForwardInitialEvidence(t *testing.T) {
	s := testState()
	probe := core.ExternalConnProbe{
		Status:     core.ExclusivityExternal,
		DetectedAt: "2026-12-13T13:10:00Z",
		Port:       62009,
		SelfPID:    1001,
		Clients:    []string{"python3 (PID 4242)"},
		Connections: []core.ExternalConnDetail{
			{PID: 4242, Command: "python3", Address: "127.0.0.1:55555->127.0.0.1:62009"},
		},
	}
	s.handleExtConnProbeResult("svc-1", "Qwen", "llama.cpp", "http://127.0.0.1:62009", 4096, nil, probe)
	tt := testUI(s.extConnCheckDialog, 1120, 1000)
	click(t, tt, l10n.TR("services.ext_check.action.benchmark_anyway"))

	if s.pendingExclusivity != core.ExclusivityExternal || s.pendingExclusivityEvidence == nil {
		t.Fatalf("expected pending external exclusivity and evidence, got status=%q ev=%+v", s.pendingExclusivity, s.pendingExclusivityEvidence)
	}
	if s.pendingExclusivityEvidence.Source != "initial" || s.pendingExclusivityEvidence.DetectedAt != probe.DetectedAt ||
		len(s.pendingExclusivityEvidence.Clients) != 1 || len(s.pendingExclusivityEvidence.Connections) != 1 {
		t.Fatalf("unexpected pending evidence: %+v", s.pendingExclusivityEvidence)
	}

	root := t.TempDir()
	run := filepath.Join(root, "results", "reuse-run")
	writeTestFile(t, filepath.Join(run, "manifest.json"), []byte("{}\n"))
	candPath := filepath.Join(root, "candidates", "zh-core-1", "candidate.toml")
	f := &taskBackendFixture{
		p:     &inferyard.WorkspaceProgress{Workspace: root, NextAction: "prepare_candidate"},
		tasks: []core.RunTask{{TaskId: "reuse-task", State: "done", Bundle: ptr("zh-core"), RunPath: &run, Exit: &core.RunExit{ExitCode: 0, Completeness: ptr("complete")}}},
	}
	res := startChainResult{workspace: root, candidate: candPath, localCandidates: []core.CandidateRun{{CandidatePath: candPath, Bundle: "zh-core", Family: "llama-cpp"}}}
	e := runBenchmarkFlow(context.Background(), benchmarkFlowRequest{
		backend: f, result: res, names: []string{"zh-core"},
		bindings: &benchmarkBindings{
			initialExclusivity:         s.pendingExclusivity,
			initialExclusivityEvidence: s.pendingExclusivityEvidence,
		},
		announce: func(string) {}, queued: func([]string) {}, report: func([]string, string) {},
	})
	if e != nil {
		t.Fatalf("unexpected flow error: %+v", e)
	}
	if f.candReq.InitialExclusivity != core.ExclusivityExternal || f.candReq.InitialExclusivityEvidence == nil ||
		len(f.candReq.InitialExclusivityEvidence.Connections) != 1 || f.candReq.InitialExclusivityEvidence.DetectedAt != probe.DetectedAt {
		t.Fatalf("expected StartCandidateRuns to receive initial exclusivity evidence, got %+v", f.candReq)
	}

	// Managed service identity matches only the exact probed instance (not a new instance, different service, or restarted PID/port).
	s.model, s.engine = "Qwen", "llama.cpp"
	s.pendingExclusivityPID = 5100
	sameSvc := core.EngineState{ServiceID: "svc-1", Endpoint: "http://127.0.0.1:62009", Port: 62009, Pid: 5100}
	otherSvc := core.EngineState{ServiceID: "svc-2", Endpoint: "http://127.0.0.1:48861", Port: 48861, Pid: 5200}
	restartedPortSvc := core.EngineState{ServiceID: "svc-1", Endpoint: "http://127.0.0.1:48861", Port: 48861, Pid: 5150}
	restartedPIDSvc := core.EngineState{ServiceID: "svc-1", Endpoint: "http://127.0.0.1:62009", Port: 62009, Pid: 5150}
	if !s.pendingExclusivityMatchesService(&sameSvc) {
		t.Fatal("expected pending exclusivity to match the exact probed managed service instance")
	}
	if s.pendingExclusivityMatchesService(nil) || s.pendingExclusivityMatchesService(&otherSvc) ||
		s.pendingExclusivityMatchesService(&restartedPortSvc) || s.pendingExclusivityMatchesService(&restartedPIDSvc) {
		t.Fatal("pending exclusivity must not match a new instance, different service, or restarted PID/port")
	}

	// Discovered (unmanaged) service on 62009 must not attach its exclusivity to a new instance or another service on 48861.
	s2 := testState()
	s2.model, s2.engine = "Qwen", "llama.cpp"
	s2.handleExtConnProbeResult("", "Qwen", "", "http://127.0.0.1:62009", 0, nil, probe)
	tt2 := testUI(s2.extConnCheckDialog, 1120, 1000)
	click(t, tt2, l10n.TR("services.ext_check.action.benchmark_anyway"))
	s2.model, s2.engine = "Qwen", "llama.cpp"
	if s2.pendingExclusivityMatchesService(nil) || s2.pendingExclusivityMatchesService(&otherSvc) {
		t.Fatal("discovered service exclusivity must not carry over to a new instance or a different service")
	}
}
