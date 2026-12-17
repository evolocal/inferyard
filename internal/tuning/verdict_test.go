package tuning

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"testing"
)

func int64Ptr(v int64) *int64 { return &v }
func boolPtr(v bool) *bool    { return &v }

func TestComputePairedFlipsAndStudioReportExtraction(t *testing.T) {
	t.Run("empty or disjoint returns nil", func(t *testing.T) {
		if got := ComputePairedFlips(nil, map[string]string{"a": "pass"}); got != nil {
			t.Fatalf("expected nil for empty base, got %+v", got)
		}
		if got := ComputePairedFlips(map[string]string{"a": "pass"}, map[string]string{"b": "fail"}); got != nil {
			t.Fatalf("expected nil for disjoint keys, got %+v", got)
		}
	})

	t.Run("computes new_pass new_fail net_delta and caps sorted new_fail_cases at 10", func(t *testing.T) {
		base := map[string]string{
			"gain-1":   "fail",
			"gain-2":   "unscorable",
			"stay-ok":  "PASS",
			"only-lhs": "pass",
		}
		cand := map[string]string{
			"gain-1":   "pass",
			"gain-2":   "Pass",
			"stay-ok":  "pass",
			"only-rhs": "fail",
		}
		for i := 12; i >= 1; i-- {
			id := fmt.Sprintf("case-%02d", i)
			base[id] = "pass"
			cand[id] = "fail"
		}

		flips := ComputePairedFlips(base, cand)
		if flips == nil {
			t.Fatalf("expected non-nil PairedFlips")
		}
		if flips.ComparedCases != 15 || flips.NewPass != 2 || flips.NewFail != 12 || flips.NetDelta != -10 {
			t.Fatalf("unexpected counts: %+v", flips)
		}
		wantCases := []string{
			"case-01", "case-02", "case-03", "case-04", "case-05",
			"case-06", "case-07", "case-08", "case-09", "case-10",
		}
		if !slices.Equal(flips.NewFailCases, wantCases) {
			t.Fatalf("NewFailCases = %v, want %v", flips.NewFailCases, wantCases)
		}
	})

	t.Run("extracts from studio.json payload", func(t *testing.T) {
		raw := `{
			"schema_version": 3,
			"kind": "studio-report.v1",
			"runs": [
				{
					"requests": [
						{"case_id": "math-01", "quality": "pass", "state": "completed"},
						{"case_id": "qa-01", "quality": "fail", "state": "completed"},
						{"case_id": "svg-01", "quality": null, "state": "completed"}
					]
				},
				{
					"requests": [
						{"case_id": "math-01", "quality": "fail", "state": "completed"},
						{"case_id": "qa-01", "quality": "pass", "state": "completed"}
					]
				}
			]
		}`
		var doc map[string]any
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("unmarshal studio report: %v", err)
		}
		r0 := CaseQualitiesFromStudioReport(doc, 0)
		r1 := CaseQualitiesFromStudioReport(doc, 1)
		if len(r0) != 2 || r0["math-01"] != "pass" || r0["qa-01"] != "fail" {
			t.Fatalf("unexpected run 0 qualities: %v", r0)
		}
		if CaseQualitiesFromStudioReport(doc, 2) != nil || CaseQualitiesFromStudioReport(doc, -1) != nil {
			t.Fatalf("out-of-range runIndex must return nil")
		}
		flips := ComputePairedFlips(r0, r1)
		if flips == nil || flips.ComparedCases != 2 || flips.NewPass != 1 || flips.NewFail != 1 || flips.NetDelta != 0 || !slices.Equal(flips.NewFailCases, []string{"math-01"}) {
			t.Fatalf("unexpected flips from studio report: %+v", flips)
		}
	})
}

func TestAssessNoiseAndMeasurementContext(t *testing.T) {
	tests := []struct {
		name        string
		signals     NoiseSignals
		wantStatus  string
		wantReasons []string
	}{
		{
			name:       "clean boundaries",
			signals:    NoiseSignals{PreemptRatio: floatPtr(0.10), ExternalCPUMaxPct: floatPtr(24.9), StableEnvironment: boolPtr(true)},
			wantStatus: NoiseClean,
		},
		{
			name:        "noisy preempt just above 10pct and equal to 20pct",
			signals:     NoiseSignals{PreemptRatio: floatPtr(0.20)},
			wantStatus:  NoiseNoisy,
			wantReasons: []string{"preempt_above_10pct"},
		},
		{
			name:        "noisy external cpu 50pct when environment is stable",
			signals:     NoiseSignals{ExternalCPUMaxPct: floatPtr(50.0), StableEnvironment: boolPtr(true)},
			wantStatus:  NoiseNoisy,
			wantReasons: []string{"high_external_cpu"},
		},
		{
			name:        "noisy multiple signals sorted",
			signals:     NoiseSignals{SwapActivity: true, ThermalThrottled: true, ExternalCPUMaxPct: floatPtr(25.0), StableEnvironment: boolPtr(false)},
			wantStatus:  NoiseNoisy,
			wantReasons: []string{"high_external_cpu", "swap_activity", "thermal_throttled", "unstable_environment"},
		},
		{
			name:        "paused severe external cpu with unstable env",
			signals:     NoiseSignals{ExternalCPUMaxPct: floatPtr(50.0), StableEnvironment: boolPtr(false), SwapActivity: true},
			wantStatus:  NoisePaused,
			wantReasons: []string{"severe_external_cpu"},
		},
		{
			name:        "paused preempt above 20pct and port interference",
			signals:     NoiseSignals{PreemptRatio: floatPtr(0.21), PortInterfered: true},
			wantStatus:  NoisePaused,
			wantReasons: []string{"port_interference", "preempt_above_20pct"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := AssessNoise(tc.signals)
			if got.Status != tc.wantStatus || !slices.Equal(got.Reasons, tc.wantReasons) {
				t.Fatalf("AssessNoise() = %+v, want status=%q reasons=%v", got, tc.wantStatus, tc.wantReasons)
			}
		})
	}

	t.Run("extracts real measurement_context keys without guessing", func(t *testing.T) {
		mc := map[string]any{
			"environment": map[string]any{
				"stable_observed_environment": false,
				"reasons":                     []any{"environment_changed:governor", "system_swap_activity:pswpin"},
			},
			"external_cpu": map[string]any{
				"observed_max_percent": json.Number("31.5"),
			},
		}
		sig := NoiseSignalsFromMeasurementContext(mc)
		if sig.StableEnvironment == nil || *sig.StableEnvironment != false {
			t.Fatalf("StableEnvironment = %v, want false", sig.StableEnvironment)
		}
		if !sig.SwapActivity {
			t.Fatalf("expected SwapActivity = true")
		}
		if sig.ExternalCPUMaxPct == nil || math.Abs(*sig.ExternalCPUMaxPct-31.5) > 1e-9 {
			t.Fatalf("ExternalCPUMaxPct = %v, want 31.5", sig.ExternalCPUMaxPct)
		}
		if sig.PreemptRatio != nil {
			t.Fatalf("PreemptRatio should stay nil when absent, got %v", *sig.PreemptRatio)
		}
		assessed := AssessNoise(sig)
		want := []string{"high_external_cpu", "swap_activity", "unstable_environment"}
		if assessed.Status != NoiseNoisy || !slices.Equal(assessed.Reasons, want) {
			t.Fatalf("assessed = %+v, want noisy %v", assessed, want)
		}

		emptySig := NoiseSignalsFromMeasurementContext(map[string]any{
			"environment":  map[string]any{},
			"external_cpu": map[string]any{"observed_max_percent": nil},
		})
		if emptySig.StableEnvironment != nil || emptySig.ExternalCPUMaxPct != nil || emptySig.SwapActivity {
			t.Fatalf("missing fields must remain nil/false, got %+v", emptySig)
		}
	})

	t.Run("CombineNoiseStatus picks worst severity", func(t *testing.T) {
		cases := []struct {
			in   []string
			want string
		}{
			{nil, ""},
			{[]string{"", "   ", "unknown"}, ""},
			{[]string{"", NoiseClean}, NoiseClean},
			{[]string{NoiseClean, ""}, NoiseClean},
			{[]string{NoiseClean, NoiseNoisy}, NoiseNoisy},
			{[]string{NoiseNoisy, NoiseClean}, NoiseNoisy},
			{[]string{NoiseClean, NoisePaused}, NoisePaused},
			{[]string{NoisePaused, NoiseNoisy, NoiseClean}, NoisePaused},
			{[]string{" paused ", NoiseClean}, NoisePaused},
		}
		for _, tc := range cases {
			if got := CombineNoiseStatus(tc.in...); got != tc.want {
				t.Fatalf("CombineNoiseStatus(%v) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})
}

func TestEvaluateTrialVerdictAndSpeedNoiseBand(t *testing.T) {
	t.Run("param mismatch blocks before paused and quality", func(t *testing.T) {
		got := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:          floatPtr(100),
			CandSpeed:          floatPtr(120),
			BasePassed:         int64Ptr(50),
			CandPassed:         int64Ptr(10),
			NoiseStatus:        NoisePaused,
			ParamMismatchCount: 1,
		})
		if got.Verdict != VerdictBlocked || !slices.Equal(got.Reasons, []string{"startup_parameter_mismatch"}) {
			t.Fatalf("got = %+v", got)
		}
		if got.SpeedDeltaPct == nil || math.Abs(*got.SpeedDeltaPct-20.0) > 1e-9 {
			t.Fatalf("SpeedDeltaPct = %v, want 20", got.SpeedDeltaPct)
		}
	})

	t.Run("paused blocks before quality regression", func(t *testing.T) {
		got := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:   floatPtr(100),
			CandSpeed:   floatPtr(80),
			BasePassed:  int64Ptr(50),
			CandPassed:  int64Ptr(40),
			NoiseStatus: NoisePaused,
		})
		if got.Verdict != VerdictBlocked || !slices.Equal(got.Reasons, []string{"noise_paused"}) {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("quality regression fails beyond tolerance", func(t *testing.T) {
		got := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:           floatPtr(100),
			CandSpeed:           floatPtr(130),
			BasePassed:          int64Ptr(50),
			CandPassed:          int64Ptr(47),
			QualityTieTolerance: 2,
		})
		if got.Verdict != VerdictFailed || !slices.Equal(got.Reasons, []string{"quality_regression"}) {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("missing speed returns leaning with nil delta", func(t *testing.T) {
		got := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:  floatPtr(0),
			CandSpeed:  floatPtr(110),
			BasePassed: int64Ptr(50),
			CandPassed: int64Ptr(50),
		})
		if got.Verdict != VerdictLeaning || got.SpeedDeltaPct != nil || !slices.Equal(got.Reasons, []string{"missing_speed"}) {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("speed regression fails even when noisy", func(t *testing.T) {
		got := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:   floatPtr(100),
			CandSpeed:   floatPtr(97), // exact -3.0% == -DefaultNoiseBandPct
			NoiseStatus: NoiseNoisy,
		})
		if got.Verdict != VerdictFailed || !slices.Equal(got.Reasons, []string{"speed_regression"}) {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("noisy downgrades clear speedup to leaning", func(t *testing.T) {
		got := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:   floatPtr(100),
			CandSpeed:   floatPtr(112),
			NoiseStatus: NoiseNoisy,
		})
		if got.Verdict != VerdictLeaning || !slices.Equal(got.Reasons, []string{"noisy_environment"}) {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("within noise band returns leaning", func(t *testing.T) {
		got := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed: floatPtr(100),
			CandSpeed: floatPtr(102.5),
		})
		if got.Verdict != VerdictLeaning || !slices.Equal(got.Reasons, []string{"within_noise_band"}) {
			t.Fatalf("got = %+v", got)
		}
	})

	t.Run("passed with lossy and paired flips annotates deterministically", func(t *testing.T) {
		got := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:           floatPtr(100),
			CandSpeed:           floatPtr(108),
			BasePassed:          int64Ptr(50),
			CandPassed:          int64Ptr(49),
			QualityTieTolerance: 1,
			Lossy:               true,
			Flips:               &PairedFlips{ComparedCases: 50, NewPass: 0, NewFail: 1, NetDelta: -1, NewFailCases: []string{"c1"}},
		})
		want := []string{"clear_speedup", "has_quality_flips", "lossy_track"}
		if got.Verdict != VerdictPassed || !got.Lossy || !slices.Equal(got.Reasons, want) {
			t.Fatalf("got = %+v, want passed lossy reasons=%v", got, want)
		}
	})

	t.Run("SpeedWithinNoiseBand formula and edges", func(t *testing.T) {
		if !SpeedWithinNoiseBand(100, 102, 3.0) {
			t.Fatalf("100 vs 102 should be within 3%% band")
		}
		if SpeedWithinNoiseBand(97, 100, 3.0) {
			t.Fatalf("97 vs 100 is exactly 3%% and must not be strictly < 3%%")
		}
		if SpeedWithinNoiseBand(0, 0, 3.0) || SpeedWithinNoiseBand(math.NaN(), 100, 3.0) {
			t.Fatalf("zero or NaN speeds must return false")
		}
	})
}
