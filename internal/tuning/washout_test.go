package tuning

import (
	"context"
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"inferyard/internal/platforms"
)

type fakeThermalClock struct {
	now         time.Time
	totalSlept  time.Duration
	sleepCalls  int
	onSleep     func(d time.Duration)
	cancelAfter int
}

func newFakeThermalClock() *fakeThermalClock {
	return &fakeThermalClock{now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)}
}

func (c *fakeThermalClock) clock() *WashoutClock {
	return &WashoutClock{
		Now: func() time.Time { return c.now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			c.sleepCalls++
			if c.cancelAfter > 0 && c.sleepCalls >= c.cancelAfter {
				return context.Canceled
			}
			c.now = c.now.Add(d)
			c.totalSlept += d
			if c.onSleep != nil {
				c.onSleep(d)
			}
			return nil
		},
	}
}

type fakeThermalSampler struct {
	sampleFn func(ctx context.Context) platforms.ThermalReading
	closed   bool
}

func (s *fakeThermalSampler) Sample(ctx context.Context) platforms.ThermalReading {
	if s.sampleFn == nil {
		return platforms.ThermalReading{}
	}
	return s.sampleFn(ctx)
}

func (s *fakeThermalSampler) Close() { s.closed = true }

func TestWashoutPolicyAndSensorDeltas(t *testing.T) {
	q := DefaultWashoutPolicy("quick")
	th := DefaultWashoutPolicy("thorough")
	if q.MinSeconds != 5 || q.MaxSeconds != 30 || th.MinSeconds != 10 || th.MaxSeconds != 60 {
		t.Fatalf("unexpected default policies: quick=%+v thorough=%+v", q, th)
	}

	minS, maxS, tolC := 12.0, 8.0, 2.5
	resolved := ResolveWashoutPolicy("quick", AutoTuneOptions{
		WashoutMinSeconds:     &minS,
		WashoutMaxSeconds:     &maxS,
		WashoutTempToleranceC: &tolC,
	})
	if resolved.MinSeconds != 12 || resolved.MaxSeconds != 12 || resolved.TempToleranceC != 2.5 {
		t.Fatalf("expected max clamped to min=12, got %+v", resolved)
	}
	disabled := ResolveWashoutPolicy("thorough", AutoTuneOptions{NoWashout: true})
	if !disabled.Disabled || disabled.MinSeconds != 0 || disabled.MaxSeconds != 0 {
		t.Fatalf("expected disabled policy, got %+v", disabled)
	}

	base := NewThermalReading("linux-sensors.v2",
		map[string]float64{"cpu": 50.0, "gpu": 45.0},
		map[string]float64{"p0": 4.0e9, "p1": 4.0e9, "p2": 4.0e9},
	)
	oneIdleCore := NewThermalReading("linux-sensors.v2",
		map[string]float64{"cpu": 51.0, "gpu": 50.0},
		map[string]float64{"p0": 2.0e9, "p1": 3.96e9, "p2": 4.0e9},
	)
	delta := ThermalDeltaC(oneIdleCore, base)
	if delta == nil || math.Abs(*delta-5.0) > 1e-6 {
		t.Fatalf("expected matched-sensor max delta +5.0C, got %v", delta)
	}
	drop := FreqDropPct(oneIdleCore, base)
	if drop == nil || math.Abs(*drop-1.0) > 1e-6 {
		t.Fatalf("expected median freq drop 1.0%% (ignoring single idle core), got %v", drop)
	}

	throttled := NewThermalReading("linux-sensors.v2",
		map[string]float64{"cpu": 75.0, "gpu": 70.0},
		map[string]float64{"p0": 3.2e9, "p1": 3.2e9, "p2": 3.9e9},
	)
	dropT := FreqDropPct(throttled, base)
	if dropT == nil || math.Abs(*dropT-20.0) > 1e-6 {
		t.Fatalf("expected median freq drop 20.0%%, got %v", dropT)
	}
}

func TestRunWashoutTransitionStateMachine(t *testing.T) {
	base := NewThermalReading("macos-smc.v1", map[string]float64{"Tp01": 50.0}, map[string]float64{"p0": 4.0e9})
	pol := WashoutPolicy{MinSeconds: 5, MaxSeconds: 15, PollIntervalSeconds: 2, TempToleranceC: 3, FreqDropTolerancePct: 5}

	t.Run("skipped_when_disabled", func(t *testing.T) {
		clk := newFakeThermalClock()
		tr, _, err := RunWashoutTransition(context.Background(), "a1", "b1", base, WashoutPolicy{Disabled: true}, &fakeThermalSampler{}, clk.clock(), time.Time{})
		if err != nil || tr.Status != WashoutStatusSkipped || tr.WaitedSeconds != 0 || !slices.Contains(tr.Reasons, "washout_disabled") || clk.totalSlept != 0 {
			t.Fatalf("unexpected skipped result: tr=%+v slept=%v err=%v", tr, clk.totalSlept, err)
		}
	})

	t.Run("settles_after_polling", func(t *testing.T) {
		clk := newFakeThermalClock()
		temp := 60.0
		clk.onSleep = func(d time.Duration) { temp -= d.Seconds() * 1.0 }
		sampler := &fakeThermalSampler{sampleFn: func(context.Context) platforms.ThermalReading {
			return platforms.NewThermalReading("macos-smc.v1", map[string]float64{"Tp01": temp}, map[string]float64{"p0": 4.0e9})
		}}
		tr, endR, err := RunWashoutTransition(context.Background(), "a1", "b1", base, pol, sampler, clk.clock(), time.Time{})
		if err != nil || tr.Status != WashoutStatusSettled || tr.WaitedSeconds != 7.0 || endR.PeakTempC == nil || *endR.PeakTempC != 53.0 {
			t.Fatalf("unexpected polled settle: tr=%+v end=%+v err=%v", tr, endR, err)
		}
	})

	t.Run("timed_out_with_temp_freq_and_budget_limit", func(t *testing.T) {
		clk := newFakeThermalClock()
		sampler := &fakeThermalSampler{sampleFn: func(context.Context) platforms.ThermalReading {
			return platforms.NewThermalReading("linux-sensors.v2", map[string]float64{"Tp01": 62.0}, map[string]float64{"p0": 3.0e9})
		}}
		deadline := clk.now.Add(9 * time.Second)
		tr, _, err := RunWashoutTransition(context.Background(), "a1", "b1", base, pol, sampler, clk.clock(), deadline)
		if err != nil || tr.Status != WashoutStatusTimedOut || tr.WaitedSeconds != 9.0 {
			t.Fatalf("unexpected timeout: tr=%+v err=%v", tr, err)
		}
		for _, wantR := range []string{"budget_limited", "freq_below_baseline", "temp_above_baseline"} {
			if !slices.Contains(tr.Reasons, wantR) {
				t.Fatalf("missing timeout reason %q in %v", wantR, tr.Reasons)
			}
		}
	})

	t.Run("fixed_cooldown_when_sensors_unavailable", func(t *testing.T) {
		clk := newFakeThermalClock()
		tr, endR, err := RunWashoutTransition(context.Background(), "a1", "b1", ThermalReading{}, pol, &fakeThermalSampler{}, clk.clock(), time.Time{})
		if err != nil || tr.Status != WashoutStatusFixedCooldown || tr.WaitedSeconds != 5.0 || tr.SensorsAvailable || endR.Available || !slices.Contains(tr.Reasons, "sensors_unavailable") {
			t.Fatalf("unexpected sensorless transition: tr=%+v end=%+v err=%v", tr, endR, err)
		}
	})

	t.Run("context_cancellation", func(t *testing.T) {
		clk := newFakeThermalClock()
		clk.cancelAfter = 1
		_, _, err := RunWashoutTransition(context.Background(), "a1", "b1", base, pol, &fakeThermalSampler{}, clk.clock(), time.Time{})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	})
}

func TestEvaluateABBAWashoutConfounderGating(t *testing.T) {
	b1 := []float64{100, 100.2, 99.8}
	b2 := []float64{100.1, 99.9, 100.0}
	candWin := []float64{115, 115.2, 114.8}
	candReg := []float64{85, 85.2, 84.8}
	winDeltas := []float64{0.15, 0.15, 0.15, 0.15}
	regDeltas := []float64{-0.15, -0.15, -0.15, -0.15}
	pol := DefaultWashoutPolicy("quick")
	mkR := func(temp, freq float64) ThermalReading {
		return NewThermalReading("linux-sensors.v2", map[string]float64{"cpu": temp}, map[string]float64{"p0": freq})
	}
	mkBlks := func(temps, freqs []float64, gaps []*float64) *ABBAWashoutSummary {
		sides := []string{"a", "b", "b", "a"}
		names := []string{"a1", "b1", "b2", "a2"}
		blocks := make([]ABBAThermalBlock, 4)
		starts := make([]ThermalReading, 4)
		for i := range 4 {
			starts[i] = mkR(temps[i], freqs[i])
			blocks[i] = ABBAThermalBlock{Block: names[i], Side: sides[i], Start: ThermalSnapshotFromReading(starts[i])}
			if gaps != nil {
				blocks[i].ObservedGapSeconds = gaps[i]
			}
		}
		return SummarizeABBAWashout(pol, starts[0], blocks, starts, nil)
	}

	settled := mkBlks([]float64{50, 51, 51, 50.5}, []float64{4e9, 4e9, 4e9, 4e9}, nil)
	resPass := EvaluateABBA(ABBASeries{Base1: b1, Cand: candWin, Base2: b2, HigherIsBetter: true, PairedDeltas: winDeltas, Washout: settled})
	if resPass.Verdict != VerdictPassed || resPass.Washout == nil || resPass.Washout.Status != WashoutStatusSettled {
		t.Fatalf("clean settled win should pass: %+v", resPass)
	}

	carryover := mkBlks([]float64{50, 58, 59, 50.5}, []float64{4e9, 4e9, 4e9, 4e9}, nil)
	resCarry := EvaluateABBA(ABBASeries{Base1: b1, Cand: candWin, Base2: b2, HigherIsBetter: true, PairedDeltas: winDeltas, Washout: carryover})
	if resCarry.Verdict != VerdictLeaning || !slices.Contains(resCarry.Reasons, "thermal_carryover") {
		t.Fatalf("carryover win must downgrade to leaning: %+v", resCarry)
	}

	resConfoundedReg := EvaluateABBA(ABBASeries{Base1: b1, Cand: candReg, Base2: b2, HigherIsBetter: true, PairedDeltas: regDeltas, Washout: carryover})
	if resConfoundedReg.Verdict != VerdictLeaning || !slices.Contains(resConfoundedReg.Reasons, "performance_regression") || !slices.Contains(resConfoundedReg.Reasons, "thermal_carryover") {
		t.Fatalf("confounded regression must downgrade failed -> leaning: %+v", resConfoundedReg)
	}

	resCleanReg := EvaluateABBA(ABBASeries{Base1: b1, Cand: candReg, Base2: b2, HigherIsBetter: true, PairedDeltas: regDeltas, Washout: settled})
	if resCleanReg.Verdict != VerdictFailed {
		t.Fatalf("clean regression must remain failed: %+v", resCleanReg)
	}

	throttled := mkBlks([]float64{50, 51, 51, 50}, []float64{4e9, 3.2e9, 3.2e9, 4e9}, nil)
	resThrot := EvaluateABBA(ABBASeries{Base1: b1, Cand: candWin, Base2: b2, HigherIsBetter: true, PairedDeltas: winDeltas, NoiseStatus: NoiseNoisy, Washout: throttled})
	if resThrot.Verdict != VerdictLeaning || !slices.Contains(resThrot.Reasons, "thermal_throttled") {
		t.Fatalf("throttled win must downgrade to leaning: %+v", resThrot)
	}

	mildDrop := mkBlks([]float64{50, 50, 50, 50}, []float64{4e9, 3.68e9, 3.68e9, 4e9}, nil)
	resMild := EvaluateABBA(ABBASeries{Base1: b1, Cand: candWin, Base2: b2, HigherIsBetter: true, PairedDeltas: winDeltas, Washout: mildDrop})
	if resMild.Verdict != VerdictLeaning || mildDrop.ThermalThrottled || !mildDrop.FreqDropExceeded || mildDrop.Status != WashoutStatusUnsettled || !slices.Contains(resMild.Reasons, "freq_below_baseline") {
		t.Fatalf("8%% drop vs 5%% tolerance must downgrade without severe throttle: %+v washout=%+v", resMild, mildDrop)
	}

	onlyA1Starts := []ThermalReading{mkR(50, 4e9), {}, {}, {}}
	onlyA1Blocks := []ABBAThermalBlock{{Block: "a1", Side: "a"}, {Block: "b1", Side: "b"}, {Block: "b2", Side: "b"}, {Block: "a2", Side: "a"}}
	onlyA1Sum := SummarizeABBAWashout(pol, onlyA1Starts[0], onlyA1Blocks, onlyA1Starts, nil)
	resPartial := EvaluateABBA(ABBASeries{Base1: b1, Cand: candWin, Base2: b2, HigherIsBetter: true, PairedDeltas: winDeltas, Washout: onlyA1Sum})
	if onlyA1Sum.MaxTempDeltaC != nil || onlyA1Sum.MaxFreqDropPct != nil || onlyA1Sum.AllSettled || !onlyA1Sum.IncompleteEvidence || onlyA1Sum.Status != WashoutStatusUnsettled || resPartial.Verdict != VerdictLeaning {
		t.Fatalf("single-block reading must not self-compare to 0 or settle: sum=%+v res=%+v", onlyA1Sum, resPartial)
	}

	shortGap := 2.0
	shortSum := mkBlks([]float64{50, 50, 50, 50}, []float64{4e9, 4e9, 4e9, 4e9}, []*float64{nil, &shortGap, &shortGap, &shortGap})
	resShort := EvaluateABBA(ABBASeries{Base1: b1, Cand: candWin, Base2: b2, HigherIsBetter: true, PairedDeltas: winDeltas, Washout: shortSum})
	if resShort.Verdict != VerdictLeaning || !slices.Contains(resShort.Reasons, "washout_gap_short") {
		t.Fatalf("short gap must downgrade to leaning: %+v", resShort)
	}

	preDrop := 35.0
	preTimedOut := []WashoutTransition{
		{FromBlock: "explore", ToBlock: "a1", Status: WashoutStatusTimedOut, WaitedSeconds: 30, SensorsAvailable: true, FreqDropPct: &preDrop},
		{FromBlock: "a1", ToBlock: "b1", Status: WashoutStatusSettled, WaitedSeconds: 5, SensorsAvailable: true},
	}
	warmStarts := []ThermalReading{mkR(54, 4e9), mkR(54.5, 4e9), mkR(54.5, 4e9), mkR(54.2, 4e9)}
	warmBlocks := []ABBAThermalBlock{
		{Block: "a1", Side: "a"}, {Block: "b1", Side: "b"}, {Block: "b2", Side: "b"}, {Block: "a2", Side: "a"},
	}
	warmSum := SummarizeABBAWashout(pol, warmStarts[0], warmBlocks, warmStarts, preTimedOut)
	if warmSum.Status != WashoutStatusSettled || !warmSum.AllSettled || warmSum.ThermalThrottled || warmSum.TotalWaitedSeconds != 35 {
		t.Fatalf("pre-ABBA explore transition must not pollute settled ABBA summary: %+v", warmSum)
	}
}

func TestRunCLITuneWashoutEndToEnd(t *testing.T) {
	const giB = int64(1) << 30
	facts := &LlamaModelFacts{
		ModelPath: "/models/washout-test.gguf", ModelName: "Washout-8B", Arch: "llama",
		ModelSizeBytes: 4 * giB, Backend: "metal", System: "Darwin", NumCPU: 8, TotalRAMBytes: 64 * giB,
	}
	baseProbe := func(room bool) CLITuneProbeFunc {
		return func(_ context.Context, _ CLITuneRequest, armName string, armArgs map[string]any, _ int) (CLITuneProbeResult, error) {
			if armName == "baseline" || armName == "abba_base_1" || armName == "abba_base_2" {
				return CLITuneProbeResult{DecodeTokS: 60, DecodeSamples: makeTightSamples(60), PeakMemoryMiB: 8000}, nil
			}
			if _, ok := armArgs["-fa"]; ok {
				mem := 8000.0
				spd := 75.0
				if room {
					mem = 6800.0
					spd = 60.0
				}
				return CLITuneProbeResult{DecodeTokS: spd, DecodeSamples: makeTightSamples(spd), PeakMemoryMiB: mem}, nil
			}
			return CLITuneProbeResult{DecodeTokS: 59, DecodeSamples: makeTightSamples(59), PeakMemoryMiB: 8000}, nil
		}
	}

	t.Run("settled_win", func(t *testing.T) {
		clk := newFakeThermalClock()
		curTemp := 48.0
		clk.onSleep = func(d time.Duration) {
			curTemp = max(48.0, curTemp-d.Seconds()*2.5)
		}
		sampler := &fakeThermalSampler{sampleFn: func(context.Context) platforms.ThermalReading {
			return platforms.NewThermalReading("macos-smc.v1", map[string]float64{"Tp01": curTemp}, nil)
		}}
		probe := func(ctx context.Context, req CLITuneRequest, armName string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
			curTemp = 58.0
			return baseProbe(false)(ctx, req, armName, armArgs, pairs)
		}
		var progressMsgs []string
		res, err := RunCLITune(context.Background(), CLITuneRequest{
			Family: "llama-cpp", ModelPath: facts.ModelPath, FactsOverride: facts,
			Options: AutoTuneOptions{Mode: "quick", Goal: "speed"}, ProbeFn: probe,
			ThermalSampler: sampler, WashoutClock: clk.clock(),
		}, func(p AutoTuneProgress) { progressMsgs = append(progressMsgs, p.Message) })
		if err != nil || res.Outcome != "tuned" {
			t.Fatalf("expected settled tuned win, got err=%v res=%+v", err, res)
		}
		abba, ok := res.RawResult["abba"].(ABBAResult)
		if !ok || abba.Washout == nil || abba.Washout.Status != WashoutStatusSettled || !abba.Washout.AllSettled || len(abba.Washout.Transitions) != 4 {
			t.Fatalf("unexpected settled washout summary: %+v", abba.Washout)
		}
		if !slices.Contains(progressMsgs, "waiting for thermal washout between ABBA blocks") {
			t.Fatalf("expected washout progress message in %v", progressMsgs)
		}
	})

	t.Run("thermal_carryover_downgrade", func(t *testing.T) {
		clk := newFakeThermalClock()
		curTemp := 48.0
		sampler := &fakeThermalSampler{sampleFn: func(context.Context) platforms.ThermalReading {
			return platforms.NewThermalReading("macos-smc.v1", map[string]float64{"Tp01": curTemp}, nil)
		}}
		probe := func(ctx context.Context, req CLITuneRequest, armName string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
			switch armName {
			case "abba_base_1", "abba_cand_1":
				curTemp = 58.0
			case "abba_cand_2":
				curTemp = 48.5
			}
			return baseProbe(false)(ctx, req, armName, armArgs, pairs)
		}
		res, err := RunCLITune(context.Background(), CLITuneRequest{
			Family: "llama-cpp", ModelPath: facts.ModelPath, FactsOverride: facts,
			Options: AutoTuneOptions{Mode: "quick", Goal: "speed"}, ProbeFn: probe,
			ThermalSampler: sampler, WashoutClock: clk.clock(),
		}, nil)
		if err != nil || res.Outcome != VerdictLeaning || res.ErrorCode != "abba_thermal_carryover" || res.Overlay.HasChanges() {
			t.Fatalf("expected thermal carryover downgrade to leaning, got err=%v res=%+v", err, res)
		}
		abba := res.RawResult["abba"].(ABBAResult)
		if abba.Washout == nil || !abba.Washout.CarryoverDetected {
			t.Fatalf("expected CarryoverDetected=true, got %+v", abba.Washout)
		}
	})

	t.Run("thermal_throttling_downgrade", func(t *testing.T) {
		clk := newFakeThermalClock()
		curFreq := 4.0e9
		sampler := &fakeThermalSampler{sampleFn: func(context.Context) platforms.ThermalReading {
			return platforms.NewThermalReading("linux-sensors.v2", map[string]float64{"z0": 52.0}, map[string]float64{"p0": curFreq})
		}}
		probe := func(ctx context.Context, req CLITuneRequest, armName string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
			if armName == "abba_cand_1" {
				curFreq = 3.1e9
			}
			return baseProbe(false)(ctx, req, armName, armArgs, pairs)
		}
		res, err := RunCLITune(context.Background(), CLITuneRequest{
			Family: "llama-cpp", ModelPath: facts.ModelPath, FactsOverride: facts,
			Options: AutoTuneOptions{Mode: "quick", Goal: "speed"}, ProbeFn: probe,
			ThermalSampler: sampler, WashoutClock: clk.clock(),
		}, nil)
		if err != nil || res.Outcome != VerdictLeaning || res.ErrorCode != "abba_thermal_carryover" {
			t.Fatalf("expected throttling downgrade to leaning, got err=%v res=%+v", err, res)
		}
		abba := res.RawResult["abba"].(ABBAResult)
		if abba.Washout == nil || !abba.Washout.ThermalThrottled {
			t.Fatalf("expected ThermalThrottled=true, got %+v", abba.Washout)
		}
	})

	t.Run("sensorless_fixed_cooldown_passes", func(t *testing.T) {
		clk := newFakeThermalClock()
		res, err := RunCLITune(context.Background(), CLITuneRequest{
			Family: "llama-cpp", ModelPath: facts.ModelPath, FactsOverride: facts,
			Options: AutoTuneOptions{Mode: "quick", Goal: "speed"}, ProbeFn: baseProbe(false),
			ThermalSampler: &fakeThermalSampler{}, WashoutClock: clk.clock(),
		}, nil)
		if err != nil || res.Outcome != "tuned" {
			t.Fatalf("sensorless fixed cooldown should still confirm clean win: err=%v res=%+v", err, res)
		}
		abba := res.RawResult["abba"].(ABBAResult)
		if abba.Washout == nil || abba.Washout.Status != WashoutStatusFixedCooldown || abba.Washout.SensorsAvailable || clk.totalSlept != 15*time.Second {
			t.Fatalf("unexpected sensorless washout: slept=%v washout=%+v", clk.totalSlept, abba.Washout)
		}
	})

	t.Run("no_washout_records_skipped", func(t *testing.T) {
		clk := newFakeThermalClock()
		res, err := RunCLITune(context.Background(), CLITuneRequest{
			Family: "llama-cpp", ModelPath: facts.ModelPath, FactsOverride: facts,
			Options: AutoTuneOptions{Mode: "quick", Goal: "speed", NoWashout: true}, ProbeFn: baseProbe(false),
			ThermalSampler: &fakeThermalSampler{}, WashoutClock: clk.clock(),
		}, nil)
		if err != nil || res.Outcome != "tuned" || clk.totalSlept != 0 {
			t.Fatalf("expected no-washout tuned without sleep: err=%v slept=%v res=%+v", err, clk.totalSlept, res)
		}
		abba := res.RawResult["abba"].(ABBAResult)
		if abba.Washout == nil || abba.Washout.Status != WashoutStatusSkipped || !slices.Contains(abba.Washout.Reasons, "washout_disabled") {
			t.Fatalf("expected skipped washout evidence, got %+v", abba.Washout)
		}
	})

	t.Run("room_goal_carryover_downgrades", func(t *testing.T) {
		clk := newFakeThermalClock()
		curTemp := 48.0
		sampler := &fakeThermalSampler{sampleFn: func(context.Context) platforms.ThermalReading {
			return platforms.NewThermalReading("macos-smc.v1", map[string]float64{"Tp01": curTemp}, nil)
		}}
		probe := func(ctx context.Context, req CLITuneRequest, armName string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error) {
			switch armName {
			case "abba_base_1", "abba_cand_1":
				curTemp = 57.0
			case "abba_cand_2":
				curTemp = 48.5
			}
			return baseProbe(true)(ctx, req, armName, armArgs, pairs)
		}
		res, err := RunCLITune(context.Background(), CLITuneRequest{
			Family: "llama-cpp", ModelPath: facts.ModelPath, FactsOverride: facts,
			Options: AutoTuneOptions{Mode: "quick", Goal: "room"}, ProbeFn: probe,
			ThermalSampler: sampler, WashoutClock: clk.clock(),
		}, nil)
		if err != nil || res.Outcome != VerdictLeaning || res.ErrorCode != "abba_thermal_carryover" {
			t.Fatalf("room goal with thermal carryover must downgrade to leaning: err=%v res=%+v", err, res)
		}
	})
}
