package kubai

import (
	"image"
	"math"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var allIcons = []struct {
	name string
	file string
	fn   func() *ui.SVG
}{
	{"Activity", "activity", Activity},
	{"ArrowDown", "arrow-down", ArrowDown},
	{"ArrowLeft", "arrow-left", ArrowLeft},
	{"ArrowRight", "arrow-right", ArrowRight},
	{"ArrowUp", "arrow-up", ArrowUp},
	{"ArrowUpRight", "arrow-up-right", ArrowUpRight},
	{"Bell", "bell", Bell},
	{"Box", "cube", Box},
	{"Check", "check", Check},
	{"ChevronDown", "chevron-down", ChevronDown},
	{"ChevronRight", "chevron-right", ChevronRight},
	{"ChevronUp", "chevron-up", ChevronUp},
	{"CircleAlert", "circle-alert", CircleAlert},
	{"CircleArrowUp", "circle-arrow-up", CircleArrowUp},
	{"CircleCheck", "circle-check", CircleCheck},
	{"Clock", "clock", Clock},
	{"Code", "code", Code},
	{"Copy", "copy", Copy},
	{"Cpu", "cpu", Cpu},
	{"Download", "download", Download},
	{"ExternalLink", "external-link", ExternalLink},
	{"Eye", "eye", Eye},
	{"FileSearch", "file-search", FileSearch},
	{"FileText", "file-text", FileText},
	{"Folder", "folder", Folder},
	{"FolderOpen", "folder-open", FolderOpen},
	{"FolderPlus", "folder-plus", FolderPlus},
	{"Gauge", "gauge", Gauge},
	{"Globe", "globe", Globe},
	{"HardDrive", "hard-drive", HardDrive},
	{"History", "history", History},
	{"Inbox", "inbox", Inbox},
	{"Info", "info", Info},
	{"Layers", "layers", Layers},
	{"Link", "link", Link},
	{"List", "list", List},
	{"MessageSquare", "message-square", MessageSquare},
	{"Monitor", "monitor", Monitor},
	{"Moon", "moon", Moon},
	{"Play", "play", Play},
	{"Plus", "plus", Plus},
	{"RefreshCw", "sync", RefreshCw},
	{"RotateCw", "rotate-cw", RotateCw},
	{"Search", "search", Search},
	{"Server", "server", Server},
	{"Settings", "settings", Settings},
	{"Share", "share", Share},
	{"SlidersHorizontal", "sliders", SlidersHorizontal},
	{"Square", "stop", Square},
	{"Star", "star", Star},
	{"Sun", "sun", Sun},
	{"Trash", "trash", Trash},
	{"TriangleAlert", "triangle-alert", TriangleAlert},
	{"Unlink", "unlink", Unlink},
	{"X", "x", X},
}

func renderBox(fn func()) *image.RGBA {
	tt := ui.NewTesterWith(fn, 48, 48, ui.TesterOptions{})
	defer tt.Close()
	tt.SetScale(2)
	tt.Frame()
	return cloneRGBA(tt.Image())
}

func TestAllIconsHaveValidMotionSpecs(t *testing.T) {
	entries, err := specFS.ReadDir("spec")
	if err != nil {
		t.Fatalf("read spec dir: %v", err)
	}
	if len(entries) != len(allIcons) {
		t.Fatalf("spec file count = %d, want %d", len(entries), len(allIcons))
	}
	blank := renderBox(func() {
		ui.Box().Style(s.Width(48), s.Height(48))
	})
	for _, entry := range allIcons {
		svg := entry.fn()
		name, ok := NameOf(svg)
		if !ok || name != entry.file {
			t.Fatalf("%s: NameOf=%q,%v want %q", entry.name, name, ok, entry.file)
		}
		sp := SpecFor(svg)
		if sp == nil || !sp.HasMotion() || len(sp.Layers) == 0 {
			t.Fatalf("%s: invalid motion spec %+v", entry.name, sp)
		}
		mid := sp.DurationMs() * 0.35
		img := renderBox(func() {
			ui.Box().Style(s.Width(48), s.Height(48)).Draw(func(p *ui.Painter, r ui.Rect) {
				sp.Paint(p, r, mid, s.RGB(20, 24, 30))
			})
		})
		if diffPixels(blank, img) == 0 {
			t.Fatalf("%s: mid-motion frame at %.1fms matches blank background", entry.name, mid)
		}
	}
}

func TestMotionMathKeyEffects(t *testing.T) {
	bell := SpecByName("bell")
	pEarly := bell.Eval(30)
	if math.Abs(pEarly["body"].R) < 0.5 || pEarly["clapper"].R != 0 {
		t.Fatalf("bell early wiggle unexpected: body=%.3f clapper=%.3f", pEarly["body"].R, pEarly["clapper"].R)
	}
	if pLater := bell.Eval(120); math.Abs(pLater["clapper"].R) < 0.5 {
		t.Fatalf("bell clapper should wiggle after delay, got R=%.3f", pLater["clapper"].R)
	}

	chk := SpecByName("check")
	p0, pMid, pEnd := chk.Eval(0)["check"], chk.Eval(190)["check"], chk.Eval(400)["check"]
	if !p0.HasW || p0.W != 0 || pMid.W <= 0.4 || pMid.W >= 0.99 || pEnd.W < 0.999 {
		t.Fatalf("check draw progress unexpected: 0ms=%.3f 190ms=%.3f 400ms=%.3f", p0.W, pMid.W, pEnd.W)
	}

	fp := SpecByName("folder-plus")
	pBadge := fp.Eval(100)["badge"]
	if !pBadge.HasOrigin || (pBadge.Origin[0] == 12 && pBadge.Origin[1] == 12) {
		t.Fatalf("folder-plus badge origin should come from badge bounds, got %+v", pBadge.Origin)
	}

	globe := SpecByName("globe")
	if !globe.Loops() {
		t.Fatalf("globe should report Loops=true")
	}
	blank := renderBox(func() { ui.Box().Style(s.Width(48), s.Height(48)) })
	img := renderBox(func() {
		ui.Box().Style(s.Width(48), s.Height(48)).Draw(func(p *ui.Painter, r ui.Rect) {
			globe.Paint(p, r, 450, s.RGB(20, 24, 30))
		})
	})
	meridianHits := 0
	for y := 24; y <= 36; y++ {
		if img.RGBAAt(48, y) != blank.RGBAAt(48, y) {
			meridianHits++
		}
	}
	if meridianHits == 0 {
		t.Fatal("globe zero-crossing meridian did not draw along central vertical axis")
	}

	for _, name := range []string{"copy", "sliders"} {
		sp := SpecByName(name)
		found := false
		for _, l := range sp.Layers {
			if len(l.occluders) > 0 {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s: expected at least one layer with occluders", name)
		}
	}
}

func TestLazySpecCompilationAtRestAndReduceMotion(t *testing.T) {
	resetSpecCache()
	tt := ui.NewTesterWith(func() {
		btn := ui.ButtonBase().Style(s.Width(64), s.Height(64), s.Align(s.Center), s.Justify(s.Center)).Label("Bell")
		btn.Children(func() {
			Icon(Bell, 28, s.RGB(20, 24, 30), btn)
		})
	}, 80, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	defer tt.Close()
	tt.Frame()
	if n := cachedSpecCount(); n != 0 {
		t.Fatalf("expected 0 compiled specs at rest, got %d", n)
	}

	ttReduced := ui.NewTesterWith(func() {
		btn := ui.ButtonBase().Style(s.Width(64), s.Height(64), s.Align(s.Center), s.Justify(s.Center)).Label("Settings")
		btn.Children(func() {
			Icon(Settings, 28, s.RGB(20, 24, 30), btn)
		})
	}, 80, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer ttReduced.Close()
	ttReduced.Frame()
	ttReduced.MoveTo(ui.Point{X: 20, Y: 20})
	ttReduced.Advance(140 * time.Millisecond)
	if n := cachedSpecCount(); n != 0 {
		t.Fatalf("expected 0 compiled specs under ReduceMotion hover, got %d", n)
	}

	tt.MoveTo(ui.Point{X: 20, Y: 20})
	tt.Advance(60 * time.Millisecond)
	if n := cachedSpecCount(); n != 1 {
		t.Fatalf("expected exactly 1 compiled spec after hover, got %d", n)
	}
}

func TestHoverTriggerPlaysAnimatesPixelsAndSettles(t *testing.T) {
	tt := ui.NewTesterWith(func() {
		btn := ui.ButtonBase().Style(s.Width(64), s.Height(64), s.Align(s.Center), s.Justify(s.Center)).Label("Refresh")
		btn.Children(func() {
			IconWithHover(RefreshCw, 28, s.RGB(90, 100, 110), s.RGB(10, 20, 30), btn)
		})
	}, 80, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	defer tt.Close()
	tt.Frame()
	restImg := cloneRGBA(tt.Image())

	tt.MoveTo(ui.Point{X: 6, Y: 6})
	tt.Advance(140 * time.Millisecond)
	midImg := cloneRGBA(tt.Image())
	if diffPixels(restImg, midImg) == 0 {
		t.Fatal("expected hovered RefreshCw icon to differ visually during motion")
	}

	tt.MoveTo(ui.Point{X: 78, Y: 78})
	tt.Advance(1300 * time.Millisecond)
	settledImg := cloneRGBA(tt.Image())
	if d := diffPixels(restImg, settledImg); d != 0 {
		t.Fatalf("expected settled icon to return to exact static rest frame, got %d differing pixels", d)
	}
}

func TestDisabledMidFlightDrawsStaticGlyph(t *testing.T) {
	col := s.RGB(20, 24, 30)
	ttRef := ui.NewTesterWith(func() {
		btn := ui.ButtonBase().Style(s.Width(64), s.Height(64), s.Align(s.Center), s.Justify(s.Center)).Label("Download")
		btn.Children(func() { Icon(Download, 28, col, btn) })
		btn.Disabled(true)
	}, 80, 80, ui.TesterOptions{})
	defer ttRef.Close()
	ttRef.Frame()
	refDisabled := cloneRGBA(ttRef.Image())

	disabled := ui.NewSignal(false)
	tt := ui.NewTesterWith(func() {
		btn := ui.ButtonBase().Style(s.Width(64), s.Height(64), s.Align(s.Center), s.Justify(s.Center)).Label("Download")
		btn.Children(func() { Icon(Download, 28, col, btn) })
		btn.Disabled(disabled)
	}, 80, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	defer tt.Close()
	tt.Frame()
	tt.MoveTo(ui.Point{X: 20, Y: 20})
	tt.Advance(120 * time.Millisecond)

	disabled.Set(true)
	tt.Frame()
	if d := diffPixels(refDisabled, tt.Image()); d != 0 {
		t.Fatalf("first disabled frame mid-draw differed from static disabled glyph by %d pixels", d)
	}
}

func TestLoopingIconStopsWhenFrameStepsPastCycleBoundary(t *testing.T) {
	globe := SpecByName("globe")
	var st iconMotionState
	if motionFinished(globe, &st, false, 500) {
		t.Fatal("globe should not stop at 500ms")
	}
	if motionFinished(globe, &st, false, 880) {
		t.Fatal("globe should not stop at 880ms")
	}
	if !motionFinished(globe, &st, false, 913) {
		t.Fatal("globe must stop on first frame stepping past locked 900ms boundary (913ms)")
	}

	tt := ui.NewTesterWith(func() {
		btn := ui.ButtonBase().Style(s.Width(64), s.Height(64), s.Align(s.Center), s.Justify(s.Center)).Label("Globe")
		btn.Children(func() {
			Icon(Globe, 28, s.RGB(20, 24, 30), btn)
		})
	}, 80, 80, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	defer tt.Close()
	tt.Frame()
	restImg := cloneRGBA(tt.Image())

	tt.MoveTo(ui.Point{X: 20, Y: 20})
	tt.Advance(500 * time.Millisecond)
	tt.MoveTo(ui.Point{X: 78, Y: 78})
	tt.Advance(200 * time.Millisecond) // ~716ms: still inside first 900ms cycle
	if diffPixels(restImg, tt.Image()) == 0 {
		t.Fatal("expected Globe to still animate inside first 900ms cycle")
	}

	tt.Advance(220 * time.Millisecond) // ~936ms: stepped past locked 900ms boundary
	settled1 := cloneRGBA(tt.Image())
	if d := diffPixels(restImg, settled1); d != 0 {
		t.Fatalf("expected Globe to stop on first frame past 900ms boundary, got %d differing pixels", d)
	}
	tt.Advance(200 * time.Millisecond)
	if d := diffPixels(settled1, tt.Image()); d != 0 {
		t.Fatalf("expected Globe to stay settled after stopping, got %d differing pixels", d)
	}
}

func resetSpecCache() {
	specMu.Lock()
	defer specMu.Unlock()
	clear(specCache)
}

func cachedSpecCount() int {
	specMu.Lock()
	defer specMu.Unlock()
	return len(specCache)
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	dst := image.NewRGBA(src.Bounds())
	copy(dst.Pix, src.Pix)
	return dst
}

func diffPixels(a, b *image.RGBA) int {
	bounds := a.Bounds()
	diffs := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				diffs++
			}
		}
	}
	return diffs
}
