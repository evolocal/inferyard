package pages

import (
	"cmp"
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

const (
	defaultMoreMenuMinWidth = float32(168)
	defaultMoreMenuMaxWidth = float32(280)
)

// moreMenuItem describes an action row inside moreMenuButton's popover menu.
type moreMenuItem struct {
	Label         string
	Icon          func() *ui.SVG
	Danger        bool
	Disabled      bool
	DividerBefore bool
	OnClick       func()
}

// moreMenuOptions configures a reusable "..." overflow action menu button.
type moreMenuOptions struct {
	ID        string
	Tooltip   string         // Accessible label & hover tooltip; defaults to tr("common.more").
	Icon      func() *ui.SVG // Optional icon override; defaults to a crisp 3-dot ellipsis glyph.
	Placement ui.Placement   // Optional popover placement; defaults to SideBottom, Align: style.End.
	MinWidth  float32        // Minimum popover width in DIPs; defaults to 168.
	Compact   bool           // Uses 24x24 (Control.XS) trigger size instead of standard 28x28.
	Items     []moreMenuItem
}

type moreMenuStateKey struct {
	id string
}

type moreMenuState struct {
	open *ui.Signal[bool]
}

func moreMenuOpenSignal(id string) *ui.Signal[bool] {
	st := pageWindowState(moreMenuStateKey{id: id}, func() moreMenuState {
		return moreMenuState{open: ui.NewSignal(false)}
	})
	if st != nil && st.open != nil {
		return st.open
	}
	return ui.NewSignal(false)
}

func drawEllipsisGlyph(fg, hoverFg style.Color, trigger ui.Element) ui.Element {
	hovered := false
	box := ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true)).Role(ui.RoleNone)
	if trigger.Valid() {
		trigger.OnHover(func(in bool) {
			hovered = in
			box.Repaint()
		})
	}
	return box.Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		col := fg
		if !p.Disabled() && (hovered || p.Hovered() || p.Pressed()) && hoverFg.IsSet() && hoverFg.A > 0 {
			col = hoverFg
		}
		d := float32(2.4)
		rad := d / 2
		cy := r.Y + r.H/2 - rad
		cx := r.X + r.W/2
		step := float32(4.2)
		for _, dx := range [3]float32{-step, 0, step} {
			p.Fill(ui.Rect{X: cx + dx - rad, Y: cy, W: d, H: d}, col, rad)
		}
	})
}

func renderMoreMenuTrigger(key, tip string, opts moreMenuOptions, openSig *ui.Signal[bool]) ui.Element {
	t := design.TokensOf()
	highContrast := currentPreferences().HighContrast
	sz := squareIconButtonSize()
	rad := t.Radius.SM
	iconSz := float32(14)
	if opts.Compact {
		sz = t.Control.XS
		iconSz = 13
	}
	transparent := style.RGBA(0, 0, 0, 0)
	border := transparent
	if highContrast {
		border = t.Color.BorderDefault
	}
	btn := cardSquareIconButtonR(nil, tip, cardSquareButtonStyle{
		size:          sz,
		rad:           rad,
		iconSize:      iconSz,
		bg:            transparent,
		hoverBg:       t.Color.SurfaceHover,
		pressedBg:     t.Color.SurfacePressed,
		border:        border,
		hoverBorder:   t.Color.BorderDefault,
		pressedBorder: t.Color.BorderStrong,
		fg:            t.Color.FgSecondary,
		hoverFg:       t.Color.FgPrimary,
	})
	btn.Key("more-menu-btn-" + key).Expanded(openSig).OnClick(func() {
		openSig.Set(!openSig.Peek())
	})
	btn.Children(func() {
		if opts.Icon != nil {
			design.Icon(opts.Icon).Style(style.Width(iconSz), style.Height(iconSz), style.NoShrink(true), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			return
		}
		drawEllipsisGlyph(t.Color.FgSecondary, t.Color.FgPrimary, btn)
	})
	return btn
}

func renderMoreMenuItemRow(menuKey string, idx int, item moreMenuItem, hasIcon bool, itemRadius float32, closeMenu func()) {
	t := design.TokensOf()
	if item.DividerBefore && idx > 0 {
		ui.Box().Style(style.Width(style.Fill), style.Padding(t.Space.Rel.Atomic, t.Space.Inset.NestedY)).Children(func() {
			cardDivider()
		})
	}
	fg := t.Color.FgPrimary
	iconFg := t.Color.FgSecondary
	hoverBg := t.Color.SurfaceHover
	pressedBg := t.Color.SurfacePressed
	if item.Danger {
		fg = t.Color.Danger.Fg
		iconFg = t.Color.Danger.Fg
		hoverBg = t.Color.Danger.SubtleBg
		pressedBg = t.Color.Danger.Border.Alpha(0.24)
	}
	row := ui.ButtonBase().
		Key(fmt.Sprintf("more-menu-item-%s-%d", menuKey, idx)).
		Role(ui.RoleMenuItem).
		Label(item.Label).
		Disabled(item.Disabled).
		Style(
			style.Width(style.Fill),
			style.MinWidth(0),
			style.MinHeight(t.Control.SM),
			style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
			style.Radius(itemRadius),
			style.Align(style.Center),
			style.Justify(style.Start),
			style.Gap(t.Space.Rel.Tight),
			style.Background(style.Transparent),
			style.TextColor(fg),
			style.Hover(style.Background(hoverBg)),
			style.Pressed(style.Background(pressedBg)),
			style.Disabled(style.Background(style.Transparent), style.Opacity(0.45)),
		).
		OnClick(func() {
			if item.Disabled {
				return
			}
			closeMenu()
			if item.OnClick != nil {
				item.OnClick()
			}
			notifyActiveView()
		})
	row.Children(func() {
		if hasIcon {
			ui.Box().Style(style.Width(14), style.Height(14), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				if item.Icon != nil {
					design.Icon(item.Icon).Style(style.Width(14), style.Height(14), style.TextColor(iconFg)).Role(ui.RoleNone)
				}
			})
		}
		ui.Text(item.Label).Style(
			style.FontSize(t.Type.Body),
			style.TextColor(fg),
			style.Grow(1),
			style.MinWidth(0),
			style.SingleLine(true),
		)
	})
}

// moreMenuButton renders an accessible "..." overflow menu trigger backed by
// studioPopoverSig. Outside clicks, Escape, and item selection close the menu.
func moreMenuButton(opts moreMenuOptions) ui.Element {
	if len(opts.Items) == 0 {
		return ui.Element{}
	}
	t := design.TokensOf()
	tip := cmp.Or(opts.Tooltip, tr("common.more"))
	key := cmp.Or(opts.ID, tip)
	openSig := moreMenuOpenSignal(key)
	trigger := renderMoreMenuTrigger(key, tip, opts, openSig)

	minW := opts.MinWidth
	if minW <= 0 {
		minW = defaultMoreMenuMinWidth
	}
	pl := opts.Placement
	if pl.Side == 0 && pl.Align == 0 {
		pl = ui.Placement{Side: ui.SideBottom, Align: style.End, EdgeMargin: t.Space.Rel.Group}
	}
	hasIcon := false
	for _, it := range opts.Items {
		if it.Icon != nil {
			hasIcon = true
			break
		}
	}
	itemRadius := design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
	closeMenu := func() { openSig.Set(false) }

	studioPopoverSig(trigger, openSig, popoverMotion{kind: design.MotionMenu, width: minW}, func(panel ui.Element) {
		panel.Role(ui.RoleMenu).Label(tip).Style(
			style.Padding(t.Space.Inset.ControlY),
			style.Gap(t.Space.Scale.Zero),
			style.MinWidth(minW),
			style.MaxWidth(defaultMoreMenuMaxWidth),
		)
		popoverBody(panel, func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Scale.Zero)).Children(func() {
				for i, item := range opts.Items {
					renderMoreMenuItemRow(key, i, item, hasIcon, itemRadius, closeMenu)
				}
			})
		})
	}, pl)
	return trigger
}
