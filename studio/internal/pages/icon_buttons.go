package pages

import (
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func hoverPressColor(el ui.Element, rest, hover, pressed ui.Color, disabled bool) ui.Color {
	if !disabled {
		if el.Pressed() {
			return pressed
		}
		if el.Hovered() {
			return hover
		}
	}
	return rest
}

func applyHoverPressBg(el ui.Element, rest, hover, pressed ui.Color, disabled bool) ui.Element {
	if bg := hoverPressColor(el, rest, hover, pressed, disabled); bg.A > 0 {
		el.Background(bg)
	}
	return el
}

func squareIconButtonSize(c *ui.Context) float32 {
	return tactileButtonMetricsFor(c, sizeMD).Height
}

func studioSquareIconButtonRender(c *ui.Context, label string, vt tactileVariantTokens, renderIcon func(b ui.Element, fg ui.Color)) ui.Element {
	m := tactileButtonMetricsFor(c, sizeMD)
	b := ui.ButtonBase(c).Size(m.Height, m.Height).Shrink(0).AlignSelf(ui.Start).AlignItems(ui.Center).Justify(ui.Center)
	if label != "" {
		b.Label(label)
		studioTooltip(c, b, label)
	}
	fg, _, _, _ := applyTactileButtonMaterial(c, b, vt, m)
	renderIcon(b, fg)
	return b
}

func studioSquareIconButton(c *ui.Context, icon func() *ui.SVG, label string, vt tactileVariantTokens) ui.Element {
	return studioSquareIconButtonRender(c, label, vt, func(b ui.Element, fg ui.Color) {
		b.Children(func() { remixicon.Icon(c, icon, 14, fg, b) })
	})
}

func neutralTactileIconFace(c *ui.Context) tactileVariantTokens {
	return tactileSecondaryTokens(c.Theme().Dark)
}

func outlineIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(c, icon, label, neutralTactileIconFace(c))
}

func primaryIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(c, icon, label, tactilePrimaryTokens(c.Theme().Dark))
}

func dangerIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(c, icon, label, quietDangerButtonTokens(c, .10, .18, .45, .62))
}

type cardSquareButtonStyle struct {
	size, rad, iconSize                      float32
	bg, hoverBg, pressedBg                   ui.Color
	border, hoverBorder, pressedBorder       ui.Color
	fg, hoverFg                              ui.Color
}

func cardSquareIconButtonR(c *ui.Context, icon func() *ui.SVG, label string, st cardSquareButtonStyle) ui.Element {
	b := ui.ButtonBase(c).
		Size(st.size, st.size).Shrink(0).Radius(st.rad).
		AlignSelf(ui.Center).AlignItems(ui.Center).Justify(ui.Center).
		Background(st.bg).Border(1, st.border).TextColor(st.fg)
	if label != "" {
		b.Label(label)
		studioTooltip(c, b, label)
	}
	applyDeferredButtonFace(b, st.rad, st.hoverBg, st.pressedBg, st.hoverBorder, st.pressedBorder)
	iconColor := st.fg
	if !b.IsDisabled() && (b.Hovered() || b.Pressed()) && st.hoverFg.A > 0 {
		iconColor = st.hoverFg
	}
	if icon != nil {
		b.Children(func() { remixicon.Icon(c, icon, st.iconSize, iconColor, b) })
	}
	return b
}

func cardSquareIconButton(c *ui.Context, icon func() *ui.SVG, label string, st cardSquareButtonStyle) ui.Element {
	st.size = squareIconButtonSize(c)
	st.rad = tokens(c).Radius.SM
	return cardSquareIconButtonR(c, icon, label, st)
}

func cardPrimaryIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	t := tokens(c)
	bg, border, fg := t.Color.AccentSubtleBg, t.Color.Accent.Alpha(.28), t.Color.Accent
	if c.Theme().Dark {
		bg, border, fg = t.Color.Accent.Alpha(.16), t.Color.Accent.Alpha(.42), t.Color.Accent.Mix(t.Color.FgPrimary, .42)
	}
	if c.Preferences().HighContrast {
		border, fg = t.Color.Accent, t.Color.FgPrimary
	}
	return cardSquareIconButton(c, icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: bg, hoverBg: t.Color.Accent, pressedBg: t.Color.AccentPressed,
		border: border, hoverBorder: t.Color.Accent, pressedBorder: t.Color.AccentPressed,
		fg: fg, hoverFg: t.Color.FgOnAccent,
	})
}

func cardGhostIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	t := tokens(c)
	transparent := ui.RGBA(0, 0, 0, 0)
	border := transparent
	if c.Preferences().HighContrast {
		border = t.Color.BorderDefault
	}
	return cardSquareIconButton(c, icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: border, hoverBorder: t.Color.BorderDefault, pressedBorder: t.Color.BorderStrong,
		fg: t.Color.FgSecondary, hoverFg: t.Color.FgPrimary,
	})
}

func cardDangerIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	t, theme := tokens(c), c.Theme()
	danger := t.State.Danger
	transparent := ui.RGBA(0, 0, 0, 0)
	fg, border, hoverBorder := t.Color.FgSecondary, transparent, danger.Alpha(.42)
	if c.Preferences().HighContrast {
		fg, border, hoverBorder = danger, danger, danger
	}
	return cardSquareIconButton(c, icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: transparent, hoverBg: theme.Surface.Mix(danger, .14), pressedBg: theme.Surface.Mix(danger, .24),
		border: border, hoverBorder: hoverBorder, pressedBorder: danger.Alpha(.65),
		fg: fg, hoverFg: danger,
	})
}

func cardActiveDangerIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	t, theme := tokens(c), c.Theme()
	danger := t.State.Danger
	pressedBg := danger.Mix(theme.Text, .14)
	return cardSquareIconButton(c, icon, label, cardSquareButtonStyle{
		iconSize: 13, bg: theme.Surface.Mix(danger, .10), hoverBg: danger, pressedBg: pressedBg,
		border: danger.Alpha(.34), hoverBorder: danger, pressedBorder: pressedBg,
		fg: danger, hoverFg: solidContrastFg(danger),
	})
}

func compactPaginationIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	t := tokens(c)
	return cardSquareIconButton(c, icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: t.Color.Surface, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: t.Color.BorderDefault, hoverBorder: t.Color.BorderStrong, pressedBorder: t.Color.BorderStrong,
		fg: t.Color.FgPrimary, hoverFg: t.Color.FgPrimary,
	})
}

func spinRefreshAngle(c *ui.Context, b ui.Element, active bool) float32 {
	state := ui.Local(b, "refresh-icon-spin", func() spinIconState { return spinIconState{} })
	now := c.Now()
	if active {
		if !state.spinning {
			state.spinning, state.startedAt, state.angle = true, now, 0
		}
		state.stopAt = 0
	} else if state.spinning && state.stopAt == 0 {
		state.stopAt = math.Max(1, math.Ceil(state.angle/360)) * 360
	}
	if !state.spinning {
		return 0
	}
	if c.Preferences().ReduceMotion {
		if !active {
			state.spinning, state.angle = false, 0
		}
		return 0
	}
	elapsed := now.Sub(state.startedAt).Seconds()
	deg := elapsed * 600
	if elapsed < 0.64 && state.stopAt == 360 {
		deg = float64(ui.EaseInOut(float32(elapsed/0.64))) * 360
	}
	state.angle = deg
	if state.stopAt > 0 && state.angle >= state.stopAt {
		state.spinning, state.angle, state.stopAt = false, 0, 0
		return 0
	}
	c.AnimationFrame()
	return float32(math.Mod(state.angle, 360))
}

func refreshIconButton(c *ui.Context, label string, active bool) ui.Element {
	return studioSquareIconButtonRender(c, label, neutralTactileIconFace(c), func(b ui.Element, fg ui.Color) {
		angle := spinRefreshAngle(c, b, active)
		b.Children(func() {
			if angle != 0 {
				components.Icon(c, remixicon.RefreshCw).Size(14, 14).TextColor(fg).Rotate(angle)
				return
			}
			remixicon.Icon(c, remixicon.RefreshCw, 14, fg, b)
		})
	})
}

func iconButtonWithTooltip(c *ui.Context, tip string, render func() ui.Element) ui.Element {
	return withDisabledTooltip(c, tip, render)
}

func headerControlSize(c *ui.Context) float32 { return squareIconButtonSize(c) }
func headerIconSize(c *ui.Context) float32    { return max(float32(15), c.Theme().Rem(1.25)) }

func headerHeading(c *ui.Context, title string) ui.Element {
	t := tokens(c)
	el := ui.Text(c, title).FontWeight(600).FontSize(t.Type.HeaderTitle).TextColor(t.Color.FgPrimary).
		Role(ui.RoleHeading).Level(1).SingleLine().TruncateMiddle().MinWidth(0)
	studioTooltipIfTruncated(c, el, title, title, t.Type.HeaderTitle, true)
	return el
}

func headerActionDivider(c *ui.Context) {
	t := tokens(c)
	ui.Box(c).Width(1).Height(16).Shrink(0).AlignSelf(ui.Center).Background(t.Color.BorderSubtle).Margin(0, t.Space.Rel.Atomic, 0, t.Space.Rel.Atomic)
}

func headerPlainIconButtonBase(c *ui.Context, label string) (ui.Element, float32) {
	t := tokens(c)
	sz, glyph, rad := headerControlSize(c), headerIconSize(c), max(t.Radius.SM, t.Radius.Control-2)
	transparent := ui.RGBA(0, 0, 0, 0)
	border, hoverBorder := transparent, transparent
	if c.Preferences().HighContrast {
		border, hoverBorder = t.Color.BorderDefault, t.Color.BorderStrong
	}
	b := cardSquareIconButtonR(c, nil, label, cardSquareButtonStyle{
		size: sz, rad: rad, iconSize: glyph,
		bg: transparent, hoverBg: t.Color.FgPrimary.Alpha(0.08), pressedBg: t.Color.FgPrimary.Alpha(0.14),
		border: border, hoverBorder: hoverBorder, pressedBorder: hoverBorder,
		fg: t.Color.FgSecondary,
	})
	return b, glyph
}

func headerPlainIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	b, glyph := headerPlainIconButtonBase(c, label)
	b.Children(func() {
		remixicon.Icon(c, icon, glyph, tokens(c).Color.FgSecondary, b)
	})
	return b
}

func headerRefreshIconButton(c *ui.Context, label string, active bool) ui.Element {
	b, glyph := headerPlainIconButtonBase(c, label)
	angle := spinRefreshAngle(c, b, active)
	b.Children(func() {
		if angle != 0 {
			components.Icon(c, remixicon.RefreshCw).Size(glyph, glyph).TextColor(tokens(c).Color.FgSecondary).Role(ui.RoleNone).Rotate(angle)
			return
		}
		remixicon.Icon(c, remixicon.RefreshCw, glyph, tokens(c).Color.FgSecondary, b)
	})
	return b
}

func headerDangerIconButton(c *ui.Context, icon func() *ui.SVG, label string) ui.Element {
	t, theme := tokens(c), c.Theme()
	sz, rad, danger := headerControlSize(c), max(t.Radius.SM, t.Radius.Control-2), t.State.Danger
	border, hoverBorder := danger.Alpha(.30), danger.Alpha(.55)
	if c.Preferences().HighContrast {
		border, hoverBorder = danger, danger
	}
	return cardSquareIconButtonR(c, icon, label, cardSquareButtonStyle{
		size: sz, rad: rad, iconSize: 13,
		bg: theme.Surface.Mix(danger, .10), hoverBg: theme.Surface.Mix(danger, .18), pressedBg: theme.Surface.Mix(danger, .26),
		border: border, hoverBorder: hoverBorder, pressedBorder: danger,
		fg: danger, hoverFg: danger,
	})
}

func headerPrimaryCTAButton(c *ui.Context, icon func() *ui.SVG, visibleLabel, accessibleLabel string) ui.Element {
	m := tactileButtonMetricsFor(c, sizeMD)
	a11y := accessibleLabel
	if a11y == "" {
		a11y = visibleLabel
	}
	b := ui.ButtonBase(c).Height(m.Height).Shrink(0).
		AlignSelf(ui.Center).AlignItems(ui.Center).Justify(ui.Center).Label(a11y)
	applyButtonOpticalPaddingWithMetrics(b, m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	fg, _, _, _ := applyTactileButtonMaterial(c, b, tactilePrimaryTokens(c.Theme().Dark), m)
	b.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(m.IconGap).Children(func() {
			if icon != nil {
				remixicon.Icon(c, icon, m.IconSize, fg, b)
			}
			ui.Text(c, visibleLabel).FontSize(m.LabelSize).FontWeight(600).SingleLine().TextColor(fg)
		})
	})
	if accessibleLabel != "" && accessibleLabel != visibleLabel {
		studioTooltip(c, b, accessibleLabel)
	}
	return b
}
