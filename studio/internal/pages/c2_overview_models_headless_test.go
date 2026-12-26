package pages

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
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
	// Even when the oversized 27G model is first in inventory and recently downloaded,
	// runnable-first selection must pick the runnable-now 3G model instead of landing on a disabled launch.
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

		// Action 2: lower context steps down from 32K to 4K immediately.
		overlayClickSettle(t, tt, trf("models.launch.rescue.lower_context", "context", "4K"))
		t2Assert(t, s.serviceParams.contextPreset == "4096", "Lower context action expected 4096, got %q", s.serviceParams.contextPreset)

		// Action 1: switch to lighter local model switches to runnable-now Tiny model and enables Start.
		overlayClickSettle(t, tt, tr("models.launch.rescue.switch_lighter"))
		t2Assert(t, s.serviceParams.model == tiny.Name, "Switch lighter model expected %q, got %q", tiny.Name, s.serviceParams.model)
		t2Assert(t, !requireRole(t, tt, ui.RoleButton, tr("common.action.start_service")).Disabled, "Start must be enabled after switching to lighter runnable model")

		// Switch back to Medium model and test Action 3: one-click stop running services reclaims memory and enables Start.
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

		// Open rich model picker popover and verify runnable-first group headers + full quant names.
		clickMatchedRole(t, tt, ui.RolePopUpButton, tr("common.model"), true)
		settleMotion(tt)
		requireTexts(t, tt,
			trf("common.model_picker.group_runnable", "count", 1),
			trf("common.model_picker.group_constrained", "count", 1),
			tiny.Name,
			huge.Name,
		)
		// Verify runnable option appears above constrained option.
		runR := requireRole(t, tt, ui.RoleListItem, tiny.Name).Bounds
		conR := requireRole(t, tt, ui.RoleListItem, huge.Name).Bounds
		t2Assert(t, runR.Y < conR.Y, "Expected runnable option above constrained: runnable=%+v constrained=%+v", runR, conR)
		// Selecting oversized model from picker updates selection and triggers 3-key self-rescue.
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

	// 1. Overview workbench 7:5 dual column: local model card on left, assets/link-dir card on right.
	leftEl := requireFind(t, tt, mod.Name)
	linkBtn := requireRole(t, tt, ui.RoleButton, tr("models.action.add_model_dir"))
	t2Assert(t, tr("models.action.add_model_dir") == "关联本地目录", "Expected explicit ZH label 关联本地目录, got %q", tr("models.action.add_model_dir"))
	t2Assert(t, linkBtn.Bounds.X > leftEl.X+leftEl.W, "At 1740px wide, Overview workbench secondary column should sit to the right of primary: left=%+v linkBtn=%+v", leftEl, linkBtn.Bounds)
	requireTexts(t, tt, tr("models.overview.assets_heading"), trf("common.memory_status.bar_live_free_summary", "free", "22.0"))

	// 2. Clicking explicit 关联本地目录 opens read-only mount modal communicating zero copy / zero deletion in header & footer.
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
		check(842, 2)  // 1140px window -> 842px content -> 2 cols
		check(932, 2)  // 1230px window -> 932px content -> 2 cols
		check(1442, 3) // 1740px window -> 1442px content -> 3 cols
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
		// Live search via ui.Dynamic filters cleanly without dropping characters.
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
			renderCatalogCardFitBar(nonMemFit, nonMemAssess, nil)
		}, 420, 100)
		defer ttIncompat.Close()
		requireTexts(t, ttIncompat, tr("models.catalog.fit.incompatible"))
		requireNoTexts(t, ttIncompat, tr("common.memory_status.exceeds_hardware_budget"))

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
			renderCatalogCardFitBar(overFit, overAssess, nil)
		}, 420, 100)
		defer ttOver.Close()
		requireTexts(t, ttOver, tr("common.memory_status.exceeds_hardware_budget"))
	})
}
