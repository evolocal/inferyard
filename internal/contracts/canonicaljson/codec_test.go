package canonicaljson

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"inferyard/internal/embedded"
)

func TestRejectsDuplicateKeysAndNonFinite(t *testing.T) {
	if _, err := ParseStrict([]byte(`{"a":1,"a":2}`)); err == nil {
		t.Fatal("expected error for duplicate JSON keys")
	}
	if _, err := ParseStrict([]byte(`{"a":1} trailing`)); err == nil {
		t.Fatal("expected error for trailing JSON data")
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if _, err := Marshal(bad, Options{}); err == nil {
			t.Errorf("expected error for non-finite float %v", bad)
		}
	}
}

func TestZhCoreDigestsMatchPythonBaseline(t *testing.T) {
	raw, err := embedded.BenchmarksFS().Open("benchmarks/bundles/zh-core.json")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var buf strings.Builder
	var tmp [4096]byte
	for {
		n, rErr := raw.Read(tmp[:])
		if n > 0 {
			buf.Write(tmp[:n])
		}
		if rErr != nil {
			break
		}
	}
	parsed, err := ParseStrict([]byte(buf.String()))
	if err != nil {
		t.Fatal(err)
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		t.Fatal("expected object for zh-core.json")
	}
	noReviews := make(map[string]any, len(doc))
	for k, v := range doc {
		if k != "review_records" {
			noReviews[k] = v
		}
	}
	bundleDigest, err := Digest(noReviews, false)
	if err != nil {
		t.Fatal(err)
	}
	docDigest, err := Digest(noReviews, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(bundleDigest, "b5a36959") {
		t.Errorf("zh-core bundle digest (no LF) = %s, want prefix b5a36959", bundleDigest)
	}
	if !strings.HasPrefix(docDigest, "695672ff") {
		t.Errorf("zh-core document digest (with LF) = %s, want prefix 695672ff", docDigest)
	}
	// Ensure json.Number preserves big int inside Marshal.
	b, err := Marshal(json.Number("9007199254740993"), Options{})
	if err != nil || string(b) != "9007199254740993" {
		t.Errorf("big int json.Number = %q, err=%v", string(b), err)
	}
}
