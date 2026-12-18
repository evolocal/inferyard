package matrix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// RunMatrix executes or resumes a frozen matrix plan, writing state.json, report/studio.json,
// and schema-validated matrix-summary.json.
func RunMatrix(
	ctx context.Context,
	planPath, outDir string,
	deps MatrixDeps,
) (int, map[string]any, error) {
	ver := deps.Version
	if ver == "" {
		ver = DefaultVersion
	}
	plan, err := LoadPlan(planPath)
	if err != nil {
		return 0, nil, err
	}
	if exp := asString(plan["expected_version"]); exp != "" && exp != ver {
		return ExitBlocked, nil, &MatrixBlockedError{Reason: "version_mismatch"}
	}
	trials, err := Expand(plan)
	if err != nil {
		return 0, nil, err
	}
	if len(trials) > MaxReportTrials {
		return ExitBlocked, nil, &MatrixBlockedError{Reason: "too_many_trials"}
	}
	st, ms, planSHA, err := openOutput(ctx, plan, outDir, deps)
	if err != nil {
		return ExitBlocked, nil, err
	}
	defer func() {
		if ms != nil {
			ms.Close()
		}
	}()
	records := make([]map[string]any, 0, len(trials))
	for _, trial := range trials {
		rec := st.Trials[trial.TrialID]
		if rec == nil {
			rec = initialTrialRecord(plan, trial)
			st.Trials[trial.TrialID] = rec
		}
		if asString(rec["status"]) == "running" {
			rec["status"] = "pending"
		}
		records = append(records, rec)
	}
	// Preserve already-completed (including --prune-raw) runs without recreating
	// .node-state/matrix.db or mutating state.json on idempotent re-entry.
	if !anyTrialNotDone(records) {
		if preserved, ok := loadPreservedCompleteSummary(outDir, asString(plan["run_id"])); ok {
			return ExitComplete, preserved, nil
		}
	}
	if ms == nil {
		ms, err = openMatrixStateStore(outDir, resolveMatrixID(plan, outDir), planSHA, deps.Store)
		if err != nil {
			return 0, nil, err
		}
	}
	if err := ms.saveAll(ctx, "running", st, trials); err != nil {
		return 0, nil, err
	}

	reuser, _ := deps.Executor.(matrixEngineReuser)
	if reuser != nil {
		defer reuser.ReleaseKeptService(true)
	}

	suite := asString(plan["suite"])
	blockedReason := ""
	ranAnyTrial := false
	for i, trial := range trials {
		rec := records[i]
		if terminalStatuses[asString(rec["status"])] {
			continue
		}
		if ctx != nil && ctx.Err() != nil {
			_ = ms.saveRunHeader(ctx, "interrupted", st)
			_ = saveMatrixState(outDir, st)
			return ExitInterrupted, nil, context.Canceled
		}
		nextFP := ""
		if !isContextSpeedSuite(suite) {
			for j := i + 1; j < len(trials); j++ {
				if terminalStatuses[asString(records[j]["status"])] {
					continue
				}
				nextParams := buildTrialParams(plan, trials[j], suite)
				if UnsupportedTrialReason(nextParams) == "" {
					nextFP = engineStartupFingerprint(nextParams)
				}
				break
			}
		}
		ranAnyTrial = true
		logMatrix(deps.Stderr, fmt.Sprintf("%d/%d %s", i+1, len(trials), trial.TrialID))
		trialErr := runSingleMatrixTrial(ctx, plan, trial, nextFP, outDir, st, ms, deps, rec)
		if asString(rec["status"]) == "running" {
			rec["status"] = "pending"
		}
		if saveErr := ms.saveTrial(ctx, trial.TrialID, rec, st.CaseQualities[trial.TrialID]); saveErr != nil {
			return 0, nil, saveErr
		}
		if trialErr != nil {
			if reason, ok := IsBlocked(trialErr); ok {
				blockedReason = reason
				break
			}
			if errors.Is(trialErr, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
				_ = ms.saveRunHeader(ctx, "interrupted", st)
				_ = saveMatrixState(outDir, st)
				return ExitInterrupted, nil, context.Canceled
			}
			_ = saveMatrixState(outDir, st)
			return 0, nil, trialErr
		}
		if r := asString(rec["reason"]); r != "" {
			logMatrix(deps.Stderr, fmt.Sprintf("%s -> %s (%s)", trial.TrialID, asString(rec["status"]), r))
		} else {
			logMatrix(deps.Stderr, fmt.Sprintf("%s -> %s", trial.TrialID, asString(rec["status"])))
		}
	}
	if reuser != nil {
		reuser.ReleaseKeptService(true)
	}

	if !ranAnyTrial && blockedReason == "" && !anyTrialNotDone(records) {
		if preserved, ok := loadPreservedCompleteSummary(outDir, asString(plan["run_id"])); ok {
			return ExitComplete, preserved, nil
		}
	}

	studioReport, exportProblem := exportMatrixReport(ctx, asString(plan["suite"]), records, outDir, deps)
	enrichSummaryTuningVerdicts(trials, records, st.CaseQualities, studioReport)
	status := "complete"
	exitCode := ExitComplete
	if blockedReason != "" {
		status = "blocked"
		exitCode = ExitBlocked
	} else if exportProblem != "" || anyTrialNotDone(records) {
		status = "partial"
		exitCode = ExitPartial
	}
	finalReason := blockedReason
	if finalReason == "" {
		finalReason = exportProblem
	}
	reasoning := effectiveReasoningMode(plan)
	summary := map[string]any{
		"schema_version":    SchemaVersion,
		"run_id":            asString(plan["run_id"]),
		"node":              asString(plan["node"]),
		"platform":          runtime.GOOS,
		"inferyard_version": ver,
		"reasoning_mode":    reasoning,
		"status":            status,
		"blocked_reason":    nullableNonEmpty(finalReason),
		"studio_report":     nullableNonEmpty(studioReport),
		"started_at":        st.StartedAt,
		"finished_at":       nowISO(deps.Now),
		"smoke":             orderedSmokeEntries(trials, st.Smoke),
		"trials":            records,
	}
	if err := ValidateSummaryDocument(summary); err != nil {
		return 0, nil, err
	}
	if err := writePrettyJSON(filepath.Join(outDir, "matrix-summary.json"), summary); err != nil {
		return 0, nil, err
	}
	appendMatrixTuningLedger(ctx, outDir, summary, trials, records, st, ms, deps)
	if err := ms.saveRunHeader(ctx, status, st); err != nil {
		return 0, nil, err
	}
	if err := saveMatrixState(outDir, st); err != nil {
		return 0, nil, err
	}
	return exitCode, summary, nil
}

// ExecuteMatrixRun mirrors application/matrix.py:execute: acquires the output lock, emits
// the STARTED_MARKER line on stderr, runs RunMatrix, and formats the CLI result envelope.
func ExecuteMatrixRun(ctx context.Context, opts ExecuteOptions) (int, CommandEnvelope, error) {
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	lock, err := AcquireOutputLock(opts.OutDir, time.Second)
	if err != nil {
		if reason, ok := IsBlocked(err); ok {
			_, _ = fmt.Fprintf(stderr, "matrix blocked: %s\n", reason)
			return ExitBlocked, CommandEnvelope{
				Command:      "matrix run",
				Status:       "blocked",
				Completeness: "incomplete",
				Limitations:  []string{reason},
			}, nil
		}
		return 0, CommandEnvelope{}, err
	}
	defer func() { _ = lock.Release() }()

	token := os.Getenv(StartTokenEnv)
	if token == "" {
		token = "-"
	}
	_, _ = fmt.Fprintf(stderr, "%s token=%s pid=%d\n", StartedMarker, token, os.Getpid())

	var (
		deps        MatrixDeps
		managedExec *NodeTrialExecutor
		execClosed  bool
	)
	closeManagedExec := func() {
		if managedExec != nil && !execClosed {
			execClosed = true
			managedExec.Close()
		}
	}
	defer closeManagedExec()

	if opts.Deps != nil {
		deps = *opts.Deps
	} else {
		stateDir := filepath.Join(opts.OutDir, NodeStateDir)
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			return 0, CommandEnvelope{}, err
		}
		exec := NewNodeTrialExecutor(stateDir)
		exec.HostLockPath = opts.HostLockPath
		exec.HostStatePath = opts.HostStatePath
		if err := exec.Open(); err != nil {
			return 0, CommandEnvelope{}, err
		}
		managedExec = exec
		probes := DefaultProbesWithStatePath(opts.HostStatePath)
		deps = MatrixDeps{
			Executor:     exec,
			ExportReport: ExportVerifiedReport,
			Probes:       &probes,
		}
	}
	if deps.Version == "" {
		deps.Version = opts.Version
	}
	if deps.Stderr == nil {
		deps.Stderr = stderr
	}

	code, summary, err := RunMatrix(ctx, opts.PlanPath, opts.OutDir, deps)
	closeManagedExec()
	if err != nil {
		if reason, ok := IsBlocked(err); ok {
			_, _ = fmt.Fprintf(stderr, "matrix blocked: %s\n", reason)
			return ExitBlocked, CommandEnvelope{
				Command:      "matrix run",
				Status:       "blocked",
				Completeness: "incomplete",
				Limitations:  []string{reason},
			}, nil
		}
		if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
			_, _ = fmt.Fprintln(stderr, "cancelled")
			return ExitInterrupted, CommandEnvelope{
				Command:      "matrix run",
				Status:       "interrupted",
				Completeness: "incomplete",
				Limitations:  []string{"cancelled"},
			}, nil
		}
		return 0, CommandEnvelope{}, err
	}

	status := asString(summary["status"])
	completeness := "incomplete"
	if status == "complete" {
		completeness = "complete"
	}
	lims := []string{}
	if br := asString(summary["blocked_reason"]); br != "" {
		lims = append(lims, br)
	}
	counts := map[string]any{"done": 0, "failed": 0, "smoke_blocked": 0, "pending": 0}
	if rows, ok := asSliceOfMaps(summary["trials"]); ok {
		for _, row := range rows {
			st := asString(row["status"])
			if cur, exists := counts[st]; exists {
				counts[st] = cur.(int) + 1
			}
		}
	}
	evDir := opts.OutDir
	details := map[string]any{
		"summary":       filepath.Join(opts.OutDir, "matrix-summary.json"),
		"studio_report": summary["studio_report"],
		"trials":        counts,
	}
	if sr := asString(summary["studio_report"]); sr != "" && strings.TrimSpace(opts.PublishReportsRoot) != "" {
		pubPath, pubErr := publishStudioReport(sr, asString(summary["run_id"]), opts.PublishReportsRoot)
		if pubErr != nil {
			logMatrix(stderr, fmt.Sprintf("report publish failed (%s): %v", opts.PublishReportsRoot, pubErr))
			lims = append(lims, "report_publish_failed")
		} else if pubPath != "" {
			details["published_studio_report"] = pubPath
		}
	}
	if opts.PruneRaw {
		pr := pruneMatrixRawArtifacts(opts.OutDir, summary)
		details["pruned_raw"] = pr.PrunedRaw
		details["pruned_paths"] = pr.PrunedPaths
		details["reclaimed_bytes"] = pr.ReclaimedBytes
		if pr.SkippedReason != "" {
			details["prune_skipped_reason"] = pr.SkippedReason
		}
	}
	return code, CommandEnvelope{
		Command:      "matrix run",
		Status:       status,
		Completeness: completeness,
		EvidenceDir:  &evDir,
		Limitations:  lims,
		Details:      details,
	}, nil
}

func publishStudioReport(srcStudioJSON, runID, reportsRoot string) (string, error) {
	safeID := strings.TrimSpace(runID)
	if safeID == "" || strings.ContainsAny(safeID, `/\`) || safeID == "." || safeID == ".." {
		return "", fmt.Errorf("invalid run_id for report publish: %q", runID)
	}
	raw, err := os.ReadFile(srcStudioJSON)
	if err != nil {
		return "", err
	}
	dstDir := filepath.Join(reportsRoot, safeID)
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dstDir, "studio.json")
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return dst, nil
}
