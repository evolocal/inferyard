package tuning

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/supervisor/proctree"
)

const (
	cliDefaultContextSize = 8192
	cliDefaultBootTimeout = 180 * time.Second
	cliReadyPollInterval  = 250 * time.Millisecond
	cliQuickMaxArms       = 5
	cliSpeedMinGainPct    = 1.5
	cliRoomMinSavedPct    = 3.0
	cliRoomMinSpeedRatio  = 0.95
	cliMemoryHeadroomGiB  = int64(12) * 1024 * 1024 * 1024
	cliMaxConfigJSONBytes = 4 * 1024 * 1024
)

// CLITuneProbeResult holds throughput and peak memory readings from one probe invocation.
type CLITuneProbeResult = SplashProbeResult

// CLITuneProbeFunc measures a CLI-flag inference server with the given candidate flag overrides.
type CLITuneProbeFunc func(ctx context.Context, req CLITuneRequest, armName string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error)

// CLITuneRequest configures planning and execution of CLI-flag auto-tuning across engines.
type CLITuneRequest struct {
	Family        string
	Executable    string
	WorkingDir    string
	ModelPath     string
	ServedModel   string
	ContextSize   int
	Backend       string // e.g. "metal", "cuda", "cpu" (optional; auto-inferred if empty)
	System        string // e.g. "Darwin", "Linux", "Windows" (optional; defaults to host)
	StateDir      string // optional state dir for formal mlx_server.py materialization
	BaseExtraArgs []string
	Options       AutoTuneOptions
	FactsOverride any // optional engine-specific facts struct pointer for tests
	ProbeFn       CLITuneProbeFunc
}

type cliPlannedArm struct {
	Arm  AutoTunePlanArm
	Args map[string]any
}

type cliArmCandidate struct {
	planned  cliPlannedArm
	priority int
}

type cliTuneStrategy interface {
	SourceID() string
	Plan(ctx context.Context, req CLITuneRequest) (AutoTunePlan, []cliPlannedArm, error)
	SanitizeOverlay(ov AutoTuneOverlay) (AutoTuneOverlay, error)
	DefaultProbe(ctx context.Context, req CLITuneRequest, armName string, armArgs map[string]any, pairs int) (CLITuneProbeResult, error)
}

var (
	reGGUFSplitPart = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})\.gguf$`)
	reTokenSplit    = regexp.MustCompile(`[^a-z0-9]+`)

	cliTuneStrategies = map[string]cliTuneStrategy{}

	cliAnswerClassRank = map[string]int{
		"":              0,
		"exact":         1,
		"placement":     2,
		"nonrepeatable": 3,
		"quality":       4,
	}

	hostTotalRAMOnce sync.Once
	cachedTotalRAM   int64

	// Test-injectable host hardware probes.
	detectHostTotalRAM   = defaultDetectHostTotalRAM
	detectHostNumCPU     = runtime.NumCPU
	detectHostNvidiaVRAM = defaultDetectHostNvidiaVRAM
)

func registerCLITuneStrategy(family string, strat cliTuneStrategy) {
	fam := engine.CanonicalID(family)
	if fam == "" || strat == nil {
		return
	}
	cliTuneStrategies[fam] = strat
}

func lookupCLITuneStrategy(family string) (string, cliTuneStrategy, bool) {
	fam := engine.CanonicalID(family)
	if strat, ok := cliTuneStrategies[fam]; ok {
		return fam, strat, true
	}
	if strat, ok := lookupExternalTuneStrategy(fam); ok {
		return fam, strat, true
	}
	return fam, nil, false
}

// PlanCLITune builds a model-aware and goal-aware CLI auto-tune plan without booting the engine.
func PlanCLITune(ctx context.Context, req CLITuneRequest) (AutoTunePlan, error) {
	if ctx != nil && ctx.Err() != nil {
		return AutoTunePlan{}, ctx.Err()
	}
	fam, strat, ok := lookupCLITuneStrategy(req.Family)
	if !ok {
		return AutoTunePlan{}, fmt.Errorf("cli auto-tune unsupported for engine %q", req.Family)
	}
	if _, err := validateCLITuneGoal(engine.DisplayName(fam), req.Options.Goal); err != nil {
		return AutoTunePlan{}, err
	}
	req.Family = fam
	plan, _, err := strat.Plan(ctx, req)
	return plan, err
}

// SanitizeCLITuneOverlay validates a CLI auto-tune overlay using the engine's registered strategy.
func SanitizeCLITuneOverlay(family string, in AutoTuneOverlay) (AutoTuneOverlay, error) {
	_, strat, ok := lookupCLITuneStrategy(family)
	if !ok {
		return AutoTuneOverlay{}, fmt.Errorf("cli auto-tune unsupported for engine %q", family)
	}
	return strat.SanitizeOverlay(in)
}

type cliEvaluatedArm struct {
	name          string
	args          map[string]any
	answerClass   string
	res           CLITuneProbeResult
	scoreGainPct  float64
	memSavedPct   float64
	isRoomSaver   bool
	improvedSpeed bool
}

// RunCLITune executes CLI auto-tuning against the resolved engine strategy (or req.ProbeFn in tests),
// streaming AutoTuneProgress updates and returning a sanitized AutoTuneResult.
func RunCLITune(ctx context.Context, req CLITuneRequest, onProgress func(AutoTuneProgress)) (AutoTuneResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
	}

	fam, strat, ok := lookupCLITuneStrategy(req.Family)
	if !ok {
		err := fmt.Errorf("cli auto-tune unsupported for engine %q", req.Family)
		return AutoTuneResult{Outcome: "failed", ErrorCode: "unsupported_engine", Message: err.Error()}, err
	}
	req.Family = fam
	displayName := cmp.Or(engine.DisplayName(fam), fam)
	famSlug := strings.ReplaceAll(fam, "-", "_")

	goal, err := validateCLITuneGoal(displayName, req.Options.Goal)
	if err != nil {
		return AutoTuneResult{Outcome: "failed", Message: err.Error()}, err
	}

	plan, plannedArms, err := strat.Plan(ctx, req)
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
		}
		return AutoTuneResult{Outcome: "failed", Message: err.Error()}, err
	}
	if !plan.Supported {
		return AutoTuneResult{
			Outcome:   "unsupported",
			Supported: false,
			ErrorCode: plan.ErrorCode,
			Message:   plan.UnsupportedReason,
		}, nil
	}

	mode := normalizeCLITuneMode(req.Options.Mode)
	use := normalizeCLITuneUse(req.Options.Use)
	roomGoal := goal == "room"
	pairsPerProbe := pickCLITunePairs(mode)

	probe := req.ProbeFn
	if probe == nil {
		probe = strat.DefaultProbe
	}

	startTime := time.Now()
	var budgetDeadline time.Time
	if isFinite(req.Options.Minutes) && req.Options.Minutes > 0 {
		budgetDeadline = startTime.Add(time.Duration(req.Options.Minutes * float64(time.Minute)))
	}

	adaptive, isAdaptive := asAdaptiveTuneStrategy(strat)
	totalSteps := 1 + len(plannedArms)
	if mode == "thorough" && (len(plannedArms) > 0 || isAdaptive) {
		totalSteps++ // ABBA confirmation
	}
	completedSteps := 0
	var baseTokSVal *float64
	var bestTokSVal *float64
	var bestGainVal *float64

	emit := func(phase, currentArm, msg string) {
		if onProgress == nil {
			return
		}
		elapsed := time.Since(startTime).Seconds()
		eta := 0.0
		if completedSteps > 0 && totalSteps > completedSteps {
			eta = (elapsed / float64(completedSteps)) * float64(totalSteps-completedSteps)
		}
		prog := AutoTuneProgress{
			Phase:          phase,
			Step:           completedSteps,
			TotalSteps:     totalSteps,
			ElapsedSeconds: elapsed,
			ETASeconds:     eta,
			CurrentArm:     currentArm,
			Message:        msg,
		}
		if baseTokSVal != nil {
			v := *baseTokSVal
			prog.BaseTokS = &v
		}
		if bestTokSVal != nil {
			v := *bestTokSVal
			prog.BestTokS = &v
		}
		if bestGainVal != nil {
			v := *bestGainVal
			prog.BestGainPct = &v
		}
		onProgress(prog)
	}

	// Step 1: Baseline measurement.
	emit("baseline", "baseline", "measuring baseline performance")
	baseRes, baseErr := probe(ctx, req, "baseline", nil, pairsPerProbe)
	if ctx.Err() != nil {
		return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
	}
	if baseErr != nil {
		msg := redaction.RedactSensitiveText(baseErr.Error())
		return AutoTuneResult{Outcome: "failed", Supported: true, ErrorCode: "baseline_failed", Message: msg}, baseErr
	}
	baseRes = normalizeCLIProbeResult(baseRes, pairsPerProbe)
	if !isFinite(baseRes.DecodeTokS) || baseRes.DecodeTokS <= 0 {
		err := fmt.Errorf("%s baseline probe returned non-positive decode throughput", displayName)
		return AutoTuneResult{Outcome: "failed", Supported: true, ErrorCode: "baseline_invalid", Message: err.Error()}, err
	}
	completedSteps = 1
	bTok := baseRes.DecodeTokS
	baseTokSVal = &bTok
	bestTok := baseRes.DecodeTokS
	bestTokSVal = &bestTok
	zeroGain := 0.0
	bestGainVal = &zeroGain
	emit("baseline", "baseline", fmt.Sprintf("baseline %.2f tok/s", baseRes.DecodeTokS))

	// Step 2: Evaluate each candidate arm (plus optional adaptive iterations).
	var evaluated []cliEvaluatedArm
	armErrors := map[string]string{}
	armsAttempted := 0
	armsFailed := 0
	budgetExhausted := false
	var observations []ExternalTuneObservation
	if isAdaptive {
		observations = append(observations, buildExternalObservation("baseline", nil, "exact", baseRes, ""))
	}

	evalArm := func(planned cliPlannedArm) (cancelled bool) {
		armsAttempted++
		armName := planned.Arm.Name
		emit("evaluating", armName, "testing "+armName)
		armFlags := plannedArmFlags(planned)
		candRes, candErr := probe(ctx, req, armName, armFlags, pairsPerProbe)
		if ctx.Err() != nil || errors.Is(candErr, context.Canceled) {
			return true
		}
		completedSteps++
		if candErr != nil {
			armsFailed++
			errMsg := redaction.RedactSensitiveText(candErr.Error())
			armErrors[armName] = errMsg
			if isAdaptive {
				observations = append(observations, buildExternalObservation(armName, armFlags, planned.Arm.AnswerClass, CLITuneProbeResult{}, errMsg))
			}
			emit("evaluating", armName, "arm skipped (probe failed)")
			return false
		}
		candRes = normalizeCLIProbeResult(candRes, pairsPerProbe)
		if !isFinite(candRes.DecodeTokS) || candRes.DecodeTokS <= 0 {
			armsFailed++
			armErrors[armName] = "non-positive decode throughput"
			if isAdaptive {
				observations = append(observations, buildExternalObservation(armName, armFlags, planned.Arm.AnswerClass, candRes, "non-positive decode throughput"))
			}
			emit("evaluating", armName, "arm skipped (invalid throughput)")
			return false
		}
		ev := evaluateCLIArm(armName, armFlags, planned.Arm.AnswerClass, baseRes, candRes, use, roomGoal)
		evaluated = append(evaluated, ev)
		if isAdaptive {
			observations = append(observations, buildExternalObservation(armName, armFlags, planned.Arm.AnswerClass, candRes, ""))
		}
		if ev.scoreGainPct > *bestGainVal {
			g := ev.scoreGainPct
			bestGainVal = &g
		}
		if candRes.DecodeTokS > *bestTokSVal {
			t := candRes.DecodeTokS
			bestTokSVal = &t
		}
		emit("evaluating", armName, fmt.Sprintf("%s: %.2f tok/s (%+.1f%%)", armName, candRes.DecodeTokS, ev.scoreGainPct))
		return false
	}

	for _, planned := range plannedArms {
		if ctx.Err() != nil {
			return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
		}
		if !budgetDeadline.IsZero() && time.Now().After(budgetDeadline) {
			budgetExhausted = true
			break
		}
		if evalArm(planned) {
			return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
		}
	}

	if isAdaptive && !budgetExhausted {
		for iter := range maxAdaptiveTuneArms {
			if ctx.Err() != nil {
				return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
			}
			if !budgetDeadline.IsZero() && time.Now().After(budgetDeadline) {
				budgetExhausted = true
				break
			}
			nextArm, more, suggestErr := adaptive.SuggestNextArm(ctx, req, cloneExternalObservations(observations))
			if ctx.Err() != nil || errors.Is(suggestErr, context.Canceled) {
				return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
			}
			if suggestErr != nil {
				msg := redaction.RedactSensitiveText(suggestErr.Error())
				armErrors["adaptive_suggest"] = msg
				if len(evaluated) == 0 {
					emit("done", "", msg)
					return AutoTuneResult{
						Outcome:   "failed",
						Supported: true,
						ErrorCode: famSlug + "_tune_suggest_failed",
						Message:   msg,
						RawResult: map[string]any{
							"mode":       mode,
							"goal":       goal,
							"use":        use,
							"arm_errors": armErrors,
						},
					}, suggestErr
				}
				break
			}
			if !more || nextArm == nil {
				break
			}
			totalSteps++
			if evalArm(externalArmToPlanned(*nextArm, iter+1)) {
				return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
			}
		}
	}

	if armsAttempted > 0 && len(evaluated) == 0 && armsFailed > 0 {
		allErr := fmt.Errorf("all %d candidate %s tune arms failed", armsFailed, displayName)
		rawSummary := map[string]any{
			"mode":             mode,
			"goal":             goal,
			"use":              use,
			"arms_attempted":   armsAttempted,
			"arms_evaluated":   0,
			"arms_failed":      armsFailed,
			"budget_exhausted": budgetExhausted,
			"arm_errors":       armErrors,
		}
		if baseRes.PeakMemoryMiB > 0 {
			rawSummary["base_peak_memory_mib"] = baseRes.PeakMemoryMiB
		}
		emit("done", "", allErr.Error())
		return AutoTuneResult{
			Outcome:   "failed",
			Supported: true,
			ErrorCode: famSlug + "_tune_all_arms_failed",
			Message:   allErr.Error(),
			RawResult: rawSummary,
		}, allErr
	}

	winner, hasWinner := selectBestCLIArm(evaluated, roomGoal)

	// Thorough mode: test combination of >=2 non-conflicting winning arms if novel.
	var comboTested bool
	if mode == "thorough" && hasWinner && !budgetExhausted && (budgetDeadline.IsZero() || time.Now().Before(budgetDeadline)) {
		comboArgs, comboClass, comboCount := buildCLICombination(evaluated, roomGoal)
		if comboCount >= 2 && !cliArgsAlreadyEvaluated(comboArgs, evaluated) {
			comboTested = true
			totalSteps++
			emit("combining", "combination", fmt.Sprintf("testing combination of %d winning arms", comboCount))
			comboRes, comboErr := probe(ctx, req, "combination", comboArgs, pairsPerProbe)
			if ctx.Err() != nil || errors.Is(comboErr, context.Canceled) {
				return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
			}
			completedSteps++
			if comboErr != nil {
				armErrors["combination"] = redaction.RedactSensitiveText(comboErr.Error())
				emit("combining", "combination", "combination failed; keeping best single arm")
			} else {
				comboRes = normalizeCLIProbeResult(comboRes, pairsPerProbe)
				if isFinite(comboRes.DecodeTokS) && comboRes.DecodeTokS > 0 {
					comboEv := evaluateCLIArm("combination", comboArgs, comboClass, baseRes, comboRes, use, roomGoal)
					if cliArmBetter(comboEv, winner, roomGoal) {
						winner = comboEv
						if comboEv.scoreGainPct > *bestGainVal {
							g := comboEv.scoreGainPct
							bestGainVal = &g
						}
						if comboRes.DecodeTokS > *bestTokSVal {
							t := comboRes.DecodeTokS
							bestTokSVal = &t
						}
					}
					emit("combining", "combination", fmt.Sprintf("combination: %.2f tok/s (%+.1f%%)", comboRes.DecodeTokS, comboEv.scoreGainPct))
				}
			}
		}
	}

	rawSummary := map[string]any{
		"mode":             mode,
		"goal":             goal,
		"use":              use,
		"arms_evaluated":   len(evaluated),
		"combo_tested":     comboTested,
		"budget_exhausted": budgetExhausted,
	}
	if len(armErrors) > 0 {
		rawSummary["arm_errors"] = armErrors
	}
	if baseRes.PeakMemoryMiB > 0 {
		rawSummary["base_peak_memory_mib"] = baseRes.PeakMemoryMiB
	}

	// No candidate beat baseline threshold -> return no_gain.
	if !hasWinner {
		baseDecode := baseRes.DecodeTokS
		zero := 0.0
		ov := AutoTuneOverlay{
			Source:           strat.SourceID(),
			AnswerClass:      "exact",
			Mode:             mode,
			Use:              use,
			Goal:             goal,
			GainPct:          &zero,
			BaseDecodeTokS:   &baseDecode,
			ChosenDecodeTokS: &baseDecode,
		}
		emit("done", "", "default settings already performed best")
		return AutoTuneResult{
			Outcome:          "no_gain",
			Supported:        true,
			Message:          fmt.Sprintf("default %s settings already performed best", displayName),
			Overlay:          ov,
			GainPct:          &zero,
			BaseDecodeTokS:   &baseDecode,
			ChosenDecodeTokS: &baseDecode,
			AnswerClass:      "exact",
			RawResult:        rawSummary,
		}, nil
	}

	// Final metrics (initially from single-pass winner; refined by ABBA in thorough mode).
	finalBaseDecode := baseRes.DecodeTokS
	finalChosenDecode := winner.res.DecodeTokS
	finalGainPct := winner.scoreGainPct
	finalMemSavedPct := winner.memSavedPct
	finalChosenMem := winner.res.PeakMemoryMiB
	pairsCount, fasterPairs := countCLISamplePairs(
		cliPrimarySamples(baseRes, baseRes, use),
		cliPrimarySamples(baseRes, winner.res, use),
	)

	// Thorough mode: paired ABBA confirmation (base, winner, winner, base) using EvaluateABBA.
	if mode == "thorough" {
		if budgetExhausted || (!budgetDeadline.IsZero() && !time.Now().Before(budgetDeadline)) {
			rawSummary["budget_exhausted"] = true
			rawSummary["unconfirmed_winner_arm"] = winner.name
			emit("done", "", "time budget exhausted before paired ABBA confirmation")
			zero := 0.0
			ov := AutoTuneOverlay{
				Source:           strat.SourceID(),
				AnswerClass:      "exact",
				Mode:             mode,
				Use:              use,
				Goal:             goal,
				GainPct:          &zero,
				BaseDecodeTokS:   &finalBaseDecode,
				ChosenDecodeTokS: &finalBaseDecode,
				Pairs:            pairsCount,
				FasterPairs:      fasterPairs,
			}
			return AutoTuneResult{
				Outcome:          "no_gain",
				Supported:        true,
				ErrorCode:        "budget_exhausted_before_confirmation",
				Message:          "time budget exhausted before paired ABBA confirmation",
				Overlay:          ov,
				GainPct:          &zero,
				BaseDecodeTokS:   &finalBaseDecode,
				ChosenDecodeTokS: &finalBaseDecode,
				Pairs:            pairsCount,
				FasterPairs:      fasterPairs,
				AnswerClass:      "exact",
				RawResult:        rawSummary,
			}, nil
		}
		emit("confirming", winner.name, "running paired ABBA confirmation")
		abbaOK, abbaBaseDecode, abbaCandDecode, abbaGainPct, abbaMemSaved, abbaCandMem, abbaPairs, abbaFaster, abbaRes, abbaErr := runCLIABBA(
			ctx, req, probe, winner, baseRes, use, roomGoal, pairsPerProbe,
		)
		if ctx.Err() != nil || errors.Is(abbaErr, context.Canceled) {
			return AutoTuneResult{Outcome: "cancelled", Supported: true, Message: "cancelled"}, nil
		}
		completedSteps++
		if abbaErr != nil {
			msg := redaction.RedactSensitiveText(abbaErr.Error())
			armErrors["abba"] = msg
			rawSummary["arm_errors"] = armErrors
			emit("done", winner.name, "ABBA confirmation failed")
			return AutoTuneResult{
				Outcome:   "failed",
				Supported: true,
				ErrorCode: famSlug + "_tune_confirmation_failed",
				Message:   msg,
				RawResult: rawSummary,
			}, abbaErr
		}
		rawSummary["abba"] = abbaRes
		finalBaseDecode = abbaBaseDecode
		finalChosenDecode = abbaCandDecode
		finalGainPct = abbaGainPct
		finalMemSavedPct = abbaMemSaved
		finalChosenMem = abbaCandMem
		pairsCount = abbaPairs
		fasterPairs = abbaFaster
		if !abbaOK {
			emit("done", "", "ABBA confirmation did not confirm improvement")
			ov := AutoTuneOverlay{
				Source:           strat.SourceID(),
				AnswerClass:      "exact",
				Mode:             mode,
				Use:              use,
				Goal:             goal,
				GainPct:          &finalGainPct,
				BaseDecodeTokS:   &finalBaseDecode,
				ChosenDecodeTokS: &finalBaseDecode,
				Pairs:            pairsCount,
				FasterPairs:      fasterPairs,
			}
			return AutoTuneResult{
				Outcome:          "no_gain",
				Supported:        true,
				Message:          "ABBA confirmation did not confirm a gain over default settings",
				Overlay:          ov,
				GainPct:          &finalGainPct,
				BaseDecodeTokS:   &finalBaseDecode,
				ChosenDecodeTokS: &finalBaseDecode,
				Pairs:            pairsCount,
				FasterPairs:      fasterPairs,
				AnswerClass:      "exact",
				RawResult:        rawSummary,
			}, nil
		}
	}

	if finalChosenMem > 0 {
		rawSummary["chosen_peak_memory_mib"] = finalChosenMem
	}
	if finalMemSavedPct != 0 {
		rawSummary["memory_saved_pct"] = finalMemSavedPct
	}
	rawSummary["winner_arm"] = winner.name

	answerClass := cmp.Or(winner.answerClass, "exact")
	answerNotice := cliAnswerNotice(answerClass)

	ov, err := strat.SanitizeOverlay(AutoTuneOverlay{
		Source:           strat.SourceID(),
		AnswerClass:      answerClass,
		AnswerNotice:     answerNotice,
		Mode:             mode,
		Use:              use,
		Goal:             goal,
		GainPct:          &finalGainPct,
		BaseDecodeTokS:   &finalBaseDecode,
		ChosenDecodeTokS: &finalChosenDecode,
		Pairs:            pairsCount,
		FasterPairs:      fasterPairs,
		Args:             maps.Clone(winner.args),
	})
	if err != nil {
		return AutoTuneResult{Outcome: "failed", Supported: true, Message: err.Error()}, err
	}

	emit("done", winner.name, fmt.Sprintf("tuned %+.1f%% (%.2f -> %.2f tok/s)", finalGainPct, finalBaseDecode, finalChosenDecode))
	return AutoTuneResult{
		Outcome:          "tuned",
		Supported:        true,
		Overlay:          ov,
		GainPct:          ov.GainPct,
		BaseDecodeTokS:   ov.BaseDecodeTokS,
		ChosenDecodeTokS: ov.ChosenDecodeTokS,
		Pairs:            ov.Pairs,
		FasterPairs:      ov.FasterPairs,
		AnswerClass:      ov.AnswerClass,
		AnswerNotice:     ov.AnswerNotice,
		RawResult:        rawSummary,
	}, nil
}

func plannedArmFlags(p cliPlannedArm) map[string]any {
	if len(p.Args) > 0 {
		return maps.Clone(p.Args)
	}
	if strings.TrimSpace(p.Arm.Knob) != "" {
		return map[string]any{p.Arm.Knob: p.Arm.Value}
	}
	return nil
}

func normalizeCLITuneMode(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "thorough") {
		return "thorough"
	}
	return "quick"
}

func normalizeCLITuneUse(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "coding") {
		return "coding"
	}
	return "chat"
}

func normalizeCLITuneGoal(raw string) string {
	g := strings.ToLower(strings.TrimSpace(raw))
	if g == "" {
		return "speed"
	}
	return g
}

func validateCLITuneGoal(displayName, raw string) (string, error) {
	g := normalizeCLITuneGoal(raw)
	if g != "speed" && g != "room" {
		return "", fmt.Errorf("unsupported %s tune goal: use speed or room", cmp.Or(displayName, "CLI"))
	}
	return g, nil
}

func pickCLITunePairs(mode string) int {
	if mode == "thorough" {
		return 3
	}
	return 2
}

func applyQuickModeArmBudget(mode string, eligible []cliArmCandidate, skipped *[]AutoTunePlanSkipped) []cliPlannedArm {
	if mode == "quick" && len(eligible) > cliQuickMaxArms {
		slices.SortStableFunc(eligible, func(a, b cliArmCandidate) int {
			return cmp.Compare(a.priority, b.priority)
		})
		for _, extra := range eligible[cliQuickMaxArms:] {
			*skipped = append(*skipped, AutoTunePlanSkipped{
				Name:   extra.planned.Arm.Name,
				Reason: "quick mode budget (select Thorough to test)",
			})
		}
		eligible = eligible[:cliQuickMaxArms]
	}
	out := make([]cliPlannedArm, 0, len(eligible))
	for _, c := range eligible {
		out = append(out, c.planned)
	}
	return out
}

func extractPlanArms(planned []cliPlannedArm) []AutoTunePlanArm {
	out := make([]AutoTunePlanArm, 0, len(planned))
	for _, p := range planned {
		out = append(out, p.Arm)
	}
	return out
}

func estimateCLITuneMinutes(mode string, armCount int) float64 {
	var raw float64
	if mode == "thorough" {
		raw = 1.1 * float64(armCount+1)
		if armCount >= 2 {
			raw += 1.5
		} else if armCount == 1 {
			raw += 0.8
		}
	} else {
		raw = 0.6 * float64(armCount+1)
	}
	rounded := math.Round(raw*10) / 10
	if rounded < 1.0 {
		return 1.0
	}
	return rounded
}

func normalizeCLIProbeResult(r CLITuneProbeResult, expectedSamples int) CLITuneProbeResult {
	if len(r.DecodeSamples) > 0 {
		valid := filterFinite(r.DecodeSamples)
		if len(valid) > 0 {
			r.DecodeSamples = valid
			if r.DecodeTokS <= 0 {
				r.DecodeTokS = Percentile(valid, 0.50)
			}
		}
	} else if isFinite(r.DecodeTokS) && r.DecodeTokS > 0 {
		n := max(expectedSamples, 1)
		r.DecodeSamples = make([]float64, n)
		for i := range n {
			r.DecodeSamples[i] = r.DecodeTokS
		}
	}
	if len(r.PromptSamples) > 0 {
		valid := filterFinite(r.PromptSamples)
		if len(valid) > 0 {
			r.PromptSamples = valid
			if r.PromptTokS <= 0 {
				r.PromptTokS = Percentile(valid, 0.50)
			}
		}
	} else if isFinite(r.PromptTokS) && r.PromptTokS > 0 {
		n := max(expectedSamples, 1)
		r.PromptSamples = make([]float64, n)
		for i := range n {
			r.PromptSamples[i] = r.PromptTokS
		}
	}
	return r
}

func computeCLIScoreGainPct(base, cand CLITuneProbeResult, use string) float64 {
	if base.DecodeTokS <= 0 || cand.DecodeTokS <= 0 {
		return 0
	}
	decodeRatio := cand.DecodeTokS / base.DecodeTokS
	if use == "coding" && base.PromptTokS > 0 && cand.PromptTokS > 0 {
		promptRatio := cand.PromptTokS / base.PromptTokS
		return (0.75*decodeRatio + 0.25*promptRatio - 1.0) * 100.0
	}
	return (decodeRatio - 1.0) * 100.0
}

func cliPrimarySamples(base, cand CLITuneProbeResult, use string) []float64 {
	if use == "coding" && base.DecodeTokS > 0 && base.PromptTokS > 0 && len(cand.DecodeSamples) > 0 && len(cand.PromptSamples) > 0 {
		n := min(len(cand.DecodeSamples), len(cand.PromptSamples))
		out := make([]float64, n)
		for i := range n {
			out[i] = base.DecodeTokS * (0.75*(cand.DecodeSamples[i]/base.DecodeTokS) + 0.25*(cand.PromptSamples[i]/base.PromptTokS))
		}
		return out
	}
	return slices.Clone(cand.DecodeSamples)
}

func evaluateCLIArm(name string, args map[string]any, answerClass string, base, cand CLITuneProbeResult, use string, roomGoal bool) cliEvaluatedArm {
	scoreGain := computeCLIScoreGainPct(base, cand, use)
	memSaved := 0.0
	if base.PeakMemoryMiB > 0 && cand.PeakMemoryMiB > 0 {
		memSaved = (base.PeakMemoryMiB - cand.PeakMemoryMiB) / base.PeakMemoryMiB * 100.0
	}
	speedRatio := 0.0
	if base.DecodeTokS > 0 {
		speedRatio = cand.DecodeTokS / base.DecodeTokS
	}
	isSaver := roomGoal && memSaved >= cliRoomMinSavedPct && speedRatio >= cliRoomMinSpeedRatio
	return cliEvaluatedArm{
		name:          name,
		args:          maps.Clone(args),
		answerClass:   answerClass,
		res:           cand,
		scoreGainPct:  scoreGain,
		memSavedPct:   memSaved,
		isRoomSaver:   isSaver,
		improvedSpeed: scoreGain >= cliSpeedMinGainPct,
	}
}

func cliArmQualifies(ev cliEvaluatedArm, roomGoal bool) bool {
	if roomGoal {
		return ev.isRoomSaver || ev.improvedSpeed
	}
	return ev.improvedSpeed
}

func cliArmBetter(a, b cliEvaluatedArm, roomGoal bool) bool {
	if roomGoal {
		if a.isRoomSaver != b.isRoomSaver {
			return a.isRoomSaver
		}
		if a.isRoomSaver && b.isRoomSaver && math.Abs(a.memSavedPct-b.memSavedPct) > 0.25 {
			return a.memSavedPct > b.memSavedPct
		}
	}
	if math.Abs(a.scoreGainPct-b.scoreGainPct) > 0.1 {
		return a.scoreGainPct > b.scoreGainPct
	}
	return cliAnswerClassRank[a.answerClass] < cliAnswerClassRank[b.answerClass]
}

func selectBestCLIArm(evaluated []cliEvaluatedArm, roomGoal bool) (cliEvaluatedArm, bool) {
	var best cliEvaluatedArm
	found := false
	for _, ev := range evaluated {
		if !cliArmQualifies(ev, roomGoal) {
			continue
		}
		if !found || cliArmBetter(ev, best, roomGoal) {
			best = ev
			found = true
		}
	}
	return best, found
}

func buildCLICombination(evaluated []cliEvaluatedArm, roomGoal bool) (map[string]any, string, int) {
	var winners []cliEvaluatedArm
	for _, ev := range evaluated {
		if cliArmQualifies(ev, roomGoal) {
			winners = append(winners, ev)
		}
	}
	if len(winners) < 2 {
		return nil, "", 0
	}
	slices.SortStableFunc(winners, func(a, b cliEvaluatedArm) int {
		if cliArmBetter(a, b, roomGoal) {
			return -1
		}
		if cliArmBetter(b, a, roomGoal) {
			return 1
		}
		return 0
	})
	combined := map[string]any{}
	highestClass := "exact"
	count := 0
	for _, w := range winners {
		conflict := false
		addsNew := false
		for flag, val := range w.args {
			if existing, exists := combined[flag]; exists {
				if fmt.Sprint(existing) != fmt.Sprint(val) {
					conflict = true
					break
				}
			} else {
				addsNew = true
			}
		}
		if conflict || !addsNew {
			continue
		}
		for flag, val := range w.args {
			combined[flag] = val
		}
		highestClass = maxCLIAnswerClass(highestClass, w.answerClass)
		count++
	}
	return combined, highestClass, count
}

func cliArgsAlreadyEvaluated(cand map[string]any, evaluated []cliEvaluatedArm) bool {
	candTokens := OverlayArgsToCLI(cand)
	for _, ev := range evaluated {
		if slices.Equal(candTokens, OverlayArgsToCLI(ev.args)) {
			return true
		}
	}
	return false
}

func maxCLIAnswerClass(a, b string) string {
	if cliAnswerClassRank[b] > cliAnswerClassRank[a] {
		return b
	}
	return cmp.Or(a, "exact")
}

func cliAnswerNotice(class string) string {
	switch strings.ToLower(strings.TrimSpace(class)) {
	case "placement":
		return "Same weights and KV precision; small floating-point differences possible from execution placement or state precision."
	case "quality":
		return "Uses quantized weights or KV cache for higher speed or lower memory; minor output differences possible."
	case "nonrepeatable":
		return "Execution order may vary slightly between runs."
	default:
		return ""
	}
}

func countCLISamplePairs(baseSamples, candSamples []float64) (pairs, faster int) {
	n := min(len(baseSamples), len(candSamples))
	for i := range n {
		if !isFinite(baseSamples[i]) || !isFinite(candSamples[i]) {
			continue
		}
		pairs++
		if candSamples[i] > baseSamples[i] {
			faster++
		}
	}
	return pairs, faster
}

func runCLIABBA(
	ctx context.Context,
	req CLITuneRequest,
	probe CLITuneProbeFunc,
	winner cliEvaluatedArm,
	refBase CLITuneProbeResult,
	use string,
	roomGoal bool,
	pairsPerProbe int,
) (
	confirmed bool,
	baseDecode float64,
	candDecode float64,
	gainPct float64,
	memSavedPct float64,
	candMemMiB float64,
	totalPairs int,
	fasterPairs int,
	abbaRes ABBAResult,
	err error,
) {
	// Sequence: A (base1) -> B (cand1) -> B (cand2) -> A (base2)
	b1, err := probe(ctx, req, "abba_base_1", nil, pairsPerProbe)
	if err != nil {
		return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, err
	}
	c1, err := probe(ctx, req, "abba_cand_1", winner.args, pairsPerProbe)
	if err != nil {
		return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, err
	}
	c2, err := probe(ctx, req, "abba_cand_2", winner.args, pairsPerProbe)
	if err != nil {
		return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, err
	}
	b2, err := probe(ctx, req, "abba_base_2", nil, pairsPerProbe)
	if err != nil {
		return false, 0, 0, 0, 0, 0, 0, 0, ABBAResult{}, err
	}

	b1 = normalizeCLIProbeResult(b1, pairsPerProbe)
	c1 = normalizeCLIProbeResult(c1, pairsPerProbe)
	c2 = normalizeCLIProbeResult(c2, pairsPerProbe)
	b2 = normalizeCLIProbeResult(b2, pairsPerProbe)

	base1Primary := cliPrimarySamples(refBase, b1, use)
	cand1Primary := cliPrimarySamples(refBase, c1, use)
	cand2Primary := cliPrimarySamples(refBase, c2, use)
	base2Primary := cliPrimarySamples(refBase, b2, use)
	allCandPrimary := append(slices.Clone(cand1Primary), cand2Primary...)

	var pairedDeltas []float64
	pairAndRecord := func(bSamples, cSamples []float64) {
		n := min(len(bSamples), len(cSamples))
		for i := range n {
			if bSamples[i] <= 0 || !isFinite(bSamples[i]) || !isFinite(cSamples[i]) {
				continue
			}
			totalPairs++
			if cSamples[i] > bSamples[i] {
				fasterPairs++
			}
			pairedDeltas = append(pairedDeltas, (cSamples[i]-bSamples[i])/bSamples[i])
		}
	}
	pairAndRecord(base1Primary, cand1Primary)
	pairAndRecord(base2Primary, cand2Primary)

	abbaNoiseBand := cliSpeedMinGainPct
	if roomGoal && winner.isRoomSaver {
		abbaNoiseBand = (1.0 - cliRoomMinSpeedRatio) * 100.0
	}
	abbaRes = EvaluateABBA(ABBASeries{
		Base1:          base1Primary,
		Cand:           allCandPrimary,
		Base2:          base2Primary,
		HigherIsBetter: true,
		PairedDeltas:   pairedDeltas,
		NoiseBandPct:   abbaNoiseBand,
	})

	allBaseDecode := append(slices.Clone(b1.DecodeSamples), b2.DecodeSamples...)
	allCandDecode := append(slices.Clone(c1.DecodeSamples), c2.DecodeSamples...)
	baseDecode = Percentile(allBaseDecode, 0.50)
	candDecode = Percentile(allCandDecode, 0.50)

	if abbaRes.DeltaPct != nil {
		gainPct = *abbaRes.DeltaPct
	} else if baseDecode > 0 {
		gainPct = (candDecode - baseDecode) / baseDecode * 100.0
	}

	baseMem := maxPositiveFloat(b1.PeakMemoryMiB, b2.PeakMemoryMiB)
	candMemMiB = maxPositiveFloat(c1.PeakMemoryMiB, c2.PeakMemoryMiB)
	if baseMem > 0 && candMemMiB > 0 {
		memSavedPct = (baseMem - candMemMiB) / baseMem * 100.0
	}

	if roomGoal && memSavedPct >= cliRoomMinSavedPct && baseDecode > 0 && candDecode/baseDecode >= cliRoomMinSpeedRatio && abbaRes.Verdict != VerdictFailed {
		confirmed = true
	} else if abbaRes.Verdict != VerdictFailed && abbaRes.Verdict != VerdictBlocked && gainPct >= cliSpeedMinGainPct {
		confirmed = true
	}
	return confirmed, baseDecode, candDecode, gainPct, memSavedPct, candMemMiB, totalPairs, fasterPairs, abbaRes, nil
}

func maxPositiveFloat(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

// ---------- Shared Server Launch, Readiness, HTTP/SSE Probe, and Memory Helpers ----------

type cliServerProbeSpec struct {
	EngineLabel         string
	Executable          string
	WorkingDir          string
	LaunchArgs          []string
	Env                 []string
	Port                int
	ReadyPaths          []string
	BootTimeout         time.Duration
	ServedModel         string
	Use                 string
	ContextSize         int
	Pairs               int
	Stream              bool
	StrictFormalMLXBody bool
	DisablePromptCache  bool
	IncludeVRAM         bool
	MemorySampler       func(ctx context.Context, client *http.Client, baseURL string, pid int) float64
}

func runStandardServerProbe(ctx context.Context, spec cliServerProbeSpec) (CLITuneProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return CLITuneProbeResult{}, ctx.Err()
	}

	cmd := exec.Command(spec.Executable, spec.LaunchArgs...)
	if strings.TrimSpace(spec.WorkingDir) != "" {
		cmd.Dir = spec.WorkingDir
	}
	cmd.Env = spec.Env
	proctree.ConfigureGroup(cmd)
	proctree.ApplyNoWindow(cmd)
	var stdoutBuf, stderrBuf proctree.BoundedOutput
	cmd.Stdout, cmd.Stderr = &stdoutBuf, &stderrBuf

	bootStart := time.Now()
	if err := cmd.Start(); err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("start %s server: %w", spec.EngineLabel, err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	exited := false
	defer func() {
		if !exited {
			proctree.TerminateGroup(cmd, 0)
			<-waitCh
		}
	}()

	bootTimeout := spec.BootTimeout
	if bootTimeout <= 0 {
		bootTimeout = cliDefaultBootTimeout
	}
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", spec.Port)
	httpClient := &http.Client{Timeout: 120 * time.Second}

	if err := waitForAnyReady(ctx, httpClient, baseURL, spec.ReadyPaths, bootTimeout, waitCh, &exited, &stderrBuf, spec.EngineLabel); err != nil {
		return CLITuneProbeResult{}, err
	}
	bootDurationMs := float64(time.Since(bootStart).Milliseconds())

	chatModel := cmp.Or(strings.TrimSpace(spec.ServedModel), "local/model")
	use := normalizeCLITuneUse(spec.Use)
	ctxSize := spec.ContextSize
	if ctxSize <= 0 {
		ctxSize = cliDefaultContextSize
	}

	sampleMem := spec.MemorySampler
	if sampleMem == nil {
		sampleMem = func(c context.Context, _ *http.Client, _ string, pid int) float64 {
			return sampleProcessTreeMemoryMiB(c, pid, spec.IncludeVRAM)
		}
	}

	// Warmup request (max_tokens: 16).
	if _, _, err := sendOpenAIProbeRequest(ctx, httpClient, baseURL, openAIProbeOptions{
		Model:               chatModel,
		Prompt:              "Reply with one word: ready.",
		MaxTokens:           16,
		Stream:              spec.Stream,
		StrictFormalMLXBody: spec.StrictFormalMLXBody,
		DisablePromptCache:  spec.DisablePromptCache,
	}); err != nil {
		return CLITuneProbeResult{}, fmt.Errorf("%s warmup failed: %w", spec.EngineLabel, err)
	}
	peakMemMiB := sampleMem(ctx, httpClient, baseURL, cmd.Process.Pid)

	maxTokens := 64
	if use == "coding" {
		maxTokens = 96
	}
	nSamples := max(spec.Pairs, 1)
	decodeSamples := make([]float64, 0, nSamples)
	promptSamples := make([]float64, 0, nSamples)
	for i := range nSamples {
		if ctx.Err() != nil {
			return CLITuneProbeResult{}, ctx.Err()
		}
		prompt := buildCLIProbePrompt(use, ctxSize, i+1)
		decTokS, pmtTokS, err := sendOpenAIProbeRequest(ctx, httpClient, baseURL, openAIProbeOptions{
			Model:               chatModel,
			Prompt:              prompt,
			MaxTokens:           maxTokens,
			Stream:              spec.Stream,
			StrictFormalMLXBody: spec.StrictFormalMLXBody,
			DisablePromptCache:  spec.DisablePromptCache,
		})
		if err != nil {
			return CLITuneProbeResult{}, fmt.Errorf("%s measure sample %d failed: %w", spec.EngineLabel, i+1, err)
		}
		decodeSamples = append(decodeSamples, decTokS)
		if pmtTokS > 0 {
			promptSamples = append(promptSamples, pmtTokS)
		}
		if mem := sampleMem(ctx, httpClient, baseURL, cmd.Process.Pid); mem > peakMemMiB {
			peakMemMiB = mem
		}
	}

	res := CLITuneProbeResult{
		DecodeTokS:     Percentile(decodeSamples, 0.50),
		DecodeSamples:  decodeSamples,
		PromptSamples:  promptSamples,
		PeakMemoryMiB:  peakMemMiB,
		BootDurationMs: bootDurationMs,
	}
	if len(promptSamples) > 0 {
		res.PromptTokS = Percentile(promptSamples, 0.50)
	}
	return res, nil
}

func allocateLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || addr.Port <= 0 {
		return 0, errors.New("failed to determine allocated tcp port")
	}
	return addr.Port, nil
}

func buildStandardProbeEnv(drv engine.Driver, extra map[string]string) []string {
	envMap := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok && !proctree.IsBlockedEnv(k, v) {
			envMap[k] = v
		}
	}
	if drv != nil {
		if hook, ok := engine.As[engine.EnvHookProvider](drv); ok {
			for k, v := range hook.DefaultLaunchEnv() {
				if strings.TrimSpace(envMap[k]) == "" {
					envMap[k] = v
				}
			}
		}
		if drv.Capabilities().RequiresLoopbackHostIP {
			envMap["VLLM_HOST_IP"] = "127.0.0.1"
		}
	}
	for k, v := range map[string]string{
		"HF_HUB_OFFLINE":           "1",
		"TRANSFORMERS_OFFLINE":     "1",
		"HF_HUB_DISABLE_TELEMETRY": "1",
	} {
		envMap[k] = v
	}
	for k, v := range extra {
		envMap[k] = v
	}
	out := make([]string, 0, len(envMap))
	for _, k := range slices.Sorted(maps.Keys(envMap)) {
		out = append(out, k+"="+envMap[k])
	}
	return out
}

func waitForAnyReady(
	ctx context.Context,
	client *http.Client,
	baseURL string,
	readyPaths []string,
	timeout time.Duration,
	waitCh <-chan error,
	exited *bool,
	stderrBuf *proctree.BoundedOutput,
	engineLabel string,
) error {
	if len(readyPaths) == 0 {
		readyPaths = []string{"/health", "/v1/models"}
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(cliReadyPollInterval)
	defer ticker.Stop()

	checkOnce := func() bool {
		for _, path := range readyPaths {
			reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+path, nil)
			if err != nil {
				cancel()
				continue
			}
			resp, err := client.Do(httpReq)
			if err != nil {
				cancel()
				continue
			}
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			cancel()
			if resp.StatusCode == http.StatusOK {
				return true
			}
		}
		return false
	}

	if checkOnce() {
		return nil
	}
	for {
		select {
		case runErr := <-waitCh:
			*exited = true
			excerpt := redaction.RedactSensitiveText(strings.TrimSpace(stderrBuf.String()))
			if len(excerpt) > 400 {
				excerpt = excerpt[len(excerpt)-400:]
			}
			if excerpt != "" {
				return fmt.Errorf("%s exited before ready (%v): %s", engineLabel, runErr, excerpt)
			}
			return fmt.Errorf("%s exited before ready: %v", engineLabel, runErr)
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("%s server did not become ready within %s", engineLabel, timeout)
		case <-ticker.C:
			if checkOnce() {
				return nil
			}
		}
	}
}

type openAIProbeOptions struct {
	Model               string
	Prompt              string
	MaxTokens           int
	Stream              bool
	StrictFormalMLXBody bool
	DisablePromptCache  bool
}

func sendOpenAIProbeRequest(ctx context.Context, client *http.Client, baseURL string, opts openAIProbeOptions) (decodeTokS, promptTokS float64, err error) {
	stream := opts.Stream || opts.StrictFormalMLXBody
	var payload map[string]any
	if opts.StrictFormalMLXBody {
		// Formal mlx_server.py enforces an exact 6-key request schema (no seed, no cache_prompt).
		payload = map[string]any{
			"model":          opts.Model,
			"messages":       []map[string]string{{"role": "user", "content": opts.Prompt}},
			"max_tokens":     opts.MaxTokens,
			"temperature":    0,
			"stream":         true,
			"stream_options": map[string]bool{"include_usage": true},
		}
	} else {
		payload = map[string]any{
			"model":       opts.Model,
			"messages":    []map[string]string{{"role": "user", "content": opts.Prompt}},
			"max_tokens":  opts.MaxTokens,
			"temperature": 0,
			"seed":        42,
			"stream":      stream,
		}
		if stream {
			payload["stream_options"] = map[string]bool{"include_usage": true}
		}
		if opts.DisablePromptCache {
			payload["cache_prompt"] = false
		}
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, 0, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader(bodyBytes))
	if err != nil {
		return 0, 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	tSend := time.Now()
	resp, err := client.Do(httpReq)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return 0, 0, fmt.Errorf("chat completions HTTP %d: %s", resp.StatusCode, redaction.RedactSensitiveText(strings.TrimSpace(string(rawErr))))
	}

	if stream {
		return parseSSEProbeStream(resp.Body, tSend)
	}
	return parseNonStreamProbeResponse(resp.Body, tSend)
}

func parseNonStreamProbeResponse(body io.Reader, tSend time.Time) (decodeTokS, promptTokS float64, err error) {
	raw, err := io.ReadAll(io.LimitReader(body, 4<<20))
	if err != nil {
		return 0, 0, err
	}
	elapsedSec := time.Since(tSend).Seconds()
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return 0, 0, fmt.Errorf("decode chat completions response: %w", err)
	}
	decodeTokS, promptTokS = extractTimingsTokS(doc)
	if decodeTokS <= 0 && elapsedSec > 0 {
		if usage, ok := doc["usage"].(map[string]any); ok {
			if compTokens, ok := firstFloat(usage, "completion_tokens"); ok && compTokens > 0 {
				decodeTokS = compTokens / elapsedSec
			}
			if promptTokS <= 0 {
				if pTokens, ok := firstFloat(usage, "prompt_tokens"); ok && pTokens > 0 {
					promptTokS = pTokens / elapsedSec
				}
			}
		}
	}
	if decodeTokS <= 0 {
		return 0, 0, errors.New("missing decode throughput in chat completions response")
	}
	return decodeTokS, promptTokS, nil
}

func parseSSEProbeStream(body io.Reader, tSend time.Time) (decodeTokS, promptTokS float64, err error) {
	scanner := bufio.NewScanner(io.LimitReader(body, 8<<20))
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)

	var tFirstToken time.Time
	var tEnd time.Time
	var promptTokens float64
	var completionTokens float64
	var chunkTokens int
	var timingsDecode, timingsPrompt float64
	sawDone := false

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			sawDone = true
			tEnd = time.Now()
			break
		}
		var doc map[string]any
		dec := json.NewDecoder(strings.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil || doc == nil {
			continue
		}
		if errField, hasErr := doc["error"]; hasErr && errField != nil {
			return 0, 0, fmt.Errorf("SSE stream returned error: %v", errField)
		}
		if choices, ok := doc["choices"].([]any); ok && len(choices) > 0 {
			if ch0, ok := choices[0].(map[string]any); ok {
				if delta, ok := ch0["delta"].(map[string]any); ok {
					content, _ := delta["content"].(string)
					reasoning, _ := delta["reasoning_content"].(string)
					if reasoning == "" {
						reasoning, _ = delta["reasoning"].(string)
					}
					if content != "" || reasoning != "" {
						if tFirstToken.IsZero() {
							tFirstToken = time.Now()
						}
						chunkTokens++
					}
				}
			}
		}
		if usage, ok := doc["usage"].(map[string]any); ok {
			if pt, ok := firstFloat(usage, "prompt_tokens"); ok && pt > 0 {
				promptTokens = pt
			}
			if ct, ok := firstFloat(usage, "completion_tokens"); ok && ct > 0 {
				completionTokens = ct
			}
		}
		if td, tp := extractTimingsTokS(doc); td > 0 || tp > 0 {
			if td > 0 {
				timingsDecode = td
			}
			if tp > 0 {
				timingsPrompt = tp
			}
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		return 0, 0, fmt.Errorf("read SSE stream: %w", scanErr)
	}
	if !sawDone {
		return 0, 0, errors.New("SSE stream ended before [DONE]")
	}
	if tEnd.IsZero() {
		tEnd = time.Now()
	}

	if timingsDecode > 0 {
		decodeTokS = timingsDecode
	}
	if timingsPrompt > 0 {
		promptTokS = timingsPrompt
	}

	if completionTokens <= 0 && chunkTokens > 0 {
		completionTokens = float64(chunkTokens)
	}
	totalElapsed := tEnd.Sub(tSend).Seconds()
	if !tFirstToken.IsZero() {
		ttft := tFirstToken.Sub(tSend).Seconds()
		if promptTokS <= 0 && ttft > 0 && promptTokens > 0 {
			promptTokS = promptTokens / ttft
		}
		decodeDuration := tEnd.Sub(tFirstToken).Seconds()
		if decodeTokS <= 0 {
			if decodeDuration > 0 && completionTokens >= 2 {
				decodeTokS = max(1.0, completionTokens-1.0) / decodeDuration
			} else if totalElapsed > 0 && completionTokens > 0 {
				decodeTokS = completionTokens / totalElapsed
			}
		}
	} else if decodeTokS <= 0 && totalElapsed > 0 && completionTokens > 0 {
		decodeTokS = completionTokens / totalElapsed
	}

	if decodeTokS <= 0 || !isFinite(decodeTokS) {
		return 0, 0, errors.New("missing decode throughput in streaming chat completions response")
	}
	return decodeTokS, promptTokS, nil
}

func extractTimingsTokS(doc map[string]any) (decodeTokS, promptTokS float64) {
	timings, ok := doc["timings"].(map[string]any)
	if !ok {
		return 0, 0
	}
	if v, ok := firstFloat(timings, "predicted_per_second"); ok && v > 0 {
		decodeTokS = v
	} else {
		predN, okN := firstFloat(timings, "predicted_n")
		predMS, okMS := firstFloat(timings, "predicted_ms")
		if okN && okMS && predN > 0 && predMS > 0 {
			decodeTokS = predN / (predMS / 1000.0)
		}
	}
	if v, ok := firstFloat(timings, "prompt_per_second"); ok && v > 0 {
		promptTokS = v
	} else {
		promptN, okN := firstFloat(timings, "prompt_n")
		promptMS, okMS := firstFloat(timings, "prompt_ms")
		if okN && okMS && promptN > 0 && promptMS > 0 {
			promptTokS = promptN / (promptMS / 1000.0)
		}
	}
	return decodeTokS, promptTokS
}

func buildCLIProbePrompt(use string, ctxSize, sampleIdx int) string {
	if use == "coding" {
		targetTokens := min(1024, max(160, ctxSize/3))
		var b strings.Builder
		fmt.Fprintf(&b, "[Coding bench sample %d]\nReview the following Go ring-buffer and scheduler helper code, then summarize three concrete concurrency invariants and write a concise bug-free DrainBatch method.\n\n```go\n", sampleIdx)
		approxTokens := 36
		for i := 1; approxTokens < targetTokens-24; i++ {
			fmt.Fprintf(&b, "func workerSlot%03d(buf []uint64, head, tail int) (uint64, bool) { if head == tail { return 0, false }; idx := head %% len(buf); return buf[idx], true }\n", i)
			approxTokens += 28
		}
		b.WriteString("```\nProvide a concise technical answer.")
		return b.String()
	}
	return fmt.Sprintf(
		"[Chat bench sample %d] Explain how memory bandwidth, KV-cache precision, and batching affect autoregressive token generation latency in local LLM inference servers. "+
			"Compare memory-bound decode against compute-bound prefill, describe how context length scales KV-cache traffic per generated token, "+
			"and outline three practical rules for deciding when lossless KV cache outperforms quantized KV cache in single-stream local inference. "+
			"Keep the explanation structured, clear, and concise in four short bullet points.",
		sampleIdx,
	)
}

// ---------- Process-Tree Memory Sampling ----------

func discoverProcessTreePIDs(rootPID int) []int {
	if rootPID <= 0 {
		return nil
	}
	pids := []int{rootPID}
	ticks, err := proctree.StartTicks(int64(rootPID))
	if err != nil || ticks <= 0 {
		return pids
	}
	var pgid int64
	if g, gErr := proctree.ReadGroup(int64(rootPID)); gErr == nil && g == int64(rootPID) {
		pgid = g
	}
	ops := proctree.Ops{}
	workers, err := ops.DiscoverWorkers(proctree.Identity{PID: int64(rootPID), StartTicks: ticks}, pgid, nil, false)
	if err != nil {
		return pids
	}
	for _, w := range workers {
		if w.PID > 0 {
			pids = append(pids, int(w.PID))
		}
	}
	return proctree.UniquePositivePIDs(pids)
}

func sampleProcessTreeMemoryMiB(ctx context.Context, rootPID int, includeVRAM bool) float64 {
	pids := discoverProcessTreePIDs(rootPID)
	if len(pids) == 0 {
		return 0
	}
	var totalBytes int64
	if rss, ok := samplePIDsRSSBytes(ctx, pids); ok && rss > 0 {
		totalBytes += rss
	}
	if includeVRAM && platforms.HasNvidiaGPUQuery() {
		totalBytes += platforms.QueryNvidiaProcessTreeVRAMBytes(ctx, pids)
	}
	if totalBytes <= 0 {
		return 0
	}
	return float64(totalBytes) / (1024.0 * 1024.0)
}

func samplePIDsRSSBytes(ctx context.Context, pids []int) (int64, bool) {
	if total, measured, supported := platforms.ProcessTreeRSSBytesNative(pids); supported {
		return total, measured
	}
	if runtime.GOOS == "linux" {
		if total, measured := sampleLinuxProcStatmBytes(pids); measured {
			return total, true
		}
	}
	if runtime.GOOS != "windows" {
		return sampleUnixPSRSSBytes(ctx, pids)
	}
	return 0, false
}

func sampleLinuxProcStatmBytes(pids []int) (int64, bool) {
	pageSize := int64(os.Getpagesize())
	if pageSize <= 0 {
		pageSize = 4096
	}
	var total int64
	measured := false
	for _, pid := range pids {
		raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
		if err != nil {
			continue
		}
		fields := strings.Fields(string(raw))
		if len(fields) < 2 {
			continue
		}
		if pages, err := strconv.ParseInt(fields[1], 10, 64); err == nil && pages >= 0 {
			total += pages * pageSize
			measured = true
		}
	}
	return total, measured
}

func sampleUnixPSRSSBytes(ctx context.Context, pids []int) (int64, bool) {
	if len(pids) == 0 {
		return 0, false
	}
	parts := make([]string, len(pids))
	for i, pid := range pids {
		parts[i] = strconv.Itoa(pid)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, "ps", "-o", "rss=", "-p", strings.Join(parts, ","))
	var out proctree.BoundedOutput
	cmd.Stdout = &out
	_ = cmd.Run()
	if cmdCtx.Err() != nil {
		return 0, false
	}
	var totalKB int64
	measured := false
	for _, line := range strings.Split(out.String(), "\n") {
		if kb, err := strconv.ParseInt(strings.TrimSpace(line), 10, 64); err == nil && kb >= 0 {
			totalKB += kb
			measured = true
		}
	}
	if !measured {
		return 0, false
	}
	return totalKB * 1024, true
}

// ---------- Host Hardware & Filesystem Helpers ----------

func defaultHostSystem() string {
	switch runtime.GOOS {
	case "darwin":
		return "Darwin"
	case "linux":
		return "Linux"
	case "windows":
		return "Windows"
	default:
		return runtime.GOOS
	}
}

func defaultDetectHostTotalRAM() int64 {
	hostTotalRAMOnce.Do(func() {
		switch runtime.GOOS {
		case "darwin":
			if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
				if n, parseErr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); parseErr == nil && n > 0 {
					cachedTotalRAM = n
				}
			}
		case "linux":
			if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
				for _, line := range strings.Split(string(raw), "\n") {
					if strings.HasPrefix(line, "MemTotal:") {
						fields := strings.Fields(line)
						if len(fields) >= 2 {
							if kb, parseErr := strconv.ParseInt(fields[1], 10, 64); parseErr == nil && kb > 0 {
								cachedTotalRAM = kb * 1024
								break
							}
						}
					}
				}
			}
		}
	})
	return cachedTotalRAM
}

func defaultDetectHostNvidiaVRAM(ctx context.Context) int64 {
	if runtime.GOOS == "darwin" || !platforms.HasNvidiaGPUQuery() {
		return 0
	}
	if ctx == nil {
		ctx = context.Background()
	}
	snap := platforms.NVIDIASnapshot(ctx)
	if snap == nil {
		return 0
	}
	var maxVRAM int64
	switch devs := snap["devices"].(type) {
	case []map[string]any:
		for _, dev := range devs {
			if n, ok := asPositiveInt64(dev["memory_total_bytes"]); ok && n > maxVRAM {
				maxVRAM = n
			}
		}
	case []any:
		for _, raw := range devs {
			if dev, ok := raw.(map[string]any); ok {
				if n, ok := asPositiveInt64(dev["memory_total_bytes"]); ok && n > maxVRAM {
					maxVRAM = n
				}
			}
		}
	}
	return maxVRAM
}

func inferDefaultBackend(family, system string) string {
	sys := cmp.Or(strings.TrimSpace(system), defaultHostSystem())
	if strings.EqualFold(sys, "Darwin") {
		if hw, ok := engine.HardwareOf(family); ok && hw.DefaultBackend != "" {
			return hw.DefaultBackend
		}
		return "metal"
	}
	if platforms.HasNvidiaGPUQuery() {
		return "cuda"
	}
	return "cpu"
}

func platformErrorReason(displayName string, err error) (string, string) {
	label := cmp.Or(displayName, "Engine")
	var pe *config.PreparationError
	if errors.As(err, &pe) && pe != nil {
		code := strings.TrimSpace(pe.Reason)
		switch code {
		case "local_engine_requires_darwin_arm64":
			return code, label + " requires Apple Silicon macOS (darwin/arm64)"
		case "local_engine_apple_silicon_gen_unsupported":
			return code, label + " requires Apple Silicon M3 or newer"
		case "local_engine_macos_version_unsupported":
			return code, label + " requires macOS 26.4 or newer"
		default:
			if code != "" {
				return code, label + " is unsupported on this host (" + code + ")"
			}
		}
	}
	return "platform_unsupported", redaction.RedactSensitiveText(err.Error())
}

// statSumFileSizes sums regular file sizes using os.Stat (always following symlinks).
func statSumFileSizes(paths []string) int64 {
	var total int64
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		total += info.Size()
	}
	return total
}

func sumDirectoryWeightSize(dirPath string) int64 {
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return 0
	}
	var sfPaths, fallbackPaths []string
	for _, ent := range entries {
		low := strings.ToLower(ent.Name())
		full := filepath.Join(dirPath, ent.Name())
		switch {
		case strings.HasSuffix(low, ".safetensors"):
			sfPaths = append(sfPaths, full)
		case strings.HasSuffix(low, ".npz"), strings.HasSuffix(low, ".bin"):
			fallbackPaths = append(fallbackPaths, full)
		}
	}
	if sfTotal := statSumFileSizes(sfPaths); sfTotal > 0 {
		return sfTotal
	}
	return statSumFileSizes(fallbackPaths)
}

func sumGGUFSplitSize(modelPath string, fallback int64) int64 {
	dir := filepath.Dir(modelPath)
	base := filepath.Base(modelPath)
	m := reGGUFSplitPart.FindStringSubmatch(base)
	if len(m) != 4 {
		return fallback
	}
	prefix := strings.ToLower(m[1])
	totalTag := m[3]
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fallback
	}
	var partPaths []string
	for _, ent := range entries {
		sm := reGGUFSplitPart.FindStringSubmatch(ent.Name())
		if len(sm) == 4 && strings.ToLower(sm[1]) == prefix && sm[3] == totalTag {
			partPaths = append(partPaths, filepath.Join(dir, ent.Name()))
		}
	}
	if sum := statSumFileSizes(partPaths); sum > 0 {
		return sum
	}
	return fallback
}

func stripGGUFBaseName(modelPath string) string {
	base := filepath.Base(modelPath)
	if m := reGGUFSplitPart.FindStringSubmatch(base); len(m) == 4 {
		return m[1]
	}
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func asPositiveInt64(raw any) (int64, bool) {
	f, ok := asFiniteFloat64(raw)
	if !ok || f <= 0 {
		return 0, false
	}
	return int64(f), true
}

type modelDirFacts struct {
	ModelName         string
	Arch              string
	ModelSizeBytes    int64
	IsMoE             bool
	HasRecurrentState bool
	HasPLETable       bool
	HasVision         bool
}

func inspectModelDirConfig(dirPath string) (modelDirFacts, error) {
	facts := modelDirFacts{
		ModelName:      filepath.Base(dirPath),
		ModelSizeBytes: sumDirectoryWeightSize(dirPath),
	}
	cfgPath := filepath.Join(dirPath, "config.json")
	cfgInfo, err := os.Stat(cfgPath)
	if err != nil {
		return modelDirFacts{}, fmt.Errorf("read model config.json: %w", err)
	}
	if cfgInfo.Size() > cliMaxConfigJSONBytes {
		return modelDirFacts{}, errors.New("model_config_too_large")
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return modelDirFacts{}, fmt.Errorf("read model config.json: %w", err)
	}
	var cfg map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&cfg); err != nil || cfg == nil {
		return modelDirFacts{}, fmt.Errorf("parse model config.json: %w", cmp.Or(err, errors.New("invalid json object")))
	}

	textCfg, _ := cfg["text_config"].(map[string]any)
	scopes := []map[string]any{cfg}
	if textCfg != nil {
		scopes = append(scopes, textCfg)
	}

	facts.Arch = firstStr(cfg, "model_type")
	if facts.Arch == "" && textCfg != nil {
		facts.Arch = firstStr(textCfg, "model_type")
	}
	if facts.Arch == "" {
		if archs, ok := cfg["architectures"].([]any); ok && len(archs) > 0 {
			facts.Arch = strings.TrimSpace(strOf(archs[0]))
		}
	}
	if name := firstStr(cfg, "name"); name != "" {
		facts.ModelName = name
	}

	if vc, ok := cfg["vision_config"].(map[string]any); ok && len(vc) > 0 {
		facts.HasVision = true
	}
	if vis, ok := cfg["visual"].(map[string]any); ok && len(vis) > 0 {
		facts.HasVision = true
	}
	if firstStr(cfg, "mm_projector_type", "vision_tower") != "" || cfg["image_token_id"] != nil {
		facts.HasVision = true
	}

	for _, sc := range scopes {
		for _, k := range []string{"num_local_experts", "num_experts", "n_routed_experts", "moe_num_experts", "expert_count"} {
			if n, ok := asPositiveInt64(sc[k]); ok && n > 0 {
				facts.IsMoE = true
			}
		}
		for _, k := range []string{"linear_num_key_heads", "linear_num_value_heads", "linear_conv_kernel_dim", "ssm_state_size", "mamba_d_state"} {
			if n, ok := asPositiveInt64(sc[k]); ok && n > 0 {
				facts.HasRecurrentState = true
			}
		}
		if lt, ok := sc["layer_types"].([]any); ok {
			for _, item := range lt {
				s := strings.ToLower(strings.TrimSpace(strOf(item)))
				if strings.Contains(s, "linear") || strings.Contains(s, "mamba") ||
					strings.Contains(s, "recurrent") || strings.Contains(s, "deltanet") ||
					strings.Contains(s, "ssm") || strings.Contains(s, "gla") {
					facts.HasRecurrentState = true
					break
				}
			}
		}
		for _, k := range []string{"hidden_size_per_layer_input", "vocab_size_per_layer_input", "ple_dim", "ple_vocab_size"} {
			if n, ok := asPositiveInt64(sc[k]); ok && n > 0 {
				facts.HasPLETable = true
			}
		}
		for _, k := range []string{"per_layer_embeddings", "per_layer_input"} {
			if v, exists := sc[k]; exists && v != nil {
				switch x := v.(type) {
				case bool:
					if x {
						facts.HasPLETable = true
					}
				case map[string]any:
					if len(x) > 0 {
						facts.HasPLETable = true
					}
				default:
					if n, ok := asPositiveInt64(v); ok && n > 0 {
						facts.HasPLETable = true
					}
				}
			}
		}
	}
	return facts, nil
}

func hasRecurrentArchMarker(arch, modelName, modelPath string) bool {
	combined := strings.ToLower(strings.Join([]string{arch, modelName, filepath.Base(modelPath)}, " "))
	normSlug := strings.Trim(reTokenSplit.ReplaceAllString(combined, "-"), "-")
	archLow := strings.ToLower(strings.TrimSpace(arch))
	for _, pat := range []string{
		"qwen3next", "qwen3-next", "qwen3-5", "qwen35", "qwen3-6", "qwen36",
		"qwen4", "deltanet", "mamba", "gla", "recurrent", "rwkv", "jamba", "lfm2", "nemotron-h",
	} {
		if strings.Contains(normSlug, pat) ||
			strings.Contains(archLow, strings.ReplaceAll(pat, "-", "_")) ||
			strings.Contains(archLow, strings.ReplaceAll(pat, "-", "")) {
			return true
		}
	}
	return false
}

// ---------- CLI Flag Merging & Overlay Helpers ----------

func hasAnyArgFlag(args []string, flags ...string) bool {
	for _, tok := range args {
		t := strings.TrimSpace(tok)
		for _, flag := range flags {
			if t == flag || strings.HasPrefix(t, flag+"=") {
				return true
			}
		}
	}
	return false
}

func isPathLikeOverlayValue(s string) bool {
	trimmed := strings.TrimSpace(s)
	return strings.ContainsAny(trimmed, `/\`) || strings.HasPrefix(trimmed, "~") || strings.Contains(trimmed, "..")
}

func isFlagToken(tok string) bool {
	t := strings.TrimSpace(tok)
	if !strings.HasPrefix(t, "-") || len(t) < 2 {
		return false
	}
	if t[1] >= '0' && t[1] <= '9' {
		return false
	}
	return true
}

func expandFlagAliases(flag string, aliasGroups [][]string) []string {
	for _, grp := range aliasGroups {
		if slices.Contains(grp, flag) {
			return grp
		}
	}
	return []string{flag}
}

func stripFlagAliases(args []string, flags []string, boolFlags map[string]bool) []string {
	flagSet := make(map[string]bool, len(flags))
	for _, f := range flags {
		flagSet[f] = true
	}
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		tok := args[i]
		key, _, hasEq := strings.Cut(tok, "=")
		if !flagSet[tok] && !(hasEq && flagSet[key]) {
			out = append(out, tok)
			continue
		}
		if hasEq || boolFlags[key] {
			continue
		}
		if i+1 < len(args) && !isFlagToken(args[i+1]) {
			i++
		}
	}
	return out
}

// mergeCLIFlags merges baseLaunchArgs with optional user extraArgs and candidate armArgs,
// deduplicating overridden flags (including short/long aliases) so each logical flag appears once.
func mergeCLIFlags(baseLaunchArgs, extraArgs []string, armArgs map[string]any, boolFlags map[string]bool, aliasGroups [][]string) []string {
	out := slices.Clone(baseLaunchArgs)
	applyPair := func(flag, val string, hasVal bool) {
		aliases := expandFlagAliases(flag, aliasGroups)
		out = stripFlagAliases(out, aliases, boolFlags)
		if hasVal {
			out = append(out, flag, val)
		} else {
			out = append(out, flag)
		}
	}
	for i := 0; i < len(extraArgs); i++ {
		tok := strings.TrimSpace(extraArgs[i])
		if tok == "" {
			continue
		}
		if flag, inline, hasEq := strings.Cut(tok, "="); hasEq && isFlagToken(flag) {
			applyPair(flag, inline, true)
			continue
		}
		if isFlagToken(tok) {
			if boolFlags[tok] {
				applyPair(tok, "", false)
				continue
			}
			if i+1 < len(extraArgs) && !isFlagToken(extraArgs[i+1]) {
				applyPair(tok, extraArgs[i+1], true)
				i++
				continue
			}
			applyPair(tok, "", false)
			continue
		}
		out = append(out, tok)
	}
	if len(armArgs) > 0 {
		for _, flag := range slices.Sorted(maps.Keys(armArgs)) {
			val := armArgs[flag]
			aliases := expandFlagAliases(flag, aliasGroups)
			switch v := val.(type) {
			case nil:
				out = stripFlagAliases(out, aliases, boolFlags)
			case bool:
				out = stripFlagAliases(out, aliases, boolFlags)
				if v {
					out = append(out, flag)
				}
			default:
				cli := OverlayArgsToCLI(map[string]any{flag: val})
				if len(cli) == 2 {
					applyPair(cli[0], cli[1], true)
				} else if len(cli) == 1 {
					applyPair(cli[0], "", false)
				}
			}
		}
	}
	return out
}
