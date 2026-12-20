package pages

import (
	"fmt"
	"image"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/inferyard"
)

// regionInkPixels counts crisp foreground pixels (text, icons, borders, accents)
// inside r on light theme surfaces. Entrance replays (opacity -> 0 at +16ms)
// collapse this count sharply compared to the settled baseline.
func regionInkPixels(im *image.RGBA, r ui.Rect) int {
	if im == nil {
		return 0
	}
	b := im.Bounds()
	x0, y0 := max(b.Min.X, int(r.X)), max(b.Min.Y, int(r.Y))
	x1, y1 := min(b.Max.X, int(r.X+r.W)), min(b.Max.Y, int(r.Y+r.H))
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	count := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := im.RGBAAt(x, y)
			if int(255-c.R)+int(255-c.G)+int(255-c.B) >= 96 {
				count++
			}
		}
	}
	return count
}

func unionRect(a, b ui.Rect) ui.Rect {
	if a.W <= 0 || a.H <= 0 {
		return b
	}
	if b.W <= 0 || b.H <= 0 {
		return a
	}
	x0, y0 := min(a.X, b.X), min(a.Y, b.Y)
	x1, y1 := max(a.X+a.W, b.X+b.W), max(a.Y+a.H, b.Y+b.H)
	return ui.Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

func TestEnginesPageActiveVenvUpdateDoesNotFlickerOrBumpRev(t *testing.T) {
	engines := []core.EngineAsset{
		{Name: "llama-server", Family: "llama-cpp", Version: "b5000", Path: "/opt/engines/llama-server", Managed: true},
		{Name: "mlx-lm", Family: "mlx-lm", Version: "0.24.0", Path: "/opt/engines/mlx-lm", Managed: true},
		{Name: "oMLX", Family: "omlx", Version: "0.8.5", Path: "/opt/engines/omlx-0.8.5/venv/bin/omlx", Managed: true},
		{Name: "PolyStrata", Family: "polystrata", Version: "0.9.1", Path: "/opt/engines/polystrata", Managed: true},
		{Name: "Strata", Family: "strata", Version: "0.4.0", Path: "/opt/engines/strata", Managed: true},
		{Name: "vLLM", Family: "vllm", Version: "0.8.2", Path: "/opt/engines/vllm", Managed: true},
	}
	s := newRegistryState("engines", engines, nil)
	_, _, otherPlatform, _ := s.engineCatalogGroups(s.ensureDownloadsUI(), s.downloadsHostPlatform())
	if len(otherPlatform) == 0 {
		t.Fatal("expected at least one other-platform engine in catalog")
	}
	otherFoldTitle := trf("downloads.engines.other_platform_fold", "count", strconv.Itoa(len(otherPlatform)))
	otherFirstName := otherPlatform[0].Name

	var hub *windowSignalHub
	tt := animatedReactiveTester(t, s, 1120, 1800, func() {
		hub = activeWindowHub()
		if len(s.downloads) == 0 {
			step, total := 2, 3
			overall := 45.0
			s.downloads = []core.DownloadTask{{
				TaskId: "upd-omlx-venv", Kind: "engine_update",
				DisplayName: "oMLX · 0.8.5 -> 0.8.7", OutName: "omlx",
				State: "downloading", Stage: "installing_packages",
				Step: &step, StepTotal: &total, OverallPercent: &overall,
				StartedAt: ui.Current().Now().Add(-10 * time.Second).Format(time.RFC3339Nano),
				Detail:    ptr("Using Python 3.12.16 environment at: /opt/engines/omlx-0.8.5/venv"),
			}}
		}
		ui.Column().Style(style.Width(style.Fill), style.Padding(16)).Children(s.enginesPageView)
	})

	// Open the other-platform fold and let initial stagger + fold animations settle.
	click(t, tt, otherFoldTitle)
	settleAnim(tt, 600*time.Millisecond)

	requireTexts(t, tt, "oMLX · 0.8.5 -> 0.8.7", otherFirstName)
	var installedRect ui.Rect
	for _, eng := range []string{"llama.cpp", "mlx-lm", "oMLX", "PolyStrata", "Strata", "vLLM"} {
		r, ok := tt.Find(eng)
		if !ok {
			t.Fatalf("expected installed engine %q visible on engines page, texts=%v", eng, tt.Texts())
		}
		installedRect = unionRect(installedRect, r)
	}
	foldRect := requireFind(t, tt, otherFirstName)
	settledInstalledInk := regionInkPixels(tt.Image(), installedRect)
	settledFoldInk := regionInkPixels(tt.Image(), foldRect)
	if settledInstalledInk < 100 || settledFoldInk < 20 {
		t.Fatalf("expected substantial settled ink: installed=%d fold=%d", settledInstalledInk, settledFoldInk)
	}

	// Advancing clock by 1500ms updates elapsed text locally with ZERO global rev bumps.
	revBefore, hubBefore := s.revSig().Peek(), hub.rev.Peek()
	elapsed10 := formatPolystrataPhaseElapsedFor(design.ContextLocale(), 10*time.Second)
	requireTexts(t, tt, elapsed10)
	tt.Advance(1500 * time.Millisecond)
	tt.Frame()
	if tt.HasText(elapsed10) {
		t.Fatalf("expected live elapsed text %q to advance after 1500ms, texts=%v", elapsed10, tt.Texts())
	}
	elapsed11 := formatPolystrataPhaseElapsedFor(design.ContextLocale(), 11*time.Second)
	elapsed12 := formatPolystrataPhaseElapsedFor(design.ContextLocale(), 12*time.Second)
	if !tt.HasText(elapsed11) && !tt.HasText(elapsed12) {
		t.Fatalf("expected updated elapsed text (%q or %q), texts=%v", elapsed11, elapsed12, tt.Texts())
	}
	if s.revSig().Peek() != revBefore || hub.rev.Peek() != hubBefore {
		t.Fatalf("elapsed tick bumped global rev: uiRev %d->%d hubRev %d->%d", revBefore, s.revSig().Peek(), hubBefore, hub.rev.Peek())
	}
	assertNoOwnedWrites(t, tt)

	// 3 rapid uv pip detail updates must NOT drop opacity or blank-flash installed rows or open fold.
	details := []string{
		"Resolved 42 packages in 180ms",
		"Prepared 12 packages in 210ms",
		"Installed 12 packages in 95ms",
	}
	for i, detail := range details {
		d := detail
		triggerRebuildStep(s, tt, func() { s.downloads[0].Detail = &d })
		requireTexts(t, tt, d)
		gotInstalledInk := regionInkPixels(tt.Image(), installedRect)
		gotFoldInk := regionInkPixels(tt.Image(), foldRect)
		if gotInstalledInk < int(float64(settledInstalledInk)*0.85) {
			t.Fatalf("update %d flashed Installed Engines rows at +16ms: settled=%d got=%d", i+1, settledInstalledInk, gotInstalledInk)
		}
		if gotFoldInk < int(float64(settledFoldInk)*0.85) {
			t.Fatalf("update %d flashed open other-platform fold at +16ms: settled=%d got=%d", i+1, settledFoldInk, gotFoldInk)
		}
		assertNoOwnedWrites(t, tt)
	}
}

func TestRemoteDrawersStayMountedAndPreserveHeaderAXAcrossRebuilds(t *testing.T) {
	t.Run("remote_model_drawer", func(t *testing.T) {
		s := remoteFormTestState("models", true)
		node := s.nodes.snapshots[0]
		s.nodes.remoteModelDetails = "model-qwen3-0.6b-q8"
		tt := animatedReactiveTester(t, s, 1120, 760, func() {
			s.remoteModelDrawer(node, inferyard.AssetScan{})
		})
		settleAnim(tt, 500*time.Millisecond)

		closeLabel := trf("common.drawer.close_title", "title", tr("downloads.model_drawer.title"))
		closeID := findAXNodeID(t, tt, closeLabel)
		drawerRect := requireFind(t, tt, closeLabel)
		panelRect := ui.Rect{X: max(0, drawerRect.X-420), Y: drawerRect.Y, W: 450, H: 220}
		settledInk := regionInkPixels(tt.Image(), panelRect)
		if settledInk < 80 {
			t.Fatalf("expected settled remote model drawer ink >= 80, got %d", settledInk)
		}

		for i := range 3 {
			triggerRebuildStep(s, tt, func() { s.refreshing = !s.refreshing })
			if gotID := findAXNodeID(t, tt, closeLabel); gotID != closeID {
				t.Fatalf("rebuild %d recreated remote model drawer close AX ID: %d -> %d", i+1, closeID, gotID)
			}
			if tt.Animating() {
				t.Fatalf("rebuild %d replayed remote model drawer entrance animation", i+1)
			}
			if gotInk := regionInkPixels(tt.Image(), panelRect); gotInk < int(float64(settledInk)*0.85) {
				t.Fatalf("rebuild %d dropped remote model drawer opacity: settled=%d got=%d", i+1, settledInk, gotInk)
			}
			assertNoOwnedWrites(t, tt)
		}
	})

	t.Run("remote_engine_drawer", func(t *testing.T) {
		s := remoteFormTestState("engines", true)
		node := s.nodes.snapshots[0]
		families := s.remoteEngineFamilies(node)
		if len(families) == 0 {
			t.Fatal("expected at least one remote engine family")
		}
		s.nodes.remoteEngineDetails = families[0].ID
		tt := animatedReactiveTester(t, s, 1120, 760, func() {
			s.remoteEngineDrawer(node)
		})
		settleAnim(tt, 500*time.Millisecond)

		closeLabel := trf("common.drawer.close_title", "title", tr("downloads.engine_drawer.title"))
		closeID := findAXNodeID(t, tt, closeLabel)
		drawerRect := requireFind(t, tt, closeLabel)
		panelRect := ui.Rect{X: max(0, drawerRect.X-420), Y: drawerRect.Y, W: 450, H: 220}
		settledInk := regionInkPixels(tt.Image(), panelRect)
		if settledInk < 80 {
			t.Fatalf("expected settled remote engine drawer ink >= 80, got %d", settledInk)
		}

		for i := range 3 {
			triggerRebuildStep(s, tt, func() { s.refreshing = !s.refreshing })
			if gotID := findAXNodeID(t, tt, closeLabel); gotID != closeID {
				t.Fatalf("rebuild %d recreated remote engine drawer close AX ID: %d -> %d", i+1, closeID, gotID)
			}
			if tt.Animating() {
				t.Fatalf("rebuild %d replayed remote engine drawer entrance animation", i+1)
			}
			if gotInk := regionInkPixels(tt.Image(), panelRect); gotInk < int(float64(settledInk)*0.85) {
				t.Fatalf("rebuild %d dropped remote engine drawer opacity: settled=%d got=%d", i+1, settledInk, gotInk)
			}
			assertNoOwnedWrites(t, tt)
		}
	})
}

func TestCaseDetailDrawerPreservesScrollAndSkipsReplayAcrossRebuilds(t *testing.T) {
	s := readyState("reports")
	open := true
	var longPrompt, longResp strings.Builder
	for i := 1; i <= 70; i++ {
		fmt.Fprintf(&longPrompt, "Prompt line %02d: verify scroll stability across background rebuilds.\n", i)
		fmt.Fprintf(&longResp, "Response line %02d: deterministic output body for case detail modal.\n", i)
	}
	item := caseDetailItem{
		Key: "case-scroll-1", CaseID: "CASE-SCROLL-01", Category: "coding",
		StateLabel: "Passed", StateKind: design.StateSuccess,
		Prompt: longPrompt.String(), Response: longResp.String(),
		Index: 0, Total: 3,
	}
	var modalSt *caseDetailModalState
	tt := animatedReactiveTester(t, s, 1080, 720, func() {
		modalSt = pageWindowState(caseDetailModalStateKey{key: "regress-case"}, func() caseDetailModalState {
			return caseDetailModalState{}
		})
		s.caseDetailDrawer("regress-case", open, item, func() { open = false })
	})
	settleAnim(tt, 500*time.Millisecond)

	promptScroll := modalSt.scrollState("case-prompt-scroll-" + item.Key)
	if promptScroll.MaxY() < 120 {
		t.Fatalf("expected scrollable prompt pane (MaxY >= 120), got %.1f", promptScroll.MaxY())
	}
	promptScroll.ScrollTo(0, 160)
	tt.Frame()
	settleAnim(tt, 1200*time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected scroll bar flash animation to settle before sampling baseline")
	}
	scrolledY := promptScroll.Y()
	if scrolledY < 100 {
		t.Fatalf("expected scroll offset >= 100 after ScrollTo, got %.1f", scrolledY)
	}

	titleRect := requireFind(t, tt, "CASE-SCROLL-01")
	modalSampleRect := ui.Rect{X: max(0, titleRect.X-16), Y: max(0, titleRect.Y-12), W: 480, H: 240}
	settledInk := regionInkPixels(tt.Image(), modalSampleRect)
	if settledInk < 80 {
		t.Fatalf("expected settled case modal ink >= 80, got %d", settledInk)
	}

	for i := range 3 {
		triggerRebuildStep(s, tt, func() { s.refreshing = !s.refreshing })
		if gotY := promptScroll.Y(); gotY < scrolledY-1 || gotY > scrolledY+1 {
			t.Fatalf("rebuild %d reset case detail scroll offset: want %.1f got %.1f", i+1, scrolledY, gotY)
		}
		if tt.Animating() {
			t.Fatalf("rebuild %d replayed case detail modal entrance", i+1)
		}
		if gotInk := regionInkPixels(tt.Image(), modalSampleRect); gotInk < int(float64(settledInk)*0.85) {
			t.Fatalf("rebuild %d dropped case detail modal opacity: settled=%d got=%d", i+1, settledInk, gotInk)
		}
		assertNoOwnedWrites(t, tt)
	}
}

func TestStudioNotificationsDoNotReplayOrBumpGlobalRevOnTimers(t *testing.T) {
	s := readyState("overview")
	s.pushNotification(studioNotification{
		Title: "Engine Upgrade Ready", Body: "oMLX 0.8.7 finished installing cleanly.",
		Kind: design.StateSuccess, AutoDismissAfter: 3500 * time.Millisecond,
	})
	var hub *windowSignalHub
	tt := animatedReactiveTester(t, s, 960, 640, func() {
		hub = activeWindowHub()
		s.studioNotifications()
	})
	settleAnim(tt, 600*time.Millisecond)

	titleRect := requireFind(t, tt, "Engine Upgrade Ready")
	cardSampleRect := ui.Rect{X: max(0, titleRect.X-40), Y: max(0, titleRect.Y-16), W: 320, H: 96}
	settledInk := regionInkPixels(tt.Image(), cardSampleRect)
	if settledInk < 80 {
		t.Fatalf("expected settled notification card ink >= 80, got %d", settledInk)
	}

	for i := range 3 {
		triggerRebuildStep(s, tt, func() { s.refreshing = !s.refreshing })
		requireFind(t, tt, "Engine Upgrade Ready")
		if gotInk := regionInkPixels(tt.Image(), cardSampleRect); gotInk < int(float64(settledInk)*0.85) {
			t.Fatalf("rebuild %d replayed EdgeEntrance on notification card: settled=%d got=%d", i+1, settledInk, gotInk)
		}
		assertNoOwnedWrites(t, tt)
	}

	// Hover + leave + expiry timers must run purely on notifOverlayState.tick without bumping global revs.
	uiRevBefore, hubRevBefore := s.revSig().Peek(), hub.rev.Peek()
	tt.MoveTo(titleRect.Center())
	tt.Advance(design.CardOpenDelay + 100*time.Millisecond)
	tt.Frame()
	tt.MoveTo(ui.Point{X: 12, Y: 12})
	tt.Advance(5 * time.Second)
	tt.Frame()

	if tt.HasText("Engine Upgrade Ready") {
		t.Fatalf("expected notification card to expire after AutoDismissAfter, texts=%v", tt.Texts())
	}
	if s.revSig().Peek() != uiRevBefore || hub.rev.Peek() != hubRevBefore {
		t.Fatalf("notification timers bumped global rev: uiRev %d->%d hubRev %d->%d", uiRevBefore, s.revSig().Peek(), hubRevBefore, hub.rev.Peek())
	}
	assertNoOwnedWrites(t, tt)
}

func TestStudioPopoverSurvivesRebuildWithoutReplay(t *testing.T) {
	s := readyState("overview")
	open := false
	tt := animatedReactiveTester(t, s, 640, 420, func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(24)).Children(func() {
			anchor := button("Open Popover").OnClick(func() {
				open = !open
				s.notify()
			})
			studioPopover(anchor, &open, popoverMotion{kind: design.MotionMenu, width: 220}, func(panel ui.Element) {
				popoverBody(panel, func() {
					ui.Text("Popover Stable Body")
				})
			})
		})
	})
	settleAnim(tt, 300*time.Millisecond)

	click(t, tt, "Open Popover")
	tt.MoveTo(ui.Point{X: 2, Y: 2})
	settleAnim(tt, 500*time.Millisecond)
	if !open {
		t.Fatal("expected popover to open on click")
	}
	bodyRect := requireFind(t, tt, "Popover Stable Body")
	popSampleRect := ui.Rect{X: max(0, bodyRect.X-16), Y: max(0, bodyRect.Y-16), W: bodyRect.W + 32, H: bodyRect.H + 32}
	settledInk := regionInkPixels(tt.Image(), popSampleRect)
	if settledInk < 30 {
		t.Fatalf("expected settled popover ink >= 30, got %d", settledInk)
	}

	for i := range 3 {
		triggerRebuildStep(s, tt, func() { s.refreshing = !s.refreshing })
		if !open {
			t.Fatalf("rebuild %d unexpectedly closed studioPopover", i+1)
		}
		requireFind(t, tt, "Popover Stable Body")
		if tt.Animating() {
			t.Fatalf("rebuild %d replayed popover entrance/bounce animation at +16ms", i+1)
		}
		if gotInk := regionInkPixels(tt.Image(), popSampleRect); gotInk < int(float64(settledInk)*0.85) {
			t.Fatalf("rebuild %d faded popover at +16ms: settled=%d got=%d", i+1, settledInk, gotInk)
		}
		assertNoOwnedWrites(t, tt)
	}

	// Closing and reopening must still play entrance animation cleanly.
	click(t, tt, "Open Popover")
	settleAnim(tt, 400*time.Millisecond)
	if open || tt.HasText("Popover Stable Body") {
		t.Fatalf("expected second click to close popover: open=%v", open)
	}
	click(t, tt, "Open Popover")
	if !open || !tt.Animating() {
		t.Fatalf("expected reopening closed popover to animate entrance: open=%v animating=%v", open, tt.Animating())
	}
	assertNoOwnedWrites(t, tt)
}

func TestSidebarCollapsePreservesPressGuardAcrossAsyncRefresh(t *testing.T) {
	s := readyState("overview")
	leftOpen := ui.NewSignal(true)
	bgStatus := "before-async"
	clicked := false

	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		design.SetMotionInstant(false)
		s.updateWindow = func(f func()) { c.Post(f) }
		ui.Themed(studioTheme).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				// Mirrors sidebar.Shell: collapsible left section mounts first and unmounts on collapse.
				ui.Show(leftOpen.Get, s.reactiveSection(func() {
					ui.Column().Style(style.Width(200), style.Padding(16)).Children(func() {
						ui.Text("Collapsible Sidebar")
					})
				}))
				ui.Column().Style(style.Grow(1), style.Padding(16), style.Gap(12)).Children(s.reactiveSection(func() {
					ui.Text(bgStatus)
					button("Commit Action").OnClick(func() {
						clicked = true
						s.notify()
					})
				}))
			})
		})
	}, 720, 360, ui.TesterOptions{})
	defer tt.Close()
	tt.Frame()
	requireTexts(t, tt, "Collapsible Sidebar", "before-async")

	// Collapse sidebar so its reactiveSection disposes.
	leftOpen.Set(false)
	tt.Frame()
	if tt.HasText("Collapsible Sidebar") {
		t.Fatal("expected collapsible sidebar to unmount when leftOpen is false")
	}

	// Hold pointer down on content button, fire s.notifyAsync(), verify rebuild defers until release.
	btnRect := requireFind(t, tt, "Commit Action")
	revBefore := s.revSig().Peek()
	tt.Press(btnRect.Center(), 0)
	bgStatus = "after-async"
	s.notifyAsync()
	tt.Frame()
	tt.Advance(64 * time.Millisecond)
	tt.Frame()
	if s.revSig().Peek() != revBefore || tt.HasText("after-async") {
		t.Fatalf("notifyAsync rebuilt while pointer was held after sidebar collapse: rev %d->%d texts=%v", revBefore, s.revSig().Peek(), tt.Texts())
	}

	tt.Release(btnRect.Center())
	tt.Frame()
	tt.Frame()
	if !clicked {
		t.Fatal("expected held content button click handler to fire cleanly on release")
	}
	if !tt.HasText("after-async") {
		t.Fatalf("expected deferred async update to render after release, texts=%v", tt.Texts())
	}
	assertNoOwnedWrites(t, tt)
}
