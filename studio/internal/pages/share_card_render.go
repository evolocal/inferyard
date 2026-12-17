package pages

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"image"
	"image/png"
	"inferyard/studio/internal/design"
	"math"
	"strings"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
)

func shareCardThemeFor(accent string, dark bool) *ui.Theme {
	ensureGeistFont()
	t := design.BasePalette(dark)
	t.Dark = dark
	applyPalette(t, paletteForAccent(core.NormalizeAccent(accent), dark))
	t.Radius, t.Spacing, t.Font, t.FontSize = 8, 4, geistFontFamily, 13
	return t
}

type shareCardPalette struct {
	bg, ink, muted, faint, rule, grid, soft, logoBg, accent ui.Color
	bars                                                    [4]ui.Color
}

func deriveShareCardPalette(accent string, dark bool) shareCardPalette {
	norm := core.NormalizeAccent(accent)
	p := paletteForAccent(norm, dark)
	bg := pick(dark, p.Background, p.Surface)
	hero := pick(dark && norm != core.AccentMono, p.Chart[0], p.Accent)
	bars := [4]ui.Color{hero, hero.Mix(bg, .34), hero.Mix(bg, .61), p.Muted.Mix(bg, .12)}
	if dark {
		bars[1], bars[2] = hero.Mix(bg, .24), hero.Mix(bg, .46)
	}
	if norm == core.AccentMono {
		bars = [4]ui.Color{hero, hero.Mix(bg, .25), hero.Mix(bg, .46), hero.Mix(bg, .66)}
	}
	return shareCardPalette{
		bg: bg, ink: p.Text, muted: p.Muted, faint: p.Tertiary.Mix(p.Muted, .45), rule: p.Border,
		grid: p.BorderSubtle, soft: p.Sunken, logoBg: ui.Hex("#f8fafc"), accent: hero, bars: bars,
	}
}

func resolveShareCardDark(themeMode string, studioDark bool) bool {
	switch core.NormalizeTheme(themeMode) {
	case core.ThemeLight:
		return false
	case core.ThemeDark:
		return true
	default:
		return studioDark
	}
}

func shareCardCanvasWidth(ratio shareCardRatio) int {
	return pick(ratio == shareRatioPortrait, 580, 1120)
}

func shareCardHardwareText(spec shareCardSpec, opts shareCardOptions) string {
	if opts.HideHardware {
		return ""
	}
	return strings.TrimSpace(spec.Hardware)
}

func fmtShareFloat(v *float64, verb string) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf(verb, *v)
}

func cmpDescFloatPtr(a, b *float64) int {
	if a != nil && b != nil {
		return cmp.Compare(*b, *a)
	}
	if a != nil {
		return -1
	}
	if b != nil {
		return 1
	}
	return 0
}

const (
	shareCardRenderScale  float32 = 2
	shareCardProbeHeight  int     = 2400
	shareCardMinHeight    int     = 240
	shareCardMaxHeight    int     = 3600
	shareCardDefaultRatio         = shareRatioLandscape
)

func niceAxisScale(maxVal, minCeil float64) (float64, []float64) {
	if maxVal <= 0 {
		maxVal = minCeil
	}
	target := max(maxVal*1.12, minCeil)
	if target <= 20 && minCeil == 20 {
		return 20, []float64{20, 15, 10, 5}
	}
	if target <= 100 && minCeil == 100 {
		return 100, []float64{100, 75, 50, 25}
	}
	rawStep := target / 3.0
	exp := math.Pow(10, math.Floor(math.Log10(rawStep)))
	norm := rawStep / exp
	mult := 10.0
	for _, cand := range []float64{1.0, 1.5, 2.0, 2.5, 5.0} {
		if norm <= cand {
			mult = cand
			break
		}
	}
	step := mult * exp
	if step >= 1 {
		step = math.Ceil(step)
	}
	steps := max(3, int(math.Ceil(target/step)))
	if steps > 4 {
		step *= 2
		steps = max(3, int(math.Ceil(target/step)))
	}
	ticks := make([]float64, 0, steps)
	for i := steps; i >= 1; i-- {
		ticks = append(ticks, step*float64(i))
	}
	return step * float64(steps), ticks
}

func formatAxisTick(v float64) string {
	if math.Abs(v-math.Round(v)) < 0.05 {
		return fmt.Sprintf("%.0f", math.Round(v))
	}
	return fmt.Sprintf("%.1f", v)
}

func renderShareCardPNG(spec shareCardSpec, opts shareCardOptions) ([]byte, *image.RGBA, error) {
	if len(spec.Entries) == 0 {
		return nil, nil, errors.New("share card has no entries")
	}
	width, dark := shareCardCanvasWidth(opts.Ratio), resolveShareCardDark(opts.ThemeMode, opts.StudioDark)
	var measuredH float32
	tt := ui.NewTesterWith(func(c *ui.Context) {
		renderShareCardView(c, spec, opts, func(h float32) { measuredH = max(measuredH, h) })
	}, width, shareCardProbeHeight, ui.TesterOptions{Dark: dark, Preferences: ui.Preferences{ReduceMotion: true}})
	tt.SetSize(width, min(shareCardMaxHeight, max(shareCardMinHeight, int(math.Ceil(float64(measuredH))))))
	tt.SetScale(shareCardRenderScale)
	img := tt.Image()
	if img == nil || img.Bounds().Empty() {
		return nil, nil, errors.New("offscreen render produced empty image")
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), img, nil
}
