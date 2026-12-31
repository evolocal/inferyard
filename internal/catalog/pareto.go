package catalog

import (
	"cmp"
	"math"
	"slices"
)

const (
	DefaultQualityFloor      = 0.70
	paretoEpsilon            = 1e-9
	FrontierRoleBestQuality  = "best_quality"
	FrontierRoleFastest      = "fastest"
	FrontierRoleLowestMemory = "lowest_memory"
	FrontierRoleBalanced     = "balanced"
)

type paretoCandidate struct {
	index                                            int
	familyID, artifactID, engine, backend            string
	context                                          int64
	execTier                                         int
	passed, total                                    int
	passRate                                         float64
	decodeTPS, outputTPS, estimatedTPS, speedTPS     float64
	speedMetric, reasoningMode                       string
	memBytes                                         int64
	direct, atContext, coding, core, thinking, local bool
}

func EffectiveQualityFloor(floor *float64) float64 {
	if floor == nil || math.IsNaN(*floor) || math.IsInf(*floor, 0) {
		return DefaultQualityFloor
	}
	return max(0.0, min(1.0, *floor))
}

func clampQualityFloor(floor float64) float64 {
	if math.IsNaN(floor) || math.IsInf(floor, 0) {
		return DefaultQualityFloor
	}
	return max(0.0, min(1.0, floor))
}

func paretoMemKey(memBytes int64) int64 {
	if memBytes > 0 {
		return memBytes
	}
	return math.MaxInt64
}

func candidateExecTier(hwCap DeviceCapability, fit FitResult) int {
	if !hwCap.Known || hwCap.AcceleratorKind == AcceleratorCPU {
		return 3
	}
	if fit.Level == FitHybrid {
		return 2
	}
	if fit.Backend == "cpu" {
		return 1
	}
	return 3
}

func candidateMemoryBytes(fit FitResult, ev *RawEvidence, downloadBytes int64) int64 {
	if fit.MemUsedBytes > 0 {
		return fit.MemUsedBytes
	}
	if ev != nil && ev.PeakMemBytes != nil && *ev.PeakMemBytes > 0 {
		return *ev.PeakMemBytes
	}
	if downloadBytes > 0 {
		return downloadBytes
	}
	return 0
}

func buildParetoCandidate(index int, familyID, artifactID string, ctx int64, c Candidate, intent string) (paretoCandidate, bool) {
	if c.Fit.Level == FitIncompatible {
		return paretoCandidate{}, false
	}
	hwCap := DeriveDeviceCapability(c.Hardware)
	execTier := candidateExecTier(hwCap, c.Fit)
	direct := c.Evidence.UsableForRecommendation()
	activeEv := c.Evidence
	referenceOnly := c.ReferenceOnly
	if !direct {
		if !c.QualityPrior.UsableForRecommendation() || !hwCap.Known {
			return paretoCandidate{}, false
		}
		activeEv = c.QualityPrior
		referenceOnly = true
	}
	passed, total, coding := *activeEv.Passed, *activeEv.Total, false
	if intent == "coding" && activeEv.hasCodingScore() {
		passed, total, coding = *activeEv.CodingPassed, *activeEv.CodingTotal, true
	}
	passRate := float64(passed) / float64(total)
	var dec, out, est float64
	if direct {
		dec, out = activeEv.speed("decode_tps"), activeEv.speed("output_tps")
	}
	if referenceOnly && hwCap.Known {
		est = EstimateDeviceSpeedTPS(hwCap, c.Traits, c.Engine, c.Fit, c.DownloadBytes, activeEv, true)
	}
	if dec <= 0 && out <= 0 && est <= 0 {
		return paretoCandidate{}, false
	}
	memEv := c.Evidence
	if !direct {
		memEv = nil
	}
	return paretoCandidate{
		index:        index,
		familyID:     familyID,
		artifactID:   artifactID,
		engine:       c.Engine,
		backend:      c.Fit.Backend,
		context:      ctx,
		execTier:     execTier,
		passed:       passed,
		total:        total,
		passRate:     passRate,
		decodeTPS:     dec,
		outputTPS:     out,
		estimatedTPS:  est,
		reasoningMode: activeEv.ReasoningMode,
		memBytes:      candidateMemoryBytes(c.Fit, memEv, c.DownloadBytes),
		direct:       direct,
		atContext:    intent == "long_context" && direct && activeEv.context() == LongContext && !referenceOnly,
		coding:       coding,
		core:         activeEv.Suite == "zh-core",
		thinking:     activeEv.ReasoningMode == RecommendationReasoningMode,
		local:        direct && !referenceOnly,
	}, true
}

func selectQualifiedCohort(items []paretoCandidate, intent string, floor float64) ([]paretoCandidate, int) {
	cur := items
	narrow := func(pred func(paretoCandidate) bool) {
		if !slices.ContainsFunc(cur, pred) {
			return
		}
		next := make([]paretoCandidate, 0, len(cur))
		for _, item := range cur {
			if pred(item) {
				next = append(next, item)
			}
		}
		cur = next
	}
	narrow(func(c paretoCandidate) bool { return c.execTier >= 2 })
	if intent == "long_context" {
		narrow(func(c paretoCandidate) bool { return c.atContext })
	}
	if intent == "coding" {
		narrow(func(c paretoCandidate) bool { return c.coding })
	}
	narrow(func(c paretoCandidate) bool { return c.core })
	if slices.ContainsFunc(cur, func(c paretoCandidate) bool { return c.thinking && c.passRate+paretoEpsilon >= floor }) {
		narrow(func(c paretoCandidate) bool { return c.thinking })
	}
	if slices.ContainsFunc(cur, func(c paretoCandidate) bool { return c.local && c.passRate+paretoEpsilon >= floor }) {
		narrow(func(c paretoCandidate) bool { return c.local })
	}
	var qualified []paretoCandidate
	belowFloor := 0
	for _, c := range cur {
		if c.passRate+paretoEpsilon < floor {
			belowFloor++
			continue
		}
		qualified = append(qualified, c)
	}
	return qualified, belowFloor
}

func resolveCohortSpeeds(cohort []paretoCandidate) []paretoCandidate {
	if len(cohort) == 0 {
		return nil
	}
	allLocal := true
	allEstimated := true
	allDecode := true
	allOutput := true
	for _, c := range cohort {
		if !c.local {
			allLocal = false
		}
		if c.estimatedTPS <= 0 {
			allEstimated = false
		}
		if c.decodeTPS <= 0 {
			allDecode = false
		}
		if c.outputTPS <= 0 {
			allOutput = false
		}
	}
	useEstimated := !allLocal && allEstimated
	out := make([]paretoCandidate, 0, len(cohort))
	for _, c := range cohort {
		switch {
		case useEstimated:
			c.speedTPS, c.speedMetric = c.estimatedTPS, "estimated_tps"
		case allDecode:
			c.speedTPS, c.speedMetric = c.decodeTPS, "decode_tps"
		case allOutput:
			c.speedTPS, c.speedMetric = c.outputTPS, "output_tps"
		case c.decodeTPS > 0:
			c.speedTPS, c.speedMetric = c.decodeTPS, "decode_tps"
		case c.outputTPS > 0:
			c.speedTPS, c.speedMetric = c.outputTPS, "output_tps"
		case c.estimatedTPS > 0:
			c.speedTPS, c.speedMetric = c.estimatedTPS, "estimated_tps"
		default:
			continue
		}
		out = append(out, c)
	}
	return out
}

func dominates3D(a, b paretoCandidate) bool {
	memA, memB := paretoMemKey(a.memBytes), paretoMemKey(b.memBytes)
	noWorse := a.passRate >= b.passRate-paretoEpsilon &&
		a.speedTPS >= b.speedTPS-paretoEpsilon &&
		memA <= memB
	if !noWorse {
		return false
	}
	return a.passRate > b.passRate+paretoEpsilon ||
		a.speedTPS > b.speedTPS+paretoEpsilon ||
		memA < memB
}

func paretoNonDominated(cohort []paretoCandidate) []paretoCandidate {
	out := make([]paretoCandidate, 0, len(cohort))
	for i, a := range cohort {
		dominated := false
		for j, b := range cohort {
			if i != j && dominates3D(b, a) {
				dominated = true
				break
			}
		}
		if !dominated {
			out = append(out, a)
		}
	}
	return out
}

func compareFrontierPoints(a, b FrontierPoint, intent string) int {
	if intent == "fast" {
		return cmp.Or(
			cmp.Compare(b.SpeedTPS, a.SpeedTPS),
			cmp.Compare(b.PassRate, a.PassRate),
			cmp.Compare(paretoMemKey(a.MemUsedBytes), paretoMemKey(b.MemUsedBytes)),
			cmp.Compare(a.FamilyID, b.FamilyID),
			cmp.Compare(a.ArtifactID, b.ArtifactID),
			cmp.Compare(a.Engine, b.Engine),
			cmp.Compare(a.Backend, b.Backend),
		)
	}
	return cmp.Or(
		cmp.Compare(b.PassRate, a.PassRate),
		cmp.Compare(b.SpeedTPS, a.SpeedTPS),
		cmp.Compare(paretoMemKey(a.MemUsedBytes), paretoMemKey(b.MemUsedBytes)),
		cmp.Compare(a.FamilyID, b.FamilyID),
		cmp.Compare(a.ArtifactID, b.ArtifactID),
		cmp.Compare(a.Engine, b.Engine),
		cmp.Compare(a.Backend, b.Backend),
	)
}

func annotateFrontierRoles(points []FrontierPoint) {
	if len(points) == 0 {
		return
	}
	minPass, maxPass := points[0].PassRate, points[0].PassRate
	minSpeed, maxSpeed := points[0].SpeedTPS, points[0].SpeedTPS
	minMem, maxMem := int64(math.MaxInt64), int64(0)
	for _, p := range points {
		minPass = min(minPass, p.PassRate)
		maxPass = max(maxPass, p.PassRate)
		minSpeed = min(minSpeed, p.SpeedTPS)
		maxSpeed = max(maxSpeed, p.SpeedTPS)
		if p.MemUsedBytes > 0 {
			minMem = min(minMem, p.MemUsedBytes)
			maxMem = max(maxMem, p.MemUsedBytes)
		}
	}
	for i := range points {
		if points[i].PassRate >= maxPass-paretoEpsilon {
			points[i].Roles = append(points[i].Roles, FrontierRoleBestQuality)
		}
		if points[i].SpeedTPS >= maxSpeed-paretoEpsilon {
			points[i].Roles = append(points[i].Roles, FrontierRoleFastest)
		}
		if minMem < math.MaxInt64 && points[i].MemUsedBytes == minMem {
			points[i].Roles = append(points[i].Roles, FrontierRoleLowestMemory)
		}
	}
	if len(points) < 3 {
		return
	}
	passSpan := maxPass - minPass
	minLogSpeed, maxLogSpeed := math.Log1p(minSpeed), math.Log1p(maxSpeed)
	speedSpan := maxLogSpeed - minLogSpeed
	hasMemRange := minMem < math.MaxInt64 && maxMem > minMem
	minLogMem, maxLogMem := 0.0, 0.0
	if hasMemRange {
		minLogMem, maxLogMem = math.Log(float64(minMem)), math.Log(float64(maxMem))
	}
	bestIdx, bestDist := -1, math.Inf(1)
	for i, p := range points {
		if len(p.Roles) >= 3 {
			continue
		}
		nq := 1.0
		if passSpan > paretoEpsilon {
			nq = (p.PassRate - minPass) / passSpan
		}
		ns := 1.0
		if speedSpan > paretoEpsilon {
			ns = (math.Log1p(p.SpeedTPS) - minLogSpeed) / speedSpan
		}
		nm := 1.0
		if hasMemRange {
			if p.MemUsedBytes > 0 {
				nm = (maxLogMem - math.Log(float64(p.MemUsedBytes))) / (maxLogMem - minLogMem)
			} else {
				nm = 0.0
			}
		}
		dq, ds, dm := 1.0-nq, 1.0-ns, 1.0-nm
		dist := math.Sqrt(dq*dq + ds*ds + dm*dm)
		if bestIdx < 0 || dist < bestDist-paretoEpsilon || (math.Abs(dist-bestDist) <= paretoEpsilon && compareFrontierPoints(p, points[bestIdx], "all") < 0) {
			bestIdx, bestDist = i, dist
		}
	}
	if bestIdx >= 0 && !slices.Contains(points[bestIdx].Roles, FrontierRoleBalanced) {
		points[bestIdx].Roles = append(points[bestIdx].Roles, FrontierRoleBalanced)
	}
}

func BuildFrontier(families []RecommendedModel, intent string, qualityFloor float64) RecommendationFrontier {
	floor := clampQualityFloor(qualityFloor)
	res := RecommendationFrontier{
		QualityFloor: floor,
		Points:       []FrontierPoint{},
	}
	var measured []paretoCandidate
	for _, fam := range families {
		variants := fam.Variants
		if len(variants) == 0 && fam.BestVariant.ID != "" {
			variants = []RecommendedVariant{fam.BestVariant}
		}
		for _, v := range variants {
			cand, ok := buildParetoCandidate(len(measured), fam.ID, v.ID, v.RecommendedContext, variantToCandidate(fam, v), intent)
			if !ok {
				continue
			}
			measured = append(measured, cand)
		}
	}
	if len(measured) == 0 {
		return res
	}
	qualified, belowFloor := selectQualifiedCohort(measured, intent, floor)
	res.BelowFloorCount = belowFloor
	if len(qualified) == 0 {
		return res
	}
	resolved := resolveCohortSpeeds(qualified)
	nd := paretoNonDominated(resolved)
	points := make([]FrontierPoint, 0, len(nd))
	for _, c := range nd {
		points = append(points, FrontierPoint{
			FamilyID:      c.familyID,
			ArtifactID:    c.artifactID,
			Engine:        c.engine,
			Backend:       c.backend,
			Context:       c.context,
			PassRate:      c.passRate,
			Passed:        c.passed,
			Total:         c.total,
			SpeedTPS:      c.speedTPS,
			SpeedMetric:   c.speedMetric,
			ReasoningMode: c.reasoningMode,
			MemUsedBytes:  c.memBytes,
			ReferenceOnly: !c.local,
		})
	}
	slices.SortFunc(points, func(a, b FrontierPoint) int {
		return compareFrontierPoints(a, b, intent)
	})
	annotateFrontierRoles(points)
	res.Points = points
	return res
}

func FindVariant(families []RecommendedModel, familyID, artifactID, engineName string) (RecommendedModel, RecommendedVariant, bool) {
	for _, fam := range families {
		if fam.ID != familyID {
			continue
		}
		for _, v := range fam.Variants {
			if v.ID == artifactID && (engineName == "" || v.Engine == engineName) {
				return fam, v, true
			}
		}
		if fam.BestVariant.ID == artifactID && (engineName == "" || fam.BestVariant.Engine == engineName) {
			return fam, fam.BestVariant, true
		}
	}
	return RecommendedModel{}, RecommendedVariant{}, false
}
