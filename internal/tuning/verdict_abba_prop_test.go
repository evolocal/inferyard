package tuning

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestPropG03EvaluateABBAHigherIsBetterSignSymmetry(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(3, 10).Draw(t, "n")
		baseCenter := rapid.Float64Range(20.0, 500.0).Draw(t, "base_center")
		jitter := rapid.Float64Range(0.001, 0.004).Draw(t, "jitter")
		b1 := make([]float64, n)
		b2 := make([]float64, n)
		cFast := make([]float64, n)
		cSlow := make([]float64, n)
		dropFrac := rapid.Float64Range(0.15, 0.40).Draw(t, "drop_frac")
		for i := range n {
			off := (float64(i) - float64(n-1)/2.0) / float64(n) * jitter
			b1[i] = baseCenter * (1.0 + off)
			b2[i] = baseCenter * (1.0 + off + 0.002)
			cFast[i] = baseCenter * (1.0 - dropFrac + off)
			cSlow[i] = baseCenter * (1.0 + dropFrac + off)
		}

		numDeltas := rapid.IntRange(1, 14).Draw(t, "num_deltas")
		deltas := make([]float64, numDeltas)
		negDeltas := make([]float64, numDeltas)
		finiteCount := 0
		for i := range numDeltas {
			kind := rapid.IntRange(0, 3).Draw(t, "delta_kind")
			var d float64
			switch kind {
			case 0:
				d = rapid.Float64Range(-2.0, -0.006).Draw(t, "neg_d")
				finiteCount++
			case 1:
				d = rapid.Float64Range(-0.005, 0.005).Draw(t, "tie_d")
				finiteCount++
			case 2:
				d = rapid.Float64Range(0.006, 2.0).Draw(t, "pos_d")
				finiteCount++
			default:
				d = rapid.SampledFrom([]float64{math.NaN(), math.Inf(1), math.Inf(-1)}).Draw(t, "nonfinite_d")
			}
			deltas[i] = d
			negDeltas[i] = -d
		}
		if finiteCount == 0 {
			d := rapid.Float64Range(0.02, 0.50).Draw(t, "fallback_d")
			deltas[0] = d
			negDeltas[0] = -d
		}

		hi := EvaluateABBA(ABBASeries{
			Base1:          b1,
			Cand:           cSlow,
			Base2:          b2,
			HigherIsBetter: true,
			PairedDeltas:   deltas,
		})
		lo := EvaluateABBA(ABBASeries{
			Base1:          b1,
			Cand:           cFast,
			Base2:          b2,
			HigherIsBetter: false,
			PairedDeltas:   negDeltas,
		})
		if hi.PairedSignRate == nil || lo.PairedSignRate == nil {
			t.Fatalf("expected non-nil PairedSignRate: hi=%v lo=%v", hi.PairedSignRate, lo.PairedSignRate)
		}
		if math.Abs(*hi.PairedSignRate-*lo.PairedSignRate) > 1e-12 {
			t.Fatalf("orientation symmetry broken: HigherIsBetter=true rate=%.6f vs HigherIsBetter=false negated rate=%.6f", *hi.PairedSignRate, *lo.PairedSignRate)
		}

		nonTieN := rapid.IntRange(2, 10).Draw(t, "non_tie_n")
		nonTie := make([]float64, nonTieN)
		for i := range nonTieN {
			mag := rapid.Float64Range(0.01, 0.90).Draw(t, "mag")
			if rapid.Bool().Draw(t, "neg") {
				nonTie[i] = -mag
			} else {
				nonTie[i] = mag
			}
		}
		rHi := EvaluateABBA(ABBASeries{Base1: b1, Cand: cSlow, Base2: b2, HigherIsBetter: true, PairedDeltas: nonTie})
		rLo := EvaluateABBA(ABBASeries{Base1: b1, Cand: cSlow, Base2: b2, HigherIsBetter: false, PairedDeltas: nonTie})
		if rHi.PairedSignRate == nil || rLo.PairedSignRate == nil {
			t.Fatalf("missing PairedSignRate for non-tie deltas")
		}
		if math.Abs((*rHi.PairedSignRate+*rLo.PairedSignRate)-1.0) > 1e-12 {
			t.Fatalf("non-tie complement violated: hi=%.6f lo=%.6f sum=%.6f", *rHi.PairedSignRate, *rLo.PairedSignRate, *rHi.PairedSignRate+*rLo.PairedSignRate)
		}

		winDeltas := make([]float64, n)
		regDeltas := make([]float64, n)
		for i := range n {
			mag := rapid.Float64Range(0.05, 0.50).Draw(t, "win_mag")
			winDeltas[i] = -mag
			regDeltas[i] = mag
		}
		latWin := EvaluateABBA(ABBASeries{
			Base1:          b1,
			Cand:           cFast,
			Base2:          b2,
			HigherIsBetter: false,
			PairedDeltas:   winDeltas,
		})
		if latWin.PairedSignRate == nil || *latWin.PairedSignRate != 1.0 {
			t.Fatalf("latency win PairedSignRate = %v, want 1.0 (verdict=%s reasons=%v)", latWin.PairedSignRate, latWin.Verdict, latWin.Reasons)
		}
		if latWin.Verdict != VerdictPassed {
			t.Fatalf("latency win Verdict = %s (reasons=%v), want %s", latWin.Verdict, latWin.Reasons, VerdictPassed)
		}

		latReg := EvaluateABBA(ABBASeries{
			Base1:          b1,
			Cand:           cSlow,
			Base2:          b2,
			HigherIsBetter: false,
			PairedDeltas:   regDeltas,
		})
		if latReg.PairedSignRate == nil || *latReg.PairedSignRate != 0.0 {
			t.Fatalf("latency regression PairedSignRate = %v, want 0.0", latReg.PairedSignRate)
		}
		if latReg.Verdict != VerdictFailed {
			t.Fatalf("latency regression Verdict = %s (reasons=%v), want %s", latReg.Verdict, latReg.Reasons, VerdictFailed)
		}
	})
}

func makeTightSamples(center float64) []float64 {
	return []float64{center * 0.999, center, center * 1.001}
}

func TestPropG04RunCLIABBAStrictConfirmationGate(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		base := rapid.Float64Range(50.0, 300.0).Draw(t, "base")
		driftPct := rapid.Float64Range(0.08, 0.25).Draw(t, "drift_pct")
		gainExtra := rapid.Float64Range(0.04, 0.20).Draw(t, "gain_extra")
		baseMem := rapid.Float64Range(4000.0, 24000.0).Draw(t, "base_mem")
		memSaveFrac := rapid.Float64Range(0.06, 0.35).Draw(t, "mem_save_frac")

		req := CLITuneRequest{Family: "llama-cpp", ModelPath: "/models/test.gguf"}
		refBase := CLITuneProbeResult{DecodeTokS: base, DecodeSamples: makeTightSamples(base), PeakMemoryMiB: baseMem}

		b1Speed := base
		b2Speed := base * (1.0 + driftPct)
		candSpeed := base * (1.0 + driftPct + gainExtra)
		driftProbe := func(_ context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
			switch armName {
			case "abba_base_1":
				return CLITuneProbeResult{DecodeTokS: b1Speed, DecodeSamples: makeTightSamples(b1Speed), PeakMemoryMiB: baseMem}, nil
			case "abba_base_2":
				return CLITuneProbeResult{DecodeTokS: b2Speed, DecodeSamples: makeTightSamples(b2Speed), PeakMemoryMiB: baseMem}, nil
			default:
				return CLITuneProbeResult{DecodeTokS: candSpeed, DecodeSamples: makeTightSamples(candSpeed), PeakMemoryMiB: baseMem}, nil
			}
		}
		speedWinner := cliEvaluatedArm{name: "flash_attn_on", args: map[string]any{"-fa": "on"}, improvedSpeed: true}
		confirmed, _, _, gainPct, _, _, _, _, abbaRes, err := runCLIABBA(
			context.Background(), req, driftProbe, speedWinner, refBase, "chat", false, 3,
		)
		if err != nil {
			t.Fatalf("runCLIABBA(speed drift): %v", err)
		}
		if abbaRes.Verdict != VerdictLeaning || gainPct < cliSpeedMinGainPct {
			t.Fatalf("unexpected drift setup: verdict=%s gain=%.2f reasons=%v", abbaRes.Verdict, gainPct, abbaRes.Reasons)
		}
		if confirmed {
			t.Fatalf("speed goal confirmed leaning ABBA (verdict=%s stable=%v gain=%.2f reasons=%v)", abbaRes.Verdict, abbaRes.Stable, gainPct, abbaRes.Reasons)
		}

		stableB2 := base * (1.0 + rapid.Float64Range(-0.005, 0.005).Draw(t, "tiny_drift"))
		stableCand := base * (1.0 + rapid.Float64Range(0.05, 0.30).Draw(t, "stable_gain"))
		stableSpeedProbe := func(_ context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
			switch armName {
			case "abba_base_1":
				return CLITuneProbeResult{DecodeTokS: base, DecodeSamples: makeTightSamples(base), PeakMemoryMiB: baseMem}, nil
			case "abba_base_2":
				return CLITuneProbeResult{DecodeTokS: stableB2, DecodeSamples: makeTightSamples(stableB2), PeakMemoryMiB: baseMem}, nil
			default:
				return CLITuneProbeResult{DecodeTokS: stableCand, DecodeSamples: makeTightSamples(stableCand), PeakMemoryMiB: baseMem}, nil
			}
		}
		stableOK, _, _, stableGain, _, _, _, _, stableABBA, err := runCLIABBA(
			context.Background(), req, stableSpeedProbe, speedWinner, refBase, "chat", false, 3,
		)
		if err != nil {
			t.Fatalf("runCLIABBA(speed stable): %v", err)
		}
		if stableABBA.Verdict != VerdictPassed || stableGain < cliSpeedMinGainPct || !stableOK {
			t.Fatalf("stable speed win must confirm: ok=%v verdict=%s gain=%.2f reasons=%v", stableOK, stableABBA.Verdict, stableGain, stableABBA.Reasons)
		}

		roomDrifting := rapid.Bool().Draw(t, "room_drifting")
		roomRatio := rapid.Float64Range(0.97, 1.01).Draw(t, "room_speed_ratio")
		candMem := baseMem * (1.0 - memSaveFrac)
		var roomB2 float64
		if roomDrifting {
			roomB2 = base * (1.0 + driftPct)
		} else {
			roomB2 = base * (1.0 + rapid.Float64Range(-0.005, 0.005).Draw(t, "room_tiny_drift"))
		}
		roomBaseMed := (base + roomB2) / 2.0
		roomCandSpeed := roomBaseMed * roomRatio
		roomProbe := func(_ context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
			switch armName {
			case "abba_base_1":
				return CLITuneProbeResult{DecodeTokS: base, DecodeSamples: makeTightSamples(base), PeakMemoryMiB: baseMem}, nil
			case "abba_base_2":
				return CLITuneProbeResult{DecodeTokS: roomB2, DecodeSamples: makeTightSamples(roomB2), PeakMemoryMiB: baseMem}, nil
			default:
				return CLITuneProbeResult{DecodeTokS: roomCandSpeed, DecodeSamples: makeTightSamples(roomCandSpeed), PeakMemoryMiB: candMem}, nil
			}
		}
		roomWinner := cliEvaluatedArm{name: "kv_q8_0", args: map[string]any{"-ctk": "q8_0"}, isRoomSaver: true}
		roomOK, _, _, _, memSavedPct, _, _, _, roomABBA, err := runCLIABBA(
			context.Background(), req, roomProbe, roomWinner, refBase, "chat", true, 3,
		)
		if err != nil {
			t.Fatalf("runCLIABBA(room): %v", err)
		}
		if memSavedPct < cliRoomMinSavedPct {
			t.Fatalf("setup expected memSavedPct >= %.1f, got %.2f", cliRoomMinSavedPct, memSavedPct)
		}
		if roomDrifting {
			if roomABBA.Stable || roomOK {
				t.Fatalf("room goal confirmed drifting baseline: ok=%v stable=%v verdict=%s reasons=%v", roomOK, roomABBA.Stable, roomABBA.Verdict, roomABBA.Reasons)
			}
		} else {
			if !roomABBA.Stable || !roomOK {
				t.Fatalf("stable room saver must confirm: ok=%v stable=%v verdict=%s reasons=%v", roomOK, roomABBA.Stable, roomABBA.Verdict, roomABBA.Reasons)
			}
		}
	})
}

func TestPropB84548VerdictAndABBANonFiniteOverflowGuards(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tinyBase := rapid.SampledFrom([]float64{math.SmallestNonzeroFloat64, 1e-308, 1e-250, 1e-200}).Draw(t, "tiny_base")
		hugeCand := rapid.SampledFrom([]float64{1e250, 1e300, 1e308, math.MaxFloat64 / 2.0}).Draw(t, "huge_cand")
		band := rapid.SampledFrom([]float64{-1.0, 0.0, 3.0, math.NaN(), math.Inf(1)}).Draw(t, "band")

		tv := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:    floatPtr(tinyBase),
			CandSpeed:    floatPtr(hugeCand),
			NoiseBandPct: band,
			NoiseStatus:  NoiseClean,
		})
		if tv.SpeedDeltaPct != nil {
			t.Fatalf("overflow EvaluateTrialVerdict emitted SpeedDeltaPct=%v (verdict=%s)", *tv.SpeedDeltaPct, tv.Verdict)
		}
		if tv.Verdict != VerdictLeaning || !slices.Contains(tv.Reasons, "nonfinite_speed_delta") {
			t.Fatalf("overflow EvaluateTrialVerdict = (%s, %v), want leaning with nonfinite_speed_delta", tv.Verdict, tv.Reasons)
		}

		anyFloat := func(label string) float64 {
			return rapid.SampledFrom([]float64{
				math.NaN(), math.Inf(1), math.Inf(-1),
				-1e308, -10.0, 0.0, 1e-308, 1.0, 100.0, 101.0, 1e308,
			}).Draw(t, label)
		}
		a := anyFloat("a")
		b := anyFloat("b")
		tvAny := EvaluateTrialVerdict(TrialVerdictInput{
			BaseSpeed:    floatPtr(a),
			CandSpeed:    floatPtr(b),
			NoiseBandPct: band,
			NoiseStatus:  NoiseClean,
		})
		if tvAny.SpeedDeltaPct != nil && !isFinite(*tvAny.SpeedDeltaPct) {
			t.Fatalf("EvaluateTrialVerdict returned non-finite SpeedDeltaPct=%v for a=%g b=%g", *tvAny.SpeedDeltaPct, a, b)
		}
		if !isFinite(a) || !isFinite(b) || a <= 0 {
			if tvAny.SpeedDeltaPct != nil || tvAny.Verdict == VerdictPassed {
				t.Fatalf("invalid speeds a=%g b=%g yielded passed/non-nil delta: %+v", a, b, tvAny)
			}
		}

		within := SpeedWithinNoiseBand(a, b, band)
		if !isFinite(a) || !isFinite(b) || math.IsNaN(band) || max(a, b) <= 0 {
			if within {
				t.Fatalf("SpeedWithinNoiseBand(%g, %g, %g) = true, want false", a, b, band)
			}
		} else {
			rel := math.Abs(a-b) / max(a, b) * 100.0
			wantWithin := isFinite(rel) && rel < normalizeNoiseBandPct(band)
			if within != wantWithin {
				t.Fatalf("SpeedWithinNoiseBand(%g, %g, %g) = %v, want %v", a, b, band, within, wantWithin)
			}
		}

		b2Huge := rapid.Float64Range(1.0e308, 1.15e308).Draw(t, "b2_huge")
		mult := rapid.Float64Range(1.25, 1.50).Draw(t, "mult")
		b1Huge := b2Huge * mult
		driftRes := EvaluateABBA(ABBASeries{
			Base1:          []float64{b1Huge, b1Huge, b1Huge},
			Cand:           []float64{b1Huge, b1Huge, b1Huge},
			Base2:          []float64{b2Huge, b2Huge, b2Huge},
			HigherIsBetter: true,
		})
		if driftRes.DriftP10 == nil || !isFinite(*driftRes.DriftP10) || *driftRes.DriftP10 <= DefaultDriftTolP10 {
			t.Fatalf("huge-scale drift miscalculated: DriftP10=%v stable=%v", driftRes.DriftP10, driftRes.Stable)
		}
		if driftRes.Stable {
			t.Fatalf("huge-scale drift (mult=%.3f) falsely marked Stable=true (DriftP10=%.6f)", mult, *driftRes.DriftP10)
		}

		deltaRes := EvaluateABBA(ABBASeries{
			Base1:          []float64{tinyBase, tinyBase, tinyBase},
			Cand:           []float64{hugeCand, hugeCand, hugeCand},
			Base2:          []float64{tinyBase, tinyBase, tinyBase},
			HigherIsBetter: true,
		})
		if deltaRes.DeltaPct != nil {
			t.Fatalf("overflow EvaluateABBA emitted DeltaPct=%v (verdict=%s)", *deltaRes.DeltaPct, deltaRes.Verdict)
		}
		if deltaRes.Verdict == VerdictPassed {
			t.Fatalf("overflow EvaluateABBA falsely returned VerdictPassed")
		}
	})
}

func TestPropB84548ThoroughBudgetExhaustedNeverClaimsTuned(t *testing.T) {
	const giB = int64(1024 * 1024 * 1024)
	sawConfirmedBlock := false

	rapid.Check(t, func(t *rapid.T) {
		baseSpeed := rapid.Float64Range(40.0, 250.0).Draw(t, "base_speed")
		winMult := rapid.Float64Range(1.12, 1.50).Draw(t, "win_mult")
		goal := rapid.SampledFrom([]string{"speed", "room"}).Draw(t, "goal")
		use := rapid.SampledFrom([]string{"chat", "coding"}).Draw(t, "use")
		baseMem := rapid.Float64Range(6000.0, 16000.0).Draw(t, "base_mem")

		facts := LlamaModelFacts{
			ModelPath:      "/models/budget-prop.gguf",
			ModelName:      "Budget-Prop",
			Arch:           "llama",
			ModelSizeBytes: 4 * giB,
			Backend:        "cuda",
			System:         "Linux",
			NumCPU:         8,
			TotalRAMBytes:  64 * giB,
		}

		budget := 3 * time.Millisecond
		start := time.Now()
		winnerEvaluated := false
		abbaCalled := false

		res, err := RunCLITune(context.Background(), CLITuneRequest{
			Family:        "llama-cpp",
			ModelPath:     facts.ModelPath,
			FactsOverride: &facts,
			Options: AutoTuneOptions{
				Mode:    "thorough",
				Goal:    goal,
				Use:     use,
				Minutes: float64(budget) / float64(time.Minute),
			},
			ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
				switch armName {
				case "baseline":
					return CLITuneProbeResult{
						DecodeTokS:    baseSpeed,
						PromptTokS:    baseSpeed * 4.0,
						DecodeSamples: makeTightSamples(baseSpeed),
						PromptSamples: makeTightSamples(baseSpeed * 4.0),
						PeakMemoryMiB: baseMem,
					}, nil
				case "flash_attn_on":
					winnerEvaluated = true
					if wait := time.Until(start.Add(budget)) + time.Millisecond; wait > 0 {
						time.Sleep(wait)
					}
					winSpeed := baseSpeed * winMult
					return CLITuneProbeResult{
						DecodeTokS:    winSpeed,
						PromptTokS:    winSpeed * 4.0,
						DecodeSamples: makeTightSamples(winSpeed),
						PromptSamples: makeTightSamples(winSpeed * 4.0),
						PeakMemoryMiB: baseMem * 0.85,
					}, nil
				case "abba_base_1", "abba_cand_1", "abba_cand_2", "abba_base_2":
					abbaCalled = true
					return CLITuneProbeResult{DecodeTokS: baseSpeed, DecodeSamples: makeTightSamples(baseSpeed), PeakMemoryMiB: baseMem}, nil
				default:
					return CLITuneProbeResult{DecodeTokS: baseSpeed, DecodeSamples: makeTightSamples(baseSpeed), PeakMemoryMiB: baseMem}, nil
				}
			},
		}, nil)
		if err != nil {
			t.Fatalf("RunCLITune: %v", err)
		}
		if res.Outcome == "tuned" {
			t.Fatalf("thorough mode returned outcome=tuned despite budget exhaustion (error_code=%q winnerEvaluated=%v abbaCalled=%v)", res.ErrorCode, winnerEvaluated, abbaCalled)
		}
		if abbaCalled {
			t.Fatalf("ABBA should not run after budget exhaustion")
		}
		if winnerEvaluated {
			sawConfirmedBlock = true
			if res.Outcome != "no_gain" || res.ErrorCode != "budget_exhausted_before_confirmation" {
				t.Fatalf("got outcome=%q error_code=%q, want no_gain / budget_exhausted_before_confirmation", res.Outcome, res.ErrorCode)
			}
			if exhausted, _ := res.RawResult["budget_exhausted"].(bool); !exhausted {
				t.Fatalf("expected raw_result.budget_exhausted=true, got %#v", res.RawResult)
			}
			if unconfirmed, _ := res.RawResult["unconfirmed_winner_arm"].(string); unconfirmed != "flash_attn_on" {
				t.Fatalf("expected unconfirmed_winner_arm=flash_attn_on, got %q", unconfirmed)
			}
		}
	})

	if !sawConfirmedBlock {
		t.Fatal("budget exhaustion with evaluated winner never triggered")
	}
}
