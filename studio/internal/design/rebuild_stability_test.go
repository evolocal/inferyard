package design

import (
	"fmt"
	"image"
	"image/color"
	"runtime"
	"testing"
	"time"
	"weak"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func regionMeanRedness(im *image.RGBA, r ui.Rect) float64 {
	if im == nil {
		return 0
	}
	b := im.Bounds()
	x0, y0 := max(b.Min.X, int(r.X)+2), max(b.Min.Y, int(r.Y)+2)
	x1, y1 := min(b.Max.X, int(r.X+r.W)-2), min(b.Max.Y, int(r.Y+r.H)-2)
	if x1 <= x0 || y1 <= y0 {
		return 0
	}
	var sum float64
	var n int
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := im.RGBAAt(x, y)
			if diff := int(c.R) - int(c.G); diff > 0 {
				sum += float64(diff)
			}
			n++
		}
	}
	if n == 0 {
		return 0
	}
	return sum / float64(n)
}

func switchKnobCentroidX(im *image.RGBA, r ui.Rect) float32 {
	if im == nil {
		return 0
	}
	b := im.Bounds()
	x0, y0 := max(b.Min.X, int(r.X)), max(b.Min.Y, int(r.Y))
	x1, y1 := min(b.Max.X, int(r.X+r.W)), min(b.Max.Y, int(r.Y+r.H))
	var sumX float64
	var count int
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := im.RGBAAt(x, y)
			if c.R >= 245 && c.G >= 245 && c.B >= 245 {
				sumX += float64(x)
				count++
			}
		}
	}
	if count == 0 {
		return 0
	}
	return float32(sumX / float64(count))
}

func TestBeginStaggerListKeyedRebuildStability(t *testing.T) {
	red, white := style.RGB(0xD8, 0x20, 0x20), style.RGB(0xFF, 0xFF, 0xFF)
	rev := ui.NewSignal(0)
	rows := []string{"row-a", "row-b"}
	boxRects := map[string]ui.Element{}

	tt := ui.NewTesterWith(func() {
		ui.DynamicOn(rev.Get, func(_ int) {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(white), style.Padding(16)).Children(func() {
				list := BeginStaggerListKeyed("test.stagger.rows", 8)
				for _, k := range rows {
					key := k
					list.Item(key, func() {
						boxRects[key] = ui.Box().Key("box-"+key).Style(style.Width(style.Fill), style.Height(32), style.Background(red))
					})
				}
				list.End()
			})
		})
	}, 260, 200, ui.TesterOptions{})
	defer tt.Close()

	// Initial mount plays stagger entrance (row-b starts faded out).
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected initial BeginStaggerListKeyed mount to animate stagger entrance")
	}
	if redInit := regionMeanRedness(tt.Image(), boxRects["row-b"].Bounds()); redInit > 40 {
		t.Fatalf("expected staggered row-b to start faded out on initial mount, redness=%.1f", redInit)
	}

	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	settledA := regionMeanRedness(tt.Image(), boxRects["row-a"].Bounds())
	settledB := regionMeanRedness(tt.Image(), boxRects["row-b"].Bounds())
	if settledA < 140 || settledB < 140 {
		t.Fatalf("expected settled rows to be fully opaque, got A=%.1f B=%.1f", settledA, settledB)
	}

	// Outer DynamicOn rebuild with the same keys must NOT replay entrance.
	rev.Set(1)
	tt.Advance(16 * time.Millisecond)
	afterA := regionMeanRedness(tt.Image(), boxRects["row-a"].Bounds())
	afterB := regionMeanRedness(tt.Image(), boxRects["row-b"].Bounds())
	if afterA < settledA*0.9 || afterB < settledB*0.9 {
		t.Fatalf("existing rows replayed entrance on rebuild: settled=(%.1f,%.1f) after16ms=(%.1f,%.1f)", settledA, settledB, afterA, afterB)
	}

	// Inserting a genuinely new key animates only the new row.
	rows = []string{"row-a", "row-b", "row-c"}
	rev.Set(2)
	tt.Advance(16 * time.Millisecond)
	if curA := regionMeanRedness(tt.Image(), boxRects["row-a"].Bounds()); curA < settledA*0.9 {
		t.Fatalf("existing row-a flashed while inserting row-c: settled=%.1f cur=%.1f", settledA, curA)
	}
	if !tt.Animating() {
		t.Fatal("expected newly inserted row-c to trigger entrance animation")
	}
	if curC := regionMeanRedness(tt.Image(), boxRects["row-c"].Bounds()); curC > 40 {
		t.Fatalf("expected newly inserted row-c to still be fading in at +16ms, redness=%.1f", curC)
	}
	tt.Advance(600 * time.Millisecond)
	tt.Frame()
	if settledC := regionMeanRedness(tt.Image(), boxRects["row-c"].Bounds()); settledC < 140 {
		t.Fatalf("expected newly inserted row-c to settle opaque, got redness=%.1f", settledC)
	}
	// Empty key treats list as already mounted (no entrance replay on rebuild).
	if emptyList := BeginStaggerListKeyed("", 8); !emptyList.settledOnly {
		t.Fatal("expected empty key BeginStaggerListKeyed to set settledOnly=true")
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}

func TestFoldKeyedRebuildDoesNotReplayEntrance(t *testing.T) {
	red, white := style.RGB(0xD8, 0x20, 0x20), style.RGB(0xFF, 0xFF, 0xFF)
	rev := ui.NewSignal(0)
	var bodyBox ui.Element

	tt := ui.NewTesterWith(func() {
		ui.DynamicOn(rev.Get, func(_ int) {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(white), style.Padding(16)).Children(func() {
				FoldKeyed("fold-stab-key", "Advanced Options", func() {
					bodyBox = ui.Box().Key("fold-body").Style(style.Width(style.Fill), style.Height(48), style.Background(red))
				})
			})
		})
	}, 320, 200, ui.TesterOptions{})
	defer tt.Close()

	tt.Frame()
	if err := tt.Click("Advanced Options"); err != nil {
		t.Fatalf("click fold trigger: %v", err)
	}
	// Click ends with a 16ms frame (< tk.Lag 40ms), so entrance should still be animating at low opacity.
	if !tt.Animating() {
		t.Fatal("expected FoldKeyed open click to animate")
	}
	if early := regionMeanRedness(tt.Image(), bodyBox.Bounds()); early > 40 {
		t.Fatalf("expected FoldKeyed body to start faded out on click open, redness=%.1f", early)
	}

	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	settledRect := bodyBox.Bounds()
	settled := regionMeanRedness(tt.Image(), settledRect)
	if settled < 140 {
		t.Fatalf("expected settled fold body to be fully opaque, redness=%.1f rect=%+v", settled, settledRect)
	}

	// Rebuild outer DynamicOn while fold is open: must NOT drop opacity or collapse.
	rev.Set(1)
	tt.Advance(16 * time.Millisecond)
	if after := regionMeanRedness(tt.Image(), settledRect); after < settled*0.9 {
		t.Fatalf("FoldKeyed replayed entrance on outer rebuild: settled=%.1f after16ms=%.1f", settled, after)
	}

	// Closing resets animatedOpen so reopening animates again.
	if err := tt.Click("Advanced Options"); err != nil {
		t.Fatalf("close fold trigger: %v", err)
	}
	tt.Advance(500 * time.Millisecond)
	tt.Frame()
	if err := tt.Click("Advanced Options"); err != nil {
		t.Fatalf("reopen fold trigger: %v", err)
	}
	if !tt.Animating() {
		t.Fatal("expected FoldKeyed to animate again when reopened after closing")
	}
	if reopenEarly := regionMeanRedness(tt.Image(), bodyBox.Bounds()); reopenEarly > 40 {
		t.Fatalf("expected reopened fold body to replay entrance from faded start, redness=%.1f", reopenEarly)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}

func TestOverlayScrollbarPersistsActivityAcrossRebuild(t *testing.T) {
	defer SetSystemScrollbarVisibilityOverride(nil)
	whenScrolling := ScrollbarModeWhenScrolling
	SetSystemScrollbarVisibilityOverride(&whenScrolling)
	marker := style.RGB(235, 35, 95)
	scroll := ui.NewScrollState()
	rev := ui.NewSignal(0)
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		SetMotionInstant(true)
		th := ui.Untrack(func() ui.Theme { return *c.Theme() })
		ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
		th.Scrollbar, th.ScrollbarStyle.Thumb, th.ScrollbarStyle.Hover, th.ScrollbarStyle.Active = marker, marker, marker, marker
		ui.Themed(&th).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.DynamicOn(rev.Get, func(_ int) {
				host := ui.Column().Key("sb-rebuild-host").Style(style.Width(style.Fill), style.Height(style.Fill))
				host.Children(func() {
					sc := ui.ScrollView().Key("sb-rebuild-sc").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).
						TrackScroll(scroll).Scrollbars(false)
					sc.Children(func() { ui.Box().Style(style.Width(style.Fill), style.Height(1200)) })
					RenderOverlayScrollbars(host, sc, OverlayScrollbarOptions{Key: "sb-rebuild-persist", Scroll: scroll, Vertical: true})
				})
			})
		})
	}, 300, 240, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()
	tt.Frame()
	tt.Frame()
	hasMarker := func() bool {
		img := tt.Image()
		want := color.RGBA{R: marker.R, G: marker.G, B: marker.B, A: marker.A}
		for y := img.Bounds().Min.Y; y < img.Bounds().Max.Y; y++ {
			for x := img.Bounds().Min.X; x < img.Bounds().Max.X; x++ {
				if img.RGBAAt(x, y) == want {
					return true
				}
			}
		}
		return false
	}
	if hasMarker() {
		t.Fatal("WhenScrolling scrollbar should stay hidden at rest")
	}
	scroll.ScrollTo(0, 120)
	tt.Frame()
	tt.Frame()
	if !hasMarker() {
		t.Fatal("expected scrollbar to appear on scroll")
	}
	tt.Advance(120 * time.Millisecond)
	rev.Set(1)
	tt.Frame()
	tt.Frame()
	if !hasMarker() {
		t.Fatal("WhenScrolling scrollbar vanished on outer DynamicOn rebuild")
	}
	tt.Advance(ScrollbarFadeDelay + ScrollbarFadeDuration + 50*time.Millisecond)
	tt.Frame()
	if hasMarker() {
		t.Fatal("WhenScrolling scrollbar should hide after fade delay + duration")
	}
	assertCleanReactiveGraph(t, tt)
}

func TestHoverCoordinatorSurvivesFirstCallerUnmount(t *testing.T) {
	showFirst := ui.NewSignal(true)
	pointerDowns := 0

	tt := ui.NewTesterWith(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Show(showFirst, func() {
				SyncHoverCoordinator()
				ui.Text("transient-first-caller")
			})
			AddWindowInputObserver(func(ev ui.InputEvent) {
				if ev.Kind == ui.InputPointerDown {
					pointerDowns++
				}
			})
			ui.Box().Style(style.Width(style.Fill), style.Grow(1))
		})
	}, 240, 160, ui.TesterOptions{})
	defer tt.Close()

	tt.Frame()
	tt.ClickAt(ui.Point{X: 120, Y: 100})
	if pointerDowns != 1 {
		t.Fatalf("expected 1 pointer down before unmount, got %d", pointerDowns)
	}

	showFirst.Set(false)
	tt.Frame()
	if _, ok := tt.Find("transient-first-caller"); ok {
		t.Fatal("expected transient first caller to unmount")
	}

	tt.ClickAt(ui.Point{X: 120, Y: 100})
	if pointerDowns != 2 {
		t.Fatalf("expected input observer to keep receiving InputPointerDown after first caller unmount, got %d", pointerDowns)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}

func TestSwitchAnimatesSmoothlyAcrossImmediateDynamicRebuild(t *testing.T) {
	on := ui.NewSignal(false)
	extraRev := ui.NewSignal(0)

	tt := ui.NewTesterWith(func() {
		ui.Dynamic(func() {
			_ = on.Get()
			_ = extraRev.Get()
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16)).Children(func() {
				Switch(on, "Dynamic Switch", SwitchOptions{HideLabel: true})
			})
		})
	}, 240, 120, ui.TesterOptions{})
	defer tt.Close()

	tt.Frame()
	rect, ok := tt.Find("Dynamic Switch")
	if !ok {
		t.Fatal("switch not found")
	}
	offX := switchKnobCentroidX(tt.Image(), rect)

	// Click switch; on.Set(true) immediately triggers outer ui.Dynamic rebuild.
	p := ui.Point{X: rect.X + rect.W/2, Y: rect.Y + rect.H/2}
	tt.PressButton(p, 0, 1)
	tt.ReleaseButton(p, 0) // ends with 16ms frame
	if !on.Peek() {
		t.Fatal("expected click to toggle switch on")
	}
	if !tt.Animating() {
		t.Fatal("expected switch to animate across immediate ui.Dynamic rebuild")
	}
	earlyX := switchKnobCentroidX(tt.Image(), rect)

	// Advance to ~80ms (40% of 200ms) -> knob must be mid-travel.
	tt.Advance(64 * time.Millisecond)
	midX := switchKnobCentroidX(tt.Image(), rect)

	// Mid-flight outer rebuild must continue smoothly without jumping.
	extraRev.Set(1)
	tt.Frame()
	midAfterRebuildX := switchKnobCentroidX(tt.Image(), rect)

	tt.Advance(220 * time.Millisecond)
	tt.Frame()
	onX := switchKnobCentroidX(tt.Image(), rect)

	if onX <= offX+10 {
		t.Fatalf("expected ON knob centroid to travel right of OFF: offX=%.2f onX=%.2f", offX, onX)
	}
	if earlyX >= onX-4 {
		t.Fatalf("switch snapped to ON immediately after rebuild: offX=%.2f earlyX=%.2f onX=%.2f", offX, earlyX, onX)
	}
	if !(midX > offX+1.5 && midX < onX-1.5) {
		t.Fatalf("expected midpoint knob between OFF and ON: offX=%.2f midX=%.2f onX=%.2f", offX, midX, onX)
	}
	if midAfterRebuildX < midX-1 || midAfterRebuildX > onX {
		t.Fatalf("mid-flight rebuild caused knob jump: before=%.2f after=%.2f onX=%.2f", midX, midAfterRebuildX, onX)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}

func TestResourceLinePlotPreservesHoverAndSkipsTooltipReplayOnRebuild(t *testing.T) {
	red := style.RGB(0xD8, 0x20, 0x20)
	rev := ui.NewSignal(0)
	state := &ChartState{Index: -1}
	data := ChartData{
		Labels: []string{"t0", "t1", "t2", "t3"},
		Series: []ChartSeries{{ID: "cpu", Label: "CPU", Values: []float64{10, 45, 30, 65}}},
	}
	var tipSwatch ui.Element

	tt := ui.NewTesterWith(func() {
		ui.DynamicOn(rev.Get, func(_ int) {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16)).Children(func() {
				ResourceLinePlot(nil, state, data, ResourcePlotOptions{
					ID: "cpu-plot", Label: "CPU Usage", Height: 140,
					Detail: func(idx int) {
						tipSwatch = ui.Box().Key("tip-swatch").Style(style.Width(48), style.Height(20), style.Background(red))
						Text(fmt.Sprintf("point-%d", idx))
					},
				})
			})
		})
	}, 460, 220, ui.TesterOptions{})
	defer tt.Close()

	tt.Frame()
	tt.Frame()
	plotInfo, ok := tt.AccessByRole(ui.RoleGroup, "CPU Usage")
	if !ok {
		t.Fatal("plot group not found")
	}
	tt.MoveTo(ui.Point{X: plotInfo.Bounds.X + plotInfo.Bounds.W*0.45, Y: plotInfo.Bounds.Y + plotInfo.Bounds.H*0.5})
	if state.Index < 0 {
		t.Fatal("expected hover to select a chart data point")
	}
	selectedIdx := state.Index
	wantLabel := fmt.Sprintf("point-%d", selectedIdx)
	if _, ok := tt.Find(wantLabel); !ok {
		t.Fatalf("expected tooltip %q to appear on hover", wantLabel)
	}

	tt.Advance(300 * time.Millisecond)
	tt.Frame()
	settledRed := regionMeanRedness(tt.Image(), tipSwatch.Bounds())
	if settledRed < 140 {
		t.Fatalf("expected settled tooltip swatch to be fully opaque, redness=%.1f", settledRed)
	}

	// Rebuild outer DynamicOn while hovered: tooltip stays open without replaying entrance.
	rev.Set(1)
	tt.Advance(16 * time.Millisecond)
	if state.Index != selectedIdx {
		t.Fatalf("selected index lost across rebuild: got %d want %d", state.Index, selectedIdx)
	}
	if _, ok := tt.Find(wantLabel); !ok {
		t.Fatalf("tooltip %q vanished on rebuild", wantLabel)
	}
	if afterRed := regionMeanRedness(tt.Image(), tipSwatch.Bounds()); afterRed < settledRed*0.85 {
		t.Fatalf("tooltip replayed entrance on rebuild: settled=%.1f after16ms=%.1f", settledRed, afterRed)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("unexpected OwnedWrites: %v", w)
	}
}

func TestRebuildStabilityPrimitivesDoNotLeakWindowContext(t *testing.T) {
	cycle := func() weak.Pointer[ui.Context] {
		var wp weak.Pointer[ui.Context]
		on := ui.NewSignal(false)
		scroll := ui.NewScrollState()
		chartState := &ChartState{Index: -1}
		data := ChartData{Labels: []string{"a", "b"}, Series: []ChartSeries{{ID: "s", Label: "S", Values: []float64{1, 2}}}}
		tt := ui.NewTester(func() {
			wp = weak.Make(ui.Current())
			AddWindowInputObserver(func(ui.InputEvent) {})
			host := ui.Column().Key("gc-host").Style(style.Width(style.Fill), style.Height(style.Fill))
			host.Children(func() {
				sc := ui.ScrollView().Key("gc-sc").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).
					TrackScroll(scroll).Scrollbars(false)
				sc.Children(func() {
					list := BeginStaggerListKeyed("gc-list", 8)
					list.Item("k1", func() {
						var btn ui.Element
						btn = Button("GCBtn", ButtonSecondary).OnClick(func() { SuppressTooltipFor(btn) })
					})
					list.End()
					FoldKeyed("gc-fold", "GCFold", func() { Text("body") })
					Switch(on, "GCSwitch", SwitchOptions{HideLabel: true})
					ResourceLinePlot(nil, chartState, data, ResourcePlotOptions{ID: "gc-plot", Label: "GCPlot", Height: 120})
					ui.Box().Style(style.Width(style.Fill), style.Height(800))
				})
				RenderOverlayScrollbars(host, sc, OverlayScrollbarOptions{Key: "gc-sb", Scroll: scroll, Vertical: true})
			})
		}, 400, 300)
		tt.Frame()
		_ = tt.Click("GCBtn")
		on.Set(true)
		tt.Frame()
		tt.Close()
		return wp
	}

	var wps []weak.Pointer[ui.Context]
	for range 6 {
		wps = append(wps, cycle())
	}
	for range 8 {
		runtime.GC()
		runtime.Gosched()
	}
	live := 0
	for _, wp := range wps {
		if wp.Value() != nil {
			live++
		}
	}
	if live != 0 {
		t.Fatalf("expected all closed window contexts to be GC'd, live=%d/%d", live, len(wps))
	}
}
