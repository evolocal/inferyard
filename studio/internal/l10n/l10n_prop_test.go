package l10n

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestPropL10nLocaleParityAndPlaceholderSafety covers INF-SUI1-156eca43-80:
// en and zh-Hans catalogs share identical key and placeholder sets, T/TR never return empty or raw keys,
// Tf/TRf safely substitute placeholders without panicking on odd/missing/extra or brace-bearing args,
// and locale normalization always resolves to a supported locale.
func TestPropL10nLocaleParityAndPlaceholderSafety(t *testing.T) {
	en := defaultCatalog.mustLoad(LanguageEn)
	zh := defaultCatalog.mustLoad(LanguageZhHans)

	if len(en) == 0 || len(en) != len(zh) {
		t.Fatalf("catalog size mismatch: en=%d zh-Hans=%d", len(en), len(zh))
	}
	keys := make([]string, 0, len(en))
	for k := range en {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	localeGen := rapid.OneOf(
		rapid.SampledFrom([]string{
			"", "en", "en-US", "en_GB", "EN-us", "zh-Hans", "zh-CN", "zh_CN.UTF-8",
			"zh-SG", "zh", "zh-Hans-CN", "fr-FR", "de", "ja-JP", "invalid", "system", "auto",
		}),
		rapid.StringOfN(rapid.RuneFrom([]rune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_ .@")), 0, 16, 16),
	)

	valGen := rapid.SampledFrom([]any{
		"alpha",
		"value-with-{other}-braces",
		"{nested}",
		"",
		0,
		1,
		2,
		42,
		12345,
		-7,
	})

	rapid.Check(t, func(rt *rapid.T) {
		key := rapid.SampledFrom(keys).Draw(rt, "key")
		loc := localeGen.Draw(rt, "locale")

		// 1. Cross-locale key & placeholder parity.
		enVal, okEn := en[key]
		zhVal, okZh := zh[key]
		if !okEn || !okZh {
			rt.Fatalf("key %q missing in catalog: en=%v zh-Hans=%v", key, okEn, okZh)
		}
		enPH := extractPlaceholders(enVal)
		zhPH := extractPlaceholders(zhVal)
		if !slices.Equal(enPH, zhPH) {
			rt.Fatalf("placeholder mismatch for %q: en=%v zh-Hans=%v", key, enPH, zhPH)
		}

		// 2. Locale normalization always resolves to a supported catalog locale (or LanguageSystem for NormalizeLanguage).
		normSetting := NormalizeLanguage(loc)
		if normSetting != LanguageSystem && normSetting != LanguageEn && normSetting != LanguageZhHans {
			rt.Fatalf("NormalizeLanguage(%q) = %q, not in supported set", loc, normSetting)
		}
		if !isPseudoLocale(normalizeTag(loc)) {
			resolved := resolveDisplayLocale(loc)
			if resolved != LanguageEn && resolved != LanguageZhHans {
				rt.Fatalf("resolveDisplayLocale(%q) = %q, want %q or %q", loc, resolved, LanguageEn, LanguageZhHans)
			}
		}

		// 3. T(loc, key) and TR(key) never return empty or raw key.
		renderedT := T(loc, key)
		if strings.TrimSpace(renderedT) == "" || renderedT == key {
			rt.Fatalf("T(%q, %q) = %q (empty or raw key leaked)", loc, key, renderedT)
		}

		restore := SetTestLocale(loc)
		renderedTR := TR(key)
		if strings.TrimSpace(renderedTR) == "" || renderedTR == key {
			restore()
			rt.Fatalf("TR(%q) with locale %q = %q (empty or raw key leaked)", key, loc, renderedTR)
		}

		// 4. Tf / TRf with all declared placeholders supplied replaces every placeholder.
		if len(enPH) > 0 {
			kv := make([]any, 0, len(enPH)*2+3)
			for _, ph := range enPH {
				kv = append(kv, ph, "VAL_"+ph)
			}
			// Optionally append an extra pair or a dangling odd key.
			if rapid.Bool().Draw(rt, "extraPair") {
				kv = append(kv, "unused_extra_key", valGen.Draw(rt, "extraVal"))
			}
			if rapid.Bool().Draw(rt, "oddTrailing") {
				kv = append(kv, "dangling_odd_arg")
			}
			gotTf := Tf(loc, key, kv...)
			gotTRf := TRf(key, kv...)
			if strings.TrimSpace(gotTf) == "" || gotTf == key {
				restore()
				rt.Fatalf("Tf(%q, %q, ...) returned empty or raw key: %q", loc, key, gotTf)
			}
			if strings.TrimSpace(gotTRf) == "" || gotTRf == key {
				restore()
				rt.Fatalf("TRf(%q, ...) returned empty or raw key: %q", key, gotTRf)
			}
			for _, ph := range enPH {
				if strings.Contains(gotTf, "{"+ph+"}") || strings.Contains(gotTf, "{"+ph+",") {
					restore()
					rt.Fatalf("Tf(%q, %q) left unreplaced placeholder {%s} in %q", loc, key, ph, gotTf)
				}
			}
		}

		// 5. Tf / TRf never panic on arbitrary odd/missing/non-string/brace-bearing kv args.
		randKVLen := rapid.IntRange(0, 7).Draw(rt, "randKVLen")
		randKV := make([]any, randKVLen)
		for i := range randKV {
			if i%2 == 0 && rapid.Bool().Draw(rt, "usePHName") && len(enPH) > 0 {
				randKV[i] = rapid.SampledFrom(enPH).Draw(rt, "ph")
			} else {
				randKV[i] = valGen.Draw(rt, "arg")
			}
		}
		_ = Tf(loc, key, randKV...)
		_ = TRf(key, randKV...)
		restore()
	})
}
