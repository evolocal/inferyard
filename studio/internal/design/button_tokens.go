package design

import (
	"github.com/egoist/mygo/ui"
)

type TactileShadowLayer struct {
	X, Y, Blur, Spread float32
	Color              ui.Color
}

func (l TactileShadowLayer) Scaled(u float32) TactileShadowLayer {
	return TactileShadowLayer{X: l.X * u, Y: l.Y * u, Blur: l.Blur * u, Spread: l.Spread * u, Color: l.Color}
}

type TactileMaterialState struct {
	FaceFrom, FaceTo, Edge, Label ui.Color
	Inset, Drop                   [2]TactileShadowLayer
	PressY                        float32
}

type TactileVariantTokens struct {
	Rest, Hover, Pressed                        TactileMaterialState
	LabelShadow                                 ui.Color
	Underline, UnderlineHover, UnderlinePressed ui.Color
	IsText                                      bool
}

type tactileFilledPalette struct {
	restFrom, restTo, hovFrom, hovTo ui.Color
	restEdge, hovEdge, prsEdge       ui.Color
	restLabel, hovLabel, prsLabel    ui.Color
	labelShadow                      ui.Color
	topHi, topHiHov, botShade        ui.Color
	prsInset, prsPaperLine           ui.Color
	contact, contactHov, lift        ui.Color
	liftHov                          ui.Color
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
			ui.Hex("#404859"), ui.Hex("#273042"), ui.Hex("#495265"), ui.Hex("#303A4F"),
			ui.Hex("#12161F"), ui.Hex("#12161F"), ui.Hex("#12161F"),
			ui.Hex("#FFFFFF"), ui.Hex("#FFFFFF"), ui.Hex("#FFFFFF"), ui.RGBA(0, 0, 0, .28),
			ui.RGBA(255, 255, 255, .18), ui.RGBA(255, 255, 255, .20), ui.RGBA(0, 0, 0, .22),
			ui.RGBA(0, 0, 0, .40), ui.Color{},
			ui.RGBA(15, 23, 42, .18), ui.RGBA(15, 23, 42, .20), ui.RGBA(15, 23, 42, .28), ui.RGBA(15, 23, 42, .28),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			ui.Hex("#4B5569"), ui.Hex("#353E51"), ui.Hex("#556075"), ui.Hex("#3E485D"),
			ui.Hex("#12161F"), ui.Hex("#12161F"), ui.Hex("#12161F"),
			ui.Hex("#FFFFFF"), ui.Hex("#FFFFFF"), ui.Hex("#FFFFFF"), ui.RGBA(0, 0, 0, .28),
			ui.RGBA(255, 255, 255, .20), ui.RGBA(255, 255, 255, .22), ui.RGBA(0, 0, 0, .28),
			ui.RGBA(0, 0, 0, .42), ui.Color{},
			ui.RGBA(0, 0, 0, .26), ui.RGBA(0, 0, 0, .28), ui.RGBA(0, 0, 0, .38), ui.RGBA(0, 0, 0, .42),
		}),
	}
	tactileSecondaryTable = [2]TactileVariantTokens{
		buildFilledVariantTokens(tactileFilledPalette{
			ui.Hex("#FFFFFF"), ui.Hex("#F4F5F7"), ui.Hex("#FFFFFF"), ui.Hex("#F9FAFB"),
			ui.RGBA(15, 23, 42, .14), ui.RGBA(15, 23, 42, .16), ui.RGBA(15, 23, 42, .16),
			ui.Hex("#1F2937"), ui.Hex("#111827"), ui.Hex("#111827"), ui.Color{},
			ui.RGBA(255, 255, 255, 1.0), ui.RGBA(255, 255, 255, 1.0), ui.RGBA(0, 0, 0, .06),
			ui.RGBA(0, 0, 0, .14), ui.RGBA(255, 255, 255, .90),
			ui.RGBA(15, 23, 42, .06), ui.RGBA(15, 23, 42, .07), ui.RGBA(15, 23, 42, .09), ui.RGBA(15, 23, 42, .10),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			ui.Hex("#323844"), ui.Hex("#272C37"), ui.Hex("#3A414F"), ui.Hex("#2F3542"),
			ui.RGBA(0, 0, 0, .55), ui.RGBA(0, 0, 0, .58), ui.RGBA(0, 0, 0, .60),
			ui.Hex("#F3F4F6"), ui.Hex("#FFFFFF"), ui.Hex("#F3F4F6"), ui.Color{},
			ui.RGBA(255, 255, 255, .12), ui.RGBA(255, 255, 255, .14), ui.RGBA(0, 0, 0, .26),
			ui.RGBA(0, 0, 0, .40), ui.RGBA(255, 255, 255, .08),
			ui.RGBA(0, 0, 0, .20), ui.RGBA(0, 0, 0, .22), ui.RGBA(0, 0, 0, .30), ui.RGBA(0, 0, 0, .34),
		}),
	}
	tactileTertiaryTable = [2]TactileVariantTokens{
		buildFilledVariantTokens(tactileFilledPalette{
			ui.Hex("#F3F4F6"), ui.Hex("#E7E9EC"), ui.Hex("#F8F9FB"), ui.Hex("#EEF0F3"),
			ui.RGBA(15, 23, 42, .10), ui.RGBA(15, 23, 42, .12), ui.RGBA(15, 23, 42, .12),
			ui.Hex("#1F2937"), ui.Hex("#111827"), ui.Hex("#111827"), ui.Color{},
			ui.RGBA(255, 255, 255, .88), ui.RGBA(255, 255, 255, .92), ui.RGBA(0, 0, 0, .06),
			ui.RGBA(0, 0, 0, .15), ui.RGBA(255, 255, 255, .90),
			ui.RGBA(15, 23, 42, .06), ui.RGBA(15, 23, 42, .07), ui.RGBA(15, 23, 42, .09), ui.RGBA(15, 23, 42, .10),
		}),
		buildFilledVariantTokens(tactileFilledPalette{
			ui.Hex("#262B35"), ui.Hex("#1F232C"), ui.Hex("#2D333F"), ui.Hex("#252A35"),
			ui.RGBA(0, 0, 0, .42), ui.RGBA(0, 0, 0, .46), ui.RGBA(0, 0, 0, .48),
			ui.Hex("#D1D5DB"), ui.Hex("#F3F4F6"), ui.Hex("#F3F4F6"), ui.Color{},
			ui.RGBA(255, 255, 255, .08), ui.RGBA(255, 255, 255, .10), ui.RGBA(0, 0, 0, .22),
			ui.RGBA(0, 0, 0, .38), ui.RGBA(255, 255, 255, .07),
			ui.RGBA(0, 0, 0, .16), ui.RGBA(0, 0, 0, .18), ui.RGBA(0, 0, 0, .24), ui.RGBA(0, 0, 0, .28),
		}),
	}
	tactileGhostTable = [2]TactileVariantTokens{
		{
			Rest:  TactileMaterialState{Label: ui.Hex("#374151")},
			Hover: TactileMaterialState{FaceFrom: ui.RGBA(15, 23, 42, .05), FaceTo: ui.RGBA(15, 23, 42, .065), Label: ui.Hex("#111827")},
			Pressed: TactileMaterialState{
				FaceFrom: ui.RGBA(15, 23, 42, .10), FaceTo: ui.RGBA(15, 23, 42, .07), Edge: ui.RGBA(15, 23, 42, .10), Label: ui.Hex("#111827"),
				Inset: [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: ui.RGBA(0, 0, 0, .14)}, {}},
				Drop:  [2]TactileShadowLayer{{}, {Y: 1, Color: ui.RGBA(255, 255, 255, .90)}}, PressY: 1,
			},
		},
		{
			Rest:  TactileMaterialState{Label: ui.Hex("#D1D5DB")},
			Hover: TactileMaterialState{FaceFrom: ui.RGBA(255, 255, 255, .07), FaceTo: ui.RGBA(255, 255, 255, .05), Label: ui.Hex("#F9FAFB")},
			Pressed: TactileMaterialState{
				FaceFrom: ui.RGBA(0, 0, 0, .28), FaceTo: ui.RGBA(0, 0, 0, .20), Edge: ui.RGBA(0, 0, 0, .35), Label: ui.Hex("#F3F4F6"),
				Inset: [2]TactileShadowLayer{{Y: 1, Blur: 2, Color: ui.RGBA(0, 0, 0, .42)}, {}},
				Drop:  [2]TactileShadowLayer{{}, {Y: 1, Color: ui.RGBA(255, 255, 255, .08)}}, PressY: 1,
			},
		},
	}
	tactileTextTable = [2]TactileVariantTokens{
		{
			IsText: true, Underline: ui.RGBA(75, 85, 99, .38), UnderlineHover: ui.RGBA(17, 24, 39, .75), UnderlinePressed: ui.RGBA(17, 24, 39, .90),
			Rest: TactileMaterialState{Label: ui.Hex("#4B5563")}, Hover: TactileMaterialState{Label: ui.Hex("#1F2937")}, Pressed: TactileMaterialState{Label: ui.Hex("#111827"), PressY: 1},
		},
		{
			IsText: true, Underline: ui.RGBA(209, 213, 219, .36), UnderlineHover: ui.RGBA(243, 244, 246, .75), UnderlinePressed: ui.RGBA(243, 244, 246, .90),
			Rest: TactileMaterialState{Label: ui.Hex("#B6BECB")}, Hover: TactileMaterialState{Label: ui.Hex("#F3F4F6")}, Pressed: TactileMaterialState{Label: ui.Hex("#FFFFFF"), PressY: 1},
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

func TactileSolidVariantTokens(restBg, hoverBg, pressedBg, fg ui.Color, dark bool) TactileVariantTokens {
	mkGrad := func(base ui.Color) (ui.Color, ui.Color) {
		return base.Mix(ui.Hex("#FFFFFF"), .07), base.Mix(ui.Hex("#000000"), .07)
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
		restEdge: restTo.Mix(ui.Hex("#000000"), .22), hovEdge: hovTo.Mix(ui.Hex("#000000"), .22), prsEdge: prsTo.Mix(ui.Hex("#000000"), .25),
		restLabel: fg, hovLabel: fg, prsLabel: fg, labelShadow: ui.RGBA(0, 0, 0, .28),
		topHi: ui.RGBA(255, 255, 255, .18), topHiHov: ui.RGBA(255, 255, 255, .20), botShade: ui.RGBA(0, 0, 0, .22),
		prsInset: ui.RGBA(0, 0, 0, .40),
		contact:  ui.RGBA(15, 23, 42, contactA), contactHov: ui.RGBA(15, 23, 42, contactA),
		lift: ui.RGBA(15, 23, 42, liftA), liftHov: ui.RGBA(15, 23, 42, liftA),
	})
	vt.Pressed.FaceFrom, vt.Pressed.FaceTo = prsTo, prsFrom
	return vt
}

func TactileLightTintedTokens(restBg, hoverBg, pressedBg, restEdge, hoverEdge, pressedEdge, fg ui.Color, dark bool) TactileVariantTokens {
	base := TactileSecondaryTokens(dark)
	mixFace := func(c ui.Color) (ui.Color, ui.Color) {
		if dark {
			return c.Mix(ui.Hex("#FFFFFF"), .05), c.Mix(ui.Hex("#000000"), .06)
		}
		return c.Mix(ui.Hex("#FFFFFF"), .35), c
	}
	rFrom, rTo := mixFace(restBg)
	hFrom, hTo := mixFace(hoverBg)
	pFrom, pTo := mixFace(pressedBg)
	base.Rest.FaceFrom, base.Rest.FaceTo, base.Rest.Edge, base.Rest.Label = rFrom, rTo, restEdge, fg
	base.Hover.FaceFrom, base.Hover.FaceTo, base.Hover.Edge, base.Hover.Label = hFrom, hTo, hoverEdge, fg
	base.Pressed.FaceFrom, base.Pressed.FaceTo, base.Pressed.Edge, base.Pressed.Label = pTo, pFrom, pressedEdge, fg
	return base
}

func HighContrastVariantTokens(c *ui.Context, vt TactileVariantTokens) TactileVariantTokens {
	t := TokensOf(c)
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
