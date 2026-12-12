package catalog

import (
	"cmp"
	"math"
	"slices"
)

const (
	DefaultSpeedFloorTPS = 20
	TieQuestions         = 2
	LongContext          = 65536
)

// Candidate is a single runnable combination. Callers supply a matching
// measurement, never a score inherited from a sibling model or another backend.
type Candidate struct {
	Fit           FitResult
	Evidence      *RawEvidence
	Ready         bool
	ReferenceOnly bool
	QualityRank   int
	FeaturedRank  int
}

func positive(v *float64) bool {
	return v != nil && *v > 0 && !math.IsInf(*v, 0)
}

func (ev *RawEvidence) speed(metric string) float64 {
	if ev == nil {
		return 0
	}
	if metric == "decode_tps" && positive(ev.DecodeTPS) {
		return *ev.DecodeTPS
	}
	if metric == "output_tps" && positive(ev.OutputTPS) {
		return *ev.OutputTPS
	}
	if ev.SpeedMetric != nil && *ev.SpeedMetric == metric && positive(ev.SpeedTPS) {
		return *ev.SpeedTPS
	}
	return 0
}

func (ev *RawEvidence) context() int64 {
	if ev == nil || ev.ContextSize == nil {
		return 0
	}
	return *ev.ContextSize
}

// Keep speed comparisons within one workload and device. Missing metric
// annotations are not grounds to compare two unlabeled numbers.
func (ev *RawEvidence) comparable(other *RawEvidence) bool {
	return ev != nil && other != nil &&
		ev.Suite == other.Suite && ev.BundleVersion == other.BundleVersion &&
		ev.ScorerVersion == other.ScorerVersion && ev.ReasoningMode == other.ReasoningMode &&
		ev.HardwareLabel == other.HardwareLabel && ev.context() == other.context() &&
		slices.Equal(ev.Backends, other.Backends)
}

type candidateRank struct {
	index                                        int
	candidate                                    Candidate
	measured, qualified, atContext, coding, core bool
	passed, total                                int
	rate                                         float64
}

func rankCandidate(i int, c Candidate, intent string) candidateRank {
	r := candidateRank{index: i, candidate: c}
	ev := c.Evidence
	if ev == nil || !positive(ev.SpeedTPS) {
		return r
	}
	r.measured = true
	r.atContext = intent == "long_context" && ev.context() == LongContext && !c.ReferenceOnly
	if !IsValidEvidenceEntry(*ev) {
		return r
	}
	r.passed, r.total = *ev.Passed, *ev.Total
	r.core = ev.Suite == "zh-core"
	if intent == "coding" && ev.hasCodingScore() {
		r.coding = true
		r.passed, r.total = *ev.CodingPassed, *ev.CodingTotal
	}
	r.rate = float64(r.passed) / float64(r.total)
	switch intent {
	case "quality", "coding", "long_context":
		r.qualified = true
	case "fast":
		r.qualified = r.rate >= .5
	default:
		// A tiny model can hit the speed floor even on CPU. Prefer a useful
		// answer, and fall back to quality if nothing clears both thresholds.
		r.qualified = r.rate >= .5 && !c.ReferenceOnly && *ev.SpeedTPS >= DefaultSpeedFloorTPS
	}
	return r
}

func (r candidateRank) eligible() bool {
	return r.candidate.Fit.Level != FitIncompatible
}

func prefer(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return -1
	}
	return 1
}

func (r candidateRank) betterBase(other candidateRank) int {
	a, b := r.candidate, other.candidate
	if d := cmp.Or(
		prefer(r.eligible(), other.eligible()),
		prefer(r.atContext, other.atContext),
		prefer(r.coding, other.coding),
		prefer(r.core, other.core),
		prefer(r.qualified, other.qualified),
		prefer(r.total > 0, other.total > 0),
		prefer(r.measured, other.measured),
		cmp.Compare(other.rate, r.rate),
	); d != 0 {
		return d
	}
	quality := cmp.Compare(b.QualityRank, a.QualityRank)
	fit := cmp.Compare(fitRank(b.Fit.Level), fitRank(a.Fit.Level))
	ready := prefer(a.Ready, b.Ready)
	featured := cmp.Compare(b.FeaturedRank, a.FeaturedRank)
	if !r.measured {
		return cmp.Or(quality, fit, ready, featured)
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

func (r candidateRank) comparable(best candidateRank) bool {
	return !r.candidate.ReferenceOnly && !best.candidate.ReferenceOnly &&
		r.eligible() == best.eligible() && r.qualified == best.qualified &&
		r.atContext == best.atContext && r.coding == best.coding && r.total == best.total &&
		r.candidate.Evidence.comparable(best.candidate.Evidence)
}

func (r candidateRank) inWindow(best candidateRank, intent string) bool {
	if !r.comparable(best) {
		return false
	}
	if intent == "long_context" {
		return best.atContext
	}
	if intent == "fast" && best.qualified {
		return true
	}
	if intent == "quality" || intent == "coding" || !best.qualified {
		return r.passed == best.passed
	}
	return r.passed >= best.passed-TieQuestions
}

// Use one metric for the entire window. A candidate that only reports a
// different metric cannot invalidate the anchor's peers.
func windowMetric(pool []candidateRank, intent string) string {
	top := pool[0]
	ev := top.candidate.Evidence
	if ev.speed("decode_tps") == 0 {
		return "output_tps"
	}
	if ev.speed("output_tps") > 0 {
		for _, r := range pool[1:] {
			e := r.candidate.Evidence
			if r.inWindow(top, intent) && e.speed("decode_tps") == 0 && e.speed("output_tps") > 0 {
				return "output_tps"
			}
		}
	}
	return "decode_tps"
}

func windowWinner(pool []candidateRank, intent string) int {
	top := pool[0]
	if !top.measured || top.candidate.ReferenceOnly || (intent == "long_context" && !top.atContext) {
		return 0
	}
	metric := windowMetric(pool, intent)
	speed := top.candidate.Evidence.speed(metric)
	if speed <= 0 {
		return 0
	}
	winner := 0
	for i, r := range pool[1:] {
		if !r.inWindow(top, intent) {
			continue
		}
		n := r.candidate.Evidence.speed(metric)
		if n > speed || n == speed && r.memory() < pool[winner].memory() {
			winner, speed = i+1, n
		}
	}
	return winner
}

// RankCandidates returns indices in preference order. Anchor each tie window
// to the highest remaining score. Pairwise "within two" is not transitive.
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

// RankModels ranks all variants together before grouping them for display.
// It returns private slices so a live launch check never edits a cached catalog.
func RankModels(families []RecommendedModel, intent string) []RecommendedModel {
	type position struct{ family, variant int }
	var positions []position
	var candidates []Candidate
	for i, fam := range families {
		for j, v := range fam.Variants {
			positions = append(positions, position{i, j})
			candidates = append(candidates, Candidate{Fit: v.Fit, Evidence: v.Evidence, Ready: v.Ready, ReferenceOnly: v.ReferenceOnly, QualityRank: v.QualityRank, FeaturedRank: fam.FeaturedRank})
		}
	}
	result := make([]RecommendedModel, 0, len(families))
	groups := make([]int, len(families))
	for _, index := range RankCandidates(candidates, intent) {
		pos := positions[index]
		fam := families[pos.family]
		v := fam.Variants[pos.variant]
		if groups[pos.family] == 0 {
			fam.BestVariant, fam.CurationTier = v, v.CurationTier
			fam.Variants = make([]RecommendedVariant, 0, len(fam.Variants))
			result = append(result, fam)
			groups[pos.family] = len(result)
		}
		dst := &result[groups[pos.family]-1]
		dst.Variants = append(dst.Variants, v)
	}
	return result
}
