package analysis

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

type extractedTuningBlock struct {
	summary        TuningBlockSummary
	caseQualities  map[string]string
	observedParams map[string]any
	hasStartupObs  bool
}

func extractTuningBlock(
	slot config.TuningComparisonSlot,
	slotCfg map[string]any,
	blockDir string,
	td *TrialData,
) (*extractedTuningBlock, error) {
	if td == nil {
		return nil, &ContractError{
			Field:  fmt.Sprintf("tuning_compare.blocks[%d]", slot.Block-1),
			Reason: "nil trial data",
		}
	}
	obsCfgSHA := asString(td.Selection["config_sha256"])
	if obsCfgSHA == "" && td.Config != nil {
		if raw, err := canonicaljson.MarshalCompact(td.Config); err == nil {
			obsCfgSHA = evidence.SHA256Bytes(raw)
		}
	}
	matchKind, err := verifyTuningBlockConfig(slot, slotCfg, td, obsCfgSHA)
	if err != nil {
		return nil, err
	}

	decodeTPS := extractTrialDecodeTPS(td.Requests)
	outputTPS := extractTrialOutputTPS(td.Summary, td.Requests)
	passed, total, caseQualities := extractTrialQuality(td.Summary, td.Requests)
	peakRSS, peakGPU := extractTrialPeakMemory(td.Samples)

	noiseSig := tuning.NoiseSignalsFromMeasurementContext(asMap(td.Summary["measurement_context"]))
	noiseAssess := tuning.AssessNoise(noiseSig)

	paramStatus, vCnt, oCnt, mCnt, uCnt, mismatches, obsParams, hasStartup := extractTrialStartupParams(td)

	return &extractedTuningBlock{
		summary: TuningBlockSummary{
			Block:                 slot.Block,
			Side:                  slot.Side,
			WorkloadID:            slot.WorkloadID,
			RunID:                 asString(td.Run["run_id"]),
			Path:                  blockDir,
			ConfigSHA256:          obsCfgSHA,
			ConfigMatch:           matchKind,
			DecodeTokensPerSecond: decodeTPS,
			OutputTokensPerSecond: outputTPS,
			Passed:                passed,
			Total:                 total,
			PeakRSSBytes:          peakRSS,
			PeakGPUMemoryBytes:    peakGPU,
			NoiseStatus:           noiseAssess.Status,
			NoiseReasons:          noiseAssess.Reasons,
			ParamStatus:           paramStatus,
			ParamVerifiedCount:    vCnt,
			ParamObservedCount:    oCnt,
			ParamMismatchCount:    mCnt,
			ParamUnverifiedCount:  uCnt,
			ParamMismatches:       mismatches,
		},
		caseQualities:  caseQualities,
		observedParams: obsParams,
		hasStartupObs:  hasStartup,
	}, nil
}

func verifyTuningBlockConfig(
	slot config.TuningComparisonSlot,
	slotCfg map[string]any,
	td *TrialData,
	obsCfgSHA string,
) (string, error) {
	obsBundleSHA := asString(td.Selection["bundle_sha256"])
	if slot.BundleSHA256 != "" && obsBundleSHA != "" && obsBundleSHA != slot.BundleSHA256 {
		return "", &ContractError{
			Field:  fmt.Sprintf("tuning_compare.blocks[%d].bundle_sha256", slot.Block-1),
			Reason: fmt.Sprintf("tuning_block_bundle_mismatch: block %d (%s) bundle hash differs from frozen slot", slot.Block, slot.Side),
		}
	}
	if slot.ConfigSHA256 != "" && obsCfgSHA == slot.ConfigSHA256 {
		return "exact_sha256", nil
	}
	if slotCfg != nil && td.Config != nil && deepEqualJSON(ImmutableConfig(td.Config), ImmutableConfig(slotCfg)) {
		return "immutable_config", nil
	}
	return "", &ContractError{
		Field:  fmt.Sprintf("tuning_compare.blocks[%d].config_sha256", slot.Block-1),
		Reason: fmt.Sprintf("tuning_block_config_mismatch: block %d expects side %s (%s), got %s", slot.Block, slot.Side, slot.ConfigSHA256, obsCfgSHA),
	}
}

func extractTrialDecodeTPS(requests []map[string]any) *float64 {
	vals := make([]float64, 0, len(requests))
	for _, row := range requests {
		if asString(row["execution_state"]) != "completed" {
			continue
		}
		l07 := asMap(RequestTiming(row)["L07"])
		if v, ok := strictFiniteFloat(l07["value"]); ok && v > 0 {
			vals = append(vals, v)
		}
	}
	if len(vals) == 0 {
		return nil
	}
	if p50, ok := strictFiniteFloat(Distribution(vals)["p50"]); ok && p50 > 0 {
		return &p50
	}
	return nil
}

func extractTrialOutputTPS(summary map[string]any, requests []map[string]any) *float64 {
	for _, obs := range asMapSlice(summary["metric_observations"]) {
		if asString(obs["metric_id"]) == "N04" && asString(obs["statistic"]) == "output_tokens_per_second" {
			if v, ok := strictFiniteFloat(obs["value"]); ok && v > 0 {
				return &v
			}
		}
	}
	vals := make([]float64, 0, len(requests))
	for _, row := range requests {
		if asString(row["execution_state"]) != "completed" {
			continue
		}
		l04 := asMap(RequestTiming(row)["L04"])
		if v, ok := strictFiniteFloat(l04["value"]); ok && v > 0 {
			vals = append(vals, v)
		}
	}
	if len(vals) == 0 {
		return nil
	}
	if p50, ok := strictFiniteFloat(Distribution(vals)["p50"]); ok && p50 > 0 {
		return &p50
	}
	return nil
}

func extractTrialQuality(summary map[string]any, requests []map[string]any) (*int64, *int64, map[string]string) {
	caseQualities := make(map[string]string, len(requests))
	for _, row := range requests {
		cid := strings.TrimSpace(asString(row["case_id"]))
		if cid == "" {
			continue
		}
		qs := strings.TrimSpace(asString(row["quality_state"]))
		if qs == "" {
			qs = strings.TrimSpace(asString(asMap(row["score"])["quality_state"]))
		}
		if qs == "" || qs == "not_applicable" {
			continue
		}
		caseQualities[cid] = qs
	}

	var passedSum, totalSum int64
	if q01 := asMap(asMap(summary["quality"])["Q01"]); len(q01) > 0 {
		for _, rawCat := range q01 {
			rate := asMap(asMap(rawCat)["rate"])
			if n, ok := strictInt(rate["numerator"]); ok {
				passedSum += n
			}
			if d, ok := strictInt(rate["denominator"]); ok {
				totalSum += d
			}
		}
	}
	if totalSum > 0 {
		p, t := passedSum, totalSum
		return &p, &t, caseQualities
	}
	if len(caseQualities) > 0 {
		var p, t int64
		for _, qs := range caseQualities {
			t++
			if strings.EqualFold(qs, "pass") {
				p++
			}
		}
		return &p, &t, caseQualities
	}
	return nil, nil, caseQualities
}

func extractTrialPeakMemory(samples []map[string]any) (*int64, *int64) {
	var maxRSS, maxGPU int64
	hasRSS, hasGPU := false, false
	for _, sample := range samples {
		if asString(sample["phase"]) == "residual" {
			continue
		}
		if strings.HasSuffix(asString(sample["source"]), ":cycle_confirmed_idle") {
			continue
		}
		if sample["value"] == nil {
			continue
		}
		v, ok := strictFiniteFloat(sample["value"])
		if !ok || v < 0 {
			continue
		}
		rounded := int64(math.Round(v))
		switch asString(sample["metric_name"]) {
		case "service_rss":
			if !hasRSS || rounded > maxRSS {
				maxRSS = rounded
				hasRSS = true
			}
		case "service_gpu_memory":
			if !hasGPU || rounded > maxGPU {
				maxGPU = rounded
				hasGPU = true
			}
		}
	}
	var rssPtr, gpuPtr *int64
	if hasRSS {
		rssPtr = &maxRSS
	}
	if hasGPU {
		gpuPtr = &maxGPU
	}
	return rssPtr, gpuPtr
}

func extractTrialStartupParams(td *TrialData) (string, int64, int64, int64, int64, []string, map[string]any, bool) {
	if td == nil || td.Evidence == nil {
		return "not_observed", 0, 0, 0, 0, nil, nil, false
	}
	obs, err := optionalObservation(td.Evidence, "startup_parameters", "pre_idle")
	if err != nil || len(obs) == 0 {
		return "not_observed", 0, 0, 0, 0, nil, nil, false
	}
	sum := asMap(obs["summary"])
	vCnt, _ := strictInt(sum["verified_count"])
	oCnt, _ := strictInt(sum["observed_count"])
	mCnt, _ := strictInt(sum["mismatch_count"])
	uCnt, _ := strictInt(sum["unverified_count"])
	mismatches := stringSlice(sum["mismatches"])
	sort.Strings(mismatches)
	status := classifyStartupParamStatus(vCnt, oCnt, mCnt, uCnt)
	return status, vCnt, oCnt, mCnt, uCnt, mismatches, asMap(obs["parameters"]), true
}

func classifyStartupParamStatus(verified, observed, mismatch, unverified int64) string {
	switch {
	case mismatch > 0:
		return "mismatch"
	case verified > 0 && unverified == 0:
		return "verified"
	case unverified > 0:
		return "unverified"
	case observed > 0:
		return "observed"
	default:
		return "not_observed"
	}
}

func aggregateBlockNoise(blocks []TuningBlockSummary) tuning.NoiseAssessment {
	pausedReasons := map[string]struct{}{}
	noisyReasons := map[string]struct{}{}
	hasPaused, hasNoisy := false, false
	for _, b := range blocks {
		switch b.NoiseStatus {
		case tuning.NoisePaused:
			hasPaused = true
			for _, r := range b.NoiseReasons {
				if r != "" {
					pausedReasons[r] = struct{}{}
				}
			}
		case tuning.NoiseNoisy:
			hasNoisy = true
			for _, r := range b.NoiseReasons {
				if r != "" {
					noisyReasons[r] = struct{}{}
				}
			}
		}
	}
	if hasPaused {
		return tuning.NoiseAssessment{Status: tuning.NoisePaused, Reasons: sortedKeys(pausedReasons)}
	}
	if hasNoisy {
		return tuning.NoiseAssessment{Status: tuning.NoiseNoisy, Reasons: sortedKeys(noisyReasons)}
	}
	return tuning.NoiseAssessment{Status: tuning.NoiseClean}
}

func aggregateBlockStartupParams(blocks []*extractedTuningBlock) (TuningStartupSummary, map[string]any) {
	var sum TuningStartupSummary
	mismatchSet := map[string]struct{}{}
	candObs := map[string]any{}
	for _, b := range blocks {
		if b.hasStartupObs {
			sum.TrialsVerified++
		}
		sum.VerifiedCount += b.summary.ParamVerifiedCount
		sum.ObservedCount += b.summary.ParamObservedCount
		sum.MismatchCount += b.summary.ParamMismatchCount
		sum.UnverifiedCount += b.summary.ParamUnverifiedCount
		for _, m := range b.summary.ParamMismatches {
			mismatchSet[m] = struct{}{}
		}
		if b.summary.Side == "b" && len(b.observedParams) > 0 {
			for k, v := range b.observedParams {
				if _, exists := candObs[k]; !exists {
					candObs[k] = v
				}
			}
		}
	}
	sum.Mismatches = sortedKeys(mismatchSet)
	sum.Status = classifyStartupParamStatus(sum.VerifiedCount, sum.ObservedCount, sum.MismatchCount, sum.UnverifiedCount)
	return sum, candObs
}
