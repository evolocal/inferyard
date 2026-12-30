package timing

import (
	"encoding/json"
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPropB84523InvalidJSONNumberNeverPanics(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		raw := rapid.OneOf(
			rapid.StringMatching(`[0-9]{1,18}`),
			rapid.StringMatching(`-[1-9][0-9]{0,12}`),
			rapid.StringMatching(`[1-9][0-9]{19,30}`),
			rapid.StringMatching(`[0-9]{1,4}\.[0-9]{1,4}`),
			rapid.StringMatching(`[0-9]{1,3}[eE][+-]?[0-9]{1,3}`),
			rapid.SampledFrom([]string{"", "bad", "NaN", "Infinity", "0x10", " 10 ", "+5", "-", "1_000"}),
			rapid.StringMatching(`[a-zA-Z0-9._+-]{0,14}`),
		).Draw(t, "raw")
		num := json.Number(raw)

		var wantVal int64
		wantOK := false
		if !strings.ContainsAny(raw, ".eE") {
			if bi, ok := new(big.Int).SetString(raw, 10); ok && bi.Sign() >= 0 && bi.IsInt64() {
				wantVal = bi.Int64()
				wantOK = true
			}
		}

		gotVal, gotOK := nonNegInt(num)
		if gotOK != wantOK || (wantOK && gotVal != wantVal) {
			t.Fatalf("nonNegInt(%q) = (%d, %v), want (%d, %v)", raw, gotVal, gotOK, wantVal, wantOK)
		}

		field := rapid.SampledFrom(Counts).Draw(t, "field")
		payload := map[string]any{
			"cache_n":      int64(0),
			"prompt_n":     int64(16),
			"predicted_n":  int64(16),
			"prompt_ms":    100.0,
			"predicted_ms": 100.0,
		}
		payload[field] = num
		def := rapid.SampledFrom(Definitions).Draw(t, "def")
		rec := CaptureTimings(payload, true, def)
		if wantOK {
			if rec["missing_reason"] != nil {
				t.Fatalf("CaptureTimings rejected valid json.Number %q in %s: %+v", raw, field, rec)
			}
		} else {
			if rec["missing_reason"] != "invalid_engine_timings" {
				t.Fatalf("CaptureTimings accepted invalid json.Number %q in %s: %+v", raw, field, rec)
			}
		}
	})
}

func TestPropB84523ComputeRateRejectsNegativeInvalidAndNonFinite(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		def := rapid.SampledFrom([]string{Definition, ServerDefinition, OMLXDefinition}).Draw(t, "def")
		code := rapid.SampledFrom([]string{"L06", "L07"}).Draw(t, "code")
		countKey := "prompt_n"
		if code == "L07" {
			countKey = "predicted_n"
		}

		badCount := rapid.SampledFrom([]any{
			int64(-rapid.Int64Range(1, 10000).Draw(t, "neg_i64")),
			int(-rapid.IntRange(1, 10000).Draw(t, "neg_int")),
			-float64(rapid.IntRange(1, 1000).Draw(t, "neg_f64")),
			float64(rapid.IntRange(0, 1000).Draw(t, "frac_base")) + 0.5,
			float64(1e30),
			math.NaN(),
			math.Inf(1),
			math.Inf(-1),
			json.Number("bad"),
			json.Number("-" + strconv.Itoa(rapid.IntRange(1, 999).Draw(t, "neg_jnum"))),
			"not-a-number",
		}).Draw(t, "bad_count")

		recBad := map[string]any{
			"definition":     def,
			"final":          true,
			"speculative":    false,
			"missing_reason": nil,
			"cache_n":        int64(0),
			"prompt_n":       int64(20),
			"predicted_n":    int64(20),
			"prompt_ms":      250.0,
			"predicted_ms":   250.0,
		}
		useDecodeSteps := code == "L07" && def != OMLXDefinition && rapid.Bool().Draw(t, "use_decode_steps")
		if useDecodeSteps {
			recBad["decode_steps"] = badCount
		} else {
			recBad[countKey] = badCount
		}
		ratesBad := EngineRates(map[string]any{
			"execution_state":       "completed",
			"engine_build_verified": true,
			"engine_timings":        []map[string]any{recBad},
		})
		metricBad := ratesBad[code].(map[string]any)
		if metricBad["value"] != nil || metricBad["reason"] != "invalid_engine_timings" {
			t.Fatalf("def=%s code=%s bad=%#v (decodeSteps=%v) => %+v, want invalid_engine_timings", def, code, badCount, useDecodeSteps, metricBad)
		}

		posCount := rapid.Int64Range(10, 1000000).Draw(t, "pos_count")
		tinySec := rapid.SampledFrom([]float64{1e-308, math.SmallestNonzeroFloat64, 1e-315}).Draw(t, "tiny_sec")
		recTiny := map[string]any{
			"definition":     def,
			"final":          true,
			"speculative":    false,
			"missing_reason": nil,
			"cache_n":        int64(0),
			"prompt_n":       posCount,
			"predicted_n":    posCount,
			"prompt_ms":      tinySec * 1000.0,
			"predicted_ms":   tinySec * 1000.0,
		}
		valTiny, reasonTiny, gotCountTiny := computeRate(code, recTiny, countKey, tinySec)
		if valTiny != nil || reasonTiny != "nonfinite_engine_rate" {
			t.Fatalf("tiny sec=%g count=%d => (%v, %q, %v), want (nil, nonfinite_engine_rate)", tinySec, posCount, valTiny, reasonTiny, gotCountTiny)
		}

		badSec := rapid.SampledFrom([]float64{0, -0.0, -1.0, -1e10, math.NaN(), math.Inf(1), math.Inf(-1)}).Draw(t, "bad_sec")
		valBadSec, reasonBadSec, _ := computeRate(code, recTiny, countKey, badSec)
		if valBadSec != nil || reasonBadSec != "nonpositive_engine_duration" {
			t.Fatalf("bad sec=%g count=%d => (%v, %q), want (nil, nonpositive_engine_duration)", badSec, posCount, valBadSec, reasonBadSec)
		}

		goodSec := rapid.Float64Range(1e-6, 1e6).Draw(t, "good_sec")
		valGood, reasonGood, countGood := computeRate(code, recTiny, countKey, goodSec)
		if reasonGood != "" {
			t.Fatalf("valid computeRate(def=%s code=%s count=%d sec=%g) failed: %q", def, code, posCount, goodSec, reasonGood)
		}
		fRate, ok := valGood.(float64)
		if !ok || math.IsNaN(fRate) || math.IsInf(fRate, 0) || fRate <= 0 {
			t.Fatalf("invalid positive rate %#v", valGood)
		}
		cInt, ok := countGood.(int64)
		if !ok || cInt <= 0 {
			t.Fatalf("invalid processed token count %#v", countGood)
		}
	})
}
