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
	tactileFilledPalette struct {
		restFrom, restTo, hovFrom, hovTo, restEdge, hovEdge, prsEdge s.Color
		restLabel, hovLabel, prsLabel, labelShadow                   s.Color
		topHi, topHiHov, botShade, prsInset, prsPaperLine            s.Color
		contact, contactHov, lift, liftHov                           s.Color
	}
)

func (l TactileShadowLayer) Scaled(u float32) TactileShadowLayer {
	return TactileShadowLayer{l.X * u, l.Y * u, l.Blur * u, l.Spread * u, l.Color}
}

func buildFilledVariantTokens(p tactileFilledPalette) TactileVariantTokens {
	return TactileVariantTokens{
		LabelShadow: p.labelShadow,
		Rest: TactileMaterialState{
			FaceFrom: p.restFrom, FaceTo: p.restFrom, Edge: p.restEdge, Label: p.restLabel,
			Inset: [2]TactileShadowLayer{{Y: 1, Color: p.topHi}, {}},
			Drop:  [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: p.contact}, {}},
		},
		Hover: TactileMaterialState{
			FaceFrom: p.hovFrom, FaceTo: p.hovFrom, Edge: p.hovEdge, Label: p.hovLabel,
			Inset: [2]TactileShadowLayer{{Y: 1, Color: p.topHiHov}, {}},
			Drop:  [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: p.contactHov}, {}},
		},
		Pressed: TactileMaterialState{
			FaceFrom: p.restTo, FaceTo: p.restTo, Edge: p.prsEdge, Label: p.prsLabel,
			Inset:  [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: p.prsInset}, {}},
			Drop:   [2]TactileShadowLayer{},
			PressY: 1,
		},
	}
}

func buildFlatVariantTokens(restBg, hovBg, prsBg, restEdge, hovEdge, prsEdge, restLabel, hovLabel, prsLabel s.Color) TactileVariantTokens {
	return TactileVariantTokens{
		Rest:    TactileMaterialState{FaceFrom: restBg, FaceTo: restBg, Edge: restEdge, Label: restLabel},
		Hover:   TactileMaterialState{FaceFrom: hovBg, FaceTo: hovBg, Edge: hovEdge, Label: hovLabel},
		Pressed: TactileMaterialState{FaceFrom: prsBg, FaceTo: prsBg, Edge: prsEdge, Label: prsLabel, PressY: 1},
	}
}

var (
	tactileSecondaryTable = [2]TactileVariantTokens{
		buildFlatVariantTokens(
			s.Hex("#FFFFFF"), s.Hex("#F4F6FA"), s.Hex("#EAEEF5"),
			s.RGBA(15, 23, 42, .12), s.RGBA(15, 23, 42, .20), s.RGBA(15, 23, 42, .24),
			s.Hex("#1F2937"), s.Hex("#111827"), s.Hex("#111827"),
		),
		buildFlatVariantTokens(
			s.Hex("#262B35"), s.Hex("#2F3542"), s.Hex("#384050"),
			s.RGBA(255, 255, 255, .10), s.RGBA(255, 255, 255, .18), s.RGBA(255, 255, 255, .22),
			s.Hex("#E5E7EB"), s.Hex("#F9FAFB"), s.Hex("#FFFFFF"),
		),
	}
	tactileTertiaryTable = [2]TactileVariantTokens{
		buildFlatVariantTokens(
			s.Transparent, s.RGBA(15, 23, 42, .04), s.RGBA(15, 23, 42, .08),
			s.RGBA(15, 23, 42, .10), s.RGBA(15, 23, 42, .18), s.RGBA(15, 23, 42, .22),
			s.Hex("#374151"), s.Hex("#111827"), s.Hex("#111827"),
		),
		buildFlatVariantTokens(
			s.Transparent, s.RGBA(255, 255, 255, .05), s.RGBA(255, 255, 255, .09),
			s.RGBA(255, 255, 255, .10), s.RGBA(255, 255, 255, .18), s.RGBA(255, 255, 255, .22),
			s.Hex("#CBD5E1"), s.Hex("#F3F4F6"), s.Hex("#FFFFFF"),
		),
	}
	tactileGhostTable = [2]TactileVariantTokens{
		{
			Rest:    TactileMaterialState{Label: s.Hex("#4B5563")},
			Hover:   TactileMaterialState{FaceFrom: s.RGBA(15, 23, 42, .05), FaceTo: s.RGBA(15, 23, 42, .05), Label: s.Hex("#111827")},
			Pressed: TactileMaterialState{FaceFrom: s.RGBA(15, 23, 42, .09), FaceTo: s.RGBA(15, 23, 42, .09), Label: s.Hex("#111827"), PressY: 1},
		},
		{
			Rest:    TactileMaterialState{Label: s.Hex("#9CA3AF")},
			Hover:   TactileMaterialState{FaceFrom: s.RGBA(255, 255, 255, .06), FaceTo: s.RGBA(255, 255, 255, .06), Label: s.Hex("#F9FAFB")},
			Pressed: TactileMaterialState{FaceFrom: s.RGBA(255, 255, 255, .10), FaceTo: s.RGBA(255, 255, 255, .10), Label: s.Hex("#FFFFFF"), PressY: 1},
		},
	}
	tactileTextTable = [2]TactileVariantTokens{
		{IsText: true, Underline: s.RGBA(75, 85, 99, .38), UnderlineHover: s.RGBA(17, 24, 39, .75), UnderlinePressed: s.RGBA(17, 24, 39, .90), Rest: TactileMaterialState{Label: s.Hex("#4B5563")}, Hover: TactileMaterialState{Label: s.Hex("#1F2937")}, Pressed: TactileMaterialState{Label: s.Hex("#111827"), PressY: 1}},
		{IsText: true, Underline: s.RGBA(209, 213, 219, .36), UnderlineHover: s.RGBA(243, 244, 246, .75), UnderlinePressed: s.RGBA(243, 244, 246, .90), Rest: TactileMaterialState{Label: s.Hex("#B6BECB")}, Hover: TactileMaterialState{Label: s.Hex("#F3F4F6")}, Pressed: TactileMaterialState{Label: s.Hex("#FFFFFF"), PressY: 1}},
	}
)

func TactilePrimaryTokens(dark bool) TactileVariantTokens {
	p := PaletteFor(dark)
	return TactileSolidVariantTokens(p.Accent, p.AccentHover, p.AccentPressed, p.AccentText, dark)
}
func TactileSecondaryTokens(dark bool) TactileVariantTokens {
	return tactileSecondaryTable[pick(dark, 1, 0)]
}
func TactileTertiaryTokens(dark bool) TactileVariantTokens {
	return tactileTertiaryTable[pick(dark, 1, 0)]
}
func TactileGhostTokens(dark bool) TactileVariantTokens { return tactileGhostTable[pick(dark, 1, 0)] }
func TactileTextTokens(dark bool) TactileVariantTokens  { return tactileTextTable[pick(dark, 1, 0)] }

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
	cA := pick(dark, float32(.22), float32(.14))
	vt := buildFilledVariantTokens(tactileFilledPalette{
		restBg, pressedBg, hoverBg, hoverBg, restBg.Mix(s.Hex("#000000"), .12), hoverBg.Mix(s.Hex("#000000"), .12), pressedBg.Mix(s.Hex("#000000"), .16),
		fg, fg, fg, s.Color{}, s.RGBA(255, 255, 255, .14), s.RGBA(255, 255, 255, .16), s.Color{}, s.RGBA(0, 0, 0, .20), s.Color{},
		s.RGBA(15, 23, 42, cA), s.RGBA(15, 23, 42, cA), s.Color{}, s.Color{},
	})
	return vt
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
	if !vt.IsText {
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
		attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: ScaledButtonDuration(pick(vt.IsText, ButtonColorDuration, ButtonShadowDuration)), Ease: MotionEaseOut}, Colors: true, Shadow: !vt.IsText, Pose: true}))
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
