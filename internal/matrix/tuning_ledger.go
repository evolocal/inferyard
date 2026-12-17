package matrix

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"inferyard/internal/tuning"
)

const tuningLedgerFilename = "tuning-ledger.jsonl"

func appendMatrixTuningLedger(
	outDir string,
	summary map[string]any,
	trials []Trial,
	records []map[string]any,
	st *matrixState,
	deps MatrixDeps,
) {
	if len(trials) == 0 || len(records) == 0 {
		return
	}
	ledgerPath := filepath.Join(outDir, tuningLedgerFilename)
	existingCounts := map[string]int{}
	ledgerHasRows := false

	if _, statErr := os.Stat(ledgerPath); statErr == nil {
		existing, err := tuning.ReadLedger(ledgerPath)
		if err != nil {
			logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger read failed: %v", err))
			return
		}
		ledgerHasRows = len(existing) > 0
		for _, entry := range existing {
			existingCounts[ledgerDedupKey(entry)]++
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger stat failed: %v", statErr))
		return
	}

	runID := asString(summary["run_id"])
	recordedAt := asString(summary["finished_at"])
	if recordedAt == "" {
		recordedAt = nowISO(deps.Now)
	}

	pending := make([]tuning.LedgerEntry, 0, len(trials))
	pendingTrialIDs := make([]string, 0, len(trials))
	matchedTrialIDs := make([]string, 0, len(trials))
	awaitingBaseline := groupsAwaitingExplicitBaseline(records)

	limit := min(len(trials), len(records))
	for i := 0; i < limit; i++ {
		trial := trials[i]
		rec := records[i]
		status := asString(rec["status"])
		if status != "done" && status != "failed" {
			continue
		}
		if asString(rec["variant"]) != "baseline" {
			if anchorKey, ok := recordAnchorKey(rec); ok && awaitingBaseline[anchorKey] {
				continue
			}
		}
		entry := buildMatrixLedgerEntry(runID, recordedAt, trial, rec)
		key := ledgerDedupKey(entry)

		if ledgerHasRows && st != nil && st.LedgerRecorded[trial.TrialID] {
			if existingCounts[key] > 0 {
				existingCounts[key]--
			}
			continue
		}
		if existingCounts[key] > 0 {
			existingCounts[key]--
			matchedTrialIDs = append(matchedTrialIDs, trial.TrialID)
			continue
		}
		pending = append(pending, entry)
		pendingTrialIDs = append(pendingTrialIDs, trial.TrialID)
	}

	if len(pending) > 0 {
		if err := tuning.AppendLedger(ledgerPath, pending); err != nil {
			logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger append failed: %v", err))
			return
		}
	}
	if st != nil && (len(pendingTrialIDs) > 0 || len(matchedTrialIDs) > 0) {
		if st.LedgerRecorded == nil {
			st.LedgerRecorded = map[string]bool{}
		}
		dirty := false
		for _, tid := range matchedTrialIDs {
			if !st.LedgerRecorded[tid] {
				st.LedgerRecorded[tid] = true
				dirty = true
			}
		}
		for _, tid := range pendingTrialIDs {
			if !st.LedgerRecorded[tid] {
				st.LedgerRecorded[tid] = true
				dirty = true
			}
		}
		if dirty {
			if err := saveMatrixState(outDir, st); err != nil {
				logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger state update failed: %v", err))
			}
		}
	}
}

func buildMatrixLedgerEntry(runID, recordedAt string, trial Trial, rec map[string]any) tuning.LedgerEntry {
	family := trialEngineFamily(trial, nil)
	extraArgs, _ := asStringSlice(rec["extra_args"])
	if len(extraArgs) == 0 && len(trial.ExtraArgs) > 0 {
		extraArgs = cloneStrings(trial.ExtraArgs)
	}

	lossy := asBool(rec["lossy"])
	lossyReasons, _ := asStringSlice(rec["lossy_reasons"])
	if _, hasLossy := rec["lossy"]; !hasLossy {
		cls := tuning.ClassifyArgs(family, extraArgs)
		lossy = cls.Lossy
		lossyReasons = cls.Reasons
	}

	ctxPtr := optionalInt64Ptr(rec["context_size"])
	if ctxPtr == nil && trial.ContextSize > 0 {
		v := int64(trial.ContextSize)
		ctxPtr = &v
	}

	speedMetric := asString(rec["speed_metric"])
	var speedTPS *float64
	if speedMetric != "" {
		if v, ok := asFloat64(rec[speedMetric]); ok {
			speedTPS = &v
		}
	}

	verdict := asString(rec["verdict"])
	verdictReasons, _ := asStringSlice(rec["verdict_reasons"])
	if asString(rec["status"]) == "failed" && verdict == "" {
		verdict = tuning.VerdictFailed
		if reason := strings.TrimSpace(asString(rec["reason"])); reason != "" {
			verdictReasons = []string{reason}
		}
	}

	noiseReasons, _ := asStringSlice(rec["noise_reasons"])
	var extraOut []string
	if len(extraArgs) > 0 {
		extraOut = cloneStrings(extraArgs)
	}

	return tuning.LedgerEntry{
		Definition:         tuning.LedgerDefinition,
		RecordedAt:         recordedAt,
		Source:             "matrix",
		RunID:              runID,
		Engine:             asString(rec["engine"]),
		Family:             family,
		Model:              asString(rec["model"]),
		ContextSize:        ctxPtr,
		Variant:            asString(rec["variant"]),
		ExtraArgs:          extraOut,
		Lossy:              lossy,
		LossyReasons:       cloneStrings(lossyReasons),
		ParamStatus:        asString(rec["startup_params_status"]),
		ParamMismatchCount: optionalInt64Ptr(rec["startup_params_mismatch_count"]),
		NoiseStatus:        asString(rec["noise_status"]),
		NoiseReasons:       cloneStrings(noiseReasons),
		SpeedMetric:        speedMetric,
		SpeedTPS:           speedTPS,
		SpeedDeltaPct:      optionalFloat(rec["speed_delta_pct"]),
		Passed:             optionalInt64Ptr(rec["passed"]),
		Total:              optionalInt64Ptr(rec["total"]),
		PairedFlips:        pairedFlipsFromMap(rec["paired_flips"]),
		PeakMemoryBytes:    optionalRoundedInt64Ptr(rec["peak_rss_bytes"]),
		Verdict:            verdict,
		VerdictReasons:     cloneStrings(verdictReasons),
	}
}

func ledgerDedupKey(e tuning.LedgerEntry) string {
	ctxStr := ""
	if e.ContextSize != nil {
		ctxStr = strconv.FormatInt(*e.ContextSize, 10)
	}
	return strings.Join([]string{
		e.RunID,
		e.Engine,
		e.Model,
		ctxStr,
		e.Variant,
		strings.Join(e.ExtraArgs, "\x1f"),
	}, "\x00")
}

func optionalRoundedInt64Ptr(v any) *int64 {
	if n, ok := optionalInt64(v); ok {
		return &n
	}
	if f, ok := asFloat64(v); ok && f >= 0 && f <= float64(math.MaxInt64) {
		n := int64(math.Round(f))
		return &n
	}
	return nil
}
