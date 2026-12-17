package evidence

import (
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// StartupParametersDefinition identifies the structured startup parameter verification payload.
const StartupParametersDefinition = "startup-parameters.v1"

const (
	startupLogHeadBytes    = 64 * 1024
	startupLogTailBytes    = 16 * 1024
	startupLogTruncatedSep = "\n...\n"
)

var (
	reLlamaNCtx          = regexp.MustCompile(`(?i)\bn_ctx(?:_per_seq|_slot)?\s*=\s*(\d+)`)
	reLlamaNCtxSlot      = regexp.MustCompile(`(?i)\bn_ctx_slot\s*=\s*(\d+)`)
	reLlamaNSlots        = regexp.MustCompile(`(?i)\bn_slots\s*=\s*(\d+)`)
	reLlamaNBatch        = regexp.MustCompile(`(?i)\bn_batch\s*=\s*(\d+)`)
	reLlamaNUbatch       = regexp.MustCompile(`(?i)\bn_ubatch\s*=\s*(\d+)`)
	reLlamaFlashAttn     = regexp.MustCompile(`(?i)\bflash_attn\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaTypeK         = regexp.MustCompile(`(?i)\b(?:type_k|cache_type_k|k_type)\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaTypeV         = regexp.MustCompile(`(?i)\b(?:type_v|cache_type_v|v_type)\s*=\s*([A-Za-z0-9_]+)`)
	reLlamaKVBracketK    = regexp.MustCompile(`(?i)(?:KV self size|llama_kv_cache[^:\r\n]*:\s*size)\s*=[^\r\n]*?\bK\s*\(([A-Za-z0-9_]+)\)`)
	reLlamaKVBracketV    = regexp.MustCompile(`(?i)(?:KV self size|llama_kv_cache[^:\r\n]*:\s*size)\s*=[^\r\n]*?\bV\s*\(([A-Za-z0-9_]+)\)`)
	reLlamaOffload       = regexp.MustCompile(`(?i)offloaded\s+(\d+)\s*/\s*(\d+)\s+layers\s+to\s+GPU`)
	reLlamaDraftModel    = regexp.MustCompile(`(?i)loading draft model\s+'([^']+)'`)
	reLlamaDraftBoundary = regexp.MustCompile(`(?i)(?:loading draft model\s+'[^']+'|creating mtp draft context)`)
	reMLXFormalLine      = regexp.MustCompile(`\[inferyard-mlx-formal\]\s+max_model_len=(\d+)\s+verified_tuning=(\{[^\r\n]*\})`)
	reVLLMMaxLen         = regexp.MustCompile(`(?i)\bmax_model_len\s*[=:]\s*(\d+)`)
	reVLLMGPUUtil        = regexp.MustCompile(`(?i)\bgpu_memory_utilization\s*[=:]\s*([0-9]+(?:\.[0-9]+)?)`)
	reVLLMKVDtype        = regexp.MustCompile(`(?i)\bkv_cache_dtype\s*[=:]\s*['"]?([A-Za-z0-9_.-]+)['"]?`)
	reVLLMTP             = regexp.MustCompile(`(?i)\btensor_parallel_size\s*[=:]\s*(\d+)`)
	reVLLMMaxSeqs        = regexp.MustCompile(`(?i)\bmax_num_seqs\s*[=:]\s*(\d+)`)
	reNinferKVDtype      = regexp.MustCompile(`(?i)\bkv[_-]dtype\s*[=:]\s*([A-Za-z0-9_.-]+)`)
	reNinferMaxCtx       = regexp.MustCompile(`(?i)\bmax[_-]context\s*[=:]\s*(\d+)`)
	reNinferDraft        = regexp.MustCompile(`(?i)\bdraft[_-]tokens\s*[=:]\s*(\d+)`)
)

type observedStartupParam struct {
	value  string
	source string
	full   bool // true when gpu_layers offloaded N/N (all layers on GPU)
}

// ReadStartupLogExcerpt reads a bounded head+tail slice of an engine startup log file.
func ReadStartupLogExcerpt(path string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		return "", false
	}
	size := info.Size()
	if size <= 0 {
		return "", false
	}
	limit := int64(startupLogHeadBytes + startupLogTailBytes)
	if size <= limit {
		buf, rErr := io.ReadAll(io.LimitReader(f, limit))
		if rErr != nil {
			return "", false
		}
		return string(buf), len(buf) > 0
	}
	head := make([]byte, startupLogHeadBytes)
	hn, _ := io.ReadFull(f, head)
	tail := make([]byte, startupLogTailBytes)
	tn, _ := f.ReadAt(tail, size-startupLogTailBytes)
	return string(head[:hn]) + startupLogTruncatedSep + string(tail[:tn]), hn+tn > 0
}

// VerifyStartupParameters cross-checks declared startup parameters against live HTTP
// capability payloads and the redacted startup log excerpt.
func VerifyStartupParameters(cfg map[string]any, capabilities map[string]any, rawLog string) map[string]any {
	eng, _ := asMap(cfg["engine"])
	cond, _ := asMap(cfg["conditions"])
	family, _ := eng["family"].(string)
	args, _ := stringSliceField(eng, "startup_args")
	expectedCtx, hasCtx := asInt64(cond["context_size"])

	requested := extractRequestedStartupParams(family, args, expectedCtx, hasCtx)
	observed := map[string]observedStartupParam{}
	extractLogObservedParams(family, rawLog, hasLlamaDraft(requested), observed)
	extractHTTPObservedParams(family, capabilities, observed)

	allKeysSet := make(map[string]struct{}, len(requested)+len(observed))
	for k := range requested {
		allKeysSet[k] = struct{}{}
	}
	for k := range observed {
		allKeysSet[k] = struct{}{}
	}
	keys := make([]string, 0, len(allKeysSet))
	for k := range allKeysSet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	paramsOut := make(map[string]any, len(keys))
	verifiedCount, observedCount, mismatchCount, unverifiedCount := 0, 0, 0, 0
	mismatches := make([]any, 0)

	for _, key := range keys {
		reqVal, hasReq := requested[key]
		obs, hasObs := observed[key]
		var reqAny, obsAny, srcAny any
		if hasReq {
			reqAny = reqVal
		}
		if hasObs {
			obsAny = obs.value
			srcAny = obs.source
		}
		status := "unverified"
		switch {
		case hasReq && hasObs:
			if startupParamMatches(family, key, reqVal, obs) {
				status = "verified"
				verifiedCount++
			} else {
				status = "mismatch"
				mismatchCount++
				mismatches = append(mismatches, key)
			}
		case !hasReq && hasObs:
			status = "observed"
			observedCount++
		default:
			unverifiedCount++
		}
		paramsOut[key] = map[string]any{
			"requested": reqAny,
			"observed":  obsAny,
			"source":    srcAny,
			"status":    status,
		}
	}

	return map[string]any{
		"definition":      StartupParametersDefinition,
		"family":          family,
		"has_startup_log": strings.TrimSpace(rawLog) != "",
		"parameters":      paramsOut,
		"summary": map[string]any{
			"verified_count":   verifiedCount,
			"observed_count":   observedCount,
			"mismatch_count":   mismatchCount,
			"unverified_count": unverifiedCount,
			"mismatches":       mismatches,
		},
	}
}

func extractRequestedStartupParams(family string, args []string, expectedCtx int64, hasCtx bool) map[string]string {
	out := map[string]string{}
	if hasCtx && expectedCtx > 0 && family != "omlx" {
		out["context_size"] = strconv.FormatInt(expectedCtx, 10)
	}
	switch family {
	case "llama-cpp":
		extractFlagTable(args, map[string][]string{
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
		}, map[string]bool{"-fa": true, "--flash-attn": true}, out)
		if dm, ok := out["draft_model"]; ok {
			out["draft_model"] = filepath.Base(strings.ReplaceAll(dm, `\`, "/"))
		}
	case "mlx-lm":
		extractFlagTable(args, map[string][]string{
			"context_size":       {"--max-model-len"},
			"kv_bits":            {"--kv-bits"},
			"kv_group_size":      {"--kv-group-size"},
			"quantized_kv_start": {"--quantized-kv-start"},
			"prefill_step_size":  {"--prefill-step-size"},
			"max_kv_size":        {"--max-kv-size"},
		}, nil, out)
	case "vllm":
		extractFlagTable(args, map[string][]string{
			"context_size":           {"--max-model-len"},
			"gpu_memory_utilization": {"--gpu-memory-utilization"},
			"kv_cache_dtype":         {"--kv-cache-dtype"},
			"tensor_parallel_size":   {"-tp", "--tensor-parallel-size"},
			"max_num_seqs":           {"--max-num-seqs"},
		}, nil, out)
	case "omlx":
		extractFlagTable(args, map[string][]string{
			"max_concurrent_requests": {"--max-concurrent-requests"},
			"memory_guard":            {"--memory-guard"},
			"memory_guard_gb":         {"--memory-guard-gb"},
		}, nil, out)
	case "ninfer":
		extractFlagTable(args, map[string][]string{
			"context_size": {"--max-context"},
			"kv_dtype":     {"--kv-dtype"},
			"draft_tokens": {"--draft-tokens"},
		}, nil, out)
	}
	return out
}

func extractFlagTable(args []string, table map[string][]string, bareBoolFlags map[string]bool, out map[string]string) {
	flagToKey := make(map[string]string, len(table)*2)
	for key, flags := range table {
		for _, fl := range flags {
			flagToKey[fl] = key
		}
	}
	for i := 0; i < len(args); i++ {
		raw := strings.TrimSpace(args[i])
		flag, inline, hasEq := strings.Cut(raw, "=")
		key, ok := flagToKey[flag]
		if !ok {
			continue
		}
		if hasEq {
			if inline != "" {
				out[key] = inline
			}
			continue
		}
		if i+1 < len(args) && (!strings.HasPrefix(args[i+1], "-") || isNumericFlagVal(args[i+1])) {
			i++
			out[key] = strings.TrimSpace(args[i])
			continue
		}
		if bareBoolFlags[flag] {
			out[key] = "on"
		}
	}
}

func isNumericFlagVal(s string) bool {
	if len(s) >= 2 && s[0] == '-' && s[1] >= '0' && s[1] <= '9' {
		return true
	}
	return false
}

func extractHTTPObservedParams(family string, capabilities map[string]any, out map[string]observedStartupParam) {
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
	case "polystrata", "strata":
		body := decodeEndpointJSON(endpoints["/v1/status"])
		if len(body) == 0 {
			return
		}
		if mc, ok := strataReportedContext(body); ok && mc > 0 {
			out["context_size"] = observedStartupParam{value: strconv.FormatInt(mc, 10), source: "http_status"}
		}
	}
}

func decodeEndpointJSON(raw any) map[string]any {
	rec, ok := asMap(raw)
	if !ok || rec["available"] != true {
		return nil
	}
	bodyStr, ok := rec["body"].(string)
	if !ok || strings.TrimSpace(bodyStr) == "" {
		return nil
	}
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(bodyStr))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return nil
	}
	return parsed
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
		if m := lastSubmatch(reLlamaDraftModel, rawLog); m != "" {
			setLog("draft_model", filepath.Base(strings.ReplaceAll(m, `\`, "/")))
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

func lastSubmatch(re *regexp.Regexp, s string) string {
	all := re.FindAllStringSubmatch(s, -1)
	if len(all) == 0 || len(all[len(all)-1]) < 2 {
		return ""
	}
	return all[len(all)-1][1]
}

func normalizeBoolToggle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "on", "enabled", "yes":
		return "on"
	case "0", "false", "off", "disabled", "no":
		return "off"
	case "auto":
		return "auto"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func startupParamMatches(family, key, req string, obs observedStartupParam) bool {
	if key == "flash_attention" {
		rn := normalizeBoolToggle(req)
		on := normalizeBoolToggle(obs.value)
		if rn == "auto" {
			return on == "on" || on == "off" || on == "auto"
		}
		return rn == on
	}
	if family == "llama-cpp" && key == "gpu_layers" {
		reqLow := strings.ToLower(strings.TrimSpace(req))
		if reqLow == "auto" || reqLow == "all" || reqLow == "-1" {
			return obs.value != ""
		}
		if reqInt, err := strconv.Atoi(reqLow); err == nil {
			if reqInt == 0 {
				return strings.HasPrefix(obs.value, "0/")
			}
			if offStr, totalStr, ok := strings.Cut(obs.value, "/"); ok {
				offInt, err2 := strconv.Atoi(offStr)
				totalInt, err3 := strconv.Atoi(totalStr)
				if err2 == nil && err3 == nil {
					return offInt == reqInt || (obs.full && reqInt >= totalInt)
				}
			}
		}
	}
	if key == "gpu_memory_utilization" {
		rf, err1 := strconv.ParseFloat(strings.TrimSpace(req), 64)
		of, err2 := strconv.ParseFloat(strings.TrimSpace(obs.value), 64)
		if err1 == nil && err2 == nil {
			return math.Abs(rf-of) < 1e-6
		}
	}
	return strings.EqualFold(strings.TrimSpace(req), strings.TrimSpace(obs.value))
}
