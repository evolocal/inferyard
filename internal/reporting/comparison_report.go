package reporting

import (
	"context"
	"path/filepath"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	// ComparisonFormatVersion is the active offline comparison.json format version.
	ComparisonFormatVersion = 6
)

var comparisonSupportedFormats = []any{ComparisonFormatVersion}

// BuildComparisonOptions configures offline pair comparison in BuildComparison and WriteComparison.
type BuildComparisonOptions struct {
	Mode        string
	SourceRoots [][2]string
}

// BuildComparison evaluates an offline pair comparison between leftDir and rightDir,
// matching cli/src/inferyard/reporting/comparison_report.py:build_comparison.
func BuildComparison(ctx context.Context, leftDir, rightDir string, opts BuildComparisonOptions) (map[string]any, error) {
	return buildComparisonWithLoaded(ctx, leftDir, rightDir, opts, nil)
}

func buildComparisonWithLoaded(
	ctx context.Context,
	leftDir, rightDir string,
	opts BuildComparisonOptions,
	preloaded *[2]*analysis.TrialData,
) (map[string]any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	formatVersion := ComparisonFormatVersion

	var leftTD, rightTD *analysis.TrialData
	if preloaded != nil {
		leftTD, rightTD = preloaded[0], preloaded[1]
	} else {
		var err error
		leftTD, err = analysis.ComparisonInput(leftDir, false)
		if err != nil {
			return nil, err
		}
		rightTD, err = analysis.ComparisonInput(rightDir, false)
		if err != nil {
			return nil, err
		}
	}

	result, err := analysis.CompareTrials(leftTD, rightTD, analysis.CompareTrialsOptions{
		Mode: opts.Mode,
	})
	if err != nil {
		return nil, err
	}

	var requestedMode any
	if opts.Mode != "" {
		requestedMode = opts.Mode
	}
	sides := make([]map[string]any, 2)
	for i, td := range []*analysis.TrialData{leftTD, rightTD} {
		sides[i] = map[string]any{
			"run_id":          td.Run["run_id"],
			"completeness":    td.Summary["completeness"],
			"counts":          td.Summary["counts"],
			"completion_rate": td.Summary["completion_rate"],
			"quality":         td.Summary["quality"],
			"performance":     td.Summary["performance"],
		}
	}

	result["schema_version"] = analysis.SchemaVersion
	result["format_version"] = formatVersion
	result["requested_mode"] = requestedMode
	result["source_runs"] = []map[string]any{cloneMap(leftTD.SourceRef), cloneMap(rightTD.SourceRef)}
	result["difference_direction"] = "right_minus_left"
	result["sides"] = sides
	return result, nil
}

// WriteComparison writes relative-path comparison.json into outDir while returning the in-memory
// comparison document with absolute source_runs[*].path and performance_evidence[*].source.path,
// matching cli/src/inferyard/reporting/comparison_report.py:write_comparison.
func WriteComparison(
	ctx context.Context,
	leftDir, rightDir, outDir string,
	opts BuildComparisonOptions,
) (map[string]any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	leftTD, err := analysis.ComparisonInput(leftDir, true)
	if err != nil {
		return nil, err
	}
	rightTD, err := analysis.ComparisonInput(rightDir, true)
	if err != nil {
		return nil, err
	}
	loaded := [2]*analysis.TrialData{leftTD, rightTD}
	result, err := buildComparisonWithLoaded(ctx, leftDir, rightDir, opts, &loaded)
	if err != nil {
		return nil, err
	}
	sources := []string{leftDir, rightDir}
	if outDir == "" {
		return nil, evidence.NewEvidenceError("unsafe_evidence_path")
	}
	resolvedOut, err := evidence.ResolvePath(outDir)
	if err != nil {
		return nil, evidence.NewEvidenceError("unsafe_evidence_path")
	}
	stored := cloneMap(result)
	relativeComparison(stored, resolvedOut)
	raw, err := canonicaljson.MarshalCompact(stored)
	if err != nil {
		return nil, err
	}
	if err := WriteFiles(outDir, sources, map[string][]byte{"comparison.json": raw}); err != nil {
		return nil, err
	}
	return result, nil
}

func comparisonLocations(doc map[string]any) []map[string]any {
	locs := make([]map[string]any, 0, 2)
	for _, ref := range asMapSlice(doc["source_runs"]) {
		locs = append(locs, ref)
	}
	return locs
}

func relativeComparison(doc map[string]any, resolvedOut string) {
	for _, ref := range comparisonLocations(doc) {
		if p, ok := ref["path"].(string); ok {
			ref["path"] = evidence.RelativeSource(p, resolvedOut)
		}
	}
}

func retainComparisonLocations(expected, saved map[string]any) error {
	expLocs := comparisonLocations(expected)
	savLocs := comparisonLocations(saved)
	if len(expLocs) != len(savLocs) {
		return evidence.NewEvidenceError("comparison_sources_mismatch")
	}
	for i := range expLocs {
		p, ok := savLocs[i]["path"].(string)
		if !ok {
			return evidence.NewEvidenceError("comparison_format_invalid")
		}
		expLocs[i]["path"] = p
	}
	return nil
}

func resolveSourceFrom(root, value string, sourceRoots [][2]string) (string, error) {
	if value == "" || strings.ContainsRune(value, '\x00') {
		return "", evidence.NewEvidenceError("invalid_source_locator")
	}
	resolvedRoot, err := evidence.ResolvePath(root)
	if err != nil {
		return "", evidence.NewEvidenceError("invalid_source_locator")
	}
	target := value
	if !filepath.IsAbs(target) && !hasWinDrivePrefix(target) {
		target = evidence.JoinRaw(resolvedRoot, filepath.FromSlash(target))
	}
	resolvedTarget, err := evidence.ResolvePath(target)
	if err != nil {
		return "", evidence.NewEvidenceError("invalid_source_locator")
	}
	return evidence.ResolveSource(resolvedTarget, sourceRoots)
}

func hasWinDrivePrefix(p string) bool {
	return len(p) >= 2 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) && p[1] == ':'
}

func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []any:
		if x == nil {
			return nil
		}
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneValue(item)
		}
		return out
	case []map[string]any:
		if x == nil {
			return nil
		}
		out := make([]map[string]any, len(x))
		for i, item := range x {
			out[i] = cloneMap(item)
		}
		return out
	case []string:
		if x == nil {
			return nil
		}
		out := make([]string, len(x))
		copy(out, x)
		return out
	default:
		return v
	}
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = cloneValue(v)
	}
	return out
}
