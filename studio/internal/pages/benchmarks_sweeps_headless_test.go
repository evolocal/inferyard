package pages

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	iyruntime "inferyard/internal/runtime"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func benchTypeIntoField(t *testing.T, tt *ui.Tester, label, text string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("missing text field %q", label)
	}
	tt.ClickAt(info.Bounds.Center())
	tt.Frame()
	tt.Type(text)
	settleFrames(tt)
}

func writeResumableBatchRun(t *testing.T, wsRoot string) string {
	t.Helper()
	batchDir := filepath.Join(wsRoot, "results", "batch-1")
	runDir := filepath.Join(batchDir, "runs", "run-res-1")
	writeTestFile(t, filepath.Join(batchDir, "batch.json"), []byte(`{"batch_id":"batch-1"}`))
	inputs := `{"schema_version":3,"evidence_layout_version":2,"run_id":"run-res-1","documents":{"run":{"payload":{"kind":"trial","trial_id":"t1","relation":"initial"}},"plan":{"payload":{"trials":[{"trial_id":"t1"}]}},"bundle":{"payload":{"bundle_id":"zh-core","cases":[{"case_id":"c1","category":"reasoning"},{"case_id":"c2","category":"reasoning"}]}},"selection":{"payload":{"case_ids":["c1","c2"]}},"config":{"payload":{"model":{"display_name":"Qwen3-8B"},"engine":{"adapter":"llama.cpp","family":"llama-cpp"}}}}}`
	writeTestFile(t, filepath.Join(runDir, "inputs.json"), []byte(inputs))
	writeTestFile(t, filepath.Join(runDir, "events.jsonl"), []byte(""))
	return runDir
}

func TestBenchmarksCaseDetailModalHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := readyState("benchmarks")
	s.detailID = "task-cases"
	s.detail = &core.RunTaskDetail{
		Task: core.RunTask{TaskId: "task-cases", State: "done", Bundle: ptr("zh-core")},
		Progress: &core.RunProgress{
			Done: 3, Total: ptr(int64(3)),
			Cases: []core.CaseProgress{
				{CaseId: "case-1", State: "done", QualityState: ptr("pass"), Prompt: ptr("Prompt text 1"), Response: ptr("Model answer 1")},
				{CaseId: "case-2", State: "done", QualityState: ptr("fail"), Prompt: ptr("Prompt text 2"), Response: ptr("Model answer 2"), ReferenceAnswer: ptr("Expected answer 2")},
				{CaseId: "case-3", State: "done", QualityState: ptr("pass"), Prompt: ptr("Prompt text 3"), Response: ptr("Model answer 3")},
			},
		},
	}

	tt := renderThemed(func() { s.detailView(); s.flushToasts(); studioToasts() }, 1120, 800)
	defer tt.Close()
	settleFrames(tt)

	// Open case-2 modal from cases table -> verify Prompt, Response, Expected panes.
	overlayClickSettle(t, tt, "case-2")
	if s.detailCaseID != "case-2" {
		t.Fatalf("detailCaseID = %q, want case-2", s.detailCaseID)
	}
	requireTexts(t, tt,
		l10n.TR("detail.case_drawer.prompt_title"), l10n.TR("detail.case_drawer.response_title"),
		l10n.TR("detail.case_drawer.expected_title"), "Prompt text 2", "Model answer 2", "Expected answer 2", "2 / 3",
	)

	// Prev / Next case buttons.
	overlayClickSettle(t, tt, l10n.TR("detail.case_drawer.prev_case"))
	if s.detailCaseID != "case-1" {
		t.Fatalf("Prev button gave %q, want case-1", s.detailCaseID)
	}
	requireTexts(t, tt, "Prompt text 1", "1 / 3")

	overlayClickSettle(t, tt, l10n.TR("detail.case_drawer.next_case"))
	if s.detailCaseID != "case-2" {
		t.Fatalf("Next button gave %q, want case-2", s.detailCaseID)
	}

	// Alt+Right / Alt+Left keyboard navigation.
	tt.Key(ui.Alt, ui.KeyRight)
	settleFrames(tt)
	if s.detailCaseID != "case-3" {
		t.Fatalf("Alt+Right gave %q, want case-3", s.detailCaseID)
	}
	tt.Key(ui.Alt, ui.KeyLeft)
	settleFrames(tt)
	if s.detailCaseID != "case-2" {
		t.Fatalf("Alt+Left gave %q, want case-2", s.detailCaseID)
	}

	// Copy prompt button writes clipboard and shows toast; Esc closes case modal.
	click(t, tt, l10n.TR("detail.case_drawer.copy_prompt"))
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	settleFrames(tt)
	if got := tt.Clipboard(); got != "Prompt text 2" {
		t.Fatalf("clipboard = %q, want Prompt text 2", got)
	}
	requireTexts(t, tt, l10n.TR("detail.case_drawer.copied"))

	tt.Key(0, ui.KeyEscape)
	settleFrames(tt)
	if s.detailCaseID != "" {
		t.Fatalf("expected Esc to close modal, detailCaseID=%q", s.detailCaseID)
	}
	requireNoRole(t, tt, ui.RoleDialog, l10n.TR("detail.case_drawer.title"))
}

func TestBenchmarksHistoryTabAndDetailDrawerHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	eng := core.EngineAsset{Name: "llama.cpp", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	model := core.ModelAsset{Name: "Qwen3-8B", Format: "gguf", Available: true, Path: "/models/qwen3.gguf"}
	s := newRegistryState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{model})
	s.progress = &inferyard.WorkspaceProgress{
		NextAction: "prepare_candidate",
		Bundles:    []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "run_complete"}, {Bundle: "zh-svg-pelican", Phase: "bound_missing"}},
	}
	s.reports = []core.ReportSummary{{ReportId: "rep-alpha", RunIds: []string{"run-alpha"}, RunPaths: []*string{ptr("/ws/results/run-alpha")}}}
	s.history.StandaloneRuns = []core.RunSummary{
		{RunId: "run-alpha", Path: "/ws/results/run-alpha", ModelName: ptr("Qwen3-8B"), Engine: ptr("llama.cpp"), Bundle: ptr("zh-core"), Status: "complete", Sealed: true},
		{RunId: "run-beta", Path: "/ws/results/run-beta", ModelName: ptr("Llama-3-8B"), Engine: ptr("llama.cpp"), Bundle: ptr("zh-svg-pelican"), Status: "partial", BatchId: ptr("batch-1"), Resumable: true},
		{RunId: "run-gamma", Path: "/ws/results/run-gamma", ModelName: ptr("Gemma-2-9B"), Engine: ptr("llama.cpp"), Bundle: ptr("zh-core"), Status: "failed"},
	}

	tt := renderThemed(s.view, 1180, 900)
	defer tt.Close()
	settleFrames(tt)

	// Switch to History tab, search, clear filter, and exercise all status segments.
	overlayClickSettle(t, tt, l10n.TR("reports.tab.history"))
	if s.benchmarksTab != benchmarksTabHistory {
		t.Fatalf("benchmarksTab = %d, want history", s.benchmarksTab)
	}
	benchTypeIntoField(t, tt, l10n.TR("dashboard.history.search_placeholder"), "Qwen3")
	if s.historyQuery != "Qwen3" {
		t.Fatalf("historyQuery = %q, want Qwen3", s.historyQuery)
	}
	requireTexts(t, tt, "Qwen3-8B")
	requireNoTexts(t, tt, "Llama-3-8B", "Gemma-2-9B")

	overlayClickSettle(t, tt, l10n.TR("common.table.clear_filters"))
	if s.historyQuery != "" {
		t.Fatalf("expected query cleared, got %q", s.historyQuery)
	}
	requireTexts(t, tt, "Qwen3-8B", "Llama-3-8B", "Gemma-2-9B")

	for _, tc := range []struct {
		label, wantFilter string
		present, absent   []string
	}{
		{l10n.TR("common.state.complete"), "complete", []string{"Qwen3-8B"}, []string{"Llama-3-8B", "Gemma-2-9B"}},
		{l10n.TR("common.state.incomplete"), "incomplete", []string{"Llama-3-8B", "Gemma-2-9B"}, []string{"Qwen3-8B"}},
		{l10n.TR("dashboard.history.badge_resumable"), "resumable", []string{"Llama-3-8B"}, []string{"Qwen3-8B", "Gemma-2-9B"}},
		{l10n.TR("dashboard.history.filter.all"), "", []string{"Qwen3-8B", "Llama-3-8B", "Gemma-2-9B"}, nil},
	} {
		overlayClickSettle(t, tt, tc.label)
		if s.historyStatusFilter != tc.wantFilter {
			t.Fatalf("statusFilter after %q = %q, want %q", tc.label, s.historyStatusFilter, tc.wantFilter)
		}
		requireTexts(t, tt, tc.present...)
		requireNoTexts(t, tt, tc.absent...)
	}

	// Open History Detail Drawer for run-alpha -> Copy Run ID + Open Report.
	overlayClickSettle(t, tt, "Qwen3-8B")
	if s.historyDetailPath != "/ws/results/run-alpha" {
		t.Fatalf("historyDetailPath = %q", s.historyDetailPath)
	}
	overlayClickSettle(t, tt, l10n.TR("common.copy")+" run-alpha")
	if got := tt.Clipboard(); got != "run-alpha" {
		t.Fatalf("copied run ID = %q, want run-alpha", got)
	}
	overlayClickSettle(t, tt, l10n.TR("common.action.view_report"))
	if s.selected != "reports" || s.openedReport == nil || s.openedReport.reference != "rep-alpha" {
		t.Fatalf("Open Report failed: selected=%q opened=%v", s.selected, s.openedReport)
	}

	// Return to History -> open run-beta drawer -> Resume; then run-alpha drawer -> Rerun.
	s.closeOpenedReport()
	s.selected, s.benchmarksTab = "benchmarks", benchmarksTabHistory
	s.notify()
	settleFrames(tt)
	overlayClickSettle(t, tt, "Llama-3-8B")
	overlayClickSettle(t, tt, l10n.TR("dashboard.history.resume_button"))
	if s.resumeSource == nil || s.resumeSource.RunId != "run-beta" || s.historyDetailPath != "" {
		t.Fatalf("Resume action failed: source=%+v path=%q", s.resumeSource, s.historyDetailPath)
	}

	s.closeResumeDialog()
	s.openHistoryRunDetail("/ws/results/run-alpha")
	s.notify()
	settleFrames(tt)
	overlayClickSettle(t, tt, l10n.TR("dashboard.history.rerun_same"))
	if !s.benchFlowOpen || s.historyDetailPath != "" || s.model != "Qwen3-8B" || s.engine != "llama.cpp" {
		t.Fatalf("Rerun action failed: flow=%v model=%q engine=%q", s.benchFlowOpen, s.model, s.engine)
	}
}

func TestBenchmarksResumeDialogHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	svc, wsRoot := newTestService(t, core.UserSettings{})
	runDir := writeResumableBatchRun(t, wsRoot)
	t.Cleanup(core.SetTestExecuteSingleRun(func(context.Context, iyruntime.SingleRunOptions) iyruntime.RunResult {
		return iyruntime.RunResult{ExitCode: 0}
	}))
	t.Cleanup(core.SetTestExecuteBatchRun(func(context.Context, iyruntime.BatchRunOptions) iyruntime.RunResult {
		return iyruntime.RunResult{ExitCode: 0}
	}))

	s := readyState("benchmarks")
	s.ctx, s.service = t.Context(), svc
	drainUpdates := withWindowUpdates(s, 8)
	source := core.RunSummary{RunId: "run-res-1", Path: runDir, BatchId: ptr("batch-1"), Resumable: true, Status: "partial"}
	s.resumeSource = &source

	tt := renderThemed(s.resumeDialog, 960, 720)
	defer tt.Close()
	settleFrames(tt)
	requireTexts(t, tt, l10n.TRf("dashboard.resume.heading", "id", "run-res-1"))

	// Validation: endpoint without PID blocks submit; invalid PID reports positive-int error.
	benchTypeIntoField(t, tt, l10n.TR("dashboard.resume.endpoint_label"), "http://127.0.0.1:8080")
	requireTexts(t, tt, l10n.TR("common.validation.endpoint_pid_pair"))
	overlayClickSettle(t, tt, l10n.TR("dashboard.resume.confirm_button"))
	if s.failure == nil || s.failure.Code != "invalid_request" {
		t.Fatalf("expected invalid_request failure, got %+v", s.failure)
	}
	benchTypeIntoField(t, tt, l10n.TR("dashboard.resume.pid_label"), "abc")
	requireTexts(t, tt, l10n.TR("common.validation.pid_positive_int"))

	// Dirty close -> resumeDiscardConfirm (Cancel keeps dialog; Discard closes & clears).
	overlayClickSettle(t, tt, l10n.TR("dashboard.resume.close_button"))
	if !s.resumeDiscardConfirm {
		t.Fatal("expected resumeDiscardConfirm on dirty close")
	}
	requireTexts(t, tt, l10n.TR("dashboard.resume.discard_title"))
	overlayClickSettle(t, tt, l10n.TR("dashboard.resume.discard_cancel"))
	if s.resumeDiscardConfirm || s.resumeSource == nil {
		t.Fatalf("Cancel discard failed: confirm=%v source=%v", s.resumeDiscardConfirm, s.resumeSource)
	}
	overlayClickSettle(t, tt, l10n.TR("dashboard.resume.close_button"))
	overlayClickSettle(t, tt, l10n.TR("dashboard.resume.discard_confirm"))
	if s.resumeSource != nil || s.endpoint != "" || s.pid != "" || s.resumeDiscardConfirm {
		t.Fatalf("Discard failed: source=%v ep=%q pid=%q", s.resumeSource, s.endpoint, s.pid)
	}

	// Clean submit enqueues resume task on core.Service.
	s.failure, s.resumeSource = nil, &source
	s.notify()
	settleFrames(tt)
	click(t, tt, l10n.TR("dashboard.resume.confirm_button"))
	drainUpdates(t, 2)
	settleFrames(tt)
	if s.failure != nil || s.resumeSource != nil || len(svc.RunTasks()) == 0 {
		t.Fatalf("clean resume submit failed: err=%+v source=%v tasks=%d", s.failure, s.resumeSource, len(svc.RunTasks()))
	}
}

func TestBenchmarksSpeedFlowBundlesAndRunCancelHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	eng := core.EngineAsset{Name: "llama.cpp", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	model := core.ModelAsset{Name: "Qwen3-8B", Format: "gguf", Available: true, ContextLength: ptr(int64(262144)), Path: "/models/qwen3.gguf"}

	t.Run("long_context_speed_tiers_and_result_view", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{model})
		s.engine, s.model, s.benchFlowOpen, s.task.stage = eng.Name, model.Name, true, "prepare_candidate"
		s.speed = &speedWorkspace{context: inferyard.ContextSpeed64K}
		s.progress = &inferyard.WorkspaceProgress{NextAction: "prepare_candidate"}

		tt := renderThemed(s.dashboardView, 1120, 960)
		defer tt.Close()
		settleFrames(tt)

		overlayClickSettle(t, tt, l10n.TR("common.context_speed"))
		if !s.speed.selected {
			t.Fatal("expected Long-Context Speed tab selected")
		}
		for _, tc := range []struct {
			lbl  string
			want int
		}{{"128K", inferyard.ContextSpeed128K}, {"256K", inferyard.ContextSpeed256K}, {"64K", inferyard.ContextSpeed64K}} {
			overlayClickSettle(t, tt, tc.lbl)
			if s.speed.context != tc.want {
				t.Fatalf("tier %s -> context=%d, want %d", tc.lbl, s.speed.context, tc.want)
			}
		}

		ctxTok, promptTok, sec, prefill, decode := 65536, 61000, 18.5, 3297.3, 42.1
		sample := speedSample{context: &ctxTok, prompt: &promptTok, seconds: &sec, prefill: &prefill, decode: &decode}
		s.speed.opened = &speedTask{
			id: "sp-done-1", model: model.Name, engine: eng.Name, context: inferyard.ContextSpeed64K,
			stage: speedDone, completed: 5, summary: &sample, samples: []speedSample{sample},
		}
		ttRes := renderThemed(s.speedResultView, 1120, 960)
		defer ttRes.Close()
		settleFrames(ttRes)
		requireTexts(t, ttRes, l10n.TR("speed.result.card_title"), l10n.TR("speed.result.valid_median"), "3297.30", "42.10")
		overlayClickSettle(t, ttRes, l10n.TR("speed.result.samples_fold"))
		requireRole(t, ttRes, ui.RoleTable, l10n.TR("speed.table.samples_label"))
	})

	t.Run("standard_flow_bundle_toggles_and_run_cancel_modal", func(t *testing.T) {
		s := newRegistryState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{model})
		s.engine, s.model, s.benchFlowOpen, s.task.stage = eng.Name, model.Name, true, "prepare_candidate"
		s.speed = &speedWorkspace{context: inferyard.ContextSpeed64K}
		s.progress = &inferyard.WorkspaceProgress{
			NextAction: "prepare_candidate",
			Bundles:    []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "bound_missing"}, {Bundle: "zh-svg-pelican", Phase: "bound_missing"}},
		}

		tt := renderThemed(s.dashboardView, 1120, 960)
		defer tt.Close()
		settleFrames(tt)

		overlayClickSettle(t, tt, "zh-svg-pelican")
		if !s.selectedBundles["zh-core"] || !s.selectedBundles["zh-svg-pelican"] {
			t.Fatalf("expected both bundles checked, got %+v", s.selectedBundles)
		}
		overlayClickSettle(t, tt, "zh-core")
		overlayClickSettle(t, tt, "zh-svg-pelican")
		if len(s.checkedBundles()) != 0 {
			t.Fatalf("expected 0 checked bundles, got %v", s.checkedBundles())
		}
		requireTexts(t, tt, l10n.TR("dashboard.candidate.select_bundle_required"))
		if !requireRole(t, tt, ui.RoleButton, l10n.TR("dashboard.candidate.start")).Disabled {
			t.Fatal("expected Start disabled with no bundles checked")
		}

		// Run Detail Cancel Run confirm modal (Cancel vs Confirm).
		s2 := readyState("benchmarks")
		liveTask := core.RunTask{TaskId: "run-live-1", State: "running", Bundle: ptr("zh-core")}
		s2.detailID, s2.task.stage, s2.tasks = liveTask.TaskId, "run", []core.RunTask{liveTask}
		s2.detail = &core.RunTaskDetail{Task: liveTask}

		ttDet := renderThemed(s2.detailView, 1120, 800)
		defer ttDet.Close()
		settleFrames(ttDet)

		overlayClickSettle(t, ttDet, l10n.TR("common.confirm.cancel_run.label"))
		requireTexts(t, ttDet, l10n.TR("common.confirm.cancel_run.round_prompt"))
		overlayClickSettle(t, ttDet, l10n.TR("common.confirm.dismiss"))
		if s2.pendingDestructive != (destructiveRequest{}) || s2.detailID != liveTask.TaskId {
			t.Fatalf("Cancel modal failed: pending=%+v detailID=%q", s2.pendingDestructive, s2.detailID)
		}
		overlayClickSettle(t, ttDet, l10n.TR("common.confirm.cancel_run.label"))
		overlayClickSettle(t, ttDet, l10n.TR("common.confirm.cancel_run.confirm"))
		if s2.detailID != "" || s2.task.stage != "prepare_candidate" || !s2.benchFlowOpen {
			t.Fatalf("Confirm cancel failed: detailID=%q stage=%q flow=%v", s2.detailID, s2.task.stage, s2.benchFlowOpen)
		}
	})
}

func TestSweepsLauncherAndResultActionsHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	eng := core.EngineAsset{Name: "llama.cpp", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	model := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}

	t.Run("launcher_mode_switch_axis_chips_and_custom_numeric_input", func(t *testing.T) {
		s := setupSweepLauncherTestState(eng, model)
		s.progress = &inferyard.WorkspaceProgress{}
		tt := renderThemed(s.candidateFields, 1280, 1600)
		defer tt.Close()
		settleFrames(tt)

		overlayClickSettle(t, tt, "q8_0")
		l := s.sweepState()
		if !l.values[core.RunParamKVCacheType]["q8_0"] {
			t.Fatal("expected q8_0 axis chip selected")
		}
		batchLabel := sweepAxisLabelFor(core.RunParamBatchSize) + " · " + l10n.TRf("sweep.axis.custom_placeholder", "example", sweepCustomPlaceholder(core.RunParamBatchSize))
		benchTypeIntoField(t, tt, batchLabel, "256, 768")
		if l.customValues[core.RunParamBatchSize] != "256, 768" {
			t.Fatalf("custom batch values = %q, want 256, 768", l.customValues[core.RunParamBatchSize])
		}
		requireTexts(t, tt, l10n.TR("sweep.section.preview"))

		overlayClickSettle(t, tt, l10n.TR("sweep.mode.combo"))
		if l.mode != sweepModeCombo {
			t.Fatalf("mode = %q, want combo", l.mode)
		}
		requireTexts(t, tt, l10n.TR("sweep.combo.engines"), l10n.TR("sweep.combo.models"))

		overlayClickSettle(t, tt, l10n.TR("sweep.mode.params"))
		if l.mode != sweepModeParams || !l.values[core.RunParamKVCacheType]["q8_0"] || l.customValues[core.RunParamBatchSize] != "256, 768" {
			t.Fatalf("expected Params mode with preserved axes, mode=%q kv=%v batch=%q", l.mode, l.values[core.RunParamKVCacheType], l.customValues[core.RunParamBatchSize])
		}
	})

	t.Run("result_run_with_config_continue_confirm_and_cancel", func(t *testing.T) {
		svc, wsRoot := newTestService(t, core.UserSettings{})
		rec := makeSweepResultTestRecord("sw-int-1", []core.SweepItem{
			sweepTestDoneItem(0, "q8_0", 110, 52.0, 6.2),
			{SweepPlanItem: core.SweepPlanItem{
				Index: 1, Status: core.SweepItemPending,
				Values:  map[core.RunParamField]string{core.RunParamKVCacheType: "f16"},
				Request: core.StandaloneStartRequest{Model: model.Name, Engine: eng.Name, ContextSize: 8192},
			}},
		}, &core.SweepRecommendation{Index: ptr(0), Reason: core.SweepReasonOnlyQualified})
		rec.State = core.SweepStateInterrupted
		rawRec, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(wsRoot, "sweeps", rec.ID, "sweep.json"), rawRec)

		s := newRegistryState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{model})
		s.ctx, s.service, s.sweeps = t.Context(), svc, []core.SweepRecord{rec}
		s.openSweep(rec.ID)

		tt := renderThemed(s.view, 1280, 1100)
		defer tt.Close()
		settleFrames(tt)

		// Continue Interrupted Sweep + active-services confirm (Cancel vs Stop & Continue).
		requireRole(t, tt, ui.RoleButton, l10n.TR("sweep.action.continue"))
		r := s.sweepResultUI()
		r.continueConfirmID, r.continueConfirmServices = rec.ID, []string{"Qwen3-8B · llama.cpp"}
		s.notify()
		settleFrames(tt)
		requireTexts(t, tt, l10n.TRf("sweep.confirm.services", "services", "Qwen3-8B · llama.cpp"), l10n.TR("sweep.confirm.stop_and_continue"))
		overlayClickSettle(t, tt, l10n.TR("common.cancel"))
		if r.continueConfirmID != "" || len(r.continueConfirmServices) != 0 {
			t.Fatalf("Cancel active-services confirm failed: id=%q svcs=%v", r.continueConfirmID, r.continueConfirmServices)
		}

		drainUpdates := withWindowUpdates(s, 8)
		r.continueConfirmID, r.continueConfirmServices = rec.ID, []string{"Qwen3-8B · llama.cpp"}
		s.notify()
		settleFrames(tt)
		click(t, tt, l10n.TR("sweep.confirm.stop_and_continue"))
		drainUpdates(t, 2)
		settleFrames(tt)
		if r.continueConfirmID != "" || len(r.continueConfirmServices) != 0 {
			t.Fatalf("Stop & Continue did not consume confirm state: id=%q svcs=%v", r.continueConfirmID, r.continueConfirmServices)
		}

		// Cancel Sweep header CTA cancels in-flight continue and reloads cleanly.
		s.updateWindow, s.failure = nil, nil
		recRunning := rec
		recRunning.State = core.SweepStateRunning
		s.upsertSweepRecord(recRunning)
		continueCancelled := false
		r.continuingID, r.continueCancel = rec.ID, func() { continueCancelled = true }
		s.notify()
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.TR("sweep.action.cancel"))
		if !continueCancelled || r.cancellingID != "" || s.failure != nil {
			t.Fatalf("Cancel Sweep failed: cancelled=%v cancellingID=%q err=%+v", continueCancelled, r.cancellingID, s.failure)
		}

		// Run with this config routes to Services params drawer with winning item config.
		r.continuingID, r.continueCancel = "", nil
		recDone := rec
		recDone.State = core.SweepStateCompleted
		s.upsertSweepRecord(recDone)
		s.notify()
		settleFrames(tt)
		overlayClickSettle(t, tt, l10n.TR("common.action.run_with_config"))
		if s.selected != "services" || !s.serviceParams.open || s.serviceParams.model != model.Name || s.serviceParams.engine != eng.Name {
			t.Fatalf("Run with this config failed: selected=%q params=%+v", s.selected, s.serviceParams)
		}
	})
}
