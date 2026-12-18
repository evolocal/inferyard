package core

import (
	"cmp"
	"context"
	"encoding/json"
	"inferyard/internal/analysis"
	"inferyard/internal/store"
	"path/filepath"
	"strings"
	"time"
)

func runScanSigsMaxMTime(sigs runScanSigs) int64 {
	var maxMTime int64
	for _, s := range []fileStatSig{sigs.inputsSig, sigs.manifestSig, sigs.eventsSig} {
		if s.exists && s.regular && s.modTime > maxMTime {
			maxMTime = s.modTime
		}
	}
	return maxMTime
}

func optStrPtr(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

func runScoreFromStoreRow(row store.RunRecord) (RunScore, bool) {
	if trimmed := strings.TrimSpace(row.SummaryJSON); trimmed != "" && trimmed != "{}" {
		// Lightweight history-scan backfilled score?
		var light struct {
			HistoryScore *RunScore `json:"history_score"`
		}
		if json.Unmarshal([]byte(trimmed), &light) == nil && light.HistoryScore != nil {
			sc := *light.HistoryScore
			if sc.Rate != nil {
				r := *sc.Rate
				sc.Rate = &r
			}
			return sc, true
		}
		// Full reduced TrialData summary with quality.Q01?
		var full struct {
			Counts struct {
				Failed int64 `json:"failed"`
			} `json:"counts"`
			Quality struct {
				Q01 map[string]struct {
					Valid      int64 `json:"valid"`
					Passed     int64 `json:"passed"`
					Unscorable int64 `json:"unscorable"`
				} `json:"Q01"`
			} `json:"quality"`
		}
		if json.Unmarshal([]byte(trimmed), &full) == nil && len(full.Quality.Q01) > 0 {
			var sc RunScore
			for _, g := range full.Quality.Q01 {
				sc.Valid += g.Valid
				sc.Passed += g.Passed
				sc.Unscorable += g.Unscorable
			}
			if sc.Valid > 0 {
				if full.Counts.Failed > 0 {
					maxFailed := sc.Valid - sc.Passed - sc.Unscorable
					if full.Counts.Failed <= maxFailed {
						sc.Failed = full.Counts.Failed
					} else if maxFailed > 0 {
						sc.Failed = maxFailed
					}
				}
				if row.Completeness == "complete" && sc.Unscorable == 0 && sc.Missing == 0 {
					rate := float64(sc.Passed) / float64(sc.Valid)
					sc.Rate = &rate
				}
				return sc, true
			}
		}
	}
	if row.ValidCases > 0 {
		sc := RunScore{
			Valid:  row.ValidCases,
			Passed: row.PassedCases,
		}
		if row.PassRate != nil {
			r := *row.PassRate
			sc.Rate = &r
		} else if row.Completeness == "complete" {
			r := float64(sc.Passed) / float64(sc.Valid)
			sc.Rate = &r
		}
		return sc, true
	}
	return RunScore{}, false
}

func runScanFromStoreRow(row store.RunRecord, dir, batch string, sigs runScanSigs) cachedRunScan {
	if row.IsContextSpeed {
		return cachedRunScan{
			batchPath: batch, inputsSig: sigs.inputsSig, manifestSig: sigs.manifestSig, eventsSig: sigs.eventsSig,
			isContextSpeed: true, id: row.RunID, path: dir,
		}
	}
	planMeta := analysis.ParseCompactPlanMeta(row.PlanTrialsJSON)
	planTrials := make([]string, 0, len(planMeta.Trials))
	for _, t := range planMeta.Trials {
		if t.TrialID != "" {
			planTrials = append(planTrials, t.TrialID)
		}
	}
	v := RunSummary{
		RunId:        row.RunID,
		Path:         dir,
		Status:       "partial",
		Sealed:       row.Sealed,
		Completeness: optStrPtr(row.Completeness),
		StopReason:   optStrPtr(row.StopReason),
		StartedAt:    optStrPtr(row.StartedAt),
		FinishedAt:   optStrPtr(row.FinishedAt),
		Relation:     optStrPtr(row.Relation),
		ParentRunId:  optStrPtr(row.ParentRunID),
		ModelName:    optStrPtr(row.ModelName),
		ModelPath:    optStrPtr(row.ModelPath),
		Engine:       optStrPtr(row.EngineName),
		EngineFamily: optStrPtr(row.EngineFamily),
		Backend:      optStrPtr(row.Backend),
		ServedModel:  optStrPtr(row.ServedModel),
		Bundle:       optStrPtr(row.BundleID),
	}
	if batch != "" {
		v.BatchId = ptr(filepath.Base(batch))
	} else if row.BatchID != "" {
		v.BatchId = ptr(row.BatchID)
	}
	if sc, ok := runScoreFromStoreRow(row); ok {
		v.Score = &sc
	}
	return cachedRunScan{
		batchPath:         batch,
		inputsSig:         sigs.inputsSig,
		manifestSig:       sigs.manifestSig,
		eventsSig:         sigs.eventsSig,
		id:                row.RunID,
		path:              dir,
		sealed:            row.Sealed,
		trialID:           row.TrialID,
		relation:          row.Relation,
		parentRunID:       row.ParentRunID,
		planTrialIDs:      planTrials,
		baseSummary:       v,
		resumableByEvents: row.ResumableByEvents,
	}
}

func (s *Service) listDBRunsByPath(wdb *store.WorkspaceDB) map[string]store.RunRecord {
	out := map[string]store.RunRecord{}
	if wdb == nil {
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rows, err := wdb.ListRuns(ctx, store.RunListOptions{
		Budget: store.Budget{MaxRows: 10000, MaxBytes: 64 << 20},
	})
	if err != nil {
		return out
	}
	for _, row := range rows {
		if row.RunPath != "" {
			out[filepath.Clean(row.RunPath)] = row
		}
	}
	return out
}

func (s *Service) backfillScannedRunToDB(wdb *store.WorkspaceDB, entry cachedRunScan, sigs runScanSigs, cfgInfo cachedRunInputs) {
	if wdb == nil || entry.id == "" || entry.path == "" {
		return
	}
	mtime := runScanSigsMaxMTime(sigs)
	planMeta := analysis.CompactPlanMeta{
		Trials: make([]analysis.CompactPlanTrial, 0, len(entry.planTrialIDs)),
	}
	for _, tid := range entry.planTrialIDs {
		if tid != "" {
			planMeta.Trials = append(planMeta.Trials, analysis.CompactPlanTrial{TrialID: tid})
		}
	}
	planTrialsJSON := "[]"
	if raw, err := json.Marshal(planMeta); err == nil {
		planTrialsJSON = string(raw)
	}
	summaryJSON := "{}"
	var passedCases, validCases int64
	var passRate *float64
	if entry.baseSummary.Score != nil {
		passedCases = entry.baseSummary.Score.Passed
		validCases = entry.baseSummary.Score.Valid
		if entry.baseSummary.Score.Rate != nil {
			r := *entry.baseSummary.Score.Rate
			passRate = &r
		}
		if raw, err := json.Marshal(map[string]any{"history_score": entry.baseSummary.Score}); err == nil {
			summaryJSON = string(raw)
		}
	}
	batchID := ""
	if entry.batchPath != "" {
		batchID = filepath.Base(entry.batchPath)
	}
	v := entry.baseSummary
	rec := store.RunRecord{
		RunID:             entry.id,
		BatchID:           batchID,
		RunPath:           filepath.Clean(entry.path),
		BundleID:          str(v.Bundle),
		ModelName:         str(v.ModelName),
		ModelPath:         cmp.Or(str(v.ModelPath), cfgInfo.modelPath),
		ServedModel:       str(v.ServedModel),
		EngineName:        str(v.Engine),
		EngineFamily:      cmp.Or(str(v.EngineFamily), cfgInfo.engineFamily),
		Backend:           str(v.Backend),
		ContextSize:       cfgInfo.contextSize,
		ReasoningMode:     cfgInfo.reasoningMode,
		Relation:          entry.relation,
		ParentRunID:       entry.parentRunID,
		TrialID:           entry.trialID,
		Status:            v.Status,
		Completeness:      str(v.Completeness),
		StopReason:        str(v.StopReason),
		Sealed:            entry.sealed,
		ResumableByEvents: entry.resumableByEvents,
		IsContextSpeed:    entry.isContextSpeed,
		PassedCases:       passedCases,
		ValidCases:        validCases,
		PassRate:          passRate,
		StartedAt:         str(v.StartedAt),
		FinishedAt:        str(v.FinishedAt),
		PlanTrialsJSON:    planTrialsJSON,
		SummaryJSON:       summaryJSON,
		SourceMTimeNS:     mtime,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = wdb.UpsertRun(ctx, rec)
}

func (s *Service) lookupRunInputsFromWorkspaceDB(runDir string) (cachedRunInputs, bool) {
	wdb := s.workspaceDBForRead()
	if wdb == nil || strings.TrimSpace(runDir) == "" {
		return cachedRunInputs{}, false
	}
	canonDir := filepath.Clean(runDir)
	if resolved, err := canonical(runDir); err == nil {
		canonDir = resolved
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	row, found, err := wdb.GetRunByPath(ctx, canonDir)
	if err != nil || !found {
		return cachedRunInputs{}, false
	}
	if row.EngineFamily == "" && row.ContextSize == 0 && row.ModelPath == "" && row.ModelName == "" {
		return cachedRunInputs{}, false
	}
	return cachedRunInputs{
		engineFamily:  strings.TrimSpace(row.EngineFamily),
		reasoningMode: strings.TrimSpace(row.ReasoningMode),
		contextSize:   row.ContextSize,
		modelPath:     cmp.Or(strings.TrimSpace(row.ModelPath), strings.TrimSpace(row.ModelName)),
	}, true
}
