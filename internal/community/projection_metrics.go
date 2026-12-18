package community

import (
	"encoding/json"
	"math"

	"inferyard/internal/analysis"
	"inferyard/internal/reporting"
)

type reportMetrics struct {
	peakGPUMemBytes *int64
	decodeTPS       *float64
	outputTPS       *float64
	latencyP50Ms    *float64
	latencyP95Ms    *float64
	contextSize     *int64
}

func finiteFloat(v *float64) (float64, bool) {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return 0, false
	}
	return *v, true
}

func positiveFloat(v *float64) *float64 {
	if f, ok := finiteFloat(v); ok && f > 0 {
		return &f
	}
	return nil
}

func nonNegativeFloat(v *float64) *float64 {
	if f, ok := finiteFloat(v); ok && f >= 0 {
		return &f
	}
	return nil
}

func nonNegativeBytes(v *float64) *int64 {
	if f, ok := finiteFloat(v); ok && f >= 0 && f < math.MaxInt64 {
		n := int64(f)
		return &n
	}
	return nil
}

func reportMetricsFromInput(runDir string, in StudioRunInput) reportMetrics {
	ctx := in.ContextSize
	if ctx == nil || *ctx < 1 {
		ctx = readFrozenConfig(runDir).Conditions.ContextSize
	}
	if ctx != nil && *ctx < 1 {
		ctx = nil
	}
	return reportMetrics{
		peakGPUMemBytes: nonNegativeBytes(in.SampledPeakGPUBytes),
		decodeTPS:       positiveFloat(in.DecodeTokensPerSecond),
		outputTPS:       positiveFloat(in.OutputTokensPerSecond),
		latencyP50Ms:    nonNegativeFloat(in.LatencyP50Ms),
		latencyP95Ms:    nonNegativeFloat(in.LatencyP95Ms),
		contextSize:     ctx,
	}
}

func floatPtrFromAny(v any) *float64 {
	if f, ok := v.(float64); ok && !math.IsNaN(f) && !math.IsInf(f, 0) {
		cp := f
		return &cp
	}
	return nil
}

// reduceFallbackLatency delegates directly to analysis.Distribution (L03 nearest-rank; p95 needs >= 20 samples).
func reduceFallbackLatency(requests []reducedRequest) (*float64, *float64) {
	var vals []float64
	for _, r := range requests {
		if r.ExecutionState != "completed" || r.Terminal == nil || r.Terminal.TSendNS == nil || r.Terminal.TTerminalNS == nil {
			continue
		}
		start, end := *r.Terminal.TSendNS, *r.Terminal.TTerminalNS
		if start < 0 || end < start {
			continue
		}
		vals = append(vals, float64(end-start)/1e6)
	}
	if len(vals) == 0 {
		return nil, nil
	}
	dist := analysis.Distribution(vals)
	return floatPtrFromAny(dist["p50"]), floatPtrFromAny(dist["p95"])
}

// reduceFallbackMemoryPeaks delegates directly to reporting.MemoryPeaks (MemoryView + dashboardMemory).
func reduceFallbackMemoryPeaks(runDir string) (*float64, *float64) {
	lines, _, err := readJSONLLines(runDir, "memory.jsonl")
	if err != nil || len(lines) == 0 {
		return nil, nil
	}
	samples := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		var row map[string]any
		if json.Unmarshal(line, &row) == nil && len(row) > 0 {
			samples = append(samples, row)
		}
	}
	if len(samples) == 0 {
		return nil, nil
	}
	return reporting.MemoryPeaks(samples)
}
