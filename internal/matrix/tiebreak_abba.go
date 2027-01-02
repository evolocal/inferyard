package matrix

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"inferyard/internal/platforms"
	"inferyard/internal/tuning"
)

type matrixTiebreakSession struct {
	policy          tuning.CloseWinnerPolicy
	scope           string
	explicitWashout bool
	sampler         platforms.HostThermalSampler
	ownedSampler    platforms.HostThermalSampler
	initialThermal  tuning.ThermalReading
}

func (s *matrixTiebreakSession) close() {
	if s != nil && s.ownedSampler != nil {
		s.ownedSampler.Close()
		s.ownedSampler = nil
	}
}

func loadMatrixStateMaps(doc map[string]any, st *matrixState) {
	for k, v := range asMap(doc["smoke"]) {
		if m := asMap(v); m != nil {
			st.Smoke[k] = m
		}
	}
	for k, v := range asMap(doc["tiebreaks"]) {
		if m := asMap(v); m != nil {
			st.Tiebreaks[k] = m
		}
	}
	for k, v := range asMap(doc["ledger_recorded"]) {
		if asBool(v) {
			st.LedgerRecorded[k] = true
		}
	}
}

func admitMatrixTrial(ctx context.Context, trial Trial, deps MatrixDeps, keptOnly bool) error {
	probes := DefaultProbes()
	if deps.Probes != nil {
		probes = deps.Probes.withDefaults()
	}
	if keptOnly {
		if probes.HostDirty(ctx) {
			logMatrix(deps.Stderr, fmt.Sprintf("preflight blocked before %s: host_lock_dirty", trial.TrialID))
			return &MatrixBlockedError{Reason: "host_lock_dirty"}
		}
		return nil
	}
	settle := defaultPreflightSettle
	if deps.SettleDuration != nil {
		settle = *deps.SettleDuration
	}
	reason, err := Admit(ctx, trial.Preflight, probes, defaultPreflightAttempts, settle)
	if err != nil {
		return err
	}
	if reason != "" {
		logMatrix(deps.Stderr, fmt.Sprintf("preflight blocked before %s: %s", trial.TrialID, reason))
		return &MatrixBlockedError{Reason: reason}
	}
	return nil
}

func resolveMatrixTiebreakPolicy(plan map[string]any) (tuning.CloseWinnerPolicy, string, bool) {
	pol := tuning.DefaultCloseWinnerPolicy()
	scope := "cohort"
	if isAgentBenchSuite(asString(plan["suite"])) {
		pol.Enabled = false
	}
	cfg := asMap(plan["tiebreak_abba"])
	if cfg == nil {
		return tuning.NormalizeCloseWinnerPolicy(pol), scope, false
	}
	if v, ok := cfg["enabled"].(bool); ok {
		pol.Enabled = v
	}
	if v, ok := asFloat64(cfg["noise_band_pct"]); ok {
		pol.NoiseBandPct = v
	}
	if v, ok := optionalInt64(cfg["quality_tie_tolerance"]); ok {
		pol.QualityTieTolerance = v
	}
	if v, ok := asFloat64(cfg["drift_tol_p10"]); ok {
		pol.DriftTolP10 = v
	}
	if sc := strings.TrimSpace(asString(cfg["scope"])); sc == "group" || sc == "cohort" {
		scope = sc
	}
	explicitWashout := false
	if w := asMap(cfg["washout"]); w != nil {
		explicitWashout = true
		applyMatrixWashoutOverrides(&pol.Washout, w)
	}
	return tuning.NormalizeCloseWinnerPolicy(pol), scope, explicitWashout
}

func applyMatrixWashoutOverrides(dst *tuning.WashoutPolicy, w map[string]any) {
	if v, ok := w["disabled"].(bool); ok {
		dst.Disabled = v
	}
	floatFields := []struct {
		key string
		ptr *float64
	}{
		{"min_seconds", &dst.MinSeconds},
		{"max_seconds", &dst.MaxSeconds},
		{"poll_interval_seconds", &dst.PollIntervalSeconds},
		{"temp_tolerance_c", &dst.TempToleranceC},
		{"freq_drop_tolerance_pct", &dst.FreqDropTolerancePct},
	}
	for _, f := range floatFields {
		if v, ok := asFloat64(w[f.key]); ok {
			*f.ptr = v
		}
	}
}

func openMatrixTiebreakSession(ctx context.Context, plan map[string]any, deps MatrixDeps) *matrixTiebreakSession {
	pol, scope, explicitWashout := resolveMatrixTiebreakPolicy(plan)
	sess := &matrixTiebreakSession{policy: pol, scope: scope, explicitWashout: explicitWashout}
	if !pol.Enabled || pol.Washout.Disabled {
		return sess
	}
	if deps.ThermalSampler != nil {
		sess.sampler = deps.ThermalSampler
	} else if deps.RunTrial == nil {
		owned := platforms.NewHostThermalSampler()
		sess.ownedSampler, sess.sampler = owned, owned
	}
	if sess.sampler != nil {
		if r := sess.sampler.Sample(ctx); r.Available {
			sess.initialThermal = tuning.NewThermalReading(r.Source, r.SensorTemps, r.SensorFreqs)
		}
	}
	return sess
}

type matrixClosePair struct {
	cohortKey, slug, group, model, speedMetric string
	contextSize                                *int64
	trialA, trialB                             Trial
	speedA, speedB                             float64
}

type matrixCohortCandidate struct {
	trialIdx      int
	trial         Trial
	passed        *int64
	speed         float64
	peakRSS       float64
	hasRSS, lossy bool
	noise         string
	mismatch      int
}

func detectMatrixCloseWinnerPairs(trials []Trial, records []map[string]any, scope string, pol tuning.CloseWinnerPolicy) []matrixClosePair {
	if !pol.Enabled || len(trials) < 2 || len(trials) != len(records) {
		return nil
	}
	type cohortBucket struct {
		key, group, model string
		contextSize       *int64
		idxs              []int
	}
	byKey := map[string]*cohortBucket{}
	var ordered []*cohortBucket
	for i, tr := range trials {
		rec := records[i]
		if asString(rec["status"]) != "done" || asBool(rec["below_speed_floor"]) {
			continue
		}
		var key, model string
		var ctxPtr *int64
		if scope == "group" {
			key = tr.Group
		} else {
			c := int64(tr.ContextSize)
			ctxPtr, model = &c, tr.Model.Name
			key = fmt.Sprintf("%s::%s::%d", tr.Group, tr.Model.Name, tr.ContextSize)
		}
		b := byKey[key]
		if b == nil {
			b = &cohortBucket{key: key, group: tr.Group, model: model, contextSize: ctxPtr}
			byKey[key] = b
			ordered = append(ordered, b)
		}
		b.idxs = append(b.idxs, i)
	}

	var pairs []matrixClosePair
	for ci, b := range ordered {
		if len(b.idxs) < 2 {
			continue
		}
		metric := matrixCohortSpeedMetric(b.idxs, records)
		if metric == "" {
			continue
		}
		var lossless, lossy []matrixCohortCandidate
		for _, idx := range b.idxs {
			rec := records[idx]
			if optionalInt64Val(rec["startup_params_mismatch_count"]) > 0 || asString(rec["noise_status"]) == tuning.NoisePaused {
				continue
			}
			passed := optionalInt64Ptr(rec["passed"])
			if passed == nil {
				continue
			}
			sp, ok := asFloat64(rec[metric])
			if !ok || sp <= 0 {
				continue
			}
			rss, hasRSS := asFloat64(rec["peak_rss_bytes"])
			cand := matrixCohortCandidate{
				trialIdx: idx, trial: trials[idx], passed: passed,
				speed: sp, peakRSS: rss, hasRSS: hasRSS && rss >= 0,
				lossy: asBool(rec["lossy"]), noise: asString(rec["noise_status"]),
			}
			if cand.lossy {
				lossy = append(lossy, cand)
			} else {
				lossless = append(lossless, cand)
			}
		}
		pool := lossless
		if len(pool) == 0 {
			pool = lossy
		}
		if len(pool) < 2 {
			continue
		}
		top1, top2, ok := selectCloseCohortTopTwo(pool, pol)
		if !ok {
			continue
		}
		pairs = append(pairs, matrixClosePair{
			cohortKey: b.key, slug: fmt.Sprintf("cohort-%02d-%s", ci+1, sanitizeTiebreakSlug(b.group)),
			group: b.group, model: b.model, contextSize: b.contextSize, speedMetric: metric,
			trialA: top1.trial, trialB: top2.trial, speedA: top1.speed, speedB: top2.speed,
		})
	}
	return pairs
}

func matrixCohortSpeedMetric(idxs []int, records []map[string]any) string {
	allDecode, anyOutput := true, false
	for _, idx := range idxs {
		rec := records[idx]
		if v, ok := asFloat64(rec["decode_tokens_per_second"]); !ok || v <= 0 {
			allDecode = false
		}
		if v, ok := asFloat64(rec["output_tokens_per_second"]); ok && v > 0 {
			anyOutput = true
		}
	}
	if allDecode {
		return "decode_tokens_per_second"
	}
	if anyOutput {
		return "output_tokens_per_second"
	}
	return ""
}

func selectCloseCohortTopTwo(pool []matrixCohortCandidate, pol tuning.CloseWinnerPolicy) (matrixCohortCandidate, matrixCohortCandidate, bool) {
	pol = tuning.NormalizeCloseWinnerPolicy(pol)
	contenders := make([]matrixCohortCandidate, 0, len(pool))
	for _, c := range pool {
		if c.passed != nil {
			contenders = append(contenders, c)
		}
	}
	if len(contenders) < 2 {
		return matrixCohortCandidate{}, matrixCohortCandidate{}, false
	}
	maxPassed := *contenders[0].passed
	for _, c := range contenders[1:] {
		maxPassed = max(maxPassed, *c.passed)
	}
	filtered := make([]matrixCohortCandidate, 0, len(contenders))
	for _, c := range contenders {
		if *c.passed >= maxPassed-pol.QualityTieTolerance {
			filtered = append(filtered, c)
		}
	}
	contenders = filtered
	if len(contenders) < 2 {
		return matrixCohortCandidate{}, matrixCohortCandidate{}, false
	}
	slices.SortStableFunc(contenders, func(a, b matrixCohortCandidate) int {
		if c := cmp.Compare(b.speed, a.speed); c != 0 {
			return c
		}
		if a.hasRSS && b.hasRSS {
			if c := cmp.Compare(a.peakRSS, b.peakRSS); c != 0 {
				return c
			}
		}
		if a.passed != nil && b.passed != nil {
			if c := cmp.Compare(*b.passed, *a.passed); c != 0 {
				return c
			}
		}
		return cmp.Compare(a.trial.TrialID, b.trial.TrialID)
	})
	top1 := contenders[0]
	top2Idx := -1
	for i := 1; i < len(contenders); i++ {
		if !sameMatrixTrialRuntimeConfig(top1.trial, contenders[i].trial) {
			top2Idx = i
			break
		}
	}
	if top2Idx < 0 {
		return matrixCohortCandidate{}, matrixCohortCandidate{}, false
	}
	top2 := contenders[top2Idx]
	cA := tuning.CloseWinnerCandidate{ID: top1.trial.TrialID, Passed: top1.passed, SpeedTPS: top1.speed, Lossy: top1.lossy, NoiseStatus: top1.noise, ParamMismatch: top1.mismatch}
	cB := tuning.CloseWinnerCandidate{ID: top2.trial.TrialID, Passed: top2.passed, SpeedTPS: top2.speed, Lossy: top2.lossy, NoiseStatus: top2.noise, ParamMismatch: top2.mismatch}
	if !tuning.IsCloseTopTwo(cA, cB, pol) {
		return matrixCohortCandidate{}, matrixCohortCandidate{}, false
	}
	return top1, top2, true
}

func sameMatrixTrialRuntimeConfig(a, b Trial) bool {
	if a.Engine.Path != b.Engine.Path || a.Model.Path != b.Model.Path || a.ContextSize != b.ContextSize {
		return false
	}
	if (a.GPULayers == nil) != (b.GPULayers == nil) || (a.GPULayers != nil && *a.GPULayers != *b.GPULayers) {
		return false
	}
	return slices.Equal(a.ExtraArgs, b.ExtraArgs)
}

func runMatrixCloseWinnerTiebreaks(
	ctx context.Context,
	plan map[string]any,
	trials []Trial,
	records []map[string]any,
	outDir string,
	st *matrixState,
	ms *matrixStateStore,
	deps MatrixDeps,
	sess *matrixTiebreakSession,
) ([]map[string]any, string, error) {
	if sess == nil || !sess.policy.Enabled {
		return nil, "", nil
	}
	pairs := detectMatrixCloseWinnerPairs(trials, records, sess.scope, sess.policy)
	if len(pairs) == 0 {
		return nil, "", nil
	}
	suite := asString(plan["suite"])
	clk := resolveMatrixWashoutClock(deps, sess)
	results := make([]map[string]any, 0, len(pairs))
	for _, pair := range pairs {
		if existing := st.Tiebreaks[pair.cohortKey]; existing != nil && asString(existing["status"]) != "" && asString(existing["status"]) != tuning.TiebreakStatusFailed {
			results = append(results, existing)
			continue
		}
		if ctx != nil && ctx.Err() != nil {
			return nil, "", context.Canceled
		}
		logMatrix(deps.Stderr, fmt.Sprintf("tiebreak abba %s: %s vs %s (%.2f vs %.2f tok/s)", pair.cohortKey, pair.trialA.TrialID, pair.trialB.TrialID, pair.speedA, pair.speedB))
		res, err := tuning.RunABBATiebreak(ctx, tuning.ABBATiebreakRequest{
			CandidateAID: pair.trialA.TrialID, CandidateBID: pair.trialB.TrialID,
			SpeedMetric: pair.speedMetric, InitialSpeedA: &pair.speedA, InitialSpeedB: &pair.speedB,
			Policy: sess.policy, Sampler: sess.sampler, InitialThermal: sess.initialThermal, Clock: clk,
			OnEvent: func(stage, block, candID string) {
				if stage == "washout" {
					if deps.Executor != nil {
						deps.Executor.ReleaseKeptService(true)
					}
					logMatrix(deps.Stderr, fmt.Sprintf("tiebreak washout before %s (%s)", block, candID))
				} else {
					logMatrix(deps.Stderr, fmt.Sprintf("tiebreak block %s (%s)", block, candID))
				}
			},
			RunBlock: func(bctx context.Context, sp tuning.ABBATiebreakBlockSpec) (tuning.ABBATiebreakBlockObservation, error) {
				trial := pair.trialA
				if sp.Side == "b" {
					trial = pair.trialB
				}
				return executeMatrixTiebreakBlock(bctx, plan, suite, trial, outDir, pair.slug, sp.Block, pair.speedMetric, deps)
			},
		})
		if err != nil {
			if reason, ok := IsBlocked(err); ok {
				return results, reason, nil
			}
			if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
				return nil, "", context.Canceled
			}
			var blkErr *matrixTiebreakBlockErr
			if errors.As(err, &blkErr) {
				failedMap := buildFailedMatrixTiebreakMap(pair, sess.policy.NoiseBandPct, blkErr.reason, nowISO(deps.Now))
				st.Tiebreaks[pair.cohortKey] = failedMap
				if saveErr := ms.saveRunHeader(ctx, "running", st); saveErr != nil {
					return nil, "", saveErr
				}
				results = append(results, failedMap)
				continue
			}
			return nil, "", err
		}
		doc, convErr := matrixTiebreakToSummaryMap(pair, res)
		if convErr != nil {
			return nil, "", convErr
		}
		st.Tiebreaks[pair.cohortKey] = doc
		if saveErr := ms.saveRunHeader(ctx, "running", st); saveErr != nil {
			return nil, "", saveErr
		}
		results = append(results, doc)
	}
	return results, "", nil
}
