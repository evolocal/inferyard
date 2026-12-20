package adapters

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/evidence"
)

var (
	strataLoadedRe = regexp.MustCompile(`^strata:model_loaded(?:\{[^}]*\})?\s+(\S+)(?:\s+\S+)?$`)
	promPrefixRe   = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*`)
	promSampleRe   = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})?[ \t]+(\S+)(?:[ \t]+(\S+))?$`)
	promLabelRe    = regexp.MustCompile(`^\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*=\s*"((?:[^"\\\n]|\\[\\"n])*)"\s*`)
	promRequired   = map[string][]string{
		"llama-cpp": {"llamacpp:requests_processing", "llamacpp:requests_deferred"},
		"mlx-lm":    {"engine_fit:num_requests_running", "engine_fit:num_requests_waiting", "engine_fit:poisoned"},
		"vllm":      {"vllm:num_requests_running", "vllm:num_requests_waiting"},
	}
	promOptional = map[string][]string{
		"vllm": {"vllm:num_requests_swapped"},
	}
)

// ValidateLocalQueue validates a queue sample and computes idle status matching local_engines/protocol.py:queue.
func ValidateLocalQueue(
	family, servedModel string,
	rawMetrics *string,
	observation map[string]any,
) (map[string]any, error) {
	_ = servedModel
	if family == "omlx" {
		if rawMetrics != nil || observation == nil {
			return nil, &FitTransportError{Reason: "omlx_status_invalid"}
		}
		active, aOK := asNonNegInt(observation["active_requests"])
		waiting, wOK := asNonNegInt(observation["waiting_requests"])
		loading, lOK := asNonNegInt(observation["models_loading"])
		if observation["status"] != "ok" || !aOK || !wOK || !lOK {
			return nil, &FitTransportError{Reason: "omlx_status_invalid"}
		}
		return map[string]any{
			"idle":             active == 0 && waiting == 0 && loading == 0,
			"active_requests":  active,
			"waiting_requests": waiting,
			"models_loading":   loading,
		}, nil
	}
	if IsStrataFamily(family) {
		if rawMetrics != nil {
			if err := verifyStrataPrometheusLoaded(*rawMetrics); err != nil {
				return nil, err
			}
			return parseIdleMetricsWithReason("llama-cpp", *rawMetrics)
		}
		if observation == nil {
			return nil, &FitTransportError{Reason: "polystrata_status_invalid"}
		}
		busy, bOK := observation["busy"].(bool)
		if !bOK {
			return nil, &FitTransportError{Reason: "polystrata_status_invalid"}
		}
		if loaded, has := observation["loaded"]; has && loaded != true {
			return nil, &FitTransportError{Reason: "polystrata_model_not_loaded"}
		}
		queued, qOK := asNonNegInt(observation["queued"])
		if !qOK {
			return nil, &FitTransportError{Reason: "polystrata_status_invalid"}
		}
		return map[string]any{"idle": !busy && queued == 0, "busy": busy, "queued": queued}, nil
	}
	if rawMetrics == nil {
		return nil, &FitTransportError{Reason: "missing_idle_metrics"}
	}
	return parseIdleMetricsWithReason(family, *rawMetrics)
}

func verifyStrataPrometheusLoaded(rawMetrics string) error {
	for _, line := range strings.Split(rawMetrics, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if m := strataLoadedRe.FindStringSubmatch(s); m != nil {
			v, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				return &FitTransportError{Reason: "invalid_metrics_value"}
			}
			if v != 1.0 {
				return &FitTransportError{Reason: "polystrata_model_not_loaded"}
			}
		}
	}
	return nil
}

func parseIdleMetricsWithReason(family, text string) (map[string]any, error) {
	if parsed, err := evidence.ParseLocalIdleMetrics(family, text); err == nil {
		return parsed, nil
	}
	return nil, diagnoseIdleMetricsError(family, text)
}

func diagnoseIdleMetricsError(family, text string) error {
	req, ok := promRequired[family]
	if !ok {
		return &FitTransportError{Reason: "unsupported_engine"}
	}
	relevant := append(append([]string(nil), req...), promOptional[family]...)
	seen := map[string]bool{}
	labelSets := make(map[string]map[string]bool, len(relevant))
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
			return &FitTransportError{Reason: "invalid_metrics_sample"}
		}
		lKey, err := canonicalPromLabelKey(m[2])
		if err != nil {
			return err
		}
		sKey := m[1] + "\x01" + lKey
		if seen[sKey] {
			return &FitTransportError{Reason: "duplicate_metrics_series"}
		}
		val, vErr := strconv.ParseFloat(m[3], 64)
		if vErr != nil || math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || math.Trunc(val) != val {
			return &FitTransportError{Reason: "invalid_metrics_value"}
		}
		if m[4] != "" {
			if tsVal, tErr := strconv.ParseFloat(m[4], 64); tErr != nil || math.IsNaN(tsVal) || math.IsInf(tsVal, 0) {
				return &FitTransportError{Reason: "invalid_metrics_value"}
			}
		}
		seen[sKey] = true
		labelSets[m[1]][lKey] = true
	}
	for _, n := range req {
		if len(labelSets[n]) == 0 {
			return &FitTransportError{Reason: "missing_idle_metrics"}
		}
	}
	return &FitTransportError{Reason: "incomplete_idle_metrics_series"}
}

func canonicalPromLabelKey(raw string) (string, error) {
	vals := map[string]string{}
	rem := raw
	for strings.TrimSpace(rem) != "" {
		m := promLabelRe.FindStringSubmatchIndex(rem)
		if m == nil {
			return "", &FitTransportError{Reason: "invalid_metrics_labels"}
		}
		k := rem[m[2]:m[3]]
		if _, dup := vals[k]; dup {
			return "", &FitTransportError{Reason: "invalid_metrics_labels"}
		}
		vals[k] = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `\n`, "\n").Replace(rem[m[4]:m[5]])
		rem = rem[m[1]:]
		if rem != "" {
			if !strings.HasPrefix(rem, ",") {
				return "", &FitTransportError{Reason: "invalid_metrics_labels"}
			}
			rem = rem[1:]
		}
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(vals[k])
		b.WriteByte('\x00')
	}
	return b.String(), nil
}
