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

func ledgerEntryToStoreRow(e tuning.LedgerEntry) (store.TuningLedgerRow, error) {
	raw, err := json.Marshal(e)
	if err != nil {
		return store.TuningLedgerRow{}, err
	}
	sum := sha256.Sum256([]byte(ledgerDedupKey(e)))
	return store.TuningLedgerRow{
		Source: e.Source, RunID: e.RunID, Variant: "mx:" + hex.EncodeToString(sum[:16]),
		RecordedAt: e.RecordedAt, Engine: e.Engine, Family: e.Family, Model: e.Model,
		Verdict: e.Verdict, EntryJSON: string(raw),
	}, nil
}

func loadExistingMatrixLedgerCounts(ctx context.Context, ledgerPath string, ms *matrixStateStore, deps MatrixDeps) (map[string]int, bool, error) {
	counts := map[string]int{}
	info, err := os.Stat(ledgerPath)
	fileExists := err == nil && !info.IsDir()
	if err == nil && info.IsDir() {
		dirErr := fmt.Errorf("tuning ledger read failed: %s is a directory", ledgerPath)
		logMatrix(deps.Stderr, dirErr.Error())
		return nil, false, dirErr
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		statErr := fmt.Errorf("tuning ledger stat failed: %w", err)
		logMatrix(deps.Stderr, statErr.Error())
		return nil, false, statErr
	}

	if ms != nil && ms.db != nil {
		opCtx, cancel := withMatrixDBTimeout(ctx)
		defer cancel()
		migratedVal, hasMigrated, mErr := ms.db.GetMeta(opCtx, matrixLedgerMigratedMetaKey)
		if mErr == nil && hasMigrated && migratedVal == "1" {
			if !fileExists {
				return counts, false, nil
			}
			if dbRows, qErr := ms.db.ListTuningLedgerRows(opCtx, store.Budget{}); qErr == nil {
				for _, r := range dbRows {
					var e tuning.LedgerEntry
					if json.Unmarshal([]byte(r.EntryJSON), &e) == nil {
						counts[ledgerDedupKey(e)]++
					}
				}
				return counts, len(dbRows) > 0, nil
			}
		} else {
			if fileExists {
				existing, err := tuning.ReadLedger(ledgerPath)
				if err != nil {
					readErr := fmt.Errorf("tuning ledger read failed: %w", err)
					logMatrix(deps.Stderr, readErr.Error())
					return nil, false, readErr
				}
				dbRows := make([]store.TuningLedgerRow, 0, len(existing))
				for _, e := range existing {
					counts[ledgerDedupKey(e)]++
					if row, rErr := ledgerEntryToStoreRow(e); rErr == nil {
						dbRows = append(dbRows, row)
					}
				}
				if len(dbRows) > 0 {
					if _, aErr := ms.db.AppendTuningLedgerRows(opCtx, dbRows); aErr != nil {
						migErr := fmt.Errorf("tuning ledger sqlite migration failed: %w", aErr)
						logMatrix(deps.Stderr, migErr.Error())
						return nil, false, migErr
					}
				}
				_ = ms.db.SetMeta(opCtx, matrixLedgerMigratedMetaKey, "1")
				return counts, len(existing) > 0, nil
			}
			_ = ms.db.SetMeta(opCtx, matrixLedgerMigratedMetaKey, "1")
			return counts, false, nil
		}
	}

	if fileExists {
		existing, err := tuning.ReadLedger(ledgerPath)
		if err != nil {
			readErr := fmt.Errorf("tuning ledger read failed: %w", err)
			logMatrix(deps.Stderr, readErr.Error())
			return nil, false, readErr
		}
		for _, e := range existing {
			counts[ledgerDedupKey(e)]++
		}
		return counts, len(existing) > 0, nil
	}
	return counts, false, nil
}

func appendMatrixTuningLedger(ctx context.Context, outDir string, summary map[string]any, trials []Trial, records []map[string]any, st *matrixState, ms *matrixStateStore, deps MatrixDeps) error {
	if len(trials) == 0 || len(records) == 0 {
		return nil
	}
	ledgerPath := filepath.Join(outDir, tuningLedgerFilename)
	existingCounts, ledgerHasRows, err := loadExistingMatrixLedgerCounts(ctx, ledgerPath, ms, deps)
	if err != nil {
		return err
	}
	runID, recordedAt := asString(summary["run_id"]), asString(summary["finished_at"])
	if recordedAt == "" {
		recordedAt = nowISO(deps.Now)
	}
	var pending []tuning.LedgerEntry
	var markIDs []string
	awaitingBaseline := groupsAwaitingExplicitBaseline(records)

	for i := range min(len(trials), len(records)) {
		trial, rec := trials[i], records[i]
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
			markIDs = append(markIDs, trial.TrialID)
			continue
		}
		pending = append(pending, entry)
		markIDs = append(markIDs, trial.TrialID)
	}

	if len(pending) > 0 {
		if err := tuning.AppendLedger(ledgerPath, pending); err != nil {
			appendErr := fmt.Errorf("tuning ledger append failed: %w", err)
			logMatrix(deps.Stderr, appendErr.Error())
			return appendErr
		}
		if ms != nil && ms.db != nil {
			dbRows := make([]store.TuningLedgerRow, 0, len(pending))
			for _, e := range pending {
				if row, err := ledgerEntryToStoreRow(e); err == nil {
					dbRows = append(dbRows, row)
				}
			}
			if len(dbRows) > 0 {
				opCtx, cancel := withMatrixDBTimeout(ctx)
				_, err := ms.db.AppendTuningLedgerRows(opCtx, dbRows)
				if err != nil {
					dbErr := fmt.Errorf("tuning ledger sqlite append failed: %w", err)
					logMatrix(deps.Stderr, dbErr.Error())
					_ = ms.db.SetMeta(opCtx, matrixLedgerMigratedMetaKey, "0")
					cancel()
					return dbErr
				}
				cancel()
			}
		}
	}
	if st != nil {
		for _, tid := range markIDs {
			st.LedgerRecorded[tid] = true
		}
	}
	return nil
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
		lossy, lossyReasons = cls.Lossy, cls.Reasons
	}
	ctxPtr := optionalInt64Ptr(rec["context_size"])
	if ctxPtr == nil && trial.ContextSize > 0 {
		v := int64(trial.ContextSize)
		ctxPtr = &v
	}
	speedMetric := asString(rec["speed_metric"])
	var speedTPS *float64
	if speedMetric != "" {
		speedTPS = optionalFloat(rec[speedMetric])
	}
	verdict := asString(rec["verdict"])
	verdictReasons, _ := asStringSlice(rec["verdict_reasons"])
	if asString(rec["status"]) == "failed" && verdict == "" {
		verdict = tuning.VerdictFailed
		if r := strings.TrimSpace(asString(rec["reason"])); r != "" {
			verdictReasons = []string{r}
		}
	}
	noiseReasons, _ := asStringSlice(rec["noise_reasons"])
	var peakMem *int64
	if n, ok := optionalInt64(rec["peak_rss_bytes"]); ok {
		peakMem = &n
	} else if f, ok := asFloat64(rec["peak_rss_bytes"]); ok && f >= 0 && f <= float64(math.MaxInt64) {
		n := int64(math.Round(f))
		peakMem = &n
	}
	return tuning.LedgerEntry{
		Definition: tuning.LedgerDefinition, RecordedAt: recordedAt, Source: "matrix", RunID: runID,
		Engine: asString(rec["engine"]), Family: family, Model: asString(rec["model"]),
		ContextSize: ctxPtr, Variant: asString(rec["variant"]), ExtraArgs: cloneStrings(extraArgs),
		Lossy: lossy, LossyReasons: cloneStrings(lossyReasons),
		ParamStatus: asString(rec["startup_params_status"]), ParamMismatchCount: optionalInt64Ptr(rec["startup_params_mismatch_count"]),
		NoiseStatus: asString(rec["noise_status"]), NoiseReasons: cloneStrings(noiseReasons),
		SpeedMetric: speedMetric, SpeedTPS: speedTPS, SpeedDeltaPct: optionalFloat(rec["speed_delta_pct"]),
		Passed: optionalInt64Ptr(rec["passed"]), Total: optionalInt64Ptr(rec["total"]),
		PairedFlips: pairedFlipsFromMap(rec["paired_flips"]), PeakMemoryBytes: peakMem,
		Verdict: verdict, VerdictReasons: cloneStrings(verdictReasons),
	}
}

func ledgerDedupKey(e tuning.LedgerEntry) string {
	ctxStr := ""
	if e.ContextSize != nil {
		ctxStr = strconv.FormatInt(*e.ContextSize, 10)
	}
	return strings.Join([]string{e.RunID, e.Engine, e.Model, ctxStr, e.Variant, strings.Join(e.ExtraArgs, "\x1f")}, "\x00")
}
