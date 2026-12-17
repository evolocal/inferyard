package analysis

import "inferyard/internal/tuning"

func buildTuningLimitations(
	verdict string,
	startup TuningStartupSummary,
	noise tuning.NoiseAssessment,
	abba tuning.ABBAResult,
	lossy tuning.LossyClassification,
) []string {
	limSet := map[string]struct{}{
		"same_engine_interleaved_tuning_comparison": {},
	}
	if startup.MismatchCount > 0 {
		limSet["startup_parameter_mismatch"] = struct{}{}
	}
	if noise.Status == tuning.NoisePaused {
		limSet["noise_paused"] = struct{}{}
	} else if noise.Status == tuning.NoiseNoisy {
		limSet["noisy_environment"] = struct{}{}
	}
	if abba.DriftP10 != nil && !abba.Stable {
		limSet["baseline_drift"] = struct{}{}
	}
	if lossy.Lossy {
		limSet["lossy_track"] = struct{}{}
	}
	if verdict == tuning.VerdictBlocked {
		limSet["comparison_verdict_blocked"] = struct{}{}
	}
	return sortedKeys(limSet)
}

func buildSideSummary(
	role, cfgSHA string,
	cfg map[string]any,
	side string,
	blocks []TuningBlockSummary,
) TuningSideSummary {
	var ctxPtr *int64
	if n, ok := strictInt(asMap(cfg["conditions"])["context_size"]); ok {
		ctxPtr = &n
	}
	args := stringSlice(asMap(cfg["engine"])["startup_args"])
	var passedVals []float64
	var totalPtr, maxRSS, maxGPU *int64
	count := 0
	for _, b := range blocks {
		if b.Side != side {
			continue
		}
		count++
		if b.Passed != nil {
			passedVals = append(passedVals, float64(*b.Passed))
		}
		if b.Total != nil && totalPtr == nil {
			t := *b.Total
			totalPtr = &t
		}
		if b.PeakRSSBytes != nil && (maxRSS == nil || *b.PeakRSSBytes > *maxRSS) {
			v := *b.PeakRSSBytes
			maxRSS = &v
		}
		if b.PeakGPUMemoryBytes != nil && (maxGPU == nil || *b.PeakGPUMemoryBytes > *maxGPU) {
			v := *b.PeakGPUMemoryBytes
			maxGPU = &v
		}
	}
	var passedMed *float64
	if len(passedVals) > 0 {
		v := tuning.Percentile(passedVals, 0.50)
		passedMed = &v
	}
	return TuningSideSummary{
		Role:               role,
		ConfigSHA256:       cfgSHA,
		ContextSize:        ctxPtr,
		StartupArgs:        args,
		BlockCount:         count,
		PassedMedian:       passedMed,
		Total:              totalPtr,
		PeakRSSBytes:       maxRSS,
		PeakGPUMemoryBytes: maxGPU,
	}
}

// ToMap converts TuningComparisonResult into a canonicaljson-compatible map[string]any.
func (r *TuningComparisonResult) ToMap() map[string]any {
	if r == nil {
		return nil
	}
	blockRows := make([]any, len(r.Blocks))
	for i, b := range r.Blocks {
		blockRows[i] = map[string]any{
			"block":                    int64(b.Block),
			"side":                     b.Side,
			"workload_id":              b.WorkloadID,
			"run_id":                   b.RunID,
			"path":                     b.Path,
			"config_sha256":            b.ConfigSHA256,
			"config_match":             b.ConfigMatch,
			"decode_tokens_per_second": floatPtrOrNil(b.DecodeTokensPerSecond),
			"output_tokens_per_second": floatPtrOrNil(b.OutputTokensPerSecond),
			"speed_tps":                floatPtrOrNil(b.SpeedTPS),
			"passed":                   int64PtrOrNil(b.Passed),
			"total":                    int64PtrOrNil(b.Total),
			"peak_rss_bytes":           int64PtrOrNil(b.PeakRSSBytes),
			"peak_gpu_memory_bytes":    int64PtrOrNil(b.PeakGPUMemoryBytes),
			"noise_status":             b.NoiseStatus,
			"noise_reasons":            stringsToAnySlice(b.NoiseReasons),
			"param_status":             b.ParamStatus,
			"param_verified_count":     b.ParamVerifiedCount,
			"param_observed_count":     b.ParamObservedCount,
			"param_mismatch_count":     b.ParamMismatchCount,
			"param_unverified_count":   b.ParamUnverifiedCount,
			"param_mismatches":         stringsToAnySlice(b.ParamMismatches),
		}
	}
	deltas := make([]any, len(r.PairedDeltas))
	for i, d := range r.PairedDeltas {
		deltas[i] = d
	}
	var flipsAny any
	if r.Quality.PairedFlips != nil {
		flipsAny = map[string]any{
			"compared_cases": int64(r.Quality.PairedFlips.ComparedCases),
			"new_pass":       int64(r.Quality.PairedFlips.NewPass),
			"new_fail":       int64(r.Quality.PairedFlips.NewFail),
			"net_delta":      int64(r.Quality.PairedFlips.NetDelta),
			"new_fail_cases": stringsToAnySlice(r.Quality.PairedFlips.NewFailCases),
		}
	}
	return map[string]any{
		"schema_version": int64(r.SchemaVersion),
		"definition":     r.Definition,
		"plan": map[string]any{
			"path":          r.PlanPath,
			"sha256":        r.PlanSHA256,
			"experiment_id": r.ExperimentID,
			"schedule":      r.Schedule,
		},
		"engine_family": r.EngineFamily,
		"model":         nonNilMap(r.Model),
		"bundle":        nonNilMap(r.Bundle),
		"schedule":      r.Schedule,
		"speed_metric":  r.SpeedMetric,
		"sides": map[string]any{
			"a": sideSummaryToMap(r.SideA),
			"b": sideSummaryToMap(r.SideB),
		},
		"blocks":        blockRows,
		"paired_deltas": deltas,
		"abba": map[string]any{
			"stable":           r.ABBA.Stable,
			"drift_p10":        floatPtrOrNil(r.ABBA.DriftP10),
			"base_median":      floatPtrOrNil(r.ABBA.BaseMedian),
			"cand_median":      floatPtrOrNil(r.ABBA.CandMedian),
			"base_p10":         floatPtrOrNil(r.ABBA.BaseP10),
			"base_p90":         floatPtrOrNil(r.ABBA.BaseP90),
			"cand_p10":         floatPtrOrNil(r.ABBA.CandP10),
			"cand_p90":         floatPtrOrNil(r.ABBA.CandP90),
			"delta_pct":        floatPtrOrNil(r.ABBA.DeltaPct),
			"robust_win":       r.ABBA.RobustWin,
			"paired_sign_rate": floatPtrOrNil(r.ABBA.PairedSignRate),
			"verdict":          r.ABBA.Verdict,
			"reasons":          stringsToAnySlice(r.ABBA.Reasons),
		},
		"quality": map[string]any{
			"base_passed":  floatPtrOrNil(r.Quality.BasePassed),
			"cand_passed":  floatPtrOrNil(r.Quality.CandPassed),
			"total":        int64PtrOrNil(r.Quality.Total),
			"delta_passed": floatPtrOrNil(r.Quality.DeltaPassed),
			"tolerance":    r.Quality.Tolerance,
			"regression":   r.Quality.Regression,
			"paired_flips": flipsAny,
		},
		"lossy": map[string]any{
			"lossy":   r.Lossy.Lossy,
			"reasons": stringsToAnySlice(r.Lossy.Reasons),
		},
		"noise": map[string]any{
			"status":  r.Noise.Status,
			"reasons": stringsToAnySlice(r.Noise.Reasons),
		},
		"startup_parameters": map[string]any{
			"status":           r.StartupParameters.Status,
			"trials_verified":  int64(r.StartupParameters.TrialsVerified),
			"verified_count":   r.StartupParameters.VerifiedCount,
			"observed_count":   r.StartupParameters.ObservedCount,
			"mismatch_count":   r.StartupParameters.MismatchCount,
			"unverified_count": r.StartupParameters.UnverifiedCount,
			"mismatches":       stringsToAnySlice(r.StartupParameters.Mismatches),
		},
		"verdict":     r.Verdict,
		"reasons":     stringsToAnySlice(r.Reasons),
		"limitations": stringsToAnySlice(r.Limitations),
	}
}

func sideSummaryToMap(s TuningSideSummary) map[string]any {
	return map[string]any{
		"role":                  s.Role,
		"config_sha256":         s.ConfigSHA256,
		"context_size":          int64PtrOrNil(s.ContextSize),
		"startup_args":          stringsToAnySlice(s.StartupArgs),
		"block_count":           int64(s.BlockCount),
		"passed_median":         floatPtrOrNil(s.PassedMedian),
		"total":                 int64PtrOrNil(s.Total),
		"peak_rss_bytes":        int64PtrOrNil(s.PeakRSSBytes),
		"peak_gpu_memory_bytes": int64PtrOrNil(s.PeakGPUMemoryBytes),
	}
}

func floatPtrOrNil(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func int64PtrOrNil(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func stringsToAnySlice(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}
