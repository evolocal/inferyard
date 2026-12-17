package matrix

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

func admitTrial(ctx context.Context, trial Trial, deps MatrixDeps) error {
	probes := DefaultProbes()
	if deps.Probes != nil {
		probes = deps.Probes.withDefaults()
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

func runSmokeGate(
	ctx context.Context,
	plan map[string]any,
	trial Trial,
	outDir string,
	st *matrixState,
	deps MatrixDeps,
) (map[string]any, error) {
	smoke := asMap(plan["smoke"])
	smokeSuite := asString(smoke["suite"])
	minPassRate, _ := asFloat64(smoke["min_pass_rate"])
	logMatrix(deps.Stderr, fmt.Sprintf("smoke %s · %s × %s", smokeSuite, trial.Engine.Name, trial.Model.Name))
	attemptDir, err := nextAttemptDir(filepath.Join(outDir, "smoke", trial.TrialID))
	if err != nil {
		return nil, err
	}
	outcome, err := deps.Executor.RunTrial(ctx, attemptDir, buildTrialParams(plan, trial, smokeSuite))
	if err != nil {
		return nil, err
	}
	if blockingReasons[outcome.Reason] {
		return nil, &MatrixBlockedError{Reason: outcome.Reason}
	}

	var passedVal, totalVal any
	passed, hasPassed := strictInt64(outcome.Metrics["passed"])
	if hasPassed {
		passedVal = passed
	}
	total, hasTotal := strictInt64(outcome.Metrics["total"])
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
		"engine":   trial.Engine.Name,
		"model":    trial.Model.Name,
		"suite":    smokeSuite,
		"status":   status,
		"reason":   nullableNonEmpty(reason),
		"passed":   passedVal,
		"total":    totalVal,
		"run_path": nullableNonEmpty(outcome.RunPath),
	}
	st.Smoke[trial.PairKey()] = rec
	if err := saveMatrixState(outDir, st); err != nil {
		return nil, err
	}
	if reason != "" {
		logMatrix(deps.Stderr, fmt.Sprintf("smoke %s (%s)", status, reason))
	} else {
		logMatrix(deps.Stderr, fmt.Sprintf("smoke %s %d/%d", status, passed, total))
	}
	return rec, nil
}

func runSingleMatrixTrial(
	ctx context.Context,
	plan map[string]any,
	trial Trial,
	outDir string,
	st *matrixState,
	deps MatrixDeps,
	record map[string]any,
) error {
	suite := asString(plan["suite"])
	params := buildTrialParams(plan, trial, suite)
	if isContextSpeedSuite(suite) {
		params["context_speed_report_dir"] = filepath.Join(outDir, "report", "context-speed", trial.TrialID)
	}
	if reason := UnsupportedTrialReason(params); reason != "" {
		record["status"] = "failed"
		record["reason"] = reason
		applyTrialTuningEvidence(record, collectTrialTuningEvidence(trialEngineFamily(trial, params), trial.ExtraArgs, "", nil))
		return nil
	}
	if err := admitTrial(ctx, trial, deps); err != nil {
		return err
	}
	if asMap(plan["smoke"]) != nil {
		smokeRec := st.Smoke[trial.PairKey()]
		if smokeRec == nil {
			var err error
			smokeRec, err = runSmokeGate(ctx, plan, trial, outDir, st, deps)
			if err != nil {
				return err
			}
		}
		if asString(smokeRec["status"]) != "passed" {
			record["status"] = "smoke_blocked"
			record["reason"] = smokeRec["reason"]
			return nil
		}
		if err := admitTrial(ctx, trial, deps); err != nil {
			return err
		}
	}
	record["status"] = "running"
	if err := saveMatrixState(outDir, st); err != nil {
		return err
	}
	logMatrix(deps.Stderr, "run "+trial.TrialID)
	attemptDir, err := nextAttemptDir(filepath.Join(outDir, "trials", trial.TrialID))
	if err != nil {
		return err
	}
	outcome, err := deps.Executor.RunTrial(ctx, attemptDir, params)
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
		for _, k := range []string{
			"passed", "total", "decode_tokens_per_second",
			"output_tokens_per_second", "peak_rss_bytes",
		} {
			record[k] = outcome.Metrics[k]
		}
		for _, k := range []string{
			"prefill_tokens_per_second", "prefill_time_seconds",
			"prompt_tokens", "valid_samples",
		} {
			if v, exists := outcome.Metrics[k]; exists {
				record[k] = v
			} else if isContextSpeedSuite(suite) {
				record[k] = nil
			}
		}
		record["speed_metric"], record["below_speed_floor"] = evalSpeed(trial, outcome.Metrics)
		tuningEv := resolveTrialTuningEvidence(trial, params, outcome)
		applyTrialTuningEvidence(record, tuningEv)
		if tuningEv != nil && len(tuningEv.CaseQualities) > 0 {
			if st.CaseQualities == nil {
				st.CaseQualities = map[string]map[string]string{}
			}
			st.CaseQualities[trial.TrialID] = cloneStringMap(tuningEv.CaseQualities)
		}
	} else if outcome.State == "failed" {
		tuningEv := resolveTrialTuningEvidence(trial, params, outcome)
		applyTrialTuningEvidence(record, tuningEv)
	}
	return nil
}

func orderedSmokeEntries(trials []Trial, smoke map[string]map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(smoke))
	seen := make(map[string]bool, len(smoke))
	for _, t := range trials {
		pk := t.PairKey()
		if !seen[pk] {
			if rec := smoke[pk]; rec != nil {
				out = append(out, rec)
				seen[pk] = true
			}
		}
	}
	var extraKeys []string
	for k := range smoke {
		if !seen[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	sort.Strings(extraKeys)
	for _, k := range extraKeys {
		out = append(out, smoke[k])
	}
	return out
}

func exportMatrixReport(
	ctx context.Context,
	suite string,
	records []map[string]any,
	outDir string,
	deps MatrixDeps,
) (string, string) {
	if isContextSpeedSuite(suite) || allDoneRecordsContextSpeed(records) {
		exportContextSpeedTrialReports(ctx, records, outDir, deps.Stderr)
		return "", ""
	}
	runs := make([]string, 0)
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
