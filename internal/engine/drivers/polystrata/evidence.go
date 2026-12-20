package polystrata

import (
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/flagparse"
)

const maxConfigBytes = 256 * 1024

func (*Driver) ExtractRequestedParams(in engine.RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	cliMeta := map[string]string{}
	flagparse.ExtractFlagTable(in.Args, map[string][]string{
		"config": {"--config"},
	}, nil, nil, cliMeta)
	cfgPath := strings.TrimSpace(cliMeta["config"])
	if cfgPath == "" {
		cfgPath, _ = in.EngineConfig["polystrata_config_path"].(string)
		cfgPath = strings.TrimSpace(cfgPath)
	}
	if payload := flagparse.ReadBoundedJSONObject(cfgPath, maxConfigBytes); payload != nil {
		extractPayloadParams(payload, out)
	}
	cliOverrides := map[string]string{}
	flagparse.ExtractFlagTable(in.Args, map[string][]string{
		"context_size": {"--max-context", "--max-ctx"},
		"parallel":     {"--parallel"},
		"backend":      {"--backend"},
	}, nil, nil, cliOverrides)
	if v, ok := flagparse.ParsePositiveIntString(cliOverrides["context_size"]); ok {
		out["context_size"] = v
	}
	if v, ok := flagparse.ParsePositiveIntString(cliOverrides["parallel"]); ok {
		out["parallel"] = v
	}
	if b := strings.ToLower(strings.TrimSpace(cliOverrides["backend"])); b != "" {
		out["backend"] = b
	}
	return out
}

func extractPayloadParams(payload map[string]any, out map[string]string) {
	innerArgs := make([]string, 0)
	if rawArgs, ok := flagparse.AsSlice(payload["args"]); ok {
		for _, item := range rawArgs {
			if s, sOK := item.(string); sOK {
				innerArgs = append(innerArgs, s)
			}
		}
	}
	extracted := map[string]string{}
	if len(innerArgs) > 0 {
		flagparse.ExtractFlagTable(innerArgs, map[string][]string{
			"context_size": {"--max-context", "--max-ctx"},
			"parallel":     {"--parallel"},
			"draft_model":  {"--draft-model"},
			"mtp":          {"--mtp"},
			"vision":       {"--vision"},
		}, nil, map[string]bool{"--vision": true}, extracted)
	}

	if v, ok := flagparse.ParsePositiveIntString(extracted["context_size"]); ok {
		out["context_size"] = v
	} else if n, ok := flagparse.AsInt64(payload["context"]); ok && n > 0 {
		out["context_size"] = strconv.FormatInt(n, 10)
	}
	if v, ok := flagparse.ParsePositiveIntString(extracted["parallel"]); ok {
		out["parallel"] = v
	} else if n, ok := flagparse.AsInt64(payload["parallel"]); ok && n > 0 {
		out["parallel"] = strconv.FormatInt(n, 10)
	}
	if b, ok := payload["backend"].(string); ok {
		if norm := strings.ToLower(strings.TrimSpace(b)); norm != "" {
			out["backend"] = norm
		}
	}
	if dm := strings.TrimSpace(extracted["draft_model"]); dm != "" {
		out["draft_model"] = flagparse.PathBasename(dm)
	}
	if mtp := strings.TrimSpace(extracted["mtp"]); mtp != "" {
		if v, ok := flagparse.ParsePositiveIntString(mtp); ok {
			out["draft_max"] = v
		} else if out["draft_model"] == "" {
			out["draft_model"] = flagparse.PathBasename(mtp)
		}
	}
	if out["draft_model"] == "" {
		if qMTP, ok := payload["qwen4_mtp"].(string); ok && strings.TrimSpace(qMTP) != "" {
			out["draft_model"] = flagparse.PathBasename(qMTP)
		}
	}
	if mode, ok := payload["qwen4_mtp_mode"].(string); ok && strings.TrimSpace(mode) != "" {
		out["mtp_mode"] = strings.ToLower(strings.TrimSpace(mode))
	}
	if vis := strings.TrimSpace(extracted["vision"]); vis != "" {
		out["vision"] = flagparse.NormalizeBoolToggle(vis)
	} else if vMap, ok := flagparse.AsMap(payload["vision"]); ok && len(vMap) > 0 {
		out["vision"] = "on"
	} else if vBool, ok := payload["vision"].(bool); ok && vBool {
		out["vision"] = "on"
	}
}

func (*Driver) ExtractHTTPObservedParams(in engine.HTTPObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	if body := flagparse.DecodeEndpointJSON(in.Endpoints["/v1/status"]); len(body) > 0 {
		if mc, ok := reportedContext(body); ok && mc > 0 {
			out["context_size"] = engine.ObservedParam{Value: strconv.FormatInt(mc, 10), Source: "http_status"}
			return out
		}
	}
	if health := flagparse.DecodeEndpointJSON(in.Endpoints["/health"]); len(health) > 0 {
		if mc, ok := flagparse.AsInt64(health["max_context"]); ok && mc > 0 {
			out["context_size"] = engine.ObservedParam{Value: strconv.FormatInt(mc, 10), Source: "http_health"}
		}
	}
	return out
}

func reportedContext(payload map[string]any) (int64, bool) {
	ctxMap, _ := flagparse.AsMap(payload["context"])
	for _, c := range []any{payload["max_context"], payload["cache_max_tokens"], ctxMap["max_positions"], ctxMap["native"]} {
		if n, ok := flagparse.AsPosInt(c); ok {
			return n, true
		}
	}
	return 0, false
}

func (*Driver) ExtractLogObservedParams(_ engine.LogObservedInput) map[string]engine.ObservedParam {
	return map[string]engine.ObservedParam{}
}
