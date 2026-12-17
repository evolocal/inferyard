package main

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestGenerateCSSGestaltSpaceTokens(t *testing.T) {
	css, err := GenerateCSS(CSSOptions{})
	if err != nil {
		t.Fatalf("GenerateCSS failed: %v", err)
	}

	requiredTokens := []string{
		"--space-0: 0;",
		"--space-1: 4px;",
		"--space-2: 8px;",
		"--space-3: 12px;",
		"--space-4: 16px;",
		"--space-5: 20px;",
		"--space-6: 24px;",
		"--space-7: 28px;",
		"--space-8: 32px;",
		"--space-9: 36px;",
		"--space-10: 40px;",
		"--space-12: 48px;",
		"--space-rel-atomic: 4px;",
		"--space-rel-tight: 8px;",
		"--space-rel-group: 12px;",
		"--space-rel-section: 16px;",
		"--space-rel-chapter: 24px;",
		"--space-inset-page: 24px;",
		"--space-inset-surface: 16px;",
		"--space-inset-nested-x: 12px;",
		"--space-inset-nested-y: 8px;",
		"--space-inset-control-large-x: 16px;",
		"--space-inset-control-x: 12px;",
		"--space-inset-control-compact: 8px;",
		"--space-inset-control-y: 4px;",
		"--space-inset-micro-x: 8px;",
		"--space-inset-micro-y: 4px;",
		"--space-inset-empty: 32px;",
		"--card-padding: 16px;",
		"--card-padding-x: 16px;",
		"--card-padding-y: 16px;",
	}
	for _, want := range requiredTokens {
		if !strings.Contains(css, want) {
			t.Errorf("generated CSS missing token declaration %q", want)
		}
	}

	legacyTokens := []string{
		"--space-hairline:",
		"--space-tight:",
		"--space-row:",
		"--space-stack:",
		"--space-card-gap:",
		"--space-inset:",
	}
	for _, old := range legacyTokens {
		if strings.Contains(css, old) {
			t.Errorf("generated CSS still emits legacy token %q", old)
		}
	}

	if violations := findNon4pxCSSSpacing(css); len(violations) > 0 {
		t.Errorf("generated CSS contains non-4px spacing:\n%s", strings.Join(violations, "\n"))
	}
}

var (
	generatedSpacingPropRe = regexp.MustCompile(`(?i)(?:^|[;\s{])((?:padding|padding-top|padding-right|padding-bottom|padding-left|margin|margin-top|margin-right|margin-bottom|margin-left|gap|row-gap|column-gap|--space-[a-z0-9-]+|--card-padding[a-z-]*|--metric-(?:padding-[xy]|gap)|--btn-[a-z-]+-(?:padding-x|icon-padding-x|gap|arrow-gap)))\s*:\s*([^;}\n]+)`)
	generatedSpacingPxRe   = regexp.MustCompile(`(-?\d+(?:\.\d+)?)px`)
)

func findNon4pxCSSSpacing(css string) []string {
	var violations []string
	for _, m := range generatedSpacingPropRe.FindAllStringSubmatch(css, -1) {
		for _, pm := range generatedSpacingPxRe.FindAllStringSubmatch(m[2], -1) {
			v, parseErr := strconv.ParseFloat(pm[1], 64)
			if parseErr != nil {
				continue
			}
			rem := math.Mod(math.Abs(v), 4.0)
			if rem > 1e-6 && math.Abs(rem-4.0) > 1e-6 {
				violations = append(violations, strings.TrimSpace(m[1])+": "+strings.TrimSpace(m[2]))
			}
		}
	}
	return violations
}

func TestFindNon4pxCSSSpacingRejectsViolations(t *testing.T) {
	sample := `:root {
  --metric-padding-y: 13px;
  --btn-md-padding-x: 13px;
  --btn-md-icon-padding-x: 9px;
  --space-rel-tight: 7px;
  --card-padding-x: 16px;
}
`
	hits := findNon4pxCSSSpacing(sample)
	if len(hits) != 4 {
		t.Fatalf("expected 4 violations from mutated CSS sample, got %d: %v", len(hits), hits)
	}
}

func TestGenerateCSSScrollbarTokensAndMediaGuards(t *testing.T) {
	css, err := GenerateCSS(CSSOptions{})
	if err != nil {
		t.Fatalf("GenerateCSS failed: %v", err)
	}
	required := []string{
		"--scrollbar-thumb-width: 4px;",
		"--scrollbar-track-width: 10px;",
		"--scrollbar-gutter: 12px;",
		"--scrollbar-min-length: 32px;",
		"--scrollbar-max-ratio: 0.4;",
		"--scrollbar-thumb:",
		"--scrollbar-hover:",
		"--scrollbar-active:",
		"@media (prefers-reduced-motion: reduce)",
		"@media (forced-colors: active)",
	}
	for _, want := range required {
		if !strings.Contains(css, want) {
			t.Errorf("generated CSS missing %q", want)
		}
	}
	// Verify scrollbar color tokens are emitted in both light and dark theme blocks.
	if strings.Count(css, "--scrollbar-thumb:") < 2 {
		t.Fatalf("expected --scrollbar-thumb in both light and dark themes, got %d occurrences", strings.Count(css, "--scrollbar-thumb:"))
	}
	// Verify forced-colors selector matches palette specificity (:root[data-accent][data-theme]) and appears after palettes.
	paletteIdx := strings.LastIndex(css, `:root[data-accent="cobalt"][data-theme="light"]`)
	fcIdx := strings.Index(css, "@media (forced-colors: active)")
	fcSelIdx := strings.Index(css, ":root[data-accent][data-theme]")
	if paletteIdx < 0 || fcIdx < paletteIdx || fcSelIdx < fcIdx {
		t.Fatalf("forced-colors block must override themed :root[data-accent][data-theme] rules: palette=%d fc=%d sel=%d", paletteIdx, fcIdx, fcSelIdx)
	}
}
