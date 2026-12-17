package main

import (
	"fmt"
	"strings"

	"inferyard/studio/internal/design"
)

func writeStaticScrollbarTokens(b *strings.Builder) {
	fmt.Fprintf(b, "  --scrollbar-thumb-width: %s;\n", px(design.ScrollbarThumbWidth))
	fmt.Fprintf(b, "  --scrollbar-track-width: %s;\n", px(design.ScrollbarTrackWidth))
	fmt.Fprintf(b, "  --scrollbar-gutter: %s;\n", px(design.ScrollbarGutter))
	fmt.Fprintf(b, "  --scrollbar-min-length: %s;\n", px(design.ScrollbarMinThumbLength))
	fmt.Fprintf(b, "  --scrollbar-max-ratio: %s;\n", fmtNum(float64(design.ScrollbarMaxThumbRatio), 2))
}

func writePaletteScrollbarVars(b *strings.Builder, c design.ColorTokens, dark bool) {
	sb := design.ScrollbarStyleFor(c.FgPrimary, dark, false)
	fmt.Fprintf(b, "  --scrollbar-thumb: %s;\n", cssColor(sb.Thumb))
	fmt.Fprintf(b, "  --scrollbar-hover: %s;\n", cssColor(sb.Hover))
	fmt.Fprintf(b, "  --scrollbar-active: %s;\n", cssColor(sb.Active))
}
