package design

import "github.com/egoist/mygo/ui"

type DialogFrameOptions struct {
	Label                string
	Width                float32
	Inset                float32
	WindowDragHeight     float32
	DisableWindowDrag    bool
	DisableBackdropClose bool
	DisableEscapeClose   bool
}

type DrawerFrameOptions struct {
	Label          string
	Width          float32
	GuardClose     bool
	SuspendDismiss bool
	OnCloseAttempt func()
}

func dialogDepthSlot(c *ui.Context) *int {
	if c == nil {
		return nil
	}
	root := c.Root()
	if !root.Valid() {
		return nil
	}
	return ui.Local(root, "design.dialog.depth", func() int { return 0 })
}

func DialogDepth(c *ui.Context) int {
	if slot := dialogDepthSlot(c); slot != nil {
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

func dialogFrameTransitions(c *ui.Context, nested bool) (scrimTr, panelTr ui.ElementTransition) {
	k := MotionPanel
	tk := k.Tokens(c)
	scrimTr = ui.ElementTransition{
		Duration: k.Dur(c, 2*tk.Fade), ExitDuration: k.Dur(c, tk.Exit), ExitEase: MotionEaseIn, Colors: true,
		Enter: &ui.Motion{Opacity: 0}, Exit: &ui.Motion{Opacity: 0},
	}
	panelTr = ExitTransition(c, k, ui.Motion{Opacity: 0, Scale: 0.97, Y: 4})
	if MotionAnimated(c) {
		sk := MotionSheet
		stk := sk.Tokens(c)
		panelTr.Duration = sk.Dur(c, stk.Duration)
		panelTr.Ease = MotionEaseOut
		panelTr.Position = true
		panelTr.Height = true
		panelTr.Colors = true
	}
	if nested {
		scrimTr.Exit, panelTr.Exit = nil, nil
	}
	return scrimTr, panelTr
}

func buildDialogPanel(c *ui.Context, options DialogFrameOptions, inset float32, panelTr ui.ElementTransition, depth *int, build func(panel ui.Element)) ui.Element {
	t := TokensOf(c)
	theme := c.Theme()
	w, h := c.Size()
	defaultW := options.Width
	if defaultW <= 0 {
		defaultW = theme.Space(110)
	}
	panel := ApplyShadow(
		ui.Column(c).Lang(ContextLocale(c)).Role(ui.RoleDialog).Label(options.Label).
			Width(defaultW).MaxWidth(max(0, w-2*inset)).MaxHeight(max(0, h-2*inset)).Shrink(0).
			Padding(t.Space.Inset.Surface).Gap(t.Space.Rel.Group).Radius(t.Radius.Modal).
			Background(t.Color.Elevated).Border(1, t.Color.BorderDefault).
			TextColor(t.Color.FgPrimary),
		t.Elevation.LG,
	)
	panel.Clicked()
	panelW := panel.LayoutBounds().W
	if panelW <= 0 {
		panelW = defaultW
		if w > 0 {
			panelW = min(panelW, max(0, w-2*inset))
		}
	}
	innerW := max(float32(200), panelW-t.Space.Inset.Surface*2-2)
	panel.Children(func() {
		if build != nil {
			if depth != nil {
				*depth++
				defer func() { *depth-- }()
			}
			WithContainerWidthHint(c, innerW, func() {
				build(panel)
			})
		}
	})
	k := MotionPanel
	tk := k.Tokens(c)
	s := float32(tk.StartScale)
	panel.Transition(panelTr)
	Entrance{
		Kind: k, Y: float32(tk.Offset), SX: s, SY: s,
		Move: PanelSpring(c), Fade: k.Curve(c, tk.Fade, ui.EaseOut),
	}.Play(c, panel)
	return panel
}

func DialogFrame(c *ui.Context, open *bool, options DialogFrameOptions, build func(panel ui.Element)) ui.Element {
	var panel ui.Element
	if open == nil || !*open {
		ui.Overlay(c, func() {})
		return panel
	}
	t := TokensOf(c)
	_, h := c.Size()
	inset, drag := dialogFrameMetrics(options, t.Space.Scale.S5, h)

	depth := dialogDepthSlot(c)
	nested := depth != nil && *depth > 0
	RequestRecede(c)
	scrimTr, panelTr := dialogFrameTransitions(c, nested)

	ui.Overlay(c, func() {
		ui.Box(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(t.Color.Backdrop).Transition(scrimTr)
		back := ui.Column(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			AlignItems(ui.Center).Padding(inset).Modal()
		clicked := back.Clicked()
		escape := back.OverlayShortcut(0, ui.KeyEscape)
		if clicked && !options.DisableBackdropClose || escape && !options.DisableEscapeClose {
			*open = false
		}
		back.Children(func() {
			ui.Box(c).Grow(1).MinHeight(0)
			panel = buildDialogPanel(c, options, inset, panelTr, depth, build)
			ui.Box(c).Grow(2).MinHeight(0)
			if drag > 0 {
				ui.Box(c).Absolute().Left(0).Top(0).Right(0).Height(drag).DragWindow()
			}
		})
	})
	return panel
}

func buildDrawerPanel(c *ui.Context, options DrawerFrameOptions, panelWidth float32, requestClose func(), build func(panel ui.Element, requestClose func())) ui.Element {
	t := TokensOf(c)
	w, _ := c.Size()
	panel := ApplyShadow(
		ui.Column(c).Lang(ContextLocale(c)).Role(ui.RoleDialog).Label(options.Label).
			Width(panelWidth).MaxWidthPercent(92).FillHeight().Shrink(0).
			Padding(t.Space.Inset.Surface).Gap(t.Space.Rel.Group).
			Background(t.Color.Elevated).Border(1, t.Color.BorderDefault).
			TextColor(t.Color.FgPrimary),
		t.Elevation.LG,
	)
	SheetEntrance(c, panel, panelWidth)
	panel.Clicked()
	effPanelW := panel.LayoutBounds().W
	if effPanelW <= 0 {
		effPanelW = panelWidth
		if w > 0 {
			effPanelW = min(effPanelW, w*0.92)
		}
	}
	drawerInnerW := max(float32(240), effPanelW-t.Space.Inset.Surface*2-2)
	panel.Children(func() {
		body := ui.Column(c).FillWidth().Grow(1).MinHeight(0).Gap(t.Space.Rel.Group)
		ContentEntrance(c, body, MotionSheet, 8, 0)
		body.Children(func() {
			if build != nil {
				WithContainerWidthHint(c, drawerInnerW, func() {
					build(panel, requestClose)
				})
			}
		})
	})
	return panel
}

func DrawerFrame(c *ui.Context, open *bool, options DrawerFrameOptions, build func(panel ui.Element, requestClose func())) ui.Element {
	var panel ui.Element
	if open == nil || !*open {
		ui.Overlay(c, func() {})
		return panel
	}
	t := TokensOf(c)
	w, _ := c.Size()
	panelWidth := options.Width
	if panelWidth <= 0 {
		panelWidth = c.Theme().Space(130)
	}
	if w > 0 {
		panelWidth = min(panelWidth, max(320, w-48))
	}
	requestClose := func() {
		if options.GuardClose && options.OnCloseAttempt != nil {
			options.OnCloseAttempt()
			return
		}
		*open = false
	}

	RequestRecede(c)
	ui.Overlay(c, func() {
		ui.Box(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(t.Color.Backdrop).
			Transition(ScrimTransition(c, MotionSheet))
		back := ui.Row(c).Absolute().Left(0).Top(0).Right(0).Bottom(0).Justify(ui.End).Modal()
		clicked := back.Clicked()
		escape := back.OverlayShortcut(0, ui.KeyEscape)
		if !options.SuspendDismiss && (clicked || escape) {
			requestClose()
		}
		back.Children(func() {
			panel = buildDrawerPanel(c, options, panelWidth, requestClose, build)
		})
	})
	return panel
}

// DrawerScrollOptions customizes DrawerScrollScaffold's overlay scrollbar.
type DrawerScrollOptions struct {
	GroupLabel func(scrollY float32) string
	Landmarks  []ScrollbarLandmark
}

func DrawerScrollScaffold(c *ui.Context, scrollKey string, body func(), footer func()) {
	DrawerScrollScaffoldWithOptions(c, scrollKey, DrawerScrollOptions{}, body, footer)
}

func DrawerScrollScaffoldWithOptions(c *ui.Context, scrollKey string, opts DrawerScrollOptions, body func(), footer func()) {
	t := TokensOf(c)
	renderBledOverlayScroll(c, "drawer-"+scrollKey, scrollKey, t.Space.Inset.Surface, opts, body)
	if footer != nil {
		Divider(c)
		TooltipGroup(c, ui.Row(c).FillWidth().Shrink(0).Wrap().AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Tight), footer)
	}
}

// DialogScrollScaffold pins header and footer while letting body scroll vertically
// when a dialog approaches DialogFrame's MaxHeight (e.g. 800x600 at 14px font).
func DialogScrollScaffold(c *ui.Context, scrollKey string, header func(), body func(), footer func()) {
	t := TokensOf(c)
	if header != nil {
		ui.Column(c).FillWidth().MinWidth(0).Shrink(0).Gap(t.Space.Rel.Tight).Children(header)
	}
	renderBledOverlayScroll(c, "dialog-"+scrollKey, scrollKey, t.Space.Inset.Surface, DrawerScrollOptions{}, body)
	if footer != nil {
		Divider(c)
		TooltipGroup(c, ui.Row(c).FillWidth().Shrink(0).Wrap().AlignItems(ui.Center).Justify(ui.End).Gap(t.Space.Rel.Tight), footer)
	}
}

func renderBledOverlayScroll(c *ui.Context, overlayKey, scrollKey string, parentPad float32, opts DrawerScrollOptions, body func()) {
	t := TokensOf(c)
	host := ui.Column(c.Key("bled-scroll-host-" + overlayKey)).Grow(1).MinHeight(0)
	if parentPad >= ScrollbarGutter {
		host.AlignSelf(ui.Stretch).MinWidth(0).Margin(0, -parentPad, 0, 0)
	} else {
		host.FillWidth().MinWidth(0)
	}
	st := ui.Local(host, "scroll", func() ui.ScrollState { return ui.ScrollState{} })
	host.Children(func() {
		rightPad := ScrollbarGutter
		if parentPad >= ScrollbarGutter {
			rightPad = parentPad
		}
		sc := ui.Scroll(c.Key(scrollKey)).FillWidth().Grow(1).MinHeight(0).MinWidth(0).
			Padding(0, rightPad, 0, 0).TrackScroll(st).Scrollbars(false)
		sc.Children(func() {
			WithParentScrollViewport(c, elementRect(sc), st.Y, func() {
				ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Children(body)
			})
		})
		RenderOverlayScrollbars(c, host, sc, OverlayScrollbarOptions{
			Key:          overlayKey,
			Scroll:       st,
			Vertical:     true,
			SurfaceColor: t.Color.Elevated,
			Landmarks:    opts.Landmarks,
			GroupLabel:   opts.GroupLabel,
		})
	})
}
