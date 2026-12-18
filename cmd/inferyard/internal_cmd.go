package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/platforms"
	"inferyard/internal/scoring"
)

type scoreJSONLInput struct {
	CaseID       string  `json:"case_id"`
	Answer       string  `json:"answer"`
	FinishReason *string `json:"finish_reason"`
}

type scoreJSONLOutput struct {
	CaseID       string `json:"case_id"`
	QualityState string `json:"quality_state"`
	RuleResults  any    `json:"rule_results"`
}

func runInternal(args []string) int {
	return runInternalIO(args, os.Stdin, os.Stdout, os.Stderr)
}

func runInternalIO(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "_internal: expected subcommand (score-jsonl, sample-memory)")
		return exitBlocked
	}
	switch args[0] {
	case "score-jsonl":
		return runInternalScoreJSONL(args[1:], stdin, stdout, stderr)
	case "sample-memory":
		return runInternalSampleMemory(args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "_internal: unknown subcommand %q\n", args[0])
		return exitBlocked
	}
}

func runInternalSampleMemory(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("_internal sample-memory", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	maxProcs := fs.Int("max-processes", 4096, "maximum number of processes to sample")
	if err := fs.Parse(args); err != nil {
		_, _ = fmt.Fprintf(stderr, "_internal sample-memory: %v\n", err)
		return exitBlocked
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "_internal sample-memory: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return exitBlocked
	}
	if *maxProcs <= 0 {
		_, _ = fmt.Fprintln(stderr, "_internal sample-memory: --max-processes must be positive")
		return exitBlocked
	}
	return platforms.RunSampleMemoryWorker(stdout, *maxProcs)
}

func loadInternalBundleBytes(spec string) ([]byte, error) {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" {
		return nil, errors.New("--bundle is required")
	}
	if strings.HasSuffix(trimmed, ".json") {
		if info, err := os.Stat(trimmed); err == nil && !info.IsDir() {
			return os.ReadFile(trimmed)
		}
	}
	if entry := bundles.CatalogEntry(trimmed); entry != nil {
		if name, ok := entry["name"].(string); ok && name != "" {
			return bundles.BundleBytes(name)
		}
	}
	if info, err := os.Stat(trimmed); err == nil && !info.IsDir() {
		return os.ReadFile(trimmed)
	}
	return nil, fmt.Errorf("bundle %q not found", trimmed)
}

func runInternalScoreJSONL(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("_internal score-jsonl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	bundleSpec := fs.String("bundle", "", "registered bundle name, bundle_id, or local bundle JSON path")
	if err := fs.Parse(args); err != nil {
		_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: %v\n", err)
		return exitBlocked
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return exitBlocked
	}
	spec := strings.TrimSpace(*bundleSpec)
	if spec == "" {
		_, _ = fmt.Fprintln(stderr, "_internal score-jsonl: --bundle is required")
		return exitBlocked
	}

	raw, err := loadInternalBundleBytes(spec)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: load bundle %q: %v\n", spec, err)
		return exitError
	}

	ctx := scoring.NewContext()
	doc, err := ctx.PrepareBundleBytes(raw)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: prepare bundle %q: %v\n", spec, err)
		return exitError
	}
	policy, _ := doc["answer_policy"].(map[string]any)

	reader := bufio.NewReader(stdin)
	lineNo := 0
	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: read stdin: %v\n", readErr)
			return exitError
		}
		lineNo++
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			if code := scoreOneJSONLLine(ctx, policy, lineNo, trimmed, stdout, stderr); code != exitOK {
				return code
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	return exitOK
}

func scoreOneJSONLLine(
	ctx *scoring.Context,
	policy map[string]any,
	lineNo int,
	trimmed string,
	stdout, stderr io.Writer,
) int {
	var req scoreJSONLInput
	if err := json.Unmarshal([]byte(trimmed), &req); err != nil {
		_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: line %d: invalid JSON: %v\n", lineNo, err)
		return exitBlocked
	}
	caseID := strings.TrimSpace(req.CaseID)
	if caseID == "" {
		_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: line %d: missing case_id\n", lineNo)
		return exitBlocked
	}
	finishReason := ""
	if req.FinishReason != nil {
		finishReason = *req.FinishReason
	}
	res, err := ctx.Score(caseID, req.Answer, policy, scoring.ScorerVersion, finishReason)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: line %d (%s): %v\n", lineNo, caseID, err)
		return exitError
	}
	qualityState, _ := res["quality_state"].(string)
	ruleResults := res["rule_results"]
	if ruleResults == nil {
		ruleResults = []any{}
	}
	out := scoreJSONLOutput{
		CaseID:       caseID,
		QualityState: qualityState,
		RuleResults:  ruleResults,
	}
	if err := writeJSONLine(stdout, out); err != nil {
		_, _ = fmt.Fprintf(stderr, "_internal score-jsonl: write output: %v\n", err)
		return exitError
	}
	return exitOK
}
