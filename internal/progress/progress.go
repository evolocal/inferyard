package progress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
	"inferyard/internal/store"
)

const (
	// ProgressVersion is the wire schema version emitted by InspectWorkspace.
	ProgressVersion = 2

	maxPreparationBytes = 16 * 1024 * 1024
)

var validBundleNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// InspectOptions configures offline workspace progress inspection.
type InspectOptions struct {
	Workspace   string
	Results     string
	Reports     string
	WorkspaceDB *store.WorkspaceDB
}

// ArtifactError reports an unreadable, missing, or malformed workspace artifact.
type ArtifactError struct {
	Reason string
	Cause  error
}

func (e *ArtifactError) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return e.Reason + ": " + e.Cause.Error()
	}
	return e.Reason
}

func (e *ArtifactError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func unreadableErr(cause error) error {
	return &ArtifactError{Reason: "workspace_artifact_unreadable", Cause: cause}
}

func normalizeCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// InspectWorkspace inspects an initialized community workspace and returns the
// progress_version=2 document matching cli/src/inferyard/application/workspace_progress.py.
func InspectWorkspace(ctx context.Context, opts InspectOptions) (map[string]any, error) {
	ctx = normalizeCtx(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	workspace, err := resolveStrict(opts.Workspace)
	if err != nil {
		return nil, unreadableErr(err)
	}
	results := filepath.Join(workspace, "results")
	if opts.Results != "" {
		results, err = resolveNonStrict(opts.Results)
		if err != nil {
			return nil, unreadableErr(err)
		}
	}
	reports := filepath.Join(workspace, "reports")
	if opts.Reports != "" {
		reports, err = resolveNonStrict(opts.Reports)
		if err != nil {
			return nil, unreadableErr(err)
		}
	}

	initialized, err := readPreparation(filepath.Join(workspace, "preparation.json"), "community_init.v1")
	if err != nil {
		return nil, err
	}
	if err := validateWorkspacePreflights(ctx, workspace); err != nil {
		return nil, err
	}
	preflight, err := latestPreflight(workspace)
	if err != nil {
		return nil, err
	}
	candidateRecords, err := loadCandidates(ctx, workspace)
	if err != nil {
		return nil, err
	}
	boundRecords, err := loadBindings(ctx, workspace)
	if err != nil {
		return nil, err
	}
	runs, err := loadRunRecords(ctx, workspace, results, opts.WorkspaceDB)
	if err != nil {
		return nil, err
	}
	bundleNames, err := initializedBundleNames(initialized)
	if err != nil {
		return nil, err
	}
	scopeNames, err := scopeBundleNames(initialized, bundleNames)
	if err != nil {
		return nil, err
	}

	bundleStates := make([]map[string]any, 0, len(bundleNames))
	scopeSources := make([]string, 0)
	for _, name := range bundleNames {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		bundlePath, err := resolveStrict(filepath.Join(workspace, "bundles", name+".json"))
		if err != nil {
			return nil, unreadableErr(err)
		}
		matchedCandidates, err := matchingBundleCandidates(candidateRecords, workspace, name, bundlePath)
		if err != nil {
			return nil, err
		}
		state, reportRuns, err := buildBundleState(
			ctx, workspace, name, bundlePath, preflight, matchedCandidates, boundRecords, runs, results,
		)
		if err != nil {
			return nil, err
		}
		bundleStates = append(bundleStates, state)
		if len(reportRuns) > 0 && scopeNames[name] {
			scopeSources = append(scopeSources, reportRuns...)
		}
	}

	scopeBundles := make([]map[string]any, 0, len(scopeNames))
	for _, b := range bundleStates {
		if name, _ := b["bundle"].(string); scopeNames[name] {
			scopeBundles = append(scopeBundles, b)
		}
	}
	completed := completedScopeSources(scopeBundles, scopeSources)
	report, err := inspectReportState(ctx, workspace, completed, reports, opts.WorkspaceDB)
	if err != nil {
		return nil, err
	}
	action, nextCmd := nextWorkspaceAction(scopeBundles, report, completed, reports)

	preflightStatus := "missing"
	var preflightPath any
	if preflight != "" {
		preflightStatus = "ok"
		preflightPath = preflight
	}
	return map[string]any{
		"kind":             "progress",
		"progress_version": int64(ProgressVersion),
		"workspace":        workspace,
		"device_preflight": map[string]any{
			"status": preflightStatus,
			"path":   preflightPath,
		},
		"bundles":                bundleStates,
		"report":                 report,
		"next_action":            action,
		"next_command":           nextCmd,
		"default_scope_complete": len(scopeBundles) > 0 && action == "done",
	}, nil
}

func initializedBundleNames(initialized map[string]any) ([]string, error) {
	raw, ok := initialized["bundles"].([]any)
	if !ok || len(raw) == 0 {
		return nil, unreadableErr(errors.New("bundles missing or empty"))
	}
	parsed := make([]string, 0, len(raw))
	seen := make(map[string]bool, len(raw))
	for _, item := range raw {
		rec, ok := item.(map[string]any)
		if !ok {
			return nil, unreadableErr(errors.New("bundle entry must be object"))
		}
		name, ok := rec["bundle"].(string)
		if !ok || !validBundleNameRe.MatchString(name) || seen[name] {
			return nil, unreadableErr(errors.New("invalid or duplicate bundle name"))
		}
		seen[name] = true
		parsed = append(parsed, name)
	}
	return parsed, nil
}

func scopeBundleNames(initialized map[string]any, bundleNames []string) (map[string]bool, error) {
	if rawVal, exists := initialized["default_bundles"]; exists {
		raw, ok := rawVal.([]any)
		if !ok || len(raw) == 0 {
			return nil, unreadableErr(errors.New("default_bundles must be non-empty list"))
		}
		allowed := make(map[string]bool, len(bundleNames))
		for _, n := range bundleNames {
			allowed[n] = true
		}
		parsed := make(map[string]bool, len(raw))
		for _, item := range raw {
			name, ok := item.(string)
			if !ok || !allowed[name] || parsed[name] {
				return nil, unreadableErr(errors.New("invalid default_bundles entry"))
			}
			parsed[name] = true
		}
		return parsed, nil
	}
	if bundles.IsStandardWorkspaceBundleSet(bundleNames) {
		defBundles, err := bundles.DefaultBundles()
		if err != nil {
			return nil, err
		}
		out := make(map[string]bool, len(defBundles))
		for _, n := range defBundles {
			out[n] = true
		}
		return out, nil
	}
	out := make(map[string]bool, len(bundleNames))
	for _, n := range bundleNames {
		out[n] = true
	}
	return out, nil
}

func completedScopeSources(scopeBundles []map[string]any, scopeSources []string) []string {
	for _, b := range scopeBundles {
		if phase, _ := b["phase"].(string); phase != "run_complete" {
			return nil
		}
	}
	return scopeSources
}

func nextWorkspaceAction(
	scopeBundles []map[string]any,
	report map[string]any,
	completed []string,
	reportsRoot string,
) (string, any) {
	for _, b := range scopeBundles {
		na, _ := b["next_action"].(string)
		if na != "none" {
			action := na
			if na == "resume" {
				action = "run"
			}
			var cmd any
			if s, ok := b["next_command"].(string); ok {
				cmd = s
			}
			return action, cmd
		}
	}
	if status, _ := report["status"].(string); status == "missing" {
		parts := make([]string, 0, len(completed)+4)
		parts = append(parts, "report", "--runs")
		parts = append(parts, completed...)
		parts = append(parts, "--out", newOutput(reportsRoot, "summary"))
		return "report", formatCommand(parts...)
	}
	return "done", nil
}

func inspectReportState(
	ctx context.Context,
	workspace string,
	completed []string,
	reportsRoot string,
	wdb *store.WorkspaceDB,
) (map[string]any, error) {
	root := reportsRoot
	if root == "" {
		root = filepath.Join(workspace, "reports")
	}
	markers, err := artifactPaths(root, "studio.json")
	if err != nil {
		return nil, err
	}
	dbReportsByDir := map[string]store.ReportSummaryRow{}
	if wdb != nil && len(markers) > 0 {
		rows, lErr := wdb.ListReportSummaries(ctx, store.Budget{})
		if lErr != nil {
			if store.IsClosedError(lErr) {
				return nil, lErr
			}
		} else {
			for _, row := range rows {
				if row.ReportPath != "" {
					dir := filepath.Clean(row.ReportPath)
					if filepath.Base(dir) == "studio.json" {
						dir = filepath.Dir(dir)
					}
					dbReportsByDir[dir] = row
					if resolved, rErr := resolveNonStrict(dir); rErr == nil {
						dbReportsByDir[resolved] = row
					}
				}
			}
		}
	}
	type matchedReport struct {
		dir  string
		runs []string
	}
	var matching []matchedReport
	for _, marker := range markers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		parent := filepath.Dir(marker)
		if wdb != nil {
			if st, sErr := os.Lstat(marker); sErr == nil && st.Mode().IsRegular() {
				canonParent, _ := resolveNonStrict(parent)
				row, ok := dbReportsByDir[canonParent]
				if !ok {
					row, ok = dbReportsByDir[filepath.Clean(parent)]
				}
				if ok && row.SourceSize == st.Size() && row.SourceMTimeNS == st.ModTime().UnixNano() && len(row.RunPaths) > 0 {
					paths := make([]string, 0, len(row.RunPaths))
					pathSet := make(map[string]bool, len(row.RunPaths))
					resolvedAll := true
					for _, srcPath := range row.RunPaths {
						resolved, rErr := evidence.ResolveSourceFrom(parent, srcPath, nil)
						if rErr != nil {
							resolvedAll = false
							break
						}
						paths = append(paths, resolved)
						pathSet[resolved] = true
					}
					if resolvedAll {
						if len(completed) > 0 && isSubset(completed, pathSet) {
							matching = append(matching, matchedReport{dir: parent, runs: paths})
						}
						continue
					}
				}
			}
		}
		saved, err := reporting.ReadStudioReport(parent)
		if err != nil {
			return nil, err
		}
		rawRuns, ok := saved["runs"].([]any)
		if !ok {
			return nil, unreadableErr(errors.New("studio report runs missing"))
		}
		paths := make([]string, 0, len(rawRuns))
		pathSet := make(map[string]bool, len(rawRuns))
		for _, rawRun := range rawRuns {
			runMap, ok := rawRun.(map[string]any)
			if !ok {
				return nil, unreadableErr(errors.New("studio report run entry invalid"))
			}
			src, ok := runMap["source"].(map[string]any)
			if !ok {
				return nil, unreadableErr(errors.New("studio report source missing"))
			}
			srcPath, ok := src["path"].(string)
			if !ok {
				return nil, unreadableErr(errors.New("studio report source path missing"))
			}
			resolved, err := evidence.ResolveSourceFrom(parent, srcPath, nil)
			if err != nil {
				return nil, err
			}
			paths = append(paths, resolved)
			pathSet[resolved] = true
		}
		if len(completed) > 0 && isSubset(completed, pathSet) {
			matching = append(matching, matchedReport{dir: parent, runs: paths})
		}
	}
	if len(matching) == 0 {
		return map[string]any{"status": "missing", "path": nil, "runs": []string{}}, nil
	}
	dirs := make([]string, len(matching))
	for i, m := range matching {
		dirs[i] = m.dir
	}
	bestDir, err := latestPath(dirs)
	if err != nil {
		return nil, err
	}
	var bestRuns []string
	for _, m := range matching {
		if m.dir == bestDir {
			bestRuns = m.runs
			break
		}
	}
	if bestRuns == nil {
		bestRuns = []string{}
	}
	return map[string]any{"status": "present", "path": bestDir, "runs": bestRuns}, nil
}

func isSubset(need []string, have map[string]bool) bool {
	for _, item := range need {
		if !have[item] {
			return false
		}
	}
	return true
}
