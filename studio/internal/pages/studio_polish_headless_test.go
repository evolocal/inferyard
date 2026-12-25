package pages

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/platforms"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

const polishM4Snapshot = `{
	"hardware": {
		"os": "darwin",
		"architecture": "arm64",
		"cpu_model": "Apple M4",
		"logical_cpus": 10,
		"physical_cpus": 10,
		"memory_total_bytes": 17179869184,
		"memory_available_bytes": 4144644096,
		"disk_free_bytes": 44936095334,
		"apple_silicon": true,
		"unified_memory": true,
		"ac_online": true,
		"gpu": {
			"vendor": "apple",
			"backend": "metal",
			"devices": [{
				"name": "Apple M4",
				"cores": 10,
				"metal_supported": true,
				"memory_kind": "shared_host"
			}]
		}
	},
	"process_interference": {
		"status": "detected",
		"total_matched": 4,
		"processes": [
			{"name": "Microsoft Edge", "pids": [101], "reasons": ["high_memory"], "rss_bytes": 1148903751, "closable": true, "targets": [{"pid": 101, "start_ticks": 1}]},
			{"name": "Lody Nightly", "pids": [102], "reasons": ["high_memory"], "rss_bytes": 768606208, "closable": true, "targets": [{"pid": 102, "start_ticks": 2}]},
			{"name": "Lark", "pids": [103], "reasons": ["high_memory"], "rss_bytes": 668991488, "closable": true, "targets": [{"pid": 103, "start_ticks": 3}]},
			{"name": "Grok Bot", "pids": [104], "reasons": ["high_memory"], "rss_bytes": 614465536, "closable": true, "targets": [{"pid": 104, "start_ticks": 4}]}
		]
	}
}`

func TestStudioStylePolishHeadless(t *testing.T) {
	t.Run("shell_header_without_left_brand_and_hardware_details_card", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s := readyState("overview")
		s.device = core.DeviceResponse{Snapshot: json.RawMessage(polishM4Snapshot)}
		s.closeInterferenceProcessFn = func(context.Context, platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *core.ApiError) {
			return platforms.ProcessCloseResult{}, nil
		}
		s.registry = core.Registry{
			Engines: []core.EngineAsset{
				{Name: "llama.cpp · PrismML · b12397", Family: "llama-cpp", Backend: "metal"},
				{Name: "llama.cpp · PrismML · b12368", Family: "llama-cpp", Backend: "metal"},
				{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal"},
			},
			Models: []core.ModelAsset{
				{Name: "Qwen3-0.6B-4bit", Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(351 << 20))},
				{Name: "SmolLM2-135M-Instruct-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(105 << 20))},
				{Name: "Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5991 << 20))},
				{Name: "qwen2.5-0.5b-instruct-q4_k_m.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(420 << 20))},
				{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20))},
				{Name: "Qwen3-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2500 << 20))},
			},
		}
		s.nodes.snapshots = []core.NodeSnapshot{
			{
				Record: core.NodeRecord{
					NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID,
					OS: "darwin", Arch: "arm64", HardwareSummary: "Apple M4 · 16GB RAM",
				},
				Online:         true,
				DeviceSnapshot: s.device,
			},
		}
		s.overviewHwExpanded = true

		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		advanceSettle(tt, time.Second)

		// 1. Left-top "InferYard Studio" brand title must be removed.
		requireNoTexts(t, tt, tr("app.name"))

		// 2. Overview title and fold button share aligned header line.
		toggleR := requireFind(t, tt, tr("common.shell.toggle_sidebar"))
		titleAcc := requireRole(t, tt, ui.RoleHeading, tr("nav.overview"))
		toggleMid := toggleR.Y + toggleR.H/2
		titleMid := titleAcc.Bounds.Y + titleAcc.Bounds.H/2
		t1Must(t, math.Abs(float64(titleMid-toggleMid)) <= 1.5, "overview heading center %.1f misaligned with toggle center %.1f", titleMid, toggleMid)

		// 3. Hardware details card renders all key specs cleanly.
		requireTexts(t, tt,
			tr("device.hardware.cpu"), tr("common.memory"), "GPU",
			tr("device.hardware.disk_free"), tr("device.hardware.architecture"),
			tr("device.hardware.physical_cores"), tr("device.hardware.power"),
			"Microsoft Edge", "Lody Nightly",
		)
		dumpVisualPNG(t, tt, "01_overview_hw_expanded_zh.png")

		// Also verify collapsed sidebar alignment.
		s.shell.SetLeftExpanded(false)
		advanceSettle(tt, time.Second)
		dumpVisualPNG(t, tt, "02_overview_collapsed_zh.png")

		// 6a. Connected machines popover (single local machine).
		s.shell.SetLeftExpanded(true)
		advanceSettle(tt, time.Second)
		s.nodes.switcherOpen = true
		s.notify()
		advanceSettle(tt, time.Second)
		dumpVisualPNG(t, tt, "03_nodes_popover_single_zh.png")

		// Verify row action icons are vertically centered with the machine row.
		chkR := requireFind(t, tt, tr("nodes.action.check")+" · "+tr("nodes.role.local"))
		cfgR := requireFind(t, tt, tr("nodes.action.config")+" · "+tr("nodes.role.local"))
		t1Must(t, math.Abs(float64((chkR.Y+chkR.H/2)-(cfgR.Y+cfgR.H/2))) <= 0.5, "action buttons not vertically aligned: check=%+v config=%+v", chkR, cfgR)

		// 6b. Connected machines popover (multi-machine: online + offline + outdated).
		lat := 12
		lastSeen := time.Now().Add(-15 * time.Minute)
		s.nodes.snapshots = append(s.nodes.snapshots,
			core.NodeSnapshot{
				Record:    core.NodeRecord{NodeID: "win-4090", DisplayName: "Win-RTX4090", OS: "windows", Arch: "amd64", HardwareSummary: "NVIDIA RTX 4090 · 24GB VRAM", CLIVersion: "0.0.1"},
				Online:    true,
				LatencyMS: &lat,
			},
			core.NodeSnapshot{
				Record: core.NodeRecord{NodeID: "linux-h100", DisplayName: "Lab-H100", OS: "linux", Arch: "amd64", HardwareSummary: "2× NVIDIA H100 · 160GB VRAM", LastSeenAt: &lastSeen},
				Online: false,
			},
		)
		s.notify()
		advanceSettle(tt, time.Second)
		dumpVisualPNG(t, tt, "04_nodes_popover_multi_zh.png")
	})

	t.Run("tune_combo_aligned_cards_and_tuning_depth_no_clipping", func(t *testing.T) {
		seedOpt := func(dark bool) *viewState {
			s := readyState("optimize")
			s.uiWorkspace = workspaceBenchmark
			s.themeMode = pick(dark, core.ThemeDark, core.ThemeLight)
			s.appliedThemeMode = s.themeMode
			s.registry = core.Registry{
				Engines: []core.EngineAsset{
					{Name: "llama.cpp · PrismML · b12397", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama1"},
					{Name: "llama.cpp · PrismML · b12368", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama2"},
					{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Path: "/engines/mlx"},
				},
				Models: []core.ModelAsset{
					{Name: "Qwen3-0.6B-4bit", Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(351 << 20))},
					{Name: "SmolLM2-135M-Instruct-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(105 << 20))},
					{Name: "Ternary-Bonsai-2.5-27B-PTQ1_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5991 << 20))},
					{Name: "qwen2.5-0.5b-instruct-q4_k_m.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(420 << 20))},
					{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20))},
					{Name: "Qwen3-4B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2500 << 20))},
				},
			}
			s.checks = core.EngineCheckOverview{
				Engines: map[string]core.EngineEligibility{
					"llama.cpp · PrismML · b12397": {State: core.EngineCheckEligible},
					"llama.cpp · PrismML · b12368": {State: core.EngineCheckEligible},
					"mlx-lm · 0.32.2":              {State: core.EngineCheckEligible},
				},
			}
			s.engine = "llama.cpp · PrismML · b12397"
			s.model = "Qwen3-0.6B-Q8_0.gguf"
			s.sweepState().mode = sweepModeCombo
			s.sweepState().combo.init()
			s.sweepState().combo.engines["llama.cpp · PrismML · b12397"] = true
			s.sweepState().combo.models["Qwen3-0.6B-4bit"] = true
			est := 8.0
			s.strataTuneState().planFn = func(_ context.Context, _, _ string, _ int64, opts tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
				return tuning.StrataTunePlan{
					Supported: true, Mode: opts.Mode, Use: opts.Use, Goal: opts.Goal, EstimatedMinutes: &est,
					Try: []tuning.StrataTunePlanArm{
						{Name: "flash_attn_on", Description: "Flash Attention", AnswerClass: "exact"},
						{Name: "batch_2048", Description: "Batch 2048", AnswerClass: "exact"},
					},
				}, nil
			}
			return s
		}

		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s := seedOpt(false)
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		advanceSettle(tt, time.Second)

		// 4. Dual picker cards ("候选引擎" with 3 items vs "候选模型" with 6 items + search) must align top and bottom.
		requireTexts(t, tt, "llama.cpp · PrismML · b12397", "mlx-lm · 0.32.2", "Qwen3-0.6B-4bit")
		engGrp := requireRole(t, tt, ui.RoleGroup, tr("sweep.combo.engines"))
		mdlGrp := requireRole(t, tt, ui.RoleGroup, tr("sweep.combo.models"))
		t1Must(t, math.Abs(float64(engGrp.Bounds.Y-mdlGrp.Bounds.Y)) <= 0.5,
			"combo picker top misaligned: engines.Y=%.1f models.Y=%.1f", engGrp.Bounds.Y, mdlGrp.Bounds.Y)
		t1Must(t, math.Abs(float64((engGrp.Bounds.Y+engGrp.Bounds.H)-(mdlGrp.Bounds.Y+mdlGrp.Bounds.H))) <= 0.5,
			"combo picker bottom misaligned: engines.Bottom=%.1f models.Bottom=%.1f",
			engGrp.Bounds.Y+engGrp.Bounds.H, mdlGrp.Bounds.Y+mdlGrp.Bounds.H)
		dumpVisualPNG(t, tt, "05_optimize_combo_aligned_zh.png")

		// 5. Auto-tune "调优深度" segmented control must render completely with zero horizontal overflow arrow.
		s.sweepState().mode = sweepModeParams
		s.notify()
		advanceSettle(tt, time.Second)

		requireTexts(t, tt, tr("sweep.strata.mode.quick"), tr("sweep.strata.mode.thorough"))
		requireNoRole(t, tt, ui.RoleButton, tr("common.scroll_right"))
		dumpVisualPNG(t, tt, "06_optimize_tuning_depth_zh.png")

		// Verify English locale Pick Combo titles never truncate to ambiguous "Candidat..." at 960px or 360px,
		// while preserving exact top/bottom card alignment in 2-column desktop layouts.
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		for _, tc := range []struct {
			w          float32
			twoCol     bool
			png        string
		}{
			{960, true, "16_optimize_combo_en_960.png"},
			{360, false, "17_optimize_combo_en_360.png"},
		} {
			sEnC := seedOpt(false)
			var viewEnC func()
			sEnC.shell, viewEnC = sidebar.NewHeadless(sEnC.shellOptions("InferYard Studio"))
			ttEnC := ui.NewTesterWith(viewEnC, tc.w, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			ttEnC.Frame()
			advanceSettle(ttEnC, time.Second)
			for _, key := range []string{"sweep.combo.engines", "sweep.combo.models"} {
				lbl := tr(key)
				acc := requireRole(t, ttEnC, ui.RoleText, lbl)
				t1Must(t, acc.Bounds.W >= 95, "EN %.0fpx %q truncated: got W=%.1f want >= 95", tc.w, lbl, acc.Bounds.W)
			}
			if tc.twoCol {
				eg := requireRole(t, ttEnC, ui.RoleGroup, tr("sweep.combo.engines"))
				mg := requireRole(t, ttEnC, ui.RoleGroup, tr("sweep.combo.models"))
				t1Must(t, math.Abs(float64(eg.Bounds.Y-mg.Bounds.Y)) <= 0.5 && math.Abs(float64((eg.Bounds.Y+eg.Bounds.H)-(mg.Bounds.Y+mg.Bounds.H))) <= 0.5,
					"EN %.0fpx combo cards misaligned: engines=%+v models=%+v", tc.w, eg.Bounds, mg.Bounds)
			}
			dumpVisualPNG(t, ttEnC, tc.png)
			ttEnC.Close()
		}

		// Verify English locale also fits without horizontal scroll arrow.
		sEn := seedOpt(false)
		sEn.sweepState().mode = sweepModeParams
		var viewEn func()
		sEn.shell, viewEn = sidebar.NewHeadless(sEn.shellOptions("InferYard Studio"))
		ttEn := ui.NewTesterWith(viewEn, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer ttEn.Close()
		ttEn.Frame()
		advanceSettle(ttEn, time.Second)
		requireTexts(t, ttEn, tr("sweep.strata.mode.quick"), tr("sweep.strata.mode.thorough"))
		requireNoRole(t, ttEn, ui.RoleButton, tr("common.scroll_right"))
		dumpVisualPNG(t, ttEn, "07_optimize_tuning_depth_en.png")

		// Verify Dark mode rendering cleanly on fresh shell.
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		sDark := seedOpt(true)
		var viewDark func()
		sDark.shell, viewDark = sidebar.NewHeadless(sDark.shellOptions("InferYard Studio"))
		ttDark := ui.NewTesterWith(viewDark, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer ttDark.Close()
		ttDark.Frame()
		advanceSettle(ttDark, time.Second)
		dumpVisualPNG(t, ttDark, "08_optimize_combo_dark_zh.png")
	})

	t.Run("service_params_docked_second_pane_no_tier_clipping", func(t *testing.T) {
		for _, tc := range []struct {
			lang string
			png  string
		}{
			{l10n.LanguageZhHans, "09_service_params_docked_zh.png"},
			{l10n.LanguageEn, "10_service_params_docked_en.png"},
		} {
			t.Cleanup(l10n.SetTestLocale(tc.lang))
			s := readyState("services")
			s.device = core.DeviceResponse{Snapshot: json.RawMessage(polishM4Snapshot)}
			s.registry = core.Registry{
				Engines: []core.EngineAsset{
					{Name: "llama.cpp · PrismML · b12397", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama"},
				},
				Models: []core.ModelAsset{
					{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20))},
				},
			}
			s.checks = core.EngineCheckOverview{
				Engines: map[string]core.EngineEligibility{
					"llama.cpp · PrismML · b12397": {State: core.EngineCheckEligible},
				},
			}
			s.engine = "llama.cpp · PrismML · b12397"
			s.model = "Qwen3-0.6B-Q8_0.gguf"
			s.openServiceParamsDrawerForNew()

			var view func()
			s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
			tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			defer tt.Close()
			tt.Frame()
			advanceSettle(tt, time.Second)

			// Docked second pane (328px on the right edge) must show all 3 tier options without clipping or scroll arrow.
			title := requireRole(t, tt, ui.RoleHeading, tr("common.action.start_model_service"))
			t1Must(t, title.Bounds.X > 700, "expected docked second pane on right column, got title.X=%.1f", title.Bounds.X)
			requireNoRole(t, tt, ui.RoleButton, tr("common.scroll_right"))

			for _, tierKey := range []string{"services.params.tier.balanced", "services.params.tier.memory", "services.params.tier.throughput"} {
				lbl := tr(tierKey)
				acc := requireRole(t, tt, ui.RoleRadio, lbl)
				t1Must(t, acc.Bounds.W > 0 && acc.Bounds.H > 0, "tier %q has empty bounds: %+v", lbl, acc.Bounds)
				t1Must(t, acc.Bounds.X >= 760 && acc.Bounds.X+acc.Bounds.W <= 1120-8,
					"tier %q (%s) clips docked second pane horizontal bounds: %+v", lbl, tc.lang, acc.Bounds)
			}
			advR := requireFind(t, tt, tr("services.params.advanced_fold"))
			t1Must(t, advR.X >= 760 && advR.W > 0, "expected advanced fold inside docked pane, got %+v", advR)
			dumpVisualPNG(t, tt, tc.png)
		}
	})

	t.Run("models_and_engines_header_cleanup_and_no_pending_queue", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s := readyState("models")
		s.device = core.DeviceResponse{Snapshot: json.RawMessage(polishM4Snapshot)}
		s.registry = core.Registry{
			Engines: []core.EngineAsset{
				{Name: "llama.cpp · PrismML · b12397", Family: "llama-cpp", Backend: "metal"},
			},
			Models: []core.ModelAsset{
				{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(640 << 20))},
			},
		}
		s.markModelsTabManual(modelsTabDownloadable)

		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		advanceSettle(tt, time.Second)

		// Models header keeps Rescan and drops duplicate Settings button; downloadable catalog drops Pending Queue.
		requireRole(t, tt, ui.RoleButton, tr("models.action.rescan"))
		requireNoRole(t, tt, ui.RoleButton, "下载设置")
		requireNoRole(t, tt, ui.RoleButton, "Download Settings")
		requireNoTexts(t, tt, "待测队列", "Pending Queue")
		requireTexts(t, tt, tr("models.catalog.curation.all"), tr("models.catalog.curation.verified"), tr("models.catalog.curation.pending"))
		dumpVisualPNG(t, tt, "11_models_catalog_clean_zh.png")

		// Engines header likewise keeps Rescan and drops duplicate Settings button.
		s.selected = "engines"
		s.notify()
		advanceSettle(tt, time.Second)
		requireRole(t, tt, ui.RoleHeading, tr("nav.engines"))
		requireRole(t, tt, ui.RoleButton, tr("models.action.rescan"))
		requireNoRole(t, tt, ui.RoleButton, "下载设置")
		requireNoRole(t, tt, ui.RoleButton, "Download Settings")
		dumpVisualPNG(t, tt, "12_engines_header_clean_zh.png")
	})

	t.Run("chat_header_actions_stay_inside_card_with_docked_history_pane", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		for _, tc := range []struct {
			w   float32
			png string
		}{
			{1120, "13_chat_docked_history_1120_zh.png"},
			{960, "14_chat_docked_history_960_zh.png"},
		} {
			s := readyState("chat")
			s.managedServices = []core.EngineState{{
				ServiceID: "svc-demo", ModelName: "Demo-Small-Q4_K_M.gguf",
				EngineName: "llama-cpp-fake · llama-server", Family: "llama-cpp",
				State: "running", Port: 18080, ContextSize: 32768,
			}}
			s.engineState = s.managedServices[0]
			s.chat.sessions = []core.ChatSession{{ID: "sess-1", Title: "Seeded UI Chat", TargetID: "svc-svc-demo"}}
			s.chat.historyOpen = true

			var view func()
			s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
			tt := ui.NewTesterWith(view, tc.w, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			defer tt.Close()
			tt.Frame()
			advanceSettle(tt, time.Second)

			t1Must(t, s.shell.SecondPaneDocked() && !s.shell.LeftExpanded(), "width=%.0f expected docked history pane with auto-folded sidebar", tc.w)
			cardRight := tc.w - sidebar.InsetGap - s.shell.SecondPaneWidth() - sidebar.InsetGap
			// Header "新对话" button (first match in DOM order) must stay strictly inside pageCard and never collide with docked pane.
			newChatR := requireFind(t, tt, tr("chat.action.new_chat"))
			t1Must(t, newChatR.W > 0 && newChatR.H > 0, "width=%.0f empty header New Chat bounds: %+v", tc.w, newChatR)
			t1Must(t, newChatR.X+newChatR.W <= cardRight-16,
				"width=%.0f header New Chat overflows pageCard right edge %.1f: %+v", tc.w, cardRight, newChatR)
			dumpVisualPNG(t, tt, tc.png)

			// Clicking the unclipped header New Chat button must close the History drawer and restore the sidebar.
			click(t, tt, tr("chat.action.new_chat"))
			advanceSettle(tt, time.Second)
			t1Must(t, !s.chat.historyOpen && s.shell.LeftExpanded(),
				"width=%.0f clicking header New Chat should close history drawer and restore sidebar (historyOpen=%v leftExpanded=%v)",
				tc.w, s.chat.historyOpen, s.shell.LeftExpanded())
		}
	})

	t.Run("sidebar_footer_all_six_icons_fit_without_scroll_overflow", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s := readyState("services")
		s.device = core.DeviceResponse{Snapshot: json.RawMessage(polishM4Snapshot)}
		s.nodes.snapshots = []core.NodeSnapshot{
			{
				Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID, OS: "darwin", Arch: "arm64", HardwareSummary: "Apple M4 · 16GB RAM"},
				Online: true, DeviceSnapshot: s.device,
			},
			{
				Record:   core.NodeRecord{NodeID: "remote-1", DisplayName: "Loopback Mac", OS: "darwin", Arch: "arm64", HardwareSummary: "Apple M4 · 16GB RAM"},
				Online:   true,
				Services: []core.EngineState{{ServiceID: "svc-r1", ModelName: "Demo-Small-Q4_K_M.gguf", EngineName: "llama.cpp", Family: "llama-cpp", State: "running", Port: 18001}},
			},
		}
		s.nodes.activeID = "remote-1"
		s.nodes.tunnels = []remote.TunnelInfo{{
			TunnelID: "tun-1", NodeID: "remote-1", NodeName: "Loopback Mac",
			ServiceID: "svc-r1", ModelName: "Demo-Small-Q4_K_M.gguf",
			RemotePort: 18001, LocalPort: 18001, LocalURL: "http://127.0.0.1:18001",
		}}

		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		advanceSettle(tt, time.Second)

		// All 3 status buttons (Hardware + Service + Tunnel) + 3 trailing icons must fit at default 240px width with no scroll arrow.
		requireNoRole(t, tt, ui.RoleButton, tr("common.scroll_right"))
		tunLbl := trf("nodes.tunnels.status", "count", 1)
		tunR := requireFind(t, tt, tunLbl)
		fbR := requireFind(t, tt, tr("feedback.action.sidebar"))
		t1Must(t, tunR.W > 0 && tunR.H > 0 && tunR.X+tunR.W <= fbR.X,
			"tunnel footer button (%+v) overlaps or overflows trailing feedback button (%+v)", tunR, fbR)
		dumpVisualPNG(t, tt, "15_sidebar_footer_tunnel_240_zh.png")

		// Clicking the tunnel footer button directly must open the Port Tunnels popover.
		click(t, tt, tunLbl)
		advanceSettle(tt, time.Second)
		t1Must(t, s.nodes.tunnelsOpen, "clicking tunnel footer button should open Port Tunnels popover")
		requireTexts(t, tt, tr("nodes.tunnels.title"))
	})

	t.Run("sidebar_hardware_popover_no_scrollbar_and_clean_layout", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		always := design.ScrollbarModeAlways
		design.SetSystemScrollbarVisibilityOverride(&always)
		t.Cleanup(func() { design.SetSystemScrollbarVisibilityOverride(nil) })

		const m5ProSnapshot = `{
			"hardware": {
				"os": "darwin",
				"architecture": "arm64",
				"cpu_model": "Apple M5 Pro",
				"logical_cpus": 15,
				"physical_cpus": 15,
				"memory_total_bytes": 68719476736,
				"memory_available_bytes": 43078520013,
				"disk_free_bytes": 74743173611,
				"apple_silicon": true,
				"unified_memory": true,
				"ac_online": true,
				"gpu": {
					"vendor": "apple",
					"backend": "metal",
					"devices": [{
						"name": "Apple M5 Pro",
						"cores": 16,
						"metal_supported": true,
						"memory_kind": "shared_host"
					}]
				}
			},
			"process_interference": {
				"status": "detected",
				"total_matched": 3,
				"processes": [
					{"name": "pages.test", "pids": [201], "reasons": ["high_cpu"], "cpu_percent": 8.0, "closable": true, "targets": [{"pid": 201, "start_ticks": 1}]},
					{"name": "Google Chrome", "pids": [202], "reasons": ["high_memory"], "rss_bytes": 4681514353, "closable": true, "targets": [{"pid": 202, "start_ticks": 2}]},
					{"name": "python3.13", "pids": [203], "reasons": ["high_cpu"], "cpu_percent": 7.0, "closable": true, "targets": [{"pid": 203, "start_ticks": 3}]}
				]
			}
		}`

		newState := func(snap string, dark, missingAssets bool) *viewState {
			s := readyState("optimize")
			s.uiWorkspace = workspaceBenchmark
			s.themeMode = pick(dark, core.ThemeDark, core.ThemeLight)
			s.appliedThemeMode = s.themeMode
			s.device = core.DeviceResponse{Snapshot: json.RawMessage(snap)}
			s.closeInterferenceProcessFn = func(context.Context, platforms.ProcessCloseRequest) (platforms.ProcessCloseResult, *core.ApiError) {
				return platforms.ProcessCloseResult{}, nil
			}
			if !missingAssets {
				s.registry = core.Registry{
					Engines: []core.EngineAsset{{Name: "splash · 1.9.1", Family: "splash", Backend: "metal"}},
					Models:  []core.ModelAsset{{Name: "Qwen4-35B.gguf", Format: "gguf", Available: true}},
				}
			}
			s.nodes.snapshots = []core.NodeSnapshot{{
				Record: core.NodeRecord{
					NodeID: core.LocalNodeID, DisplayName: core.LocalNodeID,
					OS: "darwin", Arch: "arm64", HardwareSummary: "Apple M5 Pro · 64GB RAM",
				},
				Online:         true,
				DeviceSnapshot: s.device,
			}}
			s.libraryHwExpanded = true
			return s
		}

		// 1. Default 1120x800 (light & dark) and minimum height 1120x600: all 8 specs + 3 interference chips fit with ZERO scroll overflow.
		for _, tc := range []struct {
			name string
			w, h float32
			dark bool
			png  string
		}{
			{"default_light", 1120, 800, false, "16_hw_popover_m5_light_zh.png"},
			{"default_dark", 1120, 800, true, "17_hw_popover_m5_dark_zh.png"},
			{"min_height_600", 1120, 600, false, "18_hw_popover_m5_600h_zh.png"},
		} {
			s := newState(m5ProSnapshot, tc.dark, false)
			var view func()
			s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
			tt := ui.NewTesterWith(view, tc.w, tc.h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			tt.Frame()
			advanceSettle(tt, time.Second)
			dumpVisualPNG(t, tt, tc.png)

			requireTexts(t, tt,
				"Apple M5 Pro · 64.00 GiB", tr("library.hw.ready"),
				tr("device.interference.title"), "pages.test", "Google Chrome", "python3.13",
				tr("device.hardware.cpu"), tr("common.memory"), "GPU",
				tr("device.hardware.disk_free"), tr("device.hardware.architecture"),
				tr("device.hardware.physical_cores"), tr("device.hardware.power"),
			)

			// Verify single-line memory & GPU values (no awkward 2-line wrapping on default font size) and aligned row baselines.
			memVal := trf("device.hardware.memory_value", "total", "64.00 GiB", "available", "40.12 GiB")
			gpuVal := "Apple M5 Pro · 16 核 · " + tr("device.hardware.metal_supported")
			memR := requireFind(t, tt, trf("device.row.aria_label", "label", tr("common.memory"), "value", memVal))
			gpuR := requireFind(t, tt, trf("device.row.aria_label", "label", "GPU", "value", gpuVal))
			vramR := requireFind(t, tt, trf("device.row.aria_label", "label", trf("device.hardware.gpu_vram", "label", "GPU"), "value", tr("device.label.shared_host_memory")))
			t1Must(t, memR.H <= 24, "%s memory value wrapped unexpectedly: %+v", tc.name, memR)
			t1Must(t, gpuR.H <= 24, "%s GPU value wrapped unexpectedly: %+v", tc.name, gpuR)
			t1Must(t, math.Abs(float64(gpuR.Y-vramR.Y)) <= 0.5, "%s GPU/VRAM row values misaligned: gpu=%+v vram=%+v", tc.name, gpuR, vramR)

			// Verify header badge sits inline on the same row as the refresh button.
			refR := requireFind(t, tt, tr("device.action.refresh"))
			cpuR := requireFind(t, tt, tr("device.hardware.cpu"))
			powerR := requireFind(t, tt, tr("device.hardware.power"))
			t1Must(t, powerR.Y+powerR.H <= tc.h-40, "%s bottom hardware row clipped near footer: power=%+v h=%.0f", tc.name, powerR, tc.h)

			// Wheel scroll inside the popover body must NOT move any row (proves MaxY == 0, no scrollbar).
			beforeY := cpuR.Y
			tt.Wheel(ui.Point{X: cpuR.X + 40, Y: cpuR.Y + 20}, 0, 240, true, 0)
			advanceSettle(tt, 300*time.Millisecond)
			afterY := requireFind(t, tt, tr("device.hardware.cpu")).Y
			t1Must(t, math.Abs(float64(afterY-beforeY)) <= 0.5, "%s popover unexpectedly scrolled (beforeY=%.1f afterY=%.1f, refY=%.1f)", tc.name, beforeY, afterY, refR.Y)
			tt.Close()
		}

		// 1b. Largest font size ("更大") at default 1120x800: still zero scrollbar.
		{
			s := newState(m5ProSnapshot, false, false)
			s.fontSizeMode = core.FontSizeLarger
			setActiveFontSize(core.FontSizeLarger)
			t.Cleanup(func() { setActiveFontSize(core.FontSizeDefault) })
			var view func()
			s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
			tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			tt.Frame()
			advanceSettle(tt, time.Second)
			dumpVisualPNG(t, tt, "22_hw_popover_m5_larger_zh.png")
			cpuBefore := requireFind(t, tt, tr("device.hardware.cpu"))
			tt.Wheel(ui.Point{X: cpuBefore.X + 40, Y: cpuBefore.Y + 20}, 0, 240, true, 0)
			advanceSettle(tt, 300*time.Millisecond)
			cpuAfter := requireFind(t, tt, tr("device.hardware.cpu"))
			t1Must(t, math.Abs(float64(cpuAfter.Y-cpuBefore.Y)) <= 0.5, "larger font popover unexpectedly scrolled (before=%.1f after=%.1f)", cpuBefore.Y, cpuAfter.Y)
			tt.Close()
			setActiveFontSize(core.FontSizeDefault)
		}

		// 2. Missing engine & model badges render action row cleanly with no scrollbar.
		{
			s := newState(m5ProSnapshot, false, true)
			var view func()
			s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
			tt := ui.NewTesterWith(view, 1120, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			tt.Frame()
			advanceSettle(tt, time.Second)
			dumpVisualPNG(t, tt, "19_hw_popover_missing_assets_zh.png")
			requireTexts(t, tt, tr("library.hw.missing_engine"), tr("library.hw.go_engines"), tr("library.hw.missing_model"), tr("common.action.download_model"))
			cpuBefore := requireFind(t, tt, tr("device.hardware.cpu"))
			tt.Wheel(ui.Point{X: cpuBefore.X + 40, Y: cpuBefore.Y + 20}, 0, 240, true, 0)
			advanceSettle(tt, 300*time.Millisecond)
			cpuAfter := requireFind(t, tt, tr("device.hardware.cpu"))
			t1Must(t, math.Abs(float64(cpuAfter.Y-cpuBefore.Y)) <= 0.5, "missing-assets popover unexpectedly scrolled (before=%.1f after=%.1f)", cpuBefore.Y, cpuAfter.Y)
			tt.Close()
		}

		// 3. Multi-GPU overflow on 600px window: body scrolls smoothly while header stays pinned.
		const multiGPUSnapshot = `{
			"hardware": {
				"os": "linux",
				"architecture": "amd64",
				"cpu_model": "AMD EPYC 9654",
				"logical_cpus": 192,
				"physical_cpus": 96,
				"memory_total_bytes": 549755813888,
				"memory_available_bytes": 412316860416,
				"disk_free_bytes": 2199023255552,
				"cpu_features": {"avx2": true, "avx512f": true},
				"ac_online": true,
				"gpu": {
					"vendor": "nvidia",
					"backend": "cuda",
					"devices": [
						{"name": "NVIDIA H100 80GB HBM3", "arch_family": "Hopper", "driver_version": "570.124.04", "memory_total_bytes": 85899345920},
						{"name": "NVIDIA H100 80GB HBM3", "arch_family": "Hopper", "driver_version": "570.124.04", "memory_total_bytes": 85899345920},
						{"name": "NVIDIA H100 80GB HBM3", "arch_family": "Hopper", "driver_version": "570.124.04", "memory_total_bytes": 85899345920},
						{"name": "NVIDIA H100 80GB HBM3", "arch_family": "Hopper", "driver_version": "570.124.04", "memory_total_bytes": 85899345920},
						{"name": "NVIDIA H100 80GB HBM3", "arch_family": "Hopper", "driver_version": "570.124.04", "memory_total_bytes": 85899345920},
						{"name": "NVIDIA H100 80GB HBM3", "arch_family": "Hopper", "driver_version": "570.124.04", "memory_total_bytes": 85899345920}
					]
				}
			},
			"process_interference": {
				"status": "detected",
				"total_matched": 3,
				"processes": [
					{"name": "vllm-worker-0", "pids": [301], "reasons": ["ai_runtime", "gpu_memory"], "gpu_memory_bytes": 42949672960},
					{"name": "vllm-worker-1", "pids": [302], "reasons": ["ai_runtime", "gpu_memory"], "gpu_memory_bytes": 42949672960},
					{"name": "python3.12", "pids": [303], "reasons": ["high_cpu"], "cpu_percent": 45.0}
				]
			}
		}`
		{
			s := newState(multiGPUSnapshot, false, false)
			var view func()
			s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
			tt := ui.NewTesterWith(view, 1120, 600, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			tt.Frame()
			advanceSettle(tt, time.Second)
			dumpVisualPNG(t, tt, "20_hw_popover_multi_gpu_600h_zh.png")
			refBefore := requireFind(t, tt, tr("device.action.refresh"))
			cpuBefore := requireFind(t, tt, tr("device.hardware.cpu"))
			tt.Wheel(ui.Point{X: cpuBefore.X + 40, Y: cpuBefore.Y + 20}, 0, 240, true, 0)
			advanceSettle(tt, 300*time.Millisecond)
			refAfter := requireFind(t, tt, tr("device.action.refresh"))
			cpuAfter := requireFind(t, tt, tr("device.hardware.cpu"))
			t1Must(t, math.Abs(float64(refAfter.Y-refBefore.Y)) <= 0.5, "pinned header moved on body scroll: before=%.1f after=%.1f", refBefore.Y, refAfter.Y)
			t1Must(t, cpuAfter.Y < cpuBefore.Y-5, "tall multi-GPU body should scroll when exceeding viewport: before=%.1f after=%.1f", cpuBefore.Y, cpuAfter.Y)
			tt.Close()
		}

		// 4. Narrow minimum window 360x600: popover width clamps cleanly within window.
		{
			s := newState(m5ProSnapshot, false, false)
			var view func()
			s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
			tt := ui.NewTesterWith(view, 360, 600, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
			tt.Frame()
			s.shell.SetLeftExpanded(true)
			s.libraryHwExpanded = true
			s.notify()
			advanceSettle(tt, time.Second)
			dumpVisualPNG(t, tt, "21_hw_popover_narrow_360_zh.png")
			refR := requireFind(t, tt, tr("device.action.refresh"))
			t1Must(t, refR.X+refR.W <= 360, "narrow popover refresh button overflows 360px window: %+v", refR)
			tt.Close()
		}
	})
}
