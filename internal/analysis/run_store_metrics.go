package analysis

import (
	"math"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/store"
)

// RunSummaryMetrics carries aggregate throughput, latency, memory peak, L05, and
// startup-parameter snapshots extracted consistently from TrialData for both
// online runtime sealing and lazy backfill into workspace.db.
type RunSummaryMetrics struct {
	DecodeTPS          *float64
	OutputTPS          *float64
	PrefillTPS         *float64
	LatencyP50MS       *float64
	LatencyP95MS       *float64
	PeakMemoryBytes    *int64
	PeakGPUMemoryBytes *int64
	L05Stats           map[string]any
	StartupParams      map[string]any
}

// BuildRunTelemetryRecord converts one memory/resource sample map into a structured
// store.RunTelemetryRecord using seq as the deterministic primary-key sequence.
func BuildRunTelemetryRecord(runID string, seq int64, row map[string]any) store.RunTelemetryRecord {
	metricName := asString(row["metric_name"])
	rec := store.RunTelemetryRecord{
		RunID:      runID,
		Seq:        seq,
		RecordedAt: asString(row["utc"]),
		Phase:      asString(row["phase"]),
		RequestID:  asString(row["request_id"]),
		MetricName: metricName,
		Source:     asString(row["source"]),
		ClockID:    asString(row["clock_id"]),
	}
	if mono, ok := strictInt(row["monotonic_ns"]); ok {
		v := mono
		rec.MonotonicNS = &v
	}
	if val, ok := strictFiniteFloat(row["value"]); ok {
		switch metricName {
		case "service_rss", "system_mem_available":
			n := int64(val)
			rec.RSSBytes = &n
		case "service_gpu_memory":
			n := int64(val)
			rec.VRAMBytes = &n
		case "cpu_pct":
			v := val
			rec.CPUPct = &v
		case "gpu_util_pct":
			v := val
			rec.GPUUtilPct = &v
		case "power_watts":
			v := val
			rec.PowerWatts = &v
		}
	}
	if raw, err := canonicaljson.MarshalCompact(row); err == nil {
		rec.PayloadJSON = string(raw)
	}
	return rec
}

// BuildRunTelemetryRecords converts a slice of telemetry sample maps into structured
// store.RunTelemetryRecord rows with deterministic sequence indices (0, 1, 2, ...).
func BuildRunTelemetryRecords(runID string, samples []map[string]any) []store.RunTelemetryRecord {
	if len(samples) == 0 {
		return nil
	}
	out := make([]store.RunTelemetryRecord, 0, len(samples))
	for i, row := range samples {
		if len(row) == 0 {
			continue
		}
		out = append(out, BuildRunTelemetryRecord(runID, int64(i), row))
	}
	return out
}

// ExtractRunSummaryMetrics extracts trial-wide throughput, latency, memory peak, L05,
// and startup-parameter summaries from td using the exact same metric definitions as
// reporting.DashboardView and community projection.
func ExtractRunSummaryMetrics(td *TrialData) RunSummaryMetrics {
	out := RunSummaryMetrics{
		L05Stats: map[string]any{},
	}
	if td == nil {
		return out
	}

	var l07Vals, l06Vals, l03Vals []float64
	for _, req := range td.Requests {
		if asString(req["execution_state"]) != "completed" {
			continue
		}
		tm := RequestTiming(req)
		if v, ok := strictFiniteFloat(asMap(tm["L07"])["value"]); ok && v > 0 {
			l07Vals = append(l07Vals, v)
		}
		if v, ok := strictFiniteFloat(asMap(tm["L06"])["value"]); ok && v > 0 {
			l06Vals = append(l06Vals, v)
		}
		if v, ok := strictFiniteFloat(asMap(tm["L03"])["value"]); ok && v >= 0 {
			l03Vals = append(l03Vals, v)
		}
	}
	if len(l07Vals) > 0 {
		if v, ok := strictFiniteFloat(Distribution(l07Vals)["p50"]); ok && v > 0 {
			out.DecodeTPS = &v
		}
	}
	if len(l06Vals) > 0 {
		if v, ok := strictFiniteFloat(Distribution(l06Vals)["p50"]); ok && v > 0 {
			out.PrefillTPS = &v
		}
	}
	if len(l03Vals) > 0 {
		dist := Distribution(l03Vals)
		if v, ok := strictFiniteFloat(dist["p50"]); ok && v >= 0 {
			out.LatencyP50MS = &v
		}
		if v, ok := strictFiniteFloat(dist["p95"]); ok && v >= 0 {
			out.LatencyP95MS = &v
		}
	}

	for _, obs := range asMapSlice(td.Summary["metric_observations"]) {
		mid := asString(obs["metric_id"])
		stat := asString(obs["statistic"])
		val, hasVal := strictFiniteFloat(obs["value"])
		switch {
		case mid == "N04" && stat == "output_tokens_per_second" && hasVal && val > 0:
			v := val
			out.OutputTPS = &v
		case mid == "L05" && stat != "":
			out.L05Stats[stat] = obs["value"]
		case len(td.Requests) == 0 && mid == "L07" && stat == "p50" && hasVal && val > 0:
			v := val
			out.DecodeTPS = &v
		case len(td.Requests) == 0 && mid == "L06" && stat == "p50" && hasVal && val > 0:
			v := val
			out.PrefillTPS = &v
		case len(td.Requests) == 0 && mid == "L03" && stat == "p50" && hasVal && val >= 0:
			v := val
			out.LatencyP50MS = &v
		case len(td.Requests) == 0 && mid == "L03" && stat == "p95" && hasVal && val >= 0:
			v := val
			out.LatencyP95MS = &v
		}
	}

	if td.Evidence != nil {
		if biObs, err := td.Evidence.Observation("block_intervals_summary", "finalizing", ""); err == nil && len(biObs) > 0 {
			out.L05Stats["block_intervals_summary"] = biObs
		}
		if spObs, err := td.Evidence.Observation("startup_parameters", "pre_idle", ""); err == nil && len(spObs) > 0 {
			out.StartupParams = spObs
		}
	}

	out.PeakMemoryBytes, out.PeakGPUMemoryBytes = extractSingleSourceMemoryPeaks(td.Samples)
	return out
}

func extractSingleSourceMemoryPeaks(samples []map[string]any) (*int64, *int64) {
	rows := make([]map[string]any, 0, len(samples))
	for _, s := range samples {
		mn := asString(s["metric_name"])
		if mn != "service_rss" && mn != "system_mem_available" && mn != "service_gpu_memory" {
			continue
		}
		if asString(s["phase"]) == "residual" || strings.HasSuffix(asString(s["source"]), ":cycle_confirmed_idle") {
			continue
		}
		rows = append(rows, s)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	clocks := map[any]bool{}
	for _, row := range rows {
		clocks[row["clock_id"]] = true
	}
	if len(clocks) != 1 {
		return nil, nil
	}
	return singleSourceMetricPeak(rows, "service_rss"), singleSourceMetricPeak(rows, "service_gpu_memory")
}

func singleSourceMetricPeak(rows []map[string]any, metric string) *int64 {
	sources := map[string]bool{}
	var best float64
	hasBest := false
	for _, row := range rows {
		if asString(row["metric_name"]) != metric {
			continue
		}
		sources[asString(row["source"])] = true
		if row["value"] == nil {
			continue
		}
		if val, ok := strictFiniteFloat(row["value"]); ok && val >= 0 && val < float64(math.MaxInt64) {
			if !hasBest || val > best {
				best, hasBest = val, true
			}
		}
	}
	if len(sources) != 1 || !hasBest {
		return nil
	}
	n := int64(best)
	return &n
}
