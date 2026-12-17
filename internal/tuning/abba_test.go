package tuning

import (
	"math"
	"slices"
	"testing"
)

func TestPercentileDoesNotMutateInput(t *testing.T) {
	raw := []float64{40, 10, 30, 20}
	orig := slices.Clone(raw)
	if got := Percentile(raw, 0.50); math.Abs(got-25.0) > 1e-9 {
		t.Fatalf("p50 = %v, want 25.0", got)
	}
	if got := Percentile(raw, 0.10); math.Abs(got-13.0) > 1e-9 {
		t.Fatalf("p10 = %v, want 13.0", got)
	}
	if got := Percentile(raw, 0.90); math.Abs(got-37.0) > 1e-9 {
		t.Fatalf("p90 = %v, want 37.0", got)
	}
	if !slices.Equal(raw, orig) {
		t.Fatalf("Percentile mutated input: got %v, want %v", raw, orig)
	}
	if got := Percentile(nil, 0.5); got != 0 {
		t.Fatalf("empty slice Percentile = %v, want 0", got)
	}
}

func TestEvaluateABBAAllPaths(t *testing.T) {
	t.Run("throughput robust win passes", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{100, 101, 102, 103},
			Cand:           []float64{110, 111, 112, 113},
			Base2:          []float64{100.5, 101.5, 102.5, 103.5},
			HigherIsBetter: true,
			PairedDeltas:   []float64{0.10, 0.08, 0.002, 0.09}, // 1, 1, 0.5, 1 -> 0.875
		})
		if !res.Stable || !res.RobustWin || res.Verdict != VerdictPassed {
			t.Fatalf("expected stable robust pass, got %+v", res)
		}
		if res.DeltaPct == nil || *res.DeltaPct <= 8.0 {
			t.Fatalf("expected positive DeltaPct > 8%%, got %v", res.DeltaPct)
		}
		if res.PairedSignRate == nil || math.Abs(*res.PairedSignRate-0.875) > 1e-9 {
			t.Fatalf("PairedSignRate = %v, want 0.875", res.PairedSignRate)
		}
	})

	t.Run("latency lower-is-better robust win passes with negative delta_pct", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{1000, 1010, 1020},
			Cand:           []float64{880, 890, 900},
			Base2:          []float64{1005, 1015, 1025},
			HigherIsBetter: false,
		})
		if !res.Stable || !res.RobustWin || res.Verdict != VerdictPassed {
			t.Fatalf("expected latency robust pass, got %+v", res)
		}
		if res.DeltaPct == nil || *res.DeltaPct >= -10.0 {
			t.Fatalf("expected latency DeltaPct < -10%%, got %v", res.DeltaPct)
		}
	})

	t.Run("latency regression fails", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{1000, 1010, 1020},
			Cand:           []float64{1100, 1110, 1120},
			Base2:          []float64{1005, 1015, 1025},
			HigherIsBetter: false,
		})
		if res.Verdict != VerdictFailed || !slices.Equal(res.Reasons, []string{"performance_regression"}) {
			t.Fatalf("expected latency regression to fail, got %+v", res)
		}
	})

	t.Run("drift above 5pct marks unstable and downgrades to leaning", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{100, 101, 102},
			Cand:           []float64{125, 126, 127},
			Base2:          []float64{110, 111, 112}, // ~9.5% p10 drift
			HigherIsBetter: true,
		})
		if res.Stable || res.DriftP10 == nil || *res.DriftP10 <= 0.05 {
			t.Fatalf("expected unstable drift > 0.05, got %+v", res)
		}
		if res.Verdict != VerdictLeaning || !slices.Contains(res.Reasons, "baseline_drift") {
			t.Fatalf("expected leaning baseline_drift, got %+v", res)
		}
	})

	t.Run("paired sign rate below 0.55 downgrades robust speedup to leaning", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{100, 101, 102},
			Cand:           []float64{112, 113, 114},
			Base2:          []float64{100, 101, 102},
			HigherIsBetter: true,
			PairedDeltas:   []float64{0.05, -0.04, 0.003, -0.002}, // 1, 0, 0.5, 0.5 -> 0.50
		})
		if res.PairedSignRate == nil || math.Abs(*res.PairedSignRate-0.50) > 1e-9 {
			t.Fatalf("PairedSignRate = %v, want 0.50", res.PairedSignRate)
		}
		if res.Verdict != VerdictLeaning || !slices.Equal(res.Reasons, []string{"sign_near_half"}) {
			t.Fatalf("expected leaning sign_near_half, got %+v", res)
		}
	})

	t.Run("non-robust overlap downgrades to leaning", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{98, 100, 105},
			Cand:           []float64{99, 106, 115}, // median +6%, but CandP10 < BaseP90
			Base2:          []float64{98, 100, 105},
			HigherIsBetter: true,
		})
		if res.RobustWin || res.Verdict != VerdictLeaning || !slices.Contains(res.Reasons, "not_robust_win") {
			t.Fatalf("expected leaning not_robust_win, got %+v", res)
		}
	})

	t.Run("noisy environment downgrades robust win to leaning", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{100, 101, 102},
			Cand:           []float64{112, 113, 114},
			Base2:          []float64{100, 101, 102},
			HigherIsBetter: true,
			NoiseStatus:    NoiseNoisy,
		})
		if res.Verdict != VerdictLeaning || !slices.Equal(res.Reasons, []string{"noisy_environment"}) {
			t.Fatalf("expected leaning noisy_environment, got %+v", res)
		}
	})

	t.Run("clear throughput regression fails", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{100, 101, 102},
			Cand:           []float64{90, 91, 92},
			Base2:          []float64{100, 101, 102},
			HigherIsBetter: true,
		})
		if res.Verdict != VerdictFailed || !slices.Contains(res.Reasons, "performance_regression") {
			t.Fatalf("expected failed performance_regression, got %+v", res)
		}
	})

	t.Run("paused overrides highest priority even on regression or robust win", func(t *testing.T) {
		for _, cand := range [][]float64{{60, 61, 62}, {130, 131, 132}} {
			res := EvaluateABBA(ABBASeries{
				Base1:          []float64{100, 101, 102},
				Cand:           cand,
				Base2:          []float64{100, 101, 102},
				HigherIsBetter: true,
				NoiseStatus:    NoisePaused,
			})
			if res.Verdict != VerdictBlocked || !slices.Equal(res.Reasons, []string{"noise_paused"}) {
				t.Fatalf("paused must force blocked noise_paused for cand=%v, got %+v", cand, res)
			}
		}
	})

	t.Run("single baseline fallback computes robust win with nil drift", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{100, 101, 102},
			Cand:           []float64{110, 111, 112},
			HigherIsBetter: true,
		})
		if res.DriftP10 != nil || res.Stable || !res.RobustWin || res.Verdict != VerdictLeaning {
			t.Fatalf("unexpected single-baseline result: %+v", res)
		}
		if !slices.Equal(res.Reasons, []string{"incomplete_baseline"}) {
			t.Fatalf("Reasons = %v, want [incomplete_baseline]", res.Reasons)
		}
	})

	t.Run("missing samples keeps delta nil and returns leaning", func(t *testing.T) {
		res := EvaluateABBA(ABBASeries{
			Base1:          []float64{100, 101},
			Base2:          []float64{100, 101},
			HigherIsBetter: true,
		})
		if res.DeltaPct != nil || res.CandMedian != nil || res.Verdict != VerdictLeaning || !slices.Equal(res.Reasons, []string{"insufficient_samples"}) {
			t.Fatalf("unexpected missing-samples result: %+v", res)
		}
	})
}
