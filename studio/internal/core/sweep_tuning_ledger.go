package core

import (
	"context"
	"encoding/json"
	"fmt"
	"inferyard/internal/store"
	"inferyard/internal/tuning"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const sweepLedgerFileName = "tuning-ledger.jsonl"

func (s *Service) completeSweep(rec *SweepRecord) {
	s.refreshSweepPairedFlips(rec)
	rec.State = SweepStateCompleted
	rec.Recommendation = rec.EffectiveRecommendation()
}

func sweepLedgerSpeedMetricName(metric string) string {
	switch metric {
	case SweepSpeedDecode:
		return "decode_tokens_per_second"
	case SweepSpeedOutput:
		return "output_tokens_per_second"
	default:
		return metric
	}
}

func sweepLedgerVariant(it SweepItem) string {
	if len(it.Values) == 0 {
		return fmt.Sprintf("#%d", it.Index+1)
	}
	keys := make([]string, 0, len(it.Values))
	for k := range it.Values {
		keys = append(keys, string(k))
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+it.Values[RunParamField(k)])
	}
	return fmt.Sprintf("#%d:%s", it.Index+1, strings.Join(parts, ","))
}

func buildSweepLedgerEntries(rec SweepRecord) []tuning.LedgerEntry {
	metric := SweepDisplayMetric(rec)
	metricName := sweepLedgerSpeedMetricName(metric)
	usable := func(it SweepItem) bool { return it.Status == SweepItemDone && it.Metrics != nil }

	itemByIdx := make(map[int]SweepItem, len(rec.Items))
	for _, it := range rec.Items {
		itemByIdx[it.Index] = it
	}
	singleBase, hasSingleBase := 0, false
	if !rec.IsCombo() {
		singleBase, hasSingleBase = singleSweepBaselineIndex(rec.Items, usable)
	}

	entries := make([]tuning.LedgerEntry, 0, len(rec.Items))
	for _, it := range rec.Items {
		if it.Status != SweepItemDone {
			continue
		}
		entry := tuning.LedgerEntry{
			Definition:   tuning.LedgerDefinition,
			RecordedAt:   it.FinishedAt,
			Source:       "sweep",
			RunID:        rec.ID,
			Engine:       it.Request.Engine,
			Family:       sweepItemFamily(rec, it),
			Model:        it.Request.Model,
			Variant:      sweepLedgerVariant(it),
			ExtraArgs:    slices.Clone(it.Request.ExtraArgs),
			Lossy:        it.Lossy,
			LossyReasons: slices.Clone(it.LossyReasons),
			NoiseStatus:  it.NoiseStatus,
			NoiseReasons: slices.Clone(it.NoiseReasons),
			SpeedMetric:  metricName,
			PairedFlips:  it.PairedFlips,
		}
		if it.Request.ContextSize > 0 {
			entry.ContextSize = ptr(it.Request.ContextSize)
		}
		switch {
		case it.ParamMismatchCount > 0:
			entry.ParamStatus = "mismatch"
			entry.ParamMismatchCount = ptr(int64(it.ParamMismatchCount))
		case it.ParamUnverifiedCount > 0:
			entry.ParamStatus = "unverified"
			entry.ParamMismatchCount = ptr(int64(0))
		}
		candSpeed := SweepSpeedTPS(it.Metrics, metric)
		if candSpeed != nil && !math.IsNaN(*candSpeed) && !math.IsInf(*candSpeed, 0) {
			entry.SpeedTPS = ptr(*candSpeed)
		}
		if it.Metrics != nil {
			if it.Metrics.Passed != nil {
				entry.Passed = ptr(*it.Metrics.Passed)
			}
			if it.Metrics.Valid != nil {
				entry.Total = ptr(*it.Metrics.Valid)
			}
			if it.Metrics.PeakMemoryBytes != nil && !math.IsNaN(*it.Metrics.PeakMemoryBytes) && !math.IsInf(*it.Metrics.PeakMemoryBytes, 0) {
				entry.PeakMemoryBytes = ptr(int64(math.Round(*it.Metrics.PeakMemoryBytes)))
			}
		}

		baseIdx, hasBase := singleBase, hasSingleBase
		if rec.IsCombo() {
			baseIdx, hasBase = comboSweepBaselineIndex(rec.Items, it, usable)
		}
		if hasBase && it.Index != baseIdx {
			base := itemByIdx[baseIdx]
			var basePassed *int64
			if base.Metrics != nil && base.Metrics.Passed != nil {
				basePassed = ptr(*base.Metrics.Passed)
			}
			tv := tuning.EvaluateTrialVerdict(tuning.TrialVerdictInput{
				BaseSpeed:           SweepSpeedTPS(base.Metrics, metric),
				CandSpeed:           entry.SpeedTPS,
				BasePassed:          basePassed,
				CandPassed:          entry.Passed,
				QualityTieTolerance: SweepTieQuestions,
				NoiseBandPct:        tuning.DefaultNoiseBandPct,
				NoiseStatus:         tuning.CombineNoiseStatus(base.NoiseStatus, it.NoiseStatus),
				ParamMismatchCount:  base.ParamMismatchCount + it.ParamMismatchCount,
				Lossy:               it.Lossy,
				Flips:               it.PairedFlips,
			})
			entry.SpeedDeltaPct = tv.SpeedDeltaPct
			entry.Verdict = tv.Verdict
			entry.VerdictReasons = tv.Reasons
		} else {
			switch {
			case it.ParamMismatchCount > 0:
				entry.Verdict = tuning.VerdictBlocked
				entry.VerdictReasons = []string{"startup_parameter_mismatch"}
			case it.NoiseStatus == tuning.NoisePaused:
				entry.Verdict = tuning.VerdictBlocked
				entry.VerdictReasons = []string{"noise_paused"}
			}
		}
		entries = append(entries, entry)
	}
	return entries
}

func encodeTuningLedgerRows(entries []tuning.LedgerEntry) []store.TuningLedgerRow {
	rows := make([]store.TuningLedgerRow, 0, len(entries))
	for _, e := range entries {
		raw, err := json.Marshal(e)
		if err != nil {
			continue
		}
		rows = append(rows, store.TuningLedgerRow{
			Source:     e.Source,
			RunID:      e.RunID,
			Variant:    e.Variant,
			RecordedAt: e.RecordedAt,
			Engine:     e.Engine,
			Family:     e.Family,
			Model:      e.Model,
			Verdict:    e.Verdict,
			EntryJSON:  string(raw),
		})
	}
	return rows
}

func (s *Service) ensureTuningLedgerMigratedLocked(ctx context.Context, wdb *store.WorkspaceDB, sweepsDir string) {
	if wdb == nil || sweepsDir == "" {
		return
	}
	ledgerPath := filepath.Join(sweepsDir, sweepLedgerFileName)
	info, err := os.Lstat(ledgerPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	if done, ok, err := wdb.GetMeta(ctx, "migrated:tuning_ledger"); err == nil && ok && done == "1" {
		return
	}
	existing, rErr := tuning.ReadLedger(ledgerPath)
	if rErr != nil {
		return
	}
	if _, err := wdb.AppendTuningLedgerRows(ctx, encodeTuningLedgerRows(existing)); err == nil {
		_ = wdb.SetMeta(ctx, "migrated:tuning_ledger", "1")
	}
}

func (s *Service) appendSweepLedger(rec SweepRecord) {
	if s == nil || rec.ID == "" || rec.State != SweepStateCompleted {
		return
	}
	entries := buildSweepLedgerEntries(rec)
	if len(entries) == 0 {
		return
	}
	_, sweepsDir, apiErr := s.sweepsRootDir()
	if apiErr != nil {
		return
	}
	s.sweepIOMu.Lock()
	defer s.sweepIOMu.Unlock()

	wdb, _, err := s.workspaceDB(true)
	if err != nil || wdb == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.ensureTuningLedgerMigratedLocked(ctx, wdb, sweepsDir)
	if has, err := wdb.HasTuningLedgerRun(ctx, "sweep", rec.ID); err == nil && has {
		return
	}
	if _, err := wdb.AppendTuningLedgerRows(ctx, encodeTuningLedgerRows(entries)); err != nil {
		log.Printf("sweep %s: append tuning ledger failed: %v", rec.ID, err)
	}
}

// TuningLedgerEntries returns persisted tuning ledger entries from workspace.db
// (importing legacy sweeps/tuning-ledger.jsonl on first read if present).
func (s *Service) TuningLedgerEntries() ([]tuning.LedgerEntry, *ApiError) {
	_, sweepsDir, apiErr := s.sweepsRootDir()
	if apiErr != nil {
		return nil, apiErr
	}
	s.sweepIOMu.Lock()
	defer s.sweepIOMu.Unlock()

	wdb, _, err := s.workspaceDB(false)
	if err == nil && wdb != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.ensureTuningLedgerMigratedLocked(ctx, wdb, sweepsDir)
		rows, qErr := wdb.ListTuningLedgerRows(ctx, store.Budget{MaxRows: 100000})
		if qErr != nil {
			return nil, Err("io_error")
		}
		out := make([]tuning.LedgerEntry, 0, len(rows))
		for _, r := range rows {
			var e tuning.LedgerEntry
			if json.Unmarshal([]byte(r.EntryJSON), &e) == nil {
				out = append(out, e)
			}
		}
		return out, nil
	}
	ledgerPath := filepath.Join(sweepsDir, sweepLedgerFileName)
	if _, statErr := os.Stat(ledgerPath); statErr != nil {
		return []tuning.LedgerEntry{}, nil
	}
	entries, rErr := tuning.ReadLedger(ledgerPath)
	if rErr != nil {
		return nil, Err("io_error")
	}
	return entries, nil
}
