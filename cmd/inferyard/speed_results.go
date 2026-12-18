package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func runSpeedResults(args []string) int {
	fs := flag.NewFlagSet("speed-results", flag.ContinueOnError)
	batchFlag := fs.String("batch", "", "batch directory containing frozen-plan and runs (required)")
	if code, ok := parseFlagSet(fs, "speed-results", args); !ok {
		return code
	}
	if fs.NArg() > 0 {
		return emitArgumentError("speed-results", "unexpected positional arguments")
	}
	batchPath := canonicalPath(*batchFlag)
	if batchPath == "" {
		return emitArgumentError("speed-results", "--batch is required")
	}
	execRes, err := analysis.ExecuteContextSpeed(context.Background(), batchPath)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "internal tool error: %v\n", err)
		return emitResult(exitError, commandResult{
			Command:      "speed-results",
			Status:       "error",
			Completeness: "incomplete",
			Limitations:  []string{"tool_internal_error"},
			Details:      map[string]any{"detail": err.Error()},
		})
	}
	raw, err := canonicaljson.MarshalCompact(execRes.CommandPayload())
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "encode result: %v\n", err)
		return exitError
	}
	if _, err := os.Stdout.Write(raw); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "write result: %v\n", err)
		return exitError
	}
	return execRes.ExitCode
}

func verifyPlanTarget(target string, isFile bool) int {
	planPath := target
	if !isFile {
		var err error
		planPath, err = evidence.LocalFile(target, "plan.json")
		if err != nil {
			return handleVerifyError(err, false)
		}
	}
	if _, err := evidence.ReadJSON(planPath); err != nil {
		return handleVerifyError(err, false)
	}
	frozen, err := config.ReadFrozenPlan(planPath)
	if err != nil {
		return handleVerifyError(err, false)
	}
	identity, _ := frozen.Plan["plan_sha256"].(string)
	return emitResult(exitOK, commandResult{
		Command: "verify", Status: "validated", Completeness: "complete", Limitations: []string{},
		Details: map[string]any{
			"integrity": "frozen_document", "semantic_validation": true,
			"plan": identity, "artifact_type": "plan",
		},
	})
}

func verifyBatchTarget(target string) int {
	details, complete, err := analysis.VerifyBatch(context.Background(), target)
	if err != nil {
		return handleVerifyError(err, false)
	}
	code, status := exitIncomplete, "partial"
	if complete {
		code, status = exitOK, "verified"
	}
	completeness, _ := details["execution_completeness"].(string)
	details["artifact_type"] = "batch"
	return emitResult(code, commandResult{
		Command: "verify", Status: status, Completeness: completeness,
		Limitations: []string{}, Details: details,
	})
}

func handleVerifyError(err error, hasSourceRoots bool) int {
	var (
		uf         *evidence.UnsupportedFormatError
		auf        *analysis.UnsupportedFormatError
		ee         *evidence.EvidenceError
		aee        *analysis.EvidenceError
		ce         *bundles.ContractError
		pathErr    *os.PathError
		linkErr    *os.LinkError
		syscallErr *os.SyscallError
	)
	switch {
	case errors.As(err, &uf), errors.As(err, &auf), errors.As(err, &ee), errors.As(err, &aee):
		return handleContractOrIOError("verify", err)
	case errors.As(err, &ce):
		if hasSourceRoots && ce.Field == "source_root" {
			return handleContractOrIOError("verify", err)
		}
		return handleContractOrIOError("verify", evidence.NewEvidenceError("invalid_verify_artifact"))
	case errors.As(err, &pathErr), errors.As(err, &linkErr), errors.As(err, &syscallErr),
		errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrExist):
		return handleContractOrIOError("verify", evidence.NewEvidenceError("unreadable_verify_artifact"))
	default:
		return handleContractOrIOError("verify", evidence.NewEvidenceError("invalid_verify_artifact"))
	}
}
