package shell

import (
	"math"
	"runtime"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type ShellOptions struct {
	Title                       string
	Hidden, LeftToggleTrailing  bool
	LeftCollapsed               bool
	Width, Height               int
	MinWidth, MinHeight         int
	StateKey                    string
	Left, Content, ContentTitle func()
	LeftHeader                  func()
	LeftWidth, LeftMinWidth     int
	LeftMaxWidth                int
	Theme                       func() *ui.Theme
}

type shellCaptionWindow interface {
	Minimize()
	ToggleMaximize()
	IsMaximized() bool
	Close()
}

type Shell struct {
	window       *mygo.Window
	host         shellCaptionWindow
	options      ShellOptions
	leftOpen     *ui.Signal[bool]
	leftWidth    *ui.Signal[float32]
	leftProgress *ui.Animated
	maximized    *ui.Signal[bool]
}

var (
	shellIconsOnce         sync.Once
	panelLeftSVG, minusSVG *ui.SVG
)

func loadShellIcons() {
	shellIconsOnce.Do(func() {
		panelLeftSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="18" height="18" x="3" y="3" rx="2"/><path d="M9 3v18"/></svg>`))
		minusSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M5 12h14"/></svg>`))
	})
}

func NewShell(options ShellOptions) *Shell {
	s := newShell(options)
	v := mygo.VibrancyNone
	if runtime.GOOS == "darwin" {
		v = mygo.VibrancySidebar
	} else if runtime.GOOS == "windows" {
		v = mygo.VibrancyMica
	}
	o := s.options
	s.window = mygo.NewWindow(mygo.WindowOptions{
		Hidden: o.Hidden, Title: o.Title, Width: o.Width, Height: o.Height, MinWidth: o.MinWidth, MinHeight: o.MinHeight,
		StateKey: o.StateKey, TitleBarStyle: mygo.TitleBarHidden, HideWindowButtons: runtime.GOOS == "windows",
		TrafficLightPosition: &mygo.Point{X: 16, Y: 16}, Transparent: runtime.GOOS == "darwin", Vibrancy: v, Content: ui.View(s.view),
	})
	s.host = s.window
	if runtime.GOOS == "windows" {
		s.maximized.Set(s.window.IsMaximized())
		s.window.OnMaximize(func() { s.maximized.Set(true) })
		s.window.OnUnmaximize(func() { s.maximized.Set(false) })
	}
	return s
}

func NewHeadless(options ShellOptions) (*Shell, func()) { s := newShell(options); return s, s.view }

func newShell(o ShellOptions) *Shell {
	pos := func(v, def int) int {
		if v <= 0 {
			return def
		}
		return v
	}
	o.MinWidth, o.MinHeight = pos(o.MinWidth, 820), pos(o.MinHeight, 740)
	o.Width, o.Height = max(pos(o.Width, 820), o.MinWidth), max(pos(o.Height, 740), o.MinHeight)
	o.LeftMinWidth = pos(o.LeftMinWidth, 120)
	o.LeftWidth = max(pos(o.LeftWidth, 220), o.LeftMinWidth)
	if o.LeftMaxWidth > 0 {
		o.LeftMaxWidth = max(o.LeftMaxWidth, o.LeftMinWidth)
		o.LeftWidth = min(o.LeftWidth, o.LeftMaxWidth)
	}
	return &Shell{options: o, leftOpen: ui.NewSignal(!o.LeftCollapsed), leftWidth: ui.NewSignal(float32(o.LeftWidth)), maximized: ui.NewSignal(false)}
}

func (s *Shell) Window() *mygo.Window      { return s.window }
func (s *Shell) LeftWidth() float32        { return s.leftWidth.Get() }
func (s *Shell) LeftExpanded() bool        { return s.leftOpen.Get() }
func (s *Shell) SetLeftExpanded(open bool) { s.leftOpen.Set(open) }
func (s *Shell) LeftProgress() float32 {
	if s.leftProgress != nil {
		return s.leftProgress.Get()
	}
	if s.leftOpen.Get() {
		return 1
	}
	return 0
}
func (s *Shell) SetLeftWidth(w float32) {
	if math.IsNaN(float64(w)) || math.IsInf(float64(w), 0) {
		return
	}
	w = max(float32(s.options.LeftMinWidth), w)
	if s.options.LeftMaxWidth > 0 {
		w = min(w, float32(s.options.LeftMaxWidth))
	}
	s.leftWidth.Set(w)
}

func HeaderHeight() float32 {
	c := ui.Current()
	return max(48, c.TitleBar().Get().Height, c.Theme().Rem(3))
}
func IconButton(icon *ui.SVG, label string) ui.Element {
	return design.IconButton(icon, label, design.IconButtonPlain)
}

func headerBtn(c *ui.Context) ui.Element {
	sz := func() float32 { return max(32, c.Theme().Rem(2)) }
	return ui.ButtonBase().Style(style.Width(sz), style.Height(sz), style.Radius(func() float32 { return c.Theme().Radius }), style.TextColor(style.Palette.TextMuted), style.Hover(style.Background(style.Palette.Text.Alpha(0.08))), style.Pressed(style.Background(style.Palette.Text.Alpha(0.14))), style.Disabled(style.Background(style.Transparent), style.Opacity(0.45)))
}

func (s *Shell) view() {
	if s.options.Theme != nil {
		ui.Themed(s.options.Theme).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(s.build)
		return
	}
	s.build()
}

func (s *Shell) build() {
	loadShellIcons()
	c := ui.Current()
	vibrant, size, titleBar := c.Vibrancy(), c.Size(), c.TitleBar()
	c.Root().Style(style.Dynamic(func() style.Attr {
		if vibrant.Get() {
			return style.Background(style.Transparent)
		}
		return style.Attr{}
	}))
	leftProgress := ui.AnimateTo(func() float32 {
		if s.leftOpen.Get() {
			return 1
		}
		return 0
	}, ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseInOut})
	s.leftProgress = leftProgress
	maxLeftW := func() float32 {
		m := max(float32(0), size.Get().Width-3)
		if s.options.LeftMaxWidth > 0 {
			m = min(m, float32(s.options.LeftMaxWidth))
		}
		return m
	}
	leftW := func() float32 { return min(s.leftWidth.Get(), maxLeftW()) }
	leftInset := func() float32 {
		bar := titleBar.Get()
		in := max(8, bar.Left)
		if runtime.GOOS == "darwin" && bar.Left > 0 {
			in += 16
		}
		return in
	}
	captions := runtime.GOOS == "windows"
	rightInset := func() float32 {
		in := max(8, titleBar.Get().Right)
		if captions {
			in += 3*max(32, c.Theme().Rem(2)) + 8
		}
		return in
	}
	bg := style.Palette.Background.Alpha(1)
	vibOr := func(col style.Color) func() style.Color {
		return func() style.Color {
			if vibrant.Get() {
				return style.Transparent
			}
			return col
		}
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Overflow(style.Clip), style.Background(vibOr(bg))).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Show(func() bool { return leftProgress.Get() > 0 }, func() {
				ui.Column().Key("left").Style(style.Width(func() float32 { return leftW() * leftProgress.Get() }), style.NoShrink(true), style.Height(style.Fill), style.Overflow(style.Clip), style.Background(vibOr(style.Palette.Surface.Alpha(1)))).Children(func() {
					ui.Column().Style(style.Width(leftW), style.NoShrink(true), style.Height(style.Fill)).Disabled(func() bool { return !s.leftOpen.Get() }).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
							if s.options.Left != nil {
								s.options.Left()
							}
						})
					})
				})
			})
			ui.Column().Key("content").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(bg), style.Overflow(style.Clip)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					if s.options.Content != nil {
						s.options.Content()
					}
				})
				ui.Show(func() bool { return leftProgress.Get() > 0 }, func() {
					ui.Box().Key("separator").Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Bottom(0), style.Width(1), style.Background(style.Palette.Border.Alpha(.35)))
				})
			})
		})
		ui.Row().Key("header").Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Height(HeaderHeight), style.Align(style.Center), style.Padding(func() style.Edges {
			return style.Pad(c.Theme().Space(2), rightInset(), c.Theme().Space(2), leftInset())
		})).DragWindow().Children(func() {
			toggleSz := func() float32 { return max(32, c.Theme().Rem(2)) }
			curLeftW := func() float32 { return leftW() * leftProgress.Get() }
			trailingLeadW := func() float32 {
				if !s.options.LeftToggleTrailing {
					return 0
				}
				return max(float32(0), curLeftW()-8-leftInset()-toggleSz())
			}
			contentInset := func() float32 {
				return max(float32(8), curLeftW()+16-leftInset()-trailingLeadW()-toggleSz())
			}
			if s.options.LeftToggleTrailing {
				ui.Row().Key("left-header").Style(style.Width(trailingLeadW), style.NoShrink(true), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.End), style.Overflow(style.Clip)).Children(func() {
					if s.options.LeftHeader != nil {
						showLeadingHeader := ui.NewMemo(func() bool {
							return s.leftOpen.Get() && trailingLeadW() > 0
						})
						ui.Show(showLeadingHeader, func() {
							ui.Row().Style(style.NoShrink(true), style.Height(style.Fill), style.Align(style.Center)).Children(s.options.LeftHeader)
						})
					}
				})
			}
			IconButton(panelLeftSVG, l10n.T(c.Locale(), "common.shell.toggle_sidebar")).OnClick(func() { s.SetLeftExpanded(!s.leftOpen.Peek()) })
			var inlineHeader *ui.Memo[bool]
			if !s.options.LeftToggleTrailing && s.options.LeftHeader != nil {
				inlineHeader = ui.NewMemo(func() bool {
					return s.leftOpen.Get() && contentInset() > 24
				})
				ui.Show(inlineHeader, func() {
					ui.Row().Key("left-header").Style(style.Width(func() float32 { return max(0, contentInset()-24) }), style.NoShrink(true), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.End), style.Overflow(style.Clip)).Children(func() {
						ui.Row().Style(style.NoShrink(true), style.Height(style.Fill), style.Align(style.Center)).Children(s.options.LeftHeader)
					})
				})
			}
			ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Overflow(style.Clip), style.Padding(func() style.Edges {
				if inlineHeader != nil && inlineHeader.Get() {
					return style.Pad(0, 8, 0, 24)
				}
				return style.Pad(0, 8, 0, contentInset())
			})).Children(func() {
				if s.options.ContentTitle != nil {
					s.options.ContentTitle()
				}
			})
		})
		if captions {
			ui.Row().Key("window-controls-layer").Style(style.Position(style.Absolute), style.Top(0), style.Right(0), style.Height(HeaderHeight), style.Align(style.Center), style.Padding(func() style.Edges {
				return style.Pad(c.Theme().Space(2), max(8, titleBar.Get().Right), c.Theme().Space(2), 0)
			})).Children(func() { s.captionButtons(c) })
		}
		ui.Show(func() bool { return s.leftOpen.Get() && leftProgress.Get() == 1 }, func() { s.resizeHandle(c, leftW, maxLeftW) })
	})
}

func (s *Shell) captionButtons(c *ui.Context) {
	w, loc, iconSz := s.host, c.Locale(), func() float32 { return c.Theme().Rem(0.875) }
	makeBtn := func(icon *ui.SVG, lbl string, fn func(shellCaptionWindow)) ui.Element {
		b := headerBtn(c).Label(lbl).OnClick(func() {
			if w != nil {
				fn(w)
			}
		})
		b.Children(func() { design.Icon(icon).Style(style.Width(iconSz), style.Height(iconSz)) })
		design.Tooltip(b, lbl)
		return b
	}
	ui.Row().Key("window-controls").Style(style.NoShrink(true), style.Gap(4), style.Align(style.Center)).Children(func() {
		makeBtn(minusSVG, l10n.T(loc, "common.shell.minimize_window"), shellCaptionWindow.Minimize).Style(style.Padding(func() style.Edges { return style.Pad(c.Theme().Space(1), 0, 0, 0) }))
		maxBtn := headerBtn(c).Label(func() string {
			if s.maximized.Get() {
				return l10n.T(c.Locale(), "common.shell.restore_window")
			}
			return l10n.T(c.Locale(), "common.shell.maximize_window")
		}).MaximizeButton().OnClick(func() {
			if w != nil {
				w.ToggleMaximize()
			}
		})
		maxBtn.Children(func() {
			ui.Icon(func() *ui.SVG {
				if s.maximized.Get() {
					return kubai.Copy()
				}
				return kubai.Square()
			}).Style(style.Width(iconSz), style.Height(iconSz))
		})
		design.Tooltip(maxBtn, l10n.T(loc, "common.shell.maximize_window"))
		makeBtn(kubai.X(), l10n.T(loc, "common.shell.close_window"), shellCaptionWindow.Close).Style(style.Hover(style.Background(style.RGB(232, 17, 35)), style.TextColor(style.RGB(255, 255, 255))), style.Pressed(style.Background(style.RGB(196, 43, 28)), style.TextColor(style.RGB(255, 255, 255))), style.Disabled(style.Background(style.Transparent), style.TextColor(style.Palette.TextMuted)))
	})
}

func (s *Shell) resizeHandle(c *ui.Context, widthFn, maxWidthFn func() float32) {
	handle := ui.Box().Key("left-resize").Style(style.Position(style.Absolute), style.Left(func() float32 { return widthFn() - 3 }), style.Top(0), style.Bottom(0), style.Width(6), style.Cursor(style.CursorResizeEW)).Focusable().Role(ui.RoleSplitter).Label(l10n.T(c.Locale(), "common.shell.resize_sidebar"))
	var dragging bool
	var startX, startW float32
	clamp := func(w float32) float32 { return max(float32(s.options.LeftMinWidth), min(w, ui.Untrack(maxWidthFn))) }
	handle.OnPointer(func(ev ui.PointerEvent) {
		if ev.Button != 0 {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			handle.Focus()
			if ev.Clicks == 2 {
				dragging = false
				s.leftWidth.Set(clamp(float32(s.options.LeftWidth)))
				return
			}
			dragging, startX, startW = true, ev.Window.X, ui.Untrack(widthFn)
		case ui.PointerMove:
			if dragging {
				s.leftWidth.Set(clamp(startW + (ev.Window.X - startX)))
			}
		case ui.PointerRelease, ui.PointerCancel:
			dragging = false
		}
	}).OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods != 0 || (ev.Key != ui.KeyLeft && ev.Key != ui.KeyRight) {
			return false
		}
		delta := float32(10)
		if ev.Key == ui.KeyLeft {
			delta = -10
		}
		s.leftWidth.Set(clamp(ui.Untrack(widthFn) + delta))
		return true
	})
}
