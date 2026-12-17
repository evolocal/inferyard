package design

import (
	"image/color"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestSystemScrollbarVisibilityModeOverrideAndParsing(t *testing.T) {
	defer SetSystemScrollbarVisibilityOverride(nil)

	whenScrolling := ScrollbarModeWhenScrolling
	SetSystemScrollbarVisibilityOverride(&whenScrolling)
	if got := SystemScrollbarVisibilityMode(); got != ScrollbarModeWhenScrolling {
		t.Fatalf("override WhenScrolling: got %v", got)
	}

	always := ScrollbarModeAlways
	SetSystemScrollbarVisibilityOverride(&always)
	if got := SystemScrollbarVisibilityMode(); got != ScrollbarModeAlways {
		t.Fatalf("override Always: got %v", got)
	}

	SetSystemScrollbarVisibilityOverride(nil)
	if got := SystemScrollbarVisibilityMode(); got != ScrollbarModeAlways {
		t.Fatalf("test binary default should be Always, got %v", got)
	}

	if got := parseDarwinScrollbarPref("Always\n"); got != ScrollbarModeAlways {
		t.Fatalf("darwin Always parsed as %v", got)
	}
	if got := parseDarwinScrollbarPref("WhenScrolling\n"); got != ScrollbarModeWhenScrolling {
		t.Fatalf("darwin WhenScrolling parsed as %v", got)
	}
	if got := parseDarwinScrollbarPref("Automatic"); got != ScrollbarModeWhenScrolling {
		t.Fatalf("darwin Automatic parsed as %v", got)
	}
	if got := parseWindowsDynamicScrollbars(0, true); got != ScrollbarModeAlways {
		t.Fatalf("windows DynamicScrollbars=0 parsed as %v", got)
	}
	if got := parseWindowsDynamicScrollbars(1, true); got != ScrollbarModeWhenScrolling {
		t.Fatalf("windows DynamicScrollbars=1 parsed as %v", got)
	}
	if got := parseWindowsDynamicScrollbars(1, false); got != ScrollbarModeAlways {
		t.Fatalf("windows missing key should default Always, got %v", got)
	}
	if got := parseOtherScrollbarEnv("0"); got != ScrollbarModeAlways {
		t.Fatalf("other GTK_OVERLAY_SCROLLING=0 parsed as %v", got)
	}
	if got := parseOtherScrollbarEnv("1"); got != ScrollbarModeWhenScrolling {
		t.Fatalf("other GTK_OVERLAY_SCROLLING=1 parsed as %v", got)
	}
	if got := parseOtherScrollbarEnv(""); got != ScrollbarModeAlways {
		t.Fatalf("other empty GTK_OVERLAY_SCROLLING parsed as %v", got)
	}
}

func TestOverlayScrollbarWhenScrollingHidesAtRestAndRevealsOnScroll(t *testing.T) {
	defer SetSystemScrollbarVisibilityOverride(nil)
	whenScrolling := ScrollbarModeWhenScrolling
	SetSystemScrollbarVisibilityOverride(&whenScrolling)

	marker := s.RGB(235, 35, 95)
	scroll := ui.NewScrollState()
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		SetMotionInstant(true)
		th := ui.Untrack(func() ui.Theme { return *c.Theme() })
		ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
		th.Scrollbar = marker
		th.ScrollbarStyle.Thumb = marker
		th.ScrollbarStyle.Hover = marker
		th.ScrollbarStyle.Active = marker
		ui.Themed(&th).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			host := ui.Column().Key("ws-host").Style(s.Width(s.Fill), s.Height(s.Fill))
			host.Children(func() {
				sc := ui.ScrollView().Key("ws-sc").Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).
					TrackScroll(scroll).Scrollbars(false)
				sc.Children(func() {
					ui.Box().Style(s.Width(s.Fill), s.Height(1200))
				})
				RenderOverlayScrollbars(host, sc, OverlayScrollbarOptions{
					Key:      "ws-test",
					Scroll:   scroll,
					Vertical: true,
				})
			})
		})
	}, 300, 240, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	tt.Frame()

	hasMarker := func() bool {
		img := tt.Image()
		want := color.RGBA{R: marker.R, G: marker.G, B: marker.B, A: marker.A}
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				if img.RGBAAt(x, y) == want {
					return true
				}
			}
		}
		return false
	}

	if hasMarker() {
		t.Fatal("WhenScrolling scrollbar should stay hidden at rest before any scroll or hover")
	}

	scroll.ScrollTo(0, 120)
	tt.Frame()
	tt.Frame()
	if !hasMarker() {
		t.Fatal("WhenScrolling scrollbar should reveal when scroll offset changes")
	}

	tt.Advance(ScrollbarFadeDelay + ScrollbarFadeDuration + 50*time.Millisecond)
	tt.Frame()
	if hasMarker() {
		t.Fatal("WhenScrolling scrollbar should hide again after fade delay + duration")
	}
	assertCleanReactiveGraph(t, tt)
}

func assertCleanReactiveGraph(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("unexpected untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Fatalf("unexpected static effects: %v", se)
	}
	if ow := tt.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("unexpected owned writes: %v", ow)
	}
}

func TestHoverCoordinatorTooltipAndTruncatedLifecycle(t *testing.T) {
	var btn, truncText ui.Element
	var coord *HoverCoordinator
	longLabel := strings.Repeat("ExtremelyLongModelIdentifierName", 4)

	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		SetMotionInstant(true)
		th := ui.Untrack(func() ui.Theme { return *c.Theme() })
		ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
		ui.Themed(&th).Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16), s.Gap(12)).Children(func() {
			coord = SyncHoverCoordinator()
			TooltipGroup(ui.Row().Style(s.Gap(8)), func() {
				btn = ui.Button("Action").Ref(&btn)
				Tooltip(btn, "Run action tip")
				WithDisabledTooltip("Disabled reason tip", func() ui.Element {
					return ui.Button("Locked").Disabled(true)
				})
			})
			truncText = ui.Text(longLabel).Style(s.Width(100), s.MaxLines(1)).Ref(&truncText)
			TooltipIfTruncated(truncText, longLabel, longLabel, 12, false)
		})
	}, 420, 260, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	tt.Frame()

	btnRect := btn.Bounds()
	if btnRect.W <= 0 {
		t.Fatalf("button bounds missing: %+v", btnRect)
	}
	tt.MoveTo(ui.Point{X: btnRect.X + btnRect.W/2, Y: btnRect.Y + btnRect.H/2})
	if px, py, inWin := coord.Pointer(); !inWin || px <= 0 || py <= 0 {
		// Root pointer tracking updates on moves when no child intercepts OnPointerMove.
		t.Fatalf("expected coordinator pointer in window, got (%v,%v,%v)", px, py, inWin)
	}
	tt.Advance(700 * time.Millisecond)
	if _, ok := tt.Find("Run action tip"); !ok {
		t.Fatal("expected hover tooltip to appear after open delay")
	}
	tt.KeyPress(0, ui.KeyEscape)
	tt.Frame()
	if _, ok := tt.Find("Run action tip"); ok {
		t.Fatal("expected Escape to dismiss active tooltip")
	}

	// Truncated text reveals full text tooltip after layout.
	truncRect := truncText.Bounds()
	if !truncText.Truncated().Peek() {
		t.Fatalf("expected long text in 100px box to be truncated, bounds=%+v", truncRect)
	}
	tt.MoveTo(ui.Point{X: truncRect.X + truncRect.W/2, Y: truncRect.Y + truncRect.H/2})
	tt.Advance(700 * time.Millisecond)
	if _, ok := tt.Find(longLabel); !ok {
		t.Fatal("expected TooltipIfTruncated to show full label when hovered")
	}

	assertCleanReactiveGraph(t, tt)
}

func TestStickyHorizontalOverlayBarTracksParentVerticalScroll(t *testing.T) {
	parentScroll := ui.NewScrollState()
	hScroll := ui.NewScrollState()

	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		SetMotionInstant(true)
		th := ui.Untrack(func() ui.Theme { return *c.Theme() })
		ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
		ui.Themed(&th).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.ScrollView().Key("sticky-parent").Style(s.Width(s.Fill), s.Height(s.Fill)).
				TrackScroll(parentScroll).Scrollbars(false).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.Height(40))
				host := ui.Column().Key("sticky-h-host").Style(s.Width(s.Fill), s.MinWidth(0))
				host.Children(func() {
					sc := ui.ScrollView().Key("sticky-h-sc").
						Style(s.Width(s.Fill), s.MinWidth(0), s.Direction(s.Horizontal), s.Overflow(s.ScrollX)).
						TrackScroll(hScroll).Scrollbars(false)
					sc.Children(func() {
						ui.Box().Style(s.Width(1200), s.Height(900), s.NoShrink(true))
					})
					RenderOverlayScrollbars(host, sc, OverlayScrollbarOptions{
						Key:              "sticky-h",
						Scroll:           hScroll,
						Horizontal:       true,
						StickyHorizontal: true,
					})
				})
			})
		})
	}, 400, 300, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	tt.Frame()
	tt.Frame()

	stuckCol := color.RGBA{R: 208, G: 213, B: 221, A: 255}
	findStuckRow := func() (int, bool) {
		img := tt.Image()
		b := img.Bounds()
		for y := b.Max.Y - 1; y >= b.Min.Y; y-- {
			run := 0
			for x := b.Min.X; x < b.Max.X; x++ {
				if img.RGBAAt(x, y) == stuckCol {
					run++
					if run >= 24 {
						return y, true
					}
				} else {
					run = 0
				}
			}
		}
		return -1, false
	}

	y0, ok := findStuckRow()
	if !ok || y0 < 285 || y0 > 299 {
		t.Fatalf("initial sticky horizontal bar not pinned near bottom: ok=%v y=%d", ok, y0)
	}
	tt.Scroll(ui.Point{X: 200, Y: 150}, 0, 80)
	tt.Frame()
	y1, ok := findStuckRow()
	if !ok || abs32(float32(y1-y0)) > 2 {
		t.Fatalf("sticky bar shifted after downward scroll: initial=%d afterDown=%d ok=%v", y0, y1, ok)
	}
	tt.Scroll(ui.Point{X: 200, Y: 150}, 0, -50)
	tt.Frame()
	y2, ok := findStuckRow()
	if !ok || abs32(float32(y2-y0)) > 2 {
		t.Fatalf("sticky bar vanished or shifted after upward scroll: initial=%d afterUp=%d ok=%v", y0, y2, ok)
	}
	assertCleanReactiveGraph(t, tt)
}

func TestFitSpanHeightPreventsChineseHoverCardClipping(t *testing.T) {
	title := strings.Repeat("请比较不同模型的推理能力", 5)
	preview := strings.Repeat("模型推理速度会随上下文长度变化。", 8)
	var gotTitle, gotPreview string
	var titleH, previewH float32
	var titleMaxH, previewMaxH float32
	painted := false

	tt := ui.NewTester(func() {
		c := ui.Current()
		th := ui.Untrack(func() ui.Theme { return *c.Theme() })
		ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
		ui.Themed(&th).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			tk := ui.Untrack(TokensOf)
			titleMaxH = tk.Type.Caption * 3.4
			previewMaxH = tk.Type.ShellDetail * 3.4
			ui.Box().Key("fit-span-probe").Style(s.Width(s.Fill), s.Height(s.Fill)).Draw(func(p *ui.Painter, _ ui.Rect) {
				painted = true
				tSpan := ui.Span{Text: title, Style: s.Of(s.FontSize(tk.Type.Caption), s.FontWeight(600))}
				pSpan := ui.Span{Text: preview, Style: s.FontSize(tk.Type.ShellDetail)}
				fitT, _, hT := fitSpanHeight(p, 232, titleMaxH, tSpan)
				fitP, _, hP := fitSpanHeight(p, 272, previewMaxH, pSpan)
				gotTitle, titleH = fitT.Text, hT
				gotPreview, previewH = fitP.Text, hP
			})
		})
	}, 400, 240)
	tt.Frame()

	if !painted {
		t.Fatal("paint callback did not run")
	}
	if titleH > titleMaxH+0.5 {
		t.Fatalf("fitted Chinese title height %.2f exceeds max %.2f: %q", titleH, titleMaxH, gotTitle)
	}
	if previewH > previewMaxH+0.5 {
		t.Fatalf("fitted Chinese preview height %.2f exceeds max %.2f: %q", previewH, previewMaxH, gotPreview)
	}
	if !strings.HasSuffix(gotTitle, "…") || !strings.HasSuffix(gotPreview, "…") {
		t.Fatalf("expected overflowing Chinese copy to be ellipsized cleanly, got title=%q preview=%q", gotTitle, gotPreview)
	}
}
