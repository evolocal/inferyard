package main

import (
	"context"
	"flag"
	"fmt"

	"inferyard/internal/config"
	"inferyard/internal/reporting"
)

func cliToolVersion() string {
	return effectiveVersion()
}

func flagWasSet(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func runCompare(args []string) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	leftFlag := fs.String("left", "", "left frozen run directory (required)")
	rightFlag := fs.String("right", "", "right frozen run directory (required)")
	outFlag := fs.String("out", "", "new output directory (required)")
	leftOverheadFlag := fs.String("left-overhead", "", "optional left overhead artifact directory")
	rightOverheadFlag := fs.String("right-overhead", "", "optional right overhead artifact directory")
	modeFlag := fs.String("mode", "", "comparison mode: model | config | side-by-side | engine")
	if code, ok := parseFlagSet(fs, "compare", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("compare", "unexpected positional arguments")
	}
	left := canonicalPath(*leftFlag)
	right := canonicalPath(*rightFlag)
	out := canonicalPath(*outFlag)
	if left == "" || right == "" || out == "" {
		return emitArgumentError("compare", "--left, --right, and --out are required")
	}
	mode := ""
	if flagWasSet(fs, "mode") {
		mode = *modeFlag
		switch mode {
		case "model", "config", "side-by-side", "engine":
		default:
			return emitArgumentError(
				"compare",
				fmt.Sprintf("invalid --mode %q: expected model, config, side-by-side, or engine", mode),
			)
		}
	}
	opts := reporting.BuildComparisonOptions{
		Mode:          mode,
		LeftOverhead:  canonicalPath(*leftOverheadFlag),
		RightOverhead: canonicalPath(*rightOverheadFlag),
	}
	result, err := reporting.WriteComparison(context.Background(), left, right, out, opts)
	if err != nil {
		return handleContractOrIOError("compare", err)
	}
	return emitResult(exitOK, commandResult{
		Command:      "compare",
		Status:       "compared",
		Completeness: "complete",
		EvidenceDir:  &out,
		Limitations:  stringSliceFromAny(result["limitations"]),
		Details:      result,
	})
}

func runCompareEngines(args []string) int {
	fs := flag.NewFlagSet("compare-engines", flag.ContinueOnError)
	planFlag := fs.String("plan", "", "frozen engine or tuning comparison plan JSON path (required)")
	batchFlag := fs.String("batch", "", "frozen batch directory (required unless --block is set for tuning plans)")
	var blockFlags stringSliceFlag
	fs.Var(&blockFlags, "block", "ordered block trial directory for tuning-comparison-plan.v1 (repeatable)")
	outFlag := fs.String("out", "", "new output directory (required)")
	ledgerFlag := fs.String("ledger", "", "optional tuning-ledger.jsonl path to append one tuning-ledger.v1 entry (tuning plans only)")
	if code, ok := parseFlagSet(fs, "compare-engines", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("compare-engines", "unexpected positional arguments")
	}
	plan := canonicalPath(*planFlag)
	batch := canonicalPath(*batchFlag)
	out := canonicalPath(*outFlag)
	ledger := canonicalPath(*ledgerFlag)
	producer := map[string]any{"tool_source_sha256": reporting.ToolSourceSHA256(cliToolVersion())}

	if config.IsTuningComparisonPlanFile(plan) {
		if plan == "" || out == "" || (batch == "" && len(blockFlags) == 0) {
			return emitArgumentError("compare-engines", "tuning comparison requires --plan, --out, and either --batch or --block")
		}
		if batch != "" && len(blockFlags) > 0 {
			return emitArgumentError("compare-engines", "arguments --batch and --block are mutually exclusive")
		}
		blockDirs := make([]string, len(blockFlags))
		for i, raw := range blockFlags {
			blockDirs[i] = canonicalPath(raw)
		}
		result, err := reporting.WriteTuningComparison(context.Background(), reporting.TuningComparisonReportOptions{
			PlanPath:   plan,
			BatchRoot:  batch,
			BlockDirs:  blockDirs,
			OutDir:     out,
			LedgerPath: ledger,
			Producer:   producer,
		})
		if err != nil {
			return handleContractOrIOError("compare-engines", err)
		}
		return emitResult(exitOK, commandResult{
			Command:      "compare-engines",
			Status:       "derived",
			Completeness: "complete",
			EvidenceDir:  &out,
			Limitations:  stringSliceFromAny(result["limitations"]),
			Details:      result,
		})
	}

	if len(blockFlags) > 0 {
		return emitArgumentError("compare-engines", "--block is only supported for tuning-comparison-plan.v1")
	}
	if flagWasSet(fs, "ledger") {
		return emitArgumentError("compare-engines", "--ledger is only supported for tuning-comparison-plan.v1")
	}
	if plan == "" || batch == "" || out == "" {
		return emitArgumentError("compare-engines", "--plan, --batch, and --out are required")
	}
	result, err := reporting.WriteEngineComparisonV2WithProducer(
		context.Background(), plan, batch, out, producer,
	)
	if err != nil {
		return handleContractOrIOError("compare-engines", err)
	}
	return emitResult(exitOK, commandResult{
		Command:      "compare-engines",
		Status:       "derived",
		Completeness: "complete",
		EvidenceDir:  &out,
		Limitations:  stringSliceFromAny(result["limitations"]),
		Details:      result,
	})
}

func runRepeatSummary(args []string) int {
	fs := flag.NewFlagSet("repeat-summary", flag.ContinueOnError)
	runFlag := fs.String("run", "", "frozen batch directory (required)")
	outFlag := fs.String("out", "", "new output directory (required)")
	if code, ok := parseFlagSet(fs, "repeat-summary", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("repeat-summary", "unexpected positional arguments")
	}
	runPath := canonicalPath(*runFlag)
	out := canonicalPath(*outFlag)
	if runPath == "" || out == "" {
		return emitArgumentError("repeat-summary", "--run and --out are required")
	}
	result, err := reporting.WriteRepeatSummaryWithVersion(
		context.Background(), runPath, out, cliToolVersion(),
	)
	if err != nil {
		return handleContractOrIOError("repeat-summary", err)
	}
	return emitResult(exitOK, commandResult{
		Command:      "repeat-summary",
		Status:       "derived",
		Completeness: "complete",
		EvidenceDir:  &out,
		Limitations:  stringSliceFromAny(result["limitations"]),
		Details:      result,
	})
}

func runFilterCandidates(args []string) int {
	fs := flag.NewFlagSet("filter-candidates", flag.ContinueOnError)
	specFlag := fs.String("spec", "", "candidate filter spec JSON path (required)")
	outFlag := fs.String("out", "", "new output directory (required)")
	if code, ok := parseFlagSet(fs, "filter-candidates", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("filter-candidates", "unexpected positional arguments")
	}
	spec := canonicalPath(*specFlag)
	out := canonicalPath(*outFlag)
	if spec == "" || out == "" {
		return emitArgumentError("filter-candidates", "--spec and --out are required")
	}
	result, err := reporting.WriteFilteredCandidates(context.Background(), spec, out)
	if err != nil {
		return handleContractOrIOError("filter-candidates", err)
	}
	return emitResult(exitOK, commandResult{
		Command:      "filter-candidates",
		Status:       "filtered",
		Completeness: "complete",
		EvidenceDir:  &out,
		Limitations:  stringSliceFromAny(result["limitations"]),
		Details:      result,
	})
}
