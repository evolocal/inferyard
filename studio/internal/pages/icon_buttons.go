package pages

import (
	"inferyard/studio/internal/design"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func resolvedHoverBg(c s.Color) s.Color {
	if !c.IsSet() || c.A == 0 {
		return s.Transparent
	}
	return c
}

func hoverPressColor(_ ui.Element, rest, _, _ s.Color, _ bool) s.Color {
	return rest
}

func applyHoverPressBg(el ui.Element, rest, hover, pressed s.Color, disabled bool) ui.Element {
	restBg := resolvedHoverBg(rest)
	if disabled {
		return el.Style(s.Background(restBg))
	}
	attrs := []s.Attr{s.Background(restBg)}
	if hover.IsSet() && hover.A > 0 {
		attrs = append(attrs, s.Hover(s.Background(hover)))
	}
	if pressed.IsSet() && pressed.A > 0 {
		attrs = append(attrs, s.Pressed(s.Background(pressed)))
	}
	attrs = append(attrs, s.Disabled(s.Background(restBg)))
	return el.Style(attrs...)
}

func squareIconButtonSize() float32 {
	return design.TactileButtonMetricsFor(design.SizeMD).Height
}

func studioSquareIconButtonRender(label string, vt design.TactileVariantTokens, renderIcon func(b ui.Element, fg s.Color)) ui.Element {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	b := ui.ButtonBase().Style(s.Width(m.Height), s.Height(m.Height), s.NoShrink(true), s.AlignSelf(s.Center), s.Align(s.Center), s.Justify(s.Center))
	if label != "" {
		b.Label(label)
		design.Tooltip(b, label)
	}
	fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
	renderIcon(b, fg)
	return b
}

func studioSquareIconButton(icon func() *ui.SVG, label string, vt design.TactileVariantTokens) ui.Element {
	return studioSquareIconButtonRender(label, vt, func(b ui.Element, fg s.Color) {
		b.Children(func() {
			design.Icon(icon).Style(s.Width(14), s.Height(14), s.NoShrink(true), s.TextColor(fg)).Role(ui.RoleNone)
		})
	})
}

func neutralTactileIconFace() design.TactileVariantTokens {
	c := ui.Current()
	return design.TactileSecondaryTokens(c.Theme().Dark)
}

func outlineIconButton(icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(icon, label, neutralTactileIconFace())
}

func primaryIconButton(icon func() *ui.SVG, label string) ui.Element {
	c := ui.Current()
	return studioSquareIconButton(icon, label, design.TactilePrimaryTokens(c.Theme().Dark))
}

func dangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(icon, label, quietDangerButtonTokens(.10, .18, .45, .62))
}

type cardSquareButtonStyle struct {
	size, rad, iconSize                float32
	bg, hoverBg, pressedBg             s.Color
	border, hoverBorder, pressedBorder s.Color
	fg, hoverFg                        s.Color
}

func cardSquareIconButtonR(icon func() *ui.SVG, label string, st cardSquareButtonStyle) ui.Element {
	attrs := []s.Attr{
		s.Width(st.size), s.Height(st.size), s.NoShrink(true), s.Radius(st.rad),
		s.AlignSelf(s.Center), s.Align(s.Center), s.Justify(s.Center),
		s.Background(resolvedHoverBg(st.bg)), s.BorderWidth(1), s.BorderColor(resolvedHoverBg(st.border)), s.TextColor(st.fg),
	}
	if st.hoverFg.IsSet() && st.hoverFg.A > 0 {
		attrs = append(attrs, s.Hover(s.TextColor(st.hoverFg)), s.Pressed(s.TextColor(st.hoverFg)), s.Disabled(s.TextColor(st.fg)))
	}
	b := ui.ButtonBase().Style(attrs...)
	if label != "" {
		b.Label(label)
		design.Tooltip(b, label)
	}
	design.ApplyDeferredButtonFace(b, st.rad, st.hoverBg, st.pressedBg, st.hoverBorder, st.pressedBorder)
	if icon != nil {
		b.Children(func() {
			design.Icon(icon).Style(s.Width(st.iconSize), s.Height(st.iconSize), s.NoShrink(true), s.TextColor(st.fg)).Role(ui.RoleNone)
		})
	}
	return b
}

func cardSquareIconButton(icon func() *ui.SVG, label string, st cardSquareButtonStyle) ui.Element {
	st.size = squareIconButtonSize()
	st.rad = design.TokensOf().Radius.SM
	return cardSquareIconButtonR(icon, label, st)
}

func cardPrimaryIconButton(icon func() *ui.SVG, label string) ui.Element {
	c := ui.Current()
	t := design.TokensOf()
	bg, border, fg := t.Color.AccentSubtleBg, t.Color.Accent.Alpha(.28), t.Color.Accent
	if c.Theme().Dark {
		bg, border, fg = t.Color.Accent.Alpha(.16), t.Color.Accent.Alpha(.42), t.Color.Accent.Mix(t.Color.FgPrimary, .42)
	}
	if c.Preferences().HighContrast {
		border, fg = t.Color.Accent, t.Color.FgPrimary
	}
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: bg, hoverBg: t.Color.Accent, pressedBg: t.Color.AccentPressed,
		border: border, hoverBorder: t.Color.Accent, pressedBorder: t.Color.AccentPressed,
		fg: fg, hoverFg: t.Color.FgOnAccent,
	})
}

func cardGhostIconButton(icon func() *ui.SVG, label string) ui.Element {
	c := ui.Current()
	t := design.TokensOf()
	transparent := s.RGBA(0, 0, 0, 0)
	border := transparent
	if c.Preferences().HighContrast {
		border = t.Color.BorderDefault
	}
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: border, hoverBorder: t.Color.BorderDefault, pressedBorder: t.Color.BorderStrong,
		fg: t.Color.FgSecondary, hoverFg: t.Color.FgPrimary,
	})
}

func cardDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	c := ui.Current()
	t, theme := design.TokensOf(), c.Theme()
	danger := t.State.Danger
	transparent := s.RGBA(0, 0, 0, 0)
	fg, border, hoverBorder := t.Color.FgSecondary, transparent, danger.Alpha(.42)
	if c.Preferences().HighContrast {
		fg, border, hoverBorder = danger, danger, danger
	}
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: transparent, hoverBg: theme.Surface.Mix(danger, .14), pressedBg: theme.Surface.Mix(danger, .24),
		border: border, hoverBorder: hoverBorder, pressedBorder: danger.Alpha(.65),
		fg: fg, hoverFg: danger,
	})
}

func cardActiveDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	c := ui.Current()
	t, theme := design.TokensOf(), c.Theme()
	danger := t.State.Danger
	pressedBg := danger.Mix(theme.Text, .14)
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 13, bg: theme.Surface.Mix(danger, .10), hoverBg: danger, pressedBg: pressedBg,
		border: danger.Alpha(.34), hoverBorder: danger, pressedBorder: pressedBg,
		fg: danger, hoverFg: solidContrastFg(danger),
	})
}

func compactPaginationIconButton(icon func() *ui.SVG, label string) ui.Element {
	t := design.TokensOf()
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: t.Color.Surface, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: t.Color.BorderDefault, hoverBorder: t.Color.BorderStrong, pressedBorder: t.Color.BorderStrong,
		fg: t.Color.FgPrimary, hoverFg: t.Color.FgPrimary,
	})
}

func renderRefreshGlyph(b ui.Element, size float32, fg s.Color, active bool) {
	if active {
		svg := remixicon.RefreshCw()
		const periodMs int64 = 600
		ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true)).Role(ui.RoleNone).Draw(func(p *ui.Painter, r ui.Rect) {
			if svg == nil || r.W <= 0 || r.H <= 0 {
				return
			}
			drawColor := fg
			if !drawColor.IsSet() || drawColor.A == 0 {
				drawColor = p.Theme().Text
			} else {
				drawColor = p.Theme().Resolve(drawColor)
			}
			if p.ReduceMotion() || design.MotionInstant() {
				p.Icon(svg, r, drawColor)
				return
			}
			p.RepaintNext()
			ms := p.Now().UnixMilli() % periodMs
			if ms < 0 {
				ms += periodMs
			}
			angle := float32(ms) / float32(periodMs) * 360
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			p.Transform(ui.Rotation(angle).Around(cx, cy), func() {
				p.Icon(svg, r, drawColor)
			})
		})
		return
	}
	design.Icon(remixicon.RefreshCw).Style(s.Width(size), s.Height(size), s.NoShrink(true), s.TextColor(fg)).Role(ui.RoleNone)
}

func refreshIconButton(label string, active bool) ui.Element {
	return studioSquareIconButtonRender(label, neutralTactileIconFace(), func(b ui.Element, fg s.Color) {
		b.Children(func() {
			renderRefreshGlyph(b, 14, fg, active)
		})
	})
}

func iconButtonWithTooltip(tip string, render func() ui.Element) ui.Element {
	return design.WithDisabledTooltip(tip, render)
}

func headerControlSize() float32 { return squareIconButtonSize() }
func headerIconSize() float32    { c := ui.Current(); return max(float32(15), c.Theme().Rem(1.25)) }

func headerHeading(title string) ui.Element {
	t := design.TokensOf()
	el := ui.Text(title).Style(s.FontWeight(600), s.FontSize(t.Type.HeaderTitle), s.TextColor(t.Color.FgPrimary), s.SingleLine(true), s.MinWidth(0)).Role(ui.RoleHeading).Level(1).TruncateMiddle()
	design.TooltipIfTruncated(el, title, title, t.Type.HeaderTitle, true)
	return el
}

func headerActionDivider() {
	t := design.TokensOf()
	ui.Box().Style(s.Width(1), s.Height(16), s.NoShrink(true), s.AlignSelf(s.Center), s.Background(t.Color.BorderSubtle), s.Margin(0, t.Space.Rel.Atomic, 0, t.Space.Rel.Atomic))
}

func headerPlainIconButtonBase(label string) (ui.Element, float32) {
	c := ui.Current()
	t := design.TokensOf()
	sz, glyph, rad := headerControlSize(), headerIconSize(), max(t.Radius.SM, t.Radius.Control-2)
	transparent := s.RGBA(0, 0, 0, 0)
	border, hoverBorder := transparent, transparent
	if c.Preferences().HighContrast {
		border, hoverBorder = t.Color.BorderDefault, t.Color.BorderStrong
	}
	b := cardSquareIconButtonR(nil, label, cardSquareButtonStyle{
		size: sz, rad: rad, iconSize: glyph,
		bg: transparent, hoverBg: t.Color.FgPrimary.Alpha(0.08), pressedBg: t.Color.FgPrimary.Alpha(0.14),
		border: border, hoverBorder: hoverBorder, pressedBorder: hoverBorder,
		fg: t.Color.FgSecondary,
	})
	return b, glyph
}

func headerPlainIconButton(icon func() *ui.SVG, label string) ui.Element {
	b, glyph := headerPlainIconButtonBase(label)
	b.Children(func() {
		design.Icon(icon).Style(s.Width(glyph), s.Height(glyph), s.NoShrink(true), s.TextColor(design.TokensOf().Color.FgSecondary)).Role(ui.RoleNone)
	})
	return b
}

func headerRefreshIconButton(label string, active bool) ui.Element {
	b, glyph := headerPlainIconButtonBase(label)
	b.Children(func() {
		renderRefreshGlyph(b, glyph, design.TokensOf().Color.FgSecondary, active)
	})
	return b
}

func headerDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	t, theme := design.TokensOf(), currentTheme()
	sz, rad, danger := headerControlSize(), max(t.Radius.SM, t.Radius.Control-2), t.State.Danger
	border, hoverBorder := danger.Alpha(.30), danger.Alpha(.55)
	if currentPreferences().HighContrast {
		border, hoverBorder = danger, danger
	}
	return cardSquareIconButtonR(icon, label, cardSquareButtonStyle{
		size: sz, rad: rad, iconSize: 13,
		bg: theme.Surface.Mix(danger, .10), hoverBg: theme.Surface.Mix(danger, .18), pressedBg: theme.Surface.Mix(danger, .26),
		border: border, hoverBorder: hoverBorder, pressedBorder: danger,
		fg: danger, hoverFg: danger,
	})
}

func headerPrimaryCTAButton(icon func() *ui.SVG, visibleLabel, accessibleLabel string) ui.Element {
	c := ui.Current()
	m := design.TactileButtonMetricsFor(design.SizeMD)
	a11y := accessibleLabel
	if a11y == "" {
		a11y = visibleLabel
	}
	b := ui.ButtonBase().Style(s.Height(m.Height), s.NoShrink(true), s.AlignSelf(s.Center), s.Align(s.Center), s.Justify(s.Center)).Label(a11y)
	applyButtonOpticalPaddingWithMetrics(b, m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	fg, _, _, _ := applyTactileButtonMaterial(b, design.TactilePrimaryTokens(c.Theme().Dark), m)
	b.Children(func() {
		ui.Row().Style(s.Align(s.Center), s.Gap(m.IconGap)).Children(func() {
			if icon != nil {
				design.Icon(icon).Style(s.Width(m.IconSize), s.Height(m.IconSize), s.NoShrink(true), s.TextColor(fg)).Role(ui.RoleNone)
			}
			ui.Text(visibleLabel).Style(s.FontSize(m.LabelSize), s.FontWeight(600), s.SingleLine(true), s.TextColor(fg))
		})
	})
	if accessibleLabel != "" && accessibleLabel != visibleLabel {
		design.Tooltip(b, accessibleLabel)
	}
	return b
}
