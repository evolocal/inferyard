package llamacpp

import (
	"regexp"
	"strconv"
	"strings"

	"inferyard/internal/engine"
	"inferyard/internal/enginekit/flagparse"
)

var (
	reNCtx            = regexp.MustCompile(`(?i)\bn_ctx(?:_per_seq|_slot)?\s*=\s*(\d+)`)
	reNCtxSlot        = regexp.MustCompile(`(?i)\bn_ctx_slot\s*=\s*(\d+)`)
	reNSlots          = regexp.MustCompile(`(?i)\bn_slots\s*=\s*(\d+)`)
	reNBatch          = regexp.MustCompile(`(?i)\bn_batch\s*=\s*(\d+)`)
	reNUbatch         = regexp.MustCompile(`(?i)\bn_ubatch\s*=\s*(\d+)`)
	reFlashAttn       = regexp.MustCompile(`(?i)\bflash_attn\s*=\s*([A-Za-z0-9_]+)`)
	reTypeK           = regexp.MustCompile(`(?i)\b(?:type_k|cache_type_k|k_type)\s*=\s*([A-Za-z0-9_]+)`)
	reTypeV           = regexp.MustCompile(`(?i)\b(?:type_v|cache_type_v|v_type)\s*=\s*([A-Za-z0-9_]+)`)
	reKVBracketK      = regexp.MustCompile(`(?i)(?:KV self size|llama_kv_cache[^:\r\n]*:\s*size)\s*=[^\r\n]*?\bK\s*\(([A-Za-z0-9_]+)\)`)
	reKVBracketV      = regexp.MustCompile(`(?i)(?:KV self size|llama_kv_cache[^:\r\n]*:\s*size)\s*=[^\r\n]*?\bV\s*\(([A-Za-z0-9_]+)\)`)
	reOffload         = regexp.MustCompile(`(?i)offloaded\s+(\d+)\s*/\s*(\d+)\s+layers\s+to\s+GPU`)
	reDraftModel      = regexp.MustCompile(`(?i)loading draft model\s+'([^']+)'`)
	reDraftLoadFailed = regexp.MustCompile(`(?i)failed to load draft model`)
	reDraftBoundary   = regexp.MustCompile(`(?i)(?:loading draft model\s+'[^']+'|creating mtp draft context)`)
	reSpecInitFailed  = regexp.MustCompile(`(?i)(?:failed to initialize speculative decoding context|speculative decoding not supported by this context|failed to create mtp context)`)
	reSpecImpl        = regexp.MustCompile(`(?i)adding speculative implementation\s+'([A-Za-z0-9_-]+)'`)
	reSpecAutoType    = regexp.MustCompile(`(?i)auto-detected speculative type\s+'([A-Za-z0-9_-]+)'`)
	reSpecTypeKV      = regexp.MustCompile(`(?i)\bspec_type\s*=\s*['"]?([A-Za-z0-9_,-]+)['"]?`)
	reBuiltinMTP      = regexp.MustCompile(`(?i)creating mtp draft context`)
	reDraftClamped    = regexp.MustCompile(`(?i)requested draft size\s*\([^)]*\)\s*exceeds the trained block size\s+\d+\s*--\s*clamping to\s+(\d+)`)
	reSpecDraftNMax   = regexp.MustCompile(`(?i)(?:spec\s+\S+|common_speculative[^\r\n:]*):\s*-\s*n_max\s*=\s*(\d+)\s*,\s*n_min\s*=\s*\d+\s*,\s*p_min\s*=`)
	reDraftMaxKV      = regexp.MustCompile(`(?i)\b(?:spec_draft_n_max|draft_n_max|draft_max)\s*=\s*(\d+)`)
)

func (*Driver) ExtractRequestedParams(in engine.RequestedParamsInput) map[string]string {
	out := map[string]string{}
	if in.HasCtx && in.ExpectedCtx > 0 {
		out["context_size"] = strconv.FormatInt(in.ExpectedCtx, 10)
	}
	flagparse.ExtractFlagTable(in.Args, map[string][]string{
		"context_size":    {"-c", "--ctx-size"},
		"flash_attention": {"-fa", "--flash-attn"},
		"kv_cache_type_k": {"-ctk", "--cache-type-k"},
		"kv_cache_type_v": {"-ctv", "--cache-type-v"},
		"batch_size":      {"-b", "--batch-size"},
		"ubatch_size":     {"-ub", "--ubatch-size"},
		"gpu_layers":      {"-ngl", "--gpu-layers", "--n-gpu-layers"},
		"parallel":        {"-np", "--parallel"},
		"draft_model":     {"-md", "--model-draft", "--spec-draft-model"},
		"draft_max":       {"--spec-draft-n-max", "--draft-max", "--draft-n", "--draft"},
		"spec_type":       {"--spec-type"},
	}, map[string]bool{"-fa": true, "--flash-attn": true}, nil, out)
	if dm, ok := out["draft_model"]; ok {
		out["draft_model"] = flagparse.PathBasename(dm)
	}
	return out
}

func (*Driver) ExtractHTTPObservedParams(in engine.HTTPObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	body := flagparse.DecodeEndpointJSON(in.Endpoints["/props"])
	if len(body) == 0 {
		return out
	}
	if dgs, ok := flagparse.AsMap(body["default_generation_settings"]); ok {
		if nCtx, ok := flagparse.AsInt64(dgs["n_ctx"]); ok && nCtx > 0 {
			out["context_size"] = engine.ObservedParam{Value: strconv.FormatInt(nCtx, 10), Source: "http_props"}
		}
	}
	if slots, ok := flagparse.AsInt64(body["total_slots"]); ok && slots > 0 {
		out["parallel"] = engine.ObservedParam{Value: strconv.FormatInt(slots, 10), Source: "http_props"}
	}
	return out
}

func (*Driver) ExtractLogObservedParams(in engine.LogObservedInput) map[string]engine.ObservedParam {
	out := map[string]engine.ObservedParam{}
	if strings.TrimSpace(in.RawLog) == "" {
		return out
	}
	setLog := func(key, val string) {
		if v := strings.TrimSpace(val); v != "" {
			out[key] = engine.ObservedParam{Value: v, Source: "startup_log"}
		}
	}
	targetLog := targetStartupLog(in.RawLog, in.HasDraft)
	if m := flagparse.LastSubmatch(reNCtx, targetLog); m != "" {
		setLog("context_size", m)
	} else if m := flagparse.LastSubmatch(reNCtxSlot, in.RawLog); m != "" {
		setLog("context_size", m)
	}
	if m := flagparse.LastSubmatch(reNSlots, in.RawLog); m != "" {
		setLog("parallel", m)
	}
	if m := flagparse.LastSubmatch(reNBatch, targetLog); m != "" {
		setLog("batch_size", m)
	}
	if m := flagparse.LastSubmatch(reNUbatch, targetLog); m != "" {
		setLog("ubatch_size", m)
	}
	if m := flagparse.LastSubmatch(reFlashAttn, targetLog); m != "" {
		setLog("flash_attention", flagparse.NormalizeBoolToggle(m))
	}
	if m := flagparse.LastSubmatch(reTypeK, targetLog); m != "" {
		setLog("kv_cache_type_k", strings.ToLower(m))
	} else if m := flagparse.LastSubmatch(reKVBracketK, targetLog); m != "" {
		setLog("kv_cache_type_k", strings.ToLower(m))
	}
	if m := flagparse.LastSubmatch(reTypeV, targetLog); m != "" {
		setLog("kv_cache_type_v", strings.ToLower(m))
	} else if m := flagparse.LastSubmatch(reKVBracketV, targetLog); m != "" {
		setLog("kv_cache_type_v", strings.ToLower(m))
	}
	if matches := reOffload.FindAllStringSubmatch(targetLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		offloaded, err1 := strconv.Atoi(last[1])
		total, err2 := strconv.Atoi(last[2])
		if err1 == nil && err2 == nil && total > 0 {
			out["gpu_layers"] = engine.ObservedParam{
				Value:  last[1] + "/" + last[2],
				Source: "startup_log",
				Full:   offloaded == total,
			}
		}
	}
	extractSpeculativeLogParams(in.RawLog, setLog)
	return out
}

func extractSpeculativeLogParams(rawLog string, setLog func(key, val string)) {
	if !reDraftLoadFailed.MatchString(rawLog) {
		if m := flagparse.LastSubmatch(reDraftModel, rawLog); m != "" {
			setLog("draft_model", flagparse.PathBasename(m))
		}
	}
	if reSpecInitFailed.MatchString(rawLog) {
		return
	}
	if implMatches := reSpecImpl.FindAllStringSubmatch(rawLog, -1); len(implMatches) > 0 {
		seen := make(map[string]bool, len(implMatches))
		types := make([]string, 0, len(implMatches))
		for _, m := range implMatches {
			t := strings.ToLower(strings.TrimSpace(m[1]))
			if t != "" && !seen[t] {
				seen[t] = true
				types = append(types, t)
			}
		}
		if len(types) > 0 {
			setLog("spec_type", strings.Join(types, ","))
		}
	} else if m := flagparse.LastSubmatch(reSpecAutoType, rawLog); m != "" {
		setLog("spec_type", strings.ToLower(m))
	} else if m := flagparse.LastSubmatch(reSpecTypeKV, rawLog); m != "" {
		setLog("spec_type", flagparse.NormalizeSpecTypeList(m))
	} else if reBuiltinMTP.MatchString(rawLog) {
		setLog("spec_type", "draft-mtp")
	}

	if m := flagparse.LastSubmatch(reDraftClamped, rawLog); m != "" {
		setLog("draft_max", m)
	} else if m := flagparse.LastSubmatch(reSpecDraftNMax, rawLog); m != "" {
		setLog("draft_max", m)
	} else if m := flagparse.LastSubmatch(reDraftMaxKV, rawLog); m != "" {
		setLog("draft_max", m)
	}
}

func targetStartupLog(rawLog string, hasDraft bool) string {
	if loc := reDraftBoundary.FindStringIndex(rawLog); loc != nil {
		return rawLog[:loc[0]]
	}
	if hasDraft {
		if idx := strings.Index(rawLog, flagparse.StartupLogTruncatedSep); idx >= 0 {
			return rawLog[:idx]
		}
	}
	return rawLog
}

// MatchStartupParam applies llama.cpp-specific verification semantics for
// speculative type lists and GPU layer offload ratios.
func (*Driver) MatchStartupParam(key, req string, obs engine.ObservedParam) (bool, bool) {
	switch key {
	case "spec_type":
		return flagparse.NormalizeSpecTypeList(req) == flagparse.NormalizeSpecTypeList(obs.Value), true
	case "gpu_layers":
		reqLow := strings.ToLower(strings.TrimSpace(req))
		if reqLow == "auto" || reqLow == "all" || reqLow == "-1" {
			return obs.Value != "", true
		}
		if reqInt, err := strconv.Atoi(reqLow); err == nil {
			if reqInt == 0 {
				return strings.HasPrefix(obs.Value, "0/"), true
			}
			if offStr, totalStr, ok := strings.Cut(obs.Value, "/"); ok {
				offInt, err2 := strconv.Atoi(offStr)
				totalInt, err3 := strconv.Atoi(totalStr)
				if err2 == nil && err3 == nil {
					return offInt == reqInt || (obs.Full && reqInt >= totalInt), true
				}
			}
		}
		return strings.EqualFold(strings.TrimSpace(req), strings.TrimSpace(obs.Value)), true
	default:
		return false, false
	}
}
