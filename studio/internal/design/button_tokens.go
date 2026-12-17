package design

import (
	s "github.com/egoist/mygo/style"
)

type TactileShadowLayer struct {
	X, Y, Blur, Spread float32
	Color              s.Color
}

func (l TactileShadowLayer) Scaled(u float32) TactileShadowLayer {
	return TactileShadowLayer{X: l.X * u, Y: l.Y * u, Blur: l.Blur * u, Spread: l.Spread * u, Color: l.Color}
}

type TactileMaterialState struct {
	FaceFrom, FaceTo, Edge, Label s.Color
	Inset, Drop                   [2]TactileShadowLayer
	PressY                        float32
}

type TactileVariantTokens struct {
	Rest, Hover, Pressed                        TactileMaterialState
	LabelShadow                                 s.Color
	Underline, UnderlineHover, UnderlinePressed s.Color
	IsText                                      bool
}

type tactileFilledPalette struct {
	restFrom, restTo, hovFrom, hovTo s.Color
	restEdge, hovEdge, prsEdge       s.Color
	restLabel, hovLabel, prsLabel    s.Color
	labelShadow                      s.Color
	topHi, topHiHov, botShade        s.Color
	prsInset, prsPaperLine           s.Color
	contact, contactHov, lift        s.Color
	liftHov                          s.Color
}

func buildFilledVariantTokens(p tactileFilledPalette) TactileVariantTokens {
	paperY := float32(0)
	if p.prsPaperLine.A > 0 {
		paperY = 1
	}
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
			Drop:   [2]TactileShadowLayer{{Y: 1, Blur: 1, Color: p.contact}, {Y: paperY, Color: p.prsPaperLine}},
			PressY: 1,
		},
	}
}

func darkIdx(dark bool) int {
	if dark {
		return 1
	}
	return 0
}

var (
	tactilePrimaryTable = [2]TactileVariantTokens{
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#404859"), s.Hex("#273042"), s.Hex("#495265"), s.Hex("#303A4F"),
			s.Hex("#12161F"), s.Hex("#12161F"), s.Hex("#12161F"),
			s.Hex("#FFFFFF"), s.Hex("#FFFFFF"), s.Hex("#FFFFFF"), s.RGBA(0, 0, 0, .28),
			s.RGBA(255, 255, 255, .18), s.RGBA(255, 255, 255, .20), s.RGBA(0, 0, 0, .22),
			s.RGBA(0, 0, 0, .40), s.Color{},
			s.RGBA(15, 23, 42, .18), s.RGBA(15, 23, 42, .20), s.RGBA(15, 23, 42, .28), s.RGBA(15, 23, 42, .28),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#4B5569"), s.Hex("#353E51"), s.Hex("#556075"), s.Hex("#3E485D"),
			s.Hex("#12161F"), s.Hex("#12161F"), s.Hex("#12161F"),
			s.Hex("#FFFFFF"), s.Hex("#FFFFFF"), s.Hex("#FFFFFF"), s.RGBA(0, 0, 0, .28),
			s.RGBA(255, 255, 255, .20), s.RGBA(255, 255, 255, .22), s.RGBA(0, 0, 0, .28),
			s.RGBA(0, 0, 0, .42), s.Color{},
			s.RGBA(0, 0, 0, .26), s.RGBA(0, 0, 0, .28), s.RGBA(0, 0, 0, .38), s.RGBA(0, 0, 0, .42),
		}),
	}
	tactileSecondaryTable = [2]TactileVariantTokens{
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#FFFFFF"), s.Hex("#F4F5F7"), s.Hex("#FFFFFF"), s.Hex("#F9FAFB"),
			s.RGBA(15, 23, 42, .14), s.RGBA(15, 23, 42, .16), s.RGBA(15, 23, 42, .16),
			s.Hex("#1F2937"), s.Hex("#111827"), s.Hex("#111827"), s.Color{},
			s.RGBA(255, 255, 255, 1.0), s.RGBA(255, 255, 255, 1.0), s.RGBA(0, 0, 0, .06),
			s.RGBA(0, 0, 0, .14), s.RGBA(255, 255, 255, .90),
			s.RGBA(15, 23, 42, .06), s.RGBA(15, 23, 42, .07), s.RGBA(15, 23, 42, .09), s.RGBA(15, 23, 42, .10),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#323844"), s.Hex("#272C37"), s.Hex("#3A414F"), s.Hex("#2F3542"),
			s.RGBA(0, 0, 0, .55), s.RGBA(0, 0, 0, .58), s.RGBA(0, 0, 0, .60),
			s.Hex("#F3F4F6"), s.Hex("#FFFFFF"), s.Hex("#F3F4F6"), s.Color{},
			s.RGBA(255, 255, 255, .12), s.RGBA(255, 255, 255, .14), s.RGBA(0, 0, 0, .26),
			s.RGBA(0, 0, 0, .40), s.RGBA(255, 255, 255, .08),
			s.RGBA(0, 0, 0, .20), s.RGBA(0, 0, 0, .22), s.RGBA(0, 0, 0, .30), s.RGBA(0, 0, 0, .34),
		}),
	}
	tactileTertiaryTable = [2]TactileVariantTokens{
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#F3F4F6"), s.Hex("#E7E9EC"), s.Hex("#F8F9FB"), s.Hex("#EEF0F3"),
			s.RGBA(15, 23, 42, .10), s.RGBA(15, 23, 42, .12), s.RGBA(15, 23, 42, .12),
			s.Hex("#1F2937"), s.Hex("#111827"), s.Hex("#111827"), s.Color{},
			s.RGBA(255, 255, 255, .88), s.RGBA(255, 255, 255, .92), s.RGBA(0, 0, 0, .06),
			s.RGBA(0, 0, 0, .15), s.RGBA(255, 255, 255, .90),
			s.RGBA(15, 23, 42, .06), s.RGBA(15, 23, 42, .07), s.RGBA(15, 23, 42, .09), s.RGBA(15, 23, 42, .10),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			s.Hex("#262B35"), s.Hex("#1F232C"), s.Hex("#2D333F"), s.Hex("#252A35"),
			s.RGBA(0, 0, 0, .42), s.RGBA(0, 0, 0, .46), s.RGBA(0, 0, 0, .48),
			s.Hex("#D1D5DB"), s.Hex("#F3F4F6"), s.Hex("#F3F4F6"), s.Color{},
			s.RGBA(255, 255, 255, .08), s.RGBA(255, 255, 255, .10), s.RGBA(0, 0, 0, .22),
			s.RGBA(0, 0, 0, .38), s.RGBA(255, 255, 255, .07),
			s.RGBA(0, 0, 0, .16), s.RGBA(0, 0, 0, .18), s.RGBA(0, 0, 0, .24), s.RGBA(0, 0, 0, .28),
		}),
	}
	tactileGhostTable = [2]TactileVariantTokens{
		{
			Rest:  TactileMaterialState{Label: s.Hex("#374151")},
			Hover: TactileMaterialState{FaceFrom: s.RGBA(15, 23, 42, .05), FaceTo: s.RGBA(15, 23, 42, .065), Label: s.Hex("#111827")},
			Pressed: TactileMaterialState{
				FaceFrom: s.RGBA(15, 23, 42, .10), FaceTo: s.RGBA(15, 23, 42, .07), Edge: s.RGBA(15, 23, 42, .10), Label: s.Hex("#111827"),
				Inset: [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, .14)}, {}},
				Drop:  [2]TactileShadowLayer{{}, {Y: 1, Color: s.RGBA(255, 255, 255, .90)}}, PressY: 1,
			},
		},
		{
			Rest:  TactileMaterialState{Label: s.Hex("#D1D5DB")},
			Hover: TactileMaterialState{FaceFrom: s.RGBA(255, 255, 255, .07), FaceTo: s.RGBA(255, 255, 255, .05), Label: s.Hex("#F9FAFB")},
			Pressed: TactileMaterialState{
				FaceFrom: s.RGBA(0, 0, 0, .28), FaceTo: s.RGBA(0, 0, 0, .20), Edge: s.RGBA(0, 0, 0, .35), Label: s.Hex("#F3F4F6"),
				Inset: [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: s.RGBA(0, 0, 0, .42)}, {}},
				Drop:  [2]TactileShadowLayer{{}, {Y: 1, Color: s.RGBA(255, 255, 255, .08)}}, PressY: 1,
			},
		},
	}
	tactileTextTable = [2]TactileVariantTokens{
		{
			IsText: true, Underline: s.RGBA(75, 85, 99, .38), UnderlineHover: s.RGBA(17, 24, 39, .75), UnderlinePressed: s.RGBA(17, 24, 39, .90),
			Rest: TactileMaterialState{Label: s.Hex("#4B5563")}, Hover: TactileMaterialState{Label: s.Hex("#1F2937")}, Pressed: TactileMaterialState{Label: s.Hex("#111827"), PressY: 1},
		},
		{
			IsText: true, Underline: s.RGBA(209, 213, 219, .36), UnderlineHover: s.RGBA(243, 244, 246, .75), UnderlinePressed: s.RGBA(243, 244, 246, .90),
			Rest: TactileMaterialState{Label: s.Hex("#B6BECB")}, Hover: TactileMaterialState{Label: s.Hex("#F3F4F6")}, Pressed: TactileMaterialState{Label: s.Hex("#FFFFFF"), PressY: 1},
		},
	}
)

func TactilePrimaryTokens(dark bool) TactileVariantTokens { return tactilePrimaryTable[darkIdx(dark)] }
func TactileSecondaryTokens(dark bool) TactileVariantTokens {
	return tactileSecondaryTable[darkIdx(dark)]
}
func TactileTertiaryTokens(dark bool) TactileVariantTokens {
	return tactileTertiaryTable[darkIdx(dark)]
}
func TactileGhostTokens(dark bool) TactileVariantTokens { return tactileGhostTable[darkIdx(dark)] }
func TactileTextTokens(dark bool) TactileVariantTokens  { return tactileTextTable[darkIdx(dark)] }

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
	mkGrad := func(base s.Color) (s.Color, s.Color) {
		return base.Mix(s.Hex("#FFFFFF"), .07), base.Mix(s.Hex("#000000"), .07)
	}
	restFrom, restTo := mkGrad(restBg)
	hovFrom, hovTo := mkGrad(hoverBg)
	prsFrom, prsTo := mkGrad(pressedBg)
	contactA, liftA := float32(.18), float32(.28)
	if dark {
		contactA, liftA = .26, .38
	}
	vt := buildFilledVariantTokens(tactileFilledPalette{
		restFrom: restFrom, restTo: restTo, hovFrom: hovFrom, hovTo: hovTo,
		restEdge: restTo.Mix(s.Hex("#000000"), .22), hovEdge: hovTo.Mix(s.Hex("#000000"), .22), prsEdge: prsTo.Mix(s.Hex("#000000"), .25),
		restLabel: fg, hovLabel: fg, prsLabel: fg, labelShadow: s.RGBA(0, 0, 0, .28),
		topHi: s.RGBA(255, 255, 255, .18), topHiHov: s.RGBA(255, 255, 255, .20), botShade: s.RGBA(0, 0, 0, .22),
		prsInset: s.RGBA(0, 0, 0, .40),
		contact:  s.RGBA(15, 23, 42, contactA), contactHov: s.RGBA(15, 23, 42, contactA),
		lift: s.RGBA(15, 23, 42, liftA), liftHov: s.RGBA(15, 23, 42, liftA),
	})
	vt.Pressed.FaceFrom, vt.Pressed.FaceTo = prsTo, prsFrom
	return vt
}

func TactileLightTintedTokens(restBg, hoverBg, pressedBg, restEdge, hoverEdge, pressedEdge, fg s.Color, dark bool) TactileVariantTokens {
	base := TactileSecondaryTokens(dark)
	mixFace := func(c s.Color) (s.Color, s.Color) {
		if dark {
			return c.Mix(s.Hex("#FFFFFF"), .05), c.Mix(s.Hex("#000000"), .06)
		}
		return c.Mix(s.Hex("#FFFFFF"), .35), c
	}
	rFrom, rTo := mixFace(restBg)
	hFrom, hTo := mixFace(hoverBg)
	pFrom, pTo := mixFace(pressedBg)
	base.Rest.FaceFrom, base.Rest.FaceTo, base.Rest.Edge, base.Rest.Label = rFrom, rTo, restEdge, fg
	base.Hover.FaceFrom, base.Hover.FaceTo, base.Hover.Edge, base.Hover.Label = hFrom, hTo, hoverEdge, fg
	base.Pressed.FaceFrom, base.Pressed.FaceTo, base.Pressed.Edge, base.Pressed.Label = pTo, pFrom, pressedEdge, fg
	return base
}

func HighContrastVariantTokens(vt TactileVariantTokens) TactileVariantTokens {
	t := TokensOf()
	out := vt
	out.Rest.Inset, out.Rest.Drop = [2]TactileShadowLayer{}, [2]TactileShadowLayer{}
	out.Hover.Inset, out.Hover.Drop = [2]TactileShadowLayer{}, [2]TactileShadowLayer{}
	out.Pressed.Inset, out.Pressed.Drop = [2]TactileShadowLayer{}, [2]TactileShadowLayer{}
	if !out.IsText {
		if out.Rest.Edge.A == 0 {
			out.Rest.Edge = t.Color.BorderDefault
		}
		out.Hover.Edge, out.Pressed.Edge = t.Color.FgPrimary, t.Color.FgPrimary
	}
	return out
}
