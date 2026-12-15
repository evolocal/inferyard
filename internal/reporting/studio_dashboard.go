package reporting

import (
	"strings"

	"inferyard/internal/analysis"
)

type categoryEntry struct {
	id    string
	label string
}

var studioCategories = []categoryEntry{
	{id: "instruction", label: "指令遵循"},
	{id: "extraction", label: "信息提取"},
	{id: "qa", label: "知识问答"},
	{id: "math", label: "数学计算"},
	{id: "classification", label: "文本分类"},
	{id: "structured", label: "结构化输出"},
	{id: "os_windows", label: "Windows 操作"},
	{id: "os_linux", label: "Linux 操作"},
	{id: "os_macos", label: "macOS 操作"},
}

var studioCategoryLabels = map[string]string{
	"instruction":    "指令遵循",
	"extraction":     "信息提取",
	"qa":             "知识问答",
	"math":           "数学计算",
	"classification": "文本分类",
	"structured":     "结构化输出",
	"os_windows":     "Windows 操作",
	"os_linux":       "Linux 操作",
	"os_macos":       "macOS 操作",
}

func categoryLabel(id string) string {
	if label, ok := studioCategoryLabels[id]; ok {
		return label
	}
	return id
}

// DashboardView projects Studio dashboard cards from a trial summary, requests, and memory samples,
// matching cli/src/inferyard/reporting/studio_dashboard.py:dashboard_view.
func DashboardView(summary map[string]any, requests, samples []map[string]any) map[string]any {
	memory := MemoryView(samples)
	categories, complete := dashboardCategories(summary)
	peak, peakReason := dashboardMemory(memory, "service_rss")
	available, availReason := dashboardMemory(memory, "system_mem_available")
	gpuPeak, gpuPeakReason := dashboardMemory(memory, "service_gpu_memory")

	var numSum, denSum, exclSum int64
	for _, row := range categories {
		r := asMap(row["rate"])
		if n, ok := strictInt(r["numerator"]); ok {
			numSum += n
		}
		if d, ok := strictInt(r["denominator"]); ok {
			denSum += d
		}
		if e, ok := strictInt(r["excluded"]); ok {
			exclSum += e
		}
	}
	var qualReason any
	if !complete {
		qualReason = "quality_incomplete_or_not_applicable"
	}
	return map[string]any{
		"quality": map[string]any{
			"numerator":   numSum,
			"denominator": denSum,
			"excluded":    exclSum,
			"complete":    complete,
			"reason":      qualReason,
		},
		"categories":                      categories,
		"latency":                         dashboardLatency(requests),
		"sampled_peak_rss_bytes":          peak,
		"sampled_peak_rss_reason":         peakReason,
		"sampled_minimum_available_bytes": available,
		"minimum_available_reason":        availReason,
		"sampled_peak_gpu_memory_bytes":   gpuPeak,
		"sampled_peak_gpu_memory_reason":  gpuPeakReason,
		"throughput":                      dashboardThroughput(summary, requests),
		"output_block_intervals":          dashboardOutputIntervals(summary),
	}
}

func dashboardCategories(summary map[string]any) ([]map[string]any, bool) {
	qualities := asMap(asMap(summary["quality"])["Q01"])
	rows := []map[string]any{}
	allComplete := true
	for _, cat := range studioCategories {
		values := asMap(qualities[cat.id])
		if values == nil {
			continue
		}
		rate := asMap(values["rate"])
		rows = append(rows, map[string]any{
			"id":    cat.id,
			"label": cat.label,
			"rate": map[string]any{
				"numerator":   rate["numerator"],
				"denominator": rate["denominator"],
				"excluded":    rate["excluded"],
			},
		})
		if rate["value"] == nil {
			allComplete = false
		}
	}
	return rows, len(rows) > 0 && allComplete
}

func dashboardLatency(requests []map[string]any) map[string]any {
	measured := make([]float64, 0, len(requests))
	for _, row := range requests {
		if asString(row["execution_state"]) != "completed" {
			continue
		}
		l03 := asMap(analysis.RequestTiming(row)["L03"])
		if l03["value"] != nil {
			if v, ok := strictFiniteFloat(l03["value"]); ok {
				measured = append(measured, v)
			}
		}
	}
	stats := analysis.Distribution(measured)
	return map[string]any{
		"sample_count": stats["sample_count"],
		"excluded":     len(requests) - len(measured),
		"min":          stats["min"],
		"p50":          stats["p50"],
		"p95":          stats["p95"],
		"max":          stats["max"],
	}
}

func dashboardDecode(requests []map[string]any) (any, any) {
	values := []float64{}
	reasonCounts := map[string]int{}
	reasonOrder := []string{}
	for _, row := range requests {
		if asString(row["execution_state"]) != "completed" {
			continue
		}
		l07 := asMap(analysis.RequestTiming(row)["L07"])
		if l07["value"] != nil {
			if v, ok := strictFiniteFloat(l07["value"]); ok {
				values = append(values, v)
			}
		} else if r := asString(l07["reason"]); r != "" {
			if _, seen := reasonCounts[r]; !seen {
				reasonOrder = append(reasonOrder, r)
			}
			reasonCounts[r]++
		}
	}
	if len(values) > 0 {
		return analysis.Distribution(values)["p50"], nil
	}
	if len(reasonOrder) == 0 {
		return nil, "no_completed_requests"
	}
	bestReason := reasonOrder[0]
	bestCount := reasonCounts[bestReason]
	for _, r := range reasonOrder[1:] {
		if reasonCounts[r] > bestCount {
			bestReason = r
			bestCount = reasonCounts[r]
		}
	}
	return nil, bestReason
}

func dashboardMemory(memory map[string]any, metric string) (any, any) {
	if memory["reason"] != nil {
		return nil, memory["reason"]
	}
	sources := asMap(memory[metric])
	if len(sources) > 1 {
		return nil, "multiple_sources"
	}
	for _, v := range sources {
		if v != nil {
			if f, ok := strictFiniteFloat(v); ok {
				return f * float64(mibBytes), nil
			}
		}
	}
	return nil, "resource_samples_missing"
}

func dashboardThroughput(summary map[string]any, requests []map[string]any) map[string]any {
	type metricKey struct{ id, stat string }
	obsMap := map[metricKey]map[string]any{}
	for _, m := range asMapSlice(summary["metric_observations"]) {
		obsMap[metricKey{id: asString(m["metric_id"]), stat: asString(m["statistic"])}] = m
	}
	rows := map[string]any{}
	for _, spec := range [][2]string{
		{"N01", "requests_per_second"},
		{"N04", "output_tokens_per_second"},
		{"N02", "goodput_per_second"},
	} {
		if m, ok := obsMap[metricKey{id: spec[0], stat: spec[1]}]; ok {
			rows[spec[1]] = m["value"]
			rows[spec[1]+"_reason"] = m["missing_reason"]
		} else {
			rows[spec[1]] = nil
			rows[spec[1]+"_reason"] = "observation_missing"
		}
	}
	decVal, decReason := dashboardDecode(requests)
	rows["decode_tokens_per_second"] = decVal
	rows["decode_tokens_per_second_reason"] = decReason
	return rows
}

func dashboardOutputIntervals(summary map[string]any) map[string]any {
	obs := asMapSlice(summary["metric_observations"])
	pooled := map[string]map[string]any{}
	reqIDs := map[any]bool{}
	for _, m := range obs {
		if asString(m["metric_id"]) != "L05" {
			continue
		}
		stat := asString(m["statistic"])
		if strings.HasPrefix(stat, "pooled_") {
			pooled[stat] = m
		} else if strings.HasPrefix(stat, "within_request_") && m["value"] != nil {
			reqIDs[m["request_id"]] = true
		}
	}
	anchor, ok := pooled["pooled_min"]
	if !ok {
		return map[string]any{
			"interval_count": 0,
			"request_count":  len(reqIDs),
			"min":            nil,
			"p50":            nil,
			"p95":            nil,
			"p95_reason":     "insufficient_samples",
			"max":            nil,
			"reason":         "observation_missing",
		}
	}
	count, _ := strictInt(anchor["sample_count"])
	var p95Reason any
	if count < 20 {
		p95Reason = "insufficient_samples"
	}
	statVal := func(name string) any {
		if m, exists := pooled["pooled_"+name]; exists {
			return m["value"]
		}
		return nil
	}
	return map[string]any{
		"interval_count": count,
		"request_count":  len(reqIDs),
		"min":            statVal("min"),
		"p50":            statVal("p50"),
		"p95":            statVal("p95"),
		"p95_reason":     p95Reason,
		"max":            statVal("max"),
		"reason":         anchor["missing_reason"],
	}
}
