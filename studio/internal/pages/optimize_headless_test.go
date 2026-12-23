package pages

import (
	"context"
	"testing"

	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestOptimizePageProminentEntriesHeadless(t *testing.T) {
	t.Run("sidebar_and_auto_select_strata_plan", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, eng, mod := newStrataSweepTestState()
		s.selected, s.uiWorkspace = "benchmarks", workspaceBenchmark
		s.engine, s.model = "", ""
		est := 12.0
		s.strataTuneState().planFn = func(_ context.Context, _, _ string, _ int64, _ tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
			return tuning.StrataTunePlan{
				Supported: true, EstimatedMinutes: &est,
				Try: []tuning.StrataTunePlanArm{{Name: "kv_resident_64k", Description: "Keep more KV in GPU"}},
			}, nil
		}

		tt := t3Render(t, func() { s.leftNav() }, 260, 720)
		requireTexts(t, tt, tr("nav.optimize"))
		click(t, tt, tr("nav.optimize"))
		bumpTestTester(tt)
		settleFrames(tt)
		t3Assert(t, s.selected == "optimize", "expected sidebar click to navigate to optimize, got %q", s.selected)

		ttPage := t3Render(t, func() { s.optimizeView() }, 1200, 1000)
		requireTexts(t, ttPage, tr("sweep.page.subtitle"), "Keep more KV in GPU", tr("sweep.strata.action.start"))
		t3Assert(t, s.engine == eng.Name && s.model == mod.Name && s.sweepState().mode == sweepModeParams,
			"expected auto-selection of Strata engine/model in params mode, got eng=%q mod=%q mode=%q", s.engine, s.model, s.sweepState().mode)
	})

	t.Run("overview_card_and_services_drawer_jump_to_optimize", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, eng, mod := newStrataSweepTestState()
		s.selected, s.uiWorkspace = "overview", workspaceInference
		s.engine, s.model = "", ""

		ttOv := t3Render(t, func() { s.renderOverviewLocalModelCard(false, core.NodeSnapshot{}) }, 1100, 500)
		requireTexts(t, ttOv, tr("sweep.entry.overview_action"))
		click(t, ttOv, tr("sweep.entry.overview_action"))
		bumpTestTester(ttOv)
		settleFrames(ttOv)
		t3Assert(t, s.selected == "optimize" && s.engine == eng.Name && s.model == mod.Name && s.sweepState().mode == sweepModeParams,
			"overview Best Config click failed: page=%q eng=%q mod=%q mode=%q", s.selected, s.engine, s.model, s.sweepState().mode)

		// Services Params drawer exposes Strata Auto-Tune shortcut and closes drawer on click.
		s.selected, s.uiWorkspace = "services", workspaceInference
		s.openServiceParamsDrawerForModelEngine(mod, eng.Name)
		ttDrawer := t3Render(t, func() { s.serviceParamsDrawer() }, 1200, 960)
		requireTexts(t, ttDrawer, tr("sweep.entry.params_drawer_strata"))
		click(t, ttDrawer, tr("sweep.entry.params_drawer_strata"))
		bumpTestTester(ttDrawer)
		settleFrames(ttDrawer)
		t3Assert(t, s.selected == "optimize" && !s.serviceParams.open && s.engine == eng.Name && s.model == mod.Name,
			"services drawer optimize click failed: page=%q drawerOpen=%v eng=%q mod=%q", s.selected, s.serviceParams.open, s.engine, s.model)
	})

	t.Run("leaderboard_and_benchmarks_empty_entries_and_live_workspace_dot", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, eng, mod := newStrataSweepTestState()
		s.selected, s.uiWorkspace = "leaderboard", workspaceBenchmark
		ttHdr := t3Render(t, func() { hRow(8, func() { s.leaderboardPageHeader().actions() }) }, 600, 80)
		requireTexts(t, ttHdr, tr("sweep.entry.leaderboard_cta"))
		click(t, ttHdr, tr("sweep.entry.leaderboard_cta"))
		bumpTestTester(ttHdr)
		settleFrames(ttHdr)
		t3Assert(t, s.selected == "optimize", "leaderboard Optimize & Share click should open optimize, got %q", s.selected)

		s.selected = "benchmarks"
		s.benchFlowOpen = false
		ttBm := t3Render(t, func() { s.benchmarksTasksTabView() }, 1100, 600)
		requireTexts(t, ttBm, tr("sweep.entry.benchmarks_empty_cta"))
		click(t, ttBm, tr("sweep.entry.benchmarks_empty_cta"))
		bumpTestTester(ttBm)
		settleFrames(ttBm)
		t3Assert(t, s.selected == "optimize", "benchmarks empty optimize CTA should open optimize, got %q", s.selected)

		t3Assert(t, !s.benchmarkWorkspaceActive(), "expected inactive workspace before Strata job starts")
		s.strataTuneState().job = &core.StrataAutoTuneJob{
			ID: "job-live", State: core.StrataTuneStateRunning, Engine: eng.Name, Model: mod.Name,
		}
		t3Assert(t, s.optimizeWorkspaceActive() && s.benchmarkWorkspaceActive(),
			"expected running Strata Auto-Tune job to activate optimize & benchmark workspace indicator")
	})
}
