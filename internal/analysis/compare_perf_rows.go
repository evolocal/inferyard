package analysis

import "strings"

type perfMetricKey struct {
	code      string
	statistic string
	category  any
	caseID    any
	source    any
	sortKey   string
}

func indexPerfMetrics(td *TrialData) (map[string][]map[string]any, map[string]perfMetricKey) {
	reqByID := map[string]map[string]any{}
	for _, r := range td.Requests {
		if rid, ok := r["request_id"].(string); ok {
			reqByID[rid] = r
		}
	}
	indexed := map[string][]map[string]any{}
	keys := map[string]perfMetricKey{}
	for _, m := range asMapSlice(td.Summary["metric_observations"]) {
		code := asString(m["metric_id"])
		if !strings.HasPrefix(code, "L") && !strings.HasPrefix(code, "C") {
			continue
		}
		var caseVal any
		if isTruthy(m["request_id"]) {
			if req, ok := reqByID[asString(m["request_id"])]; ok {
				caseVal = req["case_id"]
			}
		}
		stat, cat, src := asString(m["statistic"]), asMap(m["group"])["category"], m["source"]
		sk := pythonTupleRepr(code, stat, cat, caseVal, src)
		indexed[sk] = append(indexed[sk], m)
		keys[sk] = perfMetricKey{
			code: code, statistic: stat, category: cat, caseID: caseVal, source: src, sortKey: sk,
		}
	}
	return indexed, keys
}

func perfRow(key perfMetricKey, a, b map[string]any, allowed bool, reasons []string, extra map[string]any) map[string]any {
	var unit, leftVal, rightVal, diff any
	if a != nil {
		unit = a["unit"]
		if IsFinite(a["value"]) {
			leftVal = a["value"]
		}
	} else if b != nil {
		unit = b["unit"]
	}
	if b != nil && IsFinite(b["value"]) {
		rightVal = b["value"]
	}
	if allowed {
		diff = subScalar(b["value"], a["value"])
	}
	leftLimits, rightLimits := []any{}, []any{}
	if a != nil {
		if s, ok := toAnySlice(a["limitations"]); ok {
			leftLimits = s
		}
	}
	if b != nil {
		if s, ok := toAnySlice(b["limitations"]); ok {
			rightLimits = s
		}
	}
	if reasons == nil {
		reasons = []string{}
	}
	row := map[string]any{
		"metric_id": key.code, "statistic": key.statistic, "category": key.category,
		"case_id": key.caseID, "source": key.source, "unit": unit,
		"left": leftVal, "right": rightVal, "difference": diff, "eligible": allowed,
		"reasons": reasons, "left_limits": leftLimits, "right_limits": rightLimits,
	}
	for k, v := range extra {
		row[k] = v
	}
	return row
}
