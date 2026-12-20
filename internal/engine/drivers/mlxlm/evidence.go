package mlxlm

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/flagparse"
)

var reMLXFormalLine = regexp.MustCompile(`\[inferyard-mlx-formal\]\s+max_model_len=(\d+)\s+verified_tuning=(\{[^\r\n]*\})`)

func (*Driver) ExtractRequestedParams(in engine.RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	flagparse.ExtractFlagTable(in.Args, map[string][]string{
		"context_size":       {"--max-model-len"},
		"kv_bits":            {"--kv-bits"},
		"kv_group_size":      {"--kv-group-size"},
		"quantized_kv_start": {"--quantized-kv-start"},
		"prefill_step_size":  {"--prefill-step-size"},
		"max_kv_size":        {"--max-kv-size"},
	}, nil, nil, out)
	return out
}

func (*Driver) ExtractHTTPObservedParams(in engine.HTTPObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	body := flagparse.DecodeEndpointJSON(in.Endpoints["/version"])
	if len(body) == 0 {
		return out
	}
	if ml, ok := flagparse.AsInt64(body["max_model_len"]); ok && ml > 0 {
		out["context_size"] = engine.ObservedParam{Value: strconv.FormatInt(ml, 10), Source: "http_version"}
	}
	if vt, ok := flagparse.AsMap(body["verified_tuning"]); ok {
		for _, k := range []string{"kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size"} {
			if n, ok := flagparse.AsInt64(vt[k]); ok {
				out[k] = engine.ObservedParam{Value: strconv.FormatInt(n, 10), Source: "http_version"}
			}
		}
	}
	return out
}

func (*Driver) ExtractLogObservedParams(in engine.LogObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	matches := reMLXFormalLine.FindAllStringSubmatch(in.RawLog, -1)
	if len(matches) == 0 {
		return out
	}
	last := matches[len(matches)-1]
	if v := strings.TrimSpace(last[1]); v != "" {
		out["context_size"] = engine.ObservedParam{Value: v, Source: "startup_log"}
	}
	var tuning map[string]any
	dec := json.NewDecoder(strings.NewReader(last[2]))
	dec.UseNumber()
	if err := dec.Decode(&tuning); err == nil {
		for _, k := range []string{"kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size"} {
			if n, ok := flagparse.AsInt64(tuning[k]); ok {
				out[k] = engine.ObservedParam{Value: strconv.FormatInt(n, 10), Source: "startup_log"}
			}
		}
	}
	return out
}
