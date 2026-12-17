package design

import (
	"image/color"
	"strings"
	"testing"
	"time"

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

	marker := ui.RGB(235, 35, 95)
	var scroll ui.ScrollState
	tt := ui.NewTesterWith(func(c *ui.Context) {
		SetMotionInstant(c, true)
		th := *c.Theme()
		ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
		th.Scrollbar = marker
		th.ScrollbarStyle.Thumb = marker
		th.ScrollbarStyle.Hover = marker
		th.ScrollbarStyle.Active = marker
		ui.Themed(c, &th).Fill().Children(func() {
			host := ui.Column(c.Key("ws-host")).Fill()
			host.Children(func() {
				sc := ui.Scroll(c.Key("ws-sc")).FillWidth().Grow(1).MinHeight(0).
					TrackScroll(&scroll).Scrollbars(false)
				sc.Children(func() {
					ui.Box(c).FillWidth().Height(1200)
				})
				RenderOverlayScrollbars(c, host, sc, OverlayScrollbarOptions{
					Key:      "ws-test",
					Scroll:   &scroll,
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

	scroll.Y = 120
	tt.Frame()
	if !hasMarker() {
		t.Fatal("WhenScrolling scrollbar should reveal when scroll offset changes")
	}

	tt.Advance(ScrollbarFadeDelay + ScrollbarFadeDuration + 50*time.Millisecond)
	tt.Frame()
	if hasMarker() {
		t.Fatal("WhenScrolling scrollbar should hide again after fade delay + duration")
	}
}

func TestFitSpanHeightPreventsChineseHoverCardClipping(t *testing.T) {
	title := strings.Repeat("请比较不同模型的推理能力", 5)
	preview := strings.Repeat("模型推理速度会随上下文长度变化。", 8)
	var gotTitle, gotPreview string
	var titleH, previewH float32
	var titleMaxH, previewMaxH float32
	painted := false

	tt := ui.NewTester(func(c *ui.Context) {
		th := *c.Theme()
		ApplyPalette(&th, PaletteForAccent(AccentCobalt, false))
		ui.Themed(c, &th).Fill().Children(func() {
			tk := TokensOf(c)
			titleMaxH = tk.Type.Caption * 3.4
			previewMaxH = tk.Type.ShellDetail * 3.4
			ui.Box(c.Key("fit-span-probe")).Fill().Draw(func(p *ui.Painter, _ ui.Rect) {
				painted = true
				tSpan := ui.Span{Text: title, Size: tk.Type.Caption, Weight: 600}
				pSpan := ui.Span{Text: preview, Size: tk.Type.ShellDetail}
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
