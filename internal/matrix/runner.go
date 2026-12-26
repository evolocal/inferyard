package matrix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// RunMatrix executes or resumes a frozen matrix plan, persisting state in SQLite matrix.db
// and writing report/studio.json and schema-validated matrix-summary.json.
func RunMatrix(ctx context.Context, planPath, outDir string, deps MatrixDeps) (int, map[string]any, error) {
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
	st, ms, preserved, err := openOutput(ctx, plan, outDir, deps)
	if err != nil {
		return ExitBlocked, nil, err
	}
	if preserved != nil {
		return ExitComplete, preserved, nil
	}
	defer ms.Close()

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
	if err := ms.saveAll(ctx, "running", st, trials); err != nil {
		return 0, nil, err
	}
	if deps.Executor != nil {
		defer deps.Executor.ReleaseKeptService(true)
	}

	suite := asString(plan["suite"])
	blockedReason := ""
	for i, trial := range trials {
		rec := records[i]
		if terminalStatuses[asString(rec["status"])] {
			continue
		}
		if ctx != nil && ctx.Err() != nil {
			_ = ms.saveRunHeader(ctx, "interrupted", st)
			return ExitInterrupted, nil, context.Canceled
		}
		nextFP := ""
		if !isAgentBenchSuite(suite) {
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
				return ExitInterrupted, nil, context.Canceled
			}
			return 0, nil, trialErr
		}
		if r := asString(rec["reason"]); r != "" {
			logMatrix(deps.Stderr, fmt.Sprintf("%s -> %s (%s)", trial.TrialID, asString(rec["status"]), r))
		} else {
			logMatrix(deps.Stderr, fmt.Sprintf("%s -> %s", trial.TrialID, asString(rec["status"])))
		}
	}
	if deps.Executor != nil {
		deps.Executor.ReleaseKeptService(true)
	}

	studioReport, exportProblem := exportMatrixReport(ctx, suite, records, outDir, deps)
	enrichSummaryTuningVerdicts(trials, records, st.CaseQualities, studioReport)
	status, exitCode := "complete", ExitComplete
	if blockedReason != "" {
		status, exitCode = "blocked", ExitBlocked
	} else if exportProblem != "" || anyTrialNotDone(records) {
		status, exitCode = "partial", ExitPartial
	}
	finalReason := blockedReason
	if finalReason == "" {
		finalReason = exportProblem
	}
	summary := map[string]any{
		"schema_version": SchemaVersion, "run_id": asString(plan["run_id"]), "node": asString(plan["node"]),
		"platform": runtime.GOOS, "inferyard_version": ver, "reasoning_mode": effectiveReasoningMode(plan),
		"status": status, "blocked_reason": nullableNonEmpty(finalReason), "studio_report": nullableNonEmpty(studioReport),
		"started_at": st.StartedAt, "finished_at": nowISO(deps.Now),
		"smoke": orderedSmokeEntries(trials, st.Smoke), "trials": records,
	}
	if err := ValidateSummaryDocument(summary); err != nil {
		return 0, nil, err
	}
	if err := appendMatrixTuningLedger(ctx, outDir, summary, trials, records, st, ms, deps); err != nil {
		if blockedReason == "" {
			status, exitCode = "partial", ExitPartial
			if finalReason == "" {
				finalReason = "tuning_ledger_failed"
			}
			summary["status"] = status
			summary["blocked_reason"] = nullableNonEmpty(finalReason)
		}
	}
	if err := writePrettyJSON(filepath.Join(outDir, "matrix-summary.json"), summary); err != nil {
		return 0, nil, err
	}
	if err := ms.saveRunHeader(ctx, status, st); err != nil {
		return 0, nil, err
	}
	return exitCode, summary, nil
}

func runSingleMatrixTrial(ctx context.Context, plan map[string]any, trial Trial, nextTrialFP, outDir string, st *matrixState, ms *matrixStateStore, deps MatrixDeps, record map[string]any) error {
	suite := asString(plan["suite"])
	params := buildTrialParams(plan, trial, suite)
	if isAgentBenchSuite(suite) {
		params["agent_bench_report_dir"] = filepath.Join(outDir, "report", "agent-interaction", trial.TrialID)
	}
	if reason := UnsupportedTrialReason(params); reason != "" {
		record["status"], record["reason"] = "failed", reason
		applyTrialTuningEvidence(record, collectTrialTuningEvidence(trialEngineFamily(trial, params), trial.ExtraArgs, "", nil))
		return nil
	}

	admit := func(keptOnly bool) error {
		probes := DefaultProbes()
		if deps.Probes != nil {
			probes = deps.Probes.withDefaults()
		}
		if keptOnly {
			if probes.HostDirty(ctx) {
				logMatrix(deps.Stderr, fmt.Sprintf("preflight blocked before %s: host_lock_dirty", trial.TrialID))
				return &MatrixBlockedError{Reason: "host_lock_dirty"}
			}
			return nil
		}
		settle := defaultPreflightSettle
		if deps.SettleDuration != nil {
			settle = *deps.SettleDuration
		}
		reason, err := Admit(ctx, trial.Preflight, probes, defaultPreflightAttempts, settle)
		if err != nil {
			return err
		}
		if reason != "" {
			logMatrix(deps.Stderr, fmt.Sprintf("preflight blocked before %s: %s", trial.TrialID, reason))
			return &MatrixBlockedError{Reason: reason}
		}
		return nil
	}

	exec := deps.Executor
	formalFP := ""
	if !isAgentBenchSuite(suite) {
		formalFP = engineStartupFingerprint(params)
	}
	reusingKept := exec != nil && formalFP != "" && exec.HasHealthyKeptService(ctx, formalFP)
	if !reusingKept && exec != nil {
		exec.ReleaseKeptService(true)
	}
	if err := admit(reusingKept); err != nil {
		if reusingKept && exec != nil {
			exec.ReleaseKeptService(true)
		}
		return err
	}

	if smoke := asMap(plan["smoke"]); smoke != nil {
		smokeRec := st.Smoke[trial.PairKey()]
		ranSmoke := false
		if smokeRec == nil {
			ranSmoke = true
			var err error
			if smokeRec, err = runSmokeGate(ctx, plan, trial, outDir, st, ms, deps, formalFP); err != nil {
				return err
			}
		}
		if asString(smokeRec["status"]) != "passed" {
			if exec != nil {
				exec.ReleaseKeptService(true)
			}
			record["status"], record["reason"] = "smoke_blocked", smokeRec["reason"]
			return nil
		}
		reusingSmoke := exec != nil && formalFP != "" && exec.HasHealthyKeptService(ctx, formalFP)
		if reusingSmoke {
			if err := admit(true); err != nil {
				exec.ReleaseKeptService(true)
				return err
			}
		} else if ranSmoke || !reusingKept {
			if exec != nil {
				exec.ReleaseKeptService(true)
			}
			if err := admit(false); err != nil {
				return err
			}
		}
	}

	record["status"] = "running"
	if err := ms.saveTrial(ctx, trial.TrialID, record, nil); err != nil {
		return err
	}
	logMatrix(deps.Stderr, "run "+trial.TrialID)
	attemptDir, err := nextAttemptDir(filepath.Join(outDir, "trials", trial.TrialID))
	if err != nil {
		return err
	}
	if exec != nil {
		if formalFP != "" && nextTrialFP == formalFP {
			exec.PrepareNextFingerprint(nextTrialFP)
		} else {
			exec.PrepareNextFingerprint("")
		}
	}
	outcome, err := deps.runTrial(ctx, attemptDir, params)
	if err != nil {
		return err
	}
	if blockingReasons[outcome.Reason] {
		return &MatrixBlockedError{Reason: outcome.Reason}
	}
	record["status"] = outcome.State
	record["reason"] = nullableNonEmpty(outcome.Reason)
	record["run_path"] = nullableNonEmpty(outcome.RunPath)
	if outcome.State == "done" {
		for _, k := range []string{"passed", "total", "decode_tokens_per_second", "output_tokens_per_second", "peak_rss_bytes"} {
			record[k] = outcome.Metrics[k]
		}
		for _, k := range []string{"prefill_tokens_per_second", "prefill_time_seconds", "prompt_tokens", "valid_samples", "agent_id", "scenario_id", "context_tier", "agent_metrics"} {
			if v, exists := outcome.Metrics[k]; exists {
				record[k] = v
			} else if isAgentBenchSuite(suite) {
				record[k] = nil
			}
		}
		record["speed_metric"], record["below_speed_floor"] = evalSpeed(trial, outcome.Metrics)
		tuningEv := resolveTrialTuningEvidence(trial, params, outcome)
		applyTrialTuningEvidence(record, tuningEv)
		if tuningEv != nil && len(tuningEv.CaseQualities) > 0 {
			st.CaseQualities[trial.TrialID] = cloneStringMap(tuningEv.CaseQualities)
		}
	} else if outcome.State == "failed" {
		applyTrialTuningEvidence(record, resolveTrialTuningEvidence(trial, params, outcome))
	}
	return nil
}

func runSmokeGate(ctx context.Context, plan map[string]any, trial Trial, outDir string, st *matrixState, ms *matrixStateStore, deps MatrixDeps, keepWarmFP string) (map[string]any, error) {
	smoke := asMap(plan["smoke"])
	smokeSuite := asString(smoke["suite"])
	minPassRate, _ := asFloat64(smoke["min_pass_rate"])
	logMatrix(deps.Stderr, fmt.Sprintf("smoke %s · %s × %s", smokeSuite, trial.Engine.Name, trial.Model.Name))
	attemptDir, err := nextAttemptDir(filepath.Join(outDir, "smoke", trial.TrialID))
	if err != nil {
		return nil, err
	}
	if deps.Executor != nil {
		deps.Executor.PrepareNextFingerprint(keepWarmFP)
	}
	outcome, err := deps.runTrial(ctx, attemptDir, buildTrialParams(plan, trial, smokeSuite))
	if err != nil {
		if deps.Executor != nil {
			deps.Executor.ReleaseKeptService(false)
		}
		return nil, err
	}
	if blockingReasons[outcome.Reason] {
		if deps.Executor != nil {
			deps.Executor.ReleaseKeptService(false)
		}
		return nil, &MatrixBlockedError{Reason: outcome.Reason}
	}
	var passedVal, totalVal any
	passed, hasPassed := strictInt64(outcome.Metrics["passed"])
	total, hasTotal := strictInt64(outcome.Metrics["total"])
	if hasPassed {
		passedVal = passed
	}
	if hasTotal {
		totalVal = total
	}
	status, reason := "passed", ""
	switch {
	case outcome.State != "done":
		status, reason = "failed", outcome.Reason
	case !hasPassed || !hasTotal || total == 0:
		status, reason = "failed", "smoke_quality_missing"
	case float64(passed)/float64(total) < minPassRate:
		status, reason = "failed", "smoke_below_threshold"
	}
	rec := map[string]any{
		"engine": trial.Engine.Name, "model": trial.Model.Name, "suite": smokeSuite,
		"status": status, "reason": nullableNonEmpty(reason), "passed": passedVal, "total": totalVal,
		"run_path": nullableNonEmpty(outcome.RunPath),
	}
	st.Smoke[trial.PairKey()] = rec
	if err := ms.saveRunHeader(ctx, "running", st); err != nil {
		return nil, err
	}
	if reason != "" {
		logMatrix(deps.Stderr, fmt.Sprintf("smoke %s (%s)", status, reason))
	} else {
		logMatrix(deps.Stderr, fmt.Sprintf("smoke %s %d/%d", status, passed, total))
	}
	return rec, nil
}

func orderedSmokeEntries(trials []Trial, smoke map[string]map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(smoke))
	seen := make(map[string]bool, len(smoke))
	for _, t := range trials {
		if pk := t.PairKey(); !seen[pk] && smoke[pk] != nil {
			out = append(out, smoke[pk])
			seen[pk] = true
		}
	}
	var extra []string
	for k := range smoke {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		out = append(out, smoke[k])
	}
	return out
}

func exportMatrixReport(ctx context.Context, suite string, records []map[string]any, outDir string, deps MatrixDeps) (string, string) {
	if isAgentBenchSuite(suite) || allDoneRecordsAgentBench(records) {
		exportAgentBenchTrialReports(ctx, records, outDir, deps.Stderr)
		return "", ""
	}
	var runs []string
	for _, rec := range records {
		if asString(rec["status"]) == "done" {
			if rp := asString(rec["run_path"]); rp != "" {
				runs = append(runs, rp)
			}
		}
	}
	if len(runs) == 0 {
		return "", ""
	}
	reportDir := filepath.Join(outDir, "report")
	_ = os.RemoveAll(reportDir)
	exporter := deps.ExportReport
	if exporter == nil {
		exporter = ExportVerifiedReport
	}
	reportPath, err := exporter(ctx, runs, reportDir)
	if err != nil {
		logMatrix(deps.Stderr, fmt.Sprintf("report export failed: %v", err))
		return "", "report_export_failed"
	}
	return reportPath, ""
}

func anyTrialNotDone(records []map[string]any) bool {
	for _, rec := range records {
		if asString(rec["status"]) != "done" {
			return true
		}
	}
	return false
}

// ExecuteMatrixRun acquires the output lock, emits STARTED_MARKER, runs RunMatrix, and formats the CLI envelope.
func ExecuteMatrixRun(ctx context.Context, opts ExecuteOptions) (int, CommandEnvelope, error) {
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	blocked := func(reason string) (int, CommandEnvelope, error) {
		_, _ = fmt.Fprintf(stderr, "matrix blocked: %s\n", reason)
		return ExitBlocked, CommandEnvelope{
			Command: "matrix run", Status: "blocked", Completeness: "incomplete", Limitations: []string{reason},
		}, nil
	}
	lock, err := AcquireOutputLock(opts.OutDir, time.Second)
	if err != nil {
		if reason, ok := IsBlocked(err); ok {
			return blocked(reason)
		}
		return 0, CommandEnvelope{}, err
	}
	defer func() { _ = lock.Release() }()

	token := os.Getenv(StartTokenEnv)
	if token == "" {
		token = "-"
	}
	_, _ = fmt.Fprintf(stderr, "%s token=%s pid=%d\n", StartedMarker, token, os.Getpid())

	var deps MatrixDeps
	var managedExec *NodeTrialExecutor
	closeManaged := func() {
		if managedExec != nil {
			managedExec.Close()
			managedExec = nil
		}
	}
	defer closeManaged()

	if opts.Deps != nil {
		deps = *opts.Deps
	} else {
		stateDir := filepath.Join(opts.OutDir, NodeStateDir)
		if err := os.MkdirAll(stateDir, 0o755); err != nil {
			return 0, CommandEnvelope{}, err
		}
		exec := NewNodeTrialExecutor(stateDir)
		exec.HostLockPath, exec.HostStatePath = opts.HostLockPath, opts.HostStatePath
		if err := exec.Open(); err != nil {
			return 0, CommandEnvelope{}, err
		}
		managedExec = exec
		probes := DefaultProbesWithStatePath(opts.HostStatePath)
		deps = MatrixDeps{Executor: exec, ExportReport: ExportVerifiedReport, Probes: &probes}
	}
	if deps.Version == "" {
		deps.Version = opts.Version
	}
	if deps.Stderr == nil {
		deps.Stderr = stderr
	}

	code, summary, err := RunMatrix(ctx, opts.PlanPath, opts.OutDir, deps)
	closeManaged()
	if err != nil {
		if reason, ok := IsBlocked(err); ok {
			return blocked(reason)
		}
		if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
			_, _ = fmt.Fprintln(stderr, "cancelled")
			return ExitInterrupted, CommandEnvelope{
				Command: "matrix run", Status: "interrupted", Completeness: "incomplete", Limitations: []string{"cancelled"},
			}, nil
		}
		return 0, CommandEnvelope{}, err
	}

	status, completeness := asString(summary["status"]), "incomplete"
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
			if cur, ok := counts[asString(row["status"])].(int); ok {
				counts[asString(row["status"])] = cur + 1
			}
		}
	}
	evDir := opts.OutDir
	details := map[string]any{
		"summary": filepath.Join(opts.OutDir, "matrix-summary.json"),
		"studio_report": summary["studio_report"], "trials": counts,
	}
	if sr := asString(summary["studio_report"]); sr != "" && strings.TrimSpace(opts.PublishReportsRoot) != "" {
		if pubPath, err := publishStudioReport(sr, asString(summary["run_id"]), opts.PublishReportsRoot); err != nil {
			logMatrix(stderr, fmt.Sprintf("report publish failed (%s): %v", opts.PublishReportsRoot, err))
			lims = append(lims, "report_publish_failed")
		} else if pubPath != "" {
			details["published_studio_report"] = pubPath
		}
	}
	if opts.PruneRaw {
		pr := pruneMatrixRawArtifacts(opts.OutDir, summary)
		details["pruned_raw"], details["pruned_paths"], details["reclaimed_bytes"] = pr.PrunedRaw, pr.PrunedPaths, pr.ReclaimedBytes
		if pr.SkippedReason != "" {
			details["prune_skipped_reason"] = pr.SkippedReason
		}
	}
	return code, CommandEnvelope{
		Command: "matrix run", Status: status, Completeness: completeness,
		EvidenceDir: &evDir, Limitations: lims, Details: details,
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
	f, err := os.CreateTemp(dstDir, filepath.Base(dst)+".tmp-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	cleanup = false
	return dst, nil
}
