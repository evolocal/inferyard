package agentbench

import (
	"math"
	"sort"

	"inferyard/internal/proxy"
)

type decodeCurveBucketDef struct {
	Name string
	Min  int64
	Max  int64 // exclusive; 0 means unbounded
}

var decodeCurveBuckets = []decodeCurveBucketDef{
	{Name: "<96k", Min: 0, Max: 98304},
	{Name: "96k", Min: 98304, Max: 131072},
	{Name: "128k", Min: 131072, Max: 163840},
	{Name: "160k", Min: 163840, Max: 196608},
	{Name: "192k+", Min: 196608, Max: 229376},
	{Name: "224k+", Min: 229376, Max: 0},
}

func computeMetricsAndSummary(
	runMeta runMetadataDoc,
	turns []proxy.TurnRecord,
	verif VerificationResult,
) (CommunityAgentMetrics, TurnsSummary, proxy.ProtocolMode, []proxy.ProtocolMode) {
	var primaryTurns []proxy.TurnRecord
	var auxCount, compactCount, httpErrors int
	var sumPrompt, sumCached, sumComp, sumReason int64
	var hasPrompt, hasCached, hasComp, hasReason bool
	var modelTimeMS float64
	var hasModelTime bool

	modeCounts := make(map[proxy.ProtocolMode]int)
	var observedModes []proxy.ProtocolMode
	modeSeen := make(map[proxy.ProtocolMode]struct{})

	for _, t := range turns {
		if isValidProtocolMode(t.ProtocolMode) {
			if _, seen := modeSeen[t.ProtocolMode]; !seen {
				modeSeen[t.ProtocolMode] = struct{}{}
				observedModes = append(observedModes, t.ProtocolMode)
			}
		}
		if t.HTTPStatus >= 400 || t.ErrorCategory != nil {
			httpErrors++
		}
		if t.TotalMS != nil && isFiniteNonNeg(*t.TotalMS) {
			modelTimeMS += *t.TotalMS
			hasModelTime = true
		}
		if t.PromptTokens != nil && *t.PromptTokens >= 0 {
			sumPrompt += *t.PromptTokens
			hasPrompt = true
		}
		if t.CachedTokens != nil && *t.CachedTokens >= 0 {
			sumCached += *t.CachedTokens
			hasCached = true
		}
		if t.CompletionTokens != nil && *t.CompletionTokens >= 0 {
			sumComp += *t.CompletionTokens
			hasComp = true
		}
		if t.ReasoningTokens != nil && *t.ReasoningTokens >= 0 {
			sumReason += *t.ReasoningTokens
			hasReason = true
		}

		switch t.Role {
		case proxy.TurnRoleAuxiliary:
			auxCount++
		case proxy.TurnRoleCompaction:
			compactCount++
		default:
			primaryTurns = append(primaryTurns, t)
			if isValidProtocolMode(t.ProtocolMode) {
				modeCounts[t.ProtocolMode]++
			}
		}
	}

	dominantMode := pickDominantProtocolMode(modeCounts, observedModes, runMeta.Agent.ProtocolMode)
	if len(observedModes) == 0 {
		observedModes = []proxy.ProtocolMode{dominantMode}
	}

	ctxMin, ctxMed, ctxMax := computeContextDepth(primaryTurns)
	sweetSpotReached := ctxMax != nil && *ctxMax >= runMeta.Scenario.SweetSpotMinPeakTokens
	coldPrefillTPS, coldTTFTS, prefillSource := computeColdPrefill(primaryTurns)

	var warmTTFTs, incPrefills, prefixRatios, firstAnswerTTFTs, decodeVals []float64
	var warmCachedSum, warmPromptSum int64
	var hasWarmCache bool
	var totalToolCalls, validToolCalls, protocolErrors int
	var hasContextOverflow, hasEngineErr bool

	for idx, t := range primaryTurns {
		if t.FirstAnswerMS != nil && isFiniteInRange(*t.FirstAnswerMS, 0, maxLatencyMS) {
			firstAnswerTTFTs = append(firstAnswerTTFTs, *t.FirstAnswerMS)
		}
		if t.HTTPStatus == 200 {
			if dps, ok := turnDecodeTPS(t); ok {
				decodeVals = append(decodeVals, dps)
			}
		}
		if idx >= 1 {
			if t.HTTPStatus == 200 && t.TTFTMS != nil && isFiniteInRange(*t.TTFTMS, 0, maxLatencyMS) {
				warmTTFTs = append(warmTTFTs, *t.TTFTMS)
			}
			if t.HTTPStatus == 200 {
				if ips, ok := turnIncrementalPrefillTPS(t); ok {
					incPrefills = append(incPrefills, ips)
				}
			}
			if t.PromptTokens != nil && *t.PromptTokens > 0 && t.CachedTokens != nil && *t.CachedTokens >= 0 {
				warmCachedSum += *t.CachedTokens
				warmPromptSum += *t.PromptTokens
				hasWarmCache = true
			}
			if t.CommonPrefixRatio != nil && !math.IsNaN(*t.CommonPrefixRatio) && !math.IsInf(*t.CommonPrefixRatio, 0) {
				prefixRatios = append(prefixRatios, clamp(*t.CommonPrefixRatio, 0, 1))
			}
		}

		totalToolCalls += t.ToolCallsCount
		validToolCalls += t.ToolCallsValidJSON
		if t.ToolCallsCount > t.ToolCallsValidJSON {
			protocolErrors += t.ToolCallsCount - t.ToolCallsValidJSON
		}
		if isProtocolErrorTurn(t) {
			protocolErrors++
		}
		if isContextOverflowTurn(t) {
			hasContextOverflow = true
		}
		if isEngineErrorTurn(t) {
			hasEngineErr = true
		}
	}

	var warmP50, warmP95 *float64
	if len(warmTTFTs) > 0 {
		p50 := percentileFloat64(warmTTFTs, 0.50)
		p95 := max(percentileFloat64(warmTTFTs, 0.95), p50)
		warmP50 = boundedFloatPtr(p50, 0, maxLatencyMS, false)
		warmP95 = boundedFloatPtr(p95, 0, maxLatencyMS, false)
	}

	var incPrefillMed *float64
	if len(incPrefills) > 0 {
		incPrefillMed = boundedFloatPtr(percentileFloat64(incPrefills, 0.50), 0, maxPrefillTPS, true)
	}

	var cacheHitRate *float64
	if hasWarmCache && warmPromptSum > 0 {
		cacheHitRate = float64Ptr(clamp(float64(warmCachedSum)/float64(warmPromptSum), 0, 1))
	}

	var prefixStability *float64
	if len(prefixRatios) > 0 {
		prefixStability = float64Ptr(clamp(meanFloat64(prefixRatios), 0, 1))
	}

	var decodeMed, decodeP95, decodeMin, decodeMax *float64
	if len(decodeVals) > 0 {
		sorted := append([]float64(nil), decodeVals...)
		sort.Float64s(sorted)
		decodeMed = boundedFloatPtr(percentileFloat64(sorted, 0.50), 0, maxDecodeTPS, true)
		decodeP95 = boundedFloatPtr(percentileFloat64(sorted, 0.95), 0, maxDecodeTPS, true)
		decodeMin = boundedFloatPtr(sorted[0], 0, maxDecodeTPS, true)
		decodeMax = boundedFloatPtr(sorted[len(sorted)-1], 0, maxDecodeTPS, true)
	}

	var validToolRate *float64
	if totalToolCalls > 0 {
		validToolRate = float64Ptr(clamp(float64(validToolCalls)/float64(totalToolCalls), 0, 1))
	}

	var wallTimeS, modelTimeS, agentOverheadS *float64
	if isFiniteInRange(runMeta.WallTimeS, 0, maxWallTimeS) {
		wallTimeS = float64Ptr(runMeta.WallTimeS)
	}
	if mergedS, ok := computeUnionModelTimeS(turns); ok {
		if wallTimeS != nil && mergedS > *wallTimeS {
			mergedS = *wallTimeS
		}
		modelTimeS = boundedFloatPtr(mergedS, 0, maxWallTimeS, false)
	} else if hasModelTime {
		ms := modelTimeMS / 1000.0
		if wallTimeS != nil && ms > *wallTimeS {
			ms = *wallTimeS
		}
		modelTimeS = boundedFloatPtr(ms, 0, maxWallTimeS, false)
	}
	if wallTimeS != nil && modelTimeS != nil {
		agentOverheadS = boundedFloatPtr(max(*wallTimeS-*modelTimeS, 0), 0, maxWallTimeS, false)
	}

	decodeCurve := buildDecodeCurve(primaryTurns)
	status := classifyCompletionStatus(runMeta.Execution, verif, hasContextOverflow, hasEngineErr, protocolErrors, validToolRate, totalToolCalls)

	metrics := CommunityAgentMetrics{
		AgentID:                   runMeta.Agent.ID,
		AgentVersion:              normalizeVersion(runMeta.Agent.Version),
		ProtocolMode:              dominantMode,
		ScenarioID:                runMeta.Scenario.ID,
		ContextTier:               runMeta.Scenario.ContextTier,
		ActualContextMinTokens:    ctxMin,
		ActualContextMedianTokens: ctxMed,
		ActualContextMaxTokens:    ctxMax,
		SweetSpotReached:          sweetSpotReached,
		ColdPrefillTPS:            coldPrefillTPS,
		ColdTTFTS:                 coldTTFTS,
		PrefillSource:             prefillSource,
		WarmTTFTP50MS:             warmP50,
		WarmTTFTP95MS:             warmP95,
		IncrementalPrefillTPS:     incPrefillMed,
		CacheHitRate:              cacheHitRate,
		AgentPrefixStability:      prefixStability,
		DecodeTPSMedian:           decodeMed,
		DecodeCurve:               decodeCurve,
		PrimaryTurns:              len(primaryTurns),
		TotalToolCalls:            totalToolCalls,
		ValidToolCallRate:         validToolRate,
		ProtocolErrors:            protocolErrors,
		CompactionCount:           compactCount,
		CompletionStatus:          status,
		WallTimeS:                 wallTimeS,
		ModelTimeS:                modelTimeS,
		AgentOverheadS:            agentOverheadS,
	}

	var firstAnswerP50 *float64
	if len(firstAnswerTTFTs) > 0 {
		firstAnswerP50 = boundedFloatPtr(percentileFloat64(firstAnswerTTFTs, 0.50), 0, maxLatencyMS, false)
	}

	summary := TurnsSummary{
		TotalRequests:        len(turns),
		PrimaryTurns:         len(primaryTurns),
		AuxiliaryTurns:       auxCount,
		CompactionTurns:      compactCount,
		HTTPErrors:           httpErrors,
		DecodeTPSP50:         decodeMed,
		DecodeTPSP95:         decodeP95,
		DecodeTPSMin:         decodeMin,
		DecodeTPSMax:         decodeMax,
		FirstAnswerTTFTP50MS: firstAnswerP50,
	}
	if hasPrompt {
		summary.TotalPromptTokens = int64Ptr(sumPrompt)
	}
	if hasCached {
		summary.TotalCachedTokens = int64Ptr(sumCached)
	}
	if hasComp {
		summary.TotalCompletionTokens = int64Ptr(sumComp)
	}
	if hasReason {
		summary.TotalReasoningTokens = int64Ptr(sumReason)
	}
	return metrics, summary, dominantMode, observedModes
}

func computeContextDepth(primaryTurns []proxy.TurnRecord) (minTok, medTok, maxTok *int64) {
	var promptVals []int64
	for _, t := range primaryTurns {
		if t.PromptTokens != nil && *t.PromptTokens >= 0 {
			promptVals = append(promptVals, *t.PromptTokens)
		}
	}
	if len(promptVals) == 0 {
		return nil, nil, nil
	}
	sort.Slice(promptVals, func(i, j int) bool { return promptVals[i] < promptVals[j] })
	return int64Ptr(promptVals[0]), int64Ptr(medianInt64(promptVals)), int64Ptr(promptVals[len(promptVals)-1])
}

func computeColdPrefill(primaryTurns []proxy.TurnRecord) (tps *float64, ttftS *float64, source *string) {
	if len(primaryTurns) == 0 {
		return nil, nil, nil
	}
	t1 := primaryTurns[0]
	if t1.HTTPStatus != 200 {
		return nil, nil, nil
	}
	if t1.TTFTMS != nil && isFiniteNonNeg(*t1.TTFTMS) {
		ttftS = boundedFloatPtr(*t1.TTFTMS/1000.0, 0, maxWallTimeS, false)
	} else if t1.EngineTimings != nil && t1.EngineTimings.PromptMS != nil && isFiniteNonNeg(*t1.EngineTimings.PromptMS) {
		ttftS = boundedFloatPtr(*t1.EngineTimings.PromptMS/1000.0, 0, maxWallTimeS, false)
	}

	if t1.EngineTimings != nil {
		et := t1.EngineTimings
		if et.PromptPerSecond != nil && isFinitePositive(*et.PromptPerSecond) {
			if p := boundedFloatPtr(*et.PromptPerSecond, 0, maxPrefillTPS, true); p != nil {
				return p, ttftS, stringPtr(PrefillSourceEngine)
			}
		}
		if et.PromptN != nil && *et.PromptN > 0 && et.PromptMS != nil && isFinitePositive(*et.PromptMS) {
			if p := boundedFloatPtr(float64(*et.PromptN)/(*et.PromptMS/1000.0), 0, maxPrefillTPS, true); p != nil {
				return p, ttftS, stringPtr(PrefillSourceEngine)
			}
		}
	}

	var tok int64
	if t1.NewPromptTokens != nil && *t1.NewPromptTokens > 0 {
		tok = *t1.NewPromptTokens
	} else if t1.PromptTokens != nil && *t1.PromptTokens > 0 {
		tok = *t1.PromptTokens
	}
	if tok > 0 && t1.TTFTMS != nil && isFinitePositive(*t1.TTFTMS) {
		if p := boundedFloatPtr(float64(tok)/(*t1.TTFTMS/1000.0), 0, maxPrefillTPS, true); p != nil {
			return p, ttftS, stringPtr(PrefillSourceClientTTFT)
		}
	}
	return nil, ttftS, nil
}

func turnIncrementalPrefillTPS(t proxy.TurnRecord) (float64, bool) {
	if t.EngineTimings != nil {
		et := t.EngineTimings
		if et.PromptPerSecond != nil && isFiniteInRange(*et.PromptPerSecond, 0, maxPrefillTPS) && *et.PromptPerSecond > 0 {
			return *et.PromptPerSecond, true
		}
		if et.PromptN != nil && *et.PromptN > 0 && et.PromptMS != nil && isFinitePositive(*et.PromptMS) {
			rate := float64(*et.PromptN) / (*et.PromptMS / 1000.0)
			if isFiniteInRange(rate, 0, maxPrefillTPS) && rate > 0 {
				return rate, true
			}
		}
	}
	if t.NewPromptTokens != nil && *t.NewPromptTokens > 0 && t.TTFTMS != nil && isFinitePositive(*t.TTFTMS) {
		rate := float64(*t.NewPromptTokens) / (*t.TTFTMS / 1000.0)
		if isFiniteInRange(rate, 0, maxPrefillTPS) && rate > 0 {
			return rate, true
		}
	}
	return 0, false
}

func turnDecodeTPS(t proxy.TurnRecord) (float64, bool) {
	if t.EngineTimings != nil {
		et := t.EngineTimings
		if et.PredictedPerSecond != nil && isFiniteInRange(*et.PredictedPerSecond, 0, maxDecodeTPS) && *et.PredictedPerSecond > 0 {
			return *et.PredictedPerSecond, true
		}
		if et.PredictedN != nil && *et.PredictedN > 0 && et.PredictedMS != nil && isFinitePositive(*et.PredictedMS) {
			rate := float64(*et.PredictedN) / (*et.PredictedMS / 1000.0)
			if isFiniteInRange(rate, 0, maxDecodeTPS) && rate > 0 {
				return rate, true
			}
		}
	}
	if t.ClientDecodeTPS != nil && isFiniteInRange(*t.ClientDecodeTPS, 0, maxDecodeTPS) && *t.ClientDecodeTPS > 0 {
		return *t.ClientDecodeTPS, true
	}
	return 0, false
}

func buildDecodeCurve(primaryTurns []proxy.TurnRecord) []DecodeCurvePoint {
	type bucketAccum struct {
		minTok    int64
		maxTok    int64
		turns     int
		decodeTPS []float64
		warmTTFTs []float64
	}
	accums := make([]*bucketAccum, len(decodeCurveBuckets))
	for idx, t := range primaryTurns {
		if t.PromptTokens == nil || *t.PromptTokens < 0 {
			continue
		}
		ptok := *t.PromptTokens
		bIdx := findDecodeCurveBucket(ptok)
		if bIdx < 0 {
			continue
		}
		acc := accums[bIdx]
		if acc == nil {
			acc = &bucketAccum{minTok: ptok, maxTok: ptok}
			accums[bIdx] = acc
		}
		acc.turns++
		acc.minTok = min(acc.minTok, ptok)
		acc.maxTok = max(acc.maxTok, ptok)
		if t.HTTPStatus == 200 {
			if dps, ok := turnDecodeTPS(t); ok {
				acc.decodeTPS = append(acc.decodeTPS, dps)
			}
			if idx >= 1 && t.TTFTMS != nil && isFiniteInRange(*t.TTFTMS, 0, maxLatencyMS) {
				acc.warmTTFTs = append(acc.warmTTFTs, *t.TTFTMS)
			}
		}
	}

	out := make([]DecodeCurvePoint, 0, len(decodeCurveBuckets))
	for i, def := range decodeCurveBuckets {
		acc := accums[i]
		if acc == nil || acc.turns == 0 {
			continue
		}
		var dMed, wMed *float64
		if len(acc.decodeTPS) > 0 {
			dMed = boundedFloatPtr(percentileFloat64(acc.decodeTPS, 0.50), 0, maxDecodeTPS, true)
		}
		if len(acc.warmTTFTs) > 0 {
			wMed = boundedFloatPtr(percentileFloat64(acc.warmTTFTs, 0.50), 0, maxLatencyMS, false)
		}
		out = append(out, DecodeCurvePoint{
			Bucket:           def.Name,
			MinTokens:        acc.minTok,
			MaxTokens:        acc.maxTok,
			Turns:            acc.turns,
			DecodeTPSMedian:  dMed,
			WarmTTFTMedianMS: wMed,
		})
	}
	return out
}

func findDecodeCurveBucket(tokens int64) int {
	for i, def := range decodeCurveBuckets {
		if tokens >= def.Min && (def.Max == 0 || tokens < def.Max) {
			return i
		}
	}
	return -1
}

// computeUnionModelTimeS merges overlapping monotonic request intervals (e.g. an async
// auxiliary title call overlapping Turn 1) so model_time_s never double-counts concurrent turns.
func computeUnionModelTimeS(turns []proxy.TurnRecord) (float64, bool) {
	type interval struct{ start, end int64 }
	var intervals []interval
	var fallbackMS float64
	var hasFallback bool
	for _, t := range turns {
		if t.MonotonicStartNS > 0 && t.MonotonicEndNS > t.MonotonicStartNS {
			intervals = append(intervals, interval{start: t.MonotonicStartNS, end: t.MonotonicEndNS})
		} else if t.TotalMS != nil && isFiniteNonNeg(*t.TotalMS) {
			fallbackMS += *t.TotalMS
			hasFallback = true
		}
	}
	if len(intervals) == 0 {
		if hasFallback {
			return fallbackMS / 1000.0, true
		}
		return 0, false
	}
	sort.Slice(intervals, func(i, j int) bool {
		if intervals[i].start != intervals[j].start {
			return intervals[i].start < intervals[j].start
		}
		return intervals[i].end < intervals[j].end
	})
	var totalNS int64
	curStart, curEnd := intervals[0].start, intervals[0].end
	for _, iv := range intervals[1:] {
		if iv.start <= curEnd {
			if iv.end > curEnd {
				curEnd = iv.end
			}
		} else {
			totalNS += curEnd - curStart
			curStart, curEnd = iv.start, iv.end
		}
	}
	totalNS += curEnd - curStart
	return float64(totalNS)/1e9 + fallbackMS/1000.0, true
}
