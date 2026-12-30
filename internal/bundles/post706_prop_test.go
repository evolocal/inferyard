package bundles

import (
	"encoding/json"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

func drawHintIntValue(t *rapid.T, label string) (any, int, bool) {
	mode := rapid.IntRange(0, 4).Draw(t, label+"_mode")
	if mode == 0 {
		return nil, 0, false
	}
	v := rapid.IntRange(-512, 65536).Draw(t, label+"_val")
	switch mode {
	case 1:
		return v, v, true
	case 2:
		return int64(v), v, true
	case 3:
		return json.Number(strconv.Itoa(v)), v, true
	default:
		if v < 0 {
			return int32(v), v, true
		}
		return uint32(v), v, true
	}
}

func expectedRecommendedContext(profile string, defTok, reasTok int) int {
	if profile == "os-ops.v1" {
		return 32768
	}
	target := max(0, defTok, reasTok)
	switch {
	case target >= 32768:
		return 32768
	case target >= 8192:
		return 16384
	default:
		return 8192
	}
}

func TestPropG22RecommendedContextSizeTiersAndMonotonicity(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		profile := rapid.SampledFrom([]string{"", "os-ops.v1", "standard.v1", "vision.v1", "custom"}).Draw(t, "profile")
		defRaw, defVal, hasDef := drawHintIntValue(t, "default_max")
		reasRaw, reasVal, hasReas := drawHintIntValue(t, "reasoning_max")

		hints := map[string]any{}
		if profile != "" {
			hints["profile"] = profile
		}
		if hasDef {
			hints["default_max_tokens"] = defRaw
		}
		if hasReas {
			hints["reasoning_max_tokens"] = reasRaw
		}

		unknownName := "unknown-prop-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(t, "unknown_name")
		got := RecommendedContextSize(map[string]any{"execution_hints": hints}, unknownName)

		effDef := 0
		if hasDef {
			effDef = defVal
		}
		effReas := 0
		if hasReas {
			effReas = reasVal
		}
		want := expectedRecommendedContext(profile, effDef, effReas)
		if got != want {
			t.Fatalf("RecommendedContextSize(profile=%q def=%v reas=%v) = %d, want %d", profile, defRaw, reasRaw, got, want)
		}

		swapped := map[string]any{}
		if profile != "" {
			swapped["profile"] = profile
		}
		if hasDef {
			swapped["reasoning_max_tokens"] = defRaw
		}
		if hasReas {
			swapped["default_max_tokens"] = reasRaw
		}
		gotSwap := RecommendedContextSize(map[string]any{"execution_hints": swapped}, unknownName)
		if gotSwap != got {
			t.Fatalf("key symmetry broken: normal=%d swapped=%d (profile=%q def=%v reas=%v)", got, gotSwap, profile, defRaw, reasRaw)
		}

		deltaDef := rapid.IntRange(0, 32768).Draw(t, "delta_def")
		deltaReas := rapid.IntRange(0, 32768).Draw(t, "delta_reas")
		higher := map[string]any{}
		if profile != "" {
			higher["profile"] = profile
		}
		higher["default_max_tokens"] = max(0, effDef) + deltaDef
		higher["reasoning_max_tokens"] = max(0, effReas) + deltaReas
		gotHigher := RecommendedContextSize(map[string]any{"execution_hints": higher}, unknownName)
		if gotHigher < got {
			t.Fatalf("monotonicity violated: base=%d higher=%d (profile=%q def=%d+%d reas=%d+%d)", got, gotHigher, profile, effDef, deltaDef, effReas, deltaReas)
		}

		target := max(0, effDef, effReas)
		if got < 8192 {
			t.Fatalf("RecommendedContextSize=%d fell below 8192 floor", got)
		}
		if target < 16384 && got <= target {
			t.Fatalf("insufficient prompt headroom: target=%d got=%d", target, got)
		}
	})
}

func TestPropG22RecommendedContextSizeEmbeddedSuitesHeadroom(t *testing.T) {
	names, err := BundleNames()
	if err != nil || len(names) == 0 {
		t.Fatalf("BundleNames: %v %v", names, err)
	}

	docs := make(map[string]map[string]any, len(names))
	for _, name := range names {
		_, _, doc, resolveErr := ResolveSpec(name)
		if resolveErr != nil {
			t.Fatalf("ResolveSpec(%q): %v", name, resolveErr)
		}
		docs[name] = doc
	}

	rapid.Check(t, func(t *rapid.T) {
		name := rapid.SampledFrom(names).Draw(t, "suite")
		byName := RecommendedContextSize(nil, name)
		byDoc := RecommendedContextSize(docs[name], "")
		if byName != byDoc {
			t.Fatalf("suite %s: byName=%d != byDoc=%d", name, byName, byDoc)
		}
		if byName != 8192 && byName != 16384 && byName != 32768 {
			t.Fatalf("suite %s: unexpected context tier %d", name, byName)
		}

		hints := EffectiveExecutionHints(nil, name)
		maxTok := 0
		for _, k := range []string{"default_max_tokens", "reasoning_max_tokens"} {
			if n, ok := asInt64(hints[k]); ok && int(n) > maxTok {
				maxTok = int(n)
			}
		}
		if prof, _ := hints["profile"].(string); prof == "os-ops.v1" && byName != 32768 {
			t.Fatalf("os-ops.v1 suite %s got context %d, want 32768", name, byName)
		}
		if name == "zh-os-ops" && byName != 32768 {
			t.Fatalf("zh-os-ops got context %d, want 32768", byName)
		}
		if maxTok < 32768 && byName <= maxTok {
			t.Fatalf("suite %s context %d leaves no prompt headroom above max_tokens=%d", name, byName, maxTok)
		}

		boosted := max(maxTok, rapid.SampledFrom([]int{8192, 16384, 32768}).Draw(t, "boosted_max"))
		inlineOverride := map[string]any{
			"execution_hints": map[string]any{
				"reasoning_max_tokens": boosted,
			},
		}
		mergedCtx := RecommendedContextSize(inlineOverride, name)
		if mergedCtx < byName {
			t.Fatalf("suite %s inline boost %d lowered context from %d to %d", name, boosted, byName, mergedCtx)
		}
		if boosted >= 32768 && mergedCtx != 32768 {
			t.Fatalf("suite %s inline boost %d gave %d, want 32768", name, boosted, mergedCtx)
		}
	})
}
