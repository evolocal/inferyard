package tuning

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"
)

func fmtFloatPtr(v *float64) string {
	if v == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%.4f", *v)
}

func TestEvaluateABBALatencyPairedSignRateOrientation(t *testing.T) {
	win := EvaluateABBA(ABBASeries{
		Base1:          []float64{100, 101, 102, 103},
		Cand:           []float64{80, 81, 82, 83},
		Base2:          []float64{100.5, 101.5, 102.5, 103.5},
		HigherIsBetter: false,
		PairedDeltas:   []float64{-0.20, -0.20, -0.20, -0.20},
	})
	if win.PairedSignRate == nil || *win.PairedSignRate != 1.0 {
		t.Fatalf("latency win PairedSignRate = %s, want 1.0000 (verdict=%s reasons=%v)", fmtFloatPtr(win.PairedSignRate), win.Verdict, win.Reasons)
	}
	if win.Verdict != VerdictPassed {
		t.Fatalf("latency win Verdict = %s (reasons=%v), want %s", win.Verdict, win.Reasons, VerdictPassed)
	}

	regress := EvaluateABBA(ABBASeries{
		Base1:          []float64{100, 101, 102, 103},
		Cand:           []float64{120, 121, 122, 123},
		Base2:          []float64{100.5, 101.5, 102.5, 103.5},
		HigherIsBetter: false,
		PairedDeltas:   []float64{0.20, 0.20, 0.20, 0.20},
	})
	if regress.PairedSignRate == nil || *regress.PairedSignRate != 0.0 {
		t.Fatalf("latency regression PairedSignRate = %s, want 0.0000 (verdict=%s reasons=%v)", fmtFloatPtr(regress.PairedSignRate), regress.Verdict, regress.Reasons)
	}
	if regress.Verdict != VerdictFailed {
		t.Fatalf("latency regression Verdict = %s (reasons=%v), want %s", regress.Verdict, regress.Reasons, VerdictFailed)
	}

	mixed := EvaluateABBA(ABBASeries{
		Base1:          []float64{100, 101, 102, 103},
		Cand:           []float64{80, 81, 82, 83},
		Base2:          []float64{100.5, 101.5, 102.5, 103.5},
		HigherIsBetter: false,
		PairedDeltas:   []float64{-0.10, 0.10, -0.002, 0.002},
	})
	if mixed.PairedSignRate == nil || *mixed.PairedSignRate != 0.5 {
		t.Fatalf("latency mixed PairedSignRate = %s, want 0.5000 (verdict=%s reasons=%v)", fmtFloatPtr(mixed.PairedSignRate), mixed.Verdict, mixed.Reasons)
	}
	if mixed.Verdict != VerdictLeaning || !slices.Equal(mixed.Reasons, []string{"sign_near_half"}) {
		t.Fatalf("latency mixed Verdict = %s reasons=%v, want leaning/[sign_near_half]", mixed.Verdict, mixed.Reasons)
	}
}

func TestRunCLITuneRejectsThermalDriftLeaningABBA(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)
	gpuFacts := LlamaModelFacts{
		ModelPath:      "/models/llama3-8b.gguf",
		ModelName:      "Llama-3-8B",
		Arch:           "llama",
		ModelSizeBytes: 5 * GiB,
		Backend:        "cuda",
		System:         "Linux",
		NumCPU:         12,
		TotalRAMBytes:  64 * GiB,
	}

	for _, mode := range []string{"quick", "thorough"} {
		t.Run(mode, func(t *testing.T) {
			var calls []string
			res, err := RunCLITune(context.Background(), CLITuneRequest{
				Family:        "llama-cpp",
				ModelPath:     gpuFacts.ModelPath,
				FactsOverride: &gpuFacts,
				Options:       AutoTuneOptions{Mode: mode, Goal: "speed", AllowLossy: false},
				ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
					calls = append(calls, armName)
					switch armName {
					case "baseline":
						return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{99.5, 100.0, 100.5}, PeakMemoryMiB: 8000}, nil
					case "flash_attn_on":
						return CLITuneProbeResult{DecodeTokS: 109.0, DecodeSamples: []float64{108.5, 109.0, 109.5}, PeakMemoryMiB: 8000}, nil
					case "abba_base_1":
						return CLITuneProbeResult{DecodeTokS: 101.0, DecodeSamples: []float64{100.0, 101.0, 102.0}, PeakMemoryMiB: 8000}, nil
					case "abba_base_2":
						return CLITuneProbeResult{DecodeTokS: 111.0, DecodeSamples: []float64{110.0, 111.0, 112.0}, PeakMemoryMiB: 8000}, nil
					case "abba_cand_1", "abba_cand_2":
						return CLITuneProbeResult{DecodeTokS: 109.0, DecodeSamples: []float64{108.0, 109.0, 110.0}, PeakMemoryMiB: 8000}, nil
					default:
						return CLITuneProbeResult{DecodeTokS: 100.1, DecodeSamples: []float64{100.0, 100.1, 100.2}, PeakMemoryMiB: 8000}, nil
					}
				},
			}, nil)
			if err != nil {
				t.Fatalf("RunCLITune(%s): %v", mode, err)
			}
			if len(calls) < 4 || !slices.Equal(calls[len(calls)-4:], []string{"abba_base_1", "abba_cand_1", "abba_cand_2", "abba_base_2"}) {
				t.Fatalf("RunCLITune(%s) did not preserve ABBA sandwich tail, calls=%v", mode, calls)
			}
			abba, ok := res.RawResult["abba"].(ABBAResult)
			if !ok {
				t.Fatalf("expected ABBAResult in RawResult, got %#v", res.RawResult["abba"])
			}
			if abba.Verdict != VerdictLeaning || abba.Stable || !slices.Contains(abba.Reasons, "baseline_drift") {
				t.Fatalf("setup drift scenario expected VerdictLeaning/baseline_drift, got %+v", abba)
			}
			if res.Outcome != VerdictLeaning || res.ErrorCode != "abba_baseline_drift" || !res.Overlay.IsEmpty() || res.Overlay.GainPct != nil {
				t.Fatalf(
					"RunCLITune(%s) must downgrade to leaning with empty overlay on baseline drift: outcome=%q errCode=%q overlay=%+v abba=%+v",
					mode, res.Outcome, res.ErrorCode, res.Overlay, abba,
				)
			}
		})
	}
}

func TestRunCLITuneRoomGoalDriftAndStability(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)
	gpuFacts := LlamaModelFacts{
		ModelPath:      "/models/llama3-8b.gguf",
		ModelName:      "Llama-3-8B",
		Arch:           "llama",
		ModelSizeBytes: 5 * GiB,
		Backend:        "cuda",
		System:         "Linux",
		NumCPU:         12,
		TotalRAMBytes:  64 * GiB,
	}

	drifting, err := RunCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     gpuFacts.ModelPath,
		FactsOverride: &gpuFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, armArgs map[string]any, _ int) (CLITuneProbeResult, error) {
			switch armName {
			case "baseline":
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{99.5, 100.0, 100.5}, PeakMemoryMiB: 10000}, nil
			case "kv_q8_0":
				return CLITuneProbeResult{DecodeTokS: 98.0, DecodeSamples: []float64{97.5, 98.0, 98.5}, PeakMemoryMiB: 7500}, nil
			case "abba_base_1":
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{99.5, 100.0, 100.5}, PeakMemoryMiB: 10000}, nil
			case "abba_base_2":
				return CLITuneProbeResult{DecodeTokS: 112.0, DecodeSamples: []float64{111.5, 112.0, 112.5}, PeakMemoryMiB: 10000}, nil
			case "abba_cand_1", "abba_cand_2":
				if armArgs["-ctk"] == "q8_0" {
					return CLITuneProbeResult{DecodeTokS: 105.0, DecodeSamples: []float64{104.5, 105.0, 105.5}, PeakMemoryMiB: 7500}, nil
				}
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{100.0, 100.0, 100.0}, PeakMemoryMiB: 10000}, nil
			default:
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{100.0, 100.0, 100.0}, PeakMemoryMiB: 10000}, nil
			}
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune(room drifting): %v", err)
	}
	driftABBA, ok := drifting.RawResult["abba"].(ABBAResult)
	if !ok || driftABBA.Stable {
		t.Fatalf("expected unstable ABBA for drifting room baseline, got %+v", drifting.RawResult["abba"])
	}
	if drifting.Outcome != VerdictLeaning || drifting.ErrorCode != "abba_baseline_drift" || !drifting.Overlay.IsEmpty() || drifting.Overlay.GainPct != nil {
		t.Fatalf("room goal must downgrade to leaning with empty overlay on drifting baseline: outcome=%q errCode=%q overlay=%+v abba=%+v", drifting.Outcome, drifting.ErrorCode, drifting.Overlay, driftABBA)
	}

	stable, err := RunCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     gpuFacts.ModelPath,
		FactsOverride: &gpuFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, armArgs map[string]any, _ int) (CLITuneProbeResult, error) {
			switch armName {
			case "baseline", "abba_base_1", "abba_base_2":
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{99.5, 100.0, 100.5}, PeakMemoryMiB: 10000}, nil
			case "kv_q8_0", "abba_cand_1", "abba_cand_2":
				if armArgs["-ctk"] == "q8_0" {
					return CLITuneProbeResult{DecodeTokS: 98.0, DecodeSamples: []float64{97.5, 98.0, 98.5}, PeakMemoryMiB: 7500}, nil
				}
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{100.0, 100.0, 100.0}, PeakMemoryMiB: 10000}, nil
			default:
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{100.0, 100.0, 100.0}, PeakMemoryMiB: 10000}, nil
			}
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune(room stable): %v", err)
	}
	if stable.Outcome != "tuned" || stable.Overlay.Args["-ctk"] != "q8_0" {
		t.Fatalf("stable room memory saver should be confirmed as tuned, got %+v", stable)
	}
}

func TestRunCLITuneQuickModeABBASandwichAndBudgetGuard(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)
	facts := LlamaModelFacts{
		ModelPath:      "/models/llama3-8b.gguf",
		ModelName:      "Llama-3-8B",
		Arch:           "llama",
		ModelSizeBytes: 5 * GiB,
		Backend:        "cuda",
		System:         "Linux",
		NumCPU:         12,
		TotalRAMBytes:  64 * GiB,
	}

	var stableCalls []string
	stableRes, err := RunCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed"},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, armArgs map[string]any, _ int) (CLITuneProbeResult, error) {
			stableCalls = append(stableCalls, armName)
			if armArgs["-fa"] == "on" {
				return CLITuneProbeResult{DecodeTokS: 112.0, DecodeSamples: []float64{111.5, 112.5}, PeakMemoryMiB: 8000}, nil
			}
			return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{99.5, 100.5}, PeakMemoryMiB: 8000}, nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune(quick stable): %v", err)
	}
	if stableRes.Outcome != "tuned" || stableRes.Overlay.Args["-fa"] != "on" {
		t.Fatalf("quick stable win should confirm tuned, got %+v", stableRes)
	}
	if len(stableCalls) < 4 || !slices.Equal(stableCalls[len(stableCalls)-4:], []string{"abba_base_1", "abba_cand_1", "abba_cand_2", "abba_base_2"}) {
		t.Fatalf("quick stable win missing ABBA sandwich tail: calls=%v", stableCalls)
	}

	budget := 2 * time.Millisecond
	abbaCalled := false
	budgetRes, err := RunCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", Minutes: float64(budget) / float64(time.Minute)},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
			switch armName {
			case "baseline":
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{100.0, 100.0}}, nil
			case "flash_attn_on":
				time.Sleep(budget + 8*time.Millisecond)
				return CLITuneProbeResult{DecodeTokS: 120.0, DecodeSamples: []float64{120.0, 120.0}}, nil
			case "abba_base_1", "abba_cand_1", "abba_cand_2", "abba_base_2":
				abbaCalled = true
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{100.0, 100.0}}, nil
			default:
				return CLITuneProbeResult{DecodeTokS: 100.0, DecodeSamples: []float64{100.0, 100.0}}, nil
			}
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune(quick budget): %v", err)
	}
	if abbaCalled || budgetRes.Outcome == "tuned" || budgetRes.ErrorCode != "budget_exhausted_before_confirmation" || len(budgetRes.Overlay.Args) != 0 {
		t.Fatalf("quick mode budget exhaustion must not confirm tuned without ABBA: abbaCalled=%v res=%+v", abbaCalled, budgetRes)
	}
}
