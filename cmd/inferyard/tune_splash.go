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

const tuneSplashSpec = "engine/engine-dir@ installation@ model!@ draft-model@ context:i=8192 plan:b+ mode{quick|thorough}=quick goal~=speed use{chat|coding}=chat allow-small-differences:b+ allow-lossy:b+ minutes:f=0 boot-timeout:i=0 out@ json:b+"

// Test-injectable hooks for deterministic CLI unit tests.
var (
	splashTunePlanFn = tuning.PlanSplashTune
	splashTuneRunFn  = tuning.RunSplashTune
)

func handleTuneSplash(args []string) int {
	const cmd = "tune splash"
	a, code := parseOpts(cmd, args, tuneSplashSpec)
	if code >= 0 {
		return code
	}
	goal := strings.ToLower(cmp.Or(a.s("goal"), "speed"))
	if c := checkArgs(cmd,
		argCheck{a.has("engine") && a.has("installation"), "specify only one of --engine/--engine-dir or --installation"},
		argCheck{a.has("context") && a.i("context") <= 0, "--context must be a positive integer"},
		argCheck{goal != "speed" && goal != "room" && !tuneGoalRoomRe.MatchString(goal), "invalid --goal: use speed, room, or room:<MiB>"},
		argCheck{math.IsNaN(a.f("minutes")) || math.IsInf(a.f("minutes"), 0) || a.f("minutes") < 0, "--minutes must be a non-negative finite number"},
		argCheck{a.i("boot-timeout") < 0, "--boot-timeout must be a non-negative integer"},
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
	inst, instPath, err := resolveSplashAutoTuneInstallation(ctx, engineRef)
	if err != nil {
		// Dry-run --plan inspects model + host hardware without booting Splash when no explicit engine ref failed.
		if !a.b("plan") || engineRef != "" {
			if a.b("json") {
				return emitFailure(cmd, exitBlocked, "blocked", "splash_engine_not_found", err.Error(), map[string]any{"reason": "splash_engine_not_found", "detail": err.Error()})
			}
			_, _ = fmt.Fprintf(os.Stderr, "Splash engine not found: %v\nHint: install Splash or pass `--engine <path>` / `--installation <installation.json>`.\n", err)
			return exitBlocked
		}
		inst = map[string]any{}
	}

	ctxSize := a.i("context")
	if ctxSize <= 0 {
		ctxSize = 8192
	}
	servedModel := strings.TrimSuffix(filepath.Base(modelPath), filepath.Ext(modelPath))

	var baseExtraArgs []string
	if dm := strings.TrimSpace(a.s("draft-model")); dm != "" {
		baseExtraArgs = append(baseExtraArgs, "--draft-model", dm)
	}

	tuneReq := tuning.SplashTuneRequest{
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
			AllowSmallDifferences: a.b("allow-small-differences"),
			AllowLossy:            a.b("allow-lossy"),
			Minutes:               a.f("minutes"),
			BootTimeoutSeconds:    a.i("boot-timeout"),
		},
	}

	if a.b("plan") {
		plan, pErr := splashTunePlanFn(ctx, tuneReq)
		if pErr != nil {
			if errors.Is(pErr, context.Canceled) {
				return emitCancelled(cmd)
			}
			if a.b("json") {
				return emitFailure(cmd, exitError, "error", "splash_tune_plan_failed", pErr.Error(), map[string]any{"detail": pErr.Error()})
			}
			_, _ = fmt.Fprintf(os.Stderr, "Splash tune plan failed: %v\n", pErr)
			return exitError
		}
		if a.b("json") {
			return emitOK(cmd, pick(plan.Supported, "planned", "unsupported"), map[string]any{
				"model":        cmp.Or(plan.Model, servedModel),
				"model_path":   modelPath,
				"context_size": ctxSize,
				"plan":         plan,
			})
		}
		printSplashTunePlanHuman(os.Stdout, modelPath, cmp.Or(plan.Model, servedModel), plan, engineRef)
		return exitOK
	}

	var onProgress func(tuning.AutoTuneProgress)
	if !a.b("json") {
		onProgress = func(p tuning.AutoTuneProgress) {
			printAutoTuneProgress(os.Stderr, p)
		}
	}
	res, rErr := splashTuneRunFn(ctx, tuneReq, onProgress)
	if rErr != nil {
		if a.b("json") {
			return emitFailure(cmd, exitError, "error", "splash_tune_failed", rErr.Error(), map[string]any{"detail": rErr.Error()})
		}
		_, _ = fmt.Fprintf(os.Stderr, "Splash auto-tune failed: %v\n", rErr)
		return exitError
	}
	if res.Outcome == "cancelled" {
		if a.b("json") {
			return emitCancelled(cmd)
		}
		_, _ = fmt.Fprintln(os.Stderr, "Splash auto-tune cancelled.")
		return exitInterrupted
	}
	if !res.Supported || res.Outcome == "unsupported" {
		if a.b("json") {
			return emitOK(cmd, "unsupported", map[string]any{
				"model":  servedModel,
				"result": res,
			})
		}
		_, _ = fmt.Fprintf(os.Stdout, "Splash auto-tune is not applicable for %s.\nReason: %s\n",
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
			"source":         cmp.Or(res.Overlay.Source, "splash_auto"),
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
	printSplashTuneResultHuman(os.Stdout, servedModel, modelPath, ctxSize, res, cliArgs, baseExtraArgs, writtenPath, instPath, stringField(inst, "executable"))
	return exitOK
}

func resolveSplashAutoTuneInstallation(ctx context.Context, engineRef string) (map[string]any, string, error) {
	isCLIFlagAutoTune := func(fam string) bool {
		spec, ok := engine.AutoTuneSpecOf(fam)
		return ok && spec.Supported && !spec.UsesOverlayConfig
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
			if !isCLIFlagAutoTune(stringField(inst, "family")) {
				return nil, "", errors.New("installation does not support Splash CLI auto-tune")
			}
			return inst, instPath, nil
		}
		if fileio.IsRegularFile(engineRef) {
			if fam, ok := engine.InferFamilyFromBinary(engineRef); ok && isCLIFlagAutoTune(fam) {
				return map[string]any{
					"family":            fam,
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
		if fileio.IsDir(resolvedRef) {
			for _, drv := range engine.All() {
				fam := drv.ID()
				if !isCLIFlagAutoTune(fam) {
					continue
				}
				det, ok := engine.DetectionOf(fam)
				if !ok {
					continue
				}
				for _, binName := range det.ServeBinaryNames {
					for _, cand := range []string{filepath.Join(resolvedRef, binName), filepath.Join(resolvedRef, "bin", binName)} {
						if fileio.IsRegularFile(cand) {
							return map[string]any{
								"family":            fam,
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
		if err != nil || execRes == nil || execRes.Result == nil {
			return nil, "", errors.New("unable to inspect --engine / --engine-dir")
		}
		for _, c := range execRes.Result.Candidates {
			if isCLIFlagAutoTune(c.Family) &&
				(isSubpath(c.WorkingDirectory, engineRef) || isSubpath(engineRef, c.WorkingDirectory) ||
					isSubpath(c.WorkingDirectory, resolvedRef) || isSubpath(resolvedRef, c.WorkingDirectory) ||
					isSubpath(c.Executable, engineRef) || isSubpath(c.Executable, resolvedRef) ||
					c.Executable == engineRef || c.Executable == resolvedRef) {
				return detectedEngineToInstMap(c), "", nil
			}
		}
		return nil, "", fmt.Errorf("no Splash installation found under %s", engineRef)
	}

	execRes, err := engines.Detect(ctx, engines.DetectOptions{})
	if err != nil || execRes == nil || execRes.Result == nil {
		return nil, "", errors.New("engine auto-detection failed")
	}
	for i := range execRes.Result.Candidates {
		c := &execRes.Result.Candidates[i]
		if isCLIFlagAutoTune(c.Family) {
			return detectedEngineToInstMap(*c), "", nil
		}
	}
	return nil, "", errors.New("no Splash engine detected")
}

func printSplashTunePlanHuman(w io.Writer, modelArg, modelName string, plan tuning.AutoTunePlan, engineRef string) {
	label := cmp.Or(plan.Model, modelName, filepath.Base(modelArg))
	if !plan.Supported {
		_, _ = fmt.Fprintf(w, "Splash auto-tune is not applicable for %s.\nReason: %s\n", label, cmp.Or(plan.UnsupportedReason, "unsupported on this host/model"))
		return
	}
	_, _ = fmt.Fprintf(w, "Splash Auto-Tune Plan: %s\n", label)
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
	cmdLine := fmt.Sprintf("inferyard tune splash --model %q", modelArg)
	if engineRef != "" {
		cmdLine += fmt.Sprintf(" --engine %q", engineRef)
	}
	_, _ = fmt.Fprintf(w, "\nRun tuning:\n  %s\n", cmdLine)
}

func printSplashTuneResultHuman(w io.Writer, modelName, modelPath string, ctxSize int, res tuning.AutoTuneResult, cliArgs, baseExtraArgs []string, writtenPath, instPath, exePath string) {
	_, _ = fmt.Fprintf(w, "\nSplash Auto-Tune Summary (%s): %s\n", cmp.Or(modelName, "model"), res.Outcome)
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
		_, _ = fmt.Fprintf(w, "\nWrote Splash tune result:\n  %s\n", writtenPath)
	}
	engineFlag, engineTarget := "--engine", exePath
	if instPath != "" {
		engineFlag, engineTarget = "--installation", instPath
	}
	if len(cliArgs) > 0 && engineTarget != "" {
		var extraFlags []string
		for _, tok := range append(append([]string(nil), baseExtraArgs...), cliArgs...) {
			extraFlags = append(extraFlags, fmt.Sprintf("--extra-arg %q", tok))
		}
		_, _ = fmt.Fprintf(w, "\nNext steps (formal benchmark):\n  inferyard config create %s %q --model %q --context-size %d %s --bundle zh-core --results ./results --out ./bench-cand\n",
			engineFlag, engineTarget, modelPath, max(ctxSize, 8192), strings.Join(extraFlags, " "))
	}
}
