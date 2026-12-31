package catalog

import (
	"cmp"
	"math"
	"slices"
)

const (
	RecommendationReasoningMode = "on"
	DefaultSpeedFloorTPS        = 20
	TieQuestions                = 2
	LongContext                 = 65536
)

type Candidate struct {
	Fit                       FitResult
	Evidence                  *RawEvidence
	QualityPrior              *RawEvidence
	Hardware                  HardwareProfile
	Traits                    ModelTraits
	EvidenceCov               ModelEvidenceCoverage
	Engine                    string
	DownloadBytes             int64
	EstimatedMemGB            float64
	RecommendedContext        int64
	Ready, ReferenceOnly      bool
	QualityRank, FeaturedRank int
}

type candidateRank struct {
	index                                                                 int
	candidate                                                             Candidate
	hwCap                                                                 DeviceCapability
	execTier                                                              int
	measured, directMeasured, qualified, atContext, coding, core, thinking bool
	directSpeed                                                           bool
	passed, total                                                         int
	rate, effQuality, deviceBonus, effTPS                                 float64
}

func positive(v *float64) bool         { return v != nil && *v > 0 && !math.IsInf(*v, 0) }
func (r candidateRank) eligible() bool { return r.candidate.Fit.Level != FitIncompatible }

func prefer(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return -1
	}
	return 1
}

func clampUnit(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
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

func candidateMemGB(c Candidate) float64 {
	if c.EstimatedMemGB > 0 {
		return c.EstimatedMemGB
	}
	if c.Fit.MemUsedBytes > 0 {
		return float64(c.Fit.MemUsedBytes) / float64(GiB)
	}
	if c.DownloadBytes > 0 {
		return float64(c.DownloadBytes) / float64(GiB) * 1.15
	}
	return 0
}

func hasPhysicalModelTraits(c Candidate) bool {
	return c.Traits.TotalParamsB > 0 || c.Traits.QuantBits > 0 || c.EstimatedMemGB > 0
}

func hasModelScaleTraits(c Candidate) bool {
	return c.Traits.TotalParamsB > 0 || c.Traits.QuantBits > 0
}

func computeDeviceCapacityBonus(hwCap DeviceCapability, c Candidate, directMeasured bool, intent string) float64 {
	if !hwCap.Known || !hasPhysicalModelTraits(c) {
		return 0
	}
	capGB := hwCap.UsableMemGB
	memGB := candidateMemGB(c)
	utilScore := 0.75
	if c.Fit.Level == FitHybrid {
		utilScore = 0.72
		if hwCap.HostRAMGB > 0 && memGB > 0 {
			hostRatio := memGB / (hwCap.HostRAMGB * HostMemoryFraction)
			if hostRatio > 0.88 {
				utilScore = 0.62
			} else if hostRatio >= 0.35 && hostRatio <= 0.82 {
				utilScore = 0.82
			}
		}
	} else if capGB > 0 && memGB > 0 {
		u := memGB / capGB
		switch {
		case u > 0.88:
			utilScore = max(0.76, 1.0-(u-0.88)*1.2)
		case u >= 0.35:
			utilScore = 1.0
		default:
			bigScale := clampUnit((capGB - 10.0) / 36.0)
			underFrac := (0.35 - u) / 0.35
			utilScore = 1.0 - bigScale*0.65*underFrac
		}
	}

	quantScore := 0.75
	if c.Traits.QuantBits > 0 && hwCap.TargetQuantBits > 1 {
		quantScore = min(1.0, max(0.20, math.Log2(max(1.1, c.Traits.QuantBits))/math.Log2(hwCap.TargetQuantBits)))
	}

	scaleScore := 0.75
	if c.Traits.TotalParamsB > 0 && capGB > 0 {
		targetParamsB := max(4.0, capGB*1.15)
		scaleScore = min(1.0, math.Log1p(c.Traits.TotalParamsB)/math.Log1p(targetParamsB))
	}

	archBonus := 0.0
	if c.Traits.IsMoE && hwCap.BandwidthGBs > 0 && hwCap.BandwidthGBs <= 130 {
		archBonus = 0.010
	}

	officialBonus := 0.0
	if !c.Traits.CommunityTuned && (intent == "" || intent == "all" || intent == "balanced") {
		officialBonus = 0.007
	}

	trustBonus := 0.0
	if directMeasured {
		trustBonus = 0.005
		if !c.ReferenceOnly {
			trustBonus += 0.004
		}
	}

	confDelta := 0.0
	if hasModelScaleTraits(c) && c.EvidenceCov.RunCount > 0 {
		confDelta = computeEvidenceConfidence(c.EvidenceCov) - 0.95
	}

	switch intent {
	case "fast":
		return 0.028*(utilScore-0.75) + 0.020*(quantScore-0.75) + archBonus + trustBonus + 0.06*confDelta
	case "quality":
		return 0.040*(utilScore-0.75) + 0.084*(quantScore-0.75) + 0.046*(scaleScore-0.75) + trustBonus + 0.08*confDelta
	case "coding":
		codingBonus := 0.0
		if c.Traits.CodingFocused {
			codingBonus = 0.024
		} else if c.Traits.CodingCapable {
			codingBonus = 0.006
		}
		return 0.044*(utilScore-0.75) + 0.072*(quantScore-0.75) + 0.030*(scaleScore-0.75) + codingBonus + trustBonus + 0.08*confDelta
	case "long_context":
		headroomBonus := 0.0
		if capGB > 0 && memGB > 0 && memGB/capGB <= 0.78 {
			headroomBonus = 0.016
		}
		return 0.048*(utilScore-0.75) + 0.056*(quantScore-0.75) + headroomBonus + trustBonus + 0.08*confDelta
	default:
		return 0.064*(utilScore-0.75) + 0.072*(quantScore-0.75) + 0.030*(scaleScore-0.75) + archBonus + officialBonus + trustBonus + 0.08*confDelta
	}
}

func computeSpeedQualityBonus(hwCap DeviceCapability, c Candidate, effTPS, floorTPS float64, intent string) float64 {
	if !hwCap.Known || !hasModelScaleTraits(c) || effTPS <= 0 || floorTPS <= 0 {
		return 0
	}
	speedScore := clampUnit(math.Log1p(effTPS/floorTPS) / math.Log1p(8.0))
	switch intent {
	case "fast":
		return 0.060 * (speedScore - 0.50)
	case "quality":
		return 0.008 * (speedScore - 0.50)
	case "coding":
		return 0.022 * (speedScore - 0.50)
	case "long_context":
		return 0.030 * (speedScore - 0.50)
	default:
		return 0.055 * (speedScore - 0.50)
	}
}

func rankCandidate(i int, c Candidate, intent string) candidateRank {
	hwCap := DeriveDeviceCapability(c.Hardware)
	r := candidateRank{
		index:     i,
		candidate: c,
		hwCap:     hwCap,
		execTier:  candidateExecTier(hwCap, c.Fit),
	}

	ev := c.Evidence
	direct := ev.UsableForRecommendation()
	if !direct {
		r.candidate.Evidence = nil
		ev = nil
	}
	activeEv := ev
	if activeEv == nil && c.QualityPrior.UsableForRecommendation() {
		activeEv = c.QualityPrior
	}
	r.deviceBonus = computeDeviceCapacityBonus(hwCap, c, direct, intent)

	if activeEv == nil {
		if hwCap.Known {
			r.effTPS = EstimateDeviceSpeedTPS(hwCap, c.Traits, c.Engine, c.Fit, c.DownloadBytes, nil, true)
		}
		return r
	}

	r.measured = true
	r.directMeasured = direct
	r.passed, r.total = *activeEv.Passed, *activeEv.Total
	r.core = activeEv.Suite == "zh-core"
	r.thinking = activeEv.ReasoningMode == RecommendationReasoningMode
	r.atContext = intent == "long_context" && direct && ev.context() == LongContext && !c.ReferenceOnly
	if intent == "coding" && activeEv.hasCodingScore() {
		r.coding, r.passed, r.total = true, *activeEv.CodingPassed, *activeEv.CodingTotal
	}
	r.rate = float64(r.passed) / float64(r.total)

	if direct && !c.ReferenceOnly && positive(ev.SpeedTPS) {
		r.effTPS = *ev.SpeedTPS
		r.directSpeed = true
	} else if hwCap.Known {
		r.effTPS = EstimateDeviceSpeedTPS(hwCap, c.Traits, c.Engine, c.Fit, c.DownloadBytes, activeEv, !direct || c.ReferenceOnly)
	}

	floorTPS := float64(DefaultSpeedFloorTPS)
	if hwCap.Known && hwCap.InteractiveSpeedFloorTPS > 0 {
		floorTPS = hwCap.InteractiveSpeedFloorTPS
	}
	r.effQuality = r.rate + r.deviceBonus + computeSpeedQualityBonus(hwCap, c, r.effTPS, floorTPS, intent)

	switch intent {
	case "quality", "coding":
		r.qualified = true
	case "fast", "long_context":
		r.qualified = r.rate >= .5
	default:
		if r.directSpeed {
			r.qualified = r.rate >= .5 && r.effTPS >= floorTPS
		} else if hwCap.Known {
			r.qualified = r.rate >= .5 && r.effTPS >= floorTPS
		} else {
			r.qualified = r.rate >= .5 && !c.ReferenceOnly && ev != nil && *ev.SpeedTPS >= DefaultSpeedFloorTPS
		}
	}
	return r
}

func compareFloatDesc(a, b, eps float64) int {
	if math.Abs(a-b) <= eps {
		return 0
	}
	return cmp.Compare(b, a)
}

func (r candidateRank) betterBase(other candidateRank) int {
	a, b := r.candidate, other.candidate
	if d := cmp.Or(
		prefer(r.eligible(), other.eligible()),
		cmp.Compare(other.execTier, r.execTier),
		prefer(r.atContext, other.atContext),
		prefer(r.coding, other.coding),
		prefer(r.core, other.core),
		prefer(r.qualified, other.qualified),
		prefer(r.thinking, other.thinking),
		prefer(r.measured, other.measured),
	); d != 0 {
		return d
	}
	if r.measured {
		if d := compareFloatDesc(r.effQuality, other.effQuality, 1e-9); d != 0 {
			return d
		}
	}
	quality := cmp.Compare(b.QualityRank, a.QualityRank)
	fit := cmp.Compare(fitRank(b.Fit.Level), fitRank(a.Fit.Level))
	ready := prefer(a.Ready, b.Ready)
	featured := cmp.Compare(b.FeaturedRank, a.FeaturedRank)
	if !r.measured {
		if r.hwCap.Known {
			if d := compareFloatDesc(r.deviceBonus, other.deviceBonus, 1e-6); d != 0 {
				return d
			}
		}
		return cmp.Or(quality, fit, ready, featured)
	}
	if r.hwCap.Known && hasPhysicalModelTraits(a) && hasPhysicalModelTraits(b) {
		return cmp.Or(
			compareFloatDesc(r.deviceBonus, other.deviceBonus, 1e-6),
			compareFloatDesc(r.effTPS, other.effTPS, 0.5),
			fit, ready, quality, featured,
		)
	}
	return cmp.Or(fit, ready, cmp.Compare(r.memory(), other.memory()), quality, featured)
}

func (r candidateRank) memory() int64 {
	if n := r.candidate.Fit.MemUsedBytes; n > 0 {
		return n
	}
	if ev := r.candidate.Evidence; ev != nil && ev.PeakMemBytes != nil && *ev.PeakMemBytes > 0 {
		return *ev.PeakMemBytes
	}
	return math.MaxInt64
}

func (r candidateRank) inExactWindow(best candidateRank, intent string) bool {
	if !r.directMeasured || !best.directMeasured ||
		r.candidate.ReferenceOnly || best.candidate.ReferenceOnly ||
		r.eligible() != best.eligible() || r.execTier != best.execTier ||
		r.qualified != best.qualified || r.atContext != best.atContext ||
		r.coding != best.coding || r.total != best.total ||
		!r.candidate.Evidence.comparable(best.candidate.Evidence) {
		return false
	}
	switch {
	case intent == "long_context" && !best.atContext:
		return false
	case intent == "fast" && best.qualified:
		return true
	case intent == "quality" || intent == "coding" || !best.qualified:
		return r.passed == best.passed
	}
	windowDelta := float64(TieQuestions) / float64(max(best.total, 1))
	return r.passed >= best.passed-TieQuestions && r.effQuality >= best.effQuality-windowDelta-1e-9
}

func (r candidateRank) inAdaptiveWindow(best candidateRank, intent string) bool {
	if !r.measured || !best.measured || !best.hwCap.Known ||
		r.eligible() != best.eligible() || r.execTier != best.execTier ||
		r.qualified != best.qualified || r.atContext != best.atContext ||
		r.coding != best.coding || r.core != best.core || r.thinking != best.thinking {
		return false
	}
	if r.directSpeed && best.directSpeed && !r.candidate.Evidence.comparable(best.candidate.Evidence) {
		return false
	}
	switch {
	case intent == "long_context" && !best.atContext:
		return false
	case intent == "fast" && best.qualified:
		return true
	case intent == "quality" || intent == "coding" || !best.qualified:
		return math.Abs(r.effQuality-best.effQuality) <= 1e-6
	}
	windowDelta := float64(TieQuestions) / 120.0
	return r.effQuality >= best.effQuality-windowDelta
}

func (r candidateRank) inWindow(best candidateRank, intent string) bool {
	if !r.candidate.ReferenceOnly && !best.candidate.ReferenceOnly && r.directMeasured && best.directMeasured {
		return r.inExactWindow(best, intent)
	}
	return r.inAdaptiveWindow(best, intent)
}

func windowMetric(pool []candidateRank, intent string) string {
	top, ev := pool[0], pool[0].candidate.Evidence
	if ev.speed("decode_tps") == 0 {
		return "output_tps"
	}
	if ev.speed("output_tps") > 0 && slices.ContainsFunc(pool[1:], func(r candidateRank) bool {
		return r.inExactWindow(top, intent) && r.candidate.Evidence.speed("decode_tps") == 0 && r.candidate.Evidence.speed("output_tps") > 0
	}) {
		return "output_tps"
	}
	return "decode_tps"
}

func canDisplaceInWindow(top, cand candidateRank, intent string, topSpeed, candSpeed float64) bool {
	if intent == "fast" {
		return candSpeed > topSpeed
	}
	if candSpeed <= topSpeed {
		return false
	}
	if cand.deviceBonus+0.008 >= top.deviceBonus {
		return true
	}
	floor := top.hwCap.InteractiveSpeedFloorTPS
	if floor <= 0 {
		floor = float64(DefaultSpeedFloorTPS)
	}
	return topSpeed < floor*1.5 && candSpeed >= topSpeed*2.0
}

func windowWinner(pool []candidateRank, intent string) int {
	top := pool[0]
	if !top.measured || (intent == "long_context" && !top.atContext) {
		return 0
	}
	topExact := top.directMeasured && !top.candidate.ReferenceOnly && top.candidate.Evidence != nil
	if topExact {
		metric := windowMetric(pool, intent)
		speed := top.candidate.Evidence.speed(metric)
		if speed <= 0 {
			return 0
		}
		winner := 0
		for i, r := range pool[1:] {
			if r.directMeasured && !r.candidate.ReferenceOnly && r.candidate.Evidence != nil {
				if r.inExactWindow(top, intent) {
					n := r.candidate.Evidence.speed(metric)
					if canDisplaceInWindow(pool[winner], r, intent, speed, n) || (n == speed && r.deviceBonus+0.008 >= pool[winner].deviceBonus && r.betterBase(pool[winner]) < 0) {
						winner, speed = i+1, n
					}
				}
				continue
			}
			if top.hwCap.Known && r.inAdaptiveWindow(top, intent) && r.effTPS > 0 {
				if canDisplaceInWindow(pool[winner], r, intent, speed, r.effTPS) {
					winner, speed = i+1, r.effTPS
				}
			}
		}
		return winner
	}
	if !top.hwCap.Known || top.effTPS <= 0 {
		return 0
	}
	winner, bestSpeed := 0, top.effTPS
	for i, r := range pool[1:] {
		if r.inAdaptiveWindow(top, intent) && r.effTPS > 0 {
			if canDisplaceInWindow(pool[winner], r, intent, bestSpeed, r.effTPS) || (math.Abs(r.effTPS-bestSpeed) <= 1e-6 && r.deviceBonus+0.008 >= pool[winner].deviceBonus && r.betterBase(pool[winner]) < 0) {
				winner, bestSpeed = i+1, r.effTPS
			}
		}
	}
	return winner
}

func RankCandidates(candidates []Candidate, intent string) []int {
	pool := make([]candidateRank, len(candidates))
	for i, c := range candidates {
		pool[i] = rankCandidate(i, c, intent)
	}
	slices.SortStableFunc(pool, candidateRank.betterBase)
	order := make([]int, 0, len(pool))
	for len(pool) > 0 {
		winner := windowWinner(pool, intent)
		order = append(order, pool[winner].index)
		pool = slices.Delete(pool, winner, winner+1)
	}
	return order
}

func RankModels(families []RecommendedModel, intent string) []RecommendedModel {
	type pos struct{ family, variant int }
	var positions []pos
	var candidates []Candidate
	for i, fam := range families {
		for j, v := range fam.Variants {
			positions = append(positions, pos{i, j})
			candidates = append(candidates, variantToCandidate(fam, v))
		}
	}
	result, groups := make([]RecommendedModel, 0, len(families)), make([]int, len(families))
	for _, index := range RankCandidates(candidates, intent) {
		p := positions[index]
		fam, v := families[p.family], families[p.family].Variants[p.variant]
		if groups[p.family] == 0 {
			fam.BestVariant, fam.CurationTier, fam.Variants = v, v.CurationTier, make([]RecommendedVariant, 0, len(fam.Variants))
			result = append(result, fam)
			groups[p.family] = len(result)
		}
		result[groups[p.family]-1].Variants = append(result[groups[p.family]-1].Variants, v)
	}
	return result
}
