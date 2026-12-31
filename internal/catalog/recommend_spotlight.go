package catalog

import (
	"math"
	"slices"
)

func BuildSpotlight(families []RecommendedModel) Spotlight {
	eligible := make([]RecommendedModel, 0, len(families))
	knownIDs, baseLookup := buildRecommendedBaseModelLookup(families)
	for _, fam := range families {
		if fam.BestVariant.Fit.Level != FitIncompatible {
			eligible = append(eligible, fam)
		}
	}
	if len(eligible) == 0 {
		return Spotlight{SidePicks: []SpotlightPick{}}
	}
	used := map[string]bool{eligible[0].ID: true}
	usedGroups := map[string]bool{spotlightBaseGroup(eligible[0], knownIDs, baseLookup): true}
	primary := SpotlightPick{Role: "primary", FamilyID: eligible[0].ID, ArtifactID: eligible[0].BestVariant.ID}
	sidePicks := make([]SpotlightPick, 0, 3)
	addPick := func(role string, fam RecommendedModel) {
		used[fam.ID] = true
		usedGroups[spotlightBaseGroup(fam, knownIDs, baseLookup)] = true
		sidePicks = append(sidePicks, SpotlightPick{Role: role, FamilyID: fam.ID, ArtifactID: fam.BestVariant.ID})
	}
	pickBestBy := func(role string, pred func(RecommendedModel) bool, score func(RecommendedModel) float64) {
		bestIdx := -1
		bestVal := math.Inf(-1)
		for i, fam := range eligible {
			if used[fam.ID] || usedGroups[spotlightBaseGroup(fam, knownIDs, baseLookup)] || !pred(fam) {
				continue
			}
			val := score(fam)
			if bestIdx < 0 || val > bestVal {
				bestIdx, bestVal = i, val
			}
		}
		if bestIdx >= 0 {
			addPick(role, eligible[bestIdx])
		}
	}
	pickBestBy("coding", func(f RecommendedModel) bool {
		return slices.Contains(f.Intents, "coding") || f.BestVariant.Evidence.hasCodingScore()
	}, func(f RecommendedModel) float64 {
		r := rankCandidate(0, variantToCandidate(f, f.BestVariant), "coding")
		bonus := 0.0
		if r.coding {
			bonus += 10.0
		}
		if r.measured {
			bonus += 5.0
		}
		return bonus + float64(r.execTier)*2.0 + r.effQuality
	})
	pickBestBy("fast", func(f RecommendedModel) bool {
		return slices.Contains(f.Intents, "fast")
	}, func(f RecommendedModel) float64 {
		c := variantToCandidate(f, f.BestVariant)
		r := rankCandidate(0, c, "fast")
		bonus := 0.0
		if r.qualified {
			bonus += 1000.0
		}
		if r.thinking && r.rate >= 0.35 {
			bonus += 200.0
		}
		if r.measured && r.rate < 0.25 {
			bonus -= 600.0
		}
		if c.Traits.TotalParamsB > 0 && c.Traits.TotalParamsB < 0.5 {
			bonus -= 300.0
		}
		speedPart := math.Log1p(max(0.0, r.effTPS)) * 32.0
		qualityPart := r.effQuality * 80.0
		if !r.measured {
			qualityPart = float64(c.QualityRank) * 0.45
		}
		return bonus + float64(r.execTier)*100.0 + speedPart + qualityPart
	})
	pickBestBy("stretch", func(f RecommendedModel) bool {
		return f.BestVariant.Fit.Level == FitHybrid || slices.Contains(f.Intents, "quality")
	}, func(f RecommendedModel) float64 {
		v := f.BestVariant
		c := variantToCandidate(f, v)
		r := rankCandidate(0, c, "quality")
		bonus := 0.0
		if v.Fit.Level == FitHybrid {
			bonus += 2.0
		}
		if r.measured {
			bonus += 3.0
		}
		return bonus + math.Log1p(c.Traits.TotalParamsB)*0.5 + r.effQuality*4.0 + float64(r.execTier)*0.5
	})
	for _, fam := range eligible {
		if len(sidePicks) >= 3 {
			break
		}
		if !used[fam.ID] && !usedGroups[spotlightBaseGroup(fam, knownIDs, baseLookup)] {
			addPick("balanced", fam)
		}
	}
	return Spotlight{Primary: &primary, SidePicks: sidePicks}
}
