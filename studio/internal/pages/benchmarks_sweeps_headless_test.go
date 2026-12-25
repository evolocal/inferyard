package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/agentbench"
	"inferyard/internal/proxy"
	iyruntime "inferyard/internal/runtime"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

var (
	t3LlamaEng     = core.EngineAsset{Name: "llama.cpp", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	t3LlamaBaseReq = core.StandaloneStartRequest{Model: "Qwen3-8B-Q4_K_M.gguf", Engine: "llama.cpp", ContextSize: 8192}
)

func t3Assert(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}
func t3Tester(t *testing.T, themed bool, view func(), w, h int) *ui.Tester {
	t.Helper()
	tt := testUIWithTheme(themed, view, w, h)
	t.Cleanup(tt.Close)
	if themed {
		settleFrames(tt)
	} else {
		tt.Frame()
	}
	return tt
}
func t3Render(t *testing.T, view func(), w, h int) *ui.Tester { return t3Tester(t, true, view, w, h) }
func t3UI(t *testing.T, view func(), w, h int) *ui.Tester     { return t3Tester(t, false, view, w, h) }
func t3Notify(s *viewState, tt *ui.Tester)                    { s.notify(); settleFrames(tt) }
func t3Key(tt *ui.Tester, mod ui.Modifiers, key ui.Key)       { tt.Key(mod, key); settleFrames(tt) }
func t3KeyCheck(t *testing.T, tt *ui.Tester, mod ui.Modifiers, key ui.Key, ok func() bool) {
	t.Helper()
	t3Key(tt, mod, key)
	t3Assert(t, ok(), "after key %v", key)
}
func t3ClickCheck(t *testing.T, tt *ui.Tester, lbl string, ok func() bool) {
	t.Helper()
	overlayClickSettle(t, tt, lbl)
	t3Assert(t, ok(), "after %s", lbl)
}
func t3Type(t *testing.T, tt *ui.Tester, lbl, txt string) {
	t.Helper()
	clickTextField(t, tt, lbl)
	tt.Frame()
	tt.Type(txt)
	settleFrames(tt)
}
func t3LlamaModel(ctx int64) core.ModelAsset {
	return core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(ctx), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
}

type t3TaskBackend struct {
	p        *inferyard.WorkspaceProgress
	requests []core.WizardRequest
	candReq  core.CandidateRunsRequest
	prepared []core.CandidateRun
	tasks    []core.RunTask
}

func (f *t3TaskBackend) StartEngine(string) (core.EngineState, *core.ApiError) {
	return f.Engine(), nil
}
func (f *t3TaskBackend) Engine() core.EngineState {
	return core.EngineState{State: "running", Pid: 71, Endpoint: "http://127.0.0.1:8080"}
}
func (f *t3TaskBackend) Progress(context.Context) (core.ProgressResponse, *core.ApiError) {
	return core.ProgressResponse{Progress: f.p}, nil
}
func (f *t3TaskBackend) PrepareLocalCandidates(context.Context, core.LocalCandidateRequest) ([]core.CandidateRun, *core.ApiError) {
	return f.prepared, nil
}
func (f *t3TaskBackend) StartCandidateRuns(q core.CandidateRunsRequest) ([]core.RunTask, *core.ApiError) {
	f.candReq = q
	return f.tasks, nil
}
func (f *t3TaskBackend) WizardExecute(_ context.Context, q core.WizardRequest) (core.WizardResult, *core.ApiError) {
	f.requests = append(f.requests, q)
	return core.WizardResult{}, nil
}
func (f *t3TaskBackend) StartRuns(core.StartRunsRequest) ([]core.RunTask, *core.ApiError) {
	return f.tasks, nil
}
func (f *t3TaskBackend) RunTasks() []core.RunTask { return f.tasks }

func t3SweepState(engine core.EngineAsset, model core.ModelAsset) *viewState {
	s := newRegistryState("benchmarks", []core.EngineAsset{engine}, []core.ModelAsset{model})
	s.agentBench, s.engine, s.model = &agentBenchWorkspace{sweep: true, context: inferyard.DefaultAgentInteractionTier, agentID: "dima"}, engine.Name, model.Name
	s.sweepState().mode = sweepModeParams
	return s
}
func t3SweepRecord(id string, items []core.SweepItem, rec *core.SweepRecommendation) core.SweepRecord {
	return core.SweepRecord{
		SchemaVersion: 1, ID: id, NodeID: core.LocalNodeID, State: core.SweepStateCompleted, Family: "llama-cpp",
		CreatedAt: "2026-12-17T08:00:00Z", UpdatedAt: "2026-12-17T08:05:00Z", Bundle: core.SweepBundle, ReasoningMode: core.ReasoningModeOn, SpeedFloorTPS: 20, Base: t3LlamaBaseReq,
		Hardware: core.SweepHardware{Hardware: json.RawMessage(`{"apple_silicon":true}`), CapturedAt: "2026-12-17T08:00:00Z", OS: "darwin", Arch: "arm64"},
		Items:    items, Recommendation: rec,
	}
}
func t3SweepDoneItem(index int, kv string, passed int64, speed, memGiB float64, mutate ...func(*core.SweepItem)) core.SweepItem {
	it := core.SweepItem{
		SweepPlanItem: core.SweepPlanItem{Index: index, Status: core.SweepItemDone, Values: map[core.RunParamField]string{core.RunParamKVCacheType: kv}, Request: t3LlamaBaseReq},
		Round:         2,
		Metrics:       &core.ReportCompareMetrics{Passed: ptr(passed), Valid: ptr(int64(120)), QualityComplete: ptr(true), DecodeTokensPerSecond: ptr(speed), OutputTokensPerSecond: ptr(speed), PeakMemoryBytes: ptr(memGiB * float64(1<<30))},
	}
	for _, fn := range mutate {
		fn(&it)
	}
	return it
}

func TestBenchmarksCaseDetailAndOutcomeBadgesHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	t.Run("case_outcomes_badges_and_width_stability", func(t *testing.T) {
		var cases []core.CaseProgress
		for i, p := range [][2]string{{"completed", "pass"}, {"completed", "passed"}, {"completed", "fail"}, {"completed", "failed"}, {"failed", ""}, {"failed", "fail"}, {"completed", "not_applicable"}, {"completed", "not_scored"}, {"completed", "unscorable"}, {"running", ""}, {"cancelled", ""}} {
			cp := core.CaseProgress{CaseId: fmt.Sprintf("c%d", i), State: p[0]}
			if p[1] != "" {
				cp.QualityState = ptr(p[1])
			}
			cases = append(cases, cp)
		}
		t3Assert(t, countCaseOutcomes(cases) == (caseOutcomes{pass: 2, fail: 2, execFail: 2}), "countCaseOutcomes = %+v", countCaseOutcomes(cases))

		passLbl, failLbl, execLbl := tr("reports.quality.pass"), tr("reports.quality.fail"), tr("detail.outcome.exec_failed")
		var total *int64
		outcomes := caseOutcomes{pass: 3, fail: 1}
		tt := t3UI(t, func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				detailOutcomeBadges(outcomes, total)
				ui.Box().Style(style.Width(20), style.Height(20)).Label("outcome-tail")
			})
		}, 640, 100)
		requireFind(t, tt, fmt.Sprintf("%s 3", passLbl))
		requireFind(t, tt, fmt.Sprintf("%s 1", failLbl))
		requireNoTexts(t, tt, fmt.Sprintf("%s 0", execLbl))
		step := func(o caseOutcomes, tot *int64) float32 {
			outcomes, total = o, tot
			bumpTestTester(tt)
			tt.Frame()
			return requireFind(t, tt, "outcome-tail").X
		}
		for _, tc := range [][2]caseOutcomes{{{pass: 3, fail: 1}, {pass: 120, fail: 14}}, {{pass: 3, fail: 1, execFail: 1}, {pass: 106, fail: 14, execFail: 12}}} {
			x0, x1 := step(tc[0], nil), step(tc[1], ptr(int64(20)))
			t3Assert(t, x1-x0 >= -0.5 && x1-x0 <= 0.5, "badge width shifted: %.1f -> %.1f", x0, x1)
		}
		requireFind(t, tt, fmt.Sprintf("%s 12", execLbl))

		s := readyState("benchmarks")
		detail := &core.RunTaskDetail{
			Task:     core.RunTask{TaskId: "task-loca4", State: "running"},
			Progress: &core.RunProgress{Done: 3, Total: ptr(int64(4)), Cases: []core.CaseProgress{{CaseId: "i6", State: "completed", QualityState: ptr("pass")}, {CaseId: "i8", State: "completed", QualityState: ptr("fail")}, {CaseId: "p1", State: "completed", QualityState: ptr("not_applicable")}}},
		}
		p1, f1, e0, e1 := fmt.Sprintf("%s 1", passLbl), fmt.Sprintf("%s 1", failLbl), fmt.Sprintf("%s 0", execLbl), fmt.Sprintf("%s 1", execLbl)
		assertBoth := func(want, unwanted []string) {
			t.Helper()
			for _, fn := range []func(){func() { s.inlineDetailCasesCard(detail) }, func() { s.detailProgress(detail) }} {
				t2 := t3UI(t, fn, 960, 560)
				for _, w := range want {
					requireFind(t, t2, w)
				}
				requireNoTexts(t, t2, unwanted...)
			}
		}
		assertBoth([]string{p1, f1}, []string{e0, e1})
		detail.Progress.Cases = append(detail.Progress.Cases, core.CaseProgress{CaseId: "qa-timeout", State: "failed"})
		detail.Progress.Done = 4
		assertBoth([]string{p1, f1, e1}, []string{e0})
	})

	t.Run("case_modal_nav_clipboard_and_esc", func(t *testing.T) {
		s := readyState("benchmarks")
		s.detailID = "task-cases"
		s.detail = &core.RunTaskDetail{
			Task: core.RunTask{TaskId: "task-cases", State: "done", Bundle: ptr("zh-core")},
			Progress: &core.RunProgress{Done: 3, Total: ptr(int64(3)), Cases: []core.CaseProgress{
				{CaseId: "case-1", State: "done", QualityState: ptr("pass"), Prompt: ptr("Prompt text 1"), Response: ptr("Model answer 1")},
				{CaseId: "case-2", State: "done", QualityState: ptr("fail"), Prompt: ptr("Prompt text 2"), Response: ptr("Model answer 2"), ReferenceAnswer: ptr("Expected answer 2")},
				{CaseId: "case-3", State: "done", QualityState: ptr("pass"), Prompt: ptr("Prompt text 3"), Response: ptr("Model answer 3")},
			}},
		}
		tt := t3Render(t, func() { s.detailView(); s.flushToasts(); studioToasts() }, 1120, 800)
		t3ClickCheck(t, tt, "case-2", func() bool { return s.detailCaseID == "case-2" })
		requireTexts(t, tt, tr("detail.case_drawer.prompt_title"), tr("detail.case_drawer.response_title"), tr("detail.case_drawer.expected_title"), "Prompt text 2", "Model answer 2", "Expected answer 2", "2 / 3")
		t3ClickCheck(t, tt, tr("detail.case_drawer.prev_case"), func() bool { return s.detailCaseID == "case-1" })
		requireTexts(t, tt, "Prompt text 1", "1 / 3")
		t3ClickCheck(t, tt, tr("detail.case_drawer.next_case"), func() bool { return s.detailCaseID == "case-2" })
		t3KeyCheck(t, tt, ui.Alt, ui.KeyRight, func() bool { return s.detailCaseID == "case-3" })
		t3KeyCheck(t, tt, ui.Alt, ui.KeyLeft, func() bool { return s.detailCaseID == "case-2" })
		click(t, tt, tr("detail.case_drawer.copy_prompt"))
		tt.MoveTo(ui.Point{X: 10, Y: 10})
		settleFrames(tt)
		t3Assert(t, tt.Clipboard() == "Prompt text 2", "clipboard = %q", tt.Clipboard())
		requireTexts(t, tt, tr("detail.case_drawer.copied"))
		t3KeyCheck(t, tt, 0, ui.KeyEscape, func() bool { return s.detailCaseID == "" })
		requireNoRole(t, tt, ui.RoleDialog, tr("detail.case_drawer.title"))
	})
}

func TestBenchmarksHistoryAndResumeHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	t.Run("history_tab_filters_drawer_and_actions", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{{Name: "Qwen3-8B", Format: "gguf", Available: true, Path: "/models/qwen3.gguf"}})
		s.progress = &inferyard.WorkspaceProgress{NextAction: "prepare_candidate", Bundles: []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "run_complete"}, {Bundle: "zh-svg-pelican", Phase: "bound_missing"}}}
		s.reports = []core.ReportSummary{{ReportId: "rep-alpha", RunIds: []string{"run-alpha"}, RunPaths: []*string{ptr("/ws/results/run-alpha")}}}
		s.history.StandaloneRuns = []core.RunSummary{
			{RunId: "run-alpha", Path: "/ws/results/run-alpha", ModelName: ptr("Qwen3-8B"), Engine: ptr("llama.cpp"), Bundle: ptr("zh-core"), Status: "complete", Sealed: true},
			{RunId: "run-beta", Path: "/ws/results/run-beta", ModelName: ptr("Llama-3-8B"), Engine: ptr("llama.cpp"), Bundle: ptr("zh-svg-pelican"), Status: "partial", BatchId: ptr("batch-1"), Resumable: true},
			{RunId: "run-gamma", Path: "/ws/results/run-gamma", ModelName: ptr("Gemma-2-9B"), Engine: ptr("llama.cpp"), Bundle: ptr("zh-core"), Status: "failed"},
		}
		tt := t3Render(t, s.view, 1180, 900)
		t3ClickCheck(t, tt, tr("reports.tab.history"), func() bool { return s.benchmarksTab == benchmarksTabHistory })
		t3Type(t, tt, tr("dashboard.history.search_placeholder"), "Qwen3")
		t3Assert(t, s.historyQuery == "Qwen3", "historyQuery = %q", s.historyQuery)
		requireTexts(t, tt, "Qwen3-8B")
		requireNoTexts(t, tt, "Llama-3-8B", "Gemma-2-9B")
		t3ClickCheck(t, tt, tr("common.table.clear_filters"), func() bool { return s.historyQuery == "" })
		for _, tc := range []struct {
			label, want     string
			present, absent []string
		}{
			{tr("common.state.complete"), "complete", []string{"Qwen3-8B"}, []string{"Llama-3-8B", "Gemma-2-9B"}},
			{tr("common.state.incomplete"), "incomplete", []string{"Llama-3-8B", "Gemma-2-9B"}, []string{"Qwen3-8B"}},
			{tr("dashboard.history.badge_resumable"), "resumable", []string{"Llama-3-8B"}, []string{"Qwen3-8B", "Gemma-2-9B"}},
			{tr("dashboard.history.filter.all"), "", []string{"Qwen3-8B", "Llama-3-8B", "Gemma-2-9B"}, nil},
		} {
			t3ClickCheck(t, tt, tc.label, func() bool { return s.historyStatusFilter == tc.want })
			requireTexts(t, tt, tc.present...)
			requireNoTexts(t, tt, tc.absent...)
		}
		t3ClickCheck(t, tt, "Qwen3-8B", func() bool { return s.historyDetailPath == "/ws/results/run-alpha" })
		t3ClickCheck(t, tt, tr("common.copy")+" run-alpha", func() bool { return tt.Clipboard() == "run-alpha" })
		t3ClickCheck(t, tt, tr("common.action.view_report"), func() bool {
			return s.selected == "reports" && s.openedReport != nil && s.openedReport.reference == "rep-alpha"
		})
		s.closeOpenedReport()
		s.selected, s.benchmarksTab = "benchmarks", benchmarksTabHistory
		t3Notify(s, tt)
		overlayClickSettle(t, tt, "Llama-3-8B")
		t3ClickCheck(t, tt, tr("dashboard.history.resume_button"), func() bool {
			return s.resumeSource != nil && s.resumeSource.RunId == "run-beta" && s.historyDetailPath == ""
		})
		s.closeResumeDialog()
		s.openHistoryRunDetail("/ws/results/run-alpha")
		t3Notify(s, tt)
		t3ClickCheck(t, tt, tr("dashboard.history.rerun_same"), func() bool {
			return s.benchFlowOpen && s.historyDetailPath == "" && s.model == "Qwen3-8B" && s.engine == "llama.cpp"
		})
	})

	t.Run("resume_dialog_validation_discard_and_submit", func(t *testing.T) {
		svc, wsRoot := newTestService(t, core.UserSettings{})
		batchDir := filepath.Join(wsRoot, "results", "batch-1")
		runDir := filepath.Join(batchDir, "runs", "run-res-1")
		writeTestFile(t, filepath.Join(batchDir, "batch.json"), []byte(`{"batch_id":"batch-1"}`))
		writeTestFile(t, filepath.Join(runDir, "inputs.json"), []byte(`{"schema_version":3,"evidence_layout_version":2,"run_id":"run-res-1","documents":{"run":{"payload":{"kind":"trial","trial_id":"t1","relation":"initial"}},"plan":{"payload":{"trials":[{"trial_id":"t1"}]}},"bundle":{"payload":{"bundle_id":"zh-core","cases":[{"case_id":"c1","category":"reasoning"},{"case_id":"c2","category":"reasoning"}]}},"selection":{"payload":{"case_ids":["c1","c2"]}},"config":{"payload":{"model":{"display_name":"Qwen3-8B"},"engine":{"adapter":"llama.cpp","family":"llama-cpp"}}}}}`))
		writeTestFile(t, filepath.Join(runDir, "events.jsonl"), nil)
		t.Cleanup(core.SetTestExecuteSingleRun(func(context.Context, iyruntime.SingleRunOptions) iyruntime.RunResult { return iyruntime.RunResult{} }))
		t.Cleanup(core.SetTestExecuteBatchRun(func(context.Context, iyruntime.BatchRunOptions) iyruntime.RunResult { return iyruntime.RunResult{} }))

		s := readyState("benchmarks")
		s.ctx, s.service = t.Context(), svc
		drain := withWindowUpdates(s, 8)
		src := core.RunSummary{RunId: "run-res-1", Path: runDir, BatchId: ptr("batch-1"), Resumable: true, Status: "partial"}
		s.resumeSource = &src
		tt := t3Render(t, s.resumeDialog, 960, 720)
		requireTexts(t, tt, trf("dashboard.resume.heading", "id", "run-res-1"))
		t3Type(t, tt, tr("dashboard.resume.endpoint_label"), "http://127.0.0.1:8080")
		requireTexts(t, tt, tr("common.validation.endpoint_pid_pair"))
		t3ClickCheck(t, tt, tr("dashboard.resume.confirm_button"), func() bool { return s.failure != nil && s.failure.Code == "invalid_request" })
		t3Type(t, tt, tr("dashboard.resume.pid_label"), "abc")
		requireTexts(t, tt, tr("common.validation.pid_positive_int"))
		t3ClickCheck(t, tt, tr("dashboard.resume.close_button"), func() bool { return s.resumeDiscardConfirm })
		requireTexts(t, tt, tr("dashboard.resume.discard_title"))
		t3ClickCheck(t, tt, tr("dashboard.resume.discard_cancel"), func() bool { return !s.resumeDiscardConfirm && s.resumeSource != nil })
		overlayClickSettle(t, tt, tr("dashboard.resume.close_button"))
		t3ClickCheck(t, tt, tr("dashboard.resume.discard_confirm"), func() bool {
			return s.resumeSource == nil && s.endpoint == "" && s.pid == "" && !s.resumeDiscardConfirm
		})
		s.failure, s.resumeSource = nil, &src
		t3Notify(s, tt)
		click(t, tt, tr("dashboard.resume.confirm_button"))
		drain(t, 2)
		settleFrames(tt)
		t3Assert(t, s.failure == nil && s.resumeSource == nil && len(svc.RunTasks()) > 0, "submit failed: %+v", s.failure)
	})
}

func TestBenchmarksFlowExclusivityCompletionAndSpeedHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	t.Run("selected_run_report_unsealed_guard_and_stop_reason", func(t *testing.T) {
		root := t.TempDir()
		run, cand := filepath.Join(root, "results", "new-run"), filepath.Join(root, "candidates", "zh-core-1", "candidate.toml")
		manifest := filepath.Join(run, "manifest.json")
		writeTestFile(t, manifest, []byte("{}\n"))
		f := &t3TaskBackend{
			p:     &inferyard.WorkspaceProgress{Workspace: root, NextAction: "prepare_candidate", Report: inferyard.ProgressReport{Status: "missing"}, Bundles: []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "run_complete", CandidatePath: &cand, Runs: []inferyard.ProgressRun{{Path: run, Sealed: true}}}, {Bundle: "zh-svg-pelican", Phase: "candidate_missing"}}},
			tasks: []core.RunTask{{TaskId: "new", State: "done", Bundle: ptr("zh-core"), RunPath: &run, Exit: &core.RunExit{ExitCode: 0, Completeness: ptr("complete")}}},
		}
		s := testState()
		s.task.stage = "bind"
		res := startChainResult{workspace: root, candidate: cand, localCandidates: []core.CandidateRun{{CandidatePath: cand, Bundle: "zh-core", Family: "llama-cpp"}}}
		runFlow := func(onReport func([]string, string)) *core.ApiError {
			return runBenchmarkFlow(context.Background(), benchmarkFlowRequest{backend: f, result: res, names: []string{"zh-core"}, bindings: &benchmarkBindings{}, announce: func(st string) { s.task.stage = st }, queued: func([]string) {}, report: onReport})
		}
		e := runFlow(func(paths []string, out string) { s.task.runs, s.task.report, s.task.stage = paths, out, "done" })
		t3Assert(t, e == nil && len(f.requests) == 1 && len(f.candReq.Candidates) == 1 && f.candReq.AllowSingleBundle, "flow = %+v", e)
		args, err := inferyard.SplitCommand(f.requests[0].Command)
		t3Assert(t, err == nil && args[0] == "report" && args[1] == "--runs" && args[2] == run && !strings.Contains(f.requests[0].Command, "pelican"), "cmd = %q", f.requests[0].Command)
		tt := t3UI(t, s.workflowView, 1120, 1000)
		requireTexts(t, tt, tr("common.action.view_report"))
		requireNoTexts(t, tt, s.task.report, tr("engine.badge.eligible"), "missing")
		t3Assert(t, os.Remove(manifest) == nil, "remove manifest")
		f.requests = nil
		e = runFlow(func([]string, string) { t.Fatal("unsealed report") })
		t3Assert(t, e != nil && e.Code == "run_incomplete" && len(f.requests) == 0, "unsealed = %+v", e)
		f.tasks = []core.RunTask{{TaskId: "inc", State: "done", Bundle: ptr("zh-core"), Exit: &core.RunExit{ExitCode: 3, CliStatus: ptr("stopped"), Completeness: ptr("incomplete"), StopReason: ptr("service_stop_unconfirmed"), Limitations: []string{"service_stop_unconfirmed"}}}}
		e = runFlow(func([]string, string) { t.Fatal("incomplete report") })
		t3Assert(t, e != nil && e.Code == "run_incomplete" && slices.Equal(e.Limitations, []string{"service_stop_unconfirmed"}) && e.Details["stop_reason"] == "service_stop_unconfirmed", "incomplete = %+v", e)
		_, extra, _, _ := resolveErrorBannerParts(e)
		t3Assert(t, slices.Contains(extra, tr("common.stop_reason")+": "+tr("reports.stop_reason.service_stop_unconfirmed")), "extra = %v", extra)
		diag := readyState("benchmarks").buildStudioFeedbackDiagnostics("", e, "")
		t3Assert(t, diag != nil && diag.ErrorCode == "run_incomplete" && slices.Equal(diag.Limitations, []string{"service_stop_unconfirmed"}) && diag.ErrorDetails["stop_reason"] == "service_stop_unconfirmed", "diag = %+v", diag)
	})
	t.Run("completion_unscorable_denominator_and_round_scope", func(t *testing.T) {
		s := testState()
		s.task.stage, s.task.runs = "done", []string{"/results/round-1"}
		s.history.StandaloneRuns = []core.RunSummary{{RunId: "round-1", Path: "/results/round-1", Bundle: ptr("zh-core"), Status: "complete", Score: &core.RunScore{Passed: 3, Valid: 4, Unscorable: 1}}}
		tt := t3UI(t, s.completionView, 1120, 1600)
		gapText := trf("dashboard.score.gap_unscorable", "count", 1)
		requireTexts(t, tt, trf("dashboard.completion.pass_rate_gap", "passed", 3, "valid", 4, "gap", gapText))
		for _, lbl := range tt.Texts() {
			t3Assert(t, !strings.Contains(lbl, "100.0%") && !strings.Contains(lbl, "3 / 3"), "bad score %q", lbl)
		}
		s.selected = "benchmarks"
		hist := t3UI(t, s.view, 1120, 1600)
		click(t, hist, tr("reports.tab.history"))
		requireTexts(t, hist, "3/4 · "+gapText)
		s2 := testState()
		s2.task.stage, s2.task.report, s2.task.runs = "done", "/reports/round-2", []string{"/results/round-2"}
		s2.progress.Report = inferyard.ProgressReport{Status: "present", Path: ptr("/reports/round-1"), Runs: []string{"round-1", "round-2"}}
		s2.history.StandaloneRuns = []core.RunSummary{{RunId: "round-1", Path: "/results/round-1", Bundle: ptr("zh-core"), Status: "complete"}, {RunId: "round-2", Path: "/results/round-2", Bundle: ptr("zh-svg-pelican"), Status: "complete"}}
		tt2 := t3UI(t, s2.completionView, 1120, 1600)
		requireTexts(t, tt2, "zh-svg-pelican", tr("common.action.view_report"))
		requireNoTexts(t, tt2, "zh-core")
	})
	t.Run("ext_conn_exclusivity_forwarding_and_instance_matching", func(t *testing.T) {
		probe := core.ExternalConnProbe{Status: core.ExclusivityExternal, DetectedAt: "2026-12-13T13:10:00Z", Port: 62009, SelfPID: 1001, Clients: []string{"python3 (PID 4242)"}, Connections: []core.ExternalConnDetail{{PID: 4242, Command: "python3", Address: "127.0.0.1:55555->127.0.0.1:62009"}}}
		s := testState()
		s.handleExtConnProbeResult("svc-1", "Qwen", "llama.cpp", "http://127.0.0.1:62009", 4096, nil, probe)
		click(t, t3UI(t, s.extConnCheckDialog, 1120, 1000), tr("services.ext_check.action.benchmark_anyway"))
		t3Assert(t, s.pendingExclusivity == core.ExclusivityExternal && s.pendingExclusivityEvidence != nil && s.pendingExclusivityEvidence.Source == "initial" && len(s.pendingExclusivityEvidence.Connections) == 1, "pending = %+v", s.pendingExclusivityEvidence)
		root := t.TempDir()
		run, cand := filepath.Join(root, "results", "reuse"), filepath.Join(root, "candidates", "zh-core-1", "candidate.toml")
		writeTestFile(t, filepath.Join(run, "manifest.json"), []byte("{}\n"))
		f := &t3TaskBackend{p: &inferyard.WorkspaceProgress{Workspace: root, NextAction: "prepare_candidate"}, tasks: []core.RunTask{{TaskId: "reuse-task", State: "done", Bundle: ptr("zh-core"), RunPath: &run, Exit: &core.RunExit{ExitCode: 0, Completeness: ptr("complete")}}}}
		e := runBenchmarkFlow(context.Background(), benchmarkFlowRequest{
			backend: f, result: startChainResult{workspace: root, candidate: cand, localCandidates: []core.CandidateRun{{CandidatePath: cand, Bundle: "zh-core", Family: "llama-cpp"}}},
			names: []string{"zh-core"}, bindings: &benchmarkBindings{initialExclusivity: s.pendingExclusivity, initialExclusivityEvidence: s.pendingExclusivityEvidence},
			announce: func(string) {}, queued: func([]string) {}, report: func([]string, string) {},
		})
		t3Assert(t, e == nil && f.candReq.InitialExclusivity == core.ExclusivityExternal && f.candReq.InitialExclusivityEvidence != nil && f.candReq.InitialExclusivityEvidence.DetectedAt == probe.DetectedAt, "forwarded = %+v", f.candReq)
		s.model, s.engine, s.pendingExclusivityPID = "Qwen", "llama.cpp", 5100
		sameSvc, otherSvc := core.EngineState{ServiceID: "svc-1", Endpoint: "http://127.0.0.1:62009", Port: 62009, Pid: 5100}, core.EngineState{ServiceID: "svc-2", Endpoint: "http://127.0.0.1:48861", Port: 48861, Pid: 5200}
		t3Assert(t, s.pendingExclusivityMatchesService(&sameSvc), "must match probed service")
		for _, bad := range []*core.EngineState{nil, &otherSvc, {ServiceID: "svc-1", Endpoint: "http://127.0.0.1:48861", Port: 48861, Pid: 5150}, {ServiceID: "svc-1", Endpoint: "http://127.0.0.1:62009", Port: 62009, Pid: 5150}} {
			t3Assert(t, !s.pendingExclusivityMatchesService(bad), "must not match %+v", bad)
		}
		s2 := testState()
		s2.model, s2.engine = "Qwen", "llama.cpp"
		s2.handleExtConnProbeResult("", "Qwen", "", "http://127.0.0.1:62009", 0, nil, probe)
		click(t, t3UI(t, s2.extConnCheckDialog, 1120, 1000), tr("services.ext_check.action.benchmark_anyway"))
		t3Assert(t, !s2.pendingExclusivityMatchesService(nil) && !s2.pendingExclusivityMatchesService(&otherSvc), "discovered service leaked exclusivity")
	})
	t.Run("agent_bench_stages_tiers_drivers_result_and_cancel", func(t *testing.T) {
		for _, tc := range []struct {
			state, stage string
			want         int
		}{{"failed", "preparing", 1}, {"failed", "starting_service", 2}, {"failed", "calibrating", 3}, {"failed", "running", 4}, {"failed", "verifying", 5}, {"failed", "failed", 0}, {"cancelled", "preparing", 1}} {
			got := agentBenchFromTask(core.RunTask{TaskId: "ab-" + tc.stage, Kind: "agent_bench", State: tc.state, AgentBench: &core.AgentBenchTask{Model: "Qwen4-35B.gguf", Engine: "llama.cpp", AgentID: "dima", Context: 204800, Stage: tc.stage}})
			t3Assert(t, got.stoppedPhase == tc.want, "%s/%s phase=%d want %d", tc.state, tc.stage, got.stoppedPhase, tc.want)
		}
		sf := setupFeedbackFixture(t, "benchmarks")
		sf.ready.CLI.Status = "ok"
		failedPrep := core.RunTask{TaskId: "ab-prep-fail", Kind: "agent_bench", State: "failed", FinishedAt: ptr("2026-12-19T13:52:00Z"), AgentBench: &core.AgentBenchTask{Model: "Qwen4-35B.gguf", Engine: "llama.cpp", AgentID: "dima", Context: 204800, Stage: "preparing"}, Error: &core.ApiError{Code: "agent_driver_unavailable", Message: tr("core.agent_bench.err.driver_unavailable")}}
		sf.tasks = []core.RunTask{failedPrep}
		w := sf.ensureAgentBenchWorkspace()
		w.selected, w.typeTab, w.typeTabSeen, w.current, sf.benchFlowOpen = true, 1, 1, agentBenchFromTask(failedPrep), true
		ttFail := t3Render(t, sf.view, 1120, 820)
		t3Assert(t, hasTextContaining(ttFail, "1 / 5") && !hasTextContaining(ttFail, "4 / 5"), "step badge = %v", ttFail.Texts())

		model := t3LlamaModel(262144)
		mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Kind: "local_installation", Backend: "metal", Path: "/engines/mlx-lm/installation.json"}
		s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng, mlxEng}, []core.ModelAsset{model})
		s.engine, s.model, s.benchFlowOpen, s.task.stage = t3LlamaEng.Name, model.Name, true, "prepare_candidate"
		s.agentBench = &agentBenchWorkspace{
			context:       inferyard.DefaultAgentInteractionTier,
			agentID:       "dima",
			driversLoaded: true,
			driversNodeID: core.LocalNodeID,
			drivers: []inferyard.AgentDriverInfo{
				{ID: "dima", DisplayName: "dima", Available: true, Version: "0.4.2"},
				{ID: "codex", DisplayName: "codex", Available: true, Version: "0.9.1"},
			},
		}
		t3Assert(t, s.engineSupportsAgentBench(t3LlamaEng.Name) && s.engineSupportsAgentBench(mlxEng.Name), "both llama.cpp and mlx-lm must support Agent Interaction")
		s.progress = &inferyard.WorkspaceProgress{NextAction: "prepare_candidate", Bundles: []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "bound_missing"}, {Bundle: "zh-svg-pelican", Phase: "bound_missing"}}}
		tt := t3Render(t, s.dashboardView, 1120, 960)
		overlayClickSettle(t, tt, "zh-svg-pelican")
		t3Assert(t, s.selectedBundles["zh-core"] && s.selectedBundles["zh-svg-pelican"], "bundles = %+v", s.selectedBundles)
		overlayClickSettle(t, tt, "zh-core")
		overlayClickSettle(t, tt, "zh-svg-pelican")
		t3Assert(t, len(s.checkedBundles()) == 0 && requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start")).Disabled, "start should be disabled")
		requireTexts(t, tt, tr("dashboard.candidate.select_bundle_required"))
		overlayClickSettle(t, tt, tr("common.agent_interaction"))
		requireTexts(t, tt, tr("agent_bench.select.agent_driver"))
		requireNoTexts(t, tt, tr("dashboard.candidate.reasoning_mode_switch"))
		overlayClickSettle(t, tt, tr("agent_bench.agent.codex"))
		t3Assert(t, s.agentBench.agentID == "codex", "agentID = %q", s.agentBench.agentID)
		overlayClickSettle(t, tt, tr("agent_bench.agent.dima"))
		t3Assert(t, s.agentBench.agentID == "dima", "agentID = %q", s.agentBench.agentID)
		for _, tc := range []struct {
			lbl       string
			want      int
			wantRange string
		}{
			{"128K", inferyard.AgentInteractionTier128K, "96K→122K"},
			{"256K", inferyard.AgentInteractionTier256K, "192K→244K"},
			{tr("agent_bench.select.tier_200k_default"), inferyard.AgentInteractionTier200K, "128K→192K"},
		} {
			overlayClickSettle(t, tt, tc.lbl)
			t3Assert(t, s.agentBench.context == tc.want, "tier %s -> %d", tc.lbl, s.agentBench.context)
			requireTexts(t, tt, trf("agent_bench.select.spec_summary", "range", tc.wantRange))
		}

		// Quiet UX when only missing engine/model selection: start button disabled, no warning notice banner.
		savedModel := s.model
		s.model = ""
		t3Notify(s, tt)
		t3Assert(t, requireRole(t, tt, ui.RoleButton, tr("agent_bench.action.start")).Disabled, "start should be disabled without model")
		requireNoTexts(t, tt, tr("agent_bench.block.no_model"))
		s.model = savedModel
		t3Notify(s, tt)

		res := &agentbench.Result{
			Kind:             inferyard.AgentInteractionResultKind,
			ReadState:        agentbench.ReadStateReadable,
			RunID:            "ab-done-1",
			Sealed:           true,
			Suite:            inferyard.AgentInteractionSuiteID,
			Engine:           &agentbench.EngineInfo{Adapter: "llama-cpp", Release: "unknown"},
			Agent:            &agentbench.AgentInfo{ID: "dima", Version: "0.4.2"},
			Scenario:         &agentbench.ScenarioInfo{ID: inferyard.AgentInteractionDefaultScenario, ContextTier: 204800},
			Metrics: &agentbench.CommunityAgentMetrics{
				AgentID:                "dima",
				AgentVersion:           "0.4.2",
				ScenarioID:             inferyard.AgentInteractionDefaultScenario,
				ContextTier:            204800,
				ProtocolMode:           proxy.ProtocolModeNativeChat,
				CompletionStatus:       agentbench.CompletionStatusCompleted,
				PrimaryTurns:           6,
				ColdPrefillTPS:         ptr(3120.5),
				ColdTTFTS:              ptr(41.2),
				WarmTTFTP50MS:          ptr(185.0),
				CacheHitRate:           ptr(0.912),
				DecodeTPSMedian:        ptr(44.8),
				ValidToolCallRate:      ptr(1.0),
				ActualContextMinTokens: ptr(int64(131072)),
				ActualContextMaxTokens: ptr(int64(200704)),
				AgentPrefixStability:   ptr(0.945),
				WallTimeS:              ptr(124.5),
				ModelTimeS:             ptr(110.2),
				AgentOverheadS:         ptr(14.3),
				DecodeCurve: []agentbench.DecodeCurvePoint{
					{Bucket: "128k-160k", MinTokens: 131072, MaxTokens: 163840, Turns: 3, DecodeTPSMedian: ptr(46.2), WarmTTFTMedianMS: ptr(170.0)},
					{Bucket: "160k-200k", MinTokens: 163840, MaxTokens: 204800, Turns: 3, DecodeTPSMedian: ptr(42.5), WarmTTFTMedianMS: ptr(205.0)},
				},
			},
			Verification: &agentbench.VerificationResult{
				Passed:      true,
				PassedCount: 3,
				TotalCount:  3,
				Assertions: []agentbench.AssertionResult{
					{ID: "bug01_limits_fixed", Passed: true, Message: "config/limits.json sets max_retries=3 and retry_backoff_ms=250"},
					{ID: "go-test-pass", Passed: true, Message: "all tests passed"},
				},
			},
			Resources: &agentbench.ResourceSummary{PeakRSSBytes: ptr(int64(24 << 30))},
		}
		turns := []proxy.TurnRecord{
			{TurnIndex: 1, Role: proxy.TurnRolePrimary, PromptTokens: ptr(int64(142000)), CachedTokens: ptr(int64(128000)), TTFTMS: ptr(173900.0), ClientDecodeTPS: ptr(44.8), ToolCallsCount: 2, ToolCallsValidJSON: 2},
			{TurnIndex: 2, Role: proxy.TurnRoleAuxiliary, PromptTokens: ptr(int64(139270)), CachedTokens: ptr(int64(130000)), TTFTMS: ptr(1090.0), ClientDecodeTPS: ptr(45.1)},
			{TurnIndex: 3, Role: proxy.TurnRoleCompaction, PromptTokens: ptr(int64(98000)), CachedTokens: ptr(int64(80000)), TTFTMS: ptr(870.0), ClientDecodeTPS: ptr(46.0)},
		}

		// Loading a result whose Engine.Release is "unknown" must never overwrite a known engine label.
		seedTask := &agentTask{
			id: "ab-done-1", model: model.Name, engine: t3LlamaEng.Name, selectionEngine: "llama-cpp",
			agentID: "dima", agentVersion: "0.4.2", context: inferyard.AgentInteractionTier200K, stage: agentDone,
		}
		s.loadAgentBenchTaskAsync(seedTask, func() (agentRes, []proxy.TurnRecord, *bmErr) {
			return *res, turns, nil
		})
		t3Assert(t, s.agentBench.opened != nil && s.agentBench.opened.engine == t3LlamaEng.Name, "opened engine = %q", s.agentBench.opened.engine)

		ttRes := t3Render(t, s.agentBenchResultView, 1120, 1200)
		requireTexts(t, ttRes, tr("agent_bench.kpi.cold_prefill"), "3120.5", "44.8", "3 / 3", "128K-160K", trf("agent_bench.kpi.primary_turns_sub", "count", 6))
		requireRole(t, ttRes, ui.RoleTable, tr("agent_bench.curve.table_label"))
		overlayClickSettle(t, ttRes, trf("agent_bench.turns.fold", "count", 3))
		requireRole(t, ttRes, ui.RoleTable, tr("agent_bench.turns.table_label"))
		requireTexts(t, ttRes, tr("agent_bench.turns.role.primary"), tr("agent_bench.turns.role.auxiliary"), tr("agent_bench.turns.role.compaction"), "142,000", "139,270", "173.9 s", "1.09 s", "870 ms")
		overlayClickSettle(t, ttRes, trf("agent_bench.assertions.fold", "passed", 3, "total", 3))
		requireRole(t, ttRes, ui.RoleTable, tr("agent_bench.assertions.table_label"))
		requireTexts(t, ttRes, tr("agent_bench.assertion.bug01_limits_fixed"), "go-test-pass")

		// History table column order, metrics summary, and labeled View Results button.
		s.agentBench.history = []*agentTask{s.agentBench.opened}
		ttHist := t3Render(t, s.agentBenchHistoryView, 1120, 600)
		requireTexts(t, ttHist, tr("agent_bench.history.col_metrics"), "3/3 · 44.8 tok/s", tr("agent_bench.action.view_result"))

		// Recent task subtitle must not duplicate agent driver name and must normalize "unknown" engine.
		recentTk := core.RunTask{
			TaskId: "ab-recent-1", Kind: "agent_bench", State: "done", FinishedAt: ptr("2026-12-25T02:00:00Z"),
			AgentBench: &core.AgentBenchTask{DisplayModel: model.Name, Engine: "llama-cpp", DisplayEngine: "unknown", AgentID: "dima", Context: inferyard.AgentInteractionTier200K, Stage: "done"},
		}
		_, recentSub := s.benchmarkTaskSubtitleLive(recentTk)
		t3Assert(t, strings.Contains(recentSub, "llama.cpp") && !strings.Contains(recentSub, "unknown") && !strings.Contains(recentSub, tr("agent_bench.agent.dima")), "recentSub = %q", recentSub)

		s2 := readyState("benchmarks")
		live := core.RunTask{TaskId: "run-live-1", State: "running", Bundle: ptr("zh-core")}
		s2.detailID, s2.task.stage, s2.tasks, s2.detail = live.TaskId, "run", []core.RunTask{live}, &core.RunTaskDetail{Task: live}
		ttDet := t3Render(t, s2.detailView, 1120, 800)
		overlayClickSettle(t, ttDet, tr("common.confirm.cancel_run.label"))
		requireTexts(t, ttDet, tr("common.confirm.cancel_run.round_prompt"))
		t3ClickCheck(t, ttDet, tr("common.confirm.dismiss"), func() bool { return s2.pendingDestructive == (destructiveRequest{}) && s2.detailID == live.TaskId })
		overlayClickSettle(t, ttDet, tr("common.confirm.cancel_run.label"))
		t3ClickCheck(t, ttDet, tr("common.confirm.cancel_run.confirm"), func() bool { return s2.detailID == "" && s2.task.stage == "prepare_candidate" && s2.benchFlowOpen })
	})
}

func TestSweepsLauncherAxesAndSmokeHeadless(t *testing.T) {
	model := t3LlamaModel(32768)
	mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Kind: "local_installation", Backend: "metal", Path: "/engines/mlx-lm/installation.json"}
	mlxModel := core.ModelAsset{Name: "Qwen3-8B-MLX", Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(131072)), Path: "/models/Qwen3-8B-MLX"}
	t3Assert(t, !isNumericSweepAxis(core.RunParamMLXKVBits), "mlx_kv_bits must not be numeric")
	for _, f := range []core.RunParamField{core.RunParamBatchSize, core.RunParamUBatchSize, core.RunParamSpecDraftMax, core.RunParamMLXKVGroupSize, core.RunParamMLXQuantizedKVStart, core.RunParamMLXPrefillStepSize, core.RunParamMLXMaxKVSize} {
		t3Assert(t, isNumericSweepAxis(f) && sweepCustomPlaceholder(f) != "", "numeric axis %s", f)
	}
	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			sMLX := t3SweepState(mlxEng, mlxModel)
			lm := sMLX.sweepState()
			lm.values = map[core.RunParamField]map[string]bool{core.SweepAxisContextSize: {"65536": true}, core.RunParamMLXKVBits: {"off": true, "8": true}, core.RunParamMLXKVGroupSize: {"64": true}, core.RunParamMLXMaxKVSize: {"4096": true}}
			ttMLX := t3Render(t, func() { _ = sMLX.sweepSelection() }, 1280, 1800)
			overlayClickSettle(t, ttMLX, tr("sweep.autotune.toggle.manual"))
			requireTexts(t, ttMLX, tr("sweep.axis.mlx_kv_bits"), tr("sweep.axis.mlx_kv_group_size"), tr("sweep.axis.mlx_quantized_kv_start"), tr("sweep.axis.mlx_prefill_step_size"), tr("sweep.axis.mlx_max_kv_size"), tr("sweep.value.off")+" (FP16)", "8-bit", "4-bit", tr("sweep.exclude.mlx_kv_requires_bits"), tr("sweep.exclude.mlx_kv_max_conflict"))
			lm.values, lm.planKey = map[core.RunParamField]map[string]bool{core.SweepAxisContextSize: {"65536": true}}, ""
			t3Notify(sMLX, ttMLX)
			requireTexts(t, ttMLX, tr("sweep.exclude.mlx_context_limit"))
			t3Assert(t, sweepValueSummaryFor(core.RunParamMLXKVBits, "off") == tr("sweep.value.off")+" (FP16)" && sweepValueSummaryFor(core.RunParamMLXKVBits, "8") == "8-bit", "mlx summary")

			s := t3SweepState(t3LlamaEng, model)
			s.progress = &inferyard.WorkspaceProgress{}
			l := s.sweepState()
			l.values = map[core.RunParamField]map[string]bool{core.RunParamBatchSize: {"512": true}, core.RunParamUBatchSize: {"1024": true}, core.RunParamSpecDraftMax: {"4": true}}
			tt := t3Render(t, s.candidateFields, 1280, 2200)
			overlayClickSettle(t, tt, tr("sweep.autotune.toggle.manual"))
			requireTexts(t, tt, tr("sweep.axis.batch_size"), tr("sweep.axis.ubatch_size"), tr("sweep.axis.spec_draft_n_max"), tr("sweep.exclude.ubatch_exceeds_batch"), tr("sweep.smoke.label"))
			requireNoTexts(t, tt, tr("sweep.smoke.min_pass_rate"))

			// Reset to valid runnable plan before exercising chips, mode switch, and smoke gating.
			l.values, l.planKey = map[core.RunParamField]map[string]bool{core.RunParamFlashAttn: {"on": true}}, ""
			t3Notify(s, tt)
			if loc == l10n.LanguageZhHans {
				overlayClickSettle(t, tt, "q8_0")
				t3Type(t, tt, sweepAxisLabelFor(core.RunParamBatchSize)+" · "+trf("sweep.axis.custom_placeholder", "example", sweepCustomPlaceholder(core.RunParamBatchSize)), "256, 768")
				t3Assert(t, l.values[core.RunParamKVCacheType]["q8_0"] && l.customValues[core.RunParamBatchSize] == "256, 768", "axis chip/custom input")
				requireTexts(t, tt, tr("sweep.section.preview"))
				overlayClickSettle(t, tt, tr("sweep.mode.combo"))
				t3Assert(t, l.mode == sweepModeCombo, "mode = %q", l.mode)
				requireTexts(t, tt, tr("sweep.combo.engines"), tr("sweep.combo.models"))
				overlayClickSettle(t, tt, tr("sweep.mode.params"))
				t3Assert(t, l.mode == sweepModeParams && l.values[core.RunParamKVCacheType]["q8_0"] && l.customValues[core.RunParamBatchSize] == "256, 768", "axes lost")
				l.values, l.customValues, l.planKey = map[core.RunParamField]map[string]bool{core.RunParamFlashAttn: {"on": true}}, map[core.RunParamField]string{}, ""
			}
			l.smokeEnabled = true
			t3Notify(s, tt)
			requireTexts(t, tt, tr("sweep.smoke.min_pass_rate"))
			en, rate, ok := s.sweepSmokeStartConfig()
			t3Assert(t, en && ok && rate == core.SweepDefaultSmokeMinPassRate, "default smoke = (%v,%v,%v)", en, rate, ok)
			l.smokeMinPassRate = "120"
			t3Assert(t, s.sweepStartBlockReason() == tr("sweep.block.smoke_min_pass_rate"), "params block = %q", s.sweepStartBlockReason())
			l.mode = sweepModeCombo
			l.combo.init()
			l.combo.engines[t3LlamaEng.Name], l.combo.models[model.Name] = true, true
			s.refreshSweepComboPlan()
			t3Assert(t, s.sweepComboBlockReason() == tr("sweep.block.smoke_min_pass_rate"), "combo block = %q", s.sweepComboBlockReason())
			l.smokeMinPassRate = "80"
			en, rate, ok = s.sweepSmokeStartConfig()
			t3Assert(t, en && ok && rate == 0.8, "custom smoke = (%v,%v,%v)", en, rate, ok)
			requireTexts(t, t3Render(t, func() { _ = s.sweepModeSwitch() }, 1280, 1600), tr("sweep.smoke.label"), tr("sweep.smoke.min_pass_rate"))
		})
	}
}

func TestSweepsResultTuningSmokeAndActionsHeadless(t *testing.T) {
	tuningRec := t3SweepRecord("sweep-tuning-ui", []core.SweepItem{
		t3SweepDoneItem(0, "f16", 100, 42.0, 8.0, func(it *core.SweepItem) { it.PairedFlips = &tuning.PairedFlips{ComparedCases: 120} }),
		t3SweepDoneItem(1, "q8_0", 101, 56.0, 6.5, func(it *core.SweepItem) {
			it.Lossy, it.LossyReasons, it.NoiseStatus, it.NoiseReasons = true, []string{"kv_cache_quantized:k=q8_0"}, tuning.NoiseNoisy, []string{"swap_activity"}
			it.PairedFlips = &tuning.PairedFlips{ComparedCases: 120, NewPass: 2, NewFail: 1, NetDelta: 1}
		}),
		t3SweepDoneItem(2, "q4_0", 112, 70.0, 5.5, func(it *core.SweepItem) {
			it.ParamMismatchCount, it.NoiseStatus, it.NoiseReasons = 1, tuning.NoisePaused, []string{"port_interference"}
		}),
	}, nil)
	tieRec := t3SweepRecord("sweep-lossy-noise", []core.SweepItem{
		t3SweepDoneItem(0, "q8_0", 100, 40.0, 6.0, func(it *core.SweepItem) { it.Lossy, it.LossyReasons = true, []string{"kv_cache_quantized:k=q8_0"} }),
		t3SweepDoneItem(1, "q4_0", 100, 40.6, 7.0, func(it *core.SweepItem) { it.Lossy, it.LossyReasons = true, []string{"kv_cache_quantized:k=q4_0"} }),
	}, nil)
	smokeRec := t3SweepRecord("sweep-smoke-ui", []core.SweepItem{
		t3SweepDoneItem(0, "f16", 104, 48.0, 7.5, func(it *core.SweepItem) {
			it.SmokeTaskID, it.SmokeRunID, it.SmokeRunPath, it.SmokeReportPath, it.SmokePassed = "smoke-task-0", "smoke-run-0", "/ws/results/smoke-0", "/ws/reports/rep-smoke-0", true
			it.SmokeMetrics = &core.ReportCompareMetrics{Passed: ptr(int64(21)), Valid: ptr(int64(24)), QualityComplete: ptr(true)}
		}),
		{SweepPlanItem: core.SweepPlanItem{Index: 1, Status: core.SweepItemSmokeBlocked, Values: map[core.RunParamField]string{core.RunParamKVCacheType: "q4_0"}, Request: t3LlamaBaseReq}, Round: 2, SmokeTaskID: "smoke-task-1", SmokeRunID: "smoke-run-1", SmokeRunPath: "/ws/results/smoke-1", SmokeReportPath: "/ws/reports/rep-smoke-1", SmokeReason: core.SweepSmokeReasonBelowThreshold, SmokeMetrics: &core.ReportCompareMetrics{Passed: ptr(int64(12)), Valid: ptr(int64(24)), QualityComplete: ptr(true)}},
	}, nil)
	smokeRec.State, smokeRec.SmokeEnabled, smokeRec.SmokeMinPassRate = core.SweepStateRunning, true, core.SweepDefaultSmokeMinPassRate

	d, f, ex, sk, ac := sweepProgressCounts(smokeRec)
	t3Assert(t, d == 1 && f == 0 && ex == 0 && sk == 1 && ac == 0, "progress = (%d,%d,%d,%d,%d)", d, f, ex, sk, ac)
	d2, f2, bl, ex2, sk2, ac2 := sweepDetailedCounts(smokeRec)
	t3Assert(t, d2 == 1 && f2 == 0 && bl == 1 && ex2 == 0 && sk2 == 0 && ac2 == 0, "detailed = (%d,%d,%d,%d,%d,%d)", d2, f2, bl, ex2, sk2, ac2)

	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run("tuning_tie_and_smoke_"+loc, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(loc))
			s := readyState("benchmarks")
			s.sweeps = []core.SweepRecord{tuningRec, tieRec, smokeRec}
			s.openSweep(tuningRec.ID)
			tt := t3Render(t, s.sweepResultView, 1280, 1400)
			requireTexts(t, tt, tr("sweep.recommend.reason.lossless_preferred"), tr("sweep.result.lossy"), tr("sweep.result.noise_noisy"), tr("sweep.result.param_mismatch"), tr("sweep.result.noise_paused"), tr("sweep.result.unranked"), "+2 / -1")
			requireNoTexts(t, tt, "+0 / -0")
			overlayClickSettle(t, tt, trf("sweep.action.expand_row", "index", 2))
			requireTexts(t, tt, tr("sweep.result.paired_flips"), "+2 / -1")
			s.openSweep(tieRec.ID)
			t3Notify(s, tt)
			requireTexts(t, tt, tr("sweep.recommend.title"), tr("sweep.result.lossy"), tr("sweep.recommend.reason.tie_within_noise"))
			s.openSweep(smokeRec.ID)
			t3Notify(s, tt)
			wantBlocked := trf("sweep.smoke.reason.below_threshold", "passed", 12, "valid", 24, "rate", "50.0", "threshold", "75")
			wantPassed := trf("sweep.smoke.reason.passed", "passed", 21, "valid", 24, "rate", "87.5", "threshold", "75")
			requireTexts(t, tt, trf("sweep.smoke.summary_badge", "threshold", "75"), trf("sweep.kpi.breakdown_blocked", "failed", 0, "blocked", 1, "excluded", 0), trf("sweep.result.progress", "finished", 2, "total", 2, "remaining", 0), tr("sweep.item.status.smoke_blocked"), wantBlocked)
			overlayClickSettle(t, tt, trf("sweep.action.expand_row", "index", 2))
			requireTexts(t, tt, tr("sweep.action.view_smoke_report"), wantBlocked)
			overlayClickSettle(t, tt, trf("sweep.action.expand_row", "index", 1))
			requireTexts(t, tt, tr("sweep.action.view_smoke_report"), wantPassed)
			lk := s.buildSweepRunLookup()
			t3Assert(t, lk.sweepIDForTask(core.RunTask{TaskId: "smoke-task-1"}) == smokeRec.ID && lk.sweepIDForRun(core.RunSummary{Path: "/ws/results/smoke-1", RunId: "smoke-run-1"}) == smokeRec.ID && lk.sweepIDForReport(core.ReportSummary{Path: "/ws/reports/rep-smoke-1", ReportId: "rep-smoke-1"}) == smokeRec.ID, "lookup missed smoke ids")
		})
	}

	t.Run("continue_confirm_cancel_and_run_with_config", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		model := t3LlamaModel(32768)
		svc, wsRoot := newTestService(t, core.UserSettings{})
		rec := t3SweepRecord("sw-int-1", []core.SweepItem{
			t3SweepDoneItem(0, "q8_0", 110, 52.0, 6.2),
			{SweepPlanItem: core.SweepPlanItem{Index: 1, Status: core.SweepItemPending, Values: map[core.RunParamField]string{core.RunParamKVCacheType: "f16"}, Request: t3LlamaBaseReq}},
		}, &core.SweepRecommendation{Index: ptr(0), Reason: core.SweepReasonOnlyQualified})
		rec.State = core.SweepStateInterrupted
		raw, err := json.Marshal(rec)
		t3Assert(t, err == nil, "marshal: %v", err)
		writeTestFile(t, filepath.Join(wsRoot, "sweeps", rec.ID, "sweep.json"), raw)

		s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{model})
		s.ctx, s.service, s.sweeps = t.Context(), svc, []core.SweepRecord{rec}
		s.openSweep(rec.ID)
		tt := t3Render(t, s.view, 1280, 1100)
		requireRole(t, tt, ui.RoleButton, tr("sweep.action.continue"))
		r := s.sweepResultUI()
		showConfirm := func() {
			r.continueConfirmID, r.continueConfirmServices = rec.ID, []string{"Qwen3-8B · llama.cpp"}
			t3Notify(s, tt)
		}
		setState := func(st string) { rec.State = st; s.upsertSweepRecord(rec); t3Notify(s, tt) }
		showConfirm()
		requireTexts(t, tt, trf("sweep.confirm.services", "services", "Qwen3-8B · llama.cpp"), tr("sweep.confirm.stop_and_continue"))
		overlayClickSettle(t, tt, tr("common.cancel"))
		t3Assert(t, r.continueConfirmID == "" && len(r.continueConfirmServices) == 0, "cancel confirm failed")
		drain := withWindowUpdates(s, 8)
		showConfirm()
		click(t, tt, tr("sweep.confirm.stop_and_continue"))
		drain(t, 2)
		settleFrames(tt)
		t3Assert(t, r.continueConfirmID == "" && len(r.continueConfirmServices) == 0, "stop & continue left confirm")
		s.updateWindow, s.failure = nil, nil
		cancelled := false
		r.continuingID, r.continueCancel = rec.ID, func() { cancelled = true }
		setState(core.SweepStateRunning)
		overlayClickSettle(t, tt, tr("sweep.action.cancel"))
		t3Assert(t, cancelled && r.cancellingID == "" && s.failure == nil, "cancel sweep failed")
		r.continuingID, r.continueCancel = "", nil
		setState(core.SweepStateCompleted)
		overlayClickSettle(t, tt, tr("common.action.run_with_config"))
		t3Assert(t, s.selected == "services" && s.serviceParams.open && s.serviceParams.model == model.Name && s.serviceParams.engine == t3LlamaEng.Name, "run with config failed")
	})
}

func TestSweepTableRowKeyboardFocusVisible(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	model := t3LlamaModel(32768)
	rec := t3SweepRecord("sw-focus-1", []core.SweepItem{
		t3SweepDoneItem(0, "q8_0", 110, 52.0, 6.2),
		t3SweepDoneItem(1, "f16", 108, 48.0, 7.1),
	}, &core.SweepRecommendation{Index: ptr(0), Reason: core.SweepReasonOnlyQualified})
	s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{model})
	s.sweeps = []core.SweepRecord{rec}
	s.openSweep(rec.ID)
	tt := t3Render(t, s.view, 1280, 1800)
	_ = requireRole(t, tt, ui.RoleRow, "#1")
	tt.Click("#1")
	settleFrames(tt)
	before := tt.Image()
	for range 20 {
		tt.Key(0, ui.KeyTab)
		settleFrames(tt)
		if tt.Focused("#2") {
			break
		}
	}
	t3Assert(t, tt.Focused("#2"), "Tab did not reach sweep row #2")
	b2 := requireRole(t, tt, ui.RoleRow, "#2").Bounds
	after := tt.Image()
	diff := 0
	for y := max(0, int(b2.Y)); y < min(after.Bounds().Max.Y, int(b2.Y+b2.H)); y++ {
		for x := max(0, int(b2.X)); x < min(after.Bounds().Max.X, int(b2.X+b2.W)); x++ {
			if before.At(x, y) != after.At(x, y) {
				diff++
			}
		}
	}
	t3Assert(t, diff > 0, "keyboard Tab focus on sweep row #2 rendered 0 changed pixels (bounds=%+v, img=%+v)", b2, after.Bounds())
}
