package inferyard

import (
	"testing"

	"pgregory.net/rapid"
)

func TestPropCanonicalBundleNameZhCoreV3OnlyAndIdempotent(t *testing.T) {
	knownBundleGen := rapid.SampledFrom([]string{
		"zh-core",
		"zh-core-v3",
		"zh-core-v2",
		"zh-core-v1",
		"zh-core-v4",
		"zh-os-ops-v1",
		"zh-os-ops",
		"zh-svg-pelican-v1",
		"zh-svg-pelican",
		"zh-vision-v1",
		"zh-vision",
		"agent-interaction-v1",
		"agent-interaction-v2",
		"agent-interaction",
		"zh-context-speed",
		"",
	})

	if got := CanonicalBundleName("zh-core-v3"); got != "zh-core" {
		t.Fatalf("CanonicalBundleName(zh-core-v3) = %q, want %q", got, "zh-core")
	}
	if got := CanonicalBundleName("zh-core-v2"); got != "zh-core-v2" {
		t.Fatalf("CanonicalBundleName(zh-core-v2) = %q, want %q (must not alias retired v2)", got, "zh-core-v2")
	}

	rapid.Check(t, func(rt *rapid.T) {
		var s string
		if rapid.Bool().Draw(rt, "known") {
			s = knownBundleGen.Draw(rt, "bundle")
		} else {
			s = rapid.String().Draw(rt, "arbitrary")
		}

		once := CanonicalBundleName(s)
		twice := CanonicalBundleName(once)
		if once != twice {
			rt.Fatalf("CanonicalBundleName not idempotent: f(%q)=%q, f(f(%q))=%q", s, once, s, twice)
		}

		switch s {
		case "zh-core-v3":
			if once != "zh-core" {
				rt.Fatalf("CanonicalBundleName(%q) = %q, want zh-core", s, once)
			}
		case "zh-svg-pelican-v1":
			if once != DefaultBundlePelican {
				rt.Fatalf("CanonicalBundleName(%q) = %q, want %q", s, once, DefaultBundlePelican)
			}
		case "zh-os-ops-v1":
			if once != DefaultBundleOSOps {
				rt.Fatalf("CanonicalBundleName(%q) = %q, want %q", s, once, DefaultBundleOSOps)
			}
		case "zh-vision-v1":
			if once != DefaultBundleVision {
				rt.Fatalf("CanonicalBundleName(%q) = %q, want %q", s, once, DefaultBundleVision)
			}
		case "agent-interaction-v1", "agent-interaction-v2":
			if once != AgentInteractionSuiteID {
				rt.Fatalf("CanonicalBundleName(%q) = %q, want %q", s, once, AgentInteractionSuiteID)
			}
		default:
			if once != s {
				rt.Fatalf("CanonicalBundleName(%q) = %q, want unchanged", s, once)
			}
			if s == "zh-core-v2" && once == "zh-core" {
				rt.Fatalf("retired zh-core-v2 must never alias to zh-core")
			}
		}
	})
}
