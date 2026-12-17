package main

import (
	"flag"
	"fmt"
	"strings"

	"inferyard/internal/config"
)

func runComparePlan(args []string) int {
	fs := flag.NewFlagSet("compare-plan", flag.ContinueOnError)
	var leftConfigs stringSliceFlag
	var rightConfigs stringSliceFlag
	var bundlesFlag stringSliceFlag
	fs.Var(&leftConfigs, "left-config", "left-side candidate config path (repeatable, required)")
	fs.Var(&rightConfigs, "right-config", "right-side candidate config path (repeatable, required)")
	fs.Var(&bundlesFlag, "bundle", "bundle name or path per side; defaults to zh-core (repeatable)")
	modeFlag := fs.String("mode", "engine", "comparison plan mode: engine | tuning")
	scheduleFlag := fs.String("schedule", "", "interleaved block schedule for --mode tuning: abba | abab")
	expIDFlag := fs.String("experiment-id", "", "optional experiment_id override")
	dryRunFlag := fs.Bool("dry-run", false, "preview comparison plan JSON without writing files")
	outFlag := fs.String("out", "", "new output directory to freeze the comparison plan")
	if code, ok := parseFlagSet(fs, "compare-plan", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("compare-plan", "unexpected positional arguments")
	}
	if code, ok := rejectExplicitFalseFlags(fs, "compare-plan", boolFlagCheck{"dry-run", dryRunFlag}); !ok {
		return code
	}
	mode := strings.ToLower(strings.TrimSpace(*modeFlag))
	switch mode {
	case "engine", "tuning":
	default:
		return emitArgumentError("compare-plan", fmt.Sprintf("invalid --mode %q: expected engine or tuning", *modeFlag))
	}
	if flagWasSet(fs, "schedule") && mode != "tuning" {
		return emitArgumentError("compare-plan", "--schedule is only supported with --mode tuning")
	}
	if len(leftConfigs) == 0 {
		return emitArgumentError("compare-plan", "--left-config is required")
	}
	if len(rightConfigs) == 0 {
		return emitArgumentError("compare-plan", "--right-config is required")
	}

	hasDryRun := flagWasSet(fs, "dry-run")
	hasOut := flagWasSet(fs, "out")
	if !hasDryRun && !hasOut {
		return emitArgumentError("compare-plan", "one of the arguments --dry-run --out is required")
	}
	if hasDryRun && hasOut {
		return emitArgumentError("compare-plan", "arguments --dry-run and --out are mutually exclusive")
	}

	hasExpID := flagWasSet(fs, "experiment-id")
	if hasExpID && strings.TrimSpace(*expIDFlag) == "" {
		return emitArgumentError("compare-plan", "--experiment-id must be nonempty")
	}

	resolvedOut := ""
	if hasOut {
		var err error
		resolvedOut, err = resolveExecPath(*outFlag)
		if err != nil {
			return emitExecIOError("compare-plan")
		}
	}

	var (
		plan map[string]any
		err  error
	)
	if mode == "tuning" {
		plan, err = config.FreezeTuningComparisonPlan(config.TuningComparisonPlanOptions{
			LeftConfigs:     []string(leftConfigs),
			RightConfigs:    []string(rightConfigs),
			Bundles:         []string(bundlesFlag),
			Schedule:        *scheduleFlag,
			ExperimentID:    *expIDFlag,
			HasExperimentID: hasExpID,
			Destination:     resolvedOut,
		})
	} else {
		plan, err = config.FreezeComparisonPlan(config.ComparisonPlanOptions{
			LeftConfigs:     []string(leftConfigs),
			RightConfigs:    []string(rightConfigs),
			Bundles:         []string(bundlesFlag),
			ExperimentID:    *expIDFlag,
			HasExperimentID: hasExpID,
			Destination:     resolvedOut,
		})
	}
	if err != nil {
		return handleExecutionError("compare-plan", err)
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
		Command:      "compare-plan",
		Status:       status,
		Completeness: "complete",
		RunID:        nil,
		EvidenceDir:  evDir,
		Limitations:  stringSliceFromAny(plan["limitations"]),
		Details:      plan,
	})
}
