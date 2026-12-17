package core

import (
	"cmp"
	"strings"
)

const (
	CompareSpeedDecode = "decode"
	CompareSpeedOutput = "output"
)

type ReportCompareMetrics struct {
	Passed                *int64   `json:"passed"`
	Valid                 *int64   `json:"valid"`
	Rate                  *float64 `json:"rate"`
	QualityComplete       *bool    `json:"quality_complete,omitempty"`
	LatencyP50Ms          *float64 `json:"latency_p50_ms"`
	LatencyP95Ms          *float64 `json:"latency_p95_ms"`
	DecodeTokensPerSecond *float64         `json:"decode_tokens_per_second"`
	OutputTokensPerSecond *float64         `json:"output_tokens_per_second"`
	PeakMemoryBytes       *float64         `json:"peak_memory_bytes"`
	Categories            []ReportCategory `json:"categories,omitempty"`
}

type ReportCompareRun struct {
	LeftRunID    string                `json:"left_run_id,omitempty"`
	RightRunID   string                `json:"right_run_id,omitempty"`
	Model        string                `json:"model,omitempty"`
	LeftModel    string                `json:"left_model,omitempty"`
	RightModel   string                `json:"right_model,omitempty"`
	LeftBackend  string                `json:"left_backend,omitempty"`
	RightBackend string                `json:"right_backend,omitempty"`
	Left         *ReportCompareMetrics `json:"left"`
	Right        *ReportCompareMetrics `json:"right"`
	SpeedupRatio *float64              `json:"speedup_ratio"`
	SpeedMetric  string                `json:"speed_metric,omitempty"`
}

type ReportCompareCase struct {
	RunID      string         `json:"run_id,omitempty"`
	CaseID     string         `json:"case_id"`
	LeftRunID  string         `json:"left_run_id,omitempty"`
	RightRunID string         `json:"right_run_id,omitempty"`
	Left       *ReportRequest `json:"left"`
	Right      *ReportRequest `json:"right"`
}

type ReportComparison struct {
	LeftRef       string               `json:"left_ref"`
	RightRef      string               `json:"right_ref"`
	LeftBackend   string               `json:"left_backend,omitempty"`
	RightBackend  string               `json:"right_backend,omitempty"`
	LeftBackends  []string             `json:"left_backends,omitempty"`
	RightBackends []string             `json:"right_backends,omitempty"`
	LeftQuality   ReportCompareMetrics `json:"left_quality"`
	RightQuality  ReportCompareMetrics `json:"right_quality"`
	Runs          []ReportCompareRun   `json:"runs"`
	Cases         []ReportCompareCase  `json:"cases"`
}

func metricsForReportRun(run ReportRun) ReportCompareMetrics {
	complete := run.Dashboard.Quality.Complete
	metrics := ReportCompareMetrics{
		Passed: run.Dashboard.Quality.Numerator, Valid: run.Dashboard.Quality.Denominator, QualityComplete: &complete,
		LatencyP50Ms: run.Dashboard.Latency.P50, LatencyP95Ms: run.Dashboard.Latency.P95, PeakMemoryBytes: run.Dashboard.SampledPeakRSSBytes,
		Categories: cloneStudioCategories(run.Dashboard.Categories),
	}
	if complete && metrics.Passed != nil && metrics.Valid != nil && *metrics.Valid > 0 {
		metrics.Rate = ptr(float64(*metrics.Passed) / float64(*metrics.Valid))
	}
	if run.Dashboard.Throughput != nil {
		metrics.DecodeTokensPerSecond = run.Dashboard.Throughput.DecodeTokensPerSecond
		metrics.OutputTokensPerSecond = run.Dashboard.Throughput.OutputTokensPerSecond
	}
	return metrics
}

func aggregateReportQuality(runs []ReportRun) ReportCompareMetrics {
	var passed, valid int64
	hasPassed, hasValid := false, false
	for _, run := range runs {
		if run.Dashboard.Quality.Numerator != nil {
			passed += *run.Dashboard.Quality.Numerator
			hasPassed = true
		}
		if run.Dashboard.Quality.Denominator != nil {
			valid += *run.Dashboard.Quality.Denominator
			hasValid = true
		}
	}
	var out ReportCompareMetrics
	if hasPassed {
		out.Passed = &passed
	}
	if hasValid {
		out.Valid = &valid
	}
	if hasPassed && hasValid && valid > 0 {
		out.Rate = ptr(float64(passed) / float64(valid))
	}
	return out
}

func (s *Service) reportForCompare(reference string) (*ReportIndex, *ApiError) {
	if strings.HasPrefix(reference, remoteReportRefPrefix) {
		parts := strings.Split(strings.TrimPrefix(reference, remoteReportRefPrefix), "/")
		if len(parts) != 2 {
			return nil, Err("invalid_request")
		}
		return s.RemoteReportIndex(parts[0], parts[1])
	}
	return s.ReportIndex(reference)
}

func compareReportCases(left, right *ReportRun) []ReportCompareCase {
	var leftRequests, rightRequests []ReportRequest
	var leftRunID, rightRunID, runID string
	if left != nil {
		leftRequests, leftRunID, runID = left.Requests, left.Source.RunID, left.Source.RunID
	}
	if right != nil {
		rightRequests, rightRunID = right.Requests, right.Source.RunID
		runID = cmp.Or(runID, rightRunID)
	}
	rightByCase := map[string][]int{}
	for i := range rightRequests {
		caseID := rightRequests[i].CaseID
		rightByCase[caseID] = append(rightByCase[caseID], i)
	}
	matched, occurrences, out := make([]bool, len(rightRequests)), map[string]int{}, []ReportCompareCase{}
	appendCase := func(caseID string, l, r *ReportRequest) {
		out = append(out, ReportCompareCase{RunID: runID, CaseID: caseID, LeftRunID: leftRunID, RightRunID: rightRunID, Left: clone(l), Right: clone(r)})
	}
	for i := range leftRequests {
		req := &leftRequests[i]
		occ := occurrences[req.CaseID]
		occurrences[req.CaseID]++
		var other *ReportRequest
		if indices := rightByCase[req.CaseID]; occ < len(indices) {
			idx := indices[occ]
			other, matched[idx] = &rightRequests[idx], true
		}
		appendCase(req.CaseID, req, other)
	}
	for i := range rightRequests {
		if !matched[i] {
			appendCase(rightRequests[i].CaseID, nil, &rightRequests[i])
		}
	}
	return out
}

type reportRunPair struct {
	left, right *ReportRun
}

func reportRunComparisonKey(run ReportRun) string {
	return normalizeRemoteModelEvidenceKey(run.Model) + "\x00" + strings.ToLower(strings.TrimSpace(run.Facets.BundleLabel))
}

func pairReportRuns(left, right []ReportRun) []reportRunPair {
	if len(left) == 1 && len(right) == 1 {
		return []reportRunPair{{left: &left[0], right: &right[0]}}
	}
	rightUsed := make([]bool, len(right))
	pairs := make([]reportRunPair, 0, len(left)+len(right))
	for i := range left {
		pair, key := reportRunPair{left: &left[i]}, reportRunComparisonKey(left[i])
		for j := range right {
			if !rightUsed[j] && reportRunComparisonKey(right[j]) == key {
				pair.right, rightUsed[j] = &right[j], true
				break
			}
		}
		pairs = append(pairs, pair)
	}
	for j := range right {
		if !rightUsed[j] {
			pairs = append(pairs, reportRunPair{right: &right[j]})
		}
	}
	return pairs
}

func (s *Service) CompareReports(leftRef, rightRef string) (*ReportComparison, *ApiError) {
	left, apiErr := s.reportForCompare(leftRef)
	if apiErr != nil {
		return nil, apiErr
	}
	right, apiErr := s.reportForCompare(rightRef)
	if apiErr != nil {
		return nil, apiErr
	}
	comparison := &ReportComparison{
		LeftRef: leftRef, RightRef: rightRef,
		LeftQuality: aggregateReportQuality(left.Runs), RightQuality: aggregateReportQuality(right.Runs),
		Runs: []ReportCompareRun{}, Cases: []ReportCompareCase{},
	}
	recordBackend := func(backend string, primary *string, list *[]string, seen map[string]bool) {
		if backend == "" {
			return
		}
		*primary = cmp.Or(*primary, backend)
		if !seen[backend] {
			seen[backend] = true
			*list = append(*list, backend)
		}
	}
	leftSeen, rightSeen := map[string]bool{}, map[string]bool{}
	for _, runs := range pairReportRuns(left.Runs, right.Runs) {
		pair := ReportCompareRun{}
		if runs.left != nil {
			metrics := metricsForReportRun(*runs.left)
			pair.Left, pair.LeftRunID, pair.Model, pair.LeftModel = &metrics, runs.left.Source.RunID, runs.left.Model, runs.left.Model
			pair.LeftBackend = NormalizeComputeBackend(runs.left.Profile.Engine.Backend)
			recordBackend(pair.LeftBackend, &comparison.LeftBackend, &comparison.LeftBackends, leftSeen)
		}
		if runs.right != nil {
			metrics := metricsForReportRun(*runs.right)
			pair.Right, pair.RightRunID, pair.RightModel = &metrics, runs.right.Source.RunID, runs.right.Model
			pair.RightBackend = NormalizeComputeBackend(runs.right.Profile.Engine.Backend)
			recordBackend(pair.RightBackend, &comparison.RightBackend, &comparison.RightBackends, rightSeen)
			pair.Model = cmp.Or(pair.Model, runs.right.Model)
		}
		pair.SpeedMetric, pair.SpeedupRatio = speedupRatio(pair.Left, pair.Right)
		comparison.Runs = append(comparison.Runs, pair)
		comparison.Cases = append(comparison.Cases, compareReportCases(runs.left, runs.right)...)
	}
	return comparison, nil
}

func CompareSpeed(m *ReportCompareMetrics, metric string) *float64 {
	if m == nil {
		return nil
	}
	switch metric {
	case CompareSpeedDecode:
		return m.DecodeTokensPerSecond
	case CompareSpeedOutput:
		return m.OutputTokensPerSecond
	}
	return nil
}

func speedupRatio(left, right *ReportCompareMetrics) (string, *float64) {
	if left == nil || right == nil {
		return "", nil
	}
	for _, metric := range []string{CompareSpeedDecode, CompareSpeedOutput} {
		if l, r := CompareSpeed(left, metric), CompareSpeed(right, metric); l != nil && r != nil {
			if *l <= 0 {
				return metric, nil
			}
			return metric, ptr(*r / *l)
		}
	}
	return "", nil
}

func normalizeRemoteModelEvidenceKey(model string) string {
	val := strings.TrimSpace(model)
	if val == "" {
		return ""
	}
	if idx := strings.LastIndexAny(val, "/\\"); idx >= 0 {
		val = val[idx+1:]
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(val)), ".gguf")
}
