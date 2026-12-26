package timing

import (
	"encoding/json"
	"math"
	"testing"
)

func TestEngineRatesCases(t *testing.T) {
	rawValid := map[string]any{"cache_n": 20, "prompt_n": 80, "prompt_ms": 400, "predicted_n": 11, "predicted_ms": 500}
	type metricExpect struct {
		val    *float64
		reason any
		source string
	}
	f64 := func(v float64) *float64 { return &v }
	cases := []struct {
		name string
		row  map[string]any
		l06  metricExpect
		l07  metricExpect
	}{
		{
			name: "prism_verified",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": true, "engine_timings": []any{CaptureTimings(rawValid, true)}},
			l06:  metricExpect{val: f64(200), source: Definition},
			l07:  metricExpect{val: f64(20), source: Definition},
		},
		{
			name: "prism_unverified",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(rawValid, true)}},
			l06:  metricExpect{reason: "engine_build_unverified", source: Definition},
			l07:  metricExpect{reason: "engine_build_unverified", source: Definition},
		},
		{
			name: "server_unverified_ok",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(rawValid, true, ServerDefinition)}},
			l06:  metricExpect{val: f64(200), source: ServerDefinition},
			l07:  metricExpect{val: f64(20), source: ServerDefinition},
		},
		{
			name: "failed_state",
			row:  map[string]any{"execution_state": "failed", "engine_build_verified": true, "engine_timings": []any{CaptureTimings(rawValid, true)}},
			l06:  metricExpect{reason: "request_not_completed", source: Definition},
			l07:  metricExpect{reason: "request_not_completed", source: Definition},
		},
		{
			name: "missing_records",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": true},
			l06:  metricExpect{reason: "evidence_missing", source: Definition},
			l07:  metricExpect{reason: "evidence_missing", source: Definition},
		},
		{
			name: "nonfinal_only",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": true, "engine_timings": []any{CaptureTimings(rawValid, false)}},
			l06:  metricExpect{reason: "final_engine_timings_missing", source: Definition},
			l07:  metricExpect{reason: "final_engine_timings_missing", source: Definition},
		},
		{
			name: "ambiguous_finals",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": true, "engine_timings": []any{CaptureTimings(rawValid, true), CaptureTimings(rawValid, true)}},
			l06:  metricExpect{reason: "ambiguous_engine_timings", source: Definition},
			l07:  metricExpect{reason: "ambiguous_engine_timings", source: Definition},
		},
		{
			name: "unknown_definition",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": true, "engine_timings": []any{CaptureTimings(rawValid, true, "unknown.v1")}},
			l06:  metricExpect{reason: "engine_timing_definition_unknown", source: "unknown.v1"},
			l07:  metricExpect{reason: "engine_timing_definition_unknown", source: "unknown.v1"},
		},
		{
			name: "invalid_payload",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": true, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": -1}, true, ServerDefinition)}},
			l06:  metricExpect{reason: "invalid_engine_timings", source: ServerDefinition},
			l07:  metricExpect{reason: "invalid_engine_timings", source: ServerDefinition},
		},
		{
			name: "speculative_prism_rejected",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": true, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 10, "prompt_ms": 100, "predicted_n": 5, "predicted_ms": 50, "draft_n": 2}, true)}},
			l06:  metricExpect{reason: "speculative_timing_scope_unverified", source: Definition},
			l07:  metricExpect{reason: "speculative_timing_scope_unverified", source: Definition},
		},
		{
			name: "speculative_strata_allowed",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 10, "prompt_ms": 100, "predicted_n": 5, "predicted_ms": 50, "draft_n": 2, "predicted_per_second": 42.5}, true, StrataDefinition)}},
			l06:  metricExpect{val: f64(100), source: StrataDefinition},
			l07:  metricExpect{val: f64(42.5), source: StrataDefinition},
		},
		{
			name: "strata_missing_decode_rate",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(rawValid, true, StrataDefinition)}},
			l06:  metricExpect{val: f64(200), source: StrataDefinition},
			l07:  metricExpect{reason: "engine_decode_rate_missing", source: StrataDefinition},
		},
		{
			name: "strata_zero_decode_rate",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 10, "prompt_ms": 100, "predicted_n": 5, "predicted_ms": 50, "predicted_per_second": 0}, true, StrataDefinition)}},
			l06:  metricExpect{val: f64(100), source: StrataDefinition},
			l07:  metricExpect{reason: "nonpositive_engine_decode_rate", source: StrataDefinition},
		},
		{
			name: "splash_native_rates_with_speculative",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 12, "prompt_n": 64, "prompt_ms": 200, "predicted_n": 32, "predicted_ms": 400, "prompt_per_second": 325.5, "predicted_per_second": 88.25, "draft_n": 16, "draft_n_accepted": 11}, true, SplashDefinition)}},
			l06:  metricExpect{val: f64(325.5), source: SplashDefinition},
			l07:  metricExpect{val: f64(88.25), source: SplashDefinition},
		},
		{
			name: "splash_prompt_fallback_to_duration",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 80, "prompt_ms": 400, "predicted_n": 20, "predicted_ms": 500, "predicted_per_second": 64.0}, true, SplashDefinition)}},
			l06:  metricExpect{val: f64(200), source: SplashDefinition},
			l07:  metricExpect{val: f64(64.0), source: SplashDefinition},
		},
		{
			name: "splash_missing_decode_rate",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(rawValid, true, SplashDefinition)}},
			l06:  metricExpect{val: f64(200), source: SplashDefinition},
			l07:  metricExpect{reason: "engine_decode_rate_missing", source: SplashDefinition},
		},
		{
			name: "splash_zero_decode_rate",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 10, "prompt_ms": 100, "predicted_n": 5, "predicted_ms": 50, "predicted_per_second": 0}, true, SplashDefinition)}},
			l06:  metricExpect{val: f64(100), source: SplashDefinition},
			l07:  metricExpect{reason: "nonpositive_engine_decode_rate", source: SplashDefinition},
		},
		{
			name: "omlx_native_rates",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 2, "prompt_n": 40, "prompt_ms": 0, "predicted_n": 20, "predicted_ms": 0, "prompt_per_second": 200.0, "predicted_per_second": 55.5}, true, OMLXDefinition)}},
			l06:  metricExpect{val: f64(200), source: OMLXDefinition},
			l07:  metricExpect{val: f64(55.5), source: OMLXDefinition},
		},
		{
			name: "omlx_fallback_to_duration",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 2, "prompt_n": 40, "prompt_ms": 200, "predicted_n": 20, "predicted_ms": 500}, true, OMLXDefinition)}},
			l06:  metricExpect{val: f64(200), source: OMLXDefinition},
			l07:  metricExpect{val: f64(40), source: OMLXDefinition},
		},
		{
			name: "omlx_zero_rates_and_counts",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 2, "prompt_n": 0, "prompt_ms": 200, "predicted_n": 0, "predicted_ms": 500, "prompt_per_second": 0, "predicted_per_second": 0}, true, OMLXDefinition)}},
			l06:  metricExpect{reason: "no_uncached_prompt_tokens", source: OMLXDefinition},
			l07:  metricExpect{reason: "nonpositive_engine_decode_rate", source: OMLXDefinition},
		},
		{
			name: "omlx_zero_prompt_rate",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 10, "prompt_ms": 200, "predicted_n": 0, "predicted_ms": 500, "prompt_per_second": 0.0}, true, OMLXDefinition)}},
			l06:  metricExpect{reason: "nonpositive_engine_duration", source: OMLXDefinition},
			l07:  metricExpect{reason: "no_decode_steps_after_first_token", source: OMLXDefinition},
		},
		{
			name: "standard_zero_prompt_and_single_pred",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 10, "prompt_n": 0, "prompt_ms": 100, "predicted_n": 1, "predicted_ms": 100}, true, ServerDefinition)}},
			l06:  metricExpect{reason: "no_uncached_prompt_tokens", source: ServerDefinition},
			l07:  metricExpect{reason: "no_decode_steps_after_first_token", source: ServerDefinition},
		},
		{
			name: "standard_zero_duration",
			row:  map[string]any{"execution_state": "completed", "engine_build_verified": false, "engine_timings": []any{CaptureTimings(map[string]any{"cache_n": 0, "prompt_n": 10, "prompt_ms": 0, "predicted_n": 10, "predicted_ms": 0.0}, true, ServerDefinition)}},
			l06:  metricExpect{reason: "nonpositive_engine_duration", source: ServerDefinition},
			l07:  metricExpect{reason: "nonpositive_engine_duration", source: ServerDefinition},
		},
	}

	checkMetric := func(t *testing.T, label string, got map[string]any, want metricExpect) {
		t.Helper()
		if got["unit"] != "token/s" || got["source"] != want.source || got["reason"] != want.reason {
			t.Errorf("%s metadata mismatch: got=%+v want=%+v", label, got, want)
		}
		if want.val == nil {
			if got["value"] != nil {
				t.Errorf("%s value = %#v, want nil", label, got["value"])
			}
		} else if gv, ok := got["value"].(float64); !ok || math.Abs(gv-*want.val) > 1e-9 {
			t.Errorf("%s value = %#v, want %v", label, got["value"], *want.val)
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rates := EngineRates(tc.row)
			checkMetric(t, "L06", rates["L06"].(map[string]any), tc.l06)
			checkMetric(t, "L07", rates["L07"].(map[string]any), tc.l07)
		})
	}
}

func TestCaptureTimingsInvalidJSONNumberNoPanic(t *testing.T) {
	for _, bad := range []json.Number{"bad", "", "-5", "999999999999999999999999999999"} {
		rec := CaptureTimings(map[string]any{
			"cache_n":      bad,
			"prompt_n":     int64(10),
			"predicted_n":  int64(10),
			"prompt_ms":    10.0,
			"predicted_ms": 10.0,
		}, true, ServerDefinition)
		if rec["missing_reason"] != "invalid_engine_timings" {
			t.Fatalf("CaptureTimings(cache_n=%q): missing_reason = %v, want invalid_engine_timings", bad, rec["missing_reason"])
		}
	}
}

func TestEngineRatesRejectsNegativeCountsAndNonFiniteRates(t *testing.T) {
	t.Run("nonfinite_rate_from_tiny_duration", func(t *testing.T) {
		rec := CaptureTimings(map[string]any{
			"cache_n":      int64(0),
			"prompt_n":     int64(100),
			"predicted_n":  int64(100),
			"prompt_ms":    1e-308,
			"predicted_ms": 1e-308,
		}, true, ServerDefinition)
		if rec["missing_reason"] != nil {
			t.Fatalf("unexpected missing_reason from CaptureTimings: %v", rec["missing_reason"])
		}
		rates := EngineRates(map[string]any{
			"execution_state": "completed",
			"engine_timings":  []map[string]any{rec},
		})
		for _, code := range []string{"L06", "L07"} {
			m := rates[code].(map[string]any)
			if m["value"] != nil || m["reason"] != "nonfinite_engine_rate" {
				t.Fatalf("%s = %#v, want value=nil reason=nonfinite_engine_rate", code, m)
			}
		}
	})

	t.Run("negative_and_invalid_counts", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			promptN  any
			predN    any
			decSteps any
		}{
			{"negative_int64", int64(-50), int64(-10), nil},
			{"negative_float64", float64(-5), float64(-2), nil},
			{"fractional_float64", float64(12.5), float64(10.5), nil},
			{"overflow_float64", float64(1e30), float64(1e30), nil},
			{"negative_decode_steps", int64(-1), int64(10), int64(-3)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				rec := map[string]any{
					"definition":     ServerDefinition,
					"final":          true,
					"speculative":    false,
					"missing_reason": nil,
					"cache_n":        int64(0),
					"prompt_n":       tc.promptN,
					"predicted_n":    tc.predN,
					"prompt_ms":      1000.0,
					"predicted_ms":   1000.0,
				}
				if tc.decSteps != nil {
					rec["decode_steps"] = tc.decSteps
				}
				rates := EngineRates(map[string]any{
					"execution_state": "completed",
					"engine_timings":  []map[string]any{rec},
				})
				for _, code := range []string{"L06", "L07"} {
					m := rates[code].(map[string]any)
					if m["value"] != nil || m["reason"] != "invalid_engine_timings" {
						t.Fatalf("%s = %#v, want value=nil reason=invalid_engine_timings", code, m)
					}
				}
			})
		}
	})
}
