package catalog

import (
	"strings"
	"testing"
	"time"

	"inferyard/internal/bundles"
	"pgregory.net/rapid"
)

func knownCatalogSuites(t *testing.T) (names []string, lookup map[string]string) {
	t.Helper()
	entries, err := bundles.Entries()
	if err != nil || len(entries) == 0 {
		t.Fatalf("load embedded benchmark catalog: err=%v len=%d", err, len(entries))
	}
	lookup = make(map[string]string, len(entries)*2)
	for _, entry := range entries {
		name, _ := entry["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		names = append(names, name)
		lookup[name] = name
		if _, _, doc, rErr := bundles.ResolveSpec(name); rErr == nil && doc != nil {
			if bid, ok := doc["bundle_id"].(string); ok && strings.TrimSpace(bid) != "" {
				names = append(names, strings.TrimSpace(bid))
				lookup[strings.TrimSpace(bid)] = name
			}
		}
	}
	return names, lookup
}

// TestPropEvidenceSuiteVersionStrictCatalogLookup verifies INF-CORE-58489fc8-01:
// EvidenceSuiteVersion resolves a non-empty canonical suite name iff the trimmed
// pre-"·" base matches a registered bundle name or bundle_id in benchmarks/catalog.json.
func TestPropEvidenceSuiteVersionStrictCatalogLookup(t *testing.T) {
	validKeys, canonicalByKey := knownCatalogSuites(t)
	invalidSamples := []string{
		"", " ", "\t\n", "zh-core-v2", "zh-core-v1", "zh-core-legacy",
		"unknown-suite", "ZH-CORE", "zh_core", "default",
	}

	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.IntRange(0, 2).Draw(t, "kind")
		var base string
		switch kind {
		case 0:
			base = rapid.SampledFrom(validKeys).Draw(t, "validKey")
		case 1:
			base = rapid.SampledFrom(invalidSamples).Draw(t, "invalidSample")
		default:
			base = rapid.String().Draw(t, "arbitraryBase")
		}

		padL := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(t, "padL")
		padR := rapid.SampledFrom([]string{"", " ", "\t"}).Draw(t, "padR")
		withVersion := rapid.Bool().Draw(t, "withVersion")
		rawVer := ""
		label := padL + base + padR
		if withVersion {
			rawVer = rapid.SampledFrom([]string{"", "3.0.0", " 3.1.0 ", "2.0.0", "1.0.0-rc1"}).Draw(t, "rawVer")
			label = label + "·" + rawVer
		}

		gotSuite, gotVer := EvidenceSuiteVersion(label)
		beforeDot, afterDot, _ := strings.Cut(label, "·")
		trimmedBase := strings.TrimSpace(beforeDot)
		wantSuite := canonicalByKey[trimmedBase]
		wantVer := strings.TrimSpace(afterDot)

		if gotSuite != wantSuite {
			t.Fatalf("EvidenceSuiteVersion(%q) suite = %q, want %q", label, gotSuite, wantSuite)
		}
		if gotVer != wantVer {
			t.Fatalf("EvidenceSuiteVersion(%q) version = %q, want %q", label, gotVer, wantVer)
		}
		// Never default unknown/empty/retired suites to "zh-core".
		if wantSuite == "" && gotSuite != "" {
			t.Fatalf("EvidenceSuiteVersion(%q) defaulted unknown suite to %q", label, gotSuite)
		}
	})
}

// TestPropExtractEvidenceRejectsUnsupportedSuites verifies INF-CORE-58489fc8-01:
// extractMatrixTrial and extractStudioRun reject every unrecognized, empty, or
// retired suite label with Reason == "unsupported_suite" instead of defaulting
// to "zh-core", while accepting all registered catalog bundles.
func TestPropExtractEvidenceRejectsUnsupportedSuites(t *testing.T) {
	validKeys, canonicalByKey := knownCatalogSuites(t)
	invalidSamples := []string{
		"", "   ", "zh-core-v2", "zh-core-v2 · 2.0.0", "unknown-bench", "legacy-suite · 1.0.0",
	}
	fixedNow := func() time.Time { return time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC) }

	rapid.Check(t, func(t *rapid.T) {
		suiteKind := rapid.IntRange(0, 2).Draw(t, "suiteKind")
		var label string
		switch suiteKind {
		case 0:
			base := rapid.SampledFrom(validKeys).Draw(t, "validKey")
			if rapid.Bool().Draw(t, "appendVer") {
				label = base + " · 3.1.0"
			} else {
				label = base
			}
		case 1:
			label = rapid.SampledFrom(invalidSamples).Draw(t, "invalidSample")
		default:
			label = rapid.String().Filter(func(s string) bool {
				b, _, _ := strings.Cut(s, "·")
				_, exists := canonicalByKey[strings.TrimSpace(b)]
				return !exists
			}).Draw(t, "randomInvalid")
		}

		wantSuite, _ := EvidenceSuiteVersion(label)
		total := rapid.Int64Range(1, 200).Draw(t, "total")
		passed := rapid.Int64Range(0, total).Draw(t, "passed")
		speed := rapid.Float64Range(1.0, 500.0).Draw(t, "speed")
		engine := rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "omlx"}).Draw(t, "engine")
		backend := rapid.SampledFrom([]string{"metal", "cuda", "hip", "cpu"}).Draw(t, "backend")

		// Matrix trial path: place suite either on trial["suite"] or meta.suite.
		putOnTrial := rapid.Bool().Draw(t, "putOnTrial")
		trial := map[string]any{
			"model":         "model-qwen3-4b-q4km",
			"status":        "done",
			"engine_family": engine,
			"backend":       backend,
			"passed":        passed,
			"total":         total,
			"decode_tps":    speed,
		}
		meta := reportImportMeta{
			runID: "prop-run",
			nowFn: fixedNow,
		}
		if putOnTrial {
			trial["suite"] = label
		} else {
			meta.suite = label
		}

		rec, rej := extractMatrixTrial(trial, meta, "model-qwen3-4b-q4km")
		if wantSuite == "" {
			if rec != nil || rej == nil || rej.Reason != "unsupported_suite" {
				t.Fatalf("extractMatrixTrial(%q): got rec=%v rej=%+v, want Reason=unsupported_suite", label, rec, rej)
			}
		} else {
			if rej != nil || rec == nil {
				t.Fatalf("extractMatrixTrial(%q): unexpected rejection %+v", label, rej)
			}
			if got := asString(rec.entry["suite"]); got != wantSuite {
				t.Fatalf("extractMatrixTrial(%q) suite = %q, want %q", label, got, wantSuite)
			}
		}

		// Studio run path: bundle_label carries the suite label.
		run := map[string]any{
			"model":  "model-qwen3-4b-q4km",
			"facets": map[string]any{"bundle_label": label},
			"source": map[string]any{"run_id": "studio-prop-1"},
			"profile": map[string]any{
				"title":  "Test Node",
				"engine": map[string]any{"family": engine, "backend": backend},
			},
			"dashboard": map[string]any{
				"quality":    map[string]any{"numerator": passed, "denominator": total, "complete": true},
				"throughput": map[string]any{"decode_tokens_per_second": speed},
			},
		}
		sRec, sRej := extractStudioRun(run, "", "model-qwen3-4b-q4km", fixedNow)
		if wantSuite == "" {
			if sRec != nil || sRej == nil || sRej.Reason != "unsupported_suite" {
				t.Fatalf("extractStudioRun(%q): got rec=%v rej=%+v, want Reason=unsupported_suite", label, sRec, sRej)
			}
		} else {
			if sRej != nil || sRec == nil {
				t.Fatalf("extractStudioRun(%q): unexpected rejection %+v", label, sRej)
			}
			if got := asString(sRec.entry["suite"]); got != wantSuite {
				t.Fatalf("extractStudioRun(%q) suite = %q, want %q", label, got, wantSuite)
			}
		}
	})
}
