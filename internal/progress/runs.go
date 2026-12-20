package progress

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

type runRecord struct {
	path    string
	data    *analysis.TrialData // nil when served directly from workspace.db
	summary map[string]any

	// Lightweight metadata populated from either workspace.db or TrialData.
	runID               string
	trialID             string
	planSHA256          string
	executionMode       string
	hasDiagnostic       bool
	diagnostic          bool
	bundleSHA256        string
	completeness        string
	planTrials          []string
	planRuntimeBindings []string
	hasDurationWorkload bool
	resumableNotExec    bool
	configBundlePath    string
}

func runRecordFromStoreRow(rawPath, resolved string, row store.RunRecord) runRecord {
	planMeta := analysis.ParseCompactPlanMeta(row.PlanTrialsJSON)
	trials := make([]string, 0, len(planMeta.Trials))
	for _, t := range planMeta.Trials {
		if t.TrialID != "" {
			trials = append(trials, t.TrialID)
		}
	}
	bindings := make([]string, 0, len(planMeta.RuntimeBindings))
	for _, b := range planMeta.RuntimeBindings {
		if b.SourceDirectory != "" {
			bindings = append(bindings, b.SourceDirectory)
		}
	}
	cfgBundlePath := ""
	if strings.TrimSpace(row.ConfigSnapshotJSON) != "" && row.ConfigSnapshotJSON != "{}" {
		var cfg struct {
			Bundle struct {
				Path string `json:"path"`
			} `json:"bundle"`
		}
		if json.Unmarshal([]byte(row.ConfigSnapshotJSON), &cfg) == nil {
			cfgBundlePath = cfg.Bundle.Path
		}
	}
	complete := row.Completeness == "complete"
	return runRecord{
		path: rawPath,
		summary: map[string]any{
			"path":     resolved,
			"complete": complete,
			"sealed":   row.Sealed,
		},
		runID:               row.RunID,
		trialID:             row.TrialID,
		planSHA256:          row.PlanSHA256,
		executionMode:       row.ExecutionMode,
		hasDiagnostic:       true,
		diagnostic:          row.Diagnostic,
		bundleSHA256:        row.BundleSHA256,
		completeness:        row.Completeness,
		planTrials:          trials,
		planRuntimeBindings: bindings,
		hasDurationWorkload: planMeta.HasDurationWorkload,
		resumableNotExec:    row.ResumableByEvents,
		configBundlePath:    cfgBundlePath,
	}
}

func runRecordFromTrialData(rawPath, resolved string, data *analysis.TrialData, sealed bool) runRecord {
	complete := data.Summary["completeness"] == "complete"
	diag, hasDiag := data.Run["diagnostic"].(bool)
	planSHA, _ := data.Run["plan_sha256"].(string)
	runID, _ := data.Run["run_id"].(string)
	trialID, _ := data.Run["trial_id"].(string)
	execMode, _ := data.Run["execution_mode"].(string)
	comp, _ := data.Summary["completeness"].(string)

	var planTrials []string
	if rawTrials, ok := data.Plan["trials"].([]any); ok {
		planTrials = make([]string, 0, len(rawTrials))
		for _, rt := range rawTrials {
			if tm, ok := rt.(map[string]any); ok {
				if tid, ok := tm["trial_id"].(string); ok {
					planTrials = append(planTrials, tid)
				}
			}
		}
	}
	var bindings []string
	if rawBindings, ok := data.Plan["runtime_bindings"].([]any); ok {
		for _, item := range rawBindings {
			if bm, ok := item.(map[string]any); ok {
				if sd, ok := bm["source_directory"].(string); ok && sd != "" {
					bindings = append(bindings, sd)
				}
			}
		}
	}
	hasDuration := false
	if exp, ok := data.Plan["experiment"].(map[string]any); ok {
		if workloads, ok := exp["workloads"].([]any); ok {
			for _, rawW := range workloads {
				if w, ok := rawW.(map[string]any); ok {
					if proto, ok := w["protocol"].(map[string]any); ok && proto["kind"] == "duration" {
						hasDuration = true
						break
					}
				}
			}
		}
	}
	resumableNotExec := false
	for _, req := range data.Requests {
		if req["execution_state"] == "not_executed" {
			resumableNotExec = true
			break
		}
	}
	cfgBundlePath := ""
	if bc, ok := data.Config["bundle"].(map[string]any); ok {
		cfgBundlePath, _ = bc["path"].(string)
	}
	return runRecord{
		path: rawPath,
		data: data,
		summary: map[string]any{
			"path":     resolved,
			"complete": complete,
			"sealed":   sealed,
		},
		runID:               runID,
		trialID:             trialID,
		planSHA256:          planSHA,
		executionMode:       execMode,
		hasDiagnostic:       hasDiag,
		diagnostic:          diag,
		completeness:        comp,
		planTrials:          planTrials,
		planRuntimeBindings: bindings,
		hasDurationWorkload: hasDuration,
		resumableNotExec:    resumableNotExec,
		configBundlePath:    cfgBundlePath,
	}
}

func loadRunRecords(ctx context.Context, workspace, resultsRoot string, wdb *store.WorkspaceDB) ([]runRecord, error) {
	root := resultsRoot
	if root == "" {
		root = filepath.Join(workspace, "results")
	}
	info, err := os.Stat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, unreadableErr(err)
	}
	if !info.IsDir() {
		return nil, unreadableErr(errors.New("results root is not a directory"))
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	type discoveredRunPath struct {
		path    string
		batchID string
	}
	var discovered []discoveredRunPath
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		child := filepath.Join(root, entry.Name())
		if !isDir(child) {
			continue
		}
		runsDir := filepath.Join(child, "runs")
		if isDir(runsDir) {
			batchFile := filepath.Join(child, "batch.json")
			if pathExists(batchFile) {
				if _, err := readPrepJSON(batchFile); err != nil {
					return nil, err
				}
			}
			runEntries, err := os.ReadDir(runsDir)
			if err != nil {
				return nil, err
			}
			batchID := entry.Name()
			for _, re := range runEntries {
				rp := filepath.Join(runsDir, re.Name())
				if isDir(rp) {
					discovered = append(discovered, discoveredRunPath{path: rp, batchID: batchID})
				}
			}
		} else if pathExists(filepath.Join(child, "inputs.json")) || pathExists(filepath.Join(child, "run.json")) {
			discovered = append(discovered, discoveredRunPath{path: child})
		}
	}
	sort.Slice(discovered, func(i, j int) bool {
		return comparePathParts(discovered[i].path, discovered[j].path) < 0
	})

	dbByPath := map[string]store.RunRecord{}
	if wdb != nil && len(discovered) > 0 {
		rows, lErr := wdb.ListRuns(ctx, store.RunListOptions{
			Budget: store.Budget{MaxRows: 10000, MaxBytes: 64 << 20},
		})
		if lErr != nil {
			if store.IsClosedError(lErr) {
				return nil, lErr
			}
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
		p := item.path
		resolved, err := resolveNonStrict(p)
		if err != nil {
			return nil, err
		}
		if wdb != nil {
			if row, ok := dbByPath[filepath.Clean(resolved)]; ok {
				mtime := analysis.RunDirSignatureMTime(p)
				hasManifest := pathExists(filepath.Join(p, "manifest.json"))
				if row.SourceMTimeNS > 0 && row.SourceMTimeNS == mtime &&
					row.Sealed == hasManifest &&
					row.TelemetryIndexed &&
					row.BundleSHA256 != "" && row.PlanSHA256 != "" &&
					row.TrialID != "" && row.RunID != "" {
					planMeta := analysis.ParseCompactPlanMeta(row.PlanTrialsJSON)
					if len(planMeta.Trials) > 0 {
						records = append(records, runRecordFromStoreRow(p, resolved, row))
						continue
					}
				}
			}
		}

		data, err := analysis.ReadTrial(p, analysis.ReadTrialOptions{AllowUnsealed: true})
		sealed := false
		if err == nil {
			sealed = data.ManifestSealed
		} else {
			var evErr *evidence.EvidenceError
			if !errors.As(err, &evErr) || pathExists(filepath.Join(p, "manifest.json")) {
				return nil, err
			}
			data, err = analysis.ReadUnsealedTrial(p)
			if err != nil {
				return nil, err
			}
			sealed = false
		}
		if wdb != nil {
			// Lazily backfill externally written CLI / legacy runs into workspace.db
			// so subsequent Progress / History / Report reads hit SQLite with 0 decompression.
			if _, bErr := analysis.BackfillTrialToStore(ctx, wdb, data, resolved, item.batchID); store.IsClosedError(bErr) {
				return nil, bErr
			}
		}
		records = append(records, runRecordFromTrialData(p, resolved, data, sealed))
	}
	return records, nil
}

func groupRunsByPlan(matching []runRecord) ([][]runRecord, error) {
	byPlan := make(map[string][]runRecord)
	order := make([]string, 0)
	for _, rec := range matching {
		planSHA := rec.planSHA256
		if rec.data != nil {
			var ok bool
			planSHA, ok = rec.data.Run["plan_sha256"].(string)
			if !ok {
				return nil, unreadableErr(errors.New("run plan_sha256 missing"))
			}
		} else if planSHA == "" {
			return nil, unreadableErr(errors.New("run plan_sha256 missing"))
		}
		if _, exists := byPlan[planSHA]; !exists {
			order = append(order, planSHA)
		}
		byPlan[planSHA] = append(byPlan[planSHA], rec)
	}
	groups := make([][]runRecord, 0, len(order))
	for _, key := range order {
		groups = append(groups, byPlan[key])
	}
	sort.SliceStable(groups, func(i, j int) bool {
		gi := groups[i]
		gj := groups[j]
		return filepath.Base(gi[len(gi)-1].path) < filepath.Base(gj[len(gj)-1].path)
	})
	return groups, nil
}

func isGroupComplete(group []runRecord) (bool, error) {
	allHaveTrialData := true
	for _, rec := range group {
		if rec.data == nil {
			allHaveTrialData = false
			break
		}
	}
	if allHaveTrialData {
		trials := make([]*analysis.TrialData, len(group))
		for i, rec := range group {
			trials[i] = rec.data
		}
		prog, err := analysis.PlanProgress(group[0].data.Plan, trials)
		if err != nil {
			return false, err
		}
		for _, trial := range prog {
			runs, _ := trial["runs"].([]map[string]any)
			if len(runs) == 0 || runs[len(runs)-1]["completeness"] != "complete" {
				return false, nil
			}
		}
		return true, nil
	}

	planTrials := group[0].planTrials
	planSHA := group[0].planSHA256
	byTrial := make(map[string][]runRecord, len(planTrials))
	for _, tid := range planTrials {
		byTrial[tid] = nil
	}
	seen := map[string]bool{}
	for _, rec := range group {
		if seen[rec.runID] || rec.planSHA256 != planSHA {
			return false, evidence.NewEvidenceError("invalid_plan_run_history")
		}
		if _, exists := byTrial[rec.trialID]; !exists {
			return false, evidence.NewEvidenceError("invalid_plan_run_history")
		}
		seen[rec.runID] = true
		byTrial[rec.trialID] = append(byTrial[rec.trialID], rec)
	}
	for _, tid := range planTrials {
		attempts := byTrial[tid]
		if len(attempts) == 0 || attempts[len(attempts)-1].completeness != "complete" {
			return false, nil
		}
	}
	return true, nil
}

func unfinishedAttempt(group []runRecord) (*runRecord, error) {
	byTrial := make(map[string][]runRecord)
	for _, rec := range group {
		tid := rec.trialID
		if rec.data != nil {
			var ok bool
			tid, ok = rec.data.Run["trial_id"].(string)
			if !ok {
				return nil, unreadableErr(errors.New("run trial_id missing"))
			}
		} else if tid == "" {
			return nil, unreadableErr(errors.New("run trial_id missing"))
		}
		byTrial[tid] = append(byTrial[tid], rec)
	}
	var trialOrder []string
	if group[0].data != nil {
		rawTrials, ok := group[0].data.Plan["trials"].([]any)
		if !ok {
			return nil, unreadableErr(errors.New("plan trials missing"))
		}
		trialOrder = make([]string, 0, len(rawTrials))
		for _, rawTrial := range rawTrials {
			tm, ok := rawTrial.(map[string]any)
			if !ok {
				return nil, unreadableErr(errors.New("plan trial entry invalid"))
			}
			tid, ok := tm["trial_id"].(string)
			if !ok {
				return nil, unreadableErr(errors.New("plan trial_id missing"))
			}
			trialOrder = append(trialOrder, tid)
		}
	} else {
		if len(group[0].planTrials) == 0 {
			return nil, unreadableErr(errors.New("plan trials missing"))
		}
		trialOrder = group[0].planTrials
	}
	for _, tid := range trialOrder {
		attempts := byTrial[tid]
		if len(attempts) == 0 {
			return nil, nil
		}
		last := attempts[len(attempts)-1]
		if last.completeness != "complete" {
			return &last, nil
		}
	}
	return nil, nil
}

func buildResumeCommand(attempt *runRecord, bound map[string]any) (string, string, string, error) {
	path := attempt.path
	batch := filepath.Dir(filepath.Dir(path))
	execMode := attempt.executionMode
	if attempt.data != nil {
		var ok bool
		execMode, ok = attempt.data.Run["execution_mode"].(string)
		if !ok {
			return "", "", "", unreadableErr(errors.New("run execution_mode missing"))
		}
	} else if execMode == "" {
		return "", "", "", unreadableErr(errors.New("run execution_mode missing"))
	}
	if execMode == "single" {
		cfgPath, err := requiredPath(bound, "config")
		if err != nil {
			return "", "", "", err
		}
		return "run", formatCommand("run", "--config", cfgPath), "single_run_resume_not_supported", nil
	}
	batchCmd := formatCommand("run", "--plan", filepath.Join(batch, "frozen-plan", "plan.json"), "--output-root", batch)
	if attempt.data != nil {
		exp, ok := attempt.data.Plan["experiment"].(map[string]any)
		if !ok {
			return "", "", "", unreadableErr(errors.New("plan experiment missing"))
		}
		workloads, ok := exp["workloads"].([]any)
		if !ok {
			return "", "", "", unreadableErr(errors.New("plan workloads missing"))
		}
		for _, rawW := range workloads {
			w, ok := rawW.(map[string]any)
			if !ok {
				return "", "", "", unreadableErr(errors.New("workload entry invalid"))
			}
			proto, ok := w["protocol"].(map[string]any)
			if !ok {
				return "", "", "", unreadableErr(errors.New("workload protocol missing"))
			}
			if proto["kind"] == "duration" {
				return "run", batchCmd, "duration_resume_requires_new_window", nil
			}
		}
		for _, req := range attempt.data.Requests {
			if req["execution_state"] == "not_executed" {
				return "resume", formatCommand("resume", "--from-run", path), "", nil
			}
		}
		return "run", batchCmd, "batch_plan_not_finished", nil
	}
	if attempt.hasDurationWorkload {
		return "run", batchCmd, "duration_resume_requires_new_window", nil
	}
	if attempt.resumableNotExec {
		return "resume", formatCommand("resume", "--from-run", path), "", nil
	}
	return "run", batchCmd, "batch_plan_not_finished", nil
}
