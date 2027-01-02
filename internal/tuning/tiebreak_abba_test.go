package tuning

import (
	"context"
	"slices"
	"testing"
	"time"

	"inferyard/internal/platforms"
)

type scriptedThermalSampler struct {
	readings []platforms.ThermalReading
	idx      int
}

func (s *scriptedThermalSampler) Sample(context.Context) platforms.ThermalReading {
	if len(s.readings) == 0 {
		return platforms.ThermalReading{}
	}
	pos := s.idx
	if pos >= len(s.readings) {
		pos = len(s.readings) - 1
	}
	s.idx++
	return s.readings[pos]
}

func (s *scriptedThermalSampler) Close() {}

func makeFakeWashoutClock(start time.Time) (*WashoutClock, *time.Duration) {
	cur := start
	var slept time.Duration
	clk := &WashoutClock{
		Now: func() time.Time { return cur },
		Sleep: func(_ context.Context, d time.Duration) error {
			cur = cur.Add(d)
			slept += d
			return nil
		},
	}
	return clk, &slept
}

func testThermalReading(tempC, freqHz float64) platforms.ThermalReading {
	return platforms.ThermalReading{
		Available:   true,
		Source:      "fake",
		SensorTemps: map[string]float64{"gpu": tempC},
		SensorFreqs: map[string]float64{"cpu0": freqHz},
	}
}

func TestIsCloseTopTwoGates(t *testing.T) {
	pol := DefaultCloseWinnerPolicy()
	p95, p94, p90 := int64(95), int64(94), int64(90)

	if !IsCloseTopTwo(
		CloseWinnerCandidate{ID: "a", Passed: &p95, SpeedTPS: 50.5, NoiseStatus: NoiseClean},
		CloseWinnerCandidate{ID: "b", Passed: &p94, SpeedTPS: 49.5, NoiseStatus: NoiseClean},
		pol,
	) {
		t.Fatal("expected ~2% speed delta and 1-question diff to be close")
	}

	if IsCloseTopTwo(
		CloseWinnerCandidate{ID: "a", Passed: &p95, SpeedTPS: 55.0, NoiseStatus: NoiseClean},
		CloseWinnerCandidate{ID: "b", Passed: &p95, SpeedTPS: 50.0, NoiseStatus: NoiseClean},
		pol,
	) {
		t.Fatal("expected ~9% speed delta to stay outside noise band")
	}

	if IsCloseTopTwo(
		CloseWinnerCandidate{ID: "a", Passed: &p95, SpeedTPS: 50.0, NoiseStatus: NoiseClean},
		CloseWinnerCandidate{ID: "b", Passed: &p90, SpeedTPS: 50.0, NoiseStatus: NoiseClean},
		pol,
	) {
		t.Fatal("expected 5-question quality lead to skip speed tiebreak")
	}

	if IsCloseTopTwo(
		CloseWinnerCandidate{ID: "a", Passed: &p95, SpeedTPS: 50.0, Lossy: false},
		CloseWinnerCandidate{ID: "b", Passed: &p95, SpeedTPS: 50.0, Lossy: true},
		pol,
	) {
		t.Fatal("expected lossless vs lossy to skip tiebreak")
	}

	if IsCloseTopTwo(
		CloseWinnerCandidate{ID: "a", Passed: &p95, SpeedTPS: 50.0, NoiseStatus: NoisePaused},
		CloseWinnerCandidate{ID: "b", Passed: &p95, SpeedTPS: 50.0, NoiseStatus: NoiseClean},
		pol,
	) {
		t.Fatal("expected paused candidate to skip tiebreak")
	}

	disabled := pol
	disabled.Enabled = false
	if IsCloseTopTwo(
		CloseWinnerCandidate{ID: "a", Passed: &p95, SpeedTPS: 50.0},
		CloseWinnerCandidate{ID: "b", Passed: &p95, SpeedTPS: 50.0},
		disabled,
	) {
		t.Fatal("disabled policy must not trigger tiebreak")
	}

	if IsCloseTopTwo(
		CloseWinnerCandidate{ID: "a", Passed: nil, SpeedTPS: 50.0},
		CloseWinnerCandidate{ID: "b", Passed: nil, SpeedTPS: 50.0},
		pol,
	) {
		t.Fatal("unscored candidates with nil Passed must not trigger tiebreak")
	}
	zero := int64(0)
	if !IsCloseTopTwo(
		CloseWinnerCandidate{ID: "a", Passed: &zero, SpeedTPS: 50.0},
		CloseWinnerCandidate{ID: "b", Passed: &zero, SpeedTPS: 50.0},
		pol,
	) {
		t.Fatal("real zero score candidates within noise band must remain comparable")
	}
}

func TestRunABBATiebreakSymmetricConfirmedFlippedAndConfounders(t *testing.T) {
	baseTime := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	pol := DefaultCloseWinnerPolicy()
	p95 := int64(95)
	tot := int64(100)

	t.Run("candidate_b_flips_winner_with_settled_washout", func(t *testing.T) {
		clk, slept := makeFakeWashoutClock(baseTime)
		sampler := &scriptedThermalSampler{readings: []platforms.ThermalReading{
			testThermalReading(50.0, 3.0e9),
			testThermalReading(50.5, 3.0e9),
			testThermalReading(51.0, 3.0e9),
			testThermalReading(51.0, 3.0e9),
			testThermalReading(50.5, 3.0e9),
			testThermalReading(51.0, 3.0e9),
			testThermalReading(51.0, 3.0e9),
			testThermalReading(50.5, 3.0e9),
			testThermalReading(51.0, 3.0e9),
			testThermalReading(51.0, 3.0e9),
			testThermalReading(50.5, 3.0e9),
			testThermalReading(51.0, 3.0e9),
		}}
		var order []string
		res, err := RunABBATiebreak(context.Background(), ABBATiebreakRequest{
			CandidateAID:   "cfg-a",
			CandidateBID:   "cfg-b",
			SpeedMetric:    "decode_tokens_per_second",
			InitialSpeedA:  floatPtr(50.5),
			InitialSpeedB:  floatPtr(49.8),
			Policy:         pol,
			Sampler:        sampler,
			InitialThermal: NewThermalReading("fake", map[string]float64{"gpu": 50.0}, map[string]float64{"cpu0": 3.0e9}),
			Clock:          clk,
			RunBlock: func(_ context.Context, sp ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error) {
				order = append(order, sp.Block+":"+sp.CandidateID)
				spd := 50.0
				if sp.Side == "b" {
					spd = 54.0
				}
				return ABBATiebreakBlockObservation{
					RunID: "run-" + sp.Block, SpeedTPS: floatPtr(spd), Passed: &p95, Total: &tot,
					NoiseStatus: NoiseClean, CaseSpeeds: map[string]float64{"c1": spd, "c2": spd + 0.5},
				}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunABBATiebreak: %v", err)
		}
		wantOrder := []string{"abba_a_1:cfg-a", "abba_b_1:cfg-b", "abba_b_2:cfg-b", "abba_a_2:cfg-a"}
		if !slices.Equal(order, wantOrder) {
			t.Fatalf("block order = %v, want %v", order, wantOrder)
		}
		if res.Status != TiebreakStatusConfirmed || res.WinnerSide != "b" || res.WinnerID != "cfg-b" || !res.Flipped || res.Verdict != VerdictPassed {
			t.Fatalf("expected B confirmed flip, got %+v", res)
		}
		if res.ABBA.Washout == nil || !res.ABBA.Washout.AllSettled || res.ABBA.Washout.Status != WashoutStatusSettled || *slept < 20*time.Second {
			t.Fatalf("expected settled washout >=20s, got washout=%+v slept=%v", res.ABBA.Washout, *slept)
		}
	})

	t.Run("candidate_a_confirmed_winner", func(t *testing.T) {
		clk, _ := makeFakeWashoutClock(baseTime)
		sampler := &scriptedThermalSampler{readings: []platforms.ThermalReading{testThermalReading(48.0, 3.0e9)}}
		res, err := RunABBATiebreak(context.Background(), ABBATiebreakRequest{
			CandidateAID: "cfg-a", CandidateBID: "cfg-b", SpeedMetric: "decode_tokens_per_second",
			Policy: pol, Sampler: sampler, Clock: clk,
			RunBlock: func(_ context.Context, sp ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error) {
				spd := 54.0
				if sp.Side == "b" {
					spd = 50.0
				}
				return ABBATiebreakBlockObservation{RunID: sp.Block, SpeedTPS: floatPtr(spd), Passed: &p95, Total: &tot, NoiseStatus: NoiseClean}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunABBATiebreak: %v", err)
		}
		if res.Status != TiebreakStatusConfirmed || res.WinnerSide != "a" || res.WinnerID != "cfg-a" || res.Flipped || res.Verdict != VerdictPassed {
			t.Fatalf("expected A confirmed winner, got %+v", res)
		}
	})

	t.Run("true_tie_stays_inconclusive_leaning", func(t *testing.T) {
		clk, _ := makeFakeWashoutClock(baseTime)
		sampler := &scriptedThermalSampler{readings: []platforms.ThermalReading{testThermalReading(48.0, 3.0e9)}}
		res, err := RunABBATiebreak(context.Background(), ABBATiebreakRequest{
			CandidateAID: "cfg-a", CandidateBID: "cfg-b", SpeedMetric: "decode_tokens_per_second",
			Policy: pol, Sampler: sampler, Clock: clk,
			RunBlock: func(_ context.Context, sp ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error) {
				spd := 50.0
				if sp.Side == "b" {
					spd = 50.5
				}
				return ABBATiebreakBlockObservation{RunID: sp.Block, SpeedTPS: floatPtr(spd), Passed: &p95, Total: &tot, NoiseStatus: NoiseClean}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunABBATiebreak: %v", err)
		}
		if res.Status != TiebreakStatusInconclusive || res.WinnerSide != "" || res.Verdict != VerdictLeaning || !slices.Contains(res.Reasons, "within_noise_band") {
			t.Fatalf("expected leaning within_noise_band, got %+v", res)
		}
	})

	t.Run("thermal_carryover_downgrades_apparent_win_to_leaning", func(t *testing.T) {
		clk, _ := makeFakeWashoutClock(baseTime)
		polTight := pol
		polTight.Washout.MinSeconds = 5
		polTight.Washout.MaxSeconds = 5
		sampler := &scriptedThermalSampler{readings: []platforms.ThermalReading{
			testThermalReading(50.0, 3.0e9),
			testThermalReading(50.0, 3.0e9),
			testThermalReading(50.0, 3.0e9),
			testThermalReading(62.0, 3.0e9),
			testThermalReading(62.0, 3.0e9),
			testThermalReading(62.0, 3.0e9),
			testThermalReading(62.0, 3.0e9),
			testThermalReading(62.0, 3.0e9),
			testThermalReading(62.0, 3.0e9),
			testThermalReading(50.0, 3.0e9),
			testThermalReading(50.0, 3.0e9),
			testThermalReading(50.0, 3.0e9),
		}}
		res, err := RunABBATiebreak(context.Background(), ABBATiebreakRequest{
			CandidateAID: "cfg-a", CandidateBID: "cfg-b", SpeedMetric: "decode_tokens_per_second",
			Policy: polTight, Sampler: sampler,
			InitialThermal: NewThermalReading("fake", map[string]float64{"gpu": 50.0}, map[string]float64{"cpu0": 3.0e9}),
			Clock:          clk,
			RunBlock: func(_ context.Context, sp ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error) {
				spd := 50.0
				if sp.Side == "b" {
					spd = 56.0
				}
				return ABBATiebreakBlockObservation{RunID: sp.Block, SpeedTPS: floatPtr(spd), Passed: &p95, Total: &tot, NoiseStatus: NoiseClean}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunABBATiebreak: %v", err)
		}
		if res.Status != TiebreakStatusInconclusive || res.Verdict != VerdictLeaning || !slices.Contains(res.Reasons, "thermal_carryover") {
			t.Fatalf("expected thermal carryover downgrade to leaning, got %+v", res)
		}
	})

	t.Run("baseline_drift_prevents_false_a_win", func(t *testing.T) {
		clk, _ := makeFakeWashoutClock(baseTime)
		sampler := &scriptedThermalSampler{readings: []platforms.ThermalReading{testThermalReading(50.0, 3.0e9)}}
		res, err := RunABBATiebreak(context.Background(), ABBATiebreakRequest{
			CandidateAID: "cfg-a", CandidateBID: "cfg-b", SpeedMetric: "decode_tokens_per_second",
			Policy: pol, Sampler: sampler, Clock: clk,
			RunBlock: func(_ context.Context, sp ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error) {
				speeds := map[string]float64{"abba_a_1": 60.0, "abba_b_1": 50.0, "abba_b_2": 50.0, "abba_a_2": 52.0}
				return ABBATiebreakBlockObservation{RunID: sp.Block, SpeedTPS: floatPtr(speeds[sp.Block]), Passed: &p95, Total: &tot, NoiseStatus: NoiseClean}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunABBATiebreak: %v", err)
		}
		if res.Status != TiebreakStatusInconclusive || res.Verdict != VerdictLeaning || !slices.Contains(res.Reasons, "baseline_drift") {
			t.Fatalf("expected baseline drift downgrade to leaning, got %+v", res)
		}
	})

	t.Run("quality_win_gated_by_noise_and_drift", func(t *testing.T) {
		clk, _ := makeFakeWashoutClock(baseTime)
		sampler := &scriptedThermalSampler{readings: []platforms.ThermalReading{testThermalReading(48.0, 3.0e9)}}
		p90, p98 := int64(90), int64(98)
		res, err := RunABBATiebreak(context.Background(), ABBATiebreakRequest{
			CandidateAID: "cfg-a", CandidateBID: "cfg-b", SpeedMetric: "decode_tokens_per_second",
			Policy: pol, Sampler: sampler, Clock: clk,
			RunBlock: func(_ context.Context, sp ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error) {
				p := p90
				if sp.Side == "b" {
					p = p98
				}
				return ABBATiebreakBlockObservation{RunID: sp.Block, SpeedTPS: floatPtr(50.0), Passed: &p, Total: &tot, NoiseStatus: NoiseNoisy}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunABBATiebreak: %v", err)
		}
		if res.Status != TiebreakStatusInconclusive || res.Verdict != VerdictLeaning || res.WinnerSide != "" || !slices.Contains(res.Reasons, "noisy_environment") {
			t.Fatalf("expected noisy quality win downgraded to leaning, got %+v", res)
		}
	})

	t.Run("washout_timeout_blocks_confirmation", func(t *testing.T) {
		clk, _ := makeFakeWashoutClock(baseTime)
		polTight := pol
		polTight.Washout.MinSeconds, polTight.Washout.MaxSeconds = 5, 5
		sampler := &scriptedThermalSampler{readings: []platforms.ThermalReading{
			testThermalReading(58.0, 3.0e9),
			testThermalReading(58.0, 3.0e9),
		}}
		res, err := RunABBATiebreak(context.Background(), ABBATiebreakRequest{
			CandidateAID: "cfg-a", CandidateBID: "cfg-b", SpeedMetric: "decode_tokens_per_second",
			Policy: polTight, Sampler: sampler,
			InitialThermal: NewThermalReading("fake", map[string]float64{"gpu": 50.0}, map[string]float64{"cpu0": 3.0e9}),
			Clock:          clk,
			RunBlock: func(_ context.Context, sp ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error) {
				spd := 50.0
				if sp.Side == "b" {
					spd = 56.0
				}
				return ABBATiebreakBlockObservation{RunID: sp.Block, SpeedTPS: floatPtr(spd), Passed: &p95, Total: &tot, NoiseStatus: NoiseClean}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunABBATiebreak: %v", err)
		}
		if res.Status != TiebreakStatusInconclusive || res.Verdict != VerdictLeaning || res.WinnerSide != "" || !slices.Contains(res.Reasons, "washout_timed_out") {
			t.Fatalf("expected pre-ABBA washout timeout downgraded to leaning, got %+v", res)
		}
	})

	t.Run("missing_b2_speed_prevents_confirmation", func(t *testing.T) {
		clk, _ := makeFakeWashoutClock(baseTime)
		sampler := &scriptedThermalSampler{readings: []platforms.ThermalReading{testThermalReading(48.0, 3.0e9)}}
		res, err := RunABBATiebreak(context.Background(), ABBATiebreakRequest{
			CandidateAID: "cfg-a", CandidateBID: "cfg-b", SpeedMetric: "decode_tokens_per_second",
			Policy: pol, Sampler: sampler, Clock: clk,
			RunBlock: func(_ context.Context, sp ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error) {
				var spd *float64
				switch sp.Block {
				case "abba_a_1", "abba_a_2":
					spd = floatPtr(50.0)
				case "abba_b_1":
					spd = floatPtr(56.0)
				}
				return ABBATiebreakBlockObservation{RunID: sp.Block, SpeedTPS: spd, Passed: &p95, Total: &tot, NoiseStatus: NoiseClean}, nil
			},
		})
		if err != nil {
			t.Fatalf("RunABBATiebreak: %v", err)
		}
		if res.Status != TiebreakStatusInconclusive || res.Verdict != VerdictLeaning || res.WinnerSide != "" || !slices.Contains(res.Reasons, "insufficient_samples") {
			t.Fatalf("expected missing B2 speed downgraded to leaning, got %+v", res)
		}
	})
}
