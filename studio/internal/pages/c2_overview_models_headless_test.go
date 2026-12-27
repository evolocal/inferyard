package pages

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

const (
	c2Snap16G14Free = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4","logical_cpus":10,"memory_total_bytes":17179869184,"memory_available_bytes":15032385536,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4","memory_total_bytes":17179869184}]}}}`
	c2Snap64G22Free = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M5 Pro","logical_cpus":14,"memory_total_bytes":68719476736,"memory_available_bytes":23622320128,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M5 Pro","memory_total_bytes":68719476736}]}}}`
	c2Snap64G2Free  = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M5 Pro","logical_cpus":14,"memory_total_bytes":68719476736,"memory_available_bytes":2147483648,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M5 Pro","memory_total_bytes":68719476736}]}}}`
)

func TestC2DefaultPickerPrefersRunnableModelOverOversized(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	huge := core.ModelAsset{
		Name: "Oversized-27B-Q8_0.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(27) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Oversized-27B-Q8_0.gguf",
	}
	small := core.ModelAsset{
		Name: "Runnable-4B-Q4_K_M.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(3) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Runnable-4B-Q4_K_M.gguf",
	}
	doneAt := "2026-12-25T10:00:00Z"

	s := newLOCA24TestState("overview", []core.EngineAsset{eng}, []core.ModelAsset{huge, small}, c2Snap16G14Free)

	s.downloads = []core.DownloadTask{{
		TaskId: "dl-huge", Kind: "model", State: "done",
		DisplayName: huge.Name, OutName: huge.Name, FinishedAt: &doneAt,
	}}

	cand, ok := s.overviewPreferredLocalModel()
	t2Assert(t, ok && cand.model.Name == small.Name, "Overview preferred local model = %q, want runnable %q", cand.model.Name, small.Name)

	s.openServiceParamsDrawerForNew()
	t2Assert(t, s.serviceParams.open && s.serviceParams.model == small.Name, "Launch drawer defaulted to %q, want runnable %q", s.serviceParams.model, small.Name)

	tt := renderThemed(s.view, 1280, 1400)
	defer tt.Close()
	startBtn := requireRole(t, tt, ui.RoleButton, tr("common.action.start_service"))
	t2Assert(t, !startBtn.Disabled, "Default launch picker must not land on a disabled Start button")
}

func TestC2LaunchDrawerThreeKeySelfRescueAndHonestMemory(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	med := core.ModelAsset{
		Name: "Qwen3-14B-Q4_K_M.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(10) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-14B-Q4_K_M.gguf",
	}
	tiny := core.ModelAsset{
		Name: "Qwen3-1.7B-Q4_K_M.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(1) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-1.7B-Q4_K_M.gguf",
	}
	huge := core.ModelAsset{
		Name: "Oversized-27B-Q8_0.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(27) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Oversized-27B-Q8_0.gguf",
	}

	t.Run("runnable_after_stop_surfaces_all_3_self_rescue_actions_and_never_says_ample", func(t *testing.T) {
		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{med, tiny}, c2Snap64G22Free)
		heavySvc := runningStandaloneSvc("svc-heavy", "Other-24B.gguf", eng.Name, "llama-cpp", 8192, 48857)
		heavySvc.EstimatedMemoryGB = 18.0
		s.managedServices = []core.EngineState{heavySvc}

		s.openServiceParamsDrawerForModelEngine(med, eng.Name)
		s.serviceParams.contextPreset = "32768"
		s.serviceParams.customContext = "32768"

		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		allText := strings.Join(tt.Texts(), "\n")
		t2Assert(t, !strings.Contains(allText, "内存充足"), "Launch drawer must NEVER display '内存充足' when LiveLaunchability != RunnableNow; got %q", allText)
		requireTexts(t, tt,
			tr("common.memory_status.runnable_after_stop"),
			tr("models.launch.rescue.title"),
			tr("models.launch.rescue.switch_lighter"),
			trf("models.launch.rescue.lower_context", "context", "4K"),
		)
		stopLbl := trf("models.launch.rescue.stop_services", "gb", formatMemoryGiB(18.0))
		requireRole(t, tt, ui.RoleButton, stopLbl)

		overlayClickSettle(t, tt, trf("models.launch.rescue.lower_context", "context", "4K"))
		t2Assert(t, s.serviceParams.contextPreset == "4096", "Lower context action expected 4096, got %q", s.serviceParams.contextPreset)

		overlayClickSettle(t, tt, tr("models.launch.rescue.switch_lighter"))
		t2Assert(t, s.serviceParams.model == tiny.Name, "Switch lighter model expected %q, got %q", tiny.Name, s.serviceParams.model)
		t2Assert(t, !requireRole(t, tt, ui.RoleButton, tr("common.action.start_service")).Disabled, "Start must be enabled after switching to lighter runnable model")

		s.serviceParams.model = med.Name
		settleFrames(tt)
		overlayClickSettle(t, tt, stopLbl)
		t2Assert(t, len(s.managedServices) == 0, "Expected running service to be stopped by self-rescue action")
		t2Assert(t, !requireRole(t, tt, ui.RoleButton, tr("common.action.start_service")).Disabled, "Start must become enabled after reclaiming managed service memory")
	})

	t.Run("no_managed_services_offers_force_launch_escape_hatch_and_never_says_ample", func(t *testing.T) {
		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{huge, tiny}, c2Snap16G14Free)
		s.openServiceParamsDrawerForModelEngine(huge, eng.Name)
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		allText := strings.Join(tt.Texts(), "\n")
		t2Assert(t, !strings.Contains(allText, "内存充足"), "Must NEVER display '内存充足' when model exceeds hardware budget")
		requireTexts(t, tt,
			tr("common.memory_status.exceeds_hardware_budget"),
			tr("models.launch.rescue.switch_lighter"),
			tr("models.launch.rescue.force_launch"),
		)
		t2Assert(t, requireRole(t, tt, ui.RoleButton, tr("common.action.start_service")).Disabled, "Primary Start stays disabled when exceeding budget")
		t2Assert(t, !requireRole(t, tt, ui.RoleButton, tr("models.launch.rescue.force_launch")).Disabled, "Secondary force-launch escape hatch should be clickable")
	})

	t.Run("catalog_cards_never_display_ample_when_live_free_is_insufficient", func(t *testing.T) {
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, nil, c2Snap64G2Free)
		s.markModelsTabManual(modelsTabDownloadable)
		s.modelLibrary.catalogQuery = "Qwen3"
		tt := renderThemed(s.view, 1440, 1600)
		defer tt.Close()

		allText := strings.Join(tt.Texts(), "\n")
		t2Assert(t, !strings.Contains(allText, "内存充足"), "Catalog must NEVER display '内存充足' when live free is 2 GiB")
	})

	t.Run("launch_drawer_rich_model_picker_groups_runnable_first_and_selects", func(t *testing.T) {
		s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{huge, tiny}, c2Snap16G14Free)
		s.openServiceParamsDrawerForNew()
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()

		clickMatchedRole(t, tt, ui.RolePopUpButton, tr("common.model"), true)
		settleMotion(tt)
		requireTexts(t, tt,
			trf("common.model_picker.group_runnable", "count", 1),
			trf("common.model_picker.group_constrained", "count", 1),
			tiny.Name,
			huge.Name,
		)

		runR := requireRole(t, tt, ui.RoleListItem, tiny.Name).Bounds
		conR := requireRole(t, tt, ui.RoleListItem, huge.Name).Bounds
		t2Assert(t, runR.Y < conR.Y, "Expected runnable option above constrained: runnable=%+v constrained=%+v", runR, conR)

		clickMatchedRole(t, tt, ui.RoleListItem, huge.Name, true)
		settleFrames(tt)
		t2Assert(t, s.serviceParams.model == huge.Name, "Expected picker selection %q, got %q", huge.Name, s.serviceParams.model)
		requireTexts(t, tt, tr("models.launch.rescue.title"), tr("models.launch.rescue.switch_lighter"))
	})
}

func TestC2OverviewWorkbenchAndExplicitLocalDirModal(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	mod := core.ModelAsset{
		Name: "Gemma-4-E4B-it-Q4_K_M.gguf", Format: "gguf", Available: true,
		SizeBytes: ptr(int64(4) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Gemma-4-E4B-it-Q4_K_M.gguf",
	}
	s := newLOCA24TestState("overview", []core.EngineAsset{eng}, []core.ModelAsset{mod}, c2Snap64G22Free)
	tt := renderThemed(s.view, 1740, 1100)
	defer tt.Close()

	leftEl := requireFind(t, tt, mod.Name)
	linkBtn := requireRole(t, tt, ui.RoleButton, tr("models.action.add_model_dir"))
	t2Assert(t, tr("models.action.add_model_dir") == "关联本地目录", "Expected explicit ZH label 关联本地目录, got %q", tr("models.action.add_model_dir"))
	t2Assert(t, linkBtn.Bounds.X > leftEl.X+leftEl.W, "At 1740px wide, Overview workbench secondary column should sit to the right of primary: left=%+v linkBtn=%+v", leftEl, linkBtn.Bounds)
	requireTexts(t, tt, tr("models.overview.assets_heading"), trf("common.memory_status.bar_live_free_summary", "free", "22.0"))

	overlayClickSettle(t, tt, tr("models.action.add_model_dir"))
	t2Assert(t, s.modelLibrary.linkLocalDirOpen, "Clicking 关联本地目录 must open local dir modal")
	requireTexts(t, tt,
		tr("models.link_dir.title"),
		tr("models.link_dir.readonly_badge"),
		tr("models.link_dir.notice"),
		tr("models.link_dir.footer_note"),
	)
	overlayClickSettle(t, tt, tr("common.cancel"))
	t2Assert(t, !s.modelLibrary.linkLocalDirOpen, "Cancel must close local dir modal")
}

func TestC2Models400pxGridQuantAndEnginesWideTwoCol(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("model_card_grid_columns_at_1140_1230_and_1740", func(t *testing.T) {
		check := func(contentW float32, want int) {
			t.Helper()
			var got int
			tt := renderThemed(func() {
				withContainerWidthHint(contentW, func() {
					got = modelCardGridColumns(6)
				})
			}, int(contentW), 200)
			tt.Close()
			t2Assert(t, got == want, "modelCardGridColumns(6) at contentW=%.0f = %d, want %d", contentW, got, want)
		}
		check(842, 1)
		check(880, 1)
		check(932, 2)
		check(1260, 2)
		check(1380, 3)
		check(1442, 3)
	})

	t.Run("installed_models_preserve_quant_and_live_search_without_rebuild", func(t *testing.T) {
		eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
		gemma := core.ModelAsset{
			Name: "Gemma-4-E4B-it-Q4_K_M.gguf", Format: "gguf", Available: true,
			SizeBytes: ptr(int64(4) << 30), Path: "/models/Gemma-4-E4B-it-Q4_K_M.gguf",
		}
		qwen := core.ModelAsset{
			Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true,
			SizeBytes: ptr(int64(640) << 20), Path: "/models/Qwen3-0.6B-Q8_0.gguf",
		}
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{gemma, qwen}, c2Snap64G22Free)
		s.markModelsTabManual(modelsTabInstalled)

		tt := renderThemed(s.view, 1140, 1200)
		defer tt.Close()

		requireTexts(t, tt, "Q4_K_M", "Q8_0", tr("models.action.add_model_dir"))

		replaceTextBoxInput(t, tt, tr("models.search.installed_placeholder"), "Qwen3-0.6B", true)
		t2Assert(t, s.modelLibrary.installedQuery == "Qwen3-0.6B", "installedQuery = %q, want Qwen3-0.6B", s.modelLibrary.installedQuery)
		requireTexts(t, tt, qwen.Name)
		requireNoTexts(t, tt, gemma.Name)
	})

	t.Run("engines_wide_two_col_and_compact_single_col", func(t *testing.T) {
		engs := []core.EngineAsset{
			{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"},
			{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx"},
		}
		s := newLOCA24TestState("engines", engs, nil, c2Snap64G22Free)
		s.device.Snapshot = json.RawMessage(c2Snap64G22Free)

		ttWide := renderThemed(s.view, 1740, 1100)
		defer ttWide.Close()
		rLlamaW := requireFind(t, ttWide, "llama.cpp")
		rMlxW := requireFind(t, ttWide, "mlx-lm")
		t2Assert(t, math.Abs(float64(rLlamaW.Y-rMlxW.Y)) <= 4 && rMlxW.X > rLlamaW.X+200,
			"At 1740px wide, Engines should render 2 columns side-by-side: llama=%+v mlx=%+v", rLlamaW, rMlxW)

		ttCompact := renderThemed(s.view, 1140, 1100)
		defer ttCompact.Close()
		rLlamaC := requireFind(t, ttCompact, "llama.cpp")
		rMlxC := requireFind(t, ttCompact, "mlx-lm")
		t2Assert(t, rMlxC.Y > rLlamaC.Y+20 && math.Abs(float64(rLlamaC.X-rMlxC.X)) <= 4,
			"At 1140px compact, Engines should collapse to 1 column: llama=%+v mlx=%+v", rLlamaC, rMlxC)
	})

	t.Run("catalog_non_memory_incompatible_never_claims_exceeds_hardware_budget", func(t *testing.T) {
		nonMemFit := mdlCatFit{
			Level:        "incompatible",
			MemUsedBytes: int64(51) * (1 << 30) / 10,
			MemCapBytes:  int64(48 * float64(1<<30)),
			MemRatio:     5.1 / 48.0,
		}
		nonMemAssess := core.DualLayerMemoryAssessment{
			Hardware: core.HardwareFit{Known: true, Fits: true, Status: core.HardwareFitOptimal, CapGB: 48, EstimatedGB: 5.1},
			Live:     core.LiveLaunchability{Known: false, Status: core.LiveLaunchUnknown},
		}
		ttIncompat := renderThemed(func() {
			renderCatalogCardFitBar(nonMemFit, nonMemAssess, false, nil)
		}, 420, 100)
		defer ttIncompat.Close()
		requireTexts(t, ttIncompat, tr("models.catalog.fit.incompatible"))
		requireNoTexts(t, ttIncompat, tr("common.memory_status.exceeds_hardware_budget"), tr("models.catalog.live_status.download_exceeds_hardware_budget"))

		overFit := mdlCatFit{
			Level:        "incompatible",
			MemUsedBytes: int64(54 * float64(1<<30)),
			MemCapBytes:  int64(48 * float64(1<<30)),
			MemRatio:     1.0,
		}
		overAssess := core.DualLayerMemoryAssessment{
			Hardware: core.HardwareFit{Known: true, Fits: false, Status: core.HardwareFitExceeds, CapGB: 48, EstimatedGB: 54},
			Live:     core.LiveLaunchability{Known: true, Status: core.LiveLaunchExceedsHardwareBudget, EstimatedGB: 54},
		}
		ttOver := renderThemed(func() {
			renderCatalogCardFitBar(overFit, overAssess, false, nil)
		}, 420, 100)
		defer ttOver.Close()
		requireTexts(t, ttOver, tr("models.catalog.live_status.download_exceeds_hardware_budget"))
	})
}

func TestVisualGridRowHeightAndBaselineParity(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	t.Run("engines_2x2_mixed_update_badges_equal_card_heights_and_baselines", func(t *testing.T) {
		engs := []core.EngineAsset{
			{Name: "llama-cpp-b12368", Family: "llama-cpp", Distribution: "prismml", Backend: "metal", Version: "b12368", Path: "/engines/llama-1"},
			{Name: "llama-cpp-b12300", Family: "llama-cpp", Distribution: "prismml", Backend: "metal", Version: "b12300", Path: "/engines/llama-2"},
			{Name: "mlx-lm-0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx-1"},
			{Name: "mlx-lm-0.31.0", Family: "mlx-lm", Backend: "metal", Version: "0.31.0", Path: "/engines/mlx-2"},
			{Name: "omlx-0.8.7", Family: "omlx", Backend: "metal", Version: "0.8.7", Path: "/engines/omlx-1"},
			{Name: "omlx-0.8.5", Family: "omlx", Backend: "metal", Version: "0.8.5", Path: "/engines/omlx-2"},
			{Name: "vllm-0.35.0", Family: "vllm", Backend: "metal", Version: "0.35.0", Path: "/engines/vllm-1"},
		}
		for _, sz := range [][2]int{{1400, 900}, {1740, 1100}} {
			s := newLOCA24TestState("engines", engs, nil, c2Snap64G22Free)
			s.device.Snapshot = json.RawMessage(c2Snap64G22Free)
			s.engineUpdates = map[string]core.EngineUpdateInfo{
				"llama-cpp-b12368": {Family: "llama-cpp", HasUpdate: true, LatestVersion: "b12397"},
				"omlx-0.8.7":       {Family: "omlx", HasUpdate: true, LatestVersion: "0.8.9"},
			}
			tt := renderThemed(s.view, sz[0], sz[1])
			cLlama := requireRole(t, tt, ui.RoleGroup, "llama.cpp").Bounds
			cMlx := requireRole(t, tt, ui.RoleGroup, "mlx-lm").Bounds
			cOmlx := requireRole(t, tt, ui.RoleGroup, "oMLX").Bounds
			cVllm := requireRole(t, tt, ui.RoleGroup, "vLLM").Bounds

			t2Assert(t, math.Abs(float64(cLlama.W-cMlx.W)) <= 1 && math.Abs(float64(cLlama.H-cMlx.H)) <= 1 && math.Abs(float64(cLlama.Y-cMlx.Y)) <= 1,
				"width=%d row1 engines must match size/Y: llama=%+v mlx=%+v", sz[0], cLlama, cMlx)
			t2Assert(t, math.Abs(float64(cOmlx.W-cVllm.W)) <= 1 && math.Abs(float64(cOmlx.H-cVllm.H)) <= 1 && math.Abs(float64(cOmlx.Y-cVllm.Y)) <= 1,
				"width=%d row2 engines must match size/Y: omlx=%+v vllm=%+v", sz[0], cOmlx, cVllm)

			leftGap := cOmlx.Y - (cLlama.Y + cLlama.H)
			rightGap := cVllm.Y - (cMlx.Y + cMlx.H)
			t2Assert(t, math.Abs(float64(leftGap-rightGap)) <= 1,
				"width=%d row gaps must match: left=%.1f right=%.1f", sz[0], leftGap, rightGap)

			bLlama := requireRole(t, tt, ui.RoleButton, trf("models.engine.action.supported_models_label", "name", "llama.cpp")).Bounds
			bMlx := requireRole(t, tt, ui.RoleButton, trf("models.engine.action.supported_models_label", "name", "mlx-lm")).Bounds
			bOmlx := requireRole(t, tt, ui.RoleButton, trf("models.engine.action.supported_models_label", "name", "oMLX")).Bounds
			bVllm := requireRole(t, tt, ui.RoleButton, trf("models.engine.action.supported_models_label", "name", "vLLM")).Bounds
			t2Assert(t, math.Abs(float64(bLlama.Y-bMlx.Y)) <= 1,
				"width=%d row1 action buttons must share baseline: llama=%+v mlx=%+v", sz[0], bLlama, bMlx)
			t2Assert(t, math.Abs(float64(bOmlx.Y-bVllm.Y)) <= 1,
				"width=%d row2 action buttons must share baseline: omlx=%+v vllm=%+v", sz[0], bOmlx, bVllm)

			if sz[0] == 1400 {
				clickMatchedRole(t, tt, ui.RoleButton, trf("models.engine.expand_versions_label", "name", "llama.cpp", "count", "2"), true)
				settleMotion(tt)
				expLlama := requireRole(t, tt, ui.RoleGroup, "llama.cpp").Bounds
				expMlx := requireRole(t, tt, ui.RoleGroup, "mlx-lm").Bounds
				expOmlx := requireRole(t, tt, ui.RoleGroup, "oMLX").Bounds
				expVllm := requireRole(t, tt, ui.RoleGroup, "vLLM").Bounds
				t2Assert(t, expLlama.H > expMlx.H+20, "expanded llama.cpp should stay taller than collapsed mlx-lm without stretching empty space: llama=%+v mlx=%+v", expLlama, expMlx)
				t2Assert(t, math.Abs(float64(expOmlx.H-expVllm.H)) <= 1, "unexpanded row2 must remain equal height when row1 expands: omlx=%+v vllm=%+v", expOmlx, expVllm)
			}
			tt.Close()
		}
	})

	t.Run("installed_models_3col_mixed_running_state_equal_card_heights", func(t *testing.T) {
		eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
		models := []core.ModelAsset{
			{Name: "Demo-Dir-Model", Format: "directory", Available: true, SizeBytes: ptr(int64(111)), ContextLength: ptr(int64(32768)), Path: "/models/Demo-Dir-Model"},
			{Name: "Demo-LongCtx-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(239)), ContextLength: ptr(int64(262144)), Path: "/models/Demo-LongCtx-Q4_K_M.gguf"},
			{Name: "Demo-Small-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(237)), ContextLength: ptr(int64(32768)), Path: "/models/Demo-Small-Q4_K_M.gguf"},
		}
		s := newLOCA24TestState("models", []core.EngineAsset{eng}, models, c2Snap64G22Free)
		s.managedServices = []core.EngineState{runningStandaloneSvc("svc-long", models[1].Name, eng.Name, "llama-cpp", 8192, 48857)}
		s.markModelsTabManual(modelsTabInstalled)

		tt := renderThemed(s.view, 1740, 1100)
		defer tt.Close()

		c0 := requireRole(t, tt, ui.RoleGroup, models[0].Name).Bounds
		c1 := requireRole(t, tt, ui.RoleGroup, models[1].Name).Bounds
		c2 := requireRole(t, tt, ui.RoleGroup, models[2].Name).Bounds
		t2Assert(t, math.Abs(float64(c0.W-c1.W)) <= 1 && math.Abs(float64(c0.W-c2.W)) <= 1, "3-col model cards must share width: %+v %+v %+v", c0, c1, c2)
		t2Assert(t, math.Abs(float64(c0.H-c1.H)) <= 1 && math.Abs(float64(c0.H-c2.H)) <= 1 && math.Abs(float64(c0.Y-c1.Y)) <= 1 && math.Abs(float64(c0.Y-c2.Y)) <= 1,
			"3-col model cards must share height and top Y: %+v %+v %+v", c0, c1, c2)
	})

	t.Run("output_reference_side_by_side_equal_heights", func(t *testing.T) {
		tt := renderThemed(func() {
			withContainerWidthHint(820, func() {
				renderOutputReferenceSideBySide(
					"geom-diff-test",
					"line 1\nline 2\nline 3\nline 4\nline 5\nline 6",
					"short expected",
					true,
					design.StateDanger,
					nil, nil,
				)
			})
		}, 840, 400)
		defer tt.Close()
		rResp := requireRole(t, tt, ui.RoleGroup, tr("detail.case_drawer.response_title")).Bounds
		rExp := requireRole(t, tt, ui.RoleGroup, tr("detail.case_drawer.expected_title")).Bounds
		t2Assert(t, math.Abs(float64(rResp.H-rExp.H)) <= 1 && math.Abs(float64(rResp.Y-rExp.Y)) <= 1,
			"side-by-side response and reference cards must share height/Y: resp=%+v exp=%+v", rResp, rExp)
	})

	t.Run("new_task_unselected_engine_and_disabled_model_pickers_equal_height", func(t *testing.T) {
		eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
		s := newLOCA24TestState("benchmarks", []core.EngineAsset{eng}, nil, c2Snap64G22Free)
		s.engine, s.model = "", ""
		tt := renderThemed(func() {
			withContainerWidthHint(1100, func() {
				_, _, _, _ = s.renderCandidateEngineModelPicker()
			})
		}, 1200, 400)
		defer tt.Close()

		engPop := requireRole(t, tt, ui.RolePopUpButton, tr("common.engine")).Bounds
		mdlPop := requireRole(t, tt, ui.RolePopUpButton, tr("dashboard.candidate.model")).Bounds
		t2Assert(t, math.Abs(float64(engPop.H-mdlPop.H)) <= 1 && math.Abs(float64(engPop.Y-mdlPop.Y)) <= 1,
			"unselected engine and disabled model pickers must share height/Y: eng=%+v mdl=%+v", engPop, mdlPop)
	})
}

func TestReclaimRunningServicesForLaunchBatchAndTargeted(t *testing.T) {
	t.Run("remote_stops_every_unique_id_in_one_work", func(t *testing.T) {
		s := readyState("models")
		s.ctx = context.Background()
		s.nodes.activeID = "node-a"
		s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-a", DisplayName: "Remote A"}, Online: true}}
		stopped := make(chan string, 4)
		s.nodes.stopTargetServiceFn = func(_ context.Context, nodeID, sid string) (core.EngineState, *core.ApiError) {
			stopped <- nodeID + "/" + sid
			return core.EngineState{State: "stopped"}, nil
		}
		s.reclaimRunningServicesForLaunch([]string{"svc-a", "svc-b", "svc-a"})
		var got []string
		deadline := time.After(2 * time.Second)
		for len(got) < 2 {
			select {
			case item := <-stopped:
				got = append(got, item)
			case <-deadline:
				t.Fatalf("timed out waiting for remote stops, got %v", got)
			}
		}
		want := []string{"node-a/svc-a", "node-a/svc-b"}
		if !slices.Equal(got, want) {
			t.Fatalf("remote stopped = %v, want %v", got, want)
		}
	})

	t.Run("local_targeted_reclaim_keeps_unselected_services", func(t *testing.T) {
		s := readyState("models")
		s.managedServices = []core.EngineState{
			{ServiceID: "svc-a", ModelName: "A", EngineName: "llama", State: "running"},
			{ServiceID: "svc-keep", ModelName: "B", EngineName: "llama", State: "running"},
		}
		s.reclaimRunningServicesForLaunch([]string{"svc-a"})
		if len(s.managedServices) != 1 || s.managedServices[0].ServiceID != "svc-keep" {
			t.Fatalf("expected only svc-keep to remain, got %+v", s.managedServices)
		}
	})
}
