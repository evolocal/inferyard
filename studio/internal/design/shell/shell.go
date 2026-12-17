package shell

import (
	"math"
	"runtime"
	"time"

	"github.com/egoist/mygo"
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
	Left, Content      func(*ui.Context)
	ContentTitle       func(*ui.Context)
	LeftHeader         func(*ui.Context)
	LeftToggleTrailing bool
	LeftWidth          int
	LeftMinWidth       int
	LeftMaxWidth       int
	LeftCollapsed      bool
	Theme              func(*ui.Context) *ui.Theme
}

// Shell owns native window presentation and left sidebar geometry/collapse state.
type Shell struct {
	window    *mygo.Window
	host      shellWindow
	options   ShellOptions
	leftOpen  bool
	leftWidth float32
}

type shellWindow interface {
	Invalidate()
}

// NewShell creates a native MyGo window with sidebar chrome.
func NewShell(options ShellOptions) *Shell {
	s := newShell(options)
	s.window = mygo.NewWindow(s.nativeOptions())
	s.host = s.window
	if runtime.GOOS == "windows" {
		s.window.OnMaximize(s.refresh)
		s.window.OnUnmaximize(s.refresh)
	}
	return s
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
		leftOpen:  !options.LeftCollapsed,
		leftWidth: float32(options.LeftWidth),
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
func (s *Shell) LeftWidth() float32 { return s.leftWidth }

// SetLeftWidth updates the chosen left sidebar width within configured bounds.
func (s *Shell) SetLeftWidth(width float32) {
	if math.IsNaN(float64(width)) || math.IsInf(float64(width), 0) {
		return
	}
	s.leftWidth = max(float32(s.options.LeftMinWidth), width)
	if s.options.LeftMaxWidth > 0 {
		s.leftWidth = min(s.leftWidth, float32(s.options.LeftMaxWidth))
	}
	s.refresh()
}

// LeftExpanded reports whether the left sidebar is open.
func (s *Shell) LeftExpanded() bool { return s.leftOpen }

// SetLeftExpanded opens or collapses the left sidebar.
func (s *Shell) SetLeftExpanded(open bool) {
	s.leftOpen = open
	s.refresh()
}

func (s *Shell) refresh() {
	if s.host != nil {
		s.host.Invalidate()
	}
}

// HeaderHeight returns the floating header height in DIPs for this frame.
func HeaderHeight(c *ui.Context) float32 {
	return max(48, c.TitleBar().Height, c.Theme().Rem(3))
}

func openFraction(open bool) float32 {
	if open {
		return 1
	}
	return 0
}

func (s *Shell) view(c *ui.Context) {
	if s.options.Theme != nil {
		c.SetTheme(s.options.Theme(c))
	}
	s.build(c)
}

func (s *Shell) build(c *ui.Context) {
	vibrant := c.Vibrancy()
	if vibrant {
		c.Root().Background(ui.Transparent)
	}
	background := c.Theme().Background.Alpha(1)
	root := ui.Column(c).Fill().Clip()
	if !vibrant {
		root.Background(background)
	}
	leftTarget := openFraction(s.leftOpen)
	leftProgress := root.Animate("left", leftTarget, sidebarDuration)
	if c.Preferences().ReduceMotion {
		leftProgress = leftTarget
	}
	bar := c.TitleBar()
	headerHeight := HeaderHeight(c)
	width, _ := c.Size()
	maxLeftWidth := max(float32(0), width-3)
	if s.options.LeftMaxWidth > 0 {
		maxLeftWidth = min(maxLeftWidth, float32(s.options.LeftMaxWidth))
	}
	leftWidth := min(s.leftWidth, maxLeftWidth)

	root.Children(func() {
		ui.Row(c).Fill().Children(func() {
			if leftProgress > 0 {
				sidebar := ui.Column(c).Key("left").Width(leftWidth * leftProgress).Shrink(0).FillHeight().Clip()
				if !vibrant {
					sidebar.Background(c.Theme().Surface.Alpha(1))
				}
				sidebar.Children(func() {
					ui.Column(c).Width(leftWidth).Shrink(0).FillHeight().
						Disabled(!s.leftOpen).Children(func() {
						ui.Column(c).FillWidth().Grow(1).MinHeight(0).Clip().Children(func() {
							if s.options.Left != nil {
								s.options.Left(c)
							}
						})
					})
				})
			}
			ui.Column(c).Key("content").Grow(1).MinWidth(0).FillHeight().Background(background).Clip().Children(func() {
				ui.Column(c).Fill().Children(func() {
					if s.options.Content != nil {
						s.options.Content(c)
					}
				})
				if leftProgress > 0 {
					shellSeparator(c)
				}
			})
		})

		leftInset := max(8, bar.Left)
		if runtime.GOOS == "darwin" && bar.Left > 0 {
			leftInset += 16
		}
		rightInset := max(8, bar.Right)
		captions := runtime.GOOS == "windows"
		if captions {
			rightInset += captionWidth(c)
		}
		headerPadY := c.Theme().Space(2)
		ui.Row(c).Key("header").Absolute().Top(0).Left(0).Right(0).Height(headerHeight).
			AlignItems(ui.Center).Padding(headerPadY, rightInset, headerPadY, leftInset).
			DragWindow().Children(func() {
			toggleLeft := func() {
				if IconButton(c, panelLeftSVG(), l10n.T(c.Locale(), "common.shell.toggle_sidebar")).Clicked() {
					s.SetLeftExpanded(!s.leftOpen)
				}
			}
			toggleSize := max(32, c.Theme().Rem(2))
			leftRoom := leftWidth - 8 - leftInset
			var titleInset float32
			if s.options.LeftToggleTrailing && s.leftOpen && leftProgress == 1 && leftRoom >= toggleSize {
				ui.Row(c).Key("left-header").Width(leftRoom).Shrink(0).FillHeight().
					AlignItems(ui.Center).Clip().Children(func() {
					ui.Row(c).Grow(1).MinWidth(0).FillHeight().AlignItems(ui.Center).Clip().Children(func() {
						ui.Spacer(c)
						if s.options.LeftHeader != nil {
							s.options.LeftHeader(c)
						}
					})
					toggleLeft()
				})
				titleInset = 24
			} else {
				toggleLeft()
				titleInset = max(8, leftWidth*leftProgress+16-leftInset-toggleSize)
				if s.options.LeftHeader != nil && s.leftOpen && leftProgress == 1 && titleInset > 24 {
					ui.Row(c).Key("left-header").Width(titleInset - 24).Shrink(0).FillHeight().
						AlignItems(ui.Center).Clip().Children(func() {
						ui.Spacer(c)
						s.options.LeftHeader(c)
					})
					titleInset = 24
				}
			}
			ui.Row(c).Grow(1).MinWidth(0).FillHeight().Clip().Padding(0, 8, 0, titleInset).Children(func() {
				if s.options.ContentTitle != nil {
					s.options.ContentTitle(c)
				}
			})
		})

		if captions {
			ui.Row(c).Key("window-controls-layer").Absolute().Top(0).Right(0).Height(headerHeight).
				AlignItems(ui.Center).Padding(headerPadY, max(8, bar.Right), headerPadY, 0).Children(func() { s.captionButtons(c) })
		}
		if s.leftOpen && leftProgress == 1 {
			s.resizeHandle(c, leftWidth, maxLeftWidth)
		}
	})
}
