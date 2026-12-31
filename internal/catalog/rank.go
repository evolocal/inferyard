package catalog

import (
	"cmp"
	"math"
	"slices"
)

type Candidate struct {
	Fit                       FitResult
	Evidence                  *RawEvidence
	QualityPrior              *RawEvidence
	Hardware                  HardwareProfile
	Traits                    ModelTraits
	Engine                    string
	DownloadBytes             int64
	Ready, ReferenceOnly      bool
	QualityRank, FeaturedRank int
}

type candidateRank struct {
	index                                                            int
	candidate                                                        Candidate
	execTier                                                         int
	measured, direct, qualified, onFrontier, atContext, coding, core bool
	thinking, local                                                  bool
	passed, total                                                    int
	rate, speed                                                      float64
	memBytes                                                         int64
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

func rankCandidate(i int, c Candidate, intent string, qualityFloor float64) candidateRank {
	hwCap := DeriveDeviceCapability(c.Hardware)
	r := candidateRank{
		index:     i,
		candidate: c,
		execTier:  candidateExecTier(hwCap, c.Fit),
		memBytes:  candidateMemoryBytes(c.Fit, c.Evidence, c.DownloadBytes),
	}
	pc, ok := buildParetoCandidate(i, "", "", 0, c, intent)
	if !ok {
		if !c.Evidence.UsableForRecommendation() {
			r.candidate.Evidence = nil
		}
		return r
	}
	r.measured, r.direct, r.passed, r.total = true, pc.direct, pc.passed, pc.total
	r.core, r.thinking, r.atContext, r.coding, r.local = pc.core, pc.thinking, pc.atContext, pc.coding, pc.local
	r.rate, r.memBytes = pc.passRate, pc.memBytes
	switch {
	case pc.local && pc.decodeTPS > 0:
		r.speed = pc.decodeTPS
	case pc.local && pc.outputTPS > 0:
		r.speed = pc.outputTPS
	case pc.estimatedTPS > 0:
		r.speed = pc.estimatedTPS
	case pc.decodeTPS > 0:
		r.speed = pc.decodeTPS
	default:
		r.speed = pc.outputTPS
	}
	r.qualified = r.rate+paretoEpsilon >= qualityFloor && r.speed > 0
	return r
}

func (r candidateRank) betterForIntent(other candidateRank, intent string) int {
	a, b := r.candidate, other.candidate
	if d := cmp.Or(
		prefer(r.eligible(), other.eligible()),
		prefer(r.execTier >= 2, other.execTier >= 2),
		prefer(r.onFrontier, other.onFrontier),
		prefer(r.atContext, other.atContext),
		prefer(r.coding, other.coding),
		prefer(r.core, other.core),
		prefer(r.qualified, other.qualified),
		prefer(r.thinking, other.thinking),
		prefer(r.measured, other.measured),
		prefer(r.local, other.local),
	); d != 0 {
		return d
	}
	if r.measured {
		if intent == "fast" {
			if d := cmp.Or(
				cmp.Compare(other.speed, r.speed),
				cmp.Compare(other.rate, r.rate),
				cmp.Compare(paretoMemKey(r.memBytes), paretoMemKey(other.memBytes)),
			); d != 0 {
				return d
			}
		} else {
			if d := cmp.Or(
				cmp.Compare(other.rate, r.rate),
				cmp.Compare(other.speed, r.speed),
				cmp.Compare(paretoMemKey(r.memBytes), paretoMemKey(other.memBytes)),
			); d != 0 {
				return d
			}
		}
	}
	quality := cmp.Compare(b.QualityRank, a.QualityRank)
	fit := cmp.Compare(fitRank(b.Fit.Level), fitRank(a.Fit.Level))
	ready := prefer(a.Ready, b.Ready)
	featured := cmp.Compare(b.FeaturedRank, a.FeaturedRank)
	if !r.measured {
		return cmp.Or(cmp.Compare(other.execTier, r.execTier), quality, fit, ready, featured)
	}
	return cmp.Or(fit, ready, cmp.Compare(paretoMemKey(r.memBytes), paretoMemKey(other.memBytes)), quality, featured)
}

func markCandidateFrontier(pool []candidateRank, intent string, qualityFloor float64) {
	var measured []paretoCandidate
	for i, r := range pool {
		pc, ok := buildParetoCandidate(i, "", "", 0, r.candidate, intent)
		if !ok {
			continue
		}
		measured = append(measured, pc)
	}
	if len(measured) == 0 {
		return
	}
	qualified, _ := selectQualifiedCohort(measured, intent, qualityFloor)
	resolved := resolveCohortSpeeds(qualified)
	for _, c := range resolved {
		pool[c.index].speed = c.speedTPS
	}
	for _, c := range paretoNonDominated(resolved) {
		pool[c.index].onFrontier = true
	}
}

func RankCandidates(candidates []Candidate, intent string) []int {
	return RankCandidatesWithFloor(candidates, intent, DefaultQualityFloor)
}

func RankCandidatesWithFloor(candidates []Candidate, intent string, qualityFloor float64) []int {
	floor := clampQualityFloor(qualityFloor)
	pool := make([]candidateRank, len(candidates))
	for i, c := range candidates {
		pool[i] = rankCandidate(i, c, intent, floor)
	}
	markCandidateFrontier(pool, intent, floor)
	slices.SortStableFunc(pool, func(a, b candidateRank) int {
		return a.betterForIntent(b, intent)
	})
	order := make([]int, len(pool))
	for i, r := range pool {
		order[i] = r.index
	}
	return order
}

func RankModels(families []RecommendedModel, intent string) []RecommendedModel {
	return RankModelsWithFloor(families, intent, DefaultQualityFloor)
}

func RankModelsWithFloor(families []RecommendedModel, intent string, qualityFloor float64) []RecommendedModel {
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
	for _, index := range RankCandidatesWithFloor(candidates, intent, qualityFloor) {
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
