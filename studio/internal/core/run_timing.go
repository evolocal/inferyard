package core

import (
	"math"
	"slices"
	"strings"
	"time"
)

type RunTimingEstimate struct {
	ElapsedMS            int64    `json:"elapsed_ms"`
	CurrentCaseID        string   `json:"current_case_id,omitempty"`
	CurrentCaseStartedAt *string  `json:"current_case_started_at,omitempty"`
	CurrentCaseElapsedMS *int64   `json:"current_case_elapsed_ms,omitempty"`
	AverageCaseMS        *float64 `json:"average_case_ms,omitempty"`
	EstimatedRemainingMS *int64   `json:"estimated_remaining_ms,omitempty"`
	RemainingCases       int64    `json:"remaining_cases"`
	CompletedTimedCases  int64    `json:"completed_timed_cases"`
}

func parseRunTimestamp(raw *string) (time.Time, bool) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*raw))
	return ts, err == nil && !ts.IsZero()
}

func caseTerminalDurationMS(c CaseProgress) (float64, bool) {
	if c.DurationMs != nil && !math.IsNaN(*c.DurationMs) && !math.IsInf(*c.DurationMs, 0) && *c.DurationMs >= 0 {
		return *c.DurationMs, true
	}
	if !slices.Contains([]string{"completed", "failed", "cancelled", "invalid"}, c.State) {
		return 0, false
	}
	start, okS := parseRunTimestamp(c.StartedAt)
	fin, okF := parseRunTimestamp(c.FinishedAt)
	if !okS || !okF || fin.Before(start) {
		return 0, false
	}
	return float64(fin.Sub(start).Milliseconds()), true
}

func CaseElapsedMS(c CaseProgress, at time.Time) (int64, bool) {
	if d, ok := caseTerminalDurationMS(c); ok {
		return int64(math.Round(d)), true
	}
	if c.State != "running" && c.State != "starting" {
		return 0, false
	}
	start, ok := parseRunTimestamp(c.StartedAt)
	if !ok {
		return 0, false
	}
	if at.IsZero() {
		at = time.Now()
	}
	return max(int64(0), at.Sub(start).Milliseconds()), true
}

func EstimateRunTiming(task RunTask, progress *RunProgress, at time.Time) RunTimingEstimate {
	if at.IsZero() {
		at = time.Now()
	}
	var out RunTimingEstimate
	if start, ok := parseRunTimestamp(task.StartedAt); ok {
		end := at
		if fin, okF := parseRunTimestamp(task.FinishedAt); okF && terminal(task.State) {
			end = fin
		}
		if !end.Before(start) {
			out.ElapsedMS = end.Sub(start).Milliseconds()
		}
	}
	if progress == nil {
		return out
	}
	var sumMS float64
	var timed int64
	activeID := strings.TrimSpace(str(progress.CurrentCaseId))
	var activeCase *CaseProgress
	for i := range progress.Cases {
		c := &progress.Cases[i]
		if d, ok := caseTerminalDurationMS(*c); ok {
			sumMS += d
			timed++
		}
		if activeID != "" && c.CaseId == activeID {
			activeCase = c
		} else if activeCase == nil && activeID == "" && c.State == "running" {
			activeCase = c
		}
	}
	out.CompletedTimedCases = timed
	if timed > 0 {
		avg := math.Round((sumMS/float64(timed))*100) / 100
		out.AverageCaseMS = &avg
	}
	isTerminal := terminal(task.State)
	if !isTerminal && activeCase != nil && (activeCase.State == "running" || activeCase.State == "starting") {
		out.CurrentCaseID = activeCase.CaseId
		out.CurrentCaseStartedAt = cloneValPtr(activeCase.StartedAt)
		if el, ok := CaseElapsedMS(*activeCase, at); ok {
			out.CurrentCaseElapsedMS = &el
		}
	} else if !isTerminal && activeID != "" {
		out.CurrentCaseID = activeID
	}
	if progress.Total != nil && *progress.Total > 0 {
		out.RemainingCases = max(int64(0), *progress.Total-progress.Done)
	}
	if isTerminal || progress.Total == nil || *progress.Total <= 0 {
		return out
	}
	if out.RemainingCases == 0 {
		out.EstimatedRemainingMS = ptr(int64(0))
		return out
	}
	if out.AverageCaseMS == nil {
		return out
	}
	avg := *out.AverageCaseMS
	remPending := out.RemainingCases
	var remMS float64
	if out.CurrentCaseElapsedMS != nil && remPending > 0 {
		remMS += max(0, avg-float64(*out.CurrentCaseElapsedMS))
		remPending--
	}
	remMS += float64(remPending) * avg
	out.EstimatedRemainingMS = ptr(max(int64(0), int64(math.Round(remMS))))
	return out
}

func applyLiveRunProgressTiming(task RunTask, p *RunProgress, skipper *caseSkipController, at time.Time) {
	if p == nil {
		return
	}
	est := EstimateRunTiming(task, p, at)
	p.CurrentCaseStartedAt = est.CurrentCaseStartedAt
	p.CurrentCaseElapsedMS = est.CurrentCaseElapsedMS
	p.AverageCaseMS = est.AverageCaseMS
	p.EstimatedRemainingMS = est.EstimatedRemainingMS
	p.CanSkipCurrentCase = !terminal(task.State) && task.State != "cancelling" && skipper != nil && skipper.canSkipNow()
	for i := range p.Cases {
		if el, ok := CaseElapsedMS(p.Cases[i], at); ok {
			p.Cases[i].ElapsedMs = &el
		} else {
			p.Cases[i].ElapsedMs = nil
		}
	}
}

func lightweightRunProgress(p *RunProgress) RunProgress {
	if p == nil {
		return RunProgress{}
	}
	out := RunProgress{
		Phase:                cloneValPtr(p.Phase),
		Total:                cloneValPtr(p.Total),
		Done:                 p.Done,
		CurrentCaseId:        cloneValPtr(p.CurrentCaseId),
		CurrentCaseStartedAt: cloneValPtr(p.CurrentCaseStartedAt),
		CurrentCaseElapsedMS: cloneValPtr(p.CurrentCaseElapsedMS),
		AverageCaseMS:        cloneValPtr(p.AverageCaseMS),
		EstimatedRemainingMS: cloneValPtr(p.EstimatedRemainingMS),
		CanSkipCurrentCase:   p.CanSkipCurrentCase,
		LastSeq:              p.LastSeq,
		Cases:                slices.Clone(p.Cases),
	}
	for i := range out.Cases {
		out.Cases[i].Prompt, out.Cases[i].ReferenceAnswer, out.Cases[i].Response, out.Cases[i].ReasoningResponse = nil, nil, nil, nil
	}
	return out
}
