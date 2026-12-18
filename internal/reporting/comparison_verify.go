package reporting

import (
	"bytes"
	"context"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

// ReadVerifiedComparison reads, validates, and deterministically recomputes comparison.json
// against its referenced runs and optional performance overhead evidence,
// matching cli/src/inferyard/reporting/comparison_report.py:read_verified_comparison.
func ReadVerifiedComparison(
	ctx context.Context,
	root string,
	sourceRoots [][2]string,
) (map[string]any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	compPath, err := evidence.LocalFile(root, "comparison.json")
	if err != nil {
		return nil, err
	}
	savedRaw, err := evidence.ReadJSON(compPath)
	if err != nil {
		return nil, err
	}
	saved, _ := savedRaw.(map[string]any)
	if err := evidence.RequireCore(saved, "comparison"); err != nil {
		return nil, err
	}
	if err := evidence.RequireVersion(saved, "format_version", comparisonSupportedFormats, "comparison"); err != nil {
		return nil, err
	}
	if err := RequireOnlyFilesWithReason(root, []string{"comparison.json"}, "comparison_format_invalid"); err != nil {
		return nil, err
	}

	sources, err := extractSavedSourceRuns(saved)
	if err != nil {
		return nil, err
	}
	paths := make([]string, 2)
	for i, ref := range sources {
		rawPath, exists := ref["path"]
		if !exists {
			return nil, evidence.NewEvidenceError("comparison_format_invalid")
		}
		pathStr, okStr := rawPath.(string)
		if !okStr {
			return nil, evidence.NewEvidenceError("invalid_source_locator")
		}
		resolved, err := resolveSourceFrom(root, pathStr, sourceRoots)
		if err != nil {
			return nil, err
		}
		paths[i] = resolved
	}

	loaded := [2]*analysis.TrialData{}
	expectedSources := make([]map[string]any, 2)
	for i, p := range paths {
		td, err := analysis.ComparisonInput(p, true)
		if err != nil {
			return nil, err
		}
		loaded[i] = td
		cp := cloneMap(td.SourceRef)
		cp["path"] = sources[i]["path"]
		expectedSources[i] = cp
	}
	if !canonicalEqual(sources, expectedSources) {
		return nil, evidence.NewEvidenceError("report_comparison_sources_or_order_mismatch")
	}

	if _, exists := saved["performance_evidence"]; exists {
		return nil, evidence.NewEvidenceError("comparison_format_invalid")
	}
	mode, err := extractRequestedMode(saved)
	if err != nil {
		return nil, err
	}

	expected, err := buildComparisonWithLoaded(ctx, paths[0], paths[1], BuildComparisonOptions{
		Mode:        mode,
		SourceRoots: sourceRoots,
	}, &loaded)
	if err != nil {
		return nil, err
	}
	if err := retainComparisonLocations(expected, saved); err != nil {
		return nil, err
	}

	savedBytes, err := canonicaljson.MarshalCompact(saved)
	if err != nil {
		return nil, evidence.NewEvidenceError("comparison_format_invalid")
	}
	expectedBytes, err := canonicaljson.MarshalCompact(expected)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(savedBytes, expectedBytes) {
		return nil, evidence.NewEvidenceError("comparison_recomputation_mismatch")
	}
	return expected, nil
}

// VerifyComparison verifies comparison.json offline and returns the standard verification payload,
// matching cli/src/inferyard/reporting/comparison_report.py:verify_comparison.
func VerifyComparison(
	ctx context.Context,
	root string,
	sourceRoots [][2]string,
) (map[string]any, error) {
	if _, err := ReadVerifiedComparison(ctx, root, sourceRoots); err != nil {
		return nil, err
	}
	return map[string]any{"verified": true, "source_runs": 2}, nil
}

func extractSavedSourceRuns(saved map[string]any) ([]map[string]any, error) {
	raw, exists := saved["source_runs"]
	if !exists {
		return nil, evidence.NewEvidenceError("comparison_format_invalid")
	}
	items, ok := raw.([]any)
	if !ok || len(items) != 2 {
		return nil, evidence.NewEvidenceError("comparison_format_invalid")
	}
	out := make([]map[string]any, 2)
	for i, item := range items {
		m, okM := item.(map[string]any)
		if !okM {
			return nil, evidence.NewEvidenceError("comparison_format_invalid")
		}
		out[i] = m
	}
	return out, nil
}

func extractRequestedMode(saved map[string]any) (string, error) {
	rawMode, exists := saved["requested_mode"]
	if !exists {
		return "", evidence.NewEvidenceError("comparison_format_invalid")
	}
	if rawMode == nil {
		return "", nil
	}
	mode, ok := rawMode.(string)
	if !ok {
		return "", evidence.NewEvidenceError("unsupported_comparison_mode")
	}
	return mode, nil
}
