package main

import (
	"flag"
	"fmt"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

func runPlan(args []string) int {
	const cmd = "plan"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	experimentFlag := fs.String("experiment", "", "experiment definition TOML/JSON path")
	presetFlag := fs.String("preset", "", "named plan preset (context-speed)")
	configFlag := fs.String("config", "", "config path required with --preset")
	fs.Bool("dry-run", false, "preview plan JSON without writing files")
	outFlag := fs.String("out", "", "new output directory to freeze the plan")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{noFalse: []string{"dry-run"}}); !ok {
		return code
	}
	hasExp, hasPreset, hasConfig := flagWasSet(fs, "experiment"), flagWasSet(fs, "preset"), flagWasSet(fs, "config")
	hasDryRun, hasOut := flagWasSet(fs, "dry-run"), flagWasSet(fs, "out")
	if !hasExp && !hasPreset {
		return emitArgumentError(cmd, "one of the arguments --experiment --preset is required")
	}
	if hasExp && hasPreset {
		return emitArgumentError(cmd, "arguments --experiment and --preset are mutually exclusive")
	}
	if hasPreset && *presetFlag != "context-speed" {
		return emitArgumentError(cmd, fmt.Sprintf("invalid --preset %q: choose from 'context-speed'", *presetFlag))
	}
	if !hasDryRun && !hasOut {
		return emitArgumentError(cmd, "one of the arguments --dry-run --out is required")
	}
	if hasDryRun && hasOut {
		return emitArgumentError(cmd, "arguments --dry-run and --out are mutually exclusive")
	}
	if hasPreset != hasConfig {
		return emitArgumentError(cmd, "--config requires --preset and vice versa")
	}

	resolvedOut := ""
	if hasOut {
		var err error
		if resolvedOut, err = evidence.ResolvePath(*outFlag); err != nil {
			return emitIOFailure(cmd, "")
		}
	}
	var plan map[string]any
	var err error
	if hasPreset {
		resolvedCfg, rErr := evidence.ResolvePath(*configFlag)
		if rErr != nil {
			return emitIOFailure(cmd, "")
		}
		opts := config.ContextSpeedPlanOptions{ConfigPath: resolvedCfg, OutDir: resolvedOut}
		if hasDryRun {
			plan, err = config.PrepareContextSpeedPlan(opts)
		} else {
			plan, err = config.WriteContextSpeedPlan(opts)
		}
	} else {
		resolvedExp, rErr := evidence.ResolvePath(*experimentFlag)
		if rErr != nil {
			return emitIOFailure(cmd, "")
		}
		plan, err = config.PlanFromExperiment(resolvedExp, resolvedOut)
	}
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{})
	}
	status := "frozen"
	var evDir *string
	if hasDryRun {
		status = "previewed"
	} else {
		outCopy := resolvedOut
		evDir = &outCopy
	}
	return emitResult(exitOK, commandResult{
		Command: cmd, Status: status, Completeness: "complete",
		EvidenceDir: evDir, Limitations: stringSliceFromAny(plan["limitations"]), Details: plan,
	})
}
