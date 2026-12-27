package design

import (
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type (
	DialogOptions struct {
		Key, Label                               string
		Inset, WindowDragHeight                  float32
		DisableWindowDrag                        bool
		DisableBackdropClose, DisableEscapeClose bool
	}
	DialogResult       uint8
	AlertDialogOptions struct {
		DialogOptions
		Title, Message, ConfirmLabel, CancelLabel string
		HideCancel                                bool
	}
	DialogFrameOptions struct {
		Key, Label                               string
		Width, Inset, WindowDragHeight           float32
		DisableWindowDrag                        bool
		DisableBackdropClose, DisableEscapeClose bool
	}
	DrawerFrameOptions struct {
		Key, Label                 string
		Width                      float32
		GuardClose, SuspendDismiss bool
		OnCloseAttempt             func()
		Header                     func(requestClose func())
		HeaderKey                  any
	}
	DrawerScrollOptions struct {
		GroupLabel func(scrollY float32) string
		Landmarks  []ScrollbarLandmark
	}
	overlayKind    uint8
	overlaySlotKey struct {
		kind overlayKind
		key  any
	}
	overlayHost struct {
		slots  *ui.Signal[[]*overlaySlot]
		byKey  map[overlaySlotKey]*overlaySlot
		active bool
	}
	overlaySlot struct {
		key          overlaySlotKey
		refs         int
		hosted       bool
		openSig      *ui.Signal[bool]
		theme        *ui.Signal[*ui.Theme]
		dialogOpts   *ui.Signal[DialogFrameOptions]
		drawerOpts   DrawerFrameOptions
		drawerWidth  *ui.Signal[float32]
		build        func(ui.Element)
		headerRev    *ui.Signal[uint64]
		headerKey    any
		hasHeaderKey bool
		rev          *ui.Signal[uint64]
		scrolls      map[string]*ui.ScrollState
		contentShown bool
	}
)

const (
	DialogNone DialogResult = iota
	DialogConfirmed
	DialogCancelled
)

const (
	SecondPaneMinWidth     float32 = 288
	SecondPaneMaxWidth     float32 = 400
	SecondPaneDefaultWidth float32 = 320
)

type SecondPaneHost struct {
	active  bool
	slot    *ui.Signal[*overlaySlot]
	docked  *ui.Signal[bool]
	cardGap float32
	cardRad float32
}

func SecondPaneHostFor() *SecondPaneHost {
	return windowState("design.overlay.second_pane_host", func() SecondPaneHost {
		return SecondPaneHost{
			slot:   ui.NewSignal[*overlaySlot](nil).OwnedWrite(),
			docked: ui.NewSignal(false).OwnedWrite(),
		}
	})
}

func RegisterSecondPaneHost(cardGap, cardRad float32) *SecondPaneHost {
	h := SecondPaneHostFor()
	if h == nil {
		return nil
	}
	h.active, h.cardGap, h.cardRad = true, cardGap, cardRad
	if oh := overlayHostFor(); oh != nil {
		syncSecondPaneHost(oh)
	}
	ui.OnCleanup(func() {
		h.active = false
		h.slot.Set(nil)
		h.docked.Set(false)
	})
	return h
}
func (h *SecondPaneHost) ActiveSlot() *overlaySlot {
	return pick(h != nil, func() *overlaySlot { return h.slot.Get() }, func() *overlaySlot { return nil })()
}
func (h *SecondPaneHost) HasActive() bool { return h.ActiveSlot() != nil }
func (h *SecondPaneHost) Width() float32 {
	if sl := h.ActiveSlot(); sl != nil {
		return ClampSecondPaneWidth(sl.drawerWidth.Get())
	}
	return SecondPaneDefaultWidth
}
func (h *SecondPaneHost) SetDocked(docked bool) {
	if h != nil && h.docked.Peek() != docked {
		h.docked.Set(docked)
	}
}
func ClampSecondPaneWidth(w float32) float32 {
	return pick(w <= 0, SecondPaneDefaultWidth, min(SecondPaneMaxWidth, max(SecondPaneMinWidth, w)))
}

func syncSecondPaneHost(host *overlayHost) {
	sp := SecondPaneHostFor()
	if sp == nil || !sp.active || host == nil {
		return
	}
	var latest *overlaySlot
	for _, sl := range host.slots.Peek() {
		if sl != nil && sl.key.kind == overlayDrawer {
			latest = sl
		}
	}
	if sp.slot.Peek() != latest {
		sp.slot.Set(latest)
	}
}

const (
	overlayDialog overlayKind = iota
	overlayDrawer
)

func sameTheme(a, b *ui.Theme) bool { return a == b || (a != nil && b != nil && *a == *b) }

func newOverlaySlot(key overlaySlotKey, open *ui.Signal[bool], th *ui.Theme, hosted bool, update func(*overlaySlot)) *overlaySlot {
	sl := &overlaySlot{
		key: key, refs: 1, hosted: hosted, openSig: open,
		theme: ui.NewSignalFunc(th, sameTheme).OwnedWrite(), dialogOpts: ui.NewSignal(DialogFrameOptions{}).OwnedWrite(),
		drawerWidth: ui.NewSignal(float32(0)).OwnedWrite(), headerRev: ui.NewSignal(uint64(0)).OwnedWrite(), rev: ui.NewSignal(uint64(0)).OwnedWrite(),
	}
	update(sl)
	if key.kind == overlayDrawer {
		sl.headerKey, sl.hasHeaderKey = sl.drawerOpts.HeaderKey, sl.drawerOpts.HeaderKey != nil
	}
	return sl
}

func (sl *overlaySlot) applyUpdate(th *ui.Theme, update func(*overlaySlot)) {
	prevTheme, prevLabel := sl.theme.Peek(), sl.drawerOpts.Label
	sl.theme.Set(th)
	update(sl)
	if sl.key.kind == overlayDrawer {
		nk := sl.drawerOpts.HeaderKey
		if !(sameTheme(prevTheme, th) && prevLabel == sl.drawerOpts.Label && nk != nil && sl.hasHeaderKey && sl.headerKey == nk) {
			sl.headerRev.Update(func(n uint64) uint64 { return n + 1 })
		}
		sl.headerKey, sl.hasHeaderKey = nk, nk != nil
	}
	sl.rev.Update(func(n uint64) uint64 { return n + 1 })
}

func overlayHostFor() *overlayHost {
	return windowState("design.overlay.host", func() overlayHost {
		return overlayHost{slots: ui.NewSignalFunc[[]*overlaySlot](nil, slices.Equal).OwnedWrite(), byKey: map[overlaySlotKey]*overlaySlot{}}
	})
}

func activeOverlaySlotPtr() **overlaySlot {
	return windowState("design.overlay.active_slot", func() *overlaySlot { return nil })
}

func withOverlaySlot(sl *overlaySlot, fn func()) {
	if h := activeOverlaySlotPtr(); h != nil {
		prev := *h
		*h = sl
		defer func() { *h = prev }()
	}
	fn()
}

func OverlayHost() {
	host := overlayHostFor()
	if host == nil || host.active {
		return
	}
	host.active = true
	ui.OnCleanup(func() {
		host.active = false
		clear(host.byKey)
		if len(host.slots.Peek()) > 0 {
			host.slots.Set(nil)
		}
		syncSecondPaneHost(host)
	})
	ui.For(host.slots, func(sl *overlaySlot) *overlaySlot { return sl }, func(sl *overlaySlot) {
		if sl == nil {
			return
		}
		if sl.key.kind == overlayDrawer {
			ui.Show(func() bool {
				sp := SecondPaneHostFor()
				return sp == nil || !sp.active || !sp.docked.Get() || sp.slot.Get() != sl
			}, func() {
				renderOverlaySlot(sl)
			})
			return
		}
		renderOverlaySlot(sl)
	})
}

func mountOverlay(kind overlayKind, open *ui.Signal[bool], explicitKey string, update func(*overlaySlot)) {
	if open == nil {
		return
	}
	host := overlayHostFor()
	if host == nil || !host.active {
		ui.Show(open, func() { renderOverlaySlot(newOverlaySlot(overlaySlotKey{kind, open}, open, nil, false, update)) })
		return
	}
	var declaredTheme *ui.Theme
	if c := safeCurrentContext(); c != nil {
		declaredTheme = ui.Untrack(c.Theme)
	}
	slotKey := overlaySlotKey{kind, pick[any](explicitKey != "", explicitKey, open)}
	var claimed *overlaySlot
	release := func() {
		if claimed == nil {
			return
		}
		sl := claimed
		claimed = nil
		if host.byKey[sl.key] != sl {
			return
		}
		if sl.refs--; sl.refs > 0 {
			return
		}
		delete(host.byKey, sl.key)
		if list := host.slots.Peek(); len(list) > 0 {
			if idx := slices.Index(list, sl); idx >= 0 {
				host.slots.Set(append(slices.Clone(list[:idx]), list[idx+1:]...))
			}
		}
		syncSecondPaneHost(host)
	}
	ui.OnCleanup(release)
	ui.Watch(open.Get, func(isOpen, _ bool) {
		if isOpen && open.Peek() {
			if claimed != nil {
				claimed.openSig = open
				claimed.applyUpdate(declaredTheme, update)
			} else if existing, ok := host.byKey[slotKey]; ok {
				existing.refs++
				existing.openSig = open
				existing.applyUpdate(declaredTheme, update)
				claimed = existing
			} else {
				claimed = newOverlaySlot(slotKey, open, declaredTheme, true, update)
				host.byKey[slotKey] = claimed
				host.slots.Set(append(slices.Clone(host.slots.Peek()), claimed))
			}
			syncSecondPaneHost(host)
		} else if !open.Peek() {
			release()
		}
	})
}

func fullOverlayRect() s.Attr {
	return s.Of(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Right(0), s.Bottom(0))
}

func overlayPanel(label string, extra ...s.Attr) ui.Element {
	c, t := safeCurrentContext(), TokensOf()
	hc := c != nil && ui.Untrack(c.Preferences).HighContrast
	bdr := pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)
	p := ApplyShadow(ui.Column().Lang(ContextLocale()).Role(ui.RoleDialog).Label(label).Style(append([]s.Attr{s.Padding(t.Space.Inset.Surface), s.Gap(t.Space.Rel.Group), s.Background(t.Color.Elevated), s.BorderWidth(1), s.BorderColor(bdr), s.TextColor(t.Color.FgPrimary)}, extra...)...), pick(hc, ShadowSpec{}, t.Elevation.LG))
	p.OnClick(func() {})
	return p
}

func renderOverlaySlot(sl *overlaySlot) {
	c, size := ui.Current(), ui.Current().Size()
	RequestRecede()
	runThemed := func(fn func()) {
		ui.Overlay(func() {
			if sl.hosted && sl.theme.Peek() != nil {
				ui.Themed(sl.theme.Get).Style(fullOverlayRect(), s.Background(s.Transparent)).Children(fn)
				return
			}
			fn()
		})
	}
	if sl.key.kind == overlayDialog {
		depth := windowState("design.dialog.depth", func() int { return 0 })
		nested := depth != nil && *depth > 0
		if depth != nil {
			*depth++
			ui.OnCleanup(func() { *depth = max(0, *depth-1) })
		}
		metrics := func(o DialogFrameOptions, defIn, h float32) (float32, float32) {
			drag := pick(o.DisableWindowDrag, float32(0), min(max(0, o.WindowDragHeight), max(0, h)))
			return max(pick(o.Inset > 0, o.Inset, defIn), drag), drag
		}
		var scrimTr, panelTr s.Attr
		if !MotionInstant() {
			tk := MotionPanel.Tokens()
			ex := max(tk.Exit, time.Millisecond)
			sa := &ui.Transition{Animation: ui.Animation{Duration: max(2*tk.Fade, time.Millisecond), Ease: MotionEaseOut}, ExitDuration: ex, ExitEase: MotionEaseIn, Colors: true, Opacity: true}
			scrimTr = pick(nested, s.Of(ui.Animate(sa), s.Enter(s.Opacity(0))), s.Of(ui.Animate(sa), s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0))))
			pa := &ui.Transition{Animation: ui.Animation{Duration: ex, Ease: MotionEaseIn}, ExitDuration: ex, ExitEase: MotionEaseIn, Colors: true, Opacity: true, Pose: true}
			if MotionAnimated() {
				pa.Animation, pa.Position, pa.Height = ui.Animation{Duration: max(MotionSheet.Tokens().Duration, time.Millisecond), Ease: MotionEaseOut}, true, true
			}
			panelTr = pick(nested, ui.Animate(pa), s.Of(ui.Animate(pa), s.Exit(s.Opacity(0), s.Scale(0.97), s.Y(4))))
		}
		runThemed(func() {
			t := TokensOf()
			dimFn := func(optsFn func() DialogFrameOptions, defIn float32, isW bool) func() float32 {
				return func() float32 {
					sz := size.Get()
					in, _ := metrics(optsFn(), defIn, sz.Height)
					return max(0, pick(isW, sz.Width, sz.Height)-2*in)
				}
			}
			ui.Box().Style(fullOverlayRect(), s.Background(t.Color.Backdrop), scrimTr)
			dismiss := func(disabled bool) {
				if !disabled {
					sl.openSig.Set(false)
				}
			}
			ui.Column().Style(fullOverlayRect(), s.Align(s.Center), s.Padding(func() float32 { in, _ := metrics(sl.dialogOpts.Get(), t.Space.Scale.S5, size.Get().Height); return in })).Modal().
				OnClick(func() { dismiss(sl.dialogOpts.Peek().DisableBackdropClose) }).
				OverlayShortcut(0, ui.KeyEscape, func() { dismiss(sl.dialogOpts.Peek().DisableEscapeClose) }).
				Children(func() {
					ui.Box().Style(s.Grow(1), s.MinHeight(0))
					shell := ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.MaxHeight(dimFn(sl.dialogOpts.Get, t.Space.Scale.S5, false)), s.NoShrink(true), panelTr)
					shell.Children(func() {
						ui.DynamicOn(sl.rev.Get, func(_ uint64) {
							opts, dt := sl.dialogOpts.Peek(), TokensOf()
							defW := opts.Width
							if defW <= 0 {
								defW = ui.Untrack(func() float32 { return c.Theme().Space(110) })
							}
							constOpts := func() DialogFrameOptions { return opts }
							withOverlaySlot(sl, func() {
								panel := overlayPanel(opts.Label, s.Width(defW), s.NoShrink(true), s.Radius(dt.Radius.Modal), s.MaxWidth(dimFn(constOpts, dt.Space.Scale.S5, true)), s.MaxHeight(dimFn(constOpts, dt.Space.Scale.S5, false)))
								sz := size.Peek()
								in, _ := metrics(opts, dt.Space.Scale.S5, sz.Height)
								pw := pick(panel.LayoutBounds().W > 0, panel.LayoutBounds().W, pick(sz.Width > 0, min(defW, max(0, sz.Width-2*in)), defW))
								panel.Children(func() {
									if sl.build != nil {
										WithContainerWidthHint(max(float32(200), pw-dt.Space.Inset.Surface*2-2), func() { sl.build(panel) })
									}
								})
							})
						})
					})
					tk := MotionPanel.Tokens()
					sc := float32(tk.StartScale)
					Entrance{Kind: MotionPanel, Y: float32(tk.Offset), SX: sc, SY: sc, Move: PanelSpring(), Fade: MotionPanel.Curve(tk.Fade, ui.EaseOut)}.Play(shell)
					ui.Box().Style(s.Grow(2), s.MinHeight(0))
					ui.Show(func() bool { _, d := metrics(sl.dialogOpts.Get(), t.Space.Scale.S5, size.Get().Height); return d > 0 }, func() {
						ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Right(0), s.Height(func() float32 { _, d := metrics(sl.dialogOpts.Get(), t.Space.Scale.S5, size.Get().Height); return d })).DragWindow()
					})
				})
		})
		return
	}
	pwFor := func(base, w float32) float32 {
		if sp := SecondPaneHostFor(); sp != nil && sp.active {
			pw := ClampSecondPaneWidth(base)
			if w > 0 {
				return min(pw, max(float32(240), w-2*sp.cardGap))
			}
			return pw
		}
		if base <= 0 {
			base = ui.Untrack(func() float32 { return c.Theme().Space(130) })
		}
		return pick(w > 0, min(base, max(320, w-48)), base)
	}
	closeWith := func(checkSuspend bool) {
		closeDrawerSlot(sl, checkSuspend)
	}
	runThemed(func() {
		sp := SecondPaneHostFor()
		insetCard := sp != nil && sp.active
		ui.Box().Style(fullOverlayRect(), s.Background(func() s.Color { return TokensOf().Color.Backdrop }), ScrimTransition(MotionSheet))
		rowAttrs := []s.Attr{fullOverlayRect(), s.Justify(s.End)}
		if insetCard {
			rowAttrs = append(rowAttrs, s.Padding(sp.cardGap))
		}
		ui.Row().Style(rowAttrs...).Modal().OnClick(func() { closeWith(true) }).OverlayShortcut(0, ui.KeyEscape, func() { closeWith(true) }).Children(func() {
			shell := ui.Column().Style(s.Width(func() float32 { return pwFor(sl.drawerWidth.Get(), size.Get().Width) }), s.MaxWidth(s.Percent(92)), s.Height(s.Fill), s.NoShrink(true))
			slideW := pwFor(sl.drawerWidth.Peek(), size.Peek().Width)
			if ui.Untrack(c.Direction) == ui.RightToLeft {
				slideW = -slideW
			}
			SheetEntrance(shell, slideW).OnClick(func() {}).Children(func() {
				renderDrawerSlotInner(sl, false, pick(insetCard, sp.cardRad, float32(0)), func() float32 {
					w := pwFor(sl.drawerWidth.Peek(), size.Peek().Width)
					if ww := size.Peek().Width; ww > 0 {
						w = min(w, ww*0.92)
					}
					return w
				})
			})
		})
	})
}

func closeDrawerSlot(sl *overlaySlot, checkSuspend bool) {
	if sl == nil || (checkSuspend && sl.drawerOpts.SuspendDismiss) {
		return
	}
	if sl.drawerOpts.GuardClose && sl.drawerOpts.OnCloseAttempt != nil {
		sl.drawerOpts.OnCloseAttempt()
		return
	}
	sl.openSig.Set(false)
}
func dockedHeaderHeight(c *ui.Context, gap float32) float32 {
	if c == nil {
		return gap*2 + 35
	}
	return max(gap*2+36, c.TitleBar().Get().Height-gap*2, c.TitleBar().Get().Bottom-gap, c.Theme().Rem(3.25)) - 1
}
func RenderDockedSecondPane(sl *overlaySlot, width, cardRadius float32) {
	if sl == nil {
		return
	}
	render := func() {
		ui.Column().Key("docked-second-pane").Style(s.Width(s.Fill), s.Height(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Shortcut(0, ui.KeyEscape, func() { closeDrawerSlot(sl, true) })
			renderDrawerSlotInner(sl, true, cardRadius, func() float32 { return width })
		})
	}
	if sl.hosted && sl.theme.Peek() != nil {
		ui.Themed(sl.theme.Get).Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Transparent)).Children(render)
		return
	}
	render()
}

type drawerRenderKey struct {
	rev   uint64
	theme *ui.Theme
	prefs ui.Preferences
}

func renderDrawerSlotInner(sl *overlaySlot, docked bool, cardRadius float32, fallbackWidth func() float32) {
	c := safeCurrentContext()
	keyOf := func(rev *ui.Signal[uint64]) func() drawerRenderKey {
		return func() drawerRenderKey {
			k := drawerRenderKey{rev: rev.Get()}
			if c != nil {
				k.theme, k.prefs = c.Theme(), c.Preferences()
			}
			return k
		}
	}
	ui.DynamicOn(keyOf(sl.headerRev), func(hk drawerRenderKey) {
		opts, dt := sl.drawerOpts, ui.Untrack(TokensOf)
		withOverlaySlot(sl, func() {
			dockedHdr, gap := docked && opts.Header != nil, dt.Space.Scale.S2
			if sp := SecondPaneHostFor(); sp != nil && sp.cardGap > 0 {
				gap = sp.cardGap
			}
			var panel ui.Element
			if docked {
				bdr := pick(hk.prefs.HighContrast, dt.Color.BorderStrong, dt.Color.BorderSubtle)
				pad := pick(dockedHdr, s.Padding(0, dt.Space.Inset.Surface, dt.Space.Inset.Surface, dt.Space.Inset.Surface), s.Padding(dt.Space.Inset.Surface))
				panel = ui.Column().Lang(ContextLocale()).Role(ui.RoleRegion).Label(opts.Label).Style(
					s.Width(s.Fill), s.Height(s.Fill), s.Grow(1), s.MinHeight(0), pad, s.Gap(pick(dockedHdr, float32(0), dt.Space.Rel.Group)),
					s.Background(dt.Color.Surface), s.Radius(cardRadius), s.BorderWidth(1), s.BorderColor(bdr), s.TextColor(dt.Color.FgPrimary), s.Overflow(s.Clip),
				)
			} else {
				extra := []s.Attr{s.Width(s.Fill), s.Height(s.Fill), s.Grow(1), s.MinHeight(0)}
				if cardRadius > 0 {
					extra = append(extra, s.Radius(cardRadius), s.Overflow(s.Clip))
				}
				panel = ui.Untrack(func() ui.Element { return overlayPanel(opts.Label, extra...) })
			}
			innerW := func() float32 {
				w := panel.LayoutBounds().W
				if w <= 0 && fallbackWidth != nil {
					w = fallbackWidth()
				}
				return max(float32(200), w-dt.Space.Inset.Surface*2-2)
			}
			panel.Children(func() {
				if opts.Header != nil {
					hdr := func() { opts.Header(func() { closeDrawerSlot(sl, false) }) }
					if dockedHdr {
						hdrH := func() float32 { return dockedHeaderHeight(c, gap) }
						ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.MinHeight(hdrH), s.NoShrink(true), s.Align(s.Center), s.Padding(gap-1, 0, gap, 0)).Children(func() { WithContainerWidthHint(innerW(), hdr) })
					} else {
						WithContainerWidthHint(innerW(), hdr)
					}
				}
				ui.DynamicOn(keyOf(sl.rev), func(_ drawerRenderKey) {
					animate := !sl.contentShown
					sl.contentShown = true
					withOverlaySlot(sl, func() {
						body := ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Gap(ui.Untrack(TokensOf).Space.Rel.Group))
						if animate && !docked {
							ContentEntrance(body, MotionSheet, 8, 0)
						}
						body.Children(func() {
							if sl.build != nil {
								WithContainerWidthHint(innerW(), func() { sl.build(panel) })
							}
						})
					})
				})
			})
		})
	})
}

func DialogFrame(open *ui.Signal[bool], options DialogFrameOptions, build func(ui.Element)) {
	mountOverlay(overlayDialog, open, options.Key, func(sl *overlaySlot) { sl.dialogOpts.Set(options); sl.build = build })
}
func DrawerFrame(open *ui.Signal[bool], options DrawerFrameOptions, build func(ui.Element)) {
	mountOverlay(overlayDrawer, open, options.Key, func(sl *overlaySlot) { sl.drawerOpts = options; sl.drawerWidth.Set(options.Width); sl.build = build })
}
func DrawerScrollScaffold(scrollKey string, body, footer func()) {
	DrawerScrollScaffoldWithOptions(scrollKey, DrawerScrollOptions{}, body, footer)
}
func DrawerScrollScaffoldWithOptions(scrollKey string, opts DrawerScrollOptions, body, footer func()) {
	renderOverlayScrollScaffold("drawer-"+scrollKey, scrollKey, TokensOf().Space.Inset.Surface, opts, body, footer)
}
func DialogScrollScaffold(scrollKey string, header, body, footer func()) {
	t := TokensOf()
	if header != nil {
		ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.NoShrink(true), s.Gap(t.Space.Rel.Tight)).Children(header)
	}
	renderOverlayScrollScaffold("dialog-"+scrollKey, scrollKey, t.Space.Inset.Surface, DrawerScrollOptions{}, body, footer)
}
func renderOverlayScrollScaffold(overlayKey, scrollKey string, parentPad float32, opts DrawerScrollOptions, body, footer func()) {
	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
		renderBledOverlayScroll(overlayKey, scrollKey, parentPad, opts, footer != nil, body)
		renderOverlayFooter(footer)
	})
}
func renderOverlayFooter(footer func()) {
	if footer != nil {
		t := TokensOf()
		TooltipGroup(ui.Row().Style(s.Width(s.Fill), s.NoShrink(true), s.Wrap(true), s.Align(s.Center), s.Justify(s.End), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Rel.Group, 0, 0, 0), s.BorderWidth(1, 0, 0, 0), s.BorderColor(t.Color.BorderSubtle)), footer)
	}
}
func renderBledOverlayScroll(overlayKey, scrollKey string, parentPad float32, opts DrawerScrollOptions, padBottom bool, body func()) {
	t := TokensOf()
	attrs := append([]s.Attr{s.Grow(1), s.MinHeight(0), s.MinWidth(0)}, pick(parentPad >= ScrollbarGutter, s.Of(s.AlignSelf(s.Stretch), s.MarginEnd(-parentPad)), s.Width(s.Fill)))
	host := ui.Column().Key("bled-scroll-host-" + overlayKey).Style(attrs...)
	var st *ui.ScrollState
	if h := activeOverlaySlotPtr(); h != nil && *h != nil && scrollKey != "" {
		if (*h).scrolls == nil {
			(*h).scrolls = map[string]*ui.ScrollState{}
		}
		if st = (*h).scrolls[scrollKey]; st == nil {
			st = ui.NewScrollState()
			(*h).scrolls[scrollKey] = st
		}
	}
	if st == nil {
		st = ui.NewScrollState()
	}
	host.Children(func() {
		sc := ui.ScrollView().Key(scrollKey).Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.PaddingEnd(max(ScrollbarGutter, parentPad))).TrackScroll(st).Scrollbars(false)
		pad := pick(padBottom, s.Padding(0, 0, t.Space.Rel.Group, 0), s.Of())
		sc.Children(func() {
			WithParentScroll(elementRect(sc), st, func() {
				ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Group), pad).Children(body)
			})
		})
		RenderOverlayScrollbars(host, sc, OverlayScrollbarOptions{Key: overlayKey, Scroll: st, Vertical: true, SurfaceColor: t.Color.Elevated, Landmarks: opts.Landmarks, GroupLabel: opts.GroupLabel})
	})
}
