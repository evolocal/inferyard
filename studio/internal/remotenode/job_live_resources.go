package remotenode

import "encoding/json"

const maxLiveSources = 64

var liveAllowedMetrics = map[string]bool{
	"system_mem_available": true,
	"service_rss":          true,
	"service_gpu_memory":   true,
	"temperature":          true,
	"service_cpu_ticks":    true,
}

var liveCPUMatchKeys = []string{
	"collector", "clock_id", "source", "server_pid", "process_start_ticks", "boot_id", "clock_ticks_per_second",
}

type liveSourceKey [6]string

func makeLiveSourceKey(src map[string]any) liveSourceKey {
	return liveSourceKey{
		stringField(src, "metric"),
		stringField(src, "collector"),
		stringField(src, "name"),
		stringField(src, "clock_id"),
		stringField(src, "unit"),
		stringField(src, "semantics"),
	}
}

func (t *liveRunTailer) parseResources(rows []map[string]any) []map[string]any {
	points := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if pt := t.parseSingleResource(row); pt != nil {
			points = append(points, pt)
		}
	}
	return points
}

func (t *liveRunTailer) parseSingleResource(row map[string]any) map[string]any {
	metric := stringField(row, "metric_name")
	if !liveAllowedMetrics[metric] || (metric == "service_cpu_ticks" && stringField(row, "capture") != "periodic") {
		return nil
	}
	start, okStart := jsonNumberFloat(row["read_started_ns"])
	end, okEnd := jsonNumberFloat(row["read_finished_ns"])
	if !okStart || !okEnd || start < 0 || end < start {
		return nil
	}
	source := map[string]any{
		"metric":    metric,
		"collector": stringField(row, "collector"),
		"name":      stringField(row, "source"),
		"clock_id":  stringField(row, "clock_id"),
		"unit":      stringField(row, "unit"),
		"semantics": stringField(row, "semantics"),
	}
	var val any
	if f, ok := jsonNumberFloat(row["value"]); ok {
		val = f
	}
	missing := stringField(row, "missing_reason")
	if metric == "service_cpu_ticks" {
		key := makeLiveSourceKey(source)
		prev, existed := t.cpuPrevious[key]
		if !existed {
			if len(t.cpuPrevious) >= maxLiveSources {
				for len(t.cpuSourceOrder) > 0 {
					oldest := t.cpuSourceOrder[0]
					t.cpuSourceOrder = t.cpuSourceOrder[1:]
					if _, ok := t.cpuPrevious[oldest]; ok {
						delete(t.cpuPrevious, oldest)
						break
					}
				}
			}
			t.cpuSourceOrder = append(t.cpuSourceOrder, key)
		}
		t.cpuPrevious[key] = row
		val, missing = computeLiveCPUPercent(row, prev, t.maxGapNS)
		source["metric"] = "service_cpu_percent"
		source["unit"] = "%"
	}
	if missing != "" {
		val = nil
	}
	phase := stringField(row, "phase")
	t.maybeAdvanceBaselinePhase(phase)
	seq, _ := jsonNumberInt(row["seq"])
	return map[string]any{
		"source":           source,
		"seq":              seq,
		"utc":              stringField(row, "utc"),
		"read_started_ns":  int64(start),
		"read_finished_ns": int64(end),
		"phase":            phase,
		"request_id":       nullableString(stringField(row, "request_id")),
		"value":            val,
		"missing_reason":   nullableString(missing),
	}
}

func (t *liveRunTailer) maybeAdvanceBaselinePhase(phase string) {
	if phase != "baseline" || t.stopReason != "" {
		return
	}
	done, _ := t.progress["done"].(int)
	curPhase, _ := t.progress["phase"].(string)
	if done == 0 && t.progress["current_case_id"] == nil && curPhase != "formal" && curPhase != "finalizing" {
		t.progress["phase"] = "baseline"
	}
}

type cpuCounterNums struct {
	val, oldVal, hz  float64
	start, end       float64
	oldStart, oldEnd float64
}

func extractCPUCounterNums(cur, prev map[string]any) (cpuCounterNums, bool) {
	var nums cpuCounterNums
	fields := []struct {
		src map[string]any
		key string
		dst *float64
	}{
		{cur, "value", &nums.val},
		{prev, "value", &nums.oldVal},
		{cur, "clock_ticks_per_second", &nums.hz},
		{cur, "read_started_ns", &nums.start},
		{cur, "read_finished_ns", &nums.end},
		{prev, "read_started_ns", &nums.oldStart},
		{prev, "read_finished_ns", &nums.oldEnd},
	}
	for _, f := range fields {
		v, ok := jsonNumberFloat(f.src[f.key])
		if !ok {
			return nums, false
		}
		*f.dst = v
	}
	return nums, nums.hz > 0
}

func computeLiveCPUPercent(cur, prev map[string]any, maxGapNS int64) (any, string) {
	if reason := validateCPUPreconditions(cur, prev); reason != "" {
		return nil, reason
	}
	nums, ok := extractCPUCounterNums(cur, prev)
	if !ok {
		return nil, "invalid_counter"
	}
	if reason := validateCPUCounterOrder(nums); reason != "" {
		return nil, reason
	}
	if reason := validateRawCPUCounters(cur, prev); reason != "" {
		return nil, reason
	}
	deltaNS := (nums.start + nums.end - nums.oldStart - nums.oldEnd) / 2.0
	if deltaNS <= 0 || deltaNS > float64(maxGapNS) {
		return nil, "sampling_gap"
	}
	return (nums.val - nums.oldVal) / nums.hz / (deltaNS / 1e9) * 100.0, ""
}

func validateCPUPreconditions(cur, prev map[string]any) string {
	if reason := stringField(cur, "missing_reason"); reason != "" {
		return reason
	}
	if prev == nil || stringField(prev, "missing_reason") != "" || prev["value"] == nil {
		return "baseline_required"
	}
	if !cpuMatchKeysEqual(cur, prev) {
		return "source_changed"
	}
	return ""
}

func validateCPUCounterOrder(nums cpuCounterNums) string {
	if nums.end < nums.start || nums.oldEnd < nums.oldStart || nums.start < nums.oldEnd {
		return "overlapping_counter_reads"
	}
	if nums.val < nums.oldVal {
		return "counter_reset"
	}
	return ""
}

func cpuMatchKeysEqual(cur, prev map[string]any) bool {
	for _, k := range liveCPUMatchKeys {
		a, okA := cur[k]
		b, okB := prev[k]
		if !okA || !okB || a == nil || b == nil {
			return false
		}
		if jsonScalarKey(a) != jsonScalarKey(b) {
			return false
		}
	}
	return true
}

func jsonScalarKey(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(raw)
}

func validateRawCPUCounters(cur, prev map[string]any) string {
	rawCur, _ := cur["raw_cpu"].(map[string]any)
	rawPrev, _ := prev["raw_cpu"].(map[string]any)
	for _, k := range []string{"user_ticks", "system_ticks"} {
		ct, okC := jsonNumberFloat(rawCur[k])
		pt, okP := jsonNumberFloat(rawPrev[k])
		if !okC || !okP {
			return "invalid_counter"
		}
		if ct < pt {
			return "counter_reset"
		}
	}
	return ""
}

func appendRollingResources(existing, newPoints []map[string]any) []map[string]any {
	combined := make([]map[string]any, 0, len(existing)+len(newPoints))
	combined = append(combined, existing...)
	combined = append(combined, newPoints...)
	counts := make(map[liveSourceKey]int)
	keep := make([]bool, len(combined))
	keptCount := 0
	for i := len(combined) - 1; i >= 0; i-- {
		src, _ := combined[i]["source"].(map[string]any)
		key := makeLiveSourceKey(src)
		c, seen := counts[key]
		if !seen && len(counts) >= maxLiveSources {
			continue
		}
		if c >= liveResourceWindow {
			continue
		}
		counts[key] = c + 1
		keep[i] = true
		keptCount++
	}
	out := make([]map[string]any, 0, keptCount)
	for i, pt := range combined {
		if keep[i] {
			out = append(out, pt)
		}
	}
	return out
}
