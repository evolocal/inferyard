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
	"regexp"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/fileio"
	"inferyard/internal/preparation"
	"inferyard/internal/tuning"
)

const tuneStrataSpec = "engine-dir@ model!@ context:i plan:b+ mode{quick|thorough}=quick goal~=speed leave-ram:i=0 use{chat|coding}=chat concurrency:i=1 allow-small-differences:b+ allow-not-repeatable:b+ minutes:f=0 no-quiet-check:b+ out@ json:b+"

var (
	tuneGoalRoomRe = regexp.MustCompile(`^room:[1-9][0-9]{0,7}$`)
	tuneSlugRe     = regexp.MustCompile(`[^a-z0-9]+`)
)

func init() {
	registerCmds(map[string]func([]string) int{
		"tune": sub("tune", "strata", map[string]func([]string) int{
			"strata": handleTuneStrata,
		}),
	})
}

func handleTuneStrata(args []string) int {
	const cmd = "tune strata"
	a, code := parseOpts(cmd, args, tuneStrataSpec)
	if code >= 0 {
		return code
	}
	goal := cmp.Or(a.s("goal"), "speed")
	if c := checkArgs(cmd,
		argCheck{a.has("context") && a.i("context") <= 0, "--context must be a positive integer"},
		argCheck{goal != "speed" && goal != "room" && !tuneGoalRoomRe.MatchString(goal), "invalid --goal: use speed, room, or room:<MiB>"},
		argCheck{a.i("leave-ram") < 0 || a.i("leave-ram") > 50, "--leave-ram must be between 0 and 50"},
		argCheck{a.i("concurrency") < 1 || a.i("concurrency") > 8, "--concurrency must be between 1 and 8"},
		argCheck{math.IsNaN(a.f("minutes")) || math.IsInf(a.f("minutes"), 0) || a.f("minutes") < 0, "--minutes must be a non-negative finite number"},
	); c >= 0 {
		return c
	}

	ctx, stop := termCtx()
	defer stop()

	inst, instPath, err := resolveNativeAutoTuneInstallation(ctx, a.s("engine-dir"))
	if err != nil {
		if a.b("json") {
			return emitFailure(cmd, exitBlocked, "blocked", "strata_engine_not_found", err.Error(), map[string]any{"reason": "strata_engine_not_found", "detail": err.Error()})
		}
		_, _ = fmt.Fprintf(os.Stderr, "Strata engine not found: %v\nHint: install Strata via `inferyard engine prepare-strata` or pass `--engine-dir <path>`.\n", err)
		return exitBlocked
	}

	prepDir, err := os.MkdirTemp("", "inferyard-tune-base-*")
	if err != nil {
		return emitIOError(cmd, err)
	}
	defer func() { _ = os.RemoveAll(prepDir) }()

	resolved, err := preparation.ResolveStrataModel(preparation.PolystrataResolveOptions{
		Ctx:           ctx,
		Installation:  inst,
		ModelInput:    a.s("model"),
		OutDir:        prepDir,
		ContextSize:   a.ip("context"),
		IncludeVision: preparation.BoolPtr(false),
	})
	if err != nil {
		if a.b("json") {
			return emitCmdError(cmd, err, cmdErrCfg{ctx: ctx, label: "Strata model resolution failed"})
		}
		_, _ = fmt.Fprintf(os.Stderr, "Failed to resolve Strata model %q: %v\n", a.s("model"), err)
		return exitBlocked
	}
	baseCfgPath := resolved.ConfigPath
	if resolved.DerivedConfig != nil {
		baseCfgPath = filepath.Join(prepDir, "strata-base.json")
		raw, mErr := json.MarshalIndent(resolved.DerivedConfig, "", "  ")
		if mErr != nil || os.WriteFile(baseCfgPath, append(raw, '\n'), 0o600) != nil {
			return emitIOFailure(cmd, "failed to stage base strata config")
		}
	}

	tuneOpts := tuning.StrataTuneOptions{
		Mode:                  a.s("mode"),
		Goal:                  goal,
		LeaveRAM:              a.i("leave-ram"),
		Use:                   a.s("use"),
		Concurrency:           a.i("concurrency"),
		AllowSmallDifferences: a.b("allow-small-differences"),
		AllowNotRepeatable:    a.b("allow-not-repeatable"),
		Minutes:               a.f("minutes"),
		NoQuietCheck:          a.b("no-quiet-check"),
	}

	if a.b("plan") {
		plan, pErr := tuning.PlanStrataTune(ctx, inst, baseCfgPath, tuneOpts)
		if pErr != nil {
			if errors.Is(pErr, context.Canceled) {
				return emitCancelled(cmd)
			}
			if a.b("json") {
				return emitFailure(cmd, exitError, "error", "strata_tune_plan_failed", pErr.Error(), map[string]any{"detail": pErr.Error()})
			}
			_, _ = fmt.Fprintf(os.Stderr, "Strata tune plan failed: %v\n", pErr)
			return exitError
		}
		if a.b("json") {
			return emitOK(cmd, pick(plan.Supported, "planned", "unsupported"), map[string]any{
				"model": resolved.ServedModel, "base_config": baseCfgPath, "plan": plan,
			})
		}
		printStrataTunePlanHuman(os.Stdout, a.s("model"), resolved.ServedModel, plan, a.s("engine-dir"))
		return exitOK
	}

	var onProgress func(tuning.StrataTuneProgress)
	if !a.b("json") {
		onProgress = func(p tuning.StrataTuneProgress) {
			printStrataTuneProgress(os.Stderr, p)
		}
	}
	res, rErr := tuning.RunStrataTune(ctx, inst, baseCfgPath, tuneOpts, onProgress)
	if rErr != nil {
		if a.b("json") {
			return emitFailure(cmd, exitError, "error", "strata_tune_failed", rErr.Error(), map[string]any{"detail": rErr.Error()})
		}
		_, _ = fmt.Fprintf(os.Stderr, "Strata auto-tune failed: %v\n", rErr)
		return exitError
	}
	if res.Outcome == "cancelled" {
		if a.b("json") {
			return emitCancelled(cmd)
		}
		_, _ = fmt.Fprintln(os.Stderr, "Strata auto-tune cancelled.")
		return exitInterrupted
	}
	if !res.Supported || res.Outcome == "unsupported" {
		if a.b("json") {
			return emitOK(cmd, "unsupported", map[string]any{
				"model": resolved.ServedModel, "result": res,
			})
		}
		_, _ = fmt.Fprintf(os.Stdout, "Strata auto-tune is not applicable for %s.\nReason: %s\n",
			cmp.Or(resolved.ServedModel, filepath.Base(a.s("model"))),
			cmp.Or(res.Message, "no tuning needed on this model/hardware"))
		return exitOK
	}

	writtenPath := ""
	if res.Outcome == "tuned" || a.has("out") {
		outPath := a.s("out")
		if outPath == "" {
			cwd, cErr := os.Getwd()
			if cErr != nil {
				return emitIOError(cmd, cErr)
			}
			outPath = filepath.Join(cwd, "strata-tuned-"+tuneConfigSlug(cmp.Or(resolved.ServedModel, a.s("model")))+".json")
		}
		var wErr error
		writtenPath, wErr = preparation.WriteTunedStrataConfig(ctx, baseCfgPath, outPath, res.Overlay)
		if wErr != nil {
			if a.b("json") {
				return emitCmdError(cmd, wErr, cmdErrCfg{ctx: ctx, label: "write tuned config failed"})
			}
			_, _ = fmt.Fprintf(os.Stderr, "Failed to write tuned Strata config: %v\n", wErr)
			return exitError
		}
	}

	if a.b("json") {
		return emitOK(cmd, res.Outcome, map[string]any{
			"model":         resolved.ServedModel,
			"base_config":   baseCfgPath,
			"tuned_config":  strPtrIf(writtenPath),
			"context_size":  resolved.ContextSize,
			"result":        res,
			"overlay":       res.Overlay,
			"engine_root":   stringField(inst, "working_directory"),
			"installation":  strPtrIf(instPath),
		})
	}
	printStrataTuneResultHuman(os.Stdout, resolved.ServedModel, resolved.ContextSize, res, writtenPath, cmp.Or(instPath, stringField(inst, "working_directory")), cmp.Or(resolved.ConfigPath, a.s("model")))
	return exitOK
}

func resolveNativeAutoTuneInstallation(ctx context.Context, engineDir string) (map[string]any, string, error) {
	isNativeAutoTune := func(fam string) bool {
		caps, ok := engine.CapabilitiesOf(fam)
		return ok && caps.SupportsNativeAutoTune
	}
	if engineDir != "" {
		instPath := engineDir
		if fileio.IsDir(engineDir) && fileio.IsRegularFile(filepath.Join(engineDir, "installation.json")) {
			instPath = filepath.Join(engineDir, "installation.json")
		}
		if fileio.IsRegularFile(instPath) && strings.EqualFold(filepath.Base(instPath), "installation.json") {
			inst, err := engines.ReadInstallation(instPath)
			if err != nil {
				return nil, "", err
			}
			if !isNativeAutoTune(stringField(inst, "family")) {
				return nil, "", errors.New("installation does not support native Strata auto-tune")
			}
			return config.WithStrataComponentsEnvironment(inst), instPath, nil
		}
		execRes, err := engines.Detect(ctx, engines.DetectOptions{ExtraPaths: []string{engineDir}})
		if err != nil || execRes == nil || execRes.Result == nil {
			return nil, "", errors.New("unable to inspect --engine-dir")
		}
		for _, c := range execRes.Result.Candidates {
			if isNativeAutoTune(c.Family) && (isSubpath(c.WorkingDirectory, engineDir) || isSubpath(engineDir, c.WorkingDirectory)) {
				return config.WithStrataComponentsEnvironment(detectedEngineToInstMap(c)), "", nil
			}
		}
		return nil, "", fmt.Errorf("no official Strata installation found under %s", engineDir)
	}

	execRes, err := engines.Detect(ctx, engines.DetectOptions{})
	if err != nil || execRes == nil || execRes.Result == nil {
		return nil, "", errors.New("engine auto-detection failed")
	}
	var fallback *engines.DetectedEngine
	for i := range execRes.Result.Candidates {
		c := &execRes.Result.Candidates[i]
		if !isNativeAutoTune(c.Family) {
			continue
		}
		if _, cliErr := tuning.ResolveStrataCLICommand(c.WorkingDirectory, c.Executable); cliErr == nil {
			return config.WithStrataComponentsEnvironment(detectedEngineToInstMap(*c)), "", nil
		}
		if fallback == nil {
			fallback = c
		}
	}
	if fallback != nil {
		return config.WithStrataComponentsEnvironment(detectedEngineToInstMap(*fallback)), "", nil
	}
	return nil, "", errors.New("no official Strata engine detected")
}

func detectedEngineToInstMap(c engines.DetectedEngine) map[string]any {
	inst := map[string]any{
		"family":            c.Family,
		"executable":        c.Executable,
		"working_directory": c.WorkingDirectory,
		"runtime_roots":     c.RuntimeRoots,
		"environment":       map[string]any{},
	}
	if c.DataDir != nil && *c.DataDir != "" {
		inst["data_dir"] = *c.DataDir
	}
	return inst
}

func tuneConfigSlug(raw string) string {
	base := filepath.Base(strings.TrimSpace(raw))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	slug := strings.Trim(tuneSlugRe.ReplaceAllString(strings.ToLower(base), "-"), "-")
	if len(slug) > 48 {
		slug = strings.TrimRight(slug[:48], "-")
	}
	return cmp.Or(slug, "model")
}

func formatElapsedBracket(sec float64) string {
	if sec < 60 {
		return fmt.Sprintf("[%2ds]", int(math.Round(sec)))
	}
	return fmt.Sprintf("[%2dm]", int(math.Round(sec/60.0)))
}

func printStrataTuneProgress(w io.Writer, p tuning.StrataTuneProgress) {
	parts := []string{formatElapsedBracket(p.ElapsedSeconds)}
	if p.Step > 0 && p.TotalSteps > 0 {
		parts = append(parts, fmt.Sprintf("(%d/%d)", p.Step, p.TotalSteps))
	}
	if p.Phase != "" {
		parts = append(parts, p.Phase)
	}
	if p.CurrentArm != "" {
		parts = append(parts, "arm="+p.CurrentArm)
	}
	if p.BestGainPct != nil {
		parts = append(parts, fmt.Sprintf("best=%+.1f%%", *p.BestGainPct))
	}
	if p.Message != "" {
		parts = append(parts, "-", p.Message)
	}
	_, _ = fmt.Fprintln(w, strings.Join(parts, " "))
}

func printStrataTunePlanHuman(w io.Writer, modelArg, modelName string, plan tuning.StrataTunePlan, engineDir string) {
	label := cmp.Or(plan.Model, modelName, filepath.Base(modelArg))
	if !plan.Supported {
		_, _ = fmt.Fprintf(w, "Strata auto-tune is not applicable for %s.\nReason: %s\n", label, cmp.Or(plan.UnsupportedReason, "model/hardware needs no tuning"))
		return
	}
	_, _ = fmt.Fprintf(w, "Strata Auto-Tune Plan: %s\n", label)
	_, _ = fmt.Fprintf(w, "  Mode: %s | Goal: %s | Use: %s", cmp.Or(plan.Mode, "quick"), cmp.Or(plan.Goal, "speed"), cmp.Or(plan.Use, "chat"))
	if plan.EstimatedMinutes != nil && *plan.EstimatedMinutes > 0 {
		_, _ = fmt.Fprintf(w, " | Est: %.1f min", *plan.EstimatedMinutes)
	}
	_, _ = fmt.Fprintln(w)
	if len(plan.Try) == 0 {
		_, _ = fmt.Fprintln(w, "No extra engine knobs to try; tuning will still verify defaults and per-request parameters.")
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
	cmdLine := fmt.Sprintf("inferyard tune strata --model %q", modelArg)
	if engineDir != "" {
		cmdLine += fmt.Sprintf(" --engine-dir %q", engineDir)
	}
	_, _ = fmt.Fprintf(w, "\nRun tuning:\n  %s\n", cmdLine)
}

func printStrataTuneResultHuman(w io.Writer, modelName string, ctxSize int, res tuning.StrataTuneResult, writtenPath, engineRef, baseCfg string) {
	_, _ = fmt.Fprintf(w, "\nStrata Auto-Tune Summary (%s): %s\n", cmp.Or(modelName, "model"), res.Outcome)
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
		_, _ = fmt.Fprintf(w, "  Engine args: %s\n", strings.Join(parts, ", "))
	}
	if len(res.Overlay.Env) > 0 {
		keys := make([]string, 0, len(res.Overlay.Env))
		for k := range res.Overlay.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, k+"="+res.Overlay.Env[k])
		}
		_, _ = fmt.Fprintf(w, "  Env overrides: %s\n", strings.Join(parts, ", "))
	}
	if len(res.Overlay.PerRequest) > 0 {
		keys := make([]string, 0, len(res.Overlay.PerRequest))
		for k := range res.Overlay.PerRequest {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s=%v", k, res.Overlay.PerRequest[k]))
		}
		_, _ = fmt.Fprintf(w, "  Request params: %s\n", strings.Join(parts, ", "))
	}

	targetCfg := cmp.Or(writtenPath, baseCfg)
	if writtenPath != "" {
		_, _ = fmt.Fprintf(w, "\nMaterialized tuned config:\n  %s\n", writtenPath)
	} else {
		_, _ = fmt.Fprintln(w, "\nDefault config already performed best; no tuned override written.")
	}
	_, _ = fmt.Fprintf(w, "\nNext steps (formal benchmark & community submission):\n")
	_, _ = fmt.Fprintf(w, "  1. Prepare formal benchmark:\n     inferyard config create --installation %q --model %q --context-size %d --bundle zh-core --results ./results --out ./bench-cand\n", engineRef, targetCfg, max(ctxSize, 8192))
	_, _ = fmt.Fprintf(w, "  2. Run benchmark:\n     inferyard run --config ./bench-cand/candidate.toml\n")
	_, _ = fmt.Fprintf(w, "  3. Preview & submit to Evolocal community:\n     inferyard submit --run <run_dir> --dry-run\n     inferyard submit --run <run_dir>\n")
}
