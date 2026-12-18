package design

import (
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type DialogFrameOptions struct {
	Key                  string
	Label                string
	Width                float32
	Inset                float32
	WindowDragHeight     float32
	DisableWindowDrag    bool
	DisableBackdropClose bool
	DisableEscapeClose   bool
}

type DrawerFrameOptions struct {
	Key            string
	Label          string
	Width          float32
	GuardClose     bool
	SuspendDismiss bool
	OnCloseAttempt func()
	// Header renders an optional drawer header mounted outside reactive body rebuilds
	// when hosted by OverlayHost. When HeaderKey is non-nil and unchanged across outer
	// reactive updates, the drawer chrome and header keep their native AX elements intact.
	Header    func(requestClose func())
	HeaderKey any
}

func dialogDepthSlot() *int {
	return windowState("design.dialog.depth", func() int { return 0 })
}

func DialogDepth() int {
	if slot := dialogDepthSlot(); slot != nil {
		return *slot
	}
	return 0
}

func dialogFrameMetrics(options DialogFrameOptions, defaultInset, h float32) (inset, drag float32) {
	inset = options.Inset
	if inset <= 0 {
		inset = defaultInset
	}
	drag = options.WindowDragHeight
	if options.DisableWindowDrag {
		drag = 0
	}
	drag = min(max(0, drag), max(0, h))
	inset = max(inset, drag)
	return inset, drag
}

func dialogFrameTransitions(nested bool) (scrimTr, panelTr style.Attr) {
	if MotionInstant() {
		return style.Attr{}, style.Attr{}
	}
	k := MotionPanel
	tk := k.Tokens()
	scrimAnim := &ui.Transition{
		Animation:    ui.Animation{Duration: max(k.Dur(2*tk.Fade), time.Millisecond), Ease: MotionEaseOut},
		ExitDuration: max(k.Dur(tk.Exit), time.Millisecond),
		ExitEase:     MotionEaseIn,
		Colors:       true,
		Opacity:      true,
	}
	if nested {
		scrimTr = style.Of(ui.Animate(scrimAnim), style.Enter(style.Opacity(0)))
	} else {
		scrimTr = style.Of(ui.Animate(scrimAnim), style.Enter(style.Opacity(0)), style.Exit(style.Opacity(0)))
	}

	exitDur := max(k.Dur(tk.Exit), time.Millisecond)
	panelAnim := &ui.Transition{
		Animation:    ui.Animation{Duration: exitDur, Ease: MotionEaseIn},
		ExitDuration: exitDur,
		ExitEase:     MotionEaseIn,
		Colors:       true,
		Opacity:      true,
		Pose:         true,
	}
	if MotionAnimated() {
		sk := MotionSheet
		stk := sk.Tokens()
		panelAnim.Animation = ui.Animation{Duration: max(sk.Dur(stk.Duration), time.Millisecond), Ease: MotionEaseOut}
		panelAnim.Position = true
		panelAnim.Height = true
	}
	if nested {
		panelTr = ui.Animate(panelAnim)
	} else {
		panelTr = style.Of(ui.Animate(panelAnim), style.Exit(style.Opacity(0), style.Scale(0.97), style.Y(4)))
	}
	return scrimTr, panelTr
}

func buildDialogPanel(options DialogFrameOptions, panelTr style.Attr, depth *int, animateEntrance bool, build func(panel ui.Element)) ui.Element {
	c := ui.Current()
	t := TokensOf()
	size := c.Size()
	defaultW := options.Width
	if defaultW <= 0 {
		defaultW = ui.Untrack(func() float32 { return c.Theme().Space(110) })
	}
	maxW := func() float32 {
		sz := size.Get()
		inset, _ := dialogFrameMetrics(options, t.Space.Scale.S5, sz.Height)
		return max(0, sz.Width-2*inset)
	}
	maxH := func() float32 {
		sz := size.Get()
		inset, _ := dialogFrameMetrics(options, t.Space.Scale.S5, sz.Height)
		return max(0, sz.Height-2*inset)
	}
	panel := ApplyShadow(
		ui.Column().Lang(ContextLocale()).Role(ui.RoleDialog).Label(options.Label).
			Style(
				style.Width(defaultW),
				style.MaxWidth(maxW),
				style.MaxHeight(maxH),
				style.NoShrink(true),
				style.Padding(t.Space.Inset.Surface),
				style.Gap(t.Space.Rel.Group),
				style.Radius(t.Radius.Modal),
				style.Background(t.Color.Elevated),
				style.BorderWidth(1),
				style.BorderColor(t.Color.BorderDefault),
				style.TextColor(t.Color.FgPrimary),
				panelTr,
			),
		t.Elevation.LG,
	)
	panel.OnClick(func() {})
	sz := size.Peek()
	inset, _ := dialogFrameMetrics(options, t.Space.Scale.S5, sz.Height)
	panelW := panel.LayoutBounds().W
	if panelW <= 0 {
		panelW = defaultW
		if sz.Width > 0 {
			panelW = min(panelW, max(0, sz.Width-2*inset))
		}
	}
	innerW := max(float32(200), panelW-t.Space.Inset.Surface*2-2)
	if depth != nil {
		*depth++
		ui.OnCleanup(func() {
			if *depth > 0 {
				*depth--
			}
		})
	}
	panel.Children(func() {
		if build != nil {
			WithContainerWidthHint(innerW, func() {
				build(panel)
			})
		}
	})
	if animateEntrance {
		k := MotionPanel
		tk := k.Tokens()
		s := float32(tk.StartScale)
		Entrance{
			Kind: k, Y: float32(tk.Offset), SX: s, SY: s,
			Move: PanelSpring(), Fade: k.Curve(tk.Fade, ui.EaseOut),
		}.Play(panel)
	}
	return panel
}

func DialogFrame(open *ui.Signal[bool], options DialogFrameOptions, build func(panel ui.Element)) {
	if open == nil {
		return
	}
	if host := overlayHostFor(); host != nil && host.active {
		mountHostedOverlay(host, overlayDialog, open, options.Key, func(slot *overlaySlot) {
			slot.dialogOpts.Set(options)
			slot.build = build
		})
		return
	}
	ui.Show(open, func() {
		c := ui.Current()
		t := TokensOf()
		size := c.Size()
		depth := dialogDepthSlot()
		nested := depth != nil && *depth > 0
		RequestRecede()
		scrimTr, panelTr := dialogFrameTransitions(nested)

		ui.Overlay(func() {
			ui.Box().Style(
				style.Position(style.Absolute),
				style.InsetStart(0),
				style.Top(0),
				style.InsetEnd(0),
				style.Bottom(0),
				style.Background(t.Color.Backdrop),
				scrimTr,
			)
			inset := func() float32 {
				v, _ := dialogFrameMetrics(options, t.Space.Scale.S5, size.Get().Height)
				return v
			}
			back := ui.Column().Style(
				style.Position(style.Absolute),
				style.InsetStart(0),
				style.Top(0),
				style.InsetEnd(0),
				style.Bottom(0),
				style.Align(style.Center),
				style.Padding(inset),
			).Modal()
			if !options.DisableBackdropClose {
				back.OnClick(func() { open.Set(false) })
			}
			if !options.DisableEscapeClose {
				back.OverlayShortcut(0, ui.KeyEscape, func() { open.Set(false) })
			}
			back.Children(func() {
				ui.Box().Style(style.Grow(1), style.MinHeight(0))
				buildDialogPanel(options, panelTr, depth, true, build)
				ui.Box().Style(style.Grow(2), style.MinHeight(0))
				ui.Show(func() bool {
					_, drag := dialogFrameMetrics(options, t.Space.Scale.S5, size.Get().Height)
					return drag > 0
				}, func() {
					dragH := func() float32 {
						_, drag := dialogFrameMetrics(options, t.Space.Scale.S5, size.Get().Height)
						return drag
					}
					ui.Box().Style(
						style.Position(style.Absolute),
						style.InsetStart(0),
						style.Top(0),
						style.InsetEnd(0),
						style.Height(dragH),
					).DragWindow()
				})
			})
		})
	})
}

func newDrawerPanelChrome(options DrawerFrameOptions, panelWidth func() float32, animateSheet bool, initialWidth float32) ui.Element {
	t := TokensOf()
	sizeAttrs := []style.Attr{
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Grow(1),
		style.MinHeight(0),
	}
	if panelWidth != nil {
		sizeAttrs = []style.Attr{
			style.Width(panelWidth),
			style.MaxWidth(style.Percent(92)),
			style.Height(style.Fill),
			style.NoShrink(true),
		}
	}
	panel := ApplyShadow(
		ui.Column().Lang(ContextLocale()).Role(ui.RoleDialog).Label(options.Label).
			Style(append(sizeAttrs,
				style.Padding(t.Space.Inset.Surface),
				style.Gap(t.Space.Rel.Group),
				style.Background(t.Color.Elevated),
				style.BorderWidth(1),
				style.BorderColor(t.Color.BorderDefault),
				style.TextColor(t.Color.FgPrimary),
			)...),
		t.Elevation.LG,
	)
	if animateSheet {
		SheetEntrance(panel, initialWidth)
	}
	panel.OnClick(func() {})
	return panel
}

func drawerPanelInnerWidth(panel ui.Element, initialWidth float32) float32 {
	c := ui.Current()
	t := TokensOf()
	w := c.Size().Peek().Width
	effPanelW := panel.LayoutBounds().W
	if effPanelW <= 0 {
		effPanelW = initialWidth
		if w > 0 {
			effPanelW = min(effPanelW, w*0.92)
		}
	}
	return max(float32(240), effPanelW-t.Space.Inset.Surface*2-2)
}

func buildDrawerBody(panel ui.Element, initialWidth float32, animateBody bool, build func(panel ui.Element)) {
	t := TokensOf()
	drawerInnerW := drawerPanelInnerWidth(panel, initialWidth)
	body := ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Gap(t.Space.Rel.Group))
	if animateBody {
		ContentEntrance(body, MotionSheet, 8, 0)
	}
	body.Children(func() {
		if build != nil {
			WithContainerWidthHint(drawerInnerW, func() {
				build(panel)
			})
		}
	})
}

func buildDrawerPanel(options DrawerFrameOptions, panelWidth func() float32, initialWidth float32, animateSheet, animateBody bool, headerClose func(), build func(panel ui.Element)) ui.Element {
	panel := newDrawerPanelChrome(options, panelWidth, animateSheet, initialWidth)
	drawerInnerW := drawerPanelInnerWidth(panel, initialWidth)
	panel.Children(func() {
		if options.Header != nil {
			WithContainerWidthHint(drawerInnerW, func() {
				options.Header(headerClose)
			})
		}
		buildDrawerBody(panel, initialWidth, animateBody, build)
	})
	return panel
}

func DrawerFrame(open *ui.Signal[bool], options DrawerFrameOptions, build func(panel ui.Element)) {
	if open == nil {
		return
	}
	if host := overlayHostFor(); host != nil && host.active {
		mountHostedOverlay(host, overlayDrawer, open, options.Key, func(slot *overlaySlot) {
			slot.drawerOpts = options
			slot.drawerWidth.Set(options.Width)
			slot.build = build
		})
		return
	}
	ui.Show(open, func() {
		c := ui.Current()
		t := TokensOf()
		size := c.Size()
		baseWidth := options.Width
		if baseWidth <= 0 {
			baseWidth = ui.Untrack(func() float32 { return c.Theme().Space(130) })
		}
		panelWidthFor := func(w float32) float32 {
			pw := baseWidth
			if w > 0 {
				pw = min(pw, max(320, w-48))
			}
			return pw
		}
		requestClose := func() {
			if options.GuardClose && options.OnCloseAttempt != nil {
				options.OnCloseAttempt()
				return
			}
			open.Set(false)
		}

		RequestRecede()
		ui.Overlay(func() {
			ui.Box().Style(
				style.Position(style.Absolute),
				style.InsetStart(0),
				style.Top(0),
				style.InsetEnd(0),
				style.Bottom(0),
				style.Background(t.Color.Backdrop),
				ScrimTransition(MotionSheet),
			)
			back := ui.Row().Style(
				style.Position(style.Absolute),
				style.InsetStart(0),
				style.Top(0),
				style.InsetEnd(0),
				style.Bottom(0),
				style.Justify(style.End),
			).Modal()
			if !options.SuspendDismiss {
				back.OnClick(requestClose)
				back.OverlayShortcut(0, ui.KeyEscape, requestClose)
			}
			headerClose := func() {
				if options.GuardClose && options.OnCloseAttempt != nil {
					options.OnCloseAttempt()
					return
				}
				open.Set(false)
			}
			back.Children(func() {
				buildDrawerPanel(
					options,
					func() float32 { return panelWidthFor(size.Get().Width) },
					panelWidthFor(size.Peek().Width),
					true,
					true,
					headerClose,
					build,
				)
			})
		})
	})
}

// DrawerScrollOptions customizes DrawerScrollScaffold's overlay scrollbar.
type DrawerScrollOptions struct {
	GroupLabel func(scrollY float32) string
	Landmarks  []ScrollbarLandmark
}

func DrawerScrollScaffold(scrollKey string, body func(), footer func()) {
	DrawerScrollScaffoldWithOptions(scrollKey, DrawerScrollOptions{}, body, footer)
}

func DrawerScrollScaffoldWithOptions(scrollKey string, opts DrawerScrollOptions, body func(), footer func()) {
	t := TokensOf()
	renderBledOverlayScroll("drawer-"+scrollKey, scrollKey, t.Space.Inset.Surface, opts, body)
	if footer != nil {
		Divider()
		TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.NoShrink(true), style.Wrap(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)), footer)
	}
}

// DialogScrollScaffold pins header and footer while letting body scroll vertically
// when a dialog approaches DialogFrame's MaxHeight (e.g. 800x600 at 14px font).
func DialogScrollScaffold(scrollKey string, header func(), body func(), footer func()) {
	t := TokensOf()
	if header != nil {
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.NoShrink(true), style.Gap(t.Space.Rel.Tight)).Children(header)
	}
	renderBledOverlayScroll("dialog-"+scrollKey, scrollKey, t.Space.Inset.Surface, DrawerScrollOptions{}, body)
	if footer != nil {
		Divider()
		TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.NoShrink(true), style.Wrap(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)), footer)
	}
}

func renderBledOverlayScroll(overlayKey, scrollKey string, parentPad float32, opts DrawerScrollOptions, body func()) {
	t := TokensOf()
	hostAttrs := []style.Attr{style.Grow(1), style.MinHeight(0), style.MinWidth(0)}
	if parentPad >= ScrollbarGutter {
		hostAttrs = append(hostAttrs, style.AlignSelf(style.Stretch), style.MarginEnd(-parentPad))
	} else {
		hostAttrs = append(hostAttrs, style.Width(style.Fill))
	}
	host := ui.Column().Key("bled-scroll-host-" + overlayKey).Style(hostAttrs...)
	var st *ui.ScrollState
	if slot := currentOverlaySlot(); slot != nil {
		st = slot.scrollState(scrollKey)
	}
	if st == nil {
		st = ui.NewScrollState()
	}
	host.Children(func() {
		rightPad := ScrollbarGutter
		if parentPad >= ScrollbarGutter {
			rightPad = parentPad
		}
		sc := ui.ScrollView().Key(scrollKey).Style(
			style.Width(style.Fill),
			style.Grow(1),
			style.MinHeight(0),
			style.MinWidth(0),
			style.PaddingEnd(rightPad),
		).TrackScroll(st).Scrollbars(false)
		sc.Children(func() {
			WithParentScrollViewport(elementRect(sc), ui.Untrack(st.Y), func() {
				ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group)).Children(body)
			})
		})
		RenderOverlayScrollbars(host, sc, OverlayScrollbarOptions{
			Key:          overlayKey,
			Scroll:       st,
			Vertical:     true,
			SurfaceColor: t.Color.Elevated,
			Landmarks:    opts.Landmarks,
			GroupLabel:   opts.GroupLabel,
		})
	})
}
