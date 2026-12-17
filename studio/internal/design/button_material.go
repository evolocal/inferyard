package design

import (
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const TactileButtonMaterialRefHeight = float32(56)

type TactileButtonMetrics struct {
	LabelSize, U, Height, PaddingX, IconPaddingX, IconGap, Radius, Border, IconSize float32
	PressOffsetY, TextShadowY, ArrowSize, ArrowGap, ArrowNudgeX                     float32
	UnderlineThickness, UnderlineOffset                                             float32
}

func TactileButtonMetricsFor(size ControlSize) TactileButtonMetrics {
	c := ui.Current()
	t := TokensOf()
	switch size {
	case SizeSM:
		labelSize := c.Theme().Rem(0.92)
		height := max(t.Control.XS, float32(math.Ceil(float64(labelSize+10))))
		return TactileButtonMetrics{
			LabelSize:          labelSize,
			U:                  height / TactileButtonMaterialRefHeight,
			Height:             height,
			PaddingX:           t.Space.Inset.ControlCompact,
			IconPaddingX:       t.Space.Inset.ControlCompact,
			IconGap:            t.Space.Rel.Atomic,
			Radius:             t.Radius.SM,
			Border:             1,
			IconSize:           13,
			PressOffsetY:       1,
			TextShadowY:        -1,
			ArrowSize:          12,
			ArrowGap:           t.Space.Rel.Atomic,
			ArrowNudgeX:        2,
			UnderlineThickness: 1,
			UnderlineOffset:    2,
		}
	case SizeLG:
		labelSize := t.Type.Body
		height := max(t.Control.MD, float32(math.Ceil(float64(labelSize+16))))
		return TactileButtonMetrics{
			LabelSize:          labelSize,
			U:                  height / TactileButtonMaterialRefHeight,
			Height:             height,
			PaddingX:           t.Space.Inset.ControlLargeX,
			IconPaddingX:       t.Space.Inset.ControlX,
			IconGap:            t.Space.Rel.Tight,
			Radius:             t.Radius.Control,
			Border:             1,
			IconSize:           14,
			PressOffsetY:       1,
			TextShadowY:        -1,
			ArrowSize:          14,
			ArrowGap:           t.Space.Rel.Atomic,
			ArrowNudgeX:        2.5,
			UnderlineThickness: 1,
			UnderlineOffset:    2,
		}
	default:
		labelSize := t.Type.Caption
		height := max(t.Control.SM, float32(math.Ceil(float64(labelSize+14))))
		return TactileButtonMetrics{
			LabelSize:          labelSize,
			U:                  height / TactileButtonMaterialRefHeight,
			Height:             height,
			PaddingX:           t.Space.Inset.ControlX,
			IconPaddingX:       t.Space.Inset.ControlCompact,
			IconGap:            t.Space.Rel.Atomic,
			Radius:             t.Radius.SM,
			Border:             1,
			IconSize:           14,
			PressOffsetY:       1,
			TextShadowY:        -1,
			ArrowSize:          13,
			ArrowGap:           t.Space.Rel.Atomic,
			ArrowNudgeX:        2,
			UnderlineThickness: 1,
			UnderlineOffset:    2,
		}
	}
}

func ScaledButtonDuration(d time.Duration) time.Duration {
	return MotionDuration(d)
}

func tactileColor(c style.Color) style.Color {
	if !c.IsSet() {
		return style.Transparent
	}
	return c
}

func tactileStateHasShadows(st TactileMaterialState) bool {
	for _, in := range st.Inset {
		if in.Color.IsSet() && in.Color.A > 0 {
			return true
		}
	}
	for _, dr := range st.Drop {
		if dr.Color.IsSet() && dr.Color.A > 0 {
			return true
		}
	}
	return false
}

func tactileShadows(st TactileMaterialState, u float32) []style.BoxShadow {
	out := make([]style.BoxShadow, 0, len(st.Inset)+len(st.Drop))
	for _, in := range st.Inset {
		sc := in.Scaled(u)
		out = append(out, style.BoxShadow{
			X: sc.X, Y: sc.Y, Blur: sc.Blur, Spread: sc.Spread,
			Color: tactileColor(sc.Color), Inset: true,
		})
	}
	for _, dr := range st.Drop {
		sc := dr.Scaled(u)
		out = append(out, style.BoxShadow{
			X: sc.X, Y: sc.Y, Blur: sc.Blur, Spread: sc.Spread,
			Color: tactileColor(sc.Color),
		})
	}
	return out
}

func ApplyTactileButtonMaterial(b ui.Element, vt TactileVariantTokens, m TactileButtonMetrics) (labelColor, underlineColor style.Color, hovered, pressed bool) {
	c := ui.Current()
	highContrast := c != nil && ui.Untrack(func() bool { return c.Preferences().HighContrast })
	if highContrast {
		vt = HighContrastVariantTokens(vt)
	}

	textShadow := ui.TextShadow(0, 0, 0, style.Transparent)
	if vt.LabelShadow.A > 0 && !highContrast {
		textShadow = ui.TextShadow(0, m.TextShadowY, 0, vt.LabelShadow)
	}

	if vt.IsText {
		stateAttrs := func(st TactileMaterialState) style.Attr {
			return style.Of(
				style.TextColor(tactileColor(st.Label)),
				style.Y(st.PressY*m.PressOffsetY),
			)
		}
		rest := stateAttrs(vt.Rest)
		attrs := []style.Attr{
			style.Radius(m.Radius),
			textShadow,
			style.Background(style.Transparent),
			style.BorderWidth(0),
			style.BorderColor(style.Transparent),
			style.Shadow(style.BoxShadow{}),
			rest,
			style.Hover(stateAttrs(vt.Hover)),
			style.Pressed(stateAttrs(vt.Pressed)),
			style.Disabled(rest),
		}
		if !MotionInstant() {
			attrs = append(attrs, ui.Animate(&ui.Transition{
				Animation: ui.Animation{Duration: ScaledButtonDuration(ButtonColorDuration), Ease: MotionEaseOut},
				Colors:    true,
				Pose:      true,
			}))
		}
		b.Style(attrs...)
		return vt.Rest.Label, vt.Underline, false, false
	}

	hasShadows := tactileStateHasShadows(vt.Rest) || tactileStateHasShadows(vt.Hover) || tactileStateHasShadows(vt.Pressed)
	stateAttrs := func(st TactileMaterialState) style.Attr {
		sh := style.Shadow(style.BoxShadow{})
		if hasShadows {
			sh = style.Shadow(tactileShadows(st, m.U))
		}
		return style.Of(
			style.TextColor(tactileColor(st.Label)),
			style.Y(st.PressY*m.PressOffsetY),
			ui.GradientFill(ui.LinearGradient{
				From:  tactileColor(st.FaceFrom),
				To:    tactileColor(st.FaceTo),
				Angle: 180,
			}),
			style.BorderWidth(m.Border),
			style.BorderColor(tactileColor(st.Edge)),
			sh,
		)
	}
	rest := stateAttrs(vt.Rest)
	attrs := []style.Attr{
		style.Radius(m.Radius),
		textShadow,
		style.Background(style.Transparent),
		rest,
		style.Hover(stateAttrs(vt.Hover)),
		style.Pressed(stateAttrs(vt.Pressed)),
		style.Disabled(rest),
	}
	if !MotionInstant() {
		attrs = append(attrs, ui.Animate(&ui.Transition{
			Animation: ui.Animation{Duration: ScaledButtonDuration(ButtonShadowDuration), Ease: MotionEaseOut},
			Colors:    true,
			Shadow:    true,
			Pose:      true,
		}))
	}
	b.Style(attrs...)
	return vt.Rest.Label, style.Color{}, false, false
}

func ApplyDeferredButtonFace(b ui.Element, rad float32, hoverBg, pressedBg, hoverBorder, pressedBorder style.Color) {
	b.Draw(func(p *ui.Painter, r ui.Rect) {
		var faceBg, faceBorder style.Color
		if !p.Disabled() {
			switch {
			case p.Pressed():
				faceBg, faceBorder = pressedBg, pressedBorder
			case p.Hovered():
				faceBg, faceBorder = hoverBg, hoverBorder
			}
		}
		if faceBg.A > 0 {
			p.Fill(r, faceBg, rad)
		}
		if faceBorder.A > 0 {
			inset := ui.Rect{X: r.X + 0.5, Y: r.Y + 0.5, W: max(0, r.W-1), H: max(0, r.H-1)}
			p.Border(inset, faceBorder, 1, max(0, rad-0.5))
		}
	})
}
