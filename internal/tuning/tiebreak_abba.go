package tuning

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"inferyard/internal/platforms"
)

const (
	DefaultCloseWinnerQualityTolerance = int64(2)

	TiebreakStatusConfirmed    = "confirmed"
	TiebreakStatusInconclusive = "inconclusive"
	TiebreakStatusBlocked      = "blocked"
	TiebreakStatusFailed       = "failed"
)

type CloseWinnerPolicy struct {
	Enabled             bool          `json:"enabled"`
	NoiseBandPct        float64       `json:"noise_band_pct,omitempty"`
	QualityTieTolerance int64         `json:"quality_tie_tolerance,omitempty"`
	DriftTolP10         float64       `json:"drift_tol_p10,omitempty"`
	Washout             WashoutPolicy `json:"washout"`
}

func DefaultCloseWinnerPolicy() CloseWinnerPolicy {
	return CloseWinnerPolicy{
		Enabled: true, NoiseBandPct: DefaultNoiseBandPct, QualityTieTolerance: DefaultCloseWinnerQualityTolerance,
		DriftTolP10: DefaultDriftTolP10, Washout: DefaultWashoutPolicy("quick"),
	}
}

func NormalizeCloseWinnerPolicy(p CloseWinnerPolicy) CloseWinnerPolicy {
	p.NoiseBandPct = normalizeNoiseBandPct(p.NoiseBandPct)
	p.QualityTieTolerance = max(p.QualityTieTolerance, int64(0))
	if !isFinite(p.DriftTolP10) || p.DriftTolP10 <= 0 {
		p.DriftTolP10 = DefaultDriftTolP10
	}
	if p.Washout.Disabled {
		p.Washout.MinSeconds, p.Washout.MaxSeconds = 0, 0
	}
	p.Washout = normalizeWashoutPolicy(p.Washout)
	return p
}

type CloseWinnerCandidate struct {
	ID            string
	Passed        *int64
	SpeedTPS      float64
	Lossy         bool
	NoiseStatus   string
	ParamMismatch int
}

func IsCloseTopTwo(a, b CloseWinnerCandidate, policy CloseWinnerPolicy) bool {
	if !policy.Enabled {
		return false
	}
	pol := NormalizeCloseWinnerPolicy(policy)
	if strings.TrimSpace(a.ID) == "" || strings.TrimSpace(b.ID) == "" || a.ID == b.ID ||
		a.Passed == nil || b.Passed == nil ||
		a.Lossy != b.Lossy || a.ParamMismatch > 0 || b.ParamMismatch > 0 ||
		a.NoiseStatus == NoisePaused || b.NoiseStatus == NoisePaused ||
		!isFinite(a.SpeedTPS) || !isFinite(b.SpeedTPS) || a.SpeedTPS <= 0 || b.SpeedTPS <= 0 {
		return false
	}
	diff := *a.Passed - *b.Passed
	if diff < 0 {
		diff = -diff
	}
	if diff > pol.QualityTieTolerance {
		return false
	}
	return SpeedWithinNoiseBand(a.SpeedTPS, b.SpeedTPS, pol.NoiseBandPct)
}

type ABBATiebreakBlockSpec struct {
	Index                    int
	Block, Side, CandidateID string
}

type ABBATiebreakBlockObservation struct {
	RunID, RunPath, ReportPath string
	SpeedTPS, PeakMemory       *float64
	Passed, Total              *int64
	NoiseStatus                string
	NoiseReasons               []string
	ParamMismatch              int
	CaseSpeeds                 map[string]float64
	CaseQualities              map[string]string
}

type ABBATiebreakBlock struct {
	Block         string            `json:"block"`
	Side          string            `json:"side"`
	CandidateID   string            `json:"candidate_id"`
	RunID         string            `json:"run_id,omitempty"`
	RunPath       string            `json:"run_path,omitempty"`
	ReportPath    string            `json:"report_path,omitempty"`
	SpeedTPS      *float64          `json:"speed_tps,omitempty"`
	Passed        *int64            `json:"passed,omitempty"`
	Total         *int64            `json:"total,omitempty"`
	PeakMemory    *float64          `json:"peak_memory_bytes,omitempty"`
	NoiseStatus   string            `json:"noise_status,omitempty"`
	NoiseReasons  []string          `json:"noise_reasons,omitempty"`
	ParamMismatch int               `json:"param_mismatch_count,omitempty"`
	Thermal       *ABBAThermalBlock `json:"thermal,omitempty"`
}

type ABBATiebreakResult struct {
	Status          string              `json:"status"`
	CandidateAID    string              `json:"candidate_a_id"`
	CandidateBID    string              `json:"candidate_b_id"`
	SpeedMetric     string              `json:"speed_metric"`
	InitialDeltaPct *float64            `json:"initial_delta_pct,omitempty"`
	NoiseBandPct    float64             `json:"noise_band_pct"`
	WinnerSide      string              `json:"winner_side,omitempty"`
	WinnerID        string              `json:"winner_id,omitempty"`
	Flipped         bool                `json:"flipped,omitempty"`
	Verdict         string              `json:"verdict"`
	Reasons         []string            `json:"reasons,omitempty"`
	Noise           NoiseAssessment     `json:"noise"`
	PairedFlips     *PairedFlips        `json:"paired_flips,omitempty"`
	ABBA            ABBAResult          `json:"abba"`
	Blocks          []ABBATiebreakBlock `json:"blocks,omitempty"`
	StartedAt       string              `json:"started_at,omitempty"`
	FinishedAt      string              `json:"finished_at,omitempty"`
}

type ABBATiebreakRequest struct {
	CandidateAID, CandidateBID, SpeedMetric string
	InitialSpeedA, InitialSpeedB            *float64
	Policy                                  CloseWinnerPolicy
	Sampler                                 platforms.HostThermalSampler
	OwnSampler                              bool
	InitialThermal                          ThermalReading
	Clock                                   *WashoutClock
	Deadline                                time.Time
	OnEvent                                 func(stage, block, candidateID string)
	RunBlock                                func(ctx context.Context, spec ABBATiebreakBlockSpec) (ABBATiebreakBlockObservation, error)
}

func ABBATiebreakSchedule(candidateAID, candidateBID string) [4]ABBATiebreakBlockSpec {
	return [4]ABBATiebreakBlockSpec{
		{Index: 0, Block: "abba_a_1", Side: "a", CandidateID: candidateAID},
		{Index: 1, Block: "abba_b_1", Side: "b", CandidateID: candidateBID},
		{Index: 2, Block: "abba_b_2", Side: "b", CandidateID: candidateBID},
		{Index: 3, Block: "abba_a_2", Side: "a", CandidateID: candidateAID},
	}
}

func RunABBATiebreak(ctx context.Context, req ABBATiebreakRequest) (ABBATiebreakResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if req.RunBlock == nil {
		return ABBATiebreakResult{}, errors.New("abba tiebreak block runner is required")
	}
	pol := NormalizeCloseWinnerPolicy(req.Policy)
	clk := normalizeWashoutClock(req.Clock)
	startedUTC := clk.Now().UTC().Format(time.RFC3339Nano)

	activeSampler := req.Sampler
	if activeSampler == nil && req.OwnSampler && !pol.Washout.Disabled {
		owned := platforms.NewHostThermalSampler()
		defer owned.Close()
		activeSampler = owned
	}
	sample := func() ThermalReading {
		if activeSampler == nil {
			return ThermalReading{}
		}
		return thermalReadingFromPlatform(activeSampler.Sample(ctx))
	}

	specs := ABBATiebreakSchedule(req.CandidateAID, req.CandidateBID)
	var transitions []WashoutTransition
	refBaseline := req.InitialThermal
	if !refBaseline.Available {
		refBaseline = sample()
	}
	firstBlockStart := refBaseline
	if !pol.Washout.Disabled {
		if req.OnEvent != nil {
			req.OnEvent("washout", specs[0].Block, specs[0].CandidateID)
		}
		preTr, preEnd, trErr := RunWashoutTransition(ctx, "screen", specs[0].Block, refBaseline, pol.Washout, activeSampler, &clk, req.Deadline)
		if trErr != nil {
			return ABBATiebreakResult{}, trErr
		}
		transitions = append(transitions, preTr)
		if preEnd.Available {
			firstBlockStart = preEnd
			if preTr.Status != WashoutStatusTimedOut {
				refBaseline = preEnd
			}
		}
	}

	throttleThresh := max(pol.Washout.FreqDropTolerancePct*2.0, DefaultThermalThrottleFreqDropPct)
	thermalBlocks, blockStartReadings := make([]ABBAThermalBlock, len(specs)), make([]ThermalReading, len(specs))
	observations, blocks := make([]ABBATiebreakBlockObservation, len(specs)), make([]ABBATiebreakBlock, len(specs))

	for i, sp := range specs {
		startR := firstBlockStart
		if i > 0 {
			if pol.Washout.Disabled {
				startR = sample()
			} else {
				if req.OnEvent != nil {
					req.OnEvent("washout", sp.Block, sp.CandidateID)
				}
				tr, trEnd, trErr := RunWashoutTransition(ctx, specs[i-1].Block, sp.Block, refBaseline, pol.Washout, activeSampler, &clk, req.Deadline)
				if trErr != nil {
					return ABBATiebreakResult{}, trErr
				}
				transitions, startR = append(transitions, tr), trEnd
			}
		}
		if req.OnEvent != nil {
			req.OnEvent("block", sp.Block, sp.CandidateID)
		}
		blockStarted := clk.Now().UTC()
		obs, runErr := req.RunBlock(ctx, sp)
		if runErr != nil {
			return ABBATiebreakResult{}, runErr
		}
		blockFinished, endR := clk.Now().UTC(), sample()
		observations[i], blockStartReadings[i] = obs, startR

		var deltaRef *float64
		freqDrop := FreqDropPct(endR, startR)
		if i > 0 {
			deltaRef = ThermalDeltaC(startR, refBaseline)
			freqDrop = maxOptFloat(maxOptFloat(FreqDropPct(startR, refBaseline), FreqDropPct(endR, refBaseline)), freqDrop)
		} else if refBaseline.Available && startR.Available {
			deltaRef = ThermalDeltaC(startR, refBaseline)
			freqDrop = maxOptFloat(maxOptFloat(FreqDropPct(startR, refBaseline), FreqDropPct(endR, refBaseline)), freqDrop)
		}
		tb := ABBAThermalBlock{
			Block: sp.Block, Side: sp.Side, StartedUTC: blockStarted.Format(time.RFC3339Nano), FinishedUTC: blockFinished.Format(time.RFC3339Nano),
			Start: ThermalSnapshotFromReading(startR), End: ThermalSnapshotFromReading(endR),
			PeakTempC: maxOptFloat(startR.PeakTempC, endR.PeakTempC), MinFreqHz: minOptFloat(startR.MedianFreqHz, endR.MedianFreqHz),
			DeltaFromRefTempC: deltaRef, FreqDropFromRefPct: freqDrop, ThermalThrottled: isFinitePtr(freqDrop) && *freqDrop > throttleThresh,
		}
		thermalBlocks[i] = tb
		blocks[i] = ABBATiebreakBlock{
			Block: sp.Block, Side: sp.Side, CandidateID: sp.CandidateID,
			RunID: obs.RunID, RunPath: obs.RunPath, ReportPath: obs.ReportPath,
			SpeedTPS: cloneFloatPtr(obs.SpeedTPS), Passed: cloneInt64Ptr(obs.Passed), Total: cloneInt64Ptr(obs.Total),
			PeakMemory: cloneFloatPtr(obs.PeakMemory), NoiseStatus: strings.TrimSpace(obs.NoiseStatus),
			NoiseReasons: sortedUniqueStrings(obs.NoiseReasons), ParamMismatch: max(obs.ParamMismatch, 0), Thermal: &tb,
		}
	}

	var washoutSummary *ABBAWashoutSummary
	if pol.Washout.Disabled {
		washoutSummary = &ABBAWashoutSummary{Policy: pol.Washout, Blocks: slices.Clone(thermalBlocks), Status: WashoutStatusSkipped, Reasons: []string{"washout_disabled"}}
	} else {
		washoutSummary = SummarizeABBAWashout(pol.Washout, refBaseline, thermalBlocks, blockStartReadings, transitions)
		for i := range blocks {
			if i < len(washoutSummary.Blocks) {
				cp := washoutSummary.Blocks[i]
				blocks[i].Thermal = &cp
			}
		}
	}

	res := EvaluateABBATiebreak(req, pol, observations, blocks, washoutSummary)
	res.StartedAt, res.FinishedAt = startedUTC, clk.Now().UTC().Format(time.RFC3339Nano)
	return res, nil
}
