package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
)

func runCompare(args []string) int {
	const cmd = "compare"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	leftFlag := fs.String("left", "", "left frozen run directory (required)")
	rightFlag := fs.String("right", "", "right frozen run directory (required)")
	outFlag := fs.String("out", "", "new output directory (required)")
	modeFlag := fs.String("mode", "", "comparison mode: model | config | side-by-side | engine")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	left, right, out := canonicalPath(*leftFlag), canonicalPath(*rightFlag), canonicalPath(*outFlag)
	if left == "" || right == "" || out == "" {
		return emitArgumentError(cmd, "--left, --right, and --out are required")
	}
	mode := ""
	if flagWasSet(fs, "mode") {
		mode = *modeFlag
		switch mode {
		case "model", "config", "side-by-side", "engine":
		default:
			return emitArgumentError(cmd, fmt.Sprintf("invalid --mode %q: expected model, config, side-by-side, or engine", mode))
		}
	}
	result, err := reporting.WriteComparison(context.Background(), left, right, out, reporting.BuildComparisonOptions{Mode: mode})
	if err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{rawIOStderr: true, unknownBlocked: true})
	}
	return emitResult(exitOK, commandResult{
		Command: cmd, Status: "compared", Completeness: "complete",
		EvidenceDir: &out, Limitations: stringSliceFromAny(result["limitations"]), Details: result,
	})
}

func runCompareEngines(args []string) int {
	const cmd = "compare-engines"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	planFlag := fs.String("plan", "", "frozen engine or tuning comparison plan JSON path (required)")
	batchFlag := fs.String("batch", "", "frozen batch directory (required unless --block is set for tuning plans)")
	var blockFlags stringSliceFlag
	fs.Var(&blockFlags, "block", "ordered block trial directory for tuning-comparison-plan.v1 (repeatable)")
	outFlag := fs.String("out", "", "new output directory (required)")
	ledgerFlag := fs.String("ledger", "", "optional tuning-ledger.jsonl path to append one tuning-ledger.v1 entry (tuning plans only)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	plan, batch, out, ledger := canonicalPath(*planFlag), canonicalPath(*batchFlag), canonicalPath(*outFlag), canonicalPath(*ledgerFlag)
	producer := map[string]any{"tool_source_sha256": reporting.ToolSourceSHA256(effectiveVersion())}
	errCfg := cmdErrCfg{rawIOStderr: true, unknownBlocked: true}

	var (
		result map[string]any
		err    error
	)
	if config.IsTuningComparisonPlanFile(plan) {
		if plan == "" || out == "" || (batch == "" && len(blockFlags) == 0) {
			return emitArgumentError(cmd, "tuning comparison requires --plan, --out, and either --batch or --block")
		}
		if batch != "" && len(blockFlags) > 0 {
			return emitArgumentError(cmd, "arguments --batch and --block are mutually exclusive")
		}
		blockDirs := make([]string, len(blockFlags))
		for i, raw := range blockFlags {
			blockDirs[i] = canonicalPath(raw)
		}
		result, err = reporting.WriteTuningComparison(context.Background(), reporting.TuningComparisonReportOptions{
			PlanPath: plan, BatchRoot: batch, BlockDirs: blockDirs, OutDir: out, LedgerPath: ledger, Producer: producer,
		})
	} else {
		if len(blockFlags) > 0 {
			return emitArgumentError(cmd, "--block is only supported for tuning-comparison-plan.v1")
		}
		if flagWasSet(fs, "ledger") {
			return emitArgumentError(cmd, "--ledger is only supported for tuning-comparison-plan.v1")
		}
		if plan == "" || batch == "" || out == "" {
			return emitArgumentError(cmd, "--plan, --batch, and --out are required")
		}
		result, err = reporting.WriteEngineComparisonV2WithProducer(context.Background(), plan, batch, out, producer)
	}
	if err != nil {
		return emitCmdError(cmd, err, errCfg)
	}
	return emitResult(exitOK, commandResult{
		Command: cmd, Status: "derived", Completeness: "complete",
		EvidenceDir: &out, Limitations: stringSliceFromAny(result["limitations"]), Details: result,
	})
}

func runComparePlan(args []string) int {
	const cmd = "compare-plan"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	var leftConfigs, rightConfigs, bundlesFlag stringSliceFlag
	fs.Var(&leftConfigs, "left-config", "left-side candidate config path (repeatable, required)")
	fs.Var(&rightConfigs, "right-config", "right-side candidate config path (repeatable, required)")
	fs.Var(&bundlesFlag, "bundle", "bundle name or path per side; defaults to zh-core (repeatable)")
	modeFlag := fs.String("mode", "engine", "comparison plan mode: engine | tuning")
	scheduleFlag := fs.String("schedule", "", "interleaved block schedule for --mode tuning: abba | abab")
	expIDFlag := fs.String("experiment-id", "", "optional experiment_id override")
	fs.Bool("dry-run", false, "preview comparison plan JSON without writing files")
	outFlag := fs.String("out", "", "new output directory to freeze the comparison plan")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{noFalse: []string{"dry-run"}}); !ok {
		return code
	}
	mode := strings.ToLower(strings.TrimSpace(*modeFlag))
	if mode != "engine" && mode != "tuning" {
		return emitArgumentError(cmd, fmt.Sprintf("invalid --mode %q: expected engine or tuning", *modeFlag))
	}
	if flagWasSet(fs, "schedule") && mode != "tuning" {
		return emitArgumentError(cmd, "--schedule is only supported with --mode tuning")
	}
	if len(leftConfigs) == 0 {
		return emitArgumentError(cmd, "--left-config is required")
	}
	if len(rightConfigs) == 0 {
		return emitArgumentError(cmd, "--right-config is required")
	}
	hasDryRun, hasOut := flagWasSet(fs, "dry-run"), flagWasSet(fs, "out")
	if !hasDryRun && !hasOut {
		return emitArgumentError(cmd, "one of the arguments --dry-run --out is required")
	}
	if hasDryRun && hasOut {
		return emitArgumentError(cmd, "arguments --dry-run and --out are mutually exclusive")
	}
	hasExpID := flagWasSet(fs, "experiment-id")
	if hasExpID && strings.TrimSpace(*expIDFlag) == "" {
		return emitArgumentError(cmd, "--experiment-id must be nonempty")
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
	if mode == "tuning" {
		plan, err = config.FreezeTuningComparisonPlan(config.TuningComparisonPlanOptions{
			LeftConfigs: []string(leftConfigs), RightConfigs: []string(rightConfigs), Bundles: []string(bundlesFlag),
			Schedule: *scheduleFlag, ExperimentID: *expIDFlag, HasExperimentID: hasExpID, Destination: resolvedOut,
		})
	} else {
		plan, err = config.FreezeComparisonPlan(config.ComparisonPlanOptions{
			LeftConfigs: []string(leftConfigs), RightConfigs: []string(rightConfigs), Bundles: []string(bundlesFlag),
			ExperimentID: *expIDFlag, HasExperimentID: hasExpID, Destination: resolvedOut,
		})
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
