package evidence

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const maxPolystrataConfigBytes = 256 * 1024

func extractRequestedStartupParams(
	family string,
	eng map[string]any,
	args []string,
	expectedCtx int64,
	hasCtx bool,
) map[string]string {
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
		}, map[string]bool{"-fa": true, "--flash-attn": true}, nil, out)
		if dm, ok := out["draft_model"]; ok {
			out["draft_model"] = startupPathBasename(dm)
		}
	case "mlx-lm":
		extractFlagTable(args, map[string][]string{
			"context_size":       {"--max-model-len"},
			"kv_bits":            {"--kv-bits"},
			"kv_group_size":      {"--kv-group-size"},
			"quantized_kv_start": {"--quantized-kv-start"},
			"prefill_step_size":  {"--prefill-step-size"},
			"max_kv_size":        {"--max-kv-size"},
		}, nil, nil, out)
	case "vllm":
		extractFlagTable(args, map[string][]string{
			"context_size":           {"--max-model-len"},
			"gpu_memory_utilization": {"--gpu-memory-utilization"},
			"kv_cache_dtype":         {"--kv-cache-dtype"},
			"tensor_parallel_size":   {"-tp", "--tensor-parallel-size"},
			"max_num_seqs":           {"--max-num-seqs"},
		}, nil, nil, out)
	case "omlx":
		extractFlagTable(args, map[string][]string{
			"max_concurrent_requests":  {"--max-concurrent-requests"},
			"memory_guard":             {"--memory-guard"},
			"memory_guard_gb":          {"--memory-guard-gb"},
			"hot_cache_max_size":       {"--hot-cache-max-size"},
			"paged_ssd_cache_max_size": {"--paged-ssd-cache-max-size"},
			"no_cache":                 {"--no-cache"},
		}, nil, map[string]bool{"--no-cache": true}, out)
	case "ninfer":
		extractFlagTable(args, map[string][]string{
			"context_size": {"--max-context"},
			"kv_dtype":     {"--kv-dtype"},
			"draft_tokens": {"--draft-tokens"},
		}, nil, nil, out)
	case "polystrata", "strata":
		extractPolystrataRequestedParams(eng, args, out)
	}
	return out
}

func extractPolystrataRequestedParams(eng map[string]any, args []string, out map[string]string) {
	cliMeta := map[string]string{}
	extractFlagTable(args, map[string][]string{
		"config": {"--config"},
	}, nil, nil, cliMeta)
	cfgPath := strings.TrimSpace(cliMeta["config"])
	if cfgPath == "" {
		cfgPath, _ = eng["polystrata_config_path"].(string)
		cfgPath = strings.TrimSpace(cfgPath)
	}
	if payload := readPolystrataStaticConfig(cfgPath); payload != nil {
		extractPolystrataPayloadParams(payload, out)
	}
	cliOverrides := map[string]string{}
	extractFlagTable(args, map[string][]string{
		"context_size": {"--max-context", "--max-ctx"},
		"parallel":     {"--parallel"},
		"backend":      {"--backend"},
	}, nil, nil, cliOverrides)
	if v, ok := parsePositiveIntString(cliOverrides["context_size"]); ok {
		out["context_size"] = v
	}
	if v, ok := parsePositiveIntString(cliOverrides["parallel"]); ok {
		out["parallel"] = v
	}
	if b := strings.ToLower(strings.TrimSpace(cliOverrides["backend"])); b != "" {
		out["backend"] = b
	}
}

func readPolystrataStaticConfig(path string) map[string]any {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxPolystrataConfigBytes {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, maxPolystrataConfigBytes+1))
	if err != nil || len(raw) == 0 || len(raw) > maxPolystrataConfigBytes {
		return nil
	}
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil || parsed == nil {
		return nil
	}
	return parsed
}

func extractPolystrataPayloadParams(payload map[string]any, out map[string]string) {
	innerArgs := make([]string, 0)
	if rawArgs, ok := asSlice(payload["args"]); ok {
		for _, item := range rawArgs {
			if s, sOK := item.(string); sOK {
				innerArgs = append(innerArgs, s)
			}
		}
	}
	extracted := map[string]string{}
	if len(innerArgs) > 0 {
		extractFlagTable(innerArgs, map[string][]string{
			"context_size": {"--max-context", "--max-ctx"},
			"parallel":     {"--parallel"},
			"draft_model":  {"--draft-model"},
			"mtp":          {"--mtp"},
			"vision":       {"--vision"},
		}, nil, map[string]bool{"--vision": true}, extracted)
	}

	if v, ok := parsePositiveIntString(extracted["context_size"]); ok {
		out["context_size"] = v
	} else if n, ok := asInt64(payload["context"]); ok && n > 0 {
		out["context_size"] = strconv.FormatInt(n, 10)
	}

	if v, ok := parsePositiveIntString(extracted["parallel"]); ok {
		out["parallel"] = v
	} else if n, ok := asInt64(payload["parallel"]); ok && n > 0 {
		out["parallel"] = strconv.FormatInt(n, 10)
	}

	if b, ok := payload["backend"].(string); ok {
		if norm := strings.ToLower(strings.TrimSpace(b)); norm != "" {
			out["backend"] = norm
		}
	}

	if dm := strings.TrimSpace(extracted["draft_model"]); dm != "" {
		out["draft_model"] = startupPathBasename(dm)
	}
	if mtp := strings.TrimSpace(extracted["mtp"]); mtp != "" {
		if v, ok := parsePositiveIntString(mtp); ok {
			out["draft_max"] = v
		} else if out["draft_model"] == "" {
			out["draft_model"] = startupPathBasename(mtp)
		}
	}
	if out["draft_model"] == "" {
		if qMTP, ok := payload["qwen4_mtp"].(string); ok && strings.TrimSpace(qMTP) != "" {
			out["draft_model"] = startupPathBasename(qMTP)
		}
	}
	if mode, ok := payload["qwen4_mtp_mode"].(string); ok && strings.TrimSpace(mode) != "" {
		out["mtp_mode"] = strings.ToLower(strings.TrimSpace(mode))
	}

	if vis := strings.TrimSpace(extracted["vision"]); vis != "" {
		out["vision"] = normalizeBoolToggle(vis)
	} else if vMap, ok := asMap(payload["vision"]); ok && len(vMap) > 0 {
		out["vision"] = "on"
	} else if vBool, ok := payload["vision"].(bool); ok && vBool {
		out["vision"] = "on"
	}
}

func extractFlagTable(
	args []string,
	table map[string][]string,
	bareBoolFlags map[string]bool,
	pureBoolFlags map[string]bool,
	out map[string]string,
) {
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
		if pureBoolFlags[flag] {
			out[key] = "on"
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

func parsePositiveIntString(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || n <= 0 {
		return "", false
	}
	return strconv.FormatInt(n, 10), true
}

func startupPathBasename(raw string) string {
	return filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"))
}
