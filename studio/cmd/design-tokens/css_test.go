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

	spacingPropRe := regexp.MustCompile(`(?i)\b(padding|padding-top|padding-right|padding-bottom|padding-left|margin|margin-top|margin-right|margin-bottom|margin-left|gap|row-gap|column-gap|--space-[a-z0-9-]+|--card-padding[a-z-]*|--metric-(?:padding-[xy]|gap)|--btn-[a-z-]+-(?:px|icon-px|icon-gap|arrow-gap))\s*:\s*([^;}\n]+)`)
	pxRe := regexp.MustCompile(`(-?\d+(?:\.\d+)?)px`)
	for _, m := range spacingPropRe.FindAllStringSubmatch(css, -1) {
		for _, pm := range pxRe.FindAllStringSubmatch(m[2], -1) {
			v, parseErr := strconv.ParseFloat(pm[1], 64)
			if parseErr != nil {
				t.Fatalf("parse px value %q in %q: %v", pm[1], m[0], parseErr)
			}
			rem := math.Mod(math.Abs(v), 4.0)
			if rem > 1e-6 && math.Abs(rem-4.0) > 1e-6 {
				t.Errorf("generated CSS contains non-4px spacing %q", strings.TrimSpace(m[0]))
			}
		}
	}
}
