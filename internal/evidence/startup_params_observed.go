package evidence

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

var (
	reLlamaNCtx            = regexp.MustCompile(`(?i)\bn_ctx(?:_per_seq|_slot)?\s*=\s*(\d+)`)
	reLlamaNCtxSlot        = regexp.MustCompile(`(?i)\bn_ctx_slot\s*=\s*(\d+)`)
	reLlamaNSlots          = regexp.MustCompile(`(?i)\bn_slots\s*=\s*(\d+)`)
	reLlamaNBatch          = regexp.MustCompile(`(?i)\bn_batch\s*=\s*(\d+)`)
	reLlamaNUbatch         = regexp.MustCompile(`(?i)\bn_ubatch\s*=\s*(\d+)`)
	reLlamaFlashAttn       = regexp.MustCompile(`(?i)\bflash_attn\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaTypeK           = regexp.MustCompile(`(?i)\b(?:type_k|cache_type_k|k_type)\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaTypeV           = regexp.MustCompile(`(?i)\b(?:type_v|cache_type_v|v_type)\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaKVBracketK      = regexp.MustCompile(`(?i)(?:KV self size|llama_kv_cache[^:\r\n]*:\s*size)\s*=[^\r\n]*?\bK\s*\(([A-Za-z0-9_]+)\)`)
	reLlamaKVBracketV      = regexp.MustCompile(`(?i)(?:KV self size|llama_kv_cache[^:\r\n]*:\s*size)\s*=[^\r\n]*?\bV\s*\(([A-Za-z0-9_]+)\)`)
	reLlamaOffload         = regexp.MustCompile(`(?i)offloaded\s+(\d+)\s*/\s*(\d+)\s+layers\s+to\s+GPU`)
	reLlamaDraftModel      = regexp.MustCompile(`(?i)loading draft model\s+'([^']+)'`)
	reLlamaDraftLoadFailed = regexp.MustCompile(`(?i)failed to load draft model`)
	reLlamaDraftBoundary   = regexp.MustCompile(`(?i)(?:loading draft model\s+'[^']+'|creating mtp draft context)`)
	reLlamaSpecInitFailed  = regexp.MustCompile(`(?i)(?:failed to initialize speculative decoding context|speculative decoding not supported by this context|failed to create mtp context)`)
	reLlamaSpecImpl        = regexp.MustCompile(`(?i)adding speculative implementation\s+'([A-Za-z0-9_-]+)'`)
	reLlamaSpecAutoType    = regexp.MustCompile(`(?i)auto-detected speculative type\s+'([A-Za-z0-9_-]+)'`)
	reLlamaSpecTypeKV      = regexp.MustCompile(`(?i)\bspec_type\s*=\s*['"]?([A-Za-z0-9_,-]+)['"]?`)
	reLlamaBuiltinMTP      = regexp.MustCompile(`(?i)creating mtp draft context`)
	reLlamaDraftClamped    = regexp.MustCompile(`(?i)requested draft size\s*\([^)]*\)\s*exceeds the trained block size\s+\d+\s*--\s*clamping to\s+(\d+)`)
	reLlamaSpecDraftNMax   = regexp.MustCompile(`(?i)(?:spec\s+\S+|common_speculative[^\r\n:]*):\s*-\s*n_max\s*=\s*(\d+)\s*,\s*n_min\s*=\s*\d+\s*,\s*p_min\s*=`)
	reLlamaDraftMaxKV      = regexp.MustCompile(`(?i)\b(?:spec_draft_n_max|draft_n_max|draft_max)\s*=\s*(\d+)`)

	reMLXFormalLine = regexp.MustCompile(`\[inferyard-mlx-formal\]\s+max_model_len=(\d+)\s+verified_tuning=(\{[^\r\n]*\})`)

	reVLLMMaxLen  = regexp.MustCompile(`(?i)\bmax_model_len\s*[=:]\s*(\d+)`)
	reVLLMGPUUtil = regexp.MustCompile(`(?i)\bgpu_memory_utilization\s*[=:]\s*([0-9]+(?:\.[0-9]+)?)`)
	reVLLMKVDtype = regexp.MustCompile(`(?i)\bkv_cache_dtype\s*[=:]\s*['"]?([A-Za-z0-9_.-]+)['"]?`)
	reVLLMTP      = regexp.MustCompile(`(?i)\btensor_parallel_size\s*[=:]\s*(\d+)`)
	reVLLMMaxSeqs = regexp.MustCompile(`(?i)\bmax_num_seqs\s*[=:]\s*(\d+)`)

	reNinferKVDtype = regexp.MustCompile(`(?i)\bkv[_-]dtype\s*[=:]\s*([A-Za-z0-9_.-]+)`)
	reNinferMaxCtx  = regexp.MustCompile(`(?i)\bmax[_-]context\s*[=:]\s*(\d+)`)
	reNinferDraft   = regexp.MustCompile(`(?i)\bdraft[_-]tokens\s*[=:]\s*(\d+)`)
)

func extractHTTPObservedParams(
	family string,
	eng map[string]any,
	capabilities map[string]any,
	out map[string]observedStartupParam,
) {
	endpoints, _ := asMap(capabilities["endpoints"])
	if len(endpoints) == 0 {
		return
	}
	switch family {
	case "llama-cpp":
		body := decodeEndpointJSON(endpoints["/props"])
		if len(body) == 0 {
			return
		}
		if dgs, ok := asMap(body["default_generation_settings"]); ok {
			if nCtx, ok := asInt64(dgs["n_ctx"]); ok && nCtx > 0 {
				out["context_size"] = observedStartupParam{value: strconv.FormatInt(nCtx, 10), source: "http_props"}
			}
		}
		if slots, ok := asInt64(body["total_slots"]); ok && slots > 0 {
			out["parallel"] = observedStartupParam{value: strconv.FormatInt(slots, 10), source: "http_props"}
		}
	case "mlx-lm":
		body := decodeEndpointJSON(endpoints["/version"])
		if len(body) == 0 {
			return
		}
		if ml, ok := asInt64(body["max_model_len"]); ok && ml > 0 {
			out["context_size"] = observedStartupParam{value: strconv.FormatInt(ml, 10), source: "http_version"}
		}
		if vt, ok := asMap(body["verified_tuning"]); ok {
			for _, k := range []string{"kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size"} {
				if n, ok := asInt64(vt[k]); ok {
					out[k] = observedStartupParam{value: strconv.FormatInt(n, 10), source: "http_version"}
				}
			}
		}
	case "omlx":
		extractOMLXHTTPObservedParams(eng, endpoints, out)
	case "polystrata", "strata":
		if body := decodeEndpointJSON(endpoints["/v1/status"]); len(body) > 0 {
			if mc, ok := strataReportedContext(body); ok && mc > 0 {
				out["context_size"] = observedStartupParam{value: strconv.FormatInt(mc, 10), source: "http_status"}
				return
			}
		}
		if health := decodeEndpointJSON(endpoints["/health"]); len(health) > 0 {
			if mc, ok := asInt64(health["max_context"]); ok && mc > 0 {
				out["context_size"] = observedStartupParam{value: strconv.FormatInt(mc, 10), source: "http_health"}
			}
		}
	}
}

func extractLogObservedParams(family string, rawLog string, hasDraft bool, out map[string]observedStartupParam) {
	if strings.TrimSpace(rawLog) == "" {
		return
	}
	setLog := func(key, val string) {
		val = strings.TrimSpace(val)
		if val != "" {
			out[key] = observedStartupParam{value: val, source: "startup_log"}
		}
	}
	switch family {
	case "llama-cpp":
		extractLlamaLogParams(rawLog, hasDraft, setLog, out)
	case "mlx-lm":
		if matches := reMLXFormalLine.FindAllStringSubmatch(rawLog, -1); len(matches) > 0 {
			last := matches[len(matches)-1]
			setLog("context_size", last[1])
			var tuning map[string]any
			dec := json.NewDecoder(strings.NewReader(last[2]))
			dec.UseNumber()
			if err := dec.Decode(&tuning); err == nil {
				for _, k := range []string{"kv_bits", "kv_group_size", "quantized_kv_start", "prefill_step_size", "max_kv_size"} {
					if n, ok := asInt64(tuning[k]); ok {
						setLog(k, strconv.FormatInt(n, 10))
					}
				}
			}
		}
	case "vllm":
		if m := lastSubmatch(reVLLMMaxLen, rawLog); m != "" {
			setLog("context_size", m)
		}
		if m := lastSubmatch(reVLLMGPUUtil, rawLog); m != "" {
			setLog("gpu_memory_utilization", m)
		}
		if m := lastSubmatch(reVLLMKVDtype, rawLog); m != "" {
			setLog("kv_cache_dtype", strings.ToLower(m))
		}
		if m := lastSubmatch(reVLLMTP, rawLog); m != "" {
			setLog("tensor_parallel_size", m)
		}
		if m := lastSubmatch(reVLLMMaxSeqs, rawLog); m != "" {
			setLog("max_num_seqs", m)
		}
	case "omlx":
		extractOMLXLogParams(rawLog, setLog)
	case "ninfer":
		if m := lastSubmatch(reNinferMaxCtx, rawLog); m != "" {
			setLog("context_size", m)
		}
		if m := lastSubmatch(reNinferKVDtype, rawLog); m != "" {
			setLog("kv_dtype", strings.ToLower(m))
		}
		if m := lastSubmatch(reNinferDraft, rawLog); m != "" {
			setLog("draft_tokens", m)
		}
	}
}

func extractLlamaLogParams(
	rawLog string,
	hasDraft bool,
	setLog func(key, val string),
	out map[string]observedStartupParam,
) {
	targetLog := llamaTargetStartupLog(rawLog, hasDraft)
	if m := lastSubmatch(reLlamaNCtx, targetLog); m != "" {
		setLog("context_size", m)
	} else if m := lastSubmatch(reLlamaNCtxSlot, rawLog); m != "" {
		setLog("context_size", m)
	}
	if m := lastSubmatch(reLlamaNSlots, rawLog); m != "" {
		setLog("parallel", m)
	}
	if m := lastSubmatch(reLlamaNBatch, targetLog); m != "" {
		setLog("batch_size", m)
	}
	if m := lastSubmatch(reLlamaNUbatch, targetLog); m != "" {
		setLog("ubatch_size", m)
	}
	if m := lastSubmatch(reLlamaFlashAttn, targetLog); m != "" {
		setLog("flash_attention", normalizeBoolToggle(m))
	}
	if m := lastSubmatch(reLlamaTypeK, targetLog); m != "" {
		setLog("kv_cache_type_k", strings.ToLower(m))
	} else if m := lastSubmatch(reLlamaKVBracketK, targetLog); m != "" {
		setLog("kv_cache_type_k", strings.ToLower(m))
	}
	if m := lastSubmatch(reLlamaTypeV, targetLog); m != "" {
		setLog("kv_cache_type_v", strings.ToLower(m))
	} else if m := lastSubmatch(reLlamaKVBracketV, targetLog); m != "" {
		setLog("kv_cache_type_v", strings.ToLower(m))
	}
	if matches := reLlamaOffload.FindAllStringSubmatch(targetLog, -1); len(matches) > 0 {
		last := matches[len(matches)-1]
		offloaded, err1 := strconv.Atoi(last[1])
		total, err2 := strconv.Atoi(last[2])
		if err1 == nil && err2 == nil && total > 0 {
			out["gpu_layers"] = observedStartupParam{
				value:  last[1] + "/" + last[2],
				source: "startup_log",
				full:   offloaded == total,
			}
		}
	}
	extractLlamaSpeculativeLogParams(rawLog, setLog)
}

func extractLlamaSpeculativeLogParams(rawLog string, setLog func(key, val string)) {
	if !reLlamaDraftLoadFailed.MatchString(rawLog) {
		if m := lastSubmatch(reLlamaDraftModel, rawLog); m != "" {
			setLog("draft_model", startupPathBasename(m))
		}
	}
	if reLlamaSpecInitFailed.MatchString(rawLog) {
		return
	}
	if implMatches := reLlamaSpecImpl.FindAllStringSubmatch(rawLog, -1); len(implMatches) > 0 {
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
	} else if m := lastSubmatch(reLlamaSpecAutoType, rawLog); m != "" {
		setLog("spec_type", strings.ToLower(m))
	} else if m := lastSubmatch(reLlamaSpecTypeKV, rawLog); m != "" {
		setLog("spec_type", normalizeSpecTypeList(m))
	} else if reLlamaBuiltinMTP.MatchString(rawLog) {
		setLog("spec_type", "draft-mtp")
	}

	if m := lastSubmatch(reLlamaDraftClamped, rawLog); m != "" {
		setLog("draft_max", m)
	} else if m := lastSubmatch(reLlamaSpecDraftNMax, rawLog); m != "" {
		setLog("draft_max", m)
	} else if m := lastSubmatch(reLlamaDraftMaxKV, rawLog); m != "" {
		setLog("draft_max", m)
	}
}

func hasLlamaDraft(requested map[string]string) bool {
	return requested["draft_model"] != "" || strings.Contains(strings.ToLower(requested["spec_type"]), "draft")
}

func llamaTargetStartupLog(rawLog string, hasDraft bool) string {
	if loc := reLlamaDraftBoundary.FindStringIndex(rawLog); loc != nil {
		return rawLog[:loc[0]]
	}
	if hasDraft {
		if idx := strings.Index(rawLog, startupLogTruncatedSep); idx >= 0 {
			return rawLog[:idx]
		}
	}
	return rawLog
}
