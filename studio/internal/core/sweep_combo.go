package core

import (
	"log"
	"slices"
)

func (rec SweepRecord) awaitingPromotion() bool {
	return rec.IsCombo() && rec.CanRecommend() && rec.Combo.PromotedAt == ""
}

func sameStartRequest(a, b StandaloneStartRequest) bool {
	eqInt := func(x, y *int) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	return a.Model == b.Model && a.Engine == b.Engine && a.ContextSize == b.ContextSize &&
		eqInt(a.GPULayers, b.GPULayers) && eqInt(a.Threads, b.Threads) && slices.Equal(a.ExtraArgs, b.ExtraArgs)
}

func (s *Service) promoteSweep(t sweepTarget, rec *SweepRecord) bool {
	if !rec.awaitingPromotion() {
		return false
	}
	c := rec.Combo
	c.PromotedSpeedMetric = SweepSpeedMetricFor(rec.Items)
	ranking := RankSweepItemsBy(rec.Items, rec.SpeedFloorTPS, c.PromotedSpeedMetric, func(it SweepItem) bool { return it.Round == sweepComboRound })
	c.Promoted, c.PromotedAt = SweepPromotion(ranking, c.PromoteK), now()
	next, added := 0, false
	for _, it := range rec.Items {
		next = max(next, it.Index+1)
	}
	for _, idx := range c.Promoted {
		parent, ok := rec.ItemByIndex(idx)
		axes := c.round2Axes(parent.Family)
		if !ok || len(axes) == 0 {
			continue
		}
		items, apiErr := t.PlanItems(parent.Request, axes)
		if apiErr != nil {
			log.Printf("sweep %s: round 2 plan for item %d failed: %s", rec.ID, idx, apiErr.Code)
			continue
		}
		for _, pi := range items {
			if sameStartRequest(pi.Request, parent.Request) {
				continue
			}
			pi.Index, pi.Family = next, parent.Family
			next++
			si := SweepItem{SweepPlanItem: pi, Round: sweepParamRound, Parent: ptr(idx)}
			annotateSweepItemArgs(pi.Family, &si)
			rec.Items = append(rec.Items, si)
			added = true
		}
	}
	s.persistSweep(rec)
	return added
}

type sweepPrep struct {
	engines []string
	plan    func() (family string, items []SweepItem, apiErr *ApiError)
}

func (s *Service) sweepPrepFor(req SweepStartRequest, rec *SweepRecord) (sweepPrep, *ApiError) {
	if req.Combo == nil {
		planReq := SweepPlanRequest{Base: req.Base, Axes: req.Axes}
		return sweepPrep{engines: []string{req.Base.Engine}, plan: func() (string, []SweepItem, *ApiError) {
			plan, apiErr := s.PlanSweepOn(rec.NodeID, planReq)
			if apiErr != nil {
				return "", nil, apiErr
			}
			items, apiErr := sweepItemsFromPlan(plan)
			return plan.Family, items, apiErr
		}}, nil
	}
	combo, apiErr := NormalizeSweepComboRequest(*req.Combo)
	if apiErr != nil {
		return sweepPrep{}, apiErr
	}
	rec.Mode, rec.Axes = SweepModeCombo, nil
	rec.Combo = &SweepCombo{Engines: combo.Engines, Models: combo.Models, ContextSize: combo.ContextSize,
		PromoteK: combo.PromoteK, TieQuestions: SweepTieQuestions, Round2Axes: combo.Round2Axes}
	return sweepPrep{engines: combo.Engines, plan: func() (string, []SweepItem, *ApiError) {
		plan, apiErr := s.PlanSweepCombosOn(rec.NodeID, combo)
		if apiErr != nil {
			return "", nil, apiErr
		}
		items := make([]SweepItem, 0, len(plan.Items))
		for _, it := range plan.Items {
			si := SweepItem{SweepPlanItem: it, Round: sweepComboRound}
			annotateSweepItemArgs(it.Family, &si)
			items = append(items, si)
		}
		return "", items, nil
	}}, nil
}
