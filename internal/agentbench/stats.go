package agentbench

import (
	"math"
	"sort"
	"strings"

	"inferyard/internal/proxy"
)

func IsCompleteEvaluation(res *Result) bool {
	if res == nil || res.Metrics == nil || res.Execution == nil {
		return false
	}
	if res.Execution.DriverExitCode != 0 || res.Execution.TimedOut || res.Execution.Cancelled {
		return false
	}
	return res.Metrics.CompletionStatus == CompletionStatusCompleted ||
		res.Metrics.CompletionStatus == CompletionStatusTaskFailed
}

func classifyCompletionStatus(
	execSummary ExecutionSummary,
	verif VerificationResult,
	hasContextOverflow, hasEngineErr bool,
	protocolErrors int,
	validToolRate *float64,
	totalToolCalls int,
) string {
	switch {
	case execSummary.Cancelled:
		return CompletionStatusCancelled
	case execSummary.TimedOut:
		return CompletionStatusTimeout
	case hasContextOverflow || (execSummary.ErrorMessage != nil && strings.Contains(strings.ToLower(*execSummary.ErrorMessage), "context_length")):
		return CompletionStatusContextOverflow
	case hasEngineErr && !verif.Passed:
		return CompletionStatusEngineError
	case protocolErrors > 0 && !verif.Passed && (totalToolCalls == 0 || (validToolRate != nil && *validToolRate < 0.5)):
		return CompletionStatusToolProtocolError
	case verif.Passed:
		return CompletionStatusCompleted
	default:
		return CompletionStatusTaskFailed
	}
}

func isProtocolErrorTurn(t proxy.TurnRecord) bool {
	if t.ErrorCategory == nil {
		return false
	}
	switch *t.ErrorCategory {
	case "bridge_error", "invalid_json", "stream_error":
		return true
	default:
		return false
	}
}

func isContextOverflowTurn(t proxy.TurnRecord) bool {
	if t.ErrorCategory != nil && strings.Contains(strings.ToLower(*t.ErrorCategory), "context_overflow") {
		return true
	}
	return t.HTTPStatus == 413
}

func isEngineErrorTurn(t proxy.TurnRecord) bool {
	if t.HTTPStatus >= 500 {
		return true
	}
	if t.ErrorCategory == nil {
		return false
	}
	switch *t.ErrorCategory {
	case "upstream_unreachable", "upstream_read_error", "upstream_redirect", "server_error", "upstream_timeout":
		return true
	default:
		return false
	}
}

func isValidProtocolMode(m proxy.ProtocolMode) bool {
	return m == proxy.ProtocolModeNativeChat ||
		m == proxy.ProtocolModeNativeResponses ||
		m == proxy.ProtocolModeResponsesToChatBridge
}

func pickDominantProtocolMode(
	counts map[proxy.ProtocolMode]int,
	observed []proxy.ProtocolMode,
	fallback proxy.ProtocolMode,
) proxy.ProtocolMode {
	bestMode := proxy.ProtocolMode("")
	bestCount := -1
	for _, m := range observed {
		if c := counts[m]; c > bestCount {
			bestCount = c
			bestMode = m
		}
	}
	if bestCount > 0 && isValidProtocolMode(bestMode) {
		return bestMode
	}
	if len(observed) > 0 && isValidProtocolMode(observed[0]) {
		return observed[0]
	}
	if isValidProtocolMode(fallback) {
		return fallback
	}
	return proxy.ProtocolModeNativeChat
}

func medianInt64(sorted []int64) int64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

func percentileFloat64(vals []float64, p float64) float64 {
	sorted := append([]float64(nil), vals...)
	sort.Float64s(sorted)
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := p * float64(n-1)
	lo, hi := int(math.Floor(pos)), int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func meanFloat64(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func isFiniteNonNeg(v float64) bool   { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 }
func isFinitePositive(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 }
func isFiniteInRange(v, lo, hi float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= lo && v <= hi
}

func boundedFloatPtr(v, lo, hi float64, strictPositive bool) *float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v > hi {
		return nil
	}
	if strictPositive {
		if v <= lo {
			return nil
		}
	} else if v < lo {
		return nil
	}
	return float64Ptr(v)
}
