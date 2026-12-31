package tuning

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func int64Ptr(v int64) *int64 { return &v }
func boolPtr(v bool) *bool    { return &v }

func TestPercentileAndEvaluateABBA(t *testing.T) {
	raw := []float64{40, 10, 30, 20}
	orig := slices.Clone(raw)
	if math.Abs(Percentile(raw, 0.50)-25) > 1e-9 || math.Abs(Percentile(raw, 0.10)-13) > 1e-9 || math.Abs(Percentile(raw, 0.90)-37) > 1e-9 || !slices.Equal(raw, orig) || Percentile(nil, 0.5) != 0 {
		t.Fatalf("Percentile mismatch or mutation: %v", raw)
	}

	cases := []struct {
		name        string
		in          ABBASeries
		wantVerdict string
		wantReasons []string
		wantStable  bool
		wantRobust  bool
	}{
		{"throughput_win", ABBASeries{Base1: []float64{100, 101, 102, 103}, Cand: []float64{110, 111, 112, 113}, Base2: []float64{100.5, 101.5, 102.5, 103.5}, HigherIsBetter: true, PairedDeltas: []float64{0.10, 0.08, 0.002, 0.09}}, VerdictPassed, []string{"robust_win"}, true, true},
		{"latency_win", ABBASeries{Base1: []float64{1000, 1010, 1020}, Cand: []float64{880, 890, 900}, Base2: []float64{1005, 1015, 1025}, HigherIsBetter: false}, VerdictPassed, []string{"robust_win"}, true, true},
		{"latency_regress", ABBASeries{Base1: []float64{1000, 1010, 1020}, Cand: []float64{1100, 1110, 1120}, Base2: []float64{1005, 1015, 1025}, HigherIsBetter: false}, VerdictFailed, []string{"performance_regression"}, true, false},
		{"drift_unstable", ABBASeries{Base1: []float64{100, 101, 102}, Cand: []float64{125, 126, 127}, Base2: []float64{110, 111, 112}, HigherIsBetter: true}, VerdictLeaning, []string{"baseline_drift"}, false, true},
		{"drift_unstable_regression", ABBASeries{Base1: []float64{100, 101, 102}, Cand: []float64{94, 95, 96}, Base2: []float64{115, 116, 117}, HigherIsBetter: true}, VerdictLeaning, []string{"baseline_drift", "performance_regression"}, false, false},
		{"sign_near_half", ABBASeries{Base1: []float64{100, 101, 102}, Cand: []float64{112, 113, 114}, Base2: []float64{100, 101, 102}, HigherIsBetter: true, PairedDeltas: []float64{0.05, -0.04, 0.003, -0.002}}, VerdictLeaning, []string{"sign_near_half"}, true, true},
		{"not_robust", ABBASeries{Base1: []float64{98, 100, 105}, Cand: []float64{99, 106, 115}, Base2: []float64{98, 100, 105}, HigherIsBetter: true}, VerdictLeaning, []string{"not_robust_win"}, true, false},
		{"noisy", ABBASeries{Base1: []float64{100, 101, 102}, Cand: []float64{112, 113, 114}, Base2: []float64{100, 101, 102}, HigherIsBetter: true, NoiseStatus: NoiseNoisy}, VerdictLeaning, []string{"noisy_environment"}, true, true},
		{"regress", ABBASeries{Base1: []float64{100, 101, 102}, Cand: []float64{90, 91, 92}, Base2: []float64{100, 101, 102}, HigherIsBetter: true}, VerdictFailed, []string{"performance_regression"}, true, false},
		{"paused", ABBASeries{Base1: []float64{100, 101, 102}, Cand: []float64{60, 61, 62}, Base2: []float64{100, 101, 102}, HigherIsBetter: true, NoiseStatus: NoisePaused}, VerdictBlocked, []string{"noise_paused"}, true, false},
		{"single_base", ABBASeries{Base1: []float64{100, 101, 102}, Cand: []float64{110, 111, 112}, HigherIsBetter: true}, VerdictLeaning, []string{"incomplete_baseline"}, false, true},
		{"missing_cand", ABBASeries{Base1: []float64{100, 101}, Base2: []float64{100, 101}, HigherIsBetter: true}, VerdictLeaning, []string{"insufficient_samples"}, true, false},
	}
	for _, tc := range cases {
		res := EvaluateABBA(tc.in)
		if res.Verdict != tc.wantVerdict || !slices.Equal(res.Reasons, tc.wantReasons) || res.Stable != tc.wantStable || res.RobustWin != tc.wantRobust {
			t.Errorf("%s: got %+v", tc.name, res)
		}
	}
}

func TestClassifyArgsAndObserved(t *testing.T) {
	argCases := []struct {
		family string
		args   []string
		want   []string
	}{
		{"llama-cpp", []string{"-ctk", "F16", "--cache-type-v=BF16"}, nil},
		{"llama-cpp", []string{"--cache-type-v", "Q4_0", "-ctk=q8_0"}, []string{"kv_cache_quantized:k=q8_0", "kv_cache_quantized:v=q4_0"}},
		{"llama", []string{"-ctk", "q8_0", "--cache-type-k=f16", "-ctv", "q4_0", "--cache-type-v", "f32"}, nil},
		{"vllm", []string{"--kv-cache-dtype", "fp8", "--kv-cache-dtype=bfloat16"}, nil},
		{"vllm", []string{"--kv-cache-dtype", "FP8_E4M3"}, []string{"kv_cache_quantized:fp8_e4m3"}},
		{"mlx-lm", []string{"--kv-bits", "4", "--kv-bits=8"}, []string{"mlx_kv_bits:8"}},
		{"ninfer", []string{"--kv-dtype", "INT8"}, []string{"kv_cache_quantized:int8"}},
		{"omlx", []string{"--kv-bits", "4", "-ctk", "q8_0"}, nil},
	}
	for _, tc := range argCases {
		got := ClassifyArgs(tc.family, tc.args)
		if got.Lossy != (len(tc.want) > 0) || !slices.Equal(got.Reasons, tc.want) {
			t.Errorf("ClassifyArgs(%q, %v) = %+v, want %v", tc.family, tc.args, got, tc.want)
		}
	}

	got := ClassifyObserved("llama-cpp", []string{"-ctk", "q8_0"}, map[string]any{"kv_cache_type_k": "q8_0", "kv_cache_type_v": "q4_0"})
	if !got.Lossy || !slices.Equal(got.Reasons, []string{"kv_cache_quantized:k=q8_0", "kv_cache_quantized:v=q4_0"}) {
		t.Fatalf("ClassifyObserved llama = %+v", got)
	}
	unverified := ClassifyObserved("llama-cpp", nil, map[string]any{
		"parameters": map[string]any{
			"kv_cache_type_k": map[string]any{"requested": "q8_0", "observed": nil},
			"kv_cache_type_v": map[string]any{"observed": "f16"},
		},
	})
	if unverified.Lossy {
		t.Fatalf("unverified nil observed should not trigger lossy: %+v", unverified)
	}
	if g := ClassifyObserved("vllm", nil, map[string]any{"kv_cache_dtype": map[string]any{"observed": "fp8_e4m3"}}); !slices.Equal(g.Reasons, []string{"kv_cache_quantized:fp8_e4m3"}) {
		t.Fatalf("vllm observed = %+v", g)
	}
	if g := ClassifyObserved("mlx-lm", nil, map[string]any{"kv_bits": json.Number("8")}); !slices.Equal(g.Reasons, []string{"mlx_kv_bits:8"}) {
		t.Fatalf("mlx observed = %+v", g)
	}
	if g := ClassifyObserved("ninfer", nil, map[string]any{"kv_dtype": "int4"}); !slices.Equal(g.Reasons, []string{"kv_cache_quantized:int4"}) {
		t.Fatalf("ninfer observed = %+v", g)
	}
}

func TestLedgerRoundTripAndValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "tuning-ledger.jsonl")
	if err := AppendLedger(path, []LedgerEntry{{
		RunID: "run-001", ExtraArgs: []string{"-fa", "on"}, SpeedTPS: floatPtr(42.5),
		VerdictReasons: []string{"z", "a", "z"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := AppendLedger(path, []LedgerEntry{{
		RecordedAt: "2026-12-17T08:00:00Z", RunID: "run-002", Lossy: true,
		NoiseReasons: []string{"swap", "cpu"},
		PairedFlips:  &PairedFlips{ComparedCases: 60, NewFail: 1, NetDelta: -1, NewFailCases: []string{"qa-09", "math-02"}},
	}}); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	_, _ = f.WriteString("\n  \n")
	_ = f.Close()

	raw, _ := os.ReadFile(path)
	if strings.Contains(strings.Split(strings.TrimSpace(string(raw)), "\n")[0], `"speed_delta_pct"`) {
		t.Fatal("nil optional numeric field must be omitted")
	}
	got, err := ReadLedger(path)
	if err != nil || len(got) != 2 {
		t.Fatalf("ReadLedger: len=%d err=%v", len(got), err)
	}
	if _, err := time.Parse(time.RFC3339, got[0].RecordedAt); err != nil || !strings.HasSuffix(got[0].RecordedAt, "Z") {
		t.Fatalf("bad default RecordedAt %q", got[0].RecordedAt)
	}
	if !slices.Equal(got[0].VerdictReasons, []string{"a", "z"}) || !slices.Equal(got[1].PairedFlips.NewFailCases, []string{"math-02", "qa-09"}) {
		t.Fatalf("sorting failed: %+v", got)
	}

	badPath := filepath.Join(t.TempDir(), "bad.jsonl")
	_ = os.WriteFile(badPath, []byte(`{"definition":"other.v0"}`+"\n"), 0o644)
	if _, err := ReadLedger(badPath); err == nil {
		t.Fatal("expected definition error")
	}
	if err := AppendLedger(filepath.Join(t.TempDir(), "nope.jsonl"), []LedgerEntry{{Definition: "wrong"}}); err == nil {
		t.Fatal("expected append validation error")
	}
}

func TestFlipsNoiseAndTrialVerdict(t *testing.T) {
	if ComputePairedFlips(nil, map[string]string{"a": "pass"}) != nil || ComputePairedFlips(map[string]string{"a": "pass"}, map[string]string{"b": "fail"}) != nil {
		t.Fatal("expected nil flips for empty/disjoint")
	}
	base, cand := map[string]string{"g1": "fail", "ok": "PASS"}, map[string]string{"g1": "pass", "ok": "pass"}
	for i := 12; i >= 1; i-- {
		id := fmt.Sprintf("case-%02d", i)
		base[id], cand[id] = "pass", "fail"
	}
	flips := ComputePairedFlips(base, cand)
	if flips.ComparedCases != 14 || flips.NewPass != 1 || flips.NewFail != 12 || len(flips.NewFailCases) != 10 || flips.NewFailCases[0] != "case-01" {
		t.Fatalf("unexpected flips: %+v", flips)
	}

	var doc map[string]any
	_ = json.Unmarshal([]byte(`{"runs":[{"requests":[{"case_id":"m1","quality":"pass"},{"case_id":"q1","quality":"fail"}]},{"requests":[{"case_id":"m1","quality":"fail"}]}]}`), &doc)
	if q := CaseQualitiesFromStudioReport(doc, 0); len(q) != 2 || q["m1"] != "pass" || CaseQualitiesFromStudioReport(doc, 2) != nil {
		t.Fatalf("bad studio qualities: %v", q)
	}

	if a := AssessNoise(NoiseSignals{PreemptRatio: floatPtr(0.10), ExternalCPUMaxPct: floatPtr(24.9), StableEnvironment: boolPtr(true)}); a.Status != NoiseClean {
		t.Fatalf("expected clean, got %+v", a)
	}
	if a := AssessNoise(NoiseSignals{ExternalCPUMaxPct: floatPtr(50), StableEnvironment: boolPtr(false)}); a.Status != NoisePaused {
		t.Fatalf("expected paused, got %+v", a)
	}
	sig := NoiseSignalsFromMeasurementContext(map[string]any{
		"environment":  map[string]any{"stable_observed_environment": false, "reasons": []any{"system_swap_activity:pswpin"}},
		"external_cpu": map[string]any{"observed_max_percent": json.Number("31.5")},
	})
	if a := AssessNoise(sig); a.Status != NoiseNoisy || !slices.Equal(a.Reasons, []string{"high_external_cpu", "swap_activity", "unstable_environment"}) {
		t.Fatalf("unexpected mc noise: %+v", a)
	}
	if CombineNoiseStatus("", NoiseClean, NoiseNoisy) != NoiseNoisy || CombineNoiseStatus(NoisePaused, NoiseNoisy) != NoisePaused {
		t.Fatal("CombineNoiseStatus mismatch")
	}

	vCases := []struct {
		in      TrialVerdictInput
		verdict string
		reasons []string
	}{
		{TrialVerdictInput{BaseSpeed: floatPtr(100), CandSpeed: floatPtr(120), NoiseStatus: NoisePaused, ParamMismatchCount: 1}, VerdictBlocked, []string{"startup_parameter_mismatch"}},
		{TrialVerdictInput{BaseSpeed: floatPtr(100), CandSpeed: floatPtr(80), NoiseStatus: NoisePaused}, VerdictBlocked, []string{"noise_paused"}},
		{TrialVerdictInput{BaseSpeed: floatPtr(100), CandSpeed: floatPtr(130), BasePassed: int64Ptr(50), CandPassed: int64Ptr(47), QualityTieTolerance: 2}, VerdictFailed, []string{"quality_regression"}},
		{TrialVerdictInput{BaseSpeed: floatPtr(0), CandSpeed: floatPtr(110)}, VerdictLeaning, []string{"missing_speed"}},
		{TrialVerdictInput{BaseSpeed: floatPtr(100), CandSpeed: floatPtr(97), NoiseStatus: NoiseNoisy}, VerdictFailed, []string{"speed_regression"}},
		{TrialVerdictInput{BaseSpeed: floatPtr(100), CandSpeed: floatPtr(112), NoiseStatus: NoiseNoisy}, VerdictLeaning, []string{"noisy_environment"}},
		{TrialVerdictInput{BaseSpeed: floatPtr(100), CandSpeed: floatPtr(102.5)}, VerdictLeaning, []string{"within_noise_band"}},
		{TrialVerdictInput{BaseSpeed: floatPtr(100), CandSpeed: floatPtr(108), Lossy: true, Flips: &PairedFlips{NewFail: 1}}, VerdictPassed, []string{"clear_speedup", "has_quality_flips", "lossy_track"}},
	}
	for i, tc := range vCases {
		got := EvaluateTrialVerdict(tc.in)
		if got.Verdict != tc.verdict || !slices.Equal(got.Reasons, tc.reasons) {
			t.Errorf("case %d: got %+v, want %s %v", i, got, tc.verdict, tc.reasons)
		}
	}
	if !SpeedWithinNoiseBand(100, 102, 3.0) || SpeedWithinNoiseBand(97, 100, 3.0) || SpeedWithinNoiseBand(0, 0, 3.0) || SpeedWithinNoiseBand(math.NaN(), 100, 3.0) {
		t.Fatal("SpeedWithinNoiseBand edge failure")
	}
}

func TestVerdictRejectsNonFiniteSpeedDeltaOverflow(t *testing.T) {
	base, cand := 1e-308, 1e308
	v := EvaluateTrialVerdict(TrialVerdictInput{BaseSpeed: &base, CandSpeed: &cand})
	if v.Verdict != VerdictLeaning || v.SpeedDeltaPct != nil || !slices.Equal(v.Reasons, []string{"nonfinite_speed_delta"}) {
		t.Fatalf("EvaluateTrialVerdict overflow: got %+v, want leaning with nil SpeedDeltaPct", v)
	}
	if _, err := json.Marshal(v); err != nil {
		t.Fatalf("json.Marshal(TrialVerdict) failed: %v", err)
	}

	abba := EvaluateABBA(ABBASeries{
		Base1:          []float64{1e-308, 1e-308},
		Cand:           []float64{1e308, 1e308},
		Base2:          []float64{1e-308, 1e-308},
		HigherIsBetter: true,
	})
	if abba.Verdict == VerdictPassed || abba.DeltaPct != nil {
		t.Fatalf("EvaluateABBA overflow: got %+v, want non-passed with nil DeltaPct", abba)
	}
	if _, err := json.Marshal(abba); err != nil {
		t.Fatalf("json.Marshal(ABBAResult) failed: %v", err)
	}
}
