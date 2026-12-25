package shell

import (
	"fmt"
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

const (
	DefaultLeftWidth    = 240
	DefaultLeftMinWidth = 204
	DefaultLeftMaxWidth = 320

	// Concentric Inset geometry (Window radius 28px -> 8px card gap = 20px card radius ->
	// 8px inside card / 16px from window corner = 12px control radius).
	WindowCornerRadius  float32 = 28
	InsetGap            float32 = 8
	InsetCardRadius     float32 = 20
	InsetControlRadius  float32 = 12
	SidebarOuterPad     float32 = 16
	ControlHeight       float32 = 36
	ControlIconSize     float32 = 18
	MobileControlHeight float32 = 44
	MobileBreakpoint    float32 = 768
	MobileDrawerMaxW    float32 = 360
	MobileDrawerRatio   float32 = 0.84
	MinPageWidth        float32 = 560

	FoldDuration        = 580 * time.Millisecond
	ReducedFadeDuration = 150 * time.Millisecond

	ToggleShortcutKey = ui.KeyBackslash
)

var (
	FoldEase           = ui.CubicBezier(0.32, 0.72, 0, 1)
	ToggleShortcutMods = ui.Cmd
)

type ShellOptions struct {
	Title                       string
	Hidden, LeftToggleTrailing  bool
	LeftCollapsed               bool
	Width, Height               int
	MinWidth, MinHeight         int
	StateKey                    string
	Left, Content, ContentTitle func()
	LeftHeader, LeftBrand       func()
	LeftWidth, LeftMinWidth     int
	LeftMaxWidth                int
	Theme                       func() *ui.Theme
	OnLeftStateChange           func(collapsed bool, width float32)
}

type shellCaptionWindow interface {
	Minimize()
	ToggleMaximize()
	IsMaximized() bool
	Close()
}

type Shell struct {
	window           *mygo.Window
	host             shellCaptionWindow
	options          ShellOptions
	userLeftOpen     *ui.Signal[bool]
	leftOpen         *ui.Signal[bool]
	mobileOpen       *ui.Signal[bool]
	isMobile         *ui.Signal[bool]
	autoNarrow       *ui.Signal[bool]
	paneDocked       *ui.Signal[bool]
	paneOpen         *ui.Signal[bool]
	paneWidth        *ui.Signal[float32]
	pageWidth        *ui.Signal[float32]
	paneForceOverlay *ui.Signal[bool]
	leftWidth        *ui.Signal[float32]
	leftProgress     *ui.Animated
	leftFade         *ui.Animated
	paneProgress     *ui.Animated
	mobileProgress   *ui.Animated
	maximized        *ui.Signal[bool]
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
		TrafficLightPosition: &mygo.Point{X: 16, Y: 26}, Transparent: runtime.GOOS == "darwin", Vibrancy: v, Content: ui.View(s.view),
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
	o.MinWidth, o.MinHeight = pos(o.MinWidth, 360), pos(o.MinHeight, 600)
	o.Width, o.Height = max(pos(o.Width, 1120), o.MinWidth), max(pos(o.Height, 800), o.MinHeight)
	o.LeftMinWidth = pos(o.LeftMinWidth, DefaultLeftMinWidth)
	o.LeftWidth = max(pos(o.LeftWidth, DefaultLeftWidth), o.LeftMinWidth)
	if o.LeftMaxWidth > 0 {
		o.LeftMaxWidth = max(o.LeftMaxWidth, o.LeftMinWidth)
		o.LeftWidth = min(o.LeftWidth, o.LeftMaxWidth)
	}
	open := !o.LeftCollapsed
	return &Shell{
		options:          o,
		userLeftOpen:     ui.NewSignal(open).OwnedWrite(),
		leftOpen:         ui.NewSignal(open).OwnedWrite(),
		mobileOpen:       ui.NewSignal(false).OwnedWrite(),
		isMobile:         ui.NewSignal(false).OwnedWrite(),
		autoNarrow:       ui.NewSignal(false).OwnedWrite(),
		paneDocked:       ui.NewSignal(false).OwnedWrite(),
		paneOpen:         ui.NewSignal(false).OwnedWrite(),
		paneWidth:        ui.NewSignal(design.SecondPaneDefaultWidth).OwnedWrite(),
		pageWidth:        ui.NewSignal(float32(o.Width - o.LeftWidth - int(InsetGap))).OwnedWrite(),
		paneForceOverlay: ui.NewSignal(false).OwnedWrite(),
		leftWidth:        ui.NewSignal(float32(o.LeftWidth)).OwnedWrite(),
		maximized:        ui.NewSignal(false).OwnedWrite(),
	}
}

func (s *Shell) Window() *mygo.Window      { return s.window }
func (s *Shell) LeftWidth() float32        { return s.leftWidth.Get() }
func (s *Shell) LeftExpanded() bool        { return s.leftOpen.Get() }
func (s *Shell) UserLeftExpanded() bool    { return s.userLeftOpen.Get() }
func (s *Shell) IsMobile() bool            { return s.isMobile.Get() }
func (s *Shell) MobileDrawerOpen() bool    { return s.mobileOpen.Get() }
func (s *Shell) SecondPaneDocked() bool   { return s.paneDocked.Get() }
func (s *Shell) SecondPaneOpen() bool     { return s.paneOpen.Get() }
func (s *Shell) SecondPaneWidth() float32 { return s.paneWidth.Get() }
func (s *Shell) PageWidth() float32       { return s.pageWidth.Get() }
func (s *Shell) CloseMobileDrawer()       { s.mobileOpen.Set(false) }

func (s *Shell) EffectiveSidebarWidth() float32 {
	if s.isMobile.Get() || !s.leftOpen.Get() {
		return 0
	}
	return s.leftWidth.Get()
}

func (s *Shell) SetLeftExpanded(open bool) {
	if s.isMobile.Peek() {
		s.mobileOpen.Set(open)
		return
	}
	s.userLeftOpen.Set(open)
	if open && s.paneDocked.Peek() {
		s.paneForceOverlay.Set(true)
	}
	if s.leftProgress == nil {
		s.leftOpen.Set(open)
	}
	s.notifyLeftState(!open, s.leftWidth.Peek())
}

func (s *Shell) ToggleLeft() {
	if s.isMobile.Peek() {
		s.mobileOpen.Set(!s.mobileOpen.Peek())
		return
	}
	if !s.leftOpen.Peek() {
		if s.paneDocked.Peek() {
			s.paneForceOverlay.Set(true)
			s.userLeftOpen.Set(true)
			s.notifyLeftState(false, s.leftWidth.Peek())
			return
		}
		if s.autoNarrow.Peek() {
			// Window is in narrow desktop auto-fold: open overlay drawer without squeezing page.
			s.mobileOpen.Set(!s.mobileOpen.Peek())
			return
		}
		s.SetLeftExpanded(true)
		return
	}
	s.SetLeftExpanded(false)
}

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

func (s *Shell) notifyLeftState(collapsed bool, width float32) {
	if s.options.OnLeftStateChange != nil {
		s.options.OnLeftStateChange(collapsed, width)
	}
}

func CardHeaderHeight() float32 {
	c := ui.Current()
	return max(InsetGap*2+ControlHeight, c.TitleBar().Get().Height, c.Theme().Rem(3.25))
}

func HeaderHeight() float32 {
	return InsetGap + CardHeaderHeight()
}

func headerControlSize() float32   { return design.TactileButtonMetricsFor(design.SizeMD).Height }
func headerControlRadius() float32 { return design.TokensOf().Radius.Control }
func headerControlIconSize() float32 {
	return max(float32(15), ui.Current().Theme().Rem(1.25))
}

func IconButton(icon *ui.SVG, label string) ui.Element {
	b := ui.ButtonBase().FocusRing(true).FocusRingOffset(-2).Style(
		style.Width(headerControlSize), style.Height(headerControlSize),
		style.Radius(headerControlRadius),
		style.Dynamic(func() style.Attr {
			t := design.TokensOf()
			attrs := []style.Attr{
				style.Background(style.Transparent),
				style.TextColor(t.Color.FgSecondary),
				style.Y(0),
				style.Hover(style.Background(t.Color.SurfaceHover), style.TextColor(t.Color.FgPrimary)),
				style.Pressed(style.Background(t.Color.SurfacePressed), style.TextColor(t.Color.FgPrimary), style.Y(1)),
				style.Disabled(style.Background(style.Transparent), style.Opacity(0.45), style.Y(0)),
			}
			if tr := design.ButtonTransition(true); tr != (style.Attr{}) {
				attrs = append(attrs, tr)
			}
			return style.Of(attrs...)
		}),
	).Label(label)
	b.Children(func() {
		if _, ok := kubai.NameOf(icon); ok {
			kubai.IconWithHover(func() *ui.SVG { return icon }, ui.Untrack(headerControlIconSize), style.Palette.TextMuted, style.Palette.Text, b)
		} else {
			design.Icon(icon).Style(style.Width(headerControlIconSize), style.Height(headerControlIconSize)).Role(ui.RoleNone)
		}
	})
	design.Tooltip(b, label)
	return b
}

func headerBtn(c *ui.Context) ui.Element {
	attrs := []style.Attr{
		style.Width(headerControlSize), style.Height(headerControlSize),
		style.Radius(headerControlRadius),
		style.Background(style.Transparent),
		style.TextColor(style.Palette.TextMuted),
		style.Y(0),
		style.Hover(style.Background(style.Palette.Text.Alpha(0.08))),
		style.Pressed(style.Background(style.Palette.Text.Alpha(0.14)), style.Y(1)),
		style.Disabled(style.Background(style.Transparent), style.Opacity(0.45), style.Y(0)),
	}
	if tr := design.ButtonTransition(true); tr != (style.Attr{}) {
		attrs = append(attrs, tr)
	}
	return ui.ButtonBase().FocusRing(true).FocusRingOffset(-2).Style(attrs...)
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
	paneHost := design.RegisterSecondPaneHost(InsetGap, InsetCardRadius)

	c.Root().Style(style.Dynamic(func() style.Attr {
		if vibrant.Get() {
			return style.Background(style.Transparent)
		}
		return style.Attr{}
	}))

	winW := func() float32 { return size.Get().Width }
	isMobile := ui.NewMemo(func() bool {
		w := winW()
		return w > 0 && w < MobileBreakpoint
	})
	maxLeftW := func() float32 {
		m := max(float32(0), winW()-3)
		if s.options.LeftMaxWidth > 0 {
			m = min(m, float32(s.options.LeftMaxWidth))
		}
		return m
	}
	leftW := func() float32 {
		w := s.leftWidth.Get()
		if mw := maxLeftW(); mw > 0 {
			w = min(w, mw)
		}
		return w
	}
	hasPane := ui.NewMemo(func() bool { return paneHost != nil && paneHost.HasActive() })
	paneW := ui.NewMemo(func() float32 {
		if paneHost == nil {
			return design.SecondPaneDefaultWidth
		}
		return paneHost.Width()
	})
	paneDocked := ui.NewMemo(func() bool {
		if !hasPane.Get() || isMobile.Get() || s.paneForceOverlay.Get() {
			return false
		}
		w := winW()
		if w <= 0 {
			return false
		}
		return w-InsetGap-InsetGap-paneW.Get()-InsetGap >= MinPageWidth
	})
	autoFoldForPane := ui.NewMemo(func() bool {
		if !paneDocked.Get() {
			return false
		}
		return winW()-leftW()-InsetGap-paneW.Get()-InsetGap < MinPageWidth
	})
	autoFoldForNarrow := ui.NewMemo(func() bool {
		w := winW()
		if w <= 0 || isMobile.Get() {
			return false
		}
		return w-leftW()-InsetGap < MinPageWidth
	})
	desktopExpanded := ui.NewMemo(func() bool {
		if isMobile.Get() || autoFoldForPane.Get() || autoFoldForNarrow.Get() {
			return false
		}
		return s.userLeftOpen.Get()
	})

	targetPageW := ui.NewMemo(func() float32 {
		w := winW()
		if w <= 0 {
			return 0
		}
		startIn := InsetGap
		if !isMobile.Get() && desktopExpanded.Get() {
			startIn = leftW()
		}
		endIn := InsetGap
		if paneDocked.Get() {
			endIn += paneW.Get() + InsetGap
		}
		return max(float32(0), w-startIn-endIn)
	})

	// Seed initial state synchronously before first frame (zero flash, zero load animation).
	s.isMobile.Set(ui.Untrack(isMobile.Get))
	s.autoNarrow.Set(ui.Untrack(autoFoldForNarrow.Get))
	s.leftOpen.Set(ui.Untrack(desktopExpanded.Get))
	s.paneOpen.Set(ui.Untrack(hasPane.Get))
	s.paneDocked.Set(ui.Untrack(paneDocked.Get))
	s.paneWidth.Set(ui.Untrack(paneW.Get))
	s.pageWidth.Set(ui.Untrack(targetPageW.Get))
	if paneHost != nil {
		paneHost.SetDocked(ui.Untrack(paneDocked.Get))
	}

	ui.Watch(targetPageW.Get, func(w, _ float32) {
		s.pageWidth.Set(w)
	})

	ui.Watch(isMobile.Get, func(mob, _ bool) {
		s.isMobile.Set(mob)
		if !mob && s.mobileOpen.Peek() {
			s.mobileOpen.Set(false)
		}
	})
	ui.Watch(autoFoldForNarrow.Get, func(narrow, _ bool) {
		s.autoNarrow.Set(narrow)
		if !narrow && !isMobile.Peek() && s.mobileOpen.Peek() {
			s.mobileOpen.Set(false)
		}
	})
	ui.Watch(desktopExpanded.Get, func(open, _ bool) {
		s.leftOpen.Set(open)
		if open && s.mobileOpen.Peek() {
			s.mobileOpen.Set(false)
		}
	})
	ui.Watch(hasPane.Get, func(active, _ bool) {
		s.paneOpen.Set(active)
		if !active && s.paneForceOverlay.Peek() {
			s.paneForceOverlay.Set(false)
		}
	})
	ui.Watch(paneW.Get, func(w, _ float32) {
		s.paneWidth.Set(w)
	})
	ui.Watch(paneDocked.Get, func(docked, _ bool) {
		s.paneDocked.Set(docked)
		if paneHost != nil {
			paneHost.SetDocked(docked)
		}
	})

	foldAnim := ui.Animation{Duration: FoldDuration, Ease: FoldEase}
	fadeAnim := ui.Animation{Duration: ReducedFadeDuration, Ease: ui.EaseOut, NonMotion: true}
	if design.MotionInstant() {
		foldAnim = ui.Animation{Duration: time.Millisecond, Ease: FoldEase}
		fadeAnim = ui.Animation{Duration: time.Millisecond, Ease: ui.EaseOut, NonMotion: true}
	}

	leftProgress := ui.AnimateTo(func() float32 {
		if desktopExpanded.Get() {
			return 1
		}
		return 0
	}, foldAnim)
	leftFade := ui.AnimateTo(func() float32 {
		if desktopExpanded.Get() {
			return 1
		}
		return 0
	}, fadeAnim)
	paneProgress := ui.AnimateTo(func() float32 {
		if paneDocked.Get() {
			return 1
		}
		return 0
	}, foldAnim)
	paneFade := ui.AnimateTo(func() float32 {
		if paneDocked.Get() {
			return 1
		}
		return 0
	}, fadeAnim)
	mobileProgress := ui.AnimateTo(func() float32 {
		if s.mobileOpen.Get() {
			return 1
		}
		return 0
	}, foldAnim)
	mobileFade := ui.AnimateTo(func() float32 {
		if s.mobileOpen.Get() {
			return 1
		}
		return 0
	}, fadeAnim)
	s.leftProgress = leftProgress
	s.leftFade = leftFade
	s.paneProgress = paneProgress
	s.mobileProgress = mobileProgress

	isRTL := func() bool { return c.Direction() == ui.RightToLeft }
	startBarInset := func() float32 {
		bar := titleBar.Get()
		edge := bar.Left
		if isRTL() {
			edge = bar.Right
		}
		in := max(SidebarOuterPad, edge)
		if runtime.GOOS == "darwin" && edge > 0 {
			in += SidebarOuterPad
		}
		return in
	}
	captions := runtime.GOOS == "windows"
	endBarInset := func() float32 {
		bar := titleBar.Get()
		edge := bar.Right
		if isRTL() {
			edge = bar.Left
		}
		in := max(SidebarOuterPad, edge)
		if captions {
			in += 3*headerControlSize() + InsetGap
		}
		return in
	}

	cardStartFor := func(p float32) float32 {
		if isMobile.Get() {
			return InsetGap
		}
		return InsetGap + (leftW()-InsetGap)*p
	}
	cardEndFor := func(pp float32) float32 {
		if isMobile.Get() {
			return InsetGap
		}
		return InsetGap + (paneW.Get()+InsetGap)*pp
	}
	curCardStart := func() float32 { return cardStartFor(leftProgress.Get()) }
	curCardEnd := func() float32 { return cardEndFor(paneProgress.Get()) }

	sidebarOpacity := func() float32 {
		if c.Preferences().ReduceMotion {
			return leftFade.Get()
		}
		// Labels and sidebar content fade out in first half when folding (1 -> 0.5)
		// and come in during second half when opening (0.5 -> 1).
		p := leftProgress.Get()
		return min(float32(1), max(float32(0), (p-0.5)*2))
	}

	toggleTop := func() float32 {
		return InsetGap + (CardHeaderHeight()-headerControlSize())/2
	}
	collapsedToggleStart := func() float32 {
		return max(InsetGap+InsetGap, startBarInset())
	}
	expandedToggleStart := func() float32 {
		if !s.options.LeftToggleTrailing {
			return collapsedToggleStart()
		}
		return max(collapsedToggleStart(), leftW()-SidebarOuterPad-headerControlSize())
	}
	toggleStart := func() float32 {
		if isMobile.Get() {
			return collapsedToggleStart()
		}
		p := leftProgress.Get()
		cs, es := collapsedToggleStart(), expandedToggleStart()
		return cs + (es-cs)*p
	}

	vibOr := func(col func() style.Color) func() style.Color {
		return func() style.Color {
			if vibrant.Get() {
				return style.Transparent
			}
			return col()
		}
	}
	groundColor := func() style.Color { return design.TokensOf().Color.Sunken }
	cardColor := func() style.Color { return design.TokensOf().Color.Canvas }
	cardBorderColor := func() style.Color {
		t := design.TokensOf()
		if c.Preferences().HighContrast {
			return t.Color.BorderStrong
		}
		return t.Color.BorderSubtle
	}

	root := ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Overflow(style.Clip), style.Background(vibOr(groundColor)))
	root.Children(func() {
		ui.Shortcut(ToggleShortcutMods, ToggleShortcutKey, s.ToggleLeft)
		// Register OverlayHost before Content so frame-0 drawers bind to SecondPaneHost.
		design.OverlayHost()

		// 1. Sidebar ground layer (fixed in place at full width, fades while page card slides over).
		ui.Show(func() bool {
			return !isMobile.Get() && (desktopExpanded.Get() || leftProgress.Get() > 0.001 || leftFade.Get() > 0.001)
		}, func() {
			nav := ui.Column().Key("left").
				Role(ui.RoleNavigation).Label(l10n.T(c.Locale(), "common.shell.sidebar_nav")).
				Style(
					style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.InsetStart(0),
					style.Width(leftW), style.Overflow(style.Clip), style.Background(style.Transparent),
				).
				Disabled(func() bool { return !desktopExpanded.Get() }).
				PassThrough(func() bool { return !desktopExpanded.Get() })
			nav.Children(func() {
				inner := ui.Column().Style(style.Width(leftW), style.NoShrink(true), style.Height(style.Fill), ui.LiveOpacity(sidebarOpacity))
				inner.Children(func() {
					if s.options.LeftBrand != nil || s.options.LeftHeader != nil {
						topBarStart := func() float32 {
							if !s.options.LeftToggleTrailing {
								return collapsedToggleStart() + headerControlSize() + InsetGap
							}
							return startBarInset()
						}
						topBarW := func() float32 {
							if !s.options.LeftToggleTrailing {
								return max(float32(0), leftW()-(collapsedToggleStart()+headerControlSize()+InsetGap)-SidebarOuterPad)
							}
							return max(float32(0), expandedToggleStart()-startBarInset()-design.TokensOf().Space.Rel.Atomic)
						}
						ui.Row().Key("left-top-bar").Style(
							style.Position(style.Absolute), style.Top(toggleTop), style.InsetStart(topBarStart),
							style.Width(topBarW), style.Height(headerControlSize),
							style.Align(style.Center), style.Gap(func() float32 { return design.TokensOf().Space.Rel.Tight }), style.Overflow(style.Clip),
						).DragWindow().Children(func() {
							if s.options.LeftBrand != nil {
								ui.Row().Key("left-brand").Style(
									style.Grow(1), style.MinWidth(0), style.Height(headerControlSize),
									style.Align(style.Center), style.Overflow(style.Clip),
								).Children(s.options.LeftBrand)
							} else if s.options.LeftToggleTrailing {
								ui.Spacer()
							}
							if s.options.LeftHeader != nil {
								ui.Row().Key("left-header").Style(
									style.NoShrink(true), style.Height(headerControlSize), style.Align(style.Center),
								).Children(s.options.LeftHeader)
							}
						})
					}
					ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
						if s.options.Left != nil {
							s.options.Left()
						}
					})
				})
			})
		})

		// 2. Inset page card (floats over the sidebar ground, slides to 8px from window edge when folded).
		pageCard := ui.Column().Key("content").Style(
			style.Position(style.Absolute), style.Top(InsetGap), style.Bottom(InsetGap),
			style.InsetStart(curCardStart), style.InsetEnd(curCardEnd),
			style.Background(cardColor), style.Radius(InsetCardRadius),
			style.BorderWidth(1), style.BorderColor(cardBorderColor),
			style.Overflow(style.Clip),
		)
		pageCard.Children(func() {
			// Card top bar aligned with the persistent fold button line.
			// Compensate for pageCard's 1px top border so inner content shares toggleBtn's exact center.
			ui.Row().Key("card-header").Style(
				style.Width(style.Fill), style.MinWidth(0), style.Height(func() float32 { return CardHeaderHeight() - 1 }), style.NoShrink(true),
				style.Align(style.Center), style.Overflow(style.Clip),
				style.PaddingTop(InsetGap-1), style.PaddingBottom(InsetGap),
				style.PaddingStart(func() float32 {
					pagePad := design.TokensOf().Space.Inset.Page
					clearEnd := toggleStart() + headerControlSize() + InsetGap - curCardStart()
					return max(pagePad, clearEnd)
				}),
				style.PaddingEnd(func() float32 {
					endPad := design.TokensOf().Space.Inset.Page
					if captions && !paneDocked.Get() {
						endPad = max(endPad, endBarInset()-InsetGap)
					}
					return endPad
				}),
			).DragWindow().Children(func() {
				if s.options.ContentTitle != nil {
					s.options.ContentTitle()
				}
			})

			// Heavy page body locks to final target width during animation to avoid per-frame reflows.
			bodyWidth := func() style.Length {
				lp, pp := leftProgress.Get(), paneProgress.Get()
				animating := (lp > 0.001 && lp < 0.999) || (pp > 0.001 && pp < 0.999)
				if !animating {
					return style.Fill
				}
				w := winW()
				if w <= 0 {
					return style.Fill
				}
				targetLP := float32(0)
				if desktopExpanded.Get() {
					targetLP = 1
				}
				targetPP := float32(0)
				if paneDocked.Get() {
					targetPP = 1
				}
				return style.Px(max(float32(0), w-cardStartFor(targetLP)-cardEndFor(targetPP)-2))
			}
			ui.Column().Key("content-body-clip").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
				ui.Column().Key("content-body-stage").Style(style.Width(bodyWidth), style.NoShrink(true), style.Grow(1), style.MinHeight(0)).Children(func() {
					if s.options.Content != nil {
						s.options.Content()
					}
				})
			})
		})

		// 3. Docked Inset second pane card (8px gap from page card and window edges).
		ui.Show(func() bool {
			return paneHost != nil && (paneDocked.Get() || paneProgress.Get() > 0.001 || paneFade.Get() > 0.001)
		}, func() {
			ui.Box().Key("second-pane").Style(
				style.Position(style.Absolute), style.Top(InsetGap), style.Bottom(InsetGap), style.InsetEnd(InsetGap),
				style.Width(paneW), style.Overflow(style.Clip),
				ui.LivePose(func() style.Transform {
					if c.Preferences().ReduceMotion {
						return style.Transform{}
					}
					rem := 1 - paneProgress.Get()
					if rem <= 0.001 {
						return style.Transform{}
					}
					dx := (paneW.Get() + InsetGap) * rem
					if isRTL() {
						dx = -dx
					}
					return style.Transform{X: dx}
				}),
				ui.LiveOpacity(func() float32 {
					if c.Preferences().ReduceMotion {
						return paneFade.Get()
					}
					return min(float32(1), max(float32(0), paneProgress.Get()*1.4))
				}),
			).Children(func() {
				ui.Dynamic(func() {
					if sl := paneHost.ActiveSlot(); sl != nil {
						design.RenderDockedSecondPane(sl, paneW.Get(), InsetCardRadius)
					}
				})
			})
		})

		// 4. Persistent single fold button (never redrawn elsewhere; keeps focus & y-line).
		toggleLabel := l10n.T(c.Locale(), "common.shell.toggle_sidebar")
		toggleTooltip := fmt.Sprintf("%s (%s)", toggleLabel, ui.ShortcutText(ToggleShortcutMods, ToggleShortcutKey))
		var toggleBtn ui.Element
		toggleBtn = ui.ButtonBase().Key("shell-sidebar-toggle").
			FocusRing(true).FocusRingOffset(-2).
			Label(toggleLabel).
			KeyShortcuts(ToggleShortcutMods, ToggleShortcutKey).
			Expanded(func() bool {
				if isMobile.Get() {
					return s.mobileOpen.Get()
				}
				return desktopExpanded.Get() || s.mobileOpen.Get()
			}).
			Style(
				style.Position(style.Absolute), style.Top(toggleTop), style.InsetStart(toggleStart),
				style.Width(headerControlSize), style.Height(headerControlSize),
				style.Radius(headerControlRadius),
				style.Dynamic(func() style.Attr {
					t := design.TokensOf()
					attrs := []style.Attr{
						style.Background(style.Transparent),
						style.TextColor(t.Color.FgSecondary),
						style.Y(0),
						style.Hover(style.Background(t.Color.SurfaceHover), style.TextColor(t.Color.FgPrimary)),
						style.Pressed(style.Background(t.Color.SurfacePressed), style.TextColor(t.Color.FgPrimary), style.Y(1)),
						style.Disabled(style.Background(style.Transparent), style.Y(0)),
					}
					if tr := design.ButtonTransition(true); tr != (style.Attr{}) {
						attrs = append(attrs, tr)
					}
					return style.Of(attrs...)
				}),
			).
			OnClick(func() {
				if isMobile.Peek() || (!desktopExpanded.Peek() && s.autoNarrow.Peek() && !paneDocked.Peek()) {
					// Ensure Modal() captures the toggle button so focus returns to it on close.
					toggleBtn.Focus()
				}
				s.ToggleLeft()
			})
		toggleBtn.Children(func() {
			design.Icon(panelLeftSVG).Style(style.Width(headerControlIconSize), style.Height(headerControlIconSize)).Role(ui.RoleNone)
		})
		design.Tooltip(toggleBtn, toggleTooltip)

		if captions {
			ui.Row().Key("window-controls-layer").Style(
				style.Position(style.Absolute), style.Top(toggleTop), style.InsetEnd(InsetGap),
				style.Height(headerControlSize), style.Align(style.Center),
			).Children(func() { s.captionButtons(c) })
		}

		// 5. Desktop resize handle (only when expanded and settled).
		ui.Show(func() bool {
			return !isMobile.Get() && desktopExpanded.Get() && leftProgress.Get() == 1
		}, func() {
			s.resizeHandle(c, leftW, maxLeftW, isRTL)
		})

		// 6. Mobile / narrow overlay drawer (<768px, 84% max 360px, dimmed strip, focus trap, Esc).
		ui.Show(func() bool {
			return s.mobileOpen.Get() || mobileProgress.Get() > 0.001 || mobileFade.Get() > 0.001
		}, func() {
			ui.Overlay(func() {
				closeDrawer := func() { s.mobileOpen.Set(false) }
				drawerW := func() float32 {
					w := winW()
					if w <= 0 {
						return min(float32(328), MobileDrawerMaxW)
					}
					return min(MobileDrawerMaxW, max(float32(240), w*MobileDrawerRatio))
				}
				backdropOpacity := func() float32 {
					if c.Preferences().ReduceMotion {
						return mobileFade.Get()
					}
					return mobileProgress.Get()
				}
				ui.Box().Key("mobile-drawer-scrim").Style(
					style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
					style.Background(func() style.Color { return design.TokensOf().Color.Backdrop }),
					ui.LiveOpacity(backdropOpacity),
				)
				ui.Box().Key("mobile-drawer-modal").Style(
					style.Position(style.Absolute), style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
				).Modal().OnClick(closeDrawer).OverlayShortcut(0, ui.KeyEscape, closeDrawer).Children(func() {
					panel := ui.Column().Key("mobile-drawer-panel").
						Role(ui.RoleNavigation).Label(l10n.T(c.Locale(), "common.shell.sidebar_nav")).
						Style(
							style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.InsetStart(0),
							style.Width(drawerW), style.Overflow(style.Clip),
							style.Background(groundColor),
							style.Dynamic(func() style.Attr {
								if isRTL() {
									return style.Radius(InsetCardRadius, 0, 0, InsetCardRadius)
								}
								return style.Radius(0, InsetCardRadius, InsetCardRadius, 0)
							}),
							ui.LivePose(func() style.Transform {
								if c.Preferences().ReduceMotion {
									return style.Transform{}
								}
								rem := 1 - mobileProgress.Get()
								if rem <= 0.001 {
									return style.Transform{}
								}
								dx := -drawerW() * rem
								if isRTL() {
									dx = -dx
								}
								return style.Transform{X: dx}
							}),
							ui.LiveOpacity(func() float32 {
								if c.Preferences().ReduceMotion {
									return mobileFade.Get()
								}
								return 1
							}),
						).OnClick(func() {})
					panel.Children(func() {
						ui.Row().Key("mobile-drawer-header").Style(
							style.Position(style.Absolute), style.Top(toggleTop), style.InsetStart(SidebarOuterPad), style.InsetEnd(SidebarOuterPad),
							style.Height(headerControlSize), style.Align(style.Center),
						).Children(func() {
							if s.options.LeftBrand != nil {
								ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center)).Children(s.options.LeftBrand)
							} else {
								ui.Spacer()
							}
							IconButton(kubai.X(), l10n.T(c.Locale(), "common.shell.close_sidebar")).OnClick(closeDrawer)
						})
						ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
							if s.options.Left != nil {
								s.options.Left()
							}
						})
					})
				})
			})
		})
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
		makeBtn(kubai.X(), l10n.T(loc, "common.shell.close_window"), shellCaptionWindow.Close).Style(
			style.Hover(style.Background(style.RGB(232, 17, 35)), style.TextColor(style.RGB(255, 255, 255))),
			style.Pressed(style.Background(style.RGB(196, 43, 28)), style.TextColor(style.RGB(255, 255, 255))),
			style.Disabled(style.Background(style.Transparent), style.TextColor(style.Palette.TextMuted)),
		)
	})
}

func (s *Shell) resizeHandle(c *ui.Context, widthFn, maxWidthFn func() float32, isRTL func() bool) {
	handle := ui.Box().Key("left-resize").Style(
		style.Position(style.Absolute), style.InsetStart(func() float32 { return widthFn() - 3 }),
		style.Top(0), style.Bottom(0), style.Width(6), style.Cursor(style.CursorResizeEW),
	).Focusable().Role(ui.RoleSplitter).Label(l10n.T(c.Locale(), "common.shell.resize_sidebar"))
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
				next := clamp(float32(s.options.LeftWidth))
				s.leftWidth.Set(next)
				s.notifyLeftState(!s.userLeftOpen.Peek(), next)
				return
			}
			dragging, startX, startW = true, ev.Window.X, ui.Untrack(widthFn)
		case ui.PointerMove:
			if dragging {
				dx := ev.Window.X - startX
				if ui.Untrack(isRTL) {
					dx = -dx
				}
				s.leftWidth.Set(clamp(startW + dx))
			}
		case ui.PointerRelease, ui.PointerCancel:
			if dragging {
				dragging = false
				s.notifyLeftState(!s.userLeftOpen.Peek(), s.leftWidth.Peek())
			}
		}
	}).OnKey(func(ev ui.KeyEvent) bool {
		if ev.Mods != 0 || (ev.Key != ui.KeyLeft && ev.Key != ui.KeyRight) {
			return false
		}
		delta := float32(10)
		if ev.Key == ui.KeyLeft {
			delta = -10
		}
		if ui.Untrack(isRTL) {
			delta = -delta
		}
		next := clamp(ui.Untrack(widthFn) + delta)
		s.leftWidth.Set(next)
		s.notifyLeftState(!s.userLeftOpen.Peek(), next)
		return true
	})
}
