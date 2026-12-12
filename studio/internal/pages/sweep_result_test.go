package pages

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestSweepResultHardwareMetricsAndFormatting(t *testing.T) {
	rec := sweepResultFixture()
	hw := sweepHardwareSummary(rec.Hardware)
	for _, want := range []string{"Intel i9", "Intel UHD (2 GiB)", "RTX 4090 (24 GiB)", "36 GiB", "darwin/arm64", "b5123"} {
		if !strings.Contains(hw, want) {
			t.Fatalf("hardware summary %q missing %q", hw, want)
		}
	}
	if got := formatSweepEngineVersion("llama-cpp · prism-b10743-adfffbe-cuda", "prism-b10743-adfffbe"); got != "llama-cpp · prism-b10743-adfffbe-cuda" {
		t.Fatalf("formatSweepEngineVersion duplicated embedded version: %q", got)
	}
	if got := formatSweepEngineVersion("mlx-lm", "0.26.3"); got != "mlx-lm 0.26.3" {
		t.Fatalf("formatSweepEngineVersion = %q, want mlx-lm 0.26.3", got)
	}
	comboHW := rec.Hardware
	comboHW.EngineVersion = ""
	comboHW.EngineVersions = map[string]string{"llama-cpp · prism-b10743-adfffbe-cuda": "prism-b10743-adfffbe"}
	if got := sweepHardwareSummaryFor(l10n.LanguageZhHans, comboHW); strings.Count(got, "prism-b10743-adfffbe") != 1 {
		t.Fatalf("sweepHardwareSummaryFor duplicated version: %q", got)
	}
	if got := sweepMachineHardwareSummaryFor(l10n.LanguageZhHans, comboHW); strings.Contains(got, "prism-b10743") {
		t.Fatalf("sweepMachineHardwareSummaryFor included EngineVersions noise: %q", got)
	}

	for _, tc := range []struct {
		m    *core.ReportCompareMetrics
		want string
	}{
		{rec.Items[0].Metrics, "90.0% (108/120)"},
		{&core.ReportCompareMetrics{Passed: ptr(int64(4)), Valid: ptr(int64(6)), QualityComplete: ptr(false)}, "4 / 6"},
		{&core.ReportCompareMetrics{Passed: ptr(int64(4)), Valid: ptr(int64(6)), Rate: ptr(0.66)}, "4 / 6"},
		{&core.ReportCompareMetrics{Passed: ptr(int64(0)), Valid: ptr(int64(0)), QualityComplete: ptr(true)}, "0 / 0"},
		{nil, "—"},
	} {
		if got := formatSweepPassRate(tc.m); got != tc.want {
			t.Fatalf("formatSweepPassRate(%+v) = %q, want %q", tc.m, got, tc.want)
		}
	}
	if got := formatSweepSpeed(&core.ReportCompareMetrics{OutputTokensPerSecond: ptr(19.96)}, core.SweepSpeedOutput); got != "19.96 tok/s" {
		t.Fatalf("throughput = %q", got)
	}
	if got := formatSweepPeakMemory(rec.Items[0].Metrics); got != "6.00 GiB" {
		t.Fatalf("peak memory = %q", got)
	}
	if got := formatSweepPeakMemory(&core.ReportCompareMetrics{PeakMemoryBytes: ptr(0.0)}); got != "0.00 GiB" {
		t.Fatalf("zero peak memory = %q, want 0.00 GiB", got)
	}
	if formatSweepSpeed(nil, core.SweepSpeedOutput) != "—" || formatSweepPeakMemory(nil) != "—" {
		t.Fatal("nil metrics did not render as em-dash")
	}
	if got := sweepElapsedText(rec, time.Now); !strings.Contains(got, "4") || !strings.Contains(got, "30") {
		t.Fatalf("elapsed = %q, expected 4m 30s including final teardown", got)
	}
	if got := sweepDefaultPresetName(rec.ID); got != "best-abcdef12" {
		t.Fatalf("default preset name = %q, want best-abcdef12", got)
	}
	if got := formatShellCommand(rec.Items[0].Command, false); !strings.Contains(got, `'qwen[8b]'`) {
		t.Fatalf("glob arg not quoted in command copy: %q", got)
	}
	for _, tc := range []struct {
		argv []string
		win  bool
		want string
	}{
		{[]string{"llama-server", "--alias", "<draft>"}, false, `llama-server --alias '<draft>'`},
		{[]string{"llama-server.exe", "--alias", "R&D"}, true, `llama-server.exe --alias "R&D"`},
		{[]string{"llama-server.exe", "--alias", "%USERNAME%"}, true, `llama-server.exe --alias ^"^%USERNAME^%^"`},
		{[]string{"llama-server.exe", "--alias", `A"^B`}, true, `llama-server.exe --alias ^"A\^"^^B^"`},
		{[]string{"llama-server.exe", "--alias", `a"%b`}, true, `llama-server.exe --alias ^"a\^"^%b^"`},
		{[]string{"llama-server.exe", "--alias", `a\%b`}, true, `llama-server.exe --alias ^"a\^%b^"`},
	} {
		if got := formatShellCommand(tc.argv, tc.win); got != tc.want {
			t.Fatalf("formatShellCommand(%v, win=%v) = %q, want %q", tc.argv, tc.win, got, tc.want)
		}
	}
	if got := formatPreviewCommand([]string{"llama-server", "--port", previewAutoPortSentinel, "--alias", "<model>"}, false); got != `llama-server --port <auto-port> --alias '<model>'` {
		t.Fatalf("preview placeholder quoting mismatch: %q", got)
	}
}

func TestSweepSaveAsPresetRulesExplicitF16AndLiveDuplicateCheck(t *testing.T) {
	s := sweepLauncherState()
	s.recentServices = []core.ServicePreset{{NodeID: core.LocalNodeID, Model: "tiny.gguf", Engine: "llama.cpp", ContextSize: 4096}}
	rec := sweepResultFixture()

	if saved, needConfirm, errMsg := s.saveSweepItemAsPreset(rec, rec.Items[0], "   ", false); saved || needConfirm || errMsg == "" {
		t.Fatalf("empty preset name allowed: saved=%v confirm=%v err=%q", saved, needConfirm, errMsg)
	}
	if saved, _, errMsg := s.saveSweepItemAsPreset(rec, rec.Items[1], "bad", false); saved || errMsg == "" {
		t.Fatalf("excluded item saved as preset: saved=%v err=%q", saved, errMsg)
	}
	legacyItem := rec.Items[0]
	legacyItem.Request.ExtraArgs = []string{"--max_model_len", "4096"}
	if saved, _, errMsg := s.saveSweepItemAsPreset(rec, legacyItem, "legacy", false); saved || errMsg == "" {
		t.Fatalf("forbidden legacy extra args saved as preset: saved=%v err=%q", saved, errMsg)
	}

	f16Item := rec.Items[0]
	f16Item.Request.ExtraArgs = []string{"-fa", "on", "-ctk", "f16", "-ctv", "f16"}
	name := sweepDefaultPresetName(rec.ID)
	if saved, needConfirm, errMsg := s.saveSweepItemAsPreset(rec, f16Item, name, false); !saved || needConfirm || errMsg != "" {
		t.Fatalf("f16 save failed: saved=%v confirm=%v err=%q", saved, needConfirm, errMsg)
	}
	var savedF16 *core.ServicePreset
	for i := range s.recentServices {
		if strings.TrimSpace(s.recentServices[i].PresetName) == name {
			savedF16 = &s.recentServices[i]
		}
	}
	if savedF16 == nil {
		t.Fatal("saved f16 preset missing")
	}
	s.populateServiceParamsFromPreset(*savedF16)
	modelAsset, hasModel := s.findModelAsset("tiny.gguf")
	if drawerReq, errMsg := s.parseServiceParamsRequest(modelAsset, hasModel); errMsg != "" || drawerReq.ContextSize != f16Item.Request.ContextSize || !slices.Equal(drawerReq.ExtraArgs, f16Item.Request.ExtraArgs) {
		t.Fatalf("explicit f16 lost in drawer round-trip: err=%q got=%+v want=%+v", errMsg, drawerReq.ExtraArgs, f16Item.Request.ExtraArgs)
	}
	s.serviceParams.kvCacheType = "q8_0"
	wantSwitched := []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}
	if switchedReq, errMsg := s.parseServiceParamsRequest(modelAsset, hasModel); errMsg != "" || !slices.Equal(switchedReq.ExtraArgs, wantSwitched) {
		t.Fatalf("switching f16->q8_0 left stale flags: err=%q got=%+v want=%+v", errMsg, switchedReq.ExtraArgs, wantSwitched)
	}

	svc, _ := newTestService(t, core.UserSettings{})
	s.service, s.recentServices = svc, nil
	if err := svc.SaveNodeServicePreset(core.LocalNodeID, core.ServicePreset{
		NodeID: core.LocalNodeID, PresetName: name, Model: "tiny.gguf", Engine: "llama.cpp", ContextSize: 8192,
	}); err != nil {
		t.Fatal(err)
	}
	if saved, needConfirm, errMsg := s.saveSweepItemAsPreset(rec, rec.Items[0], name, false); saved || !needConfirm || errMsg != "" {
		t.Fatalf("external preset skipped overwrite confirmation: saved=%v confirm=%v err=%q", saved, needConfirm, errMsg)
	}
	if saved, needConfirm, errMsg := s.saveSweepItemAsPreset(rec, rec.Items[0], name, true); !saved || needConfirm || errMsg != "" {
		t.Fatalf("confirmed overwrite on live service failed: saved=%v confirm=%v err=%q", saved, needConfirm, errMsg)
	}
}

func TestSweepResultNavigationTableAndReadOnlyOfflineAccess(t *testing.T) {
	s := sweepLauncherState()
	rec := sweepResultFixture()
	interrupted, running := rec, rec
	interrupted.ID, interrupted.State = "interrupted01", core.SweepStateInterrupted
	running.ID, running.State = "running00001", core.SweepStateRunning
	s.sweeps = []core.SweepRecord{running, interrupted, rec}

	s.nodes.compareOpen = true
	s.openSweep(rec.ID)
	s.openSweepReport(rec.ID, rec.Items[0].ReportPath)
	if s.nodes.compareOpen || s.selected != "reports" || s.openedReport == nil {
		t.Fatalf("openSweepReport state wrong: compare=%v page=%q opened=%v", s.nodes.compareOpen, s.selected, s.openedReport != nil)
	}
	var backFn func()
	testUI(func(c *ui.Context) { _, backFn = s.activeBackAction(c) }, 800, 200).Frame()
	if backFn == nil {
		t.Fatal("missing sidebar back action from sweep report")
	}
	backFn()
	if s.selected != "benchmarks" || s.openedSweepID() != rec.ID {
		t.Fatalf("report back did not return to sweep result: page=%q sweep=%q", s.selected, s.openedSweepID())
	}

	s.ready.Models.Exists = false
	ttOffline := testUI(func(c *ui.Context) { s.benchmarksView(c) }, 1280, 1400)
	ttOffline.Frame()
	s.resetActivePage("benchmarks")
	if s.openedSweepID() != "" {
		t.Fatalf("resetActivePage kept sweep open: %q", s.openedSweepID())
	}
	s.sweepsError = core.Err("io_error")
	ttOffline.Frame()
}

func TestSweepViewsSupportResponsiveColumnsAndLiveLocaleSwitch(t *testing.T) {
	s := sweepLauncherState()
	rec := sweepResultFixture()
	rec.State, rec.Recommendation = core.SweepStateRunning, nil
	s.sweeps = []core.SweepRecord{rec}
	s.openSweep(rec.ID)

	ttRes := testUI(func(c *ui.Context) { s.sweepResultView(c) }, 1024, 960)
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		ttRes.SetLocale(loc)
		ttRes.Frame()
		wantThinking := l10n.Tf(loc, "dashboard.exec.thinking_badge", "state", l10n.T(loc, "dashboard.exec.thinking_none"))
		requireTexts(t, ttRes, l10n.T(loc, "sweep.kpi.progress"), l10n.T(loc, "sweep.table.col.peak_memory"), wantThinking)
		if memHdr := requireFind(t, ttRes, l10n.T(loc, "sweep.table.col.peak_memory")); memHdr.X+memHdr.W > 1024 {
			t.Fatalf("locale %s peak memory header clipped: rect=%+v", loc, memHdr)
		}
	}
	ttNarrow := testUI(func(c *ui.Context) { s.sweepResultView(c) }, 640, 960)
	ttNarrow.Frame()
	requireNoTexts(t, ttNarrow, l10n.TR("sweep.table.col.config"))
	requireTexts(t, ttNarrow, "90.0%", "42.50 tok/s", "6.00 GiB")

	click(t, ttRes, "#1")
	ttRes.Frame()
	if s.sweepResultUI().table.selectedKey != 0 {
		t.Fatalf("expected #1 selected, got %v", s.sweepResultUI().table.selectedKey)
	}
	click(t, ttRes, l10n.Tf(l10n.LanguageZhHans, "sweep.action.collapse_row", "index", 1))
	ttRes.Frame()
	if s.sweepResultUI().table.selectedKey != nil {
		t.Fatalf("expected collapse toggle to clear selection, got %v", s.sweepResultUI().table.selectedKey)
	}

	ttCfg := testUI(func(c *ui.Context) { s.sweepModeSwitch(c); s.sweepSelection(c) }, 1024, 960)
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		ttCfg.SetLocale(loc)
		ttCfg.Frame()
		requireTexts(t, ttCfg, l10n.T(loc, "sweep.section.axes"))
	}

	doneRec := sweepResultFixture()
	doneRec.ReasoningMode = core.ReasoningModeOn
	doneRec.Recommendation = doneRec.EffectiveRecommendation()
	s.sweeps = []core.SweepRecord{doneRec}
	s.openSweep(doneRec.ID)
	ttFocus := testUI(func(c *ui.Context) { ui.Scroll(c).Fill().Children(func() { s.sweepResultView(c) }) }, 1024, 480)
	ttFocus.Frame()
	s.focusSweepItem(doneRec, doneRec.Items[0], true)
	if s.sweepResultUI().revealItemIndex != 0 {
		t.Fatalf("expected revealItemIndex = 0 before frame, got %d", s.sweepResultUI().revealItemIndex)
	}
	ttFocus.Frame()
	if s.sweepResultUI().revealItemIndex != -1 || !ttFocus.Focused(l10n.TR("common.preset_name")) {
		t.Fatalf("revealItemIndex=%d focused=%v", s.sweepResultUI().revealItemIndex, ttFocus.Focused(l10n.TR("common.preset_name")))
	}
	if s.sweepResultUI().recommendCmdExpanded {
		t.Fatal("expected recommendation startup command collapsed by default")
	}
	click(t, ttFocus, l10n.TR("sweep.action.show_command"))
	ttFocus.Frame()
	if !s.sweepResultUI().recommendCmdExpanded {
		t.Fatal("expected recommendation startup command expanded after show_command")
	}
	click(t, ttFocus, l10n.TR("sweep.action.hide_command"))
	ttFocus.Frame()
	if s.sweepResultUI().recommendCmdExpanded {
		t.Fatal("expected recommendation startup command collapsed after hide_command")
	}
}

func TestSweepWithoutThinkingDoesNotReuseHistoricalWinner(t *testing.T) {
	for _, mode := range []string{core.ReasoningModeOff, ""} {
		s := sweepLauncherState()
		rec := buildHeadlessComboSweepRecord()
		rec.ReasoningMode = mode
		if rec.EffectiveRecommendation() != nil || sweepIsRecommendedItem(rec, *rec.Recommendation.Index) {
			t.Fatalf("mode %q kept the historical winner", mode)
		}
		s.sweeps = []core.SweepRecord{rec}
		s.openSweep(rec.ID)
		tt := testUI(func(c *ui.Context) { s.sweepResultView(c) }, 1280, 1600)
		tt.Frame()
		requireTexts(t, tt, l10n.TR("sweep.combo.round1_title"), "38.40 tok/s")
		requireNoTexts(t, tt, l10n.TR("sweep.recommend.title"), l10n.TR("sweep.combo.promoted"), l10n.TR("sweep.recommend.none_title"))
		rec.Recommendation = nil
		if rec.EffectiveRecommendation() != nil {
			t.Fatalf("mode %q recomputed a historical winner", mode)
		}
	}
}

func TestSweepResultReviewRegressions(t *testing.T) {
	s := sweepLauncherState()
	longModel := "Qwen3-8B-Awq-Compatible-Very-Long-Instruct-Checkpoint-Name-Q4_K_M.gguf"
	longEng := "llama-cpp · prism-b10743-adfffbe-cuda"
	comboRec := core.SweepRecord{
		SchemaVersion: 1, ID: "reviewcombo0001", NodeID: core.LocalNodeID, State: core.SweepStateCompleted,
		Bundle: core.SweepBundle, ReasoningMode: core.ReasoningModeOn, SpeedFloorTPS: 25, Mode: core.SweepModeCombo,
		Combo:          &core.SweepCombo{Engines: []string{longEng}, Models: []string{"Lfm2-8B-A1B", longModel}, Promoted: []int{0, 1}, PromotedAt: "2026-12-03T10:00:00Z"},
		Recommendation: &core.SweepRecommendation{Index: ptr(0), Reason: core.SweepReasonOnlyQualified},
		Items: []core.SweepItem{
			{SweepPlanItem: core.SweepPlanItem{Index: 0, Request: core.StandaloneStartRequest{Engine: longEng, Model: "Lfm2-8B-A1B"}, Status: core.SweepItemDone}, Round: 1, ReportPath: "/ws/rep-0"},
			{SweepPlanItem: core.SweepPlanItem{Index: 1, Request: core.StandaloneStartRequest{Engine: longEng, Model: longModel}, Status: core.SweepItemDone}, Round: 1, ReportPath: "/ws/rep-1"},
		},
	}
	s.sweeps = []core.SweepRecord{comboRec}
	s.openSweep(comboRec.ID)
	ttCombo := testUI(func(c *ui.Context) { s.sweepResultView(c) }, 920, 900)
	ttCombo.Frame()
	ttCombo.Frame()
	mdlRect := requireFind(t, ttCombo, longModel)
	ttCombo.ClickAt(mdlRect.X+mdlRect.W/2, mdlRect.Y+mdlRect.H/2)
	ttCombo.Frame()
	if s.sweepResultUI().table.selectedKey != 1 {
		t.Fatalf("clicking truncated model name did not expand row #2: selectedKey=%v", s.sweepResultUI().table.selectedKey)
	}
	requireRole(t, ttCombo, ui.RoleTable, l10n.TR("sweep.combo.round1_title"))
	requireRole(t, ttCombo, ui.RoleColumnHeader, l10n.TR("sweep.table.col.peak_memory"))
	requireRole(t, ttCombo, ui.RoleRow, "#2")
	if btn := requireRole(t, ttCombo, ui.RoleButton, l10n.Tf(l10n.LanguageZhHans, "sweep.action.collapse_row", "index", 2)); !btn.Expanded {
		t.Fatalf("expanded row toggle missing Expanded state: %+v", btn)
	}
	for _, nav := range []struct {
		key  ui.Key
		want any
	}{{ui.KeyUp, 0}, {ui.KeyDown, 1}, {ui.KeyHome, 0}, {ui.KeyEnd, 1}} {
		ttCombo.Key(0, nav.key)
		ttCombo.Frame()
		if s.sweepResultUI().table.selectedKey != nav.want {
			t.Fatalf("key %v selectedKey=%v, want %v", nav.key, s.sweepResultUI().table.selectedKey, nav.want)
		}
	}

	failState := sweepLauncherState()
	failRec := sweepResultFixture()
	failRec.ID, failRec.Items, failRec.Recommendation = "allfailed000001", []core.SweepItem{failRec.Items[2]}, &core.SweepRecommendation{}
	failRec.Items[0].Index = 0
	failState.sweeps = []core.SweepRecord{failRec}
	failState.openSweep(failRec.ID)
	ttFail := testUI(func(c *ui.Context) { failState.sweepResultView(c) }, 1080, 900)
	ttFail.Frame()
	requireTexts(t, ttFail, "OOM")

	runRec := sweepResultFixture()
	runRec.ID, runRec.State, runRec.Recommendation = "compactmetric01", core.SweepStateRunning, nil
	failState.sweeps = []core.SweepRecord{runRec}
	failState.openSweep(runRec.ID)
	ttCompact := testUI(func(c *ui.Context) { failState.sweepResultView(c) }, 640, 900)
	ttCompact.Frame()
	requireTexts(t, ttCompact, sweepSpeedTitleFor(nil, core.SweepDisplayMetric(runRec)))

	singleRec := sweepResultFixture()
	singleRec.ID, singleRec.Base.Engine, singleRec.Hardware.EngineVersion = "singleengver001", longEng, "prism-b10743-adfffbe"
	if got := sweepMachineHardwareSummaryForRecord(l10n.LanguageZhHans, singleRec); strings.Contains(got, "prism-b10743-adfffbe") {
		t.Fatalf("single-engine summary duplicated embedded EngineVersion: %q", got)
	}
	failState.sweeps = []core.SweepRecord{singleRec}
	failState.openSweep(singleRec.ID)
	ttSingle := testUI(func(c *ui.Context) { failState.sweepResultView(c) }, 1080, 900)
	ttSingle.Frame()
	requireNoTexts(t, ttSingle, l10n.Tf(l10n.LanguageZhHans, "sweep.hw.engine_version", "version", "prism-b10743-adfffbe"))
}
