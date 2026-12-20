package evidence

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

var (
	localRequiredMetrics = map[string][]string{
		"llama-cpp": {"llamacpp:requests_processing", "llamacpp:requests_deferred"},
		"mlx-lm":    {"engine_fit:num_requests_running", "engine_fit:num_requests_waiting", "engine_fit:poisoned"},
		"vllm":      {"vllm:num_requests_running", "vllm:num_requests_waiting"},
	}
	localOptionalMetrics = map[string][]string{
		"vllm": {"vllm:num_requests_swapped"},
	}
	promPrefixRe   = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*`)
	promSampleRe   = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})?[ \t]+(\S+)(?:[ \t]+(\S+))?$`)
	promLabelRe    = regexp.MustCompile(`^\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*=\s*"((?:[^"\\\n]|\\[\\"n])*)"\s*`)
	strataLoadedRe = regexp.MustCompile(`^strata:model_loaded(?:\{[^}]*\})?\s+(\S+)(?:\s+\S+)?$`)
)

func parsePromLabels(raw string) ([][2]string, string, error) {
	vals := map[string]string{}
	rem := raw
	for strings.TrimSpace(rem) != "" {
		m := promLabelRe.FindStringSubmatchIndex(rem)
		if m == nil {
			return nil, "", NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		k := rem[m[2]:m[3]]
		if _, dup := vals[k]; dup {
			return nil, "", NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		vals[k] = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, "\n").Replace(rem[m[4]:m[5]])
		rem = rem[m[1]:]
		if rem != "" {
			if !strings.HasPrefix(rem, ",") {
				return nil, "", NewEvidenceError("local_engine_queue_evidence_invalid")
			}
			rem = rem[1:]
		}
	}
	pairs := make([][2]string, 0, len(vals))
	for k, v := range vals {
		pairs = append(pairs, [2]string{k, v})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i][0] < pairs[j][0] })
	var sb strings.Builder
	for _, p := range pairs {
		sb.WriteString(p[0])
		sb.WriteByte('=')
		sb.WriteString(p[1])
		sb.WriteByte('\x00')
	}
	return pairs, sb.String(), nil
}

// ParseLocalIdleMetrics parses Prometheus /metrics text into the canonical idle queue observation.
func ParseLocalIdleMetrics(engine, text string) (map[string]any, error) {
	req, ok := localRequiredMetrics[engine]
	if !ok {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	relevant := append(append([]string(nil), req...), localOptionalMetrics[engine]...)
	type seriesKey struct{ name, labelsKey string }
	type seriesVal struct {
		name   string
		labels [][2]string
		value  float64
	}
	samples := map[seriesKey]seriesVal{}
	labelSets := map[string]map[string]bool{}
	for _, name := range relevant {
		labelSets[name] = map[string]bool{}
	}
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		prefix := promPrefixRe.FindString(line)
		if prefix == "" || !slices.Contains(relevant, prefix) {
			continue
		}
		m := promSampleRe.FindStringSubmatch(line)
		if m == nil {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		name, rawLabels, rawVal, ts := m[1], m[2], m[3], m[4]
		pairs, lKey, err := parsePromLabels(rawLabels)
		if err != nil {
			return nil, err
		}
		sKey := seriesKey{name: name, labelsKey: lKey}
		if _, dup := samples[sKey]; dup {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		val, vErr := strconv.ParseFloat(rawVal, 64)
		if vErr != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || math.Trunc(val) != val {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		if ts != "" {
			if tsVal, tErr := strconv.ParseFloat(ts, 64); tErr != nil || math.IsNaN(tsVal) || math.IsInf(tsVal, 0) {
				return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
			}
		}
		samples[sKey] = seriesVal{name: name, labels: pairs, value: val}
		labelSets[name][lKey] = true
	}
	for _, n := range req {
		if len(labelSets[n]) == 0 {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
	}
	firstSet := labelSets[req[0]]
	for _, n := range req[1:] {
		if len(labelSets[n]) != len(firstSet) {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		for k := range firstSet {
			if !labelSets[n][k] {
				return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
			}
		}
	}
	ordered := make([]seriesVal, 0, len(samples))
	allZero := true
	for _, sv := range samples {
		if sv.value != 0 {
			allZero = false
		}
		ordered = append(ordered, sv)
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].name != ordered[j].name {
			return ordered[i].name < ordered[j].name
		}
		li, lj := ordered[i].labels, ordered[j].labels
		for k := 0; k < len(li) && k < len(lj); k++ {
			if li[k] != lj[k] {
				if li[k][0] != lj[k][0] {
					return li[k][0] < lj[k][0]
				}
				return li[k][1] < lj[k][1]
			}
		}
		return len(li) < len(lj)
	})
	rows := make([]any, 0, len(ordered))
	for _, sv := range ordered {
		lblMap := map[string]any{}
		for _, p := range sv.labels {
			lblMap[p[0]] = p[1]
		}
		rows = append(rows, map[string]any{"metric": sv.name, "labels": lblMap, "value": sv.value})
	}
	return map[string]any{"idle": allZero, "source": "/metrics", "values": rows}, nil
}

// VerifyLocalQueue recomputes queue idle observation for any supported local engine family.
func VerifyLocalQueue(family, servedModel string, rawMetrics *string, observation map[string]any) (map[string]any, error) {
	_ = servedModel
	if family == "omlx" {
		if rawMetrics != nil || observation == nil {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		active, aOk := asNonNegInt(observation["active_requests"])
		waiting, wOk := asNonNegInt(observation["waiting_requests"])
		loading, lOk := asNonNegInt(observation["models_loading"])
		if observation["status"] != "ok" || !aOk || !wOk || !lOk {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		return map[string]any{"idle": active == 0 && waiting == 0 && loading == 0, "active_requests": active, "waiting_requests": waiting, "models_loading": loading}, nil
	}
	if isEvidenceRuntimeConfigFamily(family) {
		if rawMetrics != nil {
			for _, line := range strings.Split(*rawMetrics, "\n") {
				s := strings.TrimSpace(line)
				if s != "" && !strings.HasPrefix(s, "#") {
					if m := strataLoadedRe.FindStringSubmatch(s); m != nil {
						if v, err := strconv.ParseFloat(m[1], 64); err != nil || v != 1.0 {
							return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
						}
					}
				}
			}
			return ParseLocalIdleMetrics("llama-cpp", *rawMetrics)
		}
		busy, bOk := observation["busy"].(bool)
		queued, qOk := asNonNegInt(observation["queued"])
		if observation == nil || !bOk || !qOk {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		if loaded, has := observation["loaded"]; has && loaded != true {
			return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
		}
		return map[string]any{"idle": !busy && queued == 0, "busy": busy, "queued": queued}, nil
	}
	if rawMetrics == nil {
		return nil, NewEvidenceError("local_engine_queue_evidence_invalid")
	}
	return ParseLocalIdleMetrics(family, *rawMetrics)
}
