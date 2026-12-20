package community

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/timing"
)

var scoredCategories = map[string]bool{
	"instruction":    true,
	"extraction":     true,
	"qa":             true,
	"math":           true,
	"classification": true,
	"structured":     true,
	"os_windows":     true,
	"os_linux":       true,
	"os_macos":       true,
}

type layout2Run struct {
	RunID      string `json:"run_id"`
	TrialID    string `json:"trial_id"`
	Kind       string `json:"kind"`
	Relation   string `json:"relation"`
	Diagnostic bool   `json:"diagnostic"`
}

type layout2Plan struct {
	Trials []struct {
		TrialID    string `json:"trial_id"`
		WorkloadID string `json:"workload_id"`
	} `json:"trials"`
	Experiment struct {
		Workloads []struct {
			WorkloadID string `json:"workload_id"`
			Protocol   struct {
				Kind string `json:"kind"`
			} `json:"protocol"`
		} `json:"workloads"`
	} `json:"experiment"`
}

type layout2Selection struct {
	CaseIDs []string `json:"case_ids"`
}

type layout2Bundle struct {
	BundleID string `json:"bundle_id"`
	Version  string `json:"version"`
	Cases    []struct {
		CaseID   string `json:"case_id"`
		Category string `json:"category"`
	} `json:"cases"`
}

type reducedTimingRecord struct {
	Definition         string   `json:"definition"`
	Final              bool     `json:"final"`
	Speculative        bool     `json:"speculative"`
	MissingReason      string   `json:"missing_reason"`
	PredictedN         *int64   `json:"predicted_n"`
	DecodeSteps        *int64   `json:"decode_steps"`
	PredictedMS        *float64 `json:"predicted_ms"`
	PredictedPerSecond *float64 `json:"predicted_per_second"`
}

type reducedTerminal struct {
	ExecutionState   string `json:"execution_state"`
	TSendNS          *int64 `json:"t_send_ns"`
	TTerminalNS      *int64 `json:"t_terminal_ns"`
	CompletionTokens *int64 `json:"completion_tokens"`
	TokenSource      string `json:"token_source"`
	TokenScope       string `json:"token_scope"`
}

type reducedScore struct {
	QualityState string `json:"quality_state"`
}

type reducedRequest struct {
	CaseID         string
	Category       string
	ExecutionState string
	QualityState   string
	Terminal       *reducedTerminal
	Score          *reducedScore
	Timings        []reducedTimingRecord
}

func tryExtractFromEventsFallback(runDir string) (projectedRunFields, bool, error) {
	docs := readInputsDocumentsMap(runDir)
	if docs == nil {
		return projectedRunFields{}, false, nil
	}
	var run layout2Run
	var bundle layout2Bundle
	runRaw := unwrapDocumentPayload(docs["run"])
	bundleRaw := unwrapDocumentPayload(docs["bundle"])
	if len(runRaw) == 0 || len(bundleRaw) == 0 {
		return projectedRunFields{}, false, nil
	}
	if json.Unmarshal(runRaw, &run) != nil || json.Unmarshal(bundleRaw, &bundle) != nil || strings.TrimSpace(bundle.BundleID) == "" {
		return projectedRunFields{}, false, nil
	}
	if run.Diagnostic {
		return projectedRunFields{}, true, fmt.Errorf("diagnostic_run_not_eligible")
	}
	var plan layout2Plan
	if raw := unwrapDocumentPayload(docs["plan"]); len(raw) > 0 {
		_ = json.Unmarshal(raw, &plan)
	}
	var selection layout2Selection
	if raw := unwrapDocumentPayload(docs["selection"]); len(raw) > 0 {
		_ = json.Unmarshal(raw, &selection)
	}
	cfg := readFrozenConfig(runDir)
	isDuration := isDurationWorkload(plan, run.TrialID)
	caseCat := make(map[string]string, len(bundle.Cases))
	for _, c := range bundle.Cases {
		caseCat[c.CaseID] = c.Category
	}
	requests, stopped, truncated, err := reduceEventsFile(runDir, selection.CaseIDs, caseCat, isDuration)
	if err != nil {
		return projectedRunFields{}, true, err
	}
	envCPU, envMem, envGPU, envRAM, buildVerified := readFallbackObservations(runDir, cfg.Engine.Adapter, cfg.Engine.Release)
	qNum, qDen, qComplete, qCats := reduceFallbackQuality(run, requests, stopped, truncated, isDuration)
	in := StudioRunInput{
		Diagnostic:              run.Diagnostic,
		Model:                   cfg.Model.DisplayName,
		BundleLabel:             fmt.Sprintf("%s · %s", bundle.BundleID, bundle.Version),
		EngineAdapter:           cfg.Engine.Adapter,
		EngineFamily:            cfg.Engine.Family,
		EngineBackend:           cfg.Engine.Backend,
		MachineGPU:              envGPU,
		MachineCPU:              envCPU,
		MachineRAMLabel:         envRAM,
		MachineMemoryTotalBytes: envMem,
		DecodeTokensPerSecond:   reduceFallbackDecodeTPS(requests, buildVerified),
		OutputTokensPerSecond:   reduceFallbackOutputTPS(requests),
		QualityComplete:         qComplete,
		QualityNumerator:        qNum,
		QualityDenominator:      qDen,
		CategoryScores:          qCats,
	}
	in.SampledPeakRSSBytes, in.SampledPeakGPUBytes = reduceFallbackMemoryPeaks(runDir)
	in.LatencyP50Ms, in.LatencyP95Ms = reduceFallbackLatency(requests)
	fields, err := extractFromStudioRunInput(runDir, in)
	return fields, true, err
}

func isDurationWorkload(plan layout2Plan, trialID string) bool {
	workloadID := ""
	for _, t := range plan.Trials {
		if t.TrialID == trialID {
			workloadID = t.WorkloadID
			break
		}
	}
	for _, w := range plan.Experiment.Workloads {
		if w.WorkloadID == workloadID {
			return w.Protocol.Kind == "duration"
		}
	}
	return false
}

func reduceEventsFile(runDir string, selected []string, caseCat map[string]string, isDuration bool) ([]reducedRequest, string, bool, error) {
	lines, truncated, err := readJSONLLines(runDir, "events.jsonl")
	if err != nil {
		return nil, "", false, err
	}
	formal := map[int]string{}
	terminals := map[string]reducedTerminal{}
	scores := map[string]reducedScore{}
	timings := map[string][]reducedTimingRecord{}
	stopped := ""

	for _, line := range lines {
		var ev struct {
			EventType string          `json:"event_type"`
			Phase     string          `json:"phase"`
			RequestID *string         `json:"request_id"`
			Data      json.RawMessage `json:"data"`
		}
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		reqID := ""
		if ev.RequestID != nil {
			reqID = *ev.RequestID
		}
		switch ev.EventType {
		case "request_started":
			if ev.Phase == "formal" {
				var d struct {
					PlanIndex int `json:"plan_index"`
				}
				if json.Unmarshal(ev.Data, &d) == nil {
					formal[d.PlanIndex] = reqID
				}
			}
		case "engine_timings":
			var rec reducedTimingRecord
			if json.Unmarshal(ev.Data, &rec) == nil {
				timings[reqID] = append(timings[reqID], rec)
			}
		case "request_finished":
			var term reducedTerminal
			if json.Unmarshal(ev.Data, &term) == nil {
				terminals[reqID] = term
			}
		case "score":
			var sc reducedScore
			if json.Unmarshal(ev.Data, &sc) == nil {
				scores[reqID] = sc
			}
		case "run_stopped":
			var d struct {
				Reason string `json:"reason"`
			}
			if json.Unmarshal(ev.Data, &d) == nil {
				stopped = d.Reason
			}
		}
	}

	seq := selected
	if isDuration && len(selected) > 0 {
		seq = make([]string, len(formal))
		for i := range seq {
			seq[i] = selected[i%len(selected)]
		}
	}
	rows := make([]reducedRequest, 0, len(seq))
	for offset, cid := range seq {
		cat := caseCat[cid]
		row := reducedRequest{
			CaseID:         cid,
			Category:       cat,
			ExecutionState: "not_executed",
			QualityState:   "not_scored",
		}
		if key, ok := formal[offset]; ok {
			row.Timings = timings[key]
			term, hasTerm := terminals[key]
			if !hasTerm {
				row.ExecutionState = "invalid"
			} else {
				tCopy := term
				row.Terminal = &tCopy
				row.ExecutionState = term.ExecutionState
				sc, hasScore := scores[key]
				if hasScore {
					sCopy := sc
					row.Score = &sCopy
				}
				switch {
				case cat == "performance" || cat == "svg":
					row.QualityState = "not_applicable"
				case hasScore:
					row.QualityState = sc.QualityState
				case row.ExecutionState == "failed":
					row.QualityState = "fail"
				case row.ExecutionState == "completed":
					row.QualityState = "unscorable"
				}
			}
		}
		rows = append(rows, row)
	}
	return rows, stopped, truncated, nil
}

func reduceFallbackQuality(run layout2Run, requests []reducedRequest, stopped string, truncated, isDuration bool) (*int64, *int64, bool, map[string]CategoryScore) {
	if isDuration {
		zero := int64(0)
		return &zero, &zero, false, nil
	}
	validExec := 0
	qualityReady := true
	for _, r := range requests {
		if r.ExecutionState == "completed" || r.ExecutionState == "failed" {
			validExec++
		}
		if r.QualityState != "pass" && r.QualityState != "fail" && r.QualityState != "not_applicable" {
			qualityReady = false
		}
	}
	scopeOK := stopped == "plan_finished" && validExec == len(requests) && !truncated
	trialComplete := scopeOK && qualityReady && run.Relation != "resume" && !run.Diagnostic && run.Kind == "run"

	type catStats struct{ passed, valid int64 }
	groups := map[string]*catStats{}
	qualityComplete := trialComplete
	for _, r := range requests {
		if !scoredCategories[r.Category] {
			continue
		}
		g := groups[r.Category]
		if g == nil {
			g = &catStats{}
			groups[r.Category] = g
		}
		if r.ExecutionState != "completed" && r.ExecutionState != "failed" {
			qualityComplete = false
			continue
		}
		g.valid++
		if r.ExecutionState == "completed" && (r.Score == nil || r.Score.QualityState == "unscorable") {
			qualityComplete = false
			continue
		}
		if r.ExecutionState == "completed" && r.Score != nil && r.Score.QualityState == "pass" {
			g.passed++
		}
	}
	var num, den int64
	allCatValid := len(groups) > 0
	for _, g := range groups {
		num += g.passed
		den += g.valid
		if g.valid == 0 || !qualityComplete {
			allCatValid = false
		}
	}
	complete := allCatValid && qualityComplete
	var catScores map[string]CategoryScore
	if complete {
		raw := make(map[string]CategoryScore, len(groups))
		for cat, g := range groups {
			if g.valid > 0 && g.passed >= 0 && g.passed <= g.valid {
				p, tot := int(g.passed), int(g.valid)
				raw[cat] = CategoryScore{
					Passed:   p,
					Total:    tot,
					PassRate: roundCategoryPassRate(p, tot),
				}
			}
		}
		catScores = sanitizeCategoryScores(raw, true)
	}
	return &num, &den, complete, catScores
}

func isPositiveFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
}

func computeL07Rate(row reducedRequest, buildVerified bool) (float64, bool) {
	if row.ExecutionState != "completed" || len(row.Timings) == 0 {
		return 0, false
	}
	var finals []reducedTimingRecord
	for _, rec := range row.Timings {
		if rec.Final {
			finals = append(finals, rec)
		}
	}
	if len(finals) != 1 {
		return 0, false
	}
	rec := finals[0]
	isServer := rec.Definition == timing.ServerDefinition || rec.Definition == timing.StrataDefinition || rec.Definition == timing.OMLXDefinition
	if (!isServer && rec.Definition != timing.Definition) || (!isServer && !buildVerified) || rec.MissingReason != "" {
		return 0, false
	}
	if rec.Speculative && rec.Definition != timing.StrataDefinition {
		return 0, false
	}
	if rec.Definition == timing.StrataDefinition {
		if rec.PredictedPerSecond == nil || !isPositiveFinite(*rec.PredictedPerSecond) {
			return 0, false
		}
		return *rec.PredictedPerSecond, true
	}
	if rec.Definition == timing.OMLXDefinition {
		if rec.PredictedPerSecond != nil {
			if !isPositiveFinite(*rec.PredictedPerSecond) {
				return 0, false
			}
			return *rec.PredictedPerSecond, true
		}
		if rec.PredictedN == nil || *rec.PredictedN <= 0 || rec.PredictedMS == nil || !isPositiveFinite(*rec.PredictedMS) {
			return 0, false
		}
		rate := float64(*rec.PredictedN) / (*rec.PredictedMS / 1000.0)
		if !isPositiveFinite(rate) {
			return 0, false
		}
		return rate, true
	}
	if rec.PredictedN == nil || rec.PredictedMS == nil || !isPositiveFinite(*rec.PredictedMS) {
		return 0, false
	}
	count := *rec.PredictedN - 1
	if rec.DecodeSteps != nil {
		count = *rec.DecodeSteps
	}
	if count <= 0 {
		return 0, false
	}
	rate := float64(count) / (*rec.PredictedMS / 1000.0)
	if !isPositiveFinite(rate) {
		return 0, false
	}
	return rate, true
}

func reduceFallbackDecodeTPS(requests []reducedRequest, buildVerified bool) *float64 {
	var vals []float64
	for _, r := range requests {
		if rate, ok := computeL07Rate(r, buildVerified); ok {
			vals = append(vals, rate)
		}
	}
	if len(vals) == 0 {
		return nil
	}
	return floatPtrFromAny(analysis.Distribution(vals)["p50"])
}

func fallbackRequestSpan(requests []reducedRequest) (int64, int64, bool) {
	hasSend, hasTerm := false, false
	var minSend, maxTerm int64
	for _, r := range requests {
		if r.Terminal == nil {
			continue
		}
		if r.Terminal.TSendNS != nil {
			if *r.Terminal.TSendNS < 0 {
				return 0, 0, false
			}
			if !hasSend || *r.Terminal.TSendNS < minSend {
				minSend, hasSend = *r.Terminal.TSendNS, true
			}
		}
		if r.Terminal.TTerminalNS != nil {
			if *r.Terminal.TTerminalNS < 0 {
				return 0, 0, false
			}
			if !hasTerm || *r.Terminal.TTerminalNS > maxTerm {
				maxTerm, hasTerm = *r.Terminal.TTerminalNS, true
			}
		}
	}
	return minSend, maxTerm, hasSend && hasTerm && maxTerm > minSend
}

func endpointCompletionTokens(r reducedRequest) (int64, bool) {
	t := r.Terminal
	if t == nil || t.TokenSource != "endpoint.usage" || t.TokenScope != "completion_tokens" || t.CompletionTokens == nil || *t.CompletionTokens < 0 {
		return 0, false
	}
	return *t.CompletionTokens, true
}

func fallbackCompletedTokens(requests []reducedRequest) (int64, int, bool) {
	var total int64
	completed := 0
	for _, r := range requests {
		if r.ExecutionState != "completed" {
			continue
		}
		tokens, ok := endpointCompletionTokens(r)
		if !ok {
			return 0, 0, false
		}
		if tokens > math.MaxInt64-total {
			return 0, 0, false
		}
		completed++
		total += tokens
	}
	return total, completed, true
}

func reduceFallbackOutputTPS(requests []reducedRequest) *float64 {
	totalTokens, completedCount, ok := fallbackCompletedTokens(requests)
	if !ok || completedCount == 0 {
		return nil
	}
	minSend, maxTerm, ok := fallbackRequestSpan(requests)
	if !ok {
		return nil
	}
	rate := float64(totalTokens) / (float64(maxTerm-minSend) / 1e9)
	if math.IsNaN(rate) || math.IsInf(rate, 0) {
		return nil
	}
	return &rate
}
