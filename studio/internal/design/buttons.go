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
			FaceFrom: p.restFrom, FaceTo: p.restTo, Edge: p.restEdge, Label: p.restLabel,
			Inset: [2]TactileShadowLayer{{Y: 1, Color: p.topHi}, {Y: -1, Color: p.botShade}},
			Drop:  [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: p.contact}, {Y: 4, Blur: 10, Spread: -3, Color: p.lift}},
		},
		Hover: TactileMaterialState{
			FaceFrom: p.hovFrom, FaceTo: p.hovTo, Edge: p.hovEdge, Label: p.hovLabel,
			Inset: [2]TactileShadowLayer{{Y: 1, Color: p.topHiHov}, {Y: -1, Color: p.botShade}},
			Drop:  [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: p.contactHov}, {Y: 8, Blur: 16, Spread: -5, Color: p.liftHov}},
		},
		Pressed: TactileMaterialState{
			FaceFrom: p.restTo, FaceTo: p.restFrom, Edge: p.prsEdge, Label: p.prsLabel,
			Inset:  [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: p.prsInset}, {}},
			Drop:   [2]TactileShadowLayer{{Y: 1, Blur: 1, Color: p.contact}, {Y: pick(p.prsPaperLine.A > 0, float32(1), float32(0)), Color: p.prsPaperLine}},
			PressY: 1,
		},
	}
}

var (
	tactilePrimaryTable = [2]TactileVariantTokens{
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#404859"), s.Hex("#273042"), s.Hex("#495265"), s.Hex("#303A4F"), s.Hex("#12161F"), s.Hex("#12161F"), s.Hex("#12161F"),
			s.Hex("#FFFFFF"), s.Hex("#FFFFFF"), s.Hex("#FFFFFF"), s.RGBA(0, 0, 0, .28),
			s.RGBA(255, 255, 255, .18), s.RGBA(255, 255, 255, .20), s.RGBA(0, 0, 0, .22), s.RGBA(0, 0, 0, .40), s.Color{},
			s.RGBA(15, 23, 42, .18), s.RGBA(15, 23, 42, .20), s.RGBA(15, 23, 42, .28), s.RGBA(15, 23, 42, .28),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#4B5569"), s.Hex("#353E51"), s.Hex("#556075"), s.Hex("#3E485D"), s.Hex("#12161F"), s.Hex("#12161F"), s.Hex("#12161F"),
			s.Hex("#FFFFFF"), s.Hex("#FFFFFF"), s.Hex("#FFFFFF"), s.RGBA(0, 0, 0, .28),
			s.RGBA(255, 255, 255, .20), s.RGBA(255, 255, 255, .22), s.RGBA(0, 0, 0, .28), s.RGBA(0, 0, 0, .42), s.Color{},
			s.RGBA(0, 0, 0, .26), s.RGBA(0, 0, 0, .28), s.RGBA(0, 0, 0, .38), s.RGBA(0, 0, 0, .42),
		}),
	}
	tactileSecondaryTable = [2]TactileVariantTokens{
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#FFFFFF"), s.Hex("#F4F5F7"), s.Hex("#FFFFFF"), s.Hex("#F9FAFB"), s.RGBA(15, 23, 42, .14), s.RGBA(15, 23, 42, .16), s.RGBA(15, 23, 42, .16),
			s.Hex("#1F2937"), s.Hex("#111827"), s.Hex("#111827"), s.Color{},
			s.RGBA(255, 255, 255, 1.0), s.RGBA(255, 255, 255, 1.0), s.RGBA(0, 0, 0, .06), s.RGBA(0, 0, 0, .14), s.RGBA(255, 255, 255, .90),
			s.RGBA(15, 23, 42, .06), s.RGBA(15, 23, 42, .07), s.RGBA(15, 23, 42, .09), s.RGBA(15, 23, 42, .10),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#323844"), s.Hex("#272C37"), s.Hex("#3A414F"), s.Hex("#2F3542"), s.RGBA(0, 0, 0, .55), s.RGBA(0, 0, 0, .58), s.RGBA(0, 0, 0, .60),
			s.Hex("#F3F4F6"), s.Hex("#FFFFFF"), s.Hex("#F3F4F6"), s.Color{},
			s.RGBA(255, 255, 255, .12), s.RGBA(255, 255, 255, .14), s.RGBA(0, 0, 0, .26), s.RGBA(0, 0, 0, .40), s.RGBA(255, 255, 255, .08),
			s.RGBA(0, 0, 0, .20), s.RGBA(0, 0, 0, .22), s.RGBA(0, 0, 0, .30), s.RGBA(0, 0, 0, .34),
		}),
	}
	tactileTertiaryTable = [2]TactileVariantTokens{
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#F3F4F6"), s.Hex("#E7E9EC"), s.Hex("#F8F9FB"), s.Hex("#EEF0F3"), s.RGBA(15, 23, 42, .10), s.RGBA(15, 23, 42, .12), s.RGBA(15, 23, 42, .12),
			s.Hex("#1F2937"), s.Hex("#111827"), s.Hex("#111827"), s.Color{},
			s.RGBA(255, 255, 255, .88), s.RGBA(255, 255, 255, .92), s.RGBA(0, 0, 0, .06), s.RGBA(0, 0, 0, .15), s.RGBA(255, 255, 255, .90),
			s.RGBA(15, 23, 42, .06), s.RGBA(15, 23, 42, .07), s.RGBA(15, 23, 42, .09), s.RGBA(15, 23, 42, .10),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#262B35"), s.Hex("#1F232C"), s.Hex("#2D333F"), s.Hex("#252A35"), s.RGBA(0, 0, 0, .42), s.RGBA(0, 0, 0, .46), s.RGBA(0, 0, 0, .48),
			s.Hex("#D1D5DB"), s.Hex("#F3F4F6"), s.Hex("#F3F4F6"), s.Color{},
			s.RGBA(255, 255, 255, .08), s.RGBA(255, 255, 255, .10), s.RGBA(0, 0, 0, .22), s.RGBA(0, 0, 0, .38), s.RGBA(255, 255, 255, .07),
			s.RGBA(0, 0, 0, .16), s.RGBA(0, 0, 0, .18), s.RGBA(0, 0, 0, .24), s.RGBA(0, 0, 0, .28),
		}),
	}
	tactileGhostTable = [2]TactileVariantTokens{
		{
			Rest: TactileMaterialState{Label: s.Hex("#374151")}, Hover: TactileMaterialState{FaceFrom: s.RGBA(15, 23, 42, .05), FaceTo: s.RGBA(15, 23, 42, .065), Label: s.Hex("#111827")},
			Pressed: TactileMaterialState{FaceFrom: s.RGBA(15, 23, 42, .10), FaceTo: s.RGBA(15, 23, 42, .07), Edge: s.RGBA(15, 23, 42, .10), Label: s.Hex("#111827"), Inset: [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, .14)}, {}}, Drop: [2]TactileShadowLayer{{}, {Y: 1, Color: s.RGBA(255, 255, 255, .90)}}, PressY: 1},
		},
		{
			Rest: TactileMaterialState{Label: s.Hex("#D1D5DB")}, Hover: TactileMaterialState{FaceFrom: s.RGBA(255, 255, 255, .07), FaceTo: s.RGBA(255, 255, 255, .05), Label: s.Hex("#F9FAFB")},
			Pressed: TactileMaterialState{FaceFrom: s.RGBA(0, 0, 0, .28), FaceTo: s.RGBA(0, 0, 0, .20), Edge: s.RGBA(0, 0, 0, .35), Label: s.Hex("#F3F4F6"), Inset: [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, .42)}, {}}, Drop: [2]TactileShadowLayer{{}, {Y: 1, Color: s.RGBA(255, 255, 255, .08)}}, PressY: 1},
		},
	}
	tactileTextTable = [2]TactileVariantTokens{
		{IsText: true, Underline: s.RGBA(75, 85, 99, .38), UnderlineHover: s.RGBA(17, 24, 39, .75), UnderlinePressed: s.RGBA(17, 24, 39, .90), Rest: TactileMaterialState{Label: s.Hex("#4B5563")}, Hover: TactileMaterialState{Label: s.Hex("#1F2937")}, Pressed: TactileMaterialState{Label: s.Hex("#111827"), PressY: 1}},
		{IsText: true, Underline: s.RGBA(209, 213, 219, .36), UnderlineHover: s.RGBA(243, 244, 246, .75), UnderlinePressed: s.RGBA(243, 244, 246, .90), Rest: TactileMaterialState{Label: s.Hex("#B6BECB")}, Hover: TactileMaterialState{Label: s.Hex("#F3F4F6")}, Pressed: TactileMaterialState{Label: s.Hex("#FFFFFF"), PressY: 1}},
	}
)

func TactilePrimaryTokens(dark bool) TactileVariantTokens {
	return tactilePrimaryTable[pick(dark, 1, 0)]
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
	mk := func(b s.Color) (s.Color, s.Color) { return b.Mix(s.Hex("#FFFFFF"), .07), b.Mix(s.Hex("#000000"), .07) }
	rF, rT := mk(restBg)
	hF, hT := mk(hoverBg)
	pF, pT := mk(pressedBg)
	cA, lA := pick(dark, float32(.26), float32(.18)), pick(dark, float32(.38), float32(.28))
	vt := buildFilledVariantTokens(tactileFilledPalette{
		rF, rT, hF, hT, rT.Mix(s.Hex("#000000"), .22), hT.Mix(s.Hex("#000000"), .22), pT.Mix(s.Hex("#000000"), .25),
		fg, fg, fg, s.RGBA(0, 0, 0, .28), s.RGBA(255, 255, 255, .18), s.RGBA(255, 255, 255, .20), s.RGBA(0, 0, 0, .22), s.RGBA(0, 0, 0, .40), s.Color{},
		s.RGBA(15, 23, 42, cA), s.RGBA(15, 23, 42, cA), s.RGBA(15, 23, 42, lA), s.RGBA(15, 23, 42, lA),
	})
	vt.Pressed.FaceFrom, vt.Pressed.FaceTo = pT, pF
	return vt
}

func TactileLightTintedTokens(restBg, hoverBg, pressedBg, restEdge, hoverEdge, pressedEdge, fg s.Color, dark bool) TactileVariantTokens {
	base := TactileSecondaryTokens(dark)
	mix := func(c s.Color) (s.Color, s.Color) {
		return pick(dark, c.Mix(s.Hex("#FFFFFF"), .05), c.Mix(s.Hex("#FFFFFF"), .35)), pick(dark, c.Mix(s.Hex("#000000"), .06), c)
	}
	rF, rT := mix(restBg)
	hF, hT := mix(hoverBg)
	pF, pT := mix(pressedBg)
	base.Rest.FaceFrom, base.Rest.FaceTo, base.Rest.Edge, base.Rest.Label = rF, rT, restEdge, fg
	base.Hover.FaceFrom, base.Hover.FaceTo, base.Hover.Edge, base.Hover.Label = hF, hT, hoverEdge, fg
	base.Pressed.FaceFrom, base.Pressed.FaceTo, base.Pressed.Edge, base.Pressed.Label = pT, pF, pressedEdge, fg
	return base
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
		return s.Of(base, ui.GradientFill(ui.LinearGradient{From: tactileColor(st.FaceFrom), To: tactileColor(st.FaceTo), Angle: 180}), s.BorderWidth(m.Border), s.BorderColor(tactileColor(st.Edge)), sh)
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

func ApplyDeferredButtonFace(b ui.Element, rad float32, hoverBg, pressedBg, hoverBorder, pressedBorder s.Color) {
	b.Draw(func(p *ui.Painter, r ui.Rect) {
		var bg, bdr s.Color
		if !p.Disabled() {
			if p.Pressed() {
				bg, bdr = pressedBg, pressedBorder
			} else if p.Hovered() {
				bg, bdr = hoverBg, hoverBorder
			}
		}
		if bg.A > 0 {
			p.Fill(r, bg, rad)
		}
		if bdr.A > 0 {
			p.Border(ui.Rect{X: r.X + 0.5, Y: r.Y + 0.5, W: max(0, r.W-1), H: max(0, r.H-1)}, bdr, 1, max(0, rad-0.5))
		}
	})
}
