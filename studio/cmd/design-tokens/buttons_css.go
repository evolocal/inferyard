package main

import (
	"fmt"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"inferyard/studio/internal/design"
)

type namedButtonVariant struct {
	name string
	vt   design.TactileVariantTokens
}

func writeTactileButtons(b *strings.Builder) {
	for _, dark := range []bool{false, true} {
		variants := standardButtonVariants(dark)
		colorSel := `:root, :root[data-theme="light"]`
		shadowSel := `:root .iy-btn, :root[data-theme="light"] .iy-btn`
		if dark {
			colorSel = `:root[data-theme="dark"]`
			shadowSel = `:root[data-theme="dark"] .iy-btn`
		}
		fmt.Fprintf(b, "%s {\n", colorSel)
		for _, item := range variants {
			writeButtonVariantColorVars(b, item.name, item.vt)
		}
		b.WriteString("}\n\n")
		fmt.Fprintf(b, "%s {\n", shadowSel)
		for _, item := range variants {
			writeButtonVariantShadowVars(b, item.name, item.vt)
		}
		b.WriteString("}\n\n")
	}
}

func standardButtonVariants(dark bool) []namedButtonVariant {
	return []namedButtonVariant{
		{"primary", design.TactileButtonTokensFor(design.ButtonPrimary, dark)},
		{"secondary", design.TactileButtonTokensFor(design.ButtonSecondary, dark)},
		{"tertiary", design.TactileButtonTokensFor(design.ButtonOutline, dark)},
		{"ghost", design.TactileButtonTokensFor(design.ButtonGhost, dark)},
		{"link", design.TactileButtonTokensFor(design.ButtonLink, dark)},
	}
}

func dangerButtonVariants(accent string, dark bool, c design.ColorTokens) []namedButtonVariant {
	bp := design.PaletteForAccent(accent, dark).Buttons
	danger := c.Danger.Solid
	baseSec := design.TactileSecondaryTokens(dark)

	dRest, dHov, dPrs, dBdr, dFg := bp.DangerBg, bp.DangerHover, bp.DangerPressed, bp.DangerBorder, bp.DangerFg
	if dRest.A == 0 {
		dRest, dHov, dPrs = c.Surface.Mix(danger, .10), c.Surface.Mix(danger, .18), c.Surface.Mix(danger, .28)
		dBdr, dFg = danger.Alpha(.70), danger.Mix(c.FgPrimary, .20)
	}
	dangerVT := design.TactileLightTintedTokens(dRest, dHov, dPrs, dBdr, dBdr, dBdr, dFg, dark)

	qHov, qPrs, qHovBdr, qPrsBdr := c.Surface.Mix(danger, .08), c.Surface.Mix(danger, .16), danger.Alpha(.42), danger.Alpha(.58)
	qFg := danger.Mix(c.FgPrimary, .18)
	if bp.DangerFg.A > 0 {
		qFg = bp.DangerFg
	}
	if bp.DangerBg.A > 0 {
		qHov, qHovBdr = bp.DangerBg, bp.DangerBorder
	}
	if bp.DangerPressed.A > 0 {
		qPrs, qPrsBdr = bp.DangerPressed, bp.DangerBorder
	}
	quietVT := design.TactileLightTintedTokens(baseSec.Rest.FaceTo, qHov, qPrs, baseSec.Rest.Edge, qHovBdr, qPrsBdr, qFg, dark)
	quietVT.Rest.FaceFrom, quietVT.Rest.FaceTo = baseSec.Rest.FaceFrom, baseSec.Rest.FaceTo

	solidBg := bp.DangerSolid
	if solidBg.A == 0 {
		solidBg = danger
	}
	solidHov := bp.DangerSolidHover
	if solidHov.A == 0 {
		solidHov = solidBg
	}
	solidPrs := bp.DangerSolidPressed
	if solidPrs.A == 0 {
		solidPrs = solidBg
	}
	solidVT := design.TactileSolidVariantTokens(solidBg, solidHov, solidPrs, style.Hex("#ffffff"), dark)

	return []namedButtonVariant{
		{"danger", dangerVT},
		{"quiet-danger", quietVT},
		{"solid-danger", solidVT},
	}
}

func writeDangerButtonColorVars(b *strings.Builder, accent string, dark bool, c design.ColorTokens) {
	for _, item := range dangerButtonVariants(accent, dark, c) {
		writeButtonVariantColorVars(b, item.name, item.vt)
	}
}

func writeDangerButtonShadowVars(b *strings.Builder, accent string, dark bool, c design.ColorTokens) {
	for _, item := range dangerButtonVariants(accent, dark, c) {
		writeButtonVariantShadowVars(b, item.name, item.vt)
	}
}

func writeButtonVariantColorVars(b *strings.Builder, name string, vt design.TactileVariantTokens) {
	if vt.IsText {
		fmt.Fprintf(b, "  --btn-%s-fg: %s;\n", name, cssColor(vt.Rest.Label))
		fmt.Fprintf(b, "  --btn-%s-hover-fg: %s;\n", name, cssColor(vt.Hover.Label))
		fmt.Fprintf(b, "  --btn-%s-active-fg: %s;\n", name, cssColor(vt.Pressed.Label))
		fmt.Fprintf(b, "  --btn-%s-underline: %s;\n", name, cssColor(vt.Underline))
		fmt.Fprintf(b, "  --btn-%s-hover-underline: %s;\n", name, cssColor(vt.UnderlineHover))
		fmt.Fprintf(b, "  --btn-%s-active-underline: %s;\n", name, cssColor(vt.UnderlinePressed))
		return
	}
	writeButtonStateColorVars(b, name, "", vt.Rest)
	writeButtonStateColorVars(b, name, "hover-", vt.Hover)
	writeButtonStateColorVars(b, name, "active-", vt.Pressed)
	if vt.LabelShadow.A > 0 {
		fmt.Fprintf(b, "  --btn-%s-text-shadow: 0 -1px 0 %s;\n", name, cssColor(vt.LabelShadow))
	} else {
		fmt.Fprintf(b, "  --btn-%s-text-shadow: none;\n", name)
	}
}

func writeButtonStateColorVars(b *strings.Builder, name, statePrefix string, st design.TactileMaterialState) {
	fmt.Fprintf(b, "  --btn-%s-%sfrom: %s;\n", name, statePrefix, cssColor(st.FaceFrom))
	fmt.Fprintf(b, "  --btn-%s-%sto: %s;\n", name, statePrefix, cssColor(st.FaceTo))
	fmt.Fprintf(b, "  --btn-%s-%sborder: %s;\n", name, statePrefix, cssColor(st.Edge))
	fmt.Fprintf(b, "  --btn-%s-%sfg: %s;\n", name, statePrefix, cssColor(st.Label))
}

func writeButtonVariantShadowVars(b *strings.Builder, name string, vt design.TactileVariantTokens) {
	if vt.IsText {
		return
	}
	fmt.Fprintf(b, "  --btn-%s-shadow: %s;\n", name, cssButtonShadows(vt.Rest))
	fmt.Fprintf(b, "  --btn-%s-hover-shadow: %s;\n", name, cssButtonShadows(vt.Hover))
	fmt.Fprintf(b, "  --btn-%s-active-shadow: %s;\n", name, cssButtonShadows(vt.Pressed))
}

func cssButtonShadows(st design.TactileMaterialState) string {
	parts := []string{
		cssShadowLayer(st.Inset[0], true),
		cssShadowLayer(st.Inset[1], true),
		cssShadowLayer(st.Drop[0], false),
		cssShadowLayer(st.Drop[1], false),
	}
	return strings.Join(parts, ", ")
}

func cssShadowLayer(s design.TactileShadowLayer, inset bool) string {
	prefix := ""
	if inset {
		prefix = "inset "
	}
	if s.Color.A == 0 {
		return prefix + "0 0 0 0 transparent"
	}
	return fmt.Sprintf("%s%s %s %s %s %s", prefix, scaledPx(s.X), scaledPx(s.Y), scaledPx(s.Blur), scaledPx(s.Spread), cssColor(s.Color))
}

func scaledPx(v float32) string {
	if math.Abs(float64(v)) < 1e-6 {
		return "0"
	}
	return fmt.Sprintf("calc(%s * var(--btn-u))", px(v))
}
