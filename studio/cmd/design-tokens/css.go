package main

import (
	"encoding/base64"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/theme"
	"inferyard/studio/internal/design"
)

type CSSOptions struct {
	FontsDir   string
	FontURLRel string
	EmbedFonts bool
}

type fontFaceSpec struct {
	file   string
	weight int
}

var geistFontFaces = [...]fontFaceSpec{
	{file: "Geist-Regular.ttf", weight: 400},
	{file: "Geist-Medium.ttf", weight: 500},
	{file: "Geist-SemiBold.ttf", weight: 600},
	{file: "Geist-Bold.ttf", weight: 700},
}

func GenerateCSS(opts CSSOptions) (string, error) {
	var b strings.Builder
	b.WriteString("/* Generated from studio/internal/design by studio/cmd/design-tokens. Do not edit by hand. */\n\n")
	if err := writeFontFaces(&b, opts); err != nil {
		return "", err
	}
	writeStaticTokens(&b)
	writeFontSizePresets(&b)
	writeAccentPalettes(&b)
	writeTactileButtons(&b)
	writeUtilityStyles(&b)
	return b.String(), nil
}

func writeFontFaces(b *strings.Builder, opts CSSOptions) error {
	if opts.FontsDir == "" && opts.FontURLRel == "" {
		return nil
	}
	for _, spec := range geistFontFaces {
		src, err := fontFaceURL(opts, spec.file)
		if err != nil {
			return err
		}
		if src == "" {
			continue
		}
		fmt.Fprintf(b, "@font-face {\n  font-family: \"Geist\";\n  src: url(\"%s\") format(\"truetype\");\n  font-weight: %d;\n  font-style: normal;\n  font-display: swap;\n}\n\n", src, spec.weight)
	}
	return nil
}

func fontFaceURL(opts CSSOptions, file string) (string, error) {
	if opts.EmbedFonts {
		if opts.FontsDir == "" {
			return "", fmt.Errorf("--embed-fonts requires --fonts-dir")
		}
		raw, err := os.ReadFile(filepath.Join(opts.FontsDir, file))
		if err != nil {
			return "", fmt.Errorf("read font %s: %w", file, err)
		}
		return "data:font/ttf;base64," + base64.StdEncoding.EncodeToString(raw), nil
	}
	if opts.FontURLRel != "" {
		return escapeURLPath(strings.TrimRight(opts.FontURLRel, "/")) + "/" + url.PathEscape(file), nil
	}
	return "", nil
}

func escapeURLPath(raw string) string {
	prefix := ""
	rest := raw
	if strings.HasPrefix(rest, "file://") {
		prefix = "file://"
		rest = strings.TrimPrefix(rest, "file://")
	}
	parts := strings.Split(rest, "/")
	for i, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		parts[i] = url.PathEscape(seg)
	}
	return prefix + strings.Join(parts, "/")
}

func resolveTokens(accent string, dark bool, fontSizeID string) (design.Tokens, [3]design.TactileButtonMetrics) {
	var tok design.Tokens
	var metrics [3]design.TactileButtonMetrics
	tt := ui.NewTester(func(c *ui.Context) {
		design.SetWindowAccent(c, accent)
		design.SetWindowFontSize(c, fontSizeID)
		t := theme.Palette(dark)
		t.Dark = dark
		design.ApplyPalette(t, design.PaletteForAccent(accent, dark))
		t.Radius, t.Spacing = 8, 4
		t.Font = "Geist"
		t.FontSize = design.ApplyFontSizeFor(c, t.FontSize)
		c.SetTheme(t)
		tok = design.TokensOf(c)
		metrics = [3]design.TactileButtonMetrics{
			design.TactileButtonMetricsFor(c, design.SizeSM),
			design.TactileButtonMetricsFor(c, design.SizeMD),
			design.TactileButtonMetricsFor(c, design.SizeLG),
		}
	}, 400, 200)
	tt.Frame()
	return tok, metrics
}

func writeStaticTokens(b *strings.Builder) {
	tok, _ := resolveTokens(design.AccentCobalt, false, design.FontSizeDefault)
	motion := design.DefaultMotionTokens()
	b.WriteString(":root {\n")
	b.WriteString("  --font-sans: \"Geist\", -apple-system, BlinkMacSystemFont, \"PingFang SC\", \"Segoe UI\", sans-serif;\n")
	fmt.Fprintf(b, "  --space-0: %s;\n", px(tok.Space.Scale.Zero))
	fmt.Fprintf(b, "  --space-1: %s;\n", px(tok.Space.Scale.S1))
	fmt.Fprintf(b, "  --space-2: %s;\n", px(tok.Space.Scale.S2))
	fmt.Fprintf(b, "  --space-3: %s;\n", px(tok.Space.Scale.S3))
	fmt.Fprintf(b, "  --space-4: %s;\n", px(tok.Space.Scale.S4))
	fmt.Fprintf(b, "  --space-5: %s;\n", px(tok.Space.Scale.S5))
	fmt.Fprintf(b, "  --space-6: %s;\n", px(tok.Space.Scale.S6))
	fmt.Fprintf(b, "  --space-7: %s;\n", px(tok.Space.Scale.S7))
	fmt.Fprintf(b, "  --space-8: %s;\n", px(tok.Space.Scale.S8))
	fmt.Fprintf(b, "  --space-9: %s;\n", px(tok.Space.Scale.S9))
	fmt.Fprintf(b, "  --space-10: %s;\n", px(tok.Space.Scale.S10))
	fmt.Fprintf(b, "  --space-12: %s;\n", px(tok.Space.Scale.S12))
	fmt.Fprintf(b, "  --space-rel-atomic: %s;\n", px(tok.Space.Rel.Atomic))
	fmt.Fprintf(b, "  --space-rel-tight: %s;\n", px(tok.Space.Rel.Tight))
	fmt.Fprintf(b, "  --space-rel-group: %s;\n", px(tok.Space.Rel.Group))
	fmt.Fprintf(b, "  --space-rel-section: %s;\n", px(tok.Space.Rel.Section))
	fmt.Fprintf(b, "  --space-rel-chapter: %s;\n", px(tok.Space.Rel.Chapter))
	fmt.Fprintf(b, "  --space-inset-page: %s;\n", px(tok.Space.Inset.Page))
	fmt.Fprintf(b, "  --space-inset-surface: %s;\n", px(tok.Space.Inset.Surface))
	fmt.Fprintf(b, "  --space-inset-nested-x: %s;\n", px(tok.Space.Inset.NestedX))
	fmt.Fprintf(b, "  --space-inset-nested-y: %s;\n", px(tok.Space.Inset.NestedY))
	fmt.Fprintf(b, "  --space-inset-control-large-x: %s;\n", px(tok.Space.Inset.ControlLargeX))
	fmt.Fprintf(b, "  --space-inset-control-x: %s;\n", px(tok.Space.Inset.ControlX))
	fmt.Fprintf(b, "  --space-inset-control-compact: %s;\n", px(tok.Space.Inset.ControlCompact))
	fmt.Fprintf(b, "  --space-inset-control-y: %s;\n", px(tok.Space.Inset.ControlY))
	fmt.Fprintf(b, "  --space-inset-micro-x: %s;\n", px(tok.Space.Inset.MicroX))
	fmt.Fprintf(b, "  --space-inset-micro-y: %s;\n", px(tok.Space.Inset.MicroY))
	fmt.Fprintf(b, "  --space-inset-empty: %s;\n", px(tok.Space.Inset.Empty))
	fmt.Fprintf(b, "  --control-xs: %s;\n", px(tok.Control.XS))
	fmt.Fprintf(b, "  --control-sm: %s;\n", px(tok.Control.SM))
	fmt.Fprintf(b, "  --control-md: %s;\n", px(tok.Control.MD))
	fmt.Fprintf(b, "  --control-lg: %s;\n", px(tok.Control.LG))
	fmt.Fprintf(b, "  --radius-none: %s;\n", px(tok.Radius.None))
	fmt.Fprintf(b, "  --radius-xs: %s;\n", px(tok.Radius.XS))
	fmt.Fprintf(b, "  --radius-sm: %s;\n", px(tok.Radius.SM))
	fmt.Fprintf(b, "  --radius-md: %s;\n", px(tok.Radius.MD))
	fmt.Fprintf(b, "  --radius-lg: %s;\n", px(tok.Radius.LG))
	fmt.Fprintf(b, "  --radius-xl: %s;\n", px(tok.Radius.XL))
	fmt.Fprintf(b, "  --radius-xxl: %s;\n", px(tok.Radius.XXL))
	fmt.Fprintf(b, "  --radius-full: %s;\n", px(tok.Radius.Full))
	fmt.Fprintf(b, "  --radius-surface: %s;\n", px(tok.Radius.Surface))
	fmt.Fprintf(b, "  --radius-inset: %s;\n", px(tok.Radius.Inset))
	fmt.Fprintf(b, "  --radius-control: %s;\n", px(tok.Radius.Control))
	fmt.Fprintf(b, "  --radius-floating: %s;\n", px(tok.Radius.Floating))
	fmt.Fprintf(b, "  --radius-modal: %s;\n", px(tok.Radius.Modal))
	fmt.Fprintf(b, "  --card-padding: %s;\n", px(tok.Card.Padding))
	fmt.Fprintf(b, "  --card-padding-x: %s;\n", px(tok.Card.PaddingX))
	fmt.Fprintf(b, "  --card-padding-y: %s;\n", px(tok.Card.PaddingY))
	fmt.Fprintf(b, "  --card-empty-padding: %s;\n", px(tok.Card.EmptyPadding))
	fmt.Fprintf(b, "  --metric-padding-x: %s;\n", px(tok.Metric.PaddingX))
	fmt.Fprintf(b, "  --metric-padding-y: %s;\n", px(tok.Metric.PaddingY))
	fmt.Fprintf(b, "  --metric-gap: %s;\n", px(tok.Metric.Gap))
	writeStaticScrollbarTokens(b)
	fmt.Fprintf(b, "  --motion-btn-transform: %s;\n", ms(design.ButtonTransformDuration))
	fmt.Fprintf(b, "  --motion-btn-shadow: %s;\n", ms(design.ButtonShadowDuration))
	fmt.Fprintf(b, "  --motion-btn-color: %s;\n", ms(design.ButtonColorDuration))
	fmt.Fprintf(b, "  --motion-page-duration: %s;\n", ms(motion[design.MotionPage].Duration))
	fmt.Fprintf(b, "  --motion-sheet-duration: %s;\n", ms(motion[design.MotionSheet].Duration))
	fmt.Fprintf(b, "  --motion-panel-duration: %s;\n", ms(motion[design.MotionPanel].Duration))
	fmt.Fprintf(b, "  --motion-tooltip-duration: %s;\n", ms(motion[design.MotionTooltip].Duration))
	b.WriteString("  --motion-ease-out: cubic-bezier(0.22, 1, 0.36, 1);\n")
	b.WriteString("  --motion-ease-in: cubic-bezier(0.4, 0, 1, 1);\n")
	b.WriteString("  --motion-ease-recede: cubic-bezier(0.2, 0.9, 0.1, 1);\n")
	b.WriteString("}\n\n")
}

func writeFontSizePresets(b *strings.Builder) {
	writeFontSizeBlock(b, ":root", design.FontSizeDefault)
	for _, spec := range design.AllFontSizeSpecs() {
		writeFontSizeBlock(b, fmt.Sprintf(":root[data-font-size=%q]", spec.ID), spec.ID)
	}
}

func writeFontSizeBlock(b *strings.Builder, selector, fontSizeID string) {
	tok, metrics := resolveTokens(design.AccentCobalt, false, fontSizeID)
	fmt.Fprintf(b, "%s {\n", selector)
	fmt.Fprintf(b, "  --font-size-base: %s;\n", px(tok.Type.Body))
	fmt.Fprintf(b, "  --type-page-title: %s;\n", px(tok.Type.PageTitle))
	fmt.Fprintf(b, "  --type-header-title: %s;\n", px(tok.Type.HeaderTitle))
	fmt.Fprintf(b, "  --type-card-title: %s;\n", px(tok.Type.CardTitle))
	fmt.Fprintf(b, "  --type-section: %s;\n", px(tok.Type.Section))
	fmt.Fprintf(b, "  --type-metric: %s;\n", px(tok.Type.Metric))
	fmt.Fprintf(b, "  --type-metric-large: %s;\n", px(tok.Type.MetricLarge))
	fmt.Fprintf(b, "  --type-body: %s;\n", px(tok.Type.Body))
	fmt.Fprintf(b, "  --type-caption: %s;\n", px(tok.Type.Caption))
	fmt.Fprintf(b, "  --type-shell-label: %s;\n", px(tok.Type.ShellLabel))
	fmt.Fprintf(b, "  --type-shell-detail: %s;\n", px(tok.Type.ShellDetail))
	writeButtonSizeVars(b, "sm", metrics[0])
	writeButtonSizeVars(b, "md", metrics[1])
	writeButtonSizeVars(b, "lg", metrics[2])
	b.WriteString("}\n\n")
}

func writeButtonSizeVars(b *strings.Builder, name string, m design.TactileButtonMetrics) {
	fmt.Fprintf(b, "  --btn-%s-height: %s;\n", name, px(m.Height))
	fmt.Fprintf(b, "  --btn-%s-u: %s;\n", name, fmtNum(float64(m.U), 4))
	fmt.Fprintf(b, "  --btn-%s-font-size: %s;\n", name, px(m.LabelSize))
	fmt.Fprintf(b, "  --btn-%s-padding-x: %s;\n", name, px(m.PaddingX))
	fmt.Fprintf(b, "  --btn-%s-icon-padding-x: %s;\n", name, px(m.IconPaddingX))
	fmt.Fprintf(b, "  --btn-%s-gap: %s;\n", name, px(m.IconGap))
	fmt.Fprintf(b, "  --btn-%s-radius: %s;\n", name, px(m.Radius))
	fmt.Fprintf(b, "  --btn-%s-icon-size: %s;\n", name, px(m.IconSize))
	fmt.Fprintf(b, "  --btn-%s-arrow-size: %s;\n", name, px(m.ArrowSize))
	fmt.Fprintf(b, "  --btn-%s-arrow-gap: %s;\n", name, px(m.ArrowGap))
	fmt.Fprintf(b, "  --btn-%s-arrow-nudge-x: %s;\n", name, px(m.ArrowNudgeX))
	fmt.Fprintf(b, "  --btn-%s-underline-offset: %s;\n", name, px(m.UnderlineOffset))
}

func writeAccentPalettes(b *strings.Builder) {
	for _, spec := range design.AllAccentSpecs() {
		writePaletteBlock(b, spec.ID, false)
		writePaletteBlock(b, spec.ID, true)
	}
}

func paletteSelector(accent string, dark bool) string {
	return paletteSelectorWithSuffix(accent, dark, "")
}

func paletteSelectorWithSuffix(accent string, dark bool, suffix string) string {
	mode := "light"
	if dark {
		mode = "dark"
	}
	var sels []string
	if accent == design.AccentCobalt && !dark {
		sels = append(sels, ":root"+suffix, `:root[data-theme="light"]`+suffix, `:root[data-accent="cobalt"]`+suffix)
	} else if accent == design.AccentCobalt && dark {
		sels = append(sels, `:root[data-theme="dark"]`+suffix)
	} else if !dark {
		sels = append(sels, fmt.Sprintf(":root[data-accent=%q]%s", accent, suffix))
	}
	sels = append(sels, fmt.Sprintf(":root[data-accent=%q][data-theme=%q]%s", accent, mode, suffix))
	return strings.Join(sels, ",\n")
}

func writePaletteBlock(b *strings.Builder, accent string, dark bool) {
	tok, _ := resolveTokens(accent, dark, design.FontSizeDefault)
	c := tok.Color
	fmt.Fprintf(b, "%s {\n", paletteSelector(accent, dark))
	if dark {
		b.WriteString("  color-scheme: dark;\n")
	} else {
		b.WriteString("  color-scheme: light;\n")
	}
	writeColorTokenVars(b, c)
	writeStateScaleVars(b, "neutral", c.Neutral)
	writeStateScaleVars(b, "active", c.Active)
	writeStateScaleVars(b, "info", c.Info)
	writeStateScaleVars(b, "success", c.Success)
	writeStateScaleVars(b, "warning", c.Warning)
	writeStateScaleVars(b, "danger", c.Danger)
	for i, ch := range c.Chart {
		fmt.Fprintf(b, "  --color-chart-%d: %s;\n", i+1, cssColor(ch))
	}
	fmt.Fprintf(b, "  --shadow-xs: %s;\n", cssElevation(tok.Elevation.XS))
	fmt.Fprintf(b, "  --shadow-md: %s;\n", cssElevation(tok.Elevation.MD))
	fmt.Fprintf(b, "  --shadow-lg: %s;\n", cssElevation(tok.Elevation.LG))
	writePaletteScrollbarVars(b, c, dark)
	writeDangerButtonColorVars(b, accent, dark, c)
	b.WriteString("}\n\n")
	fmt.Fprintf(b, "%s {\n", paletteSelectorWithSuffix(accent, dark, " .iy-btn"))
	writeDangerButtonShadowVars(b, accent, dark, c)
	b.WriteString("}\n\n")
}

func writeColorTokenVars(b *strings.Builder, c design.ColorTokens) {
	fmt.Fprintf(b, "  --color-canvas: %s;\n", cssColor(c.Canvas))
	fmt.Fprintf(b, "  --color-sunken: %s;\n", cssColor(c.Sunken))
	fmt.Fprintf(b, "  --color-surface: %s;\n", cssColor(c.Surface))
	fmt.Fprintf(b, "  --color-surface-hover: %s;\n", cssColor(c.SurfaceHover))
	fmt.Fprintf(b, "  --color-surface-pressed: %s;\n", cssColor(c.SurfacePressed))
	fmt.Fprintf(b, "  --color-elevated: %s;\n", cssColor(c.Elevated))
	fmt.Fprintf(b, "  --color-backdrop: %s;\n", cssColor(c.Backdrop))
	fmt.Fprintf(b, "  --color-border-subtle: %s;\n", cssColor(c.BorderSubtle))
	fmt.Fprintf(b, "  --color-border-default: %s;\n", cssColor(c.BorderDefault))
	fmt.Fprintf(b, "  --color-border-strong: %s;\n", cssColor(c.BorderStrong))
	fmt.Fprintf(b, "  --color-border-focus: %s;\n", cssColor(c.BorderFocus))
	fmt.Fprintf(b, "  --color-fg-primary: %s;\n", cssColor(c.FgPrimary))
	fmt.Fprintf(b, "  --color-fg-secondary: %s;\n", cssColor(c.FgSecondary))
	fmt.Fprintf(b, "  --color-fg-tertiary: %s;\n", cssColor(c.FgTertiary))
	fmt.Fprintf(b, "  --color-fg-disabled: %s;\n", cssColor(c.FgDisabled))
	fmt.Fprintf(b, "  --color-fg-on-accent: %s;\n", cssColor(c.FgOnAccent))
	fmt.Fprintf(b, "  --color-accent: %s;\n", cssColor(c.Accent))
	fmt.Fprintf(b, "  --color-accent-hover: %s;\n", cssColor(c.AccentHover))
	fmt.Fprintf(b, "  --color-accent-pressed: %s;\n", cssColor(c.AccentPressed))
	fmt.Fprintf(b, "  --color-accent-subtle-bg: %s;\n", cssColor(c.AccentSubtleBg))
	fmt.Fprintf(b, "  --color-accent-selection: %s;\n", cssColor(c.AccentSelection))
}

func writeStateScaleVars(b *strings.Builder, name string, s design.StateColorScale) {
	fmt.Fprintf(b, "  --state-%s-solid: %s;\n", name, cssColor(s.Solid))
	fmt.Fprintf(b, "  --state-%s-fg: %s;\n", name, cssColor(s.Fg))
	fmt.Fprintf(b, "  --state-%s-subtle-bg: %s;\n", name, cssColor(s.SubtleBg))
	fmt.Fprintf(b, "  --state-%s-border: %s;\n", name, cssColor(s.Border))
}

func cssColor(c ui.Color) string {
	if c.A == 0 {
		return "transparent"
	}
	if c.A == 255 {
		return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
	}
	return fmt.Sprintf("rgba(%d, %d, %d, %s)", c.R, c.G, c.B, fmtNum(float64(c.A)/255.0, 3))
}

func cssElevation(s design.ShadowSpec) string {
	if s.Color.A == 0 {
		return "none"
	}
	return fmt.Sprintf("%s %s %s %s %s", px(s.X), px(s.Y), px(s.Blur), px(s.Spread), cssColor(s.Color))
}

func px(v float32) string {
	if math.Abs(float64(v)) < 1e-6 {
		return "0"
	}
	return fmtNum(float64(v), 2) + "px"
}

func ms(d time.Duration) string {
	return strconv.FormatInt(d.Milliseconds(), 10) + "ms"
}

func fmtNum(v float64, decimals int) string {
	s := strconv.FormatFloat(v, 'f', decimals, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	if s == "-0" {
		return "0"
	}
	return s
}
