package progress

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/reporting"
	"inferyard/internal/store"
)

const (
	ProgressVersion     = 2
	maxPreparationBytes = 16 * 1024 * 1024
)

var (
	validBundleNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	candidateKinds    = []string{"config_candidate.v1", "local-engine-candidate.v1"}
	bindingKinds      = []string{"config_binding.v1", "local-engine-binding-output.v1"}
)

type InspectOptions struct {
	Workspace, Results, Reports string
	WorkspaceDB                 *store.WorkspaceDB
}

type WorkspaceProgress struct {
	Kind                 string            `json:"kind"`
	ProgressVersion      int               `json:"progress_version"`
	Workspace            string            `json:"workspace"`
	DevicePreflight      ProgressPreflight `json:"device_preflight"`
	Bundles              []BundleProgress  `json:"bundles"`
	Report               ProgressReport    `json:"report"`
	NextAction           string            `json:"next_action"`
	NextCommand          *string           `json:"next_command"`
	DefaultScopeComplete bool              `json:"default_scope_complete"`
}

type ProgressPreflight struct {
	Status string  `json:"status"`
	Path   *string `json:"path"`
}

type ProgressRun struct {
	Path     string `json:"path"`
	Complete bool   `json:"complete"`
	Sealed   bool   `json:"sealed"`
}

type BundleProgress struct {
	Bundle        string          `json:"bundle"`
	DisplayName   json.RawMessage `json:"display_name,omitempty"`
	Description   json.RawMessage `json:"description,omitempty"`
	Phase         string          `json:"phase"`
	CandidatePath *string         `json:"candidate_path"`
	BoundPath     *string         `json:"bound_path"`
	Runs          []ProgressRun   `json:"runs"`
	NextAction    string          `json:"next_action"`
	NextCommand   *string         `json:"next_command"`
	BlockedReason *string         `json:"blocked_reason"`
}

type ProgressReport struct {
	Status string   `json:"status"`
	Path   *string  `json:"path"`
	Runs   []string `json:"runs"`
}

type prepRecord struct {
	dir    string
	record map[string]any
}

type runRecord struct {
	path, runID, trialID, planSHA256, executionMode, bundleSHA256, completeness, configBundlePath string
	summary                                                                                       ProgressRun
	planSHAMismatch, diagnostic, hasDurationWorkload, resumableNotExec                            bool
	planTrials, planRuntimeBindings                                                               []string
}

func unreadableErr(cause error) error { return fmt.Errorf("workspace_artifact_unreadable: %w", cause) }

func InspectWorkspace(ctx context.Context, opts InspectOptions) (map[string]any, error) {
	wp, err := InspectWorkspaceTyped(ctx, opts)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(wp)
	if err != nil {
		return nil, err
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, err
	}
	return val.(map[string]any), nil
}

func InspectWorkspaceTyped(ctx context.Context, opts InspectOptions) (WorkspaceProgress, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return WorkspaceProgress{}, err
	}
	workspace, err := evidence.ResolvePathStrict(opts.Workspace)
	if err != nil {
		return WorkspaceProgress{}, unreadableErr(err)
	}
	results, reports := filepath.Join(workspace, "results"), filepath.Join(workspace, "reports")
	for _, pair := range []struct {
		raw string
		dst *string
	}{{opts.Results, &results}, {opts.Reports, &reports}} {
		if pair.raw != "" {
			if *pair.dst, err = resolveNonStrict(pair.raw); err != nil {
				return WorkspaceProgress{}, unreadableErr(err)
			}
		}
	}
	initialized, err := readPreparation(filepath.Join(workspace, "preparation.json"), "community_init.v1")
	if err != nil {
		return WorkspaceProgress{}, err
	}
	preflight, preflightDoc, err := inspectPreflight(ctx, workspace)
	if err != nil {
		return WorkspaceProgress{}, err
	}
	candRecs, err := loadPrepRecords(ctx, filepath.Join(workspace, "candidates"), candidateKinds, "bundle", "candidate")
	if err != nil {
		return WorkspaceProgress{}, err
	}
	boundRecs, err := loadPrepRecords(ctx, filepath.Join(workspace, "bound"), bindingKinds, "candidate", "config")
	if err != nil {
		return WorkspaceProgress{}, err
	}
	runs, err := loadRunRecords(ctx, workspace, results, opts.WorkspaceDB)
	if err != nil {
		return WorkspaceProgress{}, err
	}
	bundleNames, scopeNames, err := parseWorkspaceBundles(initialized)
	if err != nil {
		return WorkspaceProgress{}, err
	}

	bundleStates := make([]BundleProgress, 0, len(bundleNames))
	var scopeBundles []BundleProgress
	var scopeSources []string
	for _, name := range bundleNames {
		if err := ctx.Err(); err != nil {
			return WorkspaceProgress{}, err
		}
		bundlePath, err := evidence.ResolvePathStrict(filepath.Join(workspace, "bundles", name+".json"))
		if err != nil {
			return WorkspaceProgress{}, unreadableErr(err)
		}
		rawBundle, bundleVal, err := readPrepFileAndJSON(bundlePath)
		if err != nil {
			return WorkspaceProgress{}, err
		}
		candPath, candDoc, err := latestMatchingCandidate(candRecs, initialized, workspace, name, bundlePath, rawBundle, bundleVal)
		if err != nil {
			return WorkspaceProgress{}, err
		}
		state, reportRuns, err := buildBundleState(ctx, workspace, name, bundlePath, bundleVal, preflightDoc, candPath, candDoc, boundRecs, runs, results)
		if err != nil {
			return WorkspaceProgress{}, err
		}
		bundleStates = append(bundleStates, state)
		if scopeNames[name] {
			scopeBundles = append(scopeBundles, state)
			scopeSources = append(scopeSources, reportRuns...)
		}
	}
	completed := scopeSources
	if slices.ContainsFunc(scopeBundles, func(b BundleProgress) bool { return b.Phase != "run_complete" }) {
		completed = nil
	}
	report, err := inspectReportState(ctx, workspace, completed, reports, opts.WorkspaceDB)
	if err != nil {
		return WorkspaceProgress{}, err
	}
	action, nextCmd := "done", (*string)(nil)
	for _, b := range scopeBundles {
		if b.NextAction != "none" {
			action, nextCmd = b.NextAction, b.NextCommand
			if action == "resume" {
				action = "run"
			}
			break
		}
	}
	if action == "done" && report.Status == "missing" {
		action = "report"
		nextCmd = optStr(formatCommand(append(append([]string{"report", "--runs"}, completed...), "--out", newOutput(reports, "summary"))...))
	}
	return WorkspaceProgress{
		Kind: "progress", ProgressVersion: ProgressVersion, Workspace: workspace,
		DevicePreflight: preflight, Bundles: bundleStates, Report: report,
		NextAction: action, NextCommand: nextCmd, DefaultScopeComplete: len(scopeBundles) > 0 && action == "done",
	}, nil
}

func inspectPreflight(ctx context.Context, workspace string) (ProgressPreflight, map[string]any, error) {
	root := filepath.Join(workspace, "preflight")
	files, err := artifactPaths(root, "device-preflight.json")
	if err != nil {
		return ProgressPreflight{}, nil, err
	}
	slices.SortFunc(files, comparePathParts)
	if direct := filepath.Join(root, "device-preflight.json"); pathExists(direct) {
		files = append([]string{direct}, files...)
	}
	var bestPath string
	var bestMtime int64
	var bestRec map[string]any
	for i, p := range files {
		if err := ctx.Err(); err != nil {
			return ProgressPreflight{}, nil, err
		}
		_, val, err := readPrepFileAndJSON(p)
		if err != nil {
			return ProgressPreflight{}, nil, err
		}
		rec, _ := val.(map[string]any)
		hw, _ := rec["hardware"].(map[string]any)
		recom, _ := rec["recommendation"].(map[string]any)
		if rec["kind"] != "device_preflight.v1" || hw == nil || recom == nil {
			return ProgressPreflight{}, nil, unreadableErr(errors.New("invalid preflight document"))
		}
		info, err := os.Stat(p)
		if err != nil {
			return ProgressPreflight{}, nil, err
		}
		if mt := info.ModTime().UnixNano(); i == 0 || mt > bestMtime || (mt == bestMtime && p > bestPath) {
			bestPath, bestMtime, bestRec = p, mt, rec
		}
	}
	if bestPath == "" {
		return ProgressPreflight{Status: "missing"}, nil, nil
	}
	return ProgressPreflight{Status: "ok", Path: &bestPath}, bestRec, nil
}

func loadPrepRecords(ctx context.Context, root string, kinds []string, refKey, readableKey string) ([]prepRecord, error) {
	markers, err := artifactPaths(root, "preparation.json")
	if err != nil {
		return nil, err
	}
	records := make([]prepRecord, 0, len(markers))
	for _, marker := range markers {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rec, err := readPreparation(marker, kinds...)
		if err != nil {
			return nil, err
		}
		target, err := requiredPath(rec, readableKey)
		if err == nil {
			_, err = requiredPath(rec, refKey)
		}
		if err == nil {
			_, err = os.ReadFile(target)
		}
		if err != nil {
			return nil, err
		}
		records = append(records, prepRecord{dir: filepath.Dir(marker), record: rec})
	}
	return records, nil
}

func parseWorkspaceBundles(initialized map[string]any) ([]string, map[string]bool, error) {
	raw, ok := initialized["bundles"].([]any)
	if !ok || len(raw) == 0 {
		return nil, nil, unreadableErr(errors.New("bundles missing or empty"))
	}
	names, allowed := make([]string, 0, len(raw)), make(map[string]bool, len(raw))
	for _, item := range raw {
		rec, _ := item.(map[string]any)
		if name := strVal(rec, "bundle"); !validBundleNameRe.MatchString(name) || allowed[name] {
			return nil, nil, unreadableErr(errors.New("invalid or duplicate bundle name"))
		} else {
			allowed[name] = true
			names = append(names, name)
		}
	}
	if rawVal, exists := initialized["default_bundles"]; exists {
		rawDef, ok := rawVal.([]any)
		if !ok || len(rawDef) == 0 {
			return nil, nil, unreadableErr(errors.New("default_bundles must be non-empty list"))
		}
		scope := make(map[string]bool, len(rawDef))
		for _, item := range rawDef {
			if name, ok := item.(string); !ok || !allowed[name] || scope[name] {
				return nil, nil, unreadableErr(errors.New("invalid default_bundles entry"))
			}
			scope[item.(string)] = true
		}
		return names, scope, nil
	}
	if bundles.IsStandardWorkspaceBundleSet(names) {
		defBundles, err := bundles.DefaultBundles()
		if err != nil {
			return nil, nil, err
		}
		scope := make(map[string]bool, len(defBundles))
		for _, n := range defBundles {
			scope[n] = true
		}
		return names, scope, nil
	}
	return names, allowed, nil
}

func hasPendingBundleSync(prep map[string]any, workspace, name string, currentRaw []byte) bool {
	bundlesDir := filepath.Join(workspace, "bundles")
	info, err := os.Lstat(bundlesDir)
	if err != nil || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 || !info.IsDir() || !fileio.IsRegularNonSymlink(filepath.Join(bundlesDir, name+".json")) {
		return false
	}
	expectedRaw, err := bundles.BundleBytes(name)
	curSHA := evidence.SHA256Bytes(currentRaw)
	if err != nil || curSHA == evidence.SHA256Bytes(expectedRaw) {
		return false
	}
	for _, item := range mapSlice(prep["bundles"]) {
		if item["bundle"] == name {
			recorded := strVal(item, "bundle_sha256")
			if recorded == "" && prep["bundle"] == name {
				recorded = strVal(prep, "bundle_sha256")
			}
			return recorded != "" && curSHA == recorded && item["bundle_source"] == "builtin"
		}
	}
	return false
}

func latestMatchingCandidate(records []prepRecord, prep map[string]any, workspace, name, bundlePath string, rawBundle []byte, bundleVal any) (string, map[string]any, error) {
	if hasPendingBundleSync(prep, workspace, name, rawBundle) {
		return "", nil, nil
	}
	bundleMap, _ := bundleVal.(map[string]any)
	expectedVersion, hasVer := bundleMap["version"].(string)
	return latestMatchingPrep(records, "bundle", bundlePath, func(rec map[string]any) bool {
		if !hasVer {
			return true
		}
		if raw, err := os.ReadFile(strVal(rec, "candidate")); err == nil {
			if parsed, err := config.ParseTOML(raw, "candidate", "invalid"); err == nil {
				if decl, _ := parsed["bundle"].(map[string]any); decl != nil {
					if v, ok := decl["version"].(string); ok {
						return v == expectedVersion
					}
				}
			}
		}
		return true
	})
}

func latestMatchingPrep(records []prepRecord, refKey, targetResolved string, keep func(map[string]any) bool) (string, map[string]any, error) {
	byDir := make(map[string]map[string]any)
	var dirs []string
	for _, rec := range records {
		if resolved, err := resolveNonStrict(strVal(rec.record, refKey)); err == nil && resolved == targetResolved && (keep == nil || keep(rec.record)) {
			byDir[rec.dir] = rec.record
			dirs = append(dirs, rec.dir)
		}
	}
	best, err := latestPath(dirs)
	return best, byDir[best], err
}

func buildBundleState(
	ctx context.Context, workspace, name, bundlePath string, bundleVal any, preflightDoc map[string]any,
	candidatePath string, candidate map[string]any, boundRecords []prepRecord, runs []runRecord, resultsRoot string,
) (BundleProgress, []string, error) {
	bundleMap, _ := bundleVal.(map[string]any)
	bundleSHA, _ := canonicaljson.Digest(bundleVal, true)
	var boundPath string
	var bound map[string]any
	if candResolved, err := resolveNonStrict(strVal(candidate, "candidate")); err == nil {
		if boundPath, bound, err = latestMatchingPrep(boundRecords, "candidate", candResolved, nil); err != nil {
			return BundleProgress{}, nil, err
		}
	}
	externalResults := resultsRoot != "" && resultsRoot != filepath.Join(workspace, "results")
	var matching []runRecord
	runSummaries := []ProgressRun{}
	for _, rec := range runs {
		if !rec.diagnostic && rec.bundleSHA256 != "" && rec.bundleSHA256 == bundleSHA &&
			(!externalResults || runMetaBelongsToWorkspace(workspace, bundlePath, rec.planRuntimeBindings, rec.configBundlePath)) {
			matching = append(matching, rec)
			runSummaries = append(runSummaries, rec.summary)
		}
	}
	result := BundleProgress{
		Bundle: name, Phase: "preflight_missing", CandidatePath: optStr(candidatePath),
		BoundPath: optStr(boundPath), Runs: runSummaries, NextAction: "device_check",
	}
	var reportRuns []string
	switch {
	case preflightDoc == nil:
		result.NextCommand = optStr(formatCommand("device-check", "--json", "--out", newOutput(filepath.Join(workspace, "preflight"), "device")))
	case candidate == nil:
		result.Phase, result.NextAction = "candidate_missing", "prepare_candidate"
		hw, _ := preflightDoc["hardware"].(map[string]any)
		platVal, hasPlat := hw["platform"]
		if !hasPlat {
			return BundleProgress{}, nil, unreadableErr(errors.New("preflight hardware.platform missing"))
		}
		system, _ := platVal.(string)
		optFlag, envVar := "--engine", "INFERYARD_ENGINE"
		if system == "Windows" {
			optFlag, envVar = "--runtime-receipt", "INFERYARD_RUNTIME_RECEIPT"
		}
		parts := []string{"config", "create", "--workspace", workspace, "--bundle", name}
		if externalResults {
			parts = append(parts, "--results", resultsRoot)
		}
		result.NextCommand = optStr(formatCommand(parts...) + fmt.Sprintf(` %s "${%s:?Set %s to the existing local asset}" `, optFlag, envVar, envVar) + shlexJoin([]string{"--out", newOutput(filepath.Join(workspace, "candidates"), name)}))
		if recom, _ := preflightDoc["recommendation"].(map[string]any); recom["status"] != "recommended" {
			result.BlockedReason = optStr(cmp.Or(strVal(recom, "reason"), "device_preflight_blocked"))
		}
		if system != "Darwin" && system != "Windows" {
			result.BlockedReason = optStr("unsupported_platform")
		}
	case bound == nil:
		candFile, err := requiredPath(candidate, "candidate")
		if err != nil {
			return BundleProgress{}, nil, err
		}
		result.Phase, result.NextAction = "bound_missing", "bind"
		result.NextCommand = optStr(formatCommand("config", "bind", "--candidate", candFile) + ` --pid "${INFERYARD_SERVER_PID:?Set the externally started service PID}" --endpoint "${INFERYARD_ENDPOINT:?Set the local service endpoint}" ` + shlexJoin([]string{"--out", newOutput(filepath.Join(workspace, "bound"), name)}))
	case len(matching) == 0:
		cfgFile, err := requiredPath(bound, "config")
		if err != nil {
			return BundleProgress{}, nil, err
		}
		result.Phase, result.NextAction, result.NextCommand = "run_missing", "run", optStr(formatCommand("run", "--config", cfgFile))
	default:
		groups, err := groupRunsByPlan(matching)
		if err != nil {
			return BundleProgress{}, nil, err
		}
		latest := groups[len(groups)-1]
		complete, attempt, err := inspectGroupProgress(latest)
		if err != nil {
			return BundleProgress{}, nil, err
		}
		if complete {
			result.Phase, result.NextAction = "run_complete", "none"
			for _, rec := range latest {
				if rec.summary.Complete && rec.summary.Path != "" {
					reportRuns = append(reportRuns, rec.summary.Path)
				}
			}
		} else {
			if attempt == nil {
				attempt = &latest[len(latest)-1]
			}
			action, cmdText, blocked, err := buildResumeCommand(attempt, bound)
			if err != nil {
				return BundleProgress{}, nil, err
			}
			result.Phase, result.NextAction, result.NextCommand, result.BlockedReason = "run_incomplete", action, optStr(cmdText), optStr(blocked)
		}
	}
	if bundleMap != nil {
		meta := bundles.EffectiveMetadata(bundleMap, name)
		result.DisplayName, result.Description = marshalLocalizedMeta(meta["display_name"]), marshalLocalizedMeta(meta["description"])
	}
	if bundles.IsContextSpeedBundle(bundleMap, name) {
		return result, nil, updateContextSpeed(ctx, workspace, &result, bundleVal, bound, resultsRoot, externalResults)
	}
	return result, reportRuns, nil
}

func inspectReportState(ctx context.Context, workspace string, completed []string, reportsRoot string, wdb *store.WorkspaceDB) (ProgressReport, error) {
	markers, err := artifactPaths(cmp.Or(reportsRoot, filepath.Join(workspace, "reports")), "studio.json")
	if err != nil {
		return ProgressReport{}, err
	}
	dbByDir := map[string]store.ReportSummaryRow{}
	if wdb != nil && len(markers) > 0 {
		rows, lErr := wdb.ListReportSummaries(ctx, store.Budget{})
		if lErr != nil && store.IsClosedError(lErr) {
			return ProgressReport{}, lErr
		}
		for _, row := range rows {
			if row.ReportPath != "" {
				dir := filepath.Clean(row.ReportPath)
				if filepath.Base(dir) == "studio.json" {
					dir = filepath.Dir(dir)
				}
				dbByDir[dir] = row
				if resolved, rErr := resolveNonStrict(dir); rErr == nil {
					dbByDir[resolved] = row
				}
			}
		}
	}
	matched := map[string][]string{}
	var dirs []string
	for _, marker := range markers {
		if err := ctx.Err(); err != nil {
			return ProgressReport{}, err
		}
		parent := filepath.Dir(marker)
		paths, ok := reportRunPathsFromDB(wdb, dbByDir, marker, parent)
		if !ok {
			saved, err := reporting.ReadStudioReport(parent)
			if err != nil {
				return ProgressReport{}, err
			}
			rep, err := reporting.StudioReportFromMap(saved)
			if err != nil {
				return ProgressReport{}, unreadableErr(err)
			}
			for _, r := range rep.Runs {
				resolved, err := evidence.ResolveSourceFrom(parent, r.Source.Path, nil)
				if err != nil {
					return ProgressReport{}, err
				}
				paths = append(paths, resolved)
			}
		}
		if len(completed) > 0 && !slices.ContainsFunc(completed, func(need string) bool { return !slices.Contains(paths, need) }) {
			matched[parent] = paths
			dirs = append(dirs, parent)
		}
	}
	if bestDir, err := latestPath(dirs); err != nil {
		return ProgressReport{}, err
	} else if bestDir != "" {
		return ProgressReport{Status: "present", Path: &bestDir, Runs: matched[bestDir]}, nil
	}
	return ProgressReport{Status: "missing", Runs: []string{}}, nil
}

func reportRunPathsFromDB(wdb *store.WorkspaceDB, byDir map[string]store.ReportSummaryRow, marker, parent string) ([]string, bool) {
	if wdb == nil {
		return nil, false
	}
	st, err := os.Lstat(marker)
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	canonParent, _ := resolveNonStrict(parent)
	row, ok := byDir[canonParent]
	if !ok {
		row, ok = byDir[filepath.Clean(parent)]
	}
	if !ok || row.SourceSize != st.Size() || row.SourceMTimeNS != st.ModTime().UnixNano() || len(row.RunPaths) == 0 {
		return nil, false
	}
	paths := make([]string, 0, len(row.RunPaths))
	for _, srcPath := range row.RunPaths {
		resolved, err := evidence.ResolveSourceFrom(parent, srcPath, nil)
		if err != nil {
			return nil, false
		}
		paths = append(paths, resolved)
	}
	return paths, true
}

// --- Runs & Plan History ---

func runRecordFromStoreRow(rawPath, resolved string, row store.RunRecord) runRecord {
	meta := analysis.ParseCompactPlanMeta(row.PlanTrialsJSON)
	trials, bindings := make([]string, 0, len(meta.Trials)), make([]string, 0, len(meta.RuntimeBindings))
	for _, t := range meta.Trials {
		if t.TrialID != "" {
			trials = append(trials, t.TrialID)
		}
	}
	for _, b := range meta.RuntimeBindings {
		if b.SourceDirectory != "" {
			bindings = append(bindings, b.SourceDirectory)
		}
	}
	var cfg struct {
		Bundle struct{ Path string } `json:"bundle"`
	}
	if s := strings.TrimSpace(row.ConfigSnapshotJSON); s != "" && s != "{}" {
		_ = json.Unmarshal([]byte(s), &cfg)
	}
	return runRecord{
		path: rawPath, summary: ProgressRun{Path: resolved, Complete: row.Completeness == "complete", Sealed: row.Sealed},
		runID: row.RunID, trialID: row.TrialID, planSHA256: row.PlanSHA256, executionMode: row.ExecutionMode,
		diagnostic: row.Diagnostic, bundleSHA256: row.BundleSHA256, completeness: row.Completeness,
		planTrials: trials, planRuntimeBindings: bindings, hasDurationWorkload: meta.HasDurationWorkload,
		resumableNotExec: row.ResumableByEvents, configBundlePath: cfg.Bundle.Path,
	}
}

func collectMapStrs(v any, key string) []string {
	var out []string
	for _, m := range mapSlice(v) {
		if s := strVal(m, key); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func runRecordFromTrialData(rawPath, resolved string, data *analysis.TrialData, sealed bool) (runRecord, error) {
	diag, hasDiag := data.Run["diagnostic"].(bool)
	if !hasDiag {
		return runRecord{}, unreadableErr(errors.New("run diagnostic flag missing"))
	}
	bundleSHA, err := canonicaljson.Digest(data.Bundle, true)
	if err != nil {
		return runRecord{}, unreadableErr(err)
	}
	planSHA, planDocSHA, comp := strVal(data.Run, "plan_sha256"), strVal(data.Plan, "plan_sha256"), strVal(data.Summary, "completeness")
	hasDuration := false
	if exp, _ := data.Plan["experiment"].(map[string]any); exp != nil {
		hasDuration = slices.ContainsFunc(mapSlice(exp["workloads"]), func(w map[string]any) bool {
			proto, _ := w["protocol"].(map[string]any)
			return proto["kind"] == "duration"
		})
	}
	bc, _ := data.Config["bundle"].(map[string]any)
	return runRecord{
		path: rawPath, summary: ProgressRun{Path: resolved, Complete: comp == "complete", Sealed: sealed},
		runID: strVal(data.Run, "run_id"), trialID: strVal(data.Run, "trial_id"), planSHA256: planSHA,
		planSHAMismatch: planDocSHA != "" && planDocSHA != planSHA, executionMode: strVal(data.Run, "execution_mode"),
		diagnostic: diag, bundleSHA256: bundleSHA, completeness: comp,
		planTrials: collectMapStrs(data.Plan["trials"], "trial_id"), planRuntimeBindings: collectMapStrs(data.Plan["runtime_bindings"], "source_directory"),
		hasDurationWorkload: hasDuration,
		resumableNotExec:    slices.ContainsFunc(data.Requests, func(req map[string]any) bool { return req["execution_state"] == "not_executed" }),
		configBundlePath:    strVal(bc, "path"),
	}, nil
}

func loadRunRecords(ctx context.Context, workspace, resultsRoot string, wdb *store.WorkspaceDB) ([]runRecord, error) {
	resultsRoot = cmp.Or(resultsRoot, filepath.Join(workspace, "results"))
	entries, err := readOptionalDir(resultsRoot, "results root is not a directory")
	if err != nil || len(entries) == 0 {
		return nil, err
	}
	type discoveredRun struct{ path, batchID string }
	var discovered []discoveredRun
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		child := filepath.Join(resultsRoot, entry.Name())
		if !fileio.IsDir(child) {
			continue
		}
		if runsDir := filepath.Join(child, "runs"); fileio.IsDir(runsDir) {
			if bf := filepath.Join(child, "batch.json"); pathExists(bf) {
				if _, _, err := readPrepFileAndJSON(bf); err != nil {
					return nil, err
				}
			}
			runEntries, err := os.ReadDir(runsDir)
			if err != nil {
				return nil, err
			}
			for _, re := range runEntries {
				if rp := filepath.Join(runsDir, re.Name()); fileio.IsDir(rp) {
					discovered = append(discovered, discoveredRun{rp, entry.Name()})
				}
			}
		} else if pathExists(filepath.Join(child, "inputs.json")) || pathExists(filepath.Join(child, "run.json")) {
			discovered = append(discovered, discoveredRun{path: child})
		}
	}
	slices.SortFunc(discovered, func(a, b discoveredRun) int { return comparePathParts(a.path, b.path) })

	dbByPath := map[string]store.RunRecord{}
	if wdb != nil && len(discovered) > 0 {
		if rows, lErr := wdb.ListRuns(ctx, store.RunListOptions{Budget: store.Budget{MaxRows: 10000, MaxBytes: 64 << 20}}); lErr != nil && store.IsClosedError(lErr) {
			return nil, lErr
		} else {
			for _, row := range rows {
				if row.RunPath != "" {
					dbByPath[filepath.Clean(row.RunPath)] = row
				}
			}
		}
	}

	records := make([]runRecord, 0, len(discovered))
	for _, item := range discovered {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		resolved, err := resolveNonStrict(item.path)
		if err != nil {
			return nil, err
		}
		if row, ok := dbByPath[filepath.Clean(resolved)]; wdb != nil && ok &&
			row.SourceMTimeNS > 0 && row.SourceMTimeNS == analysis.RunDirSignatureMTime(item.path) &&
			row.Sealed == pathExists(filepath.Join(item.path, "manifest.json")) && row.TelemetryIndexed &&
			row.BundleSHA256 != "" && row.PlanSHA256 != "" && row.TrialID != "" && row.RunID != "" &&
			len(analysis.ParseCompactPlanMeta(row.PlanTrialsJSON).Trials) > 0 {
			records = append(records, runRecordFromStoreRow(item.path, resolved, row))
			continue
		}
		data, err := analysis.ReadTrial(item.path, analysis.ReadTrialOptions{AllowUnsealed: true})
		sealed := err == nil && data.ManifestSealed
		if err != nil {
			var evErr *evidence.EvidenceError
			if !errors.As(err, &evErr) || pathExists(filepath.Join(item.path, "manifest.json")) {
				return nil, err
			}
			if data, err = analysis.ReadUnsealedTrial(item.path); err != nil {
				return nil, err
			}
		}
		if wdb != nil {
			if _, bErr := analysis.BackfillTrialToStore(ctx, wdb, data, resolved, item.batchID); store.IsClosedError(bErr) {
				return nil, bErr
			}
		}
		rec, err := runRecordFromTrialData(item.path, resolved, data, sealed)
		if err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	return records, nil
}

func groupRunsByPlan(matching []runRecord) ([][]runRecord, error) {
	byPlan := make(map[string]int)
	var groups [][]runRecord
	for _, rec := range matching {
		if rec.planSHA256 == "" {
			return nil, unreadableErr(errors.New("run plan_sha256 missing"))
		}
		idx, exists := byPlan[rec.planSHA256]
		if !exists {
			idx = len(groups)
			byPlan[rec.planSHA256] = idx
			groups = append(groups, nil)
		}
		groups[idx] = append(groups[idx], rec)
	}
	slices.SortStableFunc(groups, func(a, b []runRecord) int {
		return cmp.Compare(filepath.Base(a[len(a)-1].path), filepath.Base(b[len(b)-1].path))
	})
	return groups, nil
}

func inspectGroupProgress(group []runRecord) (bool, *runRecord, error) {
	planTrials, planSHA := group[0].planTrials, group[0].planSHA256
	byTrial := make(map[string][]runRecord, len(planTrials))
	seen := make(map[string]bool, len(group))
	for _, rec := range group {
		if !slices.Contains(planTrials, rec.trialID) || seen[rec.runID] || rec.planSHAMismatch || rec.planSHA256 != planSHA {
			return false, nil, evidence.NewEvidenceError("invalid_plan_run_history")
		}
		seen[rec.runID] = true
		byTrial[rec.trialID] = append(byTrial[rec.trialID], rec)
	}
	for _, tid := range planTrials {
		att := byTrial[tid]
		if len(att) == 0 {
			return false, nil, nil
		}
		if last := att[len(att)-1]; last.completeness != "complete" {
			return false, &last, nil
		}
	}
	return true, nil, nil
}

func buildResumeCommand(attempt *runRecord, bound map[string]any) (string, string, string, error) {
	if attempt.executionMode == "" {
		return "", "", "", unreadableErr(errors.New("run execution_mode missing"))
	}
	if attempt.executionMode == "single" {
		cfgPath, err := requiredPath(bound, "config")
		return "run", formatCommand("run", "--config", cfgPath), "single_run_resume_not_supported", err
	}
	batch := filepath.Dir(filepath.Dir(attempt.path))
	batchCmd := formatCommand("run", "--plan", filepath.Join(batch, "frozen-plan", "plan.json"), "--output-root", batch)
	if attempt.hasDurationWorkload {
		return "run", batchCmd, "duration_resume_requires_new_window", nil
	}
	if attempt.resumableNotExec {
		return "resume", formatCommand("resume", "--from-run", attempt.path), "", nil
	}
	return "run", batchCmd, "batch_plan_not_finished", nil
}

// --- Context-Speed Bundle Progression ---

func scanContextSpeedArtifacts(ctx context.Context, workspace, results, marker string, external bool, planPathFn func(string) string, requireBundle any, onMatch func(string, *config.FrozenPlan) error) error {
	files, err := artifactPaths(results, marker)
	if err != nil {
		return err
	}
	for _, mf := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		frozen, err := config.ReadFrozenPlan(planPathFn(mf))
		if err != nil {
			return err
		}
		if external && !slices.ContainsFunc(mapSlice(frozen.Plan["runtime_bindings"]), func(item map[string]any) bool { return pathInWorkspace(workspace, item["source_directory"]) }) {
			continue
		}
		if ok, err := matchContextSpeedWorkloads(frozen, requireBundle); err != nil {
			return err
		} else if ok {
			if err := onMatch(mf, frozen); err != nil {
				return err
			}
		}
	}
	return nil
}

func updateContextSpeed(ctx context.Context, workspace string, result *BundleProgress, bundleVal any, bound map[string]any, resultsRoot string, external bool) error {
	results := cmp.Or(resultsRoot, filepath.Join(workspace, "results"))
	setStep := func(phase, action string, cmdParts ...string) error {
		result.Phase, result.NextAction, result.BlockedReason = phase, action, nil
		result.NextCommand = optStr(formatCommand(cmdParts...))
		return nil
	}
	var batches []string
	if err := scanContextSpeedArtifacts(ctx, workspace, results, "batch.json", external,
		func(bf string) string { return filepath.Join(filepath.Dir(bf), "frozen-plan", "plan.json") }, nil,
		func(batchFile string, frozen *config.FrozenPlan) error {
			p := filepath.Dir(batchFile)
			if hasUnsealedRunDir(filepath.Join(p, "runs")) {
				batchDoc, err := evidence.ReadJSONObject(batchFile)
				if err != nil {
					return err
				}
				return evidence.ValidateBatchEnvelope(batchDoc, strVal(frozen.Plan, "plan_sha256"))
			}
			csInputs, err := analysis.ReadContextSpeedInputs(ctx, p)
			if err != nil {
				return err
			}
			for _, item := range csInputs.Workloads {
				if evidence.ValuesEqual(item.Bundle, bundleVal) {
					batches = append(batches, p)
					break
				}
			}
			return nil
		}); err != nil {
		return err
	}
	if batch, err := latestPath(batches); err != nil {
		return err
	} else if batch != "" {
		return setStep("results_available", "speed_results", "speed-results", "--batch", batch)
	}
	if bound != nil {
		var plans []string
		if err := scanContextSpeedArtifacts(ctx, workspace, results, "plan.json", external, func(pf string) string { return pf }, bundleVal,
			func(pf string, _ *config.FrozenPlan) error { plans = append(plans, pf); return nil }); err != nil {
			return err
		}
		if frozenPlan, err := latestPath(plans); err != nil {
			return err
		} else if frozenPlan != "" {
			return setStep("run_missing", "run", "run", "--plan", frozenPlan, "--output-root", newOutput(results, "speed-batch"))
		}
		cfgFile, err := requiredPath(bound, "config")
		if err != nil {
			return err
		}
		return setStep("plan_missing", "freeze_plan", "plan", "--preset", "context-speed", "--config", cfgFile, "--out", newOutput(results, "speed-plan"))
	}
	if result.NextAction == "prepare_candidate" && result.NextCommand != nil {
		result.NextCommand = optStr(*result.NextCommand + ` --profile context-speed --context-size "${INFERYARD_CONTEXT_SIZE:?Choose 65536, 131072 or 262144}"`)
	}
	return nil
}

func matchContextSpeedWorkloads(frozen *config.FrozenPlan, requireBundle any) (bool, error) {
	for _, wid := range slices.Sorted(maps.Keys(frozen.Workloads)) {
		item := frozen.Workloads[wid]
		prof, err := config.ClassifyVerifiedInputs(frozen.Plan, item.Config, item.Bundle)
		if err != nil {
			return false, err
		}
		if requireBundle == nil && prof != "" {
			return true, nil
		}
		if requireBundle != nil && (prof == "" || !evidence.ValuesEqual(item.Bundle, requireBundle)) {
			return false, nil
		}
	}
	return requireBundle != nil, nil
}

func hasUnsealedRunDir(runsDir string) bool {
	entries, err := os.ReadDir(runsDir)
	return err == nil && slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		r := filepath.Join(runsDir, e.Name())
		return fileio.IsDir(r) && (pathExists(filepath.Join(r, "inputs.json")) || pathExists(filepath.Join(r, "run.json"))) && !pathExists(filepath.Join(r, "manifest.json"))
	})
}

// --- IO, Path & Formatting Helpers ---

func strVal(m map[string]any, key string) string { s, _ := m[key].(string); return s }
func pathExists(p string) bool                   { _, err := os.Stat(p); return err == nil }
func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func resolveNonStrict(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	return evidence.ResolvePath(p)
}

func mapSlice(v any) []map[string]any {
	raw, _ := v.([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func marshalLocalizedMeta(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return append(json.RawMessage(nil), raw...)
	}
	encoded, _ := canonicaljson.Marshal(v, canonicaljson.Options{})
	return json.RawMessage(encoded)
}

func latestPath(paths []string) (string, error) {
	var best string
	var bestMtime int64
	for i, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return "", err
		}
		if mtime := info.ModTime().UnixNano(); i == 0 || mtime > bestMtime || (mtime == bestMtime && p > best) {
			best, bestMtime = p, mtime
		}
	}
	return best, nil
}

func comparePathParts(a, b string) int {
	return slices.Compare(strings.Split(filepath.ToSlash(a), "/"), strings.Split(filepath.ToSlash(b), "/"))
}

func readOptionalDir(root, notDirMsg string) ([]os.DirEntry, error) {
	info, err := os.Stat(root)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, unreadableErr(err)
	}
	if !info.IsDir() {
		return nil, unreadableErr(errors.New(notDirMsg))
	}
	return os.ReadDir(root)
}

func artifactPaths(root, marker string) ([]string, error) {
	entries, err := readOptionalDir(root, "artifact root is not a directory")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, entry := range entries {
		child := filepath.Join(root, entry.Name())
		if cand := filepath.Join(child, marker); fileio.IsDir(child) && pathExists(cand) {
			out = append(out, cand)
		}
	}
	return out, nil
}

func readPrepFileAndJSON(path string) ([]byte, any, error) {
	if info, err := os.Stat(path); err != nil {
		return nil, nil, err
	} else if info.IsDir() || info.Size() > maxPreparationBytes {
		return nil, nil, unreadableErr(errors.New("invalid preparation file"))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) > maxPreparationBytes || !utf8.Valid(raw) {
		return nil, nil, unreadableErr(errors.New("invalid preparation JSON"))
	}
	val, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return nil, nil, unreadableErr(err)
	}
	return raw, val, nil
}

func readPreparation(path string, allowedKinds ...string) (map[string]any, error) {
	_, val, err := readPrepFileAndJSON(path)
	if err != nil {
		return nil, err
	}
	rec, _ := val.(map[string]any)
	if !slices.Contains(allowedKinds, strVal(rec, "kind")) || !evidence.ValuesEqual(rec["schema_version"], int64(evidence.SchemaVersion)) {
		return nil, unreadableErr(errors.New("preparation kind or schema_version mismatch"))
	}
	return rec, nil
}

func requiredPath(record map[string]any, key string) (string, error) {
	if val := strVal(record, key); val != "" {
		return val, nil
	}
	return "", unreadableErr(fmt.Errorf("missing required path %q", key))
}

func newOutput(root, stem string) string {
	for n := 1; ; n++ {
		if cand := filepath.Join(root, fmt.Sprintf("%s-%d", stem, n)); !fileio.ExistsLstat(cand) {
			return cand
		}
	}
}

func formatCommand(parts ...string) string { return shlexJoin(append([]string{"inferyard"}, parts...)) }

func shlexJoin(parts []string) string {
	quoted := make([]string, len(parts))
	for i, s := range parts {
		if s == "" {
			quoted[i] = "''"
		} else if strings.IndexFunc(s, func(r rune) bool {
			return !((r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || strings.ContainsRune("_@%+=:,./-", r))
		}) >= 0 {
			quoted[i] = "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
		} else {
			quoted[i] = s
		}
	}
	return strings.Join(quoted, " ")
}

func pathInWorkspace(workspace string, raw any) bool {
	if s, ok := raw.(string); ok && s != "" && filepath.IsAbs(s) {
		resolved, err := resolveNonStrict(s)
		return err == nil && fileio.IsWithinRoot(resolved, workspace)
	}
	return false
}

func runMetaBelongsToWorkspace(workspace, bundlePath string, runtimeBindings []string, cfgBundlePath string) bool {
	if slices.ContainsFunc(runtimeBindings, func(sd string) bool { return pathInWorkspace(workspace, sd) }) {
		return true
	}
	if cfgBundlePath != "" && filepath.IsAbs(cfgBundlePath) {
		resolved, err := resolveNonStrict(cfgBundlePath)
		return err == nil && (resolved == bundlePath || fileio.IsWithinRoot(resolved, workspace))
	}
	return false
}
