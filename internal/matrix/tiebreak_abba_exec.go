package matrix

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/tuning"
)

type matrixTiebreakBlockErr struct {
	block  string
	reason string
}

func (e *matrixTiebreakBlockErr) Error() string { return e.block + ": " + e.reason }

func sanitizeTiebreakSlug(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "group"
	}
	return out
}

func resolveMatrixWashoutClock(deps MatrixDeps, sess *matrixTiebreakSession) *tuning.WashoutClock {
	if deps.WashoutClock != nil {
		return deps.WashoutClock
	}
	if deps.RunTrial != nil && deps.ThermalSampler == nil && !sess.explicitWashout {
		cur := time.Now().UTC()
		if deps.Now != nil {
			cur = deps.Now().UTC()
		}
		return &tuning.WashoutClock{
			Now: func() time.Time { return cur },
			Sleep: func(ctx context.Context, d time.Duration) error {
				if ctx != nil && ctx.Err() != nil {
					return ctx.Err()
				}
				cur = cur.Add(d)
				return nil
			},
		}
	}
	if deps.Now != nil {
		return &tuning.WashoutClock{Now: deps.Now}
	}
	return nil
}

func executeMatrixTiebreakBlock(ctx context.Context, plan map[string]any, suite string, trial Trial, outDir, cohortSlug, blockName, speedMetric string, deps MatrixDeps) (tuning.ABBATiebreakBlockObservation, error) {
	if deps.Executor != nil {
		deps.Executor.ReleaseKeptService(true)
	}
	if err := admitMatrixTrial(ctx, trial, deps, false); err != nil {
		return tuning.ABBATiebreakBlockObservation{}, err
	}
	attemptDir, err := nextAttemptDir(filepath.Join(outDir, "tiebreak", cohortSlug, blockName))
	if err != nil {
		return tuning.ABBATiebreakBlockObservation{}, err
	}
	params := buildTrialParams(plan, trial, suite)
	if deps.Executor != nil {
		deps.Executor.PrepareNextFingerprint("")
	}
	outcome, err := deps.runTrial(ctx, attemptDir, params)
	if err != nil {
		return tuning.ABBATiebreakBlockObservation{}, err
	}
	if blockingReasons[outcome.Reason] {
		return tuning.ABBATiebreakBlockObservation{}, &MatrixBlockedError{Reason: outcome.Reason}
	}
	if outcome.State != "done" {
		return tuning.ABBATiebreakBlockObservation{}, &matrixTiebreakBlockErr{block: blockName, reason: cmp.Or(strings.TrimSpace(outcome.Reason), "tiebreak_block_failed")}
	}
	ev := resolveTrialTuningEvidence(trial, params, outcome)
	obs := tuning.ABBATiebreakBlockObservation{
		RunPath: outcome.RunPath, SpeedTPS: optionalFloat(outcome.Metrics[speedMetric]),
		Passed: optionalInt64Ptr(outcome.Metrics["passed"]), Total: optionalInt64Ptr(outcome.Metrics["total"]),
		PeakMemory: optionalFloat(outcome.Metrics["peak_rss_bytes"]),
		CaseSpeeds: readBlockCaseSpeeds(outcome.RunPath, speedMetric),
	}
	if ev != nil {
		if ev.NoiseStatus != nil {
			obs.NoiseStatus = *ev.NoiseStatus
		}
		obs.NoiseReasons = cloneStrings(ev.NoiseReasons)
		if ev.StartupParamsMismatchCount != nil {
			obs.ParamMismatch = int(*ev.StartupParamsMismatchCount)
		}
		obs.CaseQualities = cloneStringMap(ev.CaseQualities)
	}
	return obs, nil
}

func readBlockCaseSpeeds(runPath, speedMetric string) map[string]float64 {
	trimmed := strings.TrimSpace(runPath)
	if info, err := os.Stat(trimmed); trimmed == "" || err != nil || !info.IsDir() {
		return nil
	}
	td, err := analysis.ReadTrial(trimmed, analysis.ReadTrialOptions{AllowUnsealed: true})
	if err != nil || td == nil || len(td.Requests) == 0 {
		return nil
	}
	key := "L07"
	if speedMetric == "output_tokens_per_second" {
		key = "L04"
	}
	byCase := map[string][]float64{}
	for _, r := range td.Requests {
		if asString(r["execution_state"]) != "completed" {
			continue
		}
		cid := strings.TrimSpace(asString(r["case_id"]))
		if cid == "" {
			continue
		}
		tm := analysis.RequestTiming(r)
		if val, ok := asFloat64(asMap(tm[key])["value"]); ok && val > 0 {
			byCase[cid] = append(byCase[cid], val)
		}
	}
	if len(byCase) == 0 {
		return nil
	}
	out := make(map[string]float64, len(byCase))
	for cid, vals := range byCase {
		out[cid] = tuning.Percentile(vals, 0.50)
	}
	return out
}

func structToJSONMap(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func matrixTiebreakToSummaryMap(pair matrixClosePair, res tuning.ABBATiebreakResult) (map[string]any, error) {
	abbaMap, err := structToJSONMap(res.ABBA)
	if err != nil {
		return nil, err
	}
	blocks := make([]map[string]any, 0, len(res.Blocks))
	for _, blk := range res.Blocks {
		bm, err := structToJSONMap(blk)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, bm)
	}
	noiseMap := map[string]any{"status": cmp.Or(res.Noise.Status, tuning.NoiseClean)}
	if len(res.Noise.Reasons) > 0 {
		noiseMap["reasons"] = cloneStrings(res.Noise.Reasons)
	}
	var flipsVal any
	if res.PairedFlips != nil {
		fm := map[string]any{
			"compared_cases": res.PairedFlips.ComparedCases, "new_pass": res.PairedFlips.NewPass,
			"new_fail": res.PairedFlips.NewFail, "net_delta": res.PairedFlips.NetDelta,
		}
		if len(res.PairedFlips.NewFailCases) > 0 {
			fm["new_fail_cases"] = cloneStrings(res.PairedFlips.NewFailCases)
		}
		flipsVal = fm
	}
	var ctxVal any
	if pair.contextSize != nil {
		ctxVal = *pair.contextSize
	}
	var initDeltaVal any
	if res.InitialDeltaPct != nil && !math.IsNaN(*res.InitialDeltaPct) && !math.IsInf(*res.InitialDeltaPct, 0) {
		initDeltaVal = *res.InitialDeltaPct
	}
	reasons := cloneStrings(res.Reasons)
	if reasons == nil {
		reasons = []string{}
	}
	return map[string]any{
		"cohort_key": pair.cohortKey, "group": pair.group, "model": nullableNonEmpty(pair.model),
		"context_size": ctxVal, "status": res.Status, "reason": nil,
		"candidate_a_trial_id": pair.trialA.TrialID, "candidate_b_trial_id": pair.trialB.TrialID,
		"speed_metric": pair.speedMetric, "initial_delta_pct": initDeltaVal, "noise_band_pct": res.NoiseBandPct,
		"winner_side": nullableNonEmpty(res.WinnerSide), "winner_trial_id": nullableNonEmpty(res.WinnerID),
		"flipped": res.Flipped, "verdict": res.Verdict, "reasons": reasons,
		"noise": noiseMap, "paired_flips": flipsVal, "abba": abbaMap, "blocks": blocks,
		"started_at": nullableNonEmpty(res.StartedAt), "finished_at": nullableNonEmpty(res.FinishedAt),
	}, nil
}

func buildFailedMatrixTiebreakMap(pair matrixClosePair, bandPct float64, reason, ts string) map[string]any {
	var ctxVal any
	if pair.contextSize != nil {
		ctxVal = *pair.contextSize
	}
	var initDeltaVal any
	if pair.speedA > 0 {
		if d := (pair.speedB - pair.speedA) / pair.speedA * 100.0; isFiniteFloat(d) {
			initDeltaVal = d
		}
	}
	return map[string]any{
		"cohort_key": pair.cohortKey, "group": pair.group, "model": nullableNonEmpty(pair.model),
		"context_size": ctxVal, "status": tuning.TiebreakStatusFailed, "reason": nullableNonEmpty(reason),
		"candidate_a_trial_id": pair.trialA.TrialID, "candidate_b_trial_id": pair.trialB.TrialID,
		"speed_metric": pair.speedMetric, "initial_delta_pct": initDeltaVal, "noise_band_pct": bandPct,
		"winner_side": nil, "winner_trial_id": nil, "flipped": false,
		"verdict": tuning.VerdictLeaning, "reasons": []string{cmp.Or(reason, "tiebreak_block_failed")},
		"noise": map[string]any{"status": tuning.NoiseClean}, "paired_flips": nil,
		"abba": map[string]any{}, "blocks": []map[string]any{},
		"started_at": nullableNonEmpty(ts), "finished_at": nullableNonEmpty(ts),
	}
}
