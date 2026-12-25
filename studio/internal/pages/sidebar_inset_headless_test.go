package pages

import (
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
)

func advanceSettle(tt *ui.Tester, d time.Duration) {
	tt.Advance(d)
	tt.Frame()
}

func TestSidebarInsetSection8AuditHeadless(t *testing.T) {
	t.Run("table_form_dense_pages_across_1440_1024_390_and_detail_pane", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		s := readyState("benchmarks")
		s.benchmarksTab = benchmarksTabHistory
		run1Path := "/tmp/run-001"
		run2Path := "/tmp/run-002"
		s.history = core.RunHistoryResponse{
			StandaloneRuns: []core.RunSummary{
				{RunId: "run-001", Path: run1Path, ModelName: ptr("Qwen3-32B-Q4_K_M"), Bundle: ptr("core"), Engine: ptr("llama.cpp"), Status: "complete", StartedAt: ptr("2026-12-25T10:00:00Z"), Sealed: true},
				{RunId: "run-002", Path: run2Path, ModelName: ptr("DeepSeek-R1-Distill-Qwen-14B"), Bundle: ptr("core"), Engine: ptr("llama.cpp"), Status: "complete", StartedAt: ptr("2026-12-25T11:00:00Z"), Sealed: true},
			},
		}
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		tt := ui.NewTesterWith(view, 1440, 820, ui.TesterOptions{
			Preferences: ui.Preferences{ReduceMotion: false},
		})
		defer tt.Close()
		tt.Frame()
		advanceSettle(tt, time.Second)

		// Verify named navigation landmark, aria-current="page", and aria-expanded on real page.
		nav, ok := tt.AccessNamed(tr("common.shell.sidebar_nav"))
		t1Must(t, ok && nav.Role == ui.RoleNavigation, "expected Sidebar navigation landmark, got ok=%v role=%v", ok, nav.Role)
		benchNav, ok := tt.AccessNamed(tr("nav.benchmarks"))
		t1Must(t, ok && benchNav.Current == ui.CurrentPage, "expected active nav item aria-current=page, got ok=%v current=%v", ok, benchNav.Current)
		toggleAcc, ok := tt.AccessNamed(tr("common.shell.toggle_sidebar"))
		t1Must(t, ok && toggleAcc.Expanded, "expected fold button aria-expanded=true, got ok=%v expanded=%v", ok, toggleAcc.Expanded)

		// Verify 36px nav row height & longest item name ("Leaderboard") does not wrap.
		lbRect, ok := tt.Find(tr("shell.nav.leaderboard"))
		t1Must(t, ok && lbRect.H >= 35.5 && lbRect.H <= 37.0, "desktop nav row height = %.1f, want ~36", lbRect.H)

		// 10x rapid keyboard fold & open on the table page: fold button stays on the exact same vertical line.
		toggle0 := requireFind(t, tt, tr("common.shell.toggle_sidebar"))
		for i := range 10 {
			tt.Key(sidebar.ToggleShortcutMods, sidebar.ToggleShortcutKey)
			for range 4 {
				tt.Frame()
				r := requireFind(t, tt, tr("common.shell.toggle_sidebar"))
				t1Must(t, math.Abs(float64(r.Y-toggle0.Y)) <= 0.5 && math.Abs(float64(r.H-toggle0.H)) <= 0.5,
					"rapid toggle #%d shifted fold button line: got Y=%.1f H=%.1f want Y=%.1f H=%.1f", i, r.Y, r.H, toggle0.Y, toggle0.H)
			}
		}
		advanceSettle(tt, time.Second)
		t1Must(t, s.shell.LeftExpanded(), "after 10 toggles from expanded, sidebar should be expanded")

		// Open detail pane on table page at 1440px: sidebar stays open, detail docks side-by-side, trigger row stays marked.
		s.openHistoryRunDetail(run1Path)
		s.notify()
		advanceSettle(tt, time.Second)
		t1Must(t, s.shell.SecondPaneDocked() && s.shell.LeftExpanded(), "at 1440px expected docked pane with open sidebar")
		t1Must(t, s.historyTable.selectedKey == run1Path, "expected trigger row to stay marked with selectedKey=%q, got %v", run1Path, s.historyTable.selectedKey)
		requireTexts(t, tt, "run-001")

		// Resize to 1024px while detail is open: sidebar auto-folds to keep page >= 560px; closing pane brings sidebar back.
		tt.Resize(1024, 820)
		advanceSettle(tt, time.Second)
		t1Must(t, s.shell.SecondPaneDocked() && !s.shell.LeftExpanded(), "at 1024px detail open should auto-fold sidebar")
		t1Must(t, s.shell.PageWidth() >= sidebar.MinPageWidth, "at 1024px page width %.1f < %.1f", s.shell.PageWidth(), sidebar.MinPageWidth)
		s.historyDetailPath = ""
		s.notify()
		advanceSettle(tt, time.Second)
		t1Must(t, !s.shell.SecondPaneOpen() && s.shell.LeftExpanded(), "closing detail at 1024px should restore auto-folded sidebar")

		// Navigate to Form page (Settings) at 1024px and Densest page (Reports) at 1440/1024/390px.
		s.selectPage("settings")
		s.notify()
		advanceSettle(tt, time.Second)
		setAcc, ok := tt.AccessNamed(tr("nav.settings"))
		t1Must(t, ok && setAcc.Current == ui.CurrentPage, "settings button should have aria-current=page")

		s.selectPage("reports")
		s.notify()
		advanceSettle(tt, time.Second)
		for _, w := range []float32{1440, 1024, 390} {
			tt.Resize(w, 820)
			advanceSettle(tt, time.Second)
			if w >= sidebar.MobileBreakpoint {
				t1Must(t, s.shell.PageWidth() >= sidebar.MinPageWidth, "reports at %.0fpx squeezed to %.1f", w, s.shell.PageWidth())
			}
		}

		// At 390px phone width: open mobile drawer, verify 44px rows, choosing a link closes the drawer.
		t1Must(t, s.shell.IsMobile() && !s.shell.MobileDrawerOpen(), "expected mobile shell closed at 390px")
		click(t, tt, tr("common.shell.toggle_sidebar"))
		advanceSettle(tt, time.Second)
		t1Must(t, s.shell.MobileDrawerOpen(), "expected mobile drawer open at 390px")
		mobRow := requireFind(t, tt, tr("nav.benchmarks"))
		t1Must(t, mobRow.H >= 43.5 && mobRow.H <= 45.0, "mobile nav row height = %.1f, want 44", mobRow.H)
		click(t, tt, tr("nav.benchmarks"))
		advanceSettle(tt, time.Second)
		t1Must(t, !s.shell.MobileDrawerOpen(), "choosing a link in mobile drawer must close it")
	})

	t.Run("reload_persistence_dark_light_surface_hierarchy_and_scroll", func(t *testing.T) {
		wsDir := filepath.Join(t.TempDir(), "workspace")
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &wsDir})

		// First session: fold sidebar via keyboard shortcut -> persisted to studio.db.
		s1 := readyState("overview")
		s1.ctx, s1.service = t.Context(), svc
		s1.loadSidebarPrefs()
		var view1 func()
		s1.shell, view1 = sidebar.NewHeadless(s1.shellOptions("InferYard Studio"))
		tt1 := ui.NewTesterWith(view1, 1440, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		tt1.Frame()
		t1Must(t, s1.shell.LeftExpanded(), "first launch should start expanded")
		tt1.Key(sidebar.ToggleShortcutMods, sidebar.ToggleShortcutKey)
		advanceSettle(tt1, time.Second)
		t1Must(t, !s1.shell.LeftExpanded(), "expected collapsed after shortcut")
		tt1.Close()

		// Verify persisted in studio.db.
		prefs := svc.SidebarPrefs()
		t1Must(t, prefs.Collapsed, "expected collapsed=true persisted in studio.db")

		// Reload (new viewState + Shell from same Service): frame 0 must draw folded with zero flash.
		s2 := readyState("overview")
		s2.ctx, s2.service = t.Context(), svc
		s2.loadSidebarPrefs()
		var view2 func()
		s2.shell, view2 = sidebar.NewHeadless(s2.shellOptions("InferYard Studio"))
		tt2 := ui.NewTesterWith(view2, 1440, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
		defer tt2.Close()
		tt2.Frame()
		t1Must(t, !s2.shell.LeftExpanded() && s2.shell.LeftProgress() == 0, "reloaded shell flashed expanded on frame 0: expanded=%v progress=%.3f", s2.shell.LeftExpanded(), s2.shell.LeftProgress())

		// Verify Light & Dark surface ranking: in dark mode upper layer (Surface) is lighter than ground (Canvas).
		for _, spec := range design.AllAccentSpecs() {
			lum := func(c style.Color) float64 {
				return 0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)
			}
			t1Must(t, lum(spec.Dark.Surface) > lum(spec.Dark.Background), "dark accent %s: upper Surface must be lighter than ground Canvas", spec.ID)
			t1Must(t, lum(spec.Light.Surface) > lum(spec.Light.Background), "light accent %s: upper Surface should lift cleanly over ground Canvas", spec.ID)
		}

		// Short viewport (height 320px) with expanded sidebar: sidebar scrolls independently while top toggle and bottom footer remain pinned.
		s2.shell.SetLeftExpanded(true)
		tt2.Resize(1440, 320)
		advanceSettle(tt2, time.Second)
		toggleR := requireFind(t, tt2, tr("common.shell.toggle_sidebar"))
		settingsR := requireFind(t, tt2, tr("nav.settings"))
		t1Must(t, toggleR.Y < 40, "toggle button should stay pinned at top, got Y=%.1f", toggleR.Y)
		t1Must(t, settingsR.Y+settingsR.H <= 320, "footer settings button should stay pinned within bottom of 320px window, got bottom=%.1f", settingsR.Y+settingsR.H)

		// Verify native MinWidth allows shrinking to 390px phone breakpoint, and rapid async saves preserve final state.
		opts := s2.shellOptions("InferYard Studio")
		t1Must(t, opts.MinWidth > 0 && opts.MinWidth <= 390, "shell MinWidth=%d must allow reaching 390px phone breakpoint", opts.MinWidth)
		sAsync := readyState("overview")
		sAsync.service = svc
		sAsync.updateWindow = func(f func()) { f() }
		sAsync.shell, _ = sidebar.NewHeadless(sAsync.shellOptions("InferYard Studio"))
		sAsync.shell.SetLeftExpanded(false)
		sAsync.shell.SetLeftExpanded(true)
		for deadline := time.Now().Add(3 * time.Second); ; {
			sAsync.sidebarSaveMu.Lock()
			done := !sAsync.sidebarSaveRunning && !sAsync.sidebarSaveDirty
			sAsync.sidebarSaveMu.Unlock()
			if done {
				break
			}
			t1Must(t, time.Now().Before(deadline), "timed out waiting for ordered sidebar prefs save")
			time.Sleep(time.Millisecond)
		}
		t1Must(t, !svc.SidebarPrefs().Collapsed, "rapid fold-then-expand must persist collapsed=false")
	})

	t.Run("visual_audit_snapshots", func(t *testing.T) {
		seedRich := func(page string, dark bool) *viewState {
			s := readyState(page)
			s.themeMode = pick(dark, "dark", "light")
			s.appliedThemeMode = s.themeMode
			s.recordCommunityAuthStatus(csAuth{Authenticated: true, GitHubLogin: "evolocal"})
			s.registry = core.Registry{
				Models:  []core.ModelAsset{{Name: "Qwen3-32B-Q4_K_M.gguf", Available: true}, {Name: "DeepSeek-R1-14B.gguf", Available: true}, {Name: "Gemma-3-27B.gguf", Available: true}},
				Engines: []core.EngineAsset{{Name: "llama.cpp", Family: "llama.cpp"}, {Name: "mlx-lm", Family: "mlx"}},
			}
			s.managedServices = []core.EngineState{{ServiceID: "svc-1", ModelName: "Qwen3-32B-Q4_K_M", EngineName: "llama.cpp", State: "running", Port: 11434, ContextSize: 32768}}
			s.engineState = s.managedServices[0]
			s.chat.sessions = []core.ChatSession{{ID: "sess-1", Title: "Architecture check", TargetID: "svc-svc-1"}}
			s.history = core.RunHistoryResponse{
				StandaloneRuns: []core.RunSummary{
					{RunId: "run-2026-001", Path: "/tmp/run-001", ModelName: ptr("Qwen3-32B-Q4_K_M"), Bundle: ptr("core"), Engine: ptr("llama.cpp"), Status: "complete", StartedAt: ptr("2026-12-25T10:00:00Z"), Sealed: true},
					{RunId: "run-2026-002", Path: "/tmp/run-002", ModelName: ptr("DeepSeek-R1-Distill-Qwen-14B"), Bundle: ptr("core"), Engine: ptr("mlx-lm"), Status: "complete", StartedAt: ptr("2026-12-25T11:30:00Z"), Sealed: true},
				},
			}
			s.reports = []core.ReportSummary{
				{ReportId: "rep-1", RunIds: []string{"run-2026-001", "run-2026-002"}},
			}
			return s
		}

		// 1. 1440 Light: Overview + expanded Inset sidebar (zh-Hans).
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s1 := seedRich("overview", false)
		var v1 func()
		s1.shell, v1 = sidebar.NewHeadless(s1.shellOptions("InferYard Studio"))
		tt1 := ui.NewTesterWith(v1, 1440, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
		tt1.Frame()
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "01_1440_light_overview_zh.png")

		// 2. 1440 Light: Subpage with Back button (expanded, mid-fold, folded).
		s1.selectPage("benchmarks")
		s1.detailID = "run-2026-001"
		s1.notify()
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "02_1440_light_expanded_with_back.png")
		tt1.Key(sidebar.ToggleShortcutMods, sidebar.ToggleShortcutKey)
		tt1.Advance(80 * time.Millisecond)
		tt1.Frame()
		dumpVisualPNG(t, tt1, "03_1440_light_mid_fold.png")
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "04_1440_light_folded_with_back.png")

		// 3. 1440 Light: Benchmarks history table + docked second pane open (expanded sidebar).
		s1.detailID = ""
		s1.benchmarksTab = benchmarksTabHistory
		s1.shell.SetLeftExpanded(true)
		s1.openHistoryRunDetail("/tmp/run-001")
		s1.notify()
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "05_1440_light_table_second_pane.png")

		// 4. 1024 Light: Benchmarks history table + docked second pane -> sidebar auto-folded.
		tt1.Resize(1024, 760)
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "06_1024_light_pane_autofold.png")

		// 5. 1440 Light: Settings form page.
		s1.historyDetailPath = ""
		s1.selectPage("settings")
		s1.notify()
		tt1.Resize(1440, 820)
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "07_1440_light_settings_form.png")

		// 6. 390 Phone: Closed & Mobile drawer open (44px rows, 84% drawer + dimmed strip).
		tt1.Resize(390, 844)
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "08_390_light_phone_closed.png")
		click(t, tt1, tr("common.shell.toggle_sidebar"))
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "09_390_light_phone_drawer_open.png")
		tt1.Key(0, ui.KeyEscape)
		advanceSettle(tt1, time.Second)

		// 7. Short window 1440x420 scroll check (pinned top/bottom, scrollable nav).
		s1.selectPage("overview")
		s1.notify()
		tt1.Resize(1440, 420)
		advanceSettle(tt1, time.Second)
		dumpVisualPNG(t, tt1, "10_1440x420_short_scroll.png")

		// 8. 1440 RTL Light check (fresh tester so no residual hover tooltip covers labels).
		tt1.Close()
		sRTL := seedRich("overview", false)
		var vRTL func()
		sRTL.shell, vRTL = sidebar.NewHeadless(sRTL.shellOptions("InferYard Studio"))
		ttRTL := ui.NewTesterWith(vRTL, 1440, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		ttRTL.SetDirection(ui.RightToLeft)
		ttRTL.Frame()
		advanceSettle(ttRTL, time.Second)
		dumpVisualPNG(t, ttRTL, "11_1440_light_rtl.png")
		ttRTL.Close()

		// 9. 1440 Dark (English): Benchmarks history table + docked second pane open.
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		s2 := seedRich("benchmarks", true)
		s2.benchmarksTab = benchmarksTabHistory
		s2.openHistoryRunDetail("/tmp/run-001")
		var v2 func()
		s2.shell, v2 = sidebar.NewHeadless(s2.shellOptions("InferYard Studio"))
		tt2 := ui.NewTesterWith(v2, 1440, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		tt2.Frame()
		advanceSettle(tt2, time.Second)
		dumpVisualPNG(t, tt2, "12_1440_dark_table_second_pane_en.png")
		tt2.Close()

		// 10. 1440 Light (zh-Hans): Signed-out account row + Chat page with docked History second pane.
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s3 := seedRich("chat", false)
		s3.recordCommunityAuthStatus(csAuth{Authenticated: false})
		s3.chat.historyOpen = true
		var v3 func()
		s3.shell, v3 = sidebar.NewHeadless(s3.shellOptions("InferYard Studio"))
		tt3 := ui.NewTesterWith(v3, 1440, 820, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		tt3.Frame()
		advanceSettle(tt3, time.Second)
		dumpVisualPNG(t, tt3, "13_1440_light_signed_out_chat_pane.png")
		tt3.Close()
	})
}
