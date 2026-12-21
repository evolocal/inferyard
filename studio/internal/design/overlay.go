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
	})
	ui.For(host.slots, func(sl *overlaySlot) *overlaySlot { return sl }, func(sl *overlaySlot) {
		if sl != nil {
			renderOverlaySlot(sl)
		}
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
		} else if !open.Peek() {
			release()
		}
	})
}

func fullOverlayRect() s.Attr {
	return s.Of(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Right(0), s.Bottom(0))
}

func overlayPanel(label string, extra ...s.Attr) ui.Element {
	t := TokensOf()
	p := ApplyShadow(ui.Column().Lang(ContextLocale()).Role(ui.RoleDialog).Label(label).Style(append([]s.Attr{s.Padding(t.Space.Inset.Surface), s.Gap(t.Space.Rel.Group), s.Background(t.Color.Elevated), s.BorderWidth(1), s.BorderColor(t.Color.BorderDefault), s.TextColor(t.Color.FgPrimary)}, extra...)...), t.Elevation.LG)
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
			modal := ui.Column().Style(fullOverlayRect(), s.Align(s.Center), s.Padding(func() float32 { in, _ := metrics(sl.dialogOpts.Get(), t.Space.Scale.S5, size.Get().Height); return in })).Modal().
				OnClick(func() { dismiss(sl.dialogOpts.Peek().DisableBackdropClose) }).
				OverlayShortcut(0, ui.KeyEscape, func() { dismiss(sl.dialogOpts.Peek().DisableEscapeClose) })
			ObserveOverlayInput(modal)
			modal.Children(func() {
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
		if base <= 0 {
			base = ui.Untrack(func() float32 { return c.Theme().Space(130) })
		}
		return pick(w > 0, min(base, max(320, w-48)), base)
	}
	closeWith := func(checkSuspend bool) {
		o := sl.drawerOpts
		if checkSuspend && o.SuspendDismiss {
			return
		}
		if o.GuardClose && o.OnCloseAttempt != nil {
			o.OnCloseAttempt()
			return
		}
		sl.openSig.Set(false)
	}
	runThemed(func() {
		ui.Box().Style(fullOverlayRect(), s.Background(TokensOf().Color.Backdrop), ScrimTransition(MotionSheet))
		drawerModal := ui.Row().Style(fullOverlayRect(), s.Justify(s.End)).Modal().OnClick(func() { closeWith(true) }).OverlayShortcut(0, ui.KeyEscape, func() { closeWith(true) })
		ObserveOverlayInput(drawerModal)
		drawerModal.Children(func() {
			shell := ui.Column().Style(s.Width(func() float32 { return pwFor(sl.drawerWidth.Get(), size.Get().Width) }), s.MaxWidth(s.Percent(92)), s.Height(s.Fill), s.NoShrink(true))
			SheetEntrance(shell, pwFor(sl.drawerWidth.Peek(), size.Peek().Width)).OnClick(func() {}).Children(func() {
				ui.DynamicOn(sl.headerRev.Get, func(_ uint64) {
					opts, dt := sl.drawerOpts, TokensOf()
					withOverlaySlot(sl, func() {
						panel := overlayPanel(opts.Label, s.Width(s.Fill), s.Height(s.Fill), s.Grow(1), s.MinHeight(0))
						innerW := func() float32 {
							w := panel.LayoutBounds().W
							if w <= 0 {
								w = pwFor(sl.drawerWidth.Peek(), size.Peek().Width)
								if ww := size.Peek().Width; ww > 0 {
									w = min(w, ww*0.92)
								}
							}
							return max(float32(240), w-dt.Space.Inset.Surface*2-2)
						}
						panel.Children(func() {
							if opts.Header != nil {
								WithContainerWidthHint(innerW(), func() { opts.Header(func() { closeWith(false) }) })
							}
							ui.DynamicOn(sl.rev.Get, func(_ uint64) {
								animate := !sl.contentShown
								sl.contentShown = true
								withOverlaySlot(sl, func() {
									body := ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Gap(TokensOf().Space.Rel.Group))
									if animate {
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
	renderBledOverlayScroll("drawer-"+scrollKey, scrollKey, TokensOf().Space.Inset.Surface, opts, body)
	renderOverlayFooter(footer)
}
func DialogScrollScaffold(scrollKey string, header, body, footer func()) {
	t := TokensOf()
	if header != nil {
		ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.NoShrink(true), s.Gap(t.Space.Rel.Tight)).Children(header)
	}
	renderBledOverlayScroll("dialog-"+scrollKey, scrollKey, t.Space.Inset.Surface, DrawerScrollOptions{}, body)
	renderOverlayFooter(footer)
}
func renderOverlayFooter(footer func()) {
	if footer != nil {
		Divider()
		TooltipGroup(ui.Row().Style(s.Width(s.Fill), s.NoShrink(true), s.Wrap(true), s.Align(s.Center), s.Justify(s.End), s.Gap(TokensOf().Space.Rel.Tight)), footer)
	}
}
func renderBledOverlayScroll(overlayKey, scrollKey string, parentPad float32, opts DrawerScrollOptions, body func()) {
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
		sc.Children(func() {
			WithParentScrollViewport(elementRect(sc), ui.Untrack(st.Y), func() { ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Group)).Children(body) })
		})
		RenderOverlayScrollbars(host, sc, OverlayScrollbarOptions{Key: overlayKey, Scroll: st, Vertical: true, SurfaceColor: t.Color.Elevated, Landmarks: opts.Landmarks, GroupLabel: opts.GroupLabel})
	})
}
