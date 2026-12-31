package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/fileio"
	"inferyard/internal/tuning"
)

const (
	tuneCLIBaseSpec      = "engine/engine-dir@ installation@ model!@ draft-model@ context:i=8192 plan:b+ mode{quick|thorough}=quick goal~=speed use{chat|coding}=chat allow-lossy:b+ allow-unsafe-model:b+ minutes:f=0 boot-timeout:i=0 washout-min-seconds:f=-1 washout-max-seconds:f=-1 washout-temp-tolerance:f=-1 no-washout:b+ out@ json:b+"
	tuneCLISmallDiffFlag = " allow-small-differences:b+"
)

var (
	cliTunePlanFn = tuning.PlanCLITune
	cliTuneRunFn  = tuning.RunCLITune
)

func handleTuneCLIFamily(family string) func([]string) int {
	return func(args []string) int {
		return handleTuneCLI(family, args, cliTunePlanFn, cliTuneRunFn)
	}
}

func handleTuneCLI(
	family string,
	args []string,
	planFn func(context.Context, tuning.CLITuneRequest) (tuning.AutoTunePlan, error),
	runFn func(context.Context, tuning.CLITuneRequest, func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error),
) int {
	fam := engine.CanonicalID(family)
	autoSpec, ok := tuning.AutoTuneSpecFor(fam)
	if !ok || !autoSpec.Supported || autoSpec.UsesOverlayConfig {
		_, _ = fmt.Fprintf(os.Stderr, "CLI auto-tune is not supported for engine %q.\n", family)
		return exitBlocked
	}
	displayName := cmp.Or(engine.DisplayName(fam), fam)
	famSlug := strings.ReplaceAll(fam, "-", "_")
	cmd := "tune " + fam

	spec := tuneCLIBaseSpec
	if autoSpec.SupportsAllowSmallDiffs {
		spec += tuneCLISmallDiffFlag
	}

	a, code := parseOpts(cmd, args, spec)
	if code >= 0 {
		return code
	}
	goal := strings.ToLower(cmp.Or(a.s("goal"), "speed"))
	washMin, washMax, washTemp := a.fp("washout-min-seconds"), a.fp("washout-max-seconds"), a.fp("washout-temp-tolerance")
	if c := checkArgs(cmd,
		argCheck{a.has("engine") && a.has("installation"), "specify only one of --engine/--engine-dir or --installation"},
		argCheck{a.has("context") && a.i("context") <= 0, "--context must be a positive integer"},
		argCheck{goal != "speed" && goal != "room", "invalid --goal: use speed or room"},
		argCheck{math.IsNaN(a.f("minutes")) || math.IsInf(a.f("minutes"), 0) || a.f("minutes") < 0, "--minutes must be a non-negative finite number"},
		argCheck{a.i("boot-timeout") < 0, "--boot-timeout must be a non-negative integer"},
		argCheck{washMin != nil && (math.IsNaN(*washMin) || math.IsInf(*washMin, 0) || *washMin < 0), "--washout-min-seconds must be a non-negative finite number"},
		argCheck{washMax != nil && (math.IsNaN(*washMax) || math.IsInf(*washMax, 0) || *washMax < 0), "--washout-max-seconds must be a non-negative finite number"},
		argCheck{washTemp != nil && (math.IsNaN(*washTemp) || math.IsInf(*washTemp, 0) || *washTemp <= 0), "--washout-temp-tolerance must be a positive finite number"},
		argCheck{washMin != nil && washMax != nil && *washMax > 0 && *washMax < *washMin, "--washout-max-seconds must be >= --washout-min-seconds"},
	); c >= 0 {
		return c
	}

	modelPath := a.s("model")
	if _, err := os.Stat(modelPath); err != nil {
		if a.b("json") {
			return emitFailure(cmd, exitBlocked, "blocked", "model_not_found", err.Error(), map[string]any{"reason": "model_not_found", "detail": err.Error()})
		}
		_, _ = fmt.Fprintf(os.Stderr, "Model path not found: %v\n", err)
		return exitBlocked
	}

	ctx, stop := termCtx()
	defer stop()

	engineRef := cmp.Or(a.s("installation"), a.s("engine"))
	inst, instPath, err := resolveCLITuneInstallation(ctx, fam, engineRef)
	if err != nil {
		if !a.b("plan") || engineRef != "" {
			errCode := famSlug + "_engine_not_found"
			if a.b("json") {
				return emitFailure(cmd, exitBlocked, "blocked", errCode, err.Error(), map[string]any{"reason": errCode, "detail": err.Error()})
			}
			_, _ = fmt.Fprintf(os.Stderr, "%s engine not found: %v\nHint: install %s or pass `--engine <path>` / `--installation <installation.json>`.\n", displayName, err, displayName)
			return exitBlocked
		}
		inst = map[string]any{}
	}

	ctxSize := a.i("context")
	if ctxSize <= 0 {
		ctxSize = 8192
	}
	if ts, ok := engine.TuningSpecOf(fam); ok && ts.SweepMaxContextSize > 0 && int64(ctxSize) > ts.SweepMaxContextSize {
		ctxSize = int(ts.SweepMaxContextSize)
	}
	servedModel := strings.TrimSuffix(filepath.Base(modelPath), filepath.Ext(modelPath))

	var baseExtraArgs []string
	if dm := strings.TrimSpace(a.s("draft-model")); dm != "" {
		baseExtraArgs = append(baseExtraArgs, "--draft-model", dm)
	}

	allowSmallDiffs := false
	if autoSpec.SupportsAllowSmallDiffs {
		allowSmallDiffs = a.b("allow-small-differences")
	}

	tuneReq := tuning.CLITuneRequest{
		Family:        fam,
		Executable:    stringField(inst, "executable"),
		WorkingDir:    stringField(inst, "working_directory"),
		ModelPath:     modelPath,
		ServedModel:   servedModel,
		ContextSize:   ctxSize,
		BaseExtraArgs: baseExtraArgs,
		Options: tuning.AutoTuneOptions{
			Mode:                  a.s("mode"),
			Goal:                  goal,
			Use:                   a.s("use"),
			AllowSmallDifferences: allowSmallDiffs,
			AllowLossy:            a.b("allow-lossy"),
			AllowUnsafeModel:      a.b("allow-unsafe-model"),
			Minutes:               a.f("minutes"),
			BootTimeoutSeconds:    a.i("boot-timeout"),
			WashoutMinSeconds:     washMin,
			WashoutMaxSeconds:     washMax,
			WashoutTempToleranceC: washTemp,
			NoWashout:             a.b("no-washout"),
		},
	}

	if a.b("plan") {
		plan, pErr := planFn(ctx, tuneReq)
		if pErr != nil {
			if errors.Is(pErr, context.Canceled) {
				return emitCancelled(cmd)
			}
			if a.b("json") {
				return emitFailure(cmd, exitError, "error", famSlug+"_tune_plan_failed", pErr.Error(), map[string]any{"detail": pErr.Error()})
			}
			_, _ = fmt.Fprintf(os.Stderr, "%s tune plan failed: %v\n", displayName, pErr)
			return exitError
		}
		if a.b("json") {
			return emitOK(cmd, pick(plan.Supported, "planned", "unsupported"), map[string]any{
				"engine":       fam,
				"model":        cmp.Or(plan.Model, servedModel),
				"model_path":   modelPath,
				"context_size": ctxSize,
				"plan":         plan,
			})
		}
		printCLITunePlanHuman(os.Stdout, fam, displayName, modelPath, cmp.Or(plan.Model, servedModel), plan, engineRef)
		return exitOK
	}

	var onProgress func(tuning.AutoTuneProgress)
	if !a.b("json") {
		onProgress = func(p tuning.AutoTuneProgress) {
			printAutoTuneProgress(os.Stderr, p)
		}
	}
	res, rErr := runFn(ctx, tuneReq, onProgress)
	if rErr != nil {
		if code, handled := emitTuneSecurityError(cmd, a.b("json"), rErr); handled {
			return code
		}
		if a.b("json") {
			return emitFailure(cmd, exitError, "error", cmp.Or(res.ErrorCode, famSlug+"_tune_failed"), rErr.Error(), map[string]any{"detail": rErr.Error()})
		}
		_, _ = fmt.Fprintf(os.Stderr, "%s auto-tune failed: %v\n", displayName, rErr)
		return exitError
	}
	if res.Outcome == "cancelled" {
		if a.b("json") {
			return emitCancelled(cmd)
		}
		_, _ = fmt.Fprintf(os.Stderr, "%s auto-tune cancelled.\n", displayName)
		return exitInterrupted
	}
	if !res.Supported || res.Outcome == "unsupported" {
		if a.b("json") {
			return emitOK(cmd, "unsupported", map[string]any{
				"engine": fam,
				"model":  servedModel,
				"result": res,
			})
		}
		_, _ = fmt.Fprintf(os.Stdout, "%s auto-tune is not applicable for %s.\nReason: %s\n",
			displayName,
			cmp.Or(servedModel, filepath.Base(modelPath)),
			cmp.Or(res.Message, "unsupported on this host/model"))
		return exitOK
	}

	cliArgs := tuning.OverlayArgsToCLI(res.Overlay.Args)
	writtenPath := ""
	if a.has("out") {
		outPath := a.s("out")
		artifact := map[string]any{
			"schema_version": 1,
			"engine":         fam,
			"source":         cmp.Or(res.Overlay.Source, autoSpec.SourceID),
			"model":          servedModel,
			"model_path":     modelPath,
			"context_size":   ctxSize,
			"outcome":        res.Outcome,
			"cli_args":       cliArgs,
			"overlay":        res.Overlay,
			"result":         res,
		}
		raw, mErr := json.MarshalIndent(artifact, "", "  ")
		if mErr != nil {
			return emitIOError(cmd, mErr)
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return emitIOError(cmd, err)
		}
		if err := os.WriteFile(outPath, append(raw, '\n'), 0o600); err != nil {
			return emitIOError(cmd, err)
		}
		writtenPath = outPath
	}

	if a.b("json") {
		return emitOK(cmd, res.Outcome, map[string]any{
			"engine":       fam,
			"model":        servedModel,
			"model_path":   modelPath,
			"context_size": ctxSize,
			"cli_args":     cliArgs,
			"tuned_output": strPtrIf(writtenPath),
			"result":       res,
			"overlay":      res.Overlay,
			"executable":   strPtrIf(stringField(inst, "executable")),
			"installation": strPtrIf(instPath),
		})
	}
	printCLITuneResultHuman(os.Stdout, fam, displayName, servedModel, res, cliArgs, baseExtraArgs, writtenPath)
	return exitOK
}

func resolveCLITuneInstallation(ctx context.Context, targetFamily, engineRef string) (map[string]any, string, error) {
	targetFam := engine.CanonicalID(targetFamily)
	displayName := cmp.Or(engine.DisplayName(targetFam), targetFam)
	upd, _ := engine.UpdateSpecOf(targetFam)

	matchesFamily := func(fam string) bool {
		return engine.CanonicalID(fam) == targetFam
	}

	if engineRef != "" {
		instPath := engineRef
		if fileio.IsDir(engineRef) && fileio.IsRegularFile(filepath.Join(engineRef, "installation.json")) {
			instPath = filepath.Join(engineRef, "installation.json")
		}
		if fileio.IsRegularFile(instPath) && strings.EqualFold(filepath.Base(instPath), "installation.json") {
			inst, err := engines.ReadInstallation(instPath)
			if err != nil {
				return nil, "", err
			}
			if !matchesFamily(stringField(inst, "family")) {
				return nil, "", fmt.Errorf("installation family %q does not match %s", stringField(inst, "family"), displayName)
			}
			return inst, instPath, nil
		}
		if fileio.IsRegularFile(engineRef) && upd.Strategy == engine.UpdateStrategyDirectBinary {
			if fam, ok := engine.InferFamilyFromBinary(engineRef); ok && fam == targetFam {
				return map[string]any{
					"family":            targetFam,
					"executable":        engineRef,
					"working_directory": filepath.Dir(engineRef),
					"environment":       map[string]any{},
				}, "", nil
			}
		}

		resolvedRef := engineRef
		if eval, eErr := filepath.EvalSymlinks(engineRef); eErr == nil && eval != "" {
			resolvedRef = eval
		}
		if fileio.IsDir(resolvedRef) && upd.Strategy == engine.UpdateStrategyDirectBinary {
			if det, ok := engine.DetectionOf(targetFam); ok {
				for _, binName := range det.ServeBinaryNames {
					for _, cand := range []string{filepath.Join(resolvedRef, binName), filepath.Join(resolvedRef, "bin", binName)} {
						if fileio.IsRegularFile(cand) {
							return map[string]any{
								"family":            targetFam,
								"executable":        cand,
								"working_directory": resolvedRef,
								"environment":       map[string]any{},
							}, "", nil
						}
					}
				}
			}
		}

		execRes, err := engines.Detect(ctx, engines.DetectOptions{ExtraPaths: []string{resolvedRef}})
		if err == nil && execRes != nil && execRes.Result != nil {
			for _, c := range execRes.Result.Candidates {
				if matchesFamily(c.Family) &&
					(isSubpath(c.WorkingDirectory, engineRef) || isSubpath(engineRef, c.WorkingDirectory) ||
						isSubpath(c.WorkingDirectory, resolvedRef) || isSubpath(resolvedRef, c.WorkingDirectory) ||
						isSubpath(c.Executable, engineRef) || isSubpath(c.Executable, resolvedRef) ||
						c.Executable == engineRef || c.Executable == resolvedRef) {
					return detectedEngineToInstMap(c), "", nil
				}
			}
		}
		if fileio.IsRegularFile(engineRef) && upd.Strategy == engine.UpdateStrategyManagedVenv && isPythonExecBase(filepath.Base(engineRef)) {
			return map[string]any{
				"family":            targetFam,
				"executable":        engineRef,
				"working_directory": filepath.Dir(engineRef),
				"environment":       map[string]any{},
			}, "", nil
		}
		return nil, "", fmt.Errorf("no %s installation found under %s", displayName, engineRef)
	}

	execRes, err := engines.Detect(ctx, engines.DetectOptions{})
	if err != nil || execRes == nil || execRes.Result == nil {
		return nil, "", errors.New("engine auto-detection failed")
	}
	for i := range execRes.Result.Candidates {
		c := &execRes.Result.Candidates[i]
		if matchesFamily(c.Family) {
			return detectedEngineToInstMap(*c), "", nil
		}
	}
	return nil, "", fmt.Errorf("no %s engine detected", displayName)
}

func isPythonExecBase(base string) bool {
	low := strings.ToLower(strings.TrimSpace(base))
	return low == "python" || low == "python3" || low == "python.exe" || low == "python3.exe" || strings.HasPrefix(low, "python3.")
}

func printCLITunePlanHuman(w io.Writer, fam, displayName, modelArg, modelName string, plan tuning.AutoTunePlan, engineRef string) {
	label := cmp.Or(plan.Model, modelName, filepath.Base(modelArg))
	if !plan.Supported {
		_, _ = fmt.Fprintf(w, "%s auto-tune is not applicable for %s.\nReason: %s\n", displayName, label, cmp.Or(plan.UnsupportedReason, "unsupported on this host/model"))
		return
	}
	_, _ = fmt.Fprintf(w, "%s Auto-Tune Plan: %s\n", displayName, label)
	_, _ = fmt.Fprintf(w, "  Mode: %s | Goal: %s | Use: %s", cmp.Or(plan.Mode, "quick"), cmp.Or(plan.Goal, "speed"), cmp.Or(plan.Use, "chat"))
	if plan.EstimatedMinutes != nil && *plan.EstimatedMinutes > 0 {
		_, _ = fmt.Fprintf(w, " | Est: %.1f min", *plan.EstimatedMinutes)
	}
	_, _ = fmt.Fprintln(w)
	if len(plan.Try) == 0 {
		_, _ = fmt.Fprintln(w, "No candidate knobs eligible under current options.")
	} else {
		_, _ = fmt.Fprintf(w, "\nPlanned arms (%d):\n", len(plan.Try))
		for _, arm := range plan.Try {
			line := "  - " + cmp.Or(arm.Name, arm.Knob)
			if arm.AnswerClass != "" {
				line += " [" + arm.AnswerClass + "]"
			}
			if arm.Description != "" {
				line += ": " + arm.Description
			}
			_, _ = fmt.Fprintln(w, line)
		}
	}
	if len(plan.Skipped) > 0 {
		_, _ = fmt.Fprintf(w, "\nSkipped (%d):\n", len(plan.Skipped))
		for _, sk := range plan.Skipped {
			_, _ = fmt.Fprintf(w, "  - %s: %s\n", sk.Name, cmp.Or(sk.Reason, "skipped"))
		}
	}
	cmdLine := fmt.Sprintf("inferyard tune %s --model %q", fam, modelArg)
	if engineRef != "" {
		cmdLine += fmt.Sprintf(" --engine %q", engineRef)
	}
	_, _ = fmt.Fprintf(w, "\nRun tuning:\n  %s\n", cmdLine)
}

func printCLITuneResultHuman(w io.Writer, fam, displayName, modelName string, res tuning.AutoTuneResult, cliArgs, baseExtraArgs []string, writtenPath string) {
	_, _ = fmt.Fprintf(w, "\n%s Auto-Tune Summary (%s): %s\n", displayName, cmp.Or(modelName, "model"), res.Outcome)
	if res.BaseDecodeTokS != nil && res.ChosenDecodeTokS != nil {
		_, _ = fmt.Fprintf(w, "  Decode speed: %.2f -> %.2f tok/s", *res.BaseDecodeTokS, *res.ChosenDecodeTokS)
		if res.GainPct != nil {
			_, _ = fmt.Fprintf(w, " (%+.1f%%)", *res.GainPct)
		}
		_, _ = fmt.Fprintln(w)
	} else if res.GainPct != nil {
		_, _ = fmt.Fprintf(w, "  Gain: %+.1f%%\n", *res.GainPct)
	}
	if res.Pairs > 0 {
		_, _ = fmt.Fprintf(w, "  Measured pairs: %d/%d faster\n", res.FasterPairs, res.Pairs)
	}
	if res.Outcome == tuning.VerdictLeaning && strings.TrimSpace(res.Message) != "" {
		_, _ = fmt.Fprintf(w, "  Note: %s\n", strings.TrimSpace(res.Message))
	}
	if res.AnswerClass != "" {
		_, _ = fmt.Fprintf(w, "  Answer class: %s", res.AnswerClass)
		if res.AnswerNotice != "" {
			_, _ = fmt.Fprintf(w, " (%s)", res.AnswerNotice)
		}
		_, _ = fmt.Fprintln(w)
	}
	if len(res.Overlay.Args) > 0 {
		keys := make([]string, 0, len(res.Overlay.Args))
		for k := range res.Overlay.Args {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%v", k, res.Overlay.Args[k]))
		}
		_, _ = fmt.Fprintf(w, "  Tuned flags: %s\n", strings.Join(parts, ", "))
	}
	if len(cliArgs) > 0 {
		_, _ = fmt.Fprintf(w, "  CLI args: %s\n", strings.Join(cliArgs, " "))
	}
	if writtenPath != "" {
		_, _ = fmt.Fprintf(w, "\nWrote %s tune result:\n  %s\n", displayName, writtenPath)
	}
	if len(cliArgs) > 0 {
		allArgs := append(append([]string(nil), baseExtraArgs...), cliArgs...)
		launchHint := displayName
		if det, ok := engine.DetectionOf(fam); ok && len(det.CommandPreviewPrefix) > 0 {
			launchHint = strings.Join(det.CommandPreviewPrefix, " ")
		}
		_, _ = fmt.Fprintf(w, "\nNext steps:\n  Pass these flags to `%s`: %s\n", launchHint, strings.Join(allArgs, " "))
	}
}
