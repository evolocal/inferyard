package pages

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func c1RunningSweepWithTiming() (core.SweepRecord, *core.RunTaskDetail) {
	now := time.Now().UTC()
	doneStart := now.Add(-6 * time.Minute).Format(time.RFC3339Nano)
	doneFin := now.Add(-3 * time.Minute).Format(time.RFC3339Nano)
	runStart := now.Add(-1 * time.Minute).Format(time.RFC3339Nano)
	c1Start := now.Add(-60 * time.Second).Format(time.RFC3339Nano)
	c1Fin := now.Add(-50 * time.Second).Format(time.RFC3339Nano)
	c2Start := now.Add(-50 * time.Second).Format(time.RFC3339Nano)
	c2Fin := now.Add(-40 * time.Second).Format(time.RFC3339Nano)
	c3Start := now.Add(-2 * time.Second).Format(time.RFC3339Nano)

	rec := t3SweepRecord("sw-live-c1", []core.SweepItem{
		{
			SweepPlanItem: core.SweepPlanItem{Index: 0, Status: core.SweepItemDone, Request: t3LlamaBaseReq},
			StartedAt:     doneStart,
			FinishedAt:    doneFin,
		},
		{
			SweepPlanItem: core.SweepPlanItem{Index: 1, Status: core.SweepItemRunning, Request: t3LlamaBaseReq},
			TaskID:        "sw-task-1",
			StartedAt:     runStart,
		},
		{SweepPlanItem: core.SweepPlanItem{Index: 2, Status: core.SweepItemPending, Request: t3LlamaBaseReq}},
		{SweepPlanItem: core.SweepPlanItem{Index: 3, Status: core.SweepItemPending, Request: t3LlamaBaseReq}},
	}, nil)
	rec.State = core.SweepStateRunning
	rec.CreatedAt = doneStart

	d1, d2 := 10000.0, 10000.0
	detail := &core.RunTaskDetail{
		Task: core.RunTask{
			TaskId:    "sw-task-1",
			State:     "running",
			SweepID:   rec.ID,
			ModelName: t3LlamaBaseReq.Model,
			StartedAt: ptr(runStart),
		},
		Progress: &core.RunProgress{
			Done:          4,
			Total:         ptr(int64(120)),
			CurrentCaseId: ptr("case-5"),
			Cases: []core.CaseProgress{
				{CaseId: "case-1", State: "completed", StartedAt: ptr(c1Start), FinishedAt: ptr(c1Fin), DurationMs: &d1},
				{CaseId: "case-2", State: "completed", StartedAt: ptr(c2Start), FinishedAt: ptr(c2Fin), DurationMs: &d2},
				{CaseId: "case-5", State: "running", StartedAt: ptr(c3Start)},
			},
		},
	}
	return rec, detail
}

func c1RunningBenchmarkWithTiming() (core.RunTask, *core.RunProgress) {
	now := time.Now().UTC()
	runStart := now.Add(-2 * time.Minute).Format(time.RFC3339Nano)
	c3Start := now.Add(-3 * time.Second).Format(time.RFC3339Nano)
	d := 3000.0
	tk := core.RunTask{
		TaskId:     "bench-live-c1",
		Kind:       "run",
		State:      "running",
		ModelName:  "Qwen3-8B-Q4_K_M.gguf",
		EngineName: "llama.cpp",
		Bundle:     ptr("zh-core"),
		StartedAt:  ptr(runStart),
	}
	prog := &core.RunProgress{
		Done:          4,
		Total:         ptr(int64(120)),
		CurrentCaseId: ptr("case-5"),
		Cases: []core.CaseProgress{
			{CaseId: "case-1", State: "completed", DurationMs: &d},
			{CaseId: "case-2", State: "completed", DurationMs: &d},
			{CaseId: "case-3", State: "completed", DurationMs: &d},
			{CaseId: "case-4", State: "completed", DurationMs: &d},
			{CaseId: "case-5", State: "running", StartedAt: ptr(c3Start)},
		},
	}
	return tk, prog
}

func TestC1ZeroHijackRoutingBetweenOptimizeAndBenchmarksHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	rec, detail := c1RunningSweepWithTiming()
	s := newRegistryState("optimize", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{t3LlamaModel(32768)})
	s.sweeps = []core.SweepRecord{rec}
	s.tasks = []core.RunTask{detail.Task}
	s.activeRunDetail, s.runProgress = detail, detail.Progress
	s.openSweepInOptimize(rec.ID)

	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
	tt := ui.NewTesterWith(view, 1440, 860, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	advanceSettle(tt, time.Second)

	// On Optimize with opened sweep: sweep detail renders and LeftHeader back button is mounted.
	t3Assert(t, s.selected == "optimize" && s.openedSweepID() == rec.ID, "expected optimize with opened sweep, got sel=%q id=%q", s.selected, s.openedSweepID())
	requireRole(t, tt, ui.RoleButton, tr("reports.sweeps.back"))

	// Click Benchmarks in left sidebar: MUST render Benchmarks (NEVER hijack to Sweep!).
	// Note: in zh-Hans, both workspace switcher radio ("测评") and nav button ("测评") share text,
	// so click the RoleButton explicitly.
	clickMatchedRole(t, tt, ui.RoleButton, tr("nav.benchmarks"), false)
	advanceSettle(tt, time.Second)

	t3Assert(t, s.selected == "benchmarks", "expected selected=benchmarks, got %q", s.selected)
	t3Assert(t, s.openedSweepID() == rec.ID, "openedSweepID should stay owned by optimize, got %q", s.openedSweepID())
	benchNav, ok := tt.AccessNamed(tr("nav.benchmarks"))
	t3Assert(t, ok && benchNav.Current == ui.CurrentPage, "benchmarks nav item must be active: ok=%v current=%v", ok, benchNav.Current)
	requireTexts(t, tt, tr("benchmarks.tab.tasks"), tr("reports.tab.history"), tr("common.task_pill.view_active_tuning"))
	requireNoRole(t, tt, ui.RoleButton, tr("sweep.action.cancel"))

	// Clicking "View Active Tuning" jumps cleanly back to Optimize with sweep detail and working Back button.
	click(t, tt, tr("common.task_pill.view_active_tuning"))
	advanceSettle(tt, time.Second)
	t3Assert(t, s.selected == "optimize" && s.openedSweepID() == rec.ID, "expected jump back to optimize sweep, got sel=%q id=%q", s.selected, s.openedSweepID())
	click(t, tt, tr("reports.sweeps.back"))
	advanceSettle(tt, time.Second)
	t3Assert(t, s.selected == "optimize" && s.openedSweepID() == "", "LeftHeader back should close sweep under optimize, got sel=%q id=%q", s.selected, s.openedSweepID())

	// Even if a legacy state left openedSweepID without returnToOptimize while on another page,
	// navigating to benchmarks via selectPage must never hijack onto Sweep.
	s.selected = "overview"
	s.sweepResult = &sweepResultState{openedID: rec.ID, returnToOptimize: false}
	s.selectPage("benchmarks")
	s.notify()
	advanceSettle(tt, time.Second)
	t3Assert(t, s.selected == "benchmarks" && !s.benchmarksOwnsOpenedSweep(), "navigateTo benchmarks must decouple sweep ownership")
	requireTexts(t, tt, tr("benchmarks.tab.tasks"), tr("reports.tab.history"))
}

func c1FindButtonWhere(t *testing.T, tt *ui.Tester, desc string, match func(string) bool) ui.AccessInfo {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && match(info.Name) && info.Bounds.W > 0 && info.Bounds.H > 0 {
			return info
		}
	}
	t.Fatalf("button matching %s not found; texts=%v", desc, tt.Texts())
	return ui.AccessInfo{}
}

func TestC1GlobalActiveTaskPillAcrossWorkspacesAndFooterPreservationHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	benchTk, benchProg := c1RunningBenchmarkWithTiming()
	rec, sweepDetail := c1RunningSweepWithTiming()

	s := newRegistryState("overview", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{t3LlamaModel(32768)})
	s.recordCommunityAuthStatus(csAuth{Authenticated: false})
	s.ready.Workspace.Initialized = false
	s.envState = core.EnvironmentState{Phase: core.EnvPhaseFailed, Steps: t1EnvSteps(core.StepDone, core.StepFailed, core.StepPending)}
	s.device = core.DeviceResponse{Snapshot: json.RawMessage(`{"hardware":{"os":"darwin","arch":"arm64","cpu_cores":12,"memory_total_bytes":68719476736}}`)}
	s.managedServices = []core.EngineState{runningStandaloneSvc("svc-1", "Qwen3-8B", "llama.cpp", "llama-cpp", 8192, 8080)}
	s.engineState = s.managedServices[0]
	s.nodes.tunnels = []remote.TunnelInfo{{TunnelID: "tun-1", NodeID: "n1", NodeName: "GPU", ServiceID: "svc-1", ModelName: "Qwen3", RemotePort: 8080, LocalURL: "http://127.0.0.1:18080"}}
	s.downloads = []core.DownloadTask{{TaskId: "dl-1", Kind: "model", OutName: "Qwen3-0.6B.gguf", State: "downloading", TotalBytes: ptr(int64(1000)), DownloadedBytes: 420}}
	s.tasks = []core.RunTask{benchTk}
	s.runProgress = benchProg
	s.sweeps = []core.SweepRecord{rec}

	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
	tt := ui.NewTesterWith(view, 1440, 900, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	advanceSettle(tt, time.Second)

	// Priority 1: Active benchmark run beats active sweep and download; visible in Inference workspace (overview).
	t3Assert(t, s.activeWorkspace() == workspaceInference, "expected inference workspace")
	requireTexts(t, tt, "4/120", "~6m")
	pillBtn := c1FindButtonWhere(t, tt, "benchmark pill", func(name string) bool {
		return strings.Contains(name, "4/120")
	})
	settingsBtn := requireRole(t, tt, ui.RoleButton, tr("nav.settings"))
	signInBtn := requireRole(t, tt, ui.RoleButton, tr("shell.account.sign_in"))
	t3Assert(t, pillBtn.Bounds.Y+pillBtn.Bounds.H <= signInBtn.Bounds.Y+2, "pill must sit above sidebarAccountBar: pill=%+v account=%+v", pillBtn.Bounds, signInBtn.Bounds)
	t3Assert(t, signInBtn.Bounds.Y+signInBtn.Bounds.H <= settingsBtn.Bounds.Y+2, "account bar must sit above footer: account=%+v settings=%+v", signInBtn.Bounds, settingsBtn.Bounds)

	// Zero-regression: all 6 status strip icons + feedback + notifications + settings remain present.
	requireRole(t, tt, ui.RoleButton, tr("env.strip.failed_title"))
	c1FindButtonWhere(t, tt, "hardware status icon", func(name string) bool { return strings.HasPrefix(name, tr("library.hw.title")) })
	requireRole(t, tt, ui.RoleButton, trf("shell.header.engine_label", "status", stateLabel("running")))
	requireRole(t, tt, ui.RoleButton, trf("sidebar.status.queue_running", "running", 1))
	requireRole(t, tt, ui.RoleButton, trf("sidebar.status.downloads_active", "count", 1))
	requireRole(t, tt, ui.RoleButton, trf("nodes.tunnels.status", "count", 1))
	requireRole(t, tt, ui.RoleButton, tr("feedback.action.sidebar"))
	requireRole(t, tt, ui.RoleButton, tr("notif.title"))
	requireRole(t, tt, ui.RoleButton, tr("nav.settings"))

	// Switch to Benchmark workspace (reports): pill stays mounted across workspaces.
	s.selectPage("reports")
	s.notify()
	advanceSettle(tt, time.Second)
	t3Assert(t, s.activeWorkspace() == workspaceBenchmark, "expected benchmark workspace")
	requireTexts(t, tt, "4/120", "~6m")

	// Clicking benchmark pill from Inference workspace jumps straight to benchmarks active run.
	s.selectPage("overview")
	s.notify()
	advanceSettle(tt, time.Second)
	clickMatchedRoleWhere(t, tt, ui.RoleButton, "benchmark pill", false, func(name string) bool {
		return strings.Contains(name, "4/120")
	})
	advanceSettle(tt, time.Second)
	t3Assert(t, s.selected == "benchmarks" && s.benchFlowOpen, "clicking benchmark pill should jump to active run, got sel=%q flow=%v", s.selected, s.benchFlowOpen)

	// Priority 2: Remove standalone benchmark; active sweep (even with its child task) takes the pill.
	s.tasks = []core.RunTask{sweepDetail.Task}
	s.activeRunDetail, s.runProgress = sweepDetail, sweepDetail.Progress
	s.selectPage("overview")
	s.notify()
	advanceSettle(tt, time.Second)
	requireTexts(t, tt, "1/4")
	clickMatchedRoleWhere(t, tt, ui.RoleButton, "sweep pill", false, func(name string) bool {
		return strings.Contains(name, "1/4")
	})
	advanceSettle(tt, time.Second)
	t3Assert(t, s.selected == "optimize" && s.openedSweepID() == rec.ID, "clicking sweep pill should jump to optimize sweep, got sel=%q id=%q", s.selected, s.openedSweepID())

	// Priority 3: Remove sweep; active download takes the pill and opens downloads popover on click.
	s.sweeps, s.tasks, s.activeRunDetail, s.runProgress = nil, nil, nil, nil
	s.closeSweep()
	s.selectPage("overview")
	s.notify()
	advanceSettle(tt, time.Second)
	requireTexts(t, tt, "Qwen3-0.6B.gguf", "42%")
	clickMatchedRoleWhere(t, tt, ui.RoleButton, "download pill", false, func(name string) bool {
		return strings.Contains(name, "Qwen3-0.6B.gguf")
	})
	advanceSettle(tt, time.Second)
	t3Assert(t, s.sidebarDownloadOpen, "clicking download pill should open downloads popover")
}

func TestC1ReportsLiveEmptyStateAndWideDataCanvasHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	benchTk, benchProg := c1RunningBenchmarkWithTiming()
	rec, sweepDetail := c1RunningSweepWithTiming()

	// 1. Empty reports + active benchmark run -> live-linked empty state + jump CTA.
	s := readyState("reports")
	s.tasks = []core.RunTask{benchTk}
	s.runProgress = benchProg
	tt := t3Render(t, s.view, 1740, 950)
	requireTexts(t, tt,
		tr("reports.empty.running_benchmark_title"),
		"Qwen3-8B-Q4_K_M.gguf",
		trf("reports.empty.progress_cases", "done", 4, "total", 120),
		tr("reports.empty.view_live_progress"),
	)
	tabBtn := requireRole(t, tt, ui.RoleTab, tr("reports.tab.reports"))
	// Wide 1740px window centers reports inside layoutDataCanvas (1440px max), leaving balanced margins.
	t3Assert(t, tabBtn.Bounds.X >= 240, "expected reports tabs centered inside wide canvas, got X=%.1f", tabBtn.Bounds.X)

	overlayClickSettle(t, tt, tr("reports.empty.view_live_progress"))
	t3Assert(t, s.selected == "benchmarks" && s.benchFlowOpen, "reports live CTA should jump to active benchmark, got sel=%q flow=%v", s.selected, s.benchFlowOpen)

	// 2. Empty reports + active sweep -> live-linked sweep empty state + jump to optimize.
	s.selected, s.benchFlowOpen = "reports", false
	s.tasks = []core.RunTask{sweepDetail.Task}
	s.activeRunDetail, s.runProgress = sweepDetail, sweepDetail.Progress
	s.sweeps = []core.SweepRecord{rec}
	t3Notify(s, tt)
	requireTexts(t, tt,
		tr("reports.empty.running_sweep_title"),
		trf("reports.empty.progress_items", "done", 1, "total", 4),
		tr("reports.empty.view_live_progress"),
	)
	overlayClickSettle(t, tt, tr("reports.empty.view_live_progress"))
	t3Assert(t, s.selected == "optimize" && s.openedSweepID() == rec.ID, "reports sweep CTA should jump to optimize sweep, got sel=%q id=%q", s.selected, s.openedSweepID())

	// 3. Truly empty reports with no running task -> clean empty state with quick jump to start benchmark.
	s.selected, s.sweeps, s.tasks, s.activeRunDetail, s.runProgress = "reports", nil, nil, nil, nil
	s.closeSweep()
	t3Notify(s, tt)
	requireTexts(t, tt, tr("reports.list.empty_title"), tr("shell.nav.new_task"))
	requireNoTexts(t, tt, tr("reports.empty.view_live_progress"))
}

func TestC1SearchCleanupNoCharDropInHistoryAndReportSourcesHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	t.Run("benchmarks_history_search_rapid_typing", func(t *testing.T) {
		s := readyState("benchmarks")
		s.benchmarksTab = benchmarksTabHistory
		s.history.StandaloneRuns = []core.RunSummary{
			{RunId: "r-1", Path: "/ws/results/r-1", ModelName: ptr("Qwen3-0.6B-Q8_0"), Bundle: ptr("zh-core"), Status: "complete"},
			{RunId: "r-2", Path: "/ws/results/r-2", ModelName: ptr("Llama-3-8B-Q4"), Bundle: ptr("zh-core"), Status: "complete"},
		}
		tt := t3Render(t, s.view, 1280, 820)
		ph := tr("dashboard.history.search_placeholder")
		clickMatchedRole(t, tt, ui.RoleTextField, ph, false)
		typeRealKeyboardChars(t, tt, ph, "Qwen3-0.6B", func(_ int, _ rune) { s.notify() })
		tt.Frame()
		t3Assert(t, s.historyQuery == "Qwen3-0.6B", "historyQuery = %q, want Qwen3-0.6B", s.historyQuery)
		requireTexts(t, tt, "Qwen3-0.6B-Q8_0")
		requireNoTexts(t, tt, "Llama-3-8B-Q4")
	})

	t.Run("report_sources_dialog_search_rapid_typing", func(t *testing.T) {
		s := readyState("reports")
		s.reportDialogOpen = true
		for i, name := range []string{"Alpha-1B", "Beta-2B", "Gamma-3B", "Delta-4B", "Echo-5B", "Qwen3-0.6B-Q8_0"} {
			s.history.StandaloneRuns = append(s.history.StandaloneRuns, core.RunSummary{
				RunId: "run-" + string(rune('a'+i)), Path: "/ws/results/" + name, ModelName: ptr(name), Bundle: ptr("zh-core"), Status: "complete",
			})
		}
		tt := t3Render(t, s.view, 1280, 900)
		searchLbl := tr("reports.dialog.sources_list_aria") + " · " + tr("common.select.search_placeholder")
		clickMatchedRole(t, tt, ui.RoleTextField, searchLbl, false)
		typeRealKeyboardChars(t, tt, searchLbl, "Qwen3-0.6B", func(_ int, _ rune) { s.notify() })
		tt.Frame()
		field := requireRole(t, tt, ui.RoleTextField, searchLbl)
		t3Assert(t, field.Value == "Qwen3-0.6B", "report sources query = %q, want Qwen3-0.6B", field.Value)
		requireTexts(t, tt, "Qwen3-0.6B-Q8_0")
		requireNoTexts(t, tt, "Alpha-1B")
		t3Assert(t, math.Abs(float64(field.Bounds.W)) > 100, "search field width collapsed: %+v", field.Bounds)
	})
}
