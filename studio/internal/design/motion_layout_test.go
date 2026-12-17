package design

import (
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestViewSwapAndTabPanelDoNotPaintExitingPixels(t *testing.T) {
	red := style.RGB(0xE0, 0x20, 0x20)
	white := style.RGB(0xFF, 0xFF, 0xFF)
	hasRedPixel := func(tt *ui.Tester) bool {
		img := tt.Image()
		if img == nil {
			t.Fatal("nil rendered image")
		}
		b := img.Bounds()
		for y := b.Min.Y; y < b.Max.Y; y += 2 {
			for x := b.Min.X; x < b.Max.X; x += 2 {
				c := img.RGBAAt(x, y)
				if c.R > 200 && c.G < 190 && c.B < 190 {
					return true
				}
			}
		}
		return false
	}

	t.Run("BeginViewSwapKeyed", func(t *testing.T) {
		pageSig := ui.NewSignal("a")
		tt := ui.NewTesterWith(func() {
			ui.Dynamic(func() {
				page := pageSig.Get()
				root := ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(white))
				swap := BeginViewSwapKeyed("test.swap", page, map[string]int{"a": 0, "b": 1}[page], false)
				root.Children(func() {
					if page == "a" {
						el := ui.Box().Key("page-a").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(red))
						swap.Enter(el)
					} else {
						el := ui.Box().Key("page-b").Style(style.Width(style.Fill), style.Height(style.Fill))
						swap.Enter(el)
					}
				})
			})
		}, 200, 120, ui.TesterOptions{})
		defer tt.Close()

		tt.Frame()
		if !hasRedPixel(tt) {
			t.Fatal("expected initial view A to paint red")
		}

		pageSig.Set("b")
		tt.Frame()
		tt.Advance(32 * time.Millisecond)
		if hasRedPixel(tt) {
			t.Fatal("exiting view A red pixels are still painted mid-transition (cross-fade ghosting)")
		}
	})

	t.Run("TabPanel", func(t *testing.T) {
		tabSig := ui.NewSignal(0)
		tt := ui.NewTesterWith(func() {
			ui.Dynamic(func() {
				idx := tabSig.Get()
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(white)).Children(func() {
					TabPanel("test-tabs", idx, 0, func() {
						if idx == 0 {
							ui.Box().Style(style.Width(style.Fill), style.Height(120), style.Background(red))
						} else {
							ui.Box().Style(style.Width(style.Fill), style.Height(120))
						}
					})
				})
			})
		}, 200, 120, ui.TesterOptions{})
		defer tt.Close()

		tt.Frame()
		if !hasRedPixel(tt) {
			t.Fatal("expected initial tab 0 to paint red")
		}

		tabSig.Set(1)
		tt.Frame()
		tt.Advance(32 * time.Millisecond)
		if hasRedPixel(tt) {
			t.Fatal("exiting tab 0 red pixels are still painted mid-transition (cross-fade ghosting)")
		}
	})
}
