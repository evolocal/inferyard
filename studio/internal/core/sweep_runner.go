package core

import (
	"cmp"
	"context"
	"inferyard/internal/catalog"
	"log"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	SweepDefaultSpeedFloorTPS = catalog.DefaultSpeedFloorTPS
	sweepParamRound           = 2
	sweepStopTimeout          = 60 * time.Second
	sweepHardwareTimeout      = 2 * time.Minute
)

type SweepStartRequest struct {
	Base                  StandaloneStartRequest `json:"base"`
	Axes                  []SweepAxis            `json:"axes"`
	Combo                 *SweepComboRequest     `json:"combo,omitempty"`
	NodeID                string                 `json:"node_id,omitempty"`
	ReasoningMode         string                 `json:"reasoning_mode,omitempty"`
	SpeedFloorTPS         float64                `json:"speed_floor_tps"`
	StopRunningServices   bool                   `json:"stop_running_services"`
	ConfirmedStopServices []string               `json:"confirmed_stop_services,omitempty"`
}

func (s *Service) sweepTargetFor(nodeID string) sweepTarget {
	if s.sweepTarget != nil {
		return s.sweepTarget
	}
	if isLocalNode(nodeID) {
		return localSweepTarget{s: s}
	}
	return remoteSweepTarget{s: s, nodeID: nodeID}
}

func (s *Service) ActiveSweepID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeSweep
}

func (s *Service) resolveSweepReasoning(raw string) (string, *ApiError) {
	if raw = strings.TrimSpace(raw); raw == "" {
		return s.ReasoningMode(), nil
	}
	if mode, ok := ParseReasoningMode(raw); ok {
		return mode, nil
	}
	return "", Err("invalid_input")
}

func sweepItemsFromPlan(plan SweepPlan) ([]SweepItem, *ApiError) {
	items, pending := make([]SweepItem, 0, len(plan.Items)), 0
	for _, item := range plan.Items {
		si := SweepItem{SweepPlanItem: item, Round: sweepParamRound}
		annotateSweepItemArgs(plan.Family, &si)
		items = append(items, si)
		if item.Status == SweepItemPending {
			pending++
		}
	}
	if pending == 0 {
		return nil, Err("sweep_nothing_to_run")
	}
	return items, nil
}

func skipOpenSweepItems(rec *SweepRecord, from int, includeRunning, setFinished bool) {
	for j := from; j < len(rec.Items); j++ {
		if it := &rec.Items[j]; it.Status == SweepItemPending || (includeRunning && it.Status == SweepItemRunning) {
			it.Status = SweepItemSkipped
			if setFinished {
				it.FinishedAt = now()
			}
		}
	}
}

func (s *Service) StartSweep(ctx context.Context, req SweepStartRequest) (SweepRecord, *ApiError) {
	if ctx.Err() != nil {
		return SweepRecord{}, Err("cancelled")
	}
	if math.IsNaN(req.SpeedFloorTPS) || math.IsInf(req.SpeedFloorTPS, 0) || req.SpeedFloorTPS < 0 {
		return SweepRecord{}, Err("invalid_input")
	}
	req = clone(req)
	if req.SpeedFloorTPS == 0 {
		req.SpeedFloorTPS = SweepDefaultSpeedFloorTPS
	}
	mode, apiErr := s.resolveSweepReasoning(req.ReasoningMode)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	if _, _, apiErr := s.sweepsRootDir(); apiErr != nil {
		return SweepRecord{}, apiErr
	}
	nodeID := cmp.Or(strings.TrimSpace(req.NodeID), LocalNodeID)
	if !isLocalNode(nodeID) {
		if _, apiErr := s.onlineNode(nodeID); apiErr != nil {
			return SweepRecord{}, apiErr
		}
	}
	rec := SweepRecord{ID: uuid(), NodeID: nodeID, State: SweepStateRunning, CreatedAt: now(), Base: req.Base, Axes: req.Axes,
		Bundle: SweepBundle, ReasoningMode: mode, SpeedFloorTPS: req.SpeedFloorTPS}
	prep, apiErr := s.sweepPrepFor(req, &rec)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	claim, apiErr := s.claimSweepOn(rec.ID, nodeID, req.StopRunningServices, req.ConfirmedStopServices...)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	prepCtx, stopPrep := claim.prepareContext(ctx)
	defer stopPrep()
	out, apiErr := s.prepareSweep(prepCtx, claim, &rec, prep, req.StopRunningServices, req.ConfirmedStopServices)
	if apiErr != nil {
		s.abortClaim(claim)
		return SweepRecord{}, apiErr
	}
	if prepCtx.Err() != nil {
		skipOpenSweepItems(&rec, 0, false, false)
		s.dropPreparedSweep(claim, &rec, SweepStateCancelled)
		return SweepRecord{}, Err("cancelled")
	}
	s.launchSweep(claim, rec)
	return out, nil
}

func (s *Service) dropPreparedSweep(claim *sweepClaim, rec *SweepRecord, state string) {
	rec.State = state
	s.persistSweep(rec)
	s.abortClaim(claim)
}

func (s *Service) prepareSweep(ctx context.Context, claim *sweepClaim, rec *SweepRecord, prep sweepPrep, stopRunning bool, confirmedStop []string) (SweepRecord, *ApiError) {
	_, _, firstPlanErr := prep.plan()
	if firstPlanErr != nil && firstPlanErr.Code != "sweep_nothing_to_run" && firstPlanErr.Code != "sweep_too_large" {
		return SweepRecord{}, firstPlanErr
	}
	hwCtx, cancel := context.WithTimeout(ctx, 2*sweepHardwareTimeout)
	defer cancel()
	var firstHW SweepHardware
	var apiErr *ApiError
	if firstPlanErr == nil {
		firstHW, apiErr = s.captureSweepHardwareRecentOn(hwCtx, rec.NodeID, prep.engines)
	} else {
		firstHW, apiErr = s.captureSweepHardwareOn(hwCtx, rec.NodeID, prep.engines, time.Now())
	}
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	if _, _, apiErr := prep.plan(); apiErr != nil {
		return SweepRecord{}, apiErr
	}
	stoppedAt := time.Now()
	stoppedAny, apiErr := s.clearNodeForSweepChangedOn(ctx, rec.NodeID, claim.id, stopRunning, confirmedStop)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	if stoppedAny {
		if rec.Hardware, apiErr = s.captureSweepHardwareOn(hwCtx, rec.NodeID, prep.engines, stoppedAt); apiErr != nil {
			return SweepRecord{}, apiErr
		}
	} else {
		rec.Hardware = firstHW
	}
	if rec.Family, rec.Items, apiErr = prep.plan(); apiErr != nil {
		return SweepRecord{}, apiErr
	}
	if rec.IsCombo() {
		rec.Base = rec.Items[0].Request
	}
	if ctx.Err() != nil {
		return SweepRecord{}, Err("cancelled")
	}
	if apiErr := s.saveSweep(rec); apiErr != nil {
		return SweepRecord{}, apiErr
	}
	return clone(*rec), nil
}

func (s *Service) ContinueSweep(ctx context.Context, id string, stopRunning bool, confirmedStop ...string) (SweepRecord, *ApiError) {
	if ctx.Err() != nil {
		return SweepRecord{}, Err("cancelled")
	}
	rec, apiErr := s.LoadSweep(id)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	if rec.State != SweepStateInterrupted {
		return SweepRecord{}, Conflict("sweep_not_interrupted")
	}
	target := s.sweepTargetFor(rec.NodeID)
	for _, it := range rec.Items {
		if ctx.Err() != nil {
			return SweepRecord{}, Err("cancelled")
		}
		if it.Status != SweepItemPending && it.Status != SweepItemRunning {
			continue
		}
		if it.Status == SweepItemRunning && it.RunPath != "" {
			if complete, err := target.RunComplete(it.RunPath); err == nil && complete {
				continue
			}
		}
		if apiErr := validateStandaloneStartRequest(it.Request); apiErr != nil {
			return SweepRecord{}, apiErr
		}
		if HasForbiddenStandaloneExtraArgs(it.Request.ExtraArgs) {
			return SweepRecord{}, Err("invalid_input")
		}
		if apiErr := target.PreflightItem(it.Request); apiErr != nil {
			return SweepRecord{}, apiErr
		}
	}
	if ctx.Err() != nil {
		return SweepRecord{}, Err("cancelled")
	}
	if s.Closing() {
		return SweepRecord{}, Err("service_closing")
	}
	if s.ActiveSweepID() != "" {
		return SweepRecord{}, Conflict("sweep_active")
	}
	s.cancelOwnLeftoverRuns(target, rec)
	claim, apiErr := s.claimSweepOn(id, rec.NodeID, stopRunning, confirmedStop...)
	if apiErr != nil {
		return SweepRecord{}, apiErr
	}
	prepCtx, stopPrep := claim.prepareContext(ctx)
	defer stopPrep()
	fresh, loadErr := s.LoadSweep(id)
	if loadErr != nil {
		s.abortClaim(claim)
		return SweepRecord{}, loadErr
	}
	if fresh.State != SweepStateInterrupted && fresh.State != SweepStateRunning {
		s.abortClaim(claim)
		return SweepRecord{}, Conflict("sweep_not_interrupted")
	}
	rec = fresh
	if apiErr := s.clearNodeForSweepOn(prepCtx, rec.NodeID, id, stopRunning, confirmedStop); apiErr != nil {
		if apiErr.Code == "cancelled" || prepCtx.Err() != nil {
			s.cancelPreparedContinue(claim, &rec, ctx.Err() != nil, false)
			return SweepRecord{}, Err("cancelled")
		}
		s.abortClaim(claim)
		return SweepRecord{}, apiErr
	}
	if prepCtx.Err() != nil {
		s.cancelPreparedContinue(claim, &rec, ctx.Err() != nil, false)
		return SweepRecord{}, Err("cancelled")
	}
	rec.State = SweepStateRunning
	if apiErr := s.saveSweep(&rec); apiErr != nil {
		s.abortClaim(claim)
		return SweepRecord{}, apiErr
	}
	if prepCtx.Err() != nil {
		s.cancelPreparedContinue(claim, &rec, ctx.Err() != nil, true)
		return SweepRecord{}, Err("cancelled")
	}
	out := clone(rec)
	s.launchSweep(claim, rec)
	return out, nil
}

func (s *Service) cancelPreparedContinue(claim *sweepClaim, rec *SweepRecord, callerCancelled, savedRunning bool) {
	if s.sweepCancelledByUser() || (callerCancelled && s.ctx.Err() == nil) {
		skipOpenSweepItems(rec, 0, true, true)
		s.dropPreparedSweep(claim, rec, SweepStateCancelled)
		return
	}
	if savedRunning {
		s.dropPreparedSweep(claim, rec, SweepStateInterrupted)
		return
	}
	s.abortClaim(claim)
}

func (s *Service) CancelSweep(id string) *ApiError {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeSweep != id || s.sweepCancel == nil {
		return Err("not_found")
	}
	s.sweepUserCancelled = true
	s.sweepCancel()
	return nil
}

func (s *Service) launchSweep(c *sweepClaim, rec SweepRecord) {
	go func() {
		defer close(c.done)
		defer c.cancel()
		defer s.releaseSweep(rec.ID)
		s.runSweep(c.ctx, &rec)
	}()
}

func (s *Service) waitSweepDone() {
	s.mu.Lock()
	done := s.sweepDone
	s.mu.Unlock()
	if done != nil {
		<-done
	}
}

func sweepNotificationLabel(rec *SweepRecord) string {
	if rec == nil {
		return ""
	}
	if rec.Combo != nil {
		if len(rec.Combo.Models) == 1 {
			return strings.TrimSpace(rec.Combo.Models[0])
		}
		return ""
	}
	return strings.TrimSpace(rec.Base.Model)
}

func (s *Service) persistSweep(rec *SweepRecord) bool {
	if apiErr := s.saveSweep(rec); apiErr != nil {
		log.Printf("sweep %s: save failed: %s", rec.ID, apiErr.Code)
		return false
	}
	payload := map[string]any{"id": rec.ID, "state": rec.State}
	if label := sweepNotificationLabel(rec); label != "" {
		payload["label"] = label
	}
	_ = s.Bus.Publish("sweep.updated", payload)
	return true
}

func (s *Service) sweepCancelledByUser() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sweepUserCancelled
}

func (s *Service) runSweep(ctx context.Context, rec *SweepRecord) {
	target := s.sweepTargetFor(rec.NodeID)
	for i := 0; ; i++ {
		if ctx.Err() != nil {
			s.finishCancelledSweep(rec, i)
			return
		}
		if i == len(rec.Items) && !s.promoteSweep(target, rec) {
			break
		}
		if rec.Items[i].Status != SweepItemPending && rec.Items[i].Status != SweepItemRunning {
			continue
		}
		outcome := s.runSweepItem(ctx, target, rec, i)
		if outcome != sweepItemCancelled && rec.Items[i].Status == SweepItemFailed {
			switch {
			case !target.Online():
				rec.Items[i].Error, outcome = Err("node_offline"), sweepItemAbort
			case rec.Items[i].Error != nil && rec.Items[i].Error.Code == "dirty_service_requires_bound_recovery":
				rec.Items[i].Status, rec.Items[i].Error, outcome = SweepItemPending, nil, sweepItemAbort
				if ctx.Err() != nil {
					outcome = sweepItemCancelled
				}
			}
		}
		switch outcome {
		case sweepItemAbort:
			rec.State = SweepStateInterrupted
			s.persistSweep(rec)
			return
		case sweepItemCancelled:
			s.finishCancelledSweep(rec, i)
			return
		}
	}
	s.completeSweep(rec)
	s.persistSweep(rec)
}

func (rec SweepRecord) awaitingPromotion() bool {
	return rec.IsCombo() && rec.CanRecommend() && rec.Combo.PromotedAt == ""
}

func hasOpenSweepItems(rec *SweepRecord) bool {
	if rec.awaitingPromotion() {
		return true
	}
	for _, it := range rec.Items {
		if it.Status == SweepItemPending || it.Status == SweepItemRunning {
			return true
		}
	}
	return false
}

func (s *Service) finishCancelledSweep(rec *SweepRecord, from int) {
	if !s.sweepCancelledByUser() {
		if !hasOpenSweepItems(rec) {
			s.completeSweep(rec)
		}
		log.Printf("sweep %s: stopped by shutdown in state %s", rec.ID, rec.State)
		s.persistSweep(rec)
		return
	}
	skipOpenSweepItems(rec, from, true, true)
	rec.State = SweepStateCancelled
	s.persistSweep(rec)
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
