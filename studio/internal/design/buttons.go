package design

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const TactileButtonMaterialRefHeight = float32(56)

type (
	TactileShadowLayer struct {
		X, Y, Blur, Spread float32
		Color              s.Color
	}
	TactileMaterialState struct {
		FaceFrom, FaceTo, Edge, Label s.Color
		Inset, Drop                   [2]TactileShadowLayer
		PressY                        float32
	}
	TactileVariantTokens struct {
		Rest, Hover, Pressed                        TactileMaterialState
		LabelShadow                                 s.Color
		Underline, UnderlineHover, UnderlinePressed s.Color
		IsText                                      bool
	}
	TactileButtonMetrics struct {
		LabelSize, U, Height, PaddingX, IconPaddingX, IconGap, Radius, Border, IconSize float32
		PressOffsetY, TextShadowY, ArrowSize, ArrowGap, ArrowNudgeX                     float32
		UnderlineThickness, UnderlineOffset                                             float32
	}
)

func (l TactileShadowLayer) Scaled(u float32) TactileShadowLayer {
	return TactileShadowLayer{l.X * u, l.Y * u, l.Blur * u, l.Spread * u, l.Color}
}

func buildFlatVariantTokens(restBg, hovBg, prsBg, restEdge, hovEdge, prsEdge, restLabel, hovLabel, prsLabel s.Color) TactileVariantTokens {
	return TactileVariantTokens{
		Rest:    TactileMaterialState{FaceFrom: restBg, FaceTo: restBg, Edge: restEdge, Label: restLabel},
		Hover:   TactileMaterialState{FaceFrom: hovBg, FaceTo: hovBg, Edge: hovEdge, Label: hovLabel},
		Pressed: TactileMaterialState{FaceFrom: prsBg, FaceTo: prsBg, Edge: prsEdge, Label: prsLabel, PressY: 1},
	}
}

func TactilePrimaryTokens(dark bool) TactileVariantTokens {
	p := PaletteFor(dark)
	return TactileSolidVariantTokens(p.Accent, p.AccentHover, p.AccentPressed, p.AccentText, dark)
}
func TactileSecondaryTokens(dark bool) TactileVariantTokens {
	p := PaletteFor(dark)
	b := p.Buttons
	prsBdr := b.SecondaryBorderHover.Mix(p.Text, pick(dark, float32(.14), float32(.12)))
	restLbl := p.Text.Mix(p.Muted, pick(dark, float32(.10), float32(.12)))
	return buildFlatVariantTokens(b.SecondaryBg, b.SecondaryHover, b.SecondaryPressed, b.SecondaryBorder, b.SecondaryBorderHover, prsBdr, restLbl, p.Text, p.Text)
}
func TactileTertiaryTokens(dark bool) TactileVariantTokens {
	p := PaletteFor(dark)
	prsBdr := p.BorderStrong.Mix(p.Text, pick(dark, float32(.14), float32(.12)))
	return buildFlatVariantTokens(s.Transparent, p.SurfaceHover, p.SurfacePressed, p.Border, p.BorderStrong, prsBdr, p.Text.Mix(p.Muted, .30), p.Text, p.Text)
}
func TactileGhostTokens(dark bool) TactileVariantTokens {
	p := PaletteFor(dark)
	return TactileVariantTokens{
		Rest:    TactileMaterialState{Label: p.Muted},
		Hover:   TactileMaterialState{FaceFrom: p.SurfaceHover, FaceTo: p.SurfaceHover, Label: p.Text},
		Pressed: TactileMaterialState{FaceFrom: p.SurfacePressed, FaceTo: p.SurfacePressed, Label: p.Text, PressY: 1},
	}
}
func TactileTextTokens(dark bool) TactileVariantTokens {
	p := PaletteFor(dark)
	return TactileVariantTokens{
		IsText: true, Underline: p.Muted.Alpha(.38), UnderlineHover: p.Text.Alpha(.75), UnderlinePressed: p.Text.Alpha(.90),
		Rest:    TactileMaterialState{Label: p.Muted},
		Hover:   TactileMaterialState{Label: p.Text.Mix(p.Muted, .20)},
		Pressed: TactileMaterialState{Label: p.Text, PressY: 1},
	}
}

func TactileButtonTokensFor(variant ButtonVariant, dark bool) TactileVariantTokens {
	switch variant {
	case ButtonPrimary:
		return TactilePrimaryTokens(dark)
	case ButtonOutline:
		return TactileTertiaryTokens(dark)
	case ButtonGhost:
		return TactileGhostTokens(dark)
	case ButtonLink:
		return TactileTextTokens(dark)
	default:
		return TactileSecondaryTokens(dark)
	}
}

func TactileSolidVariantTokens(restBg, hoverBg, pressedBg, fg s.Color, dark bool) TactileVariantTokens {
	_ = dark
	return buildFlatVariantTokens(
		restBg, hoverBg, pressedBg,
		restBg.Mix(s.Hex("#000000"), .12), hoverBg.Mix(s.Hex("#000000"), .12), pressedBg.Mix(s.Hex("#000000"), .16),
		fg, fg, fg,
	)
}

func TactileLightTintedTokens(restBg, hoverBg, pressedBg, restEdge, hoverEdge, pressedEdge, fg s.Color, dark bool) TactileVariantTokens {
	_ = dark
	return buildFlatVariantTokens(restBg, hoverBg, pressedBg, restEdge, hoverEdge, pressedEdge, fg, fg, fg)
}

func HighContrastVariantTokens(vt TactileVariantTokens) TactileVariantTokens {
	t := TokensOf()
	vt.Rest.Inset, vt.Rest.Drop = [2]TactileShadowLayer{}, [2]TactileShadowLayer{}
	vt.Hover.Inset, vt.Hover.Drop = [2]TactileShadowLayer{}, [2]TactileShadowLayer{}
	vt.Pressed.Inset, vt.Pressed.Drop = [2]TactileShadowLayer{}, [2]TactileShadowLayer{}
	if vt.IsText {
		vt.Rest.Label, vt.Hover.Label, vt.Pressed.Label = t.Color.FgPrimary, t.Color.FgPrimary, t.Color.FgPrimary
		vt.Underline, vt.UnderlineHover, vt.UnderlinePressed = t.Color.FgPrimary, t.Color.FgPrimary, t.Color.FgPrimary
	} else {
		if vt.Rest.Edge.A == 0 {
			vt.Rest.Edge = t.Color.BorderDefault
		}
		vt.Hover.Edge, vt.Pressed.Edge = t.Color.FgPrimary, t.Color.FgPrimary
	}
	return vt
}

func TactileButtonMetricsFor(size ControlSize) TactileButtonMetrics {
	c, t := ui.Current(), TokensOf()
	m := TactileButtonMetrics{
		Border: 1, PressOffsetY: 1, TextShadowY: -1, ArrowGap: t.Space.Rel.Atomic, ArrowNudgeX: 2,
		UnderlineThickness: 1, UnderlineOffset: 2, IconGap: t.Space.Rel.Atomic, Radius: t.Radius.SM,
	}
	switch size {
	case SizeSM:
		m.LabelSize = c.Theme().Rem(0.92)
		m.Height = max(t.Control.XS, float32(math.Ceil(float64(m.LabelSize+10))))
		m.PaddingX, m.IconPaddingX, m.IconSize, m.ArrowSize = t.Space.Inset.ControlCompact, t.Space.Inset.ControlCompact, 13, 12
	case SizeLG:
		m.LabelSize = t.Type.Body
		m.Height = max(t.Control.MD, float32(math.Ceil(float64(m.LabelSize+16))))
		m.PaddingX, m.IconPaddingX, m.IconGap, m.Radius, m.IconSize, m.ArrowSize, m.ArrowNudgeX = t.Space.Inset.ControlLargeX, t.Space.Inset.ControlX, t.Space.Rel.Tight, t.Radius.Control, 14, 14, 2.5
	default:
		m.LabelSize = t.Type.Caption
		m.Height = max(t.Control.SM, float32(math.Ceil(float64(m.LabelSize+14))))
		m.PaddingX, m.IconPaddingX, m.IconSize, m.ArrowSize = t.Space.Inset.ControlX, t.Space.Inset.ControlCompact, 14, 13
	}
	m.U = m.Height / TactileButtonMaterialRefHeight
	return m
}

func ScaledButtonDuration(d time.Duration) time.Duration { return MotionDuration(d) }
func tactileColor(c s.Color) s.Color                     { return pick(c.IsSet(), c, s.Transparent) }

func ApplyTactileButtonMaterial(b ui.Element, vt TactileVariantTokens, m TactileButtonMetrics) (labelColor, underlineColor s.Color, hovered, pressed bool) {
	c := ui.Current()
	hc := c != nil && ui.Untrack(func() bool { return c.Preferences().HighContrast })
	if hc {
		vt = HighContrastVariantTokens(vt)
	}
	textShadow := pick(vt.LabelShadow.A > 0 && !hc, ui.TextShadow(0, m.TextShadowY, 0, vt.LabelShadow), ui.TextShadow(0, 0, 0, s.Transparent))
	hasShadows := false
	if !vt.IsText {
		for _, st := range [3]TactileMaterialState{vt.Rest, vt.Hover, vt.Pressed} {
			for _, sh := range append(st.Inset[:], st.Drop[:]...) {
				if sh.Color.IsSet() && sh.Color.A > 0 {
					hasShadows = true
				}
			}
		}
	}
	stateAttrs := func(st TactileMaterialState) s.Attr {
		base := s.Of(s.TextColor(tactileColor(st.Label)), s.Y(st.PressY*m.PressOffsetY))
		if vt.IsText {
			return base
		}
		sh := s.Shadow(s.BoxShadow{})
		if hasShadows {
			out := make([]s.BoxShadow, 0, 4)
			for _, in := range st.Inset {
				sc := in.Scaled(m.U)
				out = append(out, s.BoxShadow{X: sc.X, Y: sc.Y, Blur: sc.Blur, Spread: sc.Spread, Color: tactileColor(sc.Color), Inset: true})
			}
			for _, dr := range st.Drop {
				sc := dr.Scaled(m.U)
				out = append(out, s.BoxShadow{X: sc.X, Y: sc.Y, Blur: sc.Blur, Spread: sc.Spread, Color: tactileColor(sc.Color)})
			}
			sh = s.Shadow(out)
		}
		fillAttr := s.Background(tactileColor(st.FaceFrom))
		if st.FaceFrom != st.FaceTo {
			fillAttr = ui.GradientFill(ui.LinearGradient{From: tactileColor(st.FaceFrom), To: tactileColor(st.FaceTo), Angle: 180})
		}
		return s.Of(base, fillAttr, s.BorderWidth(m.Border), s.BorderColor(tactileColor(st.Edge)), sh)
	}
	rest := stateAttrs(vt.Rest)
	attrs := []s.Attr{s.Radius(m.Radius), textShadow, s.Background(s.Transparent)}
	if vt.IsText {
		attrs = append(attrs, s.BorderWidth(0), s.BorderColor(s.Transparent), s.Shadow(s.BoxShadow{}))
	}
	attrs = append(attrs, rest, s.Hover(stateAttrs(vt.Hover)), s.Pressed(stateAttrs(vt.Pressed)), s.Disabled(rest))
	if !MotionInstant() {
		attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: ScaledButtonDuration(pick(vt.IsText, ButtonColorDuration, ButtonShadowDuration)), Ease: MotionEaseOut}, Colors: true, Shadow: hasShadows, Pose: true}))
	}
	b.Style(attrs...)
	return vt.Rest.Label, pick(vt.IsText, vt.Underline, s.Color{}), false, false
}

func ButtonTransition(withPose bool) s.Attr {
	if MotionInstant() {
		return s.Attr{}
	}
	return ui.Animate(&ui.Transition{
		Animation: ui.Animation{Duration: ScaledButtonDuration(ButtonColorDuration), Ease: MotionEaseOut},
		Colors:    true,
		Pose:      withPose,
	})
}

func ApplyDeferredButtonFace(b ui.Element, rad float32, hoverBg, pressedBg, hoverBorder, pressedBorder s.Color) {
	var hovAttrs, prsAttrs []s.Attr
	if hoverBg.IsSet() && hoverBg.A > 0 {
		hovAttrs = append(hovAttrs, s.Background(hoverBg))
	}
	if hoverBorder.IsSet() && hoverBorder.A > 0 {
		hovAttrs = append(hovAttrs, s.BorderColor(hoverBorder))
	}
	if pressedBg.IsSet() && pressedBg.A > 0 {
		prsAttrs = append(prsAttrs, s.Background(pressedBg))
	}
	if pressedBorder.IsSet() && pressedBorder.A > 0 {
		prsAttrs = append(prsAttrs, s.BorderColor(pressedBorder))
	}
	prsAttrs = append(prsAttrs, s.Y(1))
	attrs := []s.Attr{s.Radius(rad), s.Y(0)}
	if len(hovAttrs) > 0 {
		attrs = append(attrs, s.Hover(hovAttrs...))
	}
	attrs = append(attrs, s.Pressed(prsAttrs...), s.Disabled(s.Y(0)))
	if tr := ButtonTransition(true); tr != (s.Attr{}) {
		attrs = append(attrs, tr)
	}
	b.Style(attrs...)
}
