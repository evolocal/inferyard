package design

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type overlayKind uint8

const (
	overlayDialog overlayKind = iota
	overlayDrawer
)

type overlaySlotKey struct {
	kind overlayKind
	key  any
}

type overlayHost struct {
	slots  *ui.Signal[[]*overlaySlot]
	byKey  map[overlaySlotKey]*overlaySlot
	active bool
}

type overlaySlot struct {
	key          overlaySlotKey
	refs         int
	openSig      *ui.Signal[bool]
	theme        *ui.Signal[*ui.Theme]
	dialogOpts   *ui.Signal[DialogFrameOptions]
	drawerOpts   DrawerFrameOptions
	drawerWidth  *ui.Signal[float32]
	build        func(panel ui.Element)
	headerRev    *ui.Signal[uint64]
	headerKey    any
	hasHeaderKey bool
	rev          *ui.Signal[uint64]
	scrolls      map[string]*ui.ScrollState
	contentShown bool
}

func sameTheme(a, b *ui.Theme) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Dark == b.Dark && a.DisableAutoDimming == b.DisableAutoDimming && a.DisabledOpacity == b.DisabledOpacity &&
		a.Background == b.Background && a.Surface == b.Surface && a.SurfaceHover == b.SurfaceHover && a.SurfacePressed == b.SurfacePressed &&
		a.Border == b.Border && a.BorderStrong == b.BorderStrong && a.Text == b.Text && a.TextMuted == b.TextMuted &&
		a.Accent == b.Accent && a.AccentHover == b.AccentHover && a.AccentPressed == b.AccentPressed && a.AccentText == b.AccentText &&
		a.InactiveAccent == b.InactiveAccent && a.Danger == b.Danger && a.Warning == b.Warning && a.Success == b.Success &&
		a.Selection == b.Selection && a.Focus == b.Focus && a.FocusRingWidth == b.FocusRingWidth && a.FocusRingOffset == b.FocusRingOffset &&
		a.Scrollbar == b.Scrollbar && a.ScrollbarWidth == b.ScrollbarWidth && a.ScrollbarStyle == b.ScrollbarStyle &&
		a.Inverse == b.Inverse && a.InverseText == b.InverseText && a.Radius == b.Radius &&
		a.FontSize == b.FontSize && a.Font == b.Font && a.Spacing == b.Spacing && a.TooltipDelay == b.TooltipDelay
}

func (s *overlaySlot) applyUpdate(th *ui.Theme, update func(*overlaySlot)) {
	prevTheme := s.theme.Peek()
	prevLabel := s.drawerOpts.Label
	s.theme.Set(th)
	update(s)
	if s.key.kind == overlayDrawer && s.headerRev != nil {
		nextKey := s.drawerOpts.HeaderKey
		keepHeader := sameTheme(prevTheme, th) &&
			prevLabel == s.drawerOpts.Label &&
			nextKey != nil &&
			s.hasHeaderKey &&
			s.headerKey == nextKey
		s.headerKey = nextKey
		s.hasHeaderKey = nextKey != nil
		if !keepHeader {
			s.headerRev.Update(func(n uint64) uint64 { return n + 1 })
		}
	}
	s.rev.Update(func(n uint64) uint64 { return n + 1 })
}

func (s *overlaySlot) dismiss() {
	if s != nil && s.openSig != nil {
		s.openSig.Set(false)
	}
}

func (s *overlaySlot) scrollState(scrollKey string) *ui.ScrollState {
	if s == nil || scrollKey == "" {
		return nil
	}
	if s.scrolls == nil {
		s.scrolls = map[string]*ui.ScrollState{}
	}
	if st, ok := s.scrolls[scrollKey]; ok && st != nil {
		return st
	}
	st := ui.NewScrollState()
	s.scrolls[scrollKey] = st
	return st
}

type activeOverlaySlotHolder struct {
	slot *overlaySlot
}

func overlayHostFor() *overlayHost {
	return windowState("design.overlay.host", func() overlayHost {
		return overlayHost{
			slots: ui.NewSignalFunc[[]*overlaySlot](nil, slices.Equal).OwnedWrite(),
			byKey: map[overlaySlotKey]*overlaySlot{},
		}
	})
}

func activeOverlaySlotPtr() *activeOverlaySlotHolder {
	return windowState("design.overlay.active_slot", func() activeOverlaySlotHolder {
		return activeOverlaySlotHolder{}
	})
}

func currentOverlaySlot() *overlaySlot {
	if h := activeOverlaySlotPtr(); h != nil {
		return h.slot
	}
	return nil
}

func withOverlaySlot(slot *overlaySlot, fn func()) {
	h := activeOverlaySlotPtr()
	if h == nil {
		fn()
		return
	}
	prev := h.slot
	h.slot = slot
	defer func() { h.slot = prev }()
	fn()
}

// OverlayHost mounts a persistent host for DialogFrame and DrawerFrame overlays
// outside reactive view sections so open modals keep their overlay layer,
// entrance/exit animations, modal z-order, scroll position, and text-input
// focus across reactive rebuilds. Calling OverlayHost when one is already
// active in the current window is a no-op.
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
	ui.For(host.slots, func(slot *overlaySlot) *overlaySlot { return slot }, renderHostedOverlay)
}

func currentSlotTheme() *ui.Theme {
	c := safeCurrentContext()
	if c == nil {
		return nil
	}
	return ui.Untrack(c.Theme)
}

func (h *overlayHost) claim(key overlaySlotKey, open *ui.Signal[bool], th *ui.Theme, update func(*overlaySlot)) *overlaySlot {
	if existing, ok := h.byKey[key]; ok {
		existing.refs++
		existing.openSig = open
		existing.applyUpdate(th, update)
		return existing
	}
	slot := &overlaySlot{
		key:         key,
		refs:        1,
		openSig:     open,
		theme:       ui.NewSignalFunc(th, sameTheme).OwnedWrite(),
		dialogOpts:  ui.NewSignal(DialogFrameOptions{}).OwnedWrite(),
		drawerWidth: ui.NewSignal(float32(0)).OwnedWrite(),
		headerRev:   ui.NewSignal(uint64(0)).OwnedWrite(),
		rev:         ui.NewSignal(uint64(0)).OwnedWrite(),
	}
	update(slot)
	if key.kind == overlayDrawer {
		slot.headerKey = slot.drawerOpts.HeaderKey
		slot.hasHeaderKey = slot.drawerOpts.HeaderKey != nil
	}
	h.byKey[key] = slot
	cur := h.slots.Peek()
	next := make([]*overlaySlot, len(cur)+1)
	copy(next, cur)
	next[len(cur)] = slot
	h.slots.Set(next)
	return slot
}

func (h *overlayHost) release(slot *overlaySlot) {
	if slot == nil {
		return
	}
	cur, ok := h.byKey[slot.key]
	if !ok || cur != slot {
		return
	}
	slot.refs--
	if slot.refs > 0 {
		return
	}
	delete(h.byKey, slot.key)
	list := h.slots.Peek()
	idx := slices.Index(list, slot)
	if idx < 0 {
		return
	}
	next := make([]*overlaySlot, 0, len(list)-1)
	next = append(next, list[:idx]...)
	next = append(next, list[idx+1:]...)
	h.slots.Set(next)
}

func mountHostedOverlay(
	host *overlayHost,
	kind overlayKind,
	open *ui.Signal[bool],
	explicitKey string,
	update func(*overlaySlot),
) {
	declaredTheme := currentSlotTheme()
	slotKey := overlaySlotKey{kind: kind, key: open}
	if explicitKey != "" {
		slotKey.key = explicitKey
	}
	var claimed *overlaySlot
	release := func() {
		if claimed == nil {
			return
		}
		s := claimed
		claimed = nil
		host.release(s)
	}
	claim := func() {
		if claimed != nil {
			claimed.openSig = open
			claimed.applyUpdate(declaredTheme, update)
			return
		}
		claimed = host.claim(slotKey, open, declaredTheme, update)
	}
	ui.OnCleanup(release)
	ui.Watch(open.Get, func(isOpen, _ bool) {
		if isOpen && open.Peek() {
			claim()
			return
		}
		if !open.Peek() {
			release()
		}
	})
}

func renderHostedOverlay(slot *overlaySlot) {
	if slot == nil {
		return
	}
	switch slot.key.kind {
	case overlayDialog:
		renderHostedDialog(slot)
	case overlayDrawer:
		renderHostedDrawer(slot)
	}
}

func withHostedTheme(slot *overlaySlot, fn func()) {
	if slot != nil && slot.theme != nil && slot.theme.Peek() != nil {
		ui.Themed(slot.theme.Get).Style(
			style.Position(style.Absolute),
			style.Left(0),
			style.Top(0),
			style.Right(0),
			style.Bottom(0),
			style.Background(style.Transparent),
		).Children(fn)
		return
	}
	fn()
}

func renderHostedDialog(slot *overlaySlot) {
	c := ui.Current()
	size := c.Size()
	depth := dialogDepthSlot()
	nested := depth != nil && *depth > 0
	RequestRecede()
	if depth != nil {
		*depth++
		ui.OnCleanup(func() {
			if *depth > 0 {
				*depth--
			}
		})
	}
	scrimTr, panelTr := dialogFrameTransitions(nested)

	ui.Overlay(func() {
		withHostedTheme(slot, func() {
			t := TokensOf()
			ui.Box().Style(
				style.Position(style.Absolute),
				style.Left(0),
				style.Top(0),
				style.Right(0),
				style.Bottom(0),
				style.Background(t.Color.Backdrop),
				scrimTr,
			)
			inset := func() float32 {
				v, _ := dialogFrameMetrics(slot.dialogOpts.Get(), t.Space.Scale.S5, size.Get().Height)
				return v
			}
			maxH := func() float32 {
				sz := size.Get()
				in, _ := dialogFrameMetrics(slot.dialogOpts.Get(), t.Space.Scale.S5, sz.Height)
				return max(0, sz.Height-2*in)
			}
			back := ui.Column().Style(
				style.Position(style.Absolute),
				style.Left(0),
				style.Top(0),
				style.Right(0),
				style.Bottom(0),
				style.Align(style.Center),
				style.Padding(inset),
			).Modal()
			back.OnClick(func() {
				if !slot.dialogOpts.Peek().DisableBackdropClose {
					slot.dismiss()
				}
			})
			back.OverlayShortcut(0, ui.KeyEscape, func() {
				if !slot.dialogOpts.Peek().DisableEscapeClose {
					slot.dismiss()
				}
			})
			back.Children(func() {
				ui.Box().Style(style.Grow(1), style.MinHeight(0))
				shell := ui.Column().Style(
					style.Width(style.Fill),
					style.Align(style.Center),
					style.MaxHeight(maxH),
					style.NoShrink(true),
					panelTr,
				)
				shell.Children(func() {
					ui.DynamicOn(slot.rev.Get, func(_ uint64) {
						opts := slot.dialogOpts.Peek()
						withOverlaySlot(slot, func() {
							buildDialogPanel(opts, style.Attr{}, nil, false, slot.build)
						})
					})
				})
				k := MotionPanel
				tk := k.Tokens()
				s := float32(tk.StartScale)
				Entrance{
					Kind: k, Y: float32(tk.Offset), SX: s, SY: s,
					Move: PanelSpring(), Fade: k.Curve(tk.Fade, ui.EaseOut),
				}.Play(shell)
				ui.Box().Style(style.Grow(2), style.MinHeight(0))
				ui.Show(func() bool {
					_, drag := dialogFrameMetrics(slot.dialogOpts.Get(), t.Space.Scale.S5, size.Get().Height)
					return drag > 0
				}, func() {
					dragH := func() float32 {
						_, drag := dialogFrameMetrics(slot.dialogOpts.Get(), t.Space.Scale.S5, size.Get().Height)
						return drag
					}
					ui.Box().Style(
						style.Position(style.Absolute),
						style.Left(0),
						style.Top(0),
						style.Right(0),
						style.Height(dragH),
					).DragWindow()
				})
			})
		})
	})
}

func renderHostedDrawer(slot *overlaySlot) {
	c := ui.Current()
	size := c.Size()
	panelWidthFor := func(base, w float32) float32 {
		if base <= 0 {
			base = ui.Untrack(func() float32 { return c.Theme().Space(130) })
		}
		pw := base
		if w > 0 {
			pw = min(pw, max(320, w-48))
		}
		return pw
	}
	requestClose := func() {
		opts := slot.drawerOpts
		if opts.SuspendDismiss {
			return
		}
		if opts.GuardClose && opts.OnCloseAttempt != nil {
			opts.OnCloseAttempt()
			return
		}
		slot.dismiss()
	}

	RequestRecede()
	ui.Overlay(func() {
		withHostedTheme(slot, func() {
			t := TokensOf()
			ui.Box().Style(
				style.Position(style.Absolute),
				style.Left(0),
				style.Top(0),
				style.Right(0),
				style.Bottom(0),
				style.Background(t.Color.Backdrop),
				ScrimTransition(MotionSheet),
			)
			back := ui.Row().Style(
				style.Position(style.Absolute),
				style.Left(0),
				style.Top(0),
				style.Right(0),
				style.Bottom(0),
				style.Justify(style.End),
			).Modal()
			back.OnClick(requestClose)
			back.OverlayShortcut(0, ui.KeyEscape, requestClose)
			back.Children(func() {
				initialWidth := panelWidthFor(slot.drawerWidth.Peek(), size.Peek().Width)
				panelWidth := func() float32 {
					return panelWidthFor(slot.drawerWidth.Get(), size.Get().Width)
				}
				shell := ui.Column().Style(
					style.Width(panelWidth),
					style.MaxWidth(style.Percent(92)),
					style.Height(style.Fill),
					style.NoShrink(true),
				)
				SheetEntrance(shell, initialWidth)
				shell.OnClick(func() {})
				headerClose := func() {
					opts := slot.drawerOpts
					if opts.GuardClose && opts.OnCloseAttempt != nil {
						opts.OnCloseAttempt()
						return
					}
					slot.dismiss()
				}
				shell.Children(func() {
					ui.DynamicOn(slot.headerRev.Get, func(_ uint64) {
						opts := slot.drawerOpts
						curW := panelWidthFor(slot.drawerWidth.Peek(), size.Peek().Width)
						withOverlaySlot(slot, func() {
							panel := newDrawerPanelChrome(opts, nil, false, curW)
							drawerInnerW := drawerPanelInnerWidth(panel, curW)
							panel.Children(func() {
								if opts.Header != nil {
									WithContainerWidthHint(drawerInnerW, func() {
										opts.Header(headerClose)
									})
								}
								ui.DynamicOn(slot.rev.Get, func(_ uint64) {
									bodyW := panelWidthFor(slot.drawerWidth.Peek(), size.Peek().Width)
									animateBody := !slot.contentShown
									slot.contentShown = true
									withOverlaySlot(slot, func() {
										buildDrawerBody(panel, bodyW, animateBody, slot.build)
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
