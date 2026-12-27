package pages

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func assertHeightParity(t *testing.T, label string, a, b ui.Rect, tol float64) {
	t.Helper()
	if a.H <= 0 || b.H <= 0 {
		t.Fatalf("%s: expected non-zero heights, got a=%+v b=%+v", label, a, b)
	}
	if diff := math.Abs(float64(a.H - b.H)); diff > tol {
		t.Fatalf("%s: height mismatch %.2fpx > %.2fpx (a=%.2f b=%.2f)", label, diff, tol, a.H, b.H)
	}
}

func assertMidYParity(t *testing.T, label string, a, b ui.Rect, tol float64) {
	t.Helper()
	ay, by := a.Y+a.H/2, b.Y+b.H/2
	if diff := math.Abs(float64(ay - by)); diff > tol {
		t.Fatalf("%s: midY mismatch %.2fpx > %.2fpx (a=%.2f b=%.2f)", label, diff, tol, ay, by)
	}
}

func assertQuickStartRowsAligned(t *testing.T, tt *ui.Tester) {
	t.Helper()
	quickStartCard := requireFind(t, tt, tr("services.empty.quickstart_title"))
	startPfx, paramsPfx := tr("common.start")+" · ", tr("common.params")+" · "
	badgeNames := map[string]bool{
		tr("common.memory_status.runnable_now"):            true,
		tr("common.memory_status.runnable_after_stop"):     true,
		tr("common.memory_status.exceeds_live_free"):       true,
		tr("common.memory_status.exceeds_hardware_budget"): true,
		tr("common.memory_status.unknown"):                 true,
	}
	var quickBadges, quickBtns []ui.AccessInfo
	for _, info := range tt.AccessAll() {
		if info.Offscreen || info.Bounds.Y <= quickStartCard.Y || info.Bounds.X < quickStartCard.X-4 {
			continue
		}
		if info.Role == ui.RoleButton && (strings.HasPrefix(info.Name, startPfx) || strings.HasPrefix(info.Name, paramsPfx)) {
			quickBtns = append(quickBtns, info)
		}
		if info.Role == 0 && badgeNames[info.Name] {
			quickBadges = append(quickBadges, info)
		}
	}
	if len(quickBtns) == 0 {
		t.Fatalf("expected quick-start action buttons below %q", tr("services.empty.quickstart_title"))
	}
	for i, btn := range quickBtns {
		matched := false
		bestDiff := math.MaxFloat64
		var bestBadge ui.AccessInfo
		for _, b := range quickBadges {
			if b.Bounds.X+b.Bounds.W > btn.Bounds.X+1 {
				continue
			}
			d := math.Abs(float64((b.Bounds.Y + b.Bounds.H/2) - (btn.Bounds.Y + btn.Bounds.H/2)))
			if d < bestDiff {
				bestDiff = d
				bestBadge = b
				matched = true
			}
		}
		if !matched {
			t.Fatalf("missing quick-start status badge to the left of %q (btn=%+v badges=%+v)", btn.Name, btn.Bounds, quickBadges)
		}
		assertHeightParity(t, "quick-start badge vs action ("+btn.Name+")", bestBadge.Bounds, btn.Bounds, 0.5)
		assertMidYParity(t, "quick-start badge vs action ("+btn.Name+")", bestBadge.Bounds, btn.Bounds, 0.5)
		if i > 0 {
			if diff := math.Abs(float64(btn.Bounds.W - quickBtns[0].Bounds.W)); diff > 0.5 {
				t.Fatalf("quick-start action button width mismatch %.2fpx > 0.50px (%q=%.2f %q=%.2f)", diff, quickBtns[0].Name, quickBtns[0].Bounds.W, btn.Name, btn.Bounds.W)
			}
			if diff := math.Abs(float64(btn.Bounds.X - quickBtns[0].Bounds.X)); diff > 0.5 {
				t.Fatalf("quick-start action button left rail mismatch %.2fpx > 0.50px (%q=%.2f %q=%.2f)", diff, quickBtns[0].Name, quickBtns[0].Bounds.X, btn.Name, btn.Bounds.X)
			}
		}
	}
}

func TestVisualAlignmentAndControlHeightParityHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	s := seedRichPageMatrixState(t, "overview", false)
	s.notifications().hideScreenItems()
	tt := mountPageMatrixShell(t, s, 1400, 880, l10n.LanguageZhHans, false)
	defer tt.Close()

	switchPage := func(page string, apply func(*viewState)) {
		s.selected = page
		s.detailID, s.historyDetailPath, s.openedReport = "", "", nil
		if apply != nil {
			apply(s)
		}
		s.notify()
		advanceSettle(tt, time.Second)
	}

	requireMainRole := func(t *testing.T, role ui.AccessRole, name string) ui.Rect {
		t.Helper()
		minX := s.shell.EffectiveSidebarWidth()
		for _, info := range tt.AccessAll() {
			if !info.Offscreen && info.Role == role && info.Name == name && info.Bounds.X >= minX-2 {
				return info.Bounds
			}
		}
		t.Fatalf("missing main-content role=%d name=%q", role, name)
		return ui.Rect{}
	}

	t.Run("overview_service_footer_height_parity", func(t *testing.T) {
		switchPage("overview", nil)
		addr := requireMainRole(t, ui.RoleButton, tr("services.card.copy_endpoint")+" · 127.0.0.1:48857")
		chat := requireMainRole(t, ui.RoleButton, tr("services.card.action.chat"))
		stop := requireMainRole(t, ui.RoleButton, tr("common.stop"))
		assertHeightParity(t, "overview address pill vs chat", addr, chat, 0.5)
		assertHeightParity(t, "overview address pill vs stop", addr, stop, 0.5)
		assertMidYParity(t, "overview address pill vs chat", addr, chat, 0.5)
	})

	t.Run("services_clients_chevron_and_no_dangling_middot", func(t *testing.T) {
		switchPage("services", func(v *viewState) { v.servicesTab = servicesTabClients })
		launch := requireMainRole(t, ui.RoleButton, trf("services.clients.action.launch", "client", "Claude Code"))
		chev := requireMainRole(t, ui.RoleButton, trf("services.clients.action.details_for", "client", "Claude Code"))
		assertHeightParity(t, "client launch vs chevron", launch, chev, 0.5)
		assertMidYParity(t, "client launch vs chevron", launch, chev, 0.5)
		requireTexts(t, tt, "v1.0.32")
		for _, info := range tt.AccessAll() {
			if strings.HasPrefix(strings.TrimSpace(info.Name), "v1.0.32") && strings.HasSuffix(strings.TrimSpace(info.Name), "·") {
				t.Fatalf("unexpected trailing middot in client detail version: %q", info.Name)
			}
		}
	})

	t.Run("models_downloadable_toolbar_rail_height_parity", func(t *testing.T) {
		switchPage("models", func(v *viewState) { v.markModelsTabManual(modelsTabDownloadable) })
		search := requireRole(t, tt, ui.RoleTextField, tr("models.search.catalog_placeholder")).Bounds
		eng := requireRole(t, tt, ui.RolePopUpButton, tr("models.catalog.engine.label")).Bounds
		intentAll := requireRole(t, tt, ui.RoleButton, tr("models.catalog.intent.all")).Bounds
		compat := requireRole(t, tt, ui.RoleCheckBox, tr("models.catalog.only_compatible")).Bounds
		assertHeightParity(t, "catalog search vs intent chip", search, intentAll, 1.0)
		assertHeightParity(t, "catalog engine select vs intent chip", eng, intentAll, 1.0)
		assertHeightParity(t, "catalog search vs compat chip", search, compat, 1.0)
	})

	t.Run("benchmarks_history_toolbar_height_parity", func(t *testing.T) {
		switchPage("benchmarks", func(v *viewState) { v.benchmarksTab = benchmarksTabHistory })
		search := requireRole(t, tt, ui.RoleTextField, tr("dashboard.history.search_placeholder")).Bounds
		refresh := requireRole(t, tt, ui.RoleButton, tr("dashboard.history.refresh")).Bounds
		create := requireRole(t, tt, ui.RoleButton, tr("reports.action.create_from_history")).Bounds
		clear := requireRole(t, tt, ui.RoleButton, tr("common.table.clear_filters")).Bounds
		assertHeightParity(t, "history search vs refresh", search, refresh, 0.5)
		assertHeightParity(t, "history search vs create", search, create, 0.5)
		assertHeightParity(t, "history search vs clear", search, clear, 0.5)
	})

	t.Run("reports_sweeps_and_detail_omit_zero_speed_floor", func(t *testing.T) {
		switchPage("reports", func(v *viewState) { v.reportsTab = reportsTabSweeps })
		requireNoTexts(t, tt, "0.0000")
		s.openSweepFromReports("sweep-2026-001", "")
		s.notify()
		advanceSettle(tt, time.Second)
		requireNoTexts(t, tt, "0.0000")
		s.sweepResultUI().openedID = ""
	})

	t.Run("leaderboard_row_action_height_and_center_parity", func(t *testing.T) {
		switchPage("leaderboard", func(v *viewState) { v.community.leaderboard.tab = leaderboardTabOfficial })
		copyBtn := requireRole(t, tt, ui.RoleButton, tr("community.leaderboard.action.copy_cmd")).Bounds
		launchBtn := requireRole(t, tt, ui.RoleButton, tr("community.leaderboard.action.launch")).Bounds
		assertHeightParity(t, "leaderboard copy vs launch", copyBtn, launchBtn, 0.5)
		assertMidYParity(t, "leaderboard copy vs launch", copyBtn, launchBtn, 0.5)
	})

	t.Run("myspace_feedback_footer_height_parity", func(t *testing.T) {
		switchPage("space", func(v *viewState) { v.community.space.tab = spaceTabFeedback })
		closeBtn := requireRole(t, tt, ui.RoleButton, tr("community.space.feedback.close")).Bounds
		delBtn := requireRole(t, tt, ui.RoleButton, tr("community.space.feedback.delete")).Bounds
		assertHeightParity(t, "feedback close vs delete", closeBtn, delBtn, 0.5)
		assertMidYParity(t, "feedback close vs delete", closeBtn, delBtn, 0.5)
	})

	t.Run("settings_account_proxy_and_workspace_height_parity", func(t *testing.T) {
		switchPage("settings", func(v *viewState) { v.settingsTab = settingsTabGeneral })
		openSpace := requireMainRole(t, ui.RoleButton, tr("settings.community.open_workspace"))
		signOut := requireMainRole(t, ui.RoleButton, tr("settings.community.sign_out"))
		assertHeightParity(t, "settings open space vs sign out", openSpace, signOut, 0.5)

		switchPage("settings", func(v *viewState) { v.settingsTab = settingsTabNetwork })
		proxyIn := requireRole(t, tt, ui.RoleTextField, tr("settings.proxy.url_label")).Bounds
		proxyClear := requireRole(t, tt, ui.RoleButton, tr("settings.proxy.clear")).Bounds
		proxySave := requireRole(t, tt, ui.RoleButton, tr("settings.proxy.save")).Bounds
		assertHeightParity(t, "settings proxy input vs clear", proxyIn, proxyClear, 0.5)
		assertHeightParity(t, "settings proxy input vs save", proxyIn, proxySave, 0.5)

		switchPage("settings", func(v *viewState) { v.settingsTab = settingsTabWorkspace })
		wsIn := requireRole(t, tt, ui.RoleTextField, tr("settings.workspace.label")).Bounds
		wsBrowse := requireRole(t, tt, ui.RoleButton, trf("browse.button_label", "label", tr("settings.workspace.label"))).Bounds
		wsSave := requireRole(t, tt, ui.RoleButton, tr("common.save")).Bounds
		assertHeightParity(t, "settings workspace input vs browse", wsIn, wsBrowse, 0.5)
		assertHeightParity(t, "settings workspace input vs save", wsIn, wsSave, 0.5)
	})

	t.Run("services_empty_state_symmetrical_headers", func(t *testing.T) {
		sIdle := seedRichPageMatrixState(t, "services", false)
		sIdle.managedServices = nil
		sIdle.engineState = core.EngineState{}
		sIdle.gatewayStatus = core.GatewayStatus{}
		sIdle.servicesTab = servicesTabServices
		sIdle.notifications().hideScreenItems()
		ttIdle := mountPageMatrixShell(t, sIdle, 1400, 880, l10n.LanguageZhHans, false)
		defer ttIdle.Close()
		managedH := requireFind(t, ttIdle, tr("services.section.managed"))
		memH := requireFind(t, ttIdle, tr("services.memory_card.title"))
		assertMidYParity(t, "empty services section headers", managedH, memH, 1.0)
		heroCard := requireRole(t, ttIdle, ui.RoleGroup, tr("services.empty.hero_title")).Bounds
		memCard := requireRole(t, ttIdle, ui.RoleGroup, tr("services.memory_card.title")).Bounds
		if diff := math.Abs(float64(heroCard.Y - memCard.Y)); diff > 0.5 {
			t.Fatalf("empty services top cards misaligned: heroY=%.2f memY=%.2f", heroCard.Y, memCard.Y)
		}
		assertQuickStartRowsAligned(t, ttIdle)
	})

	t.Run("english_sidebar_workspace_switcher_shows_full_labels", func(t *testing.T) {
		restore := l10n.SetTestLocale(l10n.LanguageEn)
		defer restore()
		sEn := seedRichPageMatrixState(t, "overview", false)
		sEn.notifications().hideScreenItems()
		ttEn := mountPageMatrixShell(t, sEn, 1400, 880, l10n.LanguageEn, false)
		defer ttEn.Close()
		inf := requireFind(t, ttEn, tr("workspace.inference"))
		bm := requireFind(t, ttEn, tr("workspace.benchmark"))
		if inf.W <= 0 || bm.W <= 0 {
			t.Fatalf("expected visible full English workspace switcher labels: inf=%+v bm=%+v", inf, bm)
		}
		if bm.X+bm.W > sEn.shell.EffectiveSidebarWidth() {
			t.Fatalf("Benchmark label overflowed sidebar: bm=%+v sidebarW=%.1f", bm, sEn.shell.EffectiveSidebarWidth())
		}
		defer design.SetDefaultFontSize(design.FontSizeDefault)
		for _, fontSize := range []string{design.FontSizeDefault, design.FontSizeLarge, design.FontSizeLarger} {
			sEn.applyFontSizeVal(fontSize)
			sEn.shell.SetLeftWidth(320)
			sEn.notify()
			advanceSettle(ttEn, 300*time.Millisecond)
			fullInf := requireFind(t, ttEn, tr("workspace.inference")).W
			fullBm := requireFind(t, ttEn, tr("workspace.benchmark")).W
			for _, w := range []float32{200, 220, 222, 224, 226, 228, 232, 240, 260} {
				sEn.shell.SetLeftWidth(w)
				sEn.notify()
				advanceSettle(ttEn, 200*time.Millisecond)
				infR, okInf := ttEn.Find(tr("workspace.inference"))
				bmR, okBm := ttEn.Find(tr("workspace.benchmark"))
				if okInf != okBm {
					t.Fatalf("font=%s width=%.0f: inconsistent icon-only fallback inf=%v bm=%v", fontSize, w, okInf, okBm)
				}
				if okInf && infR.W+0.1 < fullInf {
					t.Fatalf("font=%s width=%.0f: Inference truncated %.3f < %.3f", fontSize, w, infR.W, fullInf)
				}
				if okBm && bmR.W+0.1 < fullBm {
					t.Fatalf("font=%s width=%.0f: Benchmark truncated %.3f < %.3f", fontSize, w, bmR.W, fullBm)
				}
				if okBm && bmR.X+bmR.W > sEn.shell.EffectiveSidebarWidth() {
					t.Fatalf("font=%s width=%.0f: Benchmark overflowed sidebar", fontSize, w)
				}
			}
		}
	})
}
