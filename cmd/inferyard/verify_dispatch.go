package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"os"
	"sort"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
)

var verifyMarkerFile = map[string]string{
	"comparison":        "comparison.json",
	"engine-comparison": "engine-comparison.json",
}

func runSpeedResults(args []string) int {
	const cmd = "speed-results"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	batchFlag := fs.String("batch", "", "batch directory containing frozen-plan and runs (required)")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{}); !ok {
		return code
	}
	batchPath := canonicalPath(*batchFlag)
	if batchPath == "" {
		return emitArgumentError(cmd, "--batch is required")
	}
	execRes, err := analysis.ExecuteContextSpeed(context.Background(), batchPath)
	if err != nil {
		return emitFailure(cmd, exitError, "error", "tool_internal_error", fmt.Sprintf("internal tool error: %v", err), map[string]any{"detail": err.Error()})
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

func readMarkerObject(root, name string) (map[string]any, error) {
	path, err := evidence.LocalFile(root, name)
	if err != nil {
		return nil, err
	}
	val, err := evidence.ReadJSON(path)
	if err != nil {
		return nil, err
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return nil, evidence.NewEvidenceError("invalid_artifact_marker:" + name)
	}
	return obj, nil
}

func identifyVerifyArtifact(target string) (map[string]bool, bool, error) {
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || strings.Contains(strings.ToLower(err.Error()), "not a directory") {
			return nil, false, evidence.NewEvidenceError("verify_requires_artifact_directory")
		}
		return nil, false, evidence.NewEvidenceError("unreadable_verify_artifact")
	}
	if info.Mode().IsRegular() {
		return map[string]bool{"plan": true}, true, nil
	}
	if !info.IsDir() {
		return nil, false, evidence.NewEvidenceError("verify_requires_artifact_directory")
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		return nil, false, evidence.NewEvidenceError("unreadable_verify_artifact")
	}
	names := make(map[string]bool, len(entries))
	for _, ent := range entries {
		names[ent.Name()] = true
	}
	if names["studio.json"] {
		if len(names) != 1 {
			return nil, false, evidence.NewEvidenceError("conflicting_verify_artifacts")
		}
		return map[string]bool{"studio-report": true}, false, nil
	}
	found := map[string]bool{}
	for kind, file := range verifyMarkerFile {
		if names[file] {
			found[kind] = true
		}
	}
	if names["manifest.json"] {
		manifest, err := readMarkerObject(target, "manifest.json")
		if err != nil {
			return nil, false, err
		}
		if _, ok := manifest["evidence_layout_version"]; ok {
			found["run"] = true
		}
	}
	if names["inputs.json"] {
		found["run"] = true
	}
	if names["batch.json"] {
		found["batch"] = true
	}
	if names["plan.json"] && !found["run"] && !found["batch"] {
		found["plan"] = true
	}
	if len(found) == 0 {
		return nil, false, evidence.NewEvidenceError("unsupported_verify_artifact")
	}
	if len(found) > 1 {
		sorted := make([]string, 0, len(found))
		for k := range found {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		return nil, false, evidence.NewEvidenceError("conflicting_verify_artifacts:" + strings.Join(sorted, ","))
	}
	return found, false, nil
}

func isStrictInt(v any) bool {
	switch n := v.(type) {
	case int, int32, int64:
		return true
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return false
		}
		_, ok := new(big.Int).SetString(s, 10)
		return ok
	}
	return false
}

func checkVerifyMarkers(target string, kinds map[string]bool) error {
	for kind, file := range verifyMarkerFile {
		if !kinds[kind] {
			continue
		}
		marker, err := readMarkerObject(target, file)
		if err != nil {
			return err
		}
		for _, verKey := range []string{"schema_version", "format_version", "report_format_version"} {
			if val, exists := marker[verKey]; exists && !isStrictInt(val) {
				return evidence.NewEvidenceError("invalid_artifact_version:" + file)
			}
		}
	}
	return nil
}

func emitVerifyError(err error, hasSourceRoots bool) int {
	var (
		uf  *evidence.UnsupportedFormatError
		auf *analysis.UnsupportedFormatError
		ee  *evidence.EvidenceError
		aee *analysis.EvidenceError
		ce  *bundles.ContractError
	)
	cfg := cmdErrCfg{rawIOStderr: true, unknownBlocked: true}
	switch {
	case errors.As(err, &uf), errors.As(err, &auf), errors.As(err, &ee), errors.As(err, &aee):
		return emitCmdError("verify", err, cfg)
	case errors.As(err, &ce):
		if hasSourceRoots && ce.Field == "source_root" {
			return emitCmdError("verify", err, cfg)
		}
		return emitCmdError("verify", evidence.NewEvidenceError("invalid_verify_artifact"), cfg)
	case isOSError(err):
		return emitCmdError("verify", evidence.NewEvidenceError("unreadable_verify_artifact"), cfg)
	default:
		return emitCmdError("verify", evidence.NewEvidenceError("invalid_verify_artifact"), cfg)
	}
}

func emitVerifiedArtifact(kind string, details map[string]any, err error, hasRoots bool) int {
	if err != nil {
		return emitVerifyError(err, hasRoots)
	}
	out := make(map[string]any, len(details)+1)
	for k, v := range details {
		out[k] = v
	}
	out["artifact_type"] = kind
	return emitOK("verify", "verified", out)
}

func dispatchVerify(target string, rawSourceRoots []string) int {
	kinds, isFile, err := identifyVerifyArtifact(target)
	if err != nil {
		return emitVerifyError(err, false)
	}
	if len(rawSourceRoots) > 0 && !acceptsSourceRoots(kinds) {
		return emitBlocked("verify", "verify.source_root", "only comparison/engine-comparison accept source roots")
	}
	remaps, err := parseVerifySourceRoots(rawSourceRoots)
	if err != nil {
		return emitCmdError("verify", err, cmdErrCfg{rawIOStderr: true, unknownBlocked: true})
	}
	hasRoots, ctx := len(remaps) > 0, context.Background()

	switch {
	case kinds["plan"]:
		planPath := target
		if !isFile {
			if planPath, err = evidence.LocalFile(target, "plan.json"); err != nil {
				return emitVerifyError(err, false)
			}
		}
		if _, err := evidence.ReadJSON(planPath); err != nil {
			return emitVerifyError(err, false)
		}
		frozen, err := config.ReadFrozenPlan(planPath)
		if err != nil {
			return emitVerifyError(err, false)
		}
		identity, _ := frozen.Plan["plan_sha256"].(string)
		return emitOK("verify", "validated", map[string]any{
			"integrity": "frozen_document", "semantic_validation": true, "plan": identity, "artifact_type": "plan",
		})
	case kinds["batch"]:
		details, complete, err := analysis.VerifyBatch(ctx, target)
		if err != nil {
			return emitVerifyError(err, false)
		}
		code, status := exitIncomplete, "partial"
		if complete {
			code, status = exitOK, "verified"
		}
		completeness, _ := details["execution_completeness"].(string)
		details["artifact_type"] = "batch"
		return emitResult(code, commandResult{
			Command: "verify", Status: status, Completeness: completeness, Limitations: []string{}, Details: details,
		})
	case kinds["run"]:
		res, vErr := analysis.VerifyRun(target)
		if vErr != nil {
			return emitVerifyError(vErr, hasRoots)
		}
		return emitResult(res.ExitCode, commandResult{
			Command: "verify", Status: res.Status, Completeness: res.Completeness,
			Limitations: res.Limitations, Details: res.Details,
		})
	case kinds["studio-report"]:
		return emitVerifyError(evidence.NewEvidenceError("studio_report_not_verifiable"), hasRoots)
	}

	if err := checkVerifyMarkers(target, kinds); err != nil {
		return emitVerifyError(err, hasRoots)
	}
	switch {
	case kinds["comparison"]:
		details, vErr := reporting.VerifyComparison(ctx, target, remaps)
		return emitVerifiedArtifact("comparison", details, vErr, hasRoots)
	case kinds["engine-comparison"]:
		details, vErr := reporting.VerifyEngineComparisonV2(ctx, target, remaps)
		return emitVerifiedArtifact("engine-comparison", details, vErr, hasRoots)
	default:
		return emitVerifyError(evidence.NewEvidenceError("unsupported_verify_artifact"), hasRoots)
	}
}
