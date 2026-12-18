package reporting

import (
	"sort"
	"strings"
)

const mibBytes = 1024 * 1024

// MemoryView reduces memory samples to per-source extrema in MiB without pooling or interpolation,
// matching cli/src/inferyard/reporting/studio_resources.py:memory_view.
func MemoryView(samples []map[string]any) map[string]any {
	rows := make([]map[string]any, 0, len(samples))
	for _, sample := range samples {
		mn := asString(sample["metric_name"])
		if mn != "service_rss" && mn != "system_mem_available" && mn != "service_gpu_memory" {
			continue
		}
		if asString(sample["phase"]) == "residual" {
			continue
		}
		if strings.HasSuffix(asString(sample["source"]), ":cycle_confirmed_idle") {
			continue
		}
		rows = append(rows, sample)
	}
	serviceRSS := map[string]any{}
	sysAvail := map[string]any{}
	serviceGPU := map[string]any{}
	if len(rows) == 0 {
		return map[string]any{
			"service_rss":          serviceRSS,
			"system_mem_available": sysAvail,
			"service_gpu_memory":   serviceGPU,
			"reason":               "resource_samples_missing",
		}
	}
	clocks := map[any]bool{}
	for _, row := range rows {
		clocks[row["clock_id"]] = true
	}
	if len(clocks) != 1 {
		return map[string]any{
			"service_rss":          serviceRSS,
			"system_mem_available": sysAvail,
			"service_gpu_memory":   serviceGPU,
			"reason":               "resource_clock_mismatch",
		}
	}
	reduceMetric(rows, "service_rss", true, serviceRSS)
	reduceMetric(rows, "system_mem_available", false, sysAvail)
	reduceMetric(rows, "service_gpu_memory", true, serviceGPU)
	return map[string]any{
		"service_rss":          serviceRSS,
		"system_mem_available": sysAvail,
		"service_gpu_memory":   serviceGPU,
		"reason":               nil,
	}
}

func reduceMetric(rows []map[string]any, metric string, wantMax bool, dst map[string]any) {
	bySource := map[string][]float64{}
	sourcesSet := map[string]bool{}
	for _, row := range rows {
		if asString(row["metric_name"]) != metric {
			continue
		}
		src := asString(row["source"])
		sourcesSet[src] = true
		if row["value"] != nil {
			if v, ok := strictFiniteFloat(row["value"]); ok {
				bySource[src] = append(bySource[src], v/float64(mibBytes))
			}
		}
	}
	sources := make([]string, 0, len(sourcesSet))
	for src := range sourcesSet {
		sources = append(sources, src)
	}
	sort.Strings(sources)
	for _, src := range sources {
		vals := bySource[src]
		if len(vals) == 0 {
			dst[src] = nil
			continue
		}
		best := vals[0]
		for _, v := range vals[1:] {
			if (wantMax && v > best) || (!wantMax && v < best) {
				best = v
			}
		}
		dst[src] = best
	}
}

// MemoryPeaks computes single-source sampled peak RSS and GPU memory in bytes using
// the exact same MemoryView + dashboardMemory semantics as studio.json.
func MemoryPeaks(samples []map[string]any) (peakRSS, peakGPU *float64) {
	memory := MemoryView(samples)
	rssVal, _ := dashboardMemory(memory, "service_rss")
	gpuVal, _ := dashboardMemory(memory, "service_gpu_memory")
	return optFloat64Ptr(rssVal), optFloat64Ptr(gpuVal)
}
