package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"sort"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
)

var verifyMarkers = map[string][]string{
	"comparison":        {"comparison.json"},
	"engine-comparison": {"engine-comparison.json"},
}

var primaryVerifyMarker = map[string]string{
	"comparison":        "comparison.json",
	"engine-comparison": "engine-comparison.json",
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
	for kind, markers := range verifyMarkers {
		for _, m := range markers {
			if names[m] {
				found[kind] = true
				break
			}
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

func strictIntAny(v any) (any, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case json.Number:
		s := string(n)
		if strings.ContainsAny(s, ".eE") {
			return nil, false
		}
		bi, ok := new(big.Int).SetString(s, 10)
		if !ok {
			return nil, false
		}
		if bi.IsInt64() {
			return bi.Int64(), true
		}
		return n, true
	default:
		return nil, false
	}
}

func checkVerifyMarkers(target string, kinds map[string]bool) error {
	sortedKinds := make([]string, 0, len(kinds))
	for k := range kinds {
		if k != "studio-report" {
			sortedKinds = append(sortedKinds, k)
		}
	}
	sort.Strings(sortedKinds)
	for _, kind := range sortedKinds {
		primary := primaryVerifyMarker[kind]
		marker, err := readMarkerObject(target, primary)
		if err != nil {
			return err
		}
		for _, verKey := range []string{"schema_version", "format_version", "report_format_version"} {
			if val, exists := marker[verKey]; exists {
				if _, ok := strictIntAny(val); !ok {
					return evidence.NewEvidenceError("invalid_artifact_version:" + primary)
				}
			}
		}
	}
	return nil
}

func emitVerifiedArtifact(kind string, details map[string]any, err error, hasRoots bool) int {
	if err != nil {
		return handleVerifyError(err, hasRoots)
	}
	out := cloneTopMap(details)
	out["artifact_type"] = kind
	return emitResult(exitOK, commandResult{
		Command: "verify", Status: "verified", Completeness: "complete",
		Limitations: []string{}, Details: out,
	})
}

func dispatchVerify(target string, rawSourceRoots []string) int {
	kinds, isFile, err := identifyVerifyArtifact(target)
	if err != nil {
		return handleVerifyError(err, false)
	}
	if len(rawSourceRoots) > 0 && !acceptsSourceRoots(kinds) {
		return emitBlocked("verify", "verify.source_root", "only comparison/engine-comparison accept source roots")
	}
	remaps, err := parseVerifySourceRoots(rawSourceRoots)
	if err != nil {
		return handleContractOrIOError("verify", err)
	}
	hasRoots, ctx := len(remaps) > 0, context.Background()

	switch {
	case kinds["plan"]:
		return verifyPlanTarget(target, isFile)
	case kinds["batch"]:
		return verifyBatchTarget(target)
	case kinds["run"]:
		res, vErr := analysis.VerifyRun(target)
		if vErr != nil {
			return handleVerifyError(vErr, hasRoots)
		}
		return emitResult(res.ExitCode, commandResult{
			Command: "verify", Status: res.Status, Completeness: res.Completeness,
			Limitations: res.Limitations, Details: res.Details,
		})
	case kinds["studio-report"]:
		return handleVerifyError(evidence.NewEvidenceError("studio_report_not_verifiable"), hasRoots)
	}

	if err := checkVerifyMarkers(target, kinds); err != nil {
		return handleVerifyError(err, hasRoots)
	}
	switch {
	case kinds["comparison"]:
		details, vErr := reporting.VerifyComparison(ctx, target, remaps)
		return emitVerifiedArtifact("comparison", details, vErr, hasRoots)
	case kinds["engine-comparison"]:
		details, vErr := reporting.VerifyEngineComparisonV2(ctx, target, remaps)
		return emitVerifiedArtifact("engine-comparison", details, vErr, hasRoots)
	default:
		return handleVerifyError(evidence.NewEvidenceError("unsupported_verify_artifact"), hasRoots)
	}
}
