package shell

import (
	"math"
	"runtime"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

// ShellOptions describes a Studio window and its collapsible sidebar layout.
type ShellOptions struct {
	Title              string
	Hidden             bool
	Width, Height      int
	MinWidth           int
	MinHeight          int
	StateKey           string
	Left, Content      func()
	ContentTitle       func()
	LeftHeader         func()
	LeftToggleTrailing bool
	LeftWidth          int
	LeftMinWidth       int
	LeftMaxWidth       int
	LeftCollapsed      bool
	Theme              func() *ui.Theme
}

// Shell owns native window presentation and left sidebar geometry/collapse state.
type Shell struct {
	window    *mygo.Window
	host      shellCaptionWindow
	options   ShellOptions
	leftOpen  *ui.Signal[bool]
	leftWidth *ui.Signal[float32]
	maximized *ui.Signal[bool]
}

// NewShell creates a native MyGo window with sidebar chrome.
func NewShell(options ShellOptions) *Shell {
	s := newShell(options)
	s.window = mygo.NewWindow(s.nativeOptions())
	s.host = s.window
	if runtime.GOOS == "windows" {
		s.maximized.Set(s.window.IsMaximized())
		s.window.OnMaximize(func() { s.maximized.Set(true) })
		s.window.OnUnmaximize(func() { s.maximized.Set(false) })
	}
	return s
}

// NewHeadless constructs a Shell and its root view closure without creating an
// OS window, for headless ui.NewTester verification.
func NewHeadless(options ShellOptions) (*Shell, func()) {
	s := newShell(options)
	return s, s.view
}

const (
	defaultWindowWidth  = 820
	defaultWindowHeight = 740
	sidebarDuration     = 220 * time.Millisecond
)

func newShell(options ShellOptions) *Shell {
	if options.Width <= 0 {
		options.Width = defaultWindowWidth
	}
	if options.Height <= 0 {
		options.Height = defaultWindowHeight
	}
	if options.MinWidth <= 0 {
		options.MinWidth = defaultWindowWidth
	}
	if options.MinHeight <= 0 {
		options.MinHeight = defaultWindowHeight
	}
	options.Width = max(options.Width, options.MinWidth)
	options.Height = max(options.Height, options.MinHeight)
	if options.LeftWidth <= 0 {
		options.LeftWidth = 220
	}
	if options.LeftMinWidth <= 0 {
		options.LeftMinWidth = 120
	}
	options.LeftWidth = max(options.LeftWidth, options.LeftMinWidth)
	if options.LeftMaxWidth > 0 {
		options.LeftMaxWidth = max(options.LeftMaxWidth, options.LeftMinWidth)
		options.LeftWidth = min(options.LeftWidth, options.LeftMaxWidth)
	}
	return &Shell{
		options:   options,
		leftOpen:  ui.NewSignal(!options.LeftCollapsed),
		leftWidth: ui.NewSignal(float32(options.LeftWidth)),
		maximized: ui.NewSignal(false),
	}
}

func (s *Shell) nativeOptions() mygo.WindowOptions {
	o := s.options
	return mygo.WindowOptions{
		Hidden:               o.Hidden,
		Title:                o.Title,
		Width:                o.Width,
		Height:               o.Height,
		MinWidth:             o.MinWidth,
		MinHeight:            o.MinHeight,
		StateKey:             o.StateKey,
		TitleBarStyle:        mygo.TitleBarHidden,
		HideWindowButtons:    runtime.GOOS == "windows",
		TrafficLightPosition: &mygo.Point{X: 16, Y: 16},
		Transparent:          runtime.GOOS == "darwin",
		Vibrancy:             shellVibrancy(),
		Content:              ui.View(s.view),
	}
}

func shellVibrancy() mygo.Vibrancy {
	switch runtime.GOOS {
	case "darwin":
		return mygo.VibrancySidebar
	case "windows":
		return mygo.VibrancyMica
	default:
		return mygo.VibrancyNone
	}
}

// Window returns the underlying native MyGo window handle.
func (s *Shell) Window() *mygo.Window { return s.window }

// LeftWidth reports the chosen left sidebar width in DIPs.
func (s *Shell) LeftWidth() float32 { return s.leftWidth.Get() }

// SetLeftWidth updates the chosen left sidebar width within configured bounds.
func (s *Shell) SetLeftWidth(width float32) {
	if math.IsNaN(float64(width)) || math.IsInf(float64(width), 0) {
		return
	}
	w := max(float32(s.options.LeftMinWidth), width)
	if s.options.LeftMaxWidth > 0 {
		w = min(w, float32(s.options.LeftMaxWidth))
	}
	s.leftWidth.Set(w)
}

// LeftExpanded reports whether the left sidebar is open.
func (s *Shell) LeftExpanded() bool { return s.leftOpen.Get() }

// SetLeftExpanded opens or collapses the left sidebar.
func (s *Shell) SetLeftExpanded(open bool) {
	s.leftOpen.Set(open)
}

// HeaderHeight returns the floating header height in DIPs.
func HeaderHeight() float32 {
	c := ui.Current()
	return max(48, c.TitleBar().Get().Height, c.Theme().Rem(3))
}

func openFraction(open bool) float32 {
	if open {
		return 1
	}
	return 0
}

func (s *Shell) view() {
	if s.options.Theme != nil {
		ui.Themed(s.options.Theme).Style(
			style.Width(style.Fill),
			style.Height(style.Fill),
			style.Background(style.Transparent),
		).Children(s.build)
		return
	}
	s.build()
}

func (s *Shell) build() {
	c := ui.Current()
	vibrant := c.Vibrancy()
	size := c.Size()
	titleBar := c.TitleBar()

	c.Root().Style(style.Dynamic(func() style.Attr {
		if vibrant.Get() {
			return style.Background(style.Transparent)
		}
		return style.Attr{}
	}))

	leftProgress := ui.AnimateTo(func() float32 {
		return openFraction(s.leftOpen.Get())
	}, ui.Animation{Duration: sidebarDuration, Ease: ui.EaseInOut})

	maxLeftWidthFn := func() float32 {
		m := max(float32(0), size.Get().Width-3)
		if s.options.LeftMaxWidth > 0 {
			m = min(m, float32(s.options.LeftMaxWidth))
		}
		return m
	}
	leftWidthFn := func() float32 {
		return min(s.leftWidth.Get(), maxLeftWidthFn())
	}
	leftInsetFn := func() float32 {
		bar := titleBar.Get()
		in := max(8, bar.Left)
		if runtime.GOOS == "darwin" && bar.Left > 0 {
			in += 16
		}
		return in
	}
	captions := runtime.GOOS == "windows"
	rightInsetFn := func() float32 {
		in := max(8, titleBar.Get().Right)
		if captions {
			in += captionWidth()
		}
		return in
	}

	background := style.Palette.Background.Alpha(1)
	root := ui.Column().Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Overflow(style.Clip),
		style.Background(func() style.Color {
			if vibrant.Get() {
				return style.Transparent
			}
			return background
		}),
	)

	root.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Show(func() bool { return leftProgress.Get() > 0 }, func() {
				sidebar := ui.Column().Key("left").Style(
					style.Width(func() float32 { return leftWidthFn() * leftProgress.Get() }),
					style.NoShrink(true),
					style.Height(style.Fill),
					style.Overflow(style.Clip),
					style.Background(func() style.Color {
						if vibrant.Get() {
							return style.Transparent
						}
						return style.Palette.Surface.Alpha(1)
					}),
				)
				sidebar.Children(func() {
					ui.Column().Style(
						style.Width(leftWidthFn),
						style.NoShrink(true),
						style.Height(style.Fill),
					).Disabled(func() bool { return !s.leftOpen.Get() }).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
							if s.options.Left != nil {
								s.options.Left()
							}
						})
					})
				})
			})
			ui.Column().Key("content").Style(
				style.Grow(1),
				style.MinWidth(0),
				style.Height(style.Fill),
				style.Background(background),
				style.Overflow(style.Clip),
			).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					if s.options.Content != nil {
						s.options.Content()
					}
				})
				ui.Show(func() bool { return leftProgress.Get() > 0 }, shellSeparator)
			})
		})

		ui.Row().Key("header").Style(
			style.Position(style.Absolute),
			style.Top(0),
			style.Left(0),
			style.Right(0),
			style.Height(HeaderHeight),
			style.Align(style.Center),
			style.Padding(func() style.Edges {
				padY := c.Theme().Space(2)
				return style.Pad(padY, rightInsetFn(), padY, leftInsetFn())
			}),
		).DragWindow().Children(func() {
			toggleLeft := func() {
				IconButton(panelLeftSVG(), l10n.T(c.Locale(), "common.shell.toggle_sidebar")).OnClick(func() {
					s.SetLeftExpanded(!s.leftOpen.Peek())
				})
			}
			toggleSizeFn := func() float32 { return max(32, c.Theme().Rem(2)) }
			leftRoomFn := func() float32 { return leftWidthFn() - 8 - leftInsetFn() }
			trailingToggle := ui.NewMemo(func() bool {
				return s.options.LeftToggleTrailing && s.leftOpen.Get() && leftProgress.Get() == 1 && leftRoomFn() >= toggleSizeFn()
			})
			inlineLeftHeader := ui.NewMemo(func() bool {
				if trailingToggle.Get() || s.options.LeftHeader == nil || !s.leftOpen.Get() || leftProgress.Get() != 1 {
					return false
				}
				inset := max(8, leftWidthFn()*leftProgress.Get()+16-leftInsetFn()-toggleSizeFn())
				return inset > 24
			})
			ui.Show(trailingToggle, func() {
				ui.Row().Key("left-header").Style(
					style.Width(leftRoomFn),
					style.NoShrink(true),
					style.Height(style.Fill),
					style.Align(style.Center),
					style.Overflow(style.Clip),
				).Children(func() {
					ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Align(style.Center), style.Overflow(style.Clip)).Children(func() {
						ui.Spacer()
						if s.options.LeftHeader != nil {
							s.options.LeftHeader()
						}
					})
					toggleLeft()
				})
			}, func() {
				toggleLeft()
				ui.Show(inlineLeftHeader, func() {
					ui.Row().Key("left-header").Style(
						style.Width(func() float32 {
							inset := max(8, leftWidthFn()*leftProgress.Get()+16-leftInsetFn()-toggleSizeFn())
							return max(0, inset-24)
						}),
						style.NoShrink(true),
						style.Height(style.Fill),
						style.Align(style.Center),
						style.Overflow(style.Clip),
					).Children(func() {
						ui.Spacer()
						s.options.LeftHeader()
					})
				})
			})
			ui.Row().Style(
				style.Grow(1),
				style.MinWidth(0),
				style.Height(style.Fill),
				style.Overflow(style.Clip),
				style.Padding(func() style.Edges {
					if trailingToggle.Get() || inlineLeftHeader.Get() {
						return style.Pad(0, 8, 0, 24)
					}
					inset := max(8, leftWidthFn()*leftProgress.Get()+16-leftInsetFn()-toggleSizeFn())
					return style.Pad(0, 8, 0, inset)
				}),
			).Children(func() {
				if s.options.ContentTitle != nil {
					s.options.ContentTitle()
				}
			})
		})

		if captions {
			ui.Row().Key("window-controls-layer").Style(
				style.Position(style.Absolute),
				style.Top(0),
				style.Right(0),
				style.Height(HeaderHeight),
				style.Align(style.Center),
				style.Padding(func() style.Edges {
					padY := c.Theme().Space(2)
					return style.Pad(padY, max(8, titleBar.Get().Right), padY, 0)
				}),
			).Children(s.captionButtons)
		}
		ui.Show(func() bool { return s.leftOpen.Get() && leftProgress.Get() == 1 }, func() {
			s.resizeHandle(leftWidthFn, maxLeftWidthFn)
		})
	})
}
