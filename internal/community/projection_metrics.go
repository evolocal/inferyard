package community

import (
	"encoding/json"
	"math"
	"sort"
	"strings"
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

// reduceFallbackLatency mirrors dashboard latency (L03 nearest-rank; p95 needs >= 20 samples).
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
	sort.Float64s(vals)
	p50 := vals[int(math.Ceil(float64(len(vals))*0.5))-1]
	if len(vals) < 20 {
		return &p50, nil
	}
	p95 := vals[int(math.Ceil(float64(len(vals))*0.95))-1]
	return &p50, &p95
}

type fallbackMemoryRow struct {
	MetricName string   `json:"metric_name"`
	Phase      string   `json:"phase"`
	Source     string   `json:"source"`
	ClockID    string   `json:"clock_id"`
	Value      *float64 `json:"value"`
}

func parseFallbackMemoryRow(line []byte) (fallbackMemoryRow, bool) {
	var row fallbackMemoryRow
	if json.Unmarshal(line, &row) != nil {
		return row, false
	}
	switch row.MetricName {
	case "service_rss", "system_mem_available", "service_gpu_memory":
	default:
		return row, false
	}
	if row.Phase == "residual" || strings.HasSuffix(row.Source, ":cycle_confirmed_idle") {
		return row, false
	}
	return row, true
}

type fallbackPeakTracker struct {
	peaks map[string]float64
	seen  map[string]bool
}

func (t fallbackPeakTracker) add(row fallbackMemoryRow) {
	t.seen[row.Source] = true
	if row.Value == nil {
		return
	}
	valMiB := *row.Value / mibBytes
	if prev, ok := t.peaks[row.Source]; !ok || valMiB > prev {
		t.peaks[row.Source] = valMiB
	}
}

func (t fallbackPeakTracker) singleSourcePeak() *float64 {
	if len(t.seen) != 1 {
		return nil
	}
	for _, maxMiB := range t.peaks {
		v := maxMiB * mibBytes
		return &v
	}
	return nil
}

// reduceFallbackMemoryPeaks mirrors reporting.MemoryView + dashboardMemory for service_rss and service_gpu_memory.
func reduceFallbackMemoryPeaks(runDir string) (*float64, *float64) {
	lines, _, err := readJSONLLines(runDir, "memory.jsonl")
	if err != nil || len(lines) == 0 {
		return nil, nil
	}
	clocks := map[string]bool{}
	trackers := map[string]fallbackPeakTracker{
		"service_rss":        {peaks: map[string]float64{}, seen: map[string]bool{}},
		"service_gpu_memory": {peaks: map[string]float64{}, seen: map[string]bool{}},
	}
	anyValidRow := false
	for _, line := range lines {
		row, ok := parseFallbackMemoryRow(line)
		if !ok {
			continue
		}
		anyValidRow = true
		clocks[row.ClockID] = true
		if tracker, tracked := trackers[row.MetricName]; tracked {
			tracker.add(row)
		}
	}
	if !anyValidRow || len(clocks) != 1 {
		return nil, nil
	}
	return trackers["service_rss"].singleSourcePeak(), trackers["service_gpu_memory"].singleSourcePeak()
}
