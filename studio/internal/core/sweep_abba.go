package core

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/tuning"
)

const (
	SweepStageTiebreakWashout = "tiebreak_washout"
	SweepStageTiebreakABBA    = "tiebreak_abba"
	SweepTiebreakRunning      = "running"
	SweepTiebreakDone         = "done"
	SweepTiebreakInterrupted  = "interrupted"
	SweepTiebreakCancelled    = "cancelled"
	SweepReasonABBAConfirmed  = "abba_confirmed"
	SweepReasonABBALeaning    = "abba_leaning"
)

type SweepTiebreakHooks struct {
	Policy  *tuning.CloseWinnerPolicy
	Sampler platforms.HostThermalSampler
	Clock   *tuning.WashoutClock
}

type SweepTiebreakABBA struct {
	State           string                     `json:"state"`
	Stage           string                     `json:"stage,omitempty"`
	ItemAIndex      int                        `json:"item_a_index"`
	ItemBIndex      int                        `json:"item_b_index"`
	ActiveBlock     string                     `json:"active_block,omitempty"`
	ActiveItemIndex *int                       `json:"active_item_index,omitempty"`
	ActiveTaskID    string                     `json:"active_task_id,omitempty"`
	ActiveRunID     string                     `json:"active_run_id,omitempty"`
	CompletedBlocks int                        `json:"completed_blocks"`
	TotalBlocks     int                        `json:"total_blocks"`
	StartedAt       string                     `json:"started_at,omitempty"`
	FinishedAt      string                     `json:"finished_at,omitempty"`
	Error           *ApiError                  `json:"error,omitempty"`
	Result          *tuning.ABBATiebreakResult `json:"result,omitempty"`
}

func validSweepTiebreak(rec SweepRecord) bool {
	tb := rec.Tiebreak
	if tb == nil {
		return true
	}
	if !slices.Contains([]string{SweepTiebreakRunning, SweepTiebreakDone, SweepTiebreakInterrupted, SweepTiebreakCancelled}, tb.State) {
		return false
	}
	if tb.ItemAIndex == tb.ItemBIndex || tb.TotalBlocks < 0 || tb.CompletedBlocks < 0 {
		return false
	}
	_, okA := rec.ItemByIndex(tb.ItemAIndex)
	_, okB := rec.ItemByIndex(tb.ItemBIndex)
	return okA && okB
}

func sweepHasIncompleteTiebreak(rec SweepRecord) bool {
	return rec.Tiebreak != nil && rec.Tiebreak.State == SweepTiebreakRunning
}

func markSweepTiebreakInterrupted(rec *SweepRecord) {
	if rec != nil && rec.Tiebreak != nil && rec.Tiebreak.State == SweepTiebreakRunning {
		rec.Tiebreak.State = SweepTiebreakInterrupted
	}
}

func markSweepTiebreakCancelled(rec *SweepRecord) {
	if rec != nil && rec.Tiebreak != nil && rec.Tiebreak.State == SweepTiebreakRunning {
		rec.Tiebreak.State = SweepTiebreakCancelled
		rec.Tiebreak.FinishedAt = now()
	}
}

func (s *Service) runSweepWithTiebreak(ctx context.Context, rec *SweepRecord) {
	target, tbSess := s.sweepTargetFor(rec.NodeID), s.openSweepTiebreakSession(ctx, *rec)
	defer tbSess.close()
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
			if !target.Online() {
				rec.Items[i].Error, outcome = Err("node_offline"), sweepItemAbort
			} else if rec.Items[i].Error != nil && rec.Items[i].Error.Code == "dirty_service_requires_bound_recovery" {
				rec.Items[i].Status, rec.Items[i].Error = SweepItemPending, nil
				outcome = pick(ctx.Err() != nil, sweepItemCancelled, sweepItemAbort)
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
	s.refreshSweepPairedFlips(rec)
	switch s.runSweepABBATiebreak(ctx, target, rec, tbSess) {
	case sweepItemAbort:
		rec.State = SweepStateInterrupted
		s.persistSweep(rec)
		return
	case sweepItemCancelled:
		s.finishCancelledSweep(rec, len(rec.Items))
		return
	}
	rec.State = SweepStateCompleted
	rec.Recommendation = rec.EffectiveRecommendation()
	s.persistSweep(rec)
}

type sweepTiebreakSession struct {
	policy         tuning.CloseWinnerPolicy
	sampler        platforms.HostThermalSampler
	ownedSampler   platforms.HostThermalSampler
	clock          *tuning.WashoutClock
	initialThermal tuning.ThermalReading
}

func (sess *sweepTiebreakSession) close() {
	if sess != nil && sess.ownedSampler != nil {
		sess.ownedSampler.Close()
		sess.ownedSampler = nil
	}
}

func (s *Service) openSweepTiebreakSession(ctx context.Context, rec SweepRecord) *sweepTiebreakSession {
	pol := tuning.DefaultCloseWinnerPolicy()
	var hooks *SweepTiebreakHooks
	if s != nil {
		hooks = s.sweepTiebreakHooks
	}
	if hooks != nil && hooks.Policy != nil {
		pol = *hooks.Policy
	}
	if rec.DisableTiebreakABBA {
		pol.Enabled = false
	}
	pol = tuning.NormalizeCloseWinnerPolicy(pol)
	sess := &sweepTiebreakSession{policy: pol}
	if !pol.Enabled {
		return sess
	}
	if hooks != nil {
		sess.sampler, sess.clock = hooks.Sampler, hooks.Clock
	}
	if sess.sampler == nil && !pol.Washout.Disabled && isLocalNode(rec.NodeID) && (s == nil || s.sweepTarget == nil) {
		owned := platforms.NewHostThermalSampler()
		sess.ownedSampler, sess.sampler = owned, owned
	}
	if sess.sampler != nil {
		if r := sess.sampler.Sample(ctx); r.Available {
			sess.initialThermal = tuning.NewThermalReading(r.Source, r.SensorTemps, r.SensorFreqs)
		}
	}
	if sess.clock == nil && s != nil && s.sweepTarget != nil && sess.sampler == nil {
		cur := time.Now().UTC()
		sess.clock = &tuning.WashoutClock{
			Now: func() time.Time { return cur },
			Sleep: func(wctx context.Context, d time.Duration) error {
				if wctx != nil && wctx.Err() != nil {
					return wctx.Err()
				}
				cur = cur.Add(d)
				return nil
			},
		}
	}
	return sess
}

func sameSweepItemRuntimeConfig(a, b SweepItem) bool {
	eqInt := func(x, y *int) bool { return (x == nil) == (y == nil) && (x == nil || *x == *y) }
	ra, rb := a.Request, b.Request
	return ra.Engine == rb.Engine && ra.Model == rb.Model && ra.ContextSize == rb.ContextSize &&
		eqInt(ra.GPULayers, rb.GPULayers) && eqInt(ra.Threads, rb.Threads) && slices.Equal(ra.ExtraArgs, rb.ExtraArgs)
}

func selectSweepCloseWinnerPair(rec SweepRecord, pol tuning.CloseWinnerPolicy) (aIdx, bIdx int, metric string, speedA, speedB float64, ok bool) {
	if !pol.Enabled || !rec.CanRecommend() || rec.DisableTiebreakABBA {
		return 0, 0, "", 0, 0, false
	}
	metric = SweepSpeedMetricFor(rec.Items)
	lossless, lossy, _, _ := partitionSweepEntries(rec.Items, rec.SpeedFloorTPS, metric, nil)
	pool := lossless
	if len(pool) == 0 {
		pool = lossy
	}
	if len(pool) < 2 {
		return 0, 0, "", 0, 0, false
	}
	i1, _ := pickBestEntry(pool)
	e1 := pool[i1]
	itemA, okA := rec.ItemByIndex(e1.index)
	if !okA {
		return 0, 0, "", 0, 0, false
	}
	rem := make([]sweepRankEntry, 0, len(pool)-1)
	for j, e := range pool {
		if j == i1 {
			continue
		}
		if itemB, exists := rec.ItemByIndex(e.index); exists && !sameSweepItemRuntimeConfig(itemA, itemB) {
			rem = append(rem, e)
		}
	}
	if len(rem) == 0 {
		return 0, 0, "", 0, 0, false
	}
	i2, _ := pickBestEntry(rem)
	e2 := rem[i2]
	itemB, okB := rec.ItemByIndex(e2.index)
	if !okB {
		return 0, 0, "", 0, 0, false
	}
	candA := tuning.CloseWinnerCandidate{
		ID: strconv.Itoa(e1.index), Passed: ptr(e1.passed), SpeedTPS: e1.speed,
		Lossy: e1.lossy, NoiseStatus: itemA.NoiseStatus, ParamMismatch: itemA.ParamMismatchCount,
	}
	candB := tuning.CloseWinnerCandidate{
		ID: strconv.Itoa(e2.index), Passed: ptr(e2.passed), SpeedTPS: e2.speed,
		Lossy: e2.lossy, NoiseStatus: itemB.NoiseStatus, ParamMismatch: itemB.ParamMismatchCount,
	}
	if !tuning.IsCloseTopTwo(candA, candB, pol) {
		return 0, 0, "", 0, 0, false
	}
	return e1.index, e2.index, metric, e1.speed, e2.speed, true
}

func (s *Service) runSweepABBATiebreak(ctx context.Context, target sweepTarget, rec *SweepRecord, sess *sweepTiebreakSession) sweepItemOutcome {
	if rec == nil || sess == nil || !sess.policy.Enabled {
		return sweepItemNext
	}
	if rec.Tiebreak != nil && rec.Tiebreak.State == SweepTiebreakDone && rec.Tiebreak.Result != nil {
		return sweepItemNext
	}
	aIdx, bIdx, metric, speedA, speedB, ok := selectSweepCloseWinnerPair(*rec, sess.policy)
	if !ok {
		return sweepItemNext
	}
	itemA, okA := rec.ItemByIndex(aIdx)
	itemB, okB := rec.ItemByIndex(bIdx)
	if !okA || !okB {
		return sweepItemNext
	}
	rec.Tiebreak = &SweepTiebreakABBA{
		State: SweepTiebreakRunning, Stage: SweepStageTiebreakWashout,
		ItemAIndex: aIdx, ItemBIndex: bIdx, TotalBlocks: 4, StartedAt: now(),
	}
	if !s.persistSweep(rec) {
		return sweepItemAbort
	}

	res, err := tuning.RunABBATiebreak(ctx, tuning.ABBATiebreakRequest{
		CandidateAID: strconv.Itoa(aIdx), CandidateBID: strconv.Itoa(bIdx),
		SpeedMetric: metric, InitialSpeedA: &speedA, InitialSpeedB: &speedB,
		Policy: sess.policy, Sampler: sess.sampler, InitialThermal: sess.initialThermal, Clock: sess.clock,
		OnEvent: func(stage, block, _ string) {
			activeIdx := aIdx
			if strings.Contains(block, "_b_") {
				activeIdx = bIdx
			}
			rec.Tiebreak.Stage = pickStr(stage == "washout", SweepStageTiebreakWashout, SweepStageTiebreakABBA)
			rec.Tiebreak.ActiveBlock = block
			rec.Tiebreak.ActiveItemIndex = ptr(activeIdx)
			rec.Tiebreak.ActiveTaskID, rec.Tiebreak.ActiveRunID = "", ""
			_ = s.persistSweep(rec)
		},
		RunBlock: func(bctx context.Context, sp tuning.ABBATiebreakBlockSpec) (tuning.ABBATiebreakBlockObservation, error) {
			it := itemA
			if sp.Side == "b" {
				it = itemB
			}
			return s.runSweepTiebreakBlock(bctx, target, rec, it, metric)
		},
	})
	if err != nil {
		var outErr *sweepTiebreakOutcomeErr
		if errors.As(err, &outErr) {
			if outErr.outcome == sweepItemCancelled {
				return sweepItemCancelled
			}
			if outErr.outcome == sweepItemAbort {
				markSweepTiebreakInterrupted(rec)
				return sweepItemAbort
			}
			rec.Tiebreak.State, rec.Tiebreak.Error, rec.Tiebreak.FinishedAt = SweepTiebreakDone, outErr.apiErr, now()
			rec.Tiebreak.Stage, rec.Tiebreak.ActiveBlock, rec.Tiebreak.ActiveItemIndex = "", "", nil
			rec.Tiebreak.ActiveTaskID, rec.Tiebreak.ActiveRunID = "", ""
			code := "tiebreak_block_failed"
			if outErr.apiErr != nil && strings.TrimSpace(outErr.apiErr.Code) != "" {
				code = outErr.apiErr.Code
			}
			rec.Tiebreak.Result = &tuning.ABBATiebreakResult{
				Status: tuning.TiebreakStatusFailed, CandidateAID: strconv.Itoa(aIdx), CandidateBID: strconv.Itoa(bIdx),
				SpeedMetric: metric, NoiseBandPct: sess.policy.NoiseBandPct,
				Verdict: tuning.VerdictLeaning, Reasons: []string{code}, Noise: tuning.NoiseAssessment{Status: tuning.NoiseClean},
				StartedAt: rec.Tiebreak.StartedAt, FinishedAt: rec.Tiebreak.FinishedAt,
			}
			return pick(s.persistSweep(rec), sweepItemNext, sweepItemAbort)
		}
		if ctx.Err() != nil {
			return sweepItemCancelled
		}
		markSweepTiebreakInterrupted(rec)
		return sweepItemAbort
	}

	rec.Tiebreak.State, rec.Tiebreak.Stage, rec.Tiebreak.ActiveBlock = SweepTiebreakDone, "", ""
	rec.Tiebreak.ActiveItemIndex, rec.Tiebreak.ActiveTaskID, rec.Tiebreak.ActiveRunID = nil, "", ""
	rec.Tiebreak.CompletedBlocks, rec.Tiebreak.FinishedAt, rec.Tiebreak.Error, rec.Tiebreak.Result = 4, now(), nil, &res
	return pick(s.persistSweep(rec), sweepItemNext, sweepItemAbort)
}

func applySweepTiebreakRecommendation(rec SweepRecord, out *SweepRecommendation) *SweepRecommendation {
	tb := rec.Tiebreak
	if out == nil || out.Index == nil || tb == nil || tb.State != SweepTiebreakDone || tb.Result == nil {
		return out
	}
	if *out.Index != tb.ItemAIndex && *out.Index != tb.ItemBIndex {
		return out
	}
	if tb.Result.Status == tuning.TiebreakStatusConfirmed {
		switch tb.Result.WinnerSide {
		case "a":
			out.Index, out.Reason = ptr(tb.ItemAIndex), SweepReasonABBAConfirmed
		case "b":
			out.Index, out.Reason = ptr(tb.ItemBIndex), SweepReasonABBAConfirmed
		}
		return out
	}
	out.Reason = SweepReasonABBALeaning
	return out
}

func applySweepTiebreakPreferenceRanking(rec SweepRecord, res *SweepPreferenceRanking) {
	tb := rec.Tiebreak
	if res == nil || len(res.Qualified) < 2 || tb == nil || tb.State != SweepTiebreakDone || tb.Result == nil {
		return
	}
	top0, top1 := res.Qualified[0], res.Qualified[1]
	if !((top0 == tb.ItemAIndex && top1 == tb.ItemBIndex) || (top0 == tb.ItemBIndex && top1 == tb.ItemAIndex)) {
		return
	}
	metric := cmp.Or(res.SpeedMetric, SweepDisplayMetric(rec))
	if tb.Result.Status == tuning.TiebreakStatusConfirmed && (tb.Result.WinnerSide == "a" || tb.Result.WinnerSide == "b") {
		winIdx, ruIdx := tb.ItemAIndex, tb.ItemBIndex
		if tb.Result.WinnerSide == "b" {
			winIdx, ruIdx = tb.ItemBIndex, tb.ItemAIndex
		}
		res.Qualified[0], res.Qualified[1] = winIdx, ruIdx
		if eWin, ok1 := sweepEntryByIdx(rec, winIdx, metric); ok1 {
			if eRu, ok2 := sweepEntryByIdx(rec, ruIdx, metric); ok2 {
				res.Explanation = buildSweepExplanation(SweepPrefRecommended, metric, SweepReasonABBAConfirmed, []sweepRankEntry{eWin, eRu})
			}
		}
		res.Explanation.Tiebreak = tb
		return
	}
	if eWin, ok1 := sweepEntryByIdx(rec, top0, metric); ok1 {
		if eRu, ok2 := sweepEntryByIdx(rec, top1, metric); ok2 {
			res.Explanation = buildSweepExplanation(SweepPrefRecommended, metric, SweepReasonABBALeaning, []sweepRankEntry{eWin, eRu})
		}
	}
	res.Explanation.Tiebreak = tb
}
