package design

import (
	"fmt"
	"math"
	"testing"

	"github.com/egoist/mygo/style"
)

// wcagRelativeLuminance computes WCAG 2.1 relative luminance for an sRGB color.
func wcagRelativeLuminance(c style.Color) float64 {
	linearize := func(ch uint8) float64 {
		v := float64(ch) / 255.0
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*linearize(c.R) + 0.7152*linearize(c.G) + 0.0722*linearize(c.B)
}

// wcagContrastRatio computes the WCAG 2.1 contrast ratio between two opaque colors.
func wcagContrastRatio(a, b style.Color) float64 {
	la, lb := wcagRelativeLuminance(a), wcagRelativeLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func TestWCAG21PaletteContrastGate(t *testing.T) {
	accents := AllAccentSpecs()
	if len(accents) != 5 {
		t.Fatalf("AllAccentSpecs() count = %d, want 5", len(accents))
	}

	for _, spec := range accents {
		for _, dark := range []bool{false, true} {
			mode := pick(dark, "dark", "light")
			p := PaletteForAccent(spec.ID, dark)
			th := BasePalette(dark)
			ApplyPalette(th, p)
			tok := ColorTokensFor(th, spec.ID, false)

			surfaces := []struct {
				name  string
				color style.Color
			}{
				{"Canvas", tok.Canvas},
				{"Surface", tok.Surface},
				{"Sunken", tok.Sunken},
				{"Elevated", tok.Elevated},
			}

			minPri, minSec, minTer, minAcc := math.Inf(1), math.Inf(1), math.Inf(1), math.Inf(1)
			for _, bg := range surfaces {
				pri := wcagContrastRatio(tok.FgPrimary, bg.color)
				sec := wcagContrastRatio(tok.FgSecondary, bg.color)
				ter := wcagContrastRatio(tok.FgTertiary, bg.color)
				acc := wcagContrastRatio(tok.AccentFg, bg.color)

				minPri = math.Min(minPri, pri)
				minSec = math.Min(minSec, sec)
				minTer = math.Min(minTer, ter)
				minAcc = math.Min(minAcc, acc)

				if pri < 7.0 {
					t.Errorf("%s/%s FgPrimary on %s = %.2f:1, want >= 7.0:1", spec.ID, mode, bg.name, pri)
				}
				if sec < 4.5 {
					t.Errorf("%s/%s FgSecondary on %s = %.2f:1, want >= 4.5:1", spec.ID, mode, bg.name, sec)
				}
				if ter < 4.5 {
					t.Errorf("%s/%s FgTertiary on %s = %.2f:1, want >= 4.5:1", spec.ID, mode, bg.name, ter)
				}
				if acc < 4.5 {
					t.Errorf("%s/%s AccentFg on %s = %.2f:1, want >= 4.5:1", spec.ID, mode, bg.name, acc)
				}
				if !(pri > sec && sec > ter) {
					t.Errorf("%s/%s tonal hierarchy violated on %s: Primary=%.2f Secondary=%.2f Tertiary=%.2f", spec.ID, mode, bg.name, pri, sec, ter)
				}

				for _, st := range []struct {
					name  string
					scale StateColorScale
				}{
					{"Active", tok.Active},
					{"Info", tok.Info},
					{"Success", tok.Success},
					{"Warning", tok.Warning},
					{"Danger", tok.Danger},
				} {
					if cr := wcagContrastRatio(st.scale.Fg, bg.color); cr < 4.5 {
						t.Errorf("%s/%s %s.Fg on %s = %.2f:1, want >= 4.5:1", spec.ID, mode, st.name, bg.name, cr)
					}
				}
			}

			onAcc := wcagContrastRatio(tok.FgOnAccent, tok.Accent)
			if onAcc < 4.5 {
				t.Errorf("%s/%s FgOnAccent on Accent = %.2f:1, want >= 4.5:1", spec.ID, mode, onAcc)
			}

			// Verify HighContrast tokens never regress below WCAG AA floors.
			hc := ColorTokensFor(th, spec.ID, true)
			for _, bg := range surfaces {
				if cr := wcagContrastRatio(hc.FgTertiary, bg.color); cr < 4.5 {
					t.Errorf("%s/%s high-contrast FgTertiary on %s = %.2f:1, want >= 4.5:1", spec.ID, mode, bg.name, cr)
				}
				if cr := wcagContrastRatio(hc.AccentFg, bg.color); cr < 4.5 {
					t.Errorf("%s/%s high-contrast AccentFg on %s = %.2f:1, want >= 4.5:1", spec.ID, mode, bg.name, cr)
				}
			}

			t.Logf("%-10s %-5s | min Primary=%.2f Secondary=%.2f Tertiary=%.2f AccentFg=%.2f | OnAccent=%.2f",
				spec.ID, mode, minPri, minSec, minTer, minAcc, onAcc)
		}
	}
}

func TestTypographyFloorAndFontSizeScale(t *testing.T) {
	prevDef := DefaultFontSize()
	SetDefaultFontSize(FontSizeDefault)
	t.Cleanup(func() { SetDefaultFontSize(prevDef) })

	th := BasePalette(false)
	baseSize := th.FontSize
	th.FontSize = ApplyFontSize(baseSize)
	ty := TypeTokensFor(th)

	if ty.Body < 12.9 {
		t.Errorf("default Body = %.2fpx, want >= 12.9px", ty.Body)
	}
	if ty.ShellLabel < 11.5 {
		t.Errorf("default ShellLabel = %.2fpx, want >= 11.5px", ty.ShellLabel)
	}
	if ty.ShellDetail < 11.4 {
		t.Errorf("default ShellDetail = %.2fpx, want >= 11.4px", ty.ShellDetail)
	}
	if !(ty.Body > ty.Caption && ty.Caption > ty.ShellLabel && ty.ShellLabel > ty.ShellDetail) {
		t.Errorf("typography hierarchy violated: Body=%.2f Caption=%.2f ShellLabel=%.2f ShellDetail=%.2f",
			ty.Body, ty.Caption, ty.ShellLabel, ty.ShellDetail)
	}

	specs := AllFontSizeSpecs()
	if len(specs) != 5 {
		t.Fatalf("AllFontSizeSpecs() count = %d, want 5", len(specs))
	}
	var sizes []float32
	for i, sp := range specs {
		sz := baseSize * MainFontSizeFactor * sp.Scale
		sizes = append(sizes, sz)
		if i > 0 {
			if sp.Scale <= specs[i-1].Scale {
				t.Errorf("font size scale not strictly monotonic at %s: %.4f <= %.4f", sp.ID, sp.Scale, specs[i-1].Scale)
			}
			step := sp.Scale - specs[i-1].Scale
			if math.Abs(float64(step-FontSizeStepScale)) > 1e-5 {
				t.Errorf("font size step at %s = %.6f, want uniform %.6f", sp.ID, step, FontSizeStepScale)
			}
		}
	}
	largerPx := baseSize * MainFontSizeFactor * FontSizeSpecFor(FontSizeLarger).Scale
	if largerPx < 14.0 {
		t.Errorf("FontSizeLarger = %.2fpx, want >= 14.0px", largerPx)
	}

	t.Logf("Default TypeTokens (base=%.2f): Body=%.2f Caption=%.2f ShellLabel=%.2f ShellDetail=%.2f | 5 tiers=%s",
		th.FontSize, ty.Body, ty.Caption, ty.ShellLabel, ty.ShellDetail, fmt.Sprintf("%.2f", sizes))
}
