package tuning

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
)

type stubExternalTuneStrategy struct {
	sourceID   string
	engines    []string
	arms       []ExternalTuneArm
	planErr    error
	sanitizeFn func(AutoTuneOverlay) (AutoTuneOverlay, error)
}

func (s *stubExternalTuneStrategy) SourceID() string  { return s.sourceID }
func (s *stubExternalTuneStrategy) Engines() []string { return slices.Clone(s.engines) }

func (s *stubExternalTuneStrategy) Plan(_ context.Context, req CLITuneRequest) (AutoTunePlan, []ExternalTuneArm, error) {
	if s.planErr != nil {
		return AutoTunePlan{}, nil, s.planErr
	}
	est := 1.5
	return AutoTunePlan{
		Supported:        true,
		Model:            req.ServedModel,
		Mode:             normalizeCLITuneMode(req.Options.Mode),
		Goal:             normalizeCLITuneGoal(req.Options.Goal),
		Use:              normalizeCLITuneUse(req.Options.Use),
		EstimatedMinutes: &est,
		RawPlan:          map[string]any{"engine_source": s.sourceID},
	}, s.arms, nil
}

func (s *stubExternalTuneStrategy) SanitizeOverlay(ov AutoTuneOverlay) (AutoTuneOverlay, error) {
	if s.sanitizeFn != nil {
		return s.sanitizeFn(ov)
	}
	if _, forbidden := ov.Args["--api-key"]; forbidden {
		return AutoTuneOverlay{}, errors.New("forbidden flag --api-key")
	}
	out := ov
	out.Source = s.sourceID
	out.Args = maps.Clone(ov.Args)
	return out, nil
}

type stubAdaptiveTuneStrategy struct {
	stubExternalTuneStrategy
	mu       sync.Mutex
	history  [][]ExternalTuneObservation
	sequence []*ExternalTuneArm
}

func (s *stubAdaptiveTuneStrategy) SuggestNextArm(_ context.Context, _ CLITuneRequest, history []ExternalTuneObservation) (*ExternalTuneArm, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := len(s.history)
	s.history = append(s.history, cloneExternalObservations(history))
	if idx >= len(s.sequence) {
		return nil, false, nil
	}
	return s.sequence[idx], true, nil
}

func TestSetExternalTuneStrategiesValidationAndBuiltinProtection(t *testing.T) {
	t.Cleanup(func() { SetExternalTuneStrategies(nil) })

	errs := SetExternalTuneStrategies([]ExternalTuneStrategy{
		nil,
		&stubExternalTuneStrategy{sourceID: "   ", engines: []string{"acme-rt"}},
		&stubExternalTuneStrategy{sourceID: "no_engines", engines: nil},
		&stubExternalTuneStrategy{
			sourceID: "mixed_ext",
			engines:  []string{"llama-cpp", "llama.cpp", "mlx", "vllm-metal", "splash", "bad/id", "ext:colon", "-dash", "omlx"},
		},
		&stubExternalTuneStrategy{
			sourceID: "acme_auto",
			engines:  []string{"acme-runtime"},
		},
		&stubExternalTuneStrategy{
			sourceID: "acme_dup",
			engines:  []string{"acme-runtime"},
		},
	})

	if len(errs) != 12 {
		t.Fatalf("expected 12 errors, got %d: %v", len(errs), errs)
	}

	wantFamilies := []string{"acme-runtime", "omlx"}
	if got := ExternalTuneStrategyFamilies(); !slices.Equal(got, wantFamilies) {
		t.Fatalf("ExternalTuneStrategyFamilies() = %v, want %v", got, wantFamilies)
	}

	_, strat, ok := lookupCLITuneStrategy("llama-cpp")
	if !ok || strat.SourceID() != llamaAutoTuneSourceID {
		t.Fatalf("built-in llama-cpp strategy corrupted: ok=%v source=%q", ok, strat.SourceID())
	}

	_, acmeStrat, ok := lookupCLITuneStrategy("acme-runtime")
	if !ok || acmeStrat.SourceID() != "acme_auto" {
		t.Fatalf("acme-runtime strategy = ok:%v source:%q, want acme_auto", ok, acmeStrat.SourceID())
	}

	if clearErrs := SetExternalTuneStrategies(nil); len(clearErrs) != 0 {
		t.Fatalf("SetExternalTuneStrategies(nil) returned errors: %v", clearErrs)
	}
	if got := ExternalTuneStrategyFamilies(); len(got) != 0 {
		t.Fatalf("expected empty families after clear, got %v", got)
	}
	if _, err := PlanCLITune(context.Background(), CLITuneRequest{Family: "acme-runtime"}); err == nil {
		t.Fatal("expected PlanCLITune(acme-runtime) to fail after clearing external strategies")
	}
	if _, err := SanitizeCLITuneOverlay("acme-runtime", AutoTuneOverlay{}); err == nil {
		t.Fatal("expected SanitizeCLITuneOverlay(acme-runtime) to fail after clearing external strategies")
	}
}

func TestExternalTuneStrategyPlanSanitizeAndRun(t *testing.T) {
	t.Cleanup(func() { SetExternalTuneStrategies(nil) })

	ext := &stubExternalTuneStrategy{
		sourceID: "acme_tuner_v1",
		engines:  []string{"acme-engine"},
		arms: []ExternalTuneArm{
			{
				Plan: AutoTunePlanArm{
					Name:        "batch_512",
					Description: "Set batch size to 512",
					Knob:        "--batch",
					Value:       512,
					AnswerClass: "exact",
				},
				Args: map[string]any{"--batch": 512},
			},
			{
				Plan: AutoTunePlanArm{
					Name:        "kv_fp8",
					Description: "FP8 KV cache",
					Knob:        "--kv-dtype",
					Value:       "fp8",
					AnswerClass: "quality",
				},
				Args: map[string]any{"--kv-dtype": "fp8"},
			},
		},
	}

	if errs := SetExternalTuneStrategies([]ExternalTuneStrategy{ext}); len(errs) != 0 {
		t.Fatalf("SetExternalTuneStrategies: %v", errs)
	}

	plan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:      "acme-engine",
		ServedModel: "demo-7b",
		Options:     AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
	})
	if err != nil {
		t.Fatalf("PlanCLITune(acme-engine): %v", err)
	}
	if !plan.Supported || plan.Model != "demo-7b" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if got := cliArmNames(plan.Try); !slices.Equal(got, []string{"batch_512", "kv_fp8"}) {
		t.Fatalf("plan.Try names = %v, want [batch_512 kv_fp8]", got)
	}

	clean, err := SanitizeCLITuneOverlay("acme-engine", AutoTuneOverlay{
		Source: "acme_tuner_v1",
		Args:   map[string]any{"--batch": 512},
	})
	if err != nil {
		t.Fatalf("SanitizeCLITuneOverlay(acme-engine): %v", err)
	}
	if clean.Source != "acme_tuner_v1" || clean.Args["--batch"] != 512 {
		t.Fatalf("unexpected sanitized overlay: %+v", clean)
	}
	if _, err := SanitizeCLITuneOverlay("acme-engine", AutoTuneOverlay{
		Args: map[string]any{"--api-key": "secret"},
	}); err == nil {
		t.Fatal("expected forbidden flag error from external SanitizeOverlay")
	}

	var extCalls []string
	res, err := RunCLITune(context.Background(), CLITuneRequest{
		Family:      "acme-engine",
		ServedModel: "demo-7b",
		Options:     AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, armArgs map[string]any, _ int) (CLITuneProbeResult, error) {
			extCalls = append(extCalls, armName)
			switch armName {
			case "baseline", "abba_base_1", "abba_base_2":
				return CLITuneProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 4096}, nil
			case "batch_512":
				return CLITuneProbeResult{DecodeTokS: 56.0, PeakMemoryMiB: 4096}, nil
			case "kv_fp8":
				return CLITuneProbeResult{DecodeTokS: 62.0, PeakMemoryMiB: 3200}, nil
			case "abba_cand_1", "abba_cand_2":
				if armArgs["--kv-dtype"] == "fp8" {
					return CLITuneProbeResult{DecodeTokS: 62.0, PeakMemoryMiB: 3200}, nil
				}
				return CLITuneProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 4096}, nil
			default:
				return CLITuneProbeResult{}, fmt.Errorf("unexpected arm %q", armName)
			}
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune(acme-engine): %v", err)
	}
	if len(extCalls) < 4 || !slices.Equal(extCalls[len(extCalls)-4:], []string{"abba_base_1", "abba_cand_1", "abba_cand_2", "abba_base_2"}) {
		t.Fatalf("external quick tune missing ABBA tail: calls=%v", extCalls)
	}
	if res.Outcome != "tuned" || res.Overlay.Source != "acme_tuner_v1" {
		t.Fatalf("unexpected RunCLITune result: %+v", res)
	}
	if res.Overlay.Args["--kv-dtype"] != "fp8" {
		t.Fatalf("expected winning arg --kv-dtype=fp8, got %v", res.Overlay.Args)
	}
}

func TestAdaptiveExternalTuneStrategyRunCLITune(t *testing.T) {
	t.Cleanup(func() { SetExternalTuneStrategies(nil) })

	adaptive := &stubAdaptiveTuneStrategy{
		stubExternalTuneStrategy: stubExternalTuneStrategy{
			sourceID: "bayes_tuner",
			engines:  []string{"bayes-engine"},
		},
		sequence: []*ExternalTuneArm{
			{
				Plan: AutoTunePlanArm{Name: "iter_1", AnswerClass: "exact"},
				Args: map[string]any{"--threads": 4},
			},
			{
				Plan: AutoTunePlanArm{Name: "iter_2", AnswerClass: "exact"},
				Args: map[string]any{"--threads": 8},
			},
		},
	}

	if errs := SetExternalTuneStrategies([]ExternalTuneStrategy{adaptive}); len(errs) != 0 {
		t.Fatalf("SetExternalTuneStrategies: %v", errs)
	}

	var adaptiveCalls []string
	res, err := RunCLITune(context.Background(), CLITuneRequest{
		Family:      "bayes-engine",
		ServedModel: "demo-7b",
		Options:     AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, armArgs map[string]any, _ int) (CLITuneProbeResult, error) {
			adaptiveCalls = append(adaptiveCalls, armName)
			switch armName {
			case "baseline", "abba_base_1", "abba_base_2":
				return CLITuneProbeResult{DecodeTokS: 40.0, PeakMemoryMiB: 2048}, nil
			case "iter_1":
				return CLITuneProbeResult{}, errors.New("probe boom")
			case "iter_2":
				return CLITuneProbeResult{DecodeTokS: 52.0, PeakMemoryMiB: 2048}, nil
			case "abba_cand_1", "abba_cand_2":
				if armArgs["--threads"] == 8 {
					return CLITuneProbeResult{DecodeTokS: 52.0, PeakMemoryMiB: 2048}, nil
				}
				return CLITuneProbeResult{DecodeTokS: 40.0, PeakMemoryMiB: 2048}, nil
			default:
				return CLITuneProbeResult{}, fmt.Errorf("unexpected arm %q", armName)
			}
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune(bayes-engine): %v", err)
	}
	if len(adaptiveCalls) < 4 || !slices.Equal(adaptiveCalls[len(adaptiveCalls)-4:], []string{"abba_base_1", "abba_cand_1", "abba_cand_2", "abba_base_2"}) {
		t.Fatalf("adaptive quick tune missing ABBA tail: calls=%v", adaptiveCalls)
	}
	if res.Outcome != "tuned" || res.Overlay.Source != "bayes_tuner" {
		t.Fatalf("unexpected adaptive result: %+v", res)
	}
	if res.Overlay.Args["--threads"] != 8 {
		t.Fatalf("expected winning arg --threads=8, got %v", res.Overlay.Args)
	}

	if len(adaptive.history) != 3 {
		t.Fatalf("SuggestNextArm calls = %d, want 3", len(adaptive.history))
	}
	if len(adaptive.history[0]) != 1 || adaptive.history[0][0].ArmName != "baseline" || adaptive.history[0][0].PeakMemBytes != 2048*1024*1024 {
		t.Fatalf("unexpected initial observation history: %+v", adaptive.history[0])
	}
	if len(adaptive.history[1]) != 2 || !strings.Contains(adaptive.history[1][1].Error, "probe boom") {
		t.Fatalf("expected failed arm error in second observation history: %+v", adaptive.history[1])
	}
	if len(adaptive.history[2]) != 3 || adaptive.history[2][2].ThroughputTPS != 52.0 {
		t.Fatalf("expected iter_2 throughput in third observation history: %+v", adaptive.history[2])
	}
}

func TestExternalTuneAdapterDefaultProbeValidation(t *testing.T) {
	adapter := &externalTuneAdapter{
		family:   "acme-engine",
		sourceID: "acme_auto",
		strategy: &stubExternalTuneStrategy{sourceID: "acme_auto", engines: []string{"acme-engine"}},
	}

	if _, err := adapter.DefaultProbe(context.Background(), CLITuneRequest{Family: "acme-engine"}, "baseline", nil, 1); err == nil || !strings.Contains(err.Error(), "executable_not_found") {
		t.Fatalf("expected executable_not_found error, got %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := adapter.DefaultProbe(ctx, CLITuneRequest{Family: "acme-engine"}, "baseline", nil, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestExternalTuneStrategiesConcurrentRace(t *testing.T) {
	t.Cleanup(func() { SetExternalTuneStrategies(nil) })

	const workers = 8
	const iters = 60

	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				if i%3 == 0 {
					SetExternalTuneStrategies([]ExternalTuneStrategy{
						&stubExternalTuneStrategy{
							sourceID: fmt.Sprintf("ext_src_%d", id%3),
							engines:  []string{fmt.Sprintf("ext-engine-%d", id%3)},
							arms: []ExternalTuneArm{
								{Plan: AutoTunePlanArm{Name: "arm1"}, Args: map[string]any{"--k": i}},
							},
						},
					})
				} else if i%7 == 0 {
					SetExternalTuneStrategies(nil)
				}
				_ = ExternalTuneStrategyFamilies()
				_, _ = PlanCLITune(context.Background(), CLITuneRequest{
					Family:      "ext-engine-0",
					ServedModel: "m",
				})
				_, _ = SanitizeCLITuneOverlay("ext-engine-0", AutoTuneOverlay{
					Args: map[string]any{"--k": 1},
				})
			}
		}(w)
	}
	wg.Wait()
}
