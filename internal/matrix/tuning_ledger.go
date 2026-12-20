package matrix

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"inferyard/internal/store"
	"inferyard/internal/tuning"
)

const tuningLedgerFilename = "tuning-ledger.jsonl"

func ledgerSQLiteVariantKey(e tuning.LedgerEntry) string {
	sum := sha256.Sum256([]byte(ledgerDedupKey(e)))
	return "mx:" + hex.EncodeToString(sum[:16])
}

func ledgerEntryToStoreRow(e tuning.LedgerEntry) (store.TuningLedgerRow, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return store.TuningLedgerRow{}, err
	}
	return store.TuningLedgerRow{
		Source:     e.Source,
		RunID:      e.RunID,
		Variant:    ledgerSQLiteVariantKey(e),
		RecordedAt: e.RecordedAt,
		Engine:     e.Engine,
		Family:     e.Family,
		Model:      e.Model,
		Verdict:    e.Verdict,
		EntryJSON:  string(raw),
	}, nil
}

func loadExistingMatrixLedgerCounts(
	ctx context.Context,
	ledgerPath string,
	ms *matrixStateStore,
	deps MatrixDeps,
) (map[string]int, bool, bool) {
	existingCounts := map[string]int{}
	statInfo, statErr := os.Stat(ledgerPath)
	fileExists := false
	if statErr == nil {
		if statInfo.IsDir() {
			logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger read failed: %s is a directory", ledgerPath))
			return nil, false, false
		}
		fileExists = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger stat failed: %v", statErr))
		return nil, false, false
	}

	if ms != nil && ms.db != nil {
		opCtx, cancel := withMatrixDBTimeout(ctx)
		defer cancel()

		migratedVal, hasMigrated, mErr := ms.db.GetMeta(opCtx, matrixLedgerMigratedMetaKey)
		migrated := mErr == nil && hasMigrated && migratedVal == "1"
		if !migrated {
			if fileExists {
				existing, err := tuning.ReadLedger(ledgerPath)
				if err != nil {
					logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger read failed: %v", err))
					return nil, false, false
				}
				dbRows := make([]store.TuningLedgerRow, 0, len(existing))
				for _, entry := range existing {
					existingCounts[ledgerDedupKey(entry)]++
					if row, rErr := ledgerEntryToStoreRow(entry); rErr == nil {
						dbRows = append(dbRows, row)
					}
				}
				if len(dbRows) > 0 {
					if _, aErr := ms.db.AppendTuningLedgerRows(opCtx, dbRows); aErr != nil {
						logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger sqlite migration failed: %v", aErr))
						return nil, false, false
					}
				}
				if sErr := ms.db.SetMeta(opCtx, matrixLedgerMigratedMetaKey, "1"); sErr != nil {
					logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger migration marker failed: %v", sErr))
				}
				return existingCounts, len(existing) > 0, true
			}
			if sErr := ms.db.SetMeta(opCtx, matrixLedgerMigratedMetaKey, "1"); sErr != nil {
				logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger migration marker failed: %v", sErr))
			}
			return existingCounts, false, true
		}

		// Already migrated: deduplicate purely from SQLite without re-reading tuning-ledger.jsonl!
		if fileExists {
			dbRows, qErr := ms.db.ListTuningLedgerRows(opCtx, store.Budget{})
			if qErr == nil {
				for _, r := range dbRows {
					var entry tuning.LedgerEntry
					if json.Unmarshal([]byte(r.EntryJSON), &entry) == nil {
						existingCounts[ledgerDedupKey(entry)]++
					}
				}
				return existingCounts, len(dbRows) > 0, true
			}
		} else {
			return existingCounts, false, true
		}
	}

	if fileExists {
		existing, err := tuning.ReadLedger(ledgerPath)
		if err != nil {
			logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger read failed: %v", err))
			return nil, false, false
		}
		for _, entry := range existing {
			existingCounts[ledgerDedupKey(entry)]++
		}
		return existingCounts, len(existing) > 0, true
	}
	return existingCounts, false, true
}

func appendMatrixTuningLedger(
	ctx context.Context,
	outDir string,
	summary map[string]any,
	trials []Trial,
	records []map[string]any,
	st *matrixState,
	ms *matrixStateStore,
	deps MatrixDeps,
) {
	if len(trials) == 0 || len(records) == 0 {
		return
	}
	ledgerPath := filepath.Join(outDir, tuningLedgerFilename)
	existingCounts, ledgerHasRows, ok := loadExistingMatrixLedgerCounts(ctx, ledgerPath, ms, deps)
	if !ok {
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
		if ms != nil && ms.db != nil {
			dbRows := make([]store.TuningLedgerRow, 0, len(pending))
			for _, entry := range pending {
				if row, rErr := ledgerEntryToStoreRow(entry); rErr == nil {
					dbRows = append(dbRows, row)
				}
			}
			if len(dbRows) > 0 {
				opCtx, cancel := withMatrixDBTimeout(ctx)
				_, aErr := ms.db.AppendTuningLedgerRows(opCtx, dbRows)
				if aErr != nil {
					logMatrix(deps.Stderr, fmt.Sprintf("tuning ledger sqlite append failed: %v", aErr))
					// Clear the migration marker so the next run re-syncs from JSONL instead of duplicating entries.
					_ = ms.db.SetMeta(opCtx, matrixLedgerMigratedMetaKey, "0")
				}
				cancel()
			}
		}
	}
	if st != nil && (len(pendingTrialIDs) > 0 || len(matchedTrialIDs) > 0) {
		if st.LedgerRecorded == nil {
			st.LedgerRecorded = map[string]bool{}
		}
		for _, tid := range matchedTrialIDs {
			st.LedgerRecorded[tid] = true
		}
		for _, tid := range pendingTrialIDs {
			st.LedgerRecorded[tid] = true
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
