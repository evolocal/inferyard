package pages

import (
	s "github.com/egoist/mygo/style"
	"inferyard/studio/internal/design"
)

type (
	tactileShadowLayer   = design.TactileShadowLayer
	tactileMaterialState = design.TactileMaterialState
	tactileVariantTokens = design.TactileVariantTokens
)

func tactilePrimaryTokens(dark bool) tactileVariantTokens {
	return design.TactilePrimaryTokens(dark)
}
func tactileSecondaryTokens(dark bool) tactileVariantTokens {
	return design.TactileSecondaryTokens(dark)
}
func tactileTertiaryTokens(dark bool) tactileVariantTokens {
	return design.TactileTertiaryTokens(dark)
}
func tactileGhostTokens(dark bool) tactileVariantTokens { return design.TactileGhostTokens(dark) }
func tactileTextTokens(dark bool) tactileVariantTokens  { return design.TactileTextTokens(dark) }
func tactileButtonTokensFor(variant design.ButtonVariant, dark bool) tactileVariantTokens {
	return design.TactileButtonTokensFor(variant, dark)
}
func tactileSolidVariantTokens(restBg, hoverBg, pressedBg, fg s.Color, dark bool) tactileVariantTokens {
	return design.TactileSolidVariantTokens(restBg, hoverBg, pressedBg, fg, dark)
}
func tactileLightTintedTokens(restBg, hoverBg, pressedBg, restEdge, hoverEdge, pressedEdge, fg s.Color, dark bool) tactileVariantTokens {
	return design.TactileLightTintedTokens(restBg, hoverBg, pressedBg, restEdge, hoverEdge, pressedEdge, fg, dark)
}
func highContrastVariantTokens(vt tactileVariantTokens) tactileVariantTokens {
	return design.HighContrastVariantTokens(vt)
}
