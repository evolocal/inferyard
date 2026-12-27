package pages

import (
	"encoding/json"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func rdRenderShell(t *testing.T, s *viewState, w, h int, dark bool) *ui.Tester {
	t.Helper()
	s.themeMode = pick(dark, core.ThemeDark, core.ThemeLight)
	s.initSidebarWidth = sidebar.DefaultLeftWidth
	var view func()
	s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
	tt := ui.NewTesterWith(view, float32(w), float32(h), ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	t.Cleanup(tt.Close)
	tt.SetDark(dark)
	tt.Frame()
	advanceSettle(tt, time.Second)
	return tt
}

func rdCapture(t *testing.T, tt *ui.Tester, name string, w, h int) {
	t.Helper()
	img := tt.Image()
	if img == nil || img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatalf("%s: bad image bounds %v, want %dx%d", name, img, w, h)
	}
	if strings.TrimSpace(strings.Join(tt.Texts(), " ")) == "" {
		t.Fatalf("%s: rendered frame has empty text", name)
	}
	dir := strings.TrimSpace(os.Getenv("INFERYARD_DUMP_REDESIGN_PNG_DIR"))
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	outPath := filepath.Join(dir, name)
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatalf("create %s: %v", outPath, err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatalf("encode %s: %v", outPath, err)
	}
	t.Logf("PNG %s (%dx%d)", outPath, w, h)
}

func rdNonZero(t *testing.T, label string, r ui.Rect) ui.Rect {
	t.Helper()
	if r.W <= 0 || r.H <= 0 {
		t.Fatalf("zero/broken geometry for %q: %+v", label, r)
	}
	return r
}

func rdSeedOverviewState() (*viewState, core.ModelAsset) {
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	mod := core.ModelAsset{Name: "Gemma-4-E4B-IT-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Gemma-4-E4B-IT-Q4_K_M.gguf"}
	s := newLOCA24TestState("overview", []core.EngineAsset{eng}, []core.ModelAsset{mod}, c2Snap64G22Free)
	benchTk, benchProg := c1RunningBenchmarkWithTiming()
	s.tasks, s.runProgress = []core.RunTask{benchTk}, benchProg
	return s, mod
}

func rdSeedModelsState() (*viewState, []core.ModelAsset) {
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	models := []core.ModelAsset{
		{Name: "Qwen3.5-35B-A3B-UD-Q4_K_XL.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(21) << 30), ContextLength: ptr(int64(65536)), Path: "/models/Qwen3.5-35B-A3B-UD-Q4_K_XL.gguf"},
		{Name: "Gemma-4-E4B-IT-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Gemma-4-E4B-IT-Q4_K_M.gguf"},
		{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"},
		{Name: "SmolLM2-135M-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(150) << 20), ContextLength: ptr(int64(8192)), Path: "/models/SmolLM2-135M-Q8_0.gguf"},
	}
	s := newLOCA24TestState("models", []core.EngineAsset{eng}, models, c2Snap64G22Free)
	s.markModelsTabManual(modelsTabInstalled)
	return s, models
}

func rdSeedRunningServicesFixture(t *testing.T, w, h float32) *clientsFixture {
	t.Helper()
	f := c3SeedClientsFixture(t, w, h)
	f.s.themeMode = core.ThemeLight
	f.s.device.Snapshot = json.RawMessage(c2Snap64G22Free)
	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 8192, 8081)
	svc.Endpoint, svc.EstimatedMemoryGB = "http://127.0.0.1:8081", 6.2
	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.s.recentServices = []core.ServicePreset{{
		NodeID: core.LocalNodeID, Model: "Qwen3-8B-Q4.gguf", Engine: "llama.cpp · Metal",
		PresetName: "32K-Q8", ContextSize: 32768, LastStartedAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	}}
	f.focus(t, "running services with merged dock")
	return f
}

func TestRedesignDualSizeVisualAndGeometryHeadless(t *testing.T) {
	t.Setenv("MYGO_LOCALE", l10n.LanguageZhHans)
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("01_overview_wide_light", func(t *testing.T) {
		s, mod := rdSeedOverviewState()
		tt := rdRenderShell(t, s, 1740, 950, false)
		requireTexts(t, tt, mod.Name, tr("models.action.add_model_dir"), tr("models.overview.assets_heading"), trf("common.memory_status.bar_live_free_summary", "free", "22.0"), "4/120")
		leftR := rdNonZero(t, mod.Name, requireFind(t, tt, mod.Name))
		linkR := rdNonZero(t, tr("models.action.add_model_dir"), requireRole(t, tt, ui.RoleButton, tr("models.action.add_model_dir")).Bounds)
		pillR := rdNonZero(t, "global active task pill", c1FindButtonWhere(t, tt, "benchmark pill", func(n string) bool { return strings.Contains(n, "4/120") }).Bounds)
		if linkR.X <= leftR.X+leftR.W || pillR.X+pillR.W > 260 {
			t.Fatalf("01 overview wide geometry: left=%+v link=%+v pill=%+v", leftR, linkR, pillR)
		}
		ovLocalCard := rdNonZero(t, "overview local card", requireRole(t, tt, ui.RoleGroup, tr("overview.local_ready.heading")).Bounds)
		ovHWCard := rdNonZero(t, "overview hw card", requireRole(t, tt, ui.RoleGroup, tr("device.overview.live_memory_heading")).Bounds)
		if math.Abs(float64(ovLocalCard.Y-ovHWCard.Y)) > 0.5 {
			t.Fatalf("01 overview top cards misaligned: local=%+v hw=%+v", ovLocalCard, ovHWCard)
		}
		t.Logf("01-overview-wide-light: sidebarW=%.0f left=%+v rightLink=%+v pill=%+v", s.shell.EffectiveSidebarWidth(), leftR, linkR, pillR)
		rdCapture(t, tt, "01-overview-wide-light.png", 1740, 950)

		sLive, _ := rdSeedOverviewState()
		svc := runningStandaloneSvc("svc-ov", mod.Name, "llama.cpp · b13712", "llama-cpp", 8192, 8081)
		sLive.managedServices, sLive.engineState = []core.EngineState{svc}, svc
		ttLive := rdRenderShell(t, sLive, 1740, 950, false)
		ovLiveCard := rdNonZero(t, "overview live service card", requireRole(t, ttLive, ui.RoleGroup, tr("services.section.managed")).Bounds)
		ovLiveMemCard := rdNonZero(t, "overview live memory card", requireRole(t, ttLive, ui.RoleGroup, tr("device.overview.live_memory_heading")).Bounds)
		if math.Abs(float64(ovLiveCard.Y-ovLiveMemCard.Y)) > 0.5 {
			t.Fatalf("01 overview running top cards misaligned: live=%+v mem=%+v", ovLiveCard, ovLiveMemCard)
		}
	})

	t.Run("02_and_03_services_running_dock_and_clients_wide_light", func(t *testing.T) {
		f := rdSeedRunningServicesFixture(t, 1740, 950)
		requireTexts(t, f.tt, tr("services.card.clients_dock.title"), tr("services.card.clients_dock.manage_all"), core.LocalGatewayCurrentModel, tr("services.memory_card.title"), "Magpie", "Codex", "Dima", "Pi", "32K-Q8")
		svcR := rdNonZero(t, "Qwen3-8B-Q4.gguf", requireFind(t, f.tt, "Qwen3-8B-Q4.gguf"))
		memR := rdNonZero(t, tr("services.memory_card.title"), requireFind(t, f.tt, tr("services.memory_card.title")))
		magR := rdNonZero(t, "Magpie", requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Magpie")))
		codexR := rdNonZero(t, "Codex", requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Codex")))
		dimaR := rdNonZero(t, "Dima", requireFind(t, f.tt, trf("services.clients.action.details_for", "client", "Dima")))
		if memR.X <= svcR.X+svcR.W || codexR.X <= magR.X || (dimaR.X <= codexR.X && dimaR.Y <= magR.Y) {
			t.Fatalf("02 services wide/dock geometry: svc=%+v mem=%+v mag=%+v codex=%+v dima=%+v", svcR, memR, magR, codexR, dimaR)
		}
		svcCard := rdNonZero(t, "managed service card", requireRole(t, f.tt, ui.RoleGroup, tr("services.section.managed")).Bounds)
		memCard := rdNonZero(t, "live memory card", requireRole(t, f.tt, ui.RoleGroup, tr("services.memory_card.title")).Bounds)
		if math.Abs(float64(svcCard.Y-memCard.Y)) > 0.5 {
			t.Fatalf("02 services top cards misaligned: svc=%+v mem=%+v", svcCard, memCard)
		}
		t.Logf("02-services-running-merged-dock-wide-light: svc=%+v mem=%+v dock(mag=%+v codex=%+v dima=%+v)", svcR, memR, magR, codexR, dimaR)
		rdCapture(t, f.tt, "02-services-running-merged-dock-wide-light.png", 1740, 950)

		click(t, f.tt, tr("services.card.clients_dock.manage_all"))
		f.drain(t, "switch to clients tab")
		click(t, f.tt, trf("services.clients.action.details_for", "client", "Pi"))
		advanceSettle(f.tt, 300*time.Millisecond)
		if f.s.shell.SecondPaneDocked() {
			t.Fatalf("03 wide clients master-detail must stay inline")
		}
		requireTexts(t, f.tt, tr("services.clients.section.installed"), tr("services.clients.detail.title"), tr("services.clients.action.restore"), tr("services.clients.inspector.lossless_hint"), "inferyard launch pi")
		listR := rdNonZero(t, "clients list", requireFind(t, f.tt, tr("services.clients.section.installed")))
		inspR := rdNonZero(t, "clients inspector", requireFind(t, f.tt, tr("services.clients.detail.title")))
		if inspR.X <= listR.X+listR.W {
			t.Fatalf("03 clients inspector must sit right of list: list=%+v insp=%+v", listR, inspR)
		}
		listCard := rdNonZero(t, "clients list card", requireRole(t, f.tt, ui.RoleGroup, tr("services.clients.section.installed")).Bounds)
		inspCard := rdNonZero(t, "clients inspector card", requireRole(t, f.tt, ui.RoleGroup, tr("services.clients.detail.title")).Bounds)
		if math.Abs(float64(listCard.Y-inspCard.Y)) > 0.5 {
			t.Fatalf("03 clients top cards misaligned: list=%+v insp=%+v", listCard, inspCard)
		}
		t.Logf("03-services-clients-master-detail-wide-light: list=%+v insp=%+v", listR, inspR)
		rdCapture(t, f.tt, "03-services-clients-master-detail-wide-light.png", 1740, 950)
	})

	t.Run("04_models_400px_3col_wide_light", func(t *testing.T) {
		s, models := rdSeedModelsState()
		tt := rdRenderShell(t, s, 1740, 950, false)
		requireTexts(t, tt, models[0].Name, models[1].Name, models[2].Name, models[3].Name, "Q4_K_XL", "Q4_K_M", "Q8_0")
		var rects [4]ui.Rect
		for i, m := range models {
			rects[i] = rdNonZero(t, m.Name, requireRole(t, tt, ui.RoleGroup, m.Name).Bounds)
			if rects[i].W < 380 {
				t.Fatalf("04 model card %q too narrow: %+v", m.Name, rects[i])
			}
		}
		if math.Abs(float64(rects[1].Y-rects[0].Y)) > 2 || math.Abs(float64(rects[2].Y-rects[0].Y)) > 2 ||
			rects[0].X+rects[0].W > rects[1].X+1 || rects[1].X+rects[1].W > rects[2].X+1 || rects[3].Y <= rects[0].Y+rects[0].H {
			t.Fatalf("04 expected 3-col top row + row 2: c0=%+v c1=%+v c2=%+v c3=%+v", rects[0], rects[1], rects[2], rects[3])
		}
		t.Logf("04-models-400px-3col-wide-light: c0=%+v c1=%+v c2=%+v c3=%+v", rects[0], rects[1], rects[2], rects[3])
		rdCapture(t, tt, "04-models-400px-3col-wide-light.png", 1740, 950)
	})

	t.Run("05_chat_3col_wide_light", func(t *testing.T) {
		s, _ := t1ChatState(t, []core.ChatSession{
			t1ChatSess("sess-1", "架构评审与性能拆解", 10*time.Minute, t1ChatMsg("u1", "user", "Hi"), t1ChatMsg("a1", "assistant", "Hello")),
			t1ChatSess("sess-2", "Go 并发调试记录", 2*time.Hour, t1ChatMsg("u2", "user", "Help"), t1ChatMsg("a2", "assistant", "Sure")),
		})
		s.managedServices = []core.EngineState{t1ChatLocalSvc("local-1", "Qwen3-8B-Q4_K_M", "qwen3-8b", "http://127.0.0.1:18080", 32768)}
		s.chatStartBlank("svc-local-1")
		tt := rdRenderShell(t, s, 1740, 950, false)
		for _, item := range chatStarterKeys {
			rdNonZero(t, tr(item[0]), requireRole(t, tt, ui.RoleButton, tr(item[0])).Bounds)
		}
		requireTexts(t, tt, tr("chat.starter.tag.everyday"), tr("chat.starter.tag.capability"), tr("chat.params.preset.balanced"))
		histR := rdNonZero(t, "chat history", requireRole(t, tt, ui.RoleHeading, tr("chat.history.title")).Bounds)
		compR := rdNonZero(t, "chat composer", requireFind(t, tt, tr("chat.composer.placeholder")))
		paramsR := rdNonZero(t, "chat params", requireRole(t, tt, ui.RoleHeading, tr("chat.params.title")).Bounds)
		if histR.X >= compR.X || compR.X+compR.W > paramsR.X || compR.W > 820 {
			t.Fatalf("05 chat 3-col geometry: hist=%+v comp=%+v params=%+v", histR, compR, paramsR)
		}
		t.Logf("05-chat-3col-wide-light: hist=%+v comp=%+v params=%+v", histR, compR, paramsR)
		rdCapture(t, tt, "05-chat-3col-wide-light.png", 1740, 950)
	})

	t.Run("06_benchmarks_preflight_suites_wide_light", func(t *testing.T) {
		models := []core.ModelAsset{
			{Name: "Qwen3.5-35B-A3B-UD-Q4_K_XL.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(21 << 30)), ContextLength: ptr(int64(65536)), Path: "/models/qwen35.gguf"},
			{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/qwen3-8b.gguf"},
		}
		s := newRegistryState("benchmarks", []core.EngineAsset{t3LlamaEng}, models)
		s.device.Snapshot = json.RawMessage(c2Snap64G22Free)
		s.ready.Workspace.Initialized = true
		s.engine, s.model, s.benchFlowOpen, s.task.stage = t3LlamaEng.Name, models[1].Name, true, "prepare_candidate"
		s.agentBench = &agentBenchWorkspace{context: inferyard.DefaultAgentInteractionTier, agentID: "dima"}
		s.progress = &inferyard.WorkspaceProgress{
			NextAction: "prepare_candidate", DevicePreflight: inferyard.ProgressPreflight{Status: "ok", Path: ptr("/ws/device.json")},
			Bundles: []inferyard.BundleProgress{
				{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"},
				{Bundle: inferyard.DefaultBundlePelican, Phase: "candidate_missing"},
				{Bundle: inferyard.DefaultBundleOSOps, Phase: "candidate_missing"},
			},
		}
		s.selectedBundles = map[string]bool{inferyard.DefaultBundleCore: true, inferyard.DefaultBundleOSOps: true}
		tt := rdRenderShell(t, s, 1740, 950, false)
		costTxt := trf("dashboard.cost.selected_summary", "suites", 2, "questions", 150, "min", 11, "max", 22)
		requireTexts(t, tt,
			trf("dashboard.preflight.ready_summary_hw", "hardware", "Apple M5 Pro · 64.00 GiB"),
			inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps,
			trf("dashboard.bundle.meta_count_eta", "questions", 120, "min", 6, "max", 12),
			trf("dashboard.bundle.meta_single_eta", "questions", 1, "min", 1, "max", 2),
			trf("dashboard.bundle.meta_count_eta", "questions", 30, "min", 5, "max", 10),
			costTxt,
		)
		requireNoTexts(t, tt, "3 / 6", tr("dashboard.progress.row_label"))
		pfR := rdNonZero(t, "preflight", requireFind(t, tt, tr("dashboard.preflight.expand")))
		coreR := rdNonZero(t, "zh-core", requireFind(t, tt, inferyard.DefaultBundleCore))
		costR := rdNonZero(t, "cost summary", requireFind(t, tt, costTxt))
		t.Logf("06-benchmarks-preflight-suites-wide-light: preflight=%+v zhCore=%+v costBar=%+v", pfR, coreR, costR)
		rdCapture(t, tt, "06-benchmarks-preflight-suites-wide-light.png", 1740, 950)
	})

	t.Run("07_run_detail_rule_breakdown_wide_light", func(t *testing.T) {
		s := readyState("benchmarks")
		started := time.Now().UTC().Add(-45 * time.Second).Format(time.RFC3339Nano)
		s.detailID = "task-live-redesign"
		s.detail = &core.RunTaskDetail{
			Task: core.RunTask{TaskId: "task-live-redesign", State: "running", ModelName: "Qwen3-8B-Q4_K_M.gguf", EngineName: "llama.cpp", Bundle: ptr("zh-core"), StartedAt: &started},
			Progress: &core.RunProgress{
				Done: 2, Total: ptr(int64(10)), CurrentCaseId: ptr("zh-math-03"), CanSkipCurrentCase: true,
				Cases: []core.CaseProgress{
					{CaseId: "zh-math-01", State: "completed", QualityState: ptr("pass"), DurationMs: ptr(8000.0)},
					{
						CaseId: "zh-math-02", State: "completed", QualityState: ptr("fail"), DurationMs: ptr(12000.0),
						Prompt: ptr("仓库有 9 排货架，每排 15 箱货物，共计多少箱？"), Response: ptr("根据计算，总计需要搬运 130 箱。"), ReferenceAnswer: ptr("135箱"),
						RuleChecks: []core.RuleCheck{
							{Rule: "valid_format", Label: "输出格式校验", Passed: true},
							{Rule: "numeric_with_unit", Label: "数值与单位校验", Passed: false, Expected: "135箱", Actual: "130", Message: "数值不匹配"},
						},
					},
				},
			},
		}
		tt := rdRenderShell(t, s, 1740, 950, false)
		requireTexts(t, tt, tr("detail.action.skip_case"), trf("detail.timing.avg_case", "duration", "10.0s"), tr("detail.rules.title"), "输出格式校验", "数值与单位校验", "135箱", "130", tr("detail.case_drawer.response_title"), tr("detail.case_drawer.expected_title"))
		if !hasTextContaining(tt, "预计剩余 ~") {
			t.Fatalf("07 expected live ETA badge in run detail")
		}
		skipR := rdNonZero(t, "skip button", requireRole(t, tt, ui.RoleButton, tr("detail.action.skip_case")).Bounds)
		ruleR := rdNonZero(t, "rules heading", requireFind(t, tt, tr("detail.rules.title")))
		if ruleR.X <= skipR.X {
			t.Fatalf("07 run detail expected split inspector right of progress: skip=%+v rules=%+v", skipR, ruleR)
		}
		t.Logf("07-run-detail-rule-breakdown-wide-light: skip=%+v rules=%+v", skipR, ruleR)
		rdCapture(t, tt, "07-run-detail-rule-breakdown-wide-light.png", 1740, 950)

		overlayClickSettle(t, tt, tr("detail.inspector.open_full"))
		respR := rdNonZero(t, "drawer response", requireFind(t, tt, tr("detail.case_drawer.response_title")))
		expR := rdNonZero(t, "drawer expected", requireFind(t, tt, tr("detail.case_drawer.expected_title")))
		if expR.X <= respR.X+100 {
			t.Fatalf("07 case drawer expected side-by-side Output vs Reference: resp=%+v exp=%+v", respR, expR)
		}
		t.Logf("07-case-drawer-side-by-side: resp=%+v exp=%+v", respR, expR)
	})

	t.Run("08_optimize_4dim_whitebox_wide_dark", func(t *testing.T) {
		s := newRegistryState("optimize", []core.EngineAsset{t3LlamaEng}, []core.ModelAsset{t3LlamaModel(32768)})
		rec := t3SweepRecord("sweep-redesign-4dim", []core.SweepItem{
			t3SweepDoneItem(0, "f16", 112, 48.0, 9.0, func(it *core.SweepItem) { it.Request.ContextSize = 8192 }),
			t3SweepDoneItem(1, "q8_0", 110, 72.0, 6.2, func(it *core.SweepItem) { it.Lossy = true; it.Request.ContextSize = 16384 }),
			t3SweepDoneItem(2, "q4_0", 108, 64.0, 4.8, func(it *core.SweepItem) { it.Lossy = true; it.Request.ContextSize = 32768 }),
			{
				SweepPlanItem: core.SweepPlanItem{Index: 3, Status: core.SweepItemRunning, Values: map[core.RunParamField]string{core.RunParamKVCacheType: "q4_1"}, Request: t3LlamaBaseReq},
				LiveProgress: &core.SweepItemLiveProgress{
					ItemIndex: 3, Stage: core.SweepStageBenchmark, CompletedCases: 18, TotalCases: ptr(int64(120)),
					CurrentCaseID: "zh-math-19", CurrentCaseElapsedMS: ptr(int64(14000)), ElapsedMS: 95000, EstimatedRemainingMS: ptr(int64(320000)),
				},
			},
		}, nil)
		rec.State, rec.ReasoningMode = core.SweepStateRunning, core.ReasoningModeOn
		rec.Recommendation = &core.SweepRecommendation{Index: ptr(0), Reason: core.SweepReasonLosslessPreferred, SpeedMetric: core.SweepSpeedOutput}
		s.sweeps = []core.SweepRecord{rec}
		s.openSweepInOptimize(rec.ID)
		tt := rdRenderShell(t, s, 1740, 950, true)

		stageTxt := trf("sweep.live.stage_cases", "stage", tr("sweep.stage.benchmark"), "done", 18, "total", 120)
		requireTexts(t, tt, tr("sweep.pref.recommended"), tr("sweep.pref.fastest"), tr("sweep.pref.lowest_memory"), tr("sweep.pref.largest_context"), trf("sweep.recommend.vs_runner_up", "index", 2), stageTxt, "zh-math-19")
		p0 := rdNonZero(t, "pref recommended", requireFind(t, tt, tr("sweep.pref.recommended")))
		p3 := rdNonZero(t, "pref largest_context", requireFind(t, tt, tr("sweep.pref.largest_context")))
		liveR := rdNonZero(t, "intra-group live stage", requireFind(t, tt, stageTxt))
		if math.Abs(float64(p3.Y-p0.Y)) > 4 || p3.X <= p0.X {
			t.Fatalf("08 4-dim preference switcher should sit on one row: p0=%+v p3=%+v", p0, p3)
		}
		t.Logf("08-optimize-4dim-whitebox-wide-dark: pref0=%+v pref3=%+v intraLive=%+v", p0, p3, liveR)
		rdCapture(t, tt, "08-optimize-4dim-whitebox-wide-dark.png", 1740, 950)
	})

	t.Run("09_launch_self_rescue_wide_dark", func(t *testing.T) {
		eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
		med := core.ModelAsset{Name: "Qwen3-14B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(10) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-14B-Q4_K_M.gguf"}
		tiny := core.ModelAsset{Name: "Qwen3-1.7B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(1) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-1.7B-Q4_K_M.gguf"}
		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{med, tiny}, c2Snap64G22Free)
		heavySvc := runningStandaloneSvc("svc-heavy", "Other-24B.gguf", eng.Name, "llama-cpp", 8192, 48857)
		heavySvc.EstimatedMemoryGB = 18.0
		s.managedServices = []core.EngineState{heavySvc}
		s.openServiceParamsDrawerForModelEngine(med, eng.Name)
		s.serviceParams.contextPreset, s.serviceParams.customContext = "32768", "32768"
		tt := rdRenderShell(t, s, 1740, 950, true)

		stopLbl := trf("models.launch.rescue.stop_services", "gb", formatMemoryGiB(18.0))
		requireTexts(t, tt, tr("common.memory_status.runnable_after_stop"), tr("models.launch.rescue.title"), tr("models.launch.rescue.switch_lighter"), trf("models.launch.rescue.lower_context", "context", "4K"), stopLbl)
		requireNoTexts(t, tt, "内存充足")
		pickerR := rdNonZero(t, "rich model picker", requireRole(t, tt, ui.RolePopUpButton, tr("common.model")).Bounds)
		rescueR := rdNonZero(t, "rescue switch lighter", requireRole(t, tt, ui.RoleButton, tr("models.launch.rescue.switch_lighter")).Bounds)
		stopR := rdNonZero(t, "rescue stop services", requireRole(t, tt, ui.RoleButton, stopLbl).Bounds)
		t.Logf("09-launch-self-rescue-wide-dark: picker=%+v rescueSwitch=%+v rescueStop=%+v", pickerR, rescueR, stopR)
		rdCapture(t, tt, "09-launch-self-rescue-wide-dark.png", 1740, 950)
	})

	t.Run("10_overview_compact_1140", func(t *testing.T) {
		s, mod := rdSeedOverviewState()
		tt := rdRenderShell(t, s, 1140, 820, false)
		requireTexts(t, tt, mod.Name, tr("models.action.add_model_dir"), tr("models.overview.assets_heading"))
		leftR := rdNonZero(t, mod.Name, requireFind(t, tt, mod.Name))
		linkR := rdNonZero(t, tr("models.action.add_model_dir"), requireRole(t, tt, ui.RoleButton, tr("models.action.add_model_dir")).Bounds)
		if linkR.Y <= leftR.Y+leftR.H {
			t.Fatalf("10 compact 1140 overview expected single-column stack: primary=%+v link=%+v", leftR, linkR)
		}
		t.Logf("10-overview-compact-1140: sidebarW=%.0f primary=%+v secondaryLink=%+v", s.shell.EffectiveSidebarWidth(), leftR, linkR)
		rdCapture(t, tt, "10-overview-compact-1140.png", 1140, 820)
	})

	t.Run("11_models_compact_1140_2col", func(t *testing.T) {
		s, models := rdSeedModelsState()
		tt := rdRenderShell(t, s, 1140, 820, false)
		sw := s.shell.EffectiveSidebarWidth()
		if math.Abs(float64(sw-sidebar.DefaultLeftWidth)) > 1 {
			t.Fatalf("11 compact models expected 240px sidebar, got %.1f", sw)
		}
		var rects [4]ui.Rect
		for i, m := range models {
			rects[i] = rdNonZero(t, m.Name, requireRole(t, tt, ui.RoleGroup, m.Name).Bounds)
			if rects[i].W < 380 {
				t.Fatalf("11 compact model card %q too narrow: %+v", m.Name, rects[i])
			}
		}
		if math.Abs(float64(rects[1].Y-rects[0].Y)) > 2 || rects[0].X+rects[0].W > rects[1].X+1 ||
			rects[2].Y <= rects[0].Y+rects[0].H || math.Abs(float64(rects[3].Y-rects[2].Y)) > 2 || rects[2].X+rects[2].W > rects[3].X+1 {
			t.Fatalf("11 expected EXACTLY 2 columns per row: c0=%+v c1=%+v c2=%+v c3=%+v", rects[0], rects[1], rects[2], rects[3])
		}
		t.Logf("11-models-compact-1140-2col: sidebarW=%.0f c0=%+v c1=%+v c2=%+v c3=%+v", sw, rects[0], rects[1], rects[2], rects[3])
		rdCapture(t, tt, "11-models-compact-1140-2col.png", 1140, 820)
	})

	t.Run("12_services_merged_dock_compact_1140", func(t *testing.T) {
		f := rdSeedRunningServicesFixture(t, 1140, 820)
		requireTexts(t, f.tt, tr("services.card.clients_dock.title"), tr("services.memory_card.title"), "Magpie", "Codex", "Dima", "Pi")
		svcR := rdNonZero(t, "Qwen3-8B-Q4.gguf", requireFind(t, f.tt, "Qwen3-8B-Q4.gguf"))
		memR := rdNonZero(t, tr("services.memory_card.title"), requireFind(t, f.tt, tr("services.memory_card.title")))
		if memR.Y <= svcR.Y+svcR.H {
			t.Fatalf("12 compact 1140 services expected Live Memory stacked below service card: svc=%+v mem=%+v", svcR, memR)
		}
		t.Logf("12-services-merged-dock-compact-1140: sidebarW=%.0f svc=%+v mem=%+v", f.s.shell.EffectiveSidebarWidth(), svcR, memR)
		rdCapture(t, f.tt, "12-services-merged-dock-compact-1140.png", 1140, 820)
	})
}
