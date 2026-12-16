package design

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

const TactileButtonMaterialRefHeight = float32(56)

type TactileButtonMetrics struct {
	LabelSize, U, Height, PaddingX, IconPaddingX, IconGap, Radius, Border, IconSize float32
	PressOffsetY, TextShadowY, ArrowSize, ArrowGap, ArrowNudgeX                     float32
	UnderlineThickness, UnderlineOffset                                             float32
}

func TactileButtonMetricsFor(c *ui.Context, size ControlSize) TactileButtonMetrics {
	t := TokensOf(c)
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

func ScaledButtonDuration(c *ui.Context, d time.Duration) time.Duration {
	return MotionDuration(c, d)
}

func ApplyTactileButtonMaterial(c *ui.Context, b ui.Element, vt TactileVariantTokens, m TactileButtonMetrics) (labelColor, underlineColor ui.Color, hovered, pressed bool) {
	if c.Preferences().HighContrast {
		vt = HighContrastVariantTokens(c, vt)
	}
	disabled := b.IsDisabled()
	pressed = !disabled && b.Pressed()
	hovered = !disabled && !pressed && b.Hovered()

	target, targetUnderline := vt.Rest, vt.Underline
	switch {
	case pressed:
		target, targetUnderline = vt.Pressed, vt.UnderlinePressed
	case hovered:
		target, targetUnderline = vt.Hover, vt.UnderlineHover
	}

	colorAnim := ui.Animation{Duration: ScaledButtonDuration(c, ButtonColorDuration), Ease: MotionEaseOut}
	transformAnim := ui.Animation{Duration: ScaledButtonDuration(c, ButtonTransformDuration), Ease: MotionEaseOut}

	gradFrom := b.AnimateColor("tactile-grad-from", target.FaceFrom, colorAnim)
	gradTo := b.AnimateColor("tactile-grad-to", target.FaceTo, colorAnim)
	edgeColor := b.AnimateColor("tactile-edge", target.Edge, colorAnim)
	labelColor = b.AnimateColor("tactile-label", target.Label, colorAnim)
	if vt.IsText {
		underlineColor = b.AnimateColor("tactile-underline", targetUnderline, colorAnim)
	}
	pressY := b.AnimateTo("tactile-press-y", target.PressY*m.PressOffsetY, transformAnim)

	b.Radius(m.Radius).TextColor(labelColor)
	if vt.LabelShadow.A > 0 && !c.Preferences().HighContrast {
		b.TextShadow(0, m.TextShadowY, 0, vt.LabelShadow)
	} else {
		b.TextShadow(0, 0, 0, ui.Color{})
	}
	if pressY != 0 {
		b.Translate(0, pressY)
	}

	if vt.IsText {
		b.Background(ui.Color{}).Border(0, ui.Color{}).NoShadow()
		return labelColor, underlineColor, hovered, pressed
	}

	b.LinearGradient(ui.LinearGradient{From: gradFrom, To: gradTo, Angle: 180})
	b.Border(m.Border, edgeColor)
	b.NoShadow()
	for _, in := range target.Inset {
		s := in.Scaled(m.U)
		b.InsetShadow(s.X, s.Y, s.Blur, s.Spread, s.Color)
	}
	for _, dr := range target.Drop {
		s := dr.Scaled(m.U)
		b.Shadow(s.X, s.Y, s.Blur, s.Spread, s.Color)
	}
	b.Transition(ui.ElementTransition{
		Duration: ScaledButtonDuration(c, ButtonShadowDuration),
		Ease:     MotionEaseOut,
		Shadows:  true,
	})
	return labelColor, underlineColor, hovered, pressed
}

func ApplyDeferredButtonFace(b ui.Element, rad float32, hoverBg, pressedBg, hoverBorder, pressedBorder ui.Color) {
	var faceBg, faceBorder ui.Color
	resolved := false
	b.Draw(func(p *ui.Painter, r ui.Rect) {
		if !resolved {
			resolved = true
			if b.Valid() && !b.IsDisabled() {
				switch {
				case b.Pressed():
					faceBg, faceBorder = pressedBg, pressedBorder
				case b.Hovered():
					faceBg, faceBorder = hoverBg, hoverBorder
				}
			}
		}
		if faceBg.A > 0 {
			p.Fill(r, faceBg, rad)
		}
		if faceBorder.A > 0 {
			inset := ui.Rect{X: r.X + 0.5, Y: r.Y + 0.5, W: max(0, r.W-1), H: max(0, r.H-1)}
			p.Stroke(inset, faceBorder, max(0, rad-0.5), 1)
		}
	})
}
