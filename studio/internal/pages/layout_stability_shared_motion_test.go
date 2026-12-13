package pages

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func motionTester(w, h int, fn func(*ui.Context)) *ui.Tester {
	return ui.NewTesterWith(func(c *ui.Context) {
		ui.Themed(c, studioTheme(c)).Fill().Children(func() { fn(c) })
	}, w, h, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
}

func TestSharedMotionHeaderActionsAndCenteredToastMorph(t *testing.T) {
	// #12: Sticky shell header right-anchored buttons never shoot off-screen right
	// when update-header-badge appears/disappears with ReduceMotion=false.
	s := readyState("services")
	s.registry.Engines = []core.EngineAsset{{Name: "llama-cpp", Family: "llama-cpp"}}
	s.registry.Models = []core.ModelAsset{{Name: "Qwen3-8B.gguf", Path: "/m/qwen.gguf", Available: true}}
	s.checks.Engines = map[string]core.EngineEligibility{
		"llama-cpp": {State: core.EngineCheckEligible, Family: "llama-cpp"},
	}

	const barW float32 = 900
	ttHdr := motionTester(960, 80, func(c *ui.Context) {
		ui.Box(c).Width(barW).Height(48).Children(func() {
			s.renderShellContentTitle(c, s.servicesPageHeader(c), nil)
		})
	})
	ttHdr.Frame()
	ttHdr.Advance(400 * time.Millisecond)
	ttHdr.Frame()

	ctaLbl := l10n.TR("common.action.start_model")
	cta0 := requireRole(t, ttHdr, ui.RoleButton, ctaLbl).Bounds
	s.updateState = core.UpdateState{
		State: core.UpdateDownloading, CurrentVersion: "0.0.51",
		Release: &core.UpdateRelease{Version: "0.0.52"},
	}
	for _, step := range []time.Duration{0, 60 * time.Millisecond, 150 * time.Millisecond, 400 * time.Millisecond} {
		if step > 0 {
			ttHdr.Advance(step)
		}
		ttHdr.Frame()
		cta := requireRole(t, ttHdr, ui.RoleButton, ctaLbl).Bounds
		if cta.X+cta.W > barW+0.5 || !almostEq(cta.X+cta.W, cta0.X+cta0.W, 1.0) {
			t.Fatalf("header CTA shot off-screen or shifted right edge at %v: before=%+v now=%+v barW=%.0f",
				step, cta0, cta, barW)
		}
	}

	// #12: updateSettingRow actions stay within row bounds when View button enters.
	sUpd := readyState("settings")
	sUpd.updateState = core.UpdateState{State: core.UpdateIdle, CurrentVersion: "0.0.51"}
	const rowW float32 = 720
	ttUpd := motionTester(780, 180, func(c *ui.Context) {
		ui.Column(c).Width(rowW).Children(func() { sUpd.updateSettingRow(c) })
	})
	ttUpd.Frame()
	ttUpd.Advance(400 * time.Millisecond)
	ttUpd.Frame()
	chkLbl := l10n.TR("update.action.check")
	chgLbl := l10n.TR("update.prompt.view_changelog")
	chk0 := requireRole(t, ttUpd, ui.RoleButton, chkLbl).Bounds
	chg0 := requireRole(t, ttUpd, ui.RoleButton, chgLbl).Bounds
	sUpd.updateState = core.UpdateState{
		State: core.UpdateAvailable, CurrentVersion: "0.0.51",
		Release: &core.UpdateRelease{Version: "0.0.52", ReleaseURL: "https://example.com/r"},
	}
	for _, step := range []time.Duration{0, 60 * time.Millisecond, 400 * time.Millisecond} {
		if step > 0 {
			ttUpd.Advance(step)
		}
		ttUpd.Frame()
		chk := requireRole(t, ttUpd, ui.RoleButton, chkLbl).Bounds
		chg := requireRole(t, ttUpd, ui.RoleButton, chgLbl).Bounds
		if chg.X+chg.W > rowW+1.0 {
			t.Fatalf("updateSettingRow changelog button shot outside row at %v: bounds=%+v rowW=%.0f", step, chg, rowW)
		}
		if chk.X < chk0.X-2.0 || chg.X < chg0.X-2.0 {
			t.Fatalf("updateSettingRow buttons jumped left at %v: chk %.1f->%.1f chg %.1f->%.1f", step, chk0.X, chk.X, chg0.X, chg.X)
		}
	}

	// #13: studioToasts morphs symmetrically around viewport center (no Frame-1 off-center snap).
	const winW = 800
	sToast := readyState("overview")
	sToast.enqueueProgressToast("morph-toast", "Saving")
	ttToast := motionTester(winW, 200, func(c *ui.Context) {
		sToast.flushToasts(c)
		studioToasts(c)
	})
	ttToast.Frame()
	ttToast.Advance(500 * time.Millisecond)
	ttToast.Frame()
	shortToast := requireRole(t, ttToast, ui.RoleStatus, "").Bounds
	midX := float32(winW) / 2
	if !almostEq(shortToast.X+shortToast.W/2, midX, 2.0) {
		t.Fatalf("initial toast not centered: bounds=%+v midX=%.1f", shortToast, midX)
	}
	sToast.resolveProgressToast("morph-toast", "Saved all benchmark results and updated workspace configuration", "Open", func() {})
	for _, step := range []time.Duration{0, 80 * time.Millisecond, 200 * time.Millisecond, 500 * time.Millisecond} {
		if step > 0 {
			ttToast.Advance(step)
		}
		ttToast.Frame()
		cur := requireRole(t, ttToast, ui.RoleStatus, "").Bounds
		center := cur.X + cur.W/2
		if !almostEq(center, midX, 3.0) {
			t.Fatalf("toast drifted off-center at %v: bounds=%+v center=%.1f want=%.1f", step, cur, center, midX)
		}
	}
}

func TestSharedHighContrastParityAndDialogWidthHint(t *testing.T) {
	// #14: HighContrast preserves exact dimensions for notice banners, dangerSection,
	// KPI strip tiles, and disabled/enabled engineActionButton.
	s := readyState("services")
	var stripR, bannerR, dangerR, kpiR, engDisR, engEnR ui.Rect
	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Themed(c, studioTheme(c)).Fill().Children(func() {
			ui.Column(c).Width(640).Gap(8).Children(func() {
				scale := stateScale(c, stateWarning)
				stripR = applyNeutralNoticeStrip(c, ui.Column(c).FillWidth(), scale, false).Children(func() {
					ui.Text(c, "Neutral strip")
				}).LayoutBounds()
				bannerR = applyNoticeBannerSurface(c, ui.Column(c).FillWidth(), stateDanger, stateScale(c, stateDanger), false, false).Children(func() {
					ui.Text(c, "Danger banner")
				}).LayoutBounds()
				dangerSection(c, "Danger", func() { ui.Box(c).FillWidth().Height(24) })
				dangerR = ui.Box(c).FillWidth().Height(1).LayoutBounds()
				kpiStrip(c, []kpiStripItem{{Label: "Speed", Value: "80", Unit: "tok/s"}})
				kpiR = ui.Box(c).FillWidth().Height(1).LayoutBounds()
				ui.Row(c).Gap(8).Children(func() {
					engDisR = engineHeaderActionButton(c, engineHeaderActionOptions{
						statusText: "Stopped", actionLabel: "Start", action: "start", kind: stateNeutral, disabled: true,
					}).LayoutBounds()
					engEnR = engineHeaderActionButton(c, engineHeaderActionOptions{
						statusText: "Stopped", actionLabel: "Start", action: "start", kind: stateNeutral, disabled: false,
					}).LayoutBounds()
				})
			})
		})
	}, 700, 560, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	s0, b0, d0, k0, ed0, ee0 := stripR, bannerR, dangerR, kpiR, engDisR, engEnR
	if !almostEq(ed0.H, ee0.H, 0.2) || !almostEq(ed0.W, ee0.W, 0.2) {
		t.Fatalf("engine action disabled vs enabled size mismatch: dis=%+v en=%+v", ed0, ee0)
	}
	tt.SetPreferences(ui.Preferences{ReduceMotion: true, HighContrast: true})
	tt.Frame()
	assertClose(t, "neutral strip H", s0.H, stripR.H, 0.2)
	assertClose(t, "notice banner H", b0.H, bannerR.H, 0.2)
	assertClose(t, "dangerSection tail Y", d0.Y, dangerR.Y, 0.2)
	assertClose(t, "kpiStrip tail Y", k0.Y, kpiR.Y, 0.2)
	assertClose(t, "engine disabled H in HC", ed0.H, engDisR.H, 0.2)
	assertClose(t, "engine disabled vs enabled H in HC", engEnR.H, engDisR.H, 0.2)
	_ = s

	// #16: alertDialogScaffold Frame-1 width hint matches Frame 2.
	open := true
	var hints []float32
	ttDlg := testUI(func(c *ui.Context) {
		alertDialogScaffold(c, &open, alertDialogSpec{
			Key: "parity-dlg", Title: "Confirm", WidthSpaces: 135,
			Body:    func() { hints = append(hints, estimatedContentWidth(c)); ui.Text(c, "Body") },
			Actions: func() { button(c, "OK") },
		})
	}, 860, 600)
	ttDlg.Frame()
	ttDlg.Frame()
	if len(hints) < 2 || !almostEq(hints[0], hints[1], 0.5) {
		t.Fatalf("alertDialogScaffold Frame-1/Frame-2 width hint mismatch: %v", hints)
	}
}

func TestSharedLoadingMinShowSidebarAccountAndNoticeNoBounce(t *testing.T) {
	// #17: loadingView honors LoadingMinShow (500ms) on persistent page-body host.
	sLoad := readyState("overview")
	sLoad.loaded = false
	ttLoad := testUI(func(c *ui.Context) { sLoad.contentView(c) }, 900, 640)
	ttLoad.Frame()
	ttLoad.Advance(loadingDelay + 20*time.Millisecond)
	ttLoad.Frame()
	if _, ok := ttLoad.Access(l10n.TR("common.loading.primary_content")); !ok {
		t.Fatalf("expected skeleton visible after LoadingDelay; texts=%v", ttLoad.Texts())
	}
	// Complete loading 50ms after skeleton appeared: skeleton MUST stay held for LoadingMinShow.
	ttLoad.Advance(50 * time.Millisecond)
	sLoad.loaded = true
	ttLoad.Frame()
	if _, ok := ttLoad.Access(l10n.TR("common.loading.primary_content")); !ok {
		t.Fatal("loadingView bypassed LoadingMinShow immediately on load completion")
	}
	ttLoad.Advance(loadingMinShow)
	ttLoad.Frame()
	if _, ok := ttLoad.Access(l10n.TR("common.loading.primary_content")); ok {
		t.Fatal("loadingView skeleton did not clear after LoadingMinShow elapsed")
	}

	// #17: sidebarAccountBar preserves exact height across signed-out <-> signed-in in en and zh-Hans.
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		restore := l10n.SetTestLocale(loc)
		sAcc := readyState("overview")
		sAcc.community.authLoaded, sAcc.community.authStamp = true, currentAuthDiskStamp()
		sAcc.community.authStatus = community.AuthStatus{Authenticated: false}
		var afterAcc ui.Rect
		ttAcc := testUI(func(c *ui.Context) {
			ui.Column(c).Width(232).Children(func() {
				sAcc.sidebarAccountBar(c)
				afterAcc = ui.Box(c).FillWidth().Height(10).LayoutBounds()
			})
		}, 260, 140)
		ttAcc.Frame()
		yOut := afterAcc.Y
		sAcc.community.authStatus = community.AuthStatus{Authenticated: true, GitHubLogin: "octocat", WorkspaceURL: "https://example.com"}
		ttAcc.Frame()
		yIn := afterAcc.Y
		restore()
		assertClose(t, loc+" sidebarAccountBar height", yOut, yIn, 0.5)
	}

	// #18: noticeBanner & warningBanner text update must NOT collapse-exit/re-enter (height stays stable).
	msg := "Waiting for local engine startup"
	var belowNotice ui.Rect
	ttNot := motionTester(640, 240, func(c *ui.Context) {
		ui.Column(c).Width(560).Gap(8).Children(func() {
			noticeBanner(c, noticeBannerOptions{Kind: stateWarning, Message: msg})
			warningBanner(c, msg)
			belowNotice = ui.Box(c).FillWidth().Height(16).LayoutBounds()
		})
	})
	ttNot.Frame()
	ttNot.Advance(400 * time.Millisecond)
	ttNot.Frame()
	y0 := belowNotice.Y
	msg = "Verifying local engine health now"
	ttNot.Frame()
	ttNot.Advance(60 * time.Millisecond)
	ttNot.Frame()
	assertClose(t, "noticeBanner/warningBanner update mid-frame", y0, belowNotice.Y, 1.0)
}

func TestSharedBusyButtonSelectBadgesBrandIconAndCommunityStability(t *testing.T) {
	// #18: busyHoldButton freezes idleWidth during 300ms delay (even if label changes) and matches natural width.
	busy, label := false, "Save Settings"
	var btnR ui.Rect
	ttBtn := testUI(func(c *ui.Context) {
		ui.Row(c).Children(func() { btnR = primaryActionButton(c, label, busy).LayoutBounds() })
	}, 400, 100)
	ttBtn.Frame()
	ttBtn.Frame()
	idleW := btnR.W
	busy, label = true, "X"
	ttBtn.Frame()
	ttBtn.Advance(150 * time.Millisecond)
	ttBtn.Frame()
	ttBtn.Advance(250 * time.Millisecond)
	ttBtn.Frame()
	assertClose(t, "busyHoldButton locked idleWidth", idleW, btnR.W, 1.0)

	// #18: morphingLabelButton with digits uses tabular numerals so 1/9 -> 8/9 keeps identical width.
	morphLbl := "Step 1 / 9"
	ttMorph := testUI(func(c *ui.Context) {
		ui.Row(c).Children(func() { morphingLabelButton(c, "morph-tnum", components.ButtonPrimary, sizeMD, morphLbl) })
	}, 400, 80)
	ttMorph.Frame()
	mw0 := requireRole(t, ttMorph, ui.RoleButton, morphLbl).Bounds.W
	morphLbl = "Step 8 / 9"
	ttMorph.Frame()
	mw1 := requireRole(t, ttMorph, ui.RoleButton, morphLbl).Bounds.W
	assertClose(t, "morphingLabelButton tabular digits width", mw0, mw1, 0.5)

	// #18: studioSelect scales MinHeight with large text scale.
	selVal := "a"
	ttSel := batch4Tester(400, 140, 1.5, func(c *ui.Context) {
		setActiveFontSize(core.FontSizeLarger)
		sel := studioSelect(c, &selVal)
		sel.Trigger.Label("Choice").Children(func() { ui.Text(c, "Option A").SingleLine() })
	})
	defer setActiveFontSize(core.FontSizeDefault)
	ttSel.Frame()
	if h := requireRole(t, ttSel, ui.RolePopUpButton, "Choice").Bounds.H; h <= 32 {
		t.Fatalf("expected studioSelect trigger MinHeight > 32 at 1.5x Larger font, got %.1f", h)
	}
	setActiveFontSize(core.FontSizeDefault)

	// #19: engineEligibilityBadgeMinWidth has zero shift across Eligible / Unavailable / Checking.
	badgeTxt := l10n.TR("engine.badge.eligible")
	var badgeSib ui.Rect
	ttBadge := testUI(func(c *ui.Context) {
		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			badge(c, badgeTxt, stateNeutral, badgeOptions{Size: sizeSM, Style: badgeDot}).
				MinWidth(engineEligibilityBadgeMinWidth(c))
			badgeSib = ui.Box(c).Size(20, 20).LayoutBounds()
		})
	}, 400, 80)
	ttBadge.Frame()
	bx0 := badgeSib.X
	for _, k := range []string{"common.unavailable", "engine.badge.checking", "engine.badge.unknown"} {
		badgeTxt = l10n.TR(k)
		ttBadge.Frame()
		assertClose(t, "engineEligibilityBadge "+k, bx0, badgeSib.X, 0.5)
	}

	// #19: sidebarQueueTaskStatusMinWidth keeps queue item status column stable across prep stages.
	sQ := readyState("benchmarks")
	task := core.RunTask{TaskId: "t-1", State: "starting", PreparationStage: "switching_service", Bundle: ptr("zh-core")}
	ttQ := testUI(func(c *ui.Context) {
		ui.Column(c).Width(280).Children(func() {
			sQ.renderSidebarQueueItem(c, core.NodeRuntimeSlice{Online: true}, task, sidebarQueueTaskStatusMinWidth(c))
		})
	}, 320, 80)
	ttQ.Frame()
	title0 := requireFind(t, ttQ, "zh-core")
	task.PreparationStage, task.State = "", "running"
	ttQ.Frame()
	title1 := requireFind(t, ttQ, "zh-core")
	assertClose(t, "queue item title width across prep->running", title0.W, title1.W, 0.5)

	// #3: brandIconBox respects AlignItems(ui.Start) directly without being dragged down by taller siblings,
	// while remaining vertically centered in AlignItems(ui.Center) rows.
	tall := false
	ttStart := testUI(func(c *ui.Context) {
		h := pick(tall, float32(100), float32(36))
		ui.Column(c).Width(320).Gap(12).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(8).Children(func() {
				brandIconBox(c, 36, 8, func() { ui.Box(c).Size(12, 12).Label("start-glyph") })
				ui.Box(c).Grow(1).Height(h)
			})
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				brandIconBox(c, 36, 8, func() { ui.Box(c).Size(12, 12).Label("center-glyph") })
				ui.Box(c).Grow(1).Height(h)
			})
		})
	}, 360, 260)
	ttStart.Frame()
	startY0 := requireAccessName(t, ttStart, "start-glyph").Bounds.Y
	tall = true
	ttStart.Frame()
	startY1 := requireAccessName(t, ttStart, "start-glyph").Bounds.Y
	centerY1 := requireAccessName(t, ttStart, "center-glyph").Bounds.Y
	assertClose(t, "brandIconBox AlignItems(ui.Start) stays top-anchored", startY0, startY1, 0.5)
	// In the AlignItems(ui.Center) row below (100px + 12px gap = y=112..212, center=162), glyph center should be ~162.
	assertClose(t, "brandIconBox AlignItems(ui.Center) stays centered", 112+50-6, centerY1, 1.0)

	// #19: diagnosticMetaRow scales label MinWidth at larger font, and workspace_mode_switcher adapts to zh-Hans.
	setActiveFontSize(core.FontSizeLarger)
	var metaMinW float32
	ttMeta := testUI(func(c *ui.Context) { metaMinW = diagnosticMetaLabelMinWidth(c) }, 400, 80)
	ttMeta.Frame()
	setActiveFontSize(core.FontSizeDefault)
	if metaMinW <= 76 {
		t.Fatalf("expected diagnosticMetaLabelMinWidth > 76 at Larger font, got %.1f", metaMinW)
	}
	restoreZH := l10n.SetTestLocale(l10n.LanguageZhHans)
	sZH := readyState("overview")
	ttZH := testUI(func(c *ui.Context) {
		ui.Box(c).Width(148).Children(func() { sZH.workspaceModeSwitcher(c) })
	}, 164, 80)
	ttZH.Frame()
	// At width=148 (itemW ~ 68.5 < old hardcoded 72), zh-Hans labels still fit and must stay visible.
	requireFind(t, ttZH, l10n.T(l10n.LanguageZhHans, "workspace.inference"))
	requireFind(t, ttZH, l10n.T(l10n.LanguageZhHans, "workspace.benchmark"))
	restoreZH()

	// #24 & #9: settingsCommunityButtons locks width across signingIn; drawer community shows loading skeleton.
	sComm := readyState("settings")
	sComm.community.authLoaded, sComm.community.authStamp = true, currentAuthDiskStamp()
	sComm.community.authStatus = community.AuthStatus{Authenticated: false}
	ttComm := testUI(func(c *ui.Context) {
		ui.Row(c).Children(func() { sComm.settingsCommunityButtons(c, sComm.community.authStatus) })
	}, 400, 80)
	ttComm.Frame()
	ttComm.Frame()
	signInLbl := l10n.TR("settings.community.sign_in")
	btn0 := requireRole(t, ttComm, ui.RoleButton, signInLbl).Bounds
	sComm.community.signingIn = true
	ttComm.Frame()
	ttComm.Advance(400 * time.Millisecond)
	ttComm.Frame()
	btn1 := requireRole(t, ttComm, ui.RoleButton, signInLbl).Bounds
	assertClose(t, "settingsCommunityButtons signingIn width", btn0.W, btn1.W, 1.0)

	sDraw := readyState("models")
	sDraw.community.aggregatesLoaded, sDraw.community.aggregatesFetched, sDraw.community.aggregatesFetching = true, true, true
	ttDraw := testUI(func(c *ui.Context) {
		sDraw.renderDrawerCommunityBenchmarks(c, "art-1", "local")
	}, 520, 300)
	ttDraw.Frame()
	if _, ok := ttDraw.Access(l10n.TR("common.loading.detail_content")); !ok {
		t.Fatalf("expected community loading skeleton while aggregatesFetching=true; texts=%v", ttDraw.Texts())
	}
}
